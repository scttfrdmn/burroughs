// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// gate:async slice-1 increment 2a-i-B: the async `canon lower`'s BLOCKING arm — the subtask substrate and
// the per-instance async handle table.
//
// When an async-lowered import's callee does not resolve inline, `canon_lower` registers a subtask in the
// instance handle table and returns `[state | (subtaski<<4)]` (definitions.py:canon_lower). The guest then
// creates a waitable set (`waitable-set.new`), joins the subtask to it (`waitable.join`), and blocks on
// `waitable-set.wait` until the subtask resolves and delivers a `(SUBTASK, subtaski, state)` event
// (async_waitset.go, increment 2a-i-B-2). Subtasks and waitable-sets share ONE index space per instance —
// the model's `inst.handles` — so a `subtaski` and an `si` never collide.

// subtaskState mirrors definitions.py Subtask.State (def:Subtask.State). STARTING/STARTED/RETURNED are the
// non-cancel lifecycle; the two CANCELLED states (3, 4) land with subtask.cancel (increment 4). Which
// CANCELLED state a cancel produces is chosen by the subtask's state at the time it resolves: STARTING ->
// CANCELLED_BEFORE_STARTED, STARTED -> CANCELLED_BEFORE_RETURNED (async_lower.go's onResolve).
type subtaskState uint32

const (
	subtaskStarting                subtaskState = 0
	subtaskStarted                 subtaskState = 1
	subtaskReturned                subtaskState = 2
	subtaskCancelledBeforeStarted  subtaskState = 3
	subtaskCancelledBeforeReturned subtaskState = 4
)

// subtask is a pending async-lowered call. The blocking arm registers it in the instance table (which
// assigns `index`); the impl holds the resolver (onResolve, in async_lower.go) that later flips it to
// RETURNED, marks `resolved`, and — if the subtask has been joined to a waitable set — wakes the set's
// waiters. `delivered` guards against a resolved subtask's event being taken twice. All fields are guarded
// by the owning asyncHandles' mutex (resolution can fire on the impl's goroutine while a guest agent is
// parked in waitable-set.wait).
type subtask struct {
	state                 subtaskState
	index                 int          // this subtask's handle index (the `subtaski` the event carries)
	resolved              bool         // set by onResolve
	delivered             bool         // set when the SUBTASK event has been taken by a waitable-set.wait
	set                   *waitableSet // the set it is joined to, if any (nil until waitable.join)
	cancellationRequested bool         // set by subtask.cancel before it invokes onCancel
	// guestCallee says the callee is a guest lift of this store (liftAsAsyncImpl), whose progress a deadlock scan
	// reads from the callee's own records; any other unresolved subtask is host work to it (ADR 0178's G3).
	guestCallee bool
	// clockWait says the callee is one of the host's two clock waits, set by the walk's lower before the subtask is
	// shared (#1815). Only a wait's timer resolves it RETURNED (hostwait.go), so its RETURNED event is a timer's.
	clockWait bool
	// storeChain is the chain a cross-component callee's result store runs on: its last segment's, whose
	// reader the fence admits as a writer (F1). nil for any other store. Written and read on the callee's
	// goroutine, before and inside `onResolve`.
	storeChain *runChain
	onCancel   func() // the impl's request_cancellation, captured at lower (async_lower.go)
	// cancelTransfer returns the callee's #726 hand-back after onCancel has run, or nil when there is none:
	// a host impl, or a callee executing when the request landed. Set by the cross-component adapter
	// before the lower returns, and read only after onCancel.
	cancelTransfer func() *cancelTransfer
	// cancelChain is the run chain of the `subtask.cancel` now requesting this subtask's cancellation, which a
	// callee the request resumes runs its TASK_CANCELLED entry on (ADR 0181). Written by subtaskCancel before
	// onCancel and read by the cross-component adapter's onCancel, under asyncHandles.mu; nil without Threads.
	cancelChain *runChain
	// resolveWake is closed by `onResolve` when this subtask resolves, so a **sync** `subtask.cancel`
	// can wait for the resolution the model makes it wait for (grave #892, `definitions.py` def:canon_subtask_cancel:"thread.wait_until(subtask.resolved)":
	// `thread.wait_until(subtask.resolved)`).
	//
	// # Why the subtask needs its own channel rather than the set's
	//
	// The waitable set's `wake` is the obvious candidate and is unavailable here by construction:
	// `subtask.cancel` **traps** if the subtask is joined to a set (def:canon_subtask_cancel:"trap_if(subtask.in_waitable_set())", and the trap is already
	// implemented), so on this path there is no set to signal through. A subtask being cancelled is
	// exactly a subtask with no set.
	//
	// Closed rather than sent on, and nil-once-closed, for `liftTask.cancelWake`'s reasons: a close is
	// seen by every waiter and cannot be missed by one that arrives late, and nilling it stops a
	// re-select from spinning on an already-closed channel.
	resolveWake chan struct{}
	// words are the caller's flat parameters, set by the async lower before the impl runs. A cross-component callee
	// crosses them in the lower and starts at its admission (ADR 0182), so it reads them here rather than from
	// onStart, which is the move to STARTED. Read-only after the lower sets them.
	words []interp.Value
	// lateStart says the callee had to wait to enter, so its start comes after the lower returned (ADR 0182): the lower
	// answers STARTING, and the start leaves a STARTED event pending. Written at the wait, before the first segment
	// ends, so the lower always reads it; guarded by asyncHandles.mu.
	lateStart bool
	// startOwed says a late start has happened and its STARTED event is not yet published: the callee's segment that
	// made it is still running (publishStartLocked). Guarded by asyncHandles.mu.
	startOwed bool
	// progressed says a late start's STARTED event is pending: the model's `maybe_on_progress` after the lower
	// returned (def:canon_lower.on_start:"maybe_on_progress()"). Its event reads the state when it is taken, so a
	// resolution before the take replaces it. Guarded by asyncHandles.mu.
	progressed bool
	// lends are a cross-component call's lends of the caller's handles (ADR 0198), nil when it lent none. They end
	// where the resolution is delivered (deliverLocked), as the model's def:Subtask.deliver_resolve ends them.
	// Guarded by asyncHandles.mu.
	lends *crossLends
}

// deliverLocked marks the subtask's resolution delivered, and ends the call's lends of the caller's handles
// (def:Subtask.deliver_resolve:"h.num_lends -= 1", ADR 0198). Every point at which the model delivers a resolution
// calls it: the async lower's inline RETURNED answer, the subtask's event (pendingEventLocked), subtask.cancel's
// resolved arms, and a sync lower's return after its wait. The release takes the caller's hostResources.mu, a leaf
// lock, under asyncHandles.mu. Caller holds asyncHandles.mu.
//
// **The lends end here, at the delivery, and not at the resolution**, which is the pin's point and not wasmtime 49.0.3's:
// TestAnAsyncCallsLendEndsWhereItsResolutionIsDelivered's `undelivered` row drops the lender's own between the two, and
// the pin traps where wasmtime admits it (ADR 0198's choice f).
func (st *subtask) deliverLocked() {
	st.delivered = true
	st.lends.release()
	st.lends = nil
}

// startLocked moves the subtask to STARTED, the model's `on_start` (def:canon_lower.on_start:"subtask.state =
// Subtask.State.STARTED"). A late start owes a STARTED event, which publishStartLocked publishes when the segment that
// made the start ends (ADR 0182). Caller holds asyncHandles.mu.
func (st *subtask) startLocked() {
	st.state = subtaskStarted
	if st.lateStart {
		st.startOwed = true
	}
}

// publishStartLocked publishes a late start's STARTED event, unless the callee resolved first: the event its caller
// takes then reads RETURNED (ADR 0182). It runs where the callee's implicit Thread releases its reader of the caller's
// fence (`fenceRelease`), the end of the segment the start was made in. **Not at the start itself**: the caller's
// wait takes an event outside its run slot, so a STARTED event published mid-segment could be taken before a callee
// that returns in the same segment resolves, a reading the reference cannot make, since its caller runs only between
// its callees' segments (def:Task.enter_implicit_thread, and the scheduler that resumes one thread at a time). Caller
// holds asyncHandles.mu.
//
// NEUTER, run: publish nothing, and TestACalleeThatWaitsToEnterStartsWhenItEnters' progress row does not return
// within its bound: its caller waits on a subtask that started and then parked, with nothing to wake it. Publish at
// the start instead, and under -race, in 20 runs, its starting row reads 16 in 19 (the event taken at STARTED, before
// the result store) and its progress row 3856 in 18 (the cancel answering BLOCKED, before the callee reached its WAIT
// arm). The plain run passes 20 of 20, so `make race` is the gate that sees it.
func (st *subtask) publishStartLocked() {
	if !st.startOwed {
		return
	}
	st.startOwed = false
	if st.resolved {
		return
	}
	st.progressed = true
	if st.set != nil {
		st.set.signalLocked(st)
	}
}

// answerStateLocked is the state the async lower answers: STARTING for a callee that had to wait to enter, so the
// lower answers the same whether its start landed before or after the lower registered the subtask (ADR 0182). The
// guest learns of the start through its event. Caller holds asyncHandles.mu.
func (st *subtask) answerStateLocked() subtaskState {
	if st.lateStart {
		return subtaskStarting
	}
	return st.state
}

