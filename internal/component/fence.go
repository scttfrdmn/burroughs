// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import "github.com/scttfrdmn/burroughs/internal/interp"

// The cross-component fence (ADR 0095's amendment, F1).
//
// The reference has one runner. A callee past its first suspension is resumed only by `Store.tick`, at nesting
// depth zero, so it never runs while its caller's instance executes, and its caller never resumes while it is
// mid-segment. Burroughs runs a cross-component callee on its own goroutine, so that has to be built: #1020's
// mechanisms (a) and (b) are the outcomes its absence allowed.
//
// The fence is per CALLER instance, and it has two sides:
//   - **writers** are the instance's own guest execution: every take of its run slot, from the take to the
//     free. A writer waits until no callee segment is in flight, so a caller's resumption waits for its
//     callees' segments (the symmetric half, without which (b) recurs);
//   - **readers** are its callees' segments past their first suspension. A reader waits until no writer
//     holds or awaits the slot, and segments run in parallel with one another.
//
// **The fence is taken before the run slot**, on both sides, so a writer waiting on it holds no slot a
// reader needs. A reader's own result store and its calls back into the caller's instance run on the
// segment's chain, and a writer whose chain is an in-flight segment's is admitted (the re-entry rule): in
// the reference that is the same thread.
//
// **A free instance's spawned agents are not writers** (#1336, ADR 0130's §5, row 10), though they are its guest
// execution. The fence orders the reference's single runner against a callee's segment, and an agent runs in
// parallel with the runner by construction. Counted as a writer for its life, an agent would hold every callee's
// segment for that life. What a segment writes into this instance's memory is its result stores, which a free
// instance orders by their events under `asyncHandles.mu`, not by the slot.
//
// All of it is under `asyncHandles.mu`, and `wake` is closed and replaced on every change that could
// admit someone, the waitable set's `wake` idiom.
type fence struct {
	segs    int               // in-flight callee segments whose caller is this instance
	chains  map[*runChain]int // their chains, for the re-entry rule
	writers int               // slot takes in flight: held, or awaiting the fence to take it
	wake    chan struct{}     // closed on every change that could admit a waiter
	kicks   []*asyncHandles   // callee instances whose scheduler skipped a Thread on this fence
	// waiting counts the readers blocked in fenceReaderEnter, and admitted counts every reader admission, so a
	// yield can give a waiting reader its turn (#1872, `giveReaderTurn`).
	waiting  int
	admitted uint64
}

// fenceWakeLocked is the channel to wait on for the next change. The caller holds h.mu.
func (h *asyncHandles) fenceWakeLocked() chan struct{} {
	if h.fence.wake == nil {
		h.fence.wake = make(chan struct{})
	}
	return h.fence.wake
}

// fenceSignalLocked wakes every waiter. The caller holds h.mu.
func (h *asyncHandles) fenceSignalLocked() {
	if h.fence.wake != nil {
		close(h.fence.wake)
		h.fence.wake = nil
	}
}

// writerAdmittedLocked reports whether a writer on chain ch may take the slot now: no segment is in flight,
// or ch is one of theirs. The caller holds h.mu.
func (h *asyncHandles) writerAdmittedLocked(ch *runChain) bool {
	return h.fence.segs == 0 || (ch != nil && h.fence.chains[ch] > 0)
}

// fenceWriterEnter waits until a writer on chain ch is admitted, then counts it. False, and nothing counted,
// when abort, stop or engine fires first: the caller's own abort, the instance's stop and the waiting agent's
// engine, which takeRunSlot passes (ADR 0139). A nil channel never fires.
func (h *asyncHandles) fenceWriterEnter(ch *runChain, abort, stop, engine <-chan struct{}) bool {
	for {
		h.mu.Lock()
		if h.writerAdmittedLocked(ch) {
			h.fence.writers++
			h.mu.Unlock()
			return true
		}
		w := h.fenceWakeLocked()
		h.mu.Unlock()
		// Waited on with no lock held (§4 B-MM-3): each pass locks, checks and unlocks before any channel
		// operation.
		select {
		case <-w:
		case <-abort:
			return false
		case <-stop:
			return false
		case <-engine:
			return false
		}
	}
}

// fenceWriterTry counts a writer on chain ch if it is admitted now. When it is not, it returns the channel
// to wait on for the next change, for a caller that waits inside a `select`.
func (h *asyncHandles) fenceWriterTry(ch *runChain) (admitted bool, wake <-chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.writerAdmittedLocked(ch) {
		return false, h.fenceWakeLocked()
	}
	h.fence.writers++
	return true, nil
}

// fenceWriterHold counts a writer that takes no slot: a canceller's hand-back window (subtaskCancel), where the
// reference runs the cancelled callee inside the canceller's own call (def:Task.request_cancellation resumes it
// synchronously), so no other callee segment of this instance runs until control comes back. The callee in the window
// is exempt (inHandBackLocked), and a writer waits only on segments, so nothing the window runs waits on this count.
// fenceWriterLeave uncounts it.
func (h *asyncHandles) fenceWriterHold() {
	h.mu.Lock()
	h.fence.writers++
	h.mu.Unlock()
}

// fenceWriterLeave uncounts one writer. The last one out wakes waiting readers and kicks every callee
// scheduler that skipped a Thread on this fence.
func (h *asyncHandles) fenceWriterLeave() {
	h.mu.Lock()
	h.fence.writers--
	var kicks []*asyncHandles
	if h.fence.writers == 0 {
		h.fenceSignalLocked()
		kicks, h.fence.kicks = h.fence.kicks, nil
	}
	h.mu.Unlock()
	for _, k := range kicks {
		k.kick()
	}
}

