// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import "time"

// The three results `memory.atomic.wait` pushes, under the reference's own names (`eval.ml:449-457`).
//
// Named constants rather than literals because the numbers are not ordered by anything — 1 is the
// *cheapest* outcome and 2 is the one that took longest — so a bare `2` at a return site reads as an
// index and means an outcome.
const (
	waitWoken    int32 = 0 // "ok": a `notify` claimed this waiter
	waitNotEqual int32 = 1 // "not-equal": the cell did not hold `expected`, so nothing was queued
	waitTimedOut int32 = 2 // "timed-out": the interval elapsed with no claim
)

// waiter is one thread's place in a memory's wait queue — [ADR 0060]'s mechanism for §2 T-3.
//
// [ADR 0060]: ../../docs/decisions/0060-the-futex-queue-hangs-off-memory-keyed-by-effective-address-because-a-pointer-key-would-borrow-its-soundness-from-another-package.md
type waiter struct {
	// ch is the wake. **Buffered to one, and a send rather than a `close`.**
	//
	// Buffered because the notifier must not block: it sends after releasing `waitMu` (§4 B-MM-3,
	// see `notify`), and a rendezvous send would make the notifying guest's progress depend on the
	// waiting guest being scheduled — a wake that waits for its own wakee.
	//
	// A send rather than a `close` because `close` panics on a second delivery, so its safety would
	// rest on the detach-under-the-lock invariant being right, where a buffered send is merely
	// wrong-and-harmless if it ever is not. `Resume` closes, and the difference is worth stating
	// rather than looking like an inconsistency: a stop round has exactly one releaser by
	// construction, and here the number of potential notifiers is the number of guest threads.
	ch chan struct{}

	// claimed is set by the `notify` that detached this waiter, under `memory.waitMu`.
	//
	// **It exists to break the woken-versus-timed-out tie, and it must break it toward the notify.**
	// A waiter whose timer fires as a notifier detaches it has both outcomes available; if it
	// reported `waitTimedOut`, that `notify`'s return count would already have claimed a wake the
	// waiting guest was told did not happen — and the count is guest-visible. So the tie is resolved
	// by which side won `waitMu`, and a claimed waiter returns `waitWoken` even though its timer
	// fired.
	claimed bool
}

