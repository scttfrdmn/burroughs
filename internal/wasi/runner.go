// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package wasi

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	bin "github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/interp"
	"github.com/scttfrdmn/burroughs/internal/validate"
)

// The stages a run can fail at, one sentinel each, so that the public layer can classify a failure by
// where it happened (grave [#1475](https://github.com/scttfrdmn/burroughs/issues/1475)).
//
// **The text is unchanged, and the identity is new.** Each stage used to be a prefix in a format string,
// `"wasi: decode: %w"`, so the stage was readable and not matchable: `WASIP1Config.Run` returned a decode
// failure that was none of the public sentinels, and the CLI exited a preview-1 trap with 1. Each prefix is
// now its sentinel's text, wrapped as `"%w: %w"`, so every message reads as it did.
//
// The public classifier reads two of them: a decode failure and a validation failure have no engine
// identity in common, so the stage is the only thing that says which one a message came from. The other
// three are classified by the engine's own identities, which they also carry: `interp.ErrLinkFailed` for a
// link refusal, including the spawn door's, and `*interp.Trap` for a trap at instantiation or in `_start`.
// A preopen that cannot be opened carries no stage. It is the invocation's own failure, not the module's.
var (
	ErrDecode      = errors.New("wasi: decode")
	ErrValidate    = errors.New("wasi: validate")
	ErrLink        = errors.New("wasi: link")
	ErrInstantiate = errors.New("wasi: instantiate")
	ErrStart       = errors.New("wasi: _start")
)

// Config is one guest run: the module bytes and its standard-stream and startup environment.
//
// Internal-only for this slice — the public embedder API is deferred to its own decision because it is
// public API surface (ADR 0080, decision 7). A zero Config runs with `program` as argv[0], no
// environment, and the process's own stdout/stderr.
type Config struct {
	Wasm     []byte    // the guest module
	Args     []string  // argv; defaults to {"program"}
	Env      []string  // "KEY=VALUE" pairs; defaults to none
	Stdin    io.Reader // fd 0; defaults to os.Stdin
	Stdout   io.Writer // defaults to os.Stdout
	Stderr   io.Writer // defaults to os.Stderr
	Preopens []Preopen // granted directories; empty means no filesystem access (decision 0083)

	// Features is the decoder feature set for this run; nil means [GuestFeatures]. ADR 0088's
	// caller-supplied capability set, one layer down — the public layer resolves *names* to this
	// resolved set, so this field is never a place where a typo passes.
	//
	// **A pointer, because a zero `bin.Features` is all-gates-off and that is NOT this path's
	// default.** `GuestFeatures()` is `DefaultFeatures()`, which has SIMD and relaxed SIMD on, so a
	// value field could not distinguish "the caller asked for nothing" from "the caller asked for
	// everything off" — and the second reading would silently narrow every existing run.
	Features *bin.Features
}

// Preopen grants the guest a directory: Host is the directory on the host, Guest the name the guest
// sees for it. The grant is explicit — there is no default preopen, so a guest reaches only what a
// Preopen names (decision 0083, the capability model).
type Preopen struct {
	Host  string
	Guest string

	// Writable makes this grant a **scratch** directory (ADR 0091): the guest may create, write,
	// unlink and remove beneath it. **The zero value is read-only**, which is the whole point of
	// putting the bit here rather than on the host — a `Preopen{Host: h, Guest: g}` written before
	// this field existed, or by a caller who has not heard of it, grants exactly what it granted
	// before.
	//
	// Writes are confined by an `*os.Root` opened per writable grant, not by path arithmetic: ADR
	// 0083's `resolveUnder` checks containment on the *resolved* path through `EvalSymlinks`, which
	// requires the target to **exist**, so it cannot resolve a path being created. `os.Root` does the
	// confinement with `openat`, which is why this field needs no companion "confinement mode".
	Writable bool
}

