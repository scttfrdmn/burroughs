// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"errors"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/text"
	"github.com/scttfrdmn/burroughs/internal/validate"
)

// bmm1SSRounds is each half's round count, the registration's R. Every round has its own slot, flag and word, so
// round i's accesses cannot meet round i-1's.
const bmm1SSRounds = 200

// bmm1SSFilled is the word `memory.fill` with the byte 1 leaves, which the continuation loads on the resuming agent.
const bmm1SSFilled = 0x01010101

// bmm1SSSrc is the case's guest. `$body` fills a fresh word with a plain `memory.fill`, suspends, and after its resume
// loads the word and answers it. `publish` runs a fresh `$body` on its own agent up to the suspend, stores the
// reference it is handed in a slot of a table every agent of the instance reaches (ADR 0164 (i)), and only then
// raises the slot's flag with an atomic store. `consume` spins on the flag with atomic loads, reads the slot and
// resumes the reference on its own agent.
//
// Flags live at 4·slot and words at bmm1SSWords + 16·slot, so no flag shares a word with data.
const bmm1SSSrc = `(module
	(type $fb (func (param i32) (result i32))) (type $kb (cont $fb))
	(type $fr (func (result i32))) (type $kr (cont $fr))
	(tag $t)
	(memory 1 1 shared)
	(table $slots 512 (ref null $kr))
	(elem declare func $body)
	(func $body (param $a i32) (result i32)
		(memory.fill (local.get $a) (i32.const 1) (i32.const 16))
		(suspend $t)
		(i32.load (local.get $a)))
	(func (export "publish") (param $s i32) (param $a i32)
		(table.set $slots (local.get $s)
			(block $h (result (ref $kr))
				(resume $kb (on $t $h) (local.get $a) (cont.new $kb (ref.func $body)))
				(unreachable)))
		(i32.atomic.store (i32.shl (local.get $s) (i32.const 2)) (i32.const 1)))
	(func (export "consume") (param $s i32) (result i32)
		(loop $w (br_if $w (i32.eqz (i32.atomic.load (i32.shl (local.get $s) (i32.const 2))))))
		(resume $kr (table.get $slots (local.get $s)))))`

// bmm1SSWords is where the data words start, above every flag: 512 slots of four bytes.
const bmm1SSWords = 4096

// bmm1SSInst builds the case's instance. Shared memory needs the threads gate, which DefaultFeatures carries, and a
// continuation needs stack switching, GC's function references and exception handling's tags (ADR 0163 (a)).
func bmm1SSInst(t *testing.T) *Instance {
	t.Helper()
	img, err := text.EncodeModule([]byte(bmm1SSSrc))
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
	return in
}

// bmm1SSResult is one `consume`'s answer.
type bmm1SSResult struct {
	v   int32
	err error
}

// consumeOn starts `consume` for a slot as its own agent, an `Invoke` on its own goroutine, and answers where its
// result will arrive.
func consumeOn(in *Instance, slot int32) <-chan bmm1SSResult {
	ch := make(chan bmm1SSResult, 1)
	go func() {
		v, err := in.Invoke("consume", I32(slot))
		r := bmm1SSResult{err: err}
		if err == nil {
			r.v = v[0].Int32()
		}
		ch <- r
	}()
	return ch
}

// publishOn starts `publish` for a slot as its own agent, and answers where its error will arrive.
func publishOn(in *Instance, slot int32) <-chan error {
	ch := make(chan error, 1)
	go func() {
		_, err := in.Invoke("publish", I32(slot), I32(bmm1SSWords+16*slot))
		ch <- err
	}()
	return ch
}

// isConsumed reports whether a resume trapped as the one-shot rule's consumed reference.
func isConsumed(err error) bool {
	var tr *Trap
	return errors.As(err, &tr) && tr.Reason == trapContConsumed.Reason
}

