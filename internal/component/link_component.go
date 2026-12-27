// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	bin "github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// The component-space half of the instantiation walk (PR B, to run-callable): canon lift, component
// instances (a nested component is the same walk applied to its own stream, its imports supplied by the
// instantiation args), and the component-level exports. Value marshaling through the codec and the
// borrow-lifetime discipline are the remaining exit work; run() moves no values, so it is callable
// without them.

// compFunc is a component-level function. Invoking it runs the lifted core func through its owning
// instance; a stub func (from an import the engine does not fill) refuses by name. run() has no
// parameters and an empty result, so no value marshaling is needed here.
type compFunc struct {
	core     coreDef
	stubName string    // non-empty: a refusing host func naming the unfilled import
	sig      *FuncType // the component signature of a canon lift (its export type), for the Call refusal

	// Async (callback) lift fields (2nd async guest, #785): when async is set, invoke() runs the callback
	// loop rather than a single sync call. `core` is the callee (the first call, with the lifted params);
	// `h` holds the current lift task. `cb` is the callback core func for re-entry, threaded in #871 —
	// which is also when it was first captured at all: before that, `cn.Opts.Callback` was only
	// nil-checked to set `async`, so nothing held the func the loop had to call.
	async bool
	h     *asyncHandles
	cb    coreDef // the `(callback $f)` canonopt's core func — the re-entry target

	// threads is the instance's component-model Thread table (ADR 0100 phase 1). A lift registers its
	// implicit Thread here on entry and frees it on exit, which is `enter_implicit_thread` /
	// `exit_implicit_thread` in the reference.
	threads *threadTable

	// res is the instance's table of host-resource handles (ADR 0117), so a cross-component call can move an
	// own<R> into it and out of it rather than pass the caller's index (#1281, cross_handles.go). resAt is the
	// instance's walker's `hostResourceAt`: a handle in `sig` names its resource by an ordinal of this
	// instance's type index space, which only this instance's walk can resolve.
	res   *hostResources
	resAt func(typeIdx uint32) *hostResource

	// The lift's own `(memory $m)` and `(realloc $f)` canonopts, for lowering an argument that does not
	// fit in flat words — a `string` today (#902).
	//
	// `reallocCore` is a **coreDef and not an `*interp.Extern`**, because the host calls it as an ordinary
	// guest call through `inst.Invoke`: that gets the thread, the stack and the safepoint handling for
	// free and keeps the call visible to a stop-the-world. A synthesized `CanonCaller` would be a second
	// route into guest code that the safepoint and lock controls have never checked.
	//
	// `mem` is the extern because the write goes through `interp.WriteBoundaryMemory`, which takes ADR
	// 0073's growth lock and resolves the image **inside** it — necessary here and not merely tidy,
	// because `cabi_realloc` can grow the memory on its way to returning the pointer.
	mem         *interp.Extern
	reallocCore coreDef
	// enc is the lift's `string-encoding` canonopt (#1663): a string lowered into the callee's memory as an argument
	// (argHeap) or lifted from it as a result (liftHeap) is in this encoding. Zero, utf8, for a lift that names none.
	enc canon.StringEncoding
	// postReturnCore is the lift's `(post-return $f)` canonopt, run after a sync lift's result is lifted
	// (`def:canon_lift`, #1058). Zero when the lift has none.
	postReturnCore coreDef

	// There is deliberately NO `result` field here (#869). It held the async lift's last resolution, and
	// a `compFunc` is **shared by every concurrent caller of its export** — so with several lift tasks
	// per instance two callers wrote and read one field and could receive each other's result.
	//
	// Measured, not reasoned: `go test -race` reported a data race between the write at
	// `invokeAsyncLiftWith` and the read in `CallValues`, on the slice's own concurrent acceptance arm.
	// **That arm passed without `-race`** — the crossing is timing-dependent, so asserting per-caller
	// values was necessary and not sufficient to find it. The result now travels back as a return value,
	// which is per-call by construction rather than by locking.

	// sigOnce and sigFacts are the codec's reading of `sig`, resolved on the export's first call and read by every
	// call after (sigTypes, ADR 0144). Unlike the result above, they are a function of `sig` alone, so every caller
	// would compute the same facts, and the Once writes them before any caller reads them.
	sigOnce  sync.Once
	sigFacts liftSigFacts
}

// liftSigFacts is what an export call asks the codec about its signature: whether it can carry it, and the declared
// result's codec type. Both are functions of `sig` alone, which the walk resolved at bind and nothing writes after.
type liftSigFacts struct {
	unmodeledKind ValKind // canonSigUnmodeled's answer
	unmodeled     bool
	result        canon.Type // canonTypeOf(*sig.Result), when sig declares a result
	resultErr     error
}

// sigTypes is f's signature facts, resolved once (ADR 0144). They were resolved on every export call: CallValues and a
// served request each walked the signature to ask whether the codec could carry it, and walked the result again to
// check a task.return's lifted value against it, so a wit-bindgen guest's hello request walked its handle signature
// three times.
//
// **Once per compFunc, on its first call, and not at bind**, which is where `sig` is resolved: a compFunc is per
// instance and shared by that instance's concurrent callers, so the facts are written once under the Once, before any
// reader; and a test builds a compFunc by literal, so a fact a constructor could skip is derived where it is read.
//
// NEUTER, run (2026-11-30, darwin/arm64): resolve them on every call, and TestAWarmHostCallBuildsNoCanonType reads 3
// allocations a read of its signature's facts, a list parameter and a record result, where it wants 0.
func (f *compFunc) sigTypes() *liftSigFacts {
	f.sigOnce.Do(f.resolveSigFacts)
	return &f.sigFacts
}

func (f *compFunc) resolveSigFacts() {
	f.sigFacts.unmodeledKind, f.sigFacts.unmodeled = canonSigUnmodeled(f.sig)
	if f.sig != nil && f.sig.Result != nil {
		f.sigFacts.result, f.sigFacts.resultErr = canonTypeOf(*f.sig.Result)
	}
}

// invoke runs the func and discards any resolution. Its callers are the lift-loop tests: `run()` was one until
// ADR 0120, and its result is now read (Instantiated.callResult), since a `run` returning err exits 1.
func (f *compFunc) invoke() error {
	_, err := f.invokeWith(context.Background())
	return err
}

// invokeWith is invoke carrying flat core params (#864's value-carrying export call). `invoke()` is this
// with the resolution discarded. run() called `invoke()` until ADR 0120 and calls this now, to read its
// result.
// It returns the lift's results: what `task.return` lowered for an async lift, or the core func's own
// returns for a sync one. **Returned rather than stored on the func** — see the comment where the
// `result` field used to be.
//
// This said "or nil for a sync lift, which moves no values through this path" until #888 found two
// callers that needed them; the repair is in the sync branch below, with how it surfaced.
// `ctx` is the call's cancellation channel (#880, #858). It is carried to the two places a lift task can
// wait — the park and the entry semaphore — by being stored on the task, so no intermediate signature
// needs it. A sync lift ignores it: it does not wait.
// invokeWithPending is `invokeWith` carrying arguments whose bytes must be placed in guest memory before
// the callee runs (#902). `invokeWith` is this with no arguments at all: `invoke` and the lift-loop tests,
// whose exports take none. `invokeWithCaller` is this with flat arguments and a waiting caller. The
// "sixteen call sites" this paragraph once counted had become the two cross-component arms, which moved to
// `invokeWithCaller` with ADR 0104's amendment, and `invokeWith` lost its parameter list with them.
//
// **A pending lowering on a sync lift is performed inside its run slot** (ADR 0103). This refused it until
// the adapter, on the ground that *"the sync path has no task and no entry slot"*. The task half stays
// true, but ADR 0101 gave the sync path its slot: `invokeWith` holds the instance's run slot from before
// the callee runs until after `post-return`. That is the exclusive region the model's ordering needs, the
// allocation and the call it feeds being one.
//
// `caller` is the sync cross-component caller whose agent waits on the call, or nil for an embedder's call.
// A sync callee's lowering and lift poll it (`invokeSync`, ADR 0104).
func (f *compFunc) invokeWithPending(ctx context.Context, params []interp.Value, pend []pendingLower,
	caller *interp.CanonCaller,
) (liftResult, error) {
	if f.async {
		if isExclusiveCall(ctx) { // answered at the resolution, as `call_async` is (ADR 0180)
			return f.runLiftTaskAnsweredAtReturn(f.newLiftTask(ctx), params, pend)
		}
		return f.runLiftTaskToResolution(f.newLiftTask(ctx), params, pend)
	}
	return f.invokeSync(ctx, params, pend, caller)
}

func (f *compFunc) invokeWith(ctx context.Context) (liftResult, error) {
	return f.invokeWithCaller(ctx, nil, nil)
}

// invokeWithCaller is `invokeWith` for a sync cross-component call whose caller's agent waits on it: `caller`
// is that agent's `CanonCaller`. A sync callee then runs under the caller's blocked mark (`invokeSync`, ADR
// 0104's amendment of 2026-10-18). There are two such callers that need no adapter: the flat-word
// passthrough, and an async lower of a sync lift (#1050).
func (f *compFunc) invokeWithCaller(ctx context.Context, params []interp.Value, caller *interp.CanonCaller) (liftResult, error) {
	if f.stubName != "" {
		return liftResult{}, fmt.Errorf("%w: %s (stub host)", ErrLinkRefused, f.stubName)
	}
	if f.core.inst == nil {
		return liftResult{}, fmt.Errorf("%w: component func has no invocable core func (lift target unresolved)", ErrUnsupportedForm)
	}
	if f.async {
		return f.invokeAsyncLiftWith(ctx, params)
	}
	return f.invokeSync(ctx, params, nil, caller)
}

