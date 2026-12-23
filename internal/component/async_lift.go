// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// liftTask is the durable task an async (callback) lift runs on — the analog of the model's Task/Thread
// (canon_lift def:canon_lift). Its lifetime is the TASK's, not any single core-func call: the callback loop
// spans multiple stack-creating invocations (the callee, then each callback re-entry), and the task, its
// resolution, and its context storage persist across all of them. Teardown keys on RESOLUTION (task.return
// or cancellation), never on the loop exiting normally — a cancelled task resolves without a normal EXIT
// (#785 step 1, Scott's caution; the cancellation guest is the case a loop-exit teardown would break).
// liftState mirrors definitions.py `Task.State` (def:Task.State) one-for-one, and it is an enum rather than
// the two booleans it replaces (`resolved`, `cancelled`) because the model's five states include two that
// a boolean pair can represent twice over. PENDING_CANCEL and CANCEL_DELIVERED are *distinct* — the first
// is a request nobody has told the guest about, the second is a request the guest has been handed and may
// now act on — and `task.cancel`'s precondition is the second specifically (def:Task.cancel).
//
// INITIAL is kept separate from STARTED even though Burroughs enters the callee immediately, with no
// backpressure wait to sit in. The window is small and it is not empty, and the model's two
// `request_cancellation` arms (def:Task.request_cancellation) diverge on exactly this distinction: INITIAL is the
// model's before-started path, the route to status 3. This slice refused it by name at first, because status 3
// had no reference reading. #884 has measured it since, and ADR 0094 amendment 2 honours the INITIAL arm
// (`requestCancelLocked`, below), because on Burroughs' adapter the parent's subtask is already STARTED. The
// state is still kept apart, because a state that cannot be observed cannot be told apart.
type liftState uint8

const (
	liftInitial         liftState = iota // Task.State.INITIAL — created, callee not yet entered
	liftStarted                          // Task.State.STARTED — running
	liftPendingCancel                    // Task.State.PENDING_CANCEL — requested, not yet delivered to the guest
	liftCancelDelivered                  // Task.State.CANCEL_DELIVERED — guest has had TASK_CANCELLED
	liftResolved                         // Task.State.RESOLVED — by task.return or by task.cancel
)

func (s liftState) String() string {
	switch s {
	case liftInitial:
		return "initial"
	case liftStarted:
		return "started"
	case liftPendingCancel:
		return "pending-cancel"
	case liftCancelDelivered:
		return "cancel-delivered"
	case liftResolved:
		return "resolved"
	}
	return fmt.Sprintf("liftState(%d)", uint8(s))
}

type liftTask struct {
	state   liftState      // mirrors Task.State; resolution (however reached) is the teardown key
	result  []interp.Value // the flat result task.return received; read at resolution
	storage [2]uint32      // the task's context (context.get/set), NOT the per-call stack's — see below

	// threadIdx is the component-model Thread index of this task's implicit Thread (`canon thread.index`,
	// ADR 0100 phase 1). Beside `storage` and for its reason: the callback loop spans several
	// stack-creating calls, so a per-stack index would change between re-entries while the Thread does
	// not. Zero means unallocated — the reference reserves index 0, so no Thread holds it.
	//
	// **Written under no lock, and that is sound only while one agent may be entered.** `enterTask`
	// serialises entry per instance ("several may be in flight, one may be entered"), and this field is
	// touched only from a built-in running inside the entered task. The slice that models
	// `thread.new-indirect` adds Threads that run while this task is parked, and it owes a re-reading of
	// that argument rather than an inheritance of it.
	//
	// **Re-read for spawned agents, which run while this task executes** (#1336, ADR 0130's §5, row 6). The
	// argument that holds is `threadIndex`'s: the field is written once in `newLiftTask`, before the task is
	// published to another goroutine, and read only by the task's own loop to pass into `InvokeCMThread` and
	// by `yieldPoint`, on that loop's goroutine. A spawned agent reads its own index from its stack and never
	// reads this, so no reader is added.
	threadIdx uint32

	// firstSeg is closed when this task's first segment ends, for a cross-component caller waiting in its
	// lower (ADR 0095's amendment, F0). nil for every other task, which has no caller waiting on it.
	// firstChain is the caller's run chain, which the first entry runs on (F0's corollary), and is
	// cleared once that entry has taken it. Both are set before the task's goroutine starts.
	firstSeg   chan struct{}
	firstOnce  sync.Once
	firstChain *runChain
	// segThread is set when this is a sync lift's first-segment record (ADR 0183's point 2): its implicit Thread,
	// recorded by invokeSync once the Thread is registered and its resolve counted in transit. Read by the lower's
	// goroutine after the call returns, on the same goroutine.
	segThread *cmThread

	// resolvedCh is closed when the task resolves, by task.return or task.cancel (resolveLocked), for a caller
	// whose wait outlives the implicit Thread (A2, #1698): at fcdecfa3 a Thread's exit no longer resolves
	// or traps, so an explicit Thread may resolve the task after the implicit one has gone. nil for a task
	// not made by newLiftTask.
	resolvedCh chan struct{}
	// answeredAtReturn says an exclusive embedder call is answered at this task's resolution
	// (runLiftTaskAnsweredAtReturn, ADR 0180's point 1). Set before the task's goroutine starts, and read only by it.
	answeredAtReturn bool
	// fenceCaller is the caller instance whose fence this task's segments past the first are readers of
	// (F1); nil for a task no cross-component caller started. fenced turns true when the first segment ends,
	// and from then on every execution of the task's Threads holds a reader (fence.go).
	fenceCaller *asyncHandles
	fenced      atomic.Bool
	// yieldArm is true from the entry whose callee or callback returned YIELD to the next entry's return: the task's
	// implicit Thread is at the reference's YIELD arm, ready while no task holds `exclusive_thread`, so it is a sync
	// task's candidate (ADR 0180's point 2). Written by `entryLeave` and read by `liftCandidate`, under
	// asyncHandles.mu.
	yieldArm bool

	// onReturn is the caller's **on-return hook** (ADR 0136, E2-in-a): called once, by the `task.return` that
	// resolves this task, with the result it lifted and the Thread record of the agent that called it, after the
	// resolution is recorded and with no engine lock held. The caller is answered there, as the pin's
	// `Task.return_` calls `on_resolve` (def:Task.return_:"self.on_resolve(result)"), and the task runs on to its
	// exit afterwards. nil for a caller that takes the result at the exit: an embedder's `CallValues`.
	//
	// It runs on the agent executing the callee, inside its `task.return` and so inside its entry, which holds this
	// instance's run slot. So it must not wait on anything the callee's progress decides, and must not enter this
	// instance. Set before the task's goroutine starts and only read after, so it needs no lock.
	onReturn func(res liftResult, from *cmThread)

	// held is the host's own table of host-resource handles for a host call of this export (ADR 0136): an
	// `own<R>` in the result `task.return` lifts leaves this instance's table and enters this one
	// (def:lift_own, then the host's def:add_own). nil for every other caller, which then cannot carry an own
	// out. Set before the task's goroutine starts and only read after.
	held *hostResources

	// lends are the borrows a cross-component caller's async call lent this task (ADR 0198): the scope that counts the
	// borrow handles its lower added to this instance's table, read by task.return and task.cancel
	// (def:Task.return_:"trap_if(self.num_borrows > 0)"). nil for every other caller, and for a call that lent none.
	// Set before the task's goroutine starts and only read after.
	lends *crossLends

	// watch is a host caller's view of this task's loop (ADR 0148): told at each WAIT park's start and end, and when
	// TASK_CANCELLED is delivered. nil for every caller but a served request. Set before the task's goroutine starts
	// and only read after.
	watch taskWatch

	// lifted is the result `task.return` lifted **eagerly**, when its canonopts gave it a result type to
	// lift against. nil when the export declares no result, or when the type is one the flat lift cannot
	// carry (in which case `task.return` has already refused).
	//
	// # Why eagerly, and why this field rather than lifting at resolution
	//
	// The model lifts inside `canon_task_return` (definitions.py:canon_task_return:"result = lift_flat_values(cx, MAX_FLAT_PARAMS,") and hands `Task.return_` an
	// already-lifted value (def:Task.return_). Burroughs stored the flat words and lifted them after the
	// callback loop exited, which for a `u32` is identical — the value *is* the word — and wrong for
	// anything whose payload lives in guest memory: between `task.return` and the loop's exit the guest
	// **runs again**, and it is free to reuse the buffer its `(ptr, len)` named. The late lift then reads
	// whatever the guest put there second.
	//
	// So this is not an optimisation and not a tidying. It is the difference between reading the guest's
	// result and reading the guest's next scratch write.
	lifted *canon.Value

	// cancelledResolution distinguishes the two ways a task reaches `liftResolved`, which the model
	// expresses as the *payload* of `on_resolve`: `return_` passes a result (def:Task.return_:"assert(result is not None)"), `cancel` passes
	// `None` (def:Task.cancel:"self.on_resolve(None)"). Burroughs cannot read that distinction off `result`, because a guest whose export
	// returns nothing resolves with an empty result legitimately — `export go: async func()` is exactly
	// grave #885's artefact. So the discriminant is explicit rather than inferred from an ambiguous nil.
	cancelledResolution bool

	// cancelled WAS a field here, with a comment saying "**Nothing sets it today**: Burroughs has no way
	// to cancel a task". That was true when #864 wrote it and is false now — ADR 0094 is what changed it,
	// and the sentence is repaired rather than left standing, because a comment telling the next reader
	// the tree is in a state it is not is the foreclosing-words shape. The state it recorded is now
	// `liftCancelDelivered`.

	// # The re-entry state (#871), which exists because the guest's frame does not
	//
	// When the callee or a callback returns WAIT or YIELD, the guest's core frame is **gone** — that is
	// what returning a dispatch code instead of blocking means. So everything the next entry needs lives
	// here, on the task, rather than on the Go stack of the call that parked.
	//
	// This is the field set that makes the stackless model different in kind from the engine's other
	// park: `waitableSetWait` keeps the guest's frame alive on the Go stack inside a `c.Blocking`
	// excursion, so it needs no durable state at all. The two cannot share a mechanism.
	//
	// `cb` lives on the TASK and not only on the compFunc because #869 gives one instance several
	// concurrent lift tasks, from different exports, each with its own callback. Keyed per task now, it
	// needs no second move then.
	cb coreDef // the callback core func (cn.Opts.Callback), threaded through at walk time

	// waitSet is the waitable-set index the guest named in its WAIT return, kept for the diagnostic when
	// the park's bound expires: the index is what tells a reader WHICH set never produced an event, and
	// by that point the packed return it came from is several entries behind.
	waitSet uint32

	// parked is the set this task's callback park waits on, while it is parked in `awaitEvent`, and nil otherwise
	// (ADR 0178's mark). Guarded by asyncHandles.mu. A deadlock judgement reads the park's readiness from it,
	// with the predicate the park itself uses.
	parked *waitableSet

	// entering says this task is waiting in `enterTask` for its instance's entry, which another task holds (ADR
	// 0178's entry mark). Guarded by asyncHandles.mu.
	entering bool

	// entryTaking says this task is in `enterTask`, from before its take of entrySem to its admission, waiting or not
	// (grave #1787). The take is a channel operation, so it cannot be made under asyncHandles.mu (contract §4 B-MM-3),
	// and the semaphore alone cannot say whose take it is. #1759's refusal (`switchTarget`) reads a full semaphore with
	// no holder named as this task's own while this is set. Guarded by asyncHandles.mu.
	entryTaking bool

	// atArm says this callback task's implicit Thread is at its WAIT or YIELD arm: an entry returned the code, and the
	// next entry has not been admitted. It is the pin's `thread.cancellable` (def:canon_lift.thread_func:"thread.cancellable
	// = True"), which `request_cancellation` reads to decide whether the cancel resumes the callee (ADR 0181). Set by the
	// arm before its segment ends, so a caller released by that end reads it set, and cleared by `enterTask` as the next
	// entry is admitted. A stackful task never sets it. Guarded by asyncHandles.mu.
	atArm bool

	// handBackChain is the canceller's run chain, which this task's next entry runs on when a `subtask.cancel` resumes
	// it (ADR 0181): the pin's `request_cancellation` resumes the callee on the canceller's own thread, so a canceller
	// whose chain holds this instance's run slot (a reentrant cancel, reentrance.wast:521) re-enters it rather than
	// waiting for itself. Set at the arming when the transfer resumes, taken by the entry, cleared at the hand-back.
	// Guarded by asyncHandles.mu.
	handBackChain *runChain

	// start is a cross-component callee's move to STARTED, its caller's lower's `onStart`, which `enterTask` makes once,
	// when the first entry is admitted (ADR 0182): the model's `task.start()` after `enter_implicit_thread`. lateStart
	// marks that start late when the entry must wait first, before the wait ends the first segment. Both nil for any
	// other task. Set before the task's goroutine starts, and read and cleared only on it.
	start     func()
	lateStart func()
	// publishStart publishes a late start's STARTED event when the Thread passed is the one whose segment made the start
	// and it is releasing its fence reader (`fenceRelease`, ADR 0182). It takes the caller's lock itself, and does
	// nothing for any other Thread, for a start that was not late, or a second time. nil for any other task. Set
	// before the task's goroutine starts, and only read after.
	publishStart func(*cmThread)
	// cancelledBeforeEntry says a cancel ended this task's wait to enter, so it never entered (ADR 0182). Read on the
	// task's goroutine after enterTask refused the entry.
	cancelledBeforeEntry bool

	// resolveOwed says this task is a cross-component callee whose parent's subtask is resolved after its
	// teardown (`liftAsAsyncImpl`'s goroutine), so the teardown raises the store's count of resolves in transit
	// before it unregisters the task (ADR 0178's G4). Set once, before the task runs.
	resolveOwed bool

	// ctx is the call's context (#880, #858). It is the embedder's cancellation channel, and it reaches
	// the two places this task can wait: `awaitEvent`'s park and `enterTask`'s entry semaphore.
	//
	// # Why a field on the task rather than a parameter everywhere
	//
	// The task is already threaded to both waits — `awaitEvent` takes it, and `enterTask` is called with
	// it — so carrying the context here reaches them without a signature change at every intermediate
	// hop. It is per-call by construction, which a field on the shared `compFunc` would not be (#869's
	// lesson: a `compFunc` is shared by every concurrent caller of its export).
	//
	// **Read through `context()`, never directly.** `newLiftTask` substitutes `context.Background()`,
	// but a struct literal — which several tests legitimately use to put a task in a specific state —
	// leaves this nil, and a nil `context.Context` panics on `Done()`.
	//
	// That is not hypothetical: it cost a 60-second hang. The panic fired *inside* a critical section, so
	// the table mutex was never released and the next goroutine to want it deadlocked — the test binary
	// reported a timeout rather than the nil deref, and the stack had to be read to find the real cause.
	// **An invariant maintained by every constructor is an invariant one literal breaks**; maintained at
	// the single read site, it cannot be.
	ctx context.Context

	// cancelWake wakes a park that is waiting on this task's cancellation (ADR 0094). It is CLOSED, not
	// sent on, so every parked selector sees it and a request that arrives before any park is not lost —
	// the park re-checks the state on entry and finds the cancel already pending.
	//
	// It is separate from the waitable set's `wake` because the two have different subjects and different
	// lifetimes: `signalLocked` closes and REPLACES the set's channel on every event, so a cancellation
	// routed through it would be indistinguishable from an event and would have to be re-armed. A
	// cancellation happens at most once per task, so a one-shot close is the whole mechanism.
	//
	// Set to nil once closed. A closed channel fires forever, so a park that re-selected on it would spin
	// instead of waiting; nil blocks, which is the correct behaviour for "there is no second
	// cancellation". Reaching that select at all requires the cancel to have been delivered already,
	// since the pass before it checks `deliverPendingCancelLocked` first.
	cancelWake chan struct{}

	// transfer is the cancellation hand-back upstream #726 defines, armed by `requestCancelLocked` when the
	// request finds this task between entries — its implicit Thread waiting in its event loop, the pin's
	// `cancellable and ready` — and nil otherwise. Kept once armed. Guarded by asyncHandles.mu. See
	// cancelTransfer.
	transfer *cancelTransfer

	// everEntered records whether this task has entered the guest at least once, and it exists for
	// exactly one decision: **whether a cancelled context may ABORT an entry.**
	//
	// Before the first entry, no guest code has run — there are no destructors to skip and nothing to
	// tell — so abandoning the task is harmless and is the model's own INITIAL arm in spirit. After it,
	// every entry must proceed, because **the cancellation is delivered THROUGH an entry**: refusing one
	// abandons a task mid-flight, leaving its destructors unrun and its resources held.
	//
	// Measured, not reasoned: with `enterTask` refusing on context for any started task, the yielding
	// guest's witness passed while the guest never received TASK_CANCELLED at all — every YIELD
	// re-entry was refused, so the call ended with `ErrCancelled` from `enterAndInvoke` and the guest's
	// own cancellation path never ran. The neuter of the top-of-loop check then did not fail the test,
	// which is how it surfaced: *a witness that passes under its own neuter is passing for another
	// reason.*
	//
	// `liftStarted` cannot substitute: `runLiftTask` sets it immediately *before* the first entry, so a
	// task queued for its first entry is already STARTED.
	everEntered bool
}