// asyncHandles is a component instance's async handle table — subtasks and waitable-sets in one index
// space, index 0 a reserved nil sentinel so the first add returns 1 (matching the reference model's Table
// and the oracle's `subtaski=1`). The mutex guards the whole table AND the subtask/waitable-set state it
// holds: resolution runs on the impl's goroutine while a sibling agent is parked in waitable-set.wait, so
// the arming write and the parked read are synchronized here rather than per-object.
//
// **The mutex is the store's, shared by every instance of one composition** (ADR 0187, #1674). A stream or a future
// end moves between two instances' tables across a cross-component call, and its copy state is shared with its other
// end, which stays where it was minted: a copy driven from either side reads and writes both ends and wakes the other
// side's waitable set. One lock over every table is what lets that state stay the end's wherever its index lives. The
// tables stay per instance (`walkComponentIn`), so an index still names only its holder's entries.
type asyncHandles struct {
	mu      *sync.Mutex
	entries []any // entries[0] is the reserved nil sentinel; each is *subtask or *waitableSet
	// free is the indices removeLocked has freed, which addLocked reuses last-freed first, as def:Table.add pops
	// def:Table.remove's free list.
	free []uint32
	// lift is the CURRENT async (callback) lift task — the slot a built-in like `task.return` acts
	// through. Set on every entry to a callee or a callback and restored to the previous value on exit
	// (#871), so a built-in always acts on the task whose code is running.
	//
	// **It is nil while a task is parked**, which is correct: between a WAIT return and the next
	// re-entry, none of that task's code is running and there is nothing for a built-in to act on.
	//
	// This said "per agent" until #857's recon measured otherwise: `asyncHandles` is built at a single
	// call site (`walkComponent`), so one slot serves the whole instance. The prose claimed something
	// NARROWER than the code enforced, which would have told a reader two agents could each hold a lift.
	// Per-agent is what #869 makes true, and it is the scope the Canonical ABI wants: several async-lifted
	// tasks may be in flight in one instance at once, each built-in acting on the task calling it. **In
	// flight, not executing in parallel:** one task executes at a time, and they interleave only at
	// suspension points (ADR 0101's run slot, #975). This said "may run concurrently", which read as
	// parallel execution once #975 showed the sync path really did execute in parallel.
	//
	// **Still one task executes at a time in a free instance; its spawned agents are not tasks** (#1336, ADR
	// 0130). They execute in parallel with the task that holds the slot, and never read or write this field:
	// each finds its task through its own record (`callerTask`). Only slot holders write it.
	lift *liftTask

	// liftsInFlight counts the lift tasks this instance hosts — **a count, not a flag** (#869).
	//
	// # Why a count, and why it is not the thing that bounds entry
	//
	// It was a bool until #869, asserting at most one lift per instance. The Canonical ABI allows several
	// async-lifted tasks to be in flight in one instance concurrently, which is what #771 exists to
	// unlock, so the bound moved: **several may be in flight, one may be entered.** The count is kept so
	// teardown is symmetric and so a leak is visible, not to refuse anything.
	//
	// It was a bool and `lift != nil` before that (#871 split them), and the lesson repeats one level up:
	// each time a new state becomes expressible, a field that meant two things has to give one of them up.
	// Here "in flight" and "entered" come apart, exactly as "exists" and "running" did at the first park.
	liftsInFlight int

	// entrySem is a capacity-1 semaphore serializing async-lift ENTRIES — one guest execution at a time
	// in this instance, which is what makes the single `lift` slot provably the entered task's. See
	// enterTask for why entries wait rather than refuse.
	entrySem chan struct{}
	// entryHolder is the task holding entrySem, named under mu as it is admitted and cleared before it releases the
	// semaphore. A deadlock scan reads a task waiting to enter as at rest only behind a holder other than itself
	// (atRest, ADR 0182): a full semaphore with no holder named is an entry about to be taken or about to be free.
	entryHolder *liftTask
	// entrySync is the implicit Thread of an async-typed sync lift holding entrySem (ADR 0184), named under mu once the
	// Thread is in the table and cleared before the release, as entryHolder is for a callback task. syncEntering counts
	// the async-typed sync lifts waiting for entrySem, which have no Thread record until they are admitted, and
	// syncEnteringEmbedders those of them that are an embedder's call, which the scan counts with its records' embedders.
	entrySync             *cmThread
	syncEntering          int
	syncEnteringEmbedders int

	// lock is the store lockdown (lockdown.go, #1040), which this instance's waits select on so a task
	// parked when another call traps ends at that suspension point.
	lock *storeLock

	// runSlot is a capacity-1 semaphore held by whichever agent is EXECUTING this instance's guest code —
	// the reference's one-thread-at-a-time (ADR 0101, #975). It is not `entrySem`: that is
	// `exclusive_thread`, backpressure an async-callback task holds across its whole callee including its
	// waits, while this is released at every suspension point so another task can run. Taken after
	// `entrySem` where both are taken, never before. See runslot.go.
	runSlot chan struct{}
	// runChain is the CALL CHAIN holding runSlot, nil when none does, and runDepth how many entries of
	// that chain are inside it. Guarded by mu. A chain is the reference's thread seen as a call stack: a
	// nested synchronous call on the same chain — parent → child → parent through a lift the parent
	// passed its child — re-enters the slot rather than waiting for it. Keyed by agent index until #984:
	// that keying self-deadlocked exactly that chain, which #976 had introduced (runslot.go).
	runChain *runChain
	runDepth int
	// schedHolds reports that the run slot is held by the component-model scheduler, between Threads: set
	// by a Thread handing the slot over, or by the scheduler's own acquire, and cleared when it gives the
	// slot to a Thread or frees it. Guarded by mu. ADR 0101's Option A: the handoff carries the slot.
	schedHolds bool
	// kickPending reports that judgeKick has asked the scheduler to judge a blocked sync task again and no scheduler
	// has yet taken the run slot to do it. Set by judgeKick before its tick, and cleared by acquireAndRun as it takes
	// the slot. Guarded by mu. While it is set the instance is not at rest (ADR 0178), because the judgement it asks for
	// is the sync tail's and its answer is a trap, not a deadlock (#1765).
	kickPending bool
	// segChain is the chain a switch made in a task's first segment has started and that has not yet ended (ADR
	// 0185), nil when there is none. Guarded by mu. There is at most one, since the chain holds the run slot from its
	// switch to its end.
	segChain *segChain
	// threads is this instance's Thread table, so a suspension point can find its caller's chain.
	threads *threadTable
	// window is the run slot's holder's in-host window (`hostWindow`): its depth inside host code, and the
	// result stores queued meanwhile. Guarded by mu. ADR 0101's result-store amendment.
	//
	// **Per instance, not per subtask, and a measurement put it here.** The first draft flagged the
	// subtask whose impl was running. `TestASiblingWaitsForABlockingImportAndDoesNotTrap`'s impl for task B
	// resolves task A's subtask from inside B's own impl call, and A's flag was clear, so A's store waited
	// for the slot B's goroutine held. Three liftpark tests deadlocked that way.
	//
	// **Per instance for the slot's holders, and per agent for a spawned agent of a free instance** (#1336,
	// ADR 0130): such an agent holds no slot, so it opens a window of its own (`cmThread.window`).
	window hostWindow
	// agentsRunFree says this instance's spawned agents execute outside the run slot, as threads of their
	// spawner's task (#1336, ADR 0130, on Scott's ruling 1 on #1332): its walk admitted a shared canonical
	// memory, which `gate:cm-shared-memory` must be on to do, and named no unshared one. Written by the walk
	// (`walker.noteCanonMemory`) before the instance can run, and read only after. False keeps ADR 0101
	// exactly, which is every instance whose canonical memory is unshared.
	agentsRunFree bool
	// canonMemories counts the walk's canonical memory options, shared and unshared, from which
	// agentsRunFree is derived. Written by the walk alone.
	canonMemories struct{ shared, unshared int }
	// starting is set while the walk instantiates one of this instance's core modules, so a wait made then with no
	// Thread is a start function's, which the sync tail judges (startWaitTrap). Written by the walk alone.
	starting atomic.Bool
	// fence orders this instance's guest execution against its cross-component callees' segments (ADR
	// 0095's amendment, F1; fence.go). Guarded by mu.
	fence fence

	// cancellable holds every lift task this instance currently hosts, which is what a cancellation
	// request is aimed at (ADR 0094). It is a SET and not the `lift` slot, because those answer
	// different questions: `lift` is the *entered* task, and it is **nil while a task is parked** —
	// which is precisely when a host cancellation is interesting. Cancelling only the entered task
	// would be able to cancel a task that is running and unable to cancel one that is waiting, the exact
	// inverse of what the capability is for.
	//
	// Keyed by pointer because a lift task has no index: it is not in the handle table. Added where
	// `liftsInFlight` is incremented and removed in the same deferred teardown, so the set and the count
	// have one lifetime and a leak in either is visible as a disagreement between them.
	cancellable map[*liftTask]struct{}

	// hostWaits is this instance's pending host work: every `wait-for` and `wait-until` timer started and not
	// yet fired, cancelled or stopped (hostwait.go, ADR 0121). Per instance and not per Host, because one Host
	// serves many instances and only this one's Close may stop them. Guarded by mu.
	hostWaits map[*hostWait]struct{}
	// hostWaitsStopped is set by Close's stop (stopHostWaits), after which no wait starts or resolves. Guarded
	// by mu.
	hostWaitsStopped bool
	// hostWaitsFiring counts timer callbacks past their claim, so Close can wait out one already resolving.
	// Added to under mu, and only while hostWaitsStopped is false, so no Add follows Close's Wait.
	hostWaitsFiring sync.WaitGroup
	// hostWaitsResolving is the same count as a number the park bound can read under mu: a callback past its
	// claim has left the registry and not yet resolved its subtask, and is still a waker. Guarded by mu.
	hostWaitsResolving int
	// timersFired counts the host waits whose timer resolved its subtask (`hostWait.fire`). timerEventsByWait and
	// timerEventsByPoll count those subtasks' events as `waitable-set.wait` and `waitable-set.poll` delivered them.
	// They are §3 SP-3's witness counts (#1815): a timer's wake reaches the guest as an event on a set, written only
	// where the guest asked for it.
	timersFired, timerEventsByWait, timerEventsByPoll atomic.Uint64
	// bytesCopiedOffAgent counts the stream bytes a host producer's delivery wrote into a pending read's guest buffer
	// from its own goroutine, not the reading agent's (hostproducer.go's copyIntoLocked). waitResumes counts the
	// `waitable-set.wait`s that returned an event to their agent. They are §4's witness counts (#1816): B-MM-1's
	// payload crosses to the agent only through the delivery's edge, and B-MM-3's resumes are where no engine lock
	// may be held.
	bytesCopiedOffAgent, waitResumes atomic.Uint64
	// waitSuspends counts the `waitable-set.wait`s whose agent suspended, and waitSuspendsOvertaken the part during
	// which another agent of the instance finished a host call (`CanonCaller.HostCallsEnded` rose). syncLowerBlocks
	// counts the blocking sync-lowered calls whose agent blocked for the resolution (`awaitSyncLower`). They are §5's
	// witness counts (#1817): H-4's suspension, under H-1's guarantee, leaves its siblings running, and a Go
	// program's blocking sync lowers are how many H-1's own case had.
	waitSuspends, waitSuspendsOvertaken, syncLowerBlocks atomic.Uint64
	// pollEvents counts the `waitable-set.poll`s that returned an event. longestDrain is the most events one agent took
	// from one set by consecutive polls, with no NONE and no wait of its own between them (`waitableSet.drainRun`).
	// crossAgentWakes counts the `waitable-set.wait`s that parked and then took an event another agent's `stream.write`
	// had made ready (`event.readiedBy`). eventsTakenOffArmer counts the events, by wait or by poll, of a stream copy
	// another agent had started (`event.armedBy`). They are §6's witness counts (#1818): R-1's batch and its
	// cross-agent wake, R-4's table shared by an instance's agents, and R-5's two pull calls.
	pollEvents, longestDrain, crossAgentWakes, eventsTakenOffArmer atomic.Uint64

	// producerReads counts this instance's host stream producers' reads that have started and whose delivery
	// has not yet been applied or discarded (hostproducer.go, ADR 0122). Each is a waker for any park in the
	// instance, as a pending host wait is. Guarded by mu.
	producerReads int
	// producersStopped is set by Close's stop (stopProducers), after which no producer read starts and no
	// delivery stores anything. A goroutine still blocked in its Read is abandoned, never waited on. Guarded by
	// mu.
	producersStopped bool
	// producerStop is closed by that stop, so a delivery waiting for the run slot gives up rather than storing
	// into a closed instance. Made with the table.
	//
	// **It is the instance's stop for every wait for the run slot that would run guest code, not only a
	// producer's** (ADR 0139, #1398): acquireRunFor selects on it, so a callback entry and a sync call waiting for
	// the slot end at Close too. A result store's wait does not, because the store is what wakes a stackless park.
	// The name is a producer's because that was its first waiter.
	producerStop chan struct{}

	// sockPending counts this instance's socket work whose result has not yet been stored (hostsock.go, ADR
	// 0123): a dial, a send's Write in flight, a send's finish after its writer dropped. Each is a waker, as a
	// producer's read is. Guarded by mu.
	sockPending int
	// filePending is the same count for a write-via-stream's file write (hostfs.go, ADR 0133): a write in flight, or
	// the finish after the guest's writer dropped. Guarded by mu.
	filePending int
	// httpPending is the same count for wasi:http (hosthttpsend.go, ADR 0135): a send whose round trip has not resolved,
	// and a request body's re-arm or release on its way to the run slot. Guarded by mu.
	httpPending int
	// serveOpen is set while a served instance can take another task (ADR 0148): in service, below its server's
	// ceiling, not retired, and its server not closed. The next request may be what a park in it waits for, so it is a
	// waker (hostWaitPendingLocked). The pool stores it under HTTPServer.mu, a leaf, so it is atomic rather than
	// guarded by mu. It is never set at the default ceiling of one, where an instance in service is at its ceiling.
	serveOpen atomic.Bool
	// serveAwake is how many of a served instance's tasks are out of a park (ADR 0148): admitted and not yet parked,
	// running, or awaiting the run slot. It is the pool's count (servedInstance.awake points here), moved by the tasks'
	// own loops, and a waker too: a task of the instance that can still run may be what a park in it waits for, as a
	// second task admitted at the ceiling is until it writes its first's wake. A parked task is not in its own count,
	// so at the default ceiling of one it reads zero at every park's bound.
	serveAwake atomic.Int32
	// hostIO is the condition a send's writer goroutine waits on for bytes, over mu, made by the first send.
	// stopProducers broadcasts it, so a waiting writer sees the stop.
	hostIO *sync.Cond

	// syncLowerCalls is this instance's pending blocking sync lowers of an async host import (async_synclower.go,
	// ADR 0126), each from its impl's start to the lower's return. Each is a waker, since its return resumes a
	// Thread of the instance, and Close's stop wakes each one's waiter. Guarded by mu.
	syncLowerCalls map[*syncLowerCall]struct{}
}

