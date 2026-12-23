// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// `gate:cm-threads` and the per-instance component-model Thread table (ADR 0100, phase 1).
//
// # The gate
//
// ADR 0100's point 2: a new gate, default **off**, which requires `gate:async` to be on. Threads live
// inside tasks, so the dependency is real; and `gate:async` is itself default-**on** since the 2026-09-18
// flip, so a shared gate would have put 🧵 semantics on by default with it. wasmtime separates the two
// the same way (`-W component-model-threading`).
//
// # Why this table is not `asyncHandles`
//
// `asyncHandles.removeLocked` nils a slot and deliberately does **not** reuse it: *"The model's own
// `remove` does the same … and keeps a free list; this engine does not reuse slots yet … a reused index
// would hand a guest a stale handle's identity, which is a decision to take when something needs the
// compaction and not before."* For Threads something does: the committed wasmtime reading
// (`testdata/cmthreads/switch.reading`) measures **every** explicitly created Thread at index **2**,
// because each one returns and unregisters before the next is created and the index is reused. Reuse is
// therefore observable guest behaviour here, where for handles it is not yet needed — two different
// policies, so two tables rather than one with a flag.
const cmThreadsGateEnv = "BURROUGHS_CM_THREADS"

// cmThreadsEnabled reports whether `gate:cm-threads` is on. **On is the default since the flip** (Scott's
// stamp, recorded on #999, 2026-10-17), so it reads `!= "0"`, as `componentsEnabled` and `asyncEnabled` do
// since theirs (2026-09-11 and 2026-09-18). `BURROUGHS_CM_THREADS=0` turns it off, and that is the
// rollback short of reverting the flip: a component using a modelled 🧵 built-in is then refused by name.
// It read `== "1"`, an explicit opt-in, until every modelled form had a committed oracle and #999 had no
// open conformance item.
func cmThreadsEnabled() bool { return os.Getenv(cmThreadsGateEnv) != "0" }

// ErrCMThreadsGated is returned at bind when a component uses a modelled 🧵 built-in and
// `gate:cm-threads` is off. `ComponentConfig.Run` wraps it as `burroughs.ErrGated`, so the CLI
// classifies it exit 6 — a well-formed component this build turns away, which is grave #301's
// distinction and the same shape `ErrAsyncGated` has.
var ErrCMThreadsGated = errors.New("gate:cm-threads is off in this build")

// ErrCMThreadsNeedsAsync is returned at bind when `gate:cm-threads` is on but `gate:async` is off.
//
// **Its own sentinel rather than reusing `ErrAsyncGated`**, because the two say different things to an
// operator: `ErrAsyncGated` means *this component uses async and you turned async off*, while this means
// *you turned 🧵 on and it cannot work without async, which you turned off*. The second names a
// combination the operator chose, and the remedy is different — unset one variable rather than the other.
var ErrCMThreadsNeedsAsync = errors.New("gate:cm-threads requires gate:async, which is off in this build")

// threadTable is the per-instance component-model Thread table, on the reference's `Table` policy.
//
// The reference (`definitions.py`'s `Table`), quoted because this implements it exactly and ADR 0100
// requires that:
//
//	def __init__(self):            def add(self, e):                  def remove(self, i):
//	  self.array = [None]            if self.free:                      e = self.get(i)
//	  self.free = []                   i = self.free.pop()              self.array[i] = None
//	                                 else:                              self.free.append(i)
//	                                   i = len(self.array)              return e
//	                                   self.array.append(e)
//	                                 return i
//
// Two properties, both observable:
//
//   - **Index 0 is reserved.** `array` starts as `[None]`, so the first allocation is 1 — which is where
//     the committed reading's entry-Thread index of 1 comes from.
//   - **The free list is LIFO.** `remove` appends and `add` pops the end, so a reused index is the most
//     recently freed one and not the lowest.
//
// **The committed reading does not discriminate the LIFO order**, and that is recorded rather than
// implied: exactly one slot is free at each creation in that fixture, so LIFO, lowest-free and any other
// order all produce 2. The order is implemented because the reference specifies it, and
// `TestThreadTableFollowsTheReferencesAllocationPolicy` is what holds it — a fixture that keeps two
// Threads live and frees them out of order would be the differential witness, and none exists yet.
type threadTable struct {
	mu    sync.Mutex
	array []*cmThread // array[0] is the reserved nil slot
	free  []uint32    // LIFO: remove appends, add pops the end
	// ready is the instance's ready queue, FIFO, and it is the reference's `store.waiting` filtered to
	// `ready()` Threads. FIFO is a CONFORMING choice rather than the reference's choice: `Store.tick` picks
	// with `random.choice`, so any order is permitted and a deterministic one is easier to reason about.
	ready []*cmThread
	// sched is the instance's scheduler goroutine, started by the first `thread.new-indirect` (cmsched.go).
	sched *cmScheduler
	// h is the instance's async handle table, whose run slot the append assertion checks (point 5).
	h *asyncHandles
	// lock is the store lockdown (lockdown.go, #1040). routeFault sets it before the owner learns of the
	// trap, so no call can start in between.
	lock *storeLock
	// promotedWait is the task a promote has just switched to, until it re-enters (#1012): the scheduler
	// runs no queue meanwhile, so the promoter cannot resume ahead of the callback the promote chose.
	promotedWait *cmThread
	// orphanTraps holds the traps routed to an owner whose lift had already returned, so no call could
	// surface them (ADR 0101's Option A, point 7). Internal only, read by a test (#999's item 2).
	orphanTraps []error
	// closed is set by Close's sweep (`closeParked`) and never cleared. Every place a Thread becomes parked or
	// created reads it under mu (`lateKillLocked`), so a park made after the sweep is killed there (grave #1734).
	closed bool
}

// threadState is where a component-model Thread is in its life, mirroring the reference's predicates.
type threadState uint8

const (
	// threadRunning is the reference's `running()`: it holds control. A lift's implicit Thread starts
	// here, and a created Thread enters it when the scheduler resumes it.
	threadRunning threadState = iota
	// threadSuspended is the reference's `suspended()`: `not running() and ready_func is None`. A Thread
	// created by `thread.new-indirect` starts here (`assert(new_thread.suspended())`), with its goroutine
	// parked; any Thread returns here from `thread.suspend` and the `suspend-*` forms.
	threadSuspended
	// threadReady is `resume_later()`'s effect — `start_waiting(ready_func = lambda: True)` — and the
	// `yield-*` forms' state for the giver, so the Thread is in the ready queue and a chain may run it.
	threadReady
	// threadKilled: the wake ended it while it was parked, by a trap in its task or by a `Close`.
	threadKilled
	// threadWaiting is a Thread blocked in `waitable-set.wait` or a sync `subtask.cancel` — the reference's
	// `wait_until`, which is a `block()`. It holds no run slot (ADR 0101's Option A, point 4), and the
	// trap's wake reaches it through `waitAbort` (point 7).
	threadWaiting
)

