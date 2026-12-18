// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"sync/atomic"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// Which Threads run while a sync call is in progress (ADR 0180, A4 of the v0.22.0 plan, #1700).
//
// The model at fcdecfa3 has three rules here, and Burroughs diverged from each:
//   - **A sync-typed task that blocks runs only its own instance's ready Threads** (def:canon_lift's tail,
//     `candidates = { t for t in inst.threads if t.ready() }`, then `trap_if(not candidates)`).
//   - **A callback task at its YIELD arm is one of them**: the arm is `wait_until(lambda: inst.exclusive_thread is
//     None)`, so the task's implicit Thread is ready while no task holds `exclusive_thread`.
//   - **No other ready Thread runs while a call executes**: `Store.tick` asserts `nesting_depth == 0`
//     (def:Store.tick).
//
// An embedder's call of an async export is also answered by `on_resolve`, at `task.return` (def:Task.return_), and
// wasmtime 49.0.3's `Func::call_async` returns there, leaving the task in the store. Two of the three repairs below
// are keyed on WithExclusiveCall's mark, because both are properties of `call_async`, which the suite's driver
// makes. A public call keeps ADR 0136's answer at the exit and ADR 0101's kick.

// errSyncBranch is the sync branch's trap: a sync task's implicit Thread suspended, and nothing of its instance can
// run. It is the reference's `trap_if(not candidates)`, in wasmtime 49.0.3's words.
const errSyncBranch = "cannot block a synchronous task before returning: it suspended with no other Thread ready to " +
	"run (the reference's sync branch, trap_if(not candidates))"

// runLiftTaskAnsweredAtReturn is runLiftTaskToResolution for an exclusive call (ADR 0180's point 1): the task runs on
// its own goroutine, and the call returns at the first of its resolution, read from `resolvedCh`, and the loop's end.
// Answered at the resolution, the call gives up its embedder claim, so ADR 0178's judgement counts the task's
// implicit Thread as one no call is waiting for, and the loop runs on. A trap it meets afterwards locks the store,
// and the next call reports the lock; Close ends it as it ends any entry (ADR 0139).
//
// NEUTER, run: call runLiftTaskToResolution instead, and TestAnExclusiveCallIsAnsweredAtItsTasksResolution's
// exclusive call does not end, and the lane's during-sync-call-exclusive-resume:59 and :102 and
// during-sync-call-may-block-if-other-ready-threads:206 hang to its bound.
func (f *compFunc) runLiftTaskAnsweredAtReturn(task *liftTask, params []interp.Value, pend []pendingLower) (liftResult, error) {
	type outcome struct {
		res liftResult
		err error
	}
	done := make(chan outcome, 1)
	task.answeredAtReturn = true // before the goroutine starts, so task.return reads it without a lock
	go func() {
		res, err := f.runLiftTaskToResolution(task, params, pend)
		if err != nil && isTrap(err) {
			f.h.lock.set(err) // the call may have been answered already, and then no finish sees this trap
		}
		done <- outcome{res, err}
	}()
	select {
	case o := <-done:
		return o.res, o.err
	case <-task.resolvedCh:
	}
	if hook := afterAnsweredResolution.Load(); hook != nil {
		(*hook)()
	}
	f.threads.releaseEmbedderClaim(task.threadIdx) // a resolution by cancel has no task.return to release it (#1760)
	f.h.mu.Lock()
	defer f.h.mu.Unlock()
	if task.cancelledResolution {
		return liftResult{}, ErrCancelled
	}
	return liftResult{flat: task.result, lifted: task.lifted}, nil
}

// afterAnsweredResolution is a test seam, nil outside tests. runLiftTaskAnsweredAtReturn calls it once it has read
// its task's resolution, before its own release of the embedder claim. Grave #1760's witness holds that window open,
// so a task that suspends after its `task.return` is judged inside it every run where the claim outlives the answer.
var afterAnsweredResolution atomic.Pointer[func()]

// releaseEmbedderClaim clears Thread i's embedder claim, once the call that made it has been answered.
func (tt *threadTable) releaseEmbedderClaim(i uint32) {
	t := tt.get(i)
	if t == nil {
		return
	}
	tt.mu.Lock()
	t.embedder = false
	tt.mu.Unlock()
}

// liftCandidate reports whether a callback task of this instance is at its YIELD arm with a next segment that needs
// no fence (ADR 0180's point 2): the model's ready implicit Thread, where Burroughs can run it. A fenced task (a
// cross-component callee past its first segment, ADR 0095's F1) runs only while its caller executes no guest code,
// and a caller in a sync call holds its slot, so counting it hangs during-sync-call-exclusive-resume:171.
//
// NEUTER, run: report false, and TestASyncTaskIsWokenByACallbackTaskAtItsYieldArm's sync-block traps "cannot block a
// synchronous task", and so do the lane's during-sync-call-exclusive-resume:60 and
// during-sync-call-may-block-if-other-ready-threads:207.
func (s *cmScheduler) liftCandidate() bool {
	s.h.mu.Lock()
	defer s.h.mu.Unlock()
	for t := range s.h.cancellable {
		if t.yieldArm && t.fenceOf() == nil {
			return true
		}
	}
	return false
}

