//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package interp

import (
	"encoding/binary"
	"testing"

	wasm "github.com/scttfrdmn/burroughs/internal/binary"
)

// reallocLowerSrc calls a canon lower twice. Each call's adapter takes a word from the guest's own cabi_realloc, a
// bump allocator over a private mutable global, writes a+2b into it, and returns the pointer, which the guest reads
// back. run returns both words and the distance between their pointers.
const reallocLowerSrc = `(module
	(import "env" "lower" (func $lower (param i32 i32) (result i32)))
	(memory (export "memory") 1)
	(global $bump (mut i32) (i32.const 1024))
	(func (export "cabi_realloc") (param i32 i32 i32 i32) (result i32)
		(global.get $bump)
		(global.set $bump (i32.add (global.get $bump) (local.get 3))))
	(func (export "run") (param $a i32) (param $b i32) (param $c i32) (param $d i32) (result i32 i32 i32)
		(local $p i32) (local $q i32)
		(local.set $p (call $lower (local.get $a) (local.get $b)))
		(local.set $q (call $lower (local.get $c) (local.get $d)))
		(i32.load (local.get $p))
		(i32.load (local.get $q))
		(i32.sub (local.get $q) (local.get $p))))`

// ADR 0208's realloc witness (C2 of #1933, #1940): a compiled instance calls a canon lower, and the lower's realloc
// re-enters that compiled instance on the agent's own stack. The adapter reads its two arguments from the stack the
// compiled call pushed them on, writes through the pointer the realloc returned, and the compiled caller reads the
// value back. The second call's pointer is 4 past the first's, so the realloc's write to its private global is the
// compiled instance's own, and the second realloc read it.
//
// NEUTERS, each run (2026-12-31, darwin/arm64):
//   - CallImport runs a host callee on a fresh stack of the same thread, so the adapter does not find the arguments
//     the compiled call pushed: "engine invariant broken: stack has 0 values, an instruction wanted 1";
//   - tierInit's decline of a core instance with a canon import restored: "the module was not compiled".
func TestACanonLowersReallocReentersTheCompiledInstanceThatCalledIt(t *testing.T) {
	t.Setenv("BURROUGHS_COMPILER", "1")
	realloc := &Extern{}
	calls := 0
	lower := CanonLowerExtern(ft([]wasm.ValType{wasm.I32, wasm.I32}, i32s), func(c *CanonCaller, args []Value) ([]Value, error) {
		calls++
		p, err := c.Realloc(0, 0, 4, 4)
		if err != nil {
			return nil, err
		}
		var w [4]byte
		binary.LittleEndian.PutUint32(w[:], uint32(args[0].Int32()+2*args[1].Int32()))
		if err := c.Write(uint64(p), w[:]); err != nil {
			return nil, err
		}
		return []Value{I32(int32(p))}, nil
	}, CanonOptions{Realloc: realloc})
	in := hostLink(t, reallocLowerSrc, wasm.Features{}, hostImports(map[string]Extern{"lower": lower}))
	if in.tier.ci == nil {
		t.Fatal("the module was not compiled, so this test would judge only the interpreter")
	}
	exp, ok := in.Export("cabi_realloc")
	if !ok {
		t.Fatal("the guest exports no cabi_realloc")
	}
	*realloc = exp

	out, err := in.Invoke("run", I32(3), I32(5), I32(11), I32(13))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if calls != 2 {
		t.Fatalf("the lower ran %d times, want 2", calls)
	}
	if got := [3]int32{out[0].Int32(), out[1].Int32(), out[2].Int32()}; got != [3]int32{13, 37, 4} {
		t.Errorf("run(3, 5, 11, 13) = %v, want [13 37 4]: each lowered word, then the distance between the "+
			"realloc's two pointers", got)
	}
}
