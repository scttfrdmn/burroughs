// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"testing"
	"unsafe"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/text"
	"github.com/scttfrdmn/burroughs/internal/validate"
)

// xagentPingPongSrc is one agent switching between two continuations: `$a` switches to a fresh `$b`, and the two
// then switch to each other until `$a` has switched 100 times. That is 199 switches to a continuation suspended
// before, every one of them suspended by the agent that switches to it.
const xagentPingPongSrc = `(module
	(rec (type $fs (func (param (ref null $ks)))) (type $ks (cont $fs)))
	(tag $sw)
	(elem declare func $a $b)
	(func $a (type $fs) (param $k (ref null $ks))
		(local $i i32)
		(local.set $k (cont.new $ks (ref.func $b)))
		(loop $l
			(local.set $k (switch $ks $sw (local.get $k)))
			(local.set $i (i32.add (local.get $i) (i32.const 1)))
			(br_if $l (i32.lt_u (local.get $i) (i32.const 100)))))
	(func $b (type $fs) (param $k (ref null $ks))
		(loop $l
			(local.set $k (switch $ks $sw (local.get $k)))
			(br $l)))
	(func (export "pingpong")
		(resume $ks (on $sw switch) (ref.null $ks) (cont.new $ks (ref.func $a)))))`

// xagentRounds is the cross-agent half's round count.
const xagentRounds = 50

// TestCountCrossAgentSwitchesCountsExactlyTheSwitchesToAnotherAgentsSuspension is the witness for K2's
// test-only count (ADR 0167, #1577; `xagent`'s doc), on the two shapes the fork's goroutine switch makes.
//
//   - **Across agents, the count is the number of crossings.** E4's guest (`bmm1SWSrc`) parks `$g` on one agent
//     and switches to it from another, once a round. Its other switch is to a fresh continuation, which no
//     suspension stamped. So the count is exactly the round count.
//   - **On one agent, the count is 0**, over 199 switches to a continuation suspended before.
//
// # Watched die
//
// NEUTER 1, run (2026-12-10, darwin/arm64): `xagentSwitch` counting every stamped target, with the tag comparison
// dropped. **The one-agent half failed**, with a count of 199: so its 0 is a reading of the comparison, not of
// switches that were never stamped.
//
// NEUTER 2, run: `capture` stamping nothing. **The cross-agent half failed**, with a count of 0 for 50 crossings:
// so its count is read from the stamp the suspending agent wrote, and not from anything the switching agent
// knows alone.
func TestCountCrossAgentSwitchesCountsExactlyTheSwitchesToAnotherAgentsSuspension(t *testing.T) {
	t.Run("a switch to a continuation another agent suspended", func(t *testing.T) {
		in := bmm1SWInst(t)
		stop := CountCrossAgentSwitches()
		for i := range int32(xagentRounds) {
			got := stealOn(in, "steal", i)
			if err := <-parkOn(in, i); err != nil {
				stop()
				t.Fatalf("round %d: park: %v", i, err)
			}
			if r := <-got; r.err != nil || r.v != bmm1SSFilled {
				stop()
				t.Fatalf("round %d: steal answered %#x, %v, want %#x", i, uint32(r.v), r.err, uint32(bmm1SSFilled))
			}
		}
		if n := stop(); n != xagentRounds {
			t.Fatalf("counted %d cross-agent switches over %d rounds that each make exactly one", n, xagentRounds)
		}
	})

	t.Run("switches on one agent", func(t *testing.T) {
		img, err := text.EncodeModule([]byte(xagentPingPongSrc))
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		f := binary.DefaultFeatures()
		f.GC, f.ExceptionHandling, f.StackSwitching = true, true, true
		m, err := (&binary.Decoder{Features: f}).DecodeModule(img)
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		if _, verr := validate.Module(m); verr != nil {
			t.Fatalf("validate: %v", verr)
		}
		in, trap := mustInst(t, m)
		if trap != nil {
			t.Fatalf("instantiate: %v", trap)
		}
		closeAtEnd(t, in)
		stop := CountCrossAgentSwitches()
		_, err = in.Invoke("pingpong")
		n := stop()
		if err != nil {
			t.Fatalf("pingpong: %v", err)
		}
		if n != 0 {
			t.Fatalf("counted %d cross-agent switches on one agent, want 0", n)
		}
	})
}

// TestTheCrossAgentTagTakesNoBytes: `contObj.by` sits in the padding after `enlisted`, so a continuation is the size
// it was before the tag (S5's bytes per continuation, #1574, read it). The object ends at the first word boundary
// past `enlisted`, so nothing was added past that word.
func TestTheCrossAgentTagTakesNoBytes(t *testing.T) {
	var c contObj
	align := unsafe.Alignof(c)
	end := unsafe.Offsetof(c.enlisted) + unsafe.Sizeof(c.enlisted)
	want := (end + align - 1) / align * align
	if got := unsafe.Sizeof(c); got != want {
		t.Fatalf("unsafe.Sizeof(contObj{}) = %d, want %d: the tag grew the object past enlisted's word", got, want)
	}
	if unsafe.Offsetof(c.by) < end {
		t.Fatalf("contObj.by at offset %d, before enlisted's end at %d", unsafe.Offsetof(c.by), end)
	}
}

// TestCountCrossAgentSwitchesRefusesASecondCount: two counts at once would each read the other's switches.
func TestCountCrossAgentSwitchesRefusesASecondCount(t *testing.T) {
	stop := CountCrossAgentSwitches()
	defer stop()
	defer func() {
		if recover() == nil {
			t.Fatal("a second CountCrossAgentSwitches while one ran did not panic")
		}
	}()
	CountCrossAgentSwitches()
}
