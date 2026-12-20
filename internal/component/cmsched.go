// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// The component-model Thread scheduler and its one handoff primitive (ADR 0100's amendment, "the handoff").
//
// # What the reference does, which this implements
//
// The unit the reference resumes is a CHAIN, not a Thread. `Thread.resume` loops
//
//	while thread is not None:
//	  (thread.cont, switch_to) = resume(cont, thread)
//	  thread = switch_to
//
// and every way of giving control up — `block()`, `switch_to(other)`, a returning function — goes through
// `suspend(switch_to)`, which hands the resumer the Thread to run next or nothing. So a resumer gets control
// back when the chain ends, not when one Thread exits.
//
// # One scheduler goroutine per instance, and why
//
// The amendment's ruling: **exactly one driver, whose identity never changes.** Every Thread, the implicit
// one included, gives control up by [cmScheduler.giveBack] and parks; the scheduler is the only goroutine
// that resumes one. The design it replaced made the implicit Thread its own driver when it suspended
// inside the callee, and could not express two implicit Threads from two tasks on one instance: a chain
// would reach a goroutine parked in ANOTHER task's driver loop.
//
// The scheduler **runs no guest code** and is not a T-1 agent, so neither T-1 nor T-6 applies to it. It is
// created lazily, on the first `thread.new-indirect` an instance executes, so an instance that never uses
// 🧵 pays for no goroutine and no channel.
//
// # Two locks, and since ADR 0101's Option A the scheduler holds one of them between Threads
//
// **`asyncHandles.entrySem` is the reference's `exclusive_thread`, and no Thread a chain resumes takes it.**
// An implicit Thread suspended mid-callee keeps it, as the reference's `exclusive_thread` stays set across
// a `block()`. The YIELD arm does NOT take it, because the reference has cleared `exclusive_thread` by then
// (`canon_lift`: `inst.exclusive_thread = None` on every callback return); until Option A
// [threadTable.yieldPoint] re-took it.
//
// **The run slot is held exactly by the Thread executing guest code**, re-entrantly for that Thread's own
// synchronous nesting (ADR 0101's Option A). Every handoff carries it:
//   - a Thread sending on `back` holds it;
//   - the scheduler holds it from the receive until it gives it to the next Thread (`giveTo`) or frees it
//     (`free`);
//   - when the slot is freed with Threads ready, the scheduler is kicked (`tick`) and acquires it itself.
//
// Before Option A the scheduler never took the slot. That was right while a parked implicit Thread held it,
// because a scheduler waiting on it could have waited on a Thread only it could resume. Under A no parked
// Thread holds the slot, so the scheduler waits only on one that is executing. And its acquire also
// receives `back`, so a Thread handing the slot over is never stuck behind it.
//
// # Resuming an implicit Thread ENDS the chain, as far as the scheduler is concerned
//
// The implicit Thread returns to its own goroutine, which may leave the callee and go back to the
// callback loop without ever giving back again. A scheduler still waiting for its `giveBack` would then
// miss the YIELD arm's next request. So the scheduler resumes it and goes idle; if it gives back later,
// that starts a new chain from idle, which is the same thing seen from the guest.
type cmScheduler struct {
	h  *asyncHandles
	tt *threadTable

	// fenceSkipped is set when the last chain ended because a fenced task's Thread could not run (F1), so
	// the chain ending is not "nothing runnable". Touched only by the scheduler's own goroutine.
	fenceSkipped bool

	// back carries every handoff: a Thread giving the slot up, or a created Thread's entry returning.
	// The scheduler is the only receiver, in both its idle loop and a running chain.
	back chan handoff
	// yield carries the YIELD arm's request to run the ready queue. The reply is sent once the chain has
	// ended, and is nil, or errThreadKilled when `stop` closed first.
	yield chan chan error
	// tick is the `Store.tick` equivalent: kicked, capacity 1 and coalescing, when the run slot is freed with
	// Threads ready (ADR 0101's Option A, point 5).
	tick chan struct{}
	stop chan struct{} // closed by `walker.close`, LAST, to end the goroutine
	done chan struct{} // closed when the goroutine has exited
}

// handoff is one `suspend(switch_to)`: who gave control up, who runs next (nil for none), and — when the
// giver is a created Thread whose entry returned — its error. **It carries the run slot** (ADR 0101's Option
// A). `detach` marks a Thread that has begun to WAIT rather than parked in `giveBack`: it is not
// resumed by a chain, and takes the slot back itself once its event arrives.
//
// `yielded` marks a task's implicit Thread whose entry has just returned YIELD (`threadTable.yieldHandoff`).
// It is the YIELD arm's `wait_until` given as a handoff: the Thread is already registered as waiting at its
// arm, the scheduler runs the ready queue, and `yielded` receives the reply once the chain has ended.
type handoff struct {
	from    *cmThread
	next    *cmThread
	exited  bool
	detach  bool
	err     error
	yielded chan error
}

// errThreadKilled is what a parked Thread's `giveBack` returns when the wake ends it. It is terminal: the
// guest unwinds through the canon call, and a created Thread's goroutine exits without reporting back,
// because nothing is waiting for it.
var errThreadKilled = errors.New("component: the component-model Thread was ended while parked, by a trap in its task or by Close")

// afterSegmentEnd is a test seam, nil outside tests. `endSegmentAt` calls it once a suspension may have ended its
// task's first segment, which is after the Thread is marked suspended, ready or waiting (ADR 0185's point 4). The
// witnesses for ADR 0183's order and for point 4 hold that window open, so a caller or lender that runs on at the
// segment's end finds the Thread unmarked every run where the order is reversed, not once in a hundred.
var afterSegmentEnd atomic.Pointer[func()]

// afterCloseSweep is a test seam, nil outside tests. `walker.close` calls it once every table's parked Threads are
// killed and the tables closed. Grave #1734's witness holds a suspension's mark, through afterSegmentEnd, until this
// has run, so the mark is made after the sweep every run, as a loaded runner made it once.
var afterCloseSweep atomic.Pointer[func()]

// fenceSkipWindow is a test seam, nil outside tests. `drive` calls it between a fenced Thread's refused
// reader and its requeue, which is #1106's window. The witness for #1106 holds that window open, so the
// caller's last writer leaves inside it every run, not one run in thousands.
var fenceSkipWindow func()

// afterFenceRequeue is a test seam, nil outside tests. `drive` calls it with its table once a fenced Thread whose
// reader was refused is back at the head of the ready queue, before the reader is tried again. Grave #1781's witness
// runs Close's sweep there, as a Close made from another goroutine can land in that window.
var afterFenceRequeue atomic.Pointer[func(*threadTable)]

// scheduler returns the instance's scheduler, starting it on first use.
func (tt *threadTable) scheduler(h *asyncHandles) *cmScheduler {
	tt.mu.Lock()
	defer tt.mu.Unlock()
	if tt.sched == nil {
		s := &cmScheduler{
			h: h, tt: tt,
			back:  make(chan handoff),
			yield: make(chan chan error),
			tick:  make(chan struct{}, 1),
			stop:  make(chan struct{}),
			done:  make(chan struct{}),
		}
		tt.sched = s
		go s.loop()
	}
	return tt.sched
}

