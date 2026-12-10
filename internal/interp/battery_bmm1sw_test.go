// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"fmt"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/text"
	"github.com/scttfrdmn/burroughs/internal/validate"
)

// bmm1SWRounds is each half's round count, the registration's R. Every round has its own slot, flag, gate, arrival
// word and data word, so round i's accesses cannot meet round i-1's.
const bmm1SWRounds = 200

// The layout of the case's shared memory, for the guest's 600 slots (three halves of bmm1SWRounds): flags at 4·slot,
// gates at 4096 + 4·slot and arrival words at 8192 + 4·slot, which the guest spells as literals, and data words at
// 16384 + 16·slot, which `park` is handed.
const (
	bmm1SWArrivals = 8192
	bmm1SWWords    = 16384
)

// bmm1SWSrc is the case's guest, in the shape the fork will emit: each agent's root resumes under `(on $sw switch)`,
// one continuation type `$ks` hands a switch's target the switcher's reference, and references travel through a plain
// instance table every agent reaches (ADR 0164 (i)) behind an atomic flag per slot.
//
//   - `park` on agent A runs `$g` under A's root. `$g` fills its word with a plain `memory.fill` and switches to a
//     fresh `$sched`, which stores `$g`'s reference in the slot, raises the slot's flag, and returns, ending A's root.
//   - `steal` on agent B spins on the flag, then runs `$jump` under B's root. `$jump` switches to the slot's reference,
//     so `$g` continues on B, loads its word, and returns it, ending B's root.
//   - `stealGated` is `steal` after raising its arrival word and spinning on its gate, which `open` raises.
const bmm1SWSrc = `(module
	(rec (type $fs (func (param (ref null $ks)) (result i32))) (type $ks (cont $fs)))
	(type $fg (func (param i32 i32 (ref null $ks)) (result i32))) (type $kg (cont $fg))
	(type $f1 (func (param i32 (ref null $ks)) (result i32))) (type $k1 (cont $f1))
	(tag $sw (result i32))
	(memory 1 1 shared)
	(table $slots 600 (ref null $ks))
	(elem declare func $g $sched $jump)

	(func $g (param $s i32) (param $a i32) (param $prev (ref null $ks)) (result i32)
		(memory.fill (local.get $a) (i32.const 1) (i32.const 16))
		(drop (switch $ks $sw (cont.bind $k1 $ks (local.get $s) (cont.new $k1 (ref.func $sched)))))
		(i32.load (local.get $a)))
	(func $sched (param $s i32) (param $k (ref null $ks)) (result i32)
		(table.set $slots (local.get $s) (local.get $k))
		(i32.atomic.store (i32.shl (local.get $s) (i32.const 2)) (i32.const 1))
		(i32.const 0))
	(func $jump (param $s i32) (param $prev (ref null $ks)) (result i32)
		(drop (switch $ks $sw (table.get $slots (local.get $s))))
		(unreachable))

	(func (export "park") (param $s i32) (param $a i32) (result i32)
		(resume $ks (on $sw switch) (ref.null $ks)
			(cont.bind $kg $ks (local.get $s) (local.get $a) (cont.new $kg (ref.func $g)))))
	(func $steal (export "steal") (param $s i32) (result i32)
		(loop $w (br_if $w (i32.eqz (i32.atomic.load (i32.shl (local.get $s) (i32.const 2))))))
		(resume $ks (on $sw switch) (ref.null $ks)
			(cont.bind $k1 $ks (local.get $s) (cont.new $k1 (ref.func $jump)))))
	(func (export "stealGated") (param $s i32) (result i32)
		(i32.atomic.store (i32.add (i32.const 8192) (i32.shl (local.get $s) (i32.const 2))) (i32.const 1))
		(loop $w (br_if $w (i32.eqz (i32.atomic.load (i32.add (i32.const 4096) (i32.shl (local.get $s) (i32.const 2)))))))
		(call $steal (local.get $s)))
	(func (export "open") (param $s i32)
		(i32.atomic.store (i32.add (i32.const 4096) (i32.shl (local.get $s) (i32.const 2))) (i32.const 1)))
	(func (export "word") (param $a i32) (result i32) (i32.atomic.load (local.get $a))))`

