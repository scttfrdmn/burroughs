// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// TestAFirstSegmentThatSuspendsOverItsCallersHoldLeavesItThere is ADR 0183's witness (#1702's reentrance:658, at a
// fixture): an async lower re-enters its caller's caller's instance on that caller's chain, and the callee's first
// segment ends while the caller's hold of the instance's run slot is beneath it. The lower answers STARTED, the caller
// executes again under its own hold while the callee is suspended, and the callee's result is RETURNED by the time the
// caller's check polls it. The callee is lifted with the sync ABI and suspends (sync-lift, the lane row's shape), is
// lifted with a callback and suspends (callback-lift), or is sync-lifted and waits for a future its caller writes
// (wait). Every row of lent-hold.reading is wasmtime 49.0.3's (10 of 10), and the pin's canon_lift at fcdecfa3 reads
// the same. The 🧵 gate on, as the fixture's built-ins need it.
//
// **Neuters, run** (each named at its site): the cross-component arm, the sync branch's `seg` test, both notes of a
// lent hold, and the resolve inside the slot.
func TestAFirstSegmentThatSuspendsOverItsCallersHoldLeavesItThere(t *testing.T) {
	runLentHoldRows(t, 1)
}

// TestALentSuspensionIsMarkedBeforeItsSegmentEnds holds open the window between a first segment's end and its
// Thread's mark (the seam afterSegmentEnd), and runs lent-hold's rows through it. Over a lent hold the lender runs on
// at the segment's end, and may name the Thread at once: sync-lift's and callback-lift's run yield-then-resumes it,
// which requires it suspended, and wait's run waits, whose sync tail must find its ready_func. So the Thread is marked
// first. Five runs per row, under the hook.
//
// **Neuters, run** (each named at its site): giveBack's parkLent, and suspending's late end.
func TestALentSuspensionIsMarkedBeforeItsSegmentEnds(t *testing.T) {
	hook := func() { time.Sleep(50 * time.Millisecond) }
	afterSegmentEnd.Store(&hook)
	t.Cleanup(func() { afterSegmentEnd.Store(nil) })
	runLentHoldRows(t, 5)
}

// TestAnAsyncLowersCallerIsResolvedInsideTheCalleesSlot holds open the window after a sync callee's call has returned
// and released its run slot (the seam afterSyncLiftReturn), and runs lent-hold's rows through it. The release resumes
// the caller, which polls its subtask at once: sync-lift's run checks it RETURNED after resuming the callee. So the
// caller is resolved inside the callee's slot, before the release (ADR 0183's point 2). Five runs per row, under the
// hook.
//
// **Neuter, run** (named at its site): the resolve made from the lower's goroutine after the call.
func TestAnAsyncLowersCallerIsResolvedInsideTheCalleesSlot(t *testing.T) {
	hook := func() { time.Sleep(50 * time.Millisecond) }
	afterSyncLiftReturn.Store(&hook)
	t.Cleanup(func() { afterSyncLiftReturn.Store(nil) })
	runLentHoldRows(t, 5)
}

