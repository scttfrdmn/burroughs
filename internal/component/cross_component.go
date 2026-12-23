// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync/atomic"

	bin "github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// A cross-component call: a `canon lower` whose callee is another component's `canon lift` (#888).
//
// # Why this is an adapter and not new subtask machinery
//
// The model's `canon_lower` ends `subtask.on_cancel = callee(on_start, on_resolve)` (definitions.py
// def:canon_lower:"subtask.on_cancel = callee(on_start, on_resolve)"), where the callee is a **`FuncInst = Callable[[OnStart, OnResolve], OnCancel]`** (def:FuncInst) —
// and `Store.lift` produces exactly that from a core func (def:Store.lift). So the model has this same seam,
// and the lift side of it is already a function of the lower's two callbacks.
//
// **Burroughs' `asyncLowerImpl` is already that type**, with a caller threaded through. Everything
// `asyncLowerFunc` does — STARTING→STARTED on `onStart`, the cancel arm of `onResolve` picking
// CANCELLED_BEFORE_STARTED vs CANCELLED_BEFORE_RETURNED, lowering a result to the retptr, registering the
// subtask and packing `[state | subtaski<<4]` for a callee that has not resolved — is unchanged. The work
// is one adapter, and the measured recon on #888 is what established that rather than a guess.
//
// # What was actually missing, and it was not the subtask protocol
//
// `coreDef.lowerName` is a *host-impl lookup key* derived from `cf.stubName`, so it is populated only when
// the callee is an **unfilled import**. A lower whose callee was a real component func fell through to a
// bare `coreDef{stub: true}` that recorded nothing, every downstream lookup then ran with an empty key,
// and the call refused with `import ::run is not provided (stub host)` — which reads as "the composition
// did not wire the import" and was not that at all. The import resolved fine, to the child's lift; the
// **lower** could not express a non-host callee. `coreDef.lowerCallee` is that expression.

// bindCrossComponent binds a lower whose callee is a sibling component's func.
//
// # Both sorts are handled here, because the hole was sort-agnostic
//
// The fall-through this replaces did not look at `cn.Opts.Async`, so a **sync** guest-to-guest call was
// equally unreachable — and nothing exercised either, because the composed artefacts in the tree asserted
// load and instantiate only. Fixing one sort and leaving the other would leave the same defect behind a
// narrower door, so the sync arm is here too even though #888's subject is the async one.
func (w *walker) bindCrossComponent(d coreDef, m *bin.Module, mod, name string) (interp.Extern, bool) {
	callee := d.lowerCallee
	opts := interp.CanonOptions{Memory: d.lowerMem, Realloc: d.lowerRealloc, StringEncoding: d.lowerEnc}

	ft, ok := funcImportType(m, mod, name)
	if !ok {
		return interp.Extern{}, false
	}

	// **A handle crosses by moving between the two instances' tables, or not at all** (#1281,
	// cross_handles.go). Every arm below passed it as a word, so the callee read the caller's index in its own
	// table: `xc-own-param.wasm`'s child wrote to its own stderr where wasmtime 49.0.3 writes to the stdout
	// handle the parent passed. An own of a host resource moves on the sync arm; every other handle, and an
	// own on any other arm, is refused here by name.
	handles, herr := crossHandlesOf(callee)
	refuseHandles := func(ft bin.FuncType, err error) (interp.Extern, bool) {
		return w.lowerExtern(ft, func(_ *interp.CanonCaller, _ []interp.Value) ([]interp.Value, error) {
			return nil, err
		}, opts), true
	}

	if !d.async {
		// A sync cross-component call. A sync-typed sync callee runs inline, below: the caller blocks for it on this
		// goroutine, which is what sync means, so no goroutine and no subtask.
		//
		// # A callee that can block runs off this goroutine, and the caller waits for it (ADR 0192)
		//
		// An async lift, and an async-typed sync lift, may not resolve in their first segment. The reference's
		// `canon_lower` then waits, `thread.wait_until(subtask.resolved)` (def:canon_lower), judged by the caller's
		// sync tail. syncLowerOfAsyncLift starts the callee as an async lower starts it and waits as ADR 0126's
		// blocking sync lower waits.
		//
		// **Running the callee here was what the earlier refusal guarded against, and it was right to.** The
		// transitive half of the `c.Blocking` audit (§5 H-1, grave #892's slice) found that `invokeWith` would run an
		// async callee's whole callback loop on this goroutine, its park included, with the agent inside guest
		// execution and unmarked. Wrapping that in `c.Blocking` would have marked running guest code as host code
		// for a concurrent `Stop`. So the arm refused an async callee by name. Its stated premise, *"the lower must
		// match the import's asyncness"*, was not the reference's rule: the suite's `sync-calls-async-*` rows assert
		// the opposite (#1675). The wait's arm runs no guest code on this agent, so neither hazard arises.
		//
		// An async-typed sync lift whose signature moves an own, or returns a stream or future end, stays on the
		// inline arm, which moves both and the wait's arm does not. Its block is declined by crossSyncBlockRefusal.
		//
		// NEUTER, run: send every async-typed sync lift to the wait's arm, and async/cancel-stream:222 and five rows
		// of async/trap-if-done, which pass on the inline arm, are declined by name over their stream or future result.
		asyncTyped := callee.sig != nil && callee.sig.Async
		if callee.async || (asyncTyped && herr == nil && !handles.moves() && handles.resultEnd == nil) {
			return w.syncLowerOfAsyncLift(callee, ft, handles, herr, opts)
		}
		// A parameter list past MAX_FLAT_PARAMS crosses through the adapter (#1701), which loads it from the caller's
		// memory and stores it into the callee's. It was refused by name here as ADR 0103's unmodelled list.
		if herr != nil {
			return refuseHandles(ft, herr)
		}
		if (handles.moves() || handles.movesEnds()) && syncNeedsAdapter(callee.sig) {
			return refuseHandles(ft, crossHandleRefusal("signature", VOwn, "it crosses through the adapter, "+
				"which lifts and lowers values and moves no handle"))
		}
		if handles.moves() && (callee.res == nil || w.hostRes == nil) {
			return refuseHandles(ft, crossHandleRefusal("signature", VOwn, "one side has no table of host "+
				"resources to move it between"))
		}
		// **A value that carries a pointer, or a result that spills, crosses through the adapter** (ADR 0103,
		// #995). Its words point into one component's memory, so passing them through had the other side read
		// its own memory at that address: 120 where wasmtime reads 97 (`sync-string-param.wasm`), or an
		// arity error on a spilled result (`sync-spill-string.wasm`). Everything else keeps the passthrough
		// below, whose words mean the same in both memories.
		if syncNeedsAdapter(callee.sig) {
			return w.lowerExtern(ft, mayLeaveGuard("cross-component lower (adapter)", w.syncAdapter(callee)), opts), true
		}
		// **The words are crossed as the model crosses them, which is not always unchanged** (#1638): see
		// flatNorm. Planned here, once, so a signature of u32s and floats pays nothing per call.
		norm := flatNormOf(callee.sig)
		return w.lowerExtern(ft, mayLeaveGuard("cross-component lower", func(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
			// A sync callee: `invokeWith` reaches `inst.Invoke` directly, with no loop and no park. This
			// is guest-calling-guest on one goroutine, which is what a sync call means, so there is
			// nothing to mark and nothing to wait on.
			//
			// **No context is propagated to the child, and the claim that one was is withdrawn.**
			//
			// This passed `c.Context()` with a comment saying a child inherits its parent's cancellation,
			// so an embedder cancelling the outer call cancels the chain. **That was false.** Searched:
			// `CanonCaller`'s context comes from `newCanonCaller(t.context(), …)`, and a thread's context
			// is created in `world.addLocked` as `context.WithCancel(context.Background())` — it is the
			// thread's **lifetime** context, cancelled by `Instance.Close` (`thread.cancelCtx`, ADR
			// 0069). It is not the embedder's per-call context, which lives on the parent's `liftTask`
			// and has no route to here.
			//
			// Cancellation still reaches the child, by **the model's own path**: the parent receives
			// `TASK_CANCELLED`, its drop code issues `subtask.cancel`, and that reaches the child through
			// ADR 0095's `onCancel`. One route, witnessed by effect, rather than two of which one was
			// imaginary.
			// The sync arm hands back flat core values: an async callee takes the wait's arm (ADR 0192), so
			// there is never an eagerly-lifted value to carry here.
			//
			// **The caller's run chain IS propagated**, and that one is not imaginary: the callee's entry
			// reads it from the context (`runChainFrom`), so a call back into an instance this chain already
			// holds re-enters its run slot. Without it, parent → child → parent through a lift the parent
			// passed its child self-deadlocked after #976 (`reenter.wasm`; wasmtime returns 8).
			//
			// **And the caller's agent is passed, so the callee runs under its blocked mark** (ADR 0104's
			// amendment of 2026-10-18). This arm said "there is nothing to mark", and for SP-1 that was false:
			// unmarked, a `Stop` of the caller waited for the callee to return.
			//
			// **An own moves between the two tables on the way in and on the way out** (#1281): the caller's
			// handle leaves its table and is minted into the callee's before the callee runs, and an own result
			// takes the reverse trip. NEUTER THIS by passing `args` and `res.flat` through, and
			// TestACrossComponentOwnMovesBetweenTables reads the child writing to its own stderr.
			//
			// **The arguments are lifted from the caller and lowered for the callee before it runs, and its
			// result the other way** (#1638). NEUTER THIS by passing `args` and `res.flat` through unnormalized,
			// and the component-model lane's values/numerics.wast:65 and values/variants.wast:73 fail.
			args, nerr := norm.crossParams("a sync cross-component argument", args)
			if nerr != nil {
				return nil, nerr
			}
			//
			// **A borrow of a guest-defined resource is lent for the call** (ADR 0188): the caller's handle is lent
			// until the callee returns, and the callee's borrow handles must all be dropped by then.
			// NEUTER, run: skip `lends.returned()`, and TestALentBorrowIsCheckedAtTheCalleesReturn's keep() returns 1
			// where wasmtime traps. Skip `lends.release()`, and its release() traps at the caller's drop.
			args, lends, merr := handles.moveParams(w.hostRes, callee.res, w.async, callee.h, args)
			if merr != nil {
				return nil, merr
			}
			res, cerr := callee.invokeWithCaller(w.callerChainContext(c), args, c)
			if cerr == nil {
				cerr = lends.returned()
			}
			lends.release()
			if cerr != nil {
				return nil, cerr
			}
			flat, nerr := norm.crossResult("a sync cross-component result", res.flat)
			if nerr != nil {
				return nil, nerr
			}
			return handles.moveResult(callee.res, w.hostRes, callee.h, w.async, flat)
		}), opts), true
	}

	// **An own or borrow parameter moves on the callee's entry; an own result does not move yet** (ADR 0198). The
	// result would move at the callee's `task.return`, from its table into the caller's, and that is not built. This
	// refused every handle (#1281) until ADR 0198.
	//
	// NEUTER, run (2026-12-23, darwin/arm64): refuse every handle here, as before, and the component-model lane's
	// async/drop-cross-task-borrow.wast:305, :307 and :309 are declined again, since each starts `dont-drop` through an
	// async lower, and so are TestAnAsyncCallsLendEndsWhereItsResolutionIsDelivered's six async-lower rows, every one
	// but sync.
	if herr == nil && handles.result != nil {
		herr = crossHandleRefusal("result", VOwn, "an async cross-component lower's own result would move at the "+
			"callee's task.return, which moves none yet (ADR 0198)")
	}
	// **A stream or future parameter moves on the callee's entry; a result does not move yet** (ADR 0187). An async
	// callee's result is lifted by its own `task.return` and a sync callee's by crossComponentValue, and either way
	// it reaches the caller's lower as a value, which carries no table entry to move.
	if herr == nil && handles.resultEnd != nil {
		herr = crossHandleRefusal("result", handles.resultEnd.kind, "an async cross-component lower's result reaches "+
			"the caller's resolution as a value, which carries no end to add to the caller's table (#1746)")
	}
	if _, spills := paramSpill(callee.sig); herr == nil && spills {
		herr = spilledHandleRefusal(handles)
	}
	if herr == nil && !callee.async && callee.sig != nil && callee.sig.Async {
		herr = asyncTypedSyncHandleRefusal(handles)
	}

	// The async arm: the flat ABI is the sync signature's params plus a packed i32 return, exactly as the
	// host-impl async arm builds it, and the subtask protocol is reused whole.
	hasResult := callee.sig != nil && callee.sig.Result != nil
	aft := bin.FuncType{Params: ft.Params, Results: []bin.ValType{bin.I32}}
	if herr != nil {
		return refuseHandles(aft, herr)
	}
	// **Both async arms cross their arguments as the sync arm does** (#1644): `onStart`'s params are the
	// caller's words, so each is lifted from the caller and lowered for the callee before the callee runs, by
	// the plan flatNorm makes. A result needs nothing here: a sync callee's crosses through crossComponentValue's
	// typed conversion, and an async callee's is lifted by its own `task.return`.
	//
	// NEUTER THIS by handing the callee `onStart()` unchanged in either arm, and that arm's row of
	// TestAnAsyncCrossComponentLowerCrossesItsArgumentsAsTheModelDoes traps at the callee's `unreachable`.
	//
	// **And each side's flat limit is its own** (#1701, def:flatten_functype). Past MAX_FLAT_ASYNC_PARAMS the
	// caller's lower passes one pointer to its list, which is loaded before the callee starts (ADR 0123's load).
	// Past MAX_FLAT_PARAMS the callee's lift takes one pointer too, to the list stored through its own realloc
	// (asyncCrossArgs). The two limits differ, so five parameters spill on the caller's side only.
	//
	// NEUTER, run: no load, and async/cross-abi-calls.wast:485's sync callee is handed one word where it takes five,
	// and :493 and :495 trap one word short, as do the witness's call-sync17-a and call-async17-a. :487's async callee
	// fails the same arity, which is no trap. That once resolved its caller RETURNED with no value, and :487 passed
	// (#1717). Since ADR 0186 the failure locks the store, so :487 fails on the lock, and the witness's call-async5-a
	// ends with it, where wasmtime reads 55.
	args := asyncCrossArgsOf(callee.sig, handles, w.async, w.hostRes, callee.res)
	spill, serr := w.paramSpillTuple(callee.sig, maxFlatAsyncParams)
	if serr != nil {
		return refuseHandles(aft, serr)
	}
	if !callee.async && callee.sig != nil && callee.sig.Async {
		// An async-typed sync lift returns to its lower at its first suspension (ADR 0183's point 2).
		//
		// NEUTER, run: send it to the inline arm below, as before, and the lane's async/reentrance:658 traps "cannot
		// block a synchronous task", as do TestAFirstSegmentThatSuspendsOverItsCallersHoldLeavesItThere's sync-lift row,
		// TestALentSwitchRunsUnderItsLendersHold's switch row and TestASwitchContinuesItsSwitchersSegment's unlent,
		// in-call and in-call-via rows, and the first's wait row does not return within its bound, 3 of 3 each.
		return w.lowerExtern(aft, mayLeaveGuard("cross-component async lower of an async-typed sync lift",
			asyncLowerFuncWith(func(st *subtask) asyncLowerImpl { return syncLiftAsAsyncImpl(w, callee, st, args) },
				hasResult, spill, w.async)), opts), true
	}
	if !callee.async {
		// **An async lower of a SYNC lift runs the callee inline** (#1050). `liftAsAsyncImpl` drives a callback
		// lift's loop, and it read a sync callee's return value as a packed callback code: 42 decoded to
		// code 10, a trap, and the adapter resolved the subtask with nothing, so the lower returned RETURNED
		// with no result stored. Measured: 200 where wasmtime 49.0.3 reads 242
		// (`sync-callee-async-lower.reading`).
		//
		// The reference's `canon_lift` runs a sync callee to completion inside `thread.resume()`, calling
		// `on_resolve` with its lifted results before the lower returns. So this impl calls it here, on the
		// caller's chain as the sync arm does, and the resolution is queued for `leaveHost` like any other
		// first-segment one. A callee that fails makes the LOWER trap, which is the reference's trap at the
		// same point, rather than resolving with no value.
		//
		// NEUTER THIS by dropping the `!callee.async` arm, and `TestAnAsyncLowerOfASyncLiftStoresItsResult`
		// reads 200.
		impl := func(c *interp.CanonCaller, onStart func() []interp.Value, onResolve func(canon.Value)) (func(), error) {
			// It lends nothing and moves no own: an async lower of a sync-typed function is refused at the walk
			// (refuseAsyncLowerOfSyncType), so this arm's callee is one whose signature did not resolve, which
			// classifies no handle (ADR 0198).
			params, pend, _, nerr := args.forCallee(c, onStart())
			if nerr != nil {
				return nil, nerr
			}
			// Under the caller's blocked mark, as the sync arm runs its callee (ADR 0104's amendment), with a
			// spilled list stored into the callee inside its run slot (invokeSync).
			res, cerr := callee.invokeWithPending(w.callerChainContext(c), params, pend, c)
			if cerr != nil {
				return nil, cerr
			}
			v, verr := crossComponentValue(callee.sig, res)
			if verr != nil {
				return nil, verr
			}
			onResolve(v)
			return func() {}, nil // resolved before the lower returns, so nothing is left to cancel
		}
		return w.lowerExtern(aft, mayLeaveGuard("cross-component async lower of a sync lift",
			asyncLowerFuncWith(func(*subtask) asyncLowerImpl { return impl }, hasResult, spill, w.async)), opts), true
	}
	return w.lowerExtern(aft, mayLeaveGuard("cross-component async lower",
		asyncLowerFuncWith(func(st *subtask) asyncLowerImpl { return liftAsAsyncImpl(callee, st, w.async, args) },
			hasResult, spill, w.async)), opts), true
}