// invokeSync runs a sync lift: the reference's `def:canon_lift` for a sync callee. Inside the instance's run
// slot it lowers any pending arguments through the lift's realloc, calls the core func, lifts a spilled
// result from the lift's memory, and calls `post-return`. That order is the reference's (ADR 0103).
func (f *compFunc) invokeSync(ctx context.Context, params []interp.Value, pend []pendingLower,
	caller *interp.CanonCaller,
) (liftResult, error) {
	if f.stubName != "" {
		return liftResult{}, fmt.Errorf("%w: %s (stub host)", ErrLinkRefused, f.stubName)
	}
	if f.core.inst == nil {
		return liftResult{}, fmt.Errorf("%w: component func has no invocable core func (lift target unresolved)", ErrUnsupportedForm)
	}
	// **A sync lift's results travel back too, and they used to be dropped here.** This was
	// `_, err := ...; return nil, err`, with the doc comment above saying "nil for a sync lift, which
	// moves no values through this path" — true of the callers that existed, and false as a statement
	// about the path.
	//
	// It surfaced twice in #888, from opposite directions. `CallValues` on a sync export declaring a
	// result refused with *"the guest returned 0 flat value(s); one is expected"* — the guest had returned
	// one and this discarded it. And the **sync cross-component arm** (`bindCrossComponent`) hands its
	// caller whatever this returns, so a sync guest-to-guest call would have silently produced no result:
	// a wrong value reported as success, which is the outcome the async arm's discriminant work exists to
	// avoid.
	//
	// Returning them is strictly wider: `invoke()` discards the slice, and every other caller was already
	// reading `nil` as "no values".
	//
	// A sync lift carries **no** eagerly-lifted value: there is no `task.return` on this path, so the
	// core func's own returns are the whole result and the caller lifts them. That asymmetry is what
	// `liftResult` exists to make explicit rather than leave to a nil check nobody documents.
	// **The implicit Thread is registered here and freed on every exit path** — the reference's
	// `enter_implicit_thread` (which ends in `self.inst.threads.add`, so the allocation is eager) and
	// `exit_implicit_thread`, called from `canon_lift`'s sync arm after the callee and `post_return`
	// have run.
	//
	// The `defer` is the whole of "every exit path": a sync lift can leave by a trap as readily as by a
	// return, and a free that ran only on success would leak the slot on exactly the runs an operator
	// is already investigating.
	//
	// **Eager, not lazy, and that is a repair rather than a preference.** The first draft of this slice
	// allocated inside the `thread.index` built-in on first use, and argued the laziness was harmless
	// because registration ORDER only matters once a second Thread exists. The argument was about the
	// wrong thing: lazy allocation has no natural free point — the index lands on the per-call stack,
	// the stack dies with the call, and nothing frees the table entry. Measured: three calls on one
	// instance read 1, 2, 3 where the reference gives 1, 1, 1.
	// No task: a sync lift has none. Its own owner, so the Threads it creates are scoped to it (#970).
	// Its function's TYPE is recorded, since the sync tail judges a sync-typed function only (grave #1267).
	// An async lower's first-segment record travels in the context (ADR 0183's point 2).
	implicit := &cmThread{
		implicit: true, asyncTyped: f.sig != nil && f.sig.Async, embedder: claimEmbedderCall(ctx),
		seg: segFrom(ctx), judgedCaller: judgedCallerFrom(ctx),
	}
	implicit.owner = implicit
	embedderEntry := implicit.embedder // read before the Thread is registered, while no other goroutine can see it
	// **An async-typed sync lift holds its instance's exclusive hold until its implicit Thread exits** (ADR 0184). The
	// reference's `needs_exclusive()` is true for a sync lift (def:Task.needs_exclusive), and `enter_implicit_thread`
	// waits while another holds `exclusive_thread`, then sets it, for an async-typed function only. Taken before the
	// run slot, as `entrySem` always is, and before the Thread is registered, as the reference's `threads.add` follows
	// the wait. A sync-typed lift takes none.
	//
	// NEUTER, run: take no hold, and every row of TestAnAsyncTypedSyncLiftHoldsItsInstanceExclusively reads main's
	// answer: resumed 11 and after 129; stuck traps `unreachable`, its callee entering at once where its caller asserts
	// STARTING; and cancelled traps on a handle 0, its callee having returned inside the lower.
	exclusive := implicit.asyncTyped
	if exclusive {
		if err := f.h.enterExclusive(implicit.seg, implicit.embedder, ctx.Done()); err != nil {
			return liftResult{}, err
		}
	}
	tid := f.threads.add(implicit)
	if exclusive {
		f.h.holdExclusive(implicit)
		defer f.h.leaveExclusive(func() { f.threads.remove(tid) })
	} else {
		defer f.threads.remove(tid)
	}
	// The callee starts when it is admitted (ADR 0182's rule): the model's `task.start()` after `enter_implicit_thread`.
	// An entry that did not wait starts inside the first segment, so its lower answers STARTED. A late one's STARTED
	// event is published at the end of the segment the start is made in (`publishStartLocked`).
	if seg := implicit.seg; seg != nil && seg.start != nil {
		s := seg.start
		seg.start = nil
		s()
	}
	// The parent's subtask is resolved after this teardown, by the lower's goroutine, so the resolve is counted in
	// transit before the Thread stops being visible (ADR 0178's G4), as runLiftTask's teardown counts a callback
	// callee's. `segThread` says the count began here.
	if seg := implicit.seg; seg != nil {
		seg.segThread = implicit
		defer f.h.lock.resolveBegin()
	}
	// A sync-typed task in progress holds the store's tick under an exclusive call (ADR 0180's point 3). The end is
	// deferred between the Thread's removal and the slot's release, so it runs after the release: the release's kick
	// is held while this task is still counted, and the count's end delivers it.
	if l := f.h.lock; l != nil && !implicit.asyncTyped {
		l.syncTaskBegin()
		defer l.syncTaskEnd()
	}
	// **The run slot, which this path did not take until #975** (ADR 0101): one task of the instance
	// executes at a time, as the reference's store runs one thread at a time. Without it two callers of a
	// sync export executed guest code in parallel over one unshared memory. The wait may be abandoned on
	// the context because nothing has entered yet.
	//
	// NEUTER THIS to bring #975 back: `TestTwoCallsIntoOneInstanceNeverExecuteAtOnce` then sees the second
	// caller reach its probe while the first is inside it.
	//
	// **Under the CALLER's chain when there is one** (runChainFrom): a synchronous cross-component call
	// passes its chain in the context, so a call back into an instance this chain already holds re-enters
	// it. Keyed by agent until #984, which found #976's keying self-deadlocking exactly
	// that chain (`reenter.wasm`).
	ch := runChainFrom(ctx)
	// **An entry after a wait to enter is a later segment, on a fresh chain under a reader of the caller's fence**
	// (#1720), as a callback callee's is (enterTask, entryChain). The wait ended the first segment (enterExclusive), so
	// the caller's lower has answered and the caller runs on; it resumes only between this Thread's segments, as the
	// reference's caller does. The reader before the slot (F1), and the async lower's goroutine drops it after the
	// result's store (`seg.segThread`).
	//
	// NEUTER, run: either half alone fails. Take no reader, or take it on the caller's chain, and
	// TestALateEntryRunsOnAFreshChain's held early-wake-sync rows read 240 where wasmtime reads 800, 6 of 6 each: with
	// no reader the caller's writer has no segment to wait for, and on the caller's chain the fence admits it.
	if seg := implicit.seg; seg != nil && seg.firstSegEnded() {
		ch = &runChain{}
		fenceAcquire(f.h, implicit, ch)
	}
	// **A sync cross-component caller's wait ends at its own engine's end too** (ADR 0139, #1398). Its context is
	// `context.Background()` carrying its chain (`callerChainContext`), so `ctx.Done()` is nil, and before #1398
	// nothing could end this wait: E2-in-a's neuter found a parent's sync call waiting here for a child's slot while
	// the child's task.return waited for the parent's. The caller's agent's context is its thread's lifetime, which its
	// core instance's Close and ADR 0090's teardown end; Close's stop, inside acquireRunFor, ends it for every caller.
	var engine <-chan struct{}
	if caller != nil {
		engine = caller.Context().Done()
	}
	if !f.h.acquireRunFor(ch, implicit, ctx.Done(), engine) {
		if ctx.Err() != nil {
			return liftResult{}, fmt.Errorf("%w: the call's context ended while waiting for this instance to "+
				"finish executing another task", ErrCancelled)
		}
		return liftResult{}, fmt.Errorf("%w: Close, or its caller's teardown, ended this call while it waited for the "+
			"run slot", errThreadKilled)
	}
	defer f.h.releaseRunFor(ch)
	// **An embedder's call that fails with a trap locks the store before that release** (grave #1786), as the reference
	// locks it inside the trap (def:trap, `store.lock_down()`), so nothing of the store runs between the two. Every
	// failed return below passes through `lockOnEmbedderTrap`. The lock was set only by `storeLock.finish`, after the
	// release. In between, the scheduler could run a Thread the call had made ready, an orphan once this lift
	// returned, and its trap took the lock first. `finish` then reported the call as refused by a lock over the other
	// Thread's trap: the lane's async/during-sync-call-blocking-ops:239 to :247, once on CI under -race. The value set is
	// the one `finish` sets, so a call that loses no race reads as before.
	//
	// NEUTER, run: drop the `set`, and TestAFailedCallsTrapLocksTheStoreBeforeAThreadItReadiedRuns' first iteration
	// reads `ErrInstanceLocked` over "integer divide by zero" in 5 of 5 runs, plain and under -race, where wasmtime
	// 49.0.3 reads the call's `unreachable`.
	if implicit.seg != nil {
		// A first segment that re-entered its caller's hold (ADR 0183's point 3). A sync lift takes no task, so the
		// task current under the slot is the lender's.
		//
		// NEUTER, run: drop this note, and the lane's async/reentrance:658 panics "park appended to the ready queue
		// with the run slot not held".
		f.h.mu.Lock()
		lift := f.h.lift
		f.h.mu.Unlock()
		f.h.noteLent(implicit, ch, lift)
	}
	// The arguments whose bytes belong in this lift's memory are lowered here, inside the slot, through the
	// lift's realloc: `def:canon_lift`'s `lower_flat_values` with the callee's options (ADR 0103). A sync
	// cross-component caller's agent waits on this lowering and on the result's lift, so both poll it (ADR 0104).
	if len(pend) > 0 {
		if err := f.lowerPending(pend, params, caller); err != nil {
			return liftResult{}, f.lockOnEmbedderTrap(embedderEntry, err)
		}
	}
	// **The callee executes under the caller's blocked mark** (contract §3 SP-1; ADR 0104's amendment of
	// 2026-10-18). A sync cross-component caller's agent waits here while this lift's instance, another world,
	// runs. Without the mark, a `Stop` of the caller waited for the callee to return, which for a callee that
	// loops is unbounded. Nothing writes the caller's memory in the span, because the callee has its own. A
	// re-entry into the caller (a callback) is a new entry, which polls at its first frame. The span ends in
	// `leaveBlocked`, which polls before the adapter touches the caller's memory again. That is the entry rule.
	//
	// NEUTER THIS by invoking without the mark, and `TestAStopOfTheCallerDoesNotWaitForItsCallee` misses its
	// bound.
	flat, err := underCallerMark(caller, func() ([]interp.Value, error) {
		return f.core.inst.InvokeCMThread(f.core.name, tid, params...)
	})
	if err != nil {
		return liftResult{}, f.lockOnEmbedderTrap(embedderEntry, err)
	}
	// **A spilled result is lifted from this lift's memory now**, before `post-return` may free it
	// (`def:lift_flat_values` past `def:MAX_FLAT_RESULTS`): the core func returned a pointer to it. Lifting
	// it later, after the slot is released, would read a buffer the guest is entitled to reuse.
	var lifted *canon.Value
	if f.sig != nil && f.sig.Result != nil {
		if n, ok := flatWords(*f.sig.Result); ok && n > maxFlatResults {
			v, lerr := f.liftSpilledResult(flat, caller)
			if lerr != nil {
				return liftResult{}, f.lockOnEmbedderTrap(embedderEntry, lerr)
			}
			lifted = &v
		}
	}
	// **A host call's stream or future result is lifted here, inside the slot and before `post-return`** (ADR 0193),
	// as def:canon_lift lifts the result before the Thread's exit. The lift's traps are the call's own, so a failed one
	// locks the store before the release, as every embedder trap does.
	//
	// NEUTER, run: skip the lift, and every trapping row of TestAHostCallOfAStreamOrFutureResultLiftsItsEnd that
	// traps at the lift returns callValues's engine error instead.
	if r := hostResultEndFor(ctx, f); r != nil {
		if lerr := r.liftAndDrop(f, flat); lerr != nil {
			return liftResult{}, f.lockOnEmbedderTrap(embedderEntry, lerr)
		}
	}
	// **An async lower's caller is resolved here, inside the slot and before `post-return`** (ADR 0183's point 2), as
	// the reference's `task.return_(result)` precedes `post_return` and the Thread's exit (def:canon_lift). Resolved
	// after the release, a caller resumed by that release could read its subtask unresolved: the store landed under a
	// reader keyed by the caller's own chain, which the caller's fence admits.
	//
	// NEUTER, run: resolve from the lower's goroutine after the call returns instead, and
	// TestAnAsyncLowersCallerIsResolvedInsideTheCalleesSlot's sync-lift and wait rows trap `unreachable`, 3 of 3 plain
	// and under -race: their checks poll the subtask before the store. Without the seam's window it showed in 2 of 50
	// plain runs and none of 20 under -race.
	if seg := implicit.seg; seg != nil && seg.onReturn != nil {
		seg.onReturn(liftResult{flat: flat, lifted: lifted}, implicit)
	}
	// **`post-return`, after the lift** (`def:canon_lift`, #1058), with the core func's own flat results, and
	// with `may_leave = False`, as the reference clears it around the call. It was decoded and never run.
	//
	// NEUTER THIS by skipping the call, and `TestASyncLiftsPostReturnRunsAfterItsResult` reads 100 again.
	if f.postReturnCore.inst != nil {
		// The callee's own code again, so under the caller's mark again (ADR 0104's amendment).
		if _, perr := underCallerMark(caller, func() ([]interp.Value, error) {
			return f.postReturnCore.inst.InvokeMayNotLeave(f.postReturnCore.name, flat...)
		}); perr != nil {
			return liftResult{}, f.lockOnEmbedderTrap(embedderEntry, perr)
		}
	}
	// **A trap in one of this lift's Threads is this call's trap** (ADR 0101's Option A, point 7), even
	// when the lift returned normally after it: the reference's trap ends the computation.
	if ferr := f.threads.finish(implicit); ferr != nil {
		return liftResult{}, f.lockOnEmbedderTrap(embedderEntry, ferr)
	}
	return liftResult{flat: flat, lifted: lifted}, nil
}

// lockOnEmbedderTrap locks the store with err when the lift is an embedder's call (`embedder`) and err is a trap,
// and returns err (grave #1786). `invokeSync` calls it at each failed return inside the run slot, so the lock is set
// before the slot's deferred release, with the error `storeLock.finish` would set after it. A cross-component callee's
// failure is left to its caller's lift, whose error carries it. That caller's gap is the one the lane read.
func (f *compFunc) lockOnEmbedderTrap(embedder bool, err error) error {
	if embedder && isTrap(err) {
		f.h.lock.set(err)
	}
	return err
}

// liftSpilledResult lifts a sync lift's result that spilled past MAX_FLAT_RESULTS: the core func returned
// one pointer, and the value is stored there in the lift's own memory (`def:lift_flat_values`, the `load`
// arm). A guest whose pointer is misaligned or out of bounds faults, as the reference traps. `caller` is the
// sync cross-component caller whose agent waits on the lift, or nil (`lowerPending`'s).
func (f *compFunc) liftSpilledResult(flat []interp.Value, caller *interp.CanonCaller) (canon.Value, error) {
	if len(flat) != 1 {
		return canon.Value{}, &interp.Trap{Reason: fmt.Sprintf(
			"a sync lift whose result spills returned %d core values, want 1 (the pointer)", len(flat))}
	}
	ct, err := canonTypeOf(*f.sig.Result)
	if err != nil {
		return canon.Value{}, fmt.Errorf("%w: a sync lift's spilled %s result: %w",
			ErrUnsupportedForm, valKindName(f.sig.Result.Kind), err)
	}
	if f.mem == nil {
		return canon.Value{}, fmt.Errorf("%w: a sync lift's %s result spills to memory, and the lift names no "+
			"(memory) canonopt", ErrUnsupportedForm, valKindName(f.sig.Result.Kind))
	}
	// **The pointer must be aligned to the result** (#1638): def:lift_flat_values traps where it is not, before
	// it loads. LoadVia checks bounds and not alignment, so a callee returning a misaligned pointer was read.
	// NEUTER THIS check, and the component-model lane's values/alignment.wast:27 returns, and no other row moves.
	ptr := int(uint32(flat[0].Bits))
	if a := canon.Alignment(ct); ptr%a != 0 {
		return canon.Value{}, &interp.Trap{Reason: fmt.Sprintf("unaligned pointer: a sync lift's spilled %s result "+
			"is at %d, which is not aligned to %d (def:lift_flat_values)", ct, ptr, a)}
	}
	v, err := canon.LoadVia(liftHeap{f, caller}, ct, ptr)
	if err != nil {
		return canon.Value{}, &interp.Trap{Reason: fmt.Sprintf("a sync lift's %s result: %v", ct, err)}
	}
	return v, nil
}

// liftResult is what one invocation resolved to.
//
// # Why a struct and not two return values
//
// The two fields are not alternatives a caller picks between on taste: `lifted` is authoritative when it
// is set, because it was read at the only moment it was readable — inside `task.return`, before the guest
// resumed and could reuse its buffer. `flat` is what a sync lift produces, and what an async lift's
// `u32`-era callers read. A caller that checked `flat` first would silently prefer the stale words for
// exactly the kinds where staleness is possible.
//
// Carried as a return value rather than on the `compFunc`, for #869's reason: a `compFunc` is shared by
// every concurrent caller of its export, and a resolution stored there handed two callers one slot — a
// data race `-race` reported on an arm that passed without it.
type liftResult struct {
	// flat is the invocation's flat core results: a sync lift's own returns, or the words `task.return`
	// received.
	flat []interp.Value
	// lifted is the value `task.return` lifted eagerly, or nil when there was none to lift (no declared
	// result, or a sync lift). **When set it wins** — see the type's doc comment.
	lifted *canon.Value
}

// invokeAsyncLift runs the stackless (callback) async-lift loop (canon_lift def:canon_lift.thread_func:"[packed] = call_and_trap_on_throw(callee, flat_args)"). Step 1 is the
// loop skeleton: create the durable lift task, invoke the callee ONCE with the lifted params, decode the
// packed return, and on EXIT confirm the task was resolved by task.return. The WAIT/YIELD re-entry and park
// are step 2. The first-call path is explicit here — a shared helper would blur the callee (params) and the
// callback (event), which #788's multi-cycle pin exists to catch.
// invokeAsyncLiftWith carries the lifted params (#864). The comment on the first call below already
// anticipated them — "carrying the lifted params (none for run())" — and this supplies them.
//
// There is no no-params wrapper beside it: `invokeWith(nil)` reaches here with an empty slice, so a
// `invokeAsyncLift()` delegating to this was dead the moment it was written, and the `unused` linter said
// so. One entry point, and the params-free case is a nil argument rather than a second name for it.
func (f *compFunc) invokeAsyncLiftWith(ctx context.Context, params []interp.Value) (liftResult, error) {
	return f.runLiftTaskToResolution(f.newLiftTask(ctx), params, nil)
}

