// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
)

// TestAThreadReadiedInACancelWaitsForItsCaller is grave #1778's witness, over cancel-readied-thread.wasm, against
// wasmtime 49.0.3's committed reading. The callee's TASK_CANCELLED callback makes a fresh Thread ready and cancels its
// task. The reference's `subtask.cancel` returns once that callback is done, and the Thread runs only at a later tick,
// so the caller reads its flag as 0. Every Thread of a task in the hand-back window was exempt from its caller's fence,
// so a scheduler that ran in the gap between the callback's exit and the window's end ran the new Thread there, and
// the caller read 1.
//
// The seam afterCancelledCallback holds that gap open for 300 ms, in which the callee's scheduler, kicked by the
// callback's free of its slot, reaches the Thread. Three runs each way, with both gates on, since
// `thread.new-indirect` is a 🧵 built-in.
func TestAThreadReadiedInACancelWaitsForItsCaller(t *testing.T) {
	b, err := os.ReadFile("testdata/cancel-readied-thread.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	order, want := typedStreamRows(t, "cancel-readied-thread")
	if len(order) != 1 || order[0] != "run" {
		t.Fatalf("cancel-readied-thread.reading has rows %v, want [run]", order)
	}
	wantV, perr := strconv.ParseUint(want["run"], 10, 32)
	if perr != nil {
		t.Fatalf("run: reading %q is not a u32", want["run"])
	}
	t.Setenv(asyncGateEnv, "1")
	t.Setenv(cmThreadsGateEnv, "1")
	run := func(t *testing.T) {
		t.Helper()
		for range 3 {
			in, err := Instantiate(b)
			if err != nil {
				t.Fatalf("instantiate: %v", err)
			}
			type out struct {
				res []canon.Value
				err error
			}
			ch := make(chan out, 1)
			go func() { r, e := in.CallValuesCtx(WithExclusiveCall(context.Background()), "run"); ch <- out{r, e} }()
			var o out
			select {
			case o = <-ch:
			case <-time.After(optionABound):
				t.Fatalf("run() did not return within %s; the oracle reads %d", optionABound, wantV)
			}
			if o.err != nil {
				t.Fatalf("run(): %v; the oracle reads %d", o.err, wantV)
			}
			if v, ok := o.res[0].U32(); !ok || uint64(v) != wantV {
				t.Fatalf("run() = %v; the oracle reads %d", o.res, wantV)
			}
			in.Close()
		}
	}
	t.Run("unheld", run)
	window := func() { time.Sleep(300 * time.Millisecond) }
	afterCancelledCallback.Store(&window)
	t.Cleanup(func() { afterCancelledCallback.Store(nil) })
	t.Run("held", run)
}
