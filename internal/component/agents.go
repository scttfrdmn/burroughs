// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"context"
	"errors"
	"fmt"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// A component instance's spawned agents (#1336, ADR 0130, on Scott's ruling 1 on #1332: D-F3 = (b)).
//
// # What an agent is here
//
// A spawned agent is an `interp` spawned thread (§2 T-1): OS-locked, with its own T-6 globals, a member of its core
// instance's world, ended by that instance's `Close`. In a component it is also **a thread of its spawner's task**:
// a `cmThread` with `agent` set, whose `task` and `owner` are its spawner's, registered in the instance's Thread
// table, its index carried on its own stack. So every built-in it calls finds its own record, as a lift's implicit
// Thread's calls find theirs.
//
// # Two disciplines, chosen by the instance
//
//   - **A free instance** (`asyncHandles.agentsRunFree`: its canonical memory is shared) runs its agents outside the
//     run slot. They execute guest code in parallel with the slot's holder and with one another, wait without
//     giving a slot up (`threadTable.agentWait`), and open in-host windows of their own (`cmThread.window`).
//   - **Every other instance** keeps ADR 0101 exactly. An agent takes the run slot at entry as a chain of its own,
//     gives it up where the reference suspends, as any slot holder does, and releases it at exit.
//
// # Who starts one
//
// `asyncHandles.spawnAgent` is the mechanism. A guest reaches it through the component spawn door,
// `burroughs:threads/spawn@0.1.0#spawn` (spawndoor.go, #1337, ADR 0131), which starts the importing core instance's
// `mstart`. This said until #1337 that no guest reached it, which was true while E2's witnesses, which call it from a
// test host import, were its only callers.

// freeAgent returns rec when it is a spawned agent of a free instance, which holds no slot and has its own in-host
// window, and nil otherwise: for a slot holder, for no record, and for every agent of an instance that keeps ADR
// 0101.
func (h *asyncHandles) freeAgent(rec *cmThread) *cmThread {
	if rec == nil || !rec.agent || !h.agentsRunFree {
		return nil
	}
	return rec
}

// freeAgentOf is freeAgent for the caller c's record, found by the index its stack carries.
func (h *asyncHandles) freeAgentOf(c *interp.CanonCaller) *cmThread {
	if h.threads == nil {
		return nil
	}
	return h.freeAgent(h.threads.current(c))
}

// noteCanonMemory records one canonical memory option the walk admitted, and re-derives whether the instance is
// free: at least one shared canonical memory, which only `gate:cm-shared-memory` admits (ADR 0129), and no
// unshared one. **An instance with both is not free**, because its agents could lower into the unshared memory in
// parallel, which is a race on a memory no agent shares (ADR 0130's §1).
func (w *walker) noteCanonMemory(shared bool) {
	if w.async == nil {
		return // a walk with no async table (`Component.instantiate`'s) runs no agent
	}
	m := &w.async.canonMemories
	if shared {
		m.shared++
	} else {
		m.unshared++
	}
	w.async.agentsRunFree = m.shared > 0 && m.unshared == 0
}

// spawnAgent starts an agent at the core export `entry` of `core`, with argument `arg`, as a thread of the
// calling Thread's task (ADR 0130's §2). It returned the agent's `interp` thread id until #1337, whose door, its one
// production caller, returns none (`func(arg: u32)`), so nothing read it.
//
// **Refused by name with no caller record**: a core-level call that bypassed the component has no task for the
// agent to join, for `thread.new-indirect`'s reason. **And on a locked store**: no thread of a trapped instance
// starts (ADR 0105).
//
// The record is registered before the agent's goroutine starts, so the agent is a sync-tail candidate from the
// moment it exists, and a spawn the interp refuses leaves the table as it found it.
func (h *asyncHandles) spawnAgent(c *interp.CanonCaller, core *interp.Instance, entry string, arg int32) error {
	tt := h.threads
	var parent *cmThread
	if tt != nil {
		parent = tt.current(c)
	}
	if parent == nil {
		return fmt.Errorf("%w: an agent spawned outside any component-model Thread: the call did not enter "+
			"through a lift, so there is no task for the agent to be a thread of (ADR 0130)", ErrUnsupportedForm)
	}
	if err := h.lock.locked(); err != nil {
		return err
	}
	rec := &cmThread{agent: true, state: threadRunning, task: parent.task, owner: parent.owner}
	rec.chain = &rec.ownChain
	idx := tt.add(rec)
	free := h.agentsRunFree
	hooks := interp.AgentHooks{
		// NEUTER, run: carry 0, and TestAgentsOfASharedMemoryInstanceExecuteAtOnce's agents trap at thread.index
		// ("no component-model Thread is registered for this agent"), so run never joins them.
		CMThread: idx,
		Exit:     func(err error) error { return tt.agentEnded(h, rec, free, err) },
	}
	if !free {
		// ADR 0101 exactly: the agent is one more chain of the instance, and takes the slot before its first guest
		// instruction. The wait is abandoned on the agent's context, which Close cancels.
		//
		// NEUTER (ADR 0130's rollback): set this arm for a free instance too, and
		// TestAgentsOfASharedMemoryInstanceExecuteAtOnce reads one executing agent, its spawned agents parked here.
		hooks.Enter = func(ctx context.Context) error {
			if !h.acquireRun(rec.chain, rec, ctx.Done()) {
				return fmt.Errorf("%w: Close ended it while it waited for the run slot", errThreadKilled)
			}
			return nil
		}
	}
	if _, err := core.SpawnAgent(entry, arg, hooks); err != nil {
		tt.remove(idx)
		return err
	}
	return nil
}