// fenceReaderEnter waits until no writer is in flight, then counts a segment on chain ch and reports true.
//
// **It gives up, counting nothing, when `exempt` turns true** while it waits: the task has entered upstream
// #726's hand-back window, where its caller's `subtask.cancel` waits for it inside the caller's own call.
// An async canceller waits there holding its slot, so a reader still waiting would wait for its own caller.
// Arming the transfer signals this fence (`liftAsAsyncImpl`'s cancel), so the check below sees it. `exempt`
// runs with this lock released, because it takes the task's own instance's lock.
//
// **A reader that waits is counted while it waits** (#1872), so a yield of this instance can wait for it to be admitted
// (`giveReaderTurn`). Leaving uncounted, by admission or exemption, wakes that yield.
func (h *asyncHandles) fenceReaderEnter(ch *runChain, exempt func() bool) bool {
	counted := false
	for {
		h.mu.Lock()
		if h.fence.writers == 0 {
			if counted {
				h.fence.waiting--
			}
			h.readerCountLocked(ch)
			h.mu.Unlock()
			return true
		}
		if !counted {
			h.fence.waiting++
			counted = true
		}
		w := h.fenceWakeLocked()
		h.mu.Unlock()
		if exempt != nil && exempt() {
			h.mu.Lock()
			h.fence.waiting--
			h.fenceSignalLocked()
			h.mu.Unlock()
			return false
		}
		<-w
	}
}

// giveReaderTurn is a yield's turn for a callee's segment that waits on this instance's fence (#1872): it waits, with
// this instance's slot given up and its writer gone, until a reader has been admitted since `admitted` was read, or no
// reader waits any more. The yield's re-take then waits for that segment to end, as every writer does.
//
// In the reference the yield is `wait_until(lambda: True)`, which blocks so `Store.tick` can choose among the ready
// Threads, and the callee's segment is one of them. Without this the yield's release woke the reader and its re-take
// counted a writer again before the reader ran, so on one P the reader never ran: the undelivered row of
// TestAnAsyncCallsLendEndsWhereItsResolutionIsDelivered spent 2^22 yields with its callee's callback not run, in 11 of
// 30 runs at `-test.cpu 1`. #1758's turns (`giveTurns`) reach a callee's scheduler, which registers a kick when the fence
// refuses it, and a callback task's YIELD-arm re-entry has none.
//
// Close, a trap in this Thread's task, and the store's lock end it, as they end every wait.
func (h *asyncHandles) giveReaderTurn(c *interp.CanonCaller, admitted uint64, abort <-chan struct{}) error {
	for {
		h.mu.Lock()
		given := h.fence.admitted != admitted || h.fence.waiting == 0
		w := h.fenceWakeLocked()
		h.mu.Unlock()
		if given {
			return nil
		}
		select {
		case <-w:
		case <-c.Context().Done():
			return c.Context().Err()
		case <-abort:
			return nil // `suspending` returns the abort's error
		case <-h.lock.wait():
			return h.lock.locked()
		}
	}
}

// fenceSignal wakes every waiter on this fence: a reader that should re-check its exemption.
func (h *asyncHandles) fenceSignal() {
	h.mu.Lock()
	h.fenceSignalLocked()
	h.mu.Unlock()
}

// fenceReaderTry counts a segment on chain ch if no writer is in flight. When one is, it registers `kick`
// to be kicked when the last writer leaves: a scheduler, which must not wait here while it holds its own
// instance's slot.
func (h *asyncHandles) fenceReaderTry(ch *runChain, kick *asyncHandles) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.fence.writers > 0 {
		h.fence.kicks = append(h.fence.kicks, kick)
		return false
	}
	h.readerCountLocked(ch)
	return true
}

// fenceReaderWithin counts a segment on chain ch if ch holds this instance's run slot, whatever writers are in flight:
// the reader of a Thread a switch on ch names, which runs inside this instance's call (ADR 0185's point 3). The holder
// is a writer on ch, and a writer on a segment's chain is admitted (the re-entry rule), so its stores land.
func (h *asyncHandles) fenceReaderWithin(ch *runChain) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if ch == nil || h.runChain != ch {
		return false
	}
	h.readerCountLocked(ch)
	return true
}

// readerCountLocked counts an admitted segment, and wakes the fence's waiters so a yield that gives a reader its turn
// (`giveReaderTurn`) sees the admission. For every other waiter that wake is spurious, and it re-checks and waits again.
func (h *asyncHandles) readerCountLocked(ch *runChain) {
	h.fence.admitted++
	h.fenceSignalLocked()
	h.fence.segs++
	if h.fence.chains == nil {
		h.fence.chains = make(map[*runChain]int)
	}
	h.fence.chains[ch]++
}

// fenceReaderLeave uncounts a segment on chain ch. The last one out wakes waiting writers.
func (h *asyncHandles) fenceReaderLeave(ch *runChain) {
	h.mu.Lock()
	h.fence.segs--
	h.fence.chains[ch]--
	if h.fence.chains[ch] <= 0 {
		delete(h.fence.chains, ch)
	}
	if h.fence.segs == 0 {
		h.fenceSignalLocked()
	}
	h.mu.Unlock()
}
