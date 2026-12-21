// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"encoding/binary"
	"fmt"
	"sync/atomic"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// gate:async increment 3, first slice: the readable end of a `future<T>` — the second waitable kind.
//
// `future<T>` is the degenerate `stream<T>` in the CABI (a single value then closed), so it lands the
// shared copy substrate on the single-value case. A guest reads a host-provided future by calling
// `future.read`, which — on the async path — returns BLOCKED and registers the readable end as a waitable;
// the copy's completion arms a `(FUTURE_READ, index, CopyResult)` event that the SAME waitable-set loop
// (2a-i-B-2) delivers. This reuses that park-and-wake rather than growing a second one: readableFutureEnd
// is a second `waitable` kind, not a parallel wait mechanism (#739). The copy protocol's completion states
// are pinned in the oracle (fixtures.json future_reads) with their differing end state.

// copyResult mirrors definitions.py CopyResult (def:CopyResult): how a copy ended, the value the guest
// branches on. A future READ is only ever COMPLETED or CANCELLED — DROPPED is a future.write outcome (a
// read can never be dropped). DROPPED is pinned in the oracle (fixture-only, category 3); future.write is
// now built (#785) and CANCELLED has a running producer (the cancellation guest). **DROPPED has one since #1362**:
// a reader's drop notifies its writer (dropReaderOfWriterLocked), and future-drop-cancel's
// drop-writable-after-reader-dropped row reads the write's DROPPED on both oracles. This said DROPPED had no running
// producer until then. TestFutureWriteDroppedStaysFixtureOnly still holds what it asserts, that the cancellation
// guest produces CANCELLED and not DROPPED.
type copyResult uint32

const (
	copyCompleted copyResult = 0
	copyDropped   copyResult = 1
	copyCancelled copyResult = 2
)

// asyncBlocked is the packed return of an async copy that did not resolve inline (definitions.py BLOCKED =
// 0xffff_ffff, def:BLOCKED): future.read returns it and the guest awaits the (FUTURE_READ, …) event via
// waitable-set.wait.
const asyncBlocked = 0xffffffff

// readableFutureEnd is the readable half of a future<T>: a waitable whose copy, once resolved, has a
// (FUTURE_READ, index, result) pending event. Its end state after resolution differs by outcome — DONE for
// COMPLETED, IDLE for CANCELLED (definitions.py future_event, def:FutureEnd.notify.future_event+, in `FutureEnd.notify`) — which the next operation's
// trap-legality reads, so it is tracked here, not derived at delivery. `value` is the payload the host will
// deliver; `readPtr`/`caller` are captured by a pending future.read so the completion can copy `value`
// into guest memory (the copy runs where the host resolves, possibly another goroutine — synchronized by
// the owning asyncHandles' mutex, which guards all fields).
type readableFutureEnd struct {
	index     int
	set       *waitableSet // the set it is joined to, if any
	resolved  bool         // the copy has ended (COMPLETED or CANCELLED)
	delivered bool         // the FUTURE_READ event has been taken by a waitable-set.wait
	result    copyResult
	value     uint32 // the value this future delivers on COMPLETED (future<u32>, first slice)
	// payload, when set, is the value this future delivers **at its declared payload type**, lowered
	// through the codec on COMPLETED instead of `value`'s 4-byte write (#1246, ADR 0116). A future<u32>
	// leaves it nil, since 4 bytes is that type's size; any other payload type must set it.
	payload *canon.Value
	readPtr uint32              // where a pending future.read wants the value written
	hasRead bool                // a future.read is pending on this end
	caller  *interp.CanonCaller // the reading agent's caller, for the completion's memory write
	// completeErr holds a deferred completion failure — when a host consumer resolves this future off the
	// stream-copy path (write-via-stream's onHostComplete, which cannot return an error), a guest-memory
	// write failure lands here and is surfaced when the guest next touches the end (futureDrop).
	completeErr error
	// writer is the paired writable end, when future.new minted both (the pin's `other`); nil for a future a
	// host resolves. A read that finds its write parked drives the copy through it (#1325).
	writer *writableFutureEnd
	// elem is the end's element type, the pin's `End.t` (#1282 item 1): future.new's, or a host future's payload
	// type. Every future built-in checks the type it names against it (checkFutureEndType).
	elem *elemType
	// sync is a sync future.read waiting on this end (#1352).
	sync syncWait
	// hostHeld is this guest end handed to the host as an argument (liftFutureArgLocked, ADR 0135), and hostTake, when
	// set, the host's read of it: a guest future.write that finds it runs it in place of the intra-instance copy, with
	// the writer's caller and buffer, and completes COMPLETED (futureWriteLocked).
	hostHeld bool
	hostTake func(c *interp.CanonCaller, ptr uint32) error
}

// pendingEventLocked delivers the future read's (FUTURE_READ, index, result) event once. readableFutureEnd
// satisfies the waitable interface (async_waitset.go). The caller holds asyncHandles.mu.
func (e *readableFutureEnd) pendingEventLocked() (event, bool) {
	if e.resolved && !e.delivered {
		e.delivered = true
		return event{code: eventFutureRead, p1: uint32(e.index), p2: uint32(e.result)}, true
	}
	return event{}, false
}

// hasPendingEventLocked is pendingEventLocked's test without the take (#1005).
func (e *readableFutureEnd) hasPendingEventLocked() bool { return e.resolved && !e.delivered }

// joinTo records the set this end belongs to, so a completed copy can wake its waiters.
func (e *readableFutureEnd) joinTo(s *waitableSet) { e.set = s }

// currentSet reports the set this end is joined to, so `waitable.join` can remove it before re-joining.
func (e *readableFutureEnd) currentSet() *waitableSet { return e.set }

// resolveLocked ends the read with a result and wakes any set the end is joined to. Reached where the kind
// is known (the copy completion), so the signal path is not on the waitable interface. The caller holds mu.
func (e *readableFutureEnd) resolveLocked(r copyResult) {
	e.resolved = true
	e.result = r
	// A sync read waiting on this end has its event (#1352).
	//
	// NEUTER, run: drop this line, and TestASyncFutureCopyBlocksAsThePinDoes' sync-read-own-thread row does not return
	// within its 10 s bound: T's write completed the read, and nothing woke run's wait.
	e.sync.signalLocked()
	if e.set != nil {
		e.set.signalLocked(e) // queued for the set's take (#1338, R-1's O(1) per event)
	}
}

// completeLocked ends a pending future.read with result r: on COMPLETED it copies the future's value into
// the guest memory the read named (mirroring the model's copy from the write buffer to the read buffer),
// then resolves + wakes the set. The value write precedes resolveLocked so a waiter that observes the
// resolution sees the lowered value. The caller holds asyncHandles.mu; the write may run on the host's
// goroutine while the reading agent is parked (the mutex is the happens-before). CANCELLED writes nothing.
func (e *readableFutureEnd) completeLocked(r copyResult) error {
	if r == copyCompleted && e.hasRead {
		if err := e.storeValueLocked(); err != nil {
			return err
		}
	}
	e.resolveLocked(r)
	return nil
}