// GuestFeatures is the decoder feature set for a Go `wasip1` guest: the default proposals (which have
// `Threads` off), because a measured Go guest uses bulk memory and reference types — always-on
// baseline — and **no wasm atomics or shared memory** (ADR 0080's finding 2). A guest that decodes
// under this set needs no threads feature, which is the checkable form of "`gate:threads` is not
// load-bearing for this workload."
//
// **Narrowed 2026-09-20: that is true of a STOCK Go guest and false of the Phase 4 fork's.** Under
// `GOEXPERIMENT=burroughsspawn` the fork emits a guest with a **shared memory and atomics** — it has a
// spawn door and real Ms — so it does **not** decode under this set, and `gate:threads` **is**
// load-bearing for it. The sentence above is kept because it remains true of the population it was
// measured on; what it lacked was the qualifier. Same shape as ADR 0088's occasion one path over: a
// hardcoded `DefaultFeatures()` refusing the fork's atomics, found by building the fork rather than by
// re-reading the code.
//
// Not a defect in ADR 0080 and not a reason to widen this set: a stock guest needs no threads feature,
// and widening would enable the 0xFE region for every WASIP1 run on a default-off gate. The fork's
// harness supplies its own feature set instead (ADR 0088's shape, one layer down).
//
// **And since 2026-09-22 (#813) a CALLER can supply one here too** — [Config.Features], ADR 0088's
// append. That does not widen this function: it stays the default for a caller who asks for nothing,
// which is the sentence above still doing its job. What changed is that *"the fork's harness supplies
// its own feature set instead"* is no longer the only route; the public path is now a route as well,
// and the consequence is recorded where it bites rather than here — see [host.mu], because this set
// having `Threads` off is what used to make the fd table's lock unnecessary.
//
// **Two later facts, recorded here because every paragraph above predates both.** `gate:threads` has
// defaulted on since v0.10.0 (ADR 0106), so this set has had `Threads` on since then, and the first
// paragraph's *"which have `Threads` off"* describes the set as it was. And since ADR 0166 a caller can
// supply `FeatureStackSwitching` on the public path, which opens stack switching, GC and exception
// handling for that decode. This function stays the default and opens none of them.
func GuestFeatures() bin.Features { return bin.DefaultFeatures() }

// newHost builds the per-run host from a config, setting EVERY field whose absence is not a valid state.
//
// **It exists because a hand-built `host` can omit one and the symptom surfaces in another subsystem**
// ([#815](https://github.com/scttfrdmn/burroughs/issues/815)). A recon harness omitted `start`; the zero
// `time.Time` makes the monotonic clock `time.Since(time.Time{}).Nanoseconds()` — about 2025 years in
// nanoseconds, which **overflows int64** — and a released-Go `sync.test` then failed one of that package's
// own fairness tests 5/5 deterministically with `can't acquire Mutex in 10 seconds`, while the same test
// passed on wasmtime. That test is named in #815; naming it here would read as a citation to a control in
// this repository, which it is not.
// Four hypotheses aimed at the engine's timer path were refuted before the instrument was suspected.
//
// So the required set is stated once, here, and tests construct hosts through this rather than beside it.
// It does not call `initFDs`: preopen resolution can fail, and a constructor that returns no error cannot
// report that — so the two steps stay separate and the caller handles the one that can fail.
//
// **`Stdout` and `Stderr` naming one writer are one stream** (ADR 0158), so two agents writing it through fd 1 and
// fd 2 take one turn rather than making two concurrent `Write`s of one value.
//
// NEUTER, run (2026-12-04, darwin/arm64): build stderr's stream whatever it names, and
// TestOnlyAWriterThatCannotBlockIsWrittenOnTheAgentsGoroutine fails with "one writer as both: stdout and stderr are one
// stream = false, want true". Drop `sameWriter`'s type check for a bare `==`, and its uncomparable row panics with
// "runtime error: comparing uncomparable type wasi.uncomparableWriter".
func newHost(cfg Config) *host {
	stdout := newWriteStream(cfg.Stdout)
	stderr := stdout
	if !sameWriter(cfg.Stdout, cfg.Stderr) {
		stderr = newWriteStream(cfg.Stderr)
	}
	return &host{
		args:   cfg.Args,
		env:    cfg.Env,
		stdin:  newReadStream(cfg.Stdin),
		stdout: stdout,
		stderr: stderr,
		start:  time.Now(),
	}
}

