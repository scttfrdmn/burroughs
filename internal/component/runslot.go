// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"context"
	"fmt"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// The run slot: one task of a component instance executes at a time (ADR 0101, #975).
//
// The reference runs one thread at a time — `Store.tick` resumes one, and `Thread.resume` runs it until it
// suspends — so two tasks of one instance interleave only at suspension points. Burroughs runs tasks on
// goroutines, so that property has to be built: `asyncHandles.runSlot` is held by the agent executing the
// instance's guest code, taken at every entry and released only where the reference suspends.
//
// **Until #975 the sync-lift path took nothing**, and two `CallValues` on one instance's sync export
// executed guest code in parallel over one unshared memory — measured, and witnessed by
// `TestTwoCallsIntoOneInstanceNeverExecuteAtOnce`.

// runChain is one call chain: the reference's thread, seen as the stack of synchronous calls it is making.
// Its only property is identity. A chain may hold several instances' slots at once — parent and child, in
// a synchronous cross-component call — and may re-enter one it already holds.
//
// # Why a chain and not an agent index
//
// #976 recorded the holder by component-model Thread index. That self-deadlocked a valid chain: parent
// core instance P2 calls a child synchronously, and the child calls back into the parent through a lift
// of the parent's other core instance P1 (`walker.compArgRef` hands a child any parent func). P1 and P2
// share the parent's slot. The inner entry waited for a slot its own call chain held, on its own
// goroutine. wasmtime 49.0.2 returns 8 for `reenter.wasm`; Burroughs returned 8 before #976 and hung after
// it. The reference has no reentrance rule at this pin (`canon_lower` checks only `may_leave`), and the
// chain is one thread there, so nothing waits.
type runChain struct{ _ byte }

// runChainKey carries a chain into a nested synchronous call through the call's context.
type runChainKey struct{}

// withRunChain returns ctx carrying ch, so the callee's entry recognises its caller's chain.
func withRunChain(ctx context.Context, ch *runChain) context.Context {
	if ch == nil {
		return ctx
	}
	return context.WithValue(ctx, runChainKey{}, ch)
}

// chainOf is the run chain the caller's Thread executes under, or nil when the caller has no Thread record
// or no chain: the chain a cross-component callee's first segment runs on (ADR 0095's amendment, F0's
// corollary), read the way the synchronous arm reads it for `withRunChain`.
func (h *asyncHandles) chainOf(c *interp.CanonCaller) *runChain {
	if h == nil || h.threads == nil {
		return nil
	}
	rec := h.threads.current(c)
	if rec == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return rec.chain
}

// runChainFrom is the chain ctx carries, or a new one: an entry that arrives without a chain starts one.
func runChainFrom(ctx context.Context) *runChain {
	if ch, ok := ctx.Value(runChainKey{}).(*runChain); ok && ch != nil {
		return ch
	}
	return &runChain{}
}

// acquireRun takes the run slot for chain `ch`, recording on `rec` (nil for none) that its agent executes
// under `ch`. If `ch` already holds the slot this is a nested entry, and it re-enters rather than waiting.
// A non-nil `abort` ends the wait without the slot — `false`, and nothing to release — and is passed only
// where an entry may still be abandoned, which is before the agent has ever entered (enterTask's rule).
//
// **A result store waits here, and its wait does not end at Close's stop** (ADR 0139): a store is what wakes a
// stackless park (`awaitEvent`), which Close does not end directly. A wait that is about to run guest code of its own
// takes the slot through acquireRunFor instead, which the stop ends.
func (h *asyncHandles) acquireRun(ch *runChain, rec *cmThread, abort <-chan struct{}) bool {
	return h.takeRunSlot(ch, rec, abort, nil, nil)
}