// storeValueLocked writes the future's value at the pending read's pointer: completeLocked's write when the
// read was first, and futureRead's when the host's completion was (ADR 0120). The caller holds mu.
func (e *readableFutureEnd) storeValueLocked() error {
	if e.payload != nil {
		// **The codec lowers the payload, so at most `size(type)` bytes are written** (#1246). This was the
		// 4-byte write below for every future, and write-via-stream's payload is `result<_, error-code>`,
		// which is 2 bytes at alignment 1: each completion zeroed 2 guest bytes past the result. A
		// payload-less case writes only its discriminant, as the model's `store_variant` does.
		//
		// NEUTER: drop this arm so write-via-stream falls through to the 4-byte write, and
		// `TestWriteViaStreamCompletionWritesOnlyItsPayloadsBytes` fails on the bytes past the result.
		if err := canon.StoreVia(guestHeap{e.caller}, *e.payload, int(e.readPtr)); err != nil {
			return fmt.Errorf("component: future.read completion: lowering a %s at ptr: %w", e.payload.Type, err)
		}
		return nil
	}
	var buf [4]byte
	binary.LittleEndian.PutUint32(buf[:], e.value)
	if err := e.caller.Write(uint64(e.readPtr), buf[:]); err != nil {
		return fmt.Errorf("component: future.read completion: writing value at ptr: %w", err)
	}
	return nil
}

// futureRead implements `canon future.read` (definitions.py:canon_future_read) on the async path: register the pending
// read (the dst ptr + the reading agent's caller) and return BLOCKED. The value is not present yet; the
// host completes the future later (completeLocked), which arms the (FUTURE_READ, index, result) event that
// the existing waitable-set.wait delivers — no second wait mechanism. A read of an already-resolved end
// traps (a future is single-shot).
//
// `elem` is the element the built-in names, which must be the end's (def:copy, #1282 item 1).
//
// **`async` is the read's form** (#1352). A sync read that does not complete inline waits for its own event
// (def:copy:"end.wait_for_pending_event()", awaitSyncCopy) where the async form returns BLOCKED, and a sync read of an
// end joined to a set traps. The decoder dropped the form, so a sync read returned BLOCKED to a caller that cannot
// take it. This said only the async read was bound.
func futureRead(h *asyncHandles, elem *elemType, async bool) interp.CanonFunc {
	return func(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) < 2 {
			return nil, fmt.Errorf("component: future.read: got %d args, want (i, ptr)", len(args))
		}
		i, ptr := uint32(args[0].Bits), uint32(args[1].Bits)
		ret, fe, wake, err := futureReadLocked(h, elem, async, c, i, ptr)
		if err != nil || wake == nil {
			if hook := afterInlineFutureRead.Load(); hook != nil && err == nil && ret[0].Bits != asyncBlocked {
				(*hook)()
			}
			return ret, err
		}
		return h.awaitSyncCopy(c, "future.read", i, fe, &fe.sync, wake)
	}
}

// afterInlineFutureRead is a test seam, nil outside tests. futureRead calls it once a read has completed inline, with
// no lock held, so a witness can hold the reader's segment open after its read completed the other end's write.
// TestALateEntryRunsOnAFreshChain and TestALentWaitsLaterSegmentHoldsItsCallersFence set it. Atomic, because a
// goroutine left from an earlier test may read it.
var afterInlineFutureRead atomic.Pointer[func()]

// futureReadLocked is futureRead under asyncHandles.mu. It returns the read's result, or, for a sync read that did not
// complete inline, the end and the wake its event will close, for the caller to wait on with the lock released.
func futureReadLocked(h *asyncHandles, elem *elemType, async bool, c *interp.CanonCaller, i, ptr uint32) (
	[]interp.Value, *readableFutureEnd, chan struct{}, error,
) {
	h.mu.Lock()
	defer h.mu.Unlock()
	// def:copy:"trap_if(not isinstance(end, EndT))" (#1282).
	//
	// NEUTER: return a Go error, and TestAWrongKindHandleTraps's future-read-writable and future-read-stream
	// rows fail.
	fe, ok := handleAt[*readableFutureEnd](h, i)
	if !ok {
		return nil, nil, nil, wrongKindTrap("future.read", i, "a readable future end", "def:copy")
	}
	if err := checkFutureEndType("future.read", i, fe.elem, elem); err != nil {
		return nil, nil, nil, err
	}
	// **A read of a future the host has already completed is the second arriver, and completes inline**
	// (ADR 0120). The host's completion parked its value on the future first, as the reference's writer
	// parks its buffer, and the read that arrives after it copies the value and takes its own event in the
	// same call (def:End.copy:"if buffer.remain() > 0 and self.other.buffer.remain() > 0:"). A guest that
	// drops its stream's writer before it reads write-via-stream's future has the host resolve the future
	// first, and this refused that read as single-shot. The reader is IDLE in the pin's terms, so the state check
	// below passes it, and the join check applies to it.
	hostFirst := fe.resolved && !fe.hasRead && !fe.delivered && fe.result == copyCompleted
	// **A reader that is not IDLE traps** (#1364 item 5): a read pending, or completed with its event untaken, is
	// COPYING, and one whose COMPLETED was taken is DONE, and def:copy:"trap_if(end.state != End.State.IDLE)" traps
	// both. wasmtime 49.0.3 traps the same. This was a Go error, which an embedder cannot tell from the engine
	// failing.
	//
	// NEUTER, run: return the Go error it was, and TestFutureAndStreamChecksMatchThePin's read-after-read-pending,
	// read-after-read-event-untaken and read-after-read-done rows (both gate states) fail on the error not being a
	// trap.
	if !hostFirst && (fe.resolved || fe.hasRead) {
		return nil, nil, nil, &interp.Trap{Reason: fmt.Sprintf("future.read: end %d is not IDLE: a read is pending, "+
			"or its value was taken (def:copy: trap_if(end.state != End.State.IDLE))", i)}
	}
	if err := syncCopyOfJoinedEnd("future.read", i, async, fe.set); err != nil {
		return nil, nil, nil, err
	}
	// NEUTER: drop this arm, and TestWriteViaStreamResolvesAtTheWritersDrop's read after the drop is
	// refused. p3std does not reach it: Rust std never closes stdout, so its writer is never dropped.
	if hostFirst {
		fe.readPtr = ptr
		fe.hasRead = true
		fe.caller = c
		if err := fe.storeValueLocked(); err != nil {
			return nil, nil, nil, err
		}
		ev, _ := fe.pendingEventLocked()
		return []interp.Value{interp.I32(int32(ev.p2))}, nil, nil, nil
	}
	fe.readPtr = ptr
	fe.hasRead = true
	fe.caller = c
	// **A read that finds the guest's write parked is the second arriver, and drives the copy** (#1325).
	// The pin has one rendezvous for both orders: whichever end's `copy` finds the other's buffer moves the
	// value and notifies both, def:End.copy:"if buffer.remain() > 0 and self.other.buffer.remain() > 0:"
	// then def:End.copy:"self.notify(buffer.progress)" and def:End.copy:"self.other.notify(self.other.buffer.progress)".
	// So the read takes its own COMPLETED inline (def:copy:"code,index,payload = end.get_pending_event()")
	// and the write's FUTURE_WRITE COMPLETED is left pending for its wait. Only futureWrite's direction was
	// built, so writing first and then reading left both ends parked. wasmtime 49.0.3 and the pin both read
	// future-write-then-read as the read COMPLETED and the write's event COMPLETED.
	//
	// NEUTER: drop this arm, and TestAFutureReadCompletesAParkedWriteInItsOwnInstance's write-then-read and
	// write-then-read-cancel rows read the read as BLOCKED, the fixture's 0xdead place, and its
	// write-then-read-bool row does not trap.
	if w := fe.writer; w != nil && w.hasWrite && !w.resolved {
		if err := copyFutureValueLocked(fe.elem, w.caller, w.srcPtr, c, ptr, "future.read"); err != nil {
			return nil, nil, nil, err
		}
		w.completeWriteLocked(1, copyCompleted)
		fe.resolved, fe.result = true, copyCompleted
		ev, _ := fe.pendingEventLocked()
		return []interp.Value{interp.I32(int32(ev.p2))}, nil, nil, nil
	}
	if !async {
		return nil, fe, fe.sync.armLocked(), nil
	}
	bits := uint32(asyncBlocked) // 0xffffffff; as a signed i32 core value this is -1 (same 32 bits)
	return []interp.Value{interp.I32(int32(bits))}, nil, nil, nil
}

