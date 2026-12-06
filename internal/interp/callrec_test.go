// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// ADR 0162's F1 witness: every wasm frame is a record on its stack while calls still recurse, and a walk of the
// records at a §3 stop names each frame's function and where it resumes.

// recordsAtAStopSrc is a guest that is three frames deep when it parks. `run` reaches `$hop` through `call_indirect`
// from inside one block, `$hop` tail-calls `$mid`, `$mid` calls `$inner` from inside two blocks, and `$inner` calls
// the host's `grab` from inside three blocks and then loops until the host stores into word 0. Before the loop it
// bumps word 4, so the host knows when it is past every call. So at a stop the three records name `run`, `$mid`
// (the tail call's callee, in `$hop`'s record) and `$inner`, each suspended at a call: `opCallIndirect`'s, `opCall`'s
// to a wasm callee, and `opCall`'s to a host callee.
//
// The memory is shared and the gate atomic for `gatedSpinModule`'s reason: the host writes it while the guest reads.
const recordsAtAStopSrc = `(module
	(import "env" "grab" (func $grab))
	(memory 1 1 shared)
	(type $hop (func (result i32)))
	(table 1 funcref)
	(elem (i32.const 0) func $hop)
	(func $inner (result i32) (local $n i32)
		(block (block (block
			(call $grab))))
		(drop (i32.atomic.rmw.add (i32.const 4) (i32.const 1)))
		(loop
			(local.set $n (i32.add (local.get $n) (i32.const 1)))
			(br_if 0 (i32.eqz (i32.atomic.load (i32.const 0)))))
		(local.get $n))
	(func $mid (result i32)
		(block (result i32) (block (result i32)
			(call $inner))))
	(func $hop (result i32)
		(return_call $mid))
	(func (export "run") (result i32)
		(block (result i32)
			(call_indirect (type $hop) (i32.const 0))))
	(func (export "release")
		(i32.atomic.store (i32.const 0) (i32.const 1)))
	(func (export "entered") (result i32)
		(i32.atomic.load (i32.const 4))))`

// frameAt is what a walk of a stack's records names for one frame.
type frameAt struct {
	fn    uint32 // the frame's function, as an index in its owner's module
	pc    int    // where the frame resumes
	depth int
	kind  recKind
	ctrl  int // how many labels the frame's view held at its last call
}

func (f frameAt) String() string {
	kinds := map[recKind]string{recFrame: "frame", recRoot: "root", recBarrier: "barrier"}
	kind, ok := kinds[f.kind]
	if !ok {
		kind = fmt.Sprintf("kind %d", f.kind)
	}
	return fmt.Sprintf("function %d at pc %d, depth %d, %s, %d labels", f.fn, f.pc, f.depth, kind, f.ctrl)
}

// walkRecords reads a stack's records, oldest first. A record whose function its owner does not define is an
// engine bug, and fails the walk: the index a walk names is only meaningful in the owner's module. It touches no
// `*testing.T`, so a host function can walk the stack it is called on.
func walkRecords(st *stack) ([]frameAt, error) {
	var out []frameAt
	for i := range st.recs {
		r := st.recs[i]
		idx, ok := funcIndexOf(r.owner, r.fn)
		if !ok {
			return nil, fmt.Errorf("record %d names a function its owner does not define", i)
		}
		out = append(out, frameAt{fn: idx, pc: r.pc, depth: r.depth, kind: r.kind, ctrl: len(r.ctrl)})
	}
	return out, nil
}

// recordsDiffer says, one line a record, where a walk differs from what it should name.
func recordsDiffer(got, want []frameAt) []string {
	var bad []string
	for i := range max(len(got), len(want)) {
		switch {
		case i >= len(got):
			bad = append(bad, fmt.Sprintf("record %d is missing, want %v", i, want[i]))
		case i >= len(want):
			bad = append(bad, fmt.Sprintf("record %d names %v, and there should be none", i, got[i]))
		case got[i] != want[i]:
			bad = append(bad, fmt.Sprintf("record %d names %v, want %v", i, got[i], want[i]))
		}
	}
	return bad
}

// funcIndexOf answers fn's index in in's function index space.
func funcIndexOf(in *Instance, fn *binary.Func) (uint32, bool) {
	if in == nil || fn == nil {
		return 0, false
	}
	first := uint32(in.mod.ImportedFuncs())
	for idx := first; idx < first+uint32(len(in.mod.Funcs)); idx++ {
		if f, _ := in.mod.DefinedFunc(idx); f == fn {
			return idx, true
		}
	}
	return 0, false
}

