// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package burroughs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/scttfrdmn/burroughs/internal/interp"
	"github.com/scttfrdmn/burroughs/internal/wasi"
)

// ThreadID names a thread a guest started: contract §2 T-1's tid ([ADR 0152]).
//
// It is the number the spawn door's `(i32) -> (i32)` form returns to the guest, so the host and the guest name a
// thread the same way. A tid is never reused within a run (T-5.5), which is what makes it a safe key for a thread
// that has already ended. The zero ThreadID names no thread.
//
// [ADR 0152]: docs/decisions/0152-a-wasi-preview-1-run-returns-a-handle-that-joins-faults-stops-and-closes-the-threads-its-guest-starts-a-thread-is-named-by-its-tid-a-fault-is-a-method-and-a-join-that-close-wakes-answers-its-threads-own-status.md
type ThreadID uint64

// WASIP1Process is a WASI preview-1 guest started by [WASIP1Config.Start]: its `_start`, and every thread it
// starts through the spawn door (`"burroughs" "spawn"`), with contract §2's join (T-5.2), fault (T-5.3) and
// shutdown (T-5.4), and §3 SP-1's stop and resume, over all of them ([ADR 0152], on Scott's ruling on #657).
//
// **A thread's trap does not end the run.** It is recorded, as [ADR 0071] decided, and read through
// [WASIP1Process.Fault] and [WASIP1Process.Join]. That is where the handle and [WASIP1Config.Run] differ: Run ends on
// such a trap and returns it ([ADR 0156]).
//
// # Its lifecycle
//
// A process runs until [WASIP1Process.Close], which is terminal and owed: the run holds the directories its
// [Preopen]s granted. [WASIP1Config.Run] does what Start, Wait and Close do, in that order, except that a thread's
// trap ends it. After Close every method still answers:
//
//   - Wait gives `_start`'s outcome, as before: [ErrTerminated] if Close ended it, [ErrClosed] if Close came before
//     it began.
//   - Threads is empty, because every status no join was waiting for is dropped at shutdown (T-5.2).
//   - Join is [ErrUnknownThread], except for a Join already waiting when Close ran, which answers its thread's
//     status.
//   - Fault answers as before.
//   - Stop is [ErrClosed], Resume does nothing, and a second Close returns nil.
//
// **Every method is safe from any goroutine, concurrently with every other.**
//
// [ADR 0071]: docs/decisions/0071-t-5-is-live-only-membership-a-bounded-status-record-a-fault-in-two-channels-and-a-sentinel-panic-for-the-terminal-unwind.md
// [ADR 0152]: docs/decisions/0152-a-wasi-preview-1-run-returns-a-handle-that-joins-faults-stops-and-closes-the-threads-its-guest-starts-a-thread-is-named-by-its-tid-a-fault-is-a-method-and-a-join-that-close-wakes-answers-its-threads-own-status.md
// [ADR 0156]: docs/decisions/0156-wasip1config-run-ends-on-the-first-trap-of-a-thread-its-guest-started-by-a-declaration-its-own-spawn-door-makes-while-the-handle-keeps-adr-0071s-answer.md
type WASIP1Process struct {
	p *wasi.Process
}

// Start decodes, validates and instantiates the guest as [WASIP1Config.Run] does, with Run's defaults, and returns
// once its `_start` is running on a goroutine of its own. A refusal, a trap at instantiation, or a preopen that
// cannot be opened is Start's error, classified as Run's is, and nothing is left running.
//
// The returned process must be closed ([WASIP1Process.Close]).
func (c WASIP1Config) Start(wasm []byte) (*WASIP1Process, error) {
	cfg, err := c.wasiConfig(wasm)
	if err != nil {
		return nil, err
	}
	p, err := wasi.Start(cfg)
	if err != nil {
		return nil, publicProcessError(err)
	}
	return &WASIP1Process{p: p}, nil
}

// Wait blocks until `_start` returns, and reports it as [WASIP1Config.Run] does: a `proc_exit` is its code and a nil
// error, a return is 0, and a trap is `(0, *Trap)`. Any number of calls, from any goroutine, get the same answer.
//
// **It does not close.** The threads the guest started run on until they end or [WASIP1Process.Close] ends them.
// That is Run's order too: Run's own Close, after `_start`, is what ends them there.
//
// NEUTER, run (2026-12-03, darwin/arm64): return (0, nil) without waiting, and TestTheHandleJoinsFaultsStopsAndCloses
// fails with "Wait, called before Close, returned (0, <nil>), want _start's end as ErrTerminated", and its after-Close
// row with "Wait returned (0, <nil>), want (0, ErrTerminated) as before".
func (p *WASIP1Process) Wait() (exitCode int, err error) {
	code, err := p.p.Wait()
	if err != nil {
		return 0, publicProcessError(err)
	}
	return code, nil
}