// agentEnded is an agent's Exit hook, on its own goroutine: release a slot its chain holds (an ADR 0101 instance's),
// unregister it, and route a trap to its owner, as a created Thread's trap is routed (ADR 0101's Option A, point
// 7), which locks the store (ADR 0105). It returns the error the agent's thread retires with.
//
// **An end Close caused is not a trap**: the agent was ended, and an instance being closed has nobody to report
// to. It is returned as it came.
//
// **An end it routes ends the core instance's agents** (#1357, ADR 0132). The store is locked by then, so the instance
// is over, but a thread parked in `memory.atomic.wait32` is reached by neither the lock nor `routeFault`'s abort of a
// component-model wait: run, parked so, never returned after an agent's `wasi:cli/exit` or trap. The routed error is
// returned as an agentEndsInstance, which declares the end the instance's, so `interp`'s `world.retire` requests ADR
// 0090's teardown: every live thread of the agent's core instance is cancelled, and a parked wait is trapped out of.
// An exit comes here too, because a host function's error is a host trap.
func (tt *threadTable) agentEnded(h *asyncHandles, rec *cmThread, free bool, err error) error {
	if !free {
		h.releaseRunFor(rec.chain) // releases only a slot this chain holds (Option A)
	}
	tt.remove(rec.index)
	if !isTrap(err) || agentEndedByTeardown(err) {
		return err
	}
	h.mu.Lock()
	closing := h.hostWaitsStopped
	h.mu.Unlock()
	if closing {
		return err
	}
	tt.routeFault(rec.owner, err)
	// NEUTER, run: return err, and TestAnAgentsExitOrTrapEndsARunParkedInAFutexWait's rows (a) and (b) hang in 10 of
	// 10 runs each, run parked in interp.(*memory).wait. The root package's
	// TestComponentConfigRunEndsWhenAnAgentExitsOrTraps reads 5 of 5 Runs not returning in each of the same rows, and
	// cmd/burroughs's TestRunEndsWhenAComponentsAgentExitsOrTraps reads neither run ending within 10s.
	return agentEndsInstance{err: err}
}

// agentEndsInstance is an agent's end that agentEnded routed as a fault, as the error its `interp` thread retires
// with (#1357, ADR 0132). It declares interp.InstanceEnder, which is what `world.retire` reads to request the
// teardown, so the declaration is this package's and `interp` infers nothing from a trap: a core instance outside a
// component keeps ADR 0071's answer to a spawned thread's trap unless its embedder declares otherwise, as
// `internal/wasi`'s `Run` does (ADR 0156).
//
// Its text is the routed error's and it unwraps to it, so the fault `interp.Instance.Fault` reports, and the error
// a call the teardown ended returns (`world.guestExitCause`), keep their chains: errors.As still finds the exitError
// or the *interp.Trap, and errors.Is still finds interp.ErrHostTrap. That chain is also what lets `storeLock.finish`
// read the cause as the call's own trap, which it is: the agent's trap was routed to run as its owner.
type agentEndsInstance struct{ err error }

func (e agentEndsInstance) Error() string { return e.err.Error() }

