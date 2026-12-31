//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package interp

import (
	"fmt"
	"testing"
)

// The threads slice's second witnesses at the interpreter's seam (ADR 0207, H3 of #1933). Each asserts that
// its instance is compiled, since a declined one runs on the interpreter and passes.

// tierSpawnSrc is a spawnable instance with a private mutable global, initialised to 7. Its entry first
// stores the global as it finds it, then sets it to its argument and meets every other agent at a
// rendezvous, so that every agent has set the global before any reads it back. It then stores what it
// reads. An agent's two slots are 24 and 8 bytes past 4×arg.
const tierSpawnSrc = `(module
  (memory (export "mem") 1 1 shared)
  (global $g (mut i32) (i32.const 7))
  (func (export "entry") (param $arg i32)
    (i32.atomic.store (i32.add (i32.const 24) (i32.shl (local.get $arg) (i32.const 2))) (global.get $g))
    (global.set $g (local.get $arg))
    (drop (i32.atomic.rmw.add (i32.const 0) (i32.const 1)))
    (block $met (loop $spin
      (br_if $met (i32.ge_u (i32.atomic.load (i32.const 0)) (i32.const 2)))
      (br $spin)))
    (i32.atomic.store (i32.add (i32.const 8) (i32.shl (local.get $arg) (i32.const 2))) (global.get $g)))
  (func (export "get") (result i32) (global.get $g))
  (func (export "set") (param i32) (global.set $g (local.get 0)))
  (func (export "first") (param i32) (result i32)
    (i32.atomic.load (i32.add (i32.const 24) (i32.shl (local.get 0) (i32.const 2)))))
  (func (export "slot") (param i32) (result i32)
    (i32.atomic.load (i32.add (i32.const 8) (i32.shl (local.get 0) (i32.const 2))))))`

// Two agents spawned on one compiled instance each keep their own global 0, each finds it freshly
// initialised rather than holding the spawner's value, and the instance's own global is unchanged (ADR
// 0207, choice 4; T-6, ADR 0089). Both agents set the global before either reads it back, so one context
// shared between them would give one of them the other's value.
//
// NEUTER, run (2026-12-31, darwin/arm64): runTier's choice of context disabled, so every call runs in the
// instance's context. The test fails four ways: `agent 1 found global 0 as 2, want its initialiser's 7`,
// `agent 2 found global 0 as 99`, `agent 2 read global 0 as 1, want 2: the agents shared one context`, and
// `the instance's global 0 reads 1 after its agents ran, want the 99 it was set to`. Which agent wrote last
// is scheduling, so which of the agents' rows fail can vary between runs.
func TestTwoAgentsSpawnedOnACompiledInstanceKeepTheirOwnGlobalZero(t *testing.T) {
	t.Setenv("BURROUGHS_COMPILER", "1")
	in, trap, err := InstantiateLinked(tierModule(t, tierSpawnSrc), nil)
	if err != nil || trap != nil {
		t.Fatalf("instantiate: %v, %v", trap, err)
	}
	if in.tier.ci == nil {
		t.Fatal("the tier declined the module, so this would judge the interpreter's T-6")
	}
	if _, err := in.Invoke("set", I32(99)); err != nil {
		t.Fatalf("set: %v", err)
	}
	var tids []ThreadID
	for _, arg := range []int32{1, 2} {
		tid, err := in.Spawn(0, arg, 0)
		if err != nil {
			t.Fatalf("spawn %d: %v", arg, err)
		}
		tids = append(tids, tid)
	}
	for _, tid := range tids {
		if err := in.Join(tid); err != nil {
			t.Fatalf("join %v: %v", tid, err)
		}
	}
	for _, arg := range []int32{1, 2} {
		if got := call1(t, in, "first", I32(arg)); got != 7 {
			t.Errorf("agent %d found global 0 as %d, want its initialiser's 7", arg, got)
		}
		if got := call1(t, in, "slot", I32(arg)); got != arg {
			t.Errorf("agent %d read global 0 as %d, want %d: the agents shared one context", arg, got, arg)
		}
	}
	if got := call1(t, in, "get"); got != 99 {
		t.Errorf("the instance's global 0 reads %d after its agents ran, want the 99 it was set to", got)
	}
}