// holdLends records a cross-component call's lends on its subtask (ADR 0198), for deliverLocked to end. A nil
// crossLends records nothing.
func (h *asyncHandles) holdLends(st *subtask, l *crossLends) {
	if l == nil {
		return
	}
	h.mu.Lock()
	st.lends = l
	h.mu.Unlock()
}

// requestCancelAll requests cancellation of every lift task this instance currently hosts, and is the
// internal trigger ADR 0094 builds the mechanism behind.
//
// # Why this is unexported, and what it implements
//
// The model's host entry point is a per-call `OnCancel` handed back by the lift — `Store.invoke` returns
// it (def:Store.invoke). **Burroughs cannot copy that shape**: `Invoke` blocks until the task resolves, so a
// trigger it returned would arrive when there is nothing left to cancel. Go's inward form is a
// `context.Context` passed in.
//
// **That surface is DECIDED, not open**: ADR 0085 amendment 1, stamped by Scott on 2026-10-02, sets
// `Component.Call(ctx, name, args...)` and makes cancelling the context cancel the in-flight task. This
// comment said it was *"#880's subject and public API surface, so it is Scott's and not this slice's"* —
// which escalated a settled question, because I checked the model and the engine and not the project's
// own decision record. **Decided and unimplemented is a different state from undecided**, and this
// trigger is the mechanism that decision's implementation drives rather than a stand-in for a missing
// one. It lands with [ADR 0085]'s surface, amendment 1's own slice 3, now [#858].
//
// # Why "all" rather than one
//
// A lift task has no embedder-facing identity **yet** — `Component.Call(ctx, …)` gives each call its own
// context, so the per-call subject arrives with the surface. Until then the trigger takes the only
// subject available: the instance. A per-call trigger is then a narrowing of this, not a rewrite.
//
// [ADR 0085]: ../../docs/decisions/0085-the-public-component-api-surface-a-new-component-value-type-resource-handles-first-class-and-wit-typed-constructors.md
// [#858]: https://github.com/scttfrdmn/burroughs/issues/858
//
// Returns the first refusal, so a request against an instance with nothing running is observable rather
// than silently successful — see ErrCancelNotRunning for why that is a refusal and not a no-op.
func (h *asyncHandles) requestCancelAll() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.requestCancelAllLocked()
}