// cmThread is one component-model Thread's record.
//
// A lift's implicit Thread (`implicit`) runs on the lift's own goroutine. A Thread created by
// `thread.new-indirect` has a goroutine of its own — ADR 0100's *"a new pairing of the shared core
// `thread` with its own goroutine and stack"* — created parked, which is why `Close` must be able to
// reach it (see `killParked`).
//
// **Both park the same way once they have given control up**, inside [cmScheduler.giveBack], so there are
// two parked shapes and no more: parked inside `giveBack`, or never started. One wake reaches both.
type cmThread struct {
	index    uint32
	state    threadState // guarded by threadTable.mu
	implicit bool        // a lift's implicit Thread; resuming it ends the scheduler's chain (cmsched.go)
	// asyncTyped says a sync lift's implicit Thread runs a function whose TYPE is async (`func async`), as a
	// Rust wasm32-wasip3 std guest's `run` is. Set once at creation, before the Thread is shared. The sync tail
	// judges only a sync-typed one, as the pin's loop sits inside `if not ft.async_` (grave #1267, ADR 0121).
	asyncTyped bool
	// embedder says this is the implicit Thread of an embedder's call into the store, the one the call's entry
	// reached first (ADR 0178's scope). Set once at creation, before the record is shared.
	embedder bool
	// judgedCaller says a sync lift's implicit Thread was entered by another instance's Thread of a sync-typed sync
	// lift, whose sync tail judges this call's wait in the reference (crossSyncBlockRefusal). Set once at creation,
	// before the record is shared.
	judgedCaller bool
	// agent says this is a spawned agent (agents.go, #1336, ADR 0130): an `interp` thread that is a thread of its
	// spawner's task, never resumed by the scheduler. Set once at creation, before the record is shared.
	agent bool
	// window is a spawned agent's own in-host window in a free instance (`hostWindow`), guarded by
	// asyncHandles.mu. Unused by every other record, whose window is the instance's.
	window hostWindow

	entry interp.TableFunc // resolved at creation, as `canon_thread_new_indirect` reads `ftbl.get(fi)`
	arg   int32            // the `c` operand, passed to the entry
	task  *liftTask        // the task the Thread belongs to — `Thread(task, thread_func)`; nil for a sync lift's
	// owner is the implicit Thread of the lift the Thread belongs to — itself, for an implicit Thread. It
	// is the reference's `Thread.task` as an identity, and it exists because `task` cannot be one: a sync
	// lift has no `liftTask`, so its Threads' `task` is nil, and `killParked(nil)` means every Thread in the
	// instance (#970).
	owner *cmThread
	// chain is the Thread's own call chain (runslot.go), guarded by asyncHandles.mu: set by the entry that
	// took the run slot for an implicit Thread, and minted at `thread.new-indirect` for a created one (ADR
	// 0101's Option A: the hold is the Thread's). A synchronous cross-component call passes it on, so a
	// nested call back into this instance re-enters the slot instead of waiting for it.
	chain *runChain
	// fenceKey is the chain this Thread's current execution holds a fence reader on (ADR 0095's amendment,
	// F1), or nil. Touched only by whoever is running the Thread: the Thread itself, or the scheduler that
	// resumes it, across a channel handoff that orders the two.
	fenceKey *runChain
	// storage is a CREATED Thread's own context (`context.get`/`set`). The reference keeps context per Thread
	// (`current_thread().storage`), and a new Thread's starts at [0,0] (#1013). An implicit Thread's context
	// is its task's (`liftTask.storage`), or the stack's for a sync lift, so this is unused for one.
	storage [2]uint32
	// ownChain is the created Thread's own chain, which `chain` points at: embedded, so creating a Thread
	// allocates no separate one. An implicit Thread's `chain` is its entry's and does not use it.
	ownChain runChain
	// saved is the slot state the Thread gave up at its last handoff or wait, guarded by asyncHandles.mu:
	// the chain and depth it held and the current task, restored when it next holds the slot.
	saved struct {
		chain *runChain
		depth int
		lift  *liftTask
	}
	// seg is the first-segment record of a sync lift's implicit Thread that an async cross-component lower started
	// (ADR 0183's point 2): the lower waits on its `firstSeg`, and the Thread's later segments are readers of the
	// caller's fence. Set once at creation, before the record is shared, and nil for every other Thread, whose task
	// carries its own (`liftTaskOf`).
	seg *liftTask
	// lent is the hold beneath this Thread's first segment, when that segment re-entered its lender's hold of the run
	// slot on the lender's chain (F0's corollary, ADR 0183's point 3). Guarded by asyncHandles.mu, set by the first
	// entry's take, and cleared when the segment ends: at the entry's release, or at the suspension that ends it.
	lent *lentHold
	// waitAbort is closed to end a WAITING Thread (threadWaiting), with abortErr set first, both guarded by
	// threadTable.mu: errThreadKilled from the wake, or its own task's trap when it is the owner (point 7).
	waitAbort chan struct{}
	abortErr  error
	// waitReady is a WAITING Thread's `ready_func`, set with its state and read under asyncHandles.mu: true
	// once the wait could complete. The sync tail's candidate test counts it (#1005).
	waitReady func() bool
	// waitJudged says the sync tail judges this wait, in both gate states. It is set with waitReady, by a
	// `waitable-set.wait` and by a sync `subtask.cancel` of a guest callee that is still unresolved after
	// its #726 hand-back (see syncTail).
	waitJudged bool
	// retaking says the Thread's wait has ended and it is taking the run slot back by contention (`suspending`),
	// guarded by threadTable.mu. It is then the reference's waiting Thread whose `ready_func` is true, which the sync
	// tail counts as a candidate, though its state already reads running (ADR 0183's point 3).
	retaking bool
	// fault and faulted are an OWNER's: the first trap routed to it, and a channel closed when it is set,
	// made lazily by `faultChan`, both guarded by threadTable.mu (point 7).
	fault   error
	faulted chan struct{}
	// yielding is an implicit Thread's "waiting at its YIELD arm", set by `yieldHandoff` when the entry's result
	// decodes as YIELD (while it still holds the run slot) and cleared by `entering`; guarded by
	// threadTable.mu.
	// The reference's YIELD arm is `wait_until(lambda: exclusive_thread is None)`, so such a Thread is
	// `ready()` to a promote while `entrySem` is free (#1012). promoted, capacity 1, is how the scheduler
	// tells `yieldPoint` that a promote switched to it.
	yielding bool
	promoted chan struct{}
	// yieldReply is set when this implicit Thread's entry handed the run slot to the scheduler at YIELD
	// (`yieldHandoff`), and taken by `yieldPoint`, which waits on it. Guarded by threadTable.mu.
	yieldReply chan error
	// returned is set by `finish` when the owner's lift takes its final answer, guarded by threadTable.mu.
	// A trap routed after it has no call to reach and goes to `orphanTraps`.
	returned bool

	// resume is sent to by the scheduler alone, to run the Thread: nil to continue, an error to end its
	// handoff with one. Capacity 1. Made at creation for a created Thread and at an implicit Thread's
	// first handoff, so a lift that never uses 🧵 allocates neither channel.
	resume chan error
	kill   chan struct{} // closed by the wake to end it while parked
	done   chan struct{} // a created Thread's: closed when its goroutine has exited, AFTER err is written
	err    error         // the entry's error, if any; read only after done closes
}

// lentHold is the lender's part of a run slot a first segment re-entered (ADR 0183's point 3): the depth the lender's
// chain held before the entry, and the task current under it.
type lentHold struct {
	depth int
	lift  *liftTask
}

func newThreadTable() *threadTable {
	return &threadTable{array: []*cmThread{nil}}
}

// add registers a Thread and returns its index, reusing the most recently freed slot when there is one.
func (tt *threadTable) add(t *cmThread) uint32 {
	tt.mu.Lock()
	var i uint32
	if n := len(tt.free); n > 0 {
		i = tt.free[n-1]
		tt.free = tt.free[:n-1]
		tt.array[i] = t
	} else {
		i = uint32(len(tt.array))
		tt.array = append(tt.array, t)
	}
	t.index = i
	// **A created Thread is parked from birth** (`cmThread.run`'s first select), so one created after Close's sweep is
	// killed here, and its goroutine exits without running (grave #1734). An implicit Thread has no `kill` yet: it is
	// running, and its first park reads the mark.
	//
	// NEUTER, run: drop this, and TestAMarkMadeAfterClosesSweepIsKilled's `add` row finds the created Thread suspended
	// and its kill channel open.
	var late chan struct{}
	if t.kill != nil {
		late = tt.lateKillLocked(t)
	}
	tt.mu.Unlock()
	if late != nil {
		close(late)
	}
	return i
}

// closeParked is Close's kill (`walker.killAllParked`): the table is marked closed, then every parked Thread is
// killed (`killParked(nil)`). **The mark is what reaches a Thread the sweep cannot** (grave #1734). The sweep kills a
// Thread that is suspended, ready or waiting when it runs, and skips one that is running. A running Thread can still
// park after it: a Close made from another goroutine while the call runs finds it running, and it parks after the
// sweep. Until ADR 0185's point 4, `park` also ended its task's first segment before it marked the Thread, so the
// caller's own Close could fall between the two. Closed under the lock the sweep takes, the table makes every later
// park a kill (`lateKillLocked`).
//
// Not `killParked(nil)`'s own, since a trap with no owner calls that too (`cmScheduler.trap`), and the table stays
// open after a trap.
func (tt *threadTable) closeParked() []*cmThread {
	tt.mu.Lock()
	tt.closed = true
	tt.mu.Unlock()
	return tt.killParked(nil)
}