// wait is `memory.atomic.wait`'s suspending half: compare, enqueue, block, and report which of the
// three things happened. [ADR 0060] decision 1.
//
// # Why holding `waitMu` across the compare and the enqueue closes the futex miss
//
// The hazard: A loads the cell and finds `expected`; B stores a new value and notifies; A enqueues and
// blocks; A sleeps through a wake that was meant for it. The reference interpreter cannot have it,
// because a single-agent executor gets `check; suspend` atomically for free. This engine has to buy it.
//
// The argument, in the only two cases there are. B's store precedes B's `notify` in program order, and
// both accesses to the cell are sequentially consistent (0054), so there is a total order over them.
// Either A's load comes after B's store in that order — and then A sees the new value and returns
// `waitNotEqual`, having queued nothing — or it comes before, in which case B's acquisition of
// `waitMu` is after A's release of it: the alternative implies B's critical section precedes A's load,
// hence B's store precedes A's load, which is the case already excluded. So A is *already enqueued*
// when B detaches, and B wakes it. There is no third case and no window.
//
// **Which is why the compare lives in `enqueueIfEqual` and not here.** This function could load the
// cell, find it equal and then enqueue; it would read as the same code and would put the race back.
//
// # SP-2's ordering, which is why a `*thread` is a parameter
//
// Contract §3 **SP-2 is the authority for this site, and it carries both halves**: a thread blocked here
// *"count[s] as at a safepoint"* — SP-2 names `memory.atomic.wait` explicitly, alongside a host call —
// and a stop therefore completes without waking it, because nothing needs to wake a thread already at a
// safepoint. `enterBlocked`/`leaveBlocked` are that protocol — see `world`.
//
// **This used to cite SP-4 for the no-wake half, and SP-4's letter does not reach a futex wait.** SP-4
// says *"stopping the world with N threads parked in **host calls** completes without waking them"*; a
// thread parked here is not in a host call, so SP-4 is the host-call **analogue** of this guarantee
// rather than its authority. The citation resolved and the sentence it supported was about a population
// the clause does not name. Corrected on the #806 read-before-build, not by a sweep: nothing in the tree
// checks which population a resolving clause reference is being used for.
//
// **The clauses that do NOT apply here, stated because a reader arriving from the async tier will look
// for them.** H-4 and SP-5 (#737) name *guest-called canonical built-ins* — `waitable-set.wait`,
// `stream`/`future` reads and writes, `subtask.cancel` — a category SP-2 could not reach, which is why
// they had to be added. `memory.atomic.wait` is a core instruction covered by SP-2 since the original
// text, so SP-5's two-item enumeration of blocking excursions is the scope of *that append*, not an
// exhaustive list. Reading it as exhaustive manufactures a hole where the contract has none.
// The mark is taken **before** the compare, so a `Stop` racing this either observes it in the `blocked`
// term of its own predicate, or does not and is released by `enterBlocked`'s own park. What must not
// happen is the third thing: a `Stop` that sees neither the mark nor the park, which is
// `ErrStopDeadline` reported for a thread that is by definition not running.
//
// `leaveBlocked` is deferred, so it runs before `atomicWait` pushes the result — nothing at all happens
// between the wake and the safepoint check, which is the strongest reading of SP-2's *"cannot touch
// guest memory until it re-enters through a boundary that observes the stop"* and costs nothing to
// arrange in this order.
//
// # T-5.4's third case, and why it is a panic rather than a fourth result
//
// Contract §2 T-5.4 ends a suspended thread *"by trapping it out of the wait rather than by returning one
// of that instruction's defined results"*, and the third `select` arm below is that: `Instance.Close`
// cancels every thread's context (§5 H-3), this arm observes it, leaves the queue, and terminates. The
// three results are fixed by the proposal at *woken*, *not-equal* and *timed-out*, so a shutdown spelled
// as any of them would tell the guest one of those happened when none did — and `notify`'s return count
// is guest-visible, so *woken* in particular is a number another thread can already have read.
//
// **The termination is `thread.terminate`'s sentinel panic and not an error result** ([ADR 0071]), which
// keeps this signature at `int32` and needs no check at `atomicWait`. An error return would be observed
// by nothing: `Close` sets `exitReq` *and* `stopReq`, so the deferred safepoint below would panic the
// sentinel before the value reached its caller — an always-nil-in-effect error, which is the shape this
// project has `unparam` enabled for.
//
// **The deferred cleanup does not poll while a termination is unwinding — and the reason first written
// here was false.** It said that a poll on a thread carrying the sentinel *"panics during a panic — which
// Go reports as a double panic and which takes the process down."* Go does no such thing. A panic raised
// inside a deferred function while another is active *replaces* the active one and is recovered normally
// by any `recover` above it, so the bare `t.leaveBlocked()` this closure replaced would reach
// `parkAtSafepoint`, re-panic the same sentinel, and be recovered by the same frame with the same value.
// Measured by injection: with the bare form restored, every test in this package still passes. The
// `recover` form buys **nothing at all** for the sentinel, and the sentence claiming otherwise was
// arguing for the right line from a crash that does not happen.
//
// What it is for is the panic that is *not* the sentinel — [ADR 0070]'s subject, an embedder panic
// unwinding through a thread that is also inside a wait. The bare form polls that thread, and
// `parkAtSafepoint` does one of two things to it depending on which mark is set: with `exitReq` it
// terminates, converting a live panic value into the sentinel and losing what the embedder raised; with
// only `stopReq` it **parks** an unwinding thread on `<-release` until some `Resume`, counting it toward
// the round's predicate. The `recover` form clears the mark through `unmarkBlocked` and re-panics, so the
// value raised is the value that arrives — exactly what `callHost`'s panic path does, for the reason
// stated on `unmarkBlocked` itself: SP-2's second half has no subject on a thread that will execute no
// further guest instruction.
//
// **No test discriminates this line, and none is claimed to.** Nothing in `internal/interp` panics
// through `memory.wait` except `terminate`, so the case above is unreachable in this tree today and the
// injection that removes the `recover` survives. Named rather than covered, on the terms [ADR 0070] set
// for this same fold when it called the third one *"unreachable today"*: that is a reason to write the
// line and say so, not a licence to assert a witness that does not exist.
//
// A flag set on the cancellation arm is the third option and is rejected: it would need clearing at the
// three ordinary exits, and a missed one silently skips the boundary poll SP-2 asks for — a wrong answer
// where the `recover` form is structurally unable to have one, since the two cases *are* panicking and not.
//
// [ADR 0060]: ../../docs/decisions/0060-the-futex-queue-hangs-off-memory-keyed-by-effective-address-because-a-pointer-key-would-borrow-its-soundness-from-another-package.md
// [ADR 0070]: ../../docs/decisions/0070-an-embedder-panic-is-repaired-inside-the-defers-that-already-exist.md
// [ADR 0071]: ../../docs/decisions/0071-t-5-is-live-only-membership-a-bounded-status-record-a-fault-in-two-channels-and-a-sentinel-panic-for-the-terminal-unwind.md
func (m *memory) wait(t *thread, ea uint64, c atomicCell, expected uint64, timeout int64) int32 {
	t.enterBlocked()
	defer func() {
		if r := recover(); r != nil {
			t.unmarkBlocked()
			panic(r)
		}
		t.leaveBlocked()
	}()

	w := m.enqueueIfEqual(ea, c, expected)
	if w == nil {
		return waitNotEqual
	}

	// **A negative timeout is "never expire", and it is a nil channel rather than a second form.** A
	// receive on a nil channel blocks forever, so the `select` below has one live case. `time.Duration`
	// is already nanoseconds, which is the unit the instruction's operand is in, so the conversion is a
	// retyping and not a scaling — and a zero timeout goes through the timer like any other rather
	// than short-circuiting, because a `notify` that arrives inside a zero-nanosecond interval is
	// permitted to win and a short-circuit would be a second answer for the same case.
	var expiry <-chan time.Time
	if timeout >= 0 {
		timer := time.NewTimer(time.Duration(timeout))
		defer timer.Stop()
		expiry = timer.C
	} else {
		// **An infinite wait holds a timer that never fires** (#1303, ADR 0128). When no other agent will notify
		// it, nothing in the process can run again, and Go's deadlock detector would end the host at once with
		// "all goroutines are asleep - deadlock!". The proposal leaves the agent suspended for ever, and wasmtime
		// 49.0.3 hangs, so the host must stay blocked. A finite wait needs nothing: its own timer is in a heap
		// while the select below is blocked on it.
		//
		// NEUTER: drop the two lines below, and the forever and forever64 arms of
		// TestAnUnwakeableWaitHangsThroughBurroughsRun, and of the library test, end with exit 2 and "fatal
		// error: all goroutines are asleep - deadlock!" on stderr.
		awake := holdHostAwake()
		defer awake.Stop()
	}
	select {
	case <-w.ch:
		m.countWoken(t)
		return waitWoken
	case <-t.context().Done():
		// T-5.4. Leave the queue first, so no later `notify` spends part of its `count` on a waiter that
		// is already unwinding — a wake budget spent on a thread that has left is `resolveExpiry`'s own
		// reason for dequeuing, one termination cause over.
		m.abandon(ea, w)

		// **`terminate` here is undiscriminated by every test in this package, and the measurement says so
		// rather than an argument.** The injection that drops this one call — leaving `abandon` — survives
		// the whole suite, because the arm then falls to `resolveExpiry`, the deferred `leaveBlocked` polls
		// a thread whose `exitReq` is already set, and `parkAtSafepoint` panics the sentinel one frame
		// later. The termination happens either way and the guest observes no value either way, since the
		// panic discards the return. What this line buys is *where*: the thread ends before a result is
		// chosen, so no reading of `resolveExpiry` can be mistaken for an answer this wait was entitled to
		// give. Kept for that, not for a behaviour difference, and named because a line with no witness
		// that reads as load-bearing is how a later reader ends up trusting it for the wrong reason.
		t.terminate()
	case <-expiry:
	}
	r := m.resolveExpiry(ea, w)
	if r == waitWoken {
		m.countWoken(t)
	}
	return r
}