// runLentHoldRows runs each of lent-hold.reading's rows `times` times, in both gates' on state, and checks each answer
// against wasmtime 49.0.3's.
func runLentHoldRows(t *testing.T, times int) {
	t.Helper()
	b, err := os.ReadFile("testdata/lent-hold.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	order, want := typedStreamRows(t, "lent-hold")
	if len(order) != 3 {
		t.Fatalf("lent-hold.reading has %d rows, want 3", len(order))
	}
	for _, export := range order {
		t.Run(export, func(t *testing.T) {
			t.Setenv(asyncGateEnv, "1")
			t.Setenv(cmThreadsGateEnv, "1")
			wantV, perr := strconv.ParseUint(want[export], 10, 32)
			if perr != nil {
				t.Fatalf("%s: reading %q is not a u32", export, want[export])
			}
			for range times {
				res, err := runTypedStreamRow(t, b, export)
				if err != nil {
					t.Fatalf("%s(): %v; the oracle reads %d", export, err, wantV)
				}
				if v, ok := res[0].U32(); !ok || uint64(v) != wantV {
					t.Fatalf("%s() = %v; the oracle reads %d", export, res, wantV)
				}
			}
		})
	}
}

// TestAnAsyncLowersSyncCalleeThatSuspendsIsNotJudged is ADR 0183's point 1: an async lower of an async-typed sync lift
// whose callee suspends with nothing of its instance ready and no hold lent beneath it. The reference's
// `trap_if(not candidates)` is in a sync-typed function's lift only, so the lower answers STARTED, which the caller
// returns (suspended), and a second call into the same instance resumes the callee, which returns (kick). The two are
// made in order on one instance. async-sync-lift.reading is wasmtime 49.0.3's (10 of 10), and the pin's canon_lift at
// fcdecfa3 reads the same. The 🧵 gate on, as the fixture's built-ins need it.
//
// **The second call is what sees a judgement**: the lower has already returned when the scheduler would judge the
// suspended callee, so the first call's answer is the same either way, and a trap there shows only as a trapped Thread
// the second call cannot resume.
//
// NEUTER, run: the sync branch's `seg` test, named at its site.
func TestAnAsyncLowersSyncCalleeThatSuspendsIsNotJudged(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	t.Setenv(cmThreadsGateEnv, "1")
	b, err := os.ReadFile("testdata/async-sync-lift.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	order, want := typedStreamRows(t, "async-sync-lift")
	if len(order) != 2 {
		t.Fatalf("async-sync-lift.reading has %d rows, want 2", len(order))
	}
	in, err := Instantiate(b)
	if err != nil {
		t.Fatalf("instantiate: %v", err)
	}
	t.Cleanup(in.Close)
	for _, export := range order {
		wantV, perr := strconv.ParseUint(want[export], 10, 32)
		if perr != nil {
			t.Fatalf("%s: reading %q is not a u32", export, want[export])
		}
		type out struct {
			res []canon.Value
			err error
		}
		ch := make(chan out, 1)
		go func() { r, e := in.CallValues(export); ch <- out{r, e} }()
		var o out
		select {
		case o = <-ch:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s() did not return within 10s; the oracle reads %d", export, wantV)
		}
		if o.err != nil {
			t.Fatalf("%s(): %v; the oracle reads %d", export, o.err, wantV)
		}
		if v, ok := o.res[0].U32(); !ok || uint64(v) != wantV {
			t.Fatalf("%s() = %v; the oracle reads %d", export, o.res, wantV)
		}
	}
}

// TestCloseEndsASuspendedSyncCalleesGoroutine is the census's witness for ADR 0183's goroutine, the one
// syncLiftAsAsyncImpl starts per call (observer_test.go's authorised sites): async-sync-lift's first call leaves its
// callee suspended, with the call that goroutine made still in flight, and Close must end it. Neither interp.ErrClosed
// nor interp.ErrTerminated reaches a Thread parked in a select, so Close's kill of the parked Thread (killParked) is
// what does. The seam afterSyncLiftReturn says the goroutine's call has returned.
//
// NEUTER, run: giveBack's parked wait with no kill case, and the goroutine's call has not returned 5s after Close, 3 of 3.
func TestCloseEndsASuspendedSyncCalleesGoroutine(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	t.Setenv(cmThreadsGateEnv, "1")
	b, err := os.ReadFile("testdata/async-sync-lift.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	_, want := typedStreamRows(t, "async-sync-lift")
	returned := make(chan struct{})
	var once sync.Once
	hook := func() { once.Do(func() { close(returned) }) }
	afterSyncLiftReturn.Store(&hook)
	t.Cleanup(func() { afterSyncLiftReturn.Store(nil) })
	in, err := Instantiate(b)
	if err != nil {
		t.Fatalf("instantiate: %v", err)
	}
	type out struct {
		res []canon.Value
		err error
	}
	ch := make(chan out, 1)
	go func() { r, e := in.CallValues("suspended"); ch <- out{r, e} }()
	var o out
	select {
	case o = <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("suspended() did not return within 10s; the oracle reads %s", want["suspended"])
	}
	if o.err != nil {
		t.Fatalf("suspended(): %v; the oracle reads %s", o.err, want["suspended"])
	}
	// Asserted, because a Close that had nothing to end would pass for the wrong reason.
	select {
	case <-returned:
		t.Fatal("the callee's call returned before Close: it is not the suspended callee this witness is about")
	default:
	}
	in.Close()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("Close returned and the suspended sync callee's goroutine had not returned from its call within 5s")
	}
}

// TestASwitchThatEndsAFirstSegmentOverItsCallersHoldIsRefused is ADR 0183's refusal (#1723): lent-hold's
// sync-lift shape, with the callee ending its first segment by switching to a Thread it created. The reference runs
// that Thread before the lower returns, under the hold this engine leaves with the caller, and wasmtime 49.0.3 reads
// 49 (lent-switch.reading). Burroughs refuses the switch by name, rather than run the Thread after the lower returns or
// run the caller with no hold.
func TestASwitchThatEndsAFirstSegmentOverItsCallersHoldIsRefused(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	t.Setenv(cmThreadsGateEnv, "1")
	b, err := os.ReadFile("testdata/lent-switch.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	_, want := typedStreamRows(t, "lent-switch")
	res, err := runTypedStreamRow(t, b, "switch")
	var trap *interp.Trap
	if !errors.As(err, &trap) || !strings.Contains(err.Error(), errLentSwitch) {
		t.Fatalf("switch() = %v, %v; want the refusal %q (wasmtime reads %s)", res, err, errLentSwitch, want["switch"])
	}
}