// acquireRunFor is acquireRun for a waiter that will run guest code of its own under the slot: a callback task's
// entry, or a sync lift's call. **Its wait also ends at the instance's stop and at the engine's** (ADR 0139, #1398),
// as every other wait does (`waitableSetWait`'s arms): `producerStop`, which Close's `stopProducers` closes across
// the tree of nested instances before any core instance closes, and `engine`, the waiting agent's thread lifetime
// context's Done (`interp.CanonCaller.Context`, which its core instance's Close and ADR 0090's teardown end), nil
// where the waiter is no agent.
//
// Until #1398 such a wait could end only at its caller's abort, which an admitted entry and a sync cross-component
// call never pass. E2-in-a's neuter found the cycle: a child's `task.return` waiting for its parent's slot while
// holding its own (a result store, acquireRun), and the parent's sync call of the child waiting for the child's
// (invokeSync, here). Close did not end it. **Ending this half is enough**: the parent's call unwinds and frees the
// parent's slot, and the child's store then lands under it.
//
// NEUTER, run: drop the stop and the engine from takeRunSlot's two selects, and
// TestCloseEndsACrossInstanceRunSlotDeadlock's Close does not return within closeEndsBound, both waiters parked.
func (h *asyncHandles) acquireRunFor(ch *runChain, rec *cmThread, abort, engine <-chan struct{}) bool {
	return h.takeRunSlot(ch, rec, abort, h.producerStop, engine)
}

// takeRunSlot is the take both acquire forms share: the fence, then the slot, each wait ending at `abort`, `stop` or
// `engine`, any of which may be nil, which never fires. An ended wait returns false holding nothing: no fence writer,
// no slot, and no holder recorded. **A wait that finds the slot free still takes it**, since the stop ends a wait and
// refuses no take; a slot taken is held, so its guest code runs under it, and the core instance's Close ends that code
// at a safepoint as it ends any.
func (h *asyncHandles) takeRunSlot(ch *runChain, rec *cmThread, abort, stop, engine <-chan struct{}) bool {
	h.mu.Lock()
	if ch != nil && h.runChain == ch { // non-nil: a free slot's nil chain must not read as re-entry
		h.runDepth++
		if rec != nil {
			rec.chain = ch
		}
		h.mu.Unlock()
		return true
	}
	h.mu.Unlock()
	// The fence first, then the slot (ADR 0095's amendment, F1): a take of this instance's slot is its own
	// guest execution, so it waits for its callees' in-flight segments, unless ch is one of theirs.
	if !h.fenceWriterEnter(ch, abort, stop, engine) {
		return false
	}
	// **A free slot is taken before any end is asked about.** One select over the slot and the ends picks among the
	// ready cases at random, so with the stop already closed a free slot could be refused: the callback re-entry of
	// TestCloseReachesItsBoundWithANamedOutcome's uncooperative guest ended as "Close ended this entry while it waited
	// for the run slot", where interp.ErrClosed or interp.ErrTerminated reclaim it (#1398's make ci, under -shuffle).
	// The fence above already checks admission before it waits, which is this order.
	//
	// NEUTER, run: drop this select's first case, and TestAFreeRunSlotIsTakenAfterTheStop refuses 209 of its 300
	// takes, and TestCloseReachesItsBoundWithANamedOutcome fails 120 of 200 (-count 200).
	select {
	case h.runSlot <- struct{}{}:
	default:
		select {
		case h.runSlot <- struct{}{}:
		case <-abort:
			h.fenceWriterLeave()
			return false
		case <-stop: // Close's stop (ADR 0139)
			h.fenceWriterLeave()
			return false
		case <-engine: // the waiting agent's core instance closed or tore down (ADR 0139)
			h.fenceWriterLeave()
			return false
		}
	}
	h.mu.Lock()
	h.runChain, h.runDepth = ch, 1
	if rec != nil {
		rec.chain = ch
	}
	h.mu.Unlock()
	return true
}

// hostWindow is one agent's in-host window (ADR 0101's result-store amendment): how deep it is inside an async
// lower's impl or a subtask's onCancel — HOST code, run on its own goroutine — and the result stores that arrived
// meanwhile, queued for it to apply as it leaves, on its own goroutine, before its guest resumes. Guarded by
// asyncHandles.mu.
//
// While `inHost` is above zero a store addressed to the window's agent must not wait for the slot (the agent may
// be the one resolving, and would wait for itself), and must not write at once: writing at once let a store from
// another goroutine land under the agent's own host code (#983's follow-up).
//
// **The instance's window is the run slot's holder's** (`asyncHandles.window`): one agent held the slot, so one
// window served every task. **A spawned agent of a free instance has its own** (`cmThread.window`, #1336, ADR
// 0130), because it holds no slot and runs while the holder does, so a store for it queued in the holder's window
// would be applied on the holder's goroutine, and a store for the holder queued in its window would wait for it.
type hostWindow struct {
	inHost     int
	hostStores []func()
}