// loop is the scheduler goroutine. It is idle until one of three things happens:
//   - a Thread hands the slot over from outside any chain (`back`);
//   - the YIELD arm asks for the ready queue to run (`yield`);
//   - a freed slot finds Threads ready (`tick`).
//
// Then it drives a chain. **Every `back` carries the run slot** (ADR 0101's Option A): its sender held the
// slot when it sent, and the scheduler holds it from the receive until it gives it to a Thread or frees it.
func (s *cmScheduler) loop() {
	defer close(s.done)
	for {
		select {
		case hb := <-s.back:
			s.serve(hb)
		case reply := <-s.yield:
			s.acquireAndRun([]chan error{reply})
		case <-s.tick:
			if hook := beforeTickRun.Load(); hook != nil {
				(*hook)()
			}
			s.acquireAndRun(nil)
		case <-s.stop:
			return
		}
	}
}

// beforeTickRun is a test seam, nil outside tests. The scheduler loop calls it on each `tick`, before it takes the run
// slot for the ready queue, so a witness can hold a ready Thread unrun while Close's sweep ends it (grave #1783).
// TestACreatedThreadsExitWithNoSlotLeavesCloseFree sets it. Atomic, because a scheduler left from an earlier test may
// read it.
var beforeTickRun atomic.Pointer[func()]

// acquireAndRun takes the run slot for the ready queue and runs it, then answers every YIELD request it was
// holding. That is the answer to a `tick` or a YIELD arm (ADR 0101's Option A, points 3 and 5).
//
// **The acquire is a `select`, not a bare channel send.** It receives:
//   - `back`, because an executing Thread may hand the slot over instead of freeing it, and a scheduler
//     blocked on the slot while that Thread blocked on `back` would deadlock;
//   - `yield`, so a YIELD request arriving meanwhile is answered by this same chain;
//   - `stop`.
//
// It takes no context and never waits on `entrySem`.
//
// **A stale tick costs one acquire and nothing else.** One that arrives after the queue was drained finds
// it empty, and `free` does not kick.
func (s *cmScheduler) acquireAndRun(replies []chan error) {
	answer := func(err error) {
		for _, r := range replies {
			r <- err // capacity 1, and each request is answered exactly once
		}
	}
	for {
		// **The fence is tried, not waited on** (ADR 0095's amendment, F1): this loop must keep serving
		// `back`, so a fence that is closed disables the slot case and adds its wake to the select. A writer
		// counted for a select that another case wins is uncounted.
		counted, fenceWake := s.h.fenceWriterTry(nil)
		slot := s.h.runSlot
		if !counted {
			slot = nil // a send on a nil channel never proceeds
		}
		uncount := func() {
			if counted {
				s.h.fenceWriterLeave()
			}
		}
		select {
		case <-fenceWake: // nil when counted, so this case never fires then
			continue
		case slot <- struct{}{}:
			s.h.mu.Lock()
			s.h.schedHolds = true
			s.h.kickPending = false // this chain's idle end is the judgement a kick asked for (#1765)
			s.h.mu.Unlock()
			// **While a promoted task has not yet re-entered, the queue does not run** (#1012). The promote
			// was `switch_to` that task's callback, and a stale tick or a request that wins the slot first
			// must not resume the promoter ahead of it. It is answered, and the slot freed for the re-entry.
			s.tt.mu.Lock()
			awaiting := s.tt.promotedWait != nil
			s.tt.mu.Unlock()
			if awaiting {
				s.free()
				answer(nil)
				return
			}
			if s.drive(nil, nil) {
				// The sync branch, re-entered (ADR 0180's point 2): a tick from `judgeKick` after the last candidate
				// left its YIELD arm finds a suspended sync task with nothing of its instance able to run. The slot
				// goes with the trap, as in `serve`'s branch.
				if t := s.suspendedSyncWithoutCandidate(); t != nil {
					s.giveTo(t)
					t.resume <- &interp.Trap{Reason: errSyncBranch}
					answer(nil)
					return
				}
				s.tt.syncTail(s.h) // a blocked sync task with no candidate traps here (#1005)
				s.free()
				// The chain ended with nothing runnable and the slot free (ADR 0178).
				//
				// NEUTER, run: drop this ask, and nothing fails: `serve`'s, below, is the one the lane's rows reach. It is
				// the same event, and a missing ask costs a hang, never a false verdict.
				s.h.askDeadlock()
			}
			answer(nil)
			return
		case hb := <-s.back:
			uncount()
			s.serve(hb)
			// **A kick a handoff pre-empted is sent again** (#1765). Its tick was spent on this acquire, and `serve`'s
			// chain does not judge a sync task that some other Thread's leave left without a candidate, so the mark
			// would otherwise stand with no tick to clear it, and withhold every later verdict. Unwitnessed: no seam holds
			// a handoff inside this select.
			s.h.mu.Lock()
			pending := s.h.kickPending
			s.h.mu.Unlock()
			if pending {
				select {
				case s.tick <- struct{}{}:
				default:
				}
			}
			answer(nil)
			return
		case r := <-s.yield:
			uncount()
			replies = append(replies, r)
		case <-s.stop:
			uncount()
			answer(errThreadKilled)
			return
		}
	}
}