// syncWait is a future end's sync waiter (#1352): the pin's `has_sync_waiter` (def:Waitable.wait_for_pending_event),
// and the wake the end's own event closes when it is armed. Embedded in both future end kinds; guarded by
// asyncHandles.mu.
type syncWait struct {
	waiter bool
	wake   chan struct{}
}

// armLocked marks a sync copy waiting on the end and returns the wake its event will close.
func (s *syncWait) armLocked() chan struct{} {
	s.waiter, s.wake = true, make(chan struct{})
	return s.wake
}

// signalLocked closes the wake, once, when the end's event is armed: a sync copy waiting on it has its event.
func (s *syncWait) signalLocked() {
	if s.wake != nil {
		close(s.wake)
		s.wake = nil
	}
}

// syncWaiterLocked reports a sync copy waiting on the end, which def:cancel_copy and def:canon_waitable_join trap
// (`trap_if(end.has_sync_waiter)`): the waiter is waiting for this end's event, and a cancel or a set would take it.
func (s *syncWait) syncWaiterLocked() bool { return s.waiter }

// syncWaiterLocked is the end's syncWait's, for waitable.join, which reads it of any waitable that has one.
func (e *readableFutureEnd) syncWaiterLocked() bool { return e.sync.syncWaiterLocked() }

// syncWaiterTrap is def:cancel_copy's `trap_if(end.has_sync_waiter)` for a future end (#1352) or a stream end (ADR
// 0189) a sync copy is waiting on: only another Thread of the instance can reach it while the copy waits, and a cancel
// would take the event the waiter is waiting for. waitable.join's twin is its own check (def:canon_waitable_join).
// wasmtime 49.0.3 traps both, naming the joined-set rule. Caller holds asyncHandles.mu.
//
// NEUTER, run: return nil, and TestASyncFutureCopyBlocksAsThePinDoes' sync-read-cancelled-by-thread row traps at run's
// sync tail instead of in T: T's cancel took the read's event and left the reader IDLE, so run's wait had nothing to
// wake it. waitable.join's check is its own, and sync-read-joined-by-thread passes under this one.
func syncWaiterTrap(op string, i uint32, sw *syncWait) error {
	if !sw.syncWaiterLocked() {
		return nil
	}
	return &interp.Trap{Reason: fmt.Sprintf("%s: end %d has a sync copy waiting on it, so another Thread may not take "+
		"its event (def:cancel_copy: trap_if(end.has_sync_waiter))", op, i)}
}

// syncCopyOfJoinedEnd is def:copy's `trap_if(end.in_waitable_set() and not opts.async_)` for a future copy (#1352) or a
// stream copy (ADR 0189): a sync copy waits for its end's own event, which a set would deliver to its waiter instead.
// `set` is the end's, nil when it is not joined. Caller holds asyncHandles.mu.
//
// NEUTER, run: return nil, and TestASyncFutureCopyBlocksAsThePinDoes' sync-write-joined and sync-read-joined rows (both
// gate states) do not return within the row's 10 s bound where both oracles trap.
func syncCopyOfJoinedEnd(op string, i uint32, async bool, set *waitableSet) error {
	if async || set == nil {
		return nil
	}
	return &interp.Trap{Reason: fmt.Sprintf("%s: end %d is joined to a waitable set, so its sync form cannot wait for "+
		"its own event (def:copy: trap_if(end.in_waitable_set() and not opts.async_)); unjoin it first, or copy with "+
		"async", op, i)}
}

// awaitSyncCopy is a sync copy's wait for its own event, def:copy's `end.wait_for_pending_event()`, a future's (#1352)
// or, since ADR 0189, a stream's: a block, as waitable-set.wait's is, inside a Blocking excursion that gives up the run
// slot (h.suspending), so another Thread of the instance may make the other copy meanwhile. The sync tail judges it, as
// it judges the pin's `wait_until`: a sync-typed task with no Thread able to wake it traps. Otherwise a wait nothing
// wakes blocks for ever, as both oracles' do (ADR 0128), and Close ends it. On waking it takes the event and returns
// its payload, as def:copy does. `wake` is the one armLocked returned, captured under the lock, since signalLocked
// clears the field. It was awaitFutureCopy while only a future's copy waited.
//
// NEUTER, run: return BLOCKED here instead of waiting, and TestASyncFutureCopyBlocksAsThePinDoes' two hang rows return
// 4294967295 without parking, and its sync-typed row and all five thread rows return 4294967295, none judged, woken
// or reached by T's cancel or join, in both gate states where they run.
func (h *asyncHandles) awaitSyncCopy(c *interp.CanonCaller, op string, i uint32, end waitable, sw *syncWait,
	wake chan struct{},
) ([]interp.Value, error) {
	ready := end.hasPendingEventLocked // the pin's wait_until predicate, read under h.mu by the sync tail
	err := c.Blocking(h.suspending(c, ready, true, func(abort <-chan struct{}) error {
		select {
		case <-wake: // the end's event is armed
			return nil
		case <-c.Context().Done(): // Close: tear the agent down (H-3)
			return c.Context().Err()
		case <-abort: // a trap in this Thread's task ended it (ADR 0101's Option A, point 7)
			return nil // `suspending` returns the abort's error
		case <-h.lock.wait(): // another call's trap locked the store (#1040): end at this suspension
			return h.lock.locked()
		}
	}))
	h.mu.Lock()
	defer h.mu.Unlock()
	sw.waiter = false
	if err != nil {
		return nil, err
	}
	ev, ok := end.pendingEventLocked()
	if !ok {
		return nil, fmt.Errorf("component: %s: end %d's sync wait ended with no event", op, i)
	}
	return []interp.Value{interp.I32(int32(ev.p2))}, nil
}