// markEntered records that this task has entered the guest at least once. Caller holds h.mu.
func (t *liftTask) markEntered() { t.everEntered = true }

// endFirstSegment releases a cross-component caller waiting for this task's first segment (F0). It is
// idempotent, and a no-op for a task no caller waits on. Called at each place the reference's first
// `thread.resume()` would return: the first entry returning WAIT or YIELD, the task's Thread suspending or
// waiting, an entry that must wait, and the task's end once its result store is queued.
func (t *liftTask) endFirstSegment() {
	if t == nil || t.firstSeg == nil {
		return
	}
	t.firstOnce.Do(func() {
		if t.fenceCaller != nil {
			t.fenced.Store(true) // before the release, so nothing the caller does next sees it unfenced
		}
		close(t.firstSeg)
	})
}

// firstSegEnded reports whether endFirstSegment has run, or no caller waits on a first segment.
func (t *liftTask) firstSegEnded() bool {
	if t.firstSeg == nil {
		return true
	}
	select {
	case <-t.firstSeg:
		return true
	default:
		return false
	}
}

// fenceOf is the caller instance whose fence an execution of this task's Threads must hold a reader of now:
// nil before the first segment ends, and for a task no cross-component caller started.
func (t *liftTask) fenceOf() *asyncHandles {
	if t == nil || !t.fenced.Load() {
		return nil
	}
	return t.fenceCaller
}

// inHandBackLocked reports whether the task is inside upstream #726's hand-back window: a caller's
// `subtask.cancel` armed a transfer and is waiting for it. **An execution there is exempt from the fence**,
// as a first segment is. In the reference the cancel resumes the callee synchronously, on the caller's own
// thread, so the callee runs inside the caller's call, and waiting on that caller's fence would wait on the
// call itself. The caller holds h.mu of the TASK's instance.
func (t *liftTask) inHandBackLocked() bool {
	return t.transfer != nil && !t.transfer.handed
}

// fenceAcquire takes a reader for Thread th's execution on chain ch, if its task is fenced, and records it
// on th so the release finds it. A no-op for an unfenced task, for a Thread that already holds one, and in
// the hand-back window. `own` is the task's own instance, whose lock guards the window.
func fenceAcquire(own *asyncHandles, th *cmThread, ch *runChain) {
	t := liftTaskOf(th)
	a := t.fenceOf()
	if a == nil || th.fenceKey != nil {
		return
	}
	inHandBack := func() bool {
		own.mu.Lock()
		defer own.mu.Unlock()
		return t.inHandBackLocked()
	}
	if inHandBack() {
		return
	}
	if a.fenceReaderEnter(ch, inHandBack) {
		th.fenceKey = ch
	}
}

// fenceEntryEnd ends an entry's reader only when the entry failed. **A callback task's segment does not end
// when its callback returns**: in the reference it runs on through the loop's cancel check and the arm's
// decision to the arm's `wait_until`, so the reader is held until `awaitEvent` or the YIELD arm actually
// waits. After an EXIT it is held until the cross-component adapter has applied the result store
// (`liftAsAsyncImpl`). That keeps the callee's resolution and its store one step as the caller instance
// observes them, which is what #1020's mechanism (b) lacked: a caller resuming between the two judged a
// cancel against a callee its subtask did not yet show resolved.
func fenceEntryEnd(th *cmThread, _ []interp.Value, err error) {
	if err != nil {
		fenceRelease(th)
	}
}

// fenceRelease drops the reader Thread th's execution holds, if any. It returns the chain it was held on, so
// a wait can take the same one back.
func fenceRelease(th *cmThread) *runChain {
	if th == nil || th.fenceKey == nil {
		return nil
	}
	ch := th.fenceKey
	th.fenceKey = nil
	t := liftTaskOf(th)
	if p := t.publishStart; p != nil {
		p(th) // the segment's end, before the caller may resume past it (ADR 0182)
	}
	t.fenceCaller.fenceReaderLeave(ch)
	return ch
}

// takeFirstChain is the run chain for this task's next entry: the caller's for a cross-component callee's
// first entry (F0's corollary), consumed by that entry, and a fresh one for every other. Read only by the
// task's own goroutine, after `liftAsAsyncImpl` set it before starting that goroutine.
func (t *liftTask) takeFirstChain() *runChain {
	if ch := t.firstChain; ch != nil {
		t.firstChain = nil
		return ch
	}
	return &runChain{}
}

// liftTaskOf is the lift task a Thread belongs to: its own for an implicit Thread, its owner's for one the
// task created. For a sync lift's it is the first-segment record an async lower made (ADR 0183's point 2), and
// nil where there is none.
func liftTaskOf(t *cmThread) *liftTask {
	if t == nil {
		return nil
	}
	if t.task != nil {
		return t.task
	}
	if t.seg != nil {
		return t.seg
	}
	if t.owner != nil && t.owner != t {
		if t.owner.task != nil {
			return t.owner.task
		}
		return t.owner.seg
	}
	return nil
}

