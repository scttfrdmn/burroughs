//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package interp

import (
	"testing"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// The globals slice's witness (ADR 0204): a defined, unexported mutable global is the tier's own, and
// every reader sees one value because every call into the compiled instance runs on its tier. a's
// start function sets $g to 7 on the interpreter, before the tier copies it in; a's set and bump then
// write it on the tier, and b, an interpreted importer, reads and bumps it through its imports.
//
// NEUTER, run (2026-12-28, darwin/arm64): onTier reports false, so the interpreter runs a's callee
// inline for b's calls and reads its own copy of $g. b reads 7 after a.set(41) and bumps it to 8,
// and a, which never sees b's bump, reads 41: the two tiers keep two values.
func TestAPrivateGlobalHasOneValueAcrossTheTiers(t *testing.T) {
	t.Setenv("BURROUGHS_COMPILER", "1")
	a, trap, err := InstantiateLinked(tierModule(t, `(module
		(global $g (mut i64) (i64.const 0))
		(func $init (global.set $g (i64.const 7)))
		(start $init)
		(func (export "set") (param i64) (global.set $g (local.get 0)))
		(func (export "get") (result i64) (global.get $g))
		(func (export "bump") (result i64)
			(global.set $g (i64.add (global.get $g) (i64.const 1)))
			(global.get $g)))`), nil)
	if err != nil || trap != nil {
		t.Fatalf("a: %v, %v", trap, err)
	}
	if a.tier.ci == nil {
		t.Fatal("a was not compiled, so this test would judge only the interpreter")
	}
	t.Setenv("BURROUGHS_COMPILER", "0")
	b, trap, err := InstantiateLinked(tierModule(t, `(module
		(import "a" "get" (func $get (result i64)))
		(import "a" "bump" (func $bump (result i64)))
		(func (export "get") (result i64) (call $get))
		(func (export "bump") (result i64) (call $bump)))`),
		func(_, name string) (Extern, bool) { return a.Export(name) })
	if err != nil || trap != nil {
		t.Fatalf("b: %v, %v", trap, err)
	}
	if b.tier.ci != nil {
		t.Fatal("b was compiled, so its calls would not cross from the interpreter")
	}

	get := func(in *Instance, who string, want uint64) {
		t.Helper()
		out, err := in.Invoke("get")
		if err != nil || out[0].Bits != want {
			t.Errorf("%s.get = %v, %v; want %d", who, out, err, want)
		}
	}
	get(a, "a", 7) // the start function's value, which the tier copied in
	get(b, "b", 7)
	if _, err := a.Invoke("set", Value{Type: binary.I64, Bits: 41}); err != nil {
		t.Fatalf("a.set(41): %v", err)
	}
	get(b, "b after a.set(41)", 41)
	if out, err := b.Invoke("bump"); err != nil || out[0].Bits != 42 {
		t.Errorf("b.bump = %v, %v; want 42", out, err)
	}
	get(a, "a after b.bump", 42)
	if out, err := a.Invoke("bump"); err != nil || out[0].Bits != 43 {
		t.Errorf("a.bump = %v, %v; want 43", out, err)
	}
	get(b, "b after a.bump", 43)
}