// requestCancelAllLocked is requestCancelAll with h.mu held by the caller.
func (h *asyncHandles) requestCancelAllLocked() error {
	if len(h.cancellable) == 0 {
		return fmt.Errorf("%w: this instance hosts no lift task", ErrCancelNotRunning)
	}
	var first error
	for t := range h.cancellable {
		if err := t.requestCancelLocked(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// enterTask makes t the current lift task and returns the previous one, which the caller MUST restore.
// Paired with leaveTask around every entry to a callee or a callback (#871).
//
// A built-in must act on the task whose code is running, and in the stackless model that changes several
// times within one `invokeAsyncLiftWith`. The pair is two methods rather than one deferred closure because
// the loop restores at points that are not function exits.
//
// # Entries SERIALIZE on a semaphore; they are not refused (#869)
//
// Measured (`TestConcurrentHostCallsShareOneThreadID`): every `Instance.Invoke` runs on `&in.host`, one
// engine thread per instance, so **two concurrent host callers present the same `Thread()`**. That ruled
// out the per-agent map #869 was registered to build — it would have collapsed two tasks into one entry
// and crossed their results.
//
// **A first attempt refused an occupied slot, and running it showed why that is wrong.** With one engine
// thread, two concurrent callers *necessarily* contend: the first is inside `inst.Invoke` with the guest
// running, and the second arrives while that entry is live. Refusing there turned the concurrency this
// slice exists to permit into a trap — the acceptance arm came back with one caller trapped and the other
// parked alone, arrivals=1, so the rendezvous could never close. Contention is the normal state, not the
// defect.
//
// So an entry **waits** for the slot, unconditionally and with no bound. The semaphore is held across the
// whole entry — set the slot, invoke, clear, release — and it is released around the **park**, which is
// the model's own `wait_from_callback` (def:WaitableSet.wait_from_callback, where readiness requires `exclusive_thread is None`)
// and what makes two tasks able to interleave at all.
//
// # It is held across a blocking host call too, and that is a GUEST-INVARIANT guarantee
//
// An earlier version released it for the duration of a §5 excursion, on the ground that the engine thread
// is free there so a sibling may as well run. **Reverted** (chair's review of #882): the model holds
// `exclusive_thread` across a callback-lifted task's whole entry (`needs_exclusive`, def:Task.needs_exclusive; taken in
// `enter_implicit_thread`, def:Task.enter_implicit_thread:"self.inst.exclusive_thread = self.implicit_thread";
// released only in `exit_implicit_thread` or around the park), and
// that is not merely a scheduling choice — **it is the guarantee that no other task's guest code runs in
// the instance while this task's guest frame is live.**
//
// A correct guest may depend on it. A Rust guest holding a `RefCell` borrow, or its executor's state,
// across a blocking import must not have another task's callback run in between. Releasing during the
// excursion permits exactly that, so a correct guest could panic here while running fine against the
// reference. The committed guests do not exercise it, which is why no witness caught it.
//
// # Why there is no bound, and what replaces the one there was
//
// The bound existed to catch a lift re-entering itself, which a plain semaphore would deadlock on rather
// than trap. **That case is unreachable**, searched rather than assumed: `CanonCaller`'s only guest-entry
// method is the depth-budgeted `Realloc` — no `Invoke`, no instance accessor, which is §5 H-2's
// "enforced by absence" — and no host impl in this engine captures an `*Instantiated` or
// `*interp.Instance`, so nothing can call back into `invokeAsyncLiftWith`. A bound whose only subject
// cannot occur is a mechanism with no consumer, and it cost a false trap: ordinary contention expired it
// and the message blamed self-re-entry.
//
// So contention waits, as the model's backpressure does (def:Task.enter_implicit_thread:"if self.ft.async_:": no trap, no bound). The wait
// terminates because it is bounded by the holder's own progress, and the holder's park is bounded. The
// one case it does not cover is a holder blocked forever in a host import — which is the limitation
// `interp` already documents for H-3 (*"a source that never returns holds Close until it does"*), so this
// inherits a property the engine has rather than adding one. [#880] is where the call's context ends both.
//
// [#880]: https://github.com/scttfrdmn/burroughs/issues/880
// The entry wait honours the call's context (#880, #858), which is the second of the two places a lift
// task can wait. A task queued behind a sibling's entry was previously unresponsive to cancellation for
// as long as the sibling held the slot; now a cancelled context ends the wait.
//
// **It returns `ok == false` rather than an error**, because a refused entry is not a failure of this
// function and the caller already has the context that caused it: `enterAndInvoke` turns it into
// `ErrCancelled` at the one place that knows the call is being abandoned. Two return values rather than
// three keeps the `leaveTask` pairing visible — the caller releases only when `ok`.
func (h *asyncHandles) enterTask(t *liftTask) (prev *liftTask, ok bool) {
	// **The context may abort an entry only BEFORE the task has ever entered the guest**, and arriving
	// at that condition took two measured corrections.
	//
	// *First attempt*: refuse on `ctx.Done()` unconditionally. The call returned `ErrCancelled` in under
	// a millisecond with **no receipt** — the entry the lift loop needs in order to hand the guest
	// `TASK_CANCELLED` was itself refused, so the cancellation was delivered to nobody.
	//
	// *Second attempt*: refuse unless the task was already PENDING_CANCEL or CANCEL_DELIVERED. That
	// fixed the delivery and left the yielding guest broken in the same way, invisibly: every YIELD
	// re-entry was refused before any cancellation had been *requested*, so the call ended with
	// `ErrCancelled` from `enterAndInvoke` and the guest's own path never ran. It surfaced because the
	// **top-of-loop check's neuter stopped failing its witness** — *a witness that passes under its own
	// neuter is passing for another reason.*
	//
	// The rule that holds: **the cancellation is delivered through an entry**, so an entry may only be
	// aborted when there is nothing to deliver to. Before the first entry no guest code has run, so
	// there are no destructors to skip; after it, every entry must proceed and the top-of-loop check is
	// what ends the task.
	//
	// The cost, stated: a task queued behind a sibling's *re-entry* waits for that sibling regardless of
	// its own context. That is not a gap this flag papers over — it is inherent, because delivering a
	// cancellation needs the slot too.
	//
	// **The entry is marked as this task's take before the take** (grave #1787). #1759's refusal (`switchTarget`) reads
	// the hold as free or this task's own, under `h.mu`, and the holder is named only at admission, below. The take is a
	// channel operation, which B-MM-3 keeps out of the lock, so a span remains in which the semaphore is full and no
	// holder is named. A callback task at its YIELD arm re-enters through this take at once, so a promote read in that
	// span found the target's own re-entry held by no one, took the plain yield, and trapped
	// (async/during-sync-scheduling-candidates:237, 1 run in 200 under -race locally, 4 in 800 on janus). The mark,
	// `entryTaking`, lets the refusal read that span as the target's. It is cleared at admission or refusal, so it
	// covers an entry that waits too (#1791).
	h.mu.Lock()
	everEntered := t.everEntered
	t.entryTaking = true
	h.mu.Unlock()

	var ctxDone <-chan struct{}
	if !everEntered {
		ctxDone = t.context().Done()
	}
	select {
	case h.entrySem <- struct{}{}:
		if hook := afterEntryTake.Load(); hook != nil {
			(*hook)()
		}
	default:
		// **A callee that has not started starts late** (ADR 0182): the reference's `enter_implicit_thread` waits here,
		// before `task.start()` calls the lower's `on_start`. Marked before the first segment ends, so the lower that end
		// releases answers STARTING.
		//
		// NEUTER, run: skip the mark, and TestACalleeThatWaitsToEnterStartsWhenItEnters' progress row does not return
		// within its bound, its caller waiting for a STARTED event no start owes. Its starting row and the lane's
		// reentrance:346 still pass, because the lower reads the state before the wait ends. The mark makes that answer
		// hold whichever lands first (answerStateLocked).
		if t.start != nil && t.lateStart != nil {
			t.lateStart()
		}
		// ADR 0178's entry mark: a task waiting here is at rest while the entry's holder is, since only the holder's
		// leaving admits it (switch-to-ready-callback.wast:359, where the holder is suspended). Made before the first
		// segment ends, so a canceller that end releases finds the task waiting to enter (ADR 0182).
		//
		// NEUTER, run: drop the mark, or the ask after it, and switch-to-ready-callback:359 and :367 hang to the lane's
		// bound.
		h.mu.Lock()
		t.entering = true
		// **The entry after a wait takes a fresh chain** (#1720). The wait ends the first segment below, so the entry is a
		// later segment (F1), and its reader of the caller's fence must not be on the caller's own chain: F1 admits a
		// writer whose chain is an in-flight segment's (writerAdmittedLocked), so the caller would resume in the middle
		// of this entry's segment, which the reference never does. Only this task's goroutine reads firstChain
		// (takeFirstChain), after this returns.
		//
		// NEUTER, run: keep the caller's chain, and TestALateEntryRunsOnAFreshChain's held early-wake rows read 240 where
		// wasmtime reads 800, 6 of 6: the caller's cancel answers BLOCKED inside the entry's segment.
		t.firstChain = nil
		var cancelled <-chan struct{}
		if !everEntered {
			cancelled = t.cancelWake // nil once a request has closed it, which the state then says
		}
		pending := !everEntered && t.state == liftPendingCancel
		h.mu.Unlock()
		// **An entry that must wait ends the first segment** (ADR 0095's amendment, F0). The reference's
		// `enter_implicit_thread` waits under backpressure, which is a `block()`, so control returns to the
		// caller's lower there. A cross-component caller waiting in F0 is released now, not when this entry
		// is admitted.
		t.endFirstSegment()
		h.askDeadlock()
		if !pending {
			select {
			case h.entrySem <- struct{}{}:
			case <-ctxDone:
				h.mu.Lock()
				t.entering = false
				t.entryTaking = false
				h.mu.Unlock()
				// Never acquired the slot, so there is nothing to release and `leaveTask` must not run.
				return nil, false
			case <-cancelled:
				pending = true
			}
		}
		h.mu.Lock()
		t.entering = false
		// **A cancel ends a wait to enter** (ADR 0182). The reference's INITIAL arm resumes the waiting callee
		// (def:Task.request_cancellation:"if self.state == Task.State.INITIAL:"), which delivers the cancel and cancels
		// before it starts, so its subtask resolves CANCELLED_BEFORE_STARTED. The task never enters, and the adapter
		// resolves the parent's subtask with nothing, which `onResolve`'s cancel arm reads as not started.
		//
		// NEUTER, run: drop this arm and the wake that leads to it, and neither of TestACalleeThatWaitsToEnterStartsWhenItEnters'
		// cancel rows returns within its bound. Each cancel waits on a callee waiting to enter behind `blocked`, which waits
		// for the `stop` the canceller calls only after its cancel returns: the async cancel for the hand-back
		// `cancelTransfer.resumes` promised it, the sync one for the resolution.
		if pending && t.deliverPendingCancelLocked() {
			t.cancelledBeforeEntry = true
			t.entryTaking = false
			h.mu.Unlock()
			return nil, false // never acquired the slot, as above
		}
		h.mu.Unlock()
		if pending {
			h.entrySem <- struct{}{} // unreachable: only a request closes cancelWake, and nothing else delivers before an entry
		}
	}
	h.mu.Lock()
	prev = h.lift
	h.lift = t
	h.entryHolder = t
	t.entryTaking = false // named now, so the refusal reads the holder (#1787)
	// The entry leaves the arm (ADR 0181). No witness reaches this clear: while an entry is in progress h.lift names
	// it, so `cancelTransfer.resumes` already reads false through its entry-holder test.
	t.atArm = false
	t.markEntered() // from here on, a cancelled context must not abort this task's entries
	h.mu.Unlock()
	// **A cross-component callee starts when it is admitted** (ADR 0182), the reference's `task.start()` after
	// `enter_implicit_thread`. An entry that did not wait is admitted inside the first segment, so its caller's lower
	// reads STARTED. A late start's event waits for the end of the segment it is made in (publishStartLocked).
	if s := t.start; s != nil {
		t.start = nil
		s()
	}
	return prev, true
}

// entryRefusal is the error for an entry `enterTask` refused: a cancel that ended the wait (ADR 0182), or the call's
// context.
func entryRefusal(t *liftTask) error {
	if t.cancelledBeforeEntry {
		return fmt.Errorf("%w: cancelled while waiting to enter its instance, before it started", ErrCancelled)
	}
	return fmt.Errorf("%w: the call's context ended while waiting for this instance's execution slot", ErrCancelled)
}

// leaveTask restores the current lift task to prev — the value enterTask returned — and releases the
// entry semaphore, admitting whichever caller is waiting.
//
// Called only on the paths where enterTask SUCCEEDED: `enterAndInvoke` returns early without deferring
// this when the entry was refused, so the release is never unpaired.
func (h *asyncHandles) leaveTask(prev *liftTask) {
	h.mu.Lock()
	h.lift = prev
	h.entryHolder = nil
	h.mu.Unlock()
	<-h.entrySem
}

// enterExclusive takes entrySem for an async-typed sync lift's entry (ADR 0184). It is the reference's
// `enter_implicit_thread`: `needs_exclusive()` is true for a sync lift (def:Task.needs_exclusive), so the entry waits
// while another holds `exclusive_thread` and then takes it, for an async-typed function only
// (def:Task.enter_implicit_thread). seg is the first-segment record of the async lower that started the call, or nil.
//
// It returns an error, holding nothing, when the wait ended first: at abort (the call's context), or at a cancel the
// lower's `onCancel` delivered (`cancelWaitingEntry`). The holder is named by `holdExclusive`, once its Thread is in
// the table.
//
// **Close ends the wait by ending the holder**, whose exit releases the hold (`leaveExclusive`), and the admitted entry
// then finds Close's stop at the run slot (ADR 0139). So the wait selects on no stop of its own. A scratch build that
// also took Close's stop here read the same in TestCloseEndsAnEntryWaitingForTheExclusiveHold with it and without it.
func (h *asyncHandles) enterExclusive(seg *liftTask, embedder bool, abort <-chan struct{}) error {
	// A free hold is taken before any end is asked about, as a free run slot is (takeRunSlot).
	select {
	case h.entrySem <- struct{}{}:
		return nil
	default:
	}
	// **An entry that must wait ends its first segment, and starts late** (ADR 0182's rule, on ADR 0183's record). The
	// reference's wait is a `block()`, so control returns to the caller's lower there, which answers STARTING. The
	// late mark is made first, so the lower that the end releases reads it. The waiter is counted for the deadlock scan
	// (atRest) before the end, so a scan the lower's caller asks for sees it.
	//
	// NEUTER, run: skip the end, and the witness's resumed, after and cancelled rows do not return within their bound,
	// each lower waiting on a first segment the wait holds open.
	var cancelled <-chan struct{}
	h.mu.Lock()
	h.syncEntering++
	if embedder {
		h.syncEnteringEmbedders++
	}
	if seg != nil {
		seg.entering = true
		seg.cancelWake = make(chan struct{})
		cancelled = seg.cancelWake
	}
	h.mu.Unlock()
	if seg != nil {
		if seg.lateStart != nil {
			seg.lateStart()
		}
		seg.endFirstSegment()
	}
	h.askDeadlock()
	took, locked := false, false
	select {
	case h.entrySem <- struct{}{}:
		took = true
	case <-abort:
	case <-cancelled:
	case <-h.lock.wait():
		// Another call trapped and locked the store (#1040), or the scan judged this wait deadlocked (ADR 0178). The
		// entry has not begun, so it ends here with the lock's error, as a parked task's wait does.
		//
		// NEUTER, run: drop this case, and TestAnEmbeddersWaitToEnterIsJudgedADeadlock's call does not return within
		// its bound: the verdict locks the store, and the waiting call never reads it.
		locked = true
	}
	h.mu.Lock()
	h.syncEntering--
	if embedder {
		h.syncEnteringEmbedders--
	}
	cancel := false
	if seg != nil {
		seg.entering = false
		cancel = seg.cancelledBeforeEntry
	}
	h.mu.Unlock()
	switch {
	case cancel:
		// A cancel delivered as the hold was taken is honoured too: the canceller saw the entry waiting, and its sync
		// form waits for the resolution that says CANCELLED_BEFORE_STARTED (def:Task.request_cancellation's INITIAL arm).
		if took {
			<-h.entrySem
		}
		return fmt.Errorf("%w: cancelled while waiting to enter its instance, before it started", ErrCancelled)
	case took:
		return nil
	case locked:
		return h.lock.locked()
	}
	return fmt.Errorf("%w: the call's context ended while waiting to enter this instance, which another task holds",
		ErrCancelled)
}

// cancelWaitingEntry ends seg's wait to enter, if it is waiting (ADR 0184): the reference's request against a task
// still INITIAL resumes it, which cancels before it starts (def:Task.request_cancellation:"if self.state ==
// Task.State.INITIAL:"). An entry already admitted is not waiting, and its cancel does nothing, as before (ADR 0183).
//
// NEUTER, run: deliver nothing, and the witness's cancelled row does not return within its bound, the sync cancel
// waiting for a resolution the waiting entry never makes.
func (h *asyncHandles) cancelWaitingEntry(seg *liftTask) {
	h.mu.Lock()
	wake := seg.cancelWake
	deliver := seg.entering && !seg.cancelledBeforeEntry && wake != nil
	if deliver {
		seg.cancelledBeforeEntry = true
		seg.cancelWake = nil
	}
	h.mu.Unlock()
	if deliver {
		close(wake)
	}
}

// holdExclusive names rec, an async-typed sync lift's implicit Thread, as entrySem's holder (ADR 0184), once rec is in
// the Thread table. A deadlock scan reads a waiter as at rest only behind a named holder, whose record it can read.
func (h *asyncHandles) holdExclusive(rec *cmThread) {
	h.mu.Lock()
	h.entrySync = rec
	h.mu.Unlock()
}

// leaveExclusive is the holder's exit, the reference's `exit_implicit_thread` (def:Task.exit_implicit_thread): the
// name is cleared, `remove` takes the Thread out of the table, and entrySem is released, in that order. Removed before
// the release, so an entry it admits allocates its Thread after this one's is freed, as the reference's does.
func (h *asyncHandles) leaveExclusive(remove func()) {
	h.mu.Lock()
	h.entrySync = nil
	h.mu.Unlock()
	remove()
	<-h.entrySem
}

// pendingEventLocked delivers a resolved subtask's (SUBTASK, subtaski, state) event once, mirroring the
// model's subtask_event closure (def:canon_lower) — the event carries the subtask's live index and state.
// subtask satisfies the waitable interface (async_waitset.go). The caller holds asyncHandles.mu.
//
// A late start's STARTED event is taken the same way, with the state at the take (ADR 0182): RETURNED, and the
// resolution delivered, if the callee resolved first.
func (st *subtask) pendingEventLocked() (event, bool) {
	if st.resolved && !st.delivered {
		st.deliverLocked()
		st.progressed = false
		return event{
			code: eventSubtask, p1: uint32(st.index), p2: uint32(st.state),
			timer: st.clockWait && st.state == subtaskReturned,
		}, true
	}
	if st.progressed {
		st.progressed = false
		return event{code: eventSubtask, p1: uint32(st.index), p2: uint32(st.state)}, true
	}
	return event{}, false
}

// resolveLocked moves this subtask to a terminal state and wakes everything that could be waiting on it:
// a waitable-set waiter through the set's channel, and a **sync `subtask.cancel`** through the subtask's
// own. Caller holds h.mu.
//
// # Why this is one method and not two call sites
//
// `onResolve` has two arms — the cancel arm picking CANCELLED_BEFORE_{STARTED,RETURNED}, and the result
// arm picking RETURNED — and both did the same three things inline. Adding the sync-cancel wake to both
// would have made two mirrored copies of one operation, which is **grave #885's shape**: the duplication
// is the defect and a missing case in one copy is its symptom. So the shared part moved here first and
// the arms keep only what differs between them, which is the state.
func (st *subtask) resolveLocked(state subtaskState) {
	st.state = state
	st.resolved = true
	if st.set != nil { // wake any agent parked on the set this subtask was joined to
		st.set.signalLocked(st) // and queued for the set's take (#1338, R-1's O(1) per event)
	}
	if st.resolveWake != nil { // wake a sync subtask.cancel waiting for exactly this (grave #892)
		close(st.resolveWake)
		st.resolveWake = nil
	}
}

// joinTo records the set this subtask belongs to, so onResolve can wake its waiters.
func (st *subtask) joinTo(s *waitableSet) { st.set = s }

// hasPendingEventLocked is pendingEventLocked's test without the take (#1005).
func (st *subtask) hasPendingEventLocked() bool {
	return (st.resolved && !st.delivered) || st.progressed
}

// currentSet reports the set this subtask is joined to, so `waitable.join` can remove it before re-joining.
func (st *subtask) currentSet() *waitableSet { return st.set }

func newAsyncHandles() *asyncHandles {
	return newAsyncHandlesUnder(new(sync.Mutex))
}

// newAsyncHandlesUnder is a table guarded by mu, which a nested instance takes from its composition's root (ADR 0187).
func newAsyncHandlesUnder(mu *sync.Mutex) *asyncHandles {
	return &asyncHandles{
		mu:             mu,
		entries:        []any{nil},
		entrySem:       make(chan struct{}, 1),
		runSlot:        make(chan struct{}, 1),
		cancellable:    make(map[*liftTask]struct{}),
		hostWaits:      make(map[*hostWait]struct{}),
		producerStop:   make(chan struct{}),
		syncLowerCalls: make(map[*syncLowerCall]struct{}),
	}
}

// addLocked registers v and returns its index (>= 1). The caller holds mu.
//
// Receiver renamed `t` -> `h` for consistency with every other method on this type (revive
// receiver-naming). It was the only `t`, and it passed lint until #871 added `enterTask`/`leaveTask`
// above it — which made `h` the established name and this the outlier.
//
// **A freed index is reused, the last freed first** (def:Table.add:"if self.free:", "i = self.free.pop()"). This
// appended always, until an end could move between two instances' tables (ADR 0187): the lane's
// async/cancel-stream.wast takes a second stream from another instance after dropping its first, and asserts it
// lands at index 1, the index the drop freed. wasmtime 49.0.3 reads it there.
//
// NEUTER, run: always append, and async/cancel-stream.wast:222 traps `unreachable` at its second stream's index.
func (h *asyncHandles) addLocked(v any) int {
	if n := len(h.free); n > 0 {
		i := h.free[n-1]
		h.free = h.free[:n-1]
		h.entries[i] = v
		return int(i)
	}
	h.entries = append(h.entries, v)
	return len(h.entries) - 1
}

// removeLocked clears the entry at index i, mirroring the model's `HandleTable.remove` (def:Table.remove), and frees
// the index for the next add. The caller holds mu.
//
// The slot is **nil'd in place and not spliced out**, because every live handle the guest holds is an index
// into this slice: removing an element would silently renumber every handle above it. The model's own
// `remove` does the same (`self.array[i] = None`) and keeps a free list, which addLocked reuses: a guest that
// names a handle after removing it names whatever the index holds next, as it does in the model.
func (h *asyncHandles) removeLocked(i uint32) {
	if i == 0 || int(i) >= len(h.entries) || h.entries[i] == nil {
		return
	}
	h.entries[i] = nil
	h.free = append(h.free, i)
}

// packSubtaskWait encodes `canon_lower`'s blocking return `[state | (subtaski<<4)]` (def:canon_lower:"return [subtask.state | (subtaski << 4)]"). The model
// asserts 0 <= state < 2^4 and 0 < subtaski < 2^28, so the two fields never overlap.
func packSubtaskWait(state subtaskState, subtaski int) int32 {
	return int32(uint32(state) | uint32(subtaski)<<4)
}

// subtaskCancel implements `canon subtask.cancel` (0x06, definitions.py:canon_subtask_cancel). It requests cancellation of a
// not-yet-resolved subtask and invokes the impl's cancel handler (the onCancel captured at lower, inert
// since 2a-i-B-1 until this increment). If the callee resolves during the cancel, the subtask reaches a
// CANCELLED state — CANCELLED_BEFORE_STARTED if it had not started, CANCELLED_BEFORE_RETURNED if it had —
// and the state is returned; otherwise BLOCKED.
//
// # The two forms are different functions, and treating them as one crashed guests (grave #892)
//
// This comment used to say: *"The model yields here (thread.yield_) to let the single-threaded callee run
// and observe the request; Burroughs has no yield — a callee runs on its own goroutine — so an unresolved
// cancel simply returns BLOCKED and the guest awaits the SUBTASK event, as it does for any unresolved
// subtask (a substrate mapping like per-caller context, ADR 0050, not a transliteration)."*
//
// **It described the model's ASYNC arm and applied it to both forms.** `canon_subtask_cancel(async_, i)`
// takes the flag, and def:canon_subtask_cancel branches on it: the sync form **waits**
// (`thread.wait_until(subtask.resolved)`) and only the async form may return BLOCKED (at the previous pin,
// 2bed77e, the async form also yielded once first; upstream #726 removed that). The
// substrate-mapping argument was sound for the arm it described and was never checked against the other,
// which existed in the bytes the whole time — `async?` was decoded and thrown away.
//
// The consequence was not cosmetic. `wit-bindgen`'s drop glue is **synchronous** (it runs in `Drop`,
// which cannot await), so it uses the sync form, never expects BLOCKED, and meets it in
// `in_progress_update`'s `other => panic!("unknown code {other:#x}")` — `unreachable` in wasm. A
// conforming guest crashed.
//
// `asyncForm` now selects: wait (bounded, see `subtaskCancelBound`) or return BLOCKED.
//
// onCancel is invoked WITHOUT the table lock held: it may call onResolve, which takes the lock, so
// holding it here would deadlock — the same discipline the blocking arm uses for the impl and its
// resolver.
// beginSubtaskCancel is `subtask.cancel`'s guarded prologue: it validates the handle, applies the model's
// three traps, records the cancellation request, and arms the resolution wake — **all under one balanced
// `Lock`/`Unlock` pair in a single block.**
//
// # Why it is a separate function
//
// It was inline, with the table lock taken once at the top and released on **five** different paths. That
// is the shape that breeds a missed unlock, and it also defeated
// `TestNoEngineLockIsHeldAcrossAChannelOperation`: with conditional unlocks nested in `if`s and a
// `switch`, the control cannot pair them, so it reported the sync wait's channel receive as being inside
// a critical section that was in fact already released. Rather than exempt the function — *"an exemption
// inherits none of this control's lessons"* — the lock was made balanced and local, which is the shape
// `awaitEvent` already uses and the one the control can actually verify.
//
// The second return is the **inline** answer: non-nil when the subtask had already resolved before the
// cancel, in which case its state is the result and there is nothing to wait for (`get_pending_event`).
func (h *asyncHandles) beginSubtaskCancel(i uint32) (
	st *subtask, inlineState *subtaskState, wake chan struct{}, onCancel func(), err error,
) {
	h.mu.Lock()
	defer h.mu.Unlock()

	// def:canon_subtask_cancel:"trap_if(not isinstance(subtask, Subtask))" (#1282).
	//
	// NEUTER: return a Go error, and TestAWrongKindHandleTraps's subtask-cancel-end row fails.
	st, ok := handleAt[*subtask](h, i)
	if !ok {
		return nil, nil, nil, nil, wrongKindTrap("subtask.cancel", i, "a subtask", "def:canon_subtask_cancel")
	}
	// The model's three traps, in its order (def:canon_subtask_cancel:"trap_if(subtask.resolve_delivered())").
	switch {
	case st.delivered:
		return nil, nil, nil, nil, &interp.Trap{
			Reason: fmt.Sprintf("subtask.cancel: subtask %d already resolve-delivered", i),
		}
	case st.cancellationRequested:
		return nil, nil, nil, nil, &interp.Trap{
			Reason: fmt.Sprintf("subtask.cancel: subtask %d already has a cancellation requested", i),
		}
	case st.set != nil:
		return nil, nil, nil, nil, &interp.Trap{
			Reason: fmt.Sprintf("subtask.cancel: subtask %d is joined to a waitable set", i),
		}
	}
	if st.resolved {
		state := st.state
		st.deliverLocked()
		return st, &state, nil, nil, nil
	}
	st.cancellationRequested = true
	// Arm the resolution wake BEFORE the lock is released and before `onCancel` runs. An impl that
	// resolves on another goroutine the instant it is asked would otherwise close a channel that did not
	// exist yet, and the wait would then wait for a resolution that had already happened — the
	// lost-wakeup shape. Both forms may wait: the async form too, for a callee its delivery resolved (ADR 0181).
	st.resolveWake = make(chan struct{})
	return st, nil, st.resolveWake, st.onCancel, nil
}

// beforeHandBackRetake is a test seam, nil outside tests. subtaskCancel's hand-back wait calls it once the callee has
// handed back, before the canceller takes its slot back, so a witness can hold open the window in which another callee
// of the canceller's instance could run. TestACancelsHandBackRunsNoOtherCallee sets it. Atomic, because a goroutine
// left from an earlier test may read it.
var beforeHandBackRetake atomic.Pointer[func()]

// afterEntryTake is a test seam, nil outside tests. enterTask calls it once an entry that did not wait has taken
// entrySem, before the block that admits it, so grave #1787's witness can hold open the span in which a promote reads
// the hold. TestAPromoteReadsAYieldArmsReentryAsItsOwn sets it. Atomic, as beforeHandBackRetake is.
var afterEntryTake atomic.Pointer[func()]

func subtaskCancel(h *asyncHandles, asyncForm bool) interp.CanonFunc {
	return func(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) < 1 {
			return nil, fmt.Errorf("component: subtask.cancel: got %d args, want (i)", len(args))
		}
		i := uint32(args[0].Bits)
		st, inlineState, wake, onCancel, err := h.beginSubtaskCancel(i)
		if err != nil {
			return nil, err
		}
		if inlineState != nil {
			// Already resolved before the cancel — deliver its state (`get_pending_event`).
			return []interp.Value{interp.I32(int32(*inlineState))}, nil
		}
		if ch := h.chainOf(c); ch != nil {
			h.mu.Lock()
			st.cancelChain = ch
			h.mu.Unlock()
		}
		if onCancel != nil {
			// onCancel is host code on this agent's goroutine, under the run slot it holds, so a resolution
			// made meanwhile must not wait for that slot (`asyncHandles.inHost`, ADR 0101's result-store
			// amendment): waiting would be this goroutine waiting for itself.
			agent := h.freeAgentOf(c) // a free agent's own window (#1336, ADR 0130), nil for a slot holder
			h.enterHost(agent)
			onCancel() // may call onResolve (which locks); must run without the table lock held
			h.leaveHost(agent)
		}

		// **Upstream #726's hand-back, for a guest callee** (`cancelTransfer`). A callee waiting in its event
		// loop was handed TASK_CANCELLED by onCancel, and the SYNC canceller waits for that callback to exit
		// or block before deciding anything, as the pin's `request_cancellation` resumes it synchronously.
		// That wait is not a sync-tail wait (`false`): in the pin it is the callee running, not the
		// canceller waiting. The callee then holds until `release`, which comes after the judgement.
		//
		// **The async form waits for it too, where the request resumes the callee** (ADR 0181, #1702). The pin's
		// `request_cancellation` is the same call in both forms, and it resumes a callee whose implicit Thread is
		// cancellable and ready (def:Task.request_cancellation:"if self.implicit_thread.cancellable and
		// self.implicit_thread.ready():"), which `resumes` records. A callee resolved by that delivery answers the
		// async form inline, CANCELLED_BEFORE_RETURNED or RETURNED, and one that is not answers BLOCKED. The async
		// form released the hand-back at once, as before #726, so it answered BLOCKED for a callee the pin had
		// already resolved (cancel-subtask.wast:205, reentrance.wast:521). A callee the request does not resume, a
		// stackful one or one blocked inside a callback, is released at once, and the async form answers BLOCKED.
		//
		// NEUTER, run: release at once for the async form again, and the lane's cancel-subtask:205 and reentrance:521
		// fail, and TestAnAsyncCancelResumesAnArmedCallee's cancel-cancel and cancel-return rows answer BLOCKED.
		guest := st.cancelTransfer != nil
		var x *cancelTransfer
		if guest {
			x = st.cancelTransfer()
		}
		// **And the sync form does not wait for a callee the request left blocked** (grave #1775, `blocked`): the pin
		// resumes none, so its sync canceller's `wait_until(subtask.resolved)` meets the sync tail at once. One blocked
		// inside an entry hands nothing back until the entry ends, so the wait for it hung where both oracles trap: the
		// lane's async/trap-if-block-and-sync.wast:352, reached once ADR 0189 built its component's sync stream.read.
		//
		// NEUTER, run: test asyncForm alone again, and TestASyncCancelOfABlockedCalleeMeetsTheSyncTail's sync row does not
		// return within its 10 s bound in either gate state, where wasmtime 49.0.3 traps, and the lane's
		// async/trap-if-block-and-sync.wast:352 hangs.
		if x != nil && !x.resumes && (asyncForm || x.blocked) {
			x.release()
			x = nil
		}
		// certain says the delivery resolved the callee, so the resolution's store is all that remains: the async
		// form waits for it as the sync form does, unjudged.
		certain := false
		// **The window holds the canceller's fence against every other callee segment** (fenceWriterHold). The pin's
		// `request_cancellation` runs the callee inside the canceller's call, so a callee of this instance whose event
		// was ready before the cancel does not run until the canceller blocks. `suspending` gives the canceller's own
		// writer up for the wait, which admitted such a callee's segment while the window was open: the lane's
		// async/cancel-targeted-resume.wast:607, whose `worker` took its FUTURE_READ there and resolved before Main's
		// poll, which read SUBTASK where the suite asserts NONE, in 4 of 6 runs. The hold ends at the hand-back, unless
		// the delivery resolved the callee, in which case it ends after the store wait below, which the pin does not
		// have: its subtask is resolved when `request_cancellation` returns. wasmtime 49.0.3 runs the other callee during
		// the cancel, and traps that row; the pin is the oracle here (handback-hold.reading).
		//
		// NEUTER, run: drop the hold, and async/cancel-targeted-resume.wast:607 traps `unreachable` in 5 of 6 runs, and
		// TestACancelsHandBackRunsNoOtherCallee reads 411 where the pin reads 401 in 3 of 3 of its held runs, the seam
		// beforeHandBackRetake holding the window open, and in 2 of 3 of its unheld runs.
		held := false
		if x != nil {
			h.fenceWriterHold()
			held = true
			delivered := func() bool { return true }
			if werr := c.Blocking(h.suspending(c, delivered, false, func(abort <-chan struct{}) error {
				select {
				case <-x.done:
					if hook := beforeHandBackRetake.Load(); hook != nil {
						(*hook)()
					}
					return nil
				case <-c.Context().Done(): // Close: tear the agent down (T-5.4, H-4; ADR 0159, grave #1502's gap 5)
					return c.Context().Err()
				case <-abort:
					return nil // `suspending` returns the abort's error
				case <-h.lock.wait(): // another call's trap locked the store (#1040): end at this suspension
					return h.lock.locked()
				case <-time.After(subtaskCancelBound):
					return fmt.Errorf("%w: subtask %d's callee did not hand back within %s of its "+
						"cancellation", ErrSubtaskCancelExpired, i, subtaskCancelBound)
				}
			})); werr != nil {
				x.release()
				h.fenceWriterLeave()
				return nil, werr
			}
			if x.resolved {
				// Resolved by the delivery: what remains is the result store landing, which is certain, so
				// the wait below is not judged.
				x.release()
				x = nil
				guest = false
				certain = true
			}
		}
		if held && !certain {
			// Handed back unresolved: the sync form's wait below is the pin's own `wait_until`, a suspension in which
			// another callee may run, and the async form answers BLOCKED.
			h.fenceWriterLeave()
			held = false
		}

		h.mu.Lock()
		resolvedNow := st.resolved
		h.mu.Unlock()
		if resolvedNow && x != nil {
			x.release()
			x = nil
		}

		// **The wait happens with NO lock held, and the shape is not a style choice.**
		//
		// A first version read the flag, unlocked, waited and re-locked all inside one
		// `h.mu.Lock()`-opened block. It was correct — the unlock preceded the receive — and
		// `TestNoEngineLockIsHeldAcrossAChannelOperation` refused it anyway, reporting a channel receive
		// inside the critical section opened by that `Lock`. The control reads the structure rather than
		// tracing a conditional unlock, and **that is the right trade**: §4 B-MM-3 forbids holding an
		// engine lock across a guest resume, a `close` on a release channel *is* a resume, and a rule that
		// could be satisfied by an argument about control flow is a rule the next edit falsifies silently.
		//
		// Its own message says what to do: *"If the lock is genuinely outside the hazard, narrow the rule
		// … do not add a name to a list, because an exemption inherits none of this control's lessons."*
		// So the code was restructured to make the premise visibly hold, rather than exempted. It is also
		// simpler — one read, one wait, one re-lock, instead of a lock/unlock/lock dance.
		if !resolvedNow && (!asyncForm || certain) {
			// **The SYNC form waits** (grave #892, `definitions.py` def:canon_subtask_cancel, as at pin 2e7895c):
			//
			//	if not subtask.resolved():
			//	  ...
			//	  subtask.on_cancel()
			//	  if not async_ and not subtask.resolved():
			//	    thread.wait_until(subtask.resolved)
			//
			// Burroughs returned BLOCKED here for **both** forms, because the `async?` operand was
			// decoded and discarded. That is a shipped divergence that **crashes conforming guests**:
			// `wit-bindgen`'s drop glue is synchronous — it runs in `Drop`, which cannot await — so it
			// uses this form, never expects BLOCKED, and meets it in `in_progress_update`'s
			// `other => panic!("unknown code {other:#x}")`, which is `unreachable` in wasm.
			//
			// The wait is **bounded**, for `liftParkBound`'s reason one level out: an impl that never
			// resolves must end in a verdict rather than a hang. The model has no bound because it has no
			// real time; this engine does, and a wait with no bound is a hang wearing a spec citation.
			// **Inside `c.Blocking`, which is §5 H-1 and not a wrapper for tidiness.**
			//
			// A first version waited in a bare `select`. It was correct about *what* it waited for and
			// wrong about *who* was waiting: this is a canon function, so the calling agent is in guest
			// execution, and for up to `subtaskCancelBound` that agent would be running host code
			// **without being marked blocked**. It therefore reaches no safepoint and is not excused as
			// blocked, so a stop-the-world that begins during a cancellation stalls for the whole wait —
			// Phase 4 clause 3's GC drives STW through cooperative safepoints.
			//
			// `Blocking` marks the agent blocked for `fn`'s duration, so a concurrent `Stop` sees it at a
			// safepoint and **only this agent waits** (H-1: siblings run). `waitableSetWait` already did
			// exactly this; the defect was that this function ignored its caller — its parameter was `_`,
			// which is the shape that made the omission invisible.
			//
			// The return value carries the expiry out of the excursion rather than being handled inside,
			// because `Blocking`'s own contract is that realloc and lowering must not run inside `fn`.
			//
			// And `h.suspending` inside it, because the reference's sync cancel waits with `wait_until` — a
			// suspension — so another task of the instance may execute meanwhile (ADR 0101).
			// `ready` is `wait_until(subtask.resolved)`'s predicate, read under h.mu by the sync tail (#1005).
			//
			// **And a case on the agent's context, in both waits** (T-5.4, H-4: *"resolved … by `Close`"*; ADR 0159,
			// grave #1502's gap 5). `suspending` hands `abort`, which `Close`'s `killParked` closes, only to a waiter
			// whose chain gave up the run slot. A waiter with no Thread record, a core-level `Invoke` that bypasses
			// the component, is handed none, so only the callee's hand-back or `subtaskCancelBound` (30 s) ended its
			// wait, and the core instance's `Close` waited its own 10 s bound and reported the call as incomplete.
			//
			// NEUTER, run (2026-12-04, darwin/arm64): drop the context's case from this select, and
			// TestCloseEndsASyncSubtaskCancelWhoseHostNeverResolves's core-invoke row fails with "Close took 10s, more
			// than 5s: it outwaited the sync subtask.cancel rather than ending it (contract §5 H-3)", its canceller
			// returning only at subtaskCancelBound's expiry. Its component row passes, its canceller holding the slot
			// and so handed an abort. **The hand-back wait's case above has no witness**: dropped there, run, the
			// test passes in both rows, since its callee is a host impl, which has no hand-back, and a guest callee
			// that never hands back is not a fixture here.
			ready := func() bool { return st.resolved }
			// **Judged for a guest callee still unresolved after its hand-back, or never handed one**: the
			// pin's `wait_until(subtask.resolved)` meets the sync tail, and both oracles trap a callee that
			// does not resolve on TASK_CANCELLED (`refread.reading`, `cancel, late child`). Not judged for a
			// HOST impl, which the pin does not model. wasmtime blocks on it: `subtask_cancel`'s host branch
			// *"falls through to block waiting for the host task to actually finish"* (concurrent.rs).
			// Either way the answer does not depend on `gate:cm-threads`.
			//
			// The callee is released (`x.release`) only once `fn` runs, which is after the judgement. With
			// no scheduler the tail runs before `fn`; with one, the scheduler holds the slot until it has
			// judged, so the callee's result store cannot land first.
			if werr := c.Blocking(h.suspending(c, ready, guest, func(abort <-chan struct{}) error {
				if x != nil {
					x.release()
				}
				select {
				case <-wake:
					return nil
				case <-c.Context().Done(): // Close: tear the agent down (T-5.4, H-4)
					return c.Context().Err()
				case <-abort: // a trap in this Thread's task ended it (ADR 0101's Option A, point 7)
					return nil // `suspending` returns the abort's error
				case <-h.lock.wait(): // another call's trap locked the store (#1040): end at this suspension
					return h.lock.locked()
				case <-time.After(subtaskCancelBound):
					return fmt.Errorf("%w: subtask %d did not resolve within %s of its cancellation — "+
						"the host impl's cancel handler never resolved it", ErrSubtaskCancelExpired, i,
						subtaskCancelBound)
				}
			})); werr != nil {
				if x != nil {
					x.release() // the tail trapped this canceller before fn ran
				}
				if held {
					h.fenceWriterLeave()
				}
				return nil, werr
			}
		}
		if held {
			h.fenceWriterLeave() // the window's hold, past the store a resolving delivery left (above)
		}
		if x != nil {
			x.release() // reached only if the wait above was skipped
		}
		// **No `defer` in this function, and that is the control's requirement rather than a preference.**
		// `TestNoEngineLockIsHeldAcrossAChannelOperation` says so in its own words: *"A deferred `Unlock`
		// anywhere in the function keeps the whole-function interval, unnarrowed"* — because `defer`
		// cannot be ordered lexically against a channel operation, so a function with one is treated as
		// locked throughout. With a `defer` here, the sync wait above sat inside that interval no matter
		// how the rest was arranged, which is why two earlier restructurings did not satisfy it.
		//
		// So the epilogue reads and mutates under one balanced `Lock`/`Unlock` in this statement list and
		// branches after releasing. Taking the decision out from under the lock is also the better shape
		// on its own terms: nothing between the unlock and the return touches shared state.
		h.mu.Lock()
		blocked := !st.resolved
		state := st.state
		if !blocked {
			st.deliverLocked()
		}
		h.mu.Unlock()

		if blocked {
			// Reachable on the **async** form only: the model's async arm returns BLOCKED if the subtask
			// still has not resolved (def:canon_subtask_cancel; the previous pin, 2bed77e, yielded once first). The guest
			// awaits the event.
			// On the sync form the wait above either saw the resolution or returned the named expiry.
			bits := uint32(asyncBlocked)
			return []interp.Value{interp.I32(int32(bits))}, nil
		}
		return []interp.Value{interp.I32(int32(state))}, nil
	}
}

// subtaskCancelBound bounds the SYNC `subtask.cancel` wait (grave #892).
//
// The model waits unconditionally (`thread.wait_until(subtask.resolved)`) because it has no real time and
// a non-resolving impl is outside what it describes. This engine has both, so the wait is bounded for the
// same reason `liftParkBound` is: *a wait that cannot be satisfied must end in a verdict.* An unbounded
// wait here would turn a misbehaving host impl into a hung guest with no diagnostic, which is strictly
// worse than the BLOCKED this replaces.
//
// A `var` rather than a `const` so a witness can shorten it — the expiry has to be watched firing, and a
// test that waited the real bound to see it would be a test nobody runs.
var subtaskCancelBound = 30 * time.Second

// ErrSubtaskCancelExpired is the sync `subtask.cancel` wait's bound expiring: the impl's cancel handler
// was invoked and never resolved the subtask. Named rather than returned as BLOCKED, because BLOCKED is
// the ASYNC form's answer and reusing it is exactly the conflation grave #892 is about.
var ErrSubtaskCancelExpired = errors.New("component: subtask.cancel (sync) timed out waiting for the cancellation to resolve")

// subtaskDrop implements `canon subtask.drop` (0x0d, definitions.py:canon_subtask_drop -> Subtask.drop def:Subtask.drop). It traps
// unless the subtask is resolve-delivered (Burroughs: `delivered`, set when a wait consumed the SUBTASK
// event or subtask.cancel returned the state inline), then removes it from the table. The trap is the
// scheduler-side mirror of the stream drop-mid-copy trap: dropping an undelivered resolution would leave the
// guest's completion silently unaccounted rather than erroring. The two CANCELLED terminal states behave
// exactly as RETURNED here — once delivered, drop is legal; while undelivered, it traps — so cancellation
// added new inputs to this path but no new rule.
func subtaskDrop(h *asyncHandles) interp.CanonFunc {
	return func(_ *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) < 1 {
			return nil, fmt.Errorf("component: subtask.drop: got %d args, want (i)", len(args))
		}
		i := uint32(args[0].Bits)
		h.mu.Lock()
		defer h.mu.Unlock()
		// def:canon_subtask_drop:"trap_if(not isinstance(s, Subtask))" (#1282).
		//
		// NEUTER: return a Go error, and TestAWrongKindHandleTraps's subtask-drop-end row fails.
		st, ok := handleAt[*subtask](h, i)
		if !ok {
			return nil, wrongKindTrap("subtask.drop", i, "a subtask", "def:canon_subtask_drop")
		}
		if !st.delivered {
			return nil, &interp.Trap{Reason: fmt.Sprintf("subtask.drop: subtask %d is not resolve-delivered; dropping it would silently discard its resolution", i)}
		}
		// A dropped subtask leaves its waitable set, as def:Waitable.drop does (grave #1296).
		//
		// NEUTER: drop this line, and TestADroppedWaitableLeavesItsSet's subtask row traps at the set's drop.
		joinWaitableLocked(st, nil)
		h.removeLocked(i)
		return nil, nil
	}
}