// context returns the call's context, substituting `context.Background()` for a task built by a struct
// literal. See the `ctx` field for why this is the only read path.
func (t *liftTask) context() context.Context {
	if t.ctx == nil {
		return context.Background()
	}
	return t.ctx
}

// taskReturn implements `canon task.return` (0x09, definitions.py canon_task_return def:canon_task_return): it resolves
// the calling agent's CURRENT lift task with the flat result the guest passes. Bound per-instance over the
// async handle table, which holds the current lift task (set by the callback loop before it invokes the
// callee). It traps if there is no current lift task — task.return outside an async lift is a guest error,
// not a silent no-op.

// ErrCancelled is what a cancelled lift's caller gets, and it is ONE sentinel for both cancelled statuses
// by #862's ruling 1 (chat-Claude, relayed by Scott, inside what ADR 0085 amendment 1 already approved —
// so not new public surface). The mapping, committed in testdata/asynclift/CANCELLATION.md: status 3
// CANCELLED_BEFORE_STARTED and status 4 CANCELLED_BEFORE_RETURNED both return this value; status 2
// RETURNED returns its result normally, because the work completed. Statuses with no Go equivalent: none,
// recorded as a claim so a later ABI status is visibly outside the mapping rather than silently absorbed.
//
// The 3-versus-4 distinction is **deferred, not discarded** (#858): it matters to an embedder deciding
// whether a retry is safe, Burroughs can see it where a Rust guest cannot, and no consumer has asked.
// It stays addable without a break as an error TYPE wrapping this value, so `errors.Is` keeps answering.
var ErrCancelled = errors.New("component: the async task was cancelled")

// `ErrTaskCancelUnbuilt` **was here and is deleted**, across two slices that each removed one of its two
// producers.
//
// It began as `task.cancel`'s cancelled-branch refusal, while nothing in the engine could set the
// precondition. ADR 0094 built that branch, and re-pointed the value at the one refusal left: the model's
// `request_cancellation` INITIAL arm, declined because it was believed to produce `subtask.cancel` status
// 3. ADR 0094 amendment 2 (see `requestCancelLocked`) found that reason false for Burroughs and honoured
// the arm, which left the value with **no producer at all**.
//
// Deleted rather than kept, because a sentinel nothing returns is the same defect as a field nothing
// writes — which is what #864 left behind and what ADR 0094 was cleaning up. Keeping it "in case" would
// make the next reader hunt for a branch that does not exist. It was never public surface: this is
// `internal/component`, so no embedder could reference it.
//
// `ErrCancelNotRunning` is the refusal that survives, for a request against a task already past running.

// ErrCancelNotRunning refuses a host cancellation request aimed at a task that is not STARTED.
//
// **The model specifies nothing here, so this is Burroughs' decision** (ADR 0094), and it is a refusal
// rather than either of the two tempting alternatives. `request_cancellation`'s else arm *asserts*
// `state == STARTED` (def:Task.request_cancellation:"assert(self.state == Task.State.STARTED)"), so a redundant or late request is undefined for an embedder, not allowed.
//
//   - **Not a trap**, because a trap blames the guest. A host that requests cancellation while the task
//     resolves underneath it has raced a legitimate race, and nothing the guest did is wrong.
//   - **Not silently ignored**, because then "I cancelled it" and "it finished first" become the same
//     observation and the host cannot tell which happened.
//
// So it is refused with the state in the message, and it is **not idempotent**: a second request is
// refused the same way, which matches the model's assertion rather than inventing a laxer contract.
var ErrCancelNotRunning = errors.New("component: no running async task to cancel")

// requestCancelLocked is definitions.py `Task.request_cancellation` (def:Task.request_cancellation). Caller holds h.mu.
//
// The model's two arms diverge on INITIAL versus STARTED. **Both are honoured here, and both set
// PENDING_CANCEL** — which is what the model's own code does too (def:Task.request_cancellation): its INITIAL arm then
// resumes the thread so the entry path delivers the cancel, while Burroughs' delivery happens at the
// first check the lift loop or its park reaches. Same state, different carrier.
//
// # The INITIAL arm is honoured, not refused — ADR 0094 amendment 2
//
// ADR 0094 refused it with `ErrTaskCancelUnbuilt`, on the reason that it *"would produce subtask.cancel
// status 3, which has no reference reading"*. **That reason is true of the model and false of Burroughs**,
// and the difference is one ADR 0095 introduced deliberately:
//
//   - In the model, `canon_lift`'s `thread_func` calls `task.start()` — and therefore the lower's
//     `on_start` — INSIDE the lift (def:canon_lift.thread_func). So a lift task still INITIAL means `on_start` has not
//     run, means the parent's subtask is still STARTING, means `on_resolve(None)` picks
//     CANCELLED_BEFORE_STARTED = 3. The reasoning holds there.
//   - In Burroughs the cross-component adapter calls `onStart()` **itself, synchronously, before the
//     child's lift task exists**, because `on_start` reads the caller's flat args and those belong to the
//     caller's frame. So the parent's subtask is already STARTED, and the terminal state is
//     CANCELLED_BEFORE_RETURNED = 4 whatever the child's lift task state is. Status 3 is unreachable on
//     this path, so honouring the request claims nothing unmeasured.
//
// And refusing had a cost that ADR 0094 mispriced: it said the parent would learn of the refusal through
// BLOCKED. Grave #892 removed BLOCKED from the sync path, so the refusal became a **30s hang** instead.
// Measured as a flaky one — 150 runs of the composed witness could not all complete — which is worse than
// a consistent failure. *A gap whose consequence has changed needs re-deciding, not re-citing.*
func (t *liftTask) requestCancelLocked() error {
	switch t.state {
	case liftStarted, liftInitial:
		t.state = liftPendingCancel
		// Wake a park, if there is one. **This is what makes the capability reachable in its main case**:
		// the task a host wants to cancel is typically parked on a set nothing will ever resolve, so a
		// state change nobody is woken by would be a cancellation that takes effect only if something
		// else happens first. Closed rather than sent on, so an unparked task loses nothing — see the
		// field's comment.
		if t.cancelWake != nil {
			close(t.cancelWake)
			t.cancelWake = nil
		}
		return nil
	default:
		return fmt.Errorf("%w: task is %s", ErrCancelNotRunning, t.state)
	}
}

// deliverPendingCancelLocked is definitions.py `Task.deliver_pending_cancel` (def:Task.deliver_pending_cancel): it converts a
// PENDING_CANCEL into CANCEL_DELIVERED and reports whether it did. Caller holds h.mu.
//
// The report is the whole value: the lift loop delivers TASK_CANCELLED **in place of waiting** when this
// returns true, so a false is what lets the loop park. One-shot by construction — the state moves, so a
// second call on the same request returns false.
//
// Every caller that sees true delivers TASK_CANCELLED to this task's own callback next, so a watching host caller is
// told here (ADR 0148): a served task's own record of its cancellation, which no guest needs to print.
func (t *liftTask) deliverPendingCancelLocked() bool {
	if t.state != liftPendingCancel {
		return false
	}
	t.state = liftCancelDelivered
	if t.watch != nil {
		t.watch.cancelDelivered()
	}
	return true
}

// taskWatch is what a host caller may be told of its task's loop (ADR 0148), as callReturning's watch: a served
// request's record of whether its task is parked, which is what places the next request, and of whether its task was
// told TASK_CANCELLED. Each method runs on the task's own goroutine, and cancelDelivered and a park's end taken by a
// delivery run under asyncHandles.mu, so none may take an engine lock or wait.
type taskWatch interface {
	// parking is the start (true) and the end (false) of a WAIT park (awaitEvent), each told in the critical section
	// that makes it true: the start where the task becomes a waiter on its set, the end where it takes the event or the
	// cancellation ending the park. Between an end and the next start the task holds or awaits its instance's run slot.
	// **A blocking wait inside a callback is not told**: the callback holds the instance's entry slot across it
	// (exclusive_thread), so its instance can take no task then anyway (servedInstance.parked).
	//
	// NEUTER, run (2026-11-30, darwin/arm64, -race): tell the start in runLiftTask's WAIT arm, before awaitEvent counts
	// the task a waiter, as the first build did. TestP3ServeIsSafeOnlyAtTheDefaultCeiling's calibration, then waiting
	// on its quiet place for one hello, failed 12 of 20 runs: in the gap the task read parked while the event its set
	// already held went uncounted, since quietState counts only sets with a waiter. A trace read the quiet place 3 µs
	// before the task took that event, its default trailers write completing.
	parking(start bool)
	// cancelDelivered is TASK_CANCELLED's delivery to the task's own callback (deliverPendingCancelLocked).
	cancelDelivered()
}

// cancelTransfer is upstream #726's hand-back of control from a cancelled callee to its canceller.
//
// At the pin (fcdecfa3, as since `2e7895c`, after #726), `request_cancellation` resumes a cancellable, ready implicit callback
// Thread synchronously. In #726's words, *"control flow deterministically transfers back as soon as the
// `callback` exits or blocks"*. wasmtime 49.0.2 does the same: `subtask_cancel` queues a `DeliverEvent` to a
// Thread in a cancellable wait and yields to it. A sync canceller then waits only if the subtask is still
// unresolved, and that wait is judged by the sync tail.
//
// Burroughs runs the callee on its own goroutine, so both halves of "transfers back" are explicit:
//   - **done** is closed when the callback that received TASK_CANCELLED returns, or when the task ends,
//     with `resolved` saying whether the task resolved by then;
//   - **ack** is closed by the canceller once it has judged. Until then, the callee's loop does not take
//     another step, as in the pin, where nothing resumes it during a sync canceller's tail.
//
// Without the ack, a callee that YIELDs on TASK_CANCELLED and resolves on its next event would race the
// judgement. Both oracles trap that case deterministically (`refread.reading`, `cancel, late child`).
//
// The transfer stays on the task once armed, and `handed` makes the hand-back one-shot. A canceller that
// reads it after the callee already handed back finds done closed, rather than finding nothing and never
// releasing a callee that waits for its ack.
type cancelTransfer struct {
	done     chan struct{}
	ack      chan struct{}
	handed   bool // guarded by asyncHandles.mu
	resolved bool // written before done is closed, read after
	ackOnce  sync.Once
	// resumes says the request resumes the callee now (ADR 0181): its implicit Thread was at its WAIT or YIELD arm
	// (`liftTask.atArm`) and no task held its instance's entry, the pin's `self.implicit_thread.cancellable and
	// self.implicit_thread.ready()` (def:Task.request_cancellation). An async canceller waits for the hand-back only
	// then. Written at the arming, under asyncHandles.mu, before the canceller reads it.
	resumes bool
	// blocked says the request does not resume the callee and its implicit Thread was not running at the arming: it
	// was blocked, in a wait or a suspension inside an entry, or at an arm whose entry another task holds. The pin
	// resumes no such Thread, so its sync canceller goes straight to `wait_until(subtask.resolved)`, judged by its sync
	// tail, and a sync canceller here waits for no hand-back either: a callee blocked inside an entry makes none until
	// that entry ends (grave #1775). Written with resumes.
	blocked bool
}