// lateKillLocked is Close's kill for a park made after Close's sweep (grave #1734), with tt.mu held. On an open table
// it does nothing and returns nil. On a closed one, the Thread just marked parked or created becomes threadKilled, as
// `killParked` makes it, and its `kill` is returned for the caller to close **after the unlock**, as `killParked`
// closes its (`TestNoEngineLockIsHeldAcrossAChannelOperation`).
//
// **Its callers are the parks, whose selects read only `resume` and `kill`:** `park`, `parkLent`, and a created
// Thread's first select (`add`). A wait needs none. Each wait's fn also ends on the agent's context, which the core
// instance's Close cancels, or on a channel Close's stop closes (`awaitSyncLower`'s `call.wake`). So a wait marked
// after the sweep still ends. Built first at the two wait marks too, its neuter there failed nothing:
// TestACloseInsideASuspensionsSegmentEndEndsItsThread's `wait` row passed without it.
func (tt *threadTable) lateKillLocked(t *cmThread) chan struct{} {
	if !tt.closed {
		return nil
	}
	t.state = threadKilled
	return t.kill
}

// remove frees the slot at i, pushing it onto the free list. A no-op for the reserved slot and for an
// index that holds nothing, so a double unregister cannot corrupt the free list into handing one index
// to two Threads.
func (tt *threadTable) remove(i uint32) {
	tt.mu.Lock()
	defer tt.mu.Unlock()
	if i == 0 || int(i) >= len(tt.array) || tt.array[i] == nil {
		return
	}
	tt.array[i] = nil
	tt.free = append(tt.free, i)
}

// get returns the Thread at index i, or nil — the reference's `inst.threads.get(i)`, whose `trap_if` the
// caller renders.
func (tt *threadTable) get(i uint32) *cmThread {
	tt.mu.Lock()
	defer tt.mu.Unlock()
	if i == 0 || int(i) >= len(tt.array) {
		return nil
	}
	return tt.array[i]
}

// blockedAt reports whether the Thread at i is blocked: waiting or suspended, the reference's not running(). A nil
// table, or an index with no Thread, is not blocked.
func (tt *threadTable) blockedAt(i uint32) bool {
	if tt == nil {
		return false
	}
	tt.mu.Lock()
	defer tt.mu.Unlock()
	if i == 0 || int(i) >= len(tt.array) || tt.array[i] == nil {
		return false
	}
	s := tt.array[i].state
	return s == threadWaiting || s == threadSuspended
}

// markReady is `canon_thread_resume_later`'s state change: `trap_if(not other_thread.suspended())`, then
// `resume_later()`, which puts the Thread in the ready queue.
//
// An implicit Thread qualifies exactly when the reference's does: once it has suspended inside its callee
// (`switch.wat`'s bodies resume theirs this way). A running one traps, as the reference's check would.
func (tt *threadTable) markReady(i uint32) error {
	tt.assertSlotHeld("markReady")
	tt.mu.Lock()
	defer tt.mu.Unlock()
	if i == 0 || int(i) >= len(tt.array) || tt.array[i] == nil {
		return &interp.Trap{Reason: fmt.Sprintf("thread.resume-later: no Thread at index %d", i)}
	}
	t := tt.array[i]
	if t.state != threadSuspended {
		return &interp.Trap{Reason: fmt.Sprintf("thread.resume-later: Thread %d is not suspended", i)}
	}
	t.state = threadReady
	tt.ready = append(tt.ready, t)
	return nil
}

// popReady takes the first ready Thread and marks it running, under the lock, so `killParked` cannot race
// it into the killed state between the pop and the start.
func (tt *threadTable) popReady() *cmThread {
	tt.mu.Lock()
	defer tt.mu.Unlock()
	if len(tt.ready) == 0 {
		return nil
	}
	t := tt.ready[0]
	tt.ready = tt.ready[1:]
	t.state = threadRunning
	return t
}

// killParked ends every parked Thread — suspended or ready, in either parked shape — and returns them so
// the caller can wait for each created Thread's goroutine to exit (`done`; an implicit Thread has none,
// and its lift returns the error instead).
//
// **This is the wake a parked Thread needs, and neither existing reclamation path supplies it.** The two
// that end an in-flight call both need the goroutine to be somewhere it is not:
// `internal/interp/host.go:ErrClosed` reaches a goroutine when it RE-ENTERS through `invokeIndex`, and
// `internal/interp/thread.go:ErrTerminated` reaches one at a SAFEPOINT while it runs guest code. A
// Thread is at neither in both of its parked shapes:
//
//   - **never started**: its goroutine's first `select`, with no guest frame;
//   - **parked inside `giveBack`**: inside a canon call, mid-guest, in a Go `select` — the shape the
//     switching forms add, and the one the second build slice's wake did not reach.
//
// Closing `kill` ends both: the first exits without running, the second's `giveBack` returns
// errThreadKilled and the guest unwinds. Without it, `Close` would leave the goroutine blocked for the
// life of the process.
//
// Scoped by `owner` when non-nil — a trap ends its own lift's Threads — and every Thread when nil (`Close`).
// It was scoped by `task`, which a sync lift does not have: its Threads' `task` is nil, and nil already
// meant every Thread in the instance (#970).
//
// **The `close` is after the unlock, and a control put it there.** The first draft closed `kill` inside
// the critical section; `TestNoEngineLockIsHeldAcrossAChannelOperation` refused it under contract §4
// B-MM-3 — *"`close` on a release channel IS the resume"* — so the guarded state is cleared under the lock
// (`threadKilled`, and out of the ready queue) and the channels are closed after it. The state change
// under the lock is what makes the order safe: a killed Thread cannot be popped as ready in between.
func (tt *threadTable) killParked(owner *cmThread) []*cmThread {
	tt.mu.Lock()
	var killed []*cmThread
	var aborted []chan struct{}
	for _, t := range tt.array {
		if t == nil || (owner != nil && t.owner != owner) {
			continue
		}
		// A WAITING Thread is ended too (ADR 0101's Option A, point 7): its wait receives `waitAbort` and
		// returns errThreadKilled. It is not in `killed`, because it reports nothing and is not parked in a
		// handoff; a created waiter's goroutine exits on its own once the wait unwinds.
		if t.state == threadWaiting {
			t.state = threadKilled
			t.abortErr = errThreadKilled
			aborted = append(aborted, t.waitAbort)
			continue
		}
		if t.state != threadSuspended && t.state != threadReady {
			continue
		}
		t.state = threadKilled
		killed = append(killed, t)
	}
	if len(killed) > 0 {
		kept := tt.ready[:0]
		for _, t := range tt.ready {
			if t.state != threadKilled {
				kept = append(kept, t)
			}
		}
		tt.ready = kept
	}
	tt.mu.Unlock()
	// Every close is after the unlock, and no receiver needs a lock to observe it (point 7).
	for _, t := range killed {
		close(t.kill)
	}
	for _, ch := range aborted {
		close(ch)
	}
	return killed
}

// faultChan returns owner's `faulted` channel, making it on first use: once per lift that WAITs, and never
// for one that does not. A wait selects on it to learn that its task trapped (ADR 0101's Option A, point 7).
func (tt *threadTable) faultChan(owner *cmThread) <-chan struct{} {
	if owner == nil {
		return nil
	}
	tt.mu.Lock()
	defer tt.mu.Unlock()
	if owner.faulted == nil {
		owner.faulted = make(chan struct{})
	}
	return owner.faulted
}

// faultOf is the trap routed to owner, if any.
func (tt *threadTable) faultOf(owner *cmThread) error {
	if owner == nil {
		return nil
	}
	tt.mu.Lock()
	defer tt.mu.Unlock()
	return owner.fault
}