// serve takes a handoff, and with it the run slot, and runs the chain it starts: the handoff's `next`, then
// the ready queue.
//
// The giver is one of:
//   - a Thread parked in `giveBack`;
//   - a Thread that began to wait (`detach`);
//   - a created Thread whose entry returned (`exited`).
func (s *cmScheduler) serve(hb handoff) {
	if hb.yielded != nil {
		// However the chain ends, the YIELD arm is answered (capacity 1, read at most once).
		defer func() { hb.yielded <- nil }()
	}
	var first, via *cmThread
	if hb.exited && hb.err != nil {
		if s.trap(hb.from, hb.err) {
			return // the owner was resumed with the trap, and holds the slot
		}
	} else {
		first = hb.next
		if first != nil {
			via = hb.from
		}
	}
	if !s.drive(first, via) {
		return
	}
	// Not when the chain ended on a closed fence: a Thread is still ready then, so the sync tail has a
	// candidate (F1), and it will run when the fence opens.
	if !s.fenceSkipped && !hb.detach && !hb.exited && hb.from.implicit && hb.from.task == nil && hb.from.seg == nil &&
		!s.liftCandidate() && s.tt.claim(hb.from) {
		// **The sync branch (#970).** A SYNC lift's implicit Thread suspended, and the chain ended with
		// nothing runnable while it is still parked. The reference's sync tail is
		//
		//	while task.state != Task.State.RESOLVED:
		//	  candidates = { t for t in inst.threads if t.ready() }
		//	  trap_if(not candidates)
		//
		// so it traps. An ASYNC origin does not, because its callee simply does not progress until something
		// resumes it, which ADR 0100 already records. The claim makes the trap and a late resume mutually
		// exclusive: whichever moves the Thread to running first wins. The slot goes with the trap, and the
		// Thread unwinds through its entry's release.
		//
		// **A callback task at its YIELD arm is a candidate** (`liftCandidate`, ADR 0180's point 2), as the
		// reference's arm is ready while no task holds `exclusive_thread`. It is in no queue, so the chain ending
		// idle does not show it, and this branch trapped a sync task its next callback was about to wake. With
		// one, the sync task parks, and the entry that leaves the arm judges it again (`judgeKick`).
		//
		// **Not a sync lift an async lower started** (`seg`, ADR 0183's point 1). Its function is async-typed, and the
		// reference's loop sits inside `if not ft.async_`, so `canon_lift` returns to that lower at the first `block()`
		// and the lower's caller runs on: nothing waits on the callee. Under a SYNC lower the caller does wait
		// (def:canon_lower:"thread.wait_until(subtask.resolved)"), and this branch's trap stands for that caller's
		// judgement, so it stays there whatever the callee's type.
		//
		// NEUTER, run: drop the `seg` test, and TestAnAsyncLowersSyncCalleeThatSuspendsIsNotJudged's kick finds the store
		// locked by "cannot block a synchronous task", 10 of 10. The lane does not see it: async/reentrance:658's callee
		// suspends over a lent hold, which sends no handoff (giveBack).
		//
		// NEUTER THIS to see `sync-trap.wasm` hang instead of trapping, as an async callee would.
		s.giveTo(hb.from)
		hb.from.resume <- &interp.Trap{Reason: errSyncBranch}
		return
	}
	s.tt.syncTail(s.h) // a blocked sync task with no candidate traps here (#1005)
	s.free()
	// The chain ended with nothing runnable and the slot free (ADR 0178).
	//
	// NEUTER, run: drop this ask, and switch-to-ready-callback:367 hangs to the lane's bound.
	s.h.askDeadlock()
}

// drive runs one chain starting at `first`, or at the head of the ready queue when `first` is nil, and
// continues with each handoff's `next` — the reference's `while thread is not None` — then with the ready
// queue, until nothing is runnable. The scheduler holds the run slot on entry.
//
// `idle` reports how the chain ended:
//   - **true:** nothing was runnable, and the scheduler still holds the slot for the caller to free or
//     hand on.
//   - **false:** it resumed an implicit Thread, routed a trap to a parked owner, or `stop` closed. In
//     each case the slot is no longer the scheduler's.
//
// **A created Thread's trap is routed to its OWNER, not to whoever started the chain** (ADR 0101's Option
// A, point 7). See `trap`. The chain then continues with the ready queue, because other tasks' Threads are
// not ended by it: a divergence recorded on #999.
func (s *cmScheduler) drive(first, via *cmThread) (idle bool) {
	s.fenceSkipped = false
	cur := first
	for {
		if cur != nil && s.tt.promoteYielding(cur) {
			return true // a promote switched to a YIELDing task's callback: the chain ends here (#1012)
		}
		if cur == nil {
			// The chain ended naming no Thread, so a first segment its switch continued ends here (ADR 0185's point 1),
			// with a lender's levels given back first (point 2). The lender then holds the slot, and the ready queue
			// waits for its release, as the reference's `Store.tick` runs only once the lower's caller has gone on.
			//
			// NEUTER, run: go on to the ready queue after a lent end, and TestALentSwitchRunsUnderItsLendersHold's
			// switch row does not return within its bound.
			if lent := s.h.endSegChain(); lent {
				return false
			}
			cur, via = s.tt.popReady(), nil
		} else if !s.tt.claim(cur) {
			cur, via = nil, nil // ended by the wake between the handoff and here
			continue
		}
		if cur == nil {
			return true
		}
		// **A fenced task's Thread runs only while its caller instance executes no guest code** (ADR 0095's
		// amendment, F1). The reader is tried, never waited on: this scheduler holds its own instance's slot,
		// and waiting for another instance's fence while holding it is the order the fence forbids. A Thread
		// that cannot run goes back to the head of the queue, the chain ends, and the caller's last writer
		// kicks this scheduler when the fence opens.
		if !s.fenceAdmit(cur, via) {
			if fenceSkipWindow != nil {
				fenceSkipWindow() // a test seam: holds open the window between the refused reader and the requeue
			}
			s.tt.requeueFront(cur)
			if hook := afterFenceRequeue.Load(); hook != nil {
				(*hook)(s.tt)
			}
			// **Try the reader once more, now that `cur` is queued** (#1106). The refused reader registered this
			// instance for a kick. If the caller's last writer left before the requeue, its kick read an empty
			// ready queue and sent nothing, and `free` does not kick. Nothing would then run `cur`. A writer still
			// present at this retry registers another kick, which now finds `cur` queued; a writer already gone
			// admits it here.
			if !s.fenceAdmit(cur, via) {
				s.fenceSkipped = true
				return true
			}
			// **`cur` is claimed by identity, and only from READY** (grave #1781). Close's sweep (`closeParked`) runs from
			// another goroutine and takes only the table's lock, so it can kill `cur` out of the queue between the
			// requeue and here. This popped the head and panicked unless it was `cur`. A Thread killed there is not run:
			// the reader the retry took is dropped, and the chain goes on as it does when a claim after a handoff fails.
			// Not `claim`, which also takes a SUSPENDED Thread, as `takeReady` leaves one for its promoter.
			//
			// NEUTER, run: pop the head and compare, as before, and TestAThreadCloseKillsInTheRetryWindowIsNotRun panics
			// with "the ready queue's head changed while the scheduler held the slot (#1106's retry)" at the first run
			// that reaches the window.
			if !s.tt.claimReady(cur) {
				fenceRelease(cur)
				cur, via = nil, nil
				continue
			}
		}
		s.giveTo(cur)
		if cur.implicit && s.h.segChainOpen() {
			// An open chain ends here only at a handoff, so a Thread that ended it by returning from its lift would
			// strand the lower waiting on the segment. Its one implicit Thread is its opener, which `giveTo` has just
			// closed it for: every Thread a chain names came through `giveBack`, which refuses another task's (#1743).
			panic("component: a chain a first segment's switch opened resumed another task's implicit Thread (ADR 0185)")
		}
		cur.resume <- nil // capacity 1, and only this goroutine sends
		if cur.implicit {
			return false
		}
		var hb handoff
		select {
		case hb = <-s.back:
		case <-s.stop:
			return false
		}
		if hb.exited && hb.err != nil {
			if s.trap(hb.from, hb.err) {
				return false
			}
			cur, via = nil, nil
			continue
		}
		// The chain is one thread of execution in the reference, so its first switcher stays the key a named Thread's
		// reader is admitted on (ADR 0185's point 3).
		//
		// NEUTER, run: key on the last switcher, and TestASwitchContinuesItsSwitchersSegment's in-call-via row does not
		// return within its bound: the Thread that names inner is not inside the caller's call.
		if cur = hb.next; via == nil {
			via = hb.from
		}
	}
}

