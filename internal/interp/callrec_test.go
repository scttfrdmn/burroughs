// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"errors"
	"fmt"
	"runtime"
	"slices"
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
// NEUTERS, each run (2026-12-06, darwin/arm64), at F1 and again at F3 (#1523), where a record is what the frame
// loop runs and not only what a walk reads, so three of the four fail harder than they did:
//   - drop `opCallIndirect`'s `publishCall`, the subject: "record 0 names function 4 at pc 0, depth 0, root, 0
//     labels, want function 4 at pc 3, depth 0, root, 1 labels", and the other two records still match. At F3 the
//     caller also resumes from that record, at pc 0, so `run` re-runs its body once the gate opens and "run did not
//     return 30s after the gate opened". Re-run (2026-12-07) since the arm's publish is `callFrom`'s: keep its raise
//     and its depth and drop the store, and this test reads both as above, while the package's run hangs in
//     TestBulkTableCopyHandlesOverlapInBothDirections, whose `call_indirect` caller resumes at pc 0 on every return;
//   - `stack.tailRec` leaves the instance and function alone. At F1 the dying frame's stayed in the record: "record
//     1 names function 3 at pc 3, depth 1, frame, 2 labels, want function 2 at pc 3, depth 1, frame, 2 labels". At
//     F3 the frame loop runs the dying function again, so the guest never reaches its loop: "the guest did not
//     reach its loop within 10s, so there is no stop to walk";
//   - a push takes the wrong kind (at F1, `stack.takeFloorKind` left the driver's kind set, and records 1 and 2
//     read root; at F3, `call` pushes `recRoot`): "record 2 names function 1 at pc 4, depth 2, root, 3 labels, want
//     function 1 at pc 4, depth 2, frame, 3 labels", and since a floor ends its driver, its return ends `run`'s
//     early: "after run returned its stack holds 2 records, want 0";
//   - a floor's record is not popped (at F1, `enterFrame`'s pop left out on a frame's nil return; at F3, `popCall`
//     returns at a floor before it pops): the walk at the stop still matches, and "after run returned its stack
//     holds 1 records, want 0" (3 at F1, where every record was its own driver's floor).
//
// **On the interpreter, in a tagged build too (ADR 0208, C2 of #1933).** A record is the interpreter's frame, and a
// compiled frame is not one: the walk over compiled frames is S-3's row on #1948, whose status is *cannot*. Until C2
// the tier declined this guest by its canon import. Since C2 it compiles, and every record read 'missing'. So the
// tier is off here, as #1923 turned it off for the tear controls. The tier reads BURROUGHS_COMPILER at each
// instantiation, and a default build ignores it.
func TestEveryFrameIsARecordAtAStop(t *testing.T) {
	t.Setenv("BURROUGHS_COMPILER", "0")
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
// NEUTERS, each run (2026-12-06, darwin/arm64), at F1 and again at F3 (#1523):
//   - the realloc's floor is pushed as a call arm's frame (at F1, `CanonCaller.Realloc` did not set
//     `stack.floorKind`): "record 2 names function 3 at pc 3, depth 2, frame, 2 labels, want function 3 at pc 3,
//     depth 2, barrier, 2 labels". At F3 (`Realloc` passes `recFrame`) the kind is control flow: the realloc's
//     return does not end its driver, which runs on into the records below it, across the host call's Go frames,
//     and `Invoke` re-panics an "index out of range [-1]" from `stack.unwind` before the walk is read;
//   - a call arm's push takes a floor's kind (at F1, `stack.takeFloorKind` left the boundary's set; at F3, `call`
//     pushes `recRoot`): "record 1 names function 2 at pc 2, depth 1, root, 1 labels, want function 2 at pc 2,
//     depth 1, frame, 1 labels";
//   - a floor's record is not popped (at F1, `enterFrame` did not pop on a frame's nil return; at F3, `popCall`
//     returns at a floor before it pops): "after the realloc returned the stack holds 3 records, want the 2 it held
//     before". TestReentryOnOneStackKeepsEveryFramesLabels, which re-enters through a realloc at every depth up to
//     six, stays green under it at both, since nothing it reads is a record.
//
// **On the interpreter, in a tagged build too,** for TestEveryFrameIsARecordAtAStop's reason. Compiled, every record
// read 'missing', and the stack held 0 records before the realloc, where the interpreter's holds 2.
func TestAReallocsRecordsSitAboveItsCallersOnABarrier(t *testing.T) {
	t.Setenv("BURROUGHS_COMPILER", "0")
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

// ADR 0162's F2: a catch across frames reads the caller's record (`stack.unwind`).

// reallocThrowSrc is a guest whose `cabi_realloc` throws `$e` with a payload of 7, under the host's `lower`, a canon
// lower whose function calls the realloc. `$mid` calls `lower` with no handler of its own and then sets `$after`;
// `across` calls `$mid` inside a handler for `$e`, and `inline` calls `lower` inside one. `escapes` calls `$mid` with
// no handler anywhere.
const reallocThrowSrc = `(module
	(import "env" "lower" (func $lower))
	(tag $e (param i32))
	(memory (export "mem") 1)
	(global $after (mut i32) (i32.const 0))
	(func (export "cabi_realloc") (param i32 i32 i32 i32) (result i32)
		(throw $e (i32.const 7)))
	(func $mid
		(call $lower)
		(global.set $after (i32.const 1)))
	(func (export "across") (result i32)
		(block $h (result i32)
			(try_table (catch $e $h)
				(call $mid))
			(i32.const 99)))
	(func (export "inline") (result i32)
		(block $h (result i32)
			(try_table (catch $e $h)
				(call $lower))
			(i32.const 99)))
	(func (export "escapes")
		(call $mid))
	(func (export "after") (result i32)
		(global.get $after)))`

// TestAReallocsThrowIsCaughtThroughItsHostTrapWrapAcrossAFrame is #1521's hazard 4, which F2 owed a witness: an
// exception a realloc throws reaches the frames above it wrapped, so the `errors.As` the catch across frames finds it
// with is load-bearing. Nothing drove that path before this.
//
// **What the code does, read before the witness was written.** `CanonCaller.Realloc` runs the realloc under a barrier
// record, which matches nothing below it (`stack.unwind`), so the realloc's `*Uncaught` comes back out of `Realloc`
// itself; the canon function returns it; and `callAdapter` wraps it as `ErrHostTrap: <error>`, with both verbs `%w`.
// The frame whose arm called the adapter matches it inline, against its own view (the arm's `raiseOrCatch`, a host
// callee; `catchAtCall` until F3). When
// nothing there catches it, that frame's driver matches it against its caller's record, through the wrap. So the
// engine catches a realloc's exception like any callee's, at the nearest handler outward, and that is what this
// witnesses. Whether a component's realloc may throw at all is the component model's question, and not this one: the
// component package's realloc wrappers return the error as `Realloc` gave it, as the canon function here does.
//
// Three rows:
//   - across: the handler is in `across`, one frame out from `$mid`, whose arm called the adapter. It is matched by
//     `$mid`'s driver against `across`'s record, through the wrap, and `$mid` does not resume (`$after` stays 0);
//   - inline: the handler is in the frame whose arm called the adapter, and is matched there, against the arm's view;
//   - escapes: no handler anywhere, and `Invoke` returns the exception, wrapped. This row reads the premise the other
//     two rest on: the realloc's error is the `*Uncaught` itself, and what leaves the adapter is not, but wraps it.
//
// It passes at 63d36bda too, before F2, when the arms matched a callee's exception against their own `ctrl`, also by
// `errors.As`: F2 moved the match and kept what it does.
//
// NEUTERS, each run (2026-12-06, darwin/arm64), at F2 and again at F3 (#1523), with the same readings:
//   - `stack.unwind` finds the exception by a type assertion, `err.(*Uncaught)`: "across: host function trapped:
//     uncaught exception (tag with 1 numeric, 0 reference payload values), want the realloc's exception caught by the
//     handler one frame out from the adapter's caller, matched against its record through the wrap", and `inline`
//     passes. The default board, the EH lane and the all-gates lane are unchanged under it, so this is the one witness
//     of that site;
//   - a host callee's error is not matched inline (at F2, `catchAtCall` answered it with no match; at F3, `call`'s
//     arm returns it without `raiseOrCatch`): "inline: host function trapped: uncaught exception (…), want the
//     realloc's exception caught by the handler in the adapter's caller, matched inline against its own view", and
//     `across` passes, its handler being found by the driver against `across`'s record;
//   - the match across frames sees an empty view: `across` fails as under the first, and `inline` passes, since a host
//     callee's error is matched against the arm's local view and not its record. At F2 the neuter was `publishCall`
//     saving an empty view. At F3 that view is also the one the caller resumes with, so the same edit empties every
//     caller's labels after a call and fails 86 vectors of the default board; the F3 form leaves the record alone and
//     has `stack.unwind` match against an empty view of it.
func TestAReallocsThrowIsCaughtThroughItsHostTrapWrapAcrossAFrame(t *testing.T) {
	var fromRealloc error
	realloc := &Extern{}
	lower := CanonLowerExtern(ft(nil, nil), func(c *CanonCaller, _ []Value) ([]Value, error) {
		_, err := c.Realloc(0, 0, 1, 0)
		fromRealloc = err
		return nil, err
	}, CanonOptions{Realloc: realloc})
	in := hostLink(t, reallocThrowSrc, ehGate, func(module, name string) (Extern, bool) {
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

	// escapes: the premise.
	_, err := in.Invoke("escapes")
	var fromAdapter, fromRealloc0 *Uncaught
	if !errors.As(err, &fromAdapter) || !errors.Is(err, ErrHostTrap) {
		t.Fatalf("escapes: Invoke returned %v (%T), want the realloc's exception wrapped in ErrHostTrap", err, err)
	}
	if got := fmt.Sprintf("%T", err); got == fmt.Sprintf("%T", fromAdapter) {
		t.Fatalf("escapes: Invoke returned the exception unwrapped (%s): the premise that it arrives wrapped is false, "+
			"and the rows below would pass under a type assertion", got)
	}
	if !errors.As(fromRealloc, &fromRealloc0) || fmt.Sprintf("%T", fromRealloc) != fmt.Sprintf("%T", fromRealloc0) ||
		fromRealloc0.exc != fromAdapter.exc {
		t.Fatalf("escapes: Realloc returned %v (%T), want the exception Invoke returned, unwrapped", fromRealloc,
			fromRealloc)
	}

	for _, row := range []struct{ name, why string }{
		{"across", "the handler one frame out from the adapter's caller, matched against its record through the wrap"},
		{"inline", "the handler in the adapter's caller, matched inline against its own view"},
	} {
		out, err := in.Invoke(row.name)
		if err != nil {
			t.Errorf("%s: %v, want the realloc's exception caught by %s", row.name, err, row.why)
			continue
		}
		if len(out) != 1 || out[0].Bits != 7 {
			t.Errorf("%s: returned %v, want 7, the payload, from %s", row.name, out, row.why)
		}
	}
	if out, err := in.Invoke("after"); err != nil || len(out) != 1 || out[0].Bits != 0 {
		t.Errorf("after: %v, %v, want 0: $mid resumed after its adapter call threw, which the handler in its caller "+
			"should have unwound", out, err)
	}
}

// ADR 0162's F3: a wasm call is a turn of the frame loop, not a Go call.

// goStackDepthSrc is a countdown that calls the host's `probe` from its deepest frame: `c n` is n+1 nested wasm
// frames, `c` and n frames of `$d`, with the host call made from the last.
const goStackDepthSrc = `(module
	(import "env" "probe" (func $probe))
	(func $d (param i64)
		(if (i64.eqz (local.get 0))
			(then (call $probe))
			(else (call $d (i64.sub (local.get 0) (i64.const 1))))))
	(func (export "c") (param i64)
		(call $d (local.get 0))))`

// TestGoStackIsFlatInWasmDepth is ADR 0162's F3 witness: the Go stack under a host call made at wasm depth 9000 is
// the Go stack under one made at depth 10. Until F3 each wasm call nested four Go frames (`call`, `invoke`,
// `enterFrame`, `runFrame`), so the Go stack was what wasm depth spent.
//
// **The read is the Go frames on the probing goroutine, by function, and not a byte count.** A Go function's frame
// is a fixed size, so two stacks holding the same functions in the same order hold the same bytes, and this reads
// that from `runtime.Callers`, which walks exactly the goroutine the host call runs on. The byte metrics the runtime
// publishes (`/memory/classes/heap/stacks:bytes`, `MemStats.StackInuse`) are process-wide and count stack spans
// reserved rather than used, so a span another test grew and freed can stand in for this one's growth, and a
// recursion could read flat there. The two depths bracket the budget's range: 10 is shallow, and 9000 is within
// a thousand frames of `callBudget`.
//
// It reads 13 frames at both depths at F3's head, and the count is logged rather than pinned, since it is the call
// path's shape and not this witness's subject.
//
// NEUTER, run (2026-12-06, darwin/arm64): route `call`'s wasm callee back through `invoke` with a barrier floor, so
// each wasm call runs a nested driver as it did before F3: "at wasm depth 9000 the probe's goroutine holds 36017 Go
// frames, and 57 at depth 10", the deepest of them `call`, `runFrame`, `execute`, `invoke` repeating. Of the
// package's other tests only F1's two record walks fail under it, each on the kind it reads ("barrier, … want …
// frame"), which is the neuter's own floor and not the recursion.
func TestGoStackIsFlatInWasmDepth(t *testing.T) {
	var frames []string
	probe := HostExtern(ft(nil, nil), func(_ *Caller, _ []Value) ([]Value, error) {
		pcs := make([]uintptr, 1<<17)
		pcs = pcs[:runtime.Callers(1, pcs)]
		frames = frames[:0]
		it := runtime.CallersFrames(pcs)
		for {
			f, more := it.Next()
			frames = append(frames, f.Function)
			if !more {
				break
			}
		}
		return nil, nil
	})
	in := hostLink(t, goStackDepthSrc, binary.Features{}, hostImports(map[string]Extern{"probe": probe}))

	at := func(depth uint64) []string {
		t.Helper()
		frames = nil
		if _, err := in.Invoke("c", Value{Type: binary.I64, Bits: depth}); err != nil {
			t.Fatalf("c %d: %v", depth, err)
		}
		if len(frames) == 0 {
			t.Fatalf("c %d returned without the probe running", depth)
		}
		return slices.Clone(frames)
	}
	shallow, deep := at(10), at(9000)
	t.Logf("the probe's goroutine holds %d Go frames at wasm depth 10 and %d at depth 9000", len(shallow), len(deep))
	if !slices.Equal(shallow, deep) {
		t.Errorf("at wasm depth 9000 the probe's goroutine holds %d Go frames, and %d at depth 10: a wasm call nests "+
			"Go frames, so the Go stack is what wasm depth spends (ADR 0162, F3).\n\tthe deepest 12 at depth 9000:\n\t%s",
			len(deep), len(shallow), strings.Join(deep[:min(12, len(deep))], "\n\t"))
	}
}