// syncLowerOfAsyncLift binds a sync lower whose callee is another component's async (callback) lift, or its
// async-typed sync lift, either of which may not resolve in its first segment (ADR 0192, #1675 and #1776):
//   - **the callee starts as an async lower starts it,** liftAsAsyncImpl for a callback lift and syncLiftAsAsyncImpl
//     for a sync one. Either runs it off this goroutine and returns when its first segment ends;
//   - **the caller then waits for the resolution,** as ADR 0126's blocking sync lower waits for an async host
//     import's: inside `c.Blocking` and `h.suspending`, judged by the caller's sync tail (awaitSyncLower);
//   - **the caller lowers the result,** after the wait, through its own options (lowerSyncResult).
//
// The callee's guest code never runs on the caller's agent, so the blocked mark covers host code only (§5 H-1).
// The async arms' refusals apply, for their reasons: no own moves, and no stream or future result is carried.
//
// NEUTER: TestASyncLowerOfACrossComponentAsyncLiftWaitsForItsResolution's doc comment records three, each run.
func (w *walker) syncLowerOfAsyncLift(callee *compFunc, ft bin.FuncType, handles crossHandles, herr error,
	opts interp.CanonOptions,
) (interp.Extern, bool) {
	refuse := func(err error) (interp.Extern, bool) {
		return w.lowerExtern(ft, func(_ *interp.CanonCaller, _ []interp.Value) ([]interp.Value, error) {
			return nil, err
		}, opts), true
	}
	// The async arms' refusals, for their reasons: an own result does not move, a handle parameter of an async-typed
	// sync lift does not either, and a stream or future result is not carried (ADR 0198). This refused every handle
	// until ADR 0198.
	//
	// NEUTER, run (2026-12-23, darwin/arm64): refuse every handle here, as before, and the component-model lane's
	// async/drop-cross-task-borrow.wast:307 and :309 are declined again, with
	// TestAnAsyncCallsLendEndsWhereItsResolutionIsDelivered's sync row.
	if herr == nil && handles.result != nil {
		herr = crossHandleRefusal("result", VOwn, "a sync lower of an async lift lowers its result as a value, "+
			"and an own result would move at the callee's task.return, which moves none yet (ADR 0198)")
	}
	if herr == nil && !callee.async {
		herr = asyncTypedSyncHandleRefusal(handles)
	}
	if herr == nil && handles.resultEnd != nil {
		herr = crossHandleRefusal("result", handles.resultEnd.kind, "a sync lower of an async lift lowers its "+
			"result as a value, which carries no end to add to the caller's table (#1746)")
	}
	if _, spills := paramSpill(callee.sig); herr == nil && spills {
		herr = spilledHandleRefusal(handles)
	}
	if herr != nil {
		return refuse(herr)
	}
	sig := callee.sig
	spill, serr := w.paramSpillTuple(sig, maxFlatParams)
	if serr != nil {
		return refuse(serr)
	}
	hasResult := sig != nil && sig.Result != nil
	retptr := false
	if hasResult {
		if n, ok := flatWords(*sig.Result); ok {
			retptr = n > maxFlatResults
		} else {
			retptr = len(ft.Results) == 0
		}
	}
	form := syncLowerForm{name: "a cross-component async lift", hasResult: hasResult, retptr: retptr, spill: spill}
	args := asyncCrossArgsOf(sig, handles, w.async, w.hostRes, callee.res)
	implFor := func(st *subtask) asyncLowerImpl { return liftAsAsyncImpl(callee, st, w.async, args) }
	if !callee.async {
		implFor = func(st *subtask) asyncLowerImpl { return syncLiftAsAsyncImpl(w, callee, st, args) }
	}
	return w.lowerExtern(ft, mayLeaveGuard("cross-component sync lower of an async lift",
		syncLowerOfAsyncWith(implFor, form, w.async)), opts), true
}

