// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"fmt"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// gate:async increment 3, stream write-side slice: the writable end of a `stream<T>` — the THIRD waitable
// kind (after subtask and readable future end), delivered through the SAME waitable-set loop (2a-i-B-2),
// not a parallel one. `stream_copy` is `future_copy` generalized to n elements with PROGRESS, so two things
// differ from the future read end and must not be inherited from it (#739):
//
//  1. The event packs `result | (progress<<4)` (definitions.py:StreamEnd.notify.stream_event:"packed_result = result | (progress << 4)"), not a bare CopyResult — a consumer
//     that takes fewer elements than offered delivers COMPLETED with partial progress, and a codec reading
//     only the low bits is right on a full copy and silently wrong on a partial one.
//  2. A COMPLETED stream write leaves the end IDLE (open for more writes); only DROPPED is DONE. Future's
//     COMPLETED is DONE (single-shot) — opposite end state, so the write end tracks its own.
//
// The guest bound `stream.write` (stdout) but not `stream.read` (p3async-hello's bytes, #739), so that slice
// built the write side and refused `stream.read` by name. The oracle is fixtures.json's `stream_writes`. A
// guest reading WASI 0.3's stdin binds `stream.read`, which is built in its async form since ADR 0122
// (streamRead below), with the host producing the stream (hostproducer.go).

// writableStreamEnd is the writable half of a stream<T>: a waitable whose write, once a consumer takes some
// elements (COMPLETED) or the readable end drops (DROPPED), has a (STREAM_WRITE, index, result|progress<<4)
// pending event. `srcPtr`/`n`/`caller` are captured by a pending stream.write (the elements the guest
// offered); the host consumer reads up to n and reports how many it took as `progress`. All fields are
// guarded by the owning asyncHandles' mutex.
type writableStreamEnd struct {
	index     int
	set       *waitableSet       // the set it is joined to, if any
	conn      *readableStreamEnd // the paired readable end of the same stream (set by stream.new); nil for a lowered end
	resolved  bool               // this write has an event to deliver
	delivered bool               // the STREAM_WRITE event has been taken by a waitable-set.wait
	done      bool               // the end is DONE (dropped); a COMPLETED write leaves it not-done (IDLE, open)
	result    copyResult
	progress  uint32              // elements the consumer took (packed into the event as progress<<4)
	srcPtr    uint32              // where a pending stream.write offered its elements
	n         uint32              // how many elements the guest offered
	hasWrite  bool                // a stream.write is pending on this end
	caller    *interp.CanonCaller // the writing agent's caller
	// readerDropped records that the paired readable end was dropped (def:End.drop:"self.other.other = None").
	// A flag and not `conn == nil`, because a writable end minted by an async lower's stream result has no
	// conn from the start and is not a dropped one.
	readerDropped bool
	// producer, when set, makes this a HOST-held writer (ADR 0122): never in the guest's table, never parking
	// a write, its source the producer's buffer of bytes read and not yet delivered.
	producer *streamProducer
	// elem is the stream's element (ADR 0124), stamped at the mint (stream.new's type, or byteElem for a host's):
	// every stream built-in on this end checks its own element against it, and a copy strides by it.
	elem *elemType
	// sync is a sync stream.write's wait for this end's event (ADR 0189), a future end's syncWait (#1352).
	sync syncWait
}

// syncWaiterLocked is the end's syncWait's, for waitable.join and the cancel, which trap while a sync write waits
// (def:canon_waitable_join, def:cancel_copy: trap_if(end.has_sync_waiter)).
func (e *writableStreamEnd) syncWaiterLocked() bool { return e.sync.syncWaiterLocked() }

// parkedLocked is a write's return once it has parked (ADR 0189): BLOCKED in the async form, and in the sync form
// either the event a copy already armed, taken, or a nil result and the wake its event will close, for the caller to
// wait on with the lock released (def:copy:"if not end.has_pending_event():"). Caller holds asyncHandles.mu.
func (e *writableStreamEnd) parkedLocked(async bool) (res []interp.Value, wake chan struct{}) {
	if async {
		return blockedResult(), nil
	}
	if ev, ok := e.pendingEventLocked(); ok {
		return []interp.Value{interp.I32(int32(ev.p2))}, nil
	}
	return nil, e.sync.armLocked()
}

// pendingEventLocked delivers the write's (STREAM_WRITE, index, result|progress<<4) event once — progress
// is the load-bearing difference from the future read end. The caller holds asyncHandles.mu.
//
// **Taking the event returns the end to IDLE** (ADR 0120): the write is no longer pending, so `hasWrite` is
// cleared, as the reference's `stream_event` sets `End.State.IDLE` when the event is taken
// (def:StreamEnd.notify.stream_event:"self.state = End.State.IDLE"). It was cleared only by a cancel, so a
// write after a guest-first completion was refused as "not writable".
//
// NEUTER: drop the clear, and TestAStreamWriteEndIsIdleOnceItsEventIsTaken's write after a taken guest-first
// completion is refused.
//
// **A COMPLETED left untaken when the reader dropped is taken as DROPPED, with its progress** (ADR 0122): the
// reference computes the result at the take, from whether `other` is still there
// (def:StreamEnd.notify.stream_event:"if self.other is None:").
//
// NEUTER: drop the conversion, and TestAWritersDropUnlinksItsReader's writer takes its COMPLETED as COMPLETED.
func (e *writableStreamEnd) pendingEventLocked() (event, bool) {
	if e.resolved && !e.delivered {
		e.delivered = true
		e.hasWrite = false
		if e.readerDropped && e.result == copyCompleted {
			e.result, e.done = copyDropped, true
		}
		if e.result == copyDropped {
			e.done = true // an IDLE writer's notice goes DONE here, at the take (armIdleDroppedLocked)
		}
		return event{
			code: eventStreamWrite, p1: uint32(e.index), p2: uint32(e.result) | (e.progress << 4),
			armedBy: callerThread(e.caller),
		}, true
	}
	return event{}, false
}

// callerThread is the agent a stored caller belongs to, or zero if there is none: §6's witness counts (`event.armedBy`,
// #1818).
func callerThread(c *interp.CanonCaller) interp.ThreadID {
	if c == nil {
		return 0
	}
	return c.Thread()
}

// hasPendingEventLocked is pendingEventLocked's test without the take (#1005).
func (e *writableStreamEnd) hasPendingEventLocked() bool { return e.resolved && !e.delivered }

// joinTo records the set this end belongs to, so a completed write can wake its waiters.
func (e *writableStreamEnd) joinTo(s *waitableSet) { e.set = s }

// currentSet reports the set this end is joined to, so `waitable.join` can remove it before re-joining.
func (e *writableStreamEnd) currentSet() *waitableSet { return e.set }

// endStateName is the write end's lifecycle state after resolution: DONE for DROPPED, IDLE for a COMPLETED
// write (the stream stays open for more — NOT DONE like a future). A subsequent write's trap-legality reads
// this; it is tracked here rather than derived from the future end's rule.
func (e *writableStreamEnd) endStateName() string {
	if e.done {
		return "DONE"
	}
	return "IDLE"
}

// completeWriteLocked ends a pending stream.write: the consumer took `progress` of the offered elements
// (COMPLETED, end stays IDLE) or the readable end dropped (DROPPED, end goes DONE). Arms the event and wakes
// the set. Mirrors the model's stream_event (def:StreamEnd.notify.stream_event). The caller holds asyncHandles.mu; may run on
// the host consumer's goroutine while the writing agent is parked.
func (e *writableStreamEnd) completeWriteLocked(progress uint32, r copyResult) {
	e.progress = progress
	e.result = r
	e.resolved = true
	if r == copyDropped {
		e.done = true
	}
	e.sync.signalLocked() // a sync write waiting on this end has its event (ADR 0189)
	if e.set != nil {
		e.set.signalLocked(e) // queued for the set's take (#1338, R-1's O(1) per event)
	}
}

// armIdleDroppedLocked is an IDLE writer's notice of its reader's drop (def:End.drop:"self.other.notify(progress =
// 0)"): a STREAM_WRITE DROPPED with progress 0, pending, on an end that stays IDLE until the event is taken, which
// makes it DONE (pendingEventLocked). The caller holds asyncHandles.mu.
func (e *writableStreamEnd) armIdleDroppedLocked() {
	e.progress, e.result, e.resolved = 0, copyDropped, true
	if e.set != nil {
		e.set.signalLocked(e)
	}
}

