// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// TestACrossComponentResultThatDoesNotLiftLocksTheStore is ADR 0186's end-to-end witness, over cross-no-value.wasm: an
// async-typed sync lift's `char` result is a surrogate, which the model traps lifting (def:convert_i32_to_char), and
// wasmtime 49.0.3 traps, 10 of 10. The adapter's lift makes that trap, and the trap locks the store, so the caller's
// call ends with it. Main at 12d23ea9 resolved the caller RETURNED with nothing stored, and the row read 21, 3 of 3.
// Three runs, each on a fresh instance, since the lock is the store's.
func TestACrossComponentResultThatDoesNotLiftLocksTheStore(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	b, err := os.ReadFile("testdata/cross-no-value.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	order, want := typedStreamRows(t, "cross-no-value")
	if len(order) != 1 || !strings.HasPrefix(want["bad-char"], "trap") {
		t.Fatalf("cross-no-value.reading reads %v; want its one bad-char row, a trap", want)
	}
	for range 3 {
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
		go func() { r, e := in.CallValues("bad-char"); ch <- out{r, e} }()
		var o out
		select {
		case o = <-ch:
		case <-time.After(10 * time.Second): // a harness hang guard, not a measurement
			t.Fatalf("bad-char() did not return within 10s; the oracle reads %s", want["bad-char"])
		}
		var trap *interp.Trap
		if !errors.As(o.err, &trap) || !strings.Contains(trap.Reason, "char") || !errors.Is(o.err, ErrInstanceLocked) {
			t.Fatalf("bad-char() = %v, %v; want the lock over the callee's char trap (the oracle: %s)", o.res, o.err,
				want["bad-char"])
		}
	}
}

// TestACrossComponentCalleesDeclineLocksTheStore is ADR 0186's rule at its one site, `crossComponentResolve`, for a
// callee's failure: each lawful end resolves the caller with no value and leaves the store unlocked, and a decline or
// an engine error locks it, with the failure as its cause, and resolves nothing. The lawful ends are the census's
// three classes and the two ends the store has already given a reason for. No lane row or fixture reaches the decline
// rows today: the census found none, and the plan's witness, A5's caller-side load neutered, is measured in the ADR.
func TestACrossComponentCalleesDeclineLocksTheStore(t *testing.T) {
	lawful := []error{
		ErrCancelled,
		fmt.Errorf("%w: thread 1 ended at a safepoint after `Close`", interp.ErrTerminated),
		fmt.Errorf("%w: %q was not called (contract §5 H-3)", interp.ErrClosed, "cb"),
		errThreadKilled,
		&lockedError{trap: &interp.Trap{Reason: "unreachable"}},
	}
	locking := []error{
		fmt.Errorf("%w: a construct declined by name", ErrUnsupportedForm),
		errors.New(`interp: "async5" takes 5 arguments, got 1`),
	}
	for _, e := range lawful {
		lock := newStoreLock()
		var got []canon.Value
		crossComponentResolve(lock, func(v canon.Value) { got = append(got, v) }, nil, liftResult{}, e)
		if len(got) != 1 || !got[0].IsNoResolution() || lock.locked() != nil {
			t.Errorf("a lawful end %v resolved %v and left the lock %v; want one NoResolution, unlocked", e, got,
				lock.locked())
		}
	}
	for _, e := range locking {
		lock := newStoreLock()
		var got []canon.Value
		crossComponentResolve(lock, func(v canon.Value) { got = append(got, v) }, nil, liftResult{}, e)
		lerr := lock.locked()
		if len(got) != 0 || !errors.Is(lerr, ErrInstanceLocked) || !errors.Is(lerr, e) {
			t.Errorf("a failure %v resolved %v and set the lock %v; want nothing resolved and the store locked by it",
				e, got, lerr)
		}
	}
}