// countWoken counts a wait that a `notify` ended, and whether the instance's host agent made it. They are §2
// T-2's and T-3's place-read for their witness, W2 of the v0.24.0 plan
// ([#1813](https://github.com/scttfrdmn/burroughs/issues/1813)), read through `Instance.MemoryWaits`. A woken wait is
// a notify reaching a waiter, which is T-3's pair. One the host agent made is T-2's first thread blocking in
// `memory.atomic.wait`. Both arms of `wait` that answer *woken* call it: the channel's, and a timer that lost the
// race to a notify that had already claimed the waiter.
func (m *memory) countWoken(t *thread) {
	m.waitsWoken.Add(1)
	if !t.spawned {
		m.waitsWokenOnTheHostAgent.Add(1)
	}
}

// abandon takes a terminating thread's waiter out of the queue. T-5.4's dequeue, and `resolveExpiry`
// without the question: a thread that is ending needs no answer about *why* it stopped waiting, so there
// is nothing for `claimed` to break a tie about.
//
// A waiter a `notify` had already detached is not in the queue, and `dequeue` finds nothing — the right
// outcome rather than a missed case: that `notify` has already counted the wake in a number another guest
// thread may have read, and this thread is terminating either way.
func (m *memory) abandon(ea uint64, w *waiter) {
	m.waitMu.Lock()
	defer m.waitMu.Unlock()

	m.dequeue(ea, w)
}