// finish is the owner's lift taking its final answer: it returns any trap routed to it, and marks it
// returned in the same critical section, so a trap routed afterwards is an orphan and is never lost
// between the check and the lift's return (ADR 0101's Option A, point 7).
func (tt *threadTable) finish(owner *cmThread) error {
	if owner == nil {
		return nil
	}
	tt.mu.Lock()
	defer tt.mu.Unlock()
	owner.returned = true
	if tt.promotedWait == owner {
		tt.promotedWait = nil // a promoted task that finishes without re-entering must not stall the queue
	}
	return owner.fault
}

// routeFault records a created Thread's trap on its OWNER rather than on whoever started the chain (ADR
// 0101's Option A, point 7), for an owner that is not parked in a handoff (the scheduler resumes a parked
// one with the error instead). The first trap wins:
//   - an owner still registered gets `fault` set and `faulted` closed, and if it is itself waiting, its wait
//     is aborted with the trap;
//   - an owner whose lift has returned can surface it to no call, so it is kept in `orphanTraps`.
//
// The closes are after the unlock.
func (tt *threadTable) routeFault(owner *cmThread, err error) {
	// **The store locks first** (#1040), before the owner learns of the trap, so no call can start in between.
	// An orphan trap locks it too, because the pin's trap() does not ask whether a call is waiting.
	tt.lock.set(err)
	tt.mu.Lock()
	registered := owner != nil && int(owner.index) < len(tt.array) && tt.array[owner.index] == owner
	if !registered || owner.returned {
		tt.orphanTraps = append(tt.orphanTraps, err)
		tt.mu.Unlock()
		return
	}
	var closeFault, closeWait chan struct{}
	if owner.fault == nil {
		owner.fault = err
		if owner.faulted == nil {
			owner.faulted = make(chan struct{})
		}
		closeFault = owner.faulted
	}
	if owner.state == threadWaiting {
		owner.state = threadKilled
		owner.abortErr = err
		closeWait = owner.waitAbort
	}
	tt.mu.Unlock()
	if closeFault != nil {
		close(closeFault)
	}
	if closeWait != nil {
		close(closeWait)
	}
}

// errSyncTail is the reference's sync-tail trap for a wait: wasmtime 49.0.2 words the same rule *"cannot block
// a synchronous task before returning"*, so the reason opens with that text and then names the rule.
const errSyncTail = "cannot block a synchronous task before returning: it waits with no Thread of its instance " +
	"able to run (the reference's sync tail, trap_if(not candidates))"

// syncTail is `canon_lift`'s sync tail for WAITING sync tasks (#1005):
//
//	while task.state != Task.State.RESOLVED:
//	  candidates = { t for t in inst.threads if t.ready() }
//	  trap_if(not candidates)
//
// **Called where the reference evaluates it**, which is where control would return to a blocked sync lift:
//   - when the scheduler's chain ends with nothing runnable, while it still holds the slot;
//   - at the wait itself in an instance with no scheduler, where no Thread can ever be ready.
//
// **The candidates are this instance's Threads only**, as `inst.threads` is:
//   - any ready Thread;
//   - any waiting Thread whose `ready_func` holds now (`waitReady`), the sync waiter's own included;
//   - and, conservatively, any async lift in flight (`liftsInFlight`). A callback task at its YIELD arm is a
//     candidate in the reference, and Burroughs does not track which arm a task is in, so an in-flight async
//     task is taken to be one. That errs towards admitting, the pre-#1005 behaviour.
//
// An event another instance produces never counts. While the scheduler holds the slot, no cross-instance
// result store can land (`onResolve` takes the slot), so the test sees what the reference's single thread
// would. In a free instance a store takes no slot (ADR 0130), so one can land during the test; it can only make
// a waiter ready, so the test errs towards admitting, as it does for an in-flight async lift.
//
// With no candidate, every waiting sync task is ended with the trap, and the aborted waiters are returned.
//
// # Which waits are judged, and why the gate is not among the reasons
//
// A waiter is judged if its wait set `waitJudged`, in either gate state. With the gate off no Thread exists,
// so the only call site is the wait itself (`suspending`, no scheduler). Each row was read on both oracles:
//   - **A sync `waitable-set.wait`** on another instance's event traps on both. wasmtime 49.0.2 does so 10 of
//     10 on `async-waitset-synth`, `run-slot` and `result-store-heap` with a YIELDing provider, and the
//     reference traps at `canon_lift:2123` in every run that reaches the wait (#1016; `canon_lift:2161` at the
//     previous pin, 2bed77e).
//   - **A sync `subtask.cancel`'s wait**, after the callee's #726 hand-back (`cancelTransfer`), when the callee
//     is a guest that is still unresolved. Both wasmtime 49.0.2 and the pin (2e7895c since 2026-10-17) trap a
//     callee that YIELDs on TASK_CANCELLED (`refread.reading`). The previous pin trapped every sync canceller,
//     because it predated #726's synchronous delivery (`refread-2bed77e.reading`). A callee that resolves on
//     delivery is never judged, because nothing waits; both read 20.
//
// The cancel wait was judged with the gate on and admitted with it off until the #726 slice. That gate
// dependence was the defect the chair's ruling of 2026-10-17 names.
//
// NEUTER THIS: drop the `waitJudged` test, and a sync `subtask.cancel` of a host impl traps (the
// cancellation witnesses go red). Judge only with the gate on, and `TestASyncWaitOnAnotherInstancesEventTraps`
// admits.
//
// # Which tasks are judged: a SYNC-TYPED one, not a sync-lifted one (grave #1267, ADR 0121)
//
// The reference's loop is inside `if not ft.async_` (def:canon_lift:"if not ft.async_:"), so the judgement is
// keyed on the lifted function's TYPE. For an async-typed callee with nothing ready, `tick` does nothing and
// the task does not progress, which ADR 0100 says in "Where the trap rule does apply". This tested the lift
// form alone, so a sync-lifted, async-typed `run`, which is every Rust wasm32-wasip3 std guest's, trapped in
// `thread::sleep` where the pin and wasmtime 49.0.3 block. Such a waiter now keeps waiting on its wake.
//
// NEUTER: drop the `!t.asyncTyped` test, and TestP3SleepMatchesWasmtime traps "cannot block a synchronous
// task before returning", and TestAnAsyncTypedSyncWaitOnAHostEventBlocks traps in both gate states.
func (tt *threadTable) syncTail(h *asyncHandles) []*cmThread {
	syncWaiters, candidate := tt.judge(h, nil)
	if len(syncWaiters) == 0 || candidate {
		return nil
	}
	trap := &interp.Trap{Reason: errSyncTail}
	tt.mu.Lock()
	var aborted []*cmThread
	var closes []chan struct{}
	for _, t := range syncWaiters {
		if t.state != threadWaiting {
			continue
		}
		t.state = threadKilled
		t.abortErr = trap
		aborted = append(aborted, t)
		closes = append(closes, t.waitAbort)
	}
	tt.mu.Unlock()
	for _, ch := range closes {
		close(ch)
	}
	return aborted
}