// runLiftTaskToResolution is runLiftTask for a caller that is not a guest: an embedder's call, or a host call
// of an export. Where the implicit Thread exits before the task resolved (errExitedUnresolved), the call
// waits for the task to resolve, which an explicit Thread of it may still do. It also ends on the store's
// lock or on the call's context. A task none of whose Threads remain never resolves, so the wait is ADR
// 0128's hang, as the model's caller waits for ever.
//
// NEUTER, run: return runLiftTask's result as it is, and
// TestAnEmbeddersCallIsAnsweredByAThreadThatOutlivesTheImplicitOne fails with errExitedUnresolved's text.
func (f *compFunc) runLiftTaskToResolution(task *liftTask, params []interp.Value, pend []pendingLower) (liftResult, error) {
	res, err := f.runLiftTask(task, params, pend)
	if !errors.Is(err, errExitedUnresolved) {
		return res, err
	}
	select {
	case <-task.resolvedCh:
	case <-f.h.lock.wait():
		return liftResult{}, f.h.lock.locked()
	case <-task.ctx.Done():
		return liftResult{}, task.ctx.Err()
	}
	f.h.mu.Lock()
	defer f.h.mu.Unlock()
	if task.cancelledResolution {
		return liftResult{}, ErrCancelled
	}
	return liftResult{flat: task.result, lifted: task.lifted}, nil
}

// newLiftTask creates a lift task and REGISTERS it, separately from running it (grave #892).
//
// # Why creation is split from the loop
//
// For a host-driven call the split is invisible — `invokeAsyncLiftWith` does both in order. It exists for
// the **cross-component** adapter, which runs the loop on its own goroutine, and there the split is a
// correctness requirement rather than tidiness.
//
// A composed parent calls its child and then promptly cancels. The parent's `subtask.cancel` reaches the
// adapter's `onCancel`, which asks the child's table to cancel every task it hosts. If the task is not
// registered yet, that finds **nothing** and the request is dropped: `requestCancelAll` answers "no lift
// task", the child runs on uncancelled, and the parent's sync cancel then waits out its whole bound.
//
// **Measured, and it was a race rather than a consistent failure** — which is worse. Two runs of the same
// composed artefact, differing only in an unrelated host delay: one cancelled in 11ms, the other timed
// out at 30s with the child's cancel handler never invoked at all. ADR 0095 recorded this window as a
// known gap on the reasoning that the parent would learn of it through BLOCKED; grave #892 removed BLOCKED
// from the sync path, so the window became a hang instead, and a gap whose consequence changed is a gap
// that needs re-deciding rather than re-citing.
//
// Calling this before the impl returns makes registration **happen-before** anything the caller can do
// next, so the race has no window rather than a small one. *A timing fix is one you cannot watch die.*
func (f *compFunc) newLiftTask(ctx context.Context) *liftTask {
	if ctx == nil {
		// Never nil on the task, so every wait can select on `Done()` without a guard. A nil-channel
		// select case never fires, which is exactly the "no cancellation" behaviour wanted.
		ctx = context.Background()
	}
	// Created in `liftInitial`, the model's INITIAL (def:Task.State.INITIAL); `runLiftTask` moves it to `liftStarted`,
	// the analog of `Task.start()` (def:Task.start). The two are kept apart so a cancel arriving in that
	// window is the model's before-started case. It was refused by name while status 3 had no reference
	// reading. #884 has measured it since, and `requestCancelLocked` honours it (ADR 0094 amendment 2),
	// because the adapter has already called `onStart`, so the parent's terminal state is 4, not 3.
	task := &liftTask{
		cb: f.cb, state: liftInitial, cancelWake: make(chan struct{}), ctx: ctx, resolvedCh: make(chan struct{}),
	}
	// **The task's implicit Thread is registered with the task**, eagerly, which is where the reference
	// puts it: `enter_implicit_thread` ends in `self.inst.threads.add(self.implicit_thread)`, before the callee
	// runs. `runLiftTask` frees it on exit — the reference frees at `exit_implicit_thread`, which
	// `canon_lift`'s callback arm calls **after** the loop ends on EXIT, i.e. after resolution. Freeing
	// at resolution instead would unregister a Thread that is still running, and ADR 0100 records that
	// resolution and a Thread's exit are separate events.
	implicit := &cmThread{implicit: true, task: task, embedder: claimEmbedderCall(ctx)}
	implicit.owner = implicit // its own owner: the Threads it creates are scoped to it (#970)
	task.threadIdx = f.threads.add(implicit)
	f.h.mu.Lock()
	f.h.liftsInFlight++
	f.h.cancellable[task] = struct{}{}
	f.h.mu.Unlock()
	return task
}

func (f *compFunc) runLiftTask(task *liftTask, params []interp.Value, pend []pendingLower) (liftResult, error) {
	// **Several lift tasks per instance are permitted** (#869, the concurrency #771 exists to unlock).
	// The at-most-one-per-instance trap that stood here is gone, and what replaced it is not a looser
	// version of the same check but a different one: `enterTask` refuses an **overlapping entry**.
	//
	// The order those two changes landed in is load-bearing, and it is the chair's: the entry guard
	// arrives in the same change that lifts the restriction. Lifting it first would have turned a trap
	// into a silently crossed result, because the current-task slot is shared.
	//
	// This comment said the assertion would become "per-agent" in #869 — which it does not, and the
	// reason is measured rather than argued. `Instance.Invoke` runs every call on one engine thread per
	// instance, so two concurrent callers present the SAME `Thread()`
	// (`TestConcurrentHostCallsShareOneThreadID`); per-agent keying would have collapsed them. The scope
	// that was wrong was never "instance vs agent" — it was "in flight vs entered".
	// The task arrives created and registered (see `newLiftTask`), so a cross-component caller can
	// register it synchronously and run this on a goroutine without a window in between.
	//
	// Teardown: decrement however invoke exits (normal EXIT, a trap, a park's bound expiring, or — step
	// 3 — cancellation resolving without a normal EXIT).
	//
	// **This touches the count, not `lift`.** The current-task slot is restored by each entry's own
	// leaveTask, so by the time this runs it already holds whatever it held before the loop. Clearing it
	// here too would overwrite an OUTER task's slot in the nested case — the bug the fields were
	// separated to make impossible.
	defer func() {
		// A cross-component callee's parent is resolved after this teardown, so the resolve is counted in
		// transit before the task stops being visible (ADR 0178's G4). Lowered by `liftAsAsyncImpl`'s goroutine
		// once the resolve has landed.
		if task.resolveOwed {
			f.h.lock.resolveBegin()
		}
		f.h.mu.Lock()
		f.h.liftsInFlight--
		delete(f.h.cancellable, task)
		f.h.mu.Unlock()
		// The implicit Thread leaves with the task, which is `exit_implicit_thread` at the end of
		// `canon_lift`'s callback arm — **after** the loop, so after resolution. In the same defer as
		// the count for the same reason: however this exits, by EXIT, a trap, a park's bound or a
		// cancellation resolving, the Thread is unregistered and its index returns to the free list.
		f.threads.remove(task.threadIdx)
		// A transfer never handed back (the task ended first) is handed back now, as resolved: the adapter
		// resolves the parent's subtask however the task ended (`crossComponentResolve`).
		f.h.handBack(task, true)
	}()

	// `Task.start()` (def:Task.start): INITIAL → STARTED, immediately before the callee is entered. Set
	// under the lock for the same reason the EXIT arm reads under it — a cancel request races this.
	//
	// **Guarded, because an unconditional assignment here would ERASE a cancellation.** A cross-component
	// caller registers the task synchronously and runs this on a goroutine (`newLiftTask`), so a parent
	// that cancels promptly can set `liftPendingCancel` before this line runs. Writing `liftStarted` over
	// it would drop the request silently and the parent's sync `subtask.cancel` would then wait out its
	// whole bound — the same 30s hang the registration split was fixing, moved one step later. Only the
	// INITIAL→STARTED transition is this line's business.
	f.h.mu.Lock()
	if task.state == liftInitial {
		task.state = liftStarted
	}
	f.h.mu.Unlock()

	// First call: the callee, carrying the lifted params (none for run()). Its packed return drives dispatch.
	//
	// **The pending lowerings run on THIS entry, not before it** (#902). The model lowers a lift's
	// parameters inside the callee's task, after `task.start()` and before the core call
	// (definitions.py:canon_lift.thread_func) — so the allocation, the write and the call that uses them are one
	// exclusive region. Doing the lowering outside the entry would let a sibling call into the instance
	// between the allocation and the call, and the guest is entitled to reuse anything it likes on an
	// entry it owns.
	res, err := f.enterInvokeLowering(task, f.core, params, pend)
	if err != nil {
		return liftResult{}, err
	}
	// **The first segment does not end when the first entry returns** (F0). In the reference the segment runs
	// on through the callback loop's cancel check and the arm's decision, and ends at the arm's `wait_until`:
	// the WAIT arm's wait in `awaitEvent`, or the YIELD arm's `yieldPoint`. An EXIT ends it once the result
	// store is queued (`liftAsAsyncImpl`), so the lower sees the resolution and returns RETURNED.

	// One context request per call, the same discipline the park uses. See the check inside the loop.
	ctxRequested := false

	// The loop. Each iteration decodes one packed return and either resolves, re-enters immediately
	// (YIELD), or parks and re-enters with an event (WAIT). The callee's return and every callback's
	// return go through the SAME decode — a second decode for the re-entry path is how the two could
	// drift, which is what #788's multi-cycle pin exists to catch.
	owner := f.threads.get(task.threadIdx)
	for {
		// **A trap routed to this task ends it here** (ADR 0101's Option A, point 7), before any decode or
		// re-entry: one of its Threads trapped while this loop was between entries.
		if ferr := f.threads.faultOf(owner); ferr != nil {
			return liftResult{}, ferr
		}
		if len(res) != 1 {
			return liftResult{}, fmt.Errorf("%w: async lift callee returned %d core values, want 1 (packed)", ErrUnsupportedForm, len(res))
		}
		code, si, uerr := unpackCallbackResult(uint32(res[0].Bits))
		if uerr != nil {
			return liftResult{}, uerr
		}
		// **Cancellation is delivered IN PLACE OF WAITING** (definitions.py def:canon_lift.thread_func, ADR 0094), which is
		// the placement and not merely the timing: the model's check sits at the top of the loop body,
		// *before* exclusivity is released, so a task with a pending cancel never parks and never yields —
		// it goes straight back into the guest carrying TASK_CANCELLED. Putting this inside the WAIT arm
		// instead would park first and deliver second, which is a different semantics wearing the same
		// event code.
		//
		// Guarded on `code != callbackExit` because the model's loop condition is `while code != EXIT`:
		// a guest that has already resolved and is returning EXIT is past cancelling, and delivering here
		// would re-enter a resolved task.
		//
		// # This is ONE of the model's checks; the other two are not both here
		//
		// The model has three `deliver_pending_cancel` sites on this path, and reading only `canon_lift`
		// finds two of them:
		//
		//   - def:canon_lift.thread_func, the top of the loop body — this check;
		//   - def:canon_lift.thread_func, inside the YIELD arm, after `wait_until(exclusive_thread is None)`;
		//   - **def:WaitableSet.wait_from_callback:"if thread.task.deliver_pending_cancel():", inside `WaitableSet.wait_from_callback`** — the WAIT arm's check, which is in the
		//     WAIT rather than beside it, and which `canon_lift` alone does not show.
		//
		// The third is in `awaitEvent`, where the model puts it; see that function for why believing it
		// absent is a hang and not a latency difference, and for the reading error that produced the
		// belief.
		//
		// The YIELD one is genuinely NOT reproduced. Burroughs' analog of its `wait_until` is `enterTask`'s
		// semaphore acquire inside `enterAndInvoke`, and this loop does not re-check after it. That
		// consequence really is bounded and really is latency: such a cancel is delivered on the next
		// iteration's check above, one callback entry later. Recorded so a reader comparing the loops
		// finds a decision rather than reconstructing one.
		if code != callbackExit {
			// **A guest that YIELDS and never parks must still be cancellable** (#880's gap, found on the
			// #858 review). The context was consulted only at the two *waits* — the park and the entry
			// semaphore — and a yielding guest reaches neither: the YIELD arm re-enters immediately, so
			// nothing read `ctx.Done()` and a spinning guest could not be cancelled through a context at
			// all. `lift-cancel-yield-synth` exists precisely because that guest never parks, and this is
			// the same gap as the top-of-loop check's own missing witness one slice earlier.
			//
			// So the request is made **here**, at the delivery point, before asking whether a
			// cancellation is pending — which is the only place on this path that every iteration passes
			// through.
			//
			// `Err()` rather than a select on `Done()`: this is a *poll* at a delivery point, not a wait,
			// and it is read **outside** the table lock so no channel operation enters a critical section
			// (§4 B-MM-3). Once per call, because a refused request would otherwise be retried every
			// iteration for the rest of a spinning guest's life.
			if !ctxRequested && task.context().Err() != nil {
				ctxRequested = true
				f.h.mu.Lock()
				// A refusal means the task is already past running, which the delivery below or the EXIT
				// arm reports. Same reasoning as the park's.
				//
				//nolint:errcheck // ErrCancelNotRunning here means the task already resolved; the next
				// few lines report that outcome, so the refusal has no consumer.
				_ = task.requestCancelLocked()
				f.h.mu.Unlock()
			}
			f.h.mu.Lock()
			delivered := task.deliverPendingCancelLocked()
			f.h.mu.Unlock()
			if delivered {
				task.waitSet = 0
				res, err = f.enterAndInvoke(task, task.cb, eventArgs(event{code: eventTaskCancelled}))
				f.h.handBack(task, err != nil) // the callback exited or blocked: control goes back (#726)
				if err != nil {
					return liftResult{}, err
				}
				continue
			}
		}

		switch code {
		case callbackExit:
			// The final answer, taken with the fault in one critical section (`threadTable.finish`): a trap
			// routed to this task before here is the call's, and one routed after is an orphan.
			if ferr := f.threads.finish(owner); ferr != nil {
				return liftResult{}, ferr
			}
			// **Read the LOCAL task, never the shared slot.** This was `f.h.lift.resolved`, which is
			// correct only while one task exists: with interleaving it asks whether *whatever task is
			// current* resolved, and the answer can be another task's. A wrong answer here is silent —
			// the caller gets the wrong result or a spurious trap — which is worse than the visible
			// at-most-one assertion the same slice had to split in two.
			//
			// Read under the lock, because a cancellation request can land on this task from another
			// goroutine at any point (ADR 0094). The state is no longer a boolean only this loop and
			// `task.return` write.
			f.h.mu.Lock()
			state, cancelledResolution := task.state, task.cancelledResolution
			f.h.mu.Unlock()
			// **An EXIT before the task resolved is not a trap** (A2, #1698). At fcdecfa3 a Thread's exit traps
			// nothing (upstream 9ff90fd), and an explicit Thread of the task may still resolve it, as
			// cancel-targeted-resume.wast:97's keeper does. The caller's wait decides what happens
			// (errExitedUnresolved).
			//
			// NEUTER, run: trap here as before, and cancel-targeted-resume:97 and exit-without-resolving:91 and
			// :92 fail on the store's lock, and TestACalleeThatExitsUnresolvedLeavesItsParentWaiting reads the trap.
			if state != liftResolved {
				return liftResult{}, errExitedUnresolved
			}
			// **A cancelled task resolves too, and its resolution is not a result.** The model expresses
			// this as `on_resolve(None)` from `Task.cancel` (def:Task.cancel:"on_resolve(None)"); here it is the explicit
			// discriminant, because an empty result slice is what a guest returning nothing legitimately
			// resolves with (grave #885's artefact). #862's ruling 1 maps it to one sentinel.
			if cancelledResolution {
				return liftResult{}, ErrCancelled
			}
			// The resolution travels back to THIS caller. It was `f.result = task.result`, a field on the
			// SHARED compFunc, which raced between concurrent callers — reported by `-race` on this
			// slice's own acceptance arm, which passed without it (#869).
			return liftResult{flat: task.result, lifted: task.lifted}, nil

		case callbackYield:
			// A cooperative yield: no set, no event. There is nothing to wait for, so a yield that
			// parked would deadlock on a set the guest never named — and `si` is not read here for
			// exactly that reason (the model packs no index with YIELD).
			//
			// **But it is a scheduling point, and until ADR 0100's second slice it was not one.** This
			// arm re-entered at once with EVENT_NONE, so a Thread made ready by `thread.resume-later`
			// never ran before the callback did — and against `cmthreads/spawn.wat`, whose callback
			// re-YIELDs until its spawned body has run, the loop would never end. `yieldPoint` is the
			// reference's `wait_until(...)` taking its blocking branch; see it for the citation.
			task.waitSet = 0
			f.h.markArm(task)
			// The YIELD arm's `wait_until` is where a segment ends (F0 for the first, F1 for a fenced
			// task's): the caller's lower is released, and a fenced task's reader is dropped across the yield.
			task.endFirstSegment()
			fenceRelease(owner)
			if rerr := f.threads.yieldPoint(task); rerr != nil {
				return liftResult{}, rerr
			}
			// **The next segment begins before the arm's decision** (F1): the reader first, then the
			// reference's second check (def:canon_lift.thread_func:"case CallbackCode.YIELD:"), NONE or
			// TASK_CANCELLED, made while no guest of the caller instance executes.
			ev := event{code: eventNone}
			if f.segmentBegin(task, owner) {
				f.h.mu.Lock()
				if task.deliverPendingCancelLocked() {
					ev = event{code: eventTaskCancelled}
				}
				f.h.mu.Unlock()
			}
			res, err = f.enterAndInvoke(task, task.cb, eventArgs(ev))
			if ev.code == eventTaskCancelled {
				f.h.handBack(task, err != nil) // the callback exited or blocked: control goes back (#726)
			}
			if err != nil {
				return liftResult{}, err
			}

		case callbackWait:
			// Park until set `si` has an event, then re-enter carrying it. The park is in Go on this
			// goroutine — the guest's agent was released when it returned WAIT, which is the whole
			// difference from waitableSetWait's blocking excursion.
			task.waitSet = si
			f.h.markArm(task)
			// **The WAIT arm always ends the segment** (F0 for the first, F1 for a fenced task's), as the
			// reference's deterministic profile does: `wait_until` blocks even when its condition already
			// holds. That is an outcome the reference allows, and it is the one that does not depend on when
			// a host impl's goroutine ran. A host event is a host Thread's in the reference, which runs only
			// on a later tick, so continuing the first segment on an event a goroutine resolved early read
			// RETURNED on `cancel-wat-parent`, where the reference reads 20.
			task.endFirstSegment()
			fenceRelease(owner)
			// A served request is told where its task parks (ADR 0148), by awaitEvent: while parked the task neither
			// holds nor awaits the run slot, which is what admits a second request to its instance above a ceiling of
			// one. The first park's start is the first-park signal. A YIELD is not a park: the task stays ready.
			ev, aerr := f.h.awaitEvent(task, si, liftParkBound)
			if aerr != nil {
				return liftResult{}, aerr
			}
			res, err = f.enterAndInvoke(task, task.cb, eventArgs(ev))
			if ev.code == eventTaskCancelled {
				f.h.handBack(task, err != nil) // the callback exited or blocked: control goes back (#726)
			}
			if err != nil {
				return liftResult{}, err
			}
		}
	}
}

