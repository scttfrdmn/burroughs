// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"encoding/binary"
	"fmt"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// gate:async slice-1 increment 2a-i-B-2: the waitable-set loop — the canon built-ins that observe a
// blocked subtask's resolution.
//
// After the blocking arm registers a subtask and returns its `subtaski` (async_lower.go), the guest:
//   waitable-set.new  -> allocates a waitable set, returns its index `si`
//   waitable.join     -> joins subtask `wi` to set `si`
//   waitable-set.wait -> BLOCKS the calling agent until a member of the set has resolved, then stores the
//                        event payload `(subtaski, state)` at a ptr and returns the event code
// The park is `CanonCaller.Blocking` (the real §5 excursion): the agent is marked blocked for the whole
// wait, so a sibling agent keeps running (H-1/H-4) and a concurrent Stop reaches its safepoint on the
// blocked mark without waking the waiter (SP-5). The wait's inner loop selects on the set's wake channel
// AND the caller's context, so Close tears the agent down (H-3). Resolution fires on the impl's own
// goroutine and is synchronized with the parked read by TWO edges, not one (the §4 B-MM-1 acquire edge at
// the async-wake crossing — corrected here after the litmus witness, as SP-6 corrected safepoint.go): the
// wake channel's close→receive (signalLocked closes it after the write; the parked select receives it) is
// the carrier when the guest genuinely parked, and asyncHandles' mutex is the carrier when the guest
// pre-finds an already-armed event on its first pendingEventLocked check. Both are load-bearing — the
// channel delivers the resume, the mutex guards the readiness state — so neither is a "redundant" edge a
// reader may delete: removing the channel means a parked guest never wakes, removing the mutex races the
// handle table. B-MM-1's async-wake acquire edge is thus IDENTICAL to the wake delivery, not merely carried
// alongside it (litmus TestBMM1AsyncWakeIsAnAcquireEdgeOverTheAddressSpace).

// eventCode mirrors definitions.py EventCode (def:EventCode). Slice-1 delivered NONE and SUBTASK; the
// enum is now complete, TASK_CANCELLED having been the last gap (ADR 0094).
type eventCode uint32

const (
	eventNone        eventCode = 0
	eventSubtask     eventCode = 1
	eventStreamRead  eventCode = 2 // definitions.py EventCode.STREAM_READ (def:EventCode.STREAM_READ)
	eventStreamWrite eventCode = 3 // definitions.py EventCode.STREAM_WRITE (def:EventCode.STREAM_WRITE)
	eventFutureRead  eventCode = 4 // definitions.py EventCode.FUTURE_READ (def:EventCode.FUTURE_READ)
	eventFutureWrite eventCode = 5 // definitions.py EventCode.FUTURE_WRITE (def:EventCode.FUTURE_WRITE)

	// eventTaskCancelled is delivered to the LIFT's callback, not by a waitable set — the lift loop
	// synthesises it from the task's own state (def:canon_lift.thread_func, both of its `deliver_pending_cancel` checks) rather than receiving it from a member.
	// It lives in this enum anyway because the enum is the ABI's, and a code the guest can see must be
	// named where a reader looks the codes up.
	eventTaskCancelled eventCode = 6 // definitions.py EventCode.TASK_CANCELLED (def:EventCode.TASK_CANCELLED)
)

// event is a waitable-set.wait result (definitions.py EventTuple / unpack_event, def:unpack_event): a code
// plus two u32 payloads. For a SUBTASK event the payload is (subtaski, subtask state).
type event struct {
	code   eventCode
	p1, p2 uint32
	// timer marks a clock wait's RETURNED event, which only its timer makes (`subtask.clockWait`). It never reaches
	// the guest: storeEvent writes p1 and p2. Only §3 SP-3's witness counts read it (#1815).
	timer bool
	// armedBy is the agent whose `stream.read` or `stream.write` started the copy this event ends. readiedBy is the
	// agent whose `stream.write` completed the read, for a STREAM_READ that a guest's own write made. Each is zero for
	// any other event: a future's, a subtask's, a copy a host started or completed. Neither reaches the guest, and
	// only §6's witness counts read them (#1818).
	armedBy, readiedBy interp.ThreadID
}

// waitable is a member of a waitable set: a thing that, once its async operation resolves, has a pending
// event for a parked waitable-set.wait to deliver. It is deliberately MINIMAL — only what the set's
// delivery loop needs (pendingEventLocked) and the join back-pointer both kinds need (joinTo). Anything
// specific to one kind (a subtask's resolution, a future end's copy) stays on that kind, reached where the
// kind is known, so a second kind cannot drift behind a method it stubs out. Implementers: *subtask
// (gate:async 2a-i-B) and *readableFutureEnd (increment 3).
type waitable interface {
	// pendingEventLocked returns this waitable's deliverable event and marks it taken, or (event{}, false)
	// if it is not yet resolved. The caller holds asyncHandles.mu.
	pendingEventLocked() (event, bool)
	// hasPendingEventLocked is pendingEventLocked without taking the event: the reference's
	// `has_pending_event`, which the sync tail's candidate test reads (#1005). The caller holds
	// asyncHandles.mu.
	hasPendingEventLocked() bool
	// joinTo records the set this waitable belongs to, so its own resolution can wake the set's waiters.
	joinTo(s *waitableSet)
	// currentSet reports the set this waitable is joined to, or nil. Needed because `waitable.join` must
	// REMOVE the waitable from its previous set before adding it to the new one (def:Waitable.join), and only
	// the waitable knows which set that was. The caller holds asyncHandles.mu.
	currentSet() *waitableSet
}