// syncLiftAsAsyncImpl is the async lower of an async-typed SYNC lift (ADR 0183's point 2). The reference's
// `canon_lift` runs the callee inside the lower's `thread.resume()` until its first `block()` or its return, and only
// a sync-typed function's lift drives it on from there (def:canon_lift:"if not ft.async_:"). So an async-typed callee
// that suspends makes the lower answer STARTED, and its caller runs on while it is suspended. The inline arm ran it to
// completion on the caller's goroutine, which cannot stop at a suspension, so here it runs on its own goroutine and
// the lower waits for its first segment, as liftAsAsyncImpl does for a callback callee (F0):
//   - a callee that returns within that segment is resolved by the lower, inline, and its failure is the lower's
//     trap, as the inline arm's was;
//   - one that suspends first is resolved from its goroutine when it returns, on the chain of its held reader of the
//     caller's fence (F1), as a callback callee's exit is.
//
// Its on_cancel does nothing, so a cancel answers BLOCKED. The reference's request against a STARTED task resumes the
// implicit Thread only where it is `cancellable` and ready, and a sync lift's suspended Thread is neither.
func syncLiftAsAsyncImpl(w *walker, callee *compFunc, st *subtask, args asyncCrossArgs) asyncLowerImpl {
	caller := w.async
	return func(c *interp.CanonCaller, onStart func() []interp.Value, onResolve func(canon.Value)) (func(), error) {
		// The caller's words are crossed here, in the lower, and the subtask starts when the callee is admitted (ADR
		// 0184, on ADR 0182's rule): an async-typed sync lift may wait to enter, and then its lower answers STARTING.
		// It lends nothing: an own or borrow parameter is refused at bind on this arm (asyncTypedSyncHandleRefusal).
		params, pend, _, nerr := args.forCallee(c, st.words)
		if nerr != nil {
			return nil, nerr
		}
		seg := &liftTask{firstSeg: make(chan struct{}), fenceCaller: caller}
		// NEUTER, run: call onStart here, as before, and the witness's cancelled row reads 104: the cancel answers
		// CANCELLED_BEFORE_RETURNED for a callee that never entered. The lower still answers STARTING, which the late mark
		// says whichever lands first (answerStateLocked).
		seg.start = func() { onStart() }
		seg.lateStart = func() {
			caller.mu.Lock()
			st.lateStart = true
			caller.mu.Unlock()
		}
		// A late start's event is published at the end of the segment that made it, the implicit Thread's (ADR 0182).
		seg.publishStart = func(th *cmThread) {
			if th.seg != seg {
				return
			}
			caller.mu.Lock()
			st.publishStartLocked()
			caller.mu.Unlock()
		}
		caller.mu.Lock()
		st.guestCallee = true // its progress is the store's own, not the host's (ADR 0178's G3)
		caller.mu.Unlock()
		ctx := withSeg(w.callerChainContext(c), seg)
		// The caller is resolved by invokeSync, inside the callee's slot, once the core func has returned. Its store's
		// chain is the Thread's held reader (F1), and in the first segment it holds none, so the store is queued for
		// this caller, which is in host code below.
		var answered atomic.Bool
		seg.onReturn = func(r liftResult, from *cmThread) {
			answered.Store(true)
			st.storeChain = from.fenceKey
			crossComponentResolve(callee.h.lock, onResolve, callee.sig, r, nil)
		}
		// Written by the goroutine before the segment ends, and read by this lower after: a failure within the segment.
		var inlineErr error
		go func() {
			// Last, after the store has landed: the end of the transit invokeSync's teardown began (ADR 0178's G4), or
			// that this began here where invokeSync returned before counting it.
			defer func() {
				if seg.segThread == nil {
					callee.h.lock.resolveBegin()
				}
				callee.h.lock.resolveEnd()
			}()
			defer seg.endFirstSegment()
			defer func() { fenceRelease(seg.segThread) }() // after the store, which ran under the reader (F1)
			// No caller mark: the caller waits below inside its own blocking excursion, and runs on past the segment.
			_, err := callee.invokeWithPending(ctx, params, pend, nil)
			if hook := afterSyncLiftReturn.Load(); hook != nil {
				(*hook)()
			}
			switch {
			case err == nil:
			case !seg.firstSegEnded():
				inlineErr = err // the lower's trap, as the inline arm's was
			case isTrap(err):
				callee.h.lock.set(err) // a callee's trap locks the store (ADR 0105), as a callback callee's does
			case !answered.Load():
				crossComponentResolve(callee.h.lock, onResolve, callee.sig, liftResult{}, err)
			}
		}()
		if werr := c.Blocking(func() error {
			select {
			case <-seg.firstSeg:
				return nil
			case <-c.Context().Done():
				return c.Context().Err()
			}
		}); werr != nil {
			return nil, werr
		}
		if inlineErr != nil {
			return nil, inlineErr
		}
		// A cancel ends a wait to enter (ADR 0184). Against an admitted entry it does nothing, so a cancel answers
		// BLOCKED (ADR 0183's point 2).
		return func() { callee.h.cancelWaitingEntry(seg) }, nil
	}
}

// segKey carries a sync lift's first-segment record from its async lower into invokeSync (ADR 0183's point 2).
type segKey struct{}

func withSeg(ctx context.Context, seg *liftTask) context.Context {
	return context.WithValue(ctx, segKey{}, seg)
}

// segFrom is the first-segment record ctx carries, or nil.
func segFrom(ctx context.Context) *liftTask {
	if seg, ok := ctx.Value(segKey{}).(*liftTask); ok {
		return seg
	}
	return nil
}

// asyncCrossArgs is an async cross-component lower's plan for handing its arguments to the callee: flatNorm's
// crossing of the words (#1644), or, when the callee's parameters spill past MAX_FLAT_PARAMS (#1701), a lift of the
// caller's words into values and a pending store of them as one tuple through the callee's realloc
// (lowerFlatArgs), which the callee's entry performs.
type asyncCrossArgs struct {
	norm flatNorm
	// spilled is the callee's signature when its parameters spill, and nil otherwise.
	spilled *FuncType
	// ends are the stream and future ends the call moves from `from`, the caller's async table, into the callee's, on
	// the callee's entry (ADR 0187). A list that spills carries none: bindCrossComponent refuses that signature.
	ends []crossEnd
	from *asyncHandles
	// owns and borrows are the call's top-level own and borrow parameters, moved from `fromRes`, the caller's table,
	// into `toRes`, the callee's, on the callee's entry (ADR 0198), as an end moves. A list that spills carries none.
	owns           []crossOwn
	borrows        []crossBorrow
	fromRes, toRes *hostResources
}

func asyncCrossArgsOf(sig *FuncType, handles crossHandles, from *asyncHandles, fromRes, toRes *hostResources) asyncCrossArgs {
	a := asyncCrossArgs{
		norm: flatNormOf(sig), ends: handles.ends, from: from,
		owns: handles.params, borrows: handles.borrows, fromRes: fromRes, toRes: toRes,
	}
	if _, spills := paramSpill(sig); spills {
		a.spilled = sig
	}
	return a
}

