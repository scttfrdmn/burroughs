// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
	"weak"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/text"
	"github.com/scttfrdmn/burroughs/internal/validate"
)

// ADR 0165's W2 witness: at a §3 stop, a walk presents every agent's running stack and every live suspended
// continuation's, oldest frame first, with each frame's function, pc, locals and operands (contract §7 S-3).

// walkSrc is a guest with one agent running inside a continuation and two continuations suspended two frames deep.
//
//   - `make i` resumes a fresh continuation of `$gen` with i. `$gen` sets `$mark` to 100·i+7 and a funcref local, and
//     calls `$level2` with `$mark` on its operand stack. `$level2` suspends to `make`'s handler with 1000+i on its own,
//     and `make` stores the suspended continuation in slot i.
//   - `finish i v` resumes slot i to completion, so its continuation is done.
//   - `fresh` makes a continuation and never resumes it.
//   - `spin` resumes a continuation of `$inner`, which calls `$deeper` with 5 on its operand stack. `$deeper` bumps
//     word 4 and loops until the host stores into word 0.
//   - `nest` resumes a continuation of `$nout`, which resumes one of `$nin` with 2000 on its operand stack and no
//     handler. `$nin` suspends with 3000 on its own, past `$nout`'s resume, to `nest`'s handler, which stores the
//     chain's head in slot 3. So that one suspended continuation is a chain of two fibers.
//
// The memory is shared and the gate atomic for `gatedSpinModule`'s reason: the host writes it while the guest reads.
const walkSrc = `(module
	(type $fg (func (param i32) (result i32))) (type $kg (cont $fg))
	(type $fs (func (result i32))) (type $ks (cont $fs))
	(tag $yield (result i32))
	(tag $deep (result i32))
	(memory 1 1 shared)
	(table $slots 4 (ref null $kg))
	(table $fresh 1 (ref null $kg))
	(elem declare func $gen $inner $nin $nout)
	(func $level2 (param $i i32) (result i32)
		(i32.add (i32.add (i32.const 1000) (local.get $i)) (suspend $yield)))
	(func $gen (param $i i32) (result i32) (local $mark i32) (local $f funcref)
		(local.set $mark (i32.add (i32.mul (local.get $i) (i32.const 100)) (i32.const 7)))
		(local.set $f (ref.func $gen))
		(i32.add (local.get $mark) (call $level2 (local.get $i))))
	(func (export "make") (param $i i32)
		(table.set $slots (local.get $i)
			(block $h (result (ref $kg))
				(resume $kg (on $yield $h) (local.get $i) (cont.new $kg (ref.func $gen)))
				(drop)
				(unreachable))))
	(func (export "finish") (param $i i32) (param $v i32) (result i32)
		(resume $kg (local.get $v) (table.get $slots (local.get $i))))
	(func (export "fresh")
		(table.set $fresh (i32.const 0) (cont.new $kg (ref.func $gen))))
	(func $deeper (result i32) (local $n i32)
		(drop (i32.atomic.rmw.add (i32.const 4) (i32.const 1)))
		(loop $l
			(local.set $n (i32.add (local.get $n) (i32.const 1)))
			(br_if $l (i32.eqz (i32.atomic.load (i32.const 0)))))
		(local.get $n))
	(func $inner (result i32)
		(i32.add (i32.const 5) (call $deeper)))
	(func (export "spin") (result i32)
		(resume $ks (cont.new $ks (ref.func $inner))))
	(func (export "release")
		(i32.atomic.store (i32.const 0) (i32.const 1)))
	(func (export "entered") (result i32)
		(i32.atomic.load (i32.const 4)))
	(func $nin (result i32)
		(i32.add (i32.const 3000) (suspend $deep)))
	(func $nout (result i32)
		(i32.add (i32.const 2000) (resume $ks (cont.new $ks (ref.func $nin)))))
	(func (export "nest")
		(table.set $slots (i32.const 3)
			(block $h (result (ref $kg))
				(resume $ks (on $deep $h) (cont.new $ks (ref.func $nout)))
				(drop)
				(unreachable)))))`

// The function index space: no imports, so the definitions in order.
const (
	walkLevel2 = 0
	walkGen    = 1
	walkDeeper = 5
	walkInner  = 6
	walkSpin   = 7
	walkNin    = 10
	walkNout   = 11
)