// TestBMM1AStackSwitchResumeOnASecondAgentSeesTheSuspendersWrites is the litmus battery case
// `b-mm-1-stack-switch-resume-on-a-second-agent` (contract §4 B-MM-1's stack-switch resume crossing, with §7 S-4
// applying it), registered before this test was written. ADR 0164 (i) names the edge: the suspend's store to the
// continuation's state word is the release, and the resume's compare-and-swap the acquire.
//
// # The memory half is structural-by-redundancy, and the registration said so first
//
// A continuation reference exists only after its suspend, on the suspending agent, so it reaches the resumer
// through a carrier, here a table slot behind an atomic flag. A slot is a plain access, so the guest must order it,
// and any carrier that does also orders the suspender's earlier fill before the resumer's later load. So the state
// word's edge cannot be the only one, and the first half's neuter is registered as expected silent.
//
// # The racing half is the one that discriminates
//
// Two agents resume one reference, and only the compare-and-swap decides which runs. Exactly one must return the
// word, and the other must trap `continuation already consumed`.
//
// **The arbiter is the outcome plus `-race`, Go's memory model, on both CI architectures. It is not the hardware**
// (#742, #795).
//
// # Watched die, and watched stay silent, as registered
//
// NEUTER 1, run (2026-12-09, darwin/arm64, `-race`): the state word as a plain field behind atomic.Uint64's three
// methods, so the suspend's store and the resume's compare-and-swap are plain accesses. **The first half stayed
// silent, 3 of 3 runs, as registered**: the guest's flag orders the fill before the load, so the state word's edge is
// not the only one there, which is the structural-by-redundancy reading. The racing half under the same neuter
// reported 24 races, since two resumers then share the plain word.
//
// NEUTER 2, run: the resume's compare-and-swap replaced by its load and a store. **The racing half failed, as
// registered.** On darwin/arm64 without `-race`, 3 of 3 runs failed it: two runs at rounds 20 and 10, with both
// resumes running, and one at round 41, with the two resumers sharing one fiber, where `consume` *"left 2 values on
// the stack"*. Under `-race`, 3 of 3 runs reported races, the first written in `swapFiber` under `resume`. On
// linux/amd64 (janus `build`, pueue task 354), 3 of 3 runs failed without `-race`, and the three `-race` runs reported
// 12, 15 and 20 races.
func TestBMM1AStackSwitchResumeOnASecondAgentSeesTheSuspendersWrites(t *testing.T) {
	in := bmm1SSInst(t)

	t.Run("resume on a second agent", func(t *testing.T) {
		for i := range int32(bmm1SSRounds) {
			got := consumeOn(in, i)
			pub := publishOn(in, i)
			if err := <-pub; err != nil {
				t.Fatalf("round %d: publish: %v", i, err)
			}
			r := <-got
			if r.err != nil {
				t.Fatalf("round %d: consume: %v", i, r.err)
			}
			if r.v != bmm1SSFilled {
				t.Fatalf("round %d: the resume on the second agent answered %#x, want %#x: it read a value from "+
					"before the suspender's fill, across the resume", i, uint32(r.v), uint32(bmm1SSFilled))
			}
		}
	})

	t.Run("two resumes racing on one reference", func(t *testing.T) {
		for i := range int32(bmm1SSRounds) {
			slot := bmm1SSRounds + i
			a, b := consumeOn(in, slot), consumeOn(in, slot)
			if err := <-publishOn(in, slot); err != nil {
				t.Fatalf("round %d: publish: %v", i, err)
			}
			won, lost := 0, 0
			for _, r := range []bmm1SSResult{<-a, <-b} {
				switch {
				case r.err == nil && r.v == bmm1SSFilled:
					won++
				case isConsumed(r.err):
					lost++
				default:
					t.Fatalf("round %d: a racing resume answered %#x, %v: neither the filled word nor the consumed "+
						"trap", i, uint32(r.v), r.err)
				}
			}
			if won != 1 || lost != 1 {
				t.Fatalf("round %d: %d resumes ran and %d trapped as consumed, want exactly one of each: the "+
					"one-shot compare-and-swap did not decide between them", i, won, lost)
			}
		}
	})
}