// forCallee is the callee's flat arguments, and any pending lowering its entry performs, from the caller's words
// as `onStart` hands them over. It runs in the lower, on the caller's agent, so a string or list among a spilled
// list's values is read from the caller's memory there.
//
// The lends are the call's (ADR 0198), nil when it carries no own or borrow parameter. The callee's entry fills them,
// its return reads their count (`crossLends.returned`), and the delivery of its resolution ends them
// (`crossLends.release`).
//
// NEUTER, run: hand a spilled list over as the caller's seventeen words, and async/cross-abi-calls.wast:493's sync
// callee and the witness's call-sync17-a fail the core arity, *"takes 1 arguments, got 17"*. :495's async callee and
// the witness's call-async17-a fail the same arity, which is no trap, and since ADR 0186 that locks the store, so each
// ends with the lock where wasmtime reads 1785. Before it, :495 passed and call-async17-a read 0 (#1717).
func (a asyncCrossArgs) forCallee(c *interp.CanonCaller, words []interp.Value) ([]interp.Value, []pendingLower, *crossLends, error) {
	if a.spilled == nil {
		params, err := a.norm.crossParams("an async cross-component argument", words)
		if err != nil || len(a.ends)+len(a.owns)+len(a.borrows) == 0 {
			return params, nil, nil, err
		}
		// Each end, own and borrow is moved on the callee's entry, at its word (lowerPending). The caller's index is
		// read here, from the words the lower set, as the other words are.
		pend := make([]pendingLower, 0, len(a.ends)+len(a.owns)+len(a.borrows))
		at := func(word int, kind ValKind) error {
			if word >= len(params) {
				return fmt.Errorf("%w: an async cross-component %s argument is flat word %d of %d",
					ErrUnsupportedForm, valKindName(kind), word, len(params))
			}
			return nil
		}
		for i := range a.ends {
			e := &a.ends[i]
			if err := at(e.word, e.kind); err != nil {
				return nil, nil, nil, err
			}
			pend = append(pend, pendingLower{
				param: valKindName(e.kind), ptrSlot: e.word, end: e,
				endIdx: params[e.word].Int32(), from: a.from,
			})
		}
		var lends *crossLends
		if len(a.owns)+len(a.borrows) > 0 {
			lends = &crossLends{from: a.fromRes, to: a.toRes}
		}
		for _, o := range a.owns {
			if err := at(o.word, VOwn); err != nil {
				return nil, nil, nil, err
			}
			pend = append(pend, pendingLower{
				param: valKindName(VOwn), ptrSlot: o.word, cross: lends, handle: o.t, handleIdx: params[o.word].Int32(),
			})
		}
		for _, b := range a.borrows {
			if err := at(b.word, VBorrow); err != nil {
				return nil, nil, nil, err
			}
			pend = append(pend, pendingLower{
				param: valKindName(VBorrow), ptrSlot: b.word, cross: lends, handle: b.t,
				handleIdx: params[b.word].Int32(), borrow: true,
			})
		}
		// In the order of their words, as the model lifts them (def:lift_flat_values) and as moveParams moves them.
		sort.SliceStable(pend, func(i, j int) bool { return pend[i].ptrSlot < pend[j].ptrSlot })
		return params, pend, lends, nil
	}
	vals, err := liftCrossArgs(guestHeap{c}, "an async cross-component", a.spilled, words)
	if err != nil {
		return nil, nil, nil, err
	}
	params, pend, err := lowerFlatArgs("the async cross-component callee", a.spilled, vals)
	return params, pend, nil, err
}

// callerChainContext is the context a guest-to-guest call made inline carries to its callee: the calling
// Thread's run chain, so a call back into an instance the chain already holds re-enters its run slot
// rather than waiting for it (`runChainFrom`). It carries no cancellation, for the reason the sync arm's
// comment gives. It says, too, whether the calling Thread is one of a sync-typed sync lift, whose sync tail judges a
// wait the call makes (judgedCallerKey).
func (w *walker) callerChainContext(c *interp.CanonCaller) context.Context {
	ctx := context.Background()
	if rec := w.threads.current(c); rec != nil {
		w.async.mu.Lock()
		ch := rec.chain
		w.async.mu.Unlock()
		ctx = withRunChain(ctx, ch)
		if o := rec.owner; o != nil && o.implicit && o.task == nil && !o.asyncTyped {
			ctx = context.WithValue(ctx, judgedCallerKey{}, true)
		}
	}
	return ctx
}

// judgedCallerKey marks a call made by a Thread of a sync-typed sync lift (callerChainContext), whose sync tail is the
// one that judges the call's wait in the reference (crossSyncBlockRefusal).
type judgedCallerKey struct{}

// judgedCallerFrom reports whether ctx carries judgedCallerKey's mark.
func judgedCallerFrom(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, ok := ctx.Value(judgedCallerKey{}).(bool)
	return ok && v
}

// The Canonical ABI's flat limits (def:MAX_FLAT_PARAMS, def:MAX_FLAT_RESULTS): past them a signature's
// values cross through a pointer into memory rather than in flat words.
const (
	maxFlatParams  = 16
	maxFlatResults = 1
)

// syncNeedsAdapter reports whether a sync call with this signature cannot cross as flat words, so it goes
// through `syncAdapter` (ADR 0103). Two things stop the passthrough:
//
//   - **a value that carries a pointer**, a `string` or a `list` anywhere in a parameter or the result. Its
//     words point into the side's own memory, so passing them through had the callee read its memory at the
//     caller's address. **That one was silent.** Measured on `sync-string-param.wasm`, where the callee returns
//     its string argument's first byte: wasmtime reads 97 ('a', the caller's string) and Burroughs read 120
//     ('x', the byte at that address in the child's memory). No spill is needed for it: a string is two words.
//   - **a result past MAX_FLAT_RESULTS**, which crosses through a pointer whatever its types;
//   - **parameters past MAX_FLAT_PARAMS** (`paramSpill`, #1701), which cross as a pointer into the caller's memory,
//     and are stored into the callee's, behind a pointer too, by the adapter.
//
// This was `syncSpill`, which refused all three by name as #995's interim. The third stayed refused, as ADR 0103's
// unmodelled list, until #1701.
func syncNeedsAdapter(sig *FuncType) bool {
	if sig == nil {
		return false
	}
	if _, spills := paramSpill(sig); spills {
		return true
	}
	for _, p := range sig.Params {
		if carriesPointer(p.Type) {
			return true
		}
	}
	if sig.Result == nil {
		return false
	}
	if carriesPointer(*sig.Result) {
		return true
	}
	n, ok := flatWords(*sig.Result)
	return ok && n > maxFlatResults
}

// paramSpill reports whether a call's parameters spill past MAX_FLAT_PARAMS, which is def:canon_lift's limit for
// either sort of callee and a sync lower's, and names the list. A signature whose width cannot be counted (an
// unresolved reference) is reported as not spilling, which keeps the passthrough it had.
func paramSpill(sig *FuncType) (string, bool) {
	if sig == nil {
		return "", false
	}
	total := 0
	for _, p := range sig.Params {
		n, ok := flatWords(p.Type)
		if !ok {
			return "", false
		}
		total += n
	}
	if total > maxFlatParams {
		return fmt.Sprintf("parameter list (%d flat values, past MAX_FLAT_PARAMS %d)", total, maxFlatParams), true
	}
	return "", false
}

// syncAdapter is a sync cross-component call that crosses as component values: the reference's
// `def:canon_lower` and `def:canon_lift` for a sync callee, end to end (ADR 0103).
//
//  1. **Lift the arguments from the caller.** Its flat words, plus the bytes they point at in its memory,
//     become component values (`liftFlatValue` over the caller's heap): `canon_lower`'s `on_start`.
//  2. **Lower them into the callee.** `lowerFlatArgs` makes the callee's flat words, with a pending
//     lowering for each string or list, and `invokeWithPending` performs those through the callee's realloc
//     inside the callee's run slot, then runs it: `canon_lift`'s `lower_flat_values`.
//  3. **The callee's result.** A spilled one is lifted from the callee's memory inside that slot, before its
//     `post-return` runs (`invokeSync`).
//  4. **Lower the result into the caller**, through the caller's realloc, at the caller's retptr:
//     `canon_lower`'s `on_resolve`.
//
// So nothing in either memory is addressed from the other side, which is the property the passthrough
// broke.
//
// **Every copy polls the caller's agent** (contract §3 SP-1, ADR 0104): all four run in host code on that
// agent, so each heap polls `c` (`adapterHeap`, and the callee's `argHeap` and `liftHeap`). **While the callee
// itself executes, the caller's agent holds a blocked mark** (`underCallerMark`, ADR 0104's amendment). Before
// that, a `Stop` of the caller's instance waited for the callee to return, because the callee polls only its own
// instance's world.
//
// NEUTER EITHER HALF to bring #995 back (both run, `TestASyncCrossComponentCallCrossesAsValues`):
//   - **no lift**: return the callee's flat words instead of storing its lifted result, and
//     `sync-spill-string.wasm` fails on arity (*"declares 0 result(s) and returned 1"*);
//   - **no lower**: hand the callee the caller's words instead of lowering the values into its memory, and
//     `sync-string-param.wasm` reads 120, the wrong memory.
//
// Each fails its own fixture only.
func (w *walker) syncAdapter(callee *compFunc) interp.CanonFunc {
	sig := callee.sig
	norm := flatNormOf(sig)
	resultSpills := false
	if sig.Result != nil {
		if n, ok := flatWords(*sig.Result); ok && n > maxFlatResults {
			resultSpills = true
		}
	}
	// The parameter tuple when the list spills (#1701), a sync lower's MAX_FLAT_PARAMS (def:flatten_functype).
	paramTuple, tupleErr := w.paramSpillTuple(sig, maxFlatParams)
	return func(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		words := args
		var retptr int
		if resultSpills {
			if len(words) == 0 {
				return nil, &interp.Trap{Reason: "a sync lower whose result spills was called with no retptr"}
			}
			retptr = int(uint32(words[len(words)-1].Bits))
			words = words[:len(words)-1]
		}
		// **A spilled list is loaded from the caller's memory first** (#1701), def:lift_flat_values' spilled arm in
		// the lower's `on_start`, and its words are then lifted as unspilled ones are.
		//
		// NEUTER, run: skip the load, and async/cross-abi-calls.wast:489 and
		// TestACrossComponentCallPastSixteenFlatParametersLowersThemIntoTheCallee's call-sync17-s trap at the lift, one
		// word where seventeen are wanted. values/alignment.wast:111 still passes: it traps at that arity rather than
		// at its misaligned pointer, and the lane's message check is informational.
		if tupleErr != nil {
			return nil, tupleErr
		}
		if paramTuple != nil {
			loaded, lerr := loadSpilledFlat(adapterHeap{c}, "a sync cross-component call", "parameters", *paramTuple, words)
			if lerr != nil {
				return nil, lerr
			}
			words = loaded
		}
		vals, err := liftCrossArgs(adapterHeap{c}, "a sync cross-component", sig, words)
		if err != nil {
			return nil, err
		}
		flat, pend, err := lowerFlatArgs("the sync cross-component callee", sig, vals)
		if err != nil {
			return nil, err
		}
		// The callee's lowering and lift run on this agent too, so they poll it.
		res, err := callee.invokeWithPending(w.callerChainContext(c), flat, pend, c)
		if err != nil {
			return nil, err
		}
		if !resultSpills {
			// One word or none, which means the same in both memories, but not always the same word (#1638):
			// the callee's result is lifted and lowered again, as the arguments were above.
			return norm.crossResult("a sync cross-component result", res.flat)
		}
		if res.lifted == nil {
			return nil, &interp.Trap{Reason: "a sync callee's spilled result was not lifted"}
		}
		// **The caller's out-pointer must be aligned to the result** (#1638): def:lower_flat_values traps where
		// it is not, before it stores. StoreVia checks bounds and not alignment. NEUTER THIS check with the
		// callee's (liftSpilledResult), and values/alignment.wast:52 returns too.
		if a := canon.Alignment(res.lifted.Type); retptr%a != 0 {
			return nil, &interp.Trap{Reason: fmt.Sprintf("unaligned pointer: a sync cross-component result's "+
				"out-pointer %d is not aligned to %d (def:lower_flat_values)", retptr, a)}
		}
		if err := canon.StoreVia(adapterHeap{c}, *res.lifted, retptr); err != nil {
			return nil, &interp.Trap{Reason: fmt.Sprintf("lowering a sync cross-component result into the "+
				"caller: %v", err)}
		}
		return nil, nil
	}
}