// runModule instantiates a decoded module against a prepared host and invokes `_start`. Split out of
// [Run] so a test can supply its own host and read its counters afterwards — the refusal witnesses need
// to see `refusalsForTest`, which `Run` has no way to expose — without duplicating this body, which is
// the shape that lets a test path drift from the real one.
//
// **It ends on the first trap of a thread the guest started** ([ADR 0156], Scott's ruling on #1474): its door is
// given `runDoorHooks`, and the backstop below reads the fault `_start`'s end did not report.
//
// [ADR 0156]: ../../docs/decisions/0156-wasip1config-run-ends-on-the-first-trap-of-a-thread-its-guest-started-by-a-declaration-its-own-spawn-door-makes-while-the-handle-keeps-adr-0071s-answer.md
func runModule(m *bin.Module, h *host) (int, error) {
	in, err := instantiateGuest(m, h, runDoorHooks)
	if err != nil {
		return 0, err
	}
	// `Close` ends every spawned agent and waits for it (T-5.4), so a guest whose `_start` returns, or whose
	// `proc_exit` ends the instance (ADR 0090), leaves no agent running after this returns.
	defer in.Close()

	if beforeStartForTest != nil {
		beforeStartForTest(in)
	}
	code, err := invokeStart(in)
	if afterStartForTest != nil {
		afterStartForTest(in)
	}
	return faultAtStartsEnd(in, code, err)
}

// runDoorHooks are what [Run]'s spawn door gives every agent its guest starts ([ADR 0156]): an Exit hook that
// declares the agent's fault to end the run. [Start]'s door gives none.
//
// [ADR 0156]: ../../docs/decisions/0156-wasip1config-run-ends-on-the-first-trap-of-a-thread-its-guest-started-by-a-declaration-its-own-spawn-door-makes-while-the-handle-keeps-adr-0071s-answer.md
var runDoorHooks = interp.AgentHooks{Exit: endRunOnFault}

// endRunOnFault is Run's door's Exit hook. It returns the error the agent retires with: a fault, wrapped as a
// [threadEndsRun], and anything else as it came.
//
// **A fault is what `world.retire` records as one**: any error but `interp.ErrTerminated`, which is a shutdown's
// (ADR 0071). So the predicate is `retire`'s own, and the hook declares exactly the ends that reach `Fault`. A nil
// is a return, §2 T-5's ordinary exit, and the run carries on, as [ADR 0090]'s fourth arm requires.
//
// [ADR 0090]: ../../docs/decisions/0090-proc-exit-is-instance-scoped-and-its-teardown-is-a-request-routed-into-the-shutdown-mechanism-that-already-exists.md
func endRunOnFault(err error) error {
	if err == nil || errors.Is(err, interp.ErrTerminated) {
		return err
	}
	// NEUTER, run (2026-12-04, darwin/arm64): return err, and TestRunEndsWhenAGuestStartedThreadTraps fails in both rows
	// at its second hang guard, "Run did not return within 30s of the thread's trap: `_start` is still parked in its
	// join on the thread's futex, which a thread that trapped never notifies (ADR 0090's hang, #1474)", and the same
	// with "spinning in its join on the word the thread would set" for the running row.
	return threadEndsRun{err: err}
}

// threadEndsRun is a guest-started thread's fault under [Run], as the error its `interp` thread retires with
// ([ADR 0156]). It declares `interp.InstanceEnder`, so `world.retire` requests [ADR 0090]'s teardown: every live
// thread of the run, `_start`'s among them, is ended at its next safepoint or trapped out of its wait, and `_start`'s
// `Invoke` returns the recorded fault (`world.guestExitCause`). The declaration is this package's, made by Run's door
// alone, so `interp` still infers nothing from a trap ([ADR 0090], amendment 4), and the handle keeps [ADR 0071].
//
// **Its text is the fault's, and it unwraps to it**, so the fault keeps its chain: errors.As still finds the
// `*interp.Trap`, or the `exitError` a spawned agent's `proc_exit` returned, and errors.Is still finds
// `interp.ErrHostTrap`. This is the component's `agentEndsInstance` ([ADR 0132]), one path over.
//
// [ADR 0071]: ../../docs/decisions/0071-t-5-is-live-only-membership-a-bounded-status-record-a-fault-in-two-channels-and-a-sentinel-panic-for-the-terminal-unwind.md
// [ADR 0090]: ../../docs/decisions/0090-proc-exit-is-instance-scoped-and-its-teardown-is-a-request-routed-into-the-shutdown-mechanism-that-already-exists.md
// [ADR 0132]: ../../docs/decisions/0132-an-agents-exit-or-trap-that-locks-the-store-ends-every-agent-of-its-core-instance-through-adr-0090s-teardown-declared-by-the-component-rather-than-inferred-by-interp.md
// [ADR 0156]: ../../docs/decisions/0156-wasip1config-run-ends-on-the-first-trap-of-a-thread-its-guest-started-by-a-declaration-its-own-spawn-door-makes-while-the-handle-keeps-adr-0071s-answer.md
type threadEndsRun struct{ err error }