// copyFutureValueLocked is the rendezvous's copy, the second arriver's, whichever end it is: one value of `elem`
// from the writer's buffer at srcPtr to the reader's at dstPtr, each through its own end's caller
// (def:End.copy). An element that is not a number traps at the copy, as both ends are this instance's
// (def:End.copy:"trap_if(self.owner and self.owner is self.other.owner and not none_or_number_type(self.t))"),
// and a float's NaN takes the canonical one. `op` names the built-in that arrived second. The caller holds mu.
func copyFutureValueLocked(elem *elemType, src *interp.CanonCaller, srcPtr uint32, dst *interp.CanonCaller, dstPtr uint32, op string) error {
	if elem == nil || !elem.known {
		return fmt.Errorf("%w: %s's copy: the future's element type did not resolve (#1006)", ErrUnsupportedForm, op)
	}
	if !elem.numeric {
		return &interp.Trap{Reason: op + ": cannot read from and write to an intra-instance future " +
			"with a non-numeric payload (the pin's End.copy: trap_if(... not none_or_number_type))"}
	}
	if elem.size == 0 {
		return nil
	}
	buf, err := src.Read(uint64(srcPtr), uint64(elem.size))
	if err != nil {
		return &interp.Trap{Reason: fmt.Sprintf("%s: reading the value at the write's %d: %v", op, srcPtr, err)}
	}
	canonicalizeFloats(buf, elem.float)
	if err := dst.Write(uint64(dstPtr), buf); err != nil {
		return &interp.Trap{Reason: fmt.Sprintf("%s: storing the value at the read's %d: %v", op, dstPtr, err)}
	}
	return nil
}

// futureDrop implements `canon future.drop-readable` (definitions.py:canon_future_drop_readable): remove the readable end from the
// table. The guest drops after its read has delivered; slice-1 removes the entry (the end's lifetime is the
// instance's, freed at Close) without the model's writable-side DONE trap, which is a future.write concern. Since
// #1362 the drop notifies the paired writer (dropReaderOfWriterLocked), as def:End.drop does. Since #1364 it traps a
// reader that is mid-copy (def:drop:"trap_if(end.copying_or_cancelling())"), as the pin does; this said it did not.
// `elem` is the element the built-in names, which must be the end's (def:drop, #1282 item 1).
func futureDrop(h *asyncHandles, elem *elemType) interp.CanonFunc {
	return func(_ *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) < 1 {
			return nil, fmt.Errorf("component: future.drop-readable: got %d args, want (i)", len(args))
		}
		i := uint32(args[0].Bits)
		h.mu.Lock()
		defer h.mu.Unlock()
		// def:drop:"trap_if(not isinstance(end, EndT))" (#1282).
		//
		// NEUTER: return a Go error, and TestAWrongKindHandleTraps's future-drop-readable-writable row fails.
		fe, ok := handleAt[*readableFutureEnd](h, i)
		if !ok {
			return nil, wrongKindTrap("future.drop-readable", i, "a readable future end", "def:drop")
		}
		if err := checkFutureEndType("future.drop-readable", i, fe.elem, elem); err != nil {
			return nil, err
		}
		// **A reader mid-copy does not drop** (#1364 item 1): it is COPYING from its read until its event is taken,
		// whether or not a write has completed it, and def:drop:"trap_if(end.copying_or_cancelling())" traps it.
		// wasmtime 49.0.3 traps the same, "cannot remove busy future". This dropped it.
		//
		// NEUTER, run: drop this check, and TestFutureAndStreamChecksMatchThePin's drop-readable-read-pending and
		// drop-readable-event-untaken rows (both gate states) return 7 where both oracles trap; the two control rows pass.
		if fe.hasRead && !fe.delivered {
			return nil, &interp.Trap{Reason: fmt.Sprintf("future.drop-readable: end %d is mid-copy (COPYING): its read's "+
				"event has not been taken (def:drop: trap_if(end.copying_or_cancelling()))", i)}
		}
		if fe.completeErr != nil { // a deferred host-completion failure surfaces here rather than being lost
			return nil, fmt.Errorf("component: future.drop-readable: end %d had a failed completion: %w", i, fe.completeErr)
		}
		dropReadableFutureLocked(fe)
		h.removeLocked(i)
		return nil, nil
	}
}

// dropReadableFutureLocked is def:End.drop for a readable future end, once its drop is lawful: it leaves its waitable
// set, and its writer is told and unlinked. `future.drop-readable` calls it, and so does a host call that lifted the
// end and cannot hold it (ADR 0193). It does not remove the end from a table. The caller holds asyncHandles.mu.
func dropReadableFutureLocked(fe *readableFutureEnd) {
	// **A dropped end leaves its waitable set** (grave #1296): every drop is def:Waitable.drop, which is
	// `self.join(None)`. Without it the set kept the end as a member, and a later waitable-set.drop trapped
	// "still has N joined waitable(s)" where the pin and wasmtime 49.0.3 succeed.
	//
	// NEUTER: drop this line, and TestADroppedWaitableLeavesItsSet's future row traps at the set's drop.
	joinWaitableLocked(fe, nil)
	if w := fe.writer; w != nil {
		dropReaderOfWriterLocked(w)
		fe.writer = nil
	}
}

// dropReaderOfWriterLocked is a reader's drop seen from its writer, the reference's `End.drop` (def:End.drop) on a
// future minted by future.new (#1362). Caller holds asyncHandles.mu.
//
//   - **The writer is unlinked** (def:End.drop:"self.other.other = None"), so a later write finds no reader.
//   - **The writer is notified DROPPED unless it is DONE or already has an event pending** (def:End.drop:"if
//     self.other.state != End.State.DONE and not self.other.has_pending_event():"). A pending write's waiter
//     takes it as its event; an IDLE writer's next write takes it inline (futureWrite). Either way the writer is
//     then DONE, which is the only state future.drop-writable permits. Without the notify a writer whose reader
//     dropped first could not be dropped: its write parked for a reader that was gone, and the drop trapped as
//     mid-copy, which is the handle accumulation #1362 was filed for, by another route.
//
// **p3async-cancel's run() depends on it.** The Rust guest calls future.drop-writable on its way to returning 1 (a
// trap placed in futureDropWritable, run once, fails TestP3AsyncCancelMatchesWasmtime with that trap), and without
// this notify it never gets there.
//
// NEUTER, run: drop the notify, and TestFutureDropWritableAndCancelReadMatchTheOracles' drop-writable-after-reader-dropped
// rows (both gate states) trap "future.drop-writable: end 2 is mid-copy" where both oracles read 1, and
// TestP3AsyncCancelMatchesWasmtime's run() does not return within its 10s bound in either gate state, its lift task
// parked in awaitEvent under runLiftTask.
func dropReaderOfWriterLocked(w *writableFutureEnd) {
	w.peer = nil
	if !w.done && !w.hasPendingEventLocked() {
		w.completeWriteLocked(0, copyDropped)
	}
}