// liftCrossArgs lifts a cross-component call's arguments from the caller's flat words, plus any bytes they point
// at through h, into component values: def:canon_lower's `on_start`, for an adapter that then lowers them into the
// callee (ADR 0103). label is the call's sort, for a refusal. The words must be consumed exactly.
func liftCrossArgs(h canon.ReadHeap, label string, sig *FuncType, words []interp.Value) ([]canon.Value, error) {
	vals := make([]canon.Value, len(sig.Params))
	for i, p := range sig.Params {
		ct, err := canonTypeOf(p.Type)
		if err != nil {
			return nil, fmt.Errorf("%w: %s call's parameter %q: %w", ErrUnsupportedForm, label, p.Name, err)
		}
		v, used, err := liftFlatValue(h, label+" argument", ct, words, nil)
		if err != nil {
			return nil, err
		}
		vals[i] = v
		words = words[used:]
	}
	if len(words) != 0 {
		return nil, &interp.Trap{Reason: fmt.Sprintf("%s call's arguments left %d flat value(s) unconsumed",
			label, len(words))}
	}
	return vals, nil
}

// carriesPointer reports whether a value of this type flattens to words that include a pointer into linear
// memory: a `string` or a `list`, anywhere inside it. Handles (own, borrow, stream, future, error-context) are
// table indices, not pointers, so they are not counted here. **That does not make them words that mean the same on
// both sides**: an index names an entry in its holder's table, so a handle moves or is refused (`crossHandlesOf`,
// #1281) before any arm passes words through.
func carriesPointer(vt ValType) bool {
	switch vt.Kind {
	case VString, VList:
		return true
	case VRecord:
		for _, f := range vt.Fields {
			if carriesPointer(f.Type) {
				return true
			}
		}
	case VTuple:
		for _, e := range vt.Elems {
			if carriesPointer(e) {
				return true
			}
		}
	case VOption:
		return vt.Elem != nil && carriesPointer(*vt.Elem)
	case VResult:
		return (vt.Ok != nil && carriesPointer(*vt.Ok)) || (vt.Err != nil && carriesPointer(*vt.Err))
	case VVariant:
		for _, c := range vt.Cases {
			if c.Type != nil && carriesPointer(*c.Type) {
				return true
			}
		}
	case VBool, VS8, VU8, VS16, VU16, VS32, VU32, VS64, VU64, VF32, VF64, VChar, VErrorContext, VFlags, VEnum,
		VOwn, VBorrow, VStream, VFuture:
		// Scalars, and handles, which are table indices rather than pointers.
	case VRef, VUnresolvedAlias:
		// Uncounted, so syncSpill keeps the passthrough these had.
	}
	return false
}

// flatWords is how many flat core values a value type flattens to: the length of the Canonical ABI's
// `flatten_type` (def:flatten_type). A variant-like type is one discriminant plus its widest case, because
// `flatten_variant` joins the cases' flat types position by position. It reports false for a type it
// cannot count.
func flatWords(vt ValType) (int, bool) {
	switch vt.Kind {
	case VBool, VS8, VU8, VS16, VU16, VS32, VU32, VS64, VU64, VF32, VF64, VChar,
		VOwn, VBorrow, VErrorContext, VStream, VFuture, VEnum:
		return 1, true
	case VString, VList:
		return 2, true
	case VFlags:
		return (len(vt.Labels) + 31) / 32, true
	case VRecord:
		n := 0
		for _, f := range vt.Fields {
			w, ok := flatWords(f.Type)
			if !ok {
				return 0, false
			}
			n += w
		}
		return n, true
	case VTuple:
		n := 0
		for _, e := range vt.Elems {
			w, ok := flatWords(e)
			if !ok {
				return 0, false
			}
			n += w
		}
		return n, true
	case VOption:
		if vt.Elem == nil {
			return 1, true
		}
		w, ok := flatWords(*vt.Elem)
		return 1 + w, ok
	case VResult:
		widest := 0
		for _, p := range []*ValType{vt.Ok, vt.Err} {
			if p == nil {
				continue
			}
			w, ok := flatWords(*p)
			if !ok {
				return 0, false
			}
			widest = max(widest, w)
		}
		return 1 + widest, true
	case VVariant:
		widest := 0
		for _, c := range vt.Cases {
			if c.Type == nil {
				continue
			}
			w, ok := flatWords(*c.Type)
			if !ok {
				return 0, false
			}
			widest = max(widest, w)
		}
		return 1 + widest, true
	default:
		return 0, false
	}
}

// liftNormalizes reports whether a value of this type has a flat lift that is not the identity on its words, so
// that passing the words through hands the other side words the model never would (#1638). The model lifts a
// sync cross-component call's arguments from the caller and lowers them into the callee (def:canon_lower,
// def:canon_lift), and its result the other way:
//   - a bool lifts any nonzero word to true and lowers it as 1 (def:convert_int_to_bool);
//   - the four narrow integers are truncated to their width, and sign-extended when signed
//     (def:lift_flat_unsigned, def:lift_flat_signed);
//   - a char outside the Unicode scalar values traps (def:convert_i32_to_char);
//   - flags drop the bits past their labels (def:lift_flat_flags);
//   - a variant, and so an enum, an option and a result, traps on a discriminant past its cases, coerces its
//     payload from the joined slot, and drops the slots its case does not fill (def:lift_flat_variant).
//
// The 32- and 64-bit integers and the floats cross unchanged. A float's NaN is scrambled by the lower
// (def:maybe_scramble_nan32), so passing its payload through is one of the answers the model allows.
func liftNormalizes(vt ValType) bool {
	switch vt.Kind {
	case VBool, VS8, VU8, VS16, VU16, VChar, VFlags, VEnum, VVariant, VOption, VResult:
		return true
	case VRecord:
		for _, f := range vt.Fields {
			if liftNormalizes(f.Type) {
				return true
			}
		}
	case VTuple:
		for _, e := range vt.Elems {
			if liftNormalizes(e) {
				return true
			}
		}
	default:
		// The identity crossings above, and the kinds that are not words to normalize: a string or list
		// crosses through the adapter, and a handle moves or is refused (crossHandlesOf).
	}
	return false
}

// flatNorm is a sync cross-component call's plan for crossing its flat words as the model does (#1638): the
// span of each parameter whose lift is not the identity (liftNormalizes), and the result's type if its lift is
// not. A signature with nothing to normalize has an empty plan, and crosses unchanged at no cost.
//
// **A parameter it cannot plan crosses unchanged, as every parameter did before**: one whose type does not
// convert (canonTypeOf), and every parameter after one whose words cannot be counted (flatWords), since its
// span cannot be found. That keeps what worked working rather than refusing it.
type flatNorm struct {
	params []normSpan
	result *canon.Type
}

// normSpan is one parameter's words in the flat argument list.
type normSpan struct {
	word, n int
	ct      canon.Type
}

func flatNormOf(sig *FuncType) flatNorm {
	var plan flatNorm
	if sig == nil {
		return plan
	}
	word := 0
	for _, p := range sig.Params {
		n, ok := flatWords(p.Type)
		if !ok {
			break
		}
		if liftNormalizes(p.Type) {
			if ct, err := canonTypeOf(p.Type); err == nil {
				plan.params = append(plan.params, normSpan{word: word, n: n, ct: ct})
			}
		}
		word += n
	}
	if sig.Result != nil && liftNormalizes(*sig.Result) {
		if ct, err := canonTypeOf(*sig.Result); err == nil {
			plan.result = &ct
		}
	}
	return plan
}

// crossParams returns the arguments as the callee receives them. It copies only when the plan has a span.
func (p flatNorm) crossParams(label string, args []interp.Value) ([]interp.Value, error) {
	if len(p.params) == 0 {
		return args, nil
	}
	out := append([]interp.Value(nil), args...)
	for _, s := range p.params {
		if s.word+s.n > len(out) {
			return nil, &interp.Trap{Reason: fmt.Sprintf("%s: %d flat value(s), and a parameter needs words %d to %d",
				label, len(out), s.word, s.word+s.n)}
		}
		w, err := crossFlat(label, s.ct, out[s.word:s.word+s.n])
		if err != nil {
			return nil, err
		}
		copy(out[s.word:], w)
	}
	return out, nil
}

// crossResult returns the callee's one-word result as the caller receives it.
func (p flatNorm) crossResult(label string, res []interp.Value) ([]interp.Value, error) {
	if p.result == nil {
		return res, nil
	}
	return crossFlat(label, *p.result, res)
}

// crossFlat lifts one value from its flat words and lowers it again: the codec's verified flat lift
// (liftFlatValue, so a bad char or discriminant traps as the model's does), then its store-then-load
// flattening, the pair lowerSyncResult uses for a one-word result. Only a type that carries no pointer and no
// handle reaches it, so no memory is read and no table is touched: the scratch heap stands in for both.
func crossFlat(label string, ct canon.Type, words []interp.Value) ([]interp.Value, error) {
	v, used, err := liftFlatValue(&flatScratch{}, label, ct, words, nil)
	if err != nil {
		return nil, err
	}
	if used != len(words) {
		return nil, &interp.Trap{Reason: fmt.Sprintf("%s: a %s value used %d of its %d flat value(s)",
			label, ct, used, len(words))}
	}
	var s flatScratch
	if serr := canon.StoreVia(&s, v, 0); serr != nil {
		return nil, fmt.Errorf("component: %s: lowering a %s value: %w", label, ct, serr)
	}
	bits, types, err := canon.LoadFlat(&s, ct, 0)
	if err != nil {
		return nil, fmt.Errorf("component: %s: lowering a %s value: %w", label, ct, err)
	}
	if len(bits) != len(words) {
		return nil, fmt.Errorf("component: %s: a %s value lowered to %d flat value(s) from %d",
			label, ct, len(bits), len(words))
	}
	return flatValues(bits, types), nil
}

