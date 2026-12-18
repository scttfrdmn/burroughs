// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// crossSpillReading is cross-spill.reading's rows, wasmtime 49.0.3's, 10 of 10 each.
func crossSpillReading(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile("testdata/cross-spill.reading")
	if err != nil {
		t.Fatalf("the committed reading is missing, so this witness has no oracle: %v", err)
	}
	rows := map[string]string{}
	for _, ln := range strings.Split(string(raw), "\n") {
		if ln == "" || strings.HasPrefix(ln, "#") {
			continue
		}
		export, reading, ok := strings.Cut(ln, ": ")
		if !ok {
			t.Fatalf("cross-spill.reading: row %q has no `: `", ln)
		}
		rows[export] = reading
	}
	if len(rows) != 8 {
		t.Fatalf("cross-spill.reading has %d rows, want 8", len(rows))
	}
	return rows
}

// runCrossSpillRows asks each export of cross-spill.wasm on a fresh instance, since a trap locks its store, and holds
// the answer to the oracle's: the u32 it reads, or a trap, whose text is the engine's own and must name want.
// sync17 and async17 are called with 1..17, as the reading's were.
func runCrossSpillRows(t *testing.T, exports []string, trapWant string) {
	t.Helper()
	t.Setenv(asyncGateEnv, "1")
	b, err := os.ReadFile("testdata/cross-spill.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	reading := crossSpillReading(t)
	var seventeen []canon.Value
	for i := range 17 {
		seventeen = append(seventeen, canon.U32(uint32(i+1)))
	}
	for _, export := range exports {
		want, ok := reading[export]
		if !ok {
			t.Fatalf("cross-spill.reading has no row for %s", export)
		}
		t.Run(export, func(t *testing.T) {
			in, err := InstantiateWithHost(b, NewHost(nil, nil, nil))
			if err != nil {
				t.Fatalf("instantiate: %v", err)
			}
			t.Cleanup(in.Close)
			var args []canon.Value
			if export == "sync17" || export == "async17" {
				args = seventeen
			}
			type out struct {
				res []canon.Value
				err error
			}
			ch := make(chan out, 1)
			go func() { r, e := in.CallValues(export, args...); ch <- out{r, e} }()
			var o out
			select {
			case o = <-ch:
			case <-time.After(10 * time.Second): // a harness hang guard, not a measurement
				t.Fatalf("%s() did not return within 10s; the oracle reads %s", export, want)
			}
			if strings.HasPrefix(want, "trap") {
				var trap *interp.Trap
				if !errors.As(o.err, &trap) || !strings.Contains(o.err.Error(), trapWant) {
					t.Fatalf("%s() = %v, %v; want a trap naming %q (the oracle: %s)", export, o.res, o.err, trapWant, want)
				}
				return
			}
			n, perr := strconv.ParseUint(want, 10, 32)
			if perr != nil {
				t.Fatalf("%s: reading %q is neither a trap nor a u32", export, want)
			}
			if o.err != nil {
				t.Fatalf("%s(): %v; the oracle reads %d", export, o.err, n)
			}
			if len(o.res) != 1 {
				t.Fatalf("%s() = %v; the oracle reads %d", export, o.res, n)
			}
			if v, ok := o.res[0].U32(); !ok || uint64(v) != n {
				t.Fatalf("%s() = %v; the oracle reads %d", export, o.res, n)
			}
		})
	}
}

// TestACrossComponentCallPastSixteenFlatParametersLowersThemIntoTheCallee is #1701's witness that each side of a
// call spills at its own limit (def:flatten_functype): a lower past MAX_FLAT_ASYNC_PARAMS (async) or MAX_FLAT_PARAMS
// (sync) passes a pointer to its list, which is loaded from the caller's memory, and a lift past MAX_FLAT_PARAMS takes
// a pointer to the list stored through its own realloc. `call-async5-a` spills on the caller's side only, and sync17
// and async17 are host calls, whose list the host stores (lowerFlatArgsWith). Every answer is wasmtime 49.0.3's.
//
// **It checks every answer's value, which the suite's rows of the same shape do not**: an async callee's failure that
// is no trap resolved its caller RETURNED with no value until ADR 0186 (#1717), so a row asserting only the status
// passed. In three of the neuters below, an async/cross-abi-calls.wast row with an async callee passed while this
// witness read 0. Since ADR 0186 such a failure locks the store, and each of those rows fails on the lane too.
//
// Neutered, run, at each site's NEUTER comment: the async arms' caller-side load (call-async5-a ends with the lock
// over the callee's arity error, and the call-*17-a rows trap one word short); asyncCrossArgs.forCallee's lift
// (call-sync17-a fails the core arity and call-async17-a ends with the lock over it); the sync adapter's load
// (call-sync17-s traps one word short); lowerFlatArgsWith's spill (four rows fail the core arity and call-async17-a
// ends with the lock over it); lowerPending's spill arm (five rows read 0, a zeroed list).
func TestACrossComponentCallPastSixteenFlatParametersLowersThemIntoTheCallee(t *testing.T) {
	runCrossSpillRows(t, []string{"call-sync17-s", "call-sync17-a", "call-async17-a", "call-async5-a", "sync17", "async17"}, "")
}

// TestATaskReturnPastSixteenFlatValuesLoadsItsResult is #1701's witness for task.return's spilled result
// (def:canon_task_return lifts with MAX_FLAT_PARAMS): ret17's one core word is a pointer to a 17-field tuple in its
// memory, which its caller reads back whole, and ret17-bad's misaligned one traps, as wasmtime 49.0.3's does
// ("return pointer not aligned").
//
// Neutered, run: taskReturn never spilling, and call-ret17-a traps at the tuple's field "1", *"task.return for a u32
// value has 0 flat value(s) left"*, and ret17-bad traps the same way rather than at the alignment.
func TestATaskReturnPastSixteenFlatValuesLoadsItsResult(t *testing.T) {
	runCrossSpillRows(t, []string{"call-ret17-a", "ret17-bad"}, "unaligned pointer")
}