// judge is the sync tail's candidate test, shared by syncTail and a wait made outside any task (startWaitTrap). It
// returns the judged sync waiters of the table and whether any candidate exists. own is the ready_func of a waiter
// that is in no Thread, or nil; with own nil and no judged waiter, nothing is judged and no candidate is read.
func (tt *threadTable) judge(h *asyncHandles, own func() bool) (syncWaiters []*cmThread, candidate bool) {
	tt.mu.Lock()
	if len(tt.ready) > 0 {
		tt.mu.Unlock()
		return nil, true
	}
	var readies []func() bool
	if own != nil {
		readies = append(readies, own)
	}
	// **A spawned agent that is not waiting is a candidate** (#1336, ADR 0130's §5, row 5). It is executing, or
	// about to (an ADR 0101 instance's agent waiting for the slot), so it can make a waiter's event ready, which is
	// what a candidate is. The reference has one runner and no such thread; this was the one-runner test. A waiting
	// agent contributes its `ready_func` below, as any waiting Thread does.
	//
	// NEUTER: drop this term, and TestASyncWaitOnAnExecutingAgentDoesNotTrap's sync-typed wait traps "cannot
	// block a synchronous task" while its agent is executing the write that would wake it.
	agentRunning := false
	for _, t := range tt.array {
		if t != nil && t.agent && t.state == threadRunning {
			agentRunning = true
		}
		// **A Thread taking the slot back after its wait is a candidate** (ADR 0183's point 3): its wait is over, so it
		// is ready, and it runs once the slot is free. Its state reads running from the wait's end.
		//
		// NEUTER, run: drop this term, and TestAFirstSegmentThatSuspendsOverItsCallersHoldLeavesItThere's wait row traps
		// "cannot block a synchronous task" in 96 of 100 runs under -race: its caller writes the future the callee
		// waits on, and then waits itself while the callee is still taking the slot back.
		if t != nil && t.retaking {
			agentRunning = true
		}
		if t == nil || t.state != threadWaiting {
			continue
		}
		if t.waitReady != nil {
			readies = append(readies, t.waitReady)
		}
		if t.implicit && t.task == nil && !t.asyncTyped && t.waitJudged {
			syncWaiters = append(syncWaiters, t)
		}
	}
	tt.mu.Unlock()
	if own == nil && len(syncWaiters) == 0 {
		return nil, false
	}
	h.mu.Lock()
	candidate = h.liftsInFlight > 0 || agentRunning
	for _, r := range readies {
		if candidate {
			break
		}
		candidate = r()
	}
	h.mu.Unlock()
	return syncWaiters, candidate
}

// startWaitTrap is the sync tail for a judged wait a core start function makes, or nil if the wait may block.
//
// **A start function runs during instantiation, on its instance's host stack, with no Thread**, so a wait it makes
// has no record, and the walk's `starting` flag says that it is a start function's. Every lift's entry carries a
// Thread index (`invokeSync` and the async lift's loop use `InvokeCMThread`), a spawned agent has its own record,
// and a realloc or `post-return` traps at may_leave before reaching a wait (mayLeaveGuard). **No record is not by
// itself enough:** this package's tests invoke a core export directly, after instantiation, and the first draft,
// keyed on the record alone, trapped three of their waits that a resolution was on its way to wake.
//
// **It is judged as a sync-typed task's wait.** The pin defines no core start function, and the suite's
// dont-block-start.wast:3 asserts the trap, which wasmtime 49.0.3 gives with this message on an empty set. Before
// this, the wait took `suspending`'s unjudged path and waited forever on a set nothing could wake.
//
// The candidates are the instance's, as for a sync waiter in the table (syncTail), plus the wait's own
// ready_func, which is in no Thread.
func (tt *threadTable) startWaitTrap(h *asyncHandles, ready func() bool) error {
	if _, candidate := tt.judge(h, ready); candidate {
		return nil
	}
	return &interp.Trap{Reason: errSyncTail}
}

// assertSlotHeld is the lost-wakeup argument as an instrument (ADR 0101's Option A, point 5): in a test
// binary, an append to the ready queue panics unless the run slot is held, by an executing Thread or by the
// scheduler. Only the two appending sites call it.
//
// **A free instance's spawned agents hold no slot and leave it true** (#1336, ADR 0130): neither appending site is
// reachable from one, because `refuseFromAgent` refuses `thread.resume-later` and the switching forms there.
func (tt *threadTable) assertSlotHeld(site string) {
	if !testing.Testing() || tt.h == nil {
		return
	}
	h := tt.h
	h.mu.Lock()
	held := h.runChain != nil || h.schedHolds
	h.mu.Unlock()
	if !held {
		panic("component: " + site + " appended to the ready queue with the run slot not held (ADR 0101's " +
			"Option A, point 5: every append is made under the slot, or a wakeup can be lost)")
	}
}

// live reports how many Threads are registered, for teardown accounting and for a test to assert that a
// slice leaks none.
func (tt *threadTable) live() int {
	tt.mu.Lock()
	defer tt.mu.Unlock()
	n := 0
	for _, t := range tt.array {
		if t != nil {
			n++
		}
	}
	return n
}

// gateCMThreads refuses a component that uses a modelled 🧵 built-in when the gate is off, or when the
// gate is on and `gate:async` is not (ADR 0100's point 2).
//
// **Called from `walkComponent`, beside `gateAsync`, for #952's reason**: that is the one place every
// component passes through at every depth, so a nested component cannot slip past the gate the way one
// did before #952's repair.
//
// The dependency arm is checked **first**. With both variables set wrongly — `cm-threads` on and `async`
// off — an operator wants to be told about the combination they chose, not about the gate they turned on.
func gateCMThreads(c *Component) error {
	what, ok := cmThreadSurface(c)
	if !ok {
		return nil
	}
	if cmThreadsEnabled() && !asyncEnabled() {
		// **The remedy names both ways out, and neither is "set the gate you already set."** A first
		// draft said *"unset BURROUGHS_ASYNC or set BURROUGHS_CM_THREADS=1"*, which told an operator who
		// had just set `BURROUGHS_CM_THREADS=1` to set it again — advice that cannot be followed,
		// reached by copying the gated arm's wording into a different condition.
		// Both defaults are on since the cm-threads flip, so "unset" is a way out for either variable; the
		// second remedy names `=0` because unsetting cm-threads now turns it ON.
		return fmt.Errorf("%w: this component uses %s. Either unset %s (its default is on) or set %s=0",
			ErrCMThreadsNeedsAsync, what, asyncGateEnv, cmThreadsGateEnv)
	}
	if !cmThreadsEnabled() {
		return fmt.Errorf("%w: this component uses %s; unset %s (its default is on) to run it (phase 1 of "+
			"the shared-everything-threads proposal, ADR 0100)", ErrCMThreadsGated, what, cmThreadsGateEnv)
	}
	return nil
}

// cmThreadSurface reports the first modelled 🧵 built-in in the component and a name for it.
//
// Only **modelled** forms are reported: an unmodelled one is refused at decode by name
// (`threadBuiltinRefusal`), so it never reaches bind and a gate refusal about it would be unreachable.
// ADR 0100's point 4 is what makes the two sets move together — a form joins the decoder's modelled arm
// only when it has a committed oracle, and joins this surface in the same slice.
func cmThreadSurface(c *Component) (string, bool) {
	for _, cn := range c.Canons {
		if cn.Kind != CanonThreadBuiltin {
			continue
		}
		name, ok := threadBuiltinNames[cn.ThreadOp]
		if !ok {
			name = "an unnamed thread built-in"
		}
		return fmt.Sprintf("canon %s (%#x)", name, cn.ThreadOp), true
	}
	return "", false
}

// threadBuiltinFunc binds a modeled 🧵 built-in to its Go impl — every form with an oracle, which since the
// switching slice is all eight of phase 1 (ADR 0100's point 4). A `false` return is a modeled opcode with
// no impl, which the partition control makes unreachable rather than merely unlikely.
func (w *walker) threadBuiltinFunc(op byte, tbl interp.Extern) (interp.CanonFunc, bool) {
	switch op {
	case 0x26: // thread.index
		return threadIndex(), true
	case 0x27: // thread.new-indirect
		return threadNewIndirect(w.async, w.threads, tbl), true
	case 0x28: // thread.resume-later
		return threadResumeLater(w.threads), true
	case 0x29, 0x2a, 0x2b, 0x2c, 0x2d: // suspend and the four switching forms
		return threadSwitch(op, w.async, w.threads), true
	}
	return nil, false
}