// tierTearIters is how many write/read rounds each of the numeric tear control's agents runs on the tier.
// The interpreter's tearAgentIters ran out before the other agent started, compiled (#1923), so the tier's
// count is a hundred times it.
const tierTearIters = 100 * tearAgentIters

// The numeric tear control run on the tier (#1925, ADR 0207 choice 6): two agents that invoke one unshared
// compiled instance from the embedder share its module context, and its i64 global is read and written
// with plain, aligned 8-byte accesses. The writer stores only 0 and -1, so a read of anything else is a
// value no agent wrote. The overlap is asserted, as the interpreter's control asserts it, because no
// overlap would pass every read.
//
// NEUTER, run (2026-12-31, darwin/arm64): the module's instance built with BURROUGHS_COMPILER=0, and the
// test fails with `the tier declined the tear control's module, so this would judge the interpreter's
// globals`. With the tier on, the first trial overlapped in each of three runs. A value-level neuter of this control
// is impossible on these two ISAs: an aligned 8-byte access cannot tear on either, which is ADR 0207's
// reason for choosing plain accesses.
func TestTheNumericTearControlRunsOnTheTierWithItsAgentsOverlapping(t *testing.T) {
	src := fmt.Sprintf(`(module
	  (global $g (mut i64) (i64.const 0))
	  (func (export "write") (local $i i32)
	    (block $done (loop $l
	      (br_if $done (i32.eq (local.get $i) (i32.const %d)))
	      (global.set $g (i64.const 0))
	      (global.set $g (i64.const -1))
	      (local.set $i (i32.add (local.get $i) (i32.const 1)))
	      (br $l))))
	  (func (export "read") (result i32 i32 i32)
	    (local $i i32) (local $v i64) (local $other i32) (local $zeros i32) (local $ones i32)
	    (block $done (loop $l
	      (br_if $done (i32.eq (local.get $i) (i32.const %d)))
	      (local.set $v (global.get $g))
	      (if (i64.eqz (local.get $v))
	        (then (local.set $zeros (i32.add (local.get $zeros) (i32.const 1))))
	        (else (if (i64.eq (local.get $v) (i64.const -1))
	          (then (local.set $ones (i32.add (local.get $ones) (i32.const 1))))
	          (else (local.set $other (i32.add (local.get $other) (i32.const 1)))))))
	      (local.set $i (i32.add (local.get $i) (i32.const 1)))
	      (br $l)))
	    (local.get $other) (local.get $zeros) (local.get $ones)))`,
		tierTearIters, tierTearIters)

	t.Setenv("BURROUGHS_COMPILER", "1")
	in, trap, err := InstantiateLinked(tierModule(t, src), nil)
	if err != nil || trap != nil {
		t.Fatalf("instantiate: %v, %v", trap, err)
	}
	if in.tier.ci == nil {
		t.Fatal("the tier declined the tear control's module, so this would judge the interpreter's globals")
	}
	trials, overlapped := runTearTrials(t, in, 3, func(got []Value) bool {
		return got[1].Int32() != 0 && got[2].Int32() != 0
	})
	var other int32
	for _, got := range trials {
		other += got[0].Int32()
	}
	if !overlapped {
		last := trials[len(trials)-1]
		t.Fatalf("in %d trials the compiled reader never saw both values the writer stores (the last saw %d "+
			"zeros and %d all-ones in %d reads): the agents did not overlap, and this control measures nothing",
			len(trials), last[1].Int32(), last[2].Int32(), tierTearIters)
	}
	if other != 0 {
		t.Errorf("%d of %d compiled reads of an i64 global returned neither 0 nor -1: an aligned 8-byte global "+
			"was observed torn, which ADR 0207 chose plain accesses on the premise could not happen (#1925)",
			other, len(trials)*tierTearIters)
	}
}
