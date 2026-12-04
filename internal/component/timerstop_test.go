// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// timerStopBound is the hang guard on every wait below. Each wait is on a place, and the bound only turns a wedge into
// a FAIL.
const timerStopBound = 30 * time.Second

// timerStopAttempts is how many runs the floor may discard before it fails. A run is discarded when the guest's 20ms
// wait-for timer fired before the stop was held, so its snapshot would cover no delivery.
const timerStopAttempts = 5

// TestAWaitForTimerWritesNoLinearMemoryWhileAStopIsHeld is contract §3 SP-3's held-stop snapshot for WASI 0.3's
// `wait-for` ([ADR 0154]), whose delivery is an `AfterFunc` on the runtime's timer goroutine (`hostWait.fire`). The
// guest is p3sleep, an ordinary Rust wasm32-wasip3 program whose first `thread::sleep(20ms)` async-lowers `wait-for`.
// Once the wait is registered, the test stops the core instance that owns the guest's memory and snapshots every byte
// of it. It then waits for the place where the timer's delivery has run to its end: the wait has been claimed by its
// fire, and no fire is still resolving (`hostWaitsResolving`), both read under the instance's lock. The snapshot must
// be unchanged there. After `Resume`, the program runs to its exit with wasmtime's stdout.
//
// **What this covers and what it does not.** The delivery is the timer's own: the claim, and the async lower's
// `onResolve` with no result, which marks the subtask RETURNED. What the guest does with the event afterwards is
// `waitable-set.wait`'s write, made after its `Blocking` excursion's poll, which observes the stop. That is SP-2's
// subject, and its canonical-ABI case is the battery's first SP-2 case.
//
// **Floor:** the wait must still be registered once `Stop` has returned. A run where it is not is discarded, and
// `timerStopAttempts` discarded runs are a FAIL. None was discarded in 100 runs (2026-12-03, darwin/arm64).
//
// NEUTER, run (2026-12-03, darwin/arm64): stop only the core instance that owns the memory, which holds no agent, and
// each of 3 runs fails, with "linear memory changed while the stop was held, after wait-for's timer fired: bytes
// [1048436, 1048440) read 01000000, were 00000000" (waitable-set.wait's event) or with the agent's own stack writes.
// So the snapshot sees a write that lands during the interval, and what holds it here is the stop.
//
// [ADR 0154]: ../../docs/decisions/0154-sp-3-is-discharged-by-the-existing-timer-waits-behind-a-census-of-every-engine-timer-site-and-a-held-stop-snapshot-which-pass-once-a-host-calls-own-write-waits-out-the-stop.md
func TestAWaitForTimerWritesNoLinearMemoryWhileAStopIsHeld(t *testing.T) {
	want, wantExit := readP3SleepReading(t)
	b, err := os.ReadFile("testdata/p3sleep/p3sleep.wasm")
	if err != nil {
		t.Fatalf("p3sleep fixture missing (it is committed): %v", err)
	}
	t.Setenv(asyncGateEnv, "1")
	for attempt := 1; attempt <= timerStopAttempts; attempt++ {
		if waitForHeldStopRun(t, b, want, wantExit) {
			return
		}
		t.Logf("attempt %d: the wait-for timer fired before the stop was held, so the run is discarded", attempt)
	}
	t.Fatalf("in each of %d runs the wait-for timer fired before the stop was held: no run covered a delivery",
		timerStopAttempts)
}