// bufferAttachedLocked reports whether a reader that arrives now copies from this end's parked write: from the write
// until its buffer's remain is 0 or its event is taken. **A copy that drained part of the buffer leaves it attached**
// (#1702): the pin's second arriver notifies the other end with its cumulative progress and detaches its buffer only
// when nothing remains (def:End.copy:"if self.other.buffer.remain() == 0:"), and the take detaches it
// (def:StreamEnd.notify.stream_event:"self.buffer = None"). A completed write read as detached, so a second read before
// the writer took its event parked BLOCKED, and the writer's event carried the first read's progress alone.
//
// Only a guest's read drains it (streamRead): a host consumer reads a parked write while it is unresolved, as before.
// Caller holds asyncHandles.mu.
//
// NEUTER, run: return `e.hasWrite && !e.resolved`, and TestAPartlyCopiedStreamBufferStaysAttached's w-second-read,
// w-event-after-two-reads, w-bytes-after-two-reads, w-read-after-drain and w-cancel-after-two-reads fail, as does the
// lane's partial-stream-copies:366.
func (e *writableStreamEnd) bufferAttachedLocked() bool {
	return e.hasWrite && (!e.resolved || e.partlyCopiedLocked())
}

// partlyCopiedLocked reports whether a copy drained part of this end's parked write and its event is not yet taken.
func (e *writableStreamEnd) partlyCopiedLocked() bool {
	return e.hasWrite && e.resolved && !e.delivered && e.result == copyCompleted && e.progress < e.n && e.producer == nil
}

// drainedLocked is how many of the parked write's elements earlier copies took, where its buffer stays attached
// (partlyCopiedLocked), and 0 otherwise: the offset the next copy reads from, and what its progress adds to.
func (e *writableStreamEnd) drainedLocked() uint32 {
	if e.partlyCopiedLocked() {
		return e.progress
	}
	return 0
}

// streamWrite implements `canon stream.write` (0x10, definitions.py:canon_stream_write) on the async path. Two orderings,
// pinned by the oracle (fixtures.json stream_writes and stream_hostfirst):
//
//   - Guest-first: the writable end's reader has not yet arrived. Register the pending write (src ptr +
//     count) and return BLOCKED; the reader that arrives second (a host consumer, or a synthetic completion)
//     drives the copy, arming the STREAM_WRITE event the existing waitable-set.wait delivers.
//   - Host-first: a read is already pending on the paired readable end (the real p3async-hello flow, where
//     the host reads the readable end via a lowered import before the guest issues its write). The write is
//     the SECOND arriver: it drives the copy inline and completes INLINE — returning the packed payload
//     `result | (progress<<4)` directly, NOT BLOCKED, and arming no waitable event for the write. `progress`
//     is min(read_n, write_n), the smaller side (fixtures.json stream_hostfirst: under-read and over-read
//     both land min).
//
// The reader is the host (write-via-stream, through hostReadLocked's internal path) or, since ADR 0122, a guest
// reading through `stream.read` (streamRead).
//
// **`elem` is the element the built-in names** (ADR 0124). It must be the end's (checkStreamEndType), and the buffer
// is `n` elements of it, checked as def:GuestBuffer checks a buffer (checkGuestBuffer), in def:copy's order: the
// end's type, its state, then the buffer. A write on an end that is not IDLE is a trap
// (def:copy:"trap_if(end.state != End.State.IDLE)"); it was a Go error. Before ADR 0124 the write had no element and
// none of these checks, so a `stream<u32>` write copied a count of bytes (#1275).
//
// **A host consumer's write that can wait outside the engine is made after the lock is released** (ADR 0159, grave
// #1502's gap 2). The copy hands such a consumer's sink the bytes, which it keeps, and the call writes them once
// `streamWriteLocked` has returned, inside a blocking excursion: a `Write` that never returned, made under the lock,
// hung `Close`, whose first step takes it.
func streamWrite(h *asyncHandles, elem *elemType) interp.CanonFunc {
	return streamWriteForm(h, elem, true)
}

// streamWriteForm is streamWrite in the form `async` names (ADR 0189). A sync write that parks waits for its own event
// (def:copy:"end.wait_for_pending_event()", awaitSyncCopy) where the async form returns BLOCKED, and a sync write of an
// end joined to a set traps, as a sync future copy does (#1352). The decoder dropped stream.write's form, so its sync
// form was bound as the async one and returned BLOCKED to a caller that cannot take it.
//
// NEUTER, run: bind every write as the async form, and each of TestASyncStreamCopyWaitsAsThePinDoes' sync-write rows that
// does not complete inline (9 subtests: the joined, no-reader, sync-typed, own-thread and cancelled-by-thread rows) reads
// 4294967295, BLOCKED, where wasmtime 49.0.3 reads a payload, a hang or a trap.
func streamWriteForm(h *asyncHandles, elem *elemType, async bool) interp.CanonFunc {
	locked := streamWriteLocked(h, elem, async)
	return func(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		var owed func(*interp.CanonCaller) error
		vals, e, wake, err := locked(c, args, &owed)
		if err != nil {
			return nil, err
		}
		if owed != nil {
			if err := owed(c); err != nil {
				return nil, err
			}
		}
		if wake != nil {
			return h.awaitSyncCopy(c, "stream.write", uint32(e.index), e, &e.sync, wake)
		}
		return vals, nil
	}
}

// streamWriteLocked is `stream.write` under the instance's lock. A host-first copy into a consumer that keeps its bytes
// sets owed to the write the call still owes them. A sync write that parked returns its end and the wake its event will
// close (parkedLocked), for the caller to wait on with the lock released.
func streamWriteLocked(h *asyncHandles, elem *elemType, async bool) func(c *interp.CanonCaller, args []interp.Value, owed *func(*interp.CanonCaller) error) ([]interp.Value, *writableStreamEnd, chan struct{}, error) {
	return func(c *interp.CanonCaller, args []interp.Value, owed *func(*interp.CanonCaller) error) ([]interp.Value, *writableStreamEnd, chan struct{}, error) {
		if len(args) < 3 {
			return nil, nil, nil, fmt.Errorf("component: stream.write: got %d args, want (i, ptr, n)", len(args))
		}
		i, ptr, n := uint32(args[0].Bits), uint32(args[1].Bits), uint32(args[2].Bits)
		h.mu.Lock()
		defer h.mu.Unlock()
		// def:copy:"trap_if(not isinstance(end, EndT))" (#1282).
		//
		// NEUTER: return a Go error, and TestAWrongKindHandleTraps's stream-write-readable and stream-write-no-handle
		// rows fail.
		e, ok := handleAt[*writableStreamEnd](h, i)
		if !ok {
			return nil, nil, nil, wrongKindTrap("stream.write", i, "a writable stream end", "def:copy")
		}
		if err := checkStreamEndType("stream.write", i, e.elem, elem); err != nil {
			return nil, nil, nil, err
		}
		if e.done || e.hasWrite {
			return nil, nil, nil, &interp.Trap{Reason: fmt.Sprintf("stream.write: end %d is not IDLE (done or write pending)", i)}
		}
		// def:copy:"trap_if(end.in_waitable_set() and not opts.async_)", after the state and before the buffer (ADR 0189).
		//
		// NEUTER, run: drop this check, and TestASyncStreamCopyWaitsAsThePinDoes' sync-write-joined row does not return
		// within its bound where wasmtime 49.0.3 traps.
		if err := syncCopyOfJoinedEnd("stream.write", i, async, e.set); err != nil {
			return nil, nil, nil, err
		}
		if err := checkGuestBuffer(c, "stream.write", elem, ptr, n); err != nil {
			return nil, nil, nil, err
		}
		// **A write starts from IDLE, so the last copy's state is cleared here** (ADR 0120). Reaching this line
		// means no write is pending and any completed write's event has been taken, the reference's IDLE
		// (def:copy:"trap_if(end.state != End.State.IDLE)"). `delivered` left set made the next inline write's
		// pendingEventLocked deliver nothing, so it reported progress 0.
		//
		// NEUTER: drop this reset, and TestAStreamWriteEndIsIdleOnceItsEventIsTaken's second host-first write
		// reports progress 0.
		e.resolved, e.delivered, e.progress, e.result = false, false, 0, copyCompleted
		e.srcPtr = ptr
		e.n = n
		e.caller = c
		// **The reader has dropped, so the write completes DROPPED inline** (ADR 0122). The reference's copy
		// finds `other` gone and its drop's notify already pending (def:End.copy:"assert(self.has_pending_event())").
		// The drop left `conn` set, so this write parked for a reader that could never arrive.
		//
		// NEUTER: drop this arm, and TestAWritersDropUnlinksItsReader's write after the reader's drop parks BLOCKED.
		if e.readerDropped {
			e.completeWriteLocked(0, copyDropped)
			ev, _ := e.pendingEventLocked()
			return []interp.Value{interp.I32(int32(ev.p2))}, e, nil, nil
		}
		// A pending read whose buffer is still attached, a partly filled one included (bufferAttachedLocked, #1702).
		r := e.conn
		attached := r != nil && r.bufferAttachedLocked()
		// The second arriver's same-instance rule comes before any of its arms, the zero-length ones included
		// (sameInstanceCopyTrap, #1697).
		if attached {
			if err := sameInstanceCopyTrap(r, e); err != nil {
				return nil, nil, nil, err
			}
		}
		// A guest read of 0 is pending: it is notified with progress 0 and this write parks, the reference's
		// def:End.copy:"elif buffer.remain() > 0 or (is_read and self.other.buffer.remain() == 0):" arm seen from
		// the writer (ADR 0122). Driving the copy completed both with 0. Unreachable while every reader was the
		// host's, whose reads are never of 0.
		//
		// NEUTER: drop this arm, and TestAGuestStreamReadFollowsEndCopysArms's write of 3 completes inline.
		if attached && r.readN == 0 && n > 0 {
			r.armLocked(0, copyCompleted)
			e.hasWrite = true
			ret, wake := e.parkedLocked(async)
			return ret, e, wake, nil
		}
		// Host-first: the paired readable end already has a pending read. Drive the copy now and complete
		// inline — the write is the second arriver (def:End.copy:"if buffer.remain() > 0 and self.other.buffer.remain() > 0:").
		//
		// **A write of 0 elements completes only itself** (ADR 0120): the reference's last `End.copy` arm,
		// def:End.copy:"self.notify(progress = 0)", notifies the writer and leaves the reader parked. Driving
		// the copy armed the reader too, which a host consumer reads as a copy that ended.
		//
		// NEUTER: drop this arm, and TestAStreamWriteEndIsIdleOnceItsEventIsTaken's write of 0 arms the parked
		// reader.
		if attached && n == 0 {
			e.completeWriteLocked(0, copyCompleted)
			ev, _ := e.pendingEventLocked()
			return []interp.Value{interp.I32(int32(ev.p2))}, e, nil, nil
		}
		if attached {
			filled := r.drainedLocked()
			progress, err := driveStreamCopyLocked(r, e)
			if err != nil {
				return nil, nil, nil, err
			}
			// Arm the READ end's event (so the host consumer that issued the read learns the copy completed
			// and can wake a waiter joined to it); it stays COPYING until that wait consumes it. The WRITE end
			// consumes its own event inline and returns the packed payload — the guest gets no waitable event.
			// The reader's event carries every element copied into its buffer (def:End.copy:
			// "self.other.notify(self.other.buffer.progress)", #1702), the writer's this copy's.
			r.readiedBy = c.Thread() // §6's cross-agent count (#1818)
			r.armLocked(filled+progress, copyCompleted)
			e.completeWriteLocked(progress, copyCompleted)
			ev, _ := e.pendingEventLocked()
			*owed = r.owesLocked()
			return []interp.Value{interp.I32(int32(ev.p2))}, e, nil, nil
		}
		// Guest-first: no reader yet. Park the write and return BLOCKED, or, in the sync form, wait (ADR 0189).
		e.hasWrite = true
		ret, wake := e.parkedLocked(async)
		return ret, e, wake, nil
	}
}