// enterAndInvoke makes task current, invokes one core func, and restores the previous current task (#871).
//
// # Why the set/restore is here and not at the loop's edges
//
// A built-in must act on the task whose code is running, and in the stackless model that changes on every
// entry and every return. Pairing them in one function means **no entry can be added that forgets the
// restore** — the loop above cannot invoke a core func except through this.
//
// The restore is not deferred to the loop's exit, because between a WAIT return and the next re-entry the
// task's code is NOT running and `h.lift` must be nil: a `task.return` arriving then is a guest error, and
// leaving the slot populated would make it silently succeed against a parked task.
// enterInvokeLowering is [compFunc.enterAndInvoke] with the pending argument lowerings performed on the
// same entry, between the acquisition and the call (#902).
//
// **One function rather than an exported "hold the entry" helper**, because the invariant is that the
// three steps share one acquisition and a helper that handed the slot out would let a caller forget the
// middle one. `enterAndInvoke` is this with no lowerings, which is every re-entry in the loop — a
// callback re-entry has no arguments to place.
func (f *compFunc) enterInvokeLowering(task *liftTask, target coreDef, args []interp.Value,
	pend []pendingLower,
) ([]interp.Value, error) {
	if len(pend) == 0 {
		return f.enterAndInvoke(task, target, args)
	}
	if target.inst == nil {
		return nil, fmt.Errorf("%w: async lift has no invocable core func for this entry",
			ErrUnsupportedForm)
	}
	prev, ok := f.h.enterTask(task)
	if !ok {
		return nil, entryRefusal(task)
	}
	// The run slot after the entry slot, never before (ADR 0101). Not abandonable by the call's context: once
	// `enterTask` has admitted the task, its entries proceed (enterTask's rule), and the holder of the run slot
	// releases it at its next suspension point or return. **Close's stop ends the wait** (ADR 0139), which ends the
	// task rather than abandoning a cancellation (`entryEnded`).
	// A fresh chain per entry, except the first entry of a cross-component callee, which runs on its caller's
	// chain (`takeFirstChain`, ADR 0095's amendment, F0's corollary). In the reference that segment runs on
	// the caller's thread, inside the caller's lower, so a call back into the caller's instance from it is a
	// re-entry of a slot the chain already holds.
	rec := f.threads.get(task.threadIdx)
	// Normally unfenced: this is the first entry. It is fenced when it had to wait in `enterTask`, which
	// ended the first segment before the entry ran (F0), so it is then a segment like any later one (F1).
	ch := f.entryChain(task, rec)
	if !f.takeEntrySlot(rec, ch, prev) {
		return nil, f.entryEnded(prev, rec)
	}
	// **The entry slot is released BEFORE the run slot** (#1012). The run slot's release can kick the
	// scheduler, and a Thread it runs must find `exclusive_thread` already clear, as the reference clears it
	// on the callback's return. Two separate defers ran in the other order (last in, first out), and Windows
	// showed the window after 100 macOS runs had not. **At YIELD with Threads ready, the run slot is handed
	// to the scheduler instead of freed** (`yieldHandoff`, the chair's item 4). The order still holds there:
	// with it reversed and the gap widened, the promote witness reads 17 in 30 of 30, because a promote reads
	// `exclusive_thread`.
	var res []interp.Value
	var err error
	defer func() { f.entryLeave(task, prev, ch, rec, res, err) }()

	// Allocate and write, then call — all three inside the one acquisition above. `lowerPending` does not
	// take the entry itself, precisely so it cannot be called from somewhere that does not hold it.
	// Assigned to the named `err`, not shadowed: the deferred `fenceEntryEnd` reads it.
	if lerr := f.lowerPending(pend, args, nil); lerr != nil {
		err = lerr
		return nil, err
	}
	// **With the Thread index**, as `enterAndInvoke` passes it (ADR 0101 point 5). This was a plain `Invoke`,
	// so a callee entered with lowered arguments carried no index — `thread.index` had nothing to read, and
	// a suspension point could not tell that its caller holds the run slot.
	f.threads.entering(task.threadIdx)
	res, err = target.inst.InvokeCMThread(target.name, task.threadIdx, args...)
	return res, err
}

// entryLeave is an admitted entry's release, shared by both entry paths: the entry slot before the run slot, which
// a YIELD with Threads ready hands to the scheduler instead (`yieldHandoff`, #1012), then the fence reader of an
// entry that failed.
//
// **It records whether the task is at its YIELD arm** (`liftTask.yieldArm`, ADR 0180's point 2), before the entry
// slot is released, so a sync branch judged under the run slot reads it as it is. An entry that returns anything
// else leaves the arm, and asks the scheduler to judge a blocked sync task again (`judgeKick`).
func (f *compFunc) entryLeave(task, prev *liftTask, ch *runChain, rec *cmThread, res []interp.Value, err error) {
	yield := err == nil && len(res) == 1 && uint32(res[0].Bits)&0xf == uint32(callbackYield)
	exit := err == nil && len(res) == 1 && uint32(res[0].Bits)&0xf == uint32(callbackExit)
	f.h.mu.Lock()
	task.yieldArm = yield
	if rec != nil {
		rec.lent = nil // the entry ends the segment's hold, at whatever depth it re-entered (ADR 0183's point 3)
	}
	exitUnresolved := exit && task.state != liftResolved
	f.h.mu.Unlock()
	// **An EXIT before the task resolved ends the first segment here, before the run slot is released** (#1757). The
	// implicit Thread is gone, so in the reference control is back in the caller's lower, and a Thread of the task that
	// is ready runs only at a later tick, after the caller blocks. The release below kicks this instance's scheduler,
	// and the segment's end is what fences that Thread on its caller. Ended later, by `liftAsAsyncImpl`'s deferral, the
	// Thread ran unfenced in between: cancel-targeted-resume.wast:97's keeper resolved the task while its caller
	// executed, and the caller's `subtask.cancel` read it resolved where the reference reads BLOCKED. A resolved EXIT
	// keeps the later end, so its result store is queued before the lower wakes.
	//
	// NEUTER, run: drop this, and TestAnExitBeforeResolvingFencesTheTasksThreads' first held run traps `unreachable` in
	// 5 of 5, its seam holding the window open, where wasmtime 49.0.3 reads 42.
	//
	// **The exclusive hold is released before that end** (grave #1789). The reference's implicit Thread clears
	// `exclusive_thread` as it exits (def:Task.exit_implicit_thread), before control is back in the caller. Released
	// after the end, the hold was still taken when the caller resumed: a second call into this instance waited to enter,
	// and its lower answered STARTING (ADR 0182). exit-without-resolving.wast:92's `no-wait` then trapped on
	// `unreachable` where the suite reads 42. Only the run slot's release kicks the scheduler, so the end still comes
	// before that.
	//
	// NEUTER, run: end the segment before this release, as before, and TestAnExitReleasesTheHoldBeforeItsCallerResumes'
	// second call traps `unreachable` in 5 of 5 runs.
	f.h.leaveTask(prev)
	if exitUnresolved {
		if hook := betweenExitHoldAndSegment.Load(); hook != nil {
			(*hook)()
		}
		task.endFirstSegment()
	}
	if !f.threads.yieldHandoff(f.h, task.threadIdx, ch, res) {
		f.h.releaseRunFor(ch)
	}
	fenceEntryEnd(rec, res, err)
	if exitUnresolved {
		if hook := afterExitUnresolved.Load(); hook != nil {
			(*hook)()
		}
	}
	if !yield {
		f.h.judgeKick()
	}
}

// afterExitUnresolved is a test seam, nil outside tests. entryLeave calls it once an entry that returned EXIT before its
// task resolved has released both slots, so a witness can hold open the window in which the scheduler the release
// kicked runs a ready Thread of the task (#1757). TestAnExitBeforeResolvingFencesTheTasksThreads sets it. Atomic,
// because a goroutine left from an earlier test may read it.
var afterExitUnresolved atomic.Pointer[func()]

// betweenExitHoldAndSegment is a test seam, nil outside tests. entryLeave calls it, for an entry that returned EXIT
// before its task resolved, between the release of the instance's exclusive hold and the end of the first segment, so
// grave #1789's witness can hold open the span between the two. TestAnExitReleasesTheHoldBeforeItsCallerResumes sets
// it. Atomic, as afterExitUnresolved is.
var betweenExitHoldAndSegment atomic.Pointer[func()]

// takeEntrySlot takes the run slot for an admitted entry of a callback task on ch, the take both entry paths share,
// and records the lender's part of a hold that a first segment re-entered (ADR 0183's point 3). False when Close's stop
// ended the wait (ADR 0139), holding nothing.
//
// NEUTER, run: drop the note, and TestAFirstSegmentThatSuspendsOverItsCallersHoldLeavesItThere panics "park appended
// to the ready queue with the run slot not held" at its callback-lift row.
func (f *compFunc) takeEntrySlot(rec *cmThread, ch *runChain, prev *liftTask) bool {
	if !f.h.acquireRunFor(ch, rec, nil, nil) {
		return false
	}
	f.h.noteLent(rec, ch, prev)
	return true
}

// entryEnded is an admitted entry's unwind when Close's stop ended its wait for the run slot (ADR 0139, #1398): the
// entry slot and the fence reader the entry took are released, in the deferred cleanup's order, and nothing else was
// taken, so neither the run slot's release nor the YIELD handoff runs. The core func has not run, and the task ends
// with the error. This does not abandon a cancellation, which enterTask's rule forbids: Close ends the task, as it
// ends a parked Thread without delivering anything.
func (f *compFunc) entryEnded(prev *liftTask, rec *cmThread) error {
	err := fmt.Errorf("%w: Close ended this entry while it waited for the run slot", errThreadKilled)
	f.h.leaveTask(prev)
	fenceEntryEnd(rec, nil, err)
	return err
}

// entryChain is the chain an entry of task runs on, taking the entry's fence reader if it needs one (F1, the
// reader before the slot). A Thread that already holds a reader enters on its chain, so the entry's own
// stores and calls back into the caller's instance are on a chain the fence admits. Otherwise the first
// entry of a cross-component callee runs on its caller's chain (F0's corollary), and every other on a fresh
// one.
func (f *compFunc) entryChain(task *liftTask, rec *cmThread) *runChain {
	if rec != nil && rec.fenceKey != nil {
		return rec.fenceKey
	}
	// A `subtask.cancel` that resumes the task lends its TASK_CANCELLED entry the canceller's chain (ADR 0181). The
	// entry is in the hand-back window, so it takes no reader.
	//
	// NEUTER, run: drop this arm, and the lane's reentrance:521 hangs to its bound, the callee waiting in
	// takeRunSlot for the run slot its canceller's chain holds. No row of TestAnAsyncCancelResumesAnArmedCallee
	// reaches it: none of them cancels from inside a call that holds the callee's slot.
	if ch := f.h.takeHandBackChain(task); ch != nil {
		return ch
	}
	ch := task.takeFirstChain()
	fenceAcquire(f.h, rec, ch)
	return ch
}