// windowLocked is the in-host window a store addressed to agent `a` is queued in: a free agent's own, or the
// instance's for nil (`asyncHandles.freeAgent`). The caller holds h.mu.
func (h *asyncHandles) windowLocked(a *cmThread) *hostWindow {
	if a != nil {
		return &a.window
	}
	return &h.window
}

// enterHost and leaveHost bracket host code an agent runs on its own goroutine — an async lower's impl, a
// subtask's onCancel — during which a result store addressed to it is queued rather than applied. `a` is the free
// agent running it, or nil for the run slot's holder (`asyncHandles.freeAgent`).
func (h *asyncHandles) enterHost(a *cmThread) {
	h.mu.Lock()
	h.windowLocked(a).inHost++
	h.mu.Unlock()
}

// leaveHost lowers the count, and on the way out of the outermost host call applies every result store
// queued meanwhile (`hostWindow.hostStores`), here, on the agent's goroutine, before its guest resumes.
// That is the reference's order: another thread's resolution cannot run during this thread's host call,
// and does run before this thread executes guest code again.
//
// **Each store runs with `h.mu` RELEASED.** A store's lowering may call the caller's `cabi_realloc`, which is
// guest code, and guest code must not run under an engine lock (`asyncLowerFunc`'s `apply`). So the queue
// is popped under the lock and each store applied outside it. A store that arrives meanwhile finds
// `inHost` at zero and takes the run slot, which this holder still has, so it waits its turn rather than
// joining this queue. In a free instance it is applied at once instead (ADR 0130).
func (h *asyncHandles) leaveHost(a *cmThread) {
	h.mu.Lock()
	win := h.windowLocked(a)
	win.inHost--
	for win.inHost == 0 && len(win.hostStores) > 0 {
		apply := win.hostStores[0]
		win.hostStores = win.hostStores[1:]
		h.mu.Unlock()
		apply() // takes h.mu for its own bookkeeping, never across its guest-memory work
		h.mu.Lock()
	}
	h.mu.Unlock()
}

// afterHost runs f as the in-host window of the host code c is running closes: queued with the window's result
// stores, which leaveHost applies on c's goroutine once its outermost host call ends, with h.mu released, or run at once
// when c is in no window, as a test's direct call of an impl is (#1414). It is for an impl that starts work whose
// resolution must not land inside its own window: one that did was queued, and leaveHost applied it before the async
// lower read whether the subtask had resolved, so the lower returned RETURNED for a callee meant to return STARTED.
// After the window closes, such a resolution waits for the run slot its caller holds (`onResolve`), so it lands after
// the lower has returned. The caller holds no engine lock. Its users are UDP's reader (#1414), and TCP's dial and the
// name lookup (#1416).
//
// **The agent's own window in a free instance** (ADR 0130) is closed the same way, but there a resolution takes no
// slot, so one can still land between leaveHost and the lower's read.
func (h *asyncHandles) afterHost(c *interp.CanonCaller, f func()) {
	agent := h.freeAgentOf(c)
	h.mu.Lock()
	if win := h.windowLocked(agent); win.inHost > 0 {
		win.hostStores = append(win.hostStores, f)
		h.mu.Unlock()
		return
	}
	h.mu.Unlock()
	f()
}