// Threads names the threads the guest started that a [WASIP1Process.Join] can still answer for: every one still
// running, and every one that has ended with a status no Join has taken. In ascending order, which is the order the
// guest started them. The run's own thread, which runs `_start`, is never among them: it is [WASIP1Process.Wait]'s
// subject. After Close it is empty.
//
// NEUTER, run (2026-12-03, darwin/arm64): return nil, and TestTheHandleJoinsFaultsStopsAndCloses fails with "Threads
// named [] after the guest's three spawns, want three threads".
func (p *WASIP1Process) Threads() []ThreadID {
	ids := p.p.Instance().Threads()
	out := make([]ThreadID, len(ids))
	for i, id := range ids {
		out[i] = ThreadID(id)
	}
	return out
}

// Join waits for the thread tid to end, or for ctx to be done, and answers how it ended: contract §2 T-5.2.
//
//   - nil: its entry returned.
//   - [ErrThreadFault] wrapping a [*Trap]: a trap ended it, the same value [WASIP1Process.Fault] gives for the
//     first such thread.
//   - [ErrTerminated]: [WASIP1Process.Close] ended it.
//   - [ErrUnknownThread]: there is no status for tid here. It was never started in this run, its status was
//     already taken by a Join, it was dropped at Close, or tid is the run's own thread.
//   - ctx's error, wrapped, when ctx was done before the thread ended. **An abandoned Join takes nothing**, so a
//     later one still answers.
//
// The status is **taken by the Join that answers it**, so a second Join on the same tid is ErrUnknownThread. That
// is T-5.2's bound: the record exists so that a thread that has ended can still be joined, and the Join is what
// removes it.
//
// NEUTER, run (2026-12-03, darwin/arm64): return nil without joining, and TestTheHandleJoinsFaultsStopsAndCloses fails
// with "Join on the trapping thread returned <nil>, want ErrThreadFault wrapping its unreachable trap".
func (p *WASIP1Process) Join(ctx context.Context, tid ThreadID) error {
	err := p.p.Instance().JoinContext(ctx, interp.ThreadID(tid))
	if err == nil {
		return nil
	}
	err = publicProcessError(err)
	// The engine answers a thread's trap bare. Here it is the thread's, so it reads as Fault's does and never as
	// a trap of the caller's own (ErrThreadFault's reason for existing).
	var tr *Trap
	if errors.As(err, &tr) && !errors.Is(err, ErrThreadFault) {
		return fmt.Errorf("%w: thread %d: %w", ErrThreadFault, tid, tr)
	}
	return err
}

// Fault reports the first trap that ended a thread the guest started, as [ErrThreadFault] wrapping a [*Trap], or
// nil: contract §2 T-5.3's channel that needs no call into the guest. It is never consumed, so it answers the same
// before and after a [WASIP1Process.Join] takes that thread's status, and after Close.
//
// NEUTER, run (2026-12-03, darwin/arm64): return nil, and TestTheHandleJoinsFaultsStopsAndCloses fails with "Fault
// returned <nil>, want ErrThreadFault wrapping the trapping thread's unreachable trap".
func (p *WASIP1Process) Fault() error {
	if err := p.p.Instance().Fault(); err != nil {
		return publicProcessError(err)
	}
	return nil
}

// Stop brings `_start` and every thread the guest started to a safepoint, within deadline, and holds them there:
// contract §3 SP-1's host request, with [Instance.Stop]'s outcomes. It returns nil once none is executing guest
// code, and [ErrStopDeadline] if deadline passed first; **on either, the run is stopped and
// [WASIP1Process.Resume] is owed.** A thread blocked in a host call or a wait counts as stopped without being
// woken (SP-2, SP-4). A Stop while one is in effect is [ErrStopInProgress], and after Close it is [ErrClosed].
//
// **A guest that spawns while the run is stopped is held, not refused**: its spawn waits for Resume, so Stop
// never traps a spawning guest (ADR 0151).
//
// NEUTER, run (2026-12-03, darwin/arm64): return nil without forwarding, and TestTheHandleJoinsFaultsStopsAndCloses
// fails with "a second Stop returned <nil>, want ErrStopInProgress".
func (p *WASIP1Process) Stop(deadline time.Duration) error {
	if err := p.p.Instance().Stop(deadline); err != nil {
		return publicProcessError(err)
	}
	return nil
}

// Resume releases what a [WASIP1Process.Stop] holds. With no stop in effect, and after Close, it does nothing.
//
// NEUTER, run (2026-12-03, darwin/arm64): an empty body, and TestTheHandleJoinsFaultsStopsAndCloses fails at its hang
// guard with "Resume did not release the echo loop within 30s".
func (p *WASIP1Process) Resume() { p.p.Instance().Resume() }