func (e threadEndsRun) Error() string { return e.err.Error() }

// Unwrap is the fault.
//
// NEUTER, run (2026-12-04, darwin/arm64): return nil, and TestRunStillReturnsASpawnedAgentsExitCode fails with "Run =
// (0, wasi: _start: burroughs: a thread of this instance ended in a trap: thread 2: host function trapped: wasi:
// proc_exit(7)), want (7, nil)"; TestRunEndsWhenAGuestStartedThreadTraps fails in both rows with "does not carry the
// thread's unreachable trap".
func (e threadEndsRun) Unwrap() error { return e.err }

// EndsInstance declares that the thread's fault ends the run (interp.InstanceEnder).
func (threadEndsRun) EndsInstance() {}

var _ interp.InstanceEnder = threadEndsRun{}

// faultAtStartsEnd is [Run]'s backstop ([ADR 0156]): when `_start` ended without an error, by returning or by its own
// `proc_exit`, a guest-started thread's trap that the engine has recorded is the run's outcome, and `_start`'s is not.
//
// **Why the teardown alone is not enough.** A thread's fault requests the teardown, and the teardown ends `_start` at
// its next safepoint. A `_start` that has passed its last safepoint, or has returned, is never reached by it, so its
// `Invoke` returns its own outcome, and the trap would be recorded on an instance nobody asks again. Reading `Fault`
// here is what makes that trap Run's answer.
//
// **A `proc_exit` in the fault slot is not read**: it is a spawned agent's declared exit ([ADR 0090]), which reaches
// `_start` as its code when the teardown does. Whether it should also outrank a `_start` that returned first is not
// this record's (ADR 0156, Not decided here).
//
// [ADR 0090]: ../../docs/decisions/0090-proc-exit-is-instance-scoped-and-its-teardown-is-a-request-routed-into-the-shutdown-mechanism-that-already-exists.md
// [ADR 0156]: ../../docs/decisions/0156-wasip1config-run-ends-on-the-first-trap-of-a-thread-its-guest-started-by-a-declaration-its-own-spawn-door-makes-while-the-handle-keeps-adr-0071s-answer.md
func faultAtStartsEnd(in *interp.Instance, code int, err error) (int, error) {
	if err != nil {
		return code, err
	}
	fault := in.Fault()
	var ee exitError
	if fault == nil || errors.As(fault, &ee) {
		return code, nil
	}
	// NEUTER, run (2026-12-04, darwin/arm64): return code, nil, and TestRunReportsAThreadsTrapRecordedAfterStartReturned
	// fails with "Run = (0, <nil>), want the thread's trap: it was recorded before Run closed the instance, and nothing
	// reported it". TestRunEndsWhenAGuestStartedThreadTraps passes under it: the teardown reaches both of its rows.
	return 0, fmt.Errorf("%w: %w", ErrStart, fault)
}