// segmentBegin takes the reader a fenced task's next segment needs, before that segment makes any decision
// (F1), and reports whether the task is fenced. A no-op when the implicit Thread already holds one, or the
// task is in a hand-back window (`fenceAcquire`).
func (f *compFunc) segmentBegin(task *liftTask, owner *cmThread) bool {
	if task.fenceOf() == nil || owner == nil {
		return false
	}
	if owner.fenceKey == nil {
		fenceAcquire(f.h, owner, &runChain{})
	}
	return true
}

func (f *compFunc) enterAndInvoke(task *liftTask, target coreDef, args []interp.Value) ([]interp.Value, error) {
	if target.inst == nil {
		return nil, fmt.Errorf("%w: async lift has no invocable core func for this entry (callback unresolved)",
			ErrUnsupportedForm)
	}
	// Entering WAITS for the instance's execution slot. Contention is the normal state of two concurrent
	// callers, so the wait is not a refusal — but it is **cancellable** as of #880/#858: a task queued
	// behind a sibling's entry was unresponsive for as long as that sibling held the slot, which is one
	// of the two waits a call's context has to reach.
	//
	// `ok == false` means the context ended the wait without the slot ever being acquired, so
	// `leaveTask` must NOT run — which is why the deferral is below the check rather than above it. An
	// unpaired release here would admit a caller the semaphore never admitted.
	prev, ok := f.h.enterTask(task)
	if !ok {
		return nil, entryRefusal(task)
	}
	rec := f.threads.get(task.threadIdx)
	ch := f.entryChain(task, rec)        // the reader before the slot (F1), and the chain the entry runs on
	if !f.takeEntrySlot(rec, ch, prev) { // after the entry slot (ADR 0101); Close's stop ends it (ADR 0139)
		return nil, f.entryEnded(prev, rec)
	}
	// The entry slot is released before the run slot, whose release can kick the scheduler (#1012; see
	// enterInvokeLowering). At YIELD with Threads ready, the run slot is handed to the scheduler instead
	// (`yieldHandoff`).
	var res []interp.Value
	var err error
	defer func() { f.entryLeave(task, prev, ch, rec, res, err) }()
	// The task's implicit Thread index travels into every entry — the callee's and each callback
	// re-entry's — so `thread.index` answers the same number across the loop, which is what makes it
	// the TASK's Thread rather than one per stack.
	// An entry starting ends any YIELD arm this task was in, and a promote's wait for it (#1012).
	f.threads.entering(task.threadIdx)
	// The YIELD arm's registration happens in the deferred handoff, not here (`yieldHandoff`), so it is made
	// while the slot is still held.
	res, err = target.inst.InvokeCMThread(target.name, task.threadIdx, args...)
	return res, err
}

// eventArgs flattens an event into the callback's three i32 parameters — `__callback(ev0, ev1, ev2) -> u32`
// (definitions.py canon_lift's callback invocation). EVENT_NONE is the all-zero triple, which is what a
// YIELD re-entry carries.
func eventArgs(ev event) []interp.Value {
	return []interp.Value{
		interp.I32(int32(ev.code)),
		interp.I32(int32(ev.p1)),
		interp.I32(int32(ev.p2)),
	}
}

// compInstance is a component instance: its exports by name. A stub instance (a host-filled import the
// engine does not model) answers any export with a refusing func, so aliases into it resolve — the
// import's declared type is unmodeled this slice, so the stub is permissive.
type compInstance struct {
	exports map[string]compDef
	stub    bool
	name    string // the import name, for the refusal message
}

func (ci *compInstance) export(name string) (compDef, bool) {
	if cd, ok := ci.exports[name]; ok {
		return cd, true
	}
	if ci.stub {
		return compDef{fn: &compFunc{stubName: ci.name + "::" + name}}, true
	}
	return compDef{}, false
}

// compDef is a component index-space entry: a function or an instance.
type compDef struct {
	fn   *compFunc
	inst *compInstance
	// typeIdent is a type argument's: the host-resource identity of the parent's type it binds a nested
	// component's type import to ("" for none), so the child knows the resource by its parent's name (#1257).
	typeIdent string
	// typeRes is a type's guest-defined resource type (ADR 0188), or nil: a type argument's, a type export's, or an
	// inline instance's type export's, so every instance that names the type names the one its definer minted.
	typeRes *hostResource
	// comp is a component argument's: the parent's component, scope and all, which the child's component import
	// binds to (#1667), so the child can instantiate it. It is also an instance's component export, so an alias of
	// it names the component with the scope that defined it (#1668).
	comp *nestedDef
	// module is a core module argument's, or an instance's core module export (#1668): the module a child's core
	// module import binds to, or an export alias names. A module is shared by every instance made of it (ADR 0141).
	module *bin.Module
}

// host supplies a component's imports by name (the stub host for the outer component's wasi instances;
// the instantiation args for a nested component).
type host func(name string) (compDef, bool)

// stubHost fills every import with a permissive refusing instance (PR B): aliases into it resolve to
// refusing funcs, and the canon-lowered core funcs the modules actually import are refused at the core
// boundary. The real host is PR C.
func stubHost(name string) (compDef, bool) {
	return compDef{inst: &compInstance{stub: true, name: name}}, true
}

// walkComponent runs the whole walk (core spaces then component spaces) for a component with a given
// import host, and returns a walker holding the resolved spaces. A nested component recurses through
// this same function.
//
// # The async gate is applied HERE, because a nested component is a component (#952)
//
// It used to sit at the two public entry points, ahead of their `walkComponent` call — which gated the
// outermost component and nothing else. The recursion below (`stepComponentInstance`) walks a nested
// component with no gate, so a built-in the gate exists to refuse by name instead reached core-module
// instantiation as an unsatisfied import. Measured on one child, nested and not:
//
//	child.wasm alone     -> "an async canon built-in (0x24)", by name, both gate settings
//	composed.wasm        -> `unknown import: "" "bpinc"`, both gate settings
//
// A well-formed component wasmtime 49 executes, reported as a malformed one — and identically whether
// the gate was on or off, so the gate had no say at all. Putting the call here rather than fixing the
// recursion's call site makes it structural: every component that gets walked gets gated, at every
// depth, and a future third entry point cannot forget it. The entry points no longer call it.
func (c *Component) walkComponent(h host, wasiHost map[string]interp.CanonFunc, asyncWasiHost map[string]asyncImplFor, streamConsumers map[string]*streamConsumer, resourceSrc hostResourceSource) (*walker, error) {
	return c.walkComponentIn(nil, h, wasiHost, asyncWasiHost, streamConsumers, resourceSrc)
}

// walkComponentIn is walkComponent for a component nested in parent's, whose walker an outer alias of a core
// module reads (#1258); parent is nil at the outermost component.
func (c *Component) walkComponentIn(parent *walker, h host, wasiHost map[string]interp.CanonFunc, asyncWasiHost map[string]asyncImplFor, streamConsumers map[string]*streamConsumer, resourceSrc hostResourceSource) (*walker, error) {
	if gerr := gateAsync(c); gerr != nil {
		return nil, gerr
	}
	// `gate:cm-threads` sits beside `gate:async` and for the same reason: this is the one place every
	// component passes through at every depth (#952). Checked AFTER the async gate, so a component
	// carrying both surfaces reports the async refusal first — the order the two proposals stand in,
	// since 🧵 requires async and not the reverse.
	if gerr := gateCMThreads(c); gerr != nil {
		return nil, gerr
	}
	// hostRes is created here, per component instance, for `async`'s reason (ADR 0117): a nested instance
	// walks through this function too, so it gets a table of its own rather than its parent's. NEUTER THIS by
	// sharing one table across walkers, and TestHostResourceHandleIsRefusedInAnotherInstance resolves
	// instance a's index in instance b (#1137's R-4).
	//
	// **Its public twin, for both tables** (X1c, #1613): NEUTER THIS by giving a nested walker its parent's
	// `hostRes` and `async`, and every row of the root package's TestComponentAHandleMintedInOneInstanceTrapsInAnother
	// (a waitable set, a stream end, a host resource) drops instance a's index in instance b instead of trapping.
	//
	// **The table's lock is the composition's, not the instance's** (ADR 0187): a nested instance takes its scope's, so
	// every instance of one store shares the root's, and an end moved between two of their tables keeps its copy state
	// under the lock it was minted under.
	async := newAsyncHandles()
	if parent != nil && parent.async != nil {
		async = newAsyncHandlesUnder(parent.async.mu)
	}
	w := &walker{c: c, parent: parent, coreSpace: map[Space][]coreDef{}, host: h, wasiHost: wasiHost, asyncWasiHost: asyncWasiHost, streamConsumers: streamConsumers, resourceSrc: resourceSrc, hostRes: newHostResources(), async: async, threads: newThreadTable()}
	w.async.threads = w.threads // a suspension point finds its caller's chain through the table (runslot.go)
	w.threads.h = w.async       // the append assertion reads the slot's holder (ADR 0101, Option A, point 5)
	// **The store's lock exists before any of its guest code runs** (ADR 0192's point 8). The root makes it, and a
	// nested instance takes its scope's, as the table's mutex above does, so every instance of one store shares it.
	// It was installed by a `shareLock` after the walk until ADR 0192 let a start function's sync call of an async
	// lift return while the callee's goroutine ran on. The goroutine's last step, `resolveEnd`, read the callee's lock
	// as `shareLock` wrote it, and -race reported it on TestAStartFunctionsSyncCallOfABlockingAsyncLiftTraps's control.
	// A transit counted on no lock at its begin and on the store's at its end also leaves `resolving` below zero,
	// which withholds every deadlock verdict after it. By reading, an async lower in a start function, which wakes its
	// caller at the first segment's end, had the same window; no witness ran it.
	//
	// NEUTER, run: install the lock after the walk as before, and `go test -race` fails that test at once.
	if parent != nil {
		w.lock = parent.lock
	} else {
		w.lock = newStoreLock()
	}
	w.threads.lock, w.async.lock = w.lock, w.lock
	w.lock.insts = append(w.lock.insts, w.async)
	for _, d := range c.Defs {
		if err := w.stepAll(d); err != nil {
			w.close()
			return nil, err
		}
	}
	// The spawn door is judged once every canon is seen, since a later one can still make the instance unfree, and
	// opened only then (#1337, ADR 0131).
	if err := w.finishSpawnDoors(); err != nil {
		w.close()
		return nil, err
	}
	return w, nil
}

// stepAll dispatches a definition to the core-space step (walk.go) or the component-space step.
func (w *walker) stepAll(d Def) error {
	switch d.Space {
	case SpaceCoreModule, SpaceCoreInstance, SpaceCoreFunc, SpaceCoreTable, SpaceCoreMemory, SpaceCoreGlobal,
		SpaceCoreTag: // a tag alias, resolved into its own space since #1258
		return w.step(d)
	case SpaceFunc:
		return w.funcStep(d)
	case SpaceInstance:
		return w.instanceStep(d)
	case SpaceComponent:
		return w.componentStep(d)
	case SpaceType:
		// Not resolved as types, only recorded for the host-resource identity each may carry (ADR 0117).
		w.typeStep(d)
		return nil
	default:
		return nil // the value space is not resolved this slice
	}
}

// funcStep grows the component func space: a canon lift wraps a core func; a func import comes from the
// host; an alias export of a func projects from a component instance.
func (w *walker) funcStep(d Def) error {
	switch d.Section {
	case SectionCanon: // a lift (lowers land in the core space, handled by step)
		cn := w.c.Canons[d.Item]
		if err := w.refuse64BitCanonMemory(cn); err != nil {
			return err
		}
		if err := w.refuseSharedCanonMemory(cn); err != nil {
			return err
		}
		if int(cn.FuncIdx) >= len(w.coreSpace[SpaceCoreFunc]) {
			return fmt.Errorf("component: canon lift names core func %d of %d", cn.FuncIdx, len(w.coreSpace[SpaceCoreFunc]))
		}
		// `h` for EVERY lift, sync included (#975): it carries the instance's run slot, which a sync lift
		// takes too (ADR 0101). It was set only for the callback lift below, since only that path needed
		// the async handles.
		core := w.coreSpace[SpaceCoreFunc][cn.FuncIdx]
		// A lift of a resource built-in invokes it through a forwarding instance (#1763), as every lift path invokes
		// a core func.
		if core.resourceNew || core.resourceDrop || core.resourceRep {
			fwd, err := w.forwardResourceBuiltin(core)
			if err != nil {
				return err
			}
			core = fwd
		}
		lf := &compFunc{
			core: core, sig: w.liftSignature(cn),
			threads: w.threads, h: w.async, res: w.hostRes, resAt: w.hostResourceAt,
		}
		// The lift's string-encoding (#1663), where #1638 refused any but utf8 when a string crossed the lift.
		//
		// NEUTER, run: leave it utf8, and values/transcode.wast:432 traps reading its latin1+utf16 callee's result as
		// utf8, and :201 traps `unreachable`, its utf16 callee handed a utf8 argument.
		enc, err := canon.ParseStringEncoding(cn.Opts.StringEncoding)
		if err != nil {
			return fmt.Errorf("%w: canon lift of core func %d: %w", ErrUnsupportedForm, cn.FuncIdx, err)
		}
		lf.enc = enc
		// The lift's memory and realloc (#902). Captured for every lift, used only by an argument that
		// needs guest memory; a lift carrying neither canonopt leaves them zero and the lowering refuses
		// by name rather than dereferencing nothing.
		lf.mem = w.lowerMemory(cn)
		if cn.Opts.Realloc != nil && int(*cn.Opts.Realloc) < len(w.coreSpace[SpaceCoreFunc]) {
			lf.reallocCore = w.coreSpace[SpaceCoreFunc][*cn.Opts.Realloc]
			// A lift's realloc has the type a lower's must (#1314): lowerRealloc checked only the lower's.
			if err := refuseMistypedLiftOption(lf.reallocCore, "realloc", "(i32 i32 i32 i32) -> i32", isReallocType); err != nil {
				return err
			}
		}
		// The lift's `post-return` (#1058): decoded since the canonopts were, and read by nothing until now,
		// so it never ran. A sync lift calls it after its result is lifted (`invokeWith`).
		if cn.Opts.PostReturn != nil && int(*cn.Opts.PostReturn) < len(w.coreSpace[SpaceCoreFunc]) {
			lf.postReturnCore = w.coreSpace[SpaceCoreFunc][*cn.Opts.PostReturn]
		}
		if cn.Opts.Async && cn.Kind == CanonLift && cn.Opts.Callback != nil {
			// Stackless (callback) async lift: invoke() runs the loop over the durable lift task. A
			// no-callback (stackful) async lift is not bound here — it refuses as unbuilt
			// (unbuiltAsyncSurface).
			//
			// **The callback's core func is resolved here** (#871). Until this slice the canonopt was only
			// nil-checked, so the loop had nothing to re-enter and every WAIT refused by name. Resolved at
			// bind rather than at first park, because an out-of-range callback index is a malformed
			// component and that is a refusal the loop should never have to make mid-park.
			cbIdx := *cn.Opts.Callback
			if int(cbIdx) >= len(w.coreSpace[SpaceCoreFunc]) {
				return fmt.Errorf("component: canon lift names callback core func %d of %d",
					cbIdx, len(w.coreSpace[SpaceCoreFunc]))
			}
			lf.async = true
			lf.cb = w.coreSpace[SpaceCoreFunc][cbIdx]
			if err := refuseMistypedLiftOption(lf.cb, "callback", "(i32 i32 i32) -> i32", isCallbackType); err != nil {
				return err
			}
		}
		w.compFuncs = append(w.compFuncs, compDef{fn: lf})
	case SectionImport:
		imp := w.c.Imports[d.Item]
		cd, ok := w.host(imp.Name)
		if !ok {
			return fmt.Errorf("%w: import %q", ErrLinkRefused, imp.Name)
		}
		// **A FUNCTION import needs a function-shaped def** (#870). `stubHost` answers every import with a
		// stub *instance*, so for a bare world-level function import — `(import "tick" (func …))`, which
		// `wasi:cli/run` worlds do not have but an async guest does — `cd.fn` was nil. The impl lookup in
		// `walk.go` is guarded on `fn != nil`, so it **never ran at all**: not for a provided import, and
		// not for an unprovided one either.
		//
		// The defect was the KIND, not the provided case, so it is fixed here where the sort is known
		// rather than by adding a second dispatch path. With a function-shaped stub the existing lookup
		// runs, keyed on the import's own name — and the refusal for an unprovided import now says `tick`
		// instead of `actual::0`, which is wit-component's index-shaped indirection and told a reader
		// nothing.
		//
		// Keyed on the bare name, with both premises checked against the spec at CANON_PIN: import
		// `externname`s are strongly-unique in a component (Binary.md), and a `plainname`'s charset is
		// alphanumerics and `-` only (Explainer.md), so no bare name can collide with an
		// `instance::export` key.
		if cd.fn == nil && cd.inst != nil && cd.inst.stub {
			cd = compDef{fn: &compFunc{stubName: imp.Name}}
		}
		w.compFuncs = append(w.compFuncs, cd)
	case SectionAlias:
		cd, err := w.aliasExport(w.c.Aliases[d.Item])
		if err != nil {
			return err
		}
		w.compFuncs = append(w.compFuncs, cd)
	case SectionExport:
		cd, err := exportedEntry(w.c.Exports[d.Item], w.compFuncs)
		if err != nil {
			return err
		}
		w.compFuncs = append(w.compFuncs, cd)
	default:
		// no other section contributes to the func space
	}
	return nil
}