// Close ends the run: `_start` and every thread the guest started, each at its next safepoint or out of its wait
// (contract §2 T-5.4), and waits for them under the engine's bound. It then closes the directories the run's
// [Preopen]s opened. It returns [ErrCloseIncomplete], naming what was still running, if the bound passed first. A
// stop in effect is absorbed. A second Close returns nil.
//
// **A thread blocked reading a [WASIP1Config.Stdin] that does not deliver is ended too** ([ADR 0157]): the read waits
// on the run's shutdown as well as on the source. The source's own Read is left running until it returns, and what it
// returns then reaches no one: at most one read, of one iovec, that the guest never received.
//
// **So is a thread blocked writing a [WASIP1Config.Stdout] or [WASIP1Config.Stderr] that does not accept, or opening
// or reading a FIFO in a [Preopen]** ([ADR 0158]). This said a blocked stdio write was the one case Close could not
// end, until ADR 0158 gave the write the read's shape: the call waits on the run's shutdown as well as on the writer.
// The writer's own Write is left running until it returns, with the whole of the one iovec it was given, and a FIFO's
// open or read likewise. Every preview-1 function that can wait outside the engine is in `internal/testenv`'s census
// (`TestEveryBlockingHostCallIsInterruptibleByShutdown`), with how Close reaches it.
//
// **One case is named rather than ended** (contract §2 T-5.4). A path in a [Preopen] that `Stat`s as a regular file or
// a directory, and is swapped for a FIFO before its `path_open`, is opened on the agent's thread. If Close comes while
// that open waits, Close waits out the engine's bound and returns [ErrCloseIncomplete] naming the thread. That is ADR
// 0158's swap window.
//
// NEUTER, run (2026-12-03, darwin/arm64): return nil without forwarding, and TestTheHandleJoinsFaultsStopsAndCloses
// fails with "after Close, Threads still names [4]: Close did not end the echo loop".
//
// [ADR 0157]: docs/decisions/0157-a-preview-1-fd-read-on-stdin-waits-on-its-context-while-a-goroutine-reads-only-what-it-asked-for-so-close-ends-a-thread-parked-there-and-a-cancelled-read-keeps-its-bytes.md
// [ADR 0158]: docs/decisions/0158-every-preview-1-host-call-that-can-wait-outside-the-engine-waits-on-its-context-while-a-goroutine-makes-the-call-and-a-census-keyed-by-host-function-says-how-shutdown-reaches-each.md
func (p *WASIP1Process) Close() error {
	if err := p.p.Close(); err != nil {
		return publicProcessError(err)
	}
	return nil
}

// publicProcessError is [publicWASIError] with one arm ahead of it, for a preview-1 run's errors, through the handle
// ([ADR 0152]) and through [WASIP1Config.Run] ([ADR 0156]): **a host trap is a [*Trap].**
//
// A host function's error is what the guest sees as a trap (`interp.ErrHostTrap`). In preview 1 that is the spawn
// door's runtime refusals, such as a spawn over an unshared memory, and a spawned thread's `proc_exit` (ADR 0090).
// Run let them cross unclassified (grave #1475's record of G1) until ADR 0156 gave it this classifier, which ADR
// 0152 named as Run's own slice's. Here each is a *Trap whose Reason is the engine's own host-trap text, and, when it
// ended a thread the guest started, [ErrThreadFault] wrapping that *Trap, as an engine trap would be. An engine trap
// is left to publicWASIError, which already answers it.
//
// [ADR 0156]: docs/decisions/0156-wasip1config-run-ends-on-the-first-trap-of-a-thread-its-guest-started-by-a-declaration-its-own-spawn-door-makes-while-the-handle-keeps-adr-0071s-answer.md
//
// NEUTER, run (2026-12-03, darwin/arm64): return publicWASIError(err) alone, and TestTheHandleReportsAHostTrapAsATrap
// fails with "Wait's error is not a *Trap: (0, wasi: _start: host function trapped: burroughs: spawn needs a shared
// memory: …)". TestTheHandleJoinsFaultsStopsAndCloses passes under it: an engine trap never needed this arm.
//
// [ADR 0152]: docs/decisions/0152-a-wasi-preview-1-run-returns-a-handle-that-joins-faults-stops-and-closes-the-threads-its-guest-starts-a-thread-is-named-by-its-tid-a-fault-is-a-method-and-a-join-that-close-wakes-answers-its-threads-own-status.md
func publicProcessError(err error) error {
	var it *interp.Trap
	if !errors.As(err, &it) {
		if reason, ok := hostTrapReason(err); ok {
			tr := &Trap{Reason: reason}
			if errors.Is(err, interp.ErrThreadFault) {
				return fmt.Errorf("%w: %w", ErrThreadFault, tr)
			}
			return tr
		}
	}
	return publicWASIError(err)
}

// hostTrapReason answers the engine's host-trap text, `host function trapped: …`, for an error that carries
// `interp.ErrHostTrap`: err's own text from the sentinel's on, which drops the stage and thread prefixes wrapped
// around it. **The classification is the chain's** (`errors.Is`); only the reason, which is text, is cut from text.
// So no hand-rolled walk of the tree reimplements the function that already asks the question.
func hostTrapReason(err error) (string, bool) {
	if !errors.Is(err, interp.ErrHostTrap) {
		return "", false
	}
	msg := err.Error()
	if i := strings.Index(msg, interp.ErrHostTrap.Error()); i >= 0 {
		return msg[i:], true
	}
	return msg, true
}