// waitableSet is a set of waitables a guest agent can block on. `wake` is closed-and-replaced each time a
// member resolves, so a parked waitable-set.wait selecting on it re-checks for a pending event (a condition
// variable expressed as a channel, so the same wait can also select on the caller's context for Close). All
// fields are guarded by the owning asyncHandles' mutex.
type waitableSet struct {
	members []waitable
	// ready is the members that became ready, in the order they did: what a take reads, so that draining the set by
	// `waitable-set.poll` until NONE costs O(1) per event and not a scan of every member per poll (#1338, contract
	// §6 R-1 as amended on #1334: "repeated `waitable-set.poll` until it reports none, at O(1) per event").
	//
	// **An entry is a hint, re-checked at the take**, so it may be stale: its member left the set, or its event was
	// taken another way (a cancel or a read takes its own end's event inline). A take discards a stale entry, and
	// every member that becomes ready while joined, or is joined while ready, is appended again (`signalLocked`,
	// `joinWaitableLocked`), so a discarded entry loses nothing. A member may appear twice; its event is taken once,
	// because taking it clears it. `compactLocked` bounds the queue at twice the members.
	//
	// **The order is readiness, not join order.** The scan took the first ready member in join order, so a member
	// joined early and ready often was always taken first and a later one could wait behind it without bound. The
	// pin's `get_pending_event` shuffles its members (def:WaitableSet.get_pending_event:"random.shuffle(self.elems)"),
	// so no order is the pin's, and readiness order is the one in which no ready member waits behind another's later
	// event.
	ready []waitable
	wake  chan struct{}
	// waiting counts the agents and lift loops currently parked on this set — the model's
	// `WaitableSet.num_waiting` (def:WaitableSet.num_waiting), which `WaitableSet.drop` traps on (def:WaitableSet.drop:"trap_if(self.num_waiting > 0)").
	//
	// Both parks increment it, and that is not a detail: the model counts in `wait` (def:WaitableSet.wait) **and**
	// in `wait_from_callback` (def:WaitableSet.wait_from_callback), so the stackless park is as much a waiter as the blocking
	// excursion. Counting only one of them would make `drop`'s trap depend on which park a guest happened
	// to use.
	waiting int
	// drainBy is the agent whose `waitable-set.poll`s last took events from this set, and drainRun how many it took in
	// a row: §6's batch count (`asyncHandles.longestDrain`, #1818). A poll by another agent, a poll that finds NONE,
	// or a wait by the same agent ends the run.
	drainBy  interp.ThreadID
	drainRun uint64
}

// noteDrainLocked is §6's batch count (#1818): a poll by agent `by` that took an event extends that agent's run on
// this set, and one that found none ends whichever run there was, since the set was then empty. The caller holds
// asyncHandles.mu.
func (s *waitableSet) noteDrainLocked(h *asyncHandles, by interp.ThreadID, took bool) {
	if !took {
		s.drainBy, s.drainRun = 0, 0
		return
	}
	if s.drainBy != by {
		s.drainBy, s.drainRun = by, 0
	}
	s.drainRun++
	if s.drainRun > h.longestDrain.Load() {
		h.longestDrain.Store(s.drainRun)
	}
}

// countTake is §6's per-event count (#1818): an event that agent `me` took, by wait or by poll, of a stream copy
// another agent had started.
func (h *asyncHandles) countTake(ev event, me interp.ThreadID) {
	if ev.armedBy != 0 && ev.armedBy != me {
		h.eventsTakenOffArmer.Add(1)
	}
}

// pendingEventLocked returns the earliest-ready member's deliverable event, or (event{}, false) if none is
// ready. The caller holds asyncHandles.mu. Mirrors WaitableSet.get_pending_event (def:WaitableSet.get_pending_event) — kind
// -agnostic: whichever member kind is ready supplies its own (code, p1, p2).
//
// **It reads the ready queue, not the members** (#1338, R-1's O(1) per event). It scanned every member, so a guest
// draining k events from a set of m members by `waitable-set.poll` paid O(k·m), which a netpoller's set of many
// idle sockets and one ready one makes O(m) per event.
//
// NEUTER, run: scan s.members as before, and TestDrainingASetCostsOnePerEventNotOnePerMember reads 36836 member
// inspections for 8 events from 4096 members, where it allows 16, and 4096 for the take that finds none.
func (s *waitableSet) pendingEventLocked() (event, bool) {
	for len(s.ready) > 0 {
		m := s.ready[0]
		s.ready[0] = nil
		s.ready = s.ready[1:]
		if m.currentSet() != s {
			continue // it left the set after it became ready
		}
		if e, ok := m.pendingEventLocked(); ok {
			return e, true
		}
	}
	return event{}, false
}

// hasPendingEventLocked reports whether some member has an event to deliver, without taking it: the
// reference's `WaitableSet.has_pending_event`, which is a waiting Thread's `ready_func` (#1005). The caller
// holds asyncHandles.mu. It discards the stale entries at the queue's head, as a take would, and no others.
func (s *waitableSet) hasPendingEventLocked() bool {
	for len(s.ready) > 0 {
		if m := s.ready[0]; m.currentSet() == s && m.hasPendingEventLocked() {
			return true
		}
		s.ready[0] = nil
		s.ready = s.ready[1:]
	}
	return false
}

// readySlack is how far the ready queue may outgrow twice the members before it is compacted: enough that a set of
// one or two members is not compacted at every event.
const readySlack = 8

