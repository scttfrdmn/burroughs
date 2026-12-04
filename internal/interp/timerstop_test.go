// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"bytes"
	"fmt"
	"runtime"
	"testing"
	"time"

	bin "github.com/scttfrdmn/burroughs/internal/binary"
)

// timerStopBound is the hang guard on every wait below. Each wait is on a place, and the bound only turns a wedge into
// a FAIL.
const timerStopBound = 30 * time.Second

// futexTimeoutSrc waits on the word at 0 with a timeout of 200ms, and stores what the wait answered, plus 100, at 64.
// A timed-out wait answers 2, so the guest returns 102 once its store has landed.
const futexTimeoutSrc = `(module
  (memory (export "memory") 1 1 shared)
  (func (export "go") (result i32)
    (i32.store (i32.const 64)
      (i32.add (memory.atomic.wait32 (i32.const 0) (i32.const 0) (i64.const 200000000)) (i32.const 100)))
    (i32.load (i32.const 64))))`

// TestAFutexTimeoutWritesNoLinearMemoryWhileAStopIsHeld is contract §3 SP-3's held-stop snapshot for
// `memory.atomic.wait`'s timeout ([ADR 0154]). An agent waits with a timeout, a stop is taken while it is queued, and the
// timer expires while the stop is held. Every byte of the memory must read as it did when `Stop` returned, at a place
// where the timer's delivery has run to its end: the waiter has left the queue, and the agent is parked at the poll its
// wait's exit makes. After `Resume`, the guest's store of the wait's answer lands, and the guest returns 102.
//
// **Floor:** the timer must not have fired before the stop was held, so the queue is read again once `Stop` returns.
// A run where it had fired is a FAIL, not a pass, since its snapshot would cover no delivery.
//
// NEUTER, run (2026-12-03, darwin/arm64): `memory.wait`'s deferred exit made `unmarkBlocked` rather than
// `leaveBlocked`, so a timed-out agent runs on without polling, and this fails with "linear memory changed while the
// stop was held, after memory.atomic.wait's timer expired: bytes [64, 68) read 66000000, were 00000000".
//
// [ADR 0154]: ../../docs/decisions/0154-sp-3-is-discharged-by-the-existing-timer-waits-behind-a-census-of-every-engine-timer-site-and-a-held-stop-snapshot-which-pass-once-a-host-calls-own-write-waits-out-the-stop.md
func TestAFutexTimeoutWritesNoLinearMemoryWhileAStopIsHeld(t *testing.T) {
	in := hostLink(t, futexTimeoutSrc, bin.Features{Threads: true}, nil)
	closeAtEnd(t, in)
	type outcome struct {
		res []Value
		err error
	}
	invoked := make(chan outcome, 1)
	go func() {
		res, err := in.Invoke("go")
		invoked <- outcome{res, err}
	}()

	queued := func() int { _, n := queuedAcross(in, []uint64{0}); return n }
	waitUntil(t, "the agent did not queue on its word", invoked, func() bool { return queued() == 1 })
	if err := in.Stop(timerStopBound); err != nil {
		t.Fatalf("Stop with the agent in memory.atomic.wait returned %v, want nil: a waiting agent is at a safepoint", err)
	}
	if n := queued(); n != 1 {
		t.Fatalf("the wait's timer expired before the stop was held (%d waiter(s) queued): the run covers no delivery, "+
			"so it is inconclusive and reported as a FAIL", n)
	}
	mem := in.mems[0]
	before := snapshotMemory(t, mem)

	// The place: the waiter has left the queue and the agent is parked at its exit's poll. Or the memory changed, which
	// is the defect, or the call returned, which is the defect's later form.
	parked := func() bool {
		w := &in.world
		w.mu.Lock()
		defer w.mu.Unlock()
		n := 0
		for _, th := range w.live {
			n += th.parked
		}
		return n == 1
	}
	deadline := time.Now().Add(timerStopBound)
	for queued() != 0 || !parked() {
		if d := memoryDiff(before, snapshotMemory(t, mem)); d != "" {
			t.Fatalf("linear memory changed while the stop was held, after memory.atomic.wait's timer expired: %s", d)
		}
		select {
		case o := <-invoked:
			t.Fatalf("Invoke returned (%v, %v) while the stop was held", o.res, o.err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("the agent did not leave its wait and park within %s of the stop (queued %d)", timerStopBound,
				queued())
		}
		runtime.Gosched()
	}
	if d := memoryDiff(before, snapshotMemory(t, mem)); d != "" {
		t.Errorf("linear memory changed while the stop was held, after memory.atomic.wait's timer expired: %s", d)
	}

	in.Resume()
	select {
	case o := <-invoked:
		if o.err != nil || len(o.res) != 1 || o.res[0].Int32() != 102 {
			t.Errorf("Invoke returned (%v, %v), want ([102], nil): a timed-out wait answers 2, and the guest stores it "+
				"plus 100 after Resume", o.res, o.err)
		}
	case <-time.After(timerStopBound):
		t.Fatalf("Invoke did not return within %s of Resume", timerStopBound)
	}
}

// waitUntil spins until cond holds, failing with what if the call returns first or the bound passes.
func waitUntil[T any](t *testing.T, what string, returned <-chan T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timerStopBound)
	for !cond() {
		select {
		case o := <-returned:
			t.Fatalf("%s: the call returned %v first", what, o)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s within %s", what, timerStopBound)
		}
		runtime.Gosched()
	}
}

// snapshotMemory reads every byte of mem, under its growth lock.
func snapshotMemory(t *testing.T, mem *memory) []byte {
	t.Helper()
	b, err := readUnderGrowthLock(mem, 0, uint64(len(mem.img.Load().bytes)))
	if err != nil {
		t.Fatalf("snapshot the memory: %v", err)
	}
	return b
}

// memoryDiff names the first run of bytes that differs between two snapshots, or returns "" when they are equal.
func memoryDiff(before, after []byte) string {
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