// answerInsideHandBack is a test seam, false outside tests. It makes liftAsAsyncImpl's on-return hook answer inside
// upstream #726's hand-back window too, which is ADR 0136's neuter of the hand-back exception and the one path known
// to reach #1398's cross-instance run-slot deadlock. TestCloseEndsACrossInstanceRunSlotDeadlock sets it, so that
// Close's end of that deadlock (ADR 0139) is driven rather than argued.
var answerInsideHandBack bool

// cancelNeverResumes is a test seam, false outside tests. It makes a cancellation request resume no callee
// (`cancelTransfer.resumes`), as before ADR 0181, so an async canceller is released at once and runs on beside its
// callee's TASK_CANCELLED callback. That is the other half of the path to #1398's deadlock: since ADR 0181 the cancel
// in task-return-early's cancel-poll row waits for the hand-back, and the cycle does not form.
// TestCloseEndsACrossInstanceRunSlotDeadlock sets it with answerInsideHandBack.
var cancelNeverResumes bool

// beforeResolveEnd is a test seam, nil outside tests. liftAsAsyncImpl's goroutine calls it just before the transit's
// end (storeLock.resolveEnd), so a witness can hold open the window in which a parent woken at the callee's first
// segment parks and asks while the transit is still counted. TestAVerdictWithheldByATransitIsAskedAgainWhenItEnds
// sets it. Atomic, because a goroutine left from an earlier test may read it.
var beforeResolveEnd atomic.Pointer[func()]

// afterSyncLiftReturn is a test seam, nil outside tests. syncLiftAsAsyncImpl's goroutine calls it once the callee's
// call has returned, after invokeSync has released the callee's run slot. A caller that the release resumes runs on
// inside that window, so the witness for ADR 0183's point 2 holds it open: a resolve made after the call would land
// after the caller had polled its subtask, every run. Atomic, because a goroutine left from an earlier test may read it.
var afterSyncLiftReturn atomic.Pointer[func()]