// suspendedSyncWithoutCandidate claims and returns a sync lift's implicit Thread that is suspended while nothing of
// its instance can run, or nil: the sync branch's judgement, re-entered from an idle chain. The scheduler holds the
// slot and its chain ended with nothing runnable. A chain that ended on a closed fence has a Thread still ready.
func (s *cmScheduler) suspendedSyncWithoutCandidate() *cmThread {
	if s.fenceSkipped || s.liftCandidate() {
		return nil
	}
	s.tt.mu.Lock()
	var found *cmThread
	for _, t := range s.tt.array {
		if t != nil && t.implicit && t.task == nil && t.seg == nil && t.state == threadSuspended { // as serve's (ADR 0183); unwitnessed: drop it and nothing fails
			found = t
			break
		}
	}
	s.tt.mu.Unlock()
	if found == nil || !s.tt.claim(found) {
		return nil
	}
	return found
}

// judgeKick asks the scheduler to judge a blocked sync task again, after an entry left its YIELD arm: the
// reference's sync tail re-entering its loop when control comes back, and trapping if nothing is ready then. It
// sends a tick whatever the ready queue holds, and only where a sync-typed task of this instance is blocked. A
// tick that finds a candidate costs one acquire.
//
// NEUTER, run: return at once, and TestASyncTaskIsWokenByACallbackTaskAtItsYieldArm's exit arm hangs to its bound:
// nothing judges the suspended sync task once its last candidate has gone.
func (h *asyncHandles) judgeKick() {
	tt := h.threads
	if tt == nil || (h.lock != nil && h.lock.syncTasks.Load() == 0) {
		return
	}
	tt.mu.Lock()
	s := tt.sched
	blocked := tt.hasBlockedSyncTaskLocked()
	tt.mu.Unlock()
	if s == nil || !blocked {
		return
	}
	// **The kick is marked before it is sent** (#1765). From here until a scheduler takes the slot for it, the
	// instance is not at rest, so a deadlock judgement asked meanwhile is withheld and the sync tail traps. A
	// coalesced send leaves the mark for the tick already queued, which clears it the same way.
	//
	// NEUTER, run: drop the mark, and TestASyncTailIsJudgedBeforeTheDeadlock locks the store with "deadlock detected",
	// 10 of 10, with the seam afterDeadlockGate holding every judgement open across the candidate's exit. Without the
	// seam, TestASyncTaskIsWokenByACallbackTaskAtItsYieldArm's exit row did so on #1764's linux/arm64 race job.
	h.mu.Lock()
	h.kickPending = true
	h.mu.Unlock()
	select {
	case s.tick <- struct{}{}:
	default:
	}
}

// hasBlockedSyncTaskLocked reports whether a sync-typed task of this instance is in progress and not running: its
// implicit Thread suspended, waiting, or readied to resume. Its sync tail is then the one runner of the instance's
// ready Threads. The caller holds tt.mu.
func (tt *threadTable) hasBlockedSyncTaskLocked() bool {
	for _, t := range tt.array {
		if t != nil && t.implicit && t.task == nil && !t.asyncTyped &&
			(t.state == threadSuspended || t.state == threadWaiting || t.state == threadReady) {
			return true
		}
	}
	return false
}

// syncTaskBegin and syncTaskEnd count a sync-typed task in progress in the store, from invokeSync's entry to its
// exit (ADR 0180's point 3). The count's return to zero delivers every kick held meanwhile.
func (l *storeLock) syncTaskBegin() { l.syncTasks.Add(1) }

func (l *storeLock) syncTaskEnd() {
	if l.syncTasks.Add(-1) == 0 && l.heldKick.Swap(false) {
		for _, h := range l.insts {
			h.kick()
		}
	}
}

// holdsTick reports whether the store's tick is held: every call in flight is exclusive, and a sync-typed task is
// in progress. It is the reference's `nesting_depth > 0`, at which `Store.tick` does not run.
func (l *storeLock) holdsTick() bool {
	c := l.calls.Load()
	return c > 0 && l.exclusive.Load() == c && l.syncTasks.Load() > 0
}

// holdKick reports whether this instance's kick is held, and records it to be delivered (ADR 0180's point 3): the
// store's tick is held and no sync-typed task of this instance is blocked, whose sync tail would run the queue. A
// count that reached zero between the test and the record is read again, so a kick is held only while it is.
//
// NEUTER, run: report false, and TestAnExclusiveSyncCallHoldsAnotherInstancesTick fails on the store's lock, an
// earlier trap's `unreachable`, and the lane's during-sync-call-no-sibling-resume:156 is flaky again.
func (h *asyncHandles) holdKick() bool {
	l := h.lock
	if l == nil || !l.holdsTick() {
		return false
	}
	tt := h.threads
	tt.mu.Lock()
	blocked := tt.hasBlockedSyncTaskLocked()
	tt.mu.Unlock()
	if blocked {
		return false
	}
	l.heldKick.Store(true)
	return l.holdsTick()
}
