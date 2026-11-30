// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"errors"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// ADR 0143's witnesses: a frame's control labels and numeric locals live on its stack, shared by every frame on it, and
// the frame owner gives them back when the frame ends. One witness for what that buys (a warm call allocates nothing)
// and two for what it must not cost (a frame's labels survive a re-entry on its own stack, and a tail chain holds one
// frame's labels).

// blockCallerSrc is a guest whose `run(n)` makes n calls to `$f`, and `$f` has one parameter and one local and opens
// four nested blocks and a loop before it returns: the shape of a Go function's entry, whose resume-point dispatch is
// a nest of blocks. `$f(x)` is x+3, so `run(n)` is 3n.
const blockCallerSrc = `(module
	(func $f (param $x i32) (result i32) (local $y i32)
		(block $a (result i32)
			(block $b (result i32)
				(block $c (result i32)
					(block $d (result i32)
						(loop $l
							(local.set $y (i32.add (local.get $y) (i32.const 1)))
							(br_if $l (i32.lt_u (local.get $y) (i32.const 2))))
						(i32.add (local.get $x) (local.get $y)))
					(br $b))
				(unreachable))
			(i32.const 1)
			(i32.add))
		(i32.const 0)
		(i32.add))
	(func (export "run") (param $n i32) (result i32) (local $acc i32)
		(block $out
			(loop $l
				(br_if $out (i32.eqz (local.get $n)))
				(local.set $acc (call $f (local.get $acc)))
				(local.set $n (i32.sub (local.get $n) (i32.const 1)))
				(br $l)))
		(local.get $acc)))`

// TestAWarmCallAllocatesNoLabelsOrLocals is ADR 0143's allocation witness: an `Invoke` that makes 1000 calls allocates
// no more than one that makes 10, so a warm call allocates nothing.
//
// On main before ADR 0143 the same guest read 100 allocations an `Invoke` at n=10 and 9010 at n=1000: nine a call, four
// in `newFrame`, four in the label slice's growth to five labels, and one in `enterFrame`'s `errors.As`. The per-`Invoke`
// remainder (the stack, its operand array, the boundary frame, the result slice, and the stores' first growth) is not
// this witness's subject, and is the same at both counts.
//
// The slack of 10 is for allocations the runtime makes on another goroutine during the measurement, which
// `AllocsPerRun` counts process-wide. Each of the three neuters recorded at its site adds at least 990.
func TestAWarmCallAllocatesNoLabelsOrLocals(t *testing.T) {
	in := hostLink(t, blockCallerSrc, binary.Features{}, nil)
	allocs := func(n int32) float64 {
		return testing.AllocsPerRun(20, func() {
			r, err := in.Invoke("run", I32(n))
			if err != nil || len(r) != 1 || r[0].Int32() != 3*n {
				t.Fatalf("run(%d) = %v, %v; want %d", n, r, err, 3*n)
			}
		})
	}
	few, many := allocs(10), allocs(1000)
	if many > few+10 {
		t.Fatalf("an Invoke making 1000 calls allocated %v objects and one making 10 allocated %v: "+
			"%.2f a call, where a warm call should allocate none (ADR 0143)", many, few, (many-few)/990)
	}
}

// reentrySrc is a guest that re-enters itself through a canon lower's realloc, on its own stack: `run(d)` calls `$nest`,
// and `$nest(d)` opens three labels and calls the host's `lower(d)`, whose adapter re-enters the guest twice through
// `cabi_realloc` while `$nest`'s labels are open:
//
//   - first with align 1, which opens five labels in `cabi_realloc` and traps inside them, and which the adapter
//     survives;
//   - then with align 4, which calls `$nest(d-1)`, so host → guest → host → guest nests d deep on the one stack.
//
// `lower(0)` answers 7 without re-entering. After each call returns, `$nest` leaves its labels by branches whose
// targets only the right labels give, and answers 10·v + 3, so `run(d)` is 7 followed by d+1 threes: every frame's
// branches landed where its own labels said, at every depth, after a trapped re-entry above it.
const reentrySrc = `(module
	(import "env" "lower" (func $lower (param i32) (result i32)))
	(memory (export "mem") 1)
	(func $nest (param $d i32) (result i32) (local $v i32)
		(block $a (result i32)
			(block $b (result i32)
				(loop $l
					(block $c
						(local.set $v (call $lower (local.get $d)))
						(br_if $c (i32.const 1))
						(unreachable))
					(br $b (i32.add (i32.mul (local.get $v) (i32.const 10)) (i32.const 1))))
				(unreachable))
			(i32.const 2)
			(i32.add)
			(br $a))
		(i32.const 0)
		(i32.add))
	(func (export "cabi_realloc") (param $p i32) (param $s i32) (param $align i32) (param $n i32) (result i32)
		(if (i32.eq (local.get $align) (i32.const 1))
			(then (block (block (loop (block (unreachable)))))))
		(call $nest (local.get $n)))
	(func (export "run") (param $d i32) (result i32)
		(block $outer (result i32)
			(block $inner (result i32)
				(call $nest (local.get $d))
				(br $outer))
			(unreachable))))`