// exportedEntry is the entry an export's new index aliases: the definition it exports, already in the space
// (#1258). The space grew by nothing for an export until then, so each entry after one sat an ordinal early and
// a reference past it named the next definition. NEUTER, run: drop funcStep's export arm (with the loader's
// export Def kept), and TestAnExportAddsAnIndexToItsSort's `inc2` is no callable export, since the index it
// re-exports names past the end of the func space.
func exportedEntry[T any](e Export, space []T) (T, error) {
	if int(e.Index) >= len(space) {
		var zero T
		return zero, fmt.Errorf("component: export %q names %s %d of %d", e.Name, e.Kind, e.Index, len(space))
	}
	return space[e.Index], nil
}

// instanceStep grows the component instance space: a component instance (recursive instantiate, or
// inline-export projection), an instance import (from the host), or an alias export of an instance.
func (w *walker) instanceStep(d Def) error {
	switch d.Section {
	case SectionInstance:
		in := w.c.Instances[d.Item]
		ci, err := w.componentInstance(in)
		if err != nil {
			return err
		}
		w.compInstances = append(w.compInstances, ci)
	case SectionImport:
		cd, ok := w.host(w.c.Imports[d.Item].Name)
		if !ok {
			return fmt.Errorf("%w: import %q", ErrLinkRefused, w.c.Imports[d.Item].Name)
		}
		w.compInstances = append(w.compInstances, cd)
	case SectionAlias:
		cd, err := w.aliasExport(w.c.Aliases[d.Item])
		if err != nil {
			return err
		}
		w.compInstances = append(w.compInstances, cd)
	case SectionExport:
		cd, err := exportedEntry(w.c.Exports[d.Item], w.compInstances)
		if err != nil {
			return err
		}
		w.compInstances = append(w.compInstances, cd)
	default:
		// no other section contributes to the instance space
	}
	return nil
}

// nestedDef is one entry of the component index space: a parsed component, and the walker of the component that
// defines it, whose spaces its outer aliases name. A nil c is an entry this engine does not resolve.
type nestedDef struct {
	c     *Component
	scope *walker
}

// componentStep grows the component index space in stream order (#1258): a nested component section entry is
// itself (Load'd from its stored bytes, in this scope), an export is the component it exports, and an outer alias
// is the enclosing walker's component it names, scope and all. An import is the component its argument names, and
// an alias out of an instance the component that instance exports (#1668). Any other import or alias records nil,
// which an instantiation naming it refuses by name.
//
// **It read every entry as a nested component section entry**, so an import's or alias's item, a position in
// c.Imports or c.Aliases, indexed c.NestedComponents. A middle component that outer-aliased its parent's component
// after two outer-aliased core modules indexed past the end and panicked, where wasmtime 49.0.3 runs it.
//
// NEUTER, run: `w.c.nestedComponent(d.Item)` for every entry but an export again (it was
// `Load(w.c.NestedComponents[d.Item])` until ADR 0141), and both of TestAComponentIsNamedByItsIndexSpace's rows panic
// with an index out of range.
func (w *walker) componentStep(d Def) error {
	var nd nestedDef
	switch d.Section {
	case SectionComponent:
		// The nested component's loaded form, made once at load and shared by every walk (ADR 0141). It was
		// `Load(w.c.NestedComponents[d.Item])`, a decode and validation per walk, so per pool instance.
		//
		// NEUTER, run: that `Load` here again, and TestInstancesOfOneLoadedFormShareItAndOwnTheirState finds each
		// instance's nested component, and the core module inside it, a load of its own.
		nc, err := w.c.nestedComponent(d.Item)
		if err != nil {
			return fmt.Errorf("component: nested component %d: %w", d.Item, err)
		}
		nd = nestedDef{c: nc, scope: w}
	case SectionExport:
		ed, err := exportedEntry(w.c.Exports[d.Item], w.nested)
		if err != nil {
			return err
		}
		nd = ed
	case SectionImport:
		// A component import is the component its argument names (compArgRef, #1667). The host answers no
		// component, so at the top level, or for an argument of another sort, it stays nil, and an instantiation
		// naming it refuses by name.
		if cd, ok := w.host(w.c.Imports[d.Item].Name); ok && cd.comp != nil {
			nd = *cd.comp
		}
	case SectionAlias:
		if a := w.c.Aliases[d.Item]; a.Kind == AliasOuter {
			scope := w
			for range a.Count {
				if scope = scope.parent; scope == nil {
					break
				}
			}
			if scope != nil && int(a.Index) < len(scope.nested) {
				nd = scope.nested[a.Index]
			}
		} else if cd, ok := w.instanceExport(a); ok && cd.comp != nil {
			// `(alias export $i "c" (component $C))`: the component instance $i exports, with the scope that
			// defined it (exportRef), so an instantiation of it reads that scope's spaces (#1668).
			//
			// NEUTER, run: drop this arm, and the lane's linking/unit rows 1468 and 2050 are declined again, each
			// naming "an import or alias of a component this engine does not resolve".
			nd = *cd.comp
		}
	default:
	}
	w.nested = append(w.nested, nd)
	return nil
}

// instanceExport is the def an export alias names out of a component instance, or false for an alias of another
// kind, an instance out of range, a non-instance, or a name the instance does not export. It refuses nothing: the
// caller records nil for false, and an instantiation naming the entry refuses it by name.
func (w *walker) instanceExport(a Alias) (compDef, bool) {
	if a.Kind != AliasExport || int(a.InstanceIdx) >= len(w.compInstances) {
		return compDef{}, false
	}
	inst := w.compInstances[a.InstanceIdx].inst
	if inst == nil {
		return compDef{}, false
	}
	return inst.export(a.Name)
}

// componentInstance builds a component instance: an inline-export projection, or a recursive
// instantiation of a nested component whose imports are supplied by the args.
func (w *walker) componentInstance(in Instance) (compDef, error) {
	if !in.Instantiate {
		exports := make(map[string]compDef, len(in.InlineExports))
		for _, e := range in.InlineExports {
			cd, err := w.compExportRef(e.Sort, e.Idx)
			if err != nil {
				return compDef{}, err
			}
			exports[e.Name] = cd
		}
		return compDef{inst: &compInstance{exports: exports}}, nil
	}
	if int(in.ComponentIdx) >= len(w.nested) {
		return compDef{}, fmt.Errorf("%w: instance names component %d of %d", ErrLinkRefused, in.ComponentIdx, len(w.nested))
	}
	nd := w.nested[in.ComponentIdx]
	if nd.c == nil {
		return compDef{}, fmt.Errorf("%w: instance names component %d, an import or alias of a component this engine "+
			"does not resolve", ErrLinkRefused, in.ComponentIdx)
	}
	// Recurse: the nested component's imports are supplied by the args (name -> the outer def).
	argHost := func(name string) (compDef, bool) {
		for _, a := range in.Args {
			if a.Name == name {
				return w.compArgRef(a)
			}
		}
		return compDef{}, false
	}
	// The parent is the scope that defines the component, not the one instantiating it, so an outer alias inside a
	// component that was itself outer-aliased names its own enclosing component (#1258). NEUTER, run: pass w, and
	// TestAComponentIsNamedByItsIndexSpace's component-outer-scope reads the middle component's module, 5, not 7.
	nw, err := nd.c.walkComponentIn(nd.scope, argHost, w.wasiHost, w.asyncWasiHost, w.streamConsumers, w.resourceSrc)
	if err != nil {
		return compDef{}, err
	}
	w.toClose = append(w.toClose, nw.toClose...)
	// Kept so `close` reaches the child's parked Threads and scheduler before the instances it adopted
	// above are closed: without it a child's Thread parked in a handoff held its core instance's `Close`
	// forever (grave #1010, found by `cancel-suspended-control`).
	w.children = append(w.children, nw)
	return compDef{inst: nw.exportInstance()}, nil
}

// compArgRef resolves a component instantiate arg to the outer def it names.
func (w *walker) compArgRef(a InstantiateArg) (compDef, bool) {
	switch a.Sort {
	case SortFunc:
		if int(a.Idx) < len(w.compFuncs) {
			return w.compFuncs[a.Idx], true
		}
	case SortInstance:
		if int(a.Idx) < len(w.compInstances) {
			return w.compInstances[a.Idx], true
		}
	case SortType:
		// `(with "os" (type $output-stream))` binds the child's type import to the parent's type, so the child's
		// resource is the parent's (#1257). Not read until then: a type import never asked the host.
		//
		// NEUTER, run: drop this arm, and TestANestedTypeImportOfAHostResourceRuns' child is refused at
		// instantiate, its get-stdout returning `own<os>`, "a resource the host does not implement".
		if int(a.Idx) < len(w.typeIdents) {
			return w.typeDef(a.Idx), true
		}
	case SortComponent:
		// `(with "c" (component $C))` binds the child's component import to the parent's component (#1667).
		//
		// NEUTER, run: drop this arm, and the lane's linking/unit rows 588, 1192, 1267, 1362 and 2076 are declined
		// again, each child's instantiation naming "an import or alias of a component this engine does not
		// resolve", with the 19 assertions after them blocked.
		if int(a.Idx) < len(w.nested) && w.nested[a.Idx].c != nil {
			nd := w.nested[a.Idx]
			return compDef{comp: &nd}, true
		}
	case SortCore:
		// `(with "m" (core module $M))` binds the child's core module import to the parent's module (#1668). A
		// validated component carries no core sort but a module as an instantiate argument.
		//
		// NEUTER, run: drop this arm, and the lane's linking/unit rows 1173, 1230, 1318, 1535, 1733 and 2050,
		// link-time-virtualization:2 and shared-everything-dynamic-linking:4 are declined again, each naming "an
		// import or alias of a core module this engine does not resolve".
		if a.CoreSort == CoreSortModule && int(a.Idx) < len(w.coreModules) && w.coreModules[a.Idx] != nil {
			return compDef{module: w.coreModules[a.Idx]}, true
		}
	default:
	}
	return compDef{}, false
}

// typeDef is the component def of type-space entry idx, which must be in range: its host identity and its guest
// resource type, either of which may be empty (ADR 0188).
func (w *walker) typeDef(idx uint32) compDef {
	return compDef{typeIdent: w.typeIdents[idx], typeRes: w.typeRes[idx]}
}

// compExportRef resolves an inline export's sortidx to the component def it projects.
func (w *walker) compExportRef(s Sort, idx uint32) (compDef, error) {
	switch s {
	case SortFunc:
		if int(idx) < len(w.compFuncs) {
			return w.compFuncs[idx], nil
		}
	case SortInstance:
		if int(idx) < len(w.compInstances) {
			return w.compInstances[idx], nil
		}
	default:
	}
	return compDef{}, fmt.Errorf("%w: inline export of %s %d", ErrUnsupportedForm, s, idx)
}

// aliasExport resolves an export alias (of a func or instance) to the def it names in the target
// instance's exports.
func (w *walker) aliasExport(a Alias) (compDef, error) {
	if a.Kind != AliasExport {
		return compDef{}, fmt.Errorf("%w: alias kind %d in component space", ErrUnsupportedForm, a.Kind)
	}
	if int(a.InstanceIdx) >= len(w.compInstances) {
		return compDef{}, fmt.Errorf("component: alias export names instance %d of %d", a.InstanceIdx, len(w.compInstances))
	}
	inst := w.compInstances[a.InstanceIdx].inst
	if inst == nil {
		return compDef{}, fmt.Errorf("%w: alias export from a non-instance", ErrUnsupportedForm)
	}
	cd, ok := inst.export(a.Name)
	if !ok {
		return compDef{}, fmt.Errorf("%w: alias export %q not found", ErrLinkRefused, a.Name)
	}
	return cd, nil
}

// exportInstance projects the component's top-level exports into a compInstance (name -> def).
func (w *walker) exportInstance() *compInstance {
	exports := make(map[string]compDef, len(w.c.Exports))
	for i, e := range w.c.Exports {
		cd, ok := w.exportRef(e, i)
		if ok {
			exports[e.Name] = cd
		}
	}
	return &compInstance{exports: exports}
}