// instantiateGuest links a decoded module against a prepared host, with the spawn door if the module imports one,
// and instantiates it. It is the first of the two steps [Run] and [Start] share ([ADR 0152]): `runModule` closes the
// instance once `_start` returns, and a [Process] leaves that to its `Close`.
//
// `hooks` are what the door gives every agent it starts: [Run]'s `runDoorHooks`, or none for [Start] ([ADR 0156]).
//
// [ADR 0152]: ../../docs/decisions/0152-a-wasi-preview-1-run-returns-a-handle-that-joins-faults-stops-and-closes-the-threads-its-guest-starts-a-thread-is-named-by-its-tid-a-fault-is-a-method-and-a-join-that-close-wakes-answers-its-threads-own-status.md
// [ADR 0156]: ../../docs/decisions/0156-wasip1config-run-ends-on-the-first-trap-of-a-thread-its-guest-started-by-a-declaration-its-own-spawn-door-makes-while-the-handle-keeps-adr-0071s-answer.md
func instantiateGuest(m *bin.Module, h *host, hooks interp.AgentHooks) (*interp.Instance, error) {
	// The guest-side spawn door (#1122), served only to a module that imports it, and refused at link if its
	// type or its `mstart` entry is wrong. See spawn.go.
	door, derr := spawnDoorFor(m)
	if derr != nil {
		return nil, derr
	}
	if door != nil {
		door.hooks = hooks
	}
	imports := h.imports()
	if door != nil {
		preview1 := imports
		imports = func(mod, name string) (interp.Extern, bool) {
			if mod == spawnModule && name == spawnName {
				return door.extern(), true
			}
			return preview1(mod, name)
		}
	}
	in, trap, err := interp.InstantiateLinked(m, imports)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrLink, err)
	}
	if trap != nil {
		return nil, fmt.Errorf("%w: %w", ErrInstantiate, trap)
	}
	if door != nil {
		door.in.Store(in)
	}
	return in, nil
}

// invokeStart invokes `_start` and reports it: the second step [Run] and [Start] share. A `proc_exit` is the code
// and a nil error, and anything else that ends `_start` early is `(0, err)`.
func invokeStart(in *interp.Instance) (int, error) {
	if _, err := in.Invoke("_start"); err != nil {
		var ee exitError
		if errors.As(err, &ee) {
			return ee.code, nil
		}
		return 0, fmt.Errorf("%w: %w", ErrStart, err)
	}
	// A `_start` that returns without calling `proc_exit` is a normal exit 0 — WASI's convention.
	return 0, nil
}

// decodeGuest decodes and validates under the run's feature set. Shared by [Run] and the test seam so
// both reach the interpreter through the same front door.
func decodeGuest(cfg Config) (*bin.Module, error) {
	feats := GuestFeatures()
	if cfg.Features != nil {
		feats = *cfg.Features
	}
	m, err := (&bin.Decoder{Features: feats}).DecodeModule(cfg.Wasm)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDecode, err)
	}
	if _, verr := validate.Module(m); verr != nil {
		return nil, fmt.Errorf("%w: %w", ErrValidate, verr)
	}
	return m, nil
}

// Run decodes, validates, and instantiates the guest with the preview-1 host module, then invokes
// `_start`.
//
// **The return contract has one channel for two outcomes that must not be confused.** A `proc_exit`
// is unwrapped to `(code, nil)`; a decode/validate/link failure or a genuine trap is `(0, err)`. So an
// exit is never a silent success and a trap is never exit 0 — the same one-channel discipline
// [interp.HostFunc] uses, applied at the top.
func Run(cfg Config) (int, error) {
	m, h, err := prepare(cfg)
	if err != nil {
		return 0, err
	}
	// A scratch grant holds a directory handle for the run's lifetime (ADR 0091), so the run closes
	// what it opened. Deferred rather than placed after `runModule`, because a guest trap returns
	// through here too and an fd leaked on the failing path is the one nobody notices.
	defer h.closeRoots()
	return runModule(m, h)
}

// prepare applies a run's defaults, decodes and validates its module, and builds its host with the preopens
// opened: what [Run] and [Start] do before anything is instantiated. A host is returned only when its preopens
// opened, so the caller owns `closeRoots` exactly when it holds one.
func prepare(cfg Config) (*bin.Module, *host, error) {
	if cfg.Stdin == nil {
		cfg.Stdin = os.Stdin
	}
	if cfg.Stdout == nil {
		cfg.Stdout = os.Stdout
	}
	if cfg.Stderr == nil {
		cfg.Stderr = os.Stderr
	}
	if cfg.Args == nil {
		cfg.Args = []string{"program"}
	}

	m, err := decodeGuest(cfg)
	if err != nil {
		return nil, nil, err
	}

	h := newHost(cfg)
	if ferr := h.initFDs(cfg.Preopens); ferr != nil {
		return nil, nil, ferr
	}
	return m, h, nil
}