// TestReentryOnOneStackKeepsEveryFramesLabels is ADR 0143's reentrancy witness. `CanonCaller.Realloc` is the one path by
// which host code re-enters the guest on the caller's stack (contract §5 H-2's carve-out), so it is the path on which a
// shared label stack and locals region could be corrupted by a frame above. Every depth survives a realloc that traps
// with five labels open, and every frame's branches then read its own labels.
//
// **It is the only instrument that sees a trapped frame's labels left behind.** With `enterFrame`'s truncation made
// conditional on a nil return (the neuter recorded there), the board and every gate lane stay green, because a trap is
// never caught and a caught exception's `cutLabels` drops whatever its callee left. Only a host that survives a guest's
// trap and returns to guest code on the same stack reads them, and `CanonCaller.Realloc` is that host.
func TestReentryOnOneStackKeepsEveryFramesLabels(t *testing.T) {
	realloc := &Extern{}
	traps := 0
	lower := CanonLowerExtern(
		ft([]binary.ValType{binary.I32}, []binary.ValType{binary.I32}),
		func(c *CanonCaller, args []Value) ([]Value, error) {
			d := args[0].Int32()
			if d == 0 {
				return []Value{I32(7)}, nil
			}
			_, err := c.Realloc(0, 0, 1, 0)
			var trap *Trap
			if !errors.As(err, &trap) || trap.Reason != "unreachable" {
				t.Errorf("the trapping re-entry at depth %d returned %v, want the unreachable trap", d, err)
			}
			traps++
			v, err := c.Realloc(0, 0, 4, uint32(d-1))
			if err != nil {
				return nil, err
			}
			return []Value{I32(int32(v))}, nil
		},
		CanonOptions{Realloc: realloc},
	)
	in := hostLink(t, reentrySrc, binary.Features{}, func(module, name string) (Extern, bool) {
		if module == "env" && name == "lower" {
			return lower, true
		}
		return Extern{}, false
	})
	exp, ok := in.Export("cabi_realloc")
	if !ok {
		t.Fatal("the guest exports no cabi_realloc")
	}
	*realloc = exp
	want := int32(7)
	for d := range int32(7) {
		want = want*10 + 3
		traps = 0
		r, err := in.Invoke("run", I32(d))
		if err != nil || len(r) != 1 || r[0].Int32() != want {
			t.Fatalf("run(%d) = %v, %v; want %d", d, r, err, want)
		}
		if traps != int(d) {
			t.Fatalf("run(%d) survived %d trapping re-entries, want %d", d, traps, d)
		}
	}
}

// tailChainSrc is a guest whose `count(n)` tail-calls itself n times from inside three labels, and answers 0.
const tailChainSrc = `(module
	(func $count (param $n i32) (result i32)
		(block $a (result i32)
			(block $b (result i32)
				(if (result i32) (local.get $n)
					(then (return_call $count (i32.sub (local.get $n) (i32.const 1))))
					(else (i32.const 0)))))))`

// TestATailChainHoldsOneFramesLabels is the tail-call half of ADR 0143: `enterFrame` gives the dying frame's labels back
// before the tail callee enters, so a chain of any length holds one frame's labels. A chain that kept them would still
// answer correctly, because each frame's labels start at its own base, and would hold a label stack as long as the
// chain: the suite's million-deep `return_call` vectors would each leave millions of labels, and no vector can see it.
func TestATailChainHoldsOneFramesLabels(t *testing.T) {
	in := hostLink(t, tailChainSrc, binary.Features{TailCall: true}, nil)
	fn, ok := in.mod.DefinedFunc(0)
	if !ok {
		t.Fatal("no function 0")
	}
	ftype, err := in.funcType(fn)
	if err != nil {
		t.Fatal(err)
	}
	st := &stack{t: &in.host}
	locals := newFrame(fn.TotalLocals()+uint64(len(ftype.Params)), ftype.Params, fn)
	locals.num[0] = 100_000
	if err := in.run(fn, locals, st, 1, 0); err != nil {
		t.Fatalf("count(100000): %v", err)
	}
	if len(st.num) != 1 || st.num[0] != 0 {
		t.Fatalf("count(100000) left %v, want [0]", st.num)
	}
	if len(st.ctrl) != 0 || cap(st.ctrl) > 8 {
		t.Fatalf("a 100000-call tail chain left the label stack at len %d cap %d, want len 0 and one frame's capacity",
			len(st.ctrl), cap(st.ctrl))
	}
}