// waitForHeldStopRun is one run of the snapshot. It reports false when the floor discards the run.
func waitForHeldStopRun(t *testing.T, wasm []byte, want string, wantExit int) bool {
	t.Helper()
	var out bytes.Buffer
	in, err := InstantiateWithHost(wasm, NewHost(&out, io.Discard, nil))
	if err != nil {
		t.Fatalf("p3sleep did not instantiate: %v", err)
	}
	defer in.Close()
	var core *interp.Instance
	for _, ci := range in.w.toClose {
		if _, ok := ci.Export("memory"); ok {
			if core != nil {
				t.Fatal("two core instances export a memory, and the snapshot reads one")
			}
			core = ci
		}
	}
	if core == nil {
		t.Fatal("no core instance exports a memory, so the snapshot would read nothing")
	}
	a := in.w.async

	type result struct {
		code int
		err  error
	}
	done := make(chan result, 1)
	go func() { c, e := in.CallRun(); done <- result{c, e} }()

	// The place: the guest's wait-for is registered, the agent is a waiter on a waitable set, and the run slot is free,
	// which it is only once the agent's wait has released it inside its Blocking excursion. A stop taken earlier parks
	// the agent holding the slot (at a guest safepoint, or at Blocking's entry poll, where the first form of this test
	// found it in 1 run of 28), and the fire's result store then waits for the slot (acquireRun) until Resume: the stop
	// is observed, but no delivery runs to its end while it is held, so the run would cover nothing.
	var w *hostWait
	ready := func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		for k := range a.hostWaits {
			w = k
		}
		parked := false
		for _, e := range a.entries {
			if s, ok := e.(*waitableSet); ok && s.waiting > 0 {
				parked = true
			}
		}
		return w != nil && parked && a.runChain == nil
	}
	deadline := time.Now().Add(timerStopBound)
	for !ready() {
		select {
		case r := <-done:
			t.Fatalf("p3sleep returned (%d, %v) before its wait-for was registered and parked", r.code, r.err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("p3sleep's wait-for was not registered and parked within %s", timerStopBound)
		}
		runtime.Gosched()
	}
	// **Every core instance's world is stopped, not only the memory's owner's.** A thread belongs to the world of the
	// instance whose export started it (ADR 0068), and p3sleep's agent starts in another core instance and calls into
	// the memory's owner. A stop of the owner alone holds no agent, and the first run of this test, built that way,
	// read waitable-set.wait's event landing at the stack's top while the "stop" was held.
	resume := func() {
		for _, ci := range in.w.toClose {
			ci.Resume()
		}
	}
	defer resume() // a no-op once the passing path has resumed; it frees a failing run for Close
	for _, ci := range in.w.toClose {
		if err := ci.Stop(timerStopBound); err != nil {
			t.Fatalf("Stop with p3sleep in its sleep returned %v, want nil: the agent is at a safepoint in its wait", err)
		}
	}
	pending := func() (registered bool, resolving int) {
		a.mu.Lock()
		defer a.mu.Unlock()
		_, registered = a.hostWaits[w]
		return registered, a.hostWaitsResolving
	}
	if still, _ := pending(); !still {
		return false
	}
	before := coreMemory(t, core)

	// The place: the wait's fire has claimed it, and no fire is still resolving.
	for {
		still, resolving := pending()
		if !still && resolving == 0 {
			break
		}
		if d := snapshotDiff(before, coreMemory(t, core)); d != "" {
			t.Fatalf("linear memory changed while the stop was held, as wait-for's timer fired: %s", d)
		}
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<20)
			t.Fatalf("p3sleep's wait-for did not fire and resolve within %s (registered %v, resolving %d); "+
				"goroutines:\n%s", timerStopBound, still, resolving, buf[:runtime.Stack(buf, true)])
		}
		runtime.Gosched()
	}
	if d := snapshotDiff(before, coreMemory(t, core)); d != "" {
		t.Errorf("linear memory changed while the stop was held, after wait-for's timer fired: %s", d)
	}

	resume()
	select {
	case r := <-done:
		if r.err != nil || r.code != wantExit {
			t.Errorf("p3sleep returned (%d, %v) after Resume, want (%d, nil)", r.code, r.err, wantExit)
		}
	case <-time.After(timerStopBound):
		t.Fatalf("p3sleep did not return within %s of Resume; stdout so far: %q", timerStopBound, out.String())
	}
	if got := out.String(); got != want {
		t.Errorf("stdout differs from wasmtime 49.0.3's reading.\n got: %q\nwant: %q", got, want)
	}
	return true
}

// coreMemory reads every byte of the core instance's exported memory, through a path that waits on no stop.
func coreMemory(t *testing.T, core *interp.Instance) []byte {
	t.Helper()
	ex, _ := core.Export("memory")
	const page = 1 << 16
	pages := uint64(0)
	for interp.CheckBoundaryRange(&ex, 0, (pages+1)*page) == nil {
		pages++
	}
	b, err := interp.ReadBoundaryMemory(&ex, 0, pages*page)
	if err != nil {
		t.Fatalf("read the guest's memory: %v", err)
	}
	return b
}

// snapshotDiff names the first run of bytes that differs between two snapshots, or returns "" when they are equal.
func snapshotDiff(before, after []byte) string {
	if bytes.Equal(before, after) {
		return ""
	}
	if len(before) != len(after) {
		return fmt.Sprintf("the memory's size moved from %d to %d bytes", len(before), len(after))
	}
	i := 0
	for before[i] == after[i] {
		i++
	}
	j := i
	for j < len(before) && before[j] != after[j] {
		j++
	}
	lo, hi := i&^3, (j+3)&^3
	return fmt.Sprintf("bytes [%d, %d) read %x, were %x", lo, hi, after[lo:hi], before[lo:hi])
}
