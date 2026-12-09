// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"errors"
	"runtime"
	"strconv"
	"testing"
	"unsafe"
)

// contMade is a guest whose `f` runs `cont.new` n times and drops each, and whose `z` runs the same loop with the
// `cont.new` taken out, so the two differ by n continuations and nothing else.
func contMade(n int) string {
	loop := func(body string) string {
		return `(local $i i32) (loop $l ` + body + `
			(br_if $l (i32.lt_u (local.tee $i (i32.add (local.get $i) (i32.const 1))) (i32.const ` + strconv.Itoa(n) + `))))`
	}
	return `(module (type $f (func)) (type $k (cont $f)) (elem declare func $g) (func $g)
		(func (export "f") ` + loop(`(drop (cont.new $k (ref.func $g)))`) + `)
		(func (export "z") ` + loop(`(drop (ref.func $g))`) + `))`
}

// invokeCost is what one `Invoke` of name allocates, as a count from `testing.AllocsPerRun` and as bytes from the
// runtime's cumulative total over the same number of runs.
func invokeCost(t *testing.T, in *Instance, name string) (allocs, bytes float64) {
	t.Helper()
	const runs = 200
	run := func() {
		if _, err := in.Invoke(name); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	allocs = testing.AllocsPerRun(runs, run)
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	for range runs {
		run()
	}
	runtime.ReadMemStats(&m1)
	return allocs, float64(m1.TotalAlloc-m0.TotalAlloc) / runs
}

// TestAContinuationIsCreatedSmall is contract §7 S-1's first half (#1529): a continuation *"is created with an
// initial size"*, rather than pre-committing the worst case. `cont.new` makes one allocation, the continuation
// object, of at most `unsafe.Sizeof(contObj{})` × 9/8 bytes: Go's size classes waste at most an eighth in this range,
// so the bound is the type's, not a reading's. Every fiber array is nil until the continuation first runs (ADR 0164,
// *"S1 inherits"*), and TestAContinuationGrowsToTheRootStacksDepth is the half that grows them.
//
// **Read as a slope, so `Invoke`'s own allocations cancel:** a guest making 100 continuations against one making 1,
// over 99, and the same loop without its `cont.new` is read beside it, so a cost the loop pays is not charged to the
// instruction. The bound and its neuter were pre-registered on #1529 (comment 7535432603), after a scratch reading.
//
// NEUTER, run (2026-12-08, darwin/arm64): `contNew` pre-committing a record array of `callBudget` records. Each
// `cont.new` reads 2 allocations and 1,442,180 bytes, against a bound of 423, and both assertions fail.
func TestAContinuationIsCreatedSmall(t *testing.T) {
	one, hundred := contInst(t, contMade(1)), contInst(t, contMade(100))
	a1, b1 := invokeCost(t, one, "f")
	a100, b100 := invokeCost(t, hundred, "f")
	_, loop1 := invokeCost(t, one, "z")
	_, loop100 := invokeCost(t, hundred, "z")
	allocs := (a100 - a1) / 99
	bytes := ((b100 - b1) - (loop100 - loop1)) / 99
	bound := float64(unsafe.Sizeof(contObj{})) * 9 / 8
	t.Logf("cont.new: %.2f allocations and %.1f bytes each; contObj is %d bytes, so the bound is %.0f",
		allocs, bytes, unsafe.Sizeof(contObj{}), bound)
	if allocs != 1 {
		t.Errorf("cont.new makes %.2f allocations, want 1: the continuation object alone", allocs)
	}
	if bytes > bound {
		t.Errorf("cont.new allocates %.1f bytes, over the bound of %.0f: a continuation is not created small", bytes, bound)
	}
}

// contDepthSrc recurses `$rec` n levels below an export. `direct` calls it, `cont`
// resumes it as a fresh continuation, and `suspended` resumes `$recS`, which suspends at the bottom of the same
// recursion and is resumed from the handler, so its grown fiber is swapped out and back before it unwinds. Each
// answers n.
const contDepthSrc = `(module
	(type $f (func (param i32) (result i32))) (type $k (cont $f))
	(type $f0 (func (result i32))) (type $k0 (cont $f0))
	(tag $t)
	(elem declare func $rec $recS)
	(func $rec (param i32) (result i32)
		(if (result i32) (i32.eqz (local.get 0)) (then (i32.const 0))
			(else (i32.add (i32.const 1) (call $rec (i32.sub (local.get 0) (i32.const 1)))))))
	(func $recS (param i32) (result i32)
		(if (result i32) (i32.eqz (local.get 0)) (then (suspend $t) (i32.const 0))
			(else (i32.add (i32.const 1) (call $recS (i32.sub (local.get 0) (i32.const 1)))))))
	(func (export "direct") (param i32) (result i32) (call $rec (local.get 0)))
	(func (export "cont") (param i32) (result i32) (resume $k (local.get 0) (cont.new $k (ref.func $rec))))
	(func (export "suspended") (param i32) (result i32)
		(resume $k0 (block $h (result (ref $k0))
			(return (resume $k (on $t $h) (local.get 0) (cont.new $k (ref.func $recS)))))))
)`

// TestAContinuationGrowsToTheRootStacksDepth is contract §7 S-1's second half (#1529): a continuation *"grows via an
// engine hook — the `morestack` analog — rather than failing"*. Its records, operands and labels are its own fiber's
// arrays, which grow by doubling from nil (ADR 0162), so the deepest recursion a continuation runs is the deepest the
// root stack runs, and `callBudget` is what ends both.
//
// The deepest n that `direct` returns is found by bisection, and `cont` and `suspended` must return it and trap
// `call stack exhausted` at n + 1, as `direct` does. The forecast, pre-registered on #1529, was the equality. The
// figure is read: n is `callBudget` − 1. The export is depth 0, `$rec`'s frame at n = 0 is depth n + 1, and a call is
// refused when its caller is at depth `callBudget` (`call`'s and `resume`'s `depth >= callBudget`, read at the
// caller), so the deepest frame is at depth `callBudget`. The pre-registration placed the export at depth 1, and the
// reading corrected it; the equality it forecast does not depend on where the export sits.
//
// NEUTER, run (2026-12-08, darwin/arm64): `pushCall` refusing a record past 64 while a continuation runs, a
// fixed-size fiber. `direct` still reaches 9999, and `cont(9999)` and `suspended(9999)` trap `call stack exhausted`.
func TestAContinuationGrowsToTheRootStacksDepth(t *testing.T) {
	in := contInst(t, contDepthSrc)
	call := func(name string, n int) (int32, error) {
		out, err := in.Invoke(name, I32(int32(n)))
		if err != nil {
			return 0, err
		}
		return int32(out[0].Bits), nil
	}
	exhausted := func(err error) bool {
		var tr *Trap
		return errors.As(err, &tr) && tr.Reason == trapExhaustion.Reason
	}
	// hi is past any depth the budget admits, so the search's ceiling is never its answer.
	lo, hi := 0, 2*callBudget
	if _, err := call("direct", hi); !exhausted(err) {
		t.Fatalf("direct(%d): %v, want the exhaustion trap at twice the budget", hi, err)
	}
	for lo+1 < hi {
		mid := (lo + hi) / 2
		if _, err := call("direct", mid); err == nil {
			lo = mid
		} else if exhausted(err) {
			hi = mid
		} else {
			t.Fatalf("direct(%d): %v, want a return or the exhaustion trap", mid, err)
		}
	}
	n := lo
	t.Logf("the deepest recursion `direct` returns is n = %d, with callBudget %d", n, callBudget)
	if n != callBudget-1 {
		t.Errorf("direct reaches n = %d, want callBudget − 1 = %d: the root stack's depth is not the budget's",
			n, callBudget-1)
	}
	for _, name := range []string{"direct", "cont", "suspended"} {
		if got, err := call(name, n); err != nil || got != int32(n) {
			t.Errorf("%s(%d): %d, %v; want %d, the root stack's deepest return", name, n, got, err, n)
		}
		if _, err := call(name, n+1); !exhausted(err) {
			t.Errorf("%s(%d): %v, want the trap %q one level past the root stack's deepest", name, n+1, err,
				trapExhaustion.Reason)
		}
	}
}
