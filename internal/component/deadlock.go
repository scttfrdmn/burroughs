// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"context"
	"sync/atomic"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// The store's deadlock judgement (ADR 0178, A3 of the v0.22.0 plan, #1699).
//
// The model has no deadlock rule: `Store.tick` with no candidate does nothing, and a call none of whose Threads can
// run never resolves. wasmtime 49.0.3 traps that call from the event loop driving its store, with the text below, and
// the component-model suite asserts it (`deadlock.wast:73`, `switch-to-ready-callback.wast:359` and `:367`). Burroughs
// has no event loop to ask, so the store is read instead: every embedder call in flight parked, and every instance of
// the store showing positive evidence of rest, read twice. A scan that cannot classify something as at rest returns
// no verdict, so the cost of everything it cannot see is a hang, as before, never a false trap.
//
// **Only an exclusive call is judged** (WithExclusiveCall). wasmtime traps on idle only under `Func::call_async`,
// which holds its store exclusively, so no later call can wake a waiter; its public `run_concurrent`, which
// `wasmtime run` drives, does not trap and hangs. An embedder's `Component.Call` may be joined by a later call that
// wakes the first, so a public call keeps ADR 0128's hang, and only the suite's driver promises exclusivity.

// errDeadlock is wasmtime 49.0.3's text for the verdict, which the suite's rows assert.
const errDeadlock = "deadlock detected: event loop cannot make further progress"

// afterDeadlockGate is a test seam, nil outside tests. judgeDeadlock calls it once its gate has passed, before the
// scans, so a witness can end a call inside the judgement (grave #1728). Atomic, because a goroutine left from an
// earlier test may ask.
var afterDeadlockGate atomic.Pointer[func()]

// embedderCall is one embedder call's claim on the first implicit Thread its entry registers, carried on the call's
// context. A cross-component callee that inherits the context finds the claim taken.
type embedderCall struct{ claimed atomic.Bool }

type embedderCallKey struct{}

type exclusiveCallKey struct{}

// WithExclusiveCall marks a call's context as exclusive: its caller makes no other call into the store until this
// one returns, as wasmtime's `Func::call_async` holds its store. A store whose every call in flight is exclusive is
// the only one the deadlock judgement may trap, because no call still to come can be the waker it lacks.
//
// **It also makes the call as `call_async` makes it in the two ways ADR 0180 takes** (synccall.go): an async
// export's call is answered at its task's resolution, and while a sync-typed task is in progress no other
// instance's ready Thread runs.
func WithExclusiveCall(ctx context.Context) context.Context {
	return context.WithValue(ctx, exclusiveCallKey{}, true)
}

// isExclusiveCall reports whether ctx carries WithExclusiveCall's mark.
func isExclusiveCall(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, ok := ctx.Value(exclusiveCallKey{}).(bool)
	return ok && v
}