// trap routes a created Thread's trap to its owner (ADR 0101's Option A, point 7) and ends the owner's
// other Threads. It reports true when it resumed a parked owner with the trap, which then holds the slot.
//
// **The owner is claimed BEFORE the kill**, because a parked owner is one of the Threads the kill would end,
// and its lift would then report "ended while parked" instead of the trap that caused it.
//
// An owner that is not parked gets the trap through `routeFault`:
//   - an owner waiting has its wait aborted with the trap;
//   - an owner in its callback loop finds it at the loop's next pass;
//   - an owner whose lift has returned has it kept in `orphanTraps`.
func (s *cmScheduler) trap(from *cmThread, err error) bool {
	owner := from.owner
	if owner != nil && s.tt.claim(owner) {
		for _, k := range s.tt.killParked(owner) {
			if k.done != nil {
				<-k.done
			}
		}
		s.giveTo(owner)
		owner.resume <- err
		return true
	}
	s.tt.routeFault(owner, err)
	for _, k := range s.tt.killParked(owner) {
		if k.done != nil {
			<-k.done
		}
	}
	return false
}

// giveTo hands the scheduler's run slot to `t`, which is about to run: its saved chain and depth (its own
// chain at depth 1 on a first resume) and its task. Under `asyncHandles.mu`, with the resume sent after.
func (s *cmScheduler) giveTo(t *cmThread) {
	s.h.mu.Lock()
	ch, depth := t.saved.chain, t.saved.depth
	if ch == nil {
		ch, depth = t.chain, 1
	}
	// **The chain resuming its switcher closes it** (ADR 0185's points 1 and 2): the switcher carries on in its first
	// segment, which ends at its own next suspension or return, and a lender's levels go back beneath it as they were.
	//
	// NEUTER, run: close the chain without the merge, and TestALentSwitchBackKeepsTheLendersHoldBeneathItsSwitcher reads
	// the lender's slot empty, its chain nil and its depth 0 when the switcher returns, 3 of 3.
	if sc := s.h.segChain; sc != nil && sc.opener == t {
		s.h.segChain = nil
		if l := sc.lender; l != nil {
			depth += l.depth
			t.lent = &lentHold{depth: l.depth, lift: l.lift}
		}
	}
	s.h.runChain, s.h.runDepth = ch, depth
	s.h.lift = t.task
	s.h.schedHolds = false
	t.saved.chain, t.saved.depth, t.saved.lift = nil, 0, nil
	s.h.mu.Unlock()
}

// segChain is the chain a switch made in a task's first segment starts (ADR 0185): `resume()`'s loop in the reference,
// inside which the lower waiting on that segment is still waiting.
type segChain struct {
	seg    *liftTask // the task whose first segment the chain continues
	opener *cmThread // the Thread whose switch started it
	// lender is the levels of a lender's hold the segment re-entered (ADR 0183's point 3), carried by the chain and
	// given back at its end; nil where the segment held nothing of its caller's.
	lender *lentLevels
}

// lentLevels is a lender's part of the run slot, as a chain carries it: its chain, depth and current task.
type lentLevels struct {
	chain *runChain
	depth int
	lift  *liftTask
}

// openSegChain starts a chain for a switch `self` makes in its task's first segment (ADR 0185's point 1), and reports
// whether it did. It saves `self`'s levels and takes the slot from it for the handoff, as `giveBack` does, except that
// over a lent hold it saves only `self`'s own levels and the chain carries the lender's (point 2). False, with nothing
// changed, when the task's first segment has ended or no lower waits on it, and inside an open chain, which the switch
// continues.
func (h *asyncHandles) openSegChain(self *cmThread) bool {
	t := liftTaskOf(self)
	if t == nil || t.firstSegEnded() {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.segChain != nil {
		return false
	}
	sc := &segChain{seg: t, opener: self}
	l := self.lent
	self.lent = nil
	if l != nil && self.chain != nil && h.runChain == self.chain && h.runDepth > l.depth {
		self.saved.chain, self.saved.depth, self.saved.lift = h.runChain, h.runDepth-l.depth, h.lift
		sc.lender = &lentLevels{chain: h.runChain, depth: l.depth, lift: l.lift}
	} else {
		self.saved.chain, self.saved.depth, self.saved.lift = h.runChain, h.runDepth, h.lift
	}
	h.segChain = sc
	h.runChain, h.runDepth = nil, 0
	h.schedHolds = true
	return true
}

// endSegChain ends the open chain, if there is one, at its end (ADR 0185): a lender's levels go back onto the slot,
// and then the segment ends, which releases the lower waiting on it. It reports whether the slot went to a lender,
// in which case the scheduler no longer holds it.
//
// NEUTER, run: end the segment without restoring the lender's levels, and TestALentSwitchRunsUnderItsLendersHold's
// rows find the lender's run slot still held once its call has returned.
func (h *asyncHandles) endSegChain() (lent bool) {
	h.mu.Lock()
	sc := h.segChain
	if sc == nil {
		h.mu.Unlock()
		return false
	}
	h.segChain = nil
	if l := sc.lender; l != nil {
		h.runChain, h.runDepth, h.lift = l.chain, l.depth, l.lift
		h.schedHolds = false
	}
	h.mu.Unlock()
	sc.seg.endFirstSegment()
	return sc.lender != nil
}

// endSegmentAt ends the first segment of self's task at a suspension of self that is not over a lent hold: the
// reference's `block()`, which returns control to a cross-component caller's lower (F0).
//   - **After self is marked and holds no level of the slot** (ADR 0185's point 4). A first segment runs on its caller's
//     chain (F0's corollary), so the caller, running on at the end, re-enters this instance's slot on that chain while
//     the chain still holds it. It then ran beside the suspending Thread, and found it not yet suspended. ADR 0183's
//     corollary made this order for a lent hold only.
//   - **Not inside a chain a switch in that segment started** (point 1). The reference's `block()` there returns control
//     to the chain's `resume()` loop, not to the lower, so the segment ends at the chain's end (`endSegChain`).
//
// NEUTER, run: end the segment in `park` before the mark, as before, and TestASwitchChainsSegmentEndsAfterItsLastThreadIsMarked's
// in-call row traps "thread.yield-then-resume: Thread 1 is not suspended". Drop the chain test, and TestASwitchContinuesItsSwitchersSegment's
// back row reads 100 and TestALentSwitchRunsUnderItsLendersHold's two rows trap `unreachable`. Its unlent row still
// reads 17: the Thread it creates is admitted by point 3 while the caller runs, and the caller's `get` waits for the
// callee's slot.
func (h *asyncHandles) endSegmentAt(self *cmThread) {
	if t := liftTaskOf(self); !h.segChained(t) {
		t.endFirstSegment()
	}
	if hook := afterSegmentEnd.Load(); hook != nil {
		(*hook)()
	}
}

// errSegChainImplicit is the refusal of a switch that would open, or continue, a chain a first segment's switch
// starts (ADR 0185's point 1) to another task's implicit Thread (#1743).
const errSegChainImplicit = "component: a switch in a task's first segment named another task's implicit Thread, " +
	"whose return would end the chain before the lower waiting on that segment answers, which this engine does not " +
	"run (#1743)"

// errHandBackSwitch is the decline of a switch made inside a cancel's hand-back window (#1745).
const errHandBackSwitch = "a switch inside a subtask.cancel's hand-back window is not run yet: the canceller is handed " +
	"control back when the cancelled callback returns, not when a Thread it switched to suspends (#1745)"

// handBackSwitchRefuses reports whether self's task is inside a hand-back window whose canceller waits for it
// (`cancelTransfer.resumes`), where `giveBack` declines a switch (#1745).
func (h *asyncHandles) handBackSwitchRefuses(self *cmThread) bool {
	t := liftTaskOf(self)
	if t == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return t.inHandBackLocked() && t.transfer.resumes
}

// segChainRefuses reports whether a switch from self to next is one `giveBack` refuses (#1743): next is an implicit
// Thread other than the opener of the chain the switch opens or continues.
func (h *asyncHandles) segChainRefuses(self, next *cmThread) bool {
	if next == nil || !next.implicit {
		return false
	}
	h.mu.Lock()
	sc := h.segChain
	h.mu.Unlock()
	if sc != nil {
		return next != sc.opener
	}
	t := liftTaskOf(self)
	return t != nil && !t.firstSegEnded()
}

// segChainOpen reports whether a chain a first segment's switch started is open.
func (h *asyncHandles) segChainOpen() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.segChain != nil
}