// futureDropWritable implements `canon future.drop-writable` (0x1b, def:canon_future_drop_writable -> def:drop):
// remove the writable end from the table (#1362). It was not bound, so a component importing it was refused at
// instantiate, and a guest minting a future per operation could not release its writable ends.
//
// **A writable future end may be dropped only when DONE**, which is the rule the readable end and both stream ends
// do not have (def:drop:"trap_if(isinstance(end, WritableFutureEnd) and end.state !="): the future's one value must
// have been taken, or its reader dropped. So a writer that never wrote traps, whether or not a read is parked, and a
// parked reader is never handed a DROPPED by its writer's drop. wasmtime 49.0.3 traps the same, "cannot drop future
// write end without first writing a value". Ahead of that check, a writer mid-copy traps
// (def:drop:"trap_if(end.copying_or_cancelling())"): a write pending, or a completed write whose event is untaken.
//
// **The drop notifies nothing.** def:End.drop notifies the other end only if it is not DONE and has no event pending,
// and a DONE writer's reader always has one or the other, or is gone: the reader the write completed holds that
// COMPLETED until it takes it, and is DONE after. So the unlink is all that is left of End.drop here.
//
// `elem` is the element the built-in names, which must be the end's (def:drop, #1282 item 1).
func futureDropWritable(h *asyncHandles, elem *elemType) interp.CanonFunc {
	return func(_ *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) < 1 {
			return nil, fmt.Errorf("component: future.drop-writable: got %d args, want (i)", len(args))
		}
		i := uint32(args[0].Bits)
		h.mu.Lock()
		defer h.mu.Unlock()
		// def:drop:"trap_if(not isinstance(end, EndT))".
		//
		// NEUTER, run: return the Go error a wrong kind used to be, and TestAWrongKindHandleTraps'
		// future-drop-writable-readable rows (both gate states) fail on the error not being a trap.
		e, ok := handleAt[*writableFutureEnd](h, i)
		if !ok {
			return nil, wrongKindTrap("future.drop-writable", i, "a writable future end", "def:drop")
		}
		if err := checkFutureEndType("future.drop-writable", i, e.elem, elem); err != nil {
			return nil, err
		}
		// A write is COPYING until its event is taken, whether or not a read has completed it (#1325).
		//
		// NEUTER, run: drop this check, and TestFutureDropWritableAndCancelReadMatchTheOracles' drop-writable-write-pending
		// and drop-writable-event-untaken rows (both gate states) still trap, but at the DONE check below, "has not
		// written its value", so they fail on the trap's reason. The two checks overlap on both rows; the pin names the
		// copying one first, as this does.
		if e.hasWrite && !e.delivered {
			return nil, &interp.Trap{Reason: fmt.Sprintf("future.drop-writable: end %d is mid-copy (COPYING): its write's "+
				"event has not been taken (def:drop: trap_if(end.copying_or_cancelling()))", i)}
		}
		// NEUTER, run: drop this check, and TestFutureDropWritableAndCancelReadMatchTheOracles' drop-writable-idle and
		// drop-writable-idle-reader-parked rows (both gate states) drop the writer and return 7 where both oracles trap.
		if !e.writerDoneLocked() {
			return nil, &interp.Trap{Reason: fmt.Sprintf("future.drop-writable: end %d has not written its value (not "+
				"DONE) (def:drop: trap_if(isinstance(end, WritableFutureEnd) and end.state != End.State.DONE))", i)}
		}
		if r := e.peer; r != nil {
			r.writer = nil
		}
		e.peer = nil
		// A dropped end leaves its waitable set, as def:Waitable.drop does (grave #1296).
		joinWaitableLocked(e, nil)
		h.removeLocked(i)
		return nil, nil
	}
}

// futureCancelRead implements `canon future.cancel-read` (0x18, def:canon_future_cancel_read -> def:cancel_copy): cancel
// a read in flight (#1362), future.cancel-write's twin on the readable end. It was not bound, so a component importing
// it was refused at instantiate.
//
//   - **The reader must be COPYING**: a read pending, its event not taken
//     (def:cancel_copy:"trap_if(end.state != End.State.COPYING)"). A reader never read, or whose event a wait or poll
//     took, traps.
//   - **A read the writer has completed is taken as COMPLETED**: def:End.cancel finds the event pending and notifies
//     nothing, and the event it takes is def:FutureEnd.notify.future_event+'s progress-1 arm, COMPLETED, ahead of its
//     CANCELLING_COPY arm. The reader is then DONE.
//   - **Otherwise the read resolves CANCELLED inline**, and the reader is IDLE again, so a later read may start. The
//     pin notifies inline when the writer is an instance's (def:End.cancel's `self.other.owner is not None`), and for
//     a host's future it may, the deterministic profile always does, so this takes that outcome for both. A host's
//     later completion then parks its value for the next read, as futureRead's ADR 0120 arm reads it.
//
// `async` is the built-in's form. The sync form traps on a reader joined to a set, after the state check, as
// def:cancel_copy orders them; no sync cancel waits, as every cancel here resolves inline. The may-leave guard is the
// walker's, as for every built-in it binds. `elem` is the element the built-in names, which must be the end's
// (def:cancel_copy, #1282 item 1).
func futureCancelRead(h *asyncHandles, elem *elemType, async bool) interp.CanonFunc {
	return func(_ *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) < 1 {
			return nil, fmt.Errorf("component: future.cancel-read: got %d args, want (i)", len(args))
		}
		i := uint32(args[0].Bits)
		h.mu.Lock()
		defer h.mu.Unlock()
		// def:cancel_copy:"trap_if(not isinstance(end, EndT))".
		//
		// NEUTER, run: return the Go error a wrong kind used to be, and TestAWrongKindHandleTraps'
		// future-cancel-read-writable rows (both gate states) fail on the error not being a trap.
		e, ok := handleAt[*readableFutureEnd](h, i)
		if !ok {
			return nil, wrongKindTrap("future.cancel-read", i, "a readable future end", "def:cancel_copy")
		}
		if err := checkFutureEndType("future.cancel-read", i, e.elem, elem); err != nil {
			return nil, err
		}
		// NEUTER, run: drop `|| e.delivered`, and TestFutureDropWritableAndCancelReadMatchTheOracles'
		// cancel-read-after-event-taken rows (both gate states) trap at the joined-set check below instead, the poll
		// having joined the reader, so they fail on the trap's reason. Unjoined, a DONE reader would be cancelled.
		if !e.hasRead || e.delivered {
			return nil, &interp.Trap{Reason: fmt.Sprintf("future.cancel-read: end %d has no read in flight (not COPYING) "+
				"(def:cancel_copy: trap_if(end.state != End.State.COPYING))", i)}
		}
		if err := syncWaiterTrap("future.cancel-read", i, &e.sync); err != nil {
			return nil, err
		}
		// A sync cancel waits for the end's own event, which a set would deliver to its waiter instead (grave #1301).
		//
		// NEUTER, run: drop this check, and TestFutureDropWritableAndCancelReadMatchTheOracles' cancel-read-sync-joined
		// rows (both gate states) return 2 where both oracles trap; the async-joined rows pass either way.
		if !async && e.set != nil {
			return nil, &interp.Trap{Reason: fmt.Sprintf("future.cancel-read: end %d is joined to a waitable set, so its "+
				"sync form cannot wait for its own event (def:cancel_copy: trap_if(end.in_waitable_set() and not "+
				"async_)); unjoin it first, or cancel with async", i)}
		}
		if !e.resolved {
			e.resolveLocked(copyCancelled)
		}
		ev, ok := e.pendingEventLocked() // the cancel takes the event inline: CANCELLED, or the COMPLETED a write left
		if !ok {
			return nil, &interp.Trap{Reason: fmt.Sprintf("future.cancel-read: end %d had no deliverable event after cancel", i)}
		}
		// **A CANCELLED read leaves the reader IDLE**, so it may read again (def:FutureEnd.notify.future_event+'s
		// CANCELLING_COPY arm); a COMPLETED leaves it DONE, the delivered event standing.
		//
		// NEUTER, run: drop this reset, and TestFutureDropWritableAndCancelReadMatchTheOracles' read-after-cancel-read
		// rows (both gate states) trap "future.read: end 1 is not IDLE" where both oracles read 1792 (re-run under #1364,
		// which made the second read a trap; it was the Go error "already read (a future is single-shot)").
		// write-after-cancel-read and poll-after-cancel-read still pass under it.
		if e.result == copyCancelled {
			e.resolved, e.delivered, e.hasRead, e.caller = false, false, false, nil
		}
		return []interp.Value{interp.I32(int32(ev.p2))}, nil
	}
}