// copyState mirrors definitions.py CopyState (def:End.State): a stream/future end's lifecycle. Only the
// three a stream end reaches in this slice are named — IDLE (open, no copy in flight), COPYING (a copy is
// registered, its event not yet consumed), DONE (dropped). The values match the model's so a name maps
// straight across. The transition COPYING→IDLE/DONE runs when the pending event is CONSUMED (get_pending_
// event → stream_event, def:StreamEnd.notify.stream_event), not when it is armed — which is why the pending side of a copy
// stays COPYING with an armed-but-untaken event (fixtures.json stream_hostfirst: ri stays COPYING).
type copyState uint32

const (
	copyStateIdle    copyState = 1
	copyStateCopying copyState = 2
	copyStateDone    copyState = 4
)

func (s copyState) name() string {
	switch s {
	case copyStateCopying:
		return "COPYING"
	case copyStateDone:
		return "DONE"
	default:
		return "IDLE"
	}
}

// readableStreamEnd is the readable half of a stream<T> — the FOURTH waitable kind. It is minted by
// stream.new paired with a writable end over one shared stream (the `conn` back-pointers), or by a host
// producer paired with a host-held writer (read-via-stream, ADR 0122). It is read by the host consumer
// (hostReadLocked) when a lowered import hands it the readable end (the p3async-hello write-via-stream flow),
// or by the guest's own `stream.read` (streamRead, ADR 0122). A pending read parks in COPYING; the write
// that arrives second drives the copy and arms this end's (STREAM_READ, index, result|progress<<4) event,
// which stays COPYING until a waitable-set.wait consumes it. All fields are guarded by asyncHandles.mu.
type readableStreamEnd struct {
	index int
	set   *waitableSet // the set it is joined to, if any
	// conn is the paired writable end of the same stream, set at mint and cleared when the writer drops
	// (def:End.drop:"self.other.other = None", #1264).
	conn *writableStreamEnd
	// writerDropped records that drop: the reference's `other is None`. A flag and not `conn == nil`, the
	// writable end's `readerDropped`'s reason: an end built without a writer is not one whose writer dropped.
	writerDropped bool
	state         copyState
	resolved      bool // the copy has ended (COMPLETED or DROPPED)
	delivered     bool // the STREAM_READ event has been taken by a waitable-set.wait
	result        copyResult
	progress      uint32              // elements copied into the read buffer (min(read_n, write_n))
	dstPtr        uint32              // where a pending read wants elements written (guest reader)
	readN         uint32              // how many elements the read requested
	hasRead       bool                // a read is pending on this end
	caller        *interp.CanonCaller // the reader's caller, for the completion's memory write (guest reader)
	// readiedBy is the agent whose `stream.write` completed the pending read, until the read's event is taken. Only
	// §6's witness counts read it (`event.readiedBy`, #1818).
	readiedBy interp.ThreadID
	// A HOST consumer (write-via-stream) reads into a host sink rather than guest memory — the #763
	// divergence: hostReadLocked's guest-ptr destination was a stand-in for a guest-side reader, and the
	// real consumer's sink is host-side. When hostSink != nil the copy hands the bytes here; onHostComplete
	// fires when the read resolves, so the consumer can finish (write to stdout, resolve its future).
	hostSink       func([]byte) error
	onHostComplete func(result copyResult)
	// hostOwes, when set, is a host consumer whose sink only keeps the bytes it is handed, because writing them can
	// wait outside the engine (ADR 0159): write-via-stream's over a stdout or stderr that can block. The copy's caller
	// asks it, under the lock, for the write it owes (`owesLocked`), and makes that write after releasing the lock.
	hostOwes func() func(*interp.CanonCaller) error
	// elem is the stream's element (ADR 0124), the writable end's: stamped at the mint with it.
	elem *elemType
	// sync is a sync stream.read's wait for this end's event (ADR 0189), the writable end's twin.
	sync syncWait
}

// syncWaiterLocked is the end's syncWait's, writableStreamEnd's twin (ADR 0189).
func (e *readableStreamEnd) syncWaiterLocked() bool { return e.sync.syncWaiterLocked() }

// parkedLocked is writableStreamEnd.parkedLocked's twin, for a read that parked (ADR 0189).
func (e *readableStreamEnd) parkedLocked(async bool) (res []interp.Value, wake chan struct{}) {
	if async {
		return blockedResult(), nil
	}
	if ev, ok := e.pendingEventLocked(); ok {
		return []interp.Value{interp.I32(int32(ev.p2))}, nil
	}
	return nil, e.sync.armLocked()
}

// owesLocked is the write a copy into this end left its caller to make with the lock released, or nil: always nil
// unless the end's host consumer keeps its bytes (`hostOwes`). Caller holds mu.
func (e *readableStreamEnd) owesLocked() func(*interp.CanonCaller) error {
	if e.hostOwes == nil {
		return nil
	}
	return e.hostOwes()
}

// pendingEventLocked delivers the read's (STREAM_READ, index, result|progress<<4) event once and, on
// consumption, transitions the end out of COPYING (COMPLETED→IDLE, DROPPED→DONE) — the model's stream_event
// runs at get_pending_event, not at arm. readableStreamEnd satisfies the waitable interface. Caller holds mu.
//
// **A COMPLETED left untaken when the writer dropped is taken as DROPPED, with its progress** (#1264, ADR
// 0122): the reference computes the result at the take, from whether `other` is still there
// (def:StreamEnd.notify.stream_event:"if self.other is None:"), and its drop does not notify an end whose event
// is already pending. This delivered the COMPLETED, and the end went back to IDLE for a writer that was gone.
//
// NEUTER: drop the conversion, and TestAWritersDropUnlinksItsReader's untaken COMPLETED is taken as COMPLETED.
func (e *readableStreamEnd) pendingEventLocked() (event, bool) {
	if e.resolved && !e.delivered {
		e.delivered = true
		if e.writerDropped && e.result == copyCompleted {
			e.result = copyDropped
		}
		if e.result == copyDropped {
			e.state = copyStateDone
		} else {
			e.state = copyStateIdle
		}
		ev := event{
			code: eventStreamRead, p1: uint32(e.index), p2: uint32(e.result) | (e.progress << 4),
			readiedBy: e.readiedBy,
		}
		if e.hostSink == nil { // a guest's read: its caller is the agent that started it
			ev.armedBy = callerThread(e.caller)
		}
		e.readiedBy = 0
		return ev, true
	}
	return event{}, false
}