// releaseRunFor undoes one acquireRun by chain `ch`: a nested entry only drops the depth, and the last one
// gives the slot up. The state is cleared under the lock and the channel operation is after it (§4
// B-MM-3: no engine lock across a channel operation).
//
// **Only if `ch` holds the slot** (ADR 0101's Option A). Under A a Thread parked in a handoff or waiting
// holds nothing, and one the wake ENDS there unwinds without taking the slot back, so its entry's release
// must not drain a token that another Thread or the scheduler holds. Until A every entry held the slot to
// its end, and the release was unconditional.
//
// **Freeing the slot kicks the scheduler when Threads are ready**: the `Store.tick` equivalent (point 5).
func (h *asyncHandles) releaseRunFor(ch *runChain) {
	h.mu.Lock()
	if ch == nil || h.runChain != ch {
		h.mu.Unlock()
		return
	}
	h.runDepth--
	if h.runDepth > 0 {
		h.mu.Unlock()
		return
	}
	h.runChain = nil
	h.mu.Unlock()
	<-h.runSlot
	h.fenceWriterLeave()
	h.kick()
}

// kick asks the scheduler to run the ready queue, after the slot has been freed with Threads ready: the
// reference's `Store.tick`, which resumes a ready Thread whenever none is running (ADR 0101's Option A,
// point 5). A non-blocking send on a capacity-1 channel, so kicks coalesce.
//
// **No wakeup is lost**: every append to the ready queue is made under the slot, so a queue that is
// non-empty when the slot is freed is seen here, and one appended to later is seen by that holder's own
// free. The scheduler's own free does not kick (`cmScheduler.free`), so a stale kick cannot re-arm itself.
//
// **A spawned agent of a free instance holds no slot, and that leaves the argument intact** (#1336, ADR 0130):
// the 🧵 forms that append or hand off are refused from any spawned agent (`refuseFromAgent`), so every
// append is still made by a slot holder. `threadTable.assertSlotHeld` is the instrument, unchanged.
//
// **Under an exclusive call, a sync-typed task in progress holds the kick of every instance it is not blocked in**
// (`holdKick`, ADR 0180's point 3): the reference's `Store.tick` runs at nesting depth 0 only, and the one runner of
// ready Threads while a sync call executes is the blocked task's own sync tail. The held kicks are delivered when
// the store's last sync-typed task ends.
func (h *asyncHandles) kick() {
	tt := h.threads
	if tt == nil {
		return
	}
	tt.mu.Lock()
	s, n := tt.sched, len(tt.ready)
	tt.mu.Unlock()
	if s == nil || n == 0 || h.holdKick() {
		return
	}
	select {
	case s.tick <- struct{}{}:
	default:
	}
}

// noteLent records the lender's part of a hold that a first segment's take has just re-entered (ADR 0183's point
// 3). The segment runs on its caller's chain (F0's corollary). Where that chain already held this slot, the levels
// below the entry are the lender's, and the lender runs on under them once the segment ends and its lower returns.
// `lift` is the task current before the entry. A no-op for a Thread no lower waits on, or a take that re-entered
// nothing.
func (h *asyncHandles) noteLent(rec *cmThread, ch *runChain, lift *liftTask) {
	if t := liftTaskOf(rec); t == nil || t.firstSegEnded() {
		return
	}
	h.mu.Lock()
	if h.runChain == ch && h.runDepth > 1 {
		rec.lent = &lentHold{depth: h.runDepth - 1, lift: lift}
	}
	h.mu.Unlock()
}

// splitLent gives up only the suspending Thread's own levels of a hold its first segment re-entered (ADR 0183's
// point 3), and reports whether it split one. The Thread saves its levels on the same chain, and the lender keeps the
// depth and task it held before the entry, so it runs on under them once the segment's end has released its lower.
// It is called before the segment ends, so nothing of the lender's runs before the split.
//
// In the reference the segment is the lower's `thread.resume()`, and its `block()` returns control to that lower
// with nothing else run: the lender's code goes on, and the suspended Thread is resumed later by whoever names it.
// Handing the whole slot to the scheduler, as a suspension does, left the lender executing with no hold.
func (h *asyncHandles) splitLent(rec *cmThread) bool {
	if rec == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	l := rec.lent
	rec.lent = nil
	if l == nil || rec.chain == nil || h.runChain != rec.chain || h.runDepth <= l.depth {
		return false
	}
	rec.saved.chain, rec.saved.depth, rec.saved.lift = h.runChain, h.runDepth-l.depth, h.lift
	h.runDepth, h.lift = l.depth, l.lift
	return true
}