// walkInst builds the guest with the gate on.
func walkInst(t *testing.T) *Instance {
	t.Helper()
	img, err := text.EncodeModule([]byte(walkSrc))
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

// walkedAt is what the witness reads from one presented frame.
type walkedAt struct {
	fn   uint32
	pc   int
	kind recKind
}

func (w walkedAt) String() string {
	kinds := map[recKind]string{recFrame: "frame", recRoot: "root", recBarrier: "barrier", recCont: "continuation"}
	kind, ok := kinds[w.kind]
	if !ok {
		kind = fmt.Sprintf("kind %d", w.kind)
	}
	return fmt.Sprintf("function %d at pc %d, %s", w.fn, w.pc, kind)
}

func walkedAts(s walkedStack) []walkedAt {
	var out []walkedAt
	for _, f := range s.frames {
		out = append(out, walkedAt{fn: f.fn, pc: f.pc, kind: f.kind})
	}
	return out
}

// TestAWalkAtAStopPresentsEveryRunningAndSuspendedContinuationStack is ADR 0165's W2 witness, contract §7 S-3. An
// agent spinning inside a continuation is parked by `Stop`, with two continuations suspended and one finished, and a
// walk presents:
//   - the agent's running stack, root first: `spin`, then `$inner` at its call with 5 on its operand stack, then
//     `$deeper`, which has made no call;
//   - each suspended continuation, outermost first: `$gen` at its call with its locals, a reference among them, and
//     `$mark` on its operand stack, then `$level2` at its suspend with 1000+i on its own;
//   - nothing for the finished continuation, which is done, or for the fresh one, which never suspended.
//
// **The park is a place, read from the thread, and not a duration**, for `TestEveryFrameIsARecordAtAStop`'s reason.
//
// A walk outside a stop is refused by name, before the stop and after the resume.
//
// NEUTERS, each run (2026-12-09, darwin/arm64), and each failing by the stack it removes:
//  1. ADR 0165's registered one, a registry that never registers (`enlist` returns after its flag): *"the walk
//     presents 0 suspended continuations, want 3"*, no stack's outermost frame is `$nout`, and slots 0 and 2 are
//     each *"missing from the walk"*. The registry's own test fails beside it: *"after a prune the registry holds 0
//     entries, want 1"*;
//  2. `enterCall` lists no stack: *"the walk presents 0 running stacks, want 1, the spinning agent's"*;
//  3. the agent's chain stops at its running fiber: *"running stack: frame 0 names function 6 at pc 2,
//     continuation, want function 7 at pc 3, root"*, and frame 2 missing;
//  4. the suspended chain stops at its head's fiber: *"a suspended stack presents [function 10 at pc 2,
//     continuation], which is no continuation the guest suspended"*, and no stack's outermost frame is `$nout`.
func TestAWalkAtAStopPresentsEveryRunningAndSuspendedContinuationStack(t *testing.T) {
	in := walkInst(t)
	for _, i := range []int32{0, 1, 2} {
		if _, err := in.Invoke("make", I32(i)); err != nil {
			t.Fatalf("make %d: %v", i, err)
		}
	}
	if res, err := in.Invoke("finish", I32(1), I32(30)); err != nil {
		t.Fatalf("finish 1: %v", err)
	} else if got, want := res[0].Int32(), int32(107+1001+30); got != want {
		t.Fatalf("finish 1 answered %d, want %d", got, want)
	}
	if _, err := in.Invoke("fresh"); err != nil {
		t.Fatalf("fresh: %v", err)
	}
	if _, err := in.Invoke("nest"); err != nil {
		t.Fatalf("nest: %v", err)
	}
	if _, err := in.walk(); !errors.Is(err, errWalkNotStopped) {
		t.Fatalf("a walk before any stop answered %v, want %v", err, errWalkNotStopped)
	}

	done := make(chan outcome, 1)
	go func() { done <- callOffGoroutine(in, "spin") }()
	returned := false
	t.Cleanup(func() {
		in.Resume()
		if _, err := in.Invoke("release"); err != nil {
			t.Errorf("opening the gate during cleanup: %v", err)
		}
		if !returned {
			select {
			case <-done:
			case <-time.After(30 * time.Second):
				t.Errorf("spin was still inside the guest 30s after the gate opened (grave #599)")
			}
		}
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		res, err := in.Invoke("entered")
		if err != nil {
			t.Fatalf("reading the arrival word: %v", err)
		}
		if res[0].Int32() == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the guest did not reach its loop within 10s, so there is no stop to walk")
		}
		time.Sleep(time.Millisecond)
	}
	if err := in.Stop(30 * time.Second); err != nil {
		t.Fatalf("Stop with the guest in its loop: %v", err)
	}
	in.world.mu.Lock()
	callers, parked, blocked := in.host.callers, in.host.parked, in.host.blocked
	in.world.mu.Unlock()
	if callers != 1 || parked != 1 || blocked != 0 {
		t.Fatalf("at the stop the thread has %d callers, %d parked and %d blocked, want 1, 1 and 0", callers, parked,
			blocked)
	}

	stacks, err := in.walk()
	if err != nil {
		t.Fatalf("walk at the stop: %v", err)
	}
	var running, suspended []walkedStack
	for _, s := range stacks {
		if s.cont == nil {
			running = append(running, s)
		} else {
			suspended = append(suspended, s)
		}
	}

	var bad []string
	if len(running) != 1 {
		bad = append(bad, fmt.Sprintf("the walk presents %d running stacks, want 1, the spinning agent's", len(running)))
	} else {
		r := running[0]
		if r.thread != &in.host {
			bad = append(bad, "the running stack is not presented as the host thread's")
		}
		want := []walkedAt{
			{fn: walkSpin, pc: onlyCallAt(t, in, walkSpin, opResume) + 1, kind: recRoot},
			{fn: walkInner, pc: onlyCallAt(t, in, walkInner, opCall) + 1, kind: recCont},
			{fn: walkDeeper, pc: 0, kind: recFrame},
		}
		bad = append(bad, walkDiffers("running stack", walkedAts(r), want)...)
		if len(r.frames) == 3 {
			if got := r.frames[1].nums; len(got) != 1 || got[0] != 5 {
				bad = append(bad, fmt.Sprintf("running stack: $inner's operands are %v, want [5]", got))
			}
		}
	}

	// Each suspended stack is told apart by its outermost frame: `$gen`'s parameter is its slot, and `$nout` is the
	// nested chain's.
	bySlot := map[uint64]walkedStack{}
	var nested []walkedStack
	for _, s := range suspended {
		switch {
		case len(s.frames) > 0 && s.frames[0].fn == walkGen && len(s.frames[0].localNums) > 0:
			bySlot[s.frames[0].localNums[0]] = s
		case len(s.frames) > 0 && s.frames[0].fn == walkNout:
			nested = append(nested, s)
		default:
			bad = append(bad, fmt.Sprintf("a suspended stack presents %v, which is no continuation the guest suspended",
				walkedAts(s)))
		}
	}
	if len(suspended) != 3 {
		bad = append(bad, fmt.Sprintf("the walk presents %d suspended continuations, want 3: slots 0, 2 and 3, and "+
			"neither the finished one nor the fresh one", len(suspended)))
	}
	if len(nested) != 1 {
		bad = append(bad, fmt.Sprintf("the walk presents %d stacks whose outermost frame is $nout, want 1", len(nested)))
	} else {
		n := nested[0]
		want := []walkedAt{
			{fn: walkNout, pc: onlyCallAt(t, in, walkNout, opResume) + 1, kind: recCont},
			{fn: walkNin, pc: onlyCallAt(t, in, walkNin, opSuspend) + 1, kind: recCont},
		}
		bad = append(bad, walkDiffers("slot 3, the nested chain", walkedAts(n), want)...)
		if len(n.frames) == 2 {
			if got := n.frames[0].nums; len(got) != 1 || got[0] != 2000 {
				bad = append(bad, fmt.Sprintf("slot 3: $nout's operands are %v, want [2000]", got))
			}
			if got := n.frames[1].nums; len(got) != 1 || got[0] != 3000 {
				bad = append(bad, fmt.Sprintf("slot 3: $nin's operands are %v, want [3000]", got))
			}
		}
	}
	for _, i := range []uint64{0, 2} {
		s, ok := bySlot[i]
		if !ok {
			bad = append(bad, fmt.Sprintf("slot %d's suspended continuation is missing from the walk", i))
			continue
		}
		where := fmt.Sprintf("slot %d", i)
		want := []walkedAt{
			{fn: walkGen, pc: onlyCallAt(t, in, walkGen, opCall) + 1, kind: recCont},
			{fn: walkLevel2, pc: onlyCallAt(t, in, walkLevel2, opSuspend) + 1, kind: recFrame},
		}
		bad = append(bad, walkDiffers(where, walkedAts(s), want)...)
		if len(s.frames) != 2 {
			continue
		}
		gen, l2 := s.frames[0], s.frames[1]
		mark := 100*i + 7
		if len(gen.localNums) != 3 || gen.localNums[1] != mark {
			bad = append(bad, fmt.Sprintf("%s: $gen's numeric locals are %v, want $mark %d at index 1", where,
				gen.localNums, mark))
		}
		if len(gen.isRef) != 3 || !gen.isRef[2] || gen.isRef[1] || len(gen.localRefs) != 3 || gen.localRefs[2].Null {
			bad = append(bad, fmt.Sprintf("%s: $gen's local 2 is not presented as a non-null reference apart from "+
				"its numbers (isRef %v)", where, gen.isRef))
		}
		if len(gen.nums) != 1 || gen.nums[0] != mark {
			bad = append(bad, fmt.Sprintf("%s: $gen's operands are %v, want [%d]", where, gen.nums, mark))
		}
		if len(l2.nums) != 1 || l2.nums[0] != 1000+i {
			bad = append(bad, fmt.Sprintf("%s: $level2's operands are %v, want [%d]", where, l2.nums, 1000+i))
		}
	}
	if len(bad) > 0 {
		t.Errorf("a walk at the stop does not present every stack (ADR 0165, contract §7 S-3):\n\t%s",
			strings.Join(bad, "\n\t"))
	}

	in.Resume()
	if _, err := in.walk(); !errors.Is(err, errWalkNotStopped) {
		t.Errorf("a walk after the resume answered %v, want %v", err, errWalkNotStopped)
	}
	if _, err := in.Invoke("release"); err != nil {
		t.Fatalf("opening the gate: %v", err)
	}
	select {
	case o := <-done:
		returned = true
		if o.err != nil {
			t.Fatalf("spin: %v", o.err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("spin did not return 30s after the gate opened")
	}
}

// walkDiffers says, one line a frame, where a presented stack differs from what it should name.
func walkDiffers(where string, got, want []walkedAt) []string {
	var bad []string
	for i := range max(len(got), len(want)) {
		switch {
		case i >= len(got):
			bad = append(bad, fmt.Sprintf("%s: frame %d is missing, want %v", where, i, want[i]))
		case i >= len(want):
			bad = append(bad, fmt.Sprintf("%s: frame %d names %v, and there should be none", where, i, got[i]))
		case got[i] != want[i]:
			bad = append(bad, fmt.Sprintf("%s: frame %d names %v, want %v", where, i, got[i], want[i]))
		}
	}
	return bad
}

// TestALeftCallLeavesNoStackOnItsThread is `leaveCall`'s retention witness (ADR 0165 (f)): once a call has left,
// no slot of its thread's list holds its stack, past the list's end included. A list that kept one would keep the
// stack's whole fiber reachable until the next call overwrote the slot.
//
// NEUTER, run (2026-12-09, darwin/arm64): the removal by `append`, as W2 first wrote it: *"after the call left, slot
// 0 of the thread's list still holds a stack"*.
func TestALeftCallLeavesNoStackOnItsThread(t *testing.T) {
	in := walkInst(t)
	for range 3 {
		if _, err := in.Invoke("entered"); err != nil {
			t.Fatalf("entered: %v", err)
		}
	}
	in.world.mu.Lock()
	defer in.world.mu.Unlock()
	if n := len(in.host.stacks); n != 0 {
		t.Fatalf("after the calls left, the thread lists %d stacks, want 0", n)
	}
	for i, st := range in.host.stacks[:cap(in.host.stacks)] {
		if st != nil {
			t.Errorf("after the call left, slot %d of the thread's list still holds a stack", i)
		}
	}
}

// TestTheContinuationRegistryKeepsNothingAlive is ADR 0165 (b)'s weak half: an entry whose continuation the guest
// has dropped is collected, and the next prune takes it out, while a suspended one stays. It drives the registry
// directly, because a guest's dropped reference can sit in a stack's dead slots past its truncation, which is a
// retention question and not the registry's.
func TestTheContinuationRegistryKeepsNothingAlive(t *testing.T) {
	var w world
	st := &stack{t: &thread{w: &w}}
	kept := &contObj{}
	kept.state.Store(contSuspended)
	st.enlist(kept)
	dropped := weak.Make(func() *contObj {
		c := &contObj{}
		c.state.Store(contSuspended)
		st.enlist(c)
		return c
	}())
	done := &contObj{}
	st.enlist(done)
	done.state.Store(contDone)

	// A full cycle clears a weak pointer to an unreachable object, so the premise is the runtime's and not a race.
	runtime.GC()
	if dropped.Value() != nil {
		t.Fatal("the dropped continuation survived a collection: the registry's entry keeps it alive")
	}
	w.mu.Lock()
	w.pruneContsLocked()
	n := len(w.conts)
	var first *contObj
	if n > 0 {
		first = w.conts[0].Value()
	}
	w.mu.Unlock()
	if n != 1 || first != kept {
		t.Errorf("after a prune the registry holds %d entries, want 1, the suspended continuation", n)
	}
	runtime.KeepAlive(kept)
}