// hasPendingEventLocked is pendingEventLocked's test without the take (#1005).
func (e *readableStreamEnd) hasPendingEventLocked() bool { return e.resolved && !e.delivered }

// joinTo records the set this end belongs to, so a completed copy can wake its waiters.
func (e *readableStreamEnd) joinTo(s *waitableSet) { e.set = s }

// currentSet reports the set this end is joined to, so `waitable.join` can remove it before re-joining.
func (e *readableStreamEnd) currentSet() *waitableSet { return e.set }

// endStateName is the read end's lifecycle state — COPYING while a read is registered and its event untaken,
// IDLE/DONE once consumed. Tracked here (not derived at delivery) because the next op's trap-legality reads it.
func (e *readableStreamEnd) endStateName() string { return e.state.name() }

// armLocked ends a pending read with result r and progress: mark resolved and wake any joined set. The end
// stays COPYING until the event is consumed (pendingEventLocked) — matching the model, where only the
// consume transitions the state. Caller holds mu; may run on the writing agent's goroutine.
func (e *readableStreamEnd) armLocked(progress uint32, r copyResult) {
	e.progress = progress
	e.result = r
	e.resolved = true
	e.sync.signalLocked() // a sync read waiting on this end has its event (ADR 0189)
	if e.set != nil {
		e.set.signalLocked(e) // queued for the set's take (#1338, R-1's O(1) per event)
	}
	if e.onHostComplete != nil { // a host consumer: let it finish (write to stdout, resolve its future)
		e.onHostComplete(r)
	}
}

// bufferAttachedLocked is writableStreamEnd.bufferAttachedLocked's mirror: a writer that arrives now copies into this
// end's parked read, from the read until its buffer is full or its event is taken (#1702). Only a guest's read stays
// attached once a copy has filled part of it; a host consumer's read is completed by each copy, as before. Caller
// holds asyncHandles.mu.
//
// NEUTER, run: return `e.hasRead && !e.resolved`, and TestAPartlyCopiedStreamBufferStaysAttached's r-second-write,
// r-event-after-two-writes and r-bytes-after-two-writes fail.
func (e *readableStreamEnd) bufferAttachedLocked() bool {
	return e.hasRead && (!e.resolved || e.partlyCopiedLocked())
}

// partlyCopiedLocked reports whether a copy filled part of this end's parked guest read and its event is not yet taken.
func (e *readableStreamEnd) partlyCopiedLocked() bool {
	return e.hasRead && e.resolved && !e.delivered && e.result == copyCompleted && e.progress < e.readN &&
		e.hostSink == nil && e.onHostComplete == nil && e.state == copyStateCopying
}

// drainedLocked is how many of the parked read's elements earlier copies filled, where its buffer stays attached, and
// 0 otherwise.
func (e *readableStreamEnd) drainedLocked() uint32 {
	if e.partlyCopiedLocked() {
		return e.progress
	}
	return 0
}

// driveStreamCopyLocked copies min(read_n, write_n) elements from the writable end's source buffer into the
// readable end's destination buffer, returning the count (the shared progress both ends report). This is
// SharedStreamImpl's copy (def:End.copy:"if buffer.remain() > 0 and self.other.buffer.remain() > 0:"): the second arriver moves the bytes; each side supplies
// its own buffer at its own ptr in its own memory. Caller holds asyncHandles.mu.
//
// **The copy strides by the element** (ADR 0124, #1275): `n` elements are `n * size` bytes
// (def:ReadableGuestBuffer.read, def:load_list_from_valid_range). It moved `n` bytes, a quarter of a `stream<u32>`.
// Both ends' buffers were checked as def:GuestBuffer checks them when their built-ins were called.
//
// NEUTER: move `n` bytes, and TestTypedStreamElementsMatchTheOracle's u32-wf-w0 reads 0x00223344 and u32-wf-w1 0, in
// both orderings.
//
// **It copies through a stored caller from another goroutine, and stays sound with several agents** (#1336, ADR
// 0130's §5, row 9). The stored `CanonCaller` is used only for `Caller.Read` and `Caller.Write`, which touch its
// memory and not its agent's stack, so the copy may run on whichever agent arrives second while the other
// executes. It is under `asyncHandles.mu`, which the first arriver released after its buffer was written and
// which its event is taken under, so both buffers' accesses are ordered against both agents' (R-3, B-MM-1).
func driveStreamCopyLocked(r *readableStreamEnd, w *writableStreamEnd) (uint32, error) {
	// A host-held writer's source is the producer's buffer, not guest memory (ADR 0122).
	//
	// NEUTER: drop this arm, and TestP3CatMatchesWasmtime reads no bytes.
	if w.producer != nil {
		return w.producer.copyIntoLocked(r)
	}
	// **A buffer an earlier copy drained part of is copied from where that copy stopped** (#1702): the pin's buffer
	// advances its pointer by what it read or wrote (def:ReadableGuestBuffer.read:"self.ptr += n * elem_size(self.cx,
	// self.t)"), and min is of the two remains (def:End.copy:"n = min(buffer.remain(), self.other.buffer.remain())").
	// Both offsets are 0 but on an end left attached after a partial copy (bufferAttachedLocked).
	//
	// NEUTER, run: copy from offset 0, and TestAPartlyCopiedStreamBufferStaysAttached's w-bytes-after-two-reads reads
	// 0x00020101 and r-bytes-after-two-writes 0x00000302, and the lane's partial-stream-copies:366 fails.
	wOff, rOff := w.drainedLocked(), r.drainedLocked()
	n := min(w.n-wOff, r.readN-rOff)
	if n == 0 {
		return 0, nil
	}
	el := w.elem
	if r.hostSink != nil {
		// **A host consumer reads bytes** (ADR 0124). Its `data: stream<u8>` parameter is not checked at instantiate,
		// which a producer's result is (checkConsumerPayload), so a guest declaring a stream of anything else
		// reaches here, and its words would reach stdout as bytes.
		//
		// NEUTER: drop this check, and TestAHostConsumerReadsOnlyAStreamOfBytes's stream<u32> write hands its 8 bytes
		// to the sink. **Since #1367 that write is not reached**: write-via-stream and tcp-socket.send lift their stream
		// through liftStreamArgLocked, which traps a stream<u32> at the call, so this neuter is vacuous through both and
		// the check stays as the copy's own guard.
		if el.size != 1 {
			return 0, fmt.Errorf("%w: a host consumer reads a stream<u8>, and this stream's element is %s (ADR 0124)",
				ErrUnsupportedForm, el)
		}
	} else if err := sameInstanceCopyTrap(r, w); err != nil {
		// NEUTER: drop this arm, and TestTypedStreamElementsMatchTheOracle's string-copy, string-copy-read-first and
		// own-copy complete, progress 1.
		return 0, err
	}
	nb := uint64(n) * uint64(el.size)
	if nb == 0 { // a stream with no element: n unit values, and no bytes
		return n, nil
	}
	// **The src is read through the WRITER's caller and the dst written through the reader's** (def:End.copy reads the
	// writer's buffer and writes the reader's, each through its own options), as copyFutureValueLocked does. This read
	// both through the reader's, which named one memory while both ends were one instance's. Since an end can move to
	// another instance (ADR 0187), the two may be two memories: the lane's async/cancel-stream.wast reader read its
	// own memory where its writer's bytes were, and its 0xabcd check trapped `unreachable`. The reader's caller is
	// still the source for a writer that has none, which no guest write leaves: stream.write's canonopts are kept
	// since grave #1270, and its buffer was checked through them.
	//
	// NEUTER, run: read through r.caller again, and async/cancel-stream.wast:222 traps `unreachable` at that check.
	srcAt := uint64(w.srcPtr) + uint64(wOff)*uint64(el.size)
	dstAt := uint64(r.dstPtr) + uint64(rOff)*uint64(el.size)
	from := r.caller
	if w.caller != nil {
		from = w.caller
	}
	src, err := from.Read(srcAt, nb)
	if err != nil {
		return 0, fmt.Errorf("component: stream copy: reading %d elements from writer at %#x: %w", n, srcAt, err)
	}
	if r.hostSink != nil { // a host consumer: hand the bytes to its sink (stdout), not guest memory
		if err := r.hostSink(src); err != nil {
			return 0, fmt.Errorf("component: stream copy: host sink: %w", err)
		}
		return n, nil
	}
	// A float's NaN is canonicalised per element, as futureWrite's is: within one instance the copy is a lift then a
	// lower in the pin, and the codec's lift takes the deterministic profile's canonical NaN.
	//
	// NEUTER: skip this, and TestTypedStreamElementsMatchTheOracle's f32-wf-w0, f32-rf-w0 and f64-wf-lo read
	// wasmtime's preserved payload.
	canonicalizeFloats(src, el.float)
	if err := r.caller.Write(dstAt, src); err != nil {
		return 0, fmt.Errorf("component: stream copy: writing %d elements to reader at %#x: %w", n, dstAt, err)
	}
	return n, nil
}