// segChained reports whether t's first segment is continued by an open chain, so a park in it does not end the
// segment (ADR 0185's point 1).
func (h *asyncHandles) segChained(t *liftTask) bool {
	if h == nil || t == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.segChain != nil && h.segChain.seg == t
}

// free gives up the scheduler's run slot when nothing is runnable. **It does not kick**: the scheduler has
// just drained the queue while holding the slot, so a kick here could only re-arm a tick for nothing.
func (s *cmScheduler) free() {
	s.h.mu.Lock()
	s.h.schedHolds = false
	s.h.mu.Unlock()
	<-s.h.runSlot
	s.h.fenceWriterLeave()
}

// giveBack is the one handoff primitive: `self` gives the entry slot up, `next` runs (or the ready queue
// does, when it is nil), and `self` parks until a chain resumes it or the wake ends it.
//
// `state` is what `self` becomes — threadSuspended, or threadReady for the `yield-*` forms, which also
// put it at the back of the ready queue. Set under the table's lock BEFORE the handoff is sent, so a Thread
// the chain runs can already `resume-later` it.
//
// **The park runs inside `c.Blocking`, and SP-2 depends on it.** A 🧵 built-in is a `CanonFunc` that
// `interp.Instance.callAdapter` dispatches, and callAdapter does NOT mark its thread blocked; only
// `interp.CanonCaller.Blocking` (and `callHost`, and futex `wait`) reach `enterBlocked`. Without it a `Stop`
// would wait forever on a caller that is neither at a safepoint nor counted blocked. `waitable-set.wait`
// parks the same way.
func (s *cmScheduler) giveBack(c *interp.CanonCaller, self, next *cmThread, state threadState) error {
	// **A switch made in a first segment continues it** (ADR 0185): the reference runs the named Thread inside the
	// `resume()` the lower waits on, so the segment ends where the chain the switch starts ends, not here (point 1). Over
	// a lent hold the chain carries the lender's levels and gives them back at that end (point 2). The handoff is
	// otherwise as any switch's, below.
	//
	// **Except to another task's implicit Thread, which is refused by name** (#1743), before anything changes. That
	// Thread ends the chain by returning from its lift, which frees the slot with no handoff, so nothing would end the
	// segment or give a lender's levels back.
	//
	// NEUTER, run: drop this, and #1743's probe reaches `drive`'s assertion and panics.
	if s.h.segChainRefuses(self, next) {
		return &interp.Trap{Reason: errSegChainImplicit}
	}
	if err := crossSyncBlockRefusal(self); err != nil {
		return err
	}
	// **A switch inside a cancel's hand-back window is declined by name** (#1745). The canceller waits for the
	// hand-back, which this engine makes when the TASK_CANCELLED callback returns (`handBack`), and the reference makes
	// when the Thread that callback resumed suspends: a Thread it switches to that blocks hands control back there. So
	// the canceller would wait for a return the blocked Thread is waiting on it to make.
	//
	// NEUTER, run: drop this, and the lane's async/cancel-resumed-callback-switch.wast:151 hangs, its canceller waiting
	// in subtask.cancel while the Thread the callback switched to waits in a sync future.read. The lane's bound reads
	// the hang in 3 of 4 runs, and in the fourth the lane itself did not end within `go test`'s 10 minutes.
	if next != nil && s.h.handBackSwitchRefuses(self) {
		return fmt.Errorf("%w: %s", ErrUnsupportedForm, errHandBackSwitch)
	}
	chained := next != nil && s.h.openSegChain(self)
	// **A suspension that ends a first segment over its lender's hold gives up only its own levels** (ADR 0183's
	// point 3), and sends no handoff: the reference's `block()` returns control to the lower waiting on the segment,
	// with nothing else run, and the lender runs on under the rest.
	if next == nil && s.h.splitLent(self) {
		// Marked before the segment ends, since the lender runs on at the end and may name this Thread at once: a
		// `yield-then-resume` of it requires it suspended (def:canon_thread_yield_then_resume:"trap_if(not
		// other_thread.suspended())"). A yield's append is under the lender's slot.
		s.tt.parkLent(self, state)
		return c.Blocking(func() error {
			select {
			case err := <-self.resume:
				return err
			case <-self.kill:
				return errThreadKilled
			}
		})
	}
	s.tt.park(self, state)
	// **The handoff carries the run slot** (ADR 0101's Option A, point 2): `self` saves the chain, depth
	// and task it holds, and the scheduler holds the slot from the receive until it gives it on. That
	// includes giving it back to `self` with exactly this state (`giveTo`), so a resume is never a contended
	// acquire: nothing runs between `switch_to(other)` and `other` running. A Thread the wake ENDS while
	// parked is never given the slot back, and unwinds holding nothing (`releaseRunFor`). A chain's opener
	// saved its levels as it opened it.
	if !chained {
		s.h.mu.Lock()
		self.saved.chain, self.saved.depth, self.saved.lift = s.h.runChain, s.h.runDepth, s.h.lift
		s.h.runChain, s.h.runDepth = nil, 0
		s.h.schedHolds = true
		s.h.mu.Unlock()
	}
	s.h.endSegmentAt(self)
	return c.Blocking(func() error {
		select {
		case s.back <- handoff{from: self, next: next}:
		case <-s.stop:
			return errThreadKilled
		}
		select {
		case err := <-self.resume:
			return err
		case <-self.kill:
			if hook := afterParkKill.Load(); hook != nil {
				(*hook)()
			}
			return errThreadKilled
		}
	})
}