// errCrossSyncBlock is crossSyncBlockRefusal's reason.
const errCrossSyncBlock = "the implicit Thread of an async-typed function that another instance's sync lower " +
	"called blocks before returning: the reference returns control to that lower, whose caller's sync tail judges " +
	"the wait against the caller's own instance (def:canon_lift:\"candidates = { t for t in inst.threads if " +
	"t.ready() }\"), and this engine would judge it in the callee's, or not at all. A sync lower whose wait the " +
	"caller's sync tail judges (ADR 0192) moves no own and carries no stream or future result (#1746), and this " +
	"call's signature has one of them"

// crossSyncBlockRefusal declines, by name, a block of t when t is the implicit Thread of an async-typed sync lift that
// another instance's guest entered through a sync lower, from a Thread of a sync-typed sync lift (`judgedCaller`):
// neither an embedder's call (`embedder`) nor an async lower's first segment (`seg`). The reference's `canon_lift` runs
// no sync tail for an async-typed function, so the callee's first block returns control to the caller's `canon_lower`,
// whose `wait_until(subtask.resolved)` is judged by the caller's own sync tail, over the caller instance's Threads. An
// async-typed caller has no sync tail, and the store's tick runs the callee on, as this engine does: async/trap-if-done's
// :497 and :511, whose async-typed callers' callee waits, pass, and declined without the `judgedCaller` test.
// This engine runs the callee's wait on the caller's
// goroutine with the caller's run slot held, so neither the caller's ready Threads nor its judgement can run: a
// suspension met the callee's sync branch, which trapped where the caller had a ready Thread
// (async/during-sync-call-blocking-ops.wast:239), and a wait was judged by no one and hung where the caller had none
// (async/trap-if-block-and-sync.wast:316). Both rows reached the engine once ADR 0189 built the sync stream.read
// their components carry. Called by `suspending` and `giveBack`, before the wait or the handoff changes anything.
//
// **Since ADR 0192 those rows take the sync lower's wait, and this refusal keeps a narrower domain**: an async-typed
// sync lift whose signature moves an own or returns a stream or future end. Those calls keep the inline arm, which
// moves both (bindCrossComponent), where the wait's arm moves neither.
//
// NEUTER, run (2026-12-21): return nil, and nothing fails, in the component-model lane or in this package. Before ADR
// 0192, async/during-sync-call-blocking-ops.wast:239 trapped "cannot block a synchronous task" where wasmtime 49.0.3
// returns 42, and async/trap-if-block-and-sync.wast:316 hung where it traps. No witness reaches the domain left.
func crossSyncBlockRefusal(t *cmThread) error {
	if t == nil || !t.implicit || !t.asyncTyped || !t.judgedCaller || t.embedder || t.seg != nil || t.task != nil {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrUnsupportedForm, errCrossSyncBlock)
}