// beginCall counts an embedder call into the store, from its entry's lock check to its finish, and returns the
// context its lift reads the claim from and the function that ends the count. **The count's entry moves the
// generation**: a call is the one actor that can begin without a waker, so a scan that an entry overlaps returns no
// verdict (judgeDeadlock).
func (l *storeLock) beginCall(ctx context.Context) (callCtx context.Context, end func()) {
	if l == nil {
		return ctx, func() {}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	excl := isExclusiveCall(ctx)
	l.gen.Add(1)
	l.calls.Add(1)
	if excl {
		l.exclusive.Add(1)
	}
	return context.WithValue(ctx, embedderCallKey{}, &embedderCall{}), func() {
		if excl {
			l.exclusive.Add(-1)
		}
		l.calls.Add(-1)
		l.gen.Add(1)
	}
}

// claimEmbedderCall reports whether the implicit Thread being registered is the one an embedder call reached first.
func claimEmbedderCall(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	c, ok := ctx.Value(embedderCallKey{}).(*embedderCall)
	return ok && c != nil && c.claimed.CompareAndSwap(false, true)
}

// resolveBegin and resolveEnd bracket a cross-component callee's resolve of its parent's subtask, from before the
// callee's teardown to after the store has landed (ADR 0178's G4): in between, neither instance shows the work.
func (l *storeLock) resolveBegin() {
	if l != nil {
		l.resolving.Add(1)
	}
}

// resolveEnd ends the transit, and asks the judgement, because the callee's goroutine has now come to rest: its
// teardown is done and its last store has landed. **A verdict the transit withheld is asked again here, or by no
// one** (A2, #1698). A callee whose implicit Thread exits before its task resolves (ADR 0179) wakes its parent at
// the end of its first segment, before this runs, so the parent can WAIT, park and ask while the count is still
// held, and that ask withholds. No other actor of the store is left to ask.
//
// NEUTER, run: drop the ask, and TestAVerdictWithheldByATransitIsAskedAgainWhenItEnds reads hang in 5 of 5 reads in
// each gate state, with the seam beforeResolveEnd holding the window open. Without the seam,
// TestACalleeThatExitsUnresolvedLeavesItsParentWaiting's no-return row hung in 1 of 10 reads on CI's linux/arm64
// (#1715's first run) and once in 30 local runs.
func (l *storeLock) resolveEnd() {
	if l != nil {
		l.resolving.Add(-1)
		l.gen.Add(1)
		l.judgeDeadlock()
	}
}

// askDeadlock is the judgement's ask, made where a goroutine of the store has just come to rest: a park that has
// written its marks and given up the run slot, or a scheduler that has freed it. No lock may be held.
func (h *asyncHandles) askDeadlock() {
	if h == nil {
		return
	}
	h.lock.judgeDeadlock()
}

// judgeDeadlock locks the store with the deadlock trap if the store is deadlocked (ADR 0178's choice):
//   - at least one embedder call is in flight, every one is exclusive, and every one is an implicit Thread at rest;
//   - two scans in a row find every instance at rest (restLocked's rules);
//   - the generation did not move across both, and no cross-component resolve is in transit.
//
// **Why two scans.** No path holds two instances' locks, so a scan reads each at a different moment. A wake landing
// in an instance already read is made by an actor that was not at rest when its own instance was read, in one scan
// or the other: a Thread running, a host operation pending, or a resolve in transit, each of which voids the verdict.
// Or the wake had landed before the second scan read the woken instance, which then is not at rest. The one actor
// that needs no waker to begin is an embedder call, and its entry moves the generation.
//
// **The generation is read before the count, and the count once** (grave #1728). The gate read the count twice, and
// the generation after it, so a last call ending between the two reads passed it at 0 == 0 with its move already
// inside g0. Both scans then counted 0 embedders, and a store with no call in flight was locked: A6d's witness, on
// #1727's Windows job under -race, made two public calls and found the second refused by the trap. Read first, g0
// holds every call's entry and end after it, so the final check withholds the verdict.
//
// NEUTER, run: read g0 after the gate and the count again after it, as before, and
// TestAJudgementWhoseLastCallEndsInsideItIsWithheld locks the store, 5 of 5.
func (l *storeLock) judgeDeadlock() {
	if l == nil {
		return
	}
	g0 := l.gen.Load()
	calls := l.calls.Load()
	// NEUTER, run: drop the exclusive tests (here and below), and five tests of public or non-exclusive calls fail.
	// TestAHostCallIsAnsweredAtTaskReturnWhileTheTaskRuns traps "deadlock detected" on a wait its later `release` call
	// would wake. #1303's unwakeable-wait traps through `ComponentConfig.Run` and `burroughs run`, where ADR 0128's
	// witnesses read a hang. TestComponentCloseEndsACallBlockedInAWaitableSetWait never sees its call park, and
	// TestASyncFutureCopyBlocksAsThePinDoes's sync-write-no-reader and sync-read-no-writer never see theirs block.
	//
	// **The atomic tests come before `locked`,** which takes the store's mutex. Every park and every freed slot asks,
	// on every agent, so the gate costs what it did before #1728: three atomic loads, and the mutex only for an
	// exclusive call. A first draft put `locked` first. Under -race on a loaded box, the cross-agent payload witness's
	// future-poll row then missed its 60s join in 2 of 2 runs, against 0 of 3 on main and 1 of 3 in this order. That is
	// #1620's shape, and those samples are too small to attribute, so the order is kept for its cost alone.
	if calls == 0 || l.exclusive.Load() != calls || l.locked() != nil {
		return
	}
	if hook := afterDeadlockGate.Load(); hook != nil {
		(*hook)()
	}
	for range 2 {
		embedders := 0
		for _, h := range l.insts {
			n, ok := h.atRest()
			if !ok {
				return
			}
			embedders += n
		}
		if int64(embedders) != calls {
			return
		}
	}
	if l.gen.Load() != g0 || l.calls.Load() != calls || l.exclusive.Load() != calls || l.resolving.Load() != 0 {
		return
	}
	l.set(&interp.Trap{Reason: errDeadlock})
}

// atRest reports whether this instance shows positive evidence of rest, and how many embedder calls' implicit
// Threads it holds at rest. Anything it cannot classify is not at rest.
//
// The Thread records, under the table's lock:
//   - nothing in the ready queue, and no promoted task awaiting its re-entry;
//   - each record `threadWaiting` with a readiness to read, or `threadSuspended`; or `threadRunning` as a callback
//     task's implicit Thread, which is at rest only if its task is parked (below). A record in any other state,
//     whatever it is doing, is not: running guest code, waiting for the slot or a task's entry, in a futex wait.
//
// The instance, under its own lock:
//   - the run slot free and no scheduler holding it, and no fence writer counted;
//   - no kick pending (kickPending): a sync task's re-judgement asked for and not yet taken up, whose answer is the sync
//     tail's trap (#1765);
//   - no host operation pending (hostWaitPendingLocked), and no store queued in an in-host window;
//   - each callback task the records named parked in awaitEvent, with no pending event or cancellation;
//   - no unresolved subtask whose callee is not a guest lift (G3), and no stream or future end with a host peer (G1,
//     G2);
//   - and no recorded readiness holding.
func (h *asyncHandles) atRest() (embedders int, ok bool) {
	tt := h.threads
	var readies []func() bool
	var tasks []*liftTask
	var agents []*cmThread
	if tt != nil {
		tt.mu.Lock()
		if len(tt.ready) > 0 || tt.promotedWait != nil {
			tt.mu.Unlock()
			return 0, false
		}
		for _, t := range tt.array {
			if t == nil {
				continue
			}
			switch {
			case t.state == threadWaiting && t.waitReady != nil:
				readies = append(readies, t.waitReady)
			case t.state == threadSuspended:
			case t.state == threadRunning && t.implicit && t.task != nil && !t.agent:
				tasks = append(tasks, t.task)
			default:
				tt.mu.Unlock()
				return 0, false
			}
			if t.embedder {
				embedders++
			}
			if t.agent {
				agents = append(agents, t)
			}
		}
		tt.mu.Unlock()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runChain != nil || h.schedHolds || h.kickPending || h.fence.writers > 0 || h.hostWaitPendingLocked() ||
		h.window.inHost > 0 || len(h.window.hostStores) > 0 {
		return 0, false
	}
	for _, a := range agents {
		if a.window.inHost > 0 || len(a.window.hostStores) > 0 {
			return 0, false
		}
	}
	// An async-typed sync lift waiting to enter has no Thread record yet (ADR 0184), so it is at rest only behind a named
	// holder, whose record the loop above has read. One with no holder named is about to be admitted, which is a state
	// this scan cannot classify.
	//
	// NEUTER, run: drop this test, and nothing fails, in the witnesses 20 of 20 plain and 10 of 10 under -race, nor in the
	// lane. The window it guards, between a holder's release and its waiter's admission, is also held by the holder's
	// own marks today: a lower's resolve in transit (ADR 0178's G4), an embedder's call uncounted, or a sync caller
	// still executing. It is kept because a verdict there would be a false one, not a hang.
	if h.syncEntering > 0 && h.entryHolder == nil && h.entrySync == nil {
		return 0, false
	}
	// An embedder's call waiting behind the holder is at rest with it, so it counts as an embedder call this instance
	// holds, as its implicit Thread would once admitted (ADR 0184).
	//
	// NEUTER, run: count none, and TestAnEmbeddersWaitToEnterIsJudgedADeadlock's exclusive call does not return within
	// its bound: the store's call count never equals its embedders at rest.
	embedders += h.syncEnteringEmbedders
	for _, task := range tasks {
		switch {
		case task.parked != nil:
			if task.state == liftPendingCancel || task.parked.hasPendingEventLocked() {
				return 0, false
			}
		case task.entering:
			// At rest behind the entry's holder, which is a task of this instance at rest by the records' rules. An
			// entry with no holder named is about to be taken, or about to be free (`entryHolder`, ADR 0182): the
			// semaphore alone read a waiter that had just taken it, before it named itself, as at rest behind itself.
			//
			// NEUTER, run: test the semaphore's length again, and the lane's reentrance:346 traps "deadlock detected" in 9
			// of 10 runs.
			// Its root call parks and asks as its entry's release admits the waiting `b`, and both scans read `b` as
			// waiting behind a held entry.
			//
			// An async-typed sync lift's implicit Thread can hold the entry too (`entrySync`, ADR 0184). NEUTER, run: read
			// only a callback holder, as before, and the witness's stuck row does not return within its bound, its waiter
			// behind a suspended sync holder never at rest.
			if (h.entryHolder == nil && h.entrySync == nil) || h.entryHolder == task {
				return 0, false
			}
		default:
			return 0, false
		}
	}
	for _, e := range h.entries {
		if hostPeerLocked(e) {
			return 0, false
		}
	}
	for _, r := range readies {
		if r() {
			return 0, false
		}
	}
	return embedders, true
}

// hostPeerLocked reports whether a handle-table entry is work the host can still do: an unresolved subtask whose
// callee is not a guest lift (ADR 0178's G3), or a stream or future end whose other end the host holds or will make
// (G1, G2). Conservative by construction: an end that might have a host peer counts as one. The caller holds
// asyncHandles.mu.
func hostPeerLocked(e any) bool {
	switch v := e.(type) {
	case *subtask:
		return !v.resolved && !v.guestCallee
	case *readableStreamEnd:
		return v.hostSink != nil || (v.conn == nil && !v.writerDropped) || (v.conn != nil && v.conn.producer != nil)
	case *writableStreamEnd:
		return v.producer != nil || (v.conn == nil && !v.readerDropped && !v.done) || (v.conn != nil && v.conn.hostSink != nil)
	case *readableFutureEnd:
		return v.hostHeld || (v.writer == nil && !v.resolved)
	case *writableFutureEnd:
		return v.peer == nil && !v.done
	}
	return false
}