// markArm records that task's implicit Thread is at its WAIT or YIELD arm (`liftTask.atArm`, ADR 0181).
func (h *asyncHandles) markArm(task *liftTask) {
	h.mu.Lock()
	task.atArm = true
	h.mu.Unlock()
}

// armTransferLocked arms t's hand-back for a `subtask.cancel` that has just requested its cancellation, in
// the same critical section, so no delivery can fall between the two. Caller holds h.mu.
//
// The pin's `request_cancellation` resumes a cancellable, ready implicit callback Thread at once, and control
// returns to the canceller when that callback exits or blocks. **It is armed whether or not the callee is
// between entries**, and the callee hands back at its next delivery point. In the pin a STARTED callee is
// always parked when its caller runs, because the lower ran it until it blocked. Here the callee runs on its
// own goroutine and may still be finishing that first entry. Arming only between entries made `cancel-sync`
// trap in 1 of 20 runs, measured.
//
// The cost, stated: a callee blocked INSIDE a callback, which the pin would not resume, makes a sync
// canceller wait for that callback, bounded by subtaskCancelBound, where the pin goes straight to the sync
// tail. Other requesters (an embedder's context, ADR 0094's instance-wide request) never arm one: nothing
// would release the callee.
//
// `h` is the task's instance, whose entry a task other than this one may hold: then the callee is not ready, and the
// transfer does not resume it (`resumes`). A transfer that resumes lends the callee's next entry `chain`, the
// canceller's (`handBackChain`).
//
// **A task waiting to enter, which has never entered, is resumed too** (ADR 0182): the pin's INITIAL arm resumes it
// whatever holds the entry (def:Task.request_cancellation:"if self.state == Task.State.INITIAL:"), and `enterTask`'s
// wait ends on the request, so the task ends without entering and an async canceller answers its resolution inline.
//
// NEUTER, run: drop the second case, and TestACalleeThatWaitsToEnterStartsWhenItEnters' cancel-starting row reads 752,
// the async cancel answering BLOCKED.
func (t *liftTask) armTransferLocked(h *asyncHandles, chain *runChain, blocked bool) *cancelTransfer {
	if t.transfer == nil && t.state == liftPendingCancel {
		resumes := ((t.atArm && h.lift == nil) || (t.entering && !t.everEntered)) && !cancelNeverResumes
		t.transfer = &cancelTransfer{
			done: make(chan struct{}), ack: make(chan struct{}), resumes: resumes,
			blocked: !resumes && blocked,
		}
		if resumes {
			t.handBackChain = chain
		}
	}
	return t.transfer
}

// takeHandBackChain is the chain a resumed task's TASK_CANCELLED entry runs on (`handBackChain`), once, or nil.
func (h *asyncHandles) takeHandBackChain(t *liftTask) *runChain {
	h.mu.Lock()
	defer h.mu.Unlock()
	ch := t.handBackChain
	t.handBackChain = nil
	return ch
}

// release lets the callee's loop continue. Idempotent, so every exit path of the canceller may call it.
func (x *cancelTransfer) release() { x.ackOnce.Do(func() { close(x.ack) }) }

// handBack is the callee's half: after a TASK_CANCELLED callback returned (or the task ends, when ending
// is true), report whether the task resolved and, unless ending, wait for the canceller's judgement.
// Bounded by subtaskCancelBound, so a canceller that never judges cannot hold the callee forever.
func (h *asyncHandles) handBack(task *liftTask, ending bool) {
	if hook := afterCancelledCallback.Load(); hook != nil && !ending {
		(*hook)()
	}
	h.mu.Lock()
	x := task.transfer
	if x == nil || x.handed {
		h.mu.Unlock()
		return
	}
	x.handed = true
	x.resolved = ending || task.state == liftResolved
	task.handBackChain = nil // lent for the TASK_CANCELLED entry alone (ADR 0181)
	h.mu.Unlock()
	// **Control goes back to the canceller, so the callee's segment ends here** (F1), in #726's words *"as
	// soon as the callback exits or blocks"*. Its reader is dropped before the canceller is released: the
	// canceller's resumption waits on its fence, and this function then waits for the canceller.
	if h.threads != nil {
		fenceRelease(h.threads.get(task.threadIdx))
	}
	close(x.done)
	if ending {
		return
	}
	select {
	case <-x.ack:
	case <-time.After(subtaskCancelBound):
	}
}

// cancelLocked is definitions.py `Task.cancel` (def:Task.cancel): it resolves a task whose cancellation has
// been DELIVERED, with no result. Caller holds h.mu.
//
// The precondition is CANCEL_DELIVERED specifically, not "cancelled somehow" — a guest that calls
// `task.cancel` on a request it has not been handed yet is as wrong as one that calls it with no
// cancellation at all, and the model traps on both (`trap_if(state != CANCEL_DELIVERED)`). That is why
// liftState keeps the two cancel states apart.
//
// # The trap has two messages for the model's one condition, and the test caught me collapsing them
//
// `trap_if(state != CANCEL_DELIVERED)` is one predicate, but it covers two situations a reader needs to
// tell apart: a task **never cancelled** (the common case, and the Canonical ABI's own named rule, which
// wasmtime spells `TaskCancelNotCancelled` — *"task.cancel called by task which has not been
// cancelled"*), and a task with a cancel **requested but not yet delivered** (reachable only in the
// window this slice opened). A first draft used the second wording for both and
// `TestTaskCancelTrapsOnAnUncancelledTask` failed, because it asserts the ABI's rule by name. It was
// right to: a shared message would have reported the rare case's cause for the common case.
func (t *liftTask) cancelLocked() error {
	switch t.state {
	case liftCancelDelivered:
		// fall through to the resolution below
	case liftPendingCancel:
		return &interp.Trap{Reason: "task.cancel called by a task whose cancellation has not been " +
			"delivered yet (requested, not handed to the guest)"}
	default:
		return &interp.Trap{Reason: fmt.Sprintf(
			"task.cancel called by a task that has not been cancelled (task is %s)", t.state)}
	}
	// def:Task.cancel:"trap_if(self.num_borrows > 0)", after the state's trap as the model orders them (ADR 0198).
	//
	// NEUTER, run (2026-12-23, darwin/arm64): skip it, and TestAnAsyncCallsLendEndsWhereItsResolutionIsDelivered's
	// cancel-keep() reads 4 where wasmtime traps "borrow handles still remain at the end of the call".
	if err := t.lends.cancelled(); err != nil {
		return err
	}
	t.result = nil
	t.cancelledResolution = true
	t.resolveLocked()
	return nil
}

// resolveLocked is Task.State.RESOLVED's entry, by task.return or task.cancel: the state, and the close of the
// channel a caller past the implicit Thread's exit waits on (resolvedCh). Called under asyncHandles.mu, once,
// since both callers trap on a task already resolved.
func (t *liftTask) resolveLocked() {
	t.state = liftResolved
	if t.resolvedCh != nil {
		close(t.resolvedCh)
	}
}

// errExitedUnresolved is a callback task's implicit Thread returning EXIT before its task resolved (A2, #1698).
// It is not a trap. At fcdecfa3 a Thread's exit traps nothing (upstream 9ff90fd removed `Task.unregister_thread`'s
// `trap_if`), and the task stays unresolved until an explicit Thread of it resolves it, or for ever. So the
// caller's wait decides: runLiftTask returns this, and each caller of it waits in its own way
// (runLiftTaskToResolution, liftAsAsyncImpl).
var errExitedUnresolved = errors.New("component: the task's implicit thread exited before the task resolved")

// taskCancel implements `canon task.cancel` (0x05, definitions.py canon_task_cancel def:canon_task_cancel).
//
// # What changed, and why the previous comment could not stay
//
// This used to be a trap and a named refusal, and its comment said so as a *general* claim: *"Burroughs
// cannot cancel anything, so **every reachable call lands on that branch**, and implementing it is
// implementing the spec rather than deferring it."* The first clause was true and ADR 0094 falsified it;
// the trap is now one of two outcomes rather than the whole implementation. Repaired rather than
// annotated — a comment that names a constraint the code no longer embodies misdirects the next reader.
//
// The trap arm is unchanged and still the spec's, which is why only its reach narrowed: wasmtime spells
// the same rule `TaskCancelNotCancelled` — *"`task.cancel` called by task which has not been cancelled"*.
//
// # Why it had to land before the parity witness
//
// `wit-bindgen` emits a `TaskCancelOnDrop` guard for EVERY async export, so both committed guests import
// `[task-cancel]` — including the `single` guest, whose `compute` has nothing to do with cancellation.
// With 0x05 unbuilt, `isBuiltAsyncBuiltin` refused it and **neither guest could instantiate**, which
// blocked #864's value-carrying call and #857's parity readings. The guests never *call* it absent a
// cancellation; they only need it bound.
func taskCancel(h *asyncHandles) interp.CanonFunc {
	return func(c *interp.CanonCaller, _ []interp.Value) ([]interp.Value, error) {
		task := callerTask(h, c) // before h.mu: the lookup takes threadTable.mu
		h.mu.Lock()
		defer h.mu.Unlock()
		if task == nil {
			// Same discipline as task.return's: outside an async lift this is a guest error, not a no-op.
			return nil, &interp.Trap{Reason: "task.cancel called with no async lift task in flight"}
		}
		return nil, task.cancelLocked()
	}
}