// suspending wraps the body of a `c.Blocking` excursion at a point where the reference SUSPENDS the calling
// thread: `waitable-set.wait` and a sync `subtask.cancel`, both `wait_until`, which is a `block()`. The run
// slot is given up for `fn`'s duration and taken back before the excursion ends. Used as
// `c.Blocking(h.suspending(c, fn))`, and `fn` receives an `abort` channel, closed when a trap or the wake
// ends the wait.
//
// **A wrapper of the excursion's body, not a replacement for `Blocking`**, so every call site still reads
// `c.Blocking(` — the shape `TestEveryCanonFunctionsWaitIsInsideABlockingExcursion` checks for H-1. The
// first draft was a `blockSuspending` that called `Blocking` itself, which the control refused: the waits
// were no longer lexically inside a `Blocking(...)` call. Hiding `Blocking` behind another name is what the
// control exists to catch, so the shape moved rather than the control.
//
// **Only a slot the caller's chain holds is given up**, found through the caller's Thread record (by the
// index its stack carries). A core-level `Invoke` that bypasses the component has no record (ADR 0073's
// population), and for it this returns `fn` as is.
//
// **Under ADR 0101's Option A the wait is a handoff, not a bare release** (point 4). In the reference the
// chain ends at the `block()`, and `Store.tick` runs another ready Thread.
//   - Where the instance has a scheduler, the slot goes to it with a `detach`, and it runs the ready queue
//     while this Thread waits. That is #977's residual, witnessed by
//     `TestAnotherThreadOfTheChainRunsWhileOneWaits`.
//   - Where there is no scheduler, nothing can be ready, and the slot is freed.
//
// Before A the wait freed the slot (#977) but the scheduler still waited on the Thread's handoff, so no other
// Thread of the chain ran.
//
// **The whole slot is given up, whatever the re-entry depth**, and the depth is restored on the re-take.
// A nested entry suspending means the chain suspends: the outer entries of the same chain are blocked in
// host code (the synchronous cross-component arm), not executing. **Except where a first segment re-entered its
// lender's hold** (ADR 0183's point 3): an async lower waits on that segment, and returns when it ends, so the
// lender runs on. There the wait gives up only its own levels (`splitLent`), and hands nothing to the scheduler.
//
// **The re-take is by contention**, as the reference's waiting Thread is picked by a later `tick`. It is
// inside the excursion, so the agent is counted blocked (at a safepoint, SP-2) while it waits.
//
// **A wait ended by a trap or the wake is NOT followed by a re-take** (point 7). The Thread unwinds holding
// nothing, and its entry's `releaseRunFor` finds another holder and releases nothing. ADR 0101's text first
// said the slot is taken back "whatever fn returned". Under A that would have the ended Thread contend for
// a slot it will not use, and at `Close` wait on a Thread the close has not yet ended. The build amends the
// sentence.
//
// `judged` is the wait's `waitJudged`: whether the sync tail judges it, in either gate state.
func (h *asyncHandles) suspending(c *interp.CanonCaller, ready func() bool, judged bool, fn func(abort <-chan struct{}) error) func() error {
	var rec *cmThread
	tt := h.threads
	if tt != nil {
		rec = tt.current(c)
	}
	// **A spawned agent of a free instance holds no slot, so it gives none up** (#1336, ADR 0130). Its wait is
	// still the reference's `wait_until`, marked so the sync tail reads it and a trap or Close ends it
	// (`threadTable.agentWait`). Before #1336 no agent but a slot holder reached here with a record.
	if a := h.freeAgent(rec); a != nil {
		return func() error { return tt.agentWait(h, a, ready, judged, fn) }
	}
	if err := crossSyncBlockRefusal(rec); err != nil {
		return func() error { return err }
	}
	return func() error {
		// **A wait that ends a first segment over its lender's hold gives up only its own levels** (ADR 0183's point
		// 3), before the segment ends: the lender runs on under the rest once its lower returns, and nothing is handed
		// to the scheduler, as the reference's `block()` returns control to that lower with nothing else run.
		lent := h.splitLent(rec)
		// The wait is a `block()` in the reference, so it ends this task's first segment (F0), once the Thread is
		// marked waiting and holds no level of the slot, below (`endSegmentAt`, ADR 0185's point 4). The caller runs on
		// at the end: over a lent hold as the lender, whose own wait's sync tail must find this one's `ready_func`, and
		// otherwise on the segment's own chain, which would re-enter a slot this wait still held.
		//
		// NEUTER, run: end it here for a lent hold, before the mark, and hold the seam's window (afterSegmentEnd), and
		// TestALentSuspensionIsMarkedBeforeItsSegmentEnds's wait row traps "cannot block a synchronous task", 3 of 3.
		// Without the seam's window it showed in none of 100 runs under -race. Ending it here outside a lent hold, as
		// before ADR 0185's point 4, fails nothing in this package: that half of the move is unwitnessed.
		h.mu.Lock()
		held := !lent && rec != nil && rec.chain != nil && h.runChain == rec.chain
		if held {
			rec.saved.chain, rec.saved.depth, rec.saved.lift = h.runChain, h.runDepth, h.lift
			h.runChain, h.runDepth = nil, 0
		}
		h.mu.Unlock()
		if !held && !lent {
			// A judged wait outside any task while the walk runs a core start function is the start function's, and
			// the sync tail's too (startWaitTrap).
			//
			// NEUTER, run: drop this arm, and dont-block-start:3 hangs to the lane's bound and
			// TestAStartFunctionsWaitOnAnEmptySetTraps misses its bound. Drop the `starting` test, and
			// TestWaitableSetSynthRoundTrip and TestBMM1AsyncWakeIsAnAcquireEdgeOverTheAddressSpace trap "cannot block
			// a synchronous task", their direct core Invoke's wait judged as a start function's.
			if rec == nil && judged && tt != nil && h.starting.Load() {
				if terr := tt.startWaitTrap(h, ready); terr != nil {
					return terr
				}
			}
			h.endSegmentAt(rec) // a wait holding no slot: nothing to give up first
			return fn(nil)
		}
		// **ADR 0101's Option A, point 4: the wait is a `block()`, so it is a handoff.** Where the instance
		// has a scheduler, the slot goes to it with a `detach`, and it runs the ready queue while this Thread
		// waits (#977's residual). Where it has none, nothing can be ready, and the slot is simply freed.
		tt.mu.Lock()
		rec.state = threadWaiting
		rec.waitAbort = make(chan struct{})
		rec.abortErr = nil
		rec.waitReady = ready
		rec.waitJudged = judged
		abort, s := rec.waitAbort, tt.sched
		tt.mu.Unlock()
		h.endSegmentAt(rec)
		// **The sync tail with no scheduler (#1005):** no Thread exists, so nothing can be a candidate except
		// the waiter's own event or another task of the instance; `syncTail` decides, and a trapped waiter
		// never gave the slot up, so it is restored as it was. Not over a lent hold: its waiter is an async-typed
		// task's, which no sync tail judges, and the slot is the lender's.
		if s == nil && !lent {
			for _, w := range tt.syncTail(h) {
				if w != rec {
					continue
				}
				h.mu.Lock()
				h.runChain, h.runDepth, h.lift = rec.saved.chain, rec.saved.depth, rec.saved.lift
				rec.saved.chain, rec.saved.depth, rec.saved.lift = nil, 0, nil
				h.mu.Unlock()
				tt.mu.Lock()
				terr := rec.abortErr
				rec.state = threadRunning
				tt.mu.Unlock()
				return terr
			}
		}
		// A fenced task's Thread stops executing here, so its reader on the caller's fence is dropped and
		// taken back before the slot is (F1: the fence first, then the slot).
		fenceKey := fenceRelease(rec)
		switch {
		case lent:
			// The slot stays with the lender, whose release frees it and kicks the scheduler.
		case s != nil:
			h.mu.Lock()
			h.schedHolds = true
			h.mu.Unlock()
			select {
			case s.back <- handoff{from: rec, detach: true}:
			case <-s.stop:
			}
		default:
			<-h.runSlot
			h.fenceWriterLeave()
			// The waiter is marked and the slot free, so the store may now be at rest (ADR 0178). With a scheduler,
			// the scheduler asks once it frees the slot.
			//
			// NEUTER, run: drop this ask, and deadlock:73 hangs to the lane's bound and
			// TestAnExclusiveCallThatCannotProgressTrapsDeadlock's empty arm misses its bound.
			h.askDeadlock()
		}
		err := fn(abort)
		tt.mu.Lock()
		aborted := rec.state != threadWaiting
		lockEnded := !aborted && err != nil && h.lock.locked() != nil
		if !aborted {
			rec.state = threadRunning
			rec.retaking = true // a candidate until it holds the slot again (judge)
		}
		// Both arms below unwind holding no level of the slot, so a created Thread's exit after either reports no handoff
		// carrying one: cmThread.run reads the hold itself (graves #1772 and #1783).
		abortErr := rec.abortErr
		tt.mu.Unlock()
		retaken := func() {
			tt.mu.Lock()
			rec.retaking = false
			tt.mu.Unlock()
		}
		if aborted {
			// **Ended while waiting: the slot is NOT taken back.** The Thread unwinds holding nothing, and
			// its entry's `releaseRunFor` finds another holder and releases nothing.
			return abortErr
		}
		// **Nor is it when the store's lock ended the wait** (ADR 0178): the Thread unwinds with the lock's error and
		// runs no more guest code, and the re-take below can wait forever on a fence whose reader is a Thread the
		// lock left parked, as switch-to-ready-callback:359's suspended callee is.
		//
		// NEUTER, run: re-take the slot as before, and switch-to-ready-callback:359 and :367 hang to the lane's bound.
		if lockEnded {
			retaken()
			return err
		}
		// Taken back by contention, as the reference's waiting Thread is picked by a later `tick`: the reader
		// first, then the writer's fence, then the slot.
		//
		// **A wait that ended a first segment over its lender's hold takes a reader too** (#1725). It held none in that
		// segment, but what follows is a later segment (F1), so it is keyed by the chain the lender held, as the
		// scheduler keys a fenced Thread (`fenceAdmit`). Without one, a Thread of the caller instance could see this
		// segment's effects between two of its own steps, which the reference's one runner never shows.
		//
		// NEUTER, run: take no reader after a lent wait, and TestALentWaitsLaterSegmentHoldsItsCallersFence's held rows
		// read 0 where wasmtime reads 1, 15 of 15: the callee completed the caller's parked write between its Thread's
		// two polls.
		//
		// **So does one that ended a first segment over its own held slot** (#1767). That segment ran on its caller's
		// chain (F0's corollary) and held no reader either, and this arm took one only after a lent wait, so the later
		// segment re-took the slot while its caller still executed. `fenceAcquire` is a no-op for a task that is not
		// fenced, so the arm needs no test of its own.
		//
		// NEUTER, run: take no reader after a held wait (the lent arm alone, as before), and
		// TestAHeldWaitsLaterSegmentHoldsItsCallersFence's held rows read 5 where wasmtime reads 0, 10 of 10: the callee
		// completed the caller's parked write before the caller's poll. Its unheld rows pass, as the lane's
		// async/cancel-targeted-resume:460 did in 999 of 1000.
		//
		// **Its reader is keyed on a chain of its own, not on the chain its first segment ran on** (grave #1773), as a
		// late entry's is (#1720, `invokeSync`'s fresh chain). That chain is the caller's, and the fence admits a writer
		// on any chain an in-flight reader holds, so #1767's repair keyed this reader on the caller's chain and admitted
		// the caller's own re-take while the later segment ran, alongside another callee's segment: early-wake's
		// `subtask.cancel` ran mid-segment. Nothing needs that admission here. The writer the rule admits for this
		// segment is its result store, which runs on the reader's key whatever that key is (`storeChain` is the
		// segment's `fenceKey`, cross_component.go). #1767's repair chose the saved chain for the segment's calls into
		// the caller, which are that store.
		//
		// NEUTER, run (2026-12-18, darwin/arm64, -race, 4 copies in parallel): key it on `rec.saved.chain` again, and
		// TestALateEntryRunsOnAFreshChain fails 6 of 220 runs, reading 240 where wasmtime 49.0.3 reads 800, where
		// d400c764, before #1767's repair, failed 0 of 220.
		switch {
		case fenceKey != nil:
			fenceAcquire(h, rec, fenceKey)
		case lent:
			fenceAcquire(h, rec, rec.saved.chain)
		default:
			fenceAcquire(h, rec, &runChain{})
		}
		// **Not ended by Close's stop** (ADR 0139's "what is not changed"): this waits for this instance's own slot,
		// whose holder executes guest code, which the core instance's Close ends at a safepoint, or waits for another
		// slot, which Close's stop ends for every waiter that would run guest code (acquireRunFor).
		h.fenceWriterEnter(rec.saved.chain, nil, nil, nil)
		h.runSlot <- struct{}{}
		h.mu.Lock()
		h.runChain, h.runDepth, h.lift = rec.saved.chain, rec.saved.depth, rec.saved.lift
		rec.saved.chain, rec.saved.depth, rec.saved.lift = nil, 0, nil
		h.mu.Unlock()
		retaken()
		return err
	}
}