// threadNewIndirect implements `canon thread.new-indirect` (0x27, `canon_thread_new_indirect`): resolve
// the entry from the table NOW, create a suspended Thread registered on the task, and return its index.
//
// The reference, for the order of operations (at fcdecfa3; 2e7895c registered through
// `task.register_thread`, which the same table insertion replaced):
//
//	f = ftbl.get(fi)
//	trap_if(f.t != ft)
//	if not DETERMINISTIC_PROFILE and random.randint(0,1):
//	  return [-1]
//	new_thread = Thread(task, thread_func)
//	assert(new_thread.suspended())
//	new_thread.index = task.inst.threads.add(new_thread)
//	return [new_thread.index]
//
// The `-1` arm is the model's failed creation, taken at random outside the deterministic profile, so an
// implementation that always creates is one of the model's own outcomes; Burroughs never returns -1.
//
// **The goroutine is started here and parks at once**, on `resume` or `kill`. That is what "suspended"
// means for an engine whose Threads are goroutines: it exists, holds an index, and runs nothing.
//
// **From any lift, sync or async (#970).** The new Thread belongs to the CALLER's task, found the way
// `thread.index` finds the caller: through the index the stack carries. A sync lift has no `liftTask`, so
// its Threads carry a nil `task` and are tied to their lift by `owner`. This was refused from a sync lift
// until #970 built the sync branch (`cmScheduler.loop`'s sync origin), because nothing could have run the
// Thread.
//
// **Refused by name only where there is no component-model Thread at all**: a core-level `Invoke` that
// bypasses the component carries no index, and the reference has no `current_thread()` to give the new
// Thread a task.
func threadNewIndirect(h *asyncHandles, tt *threadTable, tbl interp.Extern) interp.CanonFunc {
	return func(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) < 2 {
			return nil, fmt.Errorf("component: thread.new-indirect: got %d args, want (fi, c)", len(args))
		}
		caller := tt.current(c)
		if caller == nil {
			return nil, fmt.Errorf("%w: thread.new-indirect outside any component-model Thread — the call "+
				"did not enter through a lift, so there is no task for the new Thread to belong to",
				ErrUnsupportedForm)
		}
		if err := refuseFromAgent(caller, "thread.new-indirect"); err != nil {
			return nil, err // #1336, ADR 0130: the scheduler's handoffs are the slot's
		}
		entry, err := interp.ResolveTableFunc(tbl, uint32(args[0].Bits))
		if err != nil {
			return nil, err
		}
		t := &cmThread{
			state:  threadSuspended,
			entry:  entry,
			arg:    int32(uint32(args[1].Bits)),
			task:   caller.task,
			owner:  caller.owner,
			resume: make(chan error, 1),
			kill:   make(chan struct{}),
			done:   make(chan struct{}),
		}
		// Its own chain, embedded in the record rather than allocated beside it (the chair's ruling on the
		// Option A build: the separate `&runChain{}` was 5 allocations a run on `switch.wasm`). The chain's
		// only property is identity, and `&t.ownChain` is as unique as a fresh allocation.
		t.chain = &t.ownChain
		s := tt.scheduler(h) // started here, lazily: an instance that never creates a Thread has none
		idx := tt.add(t)
		go t.run(s)
		return []interp.Value{interp.I32(int32(idx))}, nil
	}
}

// run is a created Thread's goroutine: park until the scheduler resumes it or the wake ends it; when
// resumed, call the entry as this Thread under the chain's hold on the entry slot; then unregister and
// report the exit to the scheduler, whose chain is waiting for it.
//
// **It does not take the entry slot**, which the second build slice's version did. The slot is the
// chain's (cmsched.go): held by the implicit Thread when the chain starts inside its callee, and by the
// YIELD arm when it starts there. Taking it here would deadlock the first case on a slot held by a Thread
// parked mid-callee.
//
// **The error crosses goroutines as a value, written before `done` closes.** That is `thread.err` →
// `retire` → `done`'s two-step at Thread scope, and it is the whole of trap transport here: an entry that
// traps returns its trap as an error from `InvokeCMThread` — `invokeIndex` already converts the terminal
// unwind — so there is no panic to carry. A Go panic that is NOT a trap is an engine bug and is left to
// crash, for ADR 0070's reason: converting an embedder's panic into a value is a promise this engine has
// declined to make.
//
// Unregistering BEFORE the report is the reference's `thread_func` ending in
// `task.inst.threads.remove(new_thread.index)` (`task.unregister_thread(new_thread)` until fcdecfa3) before
// the chain continues, which frees the index for the next
// Thread the chain creates — the reuse `switch.reading` measures.
func (t *cmThread) run(s *cmScheduler) {
	defer close(t.done)
	select {
	case <-t.resume:
	case <-t.kill:
		s.tt.remove(t.index)
		return
	}
	_, t.err = t.entry.InvokeCMThread(t.index, interp.I32(t.arg))
	fenceRelease(t) // a fenced task's Thread stops executing here for good (F1)
	s.tt.remove(t.index)
	if errors.Is(t.err, errThreadKilled) {
		return // the wake ended it while parked in a handoff; nothing is waiting for its report
	}
	// **An exit is reported only by a Thread whose chain holds the run slot** (graves #1772 and #1783). A `back` handoff
	// carries the slot, so a report from a Thread that holds none has the scheduler serve, and free, a slot nobody holds:
	// `free`'s receive waited for ever, and Close with it. The test is `releaseRunFor`'s: the slot is this Thread's when
	// its own chain is the instance's run chain, the only chain a created Thread is given (`giveTo`), at whatever depth
	// its own calls re-entered. Nothing waits for a report from a Thread holding no slot: a scheduler waits on `back`
	// only for the holder it last gave the slot to.
	//
	// The two ways found to end holding none:
	//   - #1772: the store's lock ended this Thread's wait, and it was not followed by a re-take (`suspending`);
	//   - #1783: this Thread's call re-entered its instance, and the re-entered task gave the slot on and parked. Close's
	//     sweep killed it there, and a core instance's Close then ended this Thread at a safepoint with its own error
	//     (contract §2 T-5.4), before the kill's error reached the test above. reentrance.wast:786's explicit Thread did
	//     so at the lane's Close.
	//
	// NEUTER, run: report every exit, and TestALockEndedThreadsExitLeavesCloseFree's rows and
	// TestACreatedThreadsExitWithNoSlotLeavesCloseFree do not close within their bounds.
	s.h.mu.Lock()
	held := s.h.runChain == t.chain
	s.h.mu.Unlock()
	if !held {
		return
	}
	select {
	case s.back <- handoff{from: t, exited: true, err: t.err}:
	case <-s.stop:
	}
}

// threadResumeLater implements `canon thread.resume-later` (0x28): `trap_if(not other_thread.suspended())`,
// then `resume_later()` — the named Thread joins the ready queue and runs at the next scheduling point.
func threadResumeLater(tt *threadTable) interp.CanonFunc {
	return func(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) < 1 {
			return nil, fmt.Errorf("component: thread.resume-later: got %d args, want (i)", len(args))
		}
		// An append to the ready queue, which a spawned agent holds no slot to make (#1336, ADR 0130).
		if err := refuseFromAgent(tt.current(c), "thread.resume-later"); err != nil {
			return nil, err
		}
		if err := tt.markReady(uint32(args[0].Bits)); err != nil {
			return nil, err
		}
		tt.noteFencedReady(tt.get(uint32(args[0].Bits)))
		return nil, nil
	}
}