// sameInstanceCopyTrap is def:End.copy's rule for a second arriver whose other end has a buffer: **two guest ends
// are one instance's** (ADR 0124), since stream.new mints both in one instance's table and no built-in or lift moves
// an end out of it, so a copy between them traps unless the element is a number. A host producer or consumer is no
// instance's end, and the write that parks first does not trap.
//
// **Since 36b9b95 the rule heads the arm, before either length is read** (the pin at fcdecfa3:
// def:End.copy:"else:", then "trap_if(self.owner and self.owner is self.other.owner and not
// none_or_number_type(self.t))", then "if buffer.remain() > 0 and self.other.buffer.remain() > 0:"). It sat inside
// the both-non-empty arm before, and so did this check, so a copy of 0 elements completed or parked (#1697).
//
// NEUTER, run: call it only from driveStreamCopyLocked, and TestTypedStreamElementsMatchTheOracle's
// string-zero-read, string-zero-write, string-write-at-zero-read and string-read-at-zero-write complete or park.
func sameInstanceCopyTrap(r *readableStreamEnd, w *writableStreamEnd) error {
	if w.producer != nil || r.hostSink != nil || w.elem.numeric {
		return nil
	}
	return &interp.Trap{Reason: fmt.Sprintf("stream copy: cannot read from and write to an intra-instance "+
		"stream with a non-numeric payload, %s (the pin's End.copy: trap_if(... not none_or_number_type))", w.elem)}
}

// hostReadLocked is the host consumer's read of a readable stream end — the internal counterpart to the
// guest's stream.write, NOT the guest built-in stream.read (streamRead, ADR 0122). Two orderings mirror
// stream.write's: if the paired writable end already has a pending write, drive the copy now (the read is
// the second arriver) and complete both ends; otherwise park the read (state COPYING) for the write to
// drive. Returns (progress, completed): completed=false means the read parked (the host-first case — the
// guest's write completes it later). Caller holds asyncHandles.mu.
// completed=false means the read parked (host-first — the guest's write completes it later). On the
// read-first path the copy's count lands in e.progress for a consumer that wants it.
func (e *readableStreamEnd) hostReadLocked(c *interp.CanonCaller, ptr, n uint32) (completed bool, err error) {
	if e.state != copyStateIdle {
		return false, fmt.Errorf("component: stream read: end %d is not readable (state %s)", e.index, e.state.name())
	}
	// From IDLE, so the last copy's state is cleared, as streamWrite clears the writable end's (ADR 0120).
	//
	// NEUTER: drop this reset, and TestAStreamWriteEndIsIdleOnceItsEventIsTaken's second host-first write
	// parks BLOCKED, the re-parked read still reading as resolved.
	e.resolved, e.delivered, e.progress, e.result, e.hasRead = false, false, 0, copyCompleted, false
	e.dstPtr = ptr
	e.readN = n
	e.caller = c
	e.state = copyStateCopying
	// A parked write of 0 elements is completed with progress 0 and the read parks: the reference's
	// def:End.copy:"elif buffer.remain() > 0 or (is_read and self.other.buffer.remain() == 0):" arm (ADR 0120).
	//
	// NEUTER: drop this arm, and TestAStreamWriteEndIsIdleOnceItsEventIsTaken's read at a parked write of 0
	// completes.
	if e.conn != nil && e.conn.hasWrite && !e.conn.resolved && e.conn.n == 0 {
		e.conn.completeWriteLocked(0, copyCompleted)
		e.hasRead = true
		return false, nil
	}
	// Read-first (guest-first for the write): a write is already parked — drive the copy now and complete
	// both ends. The read consumes its own event inline (→ IDLE); the write's event is armed for its wait.
	if e.conn != nil && e.conn.hasWrite && !e.conn.resolved {
		progress, derr := driveStreamCopyLocked(e, e.conn)
		if derr != nil {
			return false, derr
		}
		e.conn.completeWriteLocked(progress, copyCompleted)
		e.armLocked(progress, copyCompleted)
		e.pendingEventLocked() // consume inline → IDLE
		return true, nil
	}
	// Host-first: no writer yet. Park the read; the guest's write drives it (streamWrite's inline arm).
	e.hasRead = true
	return false, nil
}

// streamCancelWrite implements `canon stream.cancel-write` (0x12, definitions.py:canon_stream_cancel_write → cancel_copy) — the
// symmetric twin of streamCancelRead on the writable end. The end must be mid-copy (a pending write, whose
// event has not been taken) or it traps; if the copy already completed (an event is armed) the cancel takes
// that event (takeCancelledCopyLocked), otherwise it resolves the write to CANCELLED with the progress made (0
// for an undriven pending write). The event is consumed INLINE and its packed payload returned. A CANCELLED
// write leaves the end IDLE (open) — only DROPPED is DONE. Built as its own op (0x12), not folded into
// cancel-read's shared cancel_copy: the guest binds both, and each refuses/permits by name.
//
// `elem` is the element the built-in names, which must be the end's (def:cancel_copy, ADR 0124).
//
// NEUTER (#1282): trap on `e.resolved` again, and TestACancelTakesACompletedCopysEvent's cancel-write-after-copy,
// cancel-write-after-copy-reader-dropped, poll-after-cancel-write and write-after-cancel-write rows trap "no write
// in flight".
func streamCancelWrite(h *asyncHandles, elem *elemType) interp.CanonFunc {
	return streamCancelWriteForm(h, elem, true)
}

// streamCancelWriteForm is streamCancelWrite in the form `async` names (#1364 item 3). The sync form traps on a writer
// joined to a set (grave #1301), after the state check, in def:cancel_copy's order; syncCancelGuard, which checked the
// join first, is gone.
func streamCancelWriteForm(h *asyncHandles, elem *elemType, async bool) interp.CanonFunc {
	return func(_ *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) < 1 {
			return nil, fmt.Errorf("component: stream.cancel-write: got %d args, want (i)", len(args))
		}
		i := uint32(args[0].Bits)
		h.mu.Lock()
		defer h.mu.Unlock()
		// def:cancel_copy:"trap_if(not isinstance(end, EndT))" (#1282).
		//
		// NEUTER: return a Go error, and TestAWrongKindHandleTraps's stream-cancel-write-readable row fails.
		e, ok := handleAt[*writableStreamEnd](h, i)
		if !ok {
			return nil, wrongKindTrap("stream.cancel-write", i, "a writable stream end", "def:cancel_copy")
		}
		if err := checkStreamEndType("stream.cancel-write", i, e.elem, elem); err != nil {
			return nil, err
		}
		// The end is COPYING from the write until its event is taken, so a write whose copy completed is still
		// cancellable (#1282): def:cancel_copy:"trap_if(end.state != End.State.COPYING)". This trapped "no write in
		// flight" on `e.resolved`.
		if !e.hasWrite {
			return nil, &interp.Trap{Reason: fmt.Sprintf("stream.cancel-write: end %d has no write in flight (COPYING)", i)}
		}
		// A sync write waiting on the end is waiting for the event this cancel would take (ADR 0189), as a future's is.
		//
		// NEUTER, run: drop this check, and TestASyncStreamCopyWaitsAsThePinDoes' sync-write-cancelled-by-thread row traps
		// at run's sync tail instead of in T: T's cancel took the write's event, so run's wait had nothing to wake it.
		if err := syncWaiterTrap("stream.cancel-write", i, &e.sync); err != nil {
			return nil, err
		}
		// NEUTER, run: drop this check, and TestASyncCancelOfAJoinedEndTraps' write-joined-sync row returns 2 where the
		// oracle traps; TestFutureAndStreamChecksMatchThePin's stream-cancel-write-idle-joined rows pass either way.
		if err := syncCancelOfJoinedEnd("stream.cancel-write", i, async, e.set); err != nil {
			return nil, err
		}
		if e.resolved {
			takeCancelledCopyLocked(&e.result, e.readerDropped)
		} else {
			e.completeWriteLocked(e.progress, copyCancelled) // progress is 0 for an undriven pending write
		}
		e.hasWrite = false               // the pending write is cancelled, not outstanding
		ev, ok := e.pendingEventLocked() // consume inline -> IDLE (CANCELLED), or DONE (DROPPED)
		if !ok {
			return nil, &interp.Trap{Reason: fmt.Sprintf("stream.cancel-write: end %d had no deliverable event after cancel", i)}
		}
		return []interp.Value{interp.I32(int32(ev.p2))}, nil
	}
}