// exportRef resolves a top-level export's sortidx to the def it names, **by its index** (#903).
//
// It used to return the **last** definition of the matching sort, for every export name, because
// `parseExports` discarded the index. Its comment said that was *"sufficient for the single
// func/instance export shapes this slice reaches"* — true of every fixture in the tree, and the first
// component to export two lifts got one function answering for both names, with the second's signature
// attached to the first. A `string`-returning export reported a `u32` result and lifted accordingly.
//
// An out-of-range index declines rather than clamping. Returning the last definition for an index past
// the end is how the old behaviour arose; a decline surfaces as "no callable run export", which is a
// legible refusal rather than a wrong function.
func (w *walker) exportRef(e Export, _ int) (compDef, bool) {
	switch e.Kind {
	case SortFunc:
		if int(e.Index) < len(w.compFuncs) {
			return w.compFuncs[e.Index], true
		}
	case SortInstance:
		if int(e.Index) < len(w.compInstances) {
			return w.compInstances[e.Index], true
		}
	case SortType:
		// A type export (ADR 0188), so an alias of it in the instance's user names the type its definer minted.
		if int(e.Index) < len(w.typeIdents) {
			return w.typeDef(e.Index), true
		}
	case SortCore:
		// A core module export, the one core sort the loader admits, so an alias of it out of this instance names
		// the module (#1668).
		if int(e.Index) < len(w.coreModules) && w.coreModules[e.Index] != nil {
			return compDef{module: w.coreModules[e.Index]}, true
		}
	case SortComponent:
		// A component export, scope and all, so an instantiation of an alias of it reads the spaces of the scope
		// that defined it, as an outer alias inside it does (#1668).
		if int(e.Index) < len(w.nested) && w.nested[e.Index].c != nil {
			nd := w.nested[e.Index]
			return compDef{comp: &nd}, true
		}
	default:
	}
	return compDef{}, false
}

// ErrNoRun reports a component with no callable run export.
var ErrNoRun = errors.New("component: no callable run export")

// Instantiated is an instantiated component. Call invokes a component-level export (run() this slice).
type Instantiated struct {
	w      *walker
	export *compInstance
}

// asyncGateEnv is the config gate for the async component-model ABI (`gate:async`, ADR 0086). **On by
// default since the 2026-09-18 flip** (7442ec1, #794); `BURROUGHS_ASYNC=0` turns it off, and the async
// surface is then refused by name at bind. It read "Off by default — set to "1" to opt in" until #1046's
// reading found it contradicting `asyncEnabled` below, which had said otherwise since the flip.
const asyncGateEnv = "BURROUGHS_ASYNC"

// asyncEnabled reports whether `gate:async` is on. **On is the default as of the 2026-09-18 flip** (ADR
// 0086's amendment, forecast and stamp on #792; behaviour 4's stamp-tier event). The gate remains present as
// the rollback: an explicit `BURROUGHS_ASYNC=0` refuses an async component by name through the same path —
// only the default differs. The form matches `componentsEnabled` (the 2026-09-11 gate:components flip), so
// both gates read their opt-out the same way rather than each inventing one.
func asyncEnabled() bool { return os.Getenv(asyncGateEnv) != "0" }

// ErrAsyncGated is returned at bind when a component uses the async component-model ABI and `gate:async`
// is off. The root `ComponentConfig.Run` wraps it as `burroughs.ErrGated` so the CLI classifies it exit 6
// (the module is well-formed; this build has the gate off — grave #301), the same shape `gate:components`
// has. Kept in this package because the refusal fires at bind (`InstantiateWithHost`), reachable by an
// internal caller directly, not only through the root entry.
var ErrAsyncGated = errors.New("gate:async is off in this build")

// gateAsync refuses a component that carries async surface, by name, naming what tripped it (ADR 0086).
// The condition keys on the `async` canonopt in any canon lift or lower — the thing the async ABI turns on
// — read from the canon section, not on a world name or a 0.3 import. Because the first guest is
// sync-lifted with async-lowered imports (#734), the lower arm is covered as much as the lift; an async
// canon built-in, an async functype, and a stream/future value type are refused too (defense-in-depth
// against the same permissiveness hole).
//
// **Two refusals, one detector, so gate-on is never a silent no-op** (#739 slice 1). Gate **off** →
// `ErrAsyncGated`, the #738 refusal ("set BURROUGHS_ASYNC=1"). Gate **on** → `ErrAsyncNotImplemented`: the
// async tier's execution is being built slice by slice, and until it lands an async component refuses **by
// name here** rather than instantiating successfully and trapping obscurely at run on a missing async
// runtime import (the nil no-op Scott's rule forbids — an unimplemented sub-path refuses by name, never
// appears to succeed). As increments land, this gate-on refusal narrows to the sub-paths still unbuilt and
// is finally lifted when the guest runs (increment 4).
func gateAsync(c *Component) error {
	what, ok := asyncSurface(c)
	if !ok {
		return nil // no async surface — sync components (gate:components) are unaffected
	}
	if !asyncEnabled() {
		return fmt.Errorf("%w: this component uses the async component-model ABI (%s); unset %s to run it "+
			"(the gate is on by default as of the 2026-09-18 flip)", ErrAsyncGated, what, asyncGateEnv)
	}
	// Gate ON: the async tier lands incrementally, so this refusal NARROWS to the sub-paths still unbuilt
	// (#739). 2a-i-A executes the async **lower**'s sync-resolving arm, so an async-lower-only component is
	// permitted through to the walk (its binding drives the adapter, and the blocking arm refuses by name
	// at runtime). Everything the arm does not execute — an async **lift**, an async canon **built-in**,
	// a stream/future value type — still refuses **by name here**, so the narrowing is not a #732 no-op:
	// the refusal for the unbuilt rest fires (witnessed on a blocking-arm/lift/built-in case), not merely
	// the sync-resolving lower passing.
	if unbuilt, ok := unbuiltAsyncSurface(c); ok {
		// The message cited "(#739 slice 1)" until #771's build: #739 closed long ago, and a refusal citing a closed
		// slice tells the reader the work is in flight when it is not.
		return fmt.Errorf("%w: this component uses %s, and gate:async is on, but that async surface's "+
			"execution is not yet implemented, so it is refused by name",
			ErrAsyncNotImplemented, unbuilt)
	}
	return nil // only async lowers (2a-i-A's built surface) — permit; the walk binds the adapter
}

// unbuiltAsyncSurface reports the first async marker gate:async slice-1 2a-i-A does NOT execute: an async
// **lift** (the export lift is deferred), an async canon **built-in** (the waitable-set loop is 2b), or a
// **stream/future** value type (unmodeled by the codec). It deliberately does NOT report an async **lower**
// (2a-i-A executes its sync-resolving arm) or an async **functype** (that is the *type* of a lower/lift —
// refusing it would refuse a permitted async-lower-only component). A lower whose result carries a
// stream/future is caught by the value-type check, not the lower itself.
func unbuiltAsyncSurface(c *Component) (string, bool) {
	for _, cn := range c.Canons {
		// The STACKLESS (callback) async lift is built (2nd async guest, #785): invoke() runs the callback
		// loop, so a lift WITH a callback is permitted (a guest whose loop parks reaches the step-2 not-yet at
		// invoke, not at bind). The STACKFUL arm — an async lift with NO callback — stays deferred (ADR 0086's
		// guest-driven choice: no guest lifts stackfully), so it still refuses as unbuilt here.
		if cn.Kind == CanonLift && cn.Opts.Async && cn.Opts.Callback == nil {
			return "an async canon lift without a callback (the stackful arm)", true
		}
		if cn.Kind == CanonAsyncBuiltin && !isBuiltAsyncBuiltin(cn.AsyncOp) {
			return fmt.Sprintf("an async canon built-in (%#x)", cn.AsyncOp), true
		}
		// stream.read's sync form was refused here by name while it was built in its async form only (ADR 0122). Since
		// ADR 0189 both stream copies are built in both forms, the sync one waiting for its own event
		// (def:copy:"end.wait_for_pending_event()", awaitSyncCopy), and the refusal is gone.
	}
	// Neither a future nor a stream value type is refused here anymore: future.read is built (increment 3)
	// and stream.write is built (increment 3, write side), and both future and stream handles are direction
	// -agnostic value types. An unbuilt *operation* on them refuses at the built-in check above
	// (isBuiltAsyncBuiltin), and an async lift refuses there too. A value type using an unbuilt op is caught where
	// the op is, not at the type. (This named future.write/new/cancel-read and stream.read/new/cancel/drop as the
	// unbuilt ones until #1362 bound the last of them, future.cancel-read and future.drop-writable.)
	return "", false
}

// isBuiltAsyncBuiltin reports whether an async canon built-in opcode is one this engine executes.
//
// **The authoritative list is not this comment.** It is `testdata/canon-builtins.tsv` — every canon
// production in Binary.md at CANON_PIN — paired with the `canonStatus` classification beside the witness in
// canonbuiltins_test.go, which asserts those two and this switch agree **in both directions**: an opcode
// added here with nothing reclassified fails, and so does a status claiming one this switch does not permit
// (ADR 0092).
//
// It is written that way because of grave #850: the prose list that used to stand here had drifted from the
// switch below and was twice read as the engine's actual coverage. It said waitable-set.poll (0x21) "stays
// refused by name" while 0x21 sat in the case list, and it named none of 0x09/0x15/0x17/0x19 among the built.
// A comment duplicating a property the code already carries is correct exactly once; what a reader needs is
// which instrument to ask, so that is what this says.
//
// The shape, which does not drift: the waitable-set loop, the stream and future operations the earlier
// increments built, the subtask ops, task.return, and the context slots. What stays refused is the rest of
// the 🔀 family. stream.read (0x0f) was refused here while the guest only wrote and the host read over an
// internal path; a guest reading the host's stdin binds it, so it is built in its async form (ADR 0122), and
// its sync form is refused by unbuiltAsyncSurface.
//
// NEUTER: drop 0x0f, and TestP3CatMatchesWasmtime is refused at instantiate, naming 0xf.
//
// task.cancel (0x05) is in the list because the committed suspending guest imports it.
//
// # This predicate answers BOUND, not EXECUTES, and the two were conflated (#871)
//
// Every op listed here is *bound* to something. Until this slice one of them — `waitable-set.drop` (0x22)
// — was bound to a **call-time refusal**, so it was listed here while the engine did not execute it. The
// 47-row classification's `claimsBuilt()` is compared against this predicate and its status means *"this
// engine executes"*, so the table asserted something false about 0x22 and stayed green, because the
// comparator cannot see the difference between bound-to-an-impl and bound-to-a-refusal.
//
// 0x22 now has a real impl, and nothing else is bound to a refusal (`refuseAtCall` was deleted for want of
// callers), so no row is currently wrong. **A future actor binding another call-time refusal re-opens
// it**, and the fix then is not to add a row here but to give the classification a third claim —
// bound-but-refusing — distinct from built and from refused-at-bind.
func isBuiltAsyncBuiltin(op byte) bool {
	switch op {
	case 0x1f, 0x20, 0x21, 0x22, 0x23, 0x16, 0x1a, 0x0f, 0x10, 0x0e, 0x11, 0x12, 0x13, 0x14, 0x05, 0x06, 0x0d, 0x0a, 0x0b, 0x09, 0x15, 0x17, 0x18, 0x19, 0x1b, 0x0c:
		return true
	}
	return false
}

// ErrAsyncNotImplemented is returned at instantiate when gate:async is ON but the async tier's execution
// is not yet built (slice 1 is landing incrementally, #739). It is distinct from ErrAsyncGated (the gate
// being off): the gate is open, the mechanism is not there yet — so it refuses by name rather than
// instantiating and failing obscurely at run. Not wrapped as ErrGated: a gate that is on but unbuilt is
// an unsupported operation, not a gate decline (grave #301's classification is for a well-formed module a
// gate turns away, which is the gate-off case).
var ErrAsyncNotImplemented = errors.New("component: gate:async is on but the async tier's execution is not yet implemented")

// asyncSurface reports the first async component-model marker in the component and a name for it, in the
// refusal's priority order: the `async` canonopt (the gate's key) first, then an async canon built-in, an
// async functype, and a stream/future value type anywhere in a type.
func asyncSurface(c *Component) (string, bool) {
	for _, cn := range c.Canons {
		if cn.Opts.Async {
			if cn.Kind == CanonLift {
				return "an async canon lift", true
			}
			return "an async canon lower", true
		}
	}
	for _, cn := range c.Canons {
		if cn.Kind == CanonAsyncBuiltin {
			return fmt.Sprintf("an async canon built-in (%#x)", cn.AsyncOp), true
		}
	}
	for _, td := range c.Types {
		switch td.Kind {
		case TDFunc:
			if td.Func != nil && td.Func.Async {
				return "an async function type", true
			}
		case TDVal:
			if n, ok := asyncValName(td.Val, 0); ok {
				return "a " + n + " value type", true
			}
		default:
			// TDInstance/TDResource carry no top-level async value type of their own.
		}
	}
	return "", false
}

// asyncValName reports a stream/future value type anywhere in vt (recursing the modeled containers), for
// the gate refusal. error-context is not reported here — it is a separate 📝 feature already refused as an
// unmodeled kind at marshal, not part of the 🔀 async gate.
func asyncValName(vt ValType, depth int) (string, bool) {
	if depth > 32 {
		return "", false
	}
	switch vt.Kind {
	case VStream:
		return "stream", true
	case VFuture:
		return "future", true
	case VList, VOption:
		if vt.Elem != nil {
			return asyncValName(*vt.Elem, depth+1)
		}
	case VResult:
		if vt.Ok != nil {
			if n, ok := asyncValName(*vt.Ok, depth+1); ok {
				return n, true
			}
		}
		if vt.Err != nil {
			return asyncValName(*vt.Err, depth+1)
		}
	case VVariant:
		for _, ca := range vt.Cases {
			if ca.Type != nil {
				if n, ok := asyncValName(*ca.Type, depth+1); ok {
					return n, true
				}
			}
		}
	case VTuple:
		for _, e := range vt.Elems {
			if n, ok := asyncValName(e, depth+1); ok {
				return n, true
			}
		}
	default:
		// scalars, string, char, own/borrow, error-context, ref, record/flags/enum — not stream/future.
	}
	return "", false
}

// Instantiate loads and instantiates a component with the stub host (PR B): its core modules come up,
// its wasi imports reach the refusing stub, and its exports are resolved. Close tears it down.
func Instantiate(bytes []byte) (*Instantiated, error) {
	c, err := Load(bytes)
	if err != nil {
		return nil, err
	}
	// gateAsync is not called here: it lives in walkComponent, so nested components are gated too (#952).
	w, err := c.walkComponent(stubHost, nil, nil, nil, hostResourceSource{})
	if err != nil {
		return nil, err
	}
	return newInstantiated(w), nil
}

// newInstantiated wraps a walked root as the embedder's handle. The one store lock its whole tree of instances
// shares (lockdown.go, #1040) was made when the walk began (walkComponentIn).
func newInstantiated(w *walker) *Instantiated {
	return &Instantiated{w: w, export: w.exportInstance()}
}