// liftAsAsyncImpl adapts a component func whose definition is an async (callback) lift into the
// `asyncLowerImpl` the lower side already consumes.
//
// # The child's lift runs on its own goroutine, and it must
//
// The model's `canon_lift` creates a Thread, resumes it, and returns the cancel trigger **immediately**
// for an async lift; only a sync lift is driven to RESOLVED before returning. **Burroughs'
// `invokeAsyncLiftWith` returns only when the task resolves**, so calling it inline would block the
// parent's lower inside the child's entire task — turning an async cross-component call into a
// synchronous one, which is the opposite of the capability.
//
// So it runs on a goroutine and `onResolve` fires from there. That is exactly the blocking arm's existing
// shape, which is why the substrate accepts it unchanged; what is new is only that the thing on the far
// side is a guest rather than a Go impl.
//
// **This is the second slice in a row to turn on the same engine property**, which is worth naming once
// rather than rediscovering: *Burroughs' component entry points block, so every place the model returns a
// continuation is a place that needs a goroutine.* ADR 0094 hit it from the other direction — the model
// hands the embedder a per-call `OnCancel` and `Invoke` has nowhere to put it.
//
// # Cancellation composes out of #887 rather than needing its own mechanism
//
// The adapter owes an `onCancel`, and the model's is `task.request_cancellation` — which #887 built as
// `liftTask.requestCancelLocked`, with the cancel-aware park and the top-of-loop delivery behind it. So
// the returned closure requests the child's lift-task cancellation through the child's own handle table.
//
// `st` is the parent's subtask for this call, given its `cancelTransfer`: after `onCancel`, the child task's
// #726 hand-back, if the request armed one. `args` is the call's argument plan (#1644, #1701), applied to
// `onStart`'s params before the callee's task is made.
func liftAsAsyncImpl(callee *compFunc, st *subtask, caller *asyncHandles, args asyncCrossArgs) asyncLowerImpl {
	return func(c *interp.CanonCaller, onStart func() []interp.Value, onResolve func(canon.Value)) (func(), error) {
		// **The caller's words are read here, in the lower, and the subtask starts when the callee is admitted**
		// (ADR 0182). The model's `on_start` reads the caller's flat args (def:canon_lower:"CoreValueIter(flat_args)" and
		// def:canon_lower.on_start), and those belong to the calling frame: reading them from another goroutine would be
		// a race against the caller's own continuation, and a bad pointer among them would fail the callee rather than
		// trap the caller. So they are crossed here, from the words the lower set (`subtask.words`), and `onStart`, the
		// move to STARTED, is the task's to make (`liftTask.start`). The model reads them at that start instead, which
		// differs only for a caller that writes its argument memory after a STARTING answer.
		//
		// The words are crossed as the model crosses them (#1644): see the async arms in bindCrossComponent. A list that
		// spills past the callee's limit is lifted here too, and stored on its entry (#1701).
		params, pend, lends, nerr := args.forCallee(c, st.words)
		if nerr != nil {
			return nil, nerr
		}
		// The call's lends end where its resolution is delivered (ADR 0198), and the callee's task reads their count
		// at its task.return and its task.cancel (liftTask.lends).
		caller.holdLends(st, lends)

		// **Register the child's task BEFORE returning, not on the goroutine** (grave #892). A composed
		// parent calls its child and then promptly cancels; the parent's `subtask.cancel` reaches the
		// `onCancel` below, which asks the child's table to cancel what it hosts. If the task were
		// created on the goroutine, that would often find nothing and drop the request — measured as a
		// race, with one run cancelling in 11ms and the next timing out at 30s with the child's cancel
		// handler never invoked. Creating it here makes registration happen-before anything the caller
		// can do next, so there is no window to lose the race in.
		// **The child's task carries no context, and the claim that it carried the caller's is
		// withdrawn** — see the sync arm above for the search. `CanonCaller`'s context is the *thread's*
		// lifetime context (`world.addLocked`: `context.WithCancel(context.Background())`, cancelled by
		// `Close`), not the embedder's per-call one, so passing it propagated nothing an embedder had
		// asked for while reading as though it did.
		//
		// Cancellation reaches this child by the model's path: the parent's `subtask.cancel` invokes the
		// `onCancel` below, which requests this task's cancellation. That is one route and it is
		// witnessed by effect (`TestCancellingTheOuterCallReachesTheComposedChild`).
		task := callee.newLiftTask(context.Background())
		task.lends = lends
		// A deadlock scan reads this subtask's progress from the callee's records, and the resolve after the
		// callee's teardown is counted in transit (ADR 0178's G3 and G4).
		//
		// NEUTER, run: drop guestCallee, and deadlock:73 and switch-to-ready-callback:359 and :367 hang to the lane's
		// bound, as does TestADeadlockWhoseLastRestIsACallbackParkTraps: the callee reads as host work. Drop the
		// judgement's test of the transit count, and nothing fails. It guards a window between the callee's teardown
		// and its parent's resolve that no witness reaches with a resolve in it. Since A2 the window itself is reached,
		// by a callee that exits unresolved: a verdict asked inside it is withheld, and resolveEnd asks again.
		task.resolveOwed = true
		caller.mu.Lock()
		st.guestCallee = true
		caller.mu.Unlock()
		// Read only after onCancel, which arms the transfer (#726).
		var armed *cancelTransfer
		st.cancelTransfer = func() *cancelTransfer { return armed }

		// **F0: this lower returns when the callee's first segment ends, not when its goroutine starts**
		// (ADR 0095's amendment, #1020's mechanism (c)). The reference's `canon_lower` calls the callee, and
		// `canon_lift` runs it until it first suspends or exits (def:canon_lift:"thread.resume()"), so a callee
		// that resolves in that segment makes the lower return RETURNED. Returning at goroutine start read
		// STARTED there, 200 of 200 on `first-segment-return.wasm`, where wasmtime 49.0.3 and the pin read 2.
		//
		// The first segment runs on the caller's chain (F0's corollary), as it runs on the caller's thread in
		// the reference, so a call back into the caller's instance from it re-enters the slot the chain holds.
		// A resolution inside it arrives while this caller is in host code, so it is queued and applied at
		// `leaveHost`, before `asyncLowerFunc` re-checks `st.resolved`.
		//
		// NEUTER THIS by returning without the wait, and `TestACalleeResolvedInItsFirstSegmentIsReturnedInline`
		// reads STARTED.
		task.firstSeg = make(chan struct{})
		task.firstChain = caller.chainOf(c)
		// F1: the task's segments past its first are readers of the caller instance's fence (fence.go).
		task.fenceCaller = caller
		implicit := callee.threads.get(task.threadIdx)
		// The start is the task's (ADR 0182): `enterTask` makes it at the first entry's admission, and marks it late
		// first when that entry must wait, so this lower answers STARTING.
		//
		// NEUTER, run: call onStart here, as before, and every row of TestACalleeThatWaitsToEnterStartsWhenItEnters
		// fails in both gate states: starting reads 801 (the lower answering STARTED), progress does not return within
		// its bound, and both cancel rows read 577 (the lower answering STARTED, and the cancel
		// CANCELLED_BEFORE_RETURNED). The lane's reentrance:346 traps `unreachable`.
		task.start = func() { onStart() }
		task.lateStart = func() {
			caller.mu.Lock()
			st.lateStart = true
			caller.mu.Unlock()
		}
		// A late start's event is published at the end of the segment that made it, the implicit Thread's (ADR 0182).
		task.publishStart = func(th *cmThread) {
			if th != implicit {
				return
			}
			caller.mu.Lock()
			st.publishStartLocked()
			caller.mu.Unlock()
		}

		// **The parent is resolved at the child's `task.return`, not at its exit** (ADR 0136, E2-in-a). The pin's
		// `Task.return_` calls the lower's `on_resolve` there (def:Task.return_:"self.on_resolve(result)"), and the
		// child runs on in the same callback. This resolved the parent only after `runLiftTask` returned, so a
		// child that returned and then waited on its parent deadlocked: task-return-early's early and later rows
		// hung, 3 of 3 per gate state, where wasmtime 49.0.3 and the pin read the result with the child running.
		//
		// The hook runs inside the child's `task.return`, on the agent executing it. The store's chain is that
		// agent's held reader (F1), so the caller's fence admits the store as it admitted the store at the exit;
		// in a first segment it holds none, and the store is queued for the caller, which is in host code inside
		// this lower. `answered` is read after `runLiftTask` returns, which the hook's call happens before.
		//
		// **Except inside upstream #726's hand-back window**, where the child runs a TASK_CANCELLED callback outside
		// the caller's fence. Where the request does not resume the child (`cancelTransfer.resumes`), an async
		// canceller is released at once and runs on (#999's divergence), so a store waiting there for the caller's
		// slot, inside the child's entry, could wait on a caller that calls back into the child. There the hook
		// answers nothing, and the exit resolves the parent as before, which is also what a sync canceller's
		// judgement after the hand-back already reads (`subtaskCancel`). Since ADR 0181 an async canceller whose
		// request resumes the child waits for the hand-back, as a sync one does, and the exception stays for the
		// case it does not.
		//
		// NEUTER, run: answer inside the window too, with a canceller released at once, and the store deadlocks:
		// the child's taskReturn waits in onResolve's acquireRun for the parent's slot, holding its own, while the
		// parent's sync call of `exited` waits in invokeSync's for the child's. That was
		// TestAReturnInsideTheCancelHandBackIsResolvedAtTheExit's first run until ADR 0181. Since then its canceller
		// waits, and the same neuter reads 4615 in 20 of 20 runs per gate state. Close did not end the deadlock
		// until ADR 0139 (#1398). The seams answerInsideHandBack and cancelNeverResumes together are that neuter,
		// for the witness that it does.
		var answered atomic.Bool
		task.onReturn = func(r liftResult, from *cmThread) {
			callee.h.mu.Lock()
			handingBack := task.inHandBackLocked()
			callee.h.mu.Unlock()
			if handingBack && !answerInsideHandBack {
				return
			}
			answered.Store(true)
			if from == nil {
				from = implicit
			}
			st.storeChain = from.fenceKey
			crossComponentResolve(callee.h.lock, onResolve, callee.sig, r, nil)
		}

		go func() {
			// Last of the deferrals, so after every arm's resolve has landed: the end of the transit that
			// runLiftTask's teardown began (resolveOwed). It runs after endFirstSegment, which may already have woken
			// the parent, and so it asks the judgement again (resolveEnd).
			defer func() {
				if hook := beforeResolveEnd.Load(); hook != nil {
					(*hook)()
				}
				callee.h.lock.resolveEnd()
			}()
			// However the task ends, its first segment has ended by now. The deferral runs after
			// `crossComponentResolve`, and after a trap has locked the store, so a resolution in the first
			// segment is queued, and a trap in it is visible, before the lower wakes.
			defer task.endFirstSegment()
			// **The result store is the last step of the callee's last segment** (F1). An entry that returned
			// EXIT kept its reader (`fenceEntryEnd`), so the store below runs under it, on the segment's
			// chain, which the fence admits as a writer on the caller's slot; the reader is dropped after it.
			defer fenceRelease(implicit)
			// A pending lowering only for a list past the callee's MAX_FLAT_PARAMS (#1701), which its entry stores
			// through its realloc. Every other guest-to-guest call's arguments arrive flat, lowered by the caller's
			// own `canon lower` and crossed by the plan, so nothing else is placed in the callee's memory. This read
			// "no pending lowerings" until #1701.
			res, err := callee.runLiftTask(task, params, pend)
			switch {
			case isTrap(err):
				// **A child's trap locks the store** (def:trap:"current_instance().store.lock_down()", ADR 0105),
				// whether or not it had returned. It resolved the parent's subtask RETURNED with nothing, so the
				// parent read a result of 0 and ran on: task-return-early's no-return row read 70144 on main, and
				// its trap-after and twice rows hung, where both oracles trap. The parent's waits and built-ins
				// end with the lock's error (lockdown.go), which wraps this trap.
				//
				// NEUTER, run: skip this arm, so the trap sets no lock and a child that never returned is resolved
				// with nothing as before, and TestACrossComponentCalleesTrapEndsTheCall's three rows read a hang, a
				// hang and 70144 again, in both gate states.
				callee.h.lock.set(err)
				return
			case answered.Load():
				// Answered at its task.return; the exit adds nothing, and a cancellation request after it is
				// answered by the resolved subtask (beginSubtaskCancel's inline arm).
				return
			case errors.Is(err, errExitedUnresolved):
				// **The implicit Thread exited before the task resolved, so the parent's subtask stays unresolved**
				// (A2, #1698, fcdecfa3's rule). An explicit Thread of the task may still resolve it, through the hook
				// above, as cancel-targeted-resume.wast:97's keeper does. If none does, the parent's wait decides:
				// exit-without-resolving.wast's async-typed WAIT is ADR 0178's deadlock, and its no-wait caller
				// returns.
				//
				// NEUTER, run: drop this arm, so the arm below resolves the parent as a failure, and
				// cancel-targeted-resume:97 and exit-without-resolving:91 trap `unreachable`, the parent reading a
				// status it asserts against, and :92 is locked behind :91's trap.
				// TestACalleeThatExitsUnresolvedLeavesItsParentWaiting reads 70144, a result of 0.
				return
			}
			// The store's chain is the held reader's, so the caller's fence admits it (nil when unfenced).
			st.storeChain = implicit.fenceKey
			if err != nil {
				// A child that was cancelled, or that ended at one of the other lawful ends, resolves the parent's
				// subtask with no value. **The parent gets a terminal state either way**: leaving the subtask
				// unresolved would park the parent forever on a child that is already gone. Any other failure, a
				// decline or an engine error, locks the store instead (ADR 0186), which ends the parent's waits.
				//
				// `onResolve`'s cancel arm is reached only when `cancellationRequested` is set, so a
				// child that failed WITHOUT the parent asking is a different case — see the note in
				// `crossComponentResolve`.
				crossComponentResolve(callee.h.lock, onResolve, callee.sig, liftResult{}, err)
				return
			}
			crossComponentResolve(callee.h.lock, onResolve, callee.sig, res, nil)
		}()

		// The wait is a blocking excursion, counted as at a safepoint, and it ends with the instance's close.
		if werr := c.Blocking(func() error {
			select {
			case <-task.firstSeg:
				return nil
			case <-c.Context().Done():
				return c.Context().Err()
			}
		}); werr != nil {
			return nil, werr
		}

		return func() {
			// The parent's `subtask.cancel` reaching the child's lift task: ADR 0094's mechanism, through
			// the CHILD's handle table, which is its own (`link_component.go` gives every nested
			// instantiation its own `newAsyncHandles`).
			//
			// # The refusal has nowhere to go here, and its channel is elsewhere
			//
			// The model gives `on_cancel` no return value (`OnCancel = Callable[[], None]`, def:OnCancel), so
			// this signature has no slot for one. **That is not the same as the refusal being invisible**:
			// `subtaskCancel` re-checks `st.resolved` after invoking this and returns BLOCKED when the
			// subtask has not resolved, so the parent learns "not cancelled (yet)" whatever the reason
			// `requestCancelAll` declined. That status is the channel.
			//
			// # The window this comment used to describe is CLOSED, in two steps
			//
			// Two earlier drafts were wrong in opposite directions. The first said the refusals *"mean
			// the race is already lost and the subtask will resolve on its own"* — false. The second
			// called the loss *"a recorded gap, not a benign race"*, which was honest about the race and
			// wrong about recording being enough: it rested on the parent learning of the loss through
			// BLOCKED, and grave #892 removed BLOCKED from the sync path. The gap became a **30s hang**,
			// measured as a flaky one (150 composed runs could not all complete; 200 now finish in under
			// three seconds).
			//
			// Both halves are now fixed rather than noted:
			//
			//   1. the task is created and registered **above, synchronously**, so a prompt parent cannot
			//      find nothing to cancel (`newLiftTask`);
			//   2. a cancel landing while the task is still `liftInitial` is **recorded** (ADR 0094 amendment 2). Since
			//      ADR 0182 a task waiting to enter is ended by it, before it starts, so its subtask resolves
			//      CANCELLED_BEFORE_STARTED (status 3), which this adapter's early `onStart` had made unreachable here.
			//      One that has not reached the wait is delivered the cancel when it starts, as before.
			//
			// What remains unreported is a request against a task already **past** running, which
			// `ErrCancelNotRunning` names and which genuinely is the lost race: the subtask has resolved
			// and the parent will read its real status.
			//
			// **The request and the #726 hand-back are armed in one critical section**, so the child cannot
			// take the delivery between them and leave the canceller with nothing to wait for.
			// The canceller's chain, which a callee the request resumes runs its TASK_CANCELLED entry on (ADR 0181).
			caller.mu.Lock()
			chain := st.cancelChain
			caller.mu.Unlock()
			// Whether the callee's implicit Thread is blocked, read before the arming and outside the instance's lock: a
			// Thread that wakes in between is one the request came before, as the pin's one runner orders them (grave #1775).
			blocked := callee.threads.blockedAt(task.threadIdx)
			callee.h.mu.Lock()
			// **The request is this subtask's task's, and no other's**: a lower binds its subtask's cancel to its own call
			// (def:canon_lower:"subtask.on_cancel = callee(on_start, on_resolve)"), the one callee task's
			// `request_cancellation`. It was every task the callee instance hosted, so a cancel of one subtask delivered
			// TASK_CANCELLED to a sibling: the lane's async/cancel-targeted-resume.wast:607, once its worker could take a
			// future across the call (ADR 0187), had its worker's callback take TASK_CANCELLED where it waited for its
			// FUTURE_READ, and trap.
			//
			// NEUTER, run: request every hosted task's cancellation again, and async/cancel-targeted-resume.wast:607 ends
			// with the store's lock over its worker callback's `unreachable` trap, 3 of 3.
			//
			// **And only while the instance still hosts it as cancellable**, which is the set the request was asked of:
			// a task whose implicit Thread has exited leaves it, and is not cancelled (requestCancelAllLocked's domain).
			//
			// NEUTER, run: request it whether or not it is there, and async/cancel-targeted-resume.wast:97 hangs: its
			// task's implicit Thread has exited, so the request arms a hand-back nothing makes.
			if _, hosted := callee.h.cancellable[task]; hosted {
				//nolint:errcheck // No slot in the model's OnCancel signature (`OnCancel = Callable[[], None]`,
				// def:OnCancel). The only refusal left is ErrCancelNotRunning — a task already past running, whose
				// resolved status the parent reads anyway — so there is nothing here a caller could act on.
				_ = task.requestCancelLocked()
			}
			armed = task.armTransferLocked(callee.h, chain, blocked)
			callee.h.mu.Unlock()
			// A hand-back window opening exempts the callee from this caller's fence (F1), so a callee
			// reader waiting on it re-checks, and a callee scheduler that skipped its Thread on the fence
			// runs it now.
			caller.fenceSignal()
			callee.h.kick()
		}, nil
	}
}