// Unwrap is the routed error.
//
// NEUTER, run: return nil, and TestAnAgentsExitOrTrapEndsARunParkedInAFutexWait's row (b) reads
// "component instance is locked: an earlier trap ended it, …: unreachable (trap)" in 10 of 10 runs: `storeLock.finish`
// no longer finds the lock's trap in run's error, so it relabels run's own routed trap as a lock refusal. Rows (a)
// and (c) still exit 7, because the lock refusal wraps the trap, which holds the exitError.
func (e agentEndsInstance) Unwrap() error { return e.err }

// EndsInstance declares that the agent's end ends its core instance (interp.InstanceEnder).
func (agentEndsInstance) EndsInstance() {}

var _ interp.InstanceEnder = agentEndsInstance{}

// agentEndedByTeardown reports an agent's end that Close, a wake, or another call's trap caused, rather than a trap
// of its own.
func agentEndedByTeardown(err error) bool {
	return errors.Is(err, errThreadKilled) || errors.Is(err, interp.ErrTerminated) ||
		errors.Is(err, ErrInstanceLocked) || errors.Is(err, context.Canceled)
}

// agentWait is a free agent's wait (ADR 0130's §3): the reference's `wait_until`, with no slot to give up.
//
// It is marked as a slot holder's wait is, so the instance's other machinery reads it the same way:
//   - **the sync tail** counts its `ready_func` (`waitReady`) and, while it waits, does not count it as executing.
//     The tail is evaluated here, because this agent may have been a blocked sync task's last candidate, as it is
//     at a slot holder's wait;
//   - **a trap of its owner, and Close,** end it through `waitAbort` (`killParked`, `syncTail`), and it returns the
//     abort's error.
//
// **It never ends its task's first segment** (F0): that is the implicit Thread's segment, and another thread of the
// task blocking does not end it.
func (tt *threadTable) agentWait(h *asyncHandles, a *cmThread, ready func() bool, judged bool, fn func(abort <-chan struct{}) error) error {
	tt.mu.Lock()
	a.state = threadWaiting
	a.waitAbort = make(chan struct{})
	a.abortErr = nil
	a.waitReady = ready
	a.waitJudged = judged
	abort := a.waitAbort
	tt.mu.Unlock()
	tt.syncTail(h)
	// The agent is marked and holds no slot, so the store may now be at rest (ADR 0178).
	//
	// NEUTER, run: drop this ask, and nothing fails. No witness has a spawned agent's wait as the store's last rest,
	// and a missing ask costs a hang, never a false verdict.
	h.askDeadlock()
	err := fn(abort)
	tt.mu.Lock()
	aborted := a.state != threadWaiting
	if !aborted {
		a.state = threadRunning
	}
	abortErr := a.abortErr
	tt.mu.Unlock()
	if aborted {
		return abortErr
	}
	return err
}

// refuseFromAgent refuses a 🧵 form that appends to the ready queue or hands control off, called by a spawned agent
// (ADR 0130's §5, row 4). Those forms are the scheduler's handoffs, which carry the run slot, and an agent is not a
// Thread the scheduler resumes. Refusing them keeps `kick`'s argument whole: every append is made under the slot.
// `thread.index` is not refused.
func refuseFromAgent(rec *cmThread, name string) error {
	if rec == nil || !rec.agent {
		return nil
	}
	return fmt.Errorf("%w: %s called by a spawned agent, which is a thread of its task but not a component-model "+
		"Thread the scheduler resumes (#1336, ADR 0130)", ErrUnsupportedForm, name)
}

// offAgentHeap is the guest heap of a result store applied off its agent's own goroutine, which a free instance
// does (ADR 0130's §3). Its writes are guestHeap's. Its `Realloc` is refused by name: `cabi_realloc` runs on the
// lowering agent's stack, which may be executing guest code on another goroutine at this moment.
//
// NEUTER, run: have Realloc return a pointer (0) instead of the refusal, and
// TestALateReallocStoreInAFreeInstanceIsRefusedByName's late string is stored and its call returns 4.
type offAgentHeap struct{ guestHeap }

func (offAgentHeap) Realloc(_, _, _, _ int) (int, error) {
	return 0, fmt.Errorf("%w: a result store applied off its agent's goroutine would call cabi_realloc on a stack "+
		"that agent may be executing on; in an instance whose canonical memory is shared, a late store that "+
		"lowers a string or a list is refused (#1336, ADR 0130)", ErrUnsupportedForm)
}