// writableFutureEnd is the writable half of a future<T> (2nd async guest, #785, the cancellation witness) —
// the future analog of writableStreamEnd, through the SAME copy/cancel protocol. A future is single-value:
// a pending future.write with no reader parks (BLOCKED); a future.cancel-write resolves it to CANCELLED
// inline, leaving the end IDLE (open) — only DROPPED goes DONE. All fields guarded by asyncHandles' mutex.
type writableFutureEnd struct {
	index     int
	set       *waitableSet // the set it is joined to, if any
	resolved  bool         // this write has an event to deliver
	delivered bool         // the FUTURE_WRITE event has been taken by a waitable-set.wait
	done      bool         // DONE (dropped, or COMPLETED: a future is one value); a CANCELLED write leaves it IDLE
	result    copyResult
	progress  uint32             // 0 or 1 (a future is one value); NOT in the event, which is the bare result
	hasWrite  bool               // a future.write is pending on this end
	peer      *readableFutureEnd // the paired readable end (future.new)
	// The parked write's buffer, for the read that arrives second to copy from (#1325): where the value is, and the
	// writing agent's caller (whose memory it is in).
	srcPtr uint32
	caller *interp.CanonCaller
	// elem is the end's element type, future.new's (#1282 item 1), which every future built-in checks and the copy
	// classifies by. It was the element the parked future.write named, which the check now makes the same.
	elem *elemType
	// sync is a sync future.write waiting on this end (#1352).
	sync syncWait
}

// pendingEventLocked delivers the write's (FUTURE_WRITE, index, result) event once. The caller holds
// asyncHandles.mu.
//
// **A future's event payload is the bare CopyResult** (#1325): def:FutureEnd.notify.future_event+ returns
// `(self.event_code, self.index, result)`, where a stream's packs `result | (progress << 4)`. This packed the
// progress, which no path reached while every write event was a cancel's, of progress 0. The read that completes
// a parked write is a progress of 1. wasmtime 49.0.3 reads that event's payload as 0.
//
// NEUTER: pack `e.progress << 4` again, and TestAFutureReadCompletesAParkedWriteInItsOwnInstance's write-then-read
// row reads the event payload as 16, and its write-then-read-cancel row reads the cancel's return as 16.
func (e *writableFutureEnd) pendingEventLocked() (event, bool) {
	if e.resolved && !e.delivered {
		e.delivered = true
		return event{code: eventFutureWrite, p1: uint32(e.index), p2: uint32(e.result)}, true
	}
	return event{}, false
}

// hasPendingEventLocked is pendingEventLocked's test without the take (#1005).
func (e *writableFutureEnd) hasPendingEventLocked() bool { return e.resolved && !e.delivered }

func (e *writableFutureEnd) joinTo(s *waitableSet) { e.set = s }

// currentSet reports the set this end is joined to, so `waitable.join` can remove it before re-joining.
func (e *writableFutureEnd) currentSet() *waitableSet { return e.set }

// syncWaiterLocked is the end's syncWait's, readableFutureEnd's twin (#1352).
func (e *writableFutureEnd) syncWaiterLocked() bool { return e.sync.syncWaiterLocked() }

// completeWriteLocked ends a pending future.write with result r (COMPLETED when a read copied its value, #1325;
// CANCELLED for a cancel; DROPPED if the read end drops), arms the event, and wakes the set. DROPPED and a
// COMPLETED of progress 1 go DONE, as def:FutureEnd.notify.future_event+ sets `End.State.DONE` for both (a future
// is one value); CANCELLED stays IDLE. Caller holds mu.
func (e *writableFutureEnd) completeWriteLocked(progress uint32, r copyResult) {
	e.progress = progress
	e.result = r
	e.resolved = true
	if r == copyDropped || (r == copyCompleted && progress == 1) {
		e.done = true
	}
	e.sync.signalLocked() // a sync write waiting on this end has its event (#1352)
	if e.set != nil {
		e.set.signalLocked(e) // queued for the set's take (#1338, R-1's O(1) per event)
	}
}

// writerDoneLocked reports whether the writable end is the reference's DONE: its one value taken, or its reader gone,
// and the event saying so taken too (def:FutureEnd.notify.future_event+ sets End.State.DONE when the event is taken,
// not when it is armed). `done` is set when the event is armed, so an untaken one is excluded here. Caller holds mu.
//
// **The exclusion is not witnessed on its own.** With a write pending the mid-copy check traps first, so the one case
// it alone decides is an IDLE writer holding the DROPPED its reader's drop left, untaken, which the pin traps at
// def:drop as not DONE. No fixture row drops a writer in that state.
func (e *writableFutureEnd) writerDoneLocked() bool {
	return e.done && !e.hasPendingEventLocked()
}