// compactLocked drops the ready queue's stale entries and its duplicates, keeping each live member's first place.
// It runs only once the queue holds more than twice the members (plus readySlack), and afterwards it holds at most
// one entry per member, so at least as many entries are dropped as kept and its cost is O(1) per entry appended. It
// is what bounds the queue of a set whose members' events are taken inline and that nobody polls. The caller holds
// asyncHandles.mu.
func (s *waitableSet) compactLocked() {
	seen := make(map[waitable]struct{}, len(s.members))
	kept := s.ready[:0]
	for _, m := range s.ready {
		if _, dup := seen[m]; dup || m.currentSet() != s || !m.hasPendingEventLocked() {
			continue
		}
		seen[m] = struct{}{}
		kept = append(kept, m)
	}
	clear(s.ready[len(kept):])
	s.ready = kept
}

// waitTake is a sync `waitable-set.wait`'s readiness, as the sync tail reads it.
//
// **A wait that has taken its event is ready, though the set no longer has one** (#1031). The wait body takes
// the event under asyncHandles.mu and returns. The waiter leaves `threadWaiting` only afterwards, when
// `suspending` re-takes the thread table's lock. Between the two, the set's `has_pending_event` is false for
// a waiter still marked waiting. A chain ending in that gap ran `syncTail`, found no candidate, and killed a
// waiter that held its event: 17 in 2,000 under `-race -cpu 2` on `sync-wait-own-thread`, where both oracles
// return 7. In the reference a woken Thread is running before it reads its event, so the state cannot arise.
//
// `taken` and the set are read and written under asyncHandles.mu, which `syncTail` holds while it reads
// readiness, so taking the event and becoming ready are one step to it.
//
// NEUTER THIS: `readyLocked` returning the set's readiness alone fails
// `TestASyncTailCountsAWaiterThatHasTakenItsEvent`.
type waitTake struct {
	set   *waitableSet
	taken bool
}

// readyLocked is the reference's `has_pending_event`, or this wait has already taken its event. The caller
// holds asyncHandles.mu.
func (w *waitTake) readyLocked() bool { return w.taken || w.set.hasPendingEventLocked() }

// takeLocked takes the set's pending event, if any, and records that it did. The caller holds
// asyncHandles.mu.
func (w *waitTake) takeLocked() (event, bool) {
	e, ok := w.set.pendingEventLocked()
	if ok {
		w.taken = true
	}
	return e, ok
}

// signalLocked records that member w has an event, and wakes every agent and lift loop parked on the set. The
// caller holds mu and has just resolved w (the member reaches its set through the joinTo back-pointer, where its
// own kind is known).
//
// **The wake is a broadcast, and it reaches a waiter on any agent** (#1338, contract §6 R-1 as amended on #1334: a
// wait on one agent returns when another agent of the instance makes an event ready on its set). A waiter reads
// `wake` under mu in the same critical section in which it finds no event, and waits on the channel it read. An
// event made ready before that section is found by it; one made ready after it closes the channel the waiter holds.
// So no wake falls between a waiter's check and its park, whichever agent makes the event ready, and the agents need
// no waiter count: every waiter wakes, one takes the event, and the others look again.
//
// NEUTER, run: drop the close, and all six rows of TestAWaitOnOneAgentIsWokenByAnotherAgentsEvent fail in their
// first run at run's 5s join, each naming its waiter parked in waitableSetWait. NEUTER, run: drop the append, and
// the waiters wake to an empty queue: the future row fails the same way, and so does
// TestPollAndWaitOnOneSetAcrossAgentsNeitherLoseNorDuplicate, naming its two waiters.
func (s *waitableSet) signalLocked(w waitable) {
	s.ready = append(s.ready, w)
	if len(s.ready) > 2*len(s.members)+readySlack {
		s.compactLocked()
	}
	close(s.wake)
	s.wake = make(chan struct{})
}

// Every `waitable` implementer, asserted AT COMPILE TIME — which exists because adding `currentSet` to
// the interface broke three of these five **at runtime, not at build** (#871).
//
// `handleWaitable` reaches a waitable by dynamic type assertion, so a type that stops satisfying the
// interface does not fail to compile: it silently stops being a waitable, and `waitable.join` answers
// "handle 1 is not a waitable" about a handle that plainly is one. Six tests caught it, which was luck
// about coverage rather than a property of the code — nothing would have caught it for a kind no test
// drove. These lines turn the next such change into a build error.
var (
	_ waitable = (*subtask)(nil)
	_ waitable = (*readableFutureEnd)(nil)
	_ waitable = (*writableFutureEnd)(nil)
	_ waitable = (*readableStreamEnd)(nil)
	_ waitable = (*writableStreamEnd)(nil)
)

// removeLocked drops w from the set's members. The caller holds asyncHandles.mu.
//
// Interface values compare by identity here because every implementer is a pointer (*subtask,
// *readableFutureEnd) — which is also why a waitable cannot be a value type without this silently
// matching the wrong member.
func (s *waitableSet) removeLocked(w waitable) {
	for i, m := range s.members {
		if m == w {
			s.members = append(s.members[:i], s.members[i+1:]...)
			return
		}
	}
}

