// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
)

// TestASwitchContinuesItsSwitchersSegment is ADR 0185's witness for points 1, 3 and 4, over switch-chain.wasm. The
// reference runs the Thread a switch names inside the switcher's `resume()` (def:Thread.resume), so:
//   - unlent (#1739): an async lower's first segment that switches to a Thread it created answers STARTED only once
//     that Thread has exited, and the caller then reads what it wrote;
//   - back: one whose created Thread switches back to it returns within its segment, so the lower answers RETURNED;
//   - in-call (#1736): a caller's sync call that switches to a suspended callee of the same caller runs it inside that
//     call, though the callee is fenced on the caller (F1);
//   - in-call-via: the same, reached through a Thread the sync call creates, so the Thread that names the callee is not
//     the chain's first switcher.
//
// Every row of switch-chain.reading is wasmtime 49.0.3's, 10 of 10. The 🧵 gate on, as the fixture's built-ins need it.
//
// **Neuters, run** (each named at its site): the chain test in a segment's end, and the switcher's fence admission and
// its key.
func TestASwitchContinuesItsSwitchersSegment(t *testing.T) {
	runReadingRows(t, "switch-chain", 4, 1, nil)
}

// TestALentSwitchRunsUnderItsLendersHold is ADR 0185's witness for point 2: a first segment over its caller's hold of
// the instance (ADR 0183's point 3) switches to a Thread it created. The chain runs under that hold, and the lower
// answers when the chain ends. In lent-switch the created Thread exits, and the lower answers STARTED with the global
// set (49). In lent-switch-back it switches back, and the callee, given the hold beneath it as it was, returns within
// its segment (249). Each reading is wasmtime 49.0.3's, 10 of 10. lent-switch's row was ADR 0183's refusal by name.
//
// **The caller's instance's run slot is free once the row has returned** (lentHoldReturned). The lender's next act in
// both fixtures is a switch or a return, and a lender whose levels were lost holds the slot's token under no chain: a
// switch rebuilds its levels from its own chain, so its answer is right, and its return then releases nothing.
//
// **Neuters, run** (each named at its site): the levels given back at the chain's end, and the merge when the chain
// resumes its switcher.
func TestALentSwitchRunsUnderItsLendersHold(t *testing.T) {
	runReadingRows(t, "lent-switch", 1, 1, lentHoldReturned)
	runReadingRows(t, "lent-switch-back", 1, 1, lentHoldReturned)
}

