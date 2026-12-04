// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"fmt"
	"sync/atomic"
)

// This file is §3 SP-2's second half for a plain host call, [ADR 0155]'s mechanism and the repair of grave
// [#1488]. `callHost` holds its thread's blocked mark for the whole of the host function, so `Stop` counts the
// thread as stopped while the function runs, and the only gate on the way out was `leaveBlocked`'s poll. An access
// the function made through its `Caller` before returning reached guest memory during a held stop: `poll_oneoff`
// writing its event count after its timer, `fd_read` writing stdin's bytes. Now each such access is admitted here.
//
// [ADR 0155]: ../../docs/decisions/0155-a-host-functions-guest-memory-access-waits-out-a-stop-round-while-its-host-call-is-open-because-a-plain-host-call-holds-its-blocked-mark-across-the-access.md
// [#1488]: https://github.com/scttfrdmn/burroughs/issues/1488

// hostTouchWaitsForTest, when set, is called on the accessing goroutine each time `Caller.awaitTouch` is about to
// wait out a stop round: after it has taken the round's channels and released `world.mu`, and before it receives.
// It is the place the witnesses wait on, so a test reads memory, resumes or closes knowing the access is waiting,
// not one it might not have reached yet. Nil in every non-test run, and an atomic pointer for `spawnWaitsForTest`'s
// reason.
var hostTouchWaitsForTest atomic.Pointer[func()]

// SetHostTouchWaitsForTest installs f as the `hostTouchWaitsForTest` seam, for a witness outside this package
// (`internal/wasi`'s), and returns the function that removes it.
func SetHostTouchWaitsForTest(f func()) (restore func()) {
	hostTouchWaitsForTest.Store(&f)
	return func() { hostTouchWaitsForTest.Store(nil) }
}

// beginTouch admits one guest-memory access through c, and returns the thread whose touch lock the access now
// holds, for `endTouch` to release. It returns nil when the access holds none: c belongs to no host call (a
// `CanonCaller`'s embedded `Caller`, whose accesses run while its agent executes, ADR 0155's Choice 6), or c's call
// has ended (Choice 7).
//
// **The fast path is a read lock on the agent's own lock and one atomic load.** The read lock is the half of the
// barrier `Stop` drains (`drainTouches`): an access that reads `stopReq` clear holds it until the access is done,
// so `Stop` cannot return while the access runs, and an access that begins after the drain reads the flag set. A
// load without the lock would leave exactly the window grave #1488 is about, narrowed rather than closed.
//
// NEUTER, run (2026-12-03, darwin/arm64): return `nil, nil` at the top, admitting every access, and each preview-1
// witness fails at its bound: TestAPollOneoffEventCountWaitsOutAHeldStop with "the event count's write did not wait
// out the held stop within 30s, and the event count reads 0x1 while the stop is held", which is grave #1488 itself,
// and TestAnFdReadDeliveredDuringAHeldStopLandsAfterResume with "… the buffer reads 0xa5a5a52a while the stop is
// held".
func (c *Caller) beginTouch() (*thread, error) {
	t := c.agent
	if t == nil {
		return nil, nil
	}
	for {
		t.touch.RLock()
		if !t.stopReq.Load() {
			return t, nil
		}
		t.touch.RUnlock()
		open, err := c.awaitTouch(t)
		if err != nil || !open {
			return nil, err
		}
	}
}

// endTouch releases the touch lock `beginTouch` returned. A nil thread held none.
func (t *thread) endTouch() {
	if t != nil {
		t.touch.RUnlock()
	}
}