// afterParkKill is a test seam, nil outside tests. giveBack calls it when the wake ends a Thread parked in a handoff,
// before the kill's error unwinds the Thread's call stack, so a witness can let a core instance's Close reach that
// stack first (grave #1783). TestACreatedThreadsExitWithNoSlotLeavesCloseFree sets it. Atomic, as beforeTickRun is.
var afterParkKill atomic.Pointer[func()]

// park records `self` giving the slot up: its state, its place in the ready queue for a yield, and the
// channels a resume or the wake reaches it by. An implicit Thread's channels are made here, on its first
// handoff, so a lift that never uses 🧵 allocates none.
func (tt *threadTable) park(self *cmThread, state threadState) {
	// A fenced task's Thread stops executing here, so its reader on the caller's fence is dropped (F1); whoever
	// resumes it takes one again. The task's first segment ends after the mark, once the Thread has given up its
	// levels (`endSegmentAt`, ADR 0185's point 4).
	fenceRelease(self)
	tt.mu.Lock()
	if self.resume == nil {
		self.resume = make(chan error, 1)
		self.kill = make(chan struct{})
	}
	self.state = state
	// **A park after Close's sweep is a kill** (grave #1734). The mark precedes the segment's end (ADR 0185's point 4),
	// so a Close the caller makes is after it, but one made from another goroutine while the call runs is not: its
	// sweep found this Thread running and skipped it. `giveBack`'s select then reads the closed `kill` at once, rather
	// than wait for a kill nothing will send.
	//
	// NEUTER, run: drop this, and TestAMarkMadeAfterClosesSweepIsKilled's `park` row finds the Thread suspended and its
	// kill channel open.
	//
	// The `close` is after the body-level unlock, and the ready append's relock has its own unlock in its branch, which
	// TestNoEngineLockIsHeldAcrossAChannelOperation requires: it reads a section as open to the end of the depth it was
	// opened at.
	late := tt.lateKillLocked(self)
	ready := late == nil && state == threadReady
	tt.mu.Unlock()
	if late != nil {
		close(late)
		return
	}
	if ready {
		tt.assertSlotHeld("park") // the giver still holds the slot: park runs before the handoff
		tt.mu.Lock()
		// Only if nothing killed it in that gap: killParked takes a ready Thread out of the queue, and appending it after
		// would leave a killed Thread there for a chain to pop.
		if self.state == threadReady {
			tt.ready = append(tt.ready, self)
		}
		tt.mu.Unlock()
	}
}

// parkLent is park for a suspension that ends a first segment over its lender's hold (ADR 0183's point 3): the
// Thread is marked first, and the segment ends after, so the lender, which runs on at the end, finds it suspended or
// ready. Such a segment holds no reader, so there is none to drop.
//
// NEUTER, run: end the segment before the mark and hold the seam's window there (afterSegmentEnd), as `park` did for
// every Thread before ADR 0185's point 4, and TestALentSuspensionIsMarkedBeforeItsSegmentEnds's sync-lift and
// callback-lift rows trap "thread.yield-then-resume: Thread 2 is not suspended", 3 of 3. Without the seam's window it
// showed in none of 100 runs under -race.
func (tt *threadTable) parkLent(self *cmThread, state threadState) {
	tt.mu.Lock()
	if self.resume == nil {
		self.resume = make(chan error, 1)
		self.kill = make(chan struct{})
	}
	self.state = state
	// After Close's sweep, a kill, as in `park` (grave #1734). The mark precedes the segment's end here, so a Close the
	// caller makes is after it, but one made from another goroutine while the call runs is not.
	//
	// NEUTER, run: drop this, and TestAMarkMadeAfterClosesSweepIsKilled's `parkLent` row finds the Thread suspended and
	// its kill channel open.
	late := tt.lateKillLocked(self)
	ready := late == nil && state == threadReady
	tt.mu.Unlock()
	if late != nil {
		close(late) // after the body-level unlock, park's reason
	} else if ready {
		tt.assertSlotHeld("parkLent") // the lender's hold
		tt.mu.Lock()
		if self.state == threadReady { // park's reason
			tt.ready = append(tt.ready, self)
		}
		tt.mu.Unlock()
	}
	liftTaskOf(self).endFirstSegment()
}

// fenceAdmit takes the reader a fenced task's Thread needs before it runs, if it needs one (F1). False when
// the Thread's caller instance is executing; this scheduler is then kicked when that fence opens.
//
// **A Thread a switch names is admitted inside its caller's own call** (ADR 0185's point 3). `via` is the chain's first
// switcher, nil for a Thread the ready queue gave. Where the switcher's chain holds the caller instance's run slot, the
// switcher is executing in this instance on that chain, so the caller is blocked in a call up the switcher's stack, and
// the reference runs the named Thread inside that call. The reader is keyed on the switcher's chain, so the Thread's
// result stores and calls into the caller re-enter its slot rather than wait for it. A Thread the ready queue gives
// keeps F1's rule: a first segment runs on its caller's chain (F0's corollary), so a Thread resumed by a tick can hold
// the chain its caller is executing guest code on.
//
// NEUTER, run: drop the switcher's admission, and TestASwitchContinuesItsSwitchersSegment's in-call row does not return
// within its bound, as on main.
//
// **The hand-back window exempts the task's implicit Thread alone** (grave #1778). `def:Task.request_cancellation`
// resumes that Thread and no other, and `subtask.cancel` returns once its callback is done, so a Thread the callback
// made ready runs at a later tick. The callback's entry frees this instance's slot before `handBack` ends the window,
// and the free kicks this scheduler when a Thread is ready, so a created Thread exempted here ran inside the cancel.
//
// NEUTER, run (2026-12-18, darwin/arm64): exempt every Thread of the task, as before, and
// TestAThreadReadiedInACancelWaitsForItsCaller's held row reads 1 where wasmtime 49.0.3 reads 0, in 5 of 5 runs.
func (s *cmScheduler) fenceAdmit(t, via *cmThread) bool {
	task := liftTaskOf(t)
	a := task.fenceOf()
	if a == nil || t.fenceKey != nil {
		return true
	}
	s.h.mu.Lock()
	exempt := task.inHandBackLocked() && t.implicit
	key := t.saved.chain
	if key == nil {
		key = t.chain
	}
	var within *runChain
	if via != nil {
		within = via.saved.chain
	}
	s.h.mu.Unlock()
	if exempt {
		return true // inside a caller's cancel, on the caller's thread (#726's hand-back)
	}
	if within != nil && a.fenceReaderWithin(within) {
		t.fenceKey = within
		return true
	}
	if !a.fenceReaderTry(key, s.h) {
		return false
	}
	t.fenceKey = key
	return true
}