// onlyCallAt answers the index in fn's body of its one unprefixed instruction with opcode op. Unprefixed, because
// a prefixed instruction's Op is its sub-opcode: `i32.atomic.load` is 0xfe 0x10, and 0x10 is `call`.
func onlyCallAt(t *testing.T, in *Instance, idx, op uint32) int {
	t.Helper()
	fn, ok := in.mod.DefinedFunc(idx)
	if !ok {
		t.Fatalf("function %d is not defined", idx)
	}
	at := -1
	for pc, ins := range fn.Body {
		if ins.Prefix == 0 && ins.Op == op {
			if at >= 0 {
				t.Fatalf("function %d has two instructions with opcode %#x, at %d and %d", idx, op, at, pc)
			}
			at = pc
		}
	}
	if at < 0 {
		t.Fatalf("function %d has no instruction with opcode %#x", idx, op)
	}
	return at
}

// TestEveryFrameIsARecordAtAStop is ADR 0162's F1 witness. A guest three frames deep is parked by `Stop` in its
// innermost frame's loop, and a walk of its stack's records names each frame's function, call depth and kind, and
// the pc and label count of the call it is suspended at. The three calls are a `call_indirect`, a `call` to a wasm
// callee and a `call` to a host callee, so a call arm that does not publish fails the records of the frames it
// suspends, by name: `opCallIndirect`'s fails exactly one.
//
// **The innermost frame names its last call, not the back-edge it parked at.** A back-edge poll does not publish
// `pc` (ADR 0162), so the running frame's record says where it was at its last call: here, the host call before
// its loop. Every frame below it is exact, since each is suspended at its call.
//
// **The park is a place, read from the thread, and not a duration.** Word 4 says the guest is past its last call,
// so the only poll left to it is its loop's back-edge, and `Stop` returns nil only once every caller is accounted
// for (ADR 0074). The thread's marks then say how: parked, not blocked in a host call.
//
// NEUTERS, each run (2026-12-06, darwin/arm64):
//   - drop `opCallIndirect`'s `publishCall`, the subject: "record 0 names function 4 at pc 0, depth 0, root, 0
//     labels, want function 4 at pc 3, depth 0, root, 1 labels", and the other two records still match;
//   - `stack.tailRec` leaves the instance and function alone, so a tail call leaves the dying frame's in its
//     record: "record 1 names function 3 at pc 3, depth 1, frame, 2 labels, want function 2 at pc 3, depth 1,
//     frame, 2 labels";
//   - `stack.takeFloorKind` leaves the driver's kind set, so every push takes it: "record 1 names function 2 at pc
//     3, depth 1, root, 2 labels, want function 2 at pc 3, depth 1, frame, 2 labels", and record 2 likewise;
//   - leave `enterFrame`'s pop out on a frame's nil return: the walk at the stop still matches, no frame having
//     returned before it, and "after run returned its stack holds 3 records, want 0".
func TestEveryFrameIsARecordAtAStop(t *testing.T) {
	// The function index space: the import, then the definitions in order.
	const inner, mid, run = 1, 2, 4

	var grabbed atomic.Pointer[stack]
	grab := CanonLowerExtern(ft(nil, nil), func(c *CanonCaller, _ []Value) ([]Value, error) {
		grabbed.Store(c.st)
		return nil, nil
	}, CanonOptions{})
	in := hostLink(t, recordsAtAStopSrc, binary.Features{Threads: true, TailCall: true},
		func(module, name string) (Extern, bool) {
			if module == "env" && name == "grab" {
				return grab, true
			}
			return Extern{}, false
		})

	done := make(chan outcome, 1)
	go func() { done <- callOffGoroutine(in, "run") }()
	returned := false
	// No caller is left inside the guest whatever fails below (grave #599): resume, open the gate, and wait.
	t.Cleanup(func() {
		in.Resume()
		if _, err := in.Invoke("release"); err != nil {
			t.Errorf("opening the gate during cleanup: %v", err)
		}
		if !returned {
			select {
			case <-done:
			case <-time.After(30 * time.Second):
				t.Errorf("run was still inside the guest 30s after the gate opened (grave #599)")
			}
		}
	})

	// The premise, waited on: the guest is past its last call. The deadline is a hang detector only.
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
		t.Fatalf("at the stop the thread has %d callers, %d parked and %d blocked, want 1, 1 and 0: the walk is "+
			"of an agent parked at its loop's back-edge", callers, parked, blocked)
	}

	st := grabbed.Load()
	if st == nil {
		t.Fatal("the guest passed its host call without the host function seeing its stack")
	}
	got, err := walkRecords(st)
	if err != nil {
		t.Fatal(err)
	}
	want := []frameAt{
		{fn: run, pc: onlyCallAt(t, in, run, opCallIndirect) + 1, depth: 0, kind: recRoot, ctrl: 1},
		{fn: mid, pc: onlyCallAt(t, in, mid, opCall) + 1, depth: 1, kind: recFrame, ctrl: 2},
		{fn: inner, pc: onlyCallAt(t, in, inner, opCall) + 1, depth: 2, kind: recFrame, ctrl: 3},
	}
	if bad := recordsDiffer(got, want); len(bad) > 0 {
		t.Errorf("a walk of the parked agent's records does not name its frames (ADR 0162):\n\t%s",
			strings.Join(bad, "\n\t"))
	}

	in.Resume()
	if _, err := in.Invoke("release"); err != nil {
		t.Fatalf("opening the gate: %v", err)
	}
	select {
	case r := <-done:
		returned = true
		if r.err != nil || r.res <= 0 {
			t.Errorf("after the stop, run returned %d, %v; want a positive trip count", r.res, r.err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("run did not return 30s after the gate opened")
	}
	if n := len(st.recs); n != 0 {
		t.Errorf("after run returned its stack holds %d records, want 0: every frame's record is popped", n)
	}
}

// reallocRecordsSrc is a guest whose `run` calls `$f`, which calls the host's `lower` from inside a block, and
// `lower` re-enters the guest through `cabi_realloc` on the same stack. The realloc calls the host's `peek` from
// inside two blocks, and `peek` walks the stack it is called on.
const reallocRecordsSrc = `(module
	(import "env" "lower" (func $lower))
	(import "env" "peek" (func $peek))
	(memory (export "mem") 1)
	(func $f
		(block (call $lower)))
	(func (export "cabi_realloc") (param i32 i32 i32 i32) (result i32)
		(block (block (call $peek)))
		(i32.const 0))
	(func (export "run")
		(call $f)))`

// TestAReallocsRecordsSitAboveItsCallersOnABarrier is ADR 0162's nested driver, read from inside it. A realloc
// runs guest code under a host call on the caller's stack (`CanonCaller.Realloc`), so its records go above the
// adapter's caller's, its floor says why it is there (`recBarrier`), and when it returns the stack holds exactly
// the records it held before. A walk from inside the realloc names the boundary's root, the frame that made the
// host call, and the realloc's barrier, each suspended at its call.
//
// NEUTERS, each run (2026-12-06, darwin/arm64):
//   - `CanonCaller.Realloc` does not set `stack.floorKind`, so its frame is pushed as a call arm's: "record 2 names
//     function 3 at pc 3, depth 2, frame, 2 labels, want function 3 at pc 3, depth 2, barrier, 2 labels".
//   - `stack.takeFloorKind` leaves the boundary's kind set: "record 1 names function 2 at pc 2, depth 1, root, 1
//     labels, want function 2 at pc 2, depth 1, frame, 1 labels".
//   - `enterFrame` does not pop on a frame's nil return: "after the realloc returned the stack holds 3 records, want
//     the 2 it held before". TestReentryOnOneStackKeepsEveryFramesLabels, which re-enters through a realloc at every
//     depth up to six, stays green under it, since nothing it reads is a record.
func TestAReallocsRecordsSitAboveItsCallersOnABarrier(t *testing.T) {
	const f, cabiRealloc, run = 2, 3, 4

	var inside []frameAt
	var insideErr error
	before, after := -1, -1
	realloc := &Extern{}
	lower := CanonLowerExtern(ft(nil, nil), func(c *CanonCaller, _ []Value) ([]Value, error) {
		before = len(c.st.recs)
		if _, err := c.Realloc(0, 0, 1, 0); err != nil {
			return nil, err
		}
		after = len(c.st.recs)
		return nil, nil
	}, CanonOptions{Realloc: realloc})
	peek := CanonLowerExtern(ft(nil, nil), func(c *CanonCaller, _ []Value) ([]Value, error) {
		inside, insideErr = walkRecords(c.st)
		return nil, nil
	}, CanonOptions{})
	in := hostLink(t, reallocRecordsSrc, binary.Features{}, func(module, name string) (Extern, bool) {
		switch {
		case module == "env" && name == "lower":
			return lower, true
		case module == "env" && name == "peek":
			return peek, true
		}
		return Extern{}, false
	})
	exp, ok := in.Export("cabi_realloc")
	if !ok {
		t.Fatal("the guest exports no cabi_realloc")
	}
	*realloc = exp

	if _, err := in.Invoke("run"); err != nil {
		t.Fatalf("run: %v", err)
	}
	if insideErr != nil {
		t.Fatal(insideErr)
	}
	want := []frameAt{
		{fn: run, pc: onlyCallAt(t, in, run, opCall) + 1, depth: 0, kind: recRoot, ctrl: 0},
		{fn: f, pc: onlyCallAt(t, in, f, opCall) + 1, depth: 1, kind: recFrame, ctrl: 1},
		{fn: cabiRealloc, pc: onlyCallAt(t, in, cabiRealloc, opCall) + 1, depth: 2, kind: recBarrier, ctrl: 2},
	}
	if bad := recordsDiffer(inside, want); len(bad) > 0 {
		t.Errorf("a walk from inside a realloc does not name the frames under it (ADR 0162):\n\t%s",
			strings.Join(bad, "\n\t"))
	}
	if before != 2 || after != before {
		t.Errorf("after the realloc returned the stack holds %d records, want the %d it held before", after, before)
	}
}