// threadSwitch implements `thread.suspend` (0x29) and the four switching forms (0x2a–0x2d): each gives the
// entry slot up through [cmScheduler.giveBack] and returns `[0]` when the calling Thread is resumed.
//
// The reference, per form (`definitions.py`, `canon_thread_*` and `Thread`'s methods of the same names):
//
//	suspend               block()                                         -> suspended
//	suspend-then-resume   trap_if(not other.suspended()); switch_to(other) -> suspended
//	yield-then-resume     trap_if(not other.suspended()); start_waiting;  -> ready
//	                      switch_to(other)
//	suspend-then-promote  trap_if(i == thread.index); if other.ready():   -> suspended
//	                      stop_waiting; switch_to(other) else block()
//	yield-then-promote    as above, with start_waiting / yield_           -> ready
//
// `promote`'s `if other.ready(): other.stop_waiting()` is [threadTable.takeReady], a membership test and a
// removal by identity on the ready queue. `yield_` with nothing to promote is `wait_until(lambda: True)`,
// whose immediate-return branch the reference takes half the time; this takes the blocking branch every
// time, as the YIELD arm does, which the reference permits.
//
// **The calling Thread is the carrier's**, read the way `thread.index` reads it, so a created Thread and
// an implicit one are found the same way.
//
// **From any lift, sync included (#970).** A sync callee that suspends with nothing runnable traps, as the
// reference's sync branch does (`trap_if(not candidates)`); `cmScheduler.loop` delivers that trap. Refused
// by name only where there is no component-model Thread at all, for `new-indirect`'s reason.
//
// **`may_leave` is checked at bind**, by the `mayLeaveGuard` every 🧵 built-in is wrapped in (#990), which is each
// form's first line, `trap_if(not ...may_leave)`. This said it was not checked, and not modeled for the async
// built-ins either, for as long after #990 as nobody re-read it.
func threadSwitch(op byte, h *asyncHandles, tt *threadTable) interp.CanonFunc {
	name := threadBuiltinNames[op]
	return func(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		self := tt.current(c)
		if self == nil {
			return nil, fmt.Errorf("%w: %s outside any component-model Thread — the call did not enter "+
				"through a lift, so there is no Thread to suspend", ErrUnsupportedForm, name)
		}
		if err := refuseFromAgent(self, name); err != nil {
			return nil, err // a handoff carries the slot, which a spawned agent does not hold (#1336, ADR 0130)
		}
		var target uint32
		if op != 0x29 {
			if len(args) < 1 {
				return nil, fmt.Errorf("component: %s: got %d args, want (i)", name, len(args))
			}
			target = uint32(args[0].Bits)
		}
		next, state, err := tt.switchTarget(op, name, self, target)
		if err != nil {
			return nil, err
		}
		if err := tt.scheduler(h).giveBack(c, self, next, state); err != nil {
			return nil, err
		}
		return []interp.Value{interp.I32(0)}, nil
	}
}

// threadYield implements `canon thread.yield` (0x0c, #1672): the calling Thread waits on a readiness that always
// holds, so it gives the run slot up, and returns `[0]` once it has taken the slot back.
//
// The reference (`definitions.py`):
//
//	def canon_thread_yield():
//	  thread = current_thread()
//	  trap_if(not thread.task.inst.may_leave)
//	  thread.yield_()
//	  return [0]
//
// and `Thread.yield_` is `wait_until(lambda: True)`: a wait, which either returns at once or blocks so `Store.tick`
// can choose among the ready Threads. This takes the blocking branch every time, through the waits' own path
// (`suspending`), which the reference permits. **A wait, not a switch's handoff** ([cmScheduler.giveBack]): a handoff
// carries the slot to the scheduler and back, so only the ready queue could run in between, and a callback task's
// re-entry from its YIELD arm waits for the slot itself. A sync-typed task holds no `exclusive_thread`, so in the
// reference that task's Thread is ready during the yield (`during-sync-scheduling-candidates.wast:235`). The wait
// gives the slot to the scheduler where the instance has one, so the queue runs too, and otherwise frees it; the
// re-take is by contention, behind whoever was waiting.
//
// **It is 🔀, not 🧵**, so it binds from `asyncBuiltinFunc` under `gate:async`. `may_leave` is checked at bind, by
// `mayLeaveGuard`, as for every async built-in. A caller with no Thread record, and a free instance's spawned agent,
// take the waits' own arms for them, which for a readiness that holds return at once.
//
// **A callee's Thread that waits on this instance's fence gets its turn** (#1758). Such a Thread runs only while this
// instance executes nothing (F1), and its scheduler, refused, registered a kick (`fenceReaderTry`), as
// `thread.resume-later` does when it readies one (`noteFencedReady`). The yield's release
// fires that kick, but the yield's re-take is a few steps and the kicked scheduler's try is many, so the yield won
// every time and the Thread never ran: cancel-targeted-resume.wast:699's caller gives up after 32 yields and traps,
// where wasmtime 49.0.3 runs the Thread. So the yield's wait asks each scheduler its kicks name to run its queue, and
// waits for the reply (`giveTurns`), before it re-takes the slot, as the reference's `Store.tick` would run that ready
// Thread while the yielder is blocked. A kick registered between two yields stands until the next release, so the
// snapshot below sees it. This was declined by name before, at a check of the same list taken at the yield's start,
// which a scheduler slower to re-register than the guest to yield again never tripped: on CI's runners :699 then
// failed, where it declined in 10 of 10 local runs.
//
// NEUTER, run (2026-12-18, darwin/arm64): give no turn (`now` alone), and :699 traps `unreachable` in 9 of 10 lane runs
// and passes in the tenth, the order a race reads.
//
// **So does a callee's segment that waits on this instance's fence as a reader** (#1872): a callback task's YIELD-arm
// re-entry, which waits in `fenceReaderEnter` and registers no kick. The yield's release woke it, and the re-take counted
// a writer again before it ran, so on one P it never ran. The yield counts the readers waiting at its start, and where
// there is one it waits for an admission (`giveReaderTurn`) after the schedulers' turns, before it re-takes the slot.
//
// NEUTER, run (2026-12-18, darwin/arm64): return `[0]` without the wait, and the lane's
// during-sync-scheduling-candidates.wast:74, :235, :305, :405 and :483 hang in 3 of 3 runs: the Thread each yields
// for never runs.
func threadYield(h *asyncHandles, _ *threadTable) interp.CanonFunc {
	ready := func() bool { return true }
	now := func(<-chan struct{}) error { return nil }
	return func(c *interp.CanonCaller, _ []interp.Value) ([]interp.Value, error) {
		h.mu.Lock()
		turns := append([]*asyncHandles(nil), h.fence.kicks...)
		readers, admitted := h.fence.waiting, h.fence.admitted
		h.mu.Unlock()
		wait := now
		if len(turns) > 0 || readers > 0 {
			wait = func(abort <-chan struct{}) error {
				if len(turns) > 0 {
					if err := h.giveTurns(c, turns, abort); err != nil {
						return err
					}
				}
				if readers > 0 {
					return h.giveReaderTurn(c, admitted, abort)
				}
				return nil
			}
		}
		if err := c.Blocking(h.suspending(c, ready, false, wait)); err != nil {
			return nil, err
		}
		return []interp.Value{interp.I32(0)}, nil
	}
}

// giveTurns is a yield's turn for the callee instances whose schedulers a fenced Thread's refusal named (#1758): each
// is asked to run its ready queue, through the request a YIELD arm makes (`s.yield`), and answered once that chain has
// ended. It runs inside the yield's wait, with this instance's slot given up and its writer gone, so a fenced Thread it
// runs is admitted as a reader. Close, a trap in this Thread's task, and the store's lock end it, as they end every wait.
// The reply's own value is the callee scheduler's, not this yield's, and is not read.
//
// **Each request waits for this fence's writers to drain first.** The yield's release hands the slot to this instance's
// scheduler where it has one (`detach`), which counts as a writer until it frees the slot, and a request sent in that
// window found the fence closed and was refused again: :699 then still failed in 2 of 20 lane runs.
//
// NEUTER, run (2026-12-18, darwin/arm64): send each request at once, and :699 fails in 2 of 20 lane runs.
func (h *asyncHandles) giveTurns(c *interp.CanonCaller, turns []*asyncHandles, abort <-chan struct{}) error {
	for _, k := range turns {
		tt := k.threads
		if tt == nil {
			continue
		}
		tt.mu.Lock()
		s := tt.sched
		tt.mu.Unlock()
		if s == nil {
			continue
		}
		for {
			h.mu.Lock()
			open := h.fence.writers == 0
			w := h.fenceWakeLocked()
			h.mu.Unlock()
			if open {
				break
			}
			select {
			case <-w:
			case <-c.Context().Done():
				return c.Context().Err()
			case <-abort:
				return nil
			case <-h.lock.wait():
				return h.lock.locked()
			}
		}
		reply := make(chan error, 1) // capacity 1: an abandoned wait leaves it unread, and the scheduler never blocks on it
		select {
		case s.yield <- reply:
		case <-s.stop:
			continue
		case <-c.Context().Done():
			return c.Context().Err()
		case <-abort:
			return nil // `suspending` returns the abort's error
		case <-h.lock.wait():
			return h.lock.locked()
		}
		select {
		case <-reply:
		case <-s.stop:
		case <-c.Context().Done():
			return c.Context().Err()
		case <-abort:
			return nil
		case <-h.lock.wait():
			return h.lock.locked()
		}
	}
	return nil
}