// joinWaitableLocked moves w into set, or out of any set when set is nil — the whole of the model's
// `Waitable.join` (def:Waitable.join), which is three steps and not one:
//
//	if self.wset:  self.wset.elems.remove(self)    # leave the old set
//	self.wset = wset                               # record the new one
//	if wset:       wset.elems.append(self)         # join it
//
// # Both of the first two steps were missing (#871)
//
// `waitable.join` did only the record-and-append half. **The `si == 0` unjoin trapped** as "handle 0 is
// not a waitable set", which this engine's own comment had recorded as unexercised — and the stackless
// park is what exercises it, because a guest that parks and resumes unjoins its subtask afterwards. **And
// a re-join never left the old set**, so a waitable stayed a member of every set it had ever been in and
// its resolution would wake waiters on all of them. The second was not needed by any witness; it is
// repaired because it is the same model line, read in the same sitting, and a comment claiming to
// implement `join` while implementing a third of it is the testimony defect this corpus keeps paying for.
//
// The caller holds asyncHandles.mu.
//
// # A waitable joined while ready makes its new set ready (#1338)
//
// **Joining an already-ready waitable signals the set**, as a member becoming ready does. The pin's waiter re-reads
// `has_pending_event` at every tick (def:WaitableSet.wait:"current_thread().wait_until(self.has_pending_event)"), so
// a join that makes it true is seen. Here a waiter re-reads only when its set is signalled, and the join signalled
// nothing: a member's own resolution signals only the set it was in when it resolved. So an agent that waited on a
// set while another agent joined a ready waitable to it waited for ever, which contract §6 R-1's amendment names as
// a wake that must arrive ("a join"). It was not reachable with one agent: a lone agent that joins a ready waitable
// and then waits finds the event at its first check.
//
// **And since the take reads the ready queue, this is also how a waitable joined while ready is found at all**, by
// any waiter, on any agent.
//
// NEUTER, run: drop the signal, and TestAWaitOnOneAgentIsWokenByAnotherAgentsEvent's join row fails in its first
// run, at run's 5s join, naming its waiter parked in waitableSetWait; and
// TestDrainingASetCostsOnePerEventNotOnePerMember's take after a ready join finds nothing.
func joinWaitableLocked(w waitable, set *waitableSet) {
	if old := w.currentSet(); old != nil {
		old.removeLocked(w)
	}
	w.joinTo(set)
	if set != nil {
		set.members = append(set.members, w)
		if w.hasPendingEventLocked() {
			set.signalLocked(w)
		}
	}
}

// waitableSetNew implements `canon waitable-set.new` (definitions.py:canon_waitable_set_new): allocate a waitable set in the
// instance table, return its index.
func waitableSetNew(h *asyncHandles) interp.CanonFunc {
	return func(_ *interp.CanonCaller, _ []interp.Value) ([]interp.Value, error) {
		h.mu.Lock()
		si := h.addLocked(&waitableSet{wake: make(chan struct{})})
		h.mu.Unlock()
		return []interp.Value{interp.I32(int32(si))}, nil
	}
}

// waitableJoin implements `canon waitable.join` (definitions.py:canon_waitable_join): join waitable `wi` to set `si`, or
// UNJOIN it when si is 0.
//
// `si == 0` is `w.join(None)` in the model (def:canon_waitable_join:"w.join(None)"), not an error — and it was refused here as
// "handle 0 is not a waitable set" until #871, whose park is what first drove a guest through it. The
// deferral was recorded in this comment ("si == 0 (unjoin) is not exercised by the blocking-arm round
// trip"), so the trigger was named before it fired; what the note could not say was that the trigger would
// be another slice's mechanism rather than a new guest.
func waitableJoin(h *asyncHandles) interp.CanonFunc {
	return func(_ *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) < 2 {
			return nil, fmt.Errorf("component: waitable.join: got %d args, want (wi, si)", len(args))
		}
		wi, si := uint32(args[0].Bits), uint32(args[1].Bits)
		h.mu.Lock()
		defer h.mu.Unlock()
		// Either handle of the wrong kind traps (#1282):
		// def:canon_waitable_join:"trap_if(not isinstance(w, Waitable))", and, for a nonzero si,
		// def:canon_waitable_join:"trap_if(not isinstance(wset, WaitableSet))".
		//
		// NEUTER: return a Go error from either, and TestAWrongKindHandleTraps's join-set-as-waitable or
		// join-end-as-set row fails.
		w, ok := handleWaitable(h, wi)
		if !ok {
			return nil, wrongKindTrap("waitable.join", wi, "a waitable", "def:canon_waitable_join")
		}
		// def:canon_waitable_join:"trap_if(w.has_sync_waiter)", for a future end a sync copy waits on (#1352). A sync
		// subtask.cancel's waiter is not tracked here.
		//
		// NEUTER, run: drop this check, and TestASyncFutureCopyBlocksAsThePinDoes' sync-read-joined-by-thread row traps
		// at run's sync tail instead of in T, T having joined the waiting reader; every other row passes.
		if sw, has := w.(interface{ syncWaiterLocked() bool }); has && sw.syncWaiterLocked() {
			return nil, &interp.Trap{Reason: fmt.Sprintf("waitable.join: end %d has a sync copy waiting on it, so another "+
				"Thread may not join it to a set (def:canon_waitable_join: trap_if(w.has_sync_waiter))", wi)}
		}
		// si == 0 unjoins; any other index must name a real set. The order matters: a zero index is NOT
		// looked up, because handle 0 is the table's reserved nil sentinel and would fail the type check.
		var set *waitableSet
		if si != 0 {
			set, ok = handleAt[*waitableSet](h, si)
			if !ok {
				return nil, wrongKindTrap("waitable.join", si, "a waitable set", "def:canon_waitable_join")
			}
		}
		joinWaitableLocked(w, set)
		return nil, nil
	}
}

