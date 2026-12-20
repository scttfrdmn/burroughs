// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestAnAsyncTypedSyncLiftHoldsItsInstanceExclusively is ADR 0184's witness (#1724): an async-typed sync lift holds
// its instance's exclusive hold while it is suspended (def:Task.needs_exclusive), so a second async-typed call into the
// instance waits to enter and its lower answers STARTING (resumed). The waiting call enters when the holder's implicit
// Thread exits (after), and a cancel ends its wait before it starts (cancelled). A callback task waiting behind the
// hold, with nothing to resume the holder, is deadlocked, and an exclusive call traps (stuck, ADR 0178). Every row of
// sync-lift-exclusive.reading is wasmtime 49.0.3's, 5 of 5. The 🧵 gate on, as the fixture's built-ins need it.
//
// A sync-typed function takes no hold, and async-sync-lift's kick witnesses it: a sync-typed call into an instance
// whose async-typed callee is suspended enters at once (TestAnAsyncLowersSyncCalleeThatSuspendsIsNotJudged).
func TestAnAsyncTypedSyncLiftHoldsItsInstanceExclusively(t *testing.T) {
	b, err := os.ReadFile("testdata/sync-lift-exclusive.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	order, want := typedStreamRows(t, "sync-lift-exclusive")
	if len(order) != 4 {
		t.Fatalf("sync-lift-exclusive.reading has %d rows, want 4", len(order))
	}
	for _, export := range order {
		t.Run(export, func(t *testing.T) {
			t.Setenv(asyncGateEnv, "1")
			t.Setenv(cmThreadsGateEnv, "1")
			if trap, ok := strings.CutPrefix(want[export], "trap: "); ok {
				// wast's call_async, which Burroughs' exclusive call is (ADR 0180), under a hang guard, since a store
				// the judgement cannot see as deadlocked hangs.
				in, err := Instantiate(b)
				if err != nil {
					t.Fatalf("instantiate: %v", err)
				}
				t.Cleanup(in.Close)
				done := make(chan error, 1)
				go func() {
					_, err := in.CallValuesCtx(WithExclusiveCall(context.Background()), export)
					done <- err
				}()
				select {
				case err := <-done:
					if err == nil || !strings.Contains(err.Error(), trap) {
						t.Fatalf("%s(): %v; the oracle traps %q", export, err, trap)
					}
				case <-time.After(10 * time.Second):
					t.Fatalf("%s() did not return within 10s; the oracle traps %q", export, trap)
				}
				return
			}
			wantV, perr := strconv.ParseUint(want[export], 10, 32)
			if perr != nil {
				t.Fatalf("%s: reading %q is not a u32", export, want[export])
			}
			res, err := runTypedStreamRow(t, b, export)
			if err != nil {
				t.Fatalf("%s(): %v; the oracle reads %d", export, err, wantV)
			}
			if v, ok := res[0].U32(); !ok || uint64(v) != wantV {
				t.Fatalf("%s() = %v; the oracle reads %d", export, res, wantV)
			}
		})
	}
}

// TestCloseEndsAnEntryWaitingForTheExclusiveHold is the Close witness for ADR 0184's wait: sync-lift-exclusive's
// resumed row leaves inner suspended, holding its instance's exclusive hold, and kick waiting to enter behind it, each
// on its lower's goroutine with its call in flight. Close must end both. inner's is the parked Thread Close kills
// (killParked). kick has no Thread yet: inner's exit releases the hold, and kick, admitted, finds Close's stop at the
// run slot (ADR 0139). The seam afterSyncLiftReturn counts the goroutines' calls as they return.
func TestCloseEndsAnEntryWaitingForTheExclusiveHold(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	t.Setenv(cmThreadsGateEnv, "1")
	b, err := os.ReadFile("testdata/sync-lift-exclusive.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	_, want := typedStreamRows(t, "sync-lift-exclusive")
	var returned atomic.Int32
	both := make(chan struct{})
	// **A return before Close records every goroutine** (#1797), so a failure names the callee that returned and where
	// the other waits. Once: the first early return is the one the assertion below reads.
	var closing atomic.Bool
	var early atomic.Pointer[string]
	hook := func() {
		if !closing.Load() {
			s := goroutineStacks()
			early.CompareAndSwap(nil, &s)
		}
		if returned.Add(1) == 2 {
			close(both)
		}
	}
	afterSyncLiftReturn.Store(&hook)
	t.Cleanup(func() { afterSyncLiftReturn.Store(nil) })
	in, err := Instantiate(b)
	if err != nil {
		t.Fatalf("instantiate: %v", err)
	}
	type out struct {
		v   uint32
		err error
	}
	ch := make(chan out, 1)
	go func() {
		r, e := in.CallValues("resumed")
		var v uint32
		if e == nil {
			v, _ = r[0].U32()
		}
		ch <- out{v, e}
	}()
	select {
	case o := <-ch:
		if o.err != nil || strconv.FormatUint(uint64(o.v), 10) != want["resumed"] {
			t.Fatalf("resumed() = %d, %v; the oracle reads %s", o.v, o.err, want["resumed"])
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("resumed() did not return within 10s; the oracle reads %s", want["resumed"])
	}
	// Asserted, because a Close that had nothing to end would pass for the wrong reason.
	if n := returned.Load(); n != 0 {
		stacks := "(none recorded)"
		if s := early.Load(); s != nil {
			stacks = *s
		}
		in.Close()
		t.Fatalf("%d of the two callees' calls returned before Close: they are not the suspended holder and its waiter. "+
			"Every goroutine at the first return:\n%s", n, stacks)
	}
	closing.Store(true)
	in.Close()
	select {
	case <-both:
	case <-time.After(5 * time.Second):
		t.Fatalf("Close returned and %d of the two callees' goroutines had returned from their calls within 5s",
			returned.Load())
	}
}

// TestAWaitToEnterEndsAtItsCallsContext is the context's end of ADR 0184's wait: after sync-lift-exclusive's resumed
// row leaves inner suspended, holding its instance's exclusive hold, an embedder's call of $B.late, async-typed and
// sync-lifted, waits to enter behind it. Nothing will resume inner, so only the call's context ends the wait, and the
// call returns ErrCancelled. Burroughs-only: the wait's context is the embedder API's, which wasmtime has no reading of.
//
// NEUTER, run: the wait with no abort case, and the call does not return within the hang guard.
func TestAWaitToEnterEndsAtItsCallsContext(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	t.Setenv(cmThreadsGateEnv, "1")
	b, err := os.ReadFile("testdata/sync-lift-exclusive.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	_, want := typedStreamRows(t, "sync-lift-exclusive")
	in, err := Instantiate(b)
	if err != nil {
		t.Fatalf("instantiate: %v", err)
	}
	t.Cleanup(in.Close)
	if o := outcomeWithin(t, awaitCall(in, "resumed"), "resumed"); o.err != nil {
		t.Fatalf("resumed(): %v; the oracle reads %s", o.err, want["resumed"])
	} else if v, ok := o.res[0].U32(); !ok || strconv.FormatUint(uint64(v), 10) != want["resumed"] {
		t.Fatalf("resumed() = %v; the oracle reads %s", o.res, want["resumed"])
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	done := make(chan callOutcome, 1)
	go func() { r, e := in.CallValuesCtx(ctx, "late"); done <- callOutcome{r, e} }()
	if o := outcomeWithin(t, done, "late"); !errors.Is(o.err, ErrCancelled) {
		t.Fatalf("late() = %v, %v behind a suspended holder; want ErrCancelled at its context's end", o.res, o.err)
	}
}

// TestAnEmbeddersWaitToEnterIsJudgedADeadlock is the deadlock scan's count of an embedder's waiting call (ADR 0184):
// after sync-lift-exclusive's resumed row leaves inner suspended, holding its instance's exclusive hold, an embedder's
// exclusive call of $B.late waits to enter behind it. Nothing will resume inner, so the store is at rest with the call
// in progress, and the call traps "deadlock detected", as wast's does. The reading is the sequence named in
// sync-lift-exclusive.reading, 3 of 3.
func TestAnEmbeddersWaitToEnterIsJudgedADeadlock(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	t.Setenv(cmThreadsGateEnv, "1")
	b, err := os.ReadFile("testdata/sync-lift-exclusive.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	_, want := typedStreamRows(t, "sync-lift-exclusive")
	in, err := Instantiate(b)
	if err != nil {
		t.Fatalf("instantiate: %v", err)
	}
	t.Cleanup(in.Close)
	if o := outcomeWithin(t, awaitCall(in, "resumed"), "resumed"); o.err != nil {
		t.Fatalf("resumed(): %v; the oracle reads %s", o.err, want["resumed"])
	} else if v, ok := o.res[0].U32(); !ok || strconv.FormatUint(uint64(v), 10) != want["resumed"] {
		t.Fatalf("resumed() = %v; the oracle reads %s", o.res, want["resumed"])
	}
	done := make(chan callOutcome, 1)
	go func() {
		r, e := in.CallValuesCtx(WithExclusiveCall(context.Background()), "late")
		done <- callOutcome{r, e}
	}()
	if o := outcomeWithin(t, done, "late"); o.err == nil || !strings.Contains(o.err.Error(), errDeadlock) {
		t.Fatalf("late() = %v, %v behind a suspended holder; the oracle traps %q", o.res, o.err, errDeadlock)
	}
}