// futureNew implements `canon future.new` (0x15, definitions.py:canon_future_new): mint a connected readable+writable
// future end pair, return `ri | (wi<<32)` — the same packed shape as stream.new. The cancellation path uses
// the writable end (write then cancel); the readable end is the pair the model always mints.
//
// **Both ends carry the type future.new names** (#1282 item 1), as def:new_future gives each End its `t`, and every
// future built-in checks the type it names against it.
func futureNew(h *asyncHandles, elem *elemType) interp.CanonFunc {
	return func(_ *interp.CanonCaller, _ []interp.Value) ([]interp.Value, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		re := &readableFutureEnd{elem: elem}
		we := &writableFutureEnd{peer: re, elem: elem} // the pin's one `SharedFutureImpl` behind both ends (#1006)
		re.writer = we                                 // and the way back, for a read that arrives second (#1325)
		re.index = h.addLocked(re)
		we.index = h.addLocked(we)
		packed := uint64(uint32(re.index)) | uint64(uint32(we.index))<<32
		return []interp.Value{interp.I64(int64(packed))}, nil
	}
}

// futureWrite implements `canon future.write` (0x17, definitions.py:canon_future_write) on the async path: a single-value
// write. With no reader on the paired end (the cancellation guest's shape), the write parks and returns
// BLOCKED; the guest then cancels it.
//
// # A write to a pending read copies inline (#1006)
//
// The pin's `future_copy` finds the reader on the shared future and completes the copy in the writer's call:
// the value moves from the write buffer to the read buffer, the reader's end gets its (FUTURE_READ, i,
// COMPLETED) event, and the write returns COMPLETED. Burroughs left both ends pending forever.
//
// Measured before the fix, on what was then the default path (`gate:cm-threads` off, the default until the
// 2026-10-17 flip), with `future-self-copy.wasm`: one
// callback task reads its own future (BLOCKED), writes 7, then WAITs. wasmtime 49.0.2, the previous pin
// (2bed77e) and the pin (2e7895c) all read 262151 (event 4, write status 0, byte 7). Burroughs did not return.
//
// # Which elements copy, and which trap (the chair's item 3, read on both oracles first)
//
// `elem` classifies the element as the pin's `End.copy` does (`futureElemOf`):
//
//	element           wasmtime 49.0.2                      pin 2e7895c                  Burroughs
//	integers          the value                            the value                    byte copy
//	f32 1.5           1069809664                           1069809664                   byte copy
//	f32 NaN payload   bits preserved (2143551489)          {canonical, any NaN}         canonical NaN (2143551488)
//	f64 NaN payload   bits preserved (262145)              {canonical, any NaN}         canonical NaN (262144)
//	bool, char        trap: non-numeric payload            trap at the copy             trap at the copy
//
// The floats take the pin's deterministic-profile outcome, which is the codec's own rule
// (`canon.CanonicalizeNaN32`/`64`). wasmtime's preserved payload is also inside the pin's set.
//
// **The other direction is futureRead's** (#1325): a READ arriving at a parked write drives the same copy
// (copyFutureValueLocked). This paragraph read *"only this direction is built"* until it was.
//
// `elem` is the element of the type future.write names, which the decoder keeps since #1271 (ADR 0124); it classified
// type 0's for every future. Since #1282 item 1 it must be the end's own (def:copy), so the copy classifies by the
// end's, which is the same type.
//
// `async` is the write's form (#1352), as futureRead's is: a sync write that does not complete inline waits for its
// own event (awaitSyncCopy), and a sync write of a joined end traps.
func futureWrite(h *asyncHandles, elem *elemType, async bool) interp.CanonFunc {
	return func(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) < 2 {
			return nil, fmt.Errorf("component: future.write: got %d args, want (i, ptr)", len(args))
		}
		i, ptr := uint32(args[0].Bits), uint32(args[1].Bits)
		ret, e, wake, err := futureWriteLocked(h, elem, async, c, i, ptr)
		if err != nil || wake == nil {
			if hook := afterInlineFutureWrite.Load(); hook != nil && err == nil && ret[0].Bits != asyncBlocked {
				(*hook)()
			}
			return ret, err
		}
		return h.awaitSyncCopy(c, "future.write", i, e, &e.sync, wake)
	}
}

// afterInlineFutureWrite is a test seam, nil outside tests. futureWrite calls it once a write has completed inline, with
// no lock held, so a witness can hold the writer's guest execution open after its write made the other end's reader
// ready. TestAHeldWaitsLaterSegmentHoldsItsCallersFence sets it (#1767). Atomic, because a goroutine left from an
// earlier test may read it.
var afterInlineFutureWrite atomic.Pointer[func()]

// futureWriteLocked is futureWrite under asyncHandles.mu, futureReadLocked's twin.
func futureWriteLocked(h *asyncHandles, elem *elemType, async bool, c *interp.CanonCaller, i, ptr uint32) (
	[]interp.Value, *writableFutureEnd, chan struct{}, error,
) {
	h.mu.Lock()
	defer h.mu.Unlock()
	// def:copy:"trap_if(not isinstance(end, EndT))" (#1282).
	//
	// NEUTER: return a Go error, and TestAWrongKindHandleTraps's future-write-readable row fails.
	e, ok := handleAt[*writableFutureEnd](h, i)
	if !ok {
		return nil, nil, nil, wrongKindTrap("future.write", i, "a writable future end", "def:copy")
	}
	if err := checkFutureEndType("future.write", i, e.elem, elem); err != nil {
		return nil, nil, nil, err
	}
	// **A write after the reader's drop takes the DROPPED the drop left pending, inline** (#1362): the reader's drop
	// notified this IDLE writer (dropReaderOfWriterLocked), and the pin's copy, finding no other end, takes that
	// event (def:End.copy:"if self.other is None:" then def:copy:"code,index,payload = end.get_pending_event()"),
	// which leaves the writer DONE. wasmtime 49.0.3 reads the write as 1. The writer is IDLE in the pin's terms, so the
	// join check applies to it.
	//
	// NEUTER, run: drop this arm, and TestFutureDropWritableAndCancelReadMatchTheOracles'
	// drop-writable-after-reader-dropped rows (both gate states) trap "future.write: end 2 is not writable" where both
	// oracles read 1. TestP3AsyncCancelMatchesWasmtime still passes under it, so the Rust guest does not reach it.
	droppedFirst := e.resolved && !e.delivered && !e.hasWrite && e.result == copyDropped
	if !droppedFirst && (e.done || e.hasWrite || e.resolved) {
		return nil, nil, nil, &interp.Trap{Reason: fmt.Sprintf("future.write: end %d is not writable (done, write "+
			"pending, or resolved)", i)}
	}
	if err := syncCopyOfJoinedEnd("future.write", i, async, e.set); err != nil {
		return nil, nil, nil, err
	}
	if droppedFirst {
		ev, _ := e.pendingEventLocked()
		return []interp.Value{interp.I32(int32(ev.p2))}, nil, nil, nil
	}
	// **A reader that is the host takes the value in the write** (ADR 0135): its read is armed (armHostTakeLocked), so
	// the write is the second arriver and completes COMPLETED inline, the value lifted from the writer's memory, an own
	// transferring by def:lift_own. wasmtime 49.0.3 completes a write to `res` at once (p3http's res-first row).
	//
	// NEUTER, run: drop this arm, and sixteen of TestP3HTTPMatchesWasmtime's rows do not return within the hang guard
	// (get, head, purge, dump, the six posts, bigresp, early-drop, res-first, consume-empty and the two consume-*-res
	// rows): each writes a trailers future or `res` the host is already reading, the write parks, and nothing takes it.
	// The rows after them fail only the goroutine check, on the goroutines the hung rows left.
	if r := e.peer; r != nil && r.hostTake != nil && !r.resolved {
		take := r.hostTake
		r.hostTake = nil
		if err := take(c, ptr); err != nil {
			return nil, nil, nil, err
		}
		r.resolved, r.delivered, r.result = true, true, copyCompleted
		e.done = true // a future is one value: the writable end is DONE after COMPLETED
		return []interp.Value{interp.I32(int32(copyCompleted))}, nil, nil, nil
	}
	if r := e.peer; r != nil && r.hasRead && !r.resolved {
		if err := copyFutureValueLocked(e.elem, c, ptr, r.caller, r.readPtr, "future.write"); err != nil {
			return nil, nil, nil, err
		}
		r.resolveLocked(copyCompleted)
		e.done = true // a future is one value: the writable end is DONE after COMPLETED
		return []interp.Value{interp.I32(int32(copyCompleted))}, nil, nil, nil
	}
	// The write parks with its buffer, which the read that arrives second copies from (futureRead, #1325).
	e.srcPtr, e.caller = ptr, c
	e.hasWrite = true
	if !async {
		return nil, e, e.sync.armLocked(), nil
	}
	bits := uint32(asyncBlocked) // 0xffffffff; as a signed i32 core value this is -1 (same 32 bits)
	return []interp.Value{interp.I32(int32(bits))}, nil, nil, nil
}