// crossComponentResolve is the single place a child's outcome becomes the parent's subtask resolution.
//
// Named rather than inlined so the two call sites cannot drift, and because the result lift is the one
// piece of this slice with no prior code path — the piece where a wrong implementation is **silently**
// wrong rather than loudly broken, since a mis-lifted result is a value of the right type and the wrong
// contents.
// `res` is the whole resolution, not just its flat words, because a child whose `task.return` lifted
// eagerly has the authoritative value there — the same precedence rule `liftFlatResult` applies for a
// host caller. A sibling guest must not be handed the stale words when the host would not be.
//
// **A failure that is not one of the lawful ends locks the store** (ADR 0186), with the failure as its cause, as a
// trap does (ADR 0105), and resolves nothing: the caller's lower, waits and built-ins then end with the lock's error.
// It resolved the caller RETURNED with nothing stored (#1717), so a caller that read no result passed over a decline
// or an engine error in its callee, and an invalid `char` result read as a return.
func crossComponentResolve(lock *storeLock, onResolve func(canon.Value), sig *FuncType, res liftResult, callErr error) {
	if callErr != nil {
		// NEUTER, run: resolve every failure as a lawful end, as before, and TestACrossComponentCalleesDeclineLocksTheStore's
		// decline and engine-error rows resolve with no value and leave the store unlocked. With A5's caller-side load
		// neutered as well (the "no load" NEUTER in bindCrossComponent), the lane's async/cross-abi-calls:487 then
		// passes over its callee's arity error, as it did before ADR 0186.
		if !endsWithNoValue(callErr) {
			lock.set(callErr)
			return
		}
		// The model's `on_resolve(None)` (def:canon_lower.on_resolve:"if result is None:") — no result. Burroughs' `onResolve` reads
		// `cancellationRequested` to choose the terminal state, so this is the cancel arm when the parent
		// asked. When it did not ask, this is a RETURNED carrying nothing. **A child's trap does not reach
		// here** (ADR 0136): it locks the store, as the model's trap does, and so does any failure but a lawful end.
		//
		// **`NoResolution`, the model's `on_resolve(None)`, named** (#1009). This was the zero Value, which is
		// `bool` false, so the store could not tell "no result" from a result and chose by the cancel request
		// instead.
		onResolve(canon.NoResolution())
		return
	}
	v, err := crossComponentValue(sig, res)
	if err != nil {
		// A result that does not lift: a trap the model makes there, such as a `char` outside the Unicode scalar
		// values, or a shape this engine declines by name. Either locks the store (ADR 0186), so the caller is not
		// handed a return with no value.
		//
		// NEUTER, run: resolve with NoResolution here, as before, and TestACrossComponentResultThatDoesNotLiftLocksTheStore's
		// `char` row reads 21, where wasmtime 49.0.3 traps.
		lock.set(err)
		return
	}
	onResolve(v)
}

// endsWithNoValue reports whether a cross-component callee's failure is a lawful end, which resolves its caller with
// no value (ADR 0186): a cancellation, a Close that ended the callee at a safepoint (contract §2 T-5.4), an instance
// closed before a callback was called (contract §5 H-3), a parked Thread the wake ended, or a store already locked,
// whose first cause stands. The first three are every class the lane's census found here. Any other failure is a
// decline or an engine error, and locks the store.
func endsWithNoValue(err error) bool {
	return errors.Is(err, ErrCancelled) || errors.Is(err, interp.ErrTerminated) || errors.Is(err, interp.ErrClosed) ||
		errors.Is(err, errThreadKilled) || errors.Is(err, ErrInstanceLocked)
}

// ErrCrossComponentResult refuses a cross-component result this slice cannot carry.
//
// # Why the scope is scalars, and why that is a boundary rather than laziness
//
// A child's `task.return` hands over **flat core values in the child's own ABI**. For a scalar that is
// the value itself. For anything aggregate — a string, a list, a record — the flat value is a *pointer
// into the child's memory*, which the parent cannot read: the two components have different memories and
// different allocators, so carrying one across means copying through the parent's `realloc` with the
// child's memory as the source.
//
// That copy is real work with its own witnesses, and it is **not** what #888 registered. The artefacts in
// the tree return `u32` (`receipt/`'s `run: async func(id: u32) -> u32`), so scalars are what the measured
// cases need. An aggregate refuses **by name at the resolution**, so the boundary is a message a reader
// meets rather than a silent truncation — the same discipline `ErrCancelNotRunning` applies to an
// unmeasured branch.
var ErrCrossComponentResult = fmt.Errorf("%w: cross-component result shape is not carried yet", ErrUnsupportedForm)

// crossComponentValue lifts a child lift's flat results into the component value the parent's lower
// lowers to its retptr, using the CHILD's own lift signature as the type.
//
// The signature is the child's and not the parent's import declaration on purpose: the flat values came
// out of the child's `task.return`, so the child's result type is what describes them. They agree when the
// composition is well-typed, and when they do not, the one that describes the bytes is the right oracle.
func crossComponentValue(sig *FuncType, res liftResult) (canon.Value, error) {
	// An eagerly-lifted value is authoritative here for `liftFlatResult`'s reason, and the kind check is
	// the same one: a value of the wrong kind is a mis-typing whichever direction it came from.
	if res.lifted != nil {
		if sig == nil || sig.Result == nil {
			return canon.Value{}, fmt.Errorf("%w: the callee declares no result but its task.return lifted a %s",
				ErrCrossComponentResult, res.lifted.Type.Kind)
		}
		want, werr := canonTypeOf(*sig.Result)
		if werr != nil {
			return canon.Value{}, fmt.Errorf("%w: the callee's declared result cannot be carried: %w",
				ErrCrossComponentResult, werr)
		}
		if res.lifted.Type.Kind != want.Kind {
			return canon.Value{}, fmt.Errorf("%w: the callee declares a %s result but its task.return lifted a %s",
				ErrCrossComponentResult, want.Kind, res.lifted.Type.Kind)
		}
		return *res.lifted, nil
	}
	if sig == nil || sig.Result == nil {
		// No result: `hasResult` is false at the bind site, so the lower ignores the value entirely. An
		// explicit empty is returned rather than an error, because "returns nothing" is a shape this
		// carries perfectly — grave #885's guest is exactly it.
		return canon.Value{}, nil
	}
	// **These arms are the SYNC path's now** (#903). An async child resolves through `task.return`, which
	// lifts eagerly and whose value is preferred above, so the switch below is reached only by a sync
	// cross-component call — which has no `task.return` and therefore nothing lifted.
	//
	// That division is why the eager lift had to grow past `u32` in the same breath as it landed: these
	// arms used to serve the async path too, so an async child returning `bool` worked here and would have
	// begun trapping. The two sets are deliberately not merged — a sync child's result is its core
	// function's return value, with no memory and no guest resumption in between, so it genuinely is just
	// the word.
	if len(res.flat) != 1 {
		return canon.Value{}, fmt.Errorf("%w: child returned %d flat values for a %s result, want 1",
			ErrCrossComponentResult, len(res.flat), valKindName(sig.Result.Kind))
	}
	// **Every one-word kind lifts through the codec's `def:lift_flat` arm**, the one the async path's eager lift
	// uses: the integers, `bool`, `f32` and `f64` (a NaN canonicalized), `char` (which traps outside the Unicode
	// scalar values) and `flags`. This switch named the integers and `bool` alone until #1676, so an `f64`
	// result fell into the arm below, whose message called it a pointer into the child's memory.
	//
	// NEUTER, run: drop `VF64` from the case list, and `async/cross-abi-calls:501` is declined by name again,
	// and TestACrossComponentResultShapeRefusesByName's f64 row fails.
	switch sig.Result.Kind {
	case VBool, VU8, VU16, VU32, VU64, VS8, VS16, VS32, VS64, VF32, VF64, VChar, VFlags:
		ct, err := canonTypeOf(*sig.Result)
		if err != nil {
			return canon.Value{}, fmt.Errorf("%w: the callee's declared result cannot be carried: %w",
				ErrCrossComponentResult, err)
		}
		v, err := canon.LiftFlatScalar(ct, res.flat[0].Bits)
		if err != nil {
			// A `char` outside the Unicode scalar values is the reachable case, and the model traps there
			// (def:convert_i32_to_char), as the async path's eager lift does.
			return canon.Value{}, &interp.Trap{Reason: fmt.Sprintf("the callee's %s result: %v", ct.Kind, err)}
		}
		return v, nil
	default:
		// A string or an aggregate lands here. Its flat value is a pointer into the CHILD's memory, so carrying
		// it means copying through the parent's realloc. The refusal names the kind, so a reader meeting it
		// knows which shape to build next.
		return canon.Value{}, fmt.Errorf("%w: %s — a string or an aggregate result is a pointer into the "+
			"CHILD's memory, so carrying it means copying through the parent's realloc (#888 scoped this out)",
			ErrCrossComponentResult, valKindName(sig.Result.Kind))
	}
}