// waitableSetWait implements `canon waitable-set.wait` (definitions.py:canon_waitable_set_wait): block the calling agent until
// a member of set `si` has a pending event, store the event payload at `ptr`, return the event code. The
// park is a real §5 blocking excursion (CanonCaller.Blocking) — the agent is marked blocked throughout, so
// siblings run and a Stop reaches its safepoint without waking it; the inner select also watches the
// caller's context so Close terminates it.
func waitableSetWait(h *asyncHandles) interp.CanonFunc {
	return func(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) < 2 {
			return nil, fmt.Errorf("component: waitable-set.wait: got %d args, want (si, ptr)", len(args))
		}
		si, ptr := uint32(args[0].Bits), uint32(args[1].Bits)
		// num_waiting (def:WaitableSet.wait): counted for the whole park, so waitable-set.drop traps on a set this
		// agent is parked on. Decremented however the park ends, including the context-cancelled exit —
		// a leaked count would make the set permanently undroppable.
		//
		// **Counted in the critical section that looks the set up** (#1336, ADR 0130's §6). They were two, which
		// one agent at a time could not tell apart. With several, another agent's `waitable-set.drop` between them
		// removed a set this one then waited on, and neither call trapped: the two operations were not
		// linearizable, as R-4's append requires of a handle table its agents share.
		me := c.Thread()
		h.mu.Lock()
		set, ok := handleAt[*waitableSet](h, si)
		if ok {
			set.waiting++
			if set.drainBy == me { // a wait ends this agent's run of polls (§6's batch count)
				set.drainBy, set.drainRun = 0, 0
			}
		}
		h.mu.Unlock()
		// def:canon_waitable_set_wait:"trap_if(not isinstance(wset, WaitableSet))" (#1282).
		//
		// NEUTER: return a Go error, and TestAWrongKindHandleTraps's wait-end row fails.
		if !ok {
			return nil, wrongKindTrap("waitable-set.wait", si, "a waitable set", "def:canon_waitable_set_wait")
		}
		defer func() {
			h.mu.Lock()
			set.waiting--
			h.mu.Unlock()
		}()

		var ev event
		// `h.suspending` inside the excursion: this is where the reference's thread SUSPENDS (`wait_until`),
		// so another task of the instance may execute meanwhile, and this one takes the run slot back before
		// it stores the event (ADR 0101). Without the slot this was #975: the sync path took none, so two
		// waiters woke and stored their events at `ptr` in parallel.
		// The wait's readiness, which the sync tail's candidate test reads (#1005), is `waitTake.readyLocked`:
		// the reference's `ready_func`, plus the event this wait has already taken (#1031).
		wt := &waitTake{set: set}
		// §5's counts (`asyncHandles.waitSuspends`). The overtaken one is read inside the suspension, which is exactly
		// the window the agent is suspended for. After `Blocking` would miss a wait Close ended, since a closed world's
		// agent unwinds at `leaveBlocked`'s poll and never returns to this function.
		h.waitSuspends.Add(1)
		// parked is whether this wait waited for a wake before it took its event: §6's cross-agent count.
		parked := false
		// `true`: both oracles trap this wait at the sync tail with no candidate, gate on or off (syncTail).
		err := c.Blocking(h.suspending(c, wt.readyLocked, true, func(abort <-chan struct{}) error {
			ended := c.HostCallsEnded()
			defer func() {
				if c.HostCallsEnded() > ended {
					h.waitSuspendsOvertaken.Add(1)
				}
			}()
			for {
				h.mu.Lock()
				if e, ready := wt.takeLocked(); ready {
					ev = e
					h.mu.Unlock()
					return nil
				}
				wake := set.wake
				h.mu.Unlock()
				select {
				case <-wake: // a member resolved (or another waiter's cycle) — re-check
					parked = true
				case <-c.Context().Done(): // Close: tear the agent down (H-3)
					return c.Context().Err()
				case <-abort: // a trap in this Thread's task ended it (ADR 0101's Option A, point 7)
					return nil // `suspending` returns the abort's error
				case <-h.lock.wait(): // another call's trap locked the store (#1040): end at this suspension
					return h.lock.locked()
				}
			}
		}))
		if err != nil {
			return nil, err
		}
		// Store the event payload (p1, p2) as two little-endian u32 at ptr (unpack_event), return the code.
		if serr := storeEvent(c, "waitable-set.wait", ptr, ev); serr != nil {
			return nil, serr
		}
		if ev.timer {
			h.timerEventsByWait.Add(1)
		}
		h.waitResumes.Add(1)
		// §6's counts (#1818). A wait that parked and took an event another agent's write made ready was woken by that
		// agent: the event was not there at its first look.
		if parked && ev.readiedBy != 0 && ev.readiedBy != me {
			h.crossAgentWakes.Add(1)
		}
		h.countTake(ev, me)
		return []interp.Value{interp.I32(int32(ev.code))}, nil
	}
}

// storeEvent is the pin's `unpack_event` (`definitions.py` since 2e7895c, upstream #741): it traps unless `ptr` is
// 4-aligned and the 8-byte event fits in memory, then stores (p1, p2) as two little-endian u32.
//
// **The two checks entered the pin when it moved from 2bed77e**, which had neither (#1026). Burroughs stored at any
// address and reported an out-of-bounds store as a plain error. Read before the fix, with a callback task
// polling an empty set at ptr 1 (`testdata/poll-misaligned.wat`): wasmtime 49.0.2 traps *"pointer not
// aligned"*, 10 of 10, and the pin traps. Burroughs returned 100. The aligned control reads 100 on all three.
func storeEvent(c *interp.CanonCaller, op string, ptr uint32, ev event) error {
	if ptr%4 != 0 {
		return &interp.Trap{Reason: fmt.Sprintf("%s: pointer not aligned: the event pointer %d is not a multiple of 4 "+
			"(the pin's unpack_event)", op, ptr)}
	}
	var buf [8]byte
	binary.LittleEndian.PutUint32(buf[0:4], ev.p1)
	binary.LittleEndian.PutUint32(buf[4:8], ev.p2)
	if werr := c.Write(uint64(ptr), buf[:]); werr != nil {
		return &interp.Trap{Reason: fmt.Sprintf("%s: the 8-byte event at %d is out of bounds (the pin's unpack_event): %v",
			op, ptr, werr)}
	}
	return nil
}