// streamDropReadable implements `canon stream.drop-readable` (0x13, definitions.py:canon_stream_drop_readable). Per CopyEnd.drop
// (def:drop:"trap_if(end.copying_or_cancelling())"): TRAP if the end is mid-copy (COPYING) — an end with an in-flight or armed-but-unconsumed
// copy cannot be dropped — then drop the shared stream and remove the handle. Dropping notifies a pending
// write on the paired writable end with DROPPED (SharedStreamImpl.drop, def:End.drop): a dropped reader wakes
// a waiting writer with DROPPED rather than orphaning it. The COPYING guard is the end-state audit — a
// readable end stays COPYING from the read until its event is consumed, so a drop before the host consumer
// takes the STREAM_READ event traps rather than silently discarding a completed copy.
//
// `elem` is the element the built-in names, which must be the end's (def:drop, ADR 0124).
func streamDropReadable(h *asyncHandles, elem *elemType) interp.CanonFunc {
	return func(_ *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) < 1 {
			return nil, fmt.Errorf("component: stream.drop-readable: got %d args, want (i)", len(args))
		}
		i := uint32(args[0].Bits)
		h.mu.Lock()
		defer h.mu.Unlock()
		// def:drop:"trap_if(not isinstance(end, EndT))" (#1282).
		//
		// NEUTER: return a Go error, and TestAWrongKindHandleTraps's stream-drop-readable-writable row fails.
		e, ok := handleAt[*readableStreamEnd](h, i)
		if !ok {
			return nil, wrongKindTrap("stream.drop-readable", i, "a readable stream end", "def:drop")
		}
		if err := checkStreamEndType("stream.drop-readable", i, e.elem, elem); err != nil {
			return nil, err
		}
		if e.state == copyStateCopying {
			return nil, &interp.Trap{Reason: fmt.Sprintf("stream.drop-readable: end %d is mid-copy (COPYING); consume its event before dropping", i)}
		}
		dropReadableStreamLocked(e)
		h.removeLocked(i)
		return nil, nil
	}
}

// dropReadableStreamLocked is def:End.drop for a readable stream end, once its drop is lawful: its writer is told, both
// ends are unlinked, and it leaves its waitable set. `stream.drop-readable` calls it, and so does a host call that
// lifted the end and cannot hold it (ADR 0193). It does not remove the end from a table. The caller holds
// asyncHandles.mu.
func dropReadableStreamLocked(e *readableStreamEnd) {
	// **The writer is notified unless it is DONE or already has an event, whether or not a write is pending**
	// (def:End.drop:"if self.other.state != End.State.DONE and not self.other.has_pending_event():"), as
	// dropWriterLocked notifies an IDLE reader and dropReaderOfWriterLocked a future's writer. This notified only a
	// pending write, so an IDLE writer joined to a set never took its STREAM_WRITE DROPPED: the lane's
	// async/idle-drop.wast:556, whose writer is in another instance once its reader can move there (ADR 0187). A
	// host producer is told below instead, since it is in no table.
	//
	// **An IDLE writer stays IDLE until it takes the event** (def:StreamEnd.notify.stream_event sets DONE at the
	// take), so its next `stream.write` is lawful and takes the DROPPED inline (def:End.copy:"assert(
	// self.has_pending_event())"), as the write's readerDropped arm does. A pending write is completed as before.
	//
	// NEUTER, run: notify only a pending write again, and async/idle-drop.wast:556 traps `unreachable` at its
	// writer's poll. Make the IDLE writer DONE at the notice (completeWriteLocked), and
	// TestAWritersDropUnlinksItsReader's write after the reader's drop traps "not IDLE".
	if w := e.conn; w != nil && w.producer == nil && !w.done && !w.hasPendingEventLocked() {
		w.delivered = false // a new event: an IDLE writer may still carry its last write's taken one
		if w.hasWrite {
			w.completeWriteLocked(0, copyDropped)
		} else {
			w.armIdleDroppedLocked()
		}
	}
	// **The drop unlinks both ends** (def:End.drop:"self.other.other = None", ADR 0122), so the writer's next
	// write completes DROPPED inline rather than parking for a reader that is gone. A host producer learns
	// here that its reader is gone: it stops, and its future resolves `ok`, as `wasi:cli/stdin` states.
	//
	// NEUTER: drop the producer's notice, and TestAGuestDropOfTheProducedStreamResolvesTheFutureOK's future
	// never resolves.
	if w := e.conn; w != nil {
		if w.producer != nil {
			w.producer.readerDroppedLocked()
		}
		w.readerDropped, w.conn, e.conn = true, nil, nil
	}
	// A dropped end leaves its waitable set, as def:Waitable.drop does (grave #1296).
	//
	// NEUTER: drop this line, and TestADroppedWaitableLeavesItsSet's readable-stream row traps at the set's drop.
	joinWaitableLocked(e, nil)
}

// takeCancelledCopyLocked is the result a cancel takes from a copy that completed before it, whose event was not
// yet taken (#1282). The pin's cancel moves the end to CANCELLING_COPY and, finding an event already pending,
// notifies nothing (def:End.cancel:"if (not self.has_pending_event()"); the event's result is computed when it is
// taken, and from CANCELLING_COPY that is CANCELLED, with the progress the copy made
// (def:StreamEnd.notify.stream_event:"result = CopyResult.CANCELLED"). The one exception is checked first there:
// an end whose other end has gone takes DROPPED (def:StreamEnd.notify.stream_event:"if self.other is None:"),
// which the end's pendingEventLocked computes from `otherDropped`, so a COMPLETED is left for it. A result that
// is already DROPPED stays DROPPED. wasmtime 49.0.3 agrees: stream-cancel-pending.reading.
//
// NEUTER: leave the result COMPLETED, and TestACancelTakesACompletedCopysEvent's cancel-write-after-copy and
// cancel-read-after-copy read 32 (COMPLETED, progress 2) where the oracle reads 34 (CANCELLED, progress 2); its
// two dropped rows still pass.
func takeCancelledCopyLocked(r *copyResult, otherDropped bool) {
	if *r == copyCompleted && !otherDropped {
		*r = copyCancelled
	}
}

// streamCancelRead implements `canon stream.cancel-read` (0x11, definitions.py:canon_stream_cancel_read → cancel_copy). It
// cancels a pending read: the end must be mid-copy (COPYING) or it traps; if the copy already completed (an
// event is armed), the cancel takes that event as CANCELLED with the copy's progress (takeCancelledCopyLocked,
// #1282), where it took it as COMPLETED; otherwise it resolves the read to
// CANCELLED with whatever progress was made (0 for an undriven pending read). Either way the event is
// consumed INLINE and its packed payload returned — not BLOCKED. A CANCELLED read leaves the end IDLE (open,
// reusable); only DROPPED is DONE. This is the FIRST running production of CANCELLED: it has been pinned in
// the codec since the future oracle (#752) but only ever injected synthetically (future.cancel-read is
// refused); the test asserts this running path delivers the SAME encoding the fixture asserted.
//
// `elem` is the element the built-in names, which must be the end's (def:cancel_copy, ADR 0124).
func streamCancelRead(h *asyncHandles, elem *elemType) interp.CanonFunc {
	return streamCancelReadForm(h, elem, true)
}