// enqueueIfEqual compares the cell and queues a waiter under one acquisition of `waitMu`, reporting nil
// when the value had already changed. The soundness argument is on `wait`.
//
// **This is its own function because `TestNoEngineLockIsHeldAcrossAChannelOperation` computes a
// critical section from positions rather than from control flow.** Inlined into `wait`, the interval
// from the first `Lock` to the last `Unlock` would span the `select`, and the control would report a
// channel receive inside a critical section that is not held there. The control's message offers to
// have the *rule* narrowed in the PR that needs it, and this is the better answer to a conservative
// hazard control: not an exemption and not a narrowing, but a critical section small enough that a
// positional reading of it is exact. The pressure the over-report applies is toward short critical
// sections, which is where a lock this shape should be anyway.
func (m *memory) enqueueIfEqual(ea uint64, c atomicCell, expected uint64) *waiter {
	m.waitMu.Lock()
	defer m.waitMu.Unlock()

	if c.load() != expected {
		return nil
	}
	if m.waiters == nil {
		m.waiters = make(map[uint64][]*waiter)
	}
	w := &waiter{ch: make(chan struct{}, 1)}
	m.waiters[ea] = append(m.waiters[ea], w)
	return w
}

// resolveExpiry decides whether a fired timer was a timeout, which is a question only `waitMu` can
// answer: see `waiter.claimed`.
//
// Dequeuing here rather than letting the entry rot is what keeps an address that is waited on and times
// out repeatedly from accumulating departed waiters that every later `notify` would count against its
// own `count` operand — a wake budget spent on threads that have left.
func (m *memory) resolveExpiry(ea uint64, w *waiter) int32 {
	m.waitMu.Lock()
	defer m.waitMu.Unlock()

	if w.claimed {
		return waitWoken
	}
	m.dequeue(ea, w)
	return waitTimedOut
}

// dequeue removes one waiter from its address's queue. Called with `waitMu` held.
//
// The emptied queue is deleted rather than left as a zero-length slice: the map is keyed by guest
// address, so a guest that waits and times out across a large memory would otherwise grow it by one
// permanent entry per address it ever touched.
func (m *memory) dequeue(ea uint64, w *waiter) {
	q := m.waiters[ea]
	for i, other := range q {
		if other != w {
			continue
		}
		q = append(q[:i], q[i+1:]...)
		if len(q) == 0 {
			delete(m.waiters, ea)
		} else {
			m.waiters[ea] = q
		}
		return
	}
}

// notify wakes up to `count` waiters at `ea` and reports how many it detached. [ADR 0060] decision 1.
//
// **The release is outside the lock, and that is contract §4 B-MM-3 rather than a preference.**
// Releasing a waiter *is* a guest resume — it is the operation that puts a parked thread back on the
// interpreter's dispatch loop — so sending under `waitMu` would be the clause's prohibited shape
// exactly. `Resume` was corrected into this shape on #591, and
// `TestNoEngineLockIsHeldAcrossAChannelOperation` polices it here without being extended, its domain
// being every non-test file in the tree.
//
// **The detach is what makes an unlocked release safe.** Once these waiters are out of the map no
// second notifier can see them, so the sends below race with nothing: the only other party that could
// touch one is its own thread's expiry arm, which finds `claimed` set and takes the already-woken
// branch.
//
// `count == 0` returns before the lock, which is the reference's own fast path (`eval.ml:465`) rather
// than an optimization — with nothing to wake there is nothing to serialize against.
//
// [ADR 0060]: ../../docs/decisions/0060-the-futex-queue-hangs-off-memory-keyed-by-effective-address-because-a-pointer-key-would-borrow-its-soundness-from-another-package.md
func (m *memory) notify(ea uint64, count uint32) int32 {
	if count == 0 {
		return 0
	}
	woken := m.detach(ea, count)
	for _, w := range woken {
		w.ch <- struct{}{}
	}
	return int32(uint32(len(woken)))
}

// detach claims up to `count` waiters at `ea` and removes them from the queue. Its own function for the
// reason `enqueueIfEqual` is: the sends in `notify` are outside this lock, and a positional reading of
// a critical section cannot see that unless the critical section is a whole function.
func (m *memory) detach(ea uint64, count uint32) []*waiter {
	m.waitMu.Lock()
	defer m.waitMu.Unlock()

	q := m.waiters[ea]
	n := min(uint32(len(q)), count)
	woken := make([]*waiter, n)
	copy(woken, q[:n])
	for _, w := range woken {
		w.claimed = true
	}
	if rest := q[n:]; len(rest) == 0 {
		delete(m.waiters, ea)
	} else {
		m.waiters[ea] = rest
	}
	return woken
}