// waitableSetPoll implements `canon waitable-set.poll` (0x21, definitions.py:canon_waitable_set_poll → WaitableSet.poll
// def:WaitableSet.poll). It is `wait` minus the park: it reads the set's readiness through the SAME pendingEventLocked
// path wait uses (async_waitset.go's waitableSetWait, the identical `set.pendingEventLocked()` call), and
// returns a NONE event (code 0, payload 0,0) when nothing is ready rather than blocking — never a second
// readiness notion. The event-store path (two u32 at ptr, return the code) is identical to wait's, so a
// ready poll and a wait deliver byte-for-byte the same event.
func waitableSetPoll(h *asyncHandles) interp.CanonFunc {
	return func(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) < 2 {
			return nil, fmt.Errorf("component: waitable-set.poll: got %d args, want (si, ptr)", len(args))
		}
		si, ptr := uint32(args[0].Bits), uint32(args[1].Bits)
		h.mu.Lock()
		set, ok := handleAt[*waitableSet](h, si)
		// def:canon_waitable_set_poll:"trap_if(not isinstance(wset, WaitableSet))" (#1282).
		//
		// NEUTER: return a Go error, and TestAWrongKindHandleTraps's poll-end row fails.
		if !ok {
			h.mu.Unlock()
			return nil, wrongKindTrap("waitable-set.poll", si, "a waitable set", "def:canon_waitable_set_poll")
		}
		ev, ready := set.pendingEventLocked() // the SAME readiness path wait uses
		set.noteDrainLocked(h, c.Thread(), ready)
		h.mu.Unlock()
		if !ready {
			ev = event{} // (NONE=0, 0, 0) — nothing ready, and poll does not park
		}
		if serr := storeEvent(c, "waitable-set.poll", ptr, ev); serr != nil {
			return nil, serr
		}
		if ev.timer {
			h.timerEventsByPoll.Add(1)
		}
		if ready { // §6's counts (#1818)
			h.pollEvents.Add(1)
			h.countTake(ev, c.Thread())
		}
		return []interp.Value{interp.I32(int32(ev.code))}, nil
	}
}

// waitableSetDrop implements `canon waitable-set.drop` (0x22, def:canon_waitable_set_drop), **rebuilt on the expiry its
// own deferral named** (#792, Scott's ruling).
//
// # The deferral, and the trigger that fired it
//
// An earlier implementation removed the table entry WITHOUT the model's two traps, so dropping a set with
// live members or waiters was silent where the spec requires a trap. The #792 close audit found it
// certified by nothing — no guest executed it, no test executed it, no fixture pinned it — and deleted it
// rather than leave dead code a reader might re-bind believing it complete. The recorded expiry was
// explicit: *"a guest that DROPS a waitable set. Then 0x22 gets the model's two traps, its oracle pin, and
// its firing witness like every other built-in."*
//
// **The committed suspending guest drops one, and #871's park is what let it get that far.** The trigger
// was named correctly; what the note could not anticipate is that the consumer would be another slice's
// mechanism rather than a new guest — which is the general shape of a deferral's trigger being a
// hypothesis about its consumer.
//
// # Both traps, and why neither is the interesting one alone
//
//	trap_if(len(self.elems) > 0)   # members still joined
//	trap_if(self.num_waiting > 0)  # someone is parked on it
//
// A members-only check passes a set being dropped out from under a parked waiter, and a waiter-only check
// passes one dropped while a subtask is still joined and may yet resolve into it. The audit's objection was
// to an impl with *neither*, so an impl with one would be the same defect at half size.
func waitableSetDrop(h *asyncHandles) interp.CanonFunc {
	return func(_ *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) < 1 {
			return nil, fmt.Errorf("component: waitable-set.drop: got %d args, want (si)", len(args))
		}
		si := uint32(args[0].Bits)
		h.mu.Lock()
		defer h.mu.Unlock()
		set, ok := handleAt[*waitableSet](h, si)
		// def:canon_waitable_set_drop:"trap_if(not isinstance(wset, WaitableSet))" (#1282).
		//
		// NEUTER: return a Go error, and TestAWrongKindHandleTraps's set-drop-end row fails.
		if !ok {
			return nil, wrongKindTrap("waitable-set.drop", si, "a waitable set", "def:canon_waitable_set_drop")
		}
		if n := len(set.members); n > 0 {
			return nil, &interp.Trap{Reason: fmt.Sprintf(
				"waitable-set.drop: set %d still has %d joined waitable(s) (WaitableSet.drop traps on a "+
					"non-empty set; the guest must waitable.join them away first)", si, n)}
		}
		if set.waiting > 0 {
			return nil, &interp.Trap{Reason: fmt.Sprintf(
				"waitable-set.drop: set %d has %d agent(s) parked on it (WaitableSet.drop traps on a set "+
					"with waiters)", si, set.waiting)}
		}
		h.removeLocked(si)
		return nil, nil
	}
}

// A stream or future built-in's element is described by elemType (async_elem.go, ADR 0124), which replaced
// futureElem and stream.read's one-byte test (`streamOfBytes`) with one descriptor for both.

