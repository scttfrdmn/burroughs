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

// TestAnAnsweredCallsTaskThatSuspendsLeavesTheStoreRunning is grave #1760's witness, over answered-then-suspends.wasm,
// against wasmtime 49.0.3's committed reading. An exclusive call into a callback lift is answered at its task's
// `task.return`, and the task then suspends with nothing to resume it. The call's embedder claim ended only once the
// caller's goroutine read the answer, so a suspension that came first was judged a deadlock: the store locked, and
// the later `get` was refused, in 12 of 30 runs on main. wasmtime runs `get`. Each call is exclusive, as wast's
// call_async is and as the suite's driver makes it (ADR 0180): a public call is answered at the task's exit instead,
// and is not judged (ADR 0178), so it never reached the claim.
//
// The seam afterAnsweredResolution holds open, for 300 ms, the window between the caller reading the resolution and
// its own release of the claim. Three runs each way, with both gates on, since `thread.suspend` is a 🧵 built-in.
func TestAnAnsweredCallsTaskThatSuspendsLeavesTheStoreRunning(t *testing.T) {
	b, err := os.ReadFile("testdata/answered-then-suspends.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	order, want := typedStreamRows(t, "answered-then-suspends")
	if len(order) != 2 || order[0] != "setup" || order[1] != "get" {
		t.Fatalf("answered-then-suspends.reading has rows %v, want [setup get]", order)
	}
	t.Setenv(asyncGateEnv, "1")
	t.Setenv(cmThreadsGateEnv, "1")
	call := func(t *testing.T, in *Instantiated, export string) {
		t.Helper()
		wantV, perr := strconv.ParseUint(want[export], 10, 32)
		if perr != nil {
			t.Fatalf("%s: reading %q is not a u32", export, want[export])
		}
		type out struct {
			res []canon.Value
			err error
		}
		ch := make(chan out, 1)
		go func() { r, e := in.CallValuesCtx(WithExclusiveCall(context.Background()), export); ch <- out{r, e} }()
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
	}
	run := func(t *testing.T) {
		t.Helper()
		for range 3 {
			in, err := Instantiate(b)
			if err != nil {
				t.Fatalf("instantiate: %v", err)
			}
			call(t, in, "setup")
			call(t, in, "get") // on the same instance: the store is still running
			in.Close()
		}
	}
	t.Run("unheld", run)
	window := func() { time.Sleep(300 * time.Millisecond) }
	afterAnsweredResolution.Store(&window)
	t.Cleanup(func() { afterAnsweredResolution.Store(nil) })
	t.Run("held", run)
}
