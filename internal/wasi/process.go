// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package wasi

import (
	"sync"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// Process is one guest run whose `_start` runs on a goroutine of its own, so that the caller holds the run's
// instance while the guest executes: the engine half of `WASIP1Config.Start` ([ADR 0152]).
//
// **[Run] does what [Start], [Process.Wait] and [Process.Close] do, in that order**, and the two share every step
// (`prepare`, `instantiateGuest`, `invokeStart`) but the goroutine. What the split adds is the time between them: the caller
// can join, stop and fault-check the threads the guest starts while `_start` runs, and can end the run before
// `_start` would.
//
// **Except for a thread's fault** ([ADR 0156]): Run's door declares it to end the run, and Run reads `Fault` once
// `_start` has ended. A Process's door declares nothing, so its run goes on after a thread's trap ([ADR 0071]).
//
// [ADR 0071]: ../../docs/decisions/0071-t-5-is-live-only-membership-a-bounded-status-record-a-fault-in-two-channels-and-a-sentinel-panic-for-the-terminal-unwind.md
// [ADR 0152]: ../../docs/decisions/0152-a-wasi-preview-1-run-returns-a-handle-that-joins-faults-stops-and-closes-the-threads-its-guest-starts-a-thread-is-named-by-its-tid-a-fault-is-a-method-and-a-join-that-close-wakes-answers-its-threads-own-status.md
// [ADR 0156]: ../../docs/decisions/0156-wasip1config-run-ends-on-the-first-trap-of-a-thread-its-guest-started-by-a-declaration-its-own-spawn-door-makes-while-the-handle-keeps-adr-0071s-answer.md
type Process struct {
	in *interp.Instance
	h  *host

	// done is closed once `_start` has returned, and code and err are written before it closes, so a reader
	// that has received from done reads them without a lock.
	done chan struct{}
	code int
	err  error

	// roots closes the run's directory handles once (ADR 0091), on the first Close.
	roots sync.Once
}

// Start decodes, validates and instantiates the guest as [Run] does, with Run's defaults, and returns once its
// `_start` has been started on a goroutine of its own. A refusal before that, or a trap at instantiation, is
// Start's error, with Run's stage sentinels, and nothing is left open.
//
// # The goroutine
//
// It is the one `go` statement in this package, authorised by ADR 0152 in `internal/testenv`'s census
// (`TestEveryEngineGoroutineIsAtASiteADecisionAuthorises`). It is not a T-1 agent: it is Run's `Invoke("_start")`,
// moved off the caller's goroutine so that Start can return, and it runs guest code only as the instance's own
// thread, as Run's caller does. It ends when `_start` returns, traps or is ended by `Close`, and
// [Process.Close] waits for it whenever the instance's own `Close` completed.
func Start(cfg Config) (*Process, error) {
	m, h, err := prepare(cfg)
	if err != nil {
		return nil, err
	}
	// No hooks: a thread's fault is recorded and the run goes on, ADR 0071's answer, which the handle keeps (ADR 0156).
	//
	// NEUTER, run (2026-12-04, darwin/arm64): runDoorHooks here, as Run's door has, and the root package's
	// TestTheHandleJoinsFaultsStopsAndCloses fails with "the echo loop never echoed its first line within 30s": its
	// trapping thread ended the run.
	in, err := instantiateGuest(m, h, interp.AgentHooks{})
	if err != nil {
		h.closeRoots()
		return nil, err
	}
	p := &Process{in: in, h: h, done: make(chan struct{})}
	go func() {
		defer close(p.done)
		// NEUTER, run (2026-12-03, darwin/arm64): invokeStart not called here, and the root package's
		// TestTheHandleJoinsFaultsStopsAndCloses fails at its first hang guard with "the guest never wrote its spawned
		// line within 30s".
		p.code, p.err = invokeStart(in)
	}()
	return p, nil
}

// Instance is the run's engine instance, which the public handle forwards `Threads`, `JoinContext`, `Fault`,
// `Stop` and `Resume` to.
func (p *Process) Instance() *interp.Instance { return p.in }

// Wait blocks until `_start` returns and reports it as [Run] does: a `proc_exit` is the code and a nil error, and
// anything else that ended `_start` is `(0, err)`. Any number of calls, from any goroutine, get the same answer.
// It does not close: the guest's other threads run on until they end or [Process.Close] ends them, which is Run's
// order too.
func (p *Process) Wait() (int, error) {
	<-p.done
	return p.code, p.err
}

// Close ends `_start` and every thread the guest started, waits for them under the engine's bound
// (`interp.Instance.Close`), and then closes the run's directory handles.
//
// **It waits for `_start`'s goroutine only when the instance's own Close completed.** A nil there means no guest
// code is executing and no host call is in flight, so the goroutine has left `Invoke` or will be refused at its
// first safepoint, and it ends at once. After the bound passed, a host call may still be running, and the
// goroutine with it, so Close returns the engine's error rather than waiting on a host function it cannot end.
// The directory handles are closed either way, as Run closes them after its own Close whatever that returned.
func (p *Process) Close() error {
	err := p.in.Close()
	if err == nil {
		<-p.done
	}
	p.roots.Do(p.h.closeRoots)
	return err
}