// requeueFront puts a Thread the scheduler chose but could not run back at the head of the ready queue, as
// ready: a fenced task's Thread whose caller instance is executing (F1). It runs when that fence opens,
// first, as it would have run now.
func (tt *threadTable) requeueFront(t *cmThread) {
	tt.mu.Lock()
	defer tt.mu.Unlock()
	t.state = threadReady
	tt.ready = append([]*cmThread{t}, tt.ready...)
}

// claim moves a parked Thread to running, for the scheduler about to resume it. False when the Thread is
// no longer parked — the wake ended it first — so the scheduler never sends to a Thread nobody will read.
// A Thread claimed out of the ready queue is removed from it, by identity.
func (tt *threadTable) claim(t *cmThread) bool {
	tt.mu.Lock()
	defer tt.mu.Unlock()
	switch t.state {
	case threadSuspended:
	case threadReady:
		tt.unreadyLocked(t)
	default:
		return false
	}
	t.state = threadRunning
	return true
}

// claimReady is claim for a Thread the scheduler itself put in the ready queue: it moves `t` to running and out of
// the queue only if `t` is still READY there. False when something else moved it first, which is Close's sweep killing
// it or a promote's `takeReady` leaving it SUSPENDED for its promoter (grave #1781).
func (tt *threadTable) claimReady(t *cmThread) bool {
	tt.mu.Lock()
	defer tt.mu.Unlock()
	if t.state != threadReady {
		return false
	}
	tt.unreadyLocked(t)
	t.state = threadRunning
	return true
}

// takeReady is `promote`'s `if other.ready(): other.stop_waiting()`: if `t` is in the ready queue, remove it
// by identity and report true, leaving it SUSPENDED so the handoff that follows resumes it like any
// suspended Thread.
func (tt *threadTable) takeReady(t *cmThread) bool {
	tt.mu.Lock()
	defer tt.mu.Unlock()
	// **An implicit Thread waiting at its YIELD arm is ready too** (#1012). The reference's arm is
	// `wait_until(lambda: inst.exclusive_thread is None)`, so `other.ready()` holds while no task holds
	// `exclusive_thread`, which in Burroughs is a free `entrySem`. It is not in the queue, so nothing is
	// removed; the handoff that follows promotes it (`promoteYielding`).
	if t.implicit && t.yielding {
		// `exclusive_thread is None`: `entrySem` free.
		//
		// **This also counted `entrySem` held by the task's own pending re-entry, and no longer needs to**
		// (#1012's E1, removed under the chair's item 4). That re-entry could take `entrySem` while the
		// promoter ran only because the YIELD arm returned at once, having found the queue empty. Under
		// `yieldHandoff` the arm waits for its chain's reply, so the re-entry cannot start until the chain
		// ends. Measured with both sides widened, E1 removed: 17 in 30 of 30 without the handoff, 0 of 30 with
		// it.
		return tt.h != nil && len(tt.h.entrySem) == 0
	}
	if t.state != threadReady {
		return false
	}
	tt.unreadyLocked(t)
	t.state = threadSuspended
	return true
}

// yieldHandoff is the YIELD arm as a slot-carrying handoff (the chair's item 4, ADR 0101's detach pattern).
// It is called by an entry that has released `entrySem` and returned YIELD, in place of freeing the run slot.
// If the instance has a scheduler with Threads ready, the slot goes straight to the scheduler, with this
// task's implicit Thread registered as waiting at its YIELD arm (`yielding`) before the handoff is sent.
// It reports whether the slot was handed over. If it was not, the caller frees it.
//
// In the pin, the callback's return, the clearing of `exclusive_thread` and the YIELD arm's wait happen with
// no other Thread running. Freeing the slot first opened the windows #1012 closed one patch at a time: a
// kick could run a promoter before this task was waiting. Handed over, the slot is never free between the
// return and the wait.
//
// **The four #1012 patches, re-measured on this, each removed with its window widened:**
//   - **M1, `markYield`: removed.** It marked the arm before the release. Widened, without the handoff: 17
//     in 30 of 30; with it: 0 of 30. The marking is this function's, made while the slot is held.
//   - **O1, `entrySem` released before the run slot: kept.** Reversed and widened: 17 in 30 of 30, because a
//     promote reads `exclusive_thread`, which must already be clear when the scheduler runs.
//   - **E1, `entryHeld`: removed.** See `takeReady`.
//   - **P2, `promotedWait`: kept.** Removed, the fixture reads 0 of 100, because this fixture's stale tick came
//     from the freed slot, which no longer frees. But any other release with Threads ready still kicks: with
//     one injected tick while the promoted task re-enters, 17 in 30 of 30 without it, 0 of 30 with it.
//
// A stale promote signal is drained before `yielding` is set, outside the lock (§4 B-MM-3), so only a stale
// one can be drained, as `markYield` did.
func (tt *threadTable) yieldHandoff(h *asyncHandles, idx uint32, ch *runChain, res []interp.Value) bool {
	if len(res) != 1 || uint32(res[0].Bits)&0xf != uint32(callbackYield) {
		return false
	}
	t := tt.get(idx)
	if t == nil {
		return false
	}
	tt.mu.Lock()
	s, n := tt.sched, len(tt.ready)
	tt.mu.Unlock()
	if s == nil || n == 0 {
		return false
	}
	h.mu.Lock()
	if h.runChain != ch || h.runDepth != 1 {
		h.mu.Unlock()
		return false // not this entry's own outermost hold: release it the ordinary way
	}
	h.runChain, h.runDepth = nil, 0
	h.schedHolds = true
	h.mu.Unlock()
	reply := make(chan error, 1)
	tt.mu.Lock()
	if t.promoted == nil {
		t.promoted = make(chan struct{}, 1)
	}
	promoted := t.promoted
	tt.mu.Unlock()
	select {
	case <-promoted:
	default:
	}
	tt.mu.Lock()
	t.yielding = true
	t.yieldReply = reply
	tt.mu.Unlock()
	select {
	case s.back <- handoff{from: t, yielded: reply}:
	case <-s.stop:
		reply <- errThreadKilled
	}
	return true
}

// entering records that task Thread i is starting an entry (#1012): it is no longer at a YIELD arm, and if a
// promote was waiting for it to re-enter, the wait is over and the queue may run again.
func (tt *threadTable) entering(i uint32) {
	t := tt.get(i)
	if t == nil {
		return
	}
	tt.mu.Lock()
	defer tt.mu.Unlock()
	t.yielding = false
	if tt.promotedWait == t {
		tt.promotedWait = nil
	}
}

