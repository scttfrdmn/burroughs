// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// xcHandlesReading is the committed reading file for the cross-component handle fixtures (#1281).
const xcHandlesReading = "testdata/xc-handles.reading"

// runXCWasi runs a WASI 0.2 fixture's `wasi:cli/run` and renders what it wrote as the reading file spells it:
// `out=<stdout> err=<stderr>`, newlines as `|`.
func runXCWasi(t *testing.T, name string) (string, error) {
	t.Helper()
	wasm, err := os.ReadFile("testdata/" + name + ".wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	var out, errOut strings.Builder
	in, err := InstantiateWithHost(wasm, NewHost(&out, &errOut, nil))
	if err != nil {
		t.Fatalf("%s: instantiate: %v", name, err)
	}
	defer in.Close()
	cerr := in.Call("wasi:cli/run@0.2.3")
	bar := func(s string) string { return strings.ReplaceAll(s, "\n", "|") }
	return "out=" + bar(out.String()) + " err=" + bar(errOut.String()), cerr
}

// TestACrossComponentOwnMovesBetweenTables is #1281's witness. An own<output-stream> crossing a sync
// cross-component call moves out of the sender's handle table and into the receiver's, as def:lift_own and
// def:add_own do, so the receiver writes through the handle it was sent rather than through whatever its own
// table holds at the sender's index. Each fixture arranges that collision: the receiver's table already holds a
// different live handle at that index.
//
// The readings are wasmtime 49.0.3's, 10 of 10 (`xc-handles.reading`). Burroughs at 2c4371d passed the index:
// xc-own-param read `out=1 1 1| err=child|`, the child writing to its own stderr handle and then dropping it,
// and xc-own-result wrote "parent" to the parent's own stderr handle and trapped at its last drop.
//
// NEUTER, run: pass `args` and `res.flat` through in bindCrossComponent's sync arm in place of moveParams and
// moveResult, and both fixtures read as at 2c4371d.
func TestACrossComponentOwnMovesBetweenTables(t *testing.T) {
	for _, name := range []string{"xc-own-param", "xc-own-result"} {
		want := readingLine(t, xcHandlesReading, name+", wasmtime 49.0.3, 10 of 10")
		for i := range 10 {
			got, err := runXCWasi(t, name)
			if err != nil {
				t.Fatalf("%s run %d: %v (printed %q)", name, i, err, got)
			}
			if got != want {
				t.Fatalf("%s run %d printed %q, want wasmtime's %q: the receiver used the handle its own "+
					"table holds at the sender's index (#1281)", name, i, got, want)
			}
		}
	}
}

// TestACrossComponentEndMovesBetweenTables is ADR 0187's witness over #1281's three end fixtures: a stream end
// crossing a sync call and an async one, and a future end crossing a sync call, each to a sibling whose table holds a
// different live end at the same index. Each end moves out of the sender's async table and into the receiver's
// (def:lift_async_value, then def:lower_async_value), and each fixture reads wasmtime 49.0.3's 1010301, 10 of 10
// (`xc-handles.reading`). From #1281 until ADR 0187 each call was refused by name.
//
// NEUTER, run: have crossHandlesOf plan no end, so the index crosses as itself, and each reads 2c4371d's 1010199.
func TestACrossComponentEndMovesBetweenTables(t *testing.T) {
	t.Setenv(asyncGateEnv, "") // the default, which is on
	for _, name := range []string{"xc-stream-param", "xc-future-param", "xc-stream-async-param"} {
		want := readingLine(t, xcHandlesReading, name+", wasmtime 49.0.3, 10 of 10")
		wasm, err := os.ReadFile("testdata/" + name + ".wasm")
		if err != nil {
			t.Fatalf("the committed fixture is missing: %v", err)
		}
		for i := range 10 {
			in, err := Instantiate(wasm)
			if err != nil {
				t.Fatalf("%s: instantiate: %v", name, err)
			}
			res, err := in.CallValues("run")
			in.Close()
			if got := readingOf(res, err); got != want {
				t.Errorf("%s run %d read %s, want wasmtime's %s: the receiver used the end its own table holds at "+
					"the sender's index, or the call was refused", name, i, got, want)
				break // the next fixture still runs, so a neuter shows every fixture's reading at once
			}
		}
	}
}

// TestACrossComponentHandleThatDoesNotMoveIsRefusedByName is #1281's refusal witness. A borrow crossing a
// cross-component call is not moved between the two tables (cross_handles.go says why), so the call that would
// cross it is refused by name rather than handing the receiver the sender's index. On wasmtime 49.0.3 it runs
// (`xc-handles.reading`); at 2c4371d it ran with the receiver writing through its own handle, which is the reading a
// refusal replaces. The stream and future fixtures this witness read until ADR 0187 move now
// (TestACrossComponentEndMovesBetweenTables).
//
// NEUTER, run: have crossHandlesOf return an empty plan, and the call succeeds with 2c4371d's reading (the child's
// "child" on stderr).
func TestACrossComponentHandleThatDoesNotMoveIsRefusedByName(t *testing.T) {
	t.Setenv(asyncGateEnv, "") // the default, which is on
	// Each case reports and the next still runs, so a neuter shows every fixture's reading at once.
	check := func(name, kind, ran string, err error) {
		t.Helper()
		if err == nil {
			t.Errorf("%s ran and read %s; want the cross-component call refused by name (#1281)", name, ran)
			return
		}
		if !errors.Is(err, ErrUnsupportedForm) || !strings.Contains(err.Error(), "#1281") ||
			!strings.Contains(err.Error(), "carries "+kind) {
			t.Errorf("%s: %v; want ErrUnsupportedForm naming %s and #1281", name, err, kind)
		}
	}

	got, err := runXCWasi(t, "xc-borrow-param")
	check("xc-borrow-param", "borrow", got, err)
	if err != nil && strings.Contains(got, "child") {
		t.Errorf("xc-borrow-param printed %q before the refusal; the child must not run", got)
	}
}

// TestCrossHandlesOfMovesATopLevelHostOwnOrNumberEnd is the plan's predicate over hand-built signatures: a top-level
// own of a host resource is planned at its flat word, and so is a top-level stream or future whose element is none
// or a number (ADR 0187). Every other handle, wherever it sits, is refused by name, and a stream of a non-number
// element names #1747.
func TestCrossHandlesOfMovesATopLevelHostOwnOrNumberEnd(t *testing.T) {
	const hostRef, guestRef = 7, 8
	callee := func(sig *FuncType) *compFunc {
		return &compFunc{sig: sig, resAt: func(i uint32) *hostResource {
			if i == hostRef {
				return outputStreamResource
			}
			return nil
		}}
	}
	own := ValType{Kind: VOwn, Ref: hostRef}
	u32 := ValType{Kind: VU32}
	str := ValType{Kind: VString}

	plan, err := crossHandlesOf(callee(&FuncType{
		Params: []NamedVal{{Name: "a", Type: str}, {Name: "b", Type: own}, {Name: "c", Type: u32}, {Name: "d", Type: own}},
		Result: &own,
	}))
	if err != nil {
		t.Fatalf("a top-level host own was refused: %v", err)
	}
	if len(plan.params) != 2 || plan.params[0].word != 2 || plan.params[1].word != 4 || plan.result != outputStreamResource {
		t.Fatalf("plan = %+v; want owns at flat words 2 and 4 and an own result", plan)
	}
	if plan, err = crossHandlesOf(callee(&FuncType{Params: []NamedVal{{Name: "a", Type: u32}}, Result: &str})); err != nil ||
		plan.moves() {
		t.Fatalf("a signature with no handle planned %+v, %v; want nothing", plan, err)
	}
	stream, future := ValType{Kind: VStream, Elem: &u32}, ValType{Kind: VFuture}
	plan, err = crossHandlesOf(callee(&FuncType{
		Params: []NamedVal{{Name: "a", Type: str}, {Name: "b", Type: stream}, {Name: "c", Type: future}},
		Result: &stream,
	}))
	if err != nil {
		t.Fatalf("a top-level stream<u32> or future was refused: %v", err)
	}
	if len(plan.ends) != 2 || plan.ends[0].word != 2 || plan.ends[0].kind != VStream || plan.ends[1].word != 3 ||
		plan.ends[1].kind != VFuture || plan.resultEnd == nil || plan.resultEnd.kind != VStream || !plan.movesEnds() {
		t.Fatalf("plan = %+v; want ends at flat words 2 (stream) and 3 (future) and a stream result", plan)
	}

	for _, c := range []struct {
		name string
		vt   ValType
		kind string
	}{
		{"borrow", ValType{Kind: VBorrow, Ref: hostRef}, "borrow"},
		{"stream<string>", ValType{Kind: VStream, Elem: &str}, "stream"},
		{"future<string>", ValType{Kind: VFuture, Elem: &str}, "future"},
		{"error-context", ValType{Kind: VErrorContext}, "error-context"},
		{"guest own", ValType{Kind: VOwn, Ref: guestRef}, "own"},
		{"own in a record", ValType{Kind: VRecord, Fields: []NamedVal{{Name: "x", Type: own}}}, "own"},
		{"stream in an option", ValType{Kind: VOption, Elem: &ValType{Kind: VStream}}, "stream"},
	} {
		for _, asResult := range []bool{false, true} {
			sig := &FuncType{Params: []NamedVal{{Name: "p", Type: c.vt}}}
			if asResult {
				vt := c.vt
				sig = &FuncType{Result: &vt}
			}
			_, err := crossHandlesOf(callee(sig))
			if err == nil || !errors.Is(err, ErrUnsupportedForm) || !strings.Contains(err.Error(), "carries "+c.kind) ||
				!strings.Contains(err.Error(), "#1281") {
				t.Errorf("%s (result %v): %v; want a refusal naming %s and #1281", c.name, asResult, err, c.kind)
			}
			if strings.Contains(c.name, "<string>") && (err == nil || !strings.Contains(err.Error(), "#1747")) {
				t.Errorf("%s (result %v): %v; want the non-number element's refusal, naming #1747", c.name, asResult, err)
			}
		}
	}
}