// streamBuiltins are the stream built-ins 0x0e to 0x14, in opcode order, each a constructor over the instance's
// async table and the element its type index names.
var streamBuiltins = [...]struct {
	name string
	bind func(*asyncHandles, *elemType) interp.CanonFunc
}{
	{"stream.new", streamNew},                    // 0x0e (gate:async increment 4): a connected end pair
	{"stream.read", streamRead},                  // 0x0f (ADR 0122)
	{"stream.write", streamWrite},                // 0x10 (gate:async increment 3, write side)
	{"stream.cancel-read", streamCancelRead},     // 0x11 (gate:async increment 4): first running CANCELLED
	{"stream.cancel-write", streamCancelWrite},   // 0x12 (gate:async increment 4): cancel-read's twin
	{"stream.drop-readable", streamDropReadable}, // 0x13 (gate:async increment 4)
	{"stream.drop-writable", streamDropWritable}, // 0x14 (gate:async increment 4)
}

// `syncCancelGuard` lived here, a wrapper of the sync stream cancels that trapped a joined end (grave #1301), and is
// DELETED, because it checked the join before the built-in's own checks, where def:cancel_copy checks it last (#1364
// item 3): a joined end with no copy in flight trapped as joined, where both oracles trap it as having no copy. The
// check is now inside streamCancelReadForm and streamCancelWriteForm, after the state's, as futureCancelRead and
// futureCancelWrite have it.

// syncCancelOfJoinedEnd is def:cancel_copy's `trap_if(end.in_waitable_set() and not async_)` for a stream cancel
// (grave #1301): a sync cancel waits for its end's own event, which a waitable set would deliver to a set waiter
// instead, so the pin refuses it while the end is joined. wasmtime 49.0.3 traps the same: "waitable cannot be used
// synchronously while added to a waitable set". The async form is unguarded, as the pin's is. `set` is the end's, nil
// when it is not joined. The caller holds asyncHandles.mu.
func syncCancelOfJoinedEnd(op string, i uint32, async bool, set *waitableSet) error {
	if async || set == nil {
		return nil
	}
	return &interp.Trap{Reason: fmt.Sprintf("%s: end %d is joined to a waitable set, so its sync form cannot wait for "+
		"its own event (def:cancel_copy: trap_if(end.in_waitable_set() and not async_)); unjoin it first, or cancel "+
		"with async", op, i)}
}

// streamBuiltinFunc binds stream built-in op (0x0e to 0x14) over the element type index ti names (ADR 0124).
// `asyncForm` selects the form of the two copies (0x0f, 0x10, ADR 0189) and the two cancels (0x11, 0x12); the other
// three have none.
//
// **A stream of any element the codec lays out is bound**, and the refusal of a `stream.read` whose element is not
// one byte (ADR 0123) is retired: the copy strides by the element and traps as the pin does. That refusal was the
// interim ADR 0123 said E7b would replace; it was moved to the call because wasi-libc's tcp object lowers `listen`'s
// `stream<own<tcp-socket>>` read into every socket program. **A type index naming no stream, or a stream of an
// element the codec does not lay out** (a stream, a future, an error-context), is still refused at the call, by
// name: there is no stride to copy at.
func (w *walker) streamBuiltinFunc(op byte, ti uint32, asyncForm bool) interp.CanonFunc {
	b := streamBuiltins[op-0x0e]
	el := w.streamElemOf(ti)
	if !el.modeled {
		return refusedStreamElem(b.name, ti, el)
	}
	switch op {
	case 0x0f:
		return streamReadForm(w.async, el, asyncForm)
	case 0x10:
		return streamWriteForm(w.async, el, asyncForm)
	case 0x11:
		return streamCancelReadForm(w.async, el, asyncForm)
	case 0x12:
		return streamCancelWriteForm(w.async, el, asyncForm)
	}
	return b.bind(w.async, el)
}