// callerTask is the reference's `current_task()`, which is `current_thread().task` (#1013): the task of the
// Thread whose stack made the call, found through the record that stack carries. A sync lift's Thread has no
// task, so it answers nil, and `task.return`/`task.cancel` trap as the reference's `trap_if(not
// task.opts.async_)` does.
//
// **It replaces `asyncHandles.lift` as the caller's task.** That field is the instance's "current task",
// written by every entry, by the scheduler and by a waiter's re-take, and it was not the caller's. Traced on
// `yield-admits-entry`: a waiter's re-take restored a stale `h.lift` between another entry's `enterTask` and
// its slot, and that entry's `task.return` resolved a task already resolved. Only a caller with no Thread
// record (a core-level call bypassing the component) falls back to `h.lift`. Called without `h.mu` held.
//
// **A spawned agent's task is its record's** (#1336, ADR 0130's §5, row 2): its spawner's, because it is a thread
// of that task, found through the index its own stack carries. It never reads `h.lift`, which only slot holders
// write, so several agents executing at once each act on their own task and none on the instance's current one.
func callerTask(h *asyncHandles, c *interp.CanonCaller) *liftTask {
	if h.threads != nil {
		if rec := h.threads.current(c); rec != nil {
			return rec.task
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lift
}

// taskReturn's `res` and `resAt` are the instance's table of host-resource handles and its walker's type
// resolver, for an `own<R>` in the result (ADR 0136): the lift moves it out of `res` into the caller's table.
//
// **The result's codec type is resolved here, at bind, once per instance per built-in** (ADR 0144). It was resolved on
// every task.return, a walk of the declared result each time: a wit-bindgen guest's handle returns a
// `result<own<response>, error-code>`. It is a function of `resultT` alone, which the walk resolved and nothing writes
// after, and the closure is published with the instance, so its callers read it without a lock. A result the codec
// cannot carry still binds, and each call traps as it did, with the error kept from here.
//
// NEUTER, run (2026-11-30, darwin/arm64): resolve it inside the closure again, and
// TestTaskReturnLiftsByTheTypeItWasBoundWith lifts by the type the declaration was changed to after the bind, trapping
// "task.return for a string value has 1 flat value(s) left, want 2".
//
// **A result past MAX_FLAT_PARAMS flat values arrives as one pointer into the callee's memory** (#1701): the pin lifts
// it with `lift_flat_values(cx, MAX_FLAT_PARAMS, …)` (def:canon_task_return), whose spilled arm loads the result's
// tuple from there, after the alignment and bounds traps. Both are decided here at bind, from the result's type.
//
// NEUTER, run: never spill, and async/cross-abi-calls.wast:519's `task.return` of a 17-field tuple traps *"task.return
// for a u64 value has 0 flat value(s) left, want 1"*, and TestATaskReturnPastSixteenFlatValuesLoadsItsResult with it.
func taskReturn(h *asyncHandles, resultT *ValType, res *hostResources, resAt func(uint32) *hostResource) interp.CanonFunc {
	var resultCT canon.Type
	var resultErr error
	resultSpills := false
	if resultT != nil {
		resultCT, resultErr = canonTypeOf(*resultT)
		if n, ok := flatWords(*resultT); ok && n > maxFlatParams {
			resultSpills = true
		}
	}
	return func(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		// The CALLER's task, the reference's `current_task()` (#1013), looked up before h.mu. **Before the lift
		// now** (ADR 0136), which is the reference's order too (def:canon_task_return:"task = current_task()"):
		// an own in the result moves into the table of the task's caller, so the lift needs the task.
		task := callerTask(h, c)
		if task == nil {
			return nil, &interp.Trap{Reason: "task.return called with no async lift task in flight"}
		}

		// **The lift happens here, before the lock and before `Task.return_`'s equivalent** — the order the
		// model uses (definitions.py:canon_task_return:"result = lift_flat_values(cx, MAX_FLAT_PARAMS," lifts, then def:canon_task_return:"task.return_(result)" calls `task.return_`). It reads guest memory,
		// so it must not hold `h.mu`: a read can fail, and §4 B-MM-3's rule is that a critical section
		// holds no operation that can block or reach out of the engine.
		//
		// `c` was `_` until #903, which is the same smell it is everywhere else in this package: the caller
		// is the memory, so a canon function that ignores it is a canon function that cannot touch the
		// guest's heap. Here it could not lift its own argument.
		var lifted *canon.Value
		if resultT != nil {
			words := args
			if resultSpills && resultErr == nil {
				loaded, lerr := loadSpilledFlat(guestHeap{c}, "task.return", "result", resultCT, args)
				if lerr != nil {
					return nil, lerr
				}
				words = loaded
			}
			v, err := liftTaskReturnAs(c, resultCT, resultErr, words, ownsInto(task.held, res, resAt))
			if err != nil {
				return nil, err
			}
			lifted = &v
		}

		h.mu.Lock()
		// definitions.py `Task.return_` traps on an already-resolved task (def:Task.return_). Burroughs had no such
		// check, because with no cancellation a task reached RESOLVED exactly once — through here. A
		// cancelled task is resolved by `task.cancel`, so a `task.return` after it is now reachable and is
		// a guest error: the guest was told its task was cancelled and returned a value anyway.
		if task.state == liftResolved {
			h.mu.Unlock()
			return nil, &interp.Trap{Reason: "task.return called on a task that is already resolved"}
		}
		// def:Task.return_:"trap_if(self.num_borrows > 0)": a borrow a cross-component caller lent this task, still
		// held in this instance's table when it returns, traps the return (ADR 0198). It reads the callee's
		// hostResources.mu, a leaf lock, under h.mu.
		//
		// NEUTER, run (2026-12-23, darwin/arm64): skip it, and the lane's async/drop-cross-task-borrow:309 returns where
		// the suite asserts "borrow handles still remain at the end of the call".
		if err := task.lends.returned(); err != nil {
			h.mu.Unlock()
			return nil, err
		}
		task.result = append([]interp.Value(nil), args...)
		task.lifted = lifted
		task.cancelledResolution = false
		task.resolveLocked()
		hook, resolved := task.onReturn, liftResult{flat: task.result, lifted: lifted}
		h.mu.Unlock()
		// **An exclusive call answered here gives up its embedder claim here, before the task runs on** (grave
		// #1760). The caller's goroutine gives it up too, once it reads the resolution, but the task may suspend first:
		// ADR 0178's judgement then counted the call's implicit Thread as one the call waits for, read the store at
		// rest, and locked it. On main that release was the caller's only, and a task that returns and then suspends
		// reached the window (answered-then-suspends.wat; during-sync-scheduling-candidates.wast:304's `setup`).
		//
		// NEUTER, run (2026-12-18, darwin/arm64): drop this, and
		// TestAnAnsweredCallsTaskThatSuspendsLeavesTheStoreRunning's `get` is refused on "deadlock detected" in 5 of 5
		// runs, held and unheld, and the lane's during-sync-scheduling-candidates:305 and :309 lock the instance in 5
		// of 5, where each row asserts a return.
		if task.answeredAtReturn && h.threads != nil {
			h.threads.releaseEmbedderClaim(task.threadIdx)
		}
		// **The caller is answered here, at the return, not at the task's exit** (ADR 0136): `Task.return_`
		// calls `on_resolve` before it marks the task RESOLVED (def:Task.return_), and the callee then runs on in
		// the same callback. The resolution is recorded first, under h.mu, so a second `task.return` from
		// another agent traps above rather than answering twice. The hook runs with no engine lock held, since
		// a cross-component caller's result store may wait for its instance's run slot.
		//
		// NEUTER, run: skip the hook, and TestACrossComponentCallerIsResolvedAtTaskReturn's early and later rows
		// hang in both gate states, as on main, while at-exit still reads 69895, and
		// TestAHostCallIsAnsweredAtTaskReturnWhileTheTaskRuns is never answered.
		if hook != nil {
			hook(resolved, h.callerRecord(c))
		}
		return nil, nil
	}
}

// callerRecord is the Thread record of the agent making a canon call, or nil for an instance with no Thread
// table or a caller with no record.
func (h *asyncHandles) callerRecord(c *interp.CanonCaller) *cmThread {
	if h.threads == nil {
		return nil
	}
	return h.threads.current(c)
}

// ownLift lifts an `own<R>` a flat value carries at handle index idx, returning the value the lift produces
// (def:lift_own). ct is the own's type as canonTypeOf gives it, whose RT is the resource's type index.
type ownLift func(ct canon.Type, idx int32) (canon.Value, error)

// ownsInto is the own lift for a task whose caller holds the table `to`, over the callee's table `from`
// (ADR 0136): the handle leaves `from` with the pin's four traps (def:lift_own, which `give` applies) and is
// minted into `to` (def:add_own), and the value carries its index there, the guest heap's convention for
// an own (canon.StoreVia's KindOwn). nil when `to` is: a caller with no table cannot be handed an own, and
// liftFlatValue refuses one by name.
func ownsInto(to, from *hostResources, resAt func(uint32) *hostResource) ownLift {
	if to == nil || from == nil || resAt == nil {
		return nil
	}
	return func(ct canon.Type, idx int32) (canon.Value, error) {
		t := resAt(uint32(ct.RT))
		if t == nil {
			return canon.Value{}, fmt.Errorf("%w: task.return's result carries an own of type %d, which this "+
				"engine did not resolve to a host resource type; only a host resource's own crosses to the host",
				ErrUnsupportedForm, ct.RT)
		}
		// A guest-defined type resolves since ADR 0188, and its own moves on a sync call's arm only: the async arm
		// stays refused by name until it is witnessed there (ADR 0198's point 5, #1869).
		if t.guest != nil {
			return canon.Value{}, fmt.Errorf("%w: task.return's result carries an own of a guest-defined resource, "+
				"which an async call does not move yet (#1869)", ErrUnsupportedForm)
		}
		moved, err := from.give(t, idx, to)
		if err != nil {
			return canon.Value{}, err
		}
		return canon.Own(ct.RT, uint32(moved)), nil
	}
}

// ownsRefused is the own lift for a call whose caller holds no table, an embedder's call of a sync export, over the
// callee's table `from` (#1763). It applies def:lift_own's traps before it refuses the own by name, because the model's
// lift reads the handle before anything is handed on: an index the table does not hold, a handle of another resource
// type, one lent to a call in progress, or a borrow, is the guest's fault and traps. A handle that passes is left in
// the table, since no caller can take it, and refused as liftFlatValue refuses an own with no lift. nil when `from`
// or `resAt` is, so the refusal is liftFlatValue's own.
//
// NEUTER, run: answer nil here, and the component-model lane's resources/handle-table.wast:324 is declined again
// where the suite asserts the wrong type's trap.
func ownsRefused(from *hostResources, resAt func(uint32) *hostResource) ownLift {
	if from == nil || resAt == nil {
		return nil
	}
	return func(ct canon.Type, idx int32) (canon.Value, error) {
		if t := resAt(uint32(ct.RT)); t != nil {
			from.mu.Lock()
			h, err := from.table.Get(int(idx))
			switch {
			case err != nil:
				err = &interp.Trap{Reason: fmt.Sprintf("an own result: unknown handle index %d: the callee's table "+
					"holds no handle there (def:lift_own:\"h = cx.inst.handles.remove(i)\")", idx)}
			case h.RT() != t.rt:
				err = &interp.Trap{Reason: fmt.Sprintf("an own result: handle index %d used with the wrong type: it "+
					"holds another resource type than the %s the result names (def:lift_own:\"trap_if(h.rt is not "+
					"ownt.rt)\")", idx, t.name)}
			case h.Lends() != 0:
				err = &interp.Trap{Reason: fmt.Sprintf("an own result: handle index %d is lent to a call in progress "+
					"(def:lift_own:\"trap_if(h.num_lends != 0)\")", idx)}
			case !h.Own():
				err = &interp.Trap{Reason: fmt.Sprintf("an own result: handle index %d is a borrow, not an own "+
					"(def:lift_own:\"trap_if(not h.own)\")", idx)}
			}
			from.mu.Unlock()
			if err != nil {
				return canon.Value{}, err
			}
		}
		return canon.Value{}, fmt.Errorf("%w: an own<%d> result, and its caller has no table to move it into: an own "+
			"leaves a task.return only for a host call (ADR 0136)", ErrUnsupportedForm, ct.RT)
	}
}

// liftTaskReturnAs lifts `task.return`'s flat arguments into a component value of type `ct`, or traps with `err`, the
// error converting the declared result to `ct`. Both are resolved by the caller: `taskReturn`'s, at bind (ADR 0144).
// This was `liftTaskReturnValue(c, vt, …)`, which converted the declared result on every call; that form is now the
// tests' (taskreturnlift_test.go), since no engine path calls it.
//
// # Scope: what a FLAT lift can carry without a per-element load
//
// Every one-word kind — `bool`, the eight integers, `f32`/`f64`, `char` — is lifted by the codec's one
// scalar flat lift, and a `string` is a `(ptr, len)` pair whose bytes are read through the codec's one
// string lift. This paragraph went on to say that a list, a variant and a record refuse by name, for want of
// a per-element load. Each has since gained an arm in `liftFlatValue` over the codec's own framing (the
// variant last, #1320), so what still refuses by name is what that function's default arm reaches: any kind
// with no arm there.
//
// # Why every scalar, and not just the one a fixture drives
//
// This function handled `u32` alone when it landed, because `u32` is what every committed guest returns.
// That was a **regression the moment it shipped**, and guest-driven scope does not excuse it: before the
// eager lift, a non-`u32` scalar from an async *cross-component* child resolved through
// `crossComponentValue`, which has arms for bool, the eight integers and the two floats. An eagerly
// lifted value takes precedence over the flat words, so those arms became unreachable for the async path
// and a conforming child returning `bool` would have **trapped** where it used to work.
//
// No committed fixture returns one, so nothing caught it — the same blindness that let the late lift
// survive, one layer along. The arms are added because the set is *closed and small*, not because a guest
// asked: a partial switch over a complete enum is a defect waiting for its first caller.
//
// It deliberately does not build a second lift path: every indirect read goes through
// `canon.LoadStringFromRange`, which is the function the codec's own two arms call and the differential's
// string fixtures verify.
//
// `owns` is the own lift (ADR 0136): an `own<R>` anywhere in the result is lifted through it, and refused by name
// when it is nil.
func liftTaskReturnAs(c *interp.CanonCaller, ct canon.Type, err error, args []interp.Value, owns ownLift) (canon.Value, error) {
	if err != nil {
		return canon.Value{}, &interp.Trap{Reason: fmt.Sprintf(
			"task.return declares a result this engine's Canonical ABI cannot lift: %v", err)}
	}

	// **The arity check moved to the end**, because a record's flat form is its fields' concatenated and
	// so the expected count is no longer a property of the top-level kind alone. The walk reports how
	// many words it consumed and this compares that to what arrived — which is a stronger check than the
	// old per-kind `want(n)`: it catches a record whose fields consumed too few words as well as a
	// scalar handed too many.
	v, used, err := liftFlatValue(guestHeap{c}, "task.return", ct, args, owns)
	if err != nil {
		return canon.Value{}, err
	}
	if used != len(args) {
		return canon.Value{}, &interp.Trap{Reason: fmt.Sprintf(
			"task.return for a %s result consumed %d flat value(s) of the %d that arrived", ct, used, len(args))}
	}
	return v, nil
}

// liftFlatValue lifts one value from the head of `words`, returning it and the count it consumed. Any
// bytes a word points at are read through `h`.
//
// **Two callers, so the heap and the label are parameters** (ADR 0103). `task.return` lifts its results
// through the callee's `CanonCaller`. A sync cross-component lower lifts its arguments through the
// CALLER's: the same codec over a different memory. `label` names which, so a fault says whose value it
// was; it read "task.return" unconditionally while that was the only caller. This was
// `liftResultValue(c, …)`.
//
// # Why this recurses, and why the arity check had to move
//
// It was a switch over the result's own kind, each arm asserting `len(args) == n` for its own `n`. A
// record broke that shape: its flat form is **the concatenation of its fields'**
// (CanonicalABI.md `lift_flat_record`), so the word count is a property of the whole tree rather than of
// the top-level kind, and a field consumes from wherever the previous one stopped. Extending the old
// shape would have meant a record arm that reimplemented the string and list arms to consume their
// words — which is how a codec grows two of itself.
//
// So the arity check became "the walk consumed exactly what arrived", asserted once by the caller. That
// is strictly stronger than the per-arm version: it catches a record whose fields together consumed too
// few words, which no per-kind count could see.
//
// **Everything here reads guest memory NOW.** The guest resumes after `task.return` and may reuse
// anything a field points at, which is the whole reason the lift is eager — and it compounds for a
// record, where several fields may point into memory independently.
//
// `owns` lifts an `own<R>` (ADR 0136), and is nil for a caller that has no table to move one into.
func liftFlatValue(h canon.ReadHeap, label string, ct canon.Type, words []interp.Value, owns ownLift) (canon.Value, int, error) {
	want := func(n int) error {
		if len(words) < n {
			return &interp.Trap{Reason: fmt.Sprintf(
				"%s for a %s value has %d flat value(s) left, want %d", label, ct, len(words), n)}
		}
		return nil
	}
	args := words

	switch ct.Kind {
	// Every one-word kind — bool, the eight integers, the two floats, char, and flags (ADR 0116) — goes
	// through the codec's **one** scalar flat lift. Delegated rather than restated: `canon.LiftFlatScalar` is
	// the function `liftFlat` reaches for every scalar, so the differential against `definitions.py` over
	// `gen/cases.json` is its oracle, and these arms are verified against the model rather than against a
	// table. Restating them here is what produced the `u32`-only regression in the first place.
	case canon.KindBool, canon.KindU8, canon.KindU16, canon.KindU32, canon.KindU64,
		canon.KindS8, canon.KindS16, canon.KindS32, canon.KindS64,
		canon.KindF32, canon.KindF64, canon.KindChar, canon.KindFlags:
		if err := want(1); err != nil {
			return canon.Value{}, 0, err
		}
		// `Bits` and not `Int32()`: the lift is defined on the unsigned word (definitions.py's iterator
		// yields one, and `char`'s trap depends on it), and a 64-bit kind needs all 64 bits. Narrowing is
		// the codec's business, per kind, where `flattenType` says how wide the word is.
		sv, lerr := canon.LiftFlatScalar(ct, args[0].Bits)
		if lerr != nil {
			// A `char` outside the Unicode scalar range is the reachable case, and it is a **guest fault**:
			// the model traps there (def:convert_i32_to_char), so this does too.
			return canon.Value{}, 0, &interp.Trap{Reason: fmt.Sprintf(
				"%s's %s value: %v", label, ct.Kind, lerr)}
		}
		return sv, 1, nil

	case canon.KindString:
		// Two flat words, `(ptr, byte-length)`. **Read now**, which is the whole point: the guest resumes
		// after this call and may reuse the buffer.
		if err := want(2); err != nil {
			return canon.Value{}, 0, err
		}
		ptr := int(uint32(args[0].Int32()))
		n := int(uint32(args[1].Int32()))
		v, lerr := canon.LoadStringFromRange(h, ptr, n)
		if lerr != nil {
			// A guest's own (ptr, len) failing the model's traps is a guest fault, not an engine error —
			// it traps, as `load_string_from_range` does (def:load_string_from_range:"trap_if(byte_length > MAX_STRING_BYTE_LENGTH)").
			return canon.Value{}, 0, &interp.Trap{Reason: fmt.Sprintf("%s's string value: %v", label, lerr)}
		}
		return v, 2, nil

	case canon.KindList:
		// Two flat words, `(ptr, count)` — **not** a byte length, which is `string`'s second word. The
		// two kinds flatten to the same shape and mean different things by it, which is why they are
		// separate arms rather than one that reads "two words".
		//
		// **Read now**, for `string`'s reason and more sharply: the guest resumes after this call and may
		// reuse both the element backing *and* anything a nested element points at.
		if err := want(2); err != nil {
			return canon.Value{}, 0, err
		}
		if ct.Elem == nil {
			// A list type with no element type is malformed rather than unmodeled. It cannot arrive from
			// the bridge, which refuses one; checked because this is where a nil would be dereferenced.
			return canon.Value{}, 0, &interp.Trap{Reason: label + " declares a list with no element type"}
		}
		ptr := int(uint32(args[0].Int32()))
		count := int(uint32(args[1].Int32()))
		// **The framing is the codec's and the element load is injected** — the same shape the lowering
		// side uses (`canon.StoreListIntoRange` with `canon.StoreVia`), now with the mirror pair. So the
		// stride, the span's single bounds check, the overflow guard on count×element-size and the
		// alignment trap are all the verified framing rather than a loop written here, and
		// `list<string>` works the day a guest returns one without this arm changing.
		v, lerr := canon.LoadList(h, ptr, count, *ct.Elem, func(at int) (canon.Value, error) {
			return canon.LoadVia(h, *ct.Elem, at)
		})
		if lerr != nil {
			// A guest's own `(ptr, count)` failing the model's traps is a guest fault, not an engine
			// error — it traps, as `load_list`'s alignment and bounds checks do
			// (def:load_list_from_range:"trap_if(ptr != align_to(ptr, alignment(cx, elem_type)))" and the span
			// check), and as the string arm above does for the same class of defect.
			return canon.Value{}, 0, &interp.Trap{Reason: fmt.Sprintf("%s's %s value: %v", label, ct, lerr)}
		}
		return v, 2, nil

	case canon.KindRecord:
		// `lift_flat_record`: each field lifted in declared order from the words the previous one left,
		// so the fields consume **consecutive** slots and the record's count is their sum. No join and
		// no draining, unlike a variant — every word belongs to exactly one field.
		//
		// A despecialized **tuple** arrives here too, which is why there is no tuple arm.
		if len(ct.Fields) == 0 {
			// Unreachable: the decoder refuses an empty record and the bridge refuses one too. Checked
			// because `canon.Record` would refuse it with a message about layout, three frames down from
			// the thing a reader is looking at.
			return canon.Value{}, 0, &interp.Trap{Reason: label + " declares a record with no fields"}
		}
		fields := make(map[string]canon.Value, len(ct.Fields))
		used := 0
		for i := range ct.Fields {
			fv, n, ferr := liftFlatValue(h, label, ct.Fields[i].Type, args[used:], owns)
			if ferr != nil {
				// Wrapped with the field's name, so a trap several fields in says which one rather than
				// just naming the record.
				var tr *interp.Trap
				if errors.As(ferr, &tr) {
					return canon.Value{}, 0, &interp.Trap{Reason: fmt.Sprintf(
						"%s's %s value, field %q: %s", label, ct, ct.Fields[i].Name, tr.Reason)}
				}
				return canon.Value{}, 0, ferr
			}
			fields[ct.Fields[i].Name] = fv
			used += n
		}
		// Through `canon.Record` rather than built positionally, so the constructor's exact-key and
		// structural-type checks run on the lift path too. The fields were produced in descriptor order
		// and are immediately re-keyed by label, which looks redundant and is not: it is the one place a
		// lift's own output is checked against the declared type rather than assumed to match it.
		rv, rerr := canon.Record(ct, fields)
		if rerr != nil {
			return canon.Value{}, 0, &interp.Trap{Reason: fmt.Sprintf(
				"%s's %s value: %v", label, ct, rerr)}
		}
		return rv, used, nil

	case canon.KindVariant, canon.KindOption, canon.KindEnum:
		// A variant, and so a `result`, and ADR 0116's `option` and `enum`, which despecialize to one (#1320).
		// This arm was missing, so a `result` from an async-lifted export trapped at its `task.return` where
		// wasmtime 49.0.3 runs it: wasi:cli/run@0.3.0's own `run` returns one.
		//
		// **The framing is the codec's**: `canon.LiftFlatVariant` reads the case index, coerces each joined slot
		// back to the payload's own flat type (def:lift_flat_variant, over def:join's slot types) and drains the
		// slots the case does not fill, and the model heap's flat lift goes through it too, so the differential
		// against definitions.py verifies it. The payload is lifted by this function, recursively, so a payload
		// that is a string, a list, a record or another variant reads guest memory **now**, as those arms do.
		//
		// Witnessed by TestTaskReturnLiftsAVariantAsWasmtimeDoes (task-return-variant.reading) and
		// TestARunReturningAResultThroughTaskReturnExitsAsWasmtimeDoes (task-return-run.reading). NEUTER this
		// arm and the run specimen traps "liftFlatValue has no arm for kind variant" again.
		bits := make([]uint64, len(args))
		for i := range args {
			bits[i] = args[i].Bits
		}
		v, used, lerr := canon.LiftFlatVariant(ct, bits, func(pt canon.Type, ws []uint64) (canon.Value, int, error) {
			pw := make([]interp.Value, len(ws))
			for i, w := range ws {
				pw[i] = interp.Value{Bits: w}
			}
			return liftFlatValue(h, label, pt, pw, owns)
		})
		if lerr != nil {
			// A payload's own trap is already a trap naming the payload; anything else is the framing's, which
			// is a guest fault for the reachable cases (a case index past the cases, too few words) and is
			// reported as one, as the record arm's constructor failure is.
			var tr *interp.Trap
			if errors.As(lerr, &tr) {
				return canon.Value{}, 0, &interp.Trap{Reason: fmt.Sprintf("%s's %s value: %s", label, ct, tr.Reason)}
			}
			return canon.Value{}, 0, &interp.Trap{Reason: fmt.Sprintf("%s's %s value: %v", label, ct, lerr)}
		}
		return v, used, nil

	case canon.KindOwn:
		// One flat word, the handle's index in the callee's table (ADR 0136, E2-in-a). `owns` moves it to its
		// caller's table, so it is lifted where the pin lifts it, inside `task.return` (def:lift_own:"h =
		// cx.inst.handles.remove(i)"), and a `result<own<R>, E>` reaches a host caller with its own already
		// out of the guest's hands. A caller with no table is refused by name rather than handed the guest's
		// index, which would name whatever its own table holds there. CallValues refuses an async export's such
		// signature before the call, and the cross-component adapter refuses it at bind (#1281). A sync export's
		// one-word own reaches here after its call, and CallValues passes ownsRefused, which traps a handle the
		// model's lift would trap before it refuses the rest (#1763). This said CallValues refused every such
		// signature before the call, which a sync export's never was.
		//
		// NEUTER, run: refuse every own here, and TestAHostCallIsAnsweredAtTaskReturnWhileTheTaskRuns' call ends
		// before it is answered, its task.return trapping on this refusal (the variant arm makes it a trap).
		if err := want(1); err != nil {
			return canon.Value{}, 0, err
		}
		if owns == nil {
			return canon.Value{}, 0, fmt.Errorf("%w: %s carries an own<%d>, and its caller has no table to move it "+
				"into: an own leaves a task.return only for a host call (ADR 0136)", ErrUnsupportedForm, label, ct.RT)
		}
		v, err := owns(ct, args[0].Int32())
		if err != nil {
			return canon.Value{}, 0, err
		}
		return v, 1, nil

	default:
		// Reached by a kind with no arm above. The variant family left this arm with #1320, so the sentence
		// that stood here naming it is gone, for the reason the rest of this comment gives.
		//
		// **This message has now been wrong twice, in opposite directions, and both are worth naming.**
		// It first said "this engine lifts scalars and string" while only `u32` was handled, which made
		// it false for every other scalar. It was then accurate, and said a compound "needs a
		// per-element load the codec does not yet expose — the mirror of the per-element store
		// canon.StoreList takes". That became false when `canon.LoadList` landed with exactly that
		// injected load, and the message kept sending readers to look for a capability that existed.
		//
		// **And a THIRD time, which is why the current wording names no mechanism at all.** The second
		// repair said a compound "needs canon.LoadVia to compose it" — accurate for a variant, and
		// false for a record from the moment `LoadVia` gained its record arm, which was one slice
		// earlier than this one. Three wrong versions of one sentence, each wrong because it described
		// a *state of the engine* that then changed.
		//
		// **And a FOURTH time, through the forwarding itself.** The third repair forwarded the reader to
		// `canon.LoadVia`'s refusal and listed the kinds with an arm here. ADR 0116 gave `LoadVia` its
		// variant arm and gave this switch flags, so the refusal it forwarded to no longer refuses a
		// variant, and the list missed a kind. A forward is a description of where the limit lives, and
		// that moved too.
		//
		// So this names only what is true by construction and lists nothing: the kinds this arm reaches
		// are the ones with no arm above.
		return canon.Value{}, 0, &interp.Trap{Reason: fmt.Sprintf(
			"%s declares a %s value, which this engine does not lift from flat values: liftFlatValue "+
				"has no arm for kind %s, and the kinds it lifts are the ones it has an arm for", label, ct, ct.Kind)}
	}
}

// task.return context storage lives on the liftTask, not the caller's stack. This corrects the slice-1
// placement (ADR 0050 / #739's per-caller judgment, recorded in async_context.go) for the async-lift case
// ONLY: a sync caller IS a stack, so its placement stays on the stack; the async-lift loop is the case that
// separates caller from stack, because it spans multiple stack-creating calls, so its storage must outlive
// any one of them or #788's context-survival invariant fails. Dated disposition, not an unremarked change
// (same form as the asyncLowerImpl and stream.write-consumer notes on #739). This is also the state the S-1
// correction was circling: a callback lift captures no continuation stack, but it carries state that
// outlives any single call, and the task is where that state lives.

// The stackless (callback) async-lift ABI — the second async guest's tier (ADR 0086's deferred
// stackless-vs-stackful choice, settled guest-driven: the Rust p3 toolchain emits
// `(canon lift ... async (callback ...))`, so that is what the engine implements; stackful stays deferred
// to a guest that stackfully lifts one). This file starts with the piece the whole dispatch turns on: the
// decode of the packed i32 the callback returns.

// callbackCode is the async-lift callback's dispatch code — the low nibble of the packed i32 the callback
// returns (definitions.py `CallbackCode`, def:CallbackCode). EXIT means the task resolved; YIELD is a
// cooperative yield with no set; WAIT means the task is blocked on the waitable set whose index is packed
// in the high bits. The code is exactly what distinguishes "done" from "waiting on set si" from "yield" —
// so it is decoded and range-checked, never masked-and-assumed.
type callbackCode uint32

const (
	callbackExit    callbackCode = 0 // task resolved (the guest's `run` happy path)
	callbackYield   callbackCode = 1 // cooperative yield
	callbackWait    callbackCode = 2 // blocked on waitable set `si`
	callbackCodeMax callbackCode = callbackWait
)

// unpackCallbackResult decodes the callback's packed i32 return into its dispatch code and waitable-set
// index (definitions.py `unpack_callback_result`, def:unpack_callback_result): `code = packed & 0xf`, and the
// waitable-set index is `packed >> 4`. A code above MAX traps — the guard a dispatch that masks instead of
// range-checks would skip, and the reason the pin covers out-of-range codes and not only the happy path.
// Pinned byte-exact against the model: fixtures.json `callback_result`.
func unpackCallbackResult(packed uint32) (callbackCode, uint32, error) {
	code := callbackCode(packed & 0xf)
	if code > callbackCodeMax {
		return 0, 0, &interp.Trap{Reason: fmt.Sprintf(
			"async-lift callback returned code %d, above max %d (EXIT/YIELD/WAIT)", uint32(code), uint32(callbackCodeMax))}
	}
	return code, packed >> 4, nil
}

// liftParkBound bounds one park (#871). **Its expiry is a named outcome, not a hang** — the same
// principle as `ciwatch.sh`'s `unfinished` verdict: a wait that can end in silence reports "still
// waiting" as though it were "nothing to report".
//
// It is a `var` solely so a witness can shorten it; nothing in the engine reassigns it. The value is a
// backstop for a guest or host that never resolves, not a scheduling parameter, so it is deliberately far
// above any legitimate wait — [[an-unasserted-distance-is-the-vacuum]] cuts the other way here, since a
// bound close to real waits would fire on load rather than on a defect.
var liftParkBound = 30 * time.Second

// liftParkBoundReached is called each time a park's bound is reached, once the park has asked whether a waker keeps it,
// with that answer (true: the bound re-arms; false: the park expires) and no lock held. It is nil in the engine, and a
// `var` solely so a witness can read a park's decision at its bound (ADR 0148's row 5, and its arm at the ceiling): a
// place no guest can show and no duration can stand in for.
var liftParkBoundReached func(rearmed bool)

// `liftEntryBound` lived here and is DELETED. It bounded how long an async-lift entry waits for the
// instance's execution slot, trapping on expiry to turn a self-re-entering lift's deadlock into a named
// refusal. Removed on the chair's review of #882: **its only subject is unreachable** (see enterTask —
// `CanonCaller` has no guest entry but a depth-budgeted `Realloc`, and no host impl holds the instance),
// and it cost a false trap, since ordinary contention expired it and the message blamed self-re-entry.
// Entry contention now waits, as the model's backpressure does.

// ErrLiftParkExpired is a park that reached its bound with no event. Its own error rather than a generic
// trap, because the two readings a caller needs to separate are *"the guest is wrong"* and *"nothing ever
// resolved the thing it waited for"*, and only the second is this.
var ErrLiftParkExpired = errors.New("component: async-lift park expired with no event")

// afterParkTake is a test seam, nil outside tests. awaitEvent calls it after a park has taken its event and released
// the instance's lock, before it returns, so a witness can hold open the window in which the park's deferred cleanup
// has not yet run. TestATakenParkIsNotAtRest sets it. Atomic, because a goroutine left from an earlier test may read
// it.
var afterParkTake atomic.Pointer[func()]

// afterCancelledCallback is a test seam, nil outside tests. handBack calls it when a TASK_CANCELLED callback has
// returned and before control goes back to the canceller, so a witness can hold open the hand-back window, in which the
// callee instance's slot is free and its scheduler may run its ready queue. TestAThreadReadiedInACancelWaitsForItsCaller
// sets it. Atomic, because a goroutine left from an earlier test may read it.
var afterCancelledCallback atomic.Pointer[func()]

// awaitEvent parks until a member of waitable set `si` has a pending event, then delivers it (#871).
//
// # This is the stackless park, and it is not waitableSetWait
//
// The guest's frame is gone: it returned WAIT rather than blocking. So **no agent is blocked here** — the
// wait is on the Go goroutine that called the async-lifted export, which is the caller waiting for its own
// call to resolve. `waitableSetWait` is the other park, where the guest's frame stays alive inside a
// `c.Blocking` excursion and the *agent* is marked blocked. Same observable behaviour, different mechanism,
// and the reason they cannot share an implementation (#871's recon).
//
// The readiness test is the SAME `set.pendingEventLocked()` the other park and `waitable-set.poll` use, so
// an event delivered through a callback re-entry is byte-for-byte the one a parked `wait` would have got.
// A second readiness notion is the defect this shares its predicate to avoid.
//
// # The park is CANCEL-AWARE, and this is where the model puts that (def:WaitableSet.wait_from_callback)
//
// `wait_from_callback`'s readiness is *"has_pending_event() **or** task.has_pending_cancel()"*, and on
// waking it prefers the cancel: `if deliver_pending_cancel(): return (TASK_CANCELLED, 0, 0)`. So the WAIT
// path's cancellation check lives **inside the wait**, not in the lift loop.
//
// **ADR 0094's first draft got this wrong**, and the error is worth stating because it is a reading
// method and not a slip: I read `canon_lift`, found one `deliver_pending_cancel` at its top and a second
// in its YIELD arm, and concluded from their absence in the WAIT arm that the WAIT path had no check —
// *"a cancel arriving while the guest is parked on a waitable set is not delivered by this loop at all"*.
// That inference required `wait_from_callback` to be cancel-blind, which I never checked. **The model
// distributes the mechanism across the two functions**, and the consequence of believing otherwise is not
// a latency difference but a hang: a task parked on a set nothing will ever resolve is exactly the task a
// host cancels, so a cancel-blind park makes cancellation unreachable in its main case. Measured as that
// hang on #887's first run. *Don't derive a follow-up from your own reasoning* — read the site.
//
// The task is a parameter for this reason alone: the readiness predicate is about the TASK's state as
// much as the set's, and the previous signature could not express that.
func (h *asyncHandles) awaitEvent(task *liftTask, si uint32, bound time.Duration) (event, error) {
	// **A watching host caller is told the park's start and its end** (ADR 0148), each in the critical section that
	// makes it true, so whoever reads the instance under its lock finds the task parked exactly while it is a waiter on
	// its set with nothing taken: the start where the set counts it as a waiter, and the end where it takes the
	// cancellation or the event that ends the park. Every other way out tells the end on the way out. watched is
	// whether a start was told and its end is owed.
	watched := false
	defer func() {
		if watched {
			task.watch.parking(false)
		}
	}()
	deadline := time.NewTimer(bound)
	defer deadline.Stop()

	// num_waiting, so waitable-set.drop traps on a set this loop is parked on. The model counts in
	// `wait_from_callback` (def:WaitableSet.wait_from_callback) exactly as it does in `wait`, so the stackless park is a waiter
	// too — counting only the blocking excursion would make drop's trap depend on which park the guest
	// used. Resolved once, outside the loop, so a re-check pass does not double-count.
	h.mu.Lock()
	set0, ok0 := handleAt[*waitableSet](h, si)
	if !ok0 {
		h.mu.Unlock()
		return event{}, &interp.Trap{Reason: fmt.Sprintf(
			"async-lift WAIT named handle %d, which is not a waitable set", si)}
	}
	set0.waiting++
	task.parked = set0 // ADR 0178's mark: a deadlock scan reads this park's readiness through it
	if task.watch != nil {
		watched = true
		task.watch.parking(true)
	}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		set0.waiting--
		task.parked = nil
		h.mu.Unlock()
	}()
	// The park has written its mark and holds no run slot (the WAIT arm released it), so the store may now be at
	// rest (ADR 0178).
	//
	// NEUTER, run: drop this ask, and TestADeadlockWhoseLastRestIsACallbackParkTraps misses its bound, its last
	// actor to come to rest this park. The lane's rows are silent, their last rest a stackful wait.
	h.askDeadlock()

	// **One context request per park, enforced by taking the channel out of the select afterwards.** A
	// `Done()` channel stays closed, so a case that re-selected on it would spin: the ordinary path exits
	// the loop on the next pass (the delivery), but a *refused* request — the task is already past
	// running — leaves the loop running with a permanently ready case. A flag rather than nilling
	// `task.ctx` because the context is the caller's and this function does not own it.
	requested := false

	// The task's own fault channel: a trap routed to this task ends the WAIT (ADR 0101's Option A, point 7).
	// Nil, so never ready, for an instance with no Thread table.
	var owner *cmThread
	var faulted <-chan struct{}
	if h.threads != nil {
		owner = h.threads.get(task.threadIdx)
		faulted = h.threads.faultChan(owner)
	}

	for {
		h.mu.Lock()
		set, ok := handleAt[*waitableSet](h, si)
		if !ok {
			h.mu.Unlock()
			return event{}, &interp.Trap{Reason: fmt.Sprintf(
				"async-lift WAIT named handle %d, which is not a waitable set", si)}
		}
		// **Cancel first, event second** — the model's own order (def:WaitableSet.wait_from_callback:"if thread.task.deliver_pending_cancel():"): on waking it calls
		// `deliver_pending_cancel()` and returns TASK_CANCELLED if it fires, consulting the set only
		// otherwise. The order is observable whenever both are ready at once, and preferring the event
		// would strand a delivered cancellation behind a queue of events.
		//
		// **That choice belongs to the next segment** (ADR 0095's amendment, F1). In the reference the
		// resumed Thread makes it, in `wait_from_callback`, so for a fenced task it is made only while holding
		// the caller's fence: readiness is seen without taking anything, the reader is taken, and the loop
		// re-checks. A choice made before the reader was #1020's mechanism (b) again: `cancel-wat-parent`,
		// widened, took the event while the parent executed and read RETURNED where the reference reads 20.
		fenced := owner != nil && task.fenceOf() != nil && !task.inHandBackLocked()
		if fenced && owner.fenceKey == nil && (task.state == liftPendingCancel || set.hasPendingEventLocked()) {
			h.mu.Unlock()
			fenceAcquire(h, owner, &runChain{})
			continue
		}
		// **A delivery takes the park's mark off with it**, under the same lock (ADR 0178's mark, #1702's A6c). The
		// deferred clear runs after the unlock, and a scan between the two read a task about to run as parked with
		// nothing pending, so at rest: reentrance:346 trapped "deadlock detected" once in about a hundred runs under
		// -race, its callee's resolveEnd asking in that window.
		//
		// NEUTER, run: leave the mark to the deferred clear, and TestATakenParkIsNotAtRest traps "deadlock detected"
		// in 5 of 5 runs, the seam afterParkTake holding the window open and beforeResolveEnd delaying the ask into it.
		// The cancel arm's clear is the same repair, and no witness reaches it.
		if task.deliverPendingCancelLocked() {
			task.parked = nil
			if watched {
				watched = false
				task.watch.parking(false)
			}
			h.mu.Unlock()
			return event{code: eventTaskCancelled}, nil
		}
		if e, ready := set.pendingEventLocked(); ready {
			task.parked = nil
			if watched {
				watched = false
				task.watch.parking(false)
			}
			h.mu.Unlock()
			if hook := afterParkTake.Load(); hook != nil {
				(*hook)()
			}
			return e, nil
		}
		// Nothing to deliver, so the task waits: the arm's `wait_until`, which ends a segment (F0 for the
		// first, F1 for any later one). No reader is held across a wait.
		if fenced && owner.fenceKey != nil {
			h.mu.Unlock()
			fenceRelease(owner)
			continue
		}
		if !task.firstSegEnded() {
			h.mu.Unlock()
			task.endFirstSegment()
			continue
		}
		// The wake channel is re-read under the lock each pass: signalLocked CLOSES and REPLACES it, so a
		// channel captured once would be the stale, already-closed one and this would spin.
		wake := set.wake
		cancelWake := task.cancelWake
		var ctxDone <-chan struct{}
		if !requested {
			ctxDone = task.context().Done()
		}
		h.mu.Unlock()
		select {
		case <-wake: // a member resolved (or another waiter's cycle) — re-check
		case <-cancelWake: // a host cancellation was requested — re-check, which will deliver it
		case <-ctxDone:
			// **The embedder's context (#880, #858). It REQUESTS a cancellation; it does not abort the
			// park.** The difference is the whole of it: aborting would return an error from a task the
			// guest still believes is running, leaving its destructors unrun and its resources held.
			// Requesting takes ADR 0094's path — PENDING_CANCEL, then TASK_CANCELLED delivered at the
			// top of this loop — so the guest runs its own cancellation and resolves, and the caller
			// gets `ErrCancelled` from a task that actually ended.
			//
			// The request is made once and then this case goes inert, because `requestCancelLocked`
			// moves the state out of `liftStarted` and the next pass's `deliverPendingCancelLocked`
			// returns the event. A still-closed `Done()` channel would otherwise re-fire forever.
			requested = true
			h.mu.Lock()
			// The only refusal `requestCancelLocked` can give here is `ErrCancelNotRunning` — the task
			// is already past running, which means it has resolved or is resolving, which means the next
			// pass of this loop either delivers its event or the EXIT arm reports it. There is nothing a
			// caller could do with the error that the loop is not already doing, and this function's
			// return is an `(event, error)` about the *wait*, not about the request.
			//
			//nolint:errcheck // ErrCancelNotRunning here means the task already resolved; the loop's next
			// pass reports that outcome, so the refusal has no consumer.
			_ = task.requestCancelLocked()
			h.mu.Unlock()
		case <-faulted:
			// One of this task's Threads trapped while it waited (ADR 0101's Option A, point 7).
			return event{}, h.threads.faultOf(owner)
		case <-h.lock.wait():
			// Another call trapped and locked the store (#1040). This task is at a suspension point, so it
			// ends here, with the trap that locked the store.
			return event{}, h.lock.locked()
		case <-deadline.C:
			// **A pending host wait is a waker, so the bound re-arms rather than expiring** (#1233, ADR 0121).
			// The bound exists for a park nothing will ever satisfy. A guest's `wait-for(60s)` is a park
			// something will, and expiring it would report a wait that is working as one that failed. With
			// no host wait pending, the bound keeps that purpose.
			//
			// An event already pending re-arms it too. A wake and the deadline ready together are chosen
			// between at random, and a park whose event has arrived has not expired.
			//
			// NEUTER: return the expiry unconditionally, and TestALongWaitOutlivesTheParkBound reads
			// ErrLiftParkExpired.
			h.mu.Lock()
			waker := h.hostWaitPendingLocked() || set.hasPendingEventLocked()
			h.mu.Unlock()
			if f := liftParkBoundReached; f != nil {
				f(waker)
			}
			if waker {
				deadline.Reset(bound)
				continue
			}
			return event{}, fmt.Errorf("%w: waitable set %d produced nothing in %s — the host impl or "+
				"guest that would resolve it never did", ErrLiftParkExpired, si, bound)
		}
	}
}