// futureCancelWrite implements `canon future.cancel-write` (0x19, definitions.py:canon_future_cancel_write -> cancel_copy): cancel
// a write in flight, resolving it to CANCELLED inline and returning the packed `result|progress<<4`. The
// future analog of stream.cancel-write, through the same cancel_copy substrate. Pinned by fixtures.json
// future_cancel_write (the future WRITE arm's running CANCELLED; progress 0; the end left IDLE).
//
// `async` is the built-in's form (#1364 item 2), as futureCancelRead's is: the sync form traps on a writer joined to a
// set, after the state check, in def:cancel_copy's order. One binding served both forms, unguarded. `elem` is the
// element the built-in names, which must be the end's (def:cancel_copy, #1282 item 1).
func futureCancelWrite(h *asyncHandles, elem *elemType, async bool) interp.CanonFunc {
	return func(_ *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) < 1 {
			return nil, fmt.Errorf("component: future.cancel-write: got %d args, want (i)", len(args))
		}
		i := uint32(args[0].Bits)
		h.mu.Lock()
		defer h.mu.Unlock()
		// def:cancel_copy:"trap_if(not isinstance(end, EndT))" (#1282).
		//
		// NEUTER: return a Go error, and TestAWrongKindHandleTraps's future-cancel-write-readable row fails.
		e, ok := handleAt[*writableFutureEnd](h, i)
		if !ok {
			return nil, wrongKindTrap("future.cancel-write", i, "a writable future end", "def:cancel_copy")
		}
		if err := checkFutureEndType("future.cancel-write", i, e.elem, elem); err != nil {
			return nil, err
		}
		// **A write a read has completed is still COPYING until its event is taken, so it is cancellable, and the
		// cancel takes the COMPLETED** (#1325). The pin's cancel finds the event pending and notifies nothing
		// (def:End.cancel:"if (not self.has_pending_event()"), and the event it takes is the progress-1 arm of
		// def:FutureEnd.notify.future_event+, COMPLETED, ahead of the CANCELLING_COPY arm. wasmtime 49.0.3 reads 0.
		// Before the read drove the copy, no write could be resolved with its event untaken except by this cancel.
		//
		// NEUTER: trap on `e.resolved` again, and TestAFutureReadCompletesAParkedWriteInItsOwnInstance's
		// write-then-read-cancel row traps "no write in flight".
		if !e.hasWrite || e.delivered {
			return nil, &interp.Trap{Reason: fmt.Sprintf("future.cancel-write: end %d has no write in flight (COPYING)", i)}
		}
		if err := syncWaiterTrap("future.cancel-write", i, &e.sync); err != nil {
			return nil, err
		}
		// A sync cancel waits for the end's own event, which a set would deliver to its waiter instead (grave #1301):
		// def:cancel_copy:"trap_if(end.in_waitable_set() and not async_)", after the state check above, so a joined
		// writer with no write traps as having none, as both oracles read it.
		//
		// NEUTER, run: drop this check, and TestFutureAndStreamChecksMatchThePin's cancel-write-sync-joined rows (both
		// gate states) return 2 where both oracles trap; cancel-write-idle-joined and the async rows pass either way.
		if !async && e.set != nil {
			return nil, &interp.Trap{Reason: fmt.Sprintf("future.cancel-write: end %d is joined to a waitable set, so its "+
				"sync form cannot wait for its own event (def:cancel_copy: trap_if(end.in_waitable_set() and not "+
				"async_)); unjoin it first, or cancel with async", i)}
		}
		if !e.resolved {
			e.completeWriteLocked(e.progress, copyCancelled) // progress 0 for an undriven pending write
		}
		e.hasWrite = false
		ev, ok := e.pendingEventLocked() // consume inline -> IDLE (CANCELLED)
		if !ok {
			return nil, &interp.Trap{Reason: fmt.Sprintf("future.cancel-write: end %d had no deliverable event after cancel", i)}
		}
		// **A CANCELLED write leaves the writer IDLE, so it may write again** (#1353): def:FutureEnd.notify.future_event+'s
		// CANCELLING_COPY arm sets `self.state = End.State.IDLE`, and def:copy admits an IDLE end. The taken event left
		// the end resolved, which futureWrite reads as not writable, so every second write trapped where wasmtime 49.0.3
		// and the pin park it. A COMPLETED the cancel took leaves the writer DONE, the delivered event standing, as
		// futureCancelRead's twin reset does.
		//
		// NEUTER, run: drop this reset, and TestAFutureWriteAfterACancelledOneMatchesTheOracles' write-after-cancel-write,
		// read-after-write-after-cancel-write, poll-after-write-after-cancel-write and
		// write-to-parked-read-after-cancel-write rows (both gate states) trap "future.write: end 2 is not writable"; the
		// cancel-write-parked and drop-writable-after-cancel-write rows pass under it.
		if e.result == copyCancelled {
			e.resolved, e.delivered, e.progress, e.caller = false, false, 0, nil
		}
		return []interp.Value{interp.I32(int32(ev.p2))}, nil
	}
}