// streamCancelReadForm is streamCancelRead in the form `async` names (#1364 item 3), streamCancelWriteForm's twin.
func streamCancelReadForm(h *asyncHandles, elem *elemType, async bool) interp.CanonFunc {
	return func(_ *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) < 1 {
			return nil, fmt.Errorf("component: stream.cancel-read: got %d args, want (i)", len(args))
		}
		i := uint32(args[0].Bits)
		h.mu.Lock()
		defer h.mu.Unlock()
		// def:cancel_copy:"trap_if(not isinstance(end, EndT))" (#1282).
		//
		// NEUTER: return a Go error, and TestAWrongKindHandleTraps's stream-cancel-read-writable row fails.
		e, ok := handleAt[*readableStreamEnd](h, i)
		if !ok {
			return nil, wrongKindTrap("stream.cancel-read", i, "a readable stream end", "def:cancel_copy")
		}
		if err := checkStreamEndType("stream.cancel-read", i, e.elem, elem); err != nil {
			return nil, err
		}
		if e.state != copyStateCopying {
			return nil, &interp.Trap{Reason: fmt.Sprintf("stream.cancel-read: end %d has no copy in flight (state %s)", i, e.state.name())}
		}
		// A sync read waiting on the end is waiting for the event this cancel would take (ADR 0189), as a future's is.
		//
		// NEUTER, run: drop this check, and TestASyncStreamCopyWaitsAsThePinDoes' sync-read-cancelled-by-thread row traps
		// at run's sync tail instead of in T: T's cancel took the read's event, so run's wait had nothing to wake it.
		if err := syncWaiterTrap("stream.cancel-read", i, &e.sync); err != nil {
			return nil, err
		}
		// NEUTER, run: drop this check, and TestASyncCancelOfAJoinedEndTraps' read-joined-sync row returns 2 where the
		// oracle traps; TestFutureAndStreamChecksMatchThePin's stream-cancel-read-idle-joined rows pass either way.
		if err := syncCancelOfJoinedEnd("stream.cancel-read", i, async, e.set); err != nil {
			return nil, err
		}
		// **A read the host is serving cannot be cancelled into** (ADR 0134): its entries are being lowered, with no lock
		// held, by the reader's own call, and the pin traps a cancel of an end a read is waiting in,
		// def:cancel_copy:"trap_if(end.has_sync_waiter)". Only a second agent of a shared-memory instance can reach it:
		// otherwise the reader holds the run slot for the call, and its realloc may not leave.
		//
		// NEUTER, run: drop this check, and TestADirectoryReadIsLoweredWithNoEngineLockHeld's cancel from inside the
		// realloc returns CANCELLED with the read still being lowered. That leaves the end IDLE, so its drop then
		// succeeds and removes the handle, and the guest's wait for the read it made traps, in both gate states:
		// "waitable.join: handle 1 is not a waitable".
		if w := e.conn; w != nil && w.producer != nil && w.producer.serving {
			return nil, &interp.Trap{Reason: fmt.Sprintf("stream.cancel-read: end %d's read is being served by the "+
				"host on the reader's own call, and cannot be cancelled into (ADR 0134; the pin's cancel_copy: "+
				"trap_if(end.has_sync_waiter))", i)}
		}
		if e.resolved {
			takeCancelledCopyLocked(&e.result, e.writerDropped)
		} else {
			e.armLocked(e.progress, copyCancelled) // progress is 0 for an undriven pending read
			e.hasRead = false                      // the pending read is cancelled, not outstanding
		}
		ev, ok := e.pendingEventLocked() // consume inline -> IDLE (CANCELLED) or DONE (a prior DROPPED)
		if !ok {
			return nil, &interp.Trap{Reason: fmt.Sprintf("stream.cancel-read: end %d had no deliverable event after cancel", i)}
		}
		return []interp.Value{interp.I32(int32(ev.p2))}, nil
	}
}

// streamDropWritable implements `canon stream.drop-writable` (0x14, definitions.py:canon_stream_drop_writable). Same guard as the
// readable drop (a stream end drops from IDLE or DONE, traps mid-copy) — NOT the writable FUTURE end's rule,
// which traps unless DONE (def:drop:"trap_if(isinstance(end, WritableFutureEnd) and end.state !="); a writable stream end may be dropped while IDLE. A write is the
// writable end's COPYING from the write until its event is taken (`hasWrite`). Dropping unlinks the paired readable end and notifies it
// with DROPPED (dropWriterLocked) — the anti-hang guarantee in the other direction.
//
// `elem` is the element the built-in names, which must be the end's (def:drop, ADR 0124).
func streamDropWritable(h *asyncHandles, elem *elemType) interp.CanonFunc {
	return func(_ *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) < 1 {
			return nil, fmt.Errorf("component: stream.drop-writable: got %d args, want (i)", len(args))
		}
		i := uint32(args[0].Bits)
		h.mu.Lock()
		defer h.mu.Unlock()
		// def:drop:"trap_if(not isinstance(end, EndT))" (#1282).
		//
		// NEUTER: return a Go error, and TestAWrongKindHandleTraps's stream-drop-writable-readable row fails.
		e, ok := handleAt[*writableStreamEnd](h, i)
		if !ok {
			return nil, wrongKindTrap("stream.drop-writable", i, "a writable stream end", "def:drop")
		}
		if err := checkStreamEndType("stream.drop-writable", i, e.elem, elem); err != nil {
			return nil, err
		}
		// **A write is COPYING until its event is taken, not until it resolves** (def:drop:"trap_if(
		// end.copying_or_cancelling())", and def:StreamEnd.notify.stream_event sets IDLE only at the take, as
		// pendingEventLocked clears `hasWrite`). This trapped only an unresolved write, so a writer whose parked write a
		// reader had partly copied dropped cleanly with its event untaken: the lane's async/drop-stream.wast:160, whose
		// reader is in another instance once its end can move there (ADR 0187), and the same order within one instance.
		//
		// NEUTER, run: trap on `e.hasWrite && !e.resolved` again, and async/drop-stream.wast:160 returns where it asserts
		// a trap, as does TestADropOfAPartlyCopiedWriteTraps.
		if e.hasWrite {
			return nil, &interp.Trap{Reason: fmt.Sprintf("stream.drop-writable: end %d is mid-copy (COPYING); take its write's event before dropping", i)}
		}
		dropWriterLocked(e)
		// A dropped end leaves its waitable set, as def:Waitable.drop does (grave #1296).
		//
		// NEUTER: drop this line, and TestADroppedWaitableLeavesItsSet's writable-stream row traps at the set's drop.
		joinWaitableLocked(e, nil)
		h.removeLocked(i)
		return nil, nil
	}
}

// dropWriterLocked is a writer's drop, the guest's (stream.drop-writable) or a host producer's at the end of its
// source: the reference's `End.drop` (def:End.drop) seen from the writable end. Caller holds asyncHandles.mu.
//
//   - **The reader is unlinked** (def:End.drop:"self.other.other = None", #1264). The writer's drop left `conn`
//     set, so a read after it parked on a writer that was gone, and an untaken COMPLETED was taken as
//     COMPLETED (readableStreamEnd.pendingEventLocked now computes DROPPED at the take).
//   - **The reader is notified with progress 0 unless it is DONE or already has an event pending**
//     (def:End.drop:"if self.other.state != End.State.DONE and not self.other.has_pending_event():"). That is
//     an IDLE reader too, whose next `stream.read` then takes the DROPPED inline. Only a reader with a read
//     pending was notified.
//
// NEUTER: leave `conn` set and notify only a pending read, as before, and TestAWritersDropUnlinksItsReader's
// untaken COMPLETED is taken as COMPLETED, its read after the drop parks BLOCKED, and its write-via-stream after
// the drop never resolves its future. TestP3CatMatchesWasmtime passes under it: p3cat's stream finishes with a read
// pending, which the old notify reached.
func dropWriterLocked(e *writableStreamEnd) {
	r := e.conn
	if r == nil {
		return
	}
	r.conn, e.conn, r.writerDropped = nil, nil, true
	if r.state != copyStateDone && !r.hasPendingEventLocked() {
		// An IDLE reader may still carry its last copy's taken event (`delivered`), which a read clears as it
		// starts. The notify is a new event, so it clears it here.
		r.delivered = false
		r.armLocked(0, copyDropped) // DROPPED, progress 0, -> DONE on consume
	}
}

// streamNew implements `canon stream.new` (0x0e, definitions.py:canon_stream_new): mint a readable and a writable end
// over ONE shared stream, connect them (the `conn` back-pointers), and return the packed handle
// `ri | (wi << 32)` as an i64. The two ends are added in that order (ri before wi), so ri is the lower index
// — matching the oracle (fixtures.json stream_new: ri=1, wi=2, both IDLE). This is the guest→host inversion:
// the guest keeps wi (stream.write) and hands ri to the host, whose read drives the guest's write to done.
//
// **Both ends carry the element stream.new names** (ADR 0124), as the pin's `new_stream(stream_t.t, owner = inst)`
// gives both its `t`: every later built-in on either end is checked against it.
func streamNew(h *asyncHandles, elem *elemType) interp.CanonFunc {
	return func(_ *interp.CanonCaller, _ []interp.Value) ([]interp.Value, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		re := &readableStreamEnd{state: copyStateIdle, elem: elem}
		we := &writableStreamEnd{elem: elem}
		re.index = h.addLocked(re)
		we.index = h.addLocked(we)
		re.conn = we
		we.conn = re
		packed := uint64(uint32(re.index)) | uint64(uint32(we.index))<<32
		return []interp.Value{interp.I64(int64(packed))}, nil
	}
}

// bufferMaxLength is the reference's `Buffer.MAX_LENGTH` (def:Buffer:"MAX_LENGTH = 2**28 - 1"): a copy longer
// than this traps, and a progress always fits in the 28 bits above an event's 4-bit result.
const bufferMaxLength = 1<<28 - 1