// bmm1SWInst builds the case's instance, with stack switching, GC's references and exception handling's tags on, and
// threads from DefaultFeatures for the shared memory.
func bmm1SWInst(t *testing.T) *Instance {
	t.Helper()
	img, err := text.EncodeModule([]byte(bmm1SWSrc))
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

// stealOn starts an export taking a slot, `steal` or `stealGated`, as its own agent, and answers where its result
// will arrive.
func stealOn(in *Instance, name string, slot int32) <-chan bmm1SSResult {
	ch := make(chan bmm1SSResult, 1)
	go func() {
		v, err := in.Invoke(name, I32(slot))
		r := bmm1SSResult{err: err}
		if err == nil {
			r.v = v[0].Int32()
		}
		ch <- r
	}()
	return ch
}

// parkOn starts `park` for a slot as its own agent, and answers where its error will arrive. `park` answers 0, the
// scheduler's return, and anything else is an error here.
func parkOn(in *Instance, slot int32) <-chan error {
	ch := make(chan error, 1)
	go func() {
		v, err := in.Invoke("park", I32(slot), I32(bmm1SWWords+16*slot))
		if err == nil && v[0].Int32() != 0 {
			err = fmt.Errorf("park answered %d, want the scheduler's 0", v[0].Int32())
		}
		ch <- err
	}()
	return ch
}

// TestBMM1AStackSwitchToAContinuationSuspendedOnAnotherAgentSeesItsWrites is the litmus battery case
// `b-mm-1-stack-switch-to-a-continuation-suspended-on-another-agent` (contract §4 B-MM-1's stack-switch crossing,
// reached by `switch`, with §7 S-4 applying it), registered before this test was written. It is the engine's half of
// goroutine migration (E4, #1573): a continuation one agent's `switch` suspended is switched to from another agent.
//
// # Three halves, as registered
//
//   - **The memory half is structural-by-redundancy.** The guest's flag orders the fill on A before the load on B, so
//     the state word's edge is not the only one there, and its neuter is registered as expected silent.
//   - **The racing half discriminates.** Two agents switch to one reference, and only `switchTo`'s compare-and-swap
//     decides which runs it. Exactly one must return the word, and the other must trap `continuation already consumed`.
//   - **The stop half** stops the world with `$g` suspended in its slot and B spinning in the guest, and the round must
//     complete after `Resume`.
//
// **The arbiter is the outcome plus `-race`, Go's memory model, on both CI architectures. It is not the hardware**
// (#742, #795).
//
// **The forecast held: no engine change.** The witness passed on its first run with the engine as v0.19.0 left it,
// and 3 of 3 runs under `-race` reported nothing (2026-12-10, darwin/arm64).
//
// # Watched die, and watched stay silent, as registered
//
// NEUTER 1, run (2026-12-10, darwin/arm64, `-race`): the state word as a plain field behind atomic.Uint64's three
// methods. **The first half stayed silent, 3 of 3 runs, as registered**: the guest's flag orders the fill before the
// load, so the state word's edge is not the only one there. The racing half under the same neuter reported 11 races.
//
// NEUTER 2, run: `switchTo`'s compare-and-swap replaced by its load and a store, with `resume`'s left alone. **The
// racing half failed, as registered.** On darwin/arm64 without `-race`, 3 of 3 runs failed it. Two panicked with an
// index out of range `[-1]` in the frame loop, and one failed at round 26 with `steal` leaving 0 values on the stack.
// Both are two agents running on the fiber they then share. Under `-race`, 3 of 3 runs reported 3 races each, the first
// in `swapFiber`.
//
// The stop half has no registered neuter. It asks SP-1's mechanism to hold with a switched-out continuation in the
// table, and §3's cases are where that mechanism is watched die.
func TestBMM1AStackSwitchToAContinuationSuspendedOnAnotherAgentSeesItsWrites(t *testing.T) {
	in := bmm1SWInst(t)

	t.Run("switch on a second agent", func(t *testing.T) {
		for i := range int32(bmm1SWRounds) {
			got := stealOn(in, "steal", i)
			if err := <-parkOn(in, i); err != nil {
				t.Fatalf("round %d: park: %v", i, err)
			}
			r := <-got
			if r.err != nil {
				t.Fatalf("round %d: steal: %v", i, r.err)
			}
			if r.v != bmm1SSFilled {
				t.Fatalf("round %d: the switch on the second agent answered %#x, want %#x: it read a value from "+
					"before the switcher's fill, across the switch", i, uint32(r.v), uint32(bmm1SSFilled))
			}
		}
	})

	t.Run("two switches racing on one reference", func(t *testing.T) {
		for i := range int32(bmm1SWRounds) {
			slot := bmm1SWRounds + i
			a, b := stealOn(in, "steal", slot), stealOn(in, "steal", slot)
			if err := <-parkOn(in, slot); err != nil {
				t.Fatalf("round %d: park: %v", i, err)
			}
			won, lost := 0, 0
			for _, r := range []bmm1SSResult{<-a, <-b} {
				switch {
				case r.err == nil && r.v == bmm1SSFilled:
					won++
				case isConsumed(r.err):
					lost++
				default:
					t.Fatalf("round %d: a racing switch answered %#x, %v: neither the filled word nor the consumed "+
						"trap", i, uint32(r.v), r.err)
				}
			}
			if won != 1 || lost != 1 {
				t.Fatalf("round %d: %d switches ran and %d trapped as consumed, want exactly one of each: the "+
					"one-shot compare-and-swap did not decide between them", i, won, lost)
			}
		}
	})

	t.Run("a stop with a switched-out continuation in the table", func(t *testing.T) {
		for i := range int32(bmm1SWRounds) {
			slot := 2*bmm1SWRounds + i
			if err := <-parkOn(in, slot); err != nil {
				t.Fatalf("round %d: park: %v", i, err)
			}
			got := stealOn(in, "stealGated", slot)
			opened := false
			// No agent is left spinning whatever fails below (grave #599): resume, open the gate, and wait.
			cleanup := func() {
				in.Resume()
				if !opened {
					if _, err := in.Invoke("open", I32(slot)); err != nil {
						t.Errorf("round %d: opening the gate during cleanup: %v", i, err)
					}
					select {
					case <-got:
					case <-time.After(30 * time.Second):
						t.Errorf("round %d: stealGated was still spinning 30s after its gate opened (grave #599)", i)
					}
				}
			}

			// The premise, waited on: B is spinning in the guest. The deadline detects a hang.
			deadline := time.Now().Add(10 * time.Second)
			for {
				v, err := in.Invoke("word", I32(bmm1SWArrivals+4*slot))
				if err != nil {
					cleanup()
					t.Fatalf("round %d: reading the arrival word: %v", i, err)
				}
				if v[0].Int32() != 0 {
					break
				}
				if time.Now().After(deadline) {
					cleanup()
					t.Fatalf("round %d: stealGated did not reach its gate within 10s", i)
				}
				time.Sleep(time.Millisecond)
			}

			if err := in.Stop(30 * time.Second); err != nil {
				cleanup()
				t.Fatalf("round %d: Stop with a switched-out continuation in the table and B spinning: %v", i, err)
			}
			in.world.mu.Lock()
			callers, parked := in.host.callers, in.host.parked
			in.world.mu.Unlock()
			in.Resume()
			if callers != 1 || parked != 1 {
				cleanup()
				t.Fatalf("round %d: at the stop there were %d callers and %d parked, want 1 and 1", i, callers, parked)
			}

			if _, err := in.Invoke("open", I32(slot)); err != nil {
				cleanup()
				t.Fatalf("round %d: open: %v", i, err)
			}
			opened = true
			r := <-got
			if r.err != nil || r.v != bmm1SSFilled {
				t.Fatalf("round %d: after the stop, the switch on the second agent answered %#x, %v, want %#x",
					i, uint32(r.v), r.err, uint32(bmm1SSFilled))
			}
		}
	})
}
