# 0156 — `WASIP1Config.Run` ends on the first trap of a thread its guest started, by a declaration its own spawn door makes, while the handle keeps ADR 0071's answer

Date: 2026-12-04 · Status: **accepted**, 2026-12-04, on Scott's stamp on this record's citation, in session: *"If your recommendation is to stamp B, then I approve"*, the recommendation being to stamp ([recorded on #1474](https://github.com/scttfrdmn/burroughs/issues/1474#issuecomment-7423463843)). The citation is to Scott's ruling, in session, 2026-12-03, recorded in [#1474](https://github.com/scttfrdmn/burroughs/issues/1474)'s body by the actor it was given to: *"End the run."* `WASIP1Config.Run`, as the host, ends on the first guest-started thread's trap and returns it, which is wasi-threads' semantics and the component path's ([ADR 0132](0132-an-agents-exit-or-trap-that-locks-the-store-ends-every-agent-of-its-core-instance-through-adr-0090s-teardown-declared-by-the-component-rather-than-inferred-by-interp.md)), and the public handle (#657, option A; `WASIP1Config.Start`, [ADR 0152](0152-a-wasi-preview-1-run-returns-a-handle-that-joins-faults-stops-and-closes-the-threads-its-guest-starts-a-thread-is-named-by-its-tid-a-fault-is-a-method-and-a-join-that-close-wakes-answers-its-threads-own-status.md)) keeps [ADR 0071](0071-t-5-is-live-only-membership-a-bounded-status-record-a-fault-in-two-channels-and-a-sentinel-panic-for-the-terminal-unwind.md)'s continue-and-observe answer. **This reverses stamped ADR 0071 for `Run` only**, and [ADR 0090](0090-proc-exit-is-instance-scoped-and-its-teardown-is-a-request-routed-into-the-shutdown-mechanism-that-already-exists.md)'s amendment 4 named that reversal Scott's tier (*"That consumer would bring a reversal of 0071, which is Scott's tier"*). The ruling and the stamp are the approval this record cites. Both were given in session, so both records are the actor's own: *durability is not independence*. This line read *proposed*, held open until the stamp existed to cite, from the record's commit until the stamp. Every commit resting on it is `Ratio-Class: carried`. **No contract text changes.** No identifier is added to the public API: what changes is when `Run` returns and the error it returns. Filed against #1474, row B of the v0.18.0 plan ([#1480](https://github.com/scttfrdmn/burroughs/issues/1480)), stacked on row A2 (ADR 0152). The design was prototyped in the slice's worktree, to read what the engine returns, before this record was written; the record is committed before the code.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

### The defect (#1474)

**`WASIP1Config.Run` loses a guest-started thread's trap.** `internal/wasi`'s `runModule` makes one `Invoke("_start")` and defers `Close`. A thread the guest started through the spawn door that traps is retired by `world.retire` (`internal/interp`): the sticky fault is set, and the teardown is requested only for an error that declares `interp.InstanceEnder`, which before this record only `internal/wasi`'s `exitError` and `internal/component`'s `agentEndsInstance` did. So the trap is reported through `Instance.Fault` or the next `Invoke` (contract §2 T-5.3's two channels), and `Run` makes neither:

- **if `_start` returns, `Run` reports success**, and the trap is recorded on an instance nobody asks again;
- **if `_start` waits for the thread, `Run` never returns.** A guest builds a join over T-3's futex (T-5.2), and T-5.3's own note says why it hangs: *"a guest-side join built over a futex is never notified by a thread that trapped"*. `Run` has no handle, so nothing can end it.

Read on this branch, at A2's head (2c8ee065), with this record's witnesses and the hook below neutered: a `_start` parked in its futex join and a `_start` spinning on the thread's word both outlive a 30s guard after the thread's trap, through `Run` and through `burroughs run`.

### Why it is a reversal of ADR 0071

ADR 0071 decided what a fault does: record it, report it on both T-5.3 channels, and leave the instance usable. ADR 0090's amendment 3 had a spawned trap end the instance, on the wasi-threads reading, and amendment 4 withdrew it because it reversed 0071, keeping only `proc_exit` as an instance-ending *declaration*. It recorded the divergence from wasi-threads as deliberate, retired by *"a consumer that needs a bare spawned trap to end the instance"*, and said that consumer brings a reversal of 0071 at Scott's tier. `Run` is that consumer: it is a run with no handle, so neither of T-5.3's channels reaches its caller, and the ruling gives it the other answer. The handle, which ADR 0152 built so that the second channel reaches an embedder, keeps 0071.

### What the contract says, checked

- **§2 T-5**: *"exit is the only termination directed at an individual thread: there is no cancel and no kill aimed at one thread."* Ending the run is aimed at no one thread, as ADR 0090 and ADR 0132 read it, so T-5 is not contradicted.
- **§2 T-5.3** governs *reporting*, not survival (ADR 0090, amendment 4), so it permits either answer. The run's error is the report.
- **§2 T-5.4** is the host's shutdown, and a thread's trap is not one. What is borrowed is its mechanism, through `world.requestGuestTeardown`, as ADR 0090 and ADR 0132 borrow it.

**No contract text is needed and none is contradicted.** The question is a stamped ADR's, which is why this record waits for a stamp.

## Options, with costs

### The mechanism

- **A. `Run`'s spawn door gives every agent an Exit hook that declares its fault an `interp.InstanceEnder`**, ADR 0132's shape one path over. `world.retire` requests ADR 0090's teardown unchanged, `_start` is ended at its next safepoint or trapped out of its wait, and its `Invoke` returns the recorded fault (`world.guestExitCause`). `Start`'s door gives no hook. *Costs:* one hook call per agent's end under `Run`; the declaration rides the door, so the two entry points differ by a parameter; and the teardown reaches only a `_start` that still has a safepoint ahead of it, so a trap that lands as `_start` returns needs a backstop.
- **B. `world.retire` tears down on any spawned trap**, amendment 3's reading. *Costs:* it reverses 0071 for every core instance, the handle and ADR 0090's arm 2 included, and `interp` would infer by shape what amendment 4 required to be declared.
- **C. `Run` watches `Fault` and calls `Close` when it turns non-nil.** *Costs:* a sampled gauge, or a new notification channel out of `interp`; a goroutine for the census; and `_start` would end with `Close`'s sentence, *"ended at a safepoint after `Close`"*, about a run nobody closed, which is the false sentence ADR 0090's amendment 2 repaired.
- **D. `Run` is built on `Start`, with a waiter that closes on a fault.** *Costs:* C's, plus the handle's goroutine on every run.

### What `Run` returns

- **(i) `ErrThreadFault` wrapping the thread's `*Trap`**, which is what `Run`'s existing classification already produces from the engine's fault (`publicError`'s order, A1, grave #1475's second half: `ErrThreadFault` is matched before `*Trap`). *Cost:* it differs from `ComponentConfig.Run`, which returns an agent's trap as a bare `*Trap` (ADR 0132).
- **(ii) the `*Trap` itself.** *Cost:* a bare `*Trap` reads as `_start`'s own trap, which is the misattribution `ErrThreadFault` exists to prevent, and it needs a special case in `Run` to strip a classification every other path keeps.

### `Run`'s host-trap classification

ADR 0152 named it as `Run`'s own slice's, and this is that slice.

- **(α) `Run` classifies through `publicProcessError`, the handle's classifier**: a host trap is a `*Trap` whose `Reason` is the engine's host-trap text. *Cost:* what `Run` returns for a host trap changes, and `burroughs run`'s exit code with it, 1 to 4.
- **(β) leave it unclassified.** *Cost:* G1's gap, widened by this record: a door refusal inside a guest-started thread, such as a spawn over an unshared memory, now *ends* the run, so under (β) every thread's host trap would cross unclassified and exit 1.

### The backstop

- **(1) Read `Fault` once `_start` ends without an error**, before `Close`. *Cost:* a trap recorded after that read is not reported (named below).
- **(2) Read `Fault` after `Close`.** *Cost:* `Close` cancels host calls, and a host function that returns its cancelled context's error retires its thread with a host trap that `world.retire` records as the fault, so `Run` would report its own shutdown as the guest's trap.
- **(3) No backstop.** *Cost:* a trap that lands as `_start` returns is silent, which is #1474's first sentence.

### The fixtures

- **WAT, assembled at test time by the engine's own assembler** (`internal/text`), as every other door fixture is (`spawnwait_test.go`, `wasip1process_test.go`, `cmd/burroughs`'s `writeModule`).
- **WAT beside a committed `.wasm`**, as ADR 0090's are. *Cost:* a binary beside its source is a second account of it, which needs a derivation control (`readme_test.go`'s `TestExampleWasmIsDerivedFromItsWat` is the precedent) or is an unchecked one.

## Choice

**A, (i), (α), (1), and WAT assembled at test time.** B reverses 0071 everywhere and infers what must be declared. C and D tell a false sentence or sample a gauge to buy what one hook gives. (ii) misattributes. (β) widens a gap this record would otherwise open. (2) reports `Run`'s own shutdown as a fault, and (3) is the defect.

1. **The declaration** (`internal/wasi`): `runDoorHooks` is `interp.AgentHooks{Exit: endRunOnFault}`. `endRunOnFault` returns a nil or an `interp.ErrTerminated` as it came, and wraps anything else as a `threadEndsRun`, which declares `interp.InstanceEnder`. Its predicate is `world.retire`'s own fault predicate, so the hook declares exactly the ends that reach `Fault`: a return is §2 T-5's ordinary exit and the run carries on (ADR 0090's fourth arm), and a shutdown is not a fault (ADR 0071). Its text is the fault's and it unwraps to it, so `errors.As` still finds the `*interp.Trap`, or the `exitError` a spawned agent's `proc_exit` returned. `internal/interp` changes in nothing it infers.
2. **The door carries its hooks** (`spawnDoor.hooks`), and `instantiateGuest` takes them: `runModule` passes `runDoorHooks`, and `Start` passes none.
3. **The backstop** (`faultAtStartsEnd`): when `_start` ends without an error, by returning or by its own `proc_exit`, a fault in the slot that is not a declared exit is `Run`'s outcome, as `ErrStart` wrapping the fault. A declared exit in the slot is a spawned agent's `proc_exit`, which is ADR 0090's and is left as it was. `afterStartForTest` now runs before the backstop's read, so a witness can hold the interval open.
4. **`WASIP1Config.Run` classifies through `publicProcessError`.** A thread's trap is therefore `ErrThreadFault` wrapping a `*Trap` (i), a host trap is a `*Trap` (α), and a host trap that ended a thread is `ErrThreadFault` wrapping that `*Trap`.
5. **The CLI is unchanged.** `exitCode` already answers `ErrThreadFault` and `*Trap` with 4.

What `Run` returns for each fixture, read on this branch: `testdata/spawntrap/parked` (`_start` parked in a futex join on the thread) and `testdata/spawntrap/running` (`_start` spinning on the thread's word) both return `(0, err)`, where `err` is *"burroughs: a thread of this instance ended in a trap: trap: unreachable"*, and `burroughs run` exits 4 for both.

## Consequences

- **`Run` ends on a guest-started thread's first trap.** `_start` and every other thread are ended (T-5.4's mechanism, ADR 0090's request), and `Run` returns the trap as `ErrThreadFault` wrapping a `*Trap`. A thread that returns ends only itself, as before.
- **A trap recorded as `_start` returns outranks `_start`'s outcome, its own `proc_exit` code included.** With no thread's trap, `_start`'s code is unchanged.
- **A host trap from `Run` is a `*Trap`**, and `burroughs run` exits it with 4 where it exited 1. A door spawn over an unshared memory is the reachable case. `CHANGELOG.md`'s Added entry for the handle says `Run`'s host traps *"still cross unclassified"*; this record's Changed entry says that sentence is superseded, and the Added entry is left as written.
- **A Go guest is unchanged on its fatal paths**, which reach `proc_exit` through `runtime.exit` (ADR 0090, amendment 4). A Go guest whose M executes `unreachable` now ends `Run` with that trap.
- **The handle is unchanged**: `Start`'s door declares nothing, and its run goes on after a thread's trap. ADR 0152's *"`Run` is `Start`, `Wait` and `Close`, in that order"* now holds except for the door's hook and the backstop. The code comments that said it are amended; ADR 0152 is left as written, as a record.
- **Cost:** one hook call per agent's end under `Run`, and one `Fault` read (one mutex acquisition) per `Run`. Neither is on a path a benchmark measures, so no A/B is taken.

### Witnesses, each with its pre-registered neuter

- **`TestRunEndsWhenAGuestStartedThreadTraps`** (`internal/wasi`), rows parked and running. Each waits for the thread's `trapping` line, then for `Run`'s return, under a 30s hang guard that names the step not reached. It asserts `(0, err)`, `ErrStart`, the engine's `ErrThreadFault`, the thread's `unreachable` trap, the very value `Fault` holds, no `exitError`, and no sentence about a `Close` nobody called. A failing row is ended by `Close` through `beforeStartForTest`. *Neuter:* `endRunOnFault` returning its argument, and both rows fail at the second guard, naming `_start` parked in its futex join, and spinning on the thread's word: ADR 0090's hang.
- **`TestRunReportsAThreadsTrapRecordedAfterStartReturned`** (`internal/wasi`), the backstop's reachable case. `_start` starts a thread and returns; the thread's read of stdin is released only from `afterStartForTest`, which then joins the thread, so its trap is recorded after `_start`'s `Invoke` returned and before the backstop reads. *Neuter:* the backstop returning `_start`'s outcome, and `Run` is `(0, nil)`. It passes under the hook's neuter, and the first witness passes under its own, so neither stands in for the other.
- **`TestRunStillReturnsASpawnedAgentsExitCode`** (`internal/wasi`), must not move: ADR 0090's committed `sibling_ends.wasm` through `Run`, whose spawned agent calls `proc_exit(7)`, still exits 7. *Neuter:* `threadEndsRun.Unwrap` returning nil, and `Run` returns the exit as a thread fault.
- **`TestWASIP1ConfigRunReportsAThreadsTrapAndAHostTrap`** (root, public API): the parked fixture is `ErrThreadFault` wrapping a `*Trap` whose `Reason` is `unreachable`, and a door spawn over an unshared memory in `_start` is a `*Trap` with the host-trap text and not `ErrThreadFault`. *Neuters:* `Run` classifying through `publicWASIError`, and the host-trap row is not a `*Trap`; `publicError`'s `ErrThreadFault` arm skipped (A1's neuter), and the thread row is a bare `*Trap`.
- **`TestRunExitsFourWhenAGuestStartedThreadTraps`** (`cmd/burroughs`), both fixtures: exit 4, and stderr names *"a thread of this instance ended in a trap"* and `unreachable`. *Neuter:* the hook's, and both rows fail at the second guard.
- **The handle keeps ADR 0071**, witnessed by ADR 0152's `TestTheHandleJoinsFaultsStopsAndCloses`, whose guest starts a thread that traps. *Neuter:* `Start`'s door given `runDoorHooks`, and the trap ends the handle's run.
- **Must not move:** ADR 0090's four arms (`TestProcExitIsInstanceScoped`, whose own harness spawns through `interp` with no hook, so arm 2 still pins 0071 in `interp`); `threads012` through `Run` and through `Start`; `torture406`'s rows; `TestClause2BlockedGoroutinesPIsHandedOff` and `TestClause3GCAcrossTwoAgents`; every test in `wasip1process_test.go`; `TestACloseDuringAWaitingSpawnEndsTheSpawnerAsTerminated`, whose spawner ends `ErrTerminated` and so is not declared; `TestWASIP1ConfigRunClassifiesEveryRefusalAndTrap`; `internal/interp`'s `TestASpawnedThreadsTrapReachesBothChannelsAndTheJoin`; and `cmd/burroughs`'s `TestRunStartsAGuestsSecondThread` and `TestRunAWASIP1TrapExitsFour`.

## Not decided here

- **A spawned agent's `proc_exit` that lands as `_start` returns.** The backstop leaves a declared exit in the fault slot alone, so in that race `Run` reports `_start`'s outcome, as before this record. It is ADR 0090's race, and changing it is ADR 0090's subject. Trigger: a guest whose spawned agent's exit code is lost to `_start` returning first.
- **A trap recorded after the backstop's read and before `Close` reaches its thread.** It is not reported: `_start` has ended, which is the run's end by WASI's convention, and `Close` ends the rest. Closing the window needs (2)'s read and a way to tell `Close`'s own cancellations from a guest's fault.
- **Aligning `ComponentConfig.Run`**, which returns an agent's trap as a bare `*Trap` (ADR 0132). Trigger: an embedder that handles both paths with one `errors.Is`.
- **A `Run`-like option on the handle**, a thread's trap ending a `Start`ed run. It is public API. Trigger: an embedder of `Start` that wants it.
- **`_start`'s end ending the guest's other threads without a `Close`** (ADR 0152, Not decided here). Unchanged.
- **Embedder host functions declaring an end** (#804). Unchanged: `interp.InstanceEnder` stays unreachable from outside the module.

## Rollback

`runModule` passes `interp.AgentHooks{}`, and `faultAtStartsEnd` returns its arguments: `Run` keeps ADR 0071's semantics, and #1474's defect returns: a trap in a guest-started thread is lost or hangs the run. `Run`'s host-trap classification is independent of both and can stay or return to `publicWASIError`.