// TestALentSwitchBackKeepsTheLendersHoldBeneathItsSwitcher reads lent-switch-back's chain resuming its switcher, whose
// segment is still over the lender's hold (ADR 0185's point 2). The switcher returns within that segment, and when its
// call has returned (the seam afterSyncLiftReturn) its lower has not yet: the lender is still waiting in it. So $A's
// run slot must still be held, on the lender's chain, at the lender's depth. A merge that gave the switcher back only
// its own levels lets its release free the slot under the waiting lender, and the row's answer is the same either way.
func TestALentSwitchBackKeepsTheLendersHoldBeneathItsSwitcher(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	t.Setenv(cmThreadsGateEnv, "1")
	b, err := os.ReadFile("testdata/lent-switch-back.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	in, err := Instantiate(b)
	if err != nil {
		t.Fatalf("instantiate: %v", err)
	}
	t.Cleanup(in.Close)
	a := instanceExporting(t, in, "run", "inner")
	type seen struct {
		held  int
		chain bool
		depth int
	}
	got := make(chan seen, 1)
	hook := func() {
		a.h.mu.Lock()
		s := seen{len(a.h.runSlot), a.h.runChain != nil, a.h.runDepth}
		a.h.mu.Unlock()
		select {
		case got <- s:
		default:
		}
	}
	afterSyncLiftReturn.Store(&hook)
	t.Cleanup(func() { afterSyncLiftReturn.Store(nil) })
	res, err := in.CallValues("back")
	if err != nil {
		t.Fatalf("back(): %v; the oracle reads 249", err)
	}
	if v, ok := res[0].U32(); !ok || v != 249 {
		t.Fatalf("back() = %v; the oracle reads 249", res)
	}
	select {
	case s := <-got:
		if s.held != 1 || !s.chain || s.depth != 1 {
			t.Fatalf("when the switcher's call returned, $A's run slot held %d on a chain %v at depth %d; want 1, "+
				"true, 1: the lender's hold, beneath the switcher's segment", s.held, s.chain, s.depth)
		}
	default:
		t.Fatal("the switcher's call never reached afterSyncLiftReturn")
	}
}

// instanceExporting is the compFunc of `first` in the one instance of in's tree that exports every name given.
func instanceExporting(t *testing.T, in *Instantiated, names ...string) *compFunc {
	t.Helper()
	var found *compFunc
	for _, ci := range in.w.compInstances {
		if ci.inst == nil {
			continue
		}
		all := true
		for _, n := range names {
			if _, ok := ci.inst.exports[n]; !ok {
				all = false
			}
		}
		if cd := ci.inst.exports[names[0]]; all && cd.fn != nil {
			found = cd.fn
		}
	}
	if found == nil {
		t.Fatalf("the fixture has no instance exporting %v", names)
	}
	return found
}

// TestASwitchChainsSegmentEndsAfterItsLastThreadIsMarked holds open the window after each segment end (the seam
// afterSegmentEnd) and runs both witnesses' rows through it, five runs each. A segment ends after its Thread is marked
// and has given up its levels (ADR 0185's point 4), so the caller, running on at the end on the segment's own chain,
// finds the Thread suspended and the slot no longer held on that chain. A chain's segment ends where the chain does.
func TestASwitchChainsSegmentEndsAfterItsLastThreadIsMarked(t *testing.T) {
	hook := func() { time.Sleep(20 * time.Millisecond) }
	afterSegmentEnd.Store(&hook)
	t.Cleanup(func() { afterSegmentEnd.Store(nil) })
	runReadingRows(t, "switch-chain", 4, 5, nil)
	runReadingRows(t, "lent-switch", 1, 5, lentHoldReturned)
	runReadingRows(t, "lent-switch-back", 1, 5, lentHoldReturned)
}

// TestASwitchToAnotherTasksImplicitThreadInAFirstSegmentIsRefused is #1743's interim: a first segment's switch that
// names another task's implicit Thread is refused by name, before the chain opens, three runs. That Thread would end
// the chain by returning from its lift, which no handoff reports. switch-chain-implicit.reading is wasmtime 49.0.3's
// answer, 500, kept as the repair's target. Main at 12d23ea9 trapped #1723's refusal here instead, 3 of 3.
//
// NEUTER, run: drop `giveBack`'s refusal, and the scheduler's assertion panics, the test binary with it.
func TestASwitchToAnotherTasksImplicitThreadInAFirstSegmentIsRefused(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	t.Setenv(cmThreadsGateEnv, "1")
	b, err := os.ReadFile("testdata/switch-chain-implicit.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	for range 3 {
		in, err := Instantiate(b)
		if err != nil {
			t.Fatalf("instantiate: %v", err)
		}
		t.Cleanup(in.Close)
		ch := make(chan error, 1)
		go func() { _, e := in.CallValues("outer"); ch <- e }()
		select {
		case err = <-ch:
		case <-time.After(optionABound):
			t.Fatalf("outer() did not return within %s; want #1743's refusal", optionABound)
		}
		if err == nil || !strings.Contains(err.Error(), errSegChainImplicit) {
			t.Fatalf("outer() = %v; want #1743's refusal, %q", err, errSegChainImplicit)
		}
	}
}

// lentHoldReturned asserts that the lent fixtures' $A, the instance exporting both `run` and `inner`, has its run slot
// free once its row has returned, within optionABound, and no chain left open.
func lentHoldReturned(t *testing.T, in *Instantiated) {
	t.Helper()
	a := instanceExporting(t, in, "run", "inner")
	deadline := time.Now().Add(optionABound)
	for {
		a.h.mu.Lock()
		held, open := len(a.h.runSlot), a.h.segChain != nil
		a.h.mu.Unlock()
		if held == 0 && !open {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("after the row returned, $A's run slot holds %d and a chain is open: %v — the hold the chain "+
				"carried did not come back to its lender", held, open)
		}
		time.Sleep(time.Millisecond)
	}
}

// runReadingRows runs each of fixture.reading's `rows` rows `times` times, each on a fresh instance with both gates on,
// checks each answer against the reading's u32, and then runs `after` on the instance, if it is not nil.
func runReadingRows(t *testing.T, fixture string, rows, times int, after func(*testing.T, *Instantiated)) {
	t.Helper()
	b, err := os.ReadFile("testdata/" + fixture + ".wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	order, want := typedStreamRows(t, fixture)
	if len(order) != rows {
		t.Fatalf("%s.reading has %d rows, want %d", fixture, len(order), rows)
	}
	for _, export := range order {
		t.Run(fixture+"/"+export, func(t *testing.T) {
			t.Setenv(asyncGateEnv, "1")
			t.Setenv(cmThreadsGateEnv, "1")
			wantV, perr := strconv.ParseUint(want[export], 10, 32)
			if perr != nil {
				t.Fatalf("%s: reading %q is not a u32", export, want[export])
			}
			for range times {
				in, err := Instantiate(b)
				if err != nil {
					t.Fatalf("instantiate: %v", err)
				}
				t.Cleanup(in.Close)
				type out struct {
					res []canon.Value
					err error
				}
				ch := make(chan out, 1)
				go func() { r, e := in.CallValues(export); ch <- out{r, e} }()
				var o out
				select {
				case o = <-ch:
				case <-time.After(optionABound):
					t.Fatalf("%s() did not return within %s; the oracle reads %d", export, optionABound, wantV)
				}
				if o.err != nil {
					t.Fatalf("%s(): %v; the oracle reads %d", export, o.err, wantV)
				}
				if v, ok := o.res[0].U32(); !ok || uint64(v) != wantV {
					t.Fatalf("%s() = %v; the oracle reads %d", export, o.res, wantV)
				}
				if after != nil {
					after(t, in)
				}
			}
		})
	}
}
