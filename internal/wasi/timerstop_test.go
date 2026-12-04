// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package wasi

import (
	"bytes"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// TestNoTimerDeliveryWritesLinearMemoryWhileAStopIsHeld is contract §3 SP-3's held-stop snapshot ([ADR 0154]), for the
// timer whose delivery made SP-3 a named gap until grave #1488's repair: preview-1 `poll_oneoff`'s clock subscription.
// Its siblings are `internal/interp`'s TestAFutexTimeoutWritesNoLinearMemoryWhileAStopIsHeld (`memory.atomic.wait`'s
// timeout) and `internal/component`'s TestAWaitForTimerWritesNoLinearMemoryWhileAStopIsHeld (WASI 0.3 `wait-for`).
//
// A guest polls one relative clock subscription of 1ms. Inside the call, before the wait, the test takes a stop
// (`pollWaitsForTest`), snapshots every byte of the guest's memory, and lets the wait run, so the timer expires while
// the stop is held. The snapshot is taken again at the place the delivery's only write waits (the touch seam), and it
// must be unchanged. A watcher reads the memory over the whole interval and fails at the first change, so a write that
// does not wait is reported as the bytes it moved rather than as a hang. After `Resume`, the guest exits with the event
// count it reads back, 1.
//
// **Floor:** the seam must fire, which is the delivery reaching its write. A run where the memory changed first, or the
// call returned, is a FAIL that names it.
//
// NEUTER, pre-registered in ADR 0154 and run (2026-12-03, darwin/arm64): the event count's write made to bypass the
// stop check (`Caller.Write` without its `beginTouch`), and this fails with "linear memory changed while the stop was
// held, after poll_oneoff's timer expired: bytes [200, 204) read 01000000, were a5a5a5a5".
//
// [ADR 0154]: ../../docs/decisions/0154-sp-3-is-discharged-by-the-existing-timer-waits-behind-a-census-of-every-engine-timer-site-and-a-held-stop-snapshot-which-pass-once-a-host-calls-own-write-waits-out-the-stop.md
func TestNoTimerDeliveryWritesLinearMemoryWhileAStopIsHeld(t *testing.T) {
	// The subscription is at 0: userdata, tag 0 (a clock) at 8, clock id 1 (monotonic) at 16, a relative timeout of
	// 1_000_000ns at 24, flags 0 at 40. The event is written at 100, and the count at 200.
	inWait, proceed := make(chan struct{}), make(chan struct{})
	pollWaitsForTest = func() {
		inWait <- struct{}{}
		<-proceed
	}
	r := startTouchRun(t, `(module
		(import "wasi_snapshot_preview1" "poll_oneoff" (func $poll (param i32 i32 i32 i32) (result i32)))
		(import "wasi_snapshot_preview1" "proc_exit" (func $exit (param i32)))
		(memory (export "memory") 1 1)
		(data (i32.const 16) "\01\00\00\00")
		(data (i32.const 24) "\40\42\0f\00\00\00\00\00")
		(data (i32.const 200) "\a5\a5\a5\a5")
		(func (export "_start")
			(drop (call $poll (i32.const 0) (i32.const 100) (i32.const 1) (i32.const 200)))
			(call $exit (i32.load (i32.const 200)))))`, nil)

	select {
	case <-inWait:
	case res := <-r.ran:
		t.Fatalf("Run returned (%d, %v) before poll_oneoff reached its wait", res.code, res.err)
	case <-time.After(touchBound):
		t.Fatalf("poll_oneoff did not reach its wait within %s", touchBound)
	}
	in := r.in.Load()
	if err := in.Stop(touchBound); err != nil {
		t.Fatalf("Stop with the guest inside poll_oneoff returned %v, want nil: a host call is at a safepoint", err)
	}
	before := guestMemory(t, in)

	// The watcher is stopped, and waited for, before `Resume`: after it, the count's write lands by design, and a
	// boundary read beside a host function's write is ADR 0064's plain region, which `-race` reports. The first form
	// stopped it at the test's end, and `-race` reported exactly that.
	changed, quit, watched := make(chan string, 1), make(chan struct{}), make(chan struct{})
	stopWatching := sync.OnceFunc(func() {
		close(quit)
		<-watched
	})
	defer stopWatching()
	go func() {
		defer close(watched)
		for {
			select {
			case <-quit:
				return
			default:
			}
			if d := memoryDiff(before, guestMemory(t, in)); d != "" {
				changed <- d
				return
			}
			runtime.Gosched()
		}
	}()
	close(proceed)

	select {
	case <-r.touching:
	case d := <-changed:
		t.Fatalf("linear memory changed while the stop was held, after poll_oneoff's timer expired: %s", d)
	case res := <-r.ran:
		t.Fatalf("Run returned (%d, %v) while the stop was held", res.code, res.err)
	case <-time.After(touchBound):
		t.Fatalf("poll_oneoff's delivery did not reach its write within %s of the held stop", touchBound)
	}
	if d := memoryDiff(before, guestMemory(t, in)); d != "" {
		t.Errorf("linear memory changed while the stop was held, after poll_oneoff's timer expired: %s", d)
	}

	stopWatching()
	in.Resume()
	if res := r.result(t); res.code != 1 || res.err != nil {
		t.Errorf("Run returned (%d, %v), want (1, nil): the guest exits with the event count it reads after "+
			"Resume, and one clock subscription expired", res.code, res.err)
	}
}

// guestMemory reads every byte of the guest's exported memory, one page, through a path that waits on no stop.
func guestMemory(t *testing.T, in *interp.Instance) []byte {
	t.Helper()
	ex, ok := in.Export("memory")
	if !ok {
		t.Error("the guest exports no memory")
		return nil
	}
	b, err := interp.ReadBoundaryMemory(&ex, 0, 1<<16)
	if err != nil {
		t.Errorf("read the guest's memory: %v", err)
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
