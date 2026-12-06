package interp

import (
	"errors"
	"fmt"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// tailCall is decision 0026's fourth control-transfer value: the frame that just executed a
// `return_call*` is *finished*, and the callee it named must run **in its place** rather than above
// it.
//
// # Why a sentinel rather than a rewrite of the dispatch loop
//
// 0026 option A was to keep the frame and overwrite its `fn`/`locals`/`pc` in place, inside
// `runFrame`. It loses on the fact that a tail call is not always reached from the top of a
// `runFrame` body: `return_call` sits inside blocks, loops, and `if` arms (`return_call.wast`'s
// `even`/`odd` pair tail-calls from inside `(if (result i32) … (else …))`), so the rewrite would have
// to unwind `ctrl` and reset `pc` from an arbitrary nesting depth — the same unwinding a `return`
// already gets for free by *returning*. Returning a value is how this package already leaves a frame
// from arbitrary depth, three times over: `ErrNotValidated` for the layering debt, `*Trap`, and
// 0022's `*thrown`/`*Uncaught`. This is the fourth, and it is deliberately shaped like the third —
// an `error` that a specific `errors.As` recognizes and everything else propagates untouched. Since
// ADR 0143 it is asked only of a non-nil return, for the allocation `enterFrame` explains.
//
// # It must never escape, and the message says so rather than apologising
//
// Every path that can produce one is inside a `runFrame` that some `enterFrame` is driving (the two
// entry points, `run` and `invoke`), so a `tailCall` reaching a user is an engine bug and not a
// module's fault. The rendering therefore names the engine, in the register `funcRefTarget`'s
// unreachable branch uses: reported as an error rather than a panic (grave 0003's rule — this
// asserts a property of *sibling* functions, and a future arm could falsify it silently), but worded
// so nobody mistakes it for a verdict about the module.
//
// The fields are what `enterFrame` needs to re-enter and nothing else. In particular there is **no
// `ft`**: `tailFrom` has already built the frame by the time it makes one of these, so the callee's
// type has been fully consumed and carrying it would be a field kept alive for a format string —
// which later reads as load-bearing. `fn.TypeIndex` is the value the engine actually used, so it is
// the value the message quotes (grave #36).
type tailCall struct {
	inst   *Instance
	fn     *binary.Func
	locals *frame
}

func (t *tailCall) Error() string {
	return fmt.Sprintf(
		"internal: a tail-call sentinel escaped its frame owner (callee is type %d of the callee's own module) — this is an engine bug, not a fault in the module",
		t.fn.TypeIndex)
}

// tailFrom performs a `return_call*`: build the callee's frame from the arguments on the stack, drop
// everything this frame put there, and hand the callee back to whoever owns the frame.
//
// `target`/`fn`/`ft` come from whichever of `resolveCall`/`resolveCallIndirect`/`resolveCallRef` the
// opcode used — the *same* resolution its non-tail sibling performs, which is 0026 property 1 and is
// the reference's own construction (`eval.ml:282-305` steps the plain opcode and re-tags the
// resulting `Invoke`). `base` is the dying frame's own entry height, captured by `runFrame`.
//
// # The three steps in this order, and the order is load-bearing
//
//  1. **Build the frame first**, which pops the arguments. They are on the stack *above* `base`, and
//     they are the one thing in this frame's region that must survive — so they have to be moved
//     into the callee's locals before anything truncates. `buildFrame` is the same code `invoke`
//     uses (0026 property 2), so the reverse-pop order, the v128 two-slot conversion (grave #243),
//     and grave #246's ref-local null fill are inherited rather than re-derived — grave #105's
//     shape, which this package has now paid for three times.
//
//  2. **Check the stack has not gone below `base`**, before truncating. This is not decoration and
//     it is not a copy of `returnFrom`'s check for symmetry's sake: `st.num[:base.num]` when
//     `len(st.num) < base.num` **re-grows the slice within its capacity** and resurrects whatever
//     stale values sat in those slots, so the unvalidated-module case would silently hand the callee
//     a caller's dead operands instead of reporting anything. Same wording discipline as
//     `returnFrom`'s (grave #251): a below-base violation names itself rather than surfacing later
//     as an arity mismatch nobody can trace.
//
//  3. **Truncate to `base`**, exactly — no results are preserved, which is the whole difference from
//     `returnFrom`. A `return` truncates *to base plus the results it keeps*; a tail call keeps
//     nothing, because the values it would have kept are the arguments, and step 1 already moved
//     them into the frame. `numSeq` is guarded by `tracking` and `refSeq` is not, matching
//     `returnFrom` for `pushRef`'s reason: `refSeq` is maintained unconditionally, `numSeq` only
//     once something multi-slot has activated tracking (0023, grave #215).
//
// The dying frame's `ctrl` is discarded by construction — it is a local of the `runFrame` that is
// returning — so a `try_table` the tail call sat *inside* is gone before the callee runs, which is
// what `try_table.wast:334` asserts: an exception thrown by the tail callee must reach the
// **caller's** handler, never the handler the tail call was written inside. That is a property of
// returning rather than something this function arranges, and it is the reason the three
// `return_call*` arms deliberately do **not** route through `raiseOrCatch`. Since ADR 0143 `ctrl`
// is a view into the stack's label array, and `enterFrame` puts the label top back before the
// callee enters, so the callee's view starts where the dying frame's did.
func tailFrom(target *Instance, fn *binary.Func, ft *binary.FuncType, st *stack, base frameBase) error {
	locals, err := buildFrame(fn, ft, st)
	if err != nil {
		return err
	}
	if len(st.num) < base.num || len(st.refs) < base.ref {
		return fmt.Errorf("%w: tail call with the stack below the frame's own base (%d/%d numeric, %d/%d reference)",
			ErrEngineInvariant, len(st.num), base.num, len(st.refs), base.ref)
	}
	st.num = st.num[:base.num]
	if st.tracking {
		st.numSeq = st.numSeq[:base.num]
	}
	st.refs = st.refs[:base.ref]
	st.refSeq = st.refSeq[:base.ref]
	return &tailCall{inst: target, fn: fn, locals: locals}
}

// enterFrame runs a frame and re-enters on each tail call it makes — 0026's trampoline, and the
// **one** place a `tailCall` is consumed.
//
// # One loop, both entry points
//
// `run` (the boundary and the const-expression callers) and `invoke` (every wasm-level call) are the
// only two ways a frame is entered, and both go through here (0026 property 3). A second consumer
// would be a second place that decides what a tail call means; and a *missing* one would be worse
// than a bug, because the sentinel would propagate outward as an ordinary error and a tail call
// would read to the harness as a failed call.
//
// # What does not change across an iteration, and why that is the whole design
//
// `results`, `refResults`, and `depth` are the loop's invariants:
//
//   - **`results`/`refResults` stay the *original* frame's declared arity** (0026 property 4). They
//     are what `returnFrom` truncates to, and a tail call does not change what the caller is waiting
//     for — the callee's own declared results are guaranteed to agree by validation, which is #9's
//     job and not something to re-derive here from `t.fn`. Recomputing them per iteration would be
//     the engine deciding an arity question the caller already answered.
//   - **`depth` stays put, and that is the tail call's entire point.** `eval.ml:1080` decrements the
//     budget on `Frame` entry and `:1114` checks it at `Invoke`; a re-tagged `Invoke` lands in the
//     *parent's* instruction list (`:1072-1074`), so the frame that would have been charged is the
//     one being replaced. Incrementing here does **not** make `return_call.wast`'s 1M-deep
//     `even`/`odd` exhaust — that was this comment's original claim and the mutation measured it
//     false, all 141 vectors staying green, because `depth` is invariant along a tail chain and so
//     an inflated one is never *read* until some ordinary call looks at it. The defect is real and
//     the suite is blind to it; TestTailCallConsumesNoBudgetButNestingStillDoes carries the ordinary
//     call that makes it observable.
//   - **The frame base is not here at all**, which is stronger than 0026 forecast. `runFrame`
//     captures it from `len(st.num)`/`len(st.refs)` at entry (grave #251), and `tailFrom` truncated
//     to precisely that height — so the next iteration's capture is the same base by arithmetic
//     rather than by an argument being threaded correctly. A base parameter would be one fact in two
//     places, which is the drift shape this package files tripwires against.
//
// `owner` moves and `in` does not, which is the cross-instance case: a tail call to an imported
// function must run with the *callee's* instance as receiver, or its `memory`/`global.get`/`call`
// resolve against the wrong module. See `resolveCall` on the crossing, and
// TestTailCallCrossesTheInstanceBoundary on why the corpus cannot see this — `return_call.wast:82`
// does tail-call a `spectest` import, and that import's body is **empty** (`wast.go`'s
// `spectestFields`), so the one cross-instance tail call the suite contains is unobservable by
// construction.
// # SP-1's call-site poll is here, and this loop is a back-edge `runFrame` cannot see
//
// Contract §3 SP-1 names *"loop back-edges and call sites"*, and this is the funnel every call entry
// passes through — `invoke` for `call`/`call_indirect`/`call_ref`, and `run` for the boundary. The poll
// is unconditional rather than predicated: there is no cheaper test at a call, and a call is already
// paying frame construction, so an atomic load is not the term that matters.
//
// **The more important half is the trampoline.** A guest recursing by tail call spins *this* `for`,
// not `runFrame`'s, and a tail chain assigns `pc` nowhere at all — `return_call.wast`'s 1M-deep
// `even`/`odd` is exactly that shape. So a poll placed only at [ADR 0059]'s fourteen `pc` sites would
// leave a tail-recursive guest unstoppable, which is SP-1's bound failing on the one program shape
// 0026 added. The poll at the top of the loop body covers the call *and* every re-entry.
//
// What is **not** covered here is a thread blocked in a *host* call: that is SP-2's clause, it needs a
// boundary that observes the stop rather than a poll, and it is stated as absent rather than implied
// by this one's presence.
//
// # The label top every frame leaves is put back here ([ADR 0143])
//
// A frame's control labels are a view into the stack's label array from `st.ctrlTop` at its entry,
// and it raises the top before each call it makes. **This loop puts the top back after every
// `runFrame` return**: its END, a `return`, a trap, an uncaught exception and a tail-call sentinel
// alike, which is every way a frame ends but a panic (and a panic ends the run, see `stack.ctrl`).
// `runFrame` has no other caller, so no arm of it needs to restore the top. The dying frame's labels
// themselves are discarded as they always were — ADR 0026's *discarded with it, for free*, its `ctrl`
// being a local of a `runFrame` that has returned — and the put-back starts a tail callee where the
// dying frame started, so a tail chain of any length holds one frame's labels.
//
// # Every frame it runs has a record on the stack ([ADR 0162])
//
// **The frame's record is pushed once, before the loop, and popped when the frame ends**, beside the label
// top's put-back, so a frame has a record for as long as it runs, however it ends but a panic. The push is
// before the poll, so a stop that parks the agent at a frame's entry finds that frame's record. A tail call
// rewrites the record in place (`tailRec`): it keeps its index, its depth and its kind, and names the callee's
// function and instance at the callee's entry, at pc 0 with no labels. A call made under the frame, by a call
// arm or by a realloc under a host call, pushes above it and is popped before control returns to it.
//
// **Pushed before the loop, with a full array leaving through `enterFrameGrown`, which is part of the repair
// for #1521's cost, read from the compiler's code.** A push in the loop that grew a full array and fell through
// held the arguments live across the grow's call, and the register allocator placed their spills on the path
// every call takes, so the fast path paid the slow path's. Returning through `enterFrameGrown`, which grows the
// array and enters again, leaves the fast path no call before `runFrame`'s but the poll's, whose spills stay on
// its own slow path. A tail call needs no push, its record being the dying frame's.
//
// The kind is why the frame is on the stack: `recRoot` for a stack's first driver (`run`, a spawned agent's
// entry and the start function), `recBarrier` for a realloc, and `recFrame` for a call arm. A driver says it
// through `stack.floorKind`, which the push takes (`stack.takeFloorKind`), and a call arm says nothing.
//
// # The sentinel is looked for only on a non-nil return
//
// `errors.As(err, &t)` takes `&t` as an `any`, so escape analysis moves `t` to the heap where it is
// declared. Declared before the nil test, as it was until ADR 0143, that was **one allocation on every
// frame entry**, not only on the error return 0026's cost paragraph priced (0143 counted it as one of a
// warm call's nine). Declared after it, a frame that returns nil pays nothing, and a trap, an exception
// or a tail call pays it beside what it already allocates. A type assertion would not allocate either,
// and `errorlint` refuses one on an error, rightly: it would stop matching the day a path wrapped the
// sentinel.
//
// [ADR 0059]: ../../docs/decisions/0059-the-safepoint-poll-is-guarded-at-the-pc-assignment-because-a-back-edge-is-a-runtime-comparison-and-straight-line-code-pays-nothing.md
// [ADR 0143]: ../../docs/decisions/0143-a-frames-control-labels-and-numeric-locals-live-on-its-stack-beside-its-operands-and-the-frame-owner-gives-them-back-when-the-frame-ends.md
// [ADR 0162]: ../../docs/decisions/0162-a-wasm-frame-is-a-record-on-its-stack-rather-than-a-go-frame-so-a-call-a-return-and-a-tail-call-are-turns-of-one-frame-loop-and-adr-0026s-option-c-is-taken-on-the-trigger-it-named.md
func (in *Instance) enterFrame(fn *binary.Func, locals *frame, st *stack, results, refResults, depth int) error {
	recs, i := st.recs, len(st.recs)
	if i >= cap(recs) {
		return in.enterFrameGrown(fn, locals, st, results, refResults, depth)
	}
	st.recs = st.recs[:i+1]
	recs[:i+1][i].enter(in, fn, depth, st.takeFloorKind())
	owner := in
	ctrlTop := st.ctrlTop
	st.roomForLabels(ctrlTop)
	for {
		st.t.poll()
		err := owner.runFrame(fn, locals, st, results, refResults, depth)
		// NEUTER, run (2026-11-29, darwin/arm64): put the top back only when err is nil, and
		// TestATailChainHoldsOneFramesLabels reads the label array at cap 262144 against a one-call chain's 32, while
		// the board and every gate lane stay green.
		st.ctrlTop = ctrlTop
		// NEUTER, run (2026-11-29, darwin/arm64): `var t *tailCall` and errors.As ahead of this test, as before ADR
		// 0143, and TestAWarmCallAllocatesNoLabelsOrLocals reads 1.00 allocations a call.
		if err == nil {
			st.popRec()
			return nil
		}
		var t *tailCall
		if !errors.As(err, &t) {
			st.popRec()
			return err
		}
		owner, fn, locals = t.inst, t.fn, t.locals
		st.tailRec(owner, fn)
	}
}

// enterFrameGrown is `enterFrame` when the stack's record array is full: it grows the array (`growRecs`) and enters
// the frame there.
func (in *Instance) enterFrameGrown(fn *binary.Func, locals *frame, st *stack, results, refResults, depth int) error {
	st.growRecs()
	return in.enterFrame(fn, locals, st, results, refResults, depth)
}