// awaitTouch decides an access through c that found t's `stopReq` set: whether c's call is still open, and if it
// is, it waits out the round. `admitWaiting`'s shape ([ADR 0151]): it takes the round's channel under `world.mu`,
// releases the lock, and receives outside it (§4 B-MM-3). `Resume` and `Close` need the lock to close the channel.
//
// It answers, in order:
//   - **c's call has ended**: `open` is false and the access runs ungated, so a retained `Caller` read by a stopper
//     in no world does not wait on the stopper's own round;
//   - **the world is closed**: a refusal wrapping `ErrClosed`. `Close` has set this thread's terminal marks in the
//     critical section that set `closed`, so a host function that answers the refusal with a value ends its thread
//     as `ErrTerminated` at `callHost`'s poll (ADR 0155's Choice 5, ADR 0151's Choice 4 one host function over);
//   - **the thread is ending** (`exitReq`, a guest-requested teardown): a refusal wrapping `ErrTerminated`, for the
//     same path;
//   - **no round is in progress**: `Resume` cleared the flag under this lock, so the caller retries;
//   - **otherwise** it waits for the round to end, or for some host call of this world to end, since c's own may be
//     the one. Either wake retries, which is what makes a spurious one harmless.
//
// NEUTER, run (2026-12-03, darwin/arm64): drop the `c.ended` case, so a `Caller` whose call has returned still waits,
// and both arms of TestARetainedCallerDoesNotWaitOnAStop fail: the ended arm with "a read through a Caller whose call
// had ended waited out the stop", and the open arm, whose wake then finds nothing to admit it, with "a read waiting
// on an open Caller did not proceed within 30s of its call's return, with the stop still held".
//
// NEUTER, run (2026-12-03, darwin/arm64): answer a closed world with `false, nil`, admitting the access, and
// TestACloseDuringAWaitingAccessEndsTheAgentAsTerminated fails with "the buffer reads 0x2a after Close".
//
// [ADR 0151]: ../../docs/decisions/0151-a-spawn-made-from-inside-a-host-call-waits-out-a-stop-round-rather-than-refusing-because-its-spawner-is-already-at-a-safepoint-and-the-refusal-reached-the-guest-as-a-trap.md
func (c *Caller) awaitTouch(t *thread) (open bool, err error) {
	w := t.w
	w.mu.Lock()
	switch {
	case c.ended:
		w.mu.Unlock()
		return false, nil
	case w.closed:
		w.mu.Unlock()
		return false, fmt.Errorf("%w: a host function's guest-memory access waited out a stop round that Close "+
			"ended, so the access is refused rather than made after the teardown (contract §3 SP-2, §2 T-5.4)",
			ErrClosed)
	case t.exitReq.Load():
		w.mu.Unlock()
		return false, fmt.Errorf("%w: a host function's guest-memory access found its thread ending, so the "+
			"access is refused (contract §3 SP-2, §2 T-5.4)", ErrTerminated)
	}
	release := w.resume
	if release == nil {
		w.mu.Unlock()
		return true, nil
	}
	if w.hostCallEnded == nil {
		w.hostCallEnded = make(chan struct{})
	}
	ended := w.hostCallEnded
	w.mu.Unlock()

	if f := hostTouchWaitsForTest.Load(); f != nil {
		(*f)()
	}
	select {
	case <-release:
	case <-ended:
	}
	return true, nil
}

// unmarkHostCall is `unmarkBlocked` for `callHost`: it clears the blocked mark and, in the same critical section,
// ends c, so an access through c from now on is ungated (ADR 0155's Choice 1). It wakes any access waiting on an
// open `Caller` of this world (`world.hostCallEnded`), outside the lock. `callHost` calls it on all three of its
// exits, and its world is non-nil, which `callHost` checks before marking.
//
// NEUTER, run (2026-12-03, darwin/arm64): drop the close of `ended`, and TestARetainedCallerDoesNotWaitOnAStop's open
// arm fails with "a read waiting on an open Caller did not proceed within 30s of its call's return, with the stop
// still held", while its ended arm passes.
func (t *thread) unmarkHostCall(c *Caller) {
	w := t.w
	w.mu.Lock()
	t.unmarkLocked()
	c.ended = true
	ended := w.hostCallEnded
	w.hostCallEnded = nil
	w.mu.Unlock()

	if ended != nil {
		close(ended)
	}
}

// leaveHostCall is `leaveBlocked` for `callHost`: `unmarkHostCall`, then the poll, in `leaveBlocked`'s order and for
// its reason.
func (t *thread) leaveHostCall(c *Caller) {
	t.unmarkHostCall(c)
	t.poll()
}

// drainTouches is `Stop`'s half of the touch barrier: it takes and releases each member's touch lock exclusively,
// after the round's broadcast and outside `world.mu`. An access that read `stopReq` clear before the broadcast holds
// the lock read-shared until it is done, so this returns only after it is. An access that takes the read lock after
// this releases it reads the flag set, because the broadcast's store precedes the exclusive lock.
//
// It holds no other lock, so an access it waits for can finish: an access holds its touch lock and then the growth
// lock, and a grower that holds the growth lock may take `world.mu`, which nothing here holds.
//
// NEUTER, run (2026-12-03, darwin/arm64): an empty body, and TestStopWaitsForAHostAccessAlreadyInFlight fails with
// "Stop returned while a host function's write that passed its gate was still in flight".
func drainTouches(members []*thread) {
	for _, t := range members {
		t.touch.Lock()
		t.touch.Unlock() //nolint:gocritic,staticcheck // badLock and SA2001 flag an empty critical section; the empty one is the barrier.
	}
}