// InstantiateWithHost loads and instantiates a component against a real preview-2 host (PR C.2): the
// wasi imports the guest-driven world reaches are marshaled to the host's impls, and any it does not
// reach still meet the refusing stub. The component-import host stays the stub (it supplies the named
// import instances the aliases project through); the host's impls are consulted at the core boundary
// where the canon-lowered funcs are filled.
func InstantiateWithHost(bytes []byte, h *Host) (*Instantiated, error) {
	return InstantiateWithHostFeatures(bytes, h, bin.DefaultFeatures())
}

// InstantiateWithHostFeatures is InstantiateWithHost with the caller's feature set for the
// component's core modules (ADR 0088). It loads the component and makes one instance of it, which is
// [LoadWithFeatures] and then [Component.Instantiate].
func InstantiateWithHostFeatures(bytes []byte, h *Host, feats bin.Features) (*Instantiated, error) {
	c, err := LoadWithFeatures(bytes, feats)
	if err != nil {
		return nil, err
	}
	return c.Instantiate(h)
}

// Instantiate makes an instance of an already-loaded component against a real host (ADR 0141): it walks the loaded
// form, instantiating every core module and binding every import and export, and returns the instance. It neither
// decodes nor validates anything, so a component loaded once can be instantiated many times, from several
// goroutines at once. That is how the root package's `Component` and its serving pool make their instances.
//
// Every instance shares c's core modules, with ADR 0002's internal form inside them, its type information and its
// nested components' loaded forms, none of which anything writes after load. Everything an instance writes is its
// own: its core instances' memories, tables and globals, its handle tables, its Threads and agents, its run slot,
// and h. A Host carries a run's exit and its stdin, so each instance is given one of its own, as the serving pool
// gives each (ADR 0137).
func (c *Component) Instantiate(h *Host) (*Instantiated, error) {
	// A preopen that names no directory is the embedder's mistake, refused before anything runs (ADR 0133).
	if perr := h.checkPreopens(); perr != nil {
		return nil, perr
	}
	// gateAsync is not called here: it lives in walkComponent, so nested components are gated too (#952).
	w, err := c.walkComponent(stubHost, h.wasi(), h.asyncWasi(), h.streamConsumers(), h.resourceSource())
	if err != nil {
		return nil, err
	}
	return newInstantiated(w), nil
}

// Loaded is the loaded form this instance was walked from (ADR 0141), which every instance of one loaded component
// shares. It is for the witnesses that hold that sharing, and nothing may write through it.
func (in *Instantiated) Loaded() *Component { return in.w.c }

// Call invokes a component export by name. For run() (no params, empty result) this drives the guest;
// with the stub host, reaching a wasi import returns the refusal. Value-carrying exports are a later
// slice (run moves none).
func (in *Instantiated) Call(name string) error {
	_, _, err := in.callResult(name)
	return err
}

// callResult is Call returning what the export resolved with and the function that ran, for CallRun's read
// of `run`'s result (ADR 0120). The function is nil when none was reached.
func (in *Instantiated) callResult(name string) (liftResult, *compFunc, error) {
	// The store lockdown (#1040): a call after a trap is refused before anything is resolved or run.
	if err := in.w.lock.locked(); err != nil {
		return liftResult{}, nil, err
	}
	startedLocked := in.w.lock.trap() != nil
	ctx, end := in.w.lock.beginCall(context.Background()) // counted for the deadlock judgement (ADR 0178)
	res, fn, err := in.call(ctx, name)
	end()
	return res, fn, in.w.lock.finish(startedLocked, err)
}

// call is Call's body, outside the lockdown check.
func (in *Instantiated) call(ctx context.Context, name string) (liftResult, *compFunc, error) {
	cd, ok := in.export.exports[name]
	if !ok {
		return liftResult{}, nil, fmt.Errorf("%w: %q", ErrNoRun, name)
	}
	fn := cd.fn
	// A wasi world export is an interface *instance* (e.g. wasi:cli/run) whose sole function is `run`;
	// reach it.
	if fn == nil && cd.inst != nil {
		if rd, ok := cd.inst.export("run"); ok {
			fn = rd.fn
		}
	}
	if fn == nil {
		return liftResult{}, nil, fmt.Errorf("%w: export %q is not a callable function", ErrUnsupportedForm, name)
	}
	// The export refusal (ADR 0084 / #720): an exported function whose signature carries a value kind the
	// codec cannot marshal refuses **by name at Call** — the earliest point a value crosses. `run` carries
	// no values, so it never trips; a value-taking export does. Refused here, not at LoadComponent or
	// instantiate, for the same reason decode stays permissive: the boundary is where the value moves.
	if fn.sig != nil {
		if k, bad := unmodeledInSig(fn.sig); bad {
			return liftResult{}, nil, fmt.Errorf("%w: export %q carries %s, which this engine's Canonical ABI does not model",
				ErrUnsupportedForm, name, valKindName(k))
		}
	}
	res, err := fn.invokeWith(ctx)
	return res, fn, err
}

// liftSignature resolves a canon lift's type index to the component function type it lifts, for the
// export refusal. A lift names its type (`ft:typeidx`, unlike a lower); nil when the index is out of
// range or names a non-function type.
func (w *walker) liftSignature(cn Canon) *FuncType {
	// **The lift's own type index is an index-space ordinal too** (grave #1250, found on #1231). This read
	// `w.c.Types[cn.TypeIdx]` while the comment below said the lookup was the section one, which held for
	// the VRefs inside the signature and not for the index naming it. Every fixture before ADR 0117's
	// defined its lift types ahead of any type alias, so ordinal and section position agreed; the first
	// one with `(alias export $t "thing" (type))` ahead of its lifts got the next lift's type for each,
	// and `make: func() -> u32` refused a call with no arguments as wanting one. NEUTER THIS lookup back to
	// `sliceTypeAt(w.c.Types)`, and the four tests over host-resource-synth fail, among them
	// TestHostResourceDropRunsTheDestructorOnce, and no other test in the package does.
	td, ok := w.c.sectionTypeAt()(cn.TypeIdx)
	if !ok || td.Kind != TDFunc {
		return nil
	}
	// **Resolved, where this returned `td.Func` raw until #903.** A lift's signature comes straight from
	// the type section, so a parameter written as a typeidx reference stayed a `VRef` — and
	// `unmodeledValKind`'s default arm counts `VRef` as *modeled*, because a handle is an i32 whatever it
	// references. So a lift whose parameter was a reference to an unmodeled type (a record, say) passed the
	// unmodeled check without the check ever looking at what the reference named.
	//
	// It was masked rather than harmless: `lowerFlatArgs` refuses anything that is not `VU32` by name, so
	// the wrong answer could not reach a marshal. Generalising that path is exactly what #903 does, which
	// is when the mask comes off — so the resolution lands with the bridge rather than after it.
	//
	// The lookup is the **section** one: a top-level VRef is a type-index-space ordinal, and indexing
	// `c.Types` by it directly names a different type that exists (see `typeAt`).
	if td.Func == nil {
		return nil
	}
	// Through the walker's lookup, not the component's alone (#1643): see typeAt.
	return resolveFunc(td.Func, w.typeAt())
}

// typeAt is the walker's type-index-space lookup: the component's own (Component.typeOrdinal), and past it an
// **outer type alias**, resolved in the enclosing walker's scope (#1643).
//
// The component alone cannot resolve an outer alias, because its parent's types are not in its stream. It is
// decoded on its own (loadNested), so a type it names through one stayed a `VRef`. values/numerics.wast's `$C`
// exports six flags types it reaches by implicit outer alias and lifts a func over each. Each parameter stayed a
// reference, so a sync cross-component call could not plan its crossing (flatNorm) and passed the callee
// undefined bits where the model drops them. The walker has the scope, `parent`, as coreModuleStep and the nested
// step already use it for an outer alias of a module or a component.
//
// **The outer type is resolved in its own scope before it is returned**, because its references are ordinals
// into the parent's space, and resolving them in this one would name whatever sits at the same ordinal here.
// Only a value type is answered. Any other kind keeps the unresolved answer it had.
//
// NEUTER THIS by returning the component's lookup alone, and the component-model lane's
// values/numerics.wast:302 fails again.
func (w *walker) typeAt() typeAt {
	own := w.c.sectionTypeAt()
	return func(i uint32) (TypeDef, bool) {
		if td, ok := own(i); ok {
			return td, true
		}
		d, _, ok := w.c.spaceDef(SpaceType, i)
		if !ok || d.Section != SectionAlias || d.Item >= len(w.c.Aliases) {
			return TypeDef{}, false
		}
		a := w.c.Aliases[d.Item]
		if a.Kind != AliasOuter || a.Sort != SortType {
			return TypeDef{}, false
		}
		scope := w
		for range a.Count {
			if scope = scope.parent; scope == nil {
				return TypeDef{}, false
			}
		}
		at := scope.typeAt()
		td, ok := at(a.Index)
		if !ok || td.Kind != TDVal {
			return TypeDef{}, false
		}
		return TypeDef{Kind: TDVal, Val: resolveVal(td.Val, at, nil)}, true
	}
}

// CallRun invokes the component's `wasi:cli/run` export, whatever version it names
// (`wasi:cli/run@0.3.2`, `@0.2.0`, …), so a caller need not know the world's exact version. If none,
// ErrNoRun.
//
// **A component may export more than one, and runExport chooses** (grave #1618). This comment said
// *"There is one such export in a `wasi:cli/run` world"* and the loop called the first match in Go's
// map order, which is random. The premise is false for upstream's own guests: every Rust
// `wasm32-wasip3` test in wasi-testsuite exports `@0.2.0` (Rust std's `main`, written there as
// `unreachable!()`) beside `@0.3.2` (the test), so `burroughs run wall-clock.wasm` exited 0, 0, 0, 0,
// 4, 4 over six identical runs.
//

// It returns the run's exit code (ADR 0120), which has three sources, in order:
//   - a guest's `wasi:cli/exit` call, which unwinds the run as an exitError and is its code with a nil error
//     (#1262). An exit is not a trap, so a caller never sees it as one;
//   - `run`'s own result, whose `err` is 1, as wasmtime 49.0.3 exits. This was discarded, so a run
//     returning err exited 0;
//   - otherwise 0.
//
// A trap or any other failure is `(0, err)`.
func (in *Instantiated) CallRun() (exitCode int, err error) {
	if name, ok := runExport(in.export.exports); ok {
		res, fn, cerr := in.callResult(name)
		// NEUTER: drop this unwrap, and TestP3StdMatchesWasmtime and TestP3SysMatchesWasmtime get the exit
		// as an error in place of code 7.
		var ee exitError
		if errors.As(cerr, &ee) {
			return int(ee.code), nil
		}
		if cerr != nil {
			return 0, cerr
		}
		if runReturnedErr(fn, res) {
			return 1, nil
		}
		return 0, nil
	}
	return 0, fmt.Errorf("%w: no wasi:cli/run export", ErrNoRun)
}

// runExport chooses the `wasi:cli/run` export CallRun calls: the one with the highest version, so an
// `@0.3` export wins over an `@0.2` one (grave #1618).
//
// **The rule is the oracle's.** Wasmtime 49.0.3's run command (`src/commands/run.rs`, the component
// arm) calls the p3 `wasi:cli/run@0.3` export when p3 is enabled and the component has one, and falls
// back to the p2 `@0.2` export otherwise. This engine serves WASI 0.3 to every component, so p3 is
// always enabled here, and "the highest version" is that rule with a total order over what remains: a
// higher patch within a family, then a release over its pre-releases, then the name itself, so no two
// exports ever tie and the choice never depends on map order again.
//
// NEUTER: return the first prefixed name in map order, and
// TestCallRunChoosesTheHighestRunExportEveryTime fails within its repetitions.
func runExport(exports map[string]compDef) (string, bool) {
	best, found := "", false
	for name := range exports {
		if !strings.HasPrefix(name, "wasi:cli/run") {
			continue
		}
		if !found || runVersionLess(best, name) {
			best, found = name, true
		}
	}
	return best, found
}

// runVersionLess orders two `wasi:cli/run[@VERSION]` names by VERSION: numeric MAJOR.MINOR.PATCH, a
// release above its pre-releases, an unversioned name below every versioned one, and the names
// themselves as the last key.
func runVersionLess(a, b string) bool {
	va, pa, oka := runVersion(a)
	vb, pb, okb := runVersion(b)
	if oka != okb {
		return !oka
	}
	for i := range va {
		if va[i] != vb[i] {
			return va[i] < vb[i]
		}
	}
	if (pa == "") != (pb == "") {
		return pa != "" // a pre-release is below its release
	}
	if pa != pb {
		return pa < pb
	}
	return a < b
}

// runVersion parses the `@MAJOR.MINOR.PATCH[-PRE]` suffix of a `wasi:cli/run` export name.
func runVersion(name string) (v [3]int, pre string, ok bool) {
	_, ver, has := strings.Cut(name, "@")
	if !has {
		return v, "", false
	}
	ver, pre, _ = strings.Cut(ver, "-")
	parts := strings.Split(ver, ".")
	if len(parts) != 3 {
		return v, "", false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return [3]int{}, "", false
		}
		v[i] = n
	}
	return v, pre, true
}

// runReturnedErr reports whether a `run` export's result is `err`. `wasi:cli/run`'s `run` returns a
// `result` with neither payload, which flattens to one discriminant word, a sync lift's own return or the
// word `task.return` received, so 0 is ok and anything else is err (def:lift_flat_variant).
//
// NEUTER: return false, and TestARunReturningErrExitsOne's run exits 0 where wasmtime exits 1.
func runReturnedErr(fn *compFunc, res liftResult) bool {
	if fn == nil || fn.sig == nil || fn.sig.Result == nil || fn.sig.Result.Kind != VResult {
		return false
	}
	return len(res.flat) == 1 && res.flat[0].Int32() != 0
}

// CancelAll requests cancellation of every async-lift task this instance currently hosts, and is what
// the public `Component.Close` calls **before** tearing anything down (#858, ADR 0096's ruling).
//
// # Why cancel before teardown rather than just tearing down
//
// Teardown ends a task; cancellation ends it *through the guest*. A torn-down task never runs its own
// cancellation path, so its destructors do not fire and whatever it held is not released — and its caller
// gets a terminated-call error that says nothing about why. Cancelling first means the caller gets
// `ErrCancelled` from a task that **actually ended**, which is the same distinction the context witnesses
// assert with the guest's receipt rather than with the error alone.
//
// Returns no error: the only refusals underneath are "nothing running" and "already past running", both of
// which mean there was nothing to cancel, which is the normal case for a `Close` on an idle instance.
func (in *Instantiated) CancelAll() {
	// A locked store cancels nothing: the reference's cancel asserts the same lock (Store.invoke's
	// on_cancel), and the lockdown has already ended what was in flight (#1040).
	if in.w.lock.locked() != nil {
		return
	}
	//nolint:errcheck // ErrCancelNotRunning means there was nothing in flight, which is what a Close on
	// an idle instance finds; the caller is tearing down either way.
	_ = in.w.async.requestCancelAll()
}

// Close tears down the instantiated core instances.
func (in *Instantiated) Close() { in.w.close() }
