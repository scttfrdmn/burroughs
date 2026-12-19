// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"context"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
)

// TestAnExitReleasesTheHoldBeforeItsCallerResumes is grave #1789's witness: a callee that returns EXIT before its task
// resolved releases its instance's exclusive hold before its caller's lower is released, so a second call into that
// instance does not wait to enter behind it.
//
// # The defect
//
// `exit-no-wait`'s `no-wait`, sync-typed, lowers $C's `exit` async and traps unless the lower answers STARTED. `exit`
// returns EXIT without resolving. In the reference its implicit Thread clears the instance's exclusive hold as it exits
// (def:Task.exit_implicit_thread), before control is back in the caller. `entryLeave` ended the first segment first, as
// #1757 requires, and released the hold after it. A second no-wait that reached $C in between waited to enter, and its
// lower answered STARTING (ADR 0182), so no-wait trapped on `unreachable`. The suite reads 42 twice
// (exit-without-resolving.wast:91 and :92, `exit-no-wait.reading`). A 2 ms delay in `leaveTask` read :92 so in 3 of 3
// lane runs.
//
// # Forcing it
//
// The seam `betweenExitHoldAndSegment` runs between the hold's release and the segment's end, and holds that span for
// 50 ms, so the second call is made inside it.
//
// NEUTER, run: end the segment before the release, as before, and the second call traps `unreachable` in 5 of 5 runs.
func TestAnExitReleasesTheHoldBeforeItsCallerResumes(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	t.Setenv(cmThreadsGateEnv, "1")
	b, err := os.ReadFile("testdata/exit-no-wait.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	t.Cleanup(func() { betweenExitHoldAndSegment.Store(nil) })
	in, err := Instantiate(b)
	if err != nil {
		t.Fatalf("instantiate: %v", err)
	}
	defer in.Close()
	var held atomic.Int32
	hook := func() {
		if held.Add(1) == 1 {
			time.Sleep(50 * time.Millisecond)
		}
	}
	betweenExitHoldAndSegment.Store(&hook)
	for i := range 2 {
		type out struct {
			res []canon.Value
			err error
		}
		ch := make(chan out, 1)
		go func() {
			r, e := in.CallValuesCtx(WithExclusiveCall(context.Background()), "no-wait")
			ch <- out{r, e}
		}()
		var o out
		select {
		case o = <-ch:
		case <-time.After(optionABound):
			t.Fatalf("call %d: no-wait did not return within %v", i, optionABound)
		}
		if o.err != nil {
			t.Fatalf("call %d: no-wait returned %v; want 42, as exit-without-resolving.wast:%d reads", i, o.err, 91+i)
		}
		if len(o.res) != 1 {
			t.Fatalf("call %d: no-wait returned %v; want 42", i, o.res)
		}
		if v, ok := o.res[0].U32(); !ok || v != 42 {
			t.Fatalf("call %d: no-wait returned %v; want 42", i, o.res)
		}
	}
	if n := held.Load(); n < 1 {
		t.Fatalf("the seam ran %d times, so no span was held", n)
	}
}