// blockedResult is an async copy's BLOCKED return as its core value: 0xffffffff, which as a signed i32 is -1.
func blockedResult() []interp.Value {
	bits := uint32(asyncBlocked)
	return []interp.Value{interp.I32(int32(bits))}
}

// streamRead implements `canon stream.read` (0x0f, def:canon_stream_read) in its async form (ADR 0122), and
// streamReadForm in either (ADR 0189). It is `copy` (def:copy) with a writable guest buffer, so its arms are
// `End.copy`'s from the reader's side:
//
//   - **It traps unless the end is IDLE**, and on a buffer outside memory or longer than MAX_LENGTH, before any
//     state changes (def:copy:"trap_if(end.state != End.State.IDLE)", def:GuestBuffer).
//   - **The writer has gone** (`writerDropped`): its drop left this end's DROPPED pending, and the read takes it
//     inline (def:End.copy:"assert(self.has_pending_event())").
//   - **A host producer's writer** serves the read from its buffer, or parks it and reads its source on demand
//     (streamProducer.readLocked).
//   - **A guest's parked write of 0** is completed with progress 0 and the read parks; **a read of 0 at a
//     parked write** completes itself with 0 and leaves the write parked; **a read at a parked write** copies
//     `min` of the two inline and completes both; **no write parked**: the read parks, BLOCKED.
//
// The read's caller is bound to the memory its canonopts name (the decoder keeps them), and the copy into the
// reader writes through it, now or when the write that arrives second drives the copy.
//
// NEUTER: refuse 0x0f again (isBuiltAsyncBuiltin), and TestP3CatMatchesWasmtime is refused at instantiate.
//
// **`elem` is the element the built-in names** (ADR 0124): it must be the end's, and the buffer is `n` elements of
// it, so its range is `n * size` bytes and its pointer must be aligned to the element (def:GuestBuffer). The range
// was `n` bytes and the alignment unchecked, while a read of any element but a byte was refused (ADR 0123).
func streamRead(h *asyncHandles, elem *elemType) interp.CanonFunc {
	return streamReadForm(h, elem, true)
}

// streamReadForm is streamRead in the form `async` names (ADR 0189), streamWriteForm's twin. A sync read that parks
// waits for its own event (awaitSyncCopy), a sync read of a joined end traps, and a sync read that parks with its event
// already armed takes it, as def:copy does. ADR 0122 refused the sync form at instantiate, the second waiting path no
// guest then emitted.
//
// NEUTER, run: bind every read as the async form, and each of TestASyncStreamCopyWaitsAsThePinDoes' sync-read rows that
// does not complete inline (8 subtests: the joined, no-writer, own-thread, control, cancelled-by-thread and
// joined-by-thread rows) reads 4294967295, BLOCKED, where wasmtime 49.0.3 reads a payload, a hang or a trap.
func streamReadForm(h *asyncHandles, elem *elemType, async bool) interp.CanonFunc {
	return func(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) < 3 {
			return nil, fmt.Errorf("component: stream.read: got %d args, want (i, ptr, n)", len(args))
		}
		i, ptr, n := uint32(args[0].Bits), uint32(args[1].Bits), uint32(args[2].Bits)
		ret, e, wake, serve, err := streamReadLocked(h, elem, async, c, i, ptr, n)
		// **A directory's read is served by this call, with the lock released for its guest code** (ADR 0134): its
		// entries carry a string, lowered through this reader's realloc on this goroutine, so the lowering runs after
		// streamReadLocked's unlock and takes the lock again only to arm the copy.
		if serve != nil {
			ret, wake, err = serve()
		}
		if err != nil {
			return nil, err
		}
		if wake != nil {
			return h.awaitSyncCopy(c, "stream.read", i, e, &e.sync, wake)
		}
		return ret, nil
	}
}

// readServe is a directory read's guest-code half (serveDirRead), run with no lock held: the read's result, or a sync
// read's wake.
type readServe = func() ([]interp.Value, chan struct{}, error)

// streamReadLocked is stream.read under asyncHandles.mu. It returns the read's result; or, for a sync read that parked
// with no event, its end and the wake its event will close (parkedLocked); or a directory's serve, for the caller to
// run with the lock released.
func streamReadLocked(h *asyncHandles, elem *elemType, async bool, c *interp.CanonCaller, i, ptr, n uint32) (
	res []interp.Value, end *readableStreamEnd, wake chan struct{}, serve readServe, err error,
) {
	h.mu.Lock()
	defer h.mu.Unlock()
	// def:copy:"trap_if(not isinstance(end, EndT))" (#1282).
	//
	// NEUTER: return a Go error, and TestAWrongKindHandleTraps's stream-read-writable row fails.
	e, ok := handleAt[*readableStreamEnd](h, i)
	if !ok {
		return nil, nil, nil, nil, wrongKindTrap("stream.read", i, "a readable stream end", "def:copy")
	}
	if err := checkStreamEndType("stream.read", i, e.elem, elem); err != nil {
		return nil, nil, nil, nil, err
	}
	if e.state != copyStateIdle {
		return nil, nil, nil, nil, &interp.Trap{Reason: fmt.Sprintf("stream.read: end %d is not IDLE (state %s)", i, e.state.name())}
	}
	// def:copy:"trap_if(end.in_waitable_set() and not opts.async_)", after the state and before the buffer (ADR 0189).
	//
	// NEUTER, run: drop this check, and TestASyncStreamCopyWaitsAsThePinDoes' sync-read-joined row does not return
	// within its bound where wasmtime 49.0.3 traps.
	if err := syncCopyOfJoinedEnd("stream.read", i, async, e.set); err != nil {
		return nil, nil, nil, nil, err
	}
	if err := checkGuestBuffer(c, "stream.read", elem, ptr, n); err != nil {
		return nil, nil, nil, nil, err
	}
	taken := func() []interp.Value {
		ev, _ := e.pendingEventLocked()
		return []interp.Value{interp.I32(int32(ev.p2))}
	}
	if e.writerDropped {
		e.state = copyStateCopying
		if !e.hasPendingEventLocked() { // unreachable: a writer's drop notifies every reader not DONE
			e.delivered = false
			e.armLocked(0, copyDropped)
		}
		return taken(), e, nil, nil, nil
	}
	// From IDLE, so the last copy's state is cleared, as streamWrite clears the writable end's (ADR 0120).
	e.resolved, e.delivered, e.progress, e.result, e.hasRead = false, false, 0, copyCompleted, false
	e.dstPtr, e.readN, e.caller, e.state = ptr, n, c, copyStateCopying
	w := e.conn
	if w != nil && w.producer != nil && w.producer.dir != nil {
		out, sv := w.producer.dirReadLocked(e, async)
		if sv == nil {
			return out, e, nil, nil, nil
		}
		return nil, e, nil, sv, nil
	}
	// A host producer's read parks BLOCKED, with its event armed already where its source has ended, which the sync
	// form takes (parkedLocked).
	if w != nil && w.producer != nil {
		ret, rerr := w.producer.readLocked(e)
		if rerr != nil || ret[0].Bits != asyncBlocked {
			return ret, e, nil, nil, rerr
		}
		res, wake = e.parkedLocked(async)
		return res, e, wake, nil, nil
	}
	// A parked write whose buffer is still attached, a partly drained one included (bufferAttachedLocked, #1702).
	if w != nil && w.bufferAttachedLocked() {
		// The second arriver's same-instance rule comes first (sameInstanceCopyTrap, #1697).
		if err := sameInstanceCopyTrap(e, w); err != nil {
			return nil, nil, nil, nil, err
		}
		// The two zero-length arms, def:End.copy:"elif buffer.remain() > 0 or (is_read and
		// self.other.buffer.remain() == 0):" and def:End.copy:"self.notify(progress = 0)", in that order.
		//
		// NEUTER: drop the first, and TestAGuestStreamReadFollowsEndCopysArms's read at a parked write of 0
		// completes; drop the second, and its read of 0 completes the parked write too.
		switch {
		case w.n == 0:
			w.completeWriteLocked(0, copyCompleted)
			e.hasRead = true
			res, wake = e.parkedLocked(async)
			return res, e, wake, nil, nil
		case n == 0:
			e.armLocked(0, copyCompleted)
			return taken(), e, nil, nil, nil
		}
		drained := w.drainedLocked()
		progress, derr := driveStreamCopyLocked(e, w)
		if derr != nil {
			return nil, nil, nil, nil, derr
		}
		// The writer's event carries every element read from its buffer, and replaces an untaken one a copy
		// before this left (def:End.copy:"self.other.notify(self.other.buffer.progress)", #1702).
		w.completeWriteLocked(drained+progress, copyCompleted)
		e.armLocked(progress, copyCompleted)
		return taken(), e, nil, nil, nil
	}
	e.hasRead = true
	res, wake = e.parkedLocked(async)
	return res, e, wake, nil, nil
}
