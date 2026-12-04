// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package burroughs_test

import (
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs"
	"github.com/scttfrdmn/burroughs/internal/text"
)

// The core Instance's lifecycle, ADR 0150 (#1477, #657 option A): Close, Fault, Stop and Resume.
//
// Every wait here is on a place, a global the guest sets, under lifecycleGuard. None is on a duration or a sampled
// gauge (grave #1360).

// lifecycleGuard bounds each wait in these witnesses: a harness hang guard, not a measurement.
const lifecycleGuard = 30 * time.Second

// spinWAT's `spin` sets `$started` and then counts in `$count` for ever. Its loop's back-edge is a safepoint (ADR
// 0059), which is where Stop parks it and Close ends it. `answer` is a call that returns.
const spinWAT = `(module
	(global $started (export "started") (mut i32) (i32.const 0))
	(global $count (export "count") (mut i32) (i32.const 0))
	(func (export "spin")
		(global.set $started (i32.const 1))
		(loop $l
			(global.set $count (i32.add (global.get $count) (i32.const 1)))
			(br $l)))
	(func (export "answer") (result i32) i32.const 42))`

func lifecycleInstance(t *testing.T) *burroughs.Instance {
	t.Helper()
	wasm, err := text.EncodeModule([]byte(spinWAT))
	if err != nil {
		t.Fatalf("assembling the fixture failed, so this test's subject was never reached: %v", err)
	}
	in, err := burroughs.Instantiate(wasm)
	if err != nil {
		t.Fatalf("Instantiate: %v", err)
	}
	return in
}

// inFlight is a Call running on its own goroutine. err is read only after done is closed.
type inFlight struct {
	done chan struct{}
	err  error
}

// startCall runs name on a goroutine of its own. Its cleanup closes the instance, which ends the call at its next
// safepoint, and waits for the goroutine, so no call outlives its test.
func startCall(t *testing.T, in *burroughs.Instance, name string) *inFlight {
	t.Helper()
	c := &inFlight{done: make(chan struct{})}
	go func() {
		defer close(c.done)
		_, c.err = in.Call(name)
	}()
	t.Cleanup(func() {
		_ = in.Close()
		select {
		case <-c.done:
		case <-time.After(lifecycleGuard):
			t.Errorf("the Call of %q had not returned %s after Close, so it outlives this test", name, lifecycleGuard)
		}
	})
	return c
}

// awaitGlobal reads the exported global name until until accepts its value, or lifecycleGuard passes. It returns the
// last value read and whether until accepted it.
func awaitGlobal(t *testing.T, in *burroughs.Instance, name string, until func(int32) bool) (int32, bool) {
	t.Helper()
	deadline := time.Now().Add(lifecycleGuard)
	for {
		v, err := in.Global(name)
		if err != nil {
			t.Fatalf("Global(%q): %v", name, err)
		}
		if until(v.Int32()) {
			return v.Int32(), true
		}
		if time.Now().After(deadline) {
			return v.Int32(), false
		}
		runtime.Gosched()
	}
}

func started(t *testing.T, in *burroughs.Instance) {
	t.Helper()
	if _, ok := awaitGlobal(t, in, "started", func(v int32) bool { return v == 1 }); !ok {
		t.Fatalf("the spinner never set $started within %s, so there is no Call in flight to act on", lifecycleGuard)
	}
}

// TestCloseEndsACallInFlightAndRefusesTheNext is contract §2 T-5.4 and §5 H-3 on the public surface: Close ends a
// Call that runs for ever, that Call returns ErrTerminated, and the instance refuses what comes after.
//
// ErrTerminated and not ErrClosed, for `interp.Instance.invokeIndex`'s reason: the Call ran and was ended, and an
// embedder told it never started would be told something false about guest state it may have changed.
//
// NEUTER, run: `Instance.Close` returns nil without forwarding to the engine. The hang guard fails with "Close did
// not end the Call in flight (T-5.4)", at this test's select on the Call's goroutine, and the cleanup reports the
// Call outliving the test.
func TestCloseEndsACallInFlightAndRefusesTheNext(t *testing.T) {
	in := lifecycleInstance(t)
	c := startCall(t, in, "spin")
	started(t, in)

	if err := in.Close(); err != nil {
		t.Fatalf("Close = %v, want nil: the spinner reaches a safepoint at every back-edge", err)
	}
	select {
	case <-c.done:
	case <-time.After(lifecycleGuard):
		t.Fatalf("Close did not end the Call in flight (T-5.4): it had not returned %s after Close did", lifecycleGuard)
	}
	if !errors.Is(c.err, burroughs.ErrTerminated) {
		t.Errorf("the Call in flight returned %v, want ErrTerminated", c.err)
	}
	if errors.Is(c.err, burroughs.ErrClosed) {
		t.Errorf("the Call in flight returned %v, which says it never started; it ran until Close ended it", c.err)
	}

	if _, err := in.Call("answer"); !errors.Is(err, burroughs.ErrClosed) {
		t.Errorf("a Call after Close returned %v, want ErrClosed", err)
	}
	if v, err := in.Global("started"); !errors.Is(err, burroughs.ErrClosed) {
		t.Errorf("Global after Close returned (%v, %v), want ErrClosed", v, err)
	}
	if err := in.Close(); err != nil {
		t.Errorf("a second Close returned %v, want nil", err)
	}
}