// promoteYielding switches to an implicit Thread that waits at its YIELD arm (#1012): it signals
// `yieldPoint` to return, and reports true. The caller ends its chain, because control now belongs to that
// task's callback, which runs before the promoter resumes. The promoter is already ready in the queue (the
// `yield-*` forms park it there), so it runs at the next scheduling point.
func (tt *threadTable) promoteYielding(t *cmThread) bool {
	tt.mu.Lock()
	if !t.implicit || !t.yielding || t.promoted == nil {
		tt.mu.Unlock()
		return false
	}
	ch := t.promoted
	// Until that task re-enters, the queue does not run: control is its callback's (`switch_to`), and a
	// stale tick that wins the slot meanwhile must not resume the promoter first. Measured: before this,
	// 45 of 100 runs of `promote-implicit` read 17 after a successful promote.
	tt.promotedWait = t
	tt.mu.Unlock()
	// The signal after the unlock (§4 B-MM-3): capacity 1 and non-blocking, so a duplicate is dropped.
	select {
	case ch <- struct{}{}:
	default:
	}
	return true
}

func (tt *threadTable) unreadyLocked(t *cmThread) {
	for i, r := range tt.ready {
		if r == t {
			tt.ready = append(tt.ready[:i], tt.ready[i+1:]...)
			return
		}
	}
}

// yieldPoint is the callback loop's YIELD arm: the scheduling point (`yieldWait`), then the store lockdown's
// check, which makes the arm a suspension point that a locked store ends (#1265, ADR 0105).
//
// ADR 0105 ends a call in flight when the store locks "at a suspension point, through a lock case in the async
// waits", and the WAIT arm's `awaitEvent` has that case. This arm had none. A callback that YIELDs and calls no
// built-in therefore re-entered forever on a store another call's trap or exit had locked: a composed child's
// created Thread calling `wasi:cli/exit` after its own task had returned locked the store as an orphan, and the
// run's YIELD loop never saw it. wasmtime 49.0.3 exits with the Thread's code (`cmthreads/exit-from-thread`).
//
// **This task's own fault is not answered here.** A trap routed to it is reported by the loop's next pass as
// that trap, unchanged, which ADR 0105 requires of the trapping call. The lock that the same routing set would
// otherwise be reported in its place, wrapped as ErrInstanceLocked.
//
// NEUTER: return `yieldWait`'s result alone, and TestAThreadsExitEndsARunThatYields's two YIELD arms hang where
// wasmtime exits 9: the run's callback YIELDs forever. Drop the `faultOf` test, and
// TestAThreadsTrapAtItsTasksYieldIsTheCallsOwn's call returns ErrInstanceLocked wrapping its own trap.
func (tt *threadTable) yieldPoint(task *liftTask) error {
	err := tt.yieldWait(task)
	if err == nil && tt.faultOf(tt.get(task.threadIdx)) == nil {
		err = tt.lock.locked()
	}
	return err
}

// yieldWait is the YIELD arm as a scheduling point: hand the ready queue to the scheduler, which takes the
// run slot for it, and wait for the chain to end. It takes no slot itself (ADR 0101's Option A, point 3; see
// the body).
//
// The reference's YIELD arm is
//
//	inst.exclusive_thread = None
//	thread.wait_until(lambda: inst.exclusive_thread is None)
//
// and `Thread.wait_until` either returns at once (half the time, `random.randint(0,1)`) or starts waiting
// and blocks so `Store.tick` can `random.choice` among ready candidates. **This takes the blocking branch
// every time and runs the ready queue FIFO**: both are choices the reference permits, and
// `cmthreads/spawn.wat` tolerates either branch by re-YIELDing until its body has run.
//
// It replaces the second build slice's `runReady`, which waited for each Thread's goroutine to EXIT and so
// deadlocked on the first Thread that suspended partway: its `done` could close only after a resume that
// only the blocked `runReady` could have issued.
//
// Nothing to do, and no slot taken, when no Thread is ready — including on every instance that has never
// executed `thread.new-indirect`, which has no scheduler to ask.
func (tt *threadTable) yieldWait(task *liftTask) error {
	// **The entry handed the slot over at YIELD** (`yieldHandoff`): its chain is already running, and the
	// arm waits for that chain's reply. No request is sent. Checked first, because the queue may already be
	// empty by now, and the reply is owed either way.
	self := tt.get(task.threadIdx)
	tt.mu.Lock()
	s, n := tt.sched, len(tt.ready)
	var handed chan error
	var promotedCh chan struct{}
	if self != nil {
		handed, self.yieldReply = self.yieldReply, nil
		promotedCh = self.promoted
	}
	tt.mu.Unlock()
	if handed != nil {
		faulted := tt.faultChan(self)
		select {
		case err := <-handed:
			return err
		case <-s.stop:
			return errThreadKilled
		case <-task.context().Done():
			return nil
		case <-faulted:
			return nil
		case <-promotedCh:
			return nil // a promote switched to this task: its callback runs now, ahead of the queue
		}
	}
	if s == nil || n == 0 {
		return nil
	}
	// **Under ADR 0101's Option A this takes neither `entrySem` nor the run slot** (point 3). The
	// reference has already cleared `exclusive_thread` by the time its YIELD arm runs — `canon_lift`'s
	// loop sets `inst.exclusive_thread = None` on every callback return, before the `match code:` — so
	// another async task may enter while this one's Threads run. Re-taking `entrySem` here was a
	// divergence. The scheduler acquires the slot on the queue's behalf, and the callback re-entry takes
	// both back through `enterAndInvoke`.
	//
	// **And it blocks until the scheduler replies**, so the re-entry cannot race the queue (the chair's item
	// 2). The reply comes once the chain has drained the queue and freed the slot. The wait also answers:
	//   - `stop`;
	//   - the task's context, because the loop's re-entry delivers the cancellation;
	//   - the task's fault, because the loop's next pass reports it.
	//
	// An abandoned wait leaves `reply` unread, which is safe: it has capacity 1, so the scheduler never
	// blocks on it.
	ctxDone := task.context().Done()
	faulted := tt.faultChan(self)
	// **Waiting at the YIELD arm is a state a promote can see** (#1012). On this path the entry did not hand
	// the slot over (the queue was empty then). A promote's signal is still taken first, so the request
	// below is never sent after a switch happened. The next entry clears the state (`entering`).
	var promoted chan struct{}
	if self != nil {
		tt.mu.Lock()
		promoted = self.promoted
		tt.mu.Unlock()
	}
	select {
	case <-promoted:
		return nil
	default:
	}
	reply := make(chan error, 1)
	select {
	case s.yield <- reply:
	case <-s.stop:
		return errThreadKilled
	case <-ctxDone:
		return nil
	case <-faulted:
		return nil
	case <-promoted:
		return nil
	}
	select {
	case err := <-reply:
		return err
	case <-s.stop:
		return errThreadKilled
	case <-ctxDone:
		return nil
	case <-faulted:
		return nil
	case <-promoted:
		return nil // a promote switched to this task: its callback runs now, ahead of the queue
	}
}

// stopScheduler ends the scheduler goroutine and waits for it. Called by `walker.close` LAST — after every
// parked Thread has been woken and the core instances closed — so the scheduler is never left waiting on a
// handoff that will not come, and never outlives the instance.
func (tt *threadTable) stopScheduler() {
	tt.mu.Lock()
	s := tt.sched
	tt.mu.Unlock()
	if s == nil {
		return
	}
	close(s.stop)
	<-s.done
}
