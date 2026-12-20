// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
)

// TestAPromoteReadsAYieldArmsReentryAsItsOwn is grave #1787's witness: a promote to a callback task's implicit Thread
// at its YIELD arm is declined by name (#1759) whenever the task's own re-entry holds the instance's entry, including
// in the span between the re-entry's take and its admission.
//
// # The defect
//
// `yield-arm-promote`'s `setup` is a callback task whose callback returns YIELD for ever, so it re-enters at once, again
// and again (`yieldWait`). `run-promote`, sync-typed, switches to its Thread with `thread.yield-then-promote`, which
// Burroughs declines while the hold is free or held by that task (`switchTarget`). `enterTask` took the hold and named
// itself its holder only at admission, since the take is a channel operation B-MM-3 keeps out of the lock. A promote
// read in between found the hold held by no one it knew, took the plain yield, and resumed before the callback ran.
// run-promote then trapped on `unreachable`, where wasmtime 49.0.3 reads 42 (`yield-arm-promote.reading`). The lane's
// async/during-sync-scheduling-candidates:237 read so in 1 run in 200 under -race locally, and 4 in 800 on janus. The
// repair marks the take as the task's own (`entryTaking`) before it is made, and the refusal reads that mark.
//
// # Forcing it
//
// The seam `afterEntryTake` runs in that span and holds it for 50 ms, on every entry that did not wait, so the task's
// re-entries spend nearly all their time there and run-promote's read lands in one.
//
// NEUTER, run: drop the refusal's `entryTaking` arm, and the first iteration reads run-promote's `unreachable` trap in
// 5 of 5 runs, and in 3 of 3 under -race.
func TestAPromoteReadsAYieldArmsReentryAsItsOwn(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	t.Setenv(cmThreadsGateEnv, "1")
	b, err := os.ReadFile("testdata/yield-arm-promote.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	t.Cleanup(func() { afterEntryTake.Store(nil) })
	const iterations = 5
	reached := 0 // iterations whose seam held a re-entry's span
	for i := range iterations {
		in, err := Instantiate(b)
		if err != nil {
			t.Fatalf("instantiate: %v", err)
		}
		var held atomic.Int32
		hook := func() {
			held.Add(1)
			time.Sleep(50 * time.Millisecond)
		}
		afterEntryTake.Store(&hook)
		// Each call is the lane's: answered at its resolution, as wasmtime's `call_async` is (ADR 0180), so setup returns
		// while its callback YIELDs on. Each is bounded, so a hang reads as a failure rather than the test's timeout.
		call := func(name string) ([]canon.Value, error) {
			type out struct {
				res []canon.Value
				err error
			}
			ch := make(chan out, 1)
			go func() {
				r, e := in.CallValuesCtx(WithExclusiveCall(context.Background()), name)
				ch <- out{r, e}
			}()
			select {
			case o := <-ch:
				return o.res, o.err
			case <-time.After(optionABound):
				t.Fatalf("iteration %d: %s did not return within %v", i, name, optionABound)
				return nil, nil
			}
		}
		res, err := call("setup")
		if err != nil {
			t.Fatalf("iteration %d: setup returned %v; want 1, as wasmtime 49.0.3 reads", i, err)
		}
		if len(res) != 1 {
			t.Fatalf("iteration %d: setup returned %v; want 1, as wasmtime 49.0.3 reads", i, res)
		}
		if v, ok := res[0].U32(); !ok || v != 1 {
			t.Fatalf("iteration %d: setup returned %v; want 1, as wasmtime 49.0.3 reads", i, res)
		}
		_, err = call("run-promote")
		afterEntryTake.Store(nil)
		in.Close()
		if !errors.Is(err, ErrUnsupportedForm) || !strings.Contains(err.Error(), "(#1759)") {
			t.Fatalf("iteration %d: run-promote returned %v; want #1759's decline, since its target's own re-entry "+
				"holds the entry", i, err)
		}
		if held.Load() >= 2 {
			reached++
		}
	}
	// **The guard is over the iterations, not each one** (#1799). A re-entry that waited in `enterTask`, or that a loaded
	// runner scheduled after run-promote's read, passes no seam, and that order is lawful: the answer above still holds.
	// The witness's power is in the iterations that reach the window, and the neuter fails at the first.
	if reached == 0 {
		t.Fatalf("no iteration's seam held a re-entry's span in %d iterations, so the window was never reached", iterations)
	}
}