// TestStopHoldsACallAndResumeReleasesIt is contract §3 SP-1 on the public surface: Stop brings a Call in flight to a
// safepoint and holds it there, a second Stop is refused while the first is in effect, and Resume lets it go on.
//
// The held reading is two reads of `$count` after Stop returns nil. Once Stop returns nil no guest instruction runs
// until Resume, so the two are equal on a correct engine whatever the timing. The release is read as the counter
// moving past the held value.
//
// NEUTER, run, both ways:
//   - `Instance.Stop` returns nil without forwarding: the second Stop returns nil, so "want ErrStopInProgress" fails,
//     and in that run the counter also moved between the two reads.
//   - `Instance.Resume` does nothing: the hang guard fails with "Resume did not release the Call".
func TestStopHoldsACallAndResumeReleasesIt(t *testing.T) {
	in := lifecycleInstance(t)
	startCall(t, in, "spin")
	started(t, in)

	if err := in.Stop(lifecycleGuard); err != nil {
		t.Fatalf("Stop = %v, want nil: the spinner reaches a safepoint at every back-edge", err)
	}
	held, err := in.Global("count")
	if err != nil {
		t.Fatalf("Global(count) while stopped: %v", err)
	}
	if err := in.Stop(lifecycleGuard); !errors.Is(err, burroughs.ErrStopInProgress) {
		t.Errorf("a second Stop while the first is in effect returned %v, want ErrStopInProgress", err)
	}
	if again, err := in.Global("count"); err != nil || again.Int32() != held.Int32() {
		t.Errorf("the counter read %d and then (%v, %v) while the instance was stopped, so Stop did not hold the Call",
			held.Int32(), again, err)
	}

	in.Resume()
	if v, ok := awaitGlobal(t, in, "count", func(v int32) bool { return v != held.Int32() }); !ok {
		t.Fatalf("Resume did not release the Call: the counter stayed at %d for %s", v, lifecycleGuard)
	}
}

// TestAnInstanceAnswersEveryMethodAfterClose is ADR 0069's obligation as a test: *"every public method that would
// touch guest state after it must say what it does"*. ADR 0150's after-Close table, one row per method.
//
// **The rows are checked against the type's method set**, read by reflection, so a method added to Instance later
// without a row here fails rather than going unasked.
//
// NEUTER, run: the engine's `Instance.Global` without its closed check. The Global row fails, reading the global's
// value from a closed instance.
func TestAnInstanceAnswersEveryMethodAfterClose(t *testing.T) {
	in := lifecycleInstance(t)
	exports := in.Exports()
	if d := in.Decline(); d != nil {
		t.Fatalf("the fixture declined before Close: %v", d)
	}
	if d := in.Deferred(); d != nil {
		t.Fatalf("the fixture deferred before Close: %v", d)
	}
	if _, err := in.Call("answer"); err != nil {
		t.Fatalf("Call before Close: %v", err)
	}
	if err := in.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	closed := func(what string, err error) string {
		if !errors.Is(err, burroughs.ErrClosed) {
			return fmt.Sprintf("%s returned %v, want ErrClosed", what, err)
		}
		return ""
	}
	rows := map[string]func() string{
		"Call": func() string {
			_, err := in.Call("answer")
			return closed("Call", err)
		},
		"Global": func() string {
			v, err := in.Global("started")
			if err == nil {
				return fmt.Sprintf("Global returned %v and no error, so a closed instance's state reads as if it were live", v)
			}
			return closed("Global", err)
		},
		"Stop": func() string { return closed("Stop", in.Stop(lifecycleGuard)) },
		"Resume": func() string {
			in.Resume()
			_, err := in.Call("answer")
			return closed("a Call after Resume", err)
		},
		"Fault": func() string {
			if err := in.Fault(); err != nil {
				return fmt.Sprintf("Fault returned %v, want nil: no thread of a core Instance trapped", err)
			}
			return ""
		},
		"Close": func() string {
			if err := in.Close(); err != nil {
				return fmt.Sprintf("a second Close returned %v, want nil", err)
			}
			return ""
		},
		"Exports": func() string {
			if got := in.Exports(); !slices.Equal(got, exports) {
				return fmt.Sprintf("Exports returned %v, and %v before Close", got, exports)
			}
			return ""
		},
		"Decline": func() string {
			if d := in.Decline(); d != nil {
				return fmt.Sprintf("Decline returned %v, and nil before Close", d)
			}
			return ""
		},
		"Deferred": func() string {
			if d := in.Deferred(); d != nil {
				return fmt.Sprintf("Deferred returned %v, and nil before Close", d)
			}
			return ""
		},
	}

	typ := reflect.TypeFor[*burroughs.Instance]()
	if typ.NumMethod() < 9 {
		t.Fatalf("*Instance has %d exported methods; the reflection read is looking at almost nothing", typ.NumMethod())
	}
	for i := range typ.NumMethod() {
		name := typ.Method(i).Name
		check, ok := rows[name]
		if !ok {
			t.Errorf("*Instance.%s has no row, so what it does after Close is unasked (ADR 0069)", name)
			continue
		}
		if problem := check(); problem != "" {
			t.Errorf("after Close, %s", problem)
		}
		delete(rows, name)
	}
	for name := range rows {
		t.Errorf("a row asks after *Instance.%s, which the type no longer has", name)
	}
}
