//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package interp

import (
	"strconv"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// tierAnswer is a call's answer as a row compares it: its first result, or its error's text.
func tierAnswer(in *Instance, name string, args ...Value) string {
	out, err := in.Invoke(name, args...)
	if err != nil {
		return "error: " + err.Error()
	}
	return strconv.FormatUint(out[0].Bits, 10)
}

// u32 is an i32 argument given by its unsigned value.
func u32(v uint32) Value { return Value{Type: binary.I32, Bits: uint64(v)} }

// The tables slice's witness (ADR 0204): a call_indirect on the tier calls what the interpreter calls
// and traps where it traps, with its text, in the reference's order of checks. dispatch calls slot i
// of a four-slot table as $t: slot 0 holds $inc, of $t; slot 1 holds $twin, of $u, a second type with
// $t's structure, which is the same type; slot 2 holds $zero, of another type; slot 3 is null; and 4
// is past the end. dispatchTwin calls slot 0 as $u.
//
// NEUTER, run (2026-12-28, darwin/arm64): typeIDs gives each type its own index as its ID, so $t and
// $u differ. dispatch(10, 1) and dispatchTwin(10, 0) then fail on the tier with "interp: engine
// invariant broken: compiled code trapped a call_indirect of table 0 element 1, which the interpreter
// resolves", where the interpreter answers 20 and 11.
func TestACallIndirectOnTheTierCallsAndTrapsAsTheInterpretersDoes(t *testing.T) {
	const src = `(module
		(type $t (func (param i32) (result i32)))
		(type $u (func (param i32) (result i32)))
		(type $v (func (result i32)))
		(table 4 funcref)
		(elem (i32.const 0) func $inc $twin $zero)
		(func $inc (type $t) (i32.add (local.get 0) (i32.const 1)))
		(func $twin (type $u) (i32.mul (local.get 0) (i32.const 2)))
		(func $zero (type $v) (i32.const 0))
		(func (export "dispatch") (param i32 i32) (result i32)
			(call_indirect (type $t) (local.get 0) (local.get 1)))
		(func (export "dispatchTwin") (param i32 i32) (result i32)
			(call_indirect (type $u) (local.get 0) (local.get 1))))`
	instance := func(tier string) *Instance {
		t.Helper()
		t.Setenv("BURROUGHS_COMPILER", tier)
		in, trap, err := InstantiateLinked(tierModule(t, src), nil)
		if err != nil || trap != nil {
			t.Fatalf("instantiate: %v, %v", trap, err)
		}
		if compiled := in.tier.ci != nil; compiled != (tier == "1") {
			t.Fatalf("with BURROUGHS_COMPILER=%s the module compiled: %v", tier, compiled)
		}
		return in
	}
	onTier, onInterp := instance("1"), instance("0")
	for _, c := range []struct {
		fn   string
		slot uint32
		want string // a prefix of the interpreter's answer, so a row cannot pass by both tiers failing alike
	}{
		{"dispatch", 0, "11"},
		{"dispatch", 1, "20"},
		{"dispatch", 2, "error: indirect call type mismatch"},
		{"dispatch", 3, "error: uninitialized element 3"},
		{"dispatch", 4, "error: undefined element 4"},
		{"dispatch", 0xffffffff, "error: undefined element 4294967295"},
		{"dispatchTwin", 0, "11"},
	} {
		tier, interp := tierAnswer(onTier, c.fn, I32(10), u32(c.slot)), tierAnswer(onInterp, c.fn, I32(10), u32(c.slot))
		if !strings.HasPrefix(interp, c.want) {
			t.Errorf("%s(10, %d) on the interpreter is %s, which this row does not test: want %s", c.fn, c.slot, interp, c.want)
		}
		if tier != interp {
			t.Errorf("%s(10, %d): the tier answers %s and the interpreter %s", c.fn, c.slot, tier, interp)
		}
	}
}

// The interpreter's call_indirect checks the call depth for a wasm callee and runs a host callee with
// no check at all, and the tier's does the same, from the bound each function's record holds (ADR
// 0204, the tables slice). down(n, s) recurses by direct call to depth n, where it calls slot s:
// slot 0 holds the host function, slot 1 a wasm function. At the deepest frame the budget allows, the
// wasm callee is exhausted and the host callee answers.
//
// NEUTER, run (2026-12-28, darwin/arm64): bindTables gives a host import the wasm callee's bound.
// "down(10000, 0): the tier answers error: call stack exhausted (trap) and the interpreter 5".
func TestACallIndirectToAHostFunctionIsUnboundedOnTheTierAsOnTheInterpreter(t *testing.T) {
	const src = `(module
		(import "h" "five" (func $five (result i32)))
		(type $r (func (result i32)))
		(table 2 funcref)
		(elem (i32.const 0) func $five $seven)
		(func $seven (type $r) (i32.const 7))
		(func $down (export "down") (param i32 i32) (result i32)
			(if (result i32) (i32.eqz (local.get 0))
				(then (call_indirect (type $r) (local.get 1)))
				(else (call $down (i32.sub (local.get 0) (i32.const 1)) (local.get 1))))))`
	instance := func(tier string) *Instance {
		t.Helper()
		t.Setenv("BURROUGHS_COMPILER", tier)
		in := hostLink(t, src, binary.Features{}, hostImports(map[string]Extern{
			"five": HostExtern(ft(nil, i32s), func(*Caller, []Value) ([]Value, error) {
				return []Value{I32(5)}, nil
			}),
		}))
		if compiled := in.tier.ci != nil; compiled != (tier == "1") {
			t.Fatalf("with BURROUGHS_COMPILER=%s the module compiled: %v", tier, compiled)
		}
		return in
	}
	onTier, onInterp := instance("1"), instance("0")
	for _, c := range []struct {
		n, slot uint32
		want    string
	}{
		{callBudget - 1, 1, "7"},
		{callBudget, 1, "error: call stack exhausted"},
		{callBudget, 0, "5"},
		{callBudget + 1, 0, "error: call stack exhausted"},
	} {
		tier, interp := tierAnswer(onTier, "down", u32(c.n), u32(c.slot)), tierAnswer(onInterp, "down", u32(c.n), u32(c.slot))
		if !strings.HasPrefix(interp, c.want) {
			t.Errorf("down(%d, %d) on the interpreter is %s, which this row does not test: want %s", c.n, c.slot, interp, c.want)
		}
		if tier != interp {
			t.Errorf("down(%d, %d): the tier answers %s and the interpreter %s", c.n, c.slot, tier, interp)
		}
	}
}