// asyncBuiltinFunc maps a waitable-set canon built-in opcode to its Go impl over this instance's async
// handle table. Only the four the blocking-arm round trip needs are bound (gate:async 2a-i-B-2); any other
// async built-in is refused at bind by gateAsync and never reaches here. waitable-set.wait writes its event
// through the memory bound into its CanonOptions at the call site, so no memory is threaded here.
// `asyncForm` is the built-in's `async?` operand, which is a **function selector** rather than a flag: the model's
// sync form waits for the cancellation to resolve and the async form returns BLOCKED (grave #892). This said only
// `subtask.cancel` carries it; the stream and future cancels (0x11, 0x12, 0x18) read it too, and so do the stream
// and future copies, whose sync form waits for its own event (#1352, ADR 0189).
func (w *walker) asyncBuiltinFunc(op byte, slot uint32, asyncForm bool, resultT *ValType) (interp.CanonFunc, bool) {
	switch op {
	case 0x1f: // waitable-set.new
		return waitableSetNew(w.async), true
	case 0x20: // waitable-set.wait
		return waitableSetWait(w.async), true
	case 0x21: // waitable-set.poll (gate:async increment 4) — wait minus the park, same readiness path
		return waitableSetPoll(w.async), true
	case 0x22: // waitable-set.drop — implemented on #792's named expiry (see waitableSetDrop)
		return waitableSetDrop(w.async), true
	case 0x23: // waitable.join
		return waitableJoin(w.async), true
	// The six future built-ins are each bound over the element their type index names, which future.new stamps on the
	// ends it mints and the other five check (#1282 item 1).
	case 0x16: // future.read (gate:async increment 3)
		return futureRead(w.async, w.futureElemOf(slot), asyncForm), true // its form is kept since #1352
	case 0x1a: // future.drop-readable
		return futureDrop(w.async, w.futureElemOf(slot)), true
	case 0x15: // future.new (2nd async guest) — mints a readable+writable future end pair
		return futureNew(w.async, w.futureElemOf(slot)), true
	case 0x17: // future.write (2nd async guest) — single-value write; parks with no reader, copies to a pending one
		return futureWrite(w.async, w.futureElemOf(slot), asyncForm), true // its form is kept since #1352
	case 0x19: // future.cancel-write (2nd async guest) — its sync form traps on a joined end (#1364)
		return futureCancelWrite(w.async, w.futureElemOf(slot), asyncForm), true
	case 0x18: // future.cancel-read (#1362) — cancel-write's twin; its sync form traps on a joined end
		return futureCancelRead(w.async, w.futureElemOf(slot), asyncForm), true
	case 0x1b: // future.drop-writable (#1362) — drops only a DONE writer
		return futureDropWritable(w.async, w.futureElemOf(slot)), true
	case 0x06: // subtask.cancel (gate:async increment 4) — the subtask substrate's cancel path
		return subtaskCancel(w.async, asyncForm), true
	case 0x0d: // subtask.drop (gate:async increment 4)
		return subtaskDrop(w.async), true
	case 0x0e, 0x0f, 0x10, 0x11, 0x12, 0x13, 0x14:
		// The stream built-ins, each bound over the element its type index names (ADR 0124). stream.read is bound
		// in its async form only: the sync form is refused by unbuiltAsyncSurface (ADR 0122). The two cancels are
		// bound in the form they name (#1364).
		return w.streamBuiltinFunc(op, slot, asyncForm), true
	case 0x0a: // context.get (gate:async increment 4) — reads the agent's own context slot
		return contextGet(w.async, slot), true
	case 0x0b: // context.set
		return contextSet(w.async, slot), true
	case 0x0c: // thread.yield (#1672) — 🔀, so bound here, over the threads scheduler's handoff
		return threadYield(w.async, w.threads), true
	case 0x09: // task.return (2nd async guest) — resolve the current async-lift task
		// The declared result type reaches it now (#903), so it can lift its argument eagerly — the order
		// the model uses (definitions.py:canon_task_return:"result = lift_flat_values(cx, MAX_FLAT_PARAMS,"). nil for an export declaring no result.
		// The instance's table and type resolver move an own in the result to a host caller's table (ADR 0136).
		return taskReturn(w.async, resultT, w.hostRes, w.hostResourceAt), true
	case 0x05: // task.cancel (#864) — traps unless the task was cancelled, which nothing can do yet
		return taskCancel(w.async), true
	}
	return nil, false
}

// handleWaitable returns the entry at index i as a waitable (any joinable kind — a subtask or a future
// end), or (nil, false) if out of range or not a waitable. The caller holds asyncHandles.mu.
func handleWaitable(h *asyncHandles, i uint32) (waitable, bool) {
	if i == 0 || int(i) >= len(h.entries) {
		return nil, false
	}
	w, ok := h.entries[i].(waitable)
	return w, ok
}

// handleAt returns the entry at index i as type T, or (zero, false) if out of range or a different type.
// The caller holds asyncHandles.mu.
func handleAt[T any](h *asyncHandles, i uint32) (T, bool) {
	var zero T
	if i == 0 || int(i) >= len(h.entries) {
		return zero, false
	}
	v, ok := h.entries[i].(T)
	return v, ok
}

// wrongKindTrap is a built-in's answer to a handle that is not of the kind it takes, or that names no entry (#1282).
// The pin traps on both: `Table.get` on an index with no entry (def:Table.get:"trap_if(self.array[i] is None)"), and
// every built-in on an entry of another kind, as def:copy's `trap_if(not isinstance(end, EndT))` does. It was a Go
// error, which an embedder cannot tell from the engine failing. `kind` reads as "a writable stream end", and `cite`
// is the built-in's own symbol in the pin.
func wrongKindTrap(op string, i uint32, kind, cite string) error {
	return &interp.Trap{Reason: fmt.Sprintf("%s: handle %d is not %s (the pin's %s: trap_if(not isinstance(...)))",
		op, i, kind, cite)}
}

// `refuseAtCall` lived here and is DELETED, because implementing `waitable-set.drop` above left it with no
// callers (#871). It bound an async built-in to a closure that refused by name when the guest *executed*
// it, rather than refusing the component at bind.
//
// # The design principle it carried is not deleted with it
//
// **Bound is not run.** A wit-bindgen surface imports ops whose path never executes them, so a bind-time
// refusal rejects a working guest for an op it never calls — measured on `p3async-hello`, which binds
// 0x22 and never calls it. That was Scott's #792 ruling (option (b)), and it still governs: the next
// unbuilt-but-bound op refuses at the call, not at bind. Reconstructing the helper is eight lines; what
// would be expensive to recover is the reason, which is why the reason stays on the page.
//
// Deleted rather than kept for a future caller on #792's own precedent — that audit deleted an
// uncertified `waitable-set.drop` rather than leave *"dead code a future reader might re-bind believing it
// complete"* — and because `make ci`'s deadcode gate refuses an unreachable func without a tracking issue,
// which is the same policy mechanised.
//
// # One gap it leaves dormant, recorded where it would bite
//
// While `refuseAtCall` was in use, `isBuiltAsyncBuiltin` listed 0x22 as built (it was *bound*) and the
// 47-row classification claimed the engine *executes* it. Those are different claims, and the comparator
// could not tell them apart — so the table asserted something false about drop and stayed green. With no
// bound-but-refusing op left, nothing is misclassified today. **Re-introducing one re-opens it**, so a
// future actor binding a call-time refusal must also teach the classification that bound is not executed.
// Noted at `isBuiltAsyncBuiltin` too, which is the site that would need to change.
