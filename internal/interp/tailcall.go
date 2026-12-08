package interp

import (
	"errors"
	"fmt"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// tailRec performs a `return_call*` to a wasm callee: **the dying frame's record is rebuilt in place for the
// callee** ([ADR 0162], F3), and the arm continues the frame loop, which runs it. The record keeps its index, its
// base, its declared results, its depth, its locals mark and its kind (ADR 0026, property 4), and names the
// callee's instance, function and end table at the callee's entry: pc 0, with an empty view at the dying frame's
// label base.
//
// `owner`/`fn`/`ft` come from whichever of `resolveCall`/`resolveCallIndirect`/`resolveCallRef` the opcode used — the
// *same* resolution its non-tail sibling performs, which is 0026 property 1 and is the reference's own construction
// (`eval.ml:282-305` steps the plain opcode and re-tags the resulting `Invoke`).
//
// # The three steps in this order, and the order is load-bearing
//
//  1. **Build the frame first**, which pops the arguments. They are on the stack *above* the base, and they are the
//     one thing in this frame's region that must survive — so they have to be moved into the callee's locals before
//     anything truncates. The build is `pushCall`'s helpers (0026 property 2): `frameFits`, then the dying frame's
//     window of the locals region is released and the callee's taken at the same mark (`takeLocals`), the same frame
//     struct re-initialized (`initFrame`) and the arguments popped into it (`popArgs`). So the reverse-pop order, the
//     v128 two-slot conversion (grave #243), and grave #246's ref-local null fill are inherited rather than
//     re-derived — grave #105's shape, which this package has now paid for three times. **The window can be released
//     first** because the arguments are on the operand stack and not in it, and because the release and the take
//     are both this function's: until F3 the window was released by `invoke`, two Go frames up, after the tail
//     callee had run, so the callee's frame was built on the heap beside it (`buildFrame`, ADR 0143's *"cannot take
//     the dying frame's place without moving it"*).
//
//  2. **Check the stack has not gone below the base**, before truncating. This is not decoration and it is not a copy
//     of `returnFrom`'s check for symmetry's sake: `st.num[:base.num]` when `len(st.num) < base.num` **re-grows the
//     slice within its capacity** and resurrects whatever stale values sat in those slots, so the unvalidated-module
//     case would silently hand the callee a caller's dead operands instead of reporting anything. Same wording
//     discipline as `returnFrom`'s (grave #251): a below-base violation names itself rather than surfacing later as
//     an arity mismatch nobody can trace.
//
//  3. **Truncate to the base**, exactly — no results are preserved, which is the whole difference from
//     `returnFrom`. A `return` truncates *to base plus the results it keeps*; a tail call keeps nothing, because the
//     values it would have kept are the arguments, and step 1 already moved them into the frame. `numSeq` is guarded
//     by `tracking` and `refSeq` is not, matching `returnFrom` for `pushRef`'s reason: `refSeq` is maintained
//     unconditionally, `numSeq` only once something multi-slot has activated tracking (0023, grave #215).
//
// **The dying frame's labels are discarded by the empty view**, so a `try_table` the tail call sat *inside* is gone
// before the callee runs, which is what `try_table.wast:334` asserts: an exception thrown by the tail callee must
// reach the **caller's** handler, never the handler the tail call was written inside. It is the reason the three
// `return_call*` arms deliberately do **not** route through `raiseOrCatch`. The view starts at the dying frame's
// base, where the dying frame's did, so a tail chain of any length holds one frame's labels.
//
// **A tail call allocates what a warm call does**: nothing, unless the callee declares a reference or v128 local,
// whose side arrays `initFrame` still makes per frame (ADR 0143). Until F3 it allocated the heap frame, its numeric
// locals and the `*tailCall` sentinel, and the trampoline's `errors.As` target (ADR 0162's forecast reads four).
//
// # Why the sentinel went, and what option A's objection was
//
// Until F3 a tail call returned `*tailCall`, ADR 0026's fourth control-transfer value, out of the dying frame's
// `runFrame`, and the frame owner `enterFrame` re-entered `runFrame` for the callee: a trampoline at the same Go
// depth. 0026 rejected its option A, rewriting the frame inside `runFrame`, because `return_call` sits inside blocks,
// loops and `if` arms, so the rewrite would have to unwind `ctrl` and reset `pc` from an arbitrary nesting depth,
// which returning got for free. The frame loop gets it for free too: the arm continues the loop, and the loop's
// head reads `pc`, `ctrl` and the rest from the rebuilt record, as it reads them after a call or a return.
//
// [ADR 0162]: ../../docs/decisions/0162-a-wasm-frame-is-a-record-on-its-stack-rather-than-a-go-frame-so-a-call-a-return-and-a-tail-call-are-turns-of-one-frame-loop-and-adr-0026s-option-c-is-taken-on-the-trigger-it-named.md
func (s *stack) tailRec(owner *Instance, fn *binary.Func, ft *binary.FuncType) error {
	total, err := frameFits(fn, ft, s)
	if err != nil {
		return err
	}
	r := &s.recs[len(s.recs)-1]
	locals, base := r.locals, r.base
	s.locals = s.locals[:r.mark]
	num, _ := s.takeLocals(total)
	initFrame(locals, num, ft.Params, fn)
	popArgs(locals, ft, s)
	if len(s.num) < base.num || len(s.refs) < base.ref {
		return fmt.Errorf("%w: tail call with the stack below the frame's own base (%d/%d numeric, %d/%d reference)",
			ErrEngineInvariant, len(s.num), base.num, len(s.refs), base.ref)
	}
	s.num = s.num[:base.num]
	if s.tracking {
		s.numSeq = s.numSeq[:base.num]
	}
	s.refs = s.refs[:base.ref]
	s.refSeq = s.refSeq[:base.ref]
	ends := owner.frameEnds(fn)
	r.pc = 0
	r.ctrl = s.ctrl[base.ctrl:base.ctrl]
	r.ends = ends
	r.owner, r.fn = owner, fn
	return nil
}

// execute is the stack's driver ([ADR 0162], renamed from `enterFrame` in F3): it runs `runFrame` from the floor
// record at the top of the stack until that floor ends, and owns what happens when `runFrame` returns an error
// (`unwind`). `run` (the boundary and `runConst`) and `invoke` (a spawned agent's entry, the start function and a
// canon lower's realloc) push a floor and call this, so every wasm frame on every stack runs in a frame loop some
// driver started, and a realloc's driver is nested on the stack of the frame whose host call it runs under.
//
// # One frame loop for every driver
//
// ADR 0026's property 3 was *one loop, both entry points*: the trampoline that consumed a tail call lived here, so
// `run` and `invoke` could not disagree about what a tail call means. It is now one frame loop, in `runFrame`, for
// every driver: a call pushes a record and continues it, a return pops one and continues it, and a tail call
// rebuilds one and continues it (`tailRec`). There is no sentinel for a driver to consume, so there is no consumer to
// be missing. **The poll that stood at the top of this loop is at the frame loop's head** (`runFrame`), where every
// frame entry, every return to a caller, every tail call's rebuild and every catch's resume passes.
//
// # What does not change across a tail call, and why that is the whole design
//
// A tail call keeps its record's `results`, `refResults`, `depth` and `base` (`tailRec`), which were this loop's
// invariants:
//
//   - **`results`/`refResults` stay the *original* frame's declared arity** (0026 property 4). They are what
//     `returnFrom` truncates to, and a tail call does not change what the caller is waiting for — the callee's own
//     declared results are guaranteed to agree by validation, which is #9's job and not something to re-derive from
//     the callee. Recomputing them per tail call would be the engine deciding an arity question the caller already
//     answered.
//   - **`depth` stays put, and that is the tail call's entire point.** `eval.ml:1080` decrements the budget on `Frame`
//     entry and `:1114` checks it at `Invoke`; a re-tagged `Invoke` lands in the *parent's* instruction list
//     (`:1072-1074`), so the frame that would have been charged is the one being replaced. Incrementing it does
//     **not** make `return_call.wast`'s 1M-deep `even`/`odd` exhaust — that was this comment's original claim and the
//     mutation measured it false, all 141 vectors staying green, because `depth` is invariant along a tail chain and
//     so an inflated one is never *read* until some ordinary call looks at it. The defect is real and the suite is
//     blind to it; TestTailCallConsumesNoBudgetButNestingStillDoes carries the ordinary call that makes it
//     observable.
//   - **The base is captured once, after the original frame's arguments were popped** (`pushCall`), and the rebuild
//     truncates to precisely that height. Until F3 `runFrame` captured it at each entry and the trampoline's
//     re-entry captured the same base by arithmetic; now it is the record's, and it is not re-derived.
//
// The record's owner moves, which is the cross-instance case: a tail call to an imported function must run with the
// *callee's* instance as receiver, or its `memory`/`global.get`/`call` resolve against the wrong module. See
// `resolveCall` on the crossing, and TestTailCallCrossesTheInstanceBoundary on why the corpus cannot see this —
// `return_call.wast:82` does tail-call a `spectest` import, and that import's body is **empty** (`wast.go`'s
// `spectestFields`), so the one cross-instance tail call the suite contains is unobservable by construction.
//
// # The label top and the locals region are put back where a frame ends ([ADR 0143])
//
// A frame's control labels are a view into the stack's label array from the top its caller set, and its numeric
// locals a window of the stack's locals region. **`popCall` puts both back when a frame returns, and `unwind` when
// an error unwinds it**, which is every way a frame ends but a panic (and a panic ends the run, see `stack.ctrl`).
// This loop did it after every `runFrame` return until F3. A tail callee's view starts at the dying frame's base, so
// a tail chain of any length holds one frame's labels (`tailRec`).
//
// # Not a type assertion on the hot path, and no allocation on it
//
// A frame that returns normally never makes `runFrame` return: the frame loop pops it and runs its caller, and only
// the floor's end returns nil here. So a warm call reaches no `errors.As` at all, where the trampoline asked one of
// every non-nil return (ADR 0143 moved its target's declaration after the nil test, since `errors.As(err, &t)` sends
// `t` to the heap). The one `errors.As` left is `unwind`'s, on the error path.
//
// # A continuation instruction is run here, between two runs of the frame loop
//
// The seven stack-switching instructions publish their pc and view into the top record and return `errContOp`. This
// loop runs the instruction (`contOp`: E1's and E2's six execute, and `switch` is declined by name), which leaves
// the next turn set up on the top record, and re-enters `runFrame`, or ends the driver with the error or nil the
// instruction answered. The test sits after the nil test, so a floor's return asks nothing new.
//
// **The arm returns rather than calls because a call in the frame loop perturbed every other arm.** E1's first build
// had the call in the loop. Its `runFrame` on amd64 gained 104 instructions and differed from base in 2084 lines with
// displacements and immediates normalised, which is register renaming throughout. Its A/B on #1526 broke ADR 0164's
// null forecast at membench `InitUnaligned` +1.40% and `V128StoreAligned` +2.06%, with `V128StoreUnaligned` −1.90%
// the other way. Publishing inline and returning still differed in 1150 lines. **This arm, one call to a helper the
// compiler does not inline (`contTurn`) and a return, differs from base in 172 lines**: `st`'s register renamed
// in about ten arms, at base's instruction count to within two. With base's decline text restored in the arm, the
// loop is instruction-identical to base, so those 172 lines are this arm's whole cost to the loop. Whether they cost
// time is the A/B's question, answered on #1526, and not this comment's.
//
// [ADR 0143]: ../../docs/decisions/0143-a-frames-control-labels-and-numeric-locals-live-on-its-stack-beside-its-operands-and-the-frame-owner-gives-them-back-when-the-frame-ends.md
// [ADR 0162]: ../../docs/decisions/0162-a-wasm-frame-is-a-record-on-its-stack-rather-than-a-go-frame-so-a-call-a-return-and-a-tail-call-are-turns-of-one-frame-loop-and-adr-0026s-option-c-is-taken-on-the-trigger-it-named.md
func (s *stack) execute() error {
	for {
		err := runFrame(s)
		if err == nil {
			return nil
		}
		if err == errContOp { //nolint:errorlint // identity is the contract: the arm returns it unwrapped and it never leaves this loop, and errors.Is would add a walk to every throw that reaches here (ThrowAcross8's forecast line).
			var again bool
			if again, err = s.contOp(); again {
				continue
			}
			if err == nil {
				return nil
			}
		}
		var resumed bool
		if resumed, err = s.unwind(err); !resumed {
			return err
		}
	}
}

// unwind is the driver's half of an error ([ADR 0162]'s *Unwinding*): `runFrame` returned err from the frame at the
// top of the stack, and this pops records down to the driver's floor. **A catch across frames happens here, against
// each next record's saved view**, and it answers resumed when one took the error, so the driver re-enters
// `runFrame`, which runs the record the catch wrote. Otherwise it answers the error the floor ends with, or nil when
// a catch's branch to its function body returned from the floor.
//
// # Record by record, down to the floor
//
// For each record it pops it gives back what `popCall` gives back, without the arity check: the label top, the
// locals region, and the frame struct of a frame a call entered. Then, **for an `*Uncaught`, it matches the exception
// against the next record's saved view** (`callFrom`) before it pops that record:
//
//   - a match writes the record: its pc is the catch's branch target and its view is cut to the catch's level, and
//     the frame loop resumes the frame there, through its head's poll;
//   - a catch whose label is that frame's function body is a return from it (`returnCall`), and the frame loop resumes
//     its caller, or the floor has ended;
//   - no match pops that record too, and tries the one below it. So does an error that is not an exception, record
//     by record, and the floor returns it.
//
// The frame the error left was matched before it got here, inline: a frame's own throw by `opThrow`'s and
// `opThrowRef`'s `raiseOrCatch`, and a host callee's error by its call arm's, against the frame's Go-local view. So
// [ADR 0022]'s commitment holds: each frame is matched against exactly its own labels, outward, first match. Until F3
// each driver held one record, its frame's, and this matched once against the caller's record and left a verdict
// for the caller's call arm in `stack.unwound`, two Go frames up; now one driver holds every record down to its floor,
// and it resumes the frame a catch takes itself.
//
// # A floor matches nothing below it
//
// Only a call arm's frame (`recFrame`) has its caller's record below it on its driver's stretch. A `recRoot` is its
// stack's first driver and has no record below; a `recBarrier` is a realloc's (`CanonCaller.Realloc`), whose record
// below is the adapter's caller's with host Go frames between, and that frame's arm gets the realloc's error from its
// host callee and matches it inline. So at a floor the error is returned unmatched, after the floor is popped. Its
// frame struct is its driver's to give back (`popCall`).
//
// # `errors.As`, not a type assertion
//
// A realloc's exception arrives wrapped. `CanonCaller.Realloc` returns the realloc's `*Uncaught` unwrapped, the canon
// function returns it, and `callAdapter` wraps it as `ErrHostTrap: <error>` with both verbs `%w`. The frame whose arm
// called the adapter matches it inline; when nothing there catches it, the driver is here with the wrapped error, and
// a type assertion would let the exception pass every handler further out.
// TestAReallocsThrowIsCaughtThroughItsHostTrapWrapAcrossAFrame is the witness, and the spec lanes cannot see it: no
// vector throws from a realloc.
//
// # The witness is the spec suite's exception vectors, and the record is what they now read
//
// F2's witness (ADR 0162) is the EH lane and the all-gates lane unchanged, and they are. F2's NEUTERS, each run
// (2026-12-06, darwin/arm64) at 88714563, when this matched once against the caller's record:
//   - `publishCall` saves `ctrl[:0]` for the view, so a caller's record holds no handlers: **the EH lane fails 5
//     vectors** (63905 pass, 5 fail, against 63910 and 0), **the all-gates lane 10 more** (12 fail against 2: 9 in
//     `try_table.wast` and 1 in `throw.wast`, each an "uncaught exception"), and the default board, where the gate
//     is off, is unchanged. TestThrowCaughtAcrossACallBoundary reads "invoke: uncaught exception (tag with 0 numeric,
//     0 reference payload values)", TestTailCalleeExceptionEscapesTheTryTableItSatInside's vacuity row reads "caught:
//     uncaught exception …, want the handler to catch", F1's two walks read 0 labels in every record, and the realloc
//     witness's `across` row fails while its `inline` row, a host callee's, passes;
//   - a match writes nothing into the record, so the arm resumes at its call's pc+1 with its whole view: the EH lane
//     fails 3, the all-gates lane 10 (8 in `try_table.wast`, 5 of them "unreachable" and 3 "return with 0 values on
//     this frame's stack, but the function declares 1 results"), and TestThrowCaughtAcrossACallBoundary reads 99 for
//     42.
//
// Re-run at F3 (2026-12-06, darwin/arm64), where this pops every record down to the floor and resumes the frame a
// catch takes itself:
//   - **the first is no longer the isolating edit**, because the view `publishCall` saves (`callFrom` since
//     2026-12-07, for the three call arms) is now also the one the caller resumes with: `ctrl[:0]` there empties
//     every caller's labels after every call, and the default board
//     fails 86 (in `if.wast`, `block.wast`, `loop.wast`, `br_if.wast` and others). Its F3 form leaves the record alone
//     and matches against an empty view of it here (`r.ctrl[:0]`): **the EH lane fails 5** (63905 pass, 5 fail), **the
//     all-gates lane 10 more** (12 fail against 2: 9 in `try_table.wast` and 1 in `throw.wast`), the default board is
//     unchanged, TestThrowCaughtAcrossACallBoundary and TestTailCalleeExceptionEscapesTheTryTableItSatInside's vacuity
//     row read as they did, and the realloc witness's `across` row fails while `inline` passes. F1's two walks pass
//     under it, since the records they read keep their views;
//   - the second reads as it did: the EH lane fails 3, the all-gates lane 10 (8 in `try_table.wast`, 5 "unreachable"
//     and 3 "return with 0 values …"), TestThrowCaughtAcrossACallBoundary reads 99 for 42, and the realloc witness's
//     `across` row reads "engine invariant broken: "across" declares 1 numeric results and left 2 values on the
//     stack".
//
// [ADR 0022]: ../../docs/decisions/0022-an-exception-is-a-tag-plus-a-payload-thrown-values-propagate-as-a-third-error-kind-and-tags-index-like-mems-tables-globals.md
// [ADR 0162]: ../../docs/decisions/0162-a-wasm-frame-is-a-record-on-its-stack-rather-than-a-go-frame-so-a-call-a-return-and-a-tail-call-are-turns-of-one-frame-loop-and-adr-0026s-option-c-is-taken-on-the-trigger-it-named.md
func (s *stack) unwind(err error) (resumed bool, _ error) {
	var u *Uncaught
	for {
		n := len(s.recs) - 1
		top := &s.recs[n]
		s.ctrlTop = top.base.ctrl
		s.locals = s.locals[:top.mark]
		s.recs = s.recs[:n]
		if top.kind != recFrame {
			if top.kind != recCont {
				return false, err
			}
			// A continuation's bottom frame: the error leaves the continuation, which is done, and the unwind goes
			// on in its resumer's records on the fiber it goes back to (ADR 0164 (d)). The frame struct is the
			// continuation's fiber's, so it is given back before the swap. The reference's `Prompt` is transparent
			// to a trap and an exception (`eval.ml`'s `is_jumping` arm), and so is this.
			s.giveFrame(top.locals)
			s.leaveCont()
		} else {
			s.giveFrame(top.locals)
		}
		if !errors.As(err, &u) {
			continue
		}
		// The top record now, which is the popped frame's caller, or the resumer when that frame was a
		// continuation's bottom.
		r := &s.recs[len(s.recs)-1]
		c, cerr := r.owner.catchThrown(s, r.ctrl, u)
		switch {
		case cerr != nil:
			err = cerr
		case !c.Matched:
		case c.IsReturn:
			again, rerr := s.returnCall() // r is the top record, the frame the catch is in
			if rerr != nil {
				err = rerr
				continue
			}
			return again, nil
		default:
			r.pc, r.ctrl = c.PC, r.ctrl[:c.Level]
			return true, nil
		}
	}
}