// noteFencedReady registers this instance with the fence of t's task, when that fence has a writer: t, just made
// ready, runs only once the fenced instance executes nothing (F1), and a yield there gives a turn to the instances its
// fence names (#1758). The scheduler's own refusal registers the same name (`fenceReaderTry`), but only once its
// goroutine has tried, which under load can be after the guest has yielded and found no name to give a turn to.
//
// NEUTER, run (2026-12-18, darwin/arm64): drop the registration, and a probe of cancel-targeted-resume.wast:699's
// component, run 150 times beside three lane loops, needs more than its 32 yields in 25 runs and 2 or more in 87; with
// it, every run needs 1. Without it, the lane run four at a time fails :699 in 6 of 100 runs.
func (tt *threadTable) noteFencedReady(t *cmThread) {
	a := liftTaskOf(t).fenceOf()
	if a == nil || tt.h == nil || a == tt.h {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fence.writers == 0 || slices.Contains(a.fence.kicks, tt.h) {
		return
	}
	a.fence.kicks = append(a.fence.kicks, tt.h)
}

// switchTarget resolves a switching form's operand to the Thread to run next (nil for none) and the state
// the caller gives itself, trapping where the reference traps.
func (tt *threadTable) switchTarget(op byte, name string, self *cmThread, i uint32) (*cmThread, threadState, error) {
	state := threadSuspended
	if op == 0x2b || op == 0x2d {
		state = threadReady
	}
	if op == 0x29 {
		return nil, state, nil
	}
	if (op == 0x2c || op == 0x2d) && i == self.index {
		return nil, 0, &interp.Trap{Reason: fmt.Sprintf("%s: Thread %d cannot promote itself", name, i)}
	}
	other := tt.get(i)
	if other == nil {
		return nil, 0, &interp.Trap{Reason: fmt.Sprintf("%s: no Thread at index %d", name, i)}
	}
	switch op {
	case 0x2a, 0x2b: // *-then-resume: the target must be suspended
		tt.mu.Lock()
		suspended := other.state == threadSuspended
		tt.mu.Unlock()
		if !suspended {
			return nil, 0, &interp.Trap{Reason: fmt.Sprintf("%s: Thread %d is not suspended", name, i)}
		}
		return other, state, nil
	default: // *-then-promote: switch only to a READY target, else a plain suspend or yield
		if tt.takeReady(other) {
			return other, state, nil
		}
		// **A callback task at its YIELD arm that is not waiting there is declined by name, where it would be ready**
		// (#1759). Its arm found no Thread ready, so it re-enters at once (`yieldWait`), with nothing registered
		// for a promote to switch to (`yielding`). In the reference the arm waits, and its Thread is ready while no task
		// holds `exclusive_thread`, so the promote switches to it. Taken as a plain yield here, the promoter resumes
		// first: during-sync-scheduling-candidates.wast:237's sync-typed `run-promote` then finds the callback has not
		// run, and traps. The hold is free there, or held by the target's own re-entry, which waits for the run slot.
		// A promoter that holds it itself is answered as before, since the target is not ready then
		// (switch-to-ready-callback.wast's promoters, each a callback task).
		//
		// NEUTER, run (2026-12-18, darwin/arm64): drop this, and the lane's during-sync-scheduling-candidates:237 fails
		// on `unreachable` in 5 of 5 runs. Drop the
		// hold's test, and switch-to-ready-callback:359 and :361 decline here, where they pass.
		//
		// **A full semaphore with no holder named is the target's own while its take is in flight** (grave #1787). The
		// holder is named only at admission (`enterTask`), so the re-entry's take left the hold held by no one this test
		// knew, and a promote read there took the plain yield and trapped, 1 run in 200 under -race. While the target is
		// `entryTaking` the span is its own, or a leaving holder's that is about to free it, or another entry's unnamed
		// take. The first two are the reference's ready Thread. The third is not, and is declined too, which is a decline
		// where the reference answers, not a wrong answer.
		//
		// NEUTER, run: drop the `entryTaking` arm, and TestAPromoteReadsAYieldArmsReentryAsItsOwn's first iteration reads
		// run-promote's `unreachable` trap in 5 of 5 runs, and in 3 of 3 under -race.
		if t := liftTaskOf(other); other.implicit && t != nil && tt.h != nil {
			tt.h.mu.Lock()
			free := len(tt.h.entrySem) == 0 || tt.h.entryHolder == t || (tt.h.entryHolder == nil && t.entryTaking)
			atArm := t.yieldArm && tt.h.entrySync == nil && free
			tt.h.mu.Unlock()
			if atArm {
				return nil, 0, fmt.Errorf("%w: %s of Thread %d, a callback task's implicit Thread at its YIELD arm, "+
					"which re-enters at once rather than waiting there to be switched to (#1759)",
					ErrUnsupportedForm, name, i)
			}
		}
		return nil, state, nil
	}
}

// current is the calling Thread's record, found by the index the stack carries.
func (tt *threadTable) current(c *interp.CanonCaller) *cmThread {
	i, ok := c.CMThreadIndex()
	if !ok {
		return nil
	}
	return tt.get(i)
}

// threadIndex implements `canon thread.index` (0x26, the reference's `canon_thread_index`): return the
// calling Thread's index.
//
// # Where the index lives, which is `context.get`'s split and not a new one
//
// The reference reads `current_thread().index`. Burroughs has no CM Thread object yet, so the implicit
// Thread's index lives where the async context already does, for the reason that note records: under an
// async (callback) lift it belongs to the **lift task**, because that loop spans several stack-creating
// calls and a per-stack value would change between re-entries; for a sync call the caller **is** a stack,
// so it lives there. Copying a measured placement rather than inventing one.
//
// # This built-in ALLOCATES NOTHING, and that is the repair
//
// The first draft allocated here, on first use, and argued the laziness was harmless because
// registration ORDER only matters once a second Thread exists. The argument was about the wrong thing:
// lazy allocation has no natural free point. The index landed on the per-call stack, the stack died with
// the call, and nothing freed the table entry — so three calls on one instance read **1, 2, 3** where the
// reference gives 1, 1, 1 (`inst.threads.remove` at a Thread's exit, and *"each call to an export
// logically creates a fresh thread"*). Found because `live()` was written for a leak test, flagged unused
// by the linter, and tested rather than deleted.
//
// Registration is now at the lift's entry (`invokeWith` for a sync lift, `newLiftTask` for an async one)
// and the free is in a `defer` on the way out, which is where the reference puts both. This function only
// reads.
//
// **A zero answer is a refusal rather than an index**, because the reference reserves index 0: reaching
// here with no Thread registered means a `thread.index` from somewhere no lift entered, and answering 0
// would hand the guest a number the model cannot produce.
//
// # It reads ONLY the stack carrier, which is what makes a spawned Thread's answer right
//
// The first slice read `h.lift.threadIdx` first and the carrier second. Once `thread.new-indirect`
// exists that is wrong, not merely redundant: a spawned Thread runs with `h.lift` set to the SAME task —
// it belongs to it (`Thread(task, thread_func)`) — so the lift read would answer the implicit Thread's
// index, **1**, for a body the committed `spawn.reading` measures at **2**. Every entry now carries its
// own Thread's index — the callback loop passes `task.threadIdx`, a spawned Thread passes its own — so
// the carrier is the only source.
//
// That also discharges the unlocked-`threadIdx` argument rather than re-arguing it: `task.threadIdx` is
// written once in `newLiftTask`, before the task is published to any other goroutine, and is now read
// only by the loop's own goroutine to pass into `InvokeCMThread`. No other goroutine reads it.
func threadIndex() interp.CanonFunc {
	return func(c *interp.CanonCaller, _ []interp.Value) ([]interp.Value, error) {
		if i, ok := c.CMThreadIndex(); ok {
			return []interp.Value{interp.I32(int32(i))}, nil
		}
		return nil, &interp.Trap{Reason: "thread.index: no component-model Thread is registered for " +
			"this agent, so there is no index to return (the reference reserves 0, so it is not an answer)"}
	}
}
