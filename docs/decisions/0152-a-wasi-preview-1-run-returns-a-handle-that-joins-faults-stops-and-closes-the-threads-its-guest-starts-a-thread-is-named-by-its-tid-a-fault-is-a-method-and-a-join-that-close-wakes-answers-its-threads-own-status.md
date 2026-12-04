# 0152 — A WASI preview-1 run returns a handle that joins, faults, stops and closes the threads its guest starts, a thread is named by its tid, a fault is a method, and a join that `Close` wakes answers its thread's own status

Date: 2026-12-03 · Status: **accepted**, 2026-12-03. Public API, on the ruling of Scott, in session, 2026-12-03, recorded on [#657](https://github.com/scttfrdmn/burroughs/issues/657) (option A): *"A WASI preview-1 run returns a handle that carries them."* The ruling decided that the surface exists, and it left its form to the actor: *"Signatures are the actor's,"* under the [#331](https://github.com/scttfrdmn/burroughs/issues/331) correction, *"what a thread's identity is, and whether a fault is a method or a callback."* So the type, its methods, the thread identity, the fault channel, the after-`Close` table and the error classification below are the actor's, written here before the code. The same ruling ruled against embedder host functions ([#804](https://github.com/scttfrdmn/burroughs/issues/804)), a host-started `Spawn`, and amending T-5.2, T-5.3 or SP-1, and nothing here touches them. An in-session ruling has no citation beyond its record, so the commits resting on it are `Ratio-Class: carried`. **No contract text changes.** No stamped ADR is reversed: the engine semantics of [ADR 0071](0071-t-5-is-live-only-membership-a-bounded-status-record-a-fault-in-two-channels-and-a-sentinel-panic-for-the-terminal-unwind.md), [ADR 0074](0074-stop-waits-on-sp-1s-own-predicate-over-the-caller-marks-because-an-arrival-is-a-caller-and-the-protocol-named-neither-end-of-it.md), [ADR 0090](0090-proc-exit-is-instance-scoped-and-its-teardown-is-a-request-routed-into-the-shutdown-mechanism-that-already-exists.md), [ADR 0150](0150-the-core-instance-gains-close-fault-stop-and-resume-as-forwards-of-the-engines-own-each-error-crossing-as-an-exported-sentinel-and-errcloseincomplete-names-both-closes-that-reached-their-bound.md) and [ADR 0151](0151-a-spawn-made-from-inside-a-host-call-waits-out-a-stop-round-rather-than-refusing-because-its-spawner-is-already-at-a-safepoint-and-the-refusal-reached-the-guest-as-a-trap.md) are forwarded unchanged, and the two engine changes below repair defects in them rather than altering what they decided. Filed against #657, row A2 of the v0.18.0 plan ([#1480](https://github.com/scttfrdmn/burroughs/issues/1480)).

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

**A preview-1 run is one call, and it hides every thread its guest starts.** `WASIP1Config.Run` decodes, instantiates and invokes `_start`, and returns its exit code. Since v0.12.0 the guest may start agents through the spawn door (`internal/wasi`'s `spawnDoor`, contract §2 T-1's preview-1 paragraph). Run's caller cannot name one of them, cannot join one (T-5.2), cannot read the fault one left (T-5.3's second channel), and cannot stop the run (SP-1) or end it early (T-5.4). The engine has every one of those on `interp.Instance` (`Join`, `Fault`, `Stop`, `Resume`, `Close`), and `internal/wasi`'s `runModule` holds the only reference to it. Row A1 gave the core `Instance` a lifecycle (ADR 0150), and that type has no thread its guest started. This is the type that does.

**What the engine lacks for it.** Read from the code:

- **No enumeration.** A host can learn a guest-started thread's identity only from the guest. `Join` takes a `tid`, and nothing on `interp.Instance` lists one.
- **No bounded join.** `interp.Instance.Join` waits on the thread's `done` until it ends. A thread that never ends makes it a wait with no exit but `Close`.
- **Join and Close race over the record.** `Join` waits on `done` and then reads `world.exited`. `Close` waits for quiescence and then sets `world.exited = nil`. `world.retire` releases `Close`'s wait before the thread's `done` closes (`Instance.spawn`'s deferred `retire`, then `close(t.done)`), so `Close` can drop the record before the joiner reads it. The joiner then answers `ErrUnknownThread` *"terminated, and its status was taken by a concurrent join"*: a false sentence, about a join that never happened, given to the one caller that was waiting for that thread's status.
- **A thread's id is written outside the lock its readers take.** `Instance.newThread` admits the thread (`world.admit`, under `world.mu`) and then assigns `t.id` after the unlock. `Join`'s live scan, `Stop`'s expiry report and `Close`'s report all read `t.id` under `world.mu`. A reader concurrent with a spawn is a data race on `t.id`. Today that needs an embedder calling `Join` while the guest spawns. An enumeration makes it the ordinary case: an embedder lists threads while the guest starts them.

**Two inherited classification gaps.** G1 ([#1485](https://github.com/scttfrdmn/burroughs/issues/1485)) classifies Run's errors as `Config.Instantiate` does (`publicWASIError`). It records one gap: a host function's error, which the guest sees as a trap (`interp.ErrHostTrap`), crosses unclassified. In preview 1 the reachable population is the spawn door's runtime refusals (a door spawn over an unshared memory is `ErrNotShared`) and a spawned agent's `proc_exit` (ADR 0090). And the engine's `Join` answers a trap as the bare trap, where A1's `publicError` answers a spawned thread's trap as `ErrThreadFault` wrapping a `*Trap`.

## Options

### The handle's shape

**(a) A start that returns a process handle, `WASIP1Config.Start(wasm) (*WASIP1Process, error)`, whose `_start` runs on a goroutine of its own.** `Wait` reports `_start`'s outcome. The other methods forward to the run's one engine instance. *Cost*: one engine goroutine, which the module-wide census must authorise (`internal/testenv`'s `TestEveryEngineGoroutineIsAtASiteADecisionAuthorises`), and a handle the embedder must `Close`, because the run holds the preopens' directory handles.

**(b) `Run` takes callbacks (`OnThreadExit`, `OnFault`) and stays one call.** *Cost*: embedder code runs on an engine agent's goroutine, inside `retire`'s window, so a callback that blocks holds a thread that `Close` waits for. `Stop` and `Close` would still need a handle, because they act on a run in flight.

**(c) A synchronous `Instantiate` that returns a handle, and an `Invoke("_start")` on it.** *Cost*: it is the core `Instance` with a linker. It reaches toward embedder host functions (#804), which the ruling declines, and it lets an embedder call `_start` twice.

### The thread's identity

**(i) `type ThreadID uint64`, the engine's tid.** T-5.5 says it is never reused within an instance. It is the number the door's `(i32) -> (i32)` form returns to the guest, so host and guest name a thread the same way. *Cost*: a guest's 32-bit view truncates a tid past 2³¹, which no run reaches.

**(ii) An opaque `*Thread` with its own `Join` and `Fault`.** *Cost*: a second way to name the same thing, and an object that outlives its record. `interp.Instance.spawn`'s own doc rejects it on exactly that ground: *"would tempt a lifetime — an object held after its record was consumed — that a bounded record does not have."*

### The fault channel

**(α) A method, `Fault() error`.** T-5.3's second channel is *"a retrieval that requires no host entry at all"*, and a method is a retrieval. *Cost*: an embedder wanting to be told of a fault must ask. It can be told per thread already: `Join` blocks until that thread ends and answers its trap.

**(β) A callback at `Start`.** *Cost*: (b)'s, plus a re-entrancy question: a callback that calls `Close` from inside `retire`'s window is `Close`'s case 2 (`interp.Instance.Close`), a wait on its own caller.

### Join and Close

**(1) `Close` keeps every record**, so a join after `Close` answers. *Cost*: T-5.2 says the record is *"consumed by a join, or dropped at shutdown"*. A record kept past shutdown that no join consumes is neither. That is a contract-text question, and this record does not ask it.

**(2) A join that is waiting holds its thread's record past `Close`'s drop, and consumes it.** Every other record is dropped at shutdown, as now. *Cost*: a per-tid count of waiting joiners in `world`, and a branch for a joiner that abandons its wait after the drop.

**(3) A woken joiner answers from `thread.err` when the record is gone.** *Cost*: two joiners waiting on one thread would both answer. The record's consumption is what tells the second that the first took it, and a joiner that found the record by tid holds no `*thread` to mark.

### The host trap

**(A) A host trap is a `*Trap`, whose `Reason` is the engine's host-trap text** (`host function trapped: …`), and `ErrThreadFault` wrapping that `*Trap` when it ended a guest-started thread. `interp.ErrHostTrap`'s own doc says *"The guest sees a trap"*. *Cost*: a spawned agent's `proc_exit` reaches `Fault` as a trap whose reason names `proc_exit`, which is ADR 0090's own reading (amendment 4: *"Both reach `world.retire` as a trap, because a host function's returned error *is* a trap"*), now visible.

**(B) A seventh sentinel, `ErrHostTrap`.** *Cost*: a new exit code, a README row, and a class whose only distinction from `*Trap` is which side of the boundary raised it.

**(C) Leave it unclassified**, as Run does. *Cost*: G1's defect, carried into a new type.

## Choice

**(a), (i), (α), (2) and (A).** (b) and (β) put embedder code on an engine agent's goroutine to buy a notification that `Join` already gives per thread. (c) is a linker. (ii) is the lifetime the engine already declined. (1) is a contract question this row has no standing to ask. (3) answers two joiners where one record exists. (B) is a class without a distinction, and (C) is the gap.

### 1. The signatures

```go
type ThreadID uint64

func (c WASIP1Config) Start(wasm []byte) (*WASIP1Process, error)

func (p *WASIP1Process) Wait() (exitCode int, err error)
func (p *WASIP1Process) Threads() []ThreadID
func (p *WASIP1Process) Join(ctx context.Context, tid ThreadID) error
func (p *WASIP1Process) Fault() error
func (p *WASIP1Process) Stop(deadline time.Duration) error
func (p *WASIP1Process) Resume()
func (p *WASIP1Process) Close() error
```

- **`Start`** decodes, validates and instantiates, as `Run` does and with `Run`'s defaults, and returns once `_start` has been started on its own goroutine. A refusal at decode, validation or link, a trap at instantiation, and an unopenable preopen are `Start`'s error, classified as `Run`'s are. `Run` is `Start`, `Wait` and `Close`, in that order.
- **`Wait`** blocks until `_start` returns and reports it as `Run` does: a `proc_exit` is the code and a nil error, and a trap is `(0, *Trap)`. It may be called any number of times, from any goroutine, and gives the same answer each time. **It does not close**, so the guest's other threads run on until they end or `Close` ends them. That is `Run`'s order too: `Run`'s own `Close`, after `_start`, is what ends them there.
- **`Threads`** lists the threads the guest started that a `Join` can still answer for: every one still running, and every one that has exited with a status no `Join` has consumed. Ascending, which is spawn order (T-5.5's ids are monotonic). It never lists the instance's own thread, which runs `_start` and is `Wait`'s subject.
- **`Join`** waits for `tid` to end, or for `ctx` to be done, and answers its terminal status: nil for a clean return; `ErrThreadFault` wrapping a `*Trap` for a trap; `ErrTerminated` for a thread `Close` ended; `ErrUnknownThread` for a tid with no status here (never started, already joined, dropped at `Close`, or the instance's own); and `ctx`'s error, wrapped, when `ctx` ended the wait first. An abandoned join consumes nothing, so a later `Join` still answers.
- **`Fault`** is T-5.3's second channel, A1's semantics: the first trap that ended a guest-started thread, as `ErrThreadFault` wrapping a `*Trap`, or nil. It is never consumed, and it answers after `Close`.
- **`Stop` and `Resume`** are A1's, over every agent of the run. A spawn the guest makes while a stop is held waits for `Resume` (ADR 0151), so `Stop` never traps a spawning guest.
- **`Close`** ends `_start` and every guest-started thread, at its next safepoint or out of its wait (T-5.4), waits for them under the engine's bound, and then closes the run's directory handles. It returns `ErrCloseIncomplete` if the bound passed first. It is terminal and idempotent, and it is owed: an embedder that `Start`s a run `Close`s it.
- **Every method is safe from any goroutine, concurrently with every other.**

### 2. After `Close`

| method | after `Close` |
| --- | --- |
| `Wait` | `_start`'s outcome, as it would have been: `ErrTerminated` if `Close` ended it, `ErrClosed` if `Close` came before it began |
| `Threads` | empty: every status not held by a waiting join was dropped (T-5.2) |
| `Join` | `ErrUnknownThread`, except for a join already waiting when `Close` ran, which answers its thread's status |
| `Fault` | as before |
| `Stop` | `ErrClosed` |
| `Resume` | a no-op |
| `Close` | nil |

### 3. The error classification

`publicProcessError`, used by every method that returns an error, is G1's `publicWASIError` with one arm ahead of it: an error carrying `interp.ErrHostTrap`, and no engine trap, becomes `&Trap{Reason}`, where `Reason` is the error's own text from `ErrHostTrap`'s on: the engine's `host function trapped: …`, without the stage and thread prefixes wrapped around it. The class is read from the chain (`errors.Is`), and only the reason, which is text, from the text, so no hand-rolled walk of the error tree reimplements `errors.Is`. If the error is a thread fault it is `ErrThreadFault` wrapping that `*Trap`. A `Join`'s trap status is wrapped in `ErrThreadFault` too, so a guest-started thread's trap reads the same from `Join` as from `Fault`, and never as a bare `*Trap`. **`Run` is not changed**: its classification is `Run`'s own slice's, and the arm is named below so that it is not lost.

### 4. The engine side

All in `internal/interp`, none of it public:

- **`Instance.JoinContext(ctx, tid)`**, with `Join(tid)` as `JoinContext(context.Background(), tid)`. The wait is a `select` on `done` and `ctx.Done()`, outside `world.mu` (§4 B-MM-3).
- **`Instance.Threads()`**, under `world.mu`: the live threads with a `done` channel, and the records in `world.exited`, sorted.
- **The Join/Close race, repaired by (2).** A join that finds its thread live adds one to `world.joining[tid]` under the same acquisition. When it wakes it reads the record, consumes it and gives its count back. `Close`'s drop keeps the records of every tid with a waiting joiner and drops the rest, then sets `world.dropped`. After that, the record fast path and `Threads` read no record, so a join that arrives after `Close` is `ErrUnknownThread` whatever a waiter still holds. A waiter that abandons its wait after the drop, and was the last to hold the tid, drops the record itself. **T-5.2's two bounds are unchanged**: a record is consumed by the join that was waiting for it, or dropped at shutdown, and one held past the drop is bounded by the joins already waiting, which no new join can add to.
- **The id is assigned inside admission's critical section.** `world.admit` and `world.admitWaiting` take the instance's id counter and set `t.id` beside `addLocked`, under `world.mu`, only when they admit. So a refused spawn still consumes no id, and every reader that takes `world.mu` sees the id written.

### 5. The goroutine

`internal/wasi/process.go`'s `Start` runs `_start` with one `go` statement, and the census gains one entry for it, keyed `("internal/wasi/process.go", "Start")`, count 1, citing this record. The goroutine is not a T-1 agent: it is the embedder's own call, `Run`'s `Invoke("_start")`, moved off the embedder's goroutine so that `Start` can return. It runs guest code only as the instance's own thread, as `Run`'s caller does. It ends when `_start` returns, traps, or is ended by `Close`, and `Close` waits for it whenever its own wait completed.

## Consequences

- **No engine path gets slower.** `Join`'s new count is taken only on its live path, in a critical section it already enters. The id moves into a critical section that admission already holds. `Threads` is new and costs nothing until called. No benchmark exercises any of them, so no A/B is taken.
- **An embedder that never calls `Start` sees no change.** `Run`'s body is factored into the two steps `Start` shares, and its behaviour is the same.
- **Named, and inherited rather than introduced:** a guest parked in `fd_read` on a stdin that never delivers is `Close`'s case 1 (*"a host function that ignores its cancelled context"*, `interp.Instance.Close`). `fd_read` reads its `io.Reader` and does not watch the cancelled context, so such a `Close` waits out the engine's bound and returns `ErrCloseIncomplete`, naming the thread. `Run` never reaches it, because `Run` closes only after `_start` returns. The handle can. A witness that closes a run arranges for its reader to have finished first.
- **Named, and unwitnessed:** a waiter whose context ends after `Close`'s drop and before its thread's `done` closes. That window lies between `retire`'s release of `Close`'s wait and the close of `done` in `Instance.spawn`'s deferred function, and nothing in the tree can hold a thread there. The branch is three lines and is read rather than run.

### Witnesses, with their neuters pre-registered

- **`TestTheHandleJoinsFaultsStopsAndCloses`** (root package, public API only). The guest's `_start` spawns a thread that returns, one that traps, and an echo loop that copies stdin to stdout, says so on stdout, and then parks in an infinite futex wait. Every step waits on a line the guest writes or on a method's own return. It asserts every method, then the §2 table row by row against the type's method set, read by reflection. One neuter per method:
  - `Wait` returning `(0, nil)` without waiting: the after-`Close` answer is not `ErrTerminated`.
  - `Threads` returning nil: it names no thread after the guest's three spawns.
  - `Join` returning nil: the trapping thread's join is not `ErrThreadFault`.
  - `Fault` returning nil: `Fault` reports no trap.
  - `Stop` returning nil without forwarding: a second `Stop` is not `ErrStopInProgress`.
  - `Resume` as a no-op: the hang guard fails, waiting for the echo of the line sent during the stop.
  - `Close` returning nil without forwarding: `Threads` still names the echo loop after `Close`.
- **`TestTheHandleReportsAHostTrapAsATrap`** (root): a door spawn over an unshared memory in `_start`. `Wait` returns a `*Trap` whose reason names the refusal. *Neuter*: the host-trap arm removed, and `Wait`'s error is not a `*Trap`.
- **`TestAForkBuiltGoProgramRunsWithRealThreadsThroughTheHandle`** (root): `threads012`, the Phase 4 fork's committed guest, through `Start`, `Wait` and `Close`, with its output read as `internal/wasi`'s `Run` witness reads it: the rendezvous line first, exit 0, and the whole stdout equal to a digest recomputed in stock Go. *Neuter*: `internal/wasi` serves no spawn door, and `Start` refuses with *"unknown import"*.
- **`TestAStopThroughTheHandleHoldsASpawnAndResumeAdmitsIt`** (`internal/wasi`): agent A spawns agent B through the door, the door's seam stops the run through the handle's `Stop`, the spawn waits (`spawnWaitsForTest`), and the test resumes. B runs, A's join is nil, and `Fault` is nil. *Neuter*: the door spawns through `Spawn` rather than `SpawnFromHost`, and A's join is a host trap wrapping `ErrStopInProgress`.
- **`TestAJoinWaitingWhenCloseEndsItsThreadAnswersThatThreadsStatus`** (`internal/interp`): a join waits on a gated thread (`joinWaitsForTest` names the place), `Close` ends the thread and returns, and the joiner, held at its waking until then, answers `ErrTerminated`. *Neuter*: `Close` drops every record, and the joiner answers `ErrUnknownThread`.
- **`TestJoinContextReturnsWhenItsContextEnds`** (`internal/interp`): a join with a cancelled context on a gated thread returns `context.Canceled`, and a later `Join` still answers. *Neuter*: the wait ignores `ctx`, and the hang guard fails.
- **`TestThreadsNamesTheGuestsThreadsAndNoIDBeingWritten`** (`internal/interp`): `Threads` excludes the instance's own thread, lists live and exited threads, drops a joined one, and is empty after `Close`. A second goroutine spawns while the test lists. *Neuter*: the id assigned after admission, as before, and `-race` reports the write in `newThread` against the read in `Threads`.
- **Must not move:** `internal/interp`'s `t5_test.go`, `spawn_test.go`, `spawnwait_test.go`; `internal/wasi`'s threads witnesses and `TestACloseDuringAWaitingSpawnEndsTheSpawnerAsTerminated`; the root's `TestWASIP1ConfigRunClassifiesEveryRefusalAndTrap` and `TestAGuestStartsASecondThreadThroughWASIP1ConfigRun`; and the census, whose new entry must match exactly one statement.

## Not decided here

- **Whether `_start`'s end should end the guest's other threads without a `Close`.** WASI's convention is that the process ends with `_start`. ADR 0090's teardown is requested only by a spawned agent's `proc_exit`, and this record does not widen it to the instance's own thread. The handle keeps `Run`'s order, where `Close` ends them. Trigger: an embedder, or a guest, whose threads act after `_start` has ended.
- **`Run`'s classification of a host trap.** It stays G1's (unclassified). Moving §3's arm into `publicWASIError` would change `Run`'s answer, and the CLI's exit code, for the door's runtime refusals. That is `Run`'s own slice's to take.
- **Whether a spawned agent's `proc_exit` is a fault.** ADR 0090 records it in the fault slot, and §3 reports it as a `*Trap` naming `proc_exit`. Ending `Run` on a guest-started thread's trap is row B ([#1474](https://github.com/scttfrdmn/burroughs/issues/1474)).
- **A `fd_read` that watches its context.** It would need a goroutine per read and would lose the bytes a cancelled read had taken.
- **A context on `Wait`, `Stop` or `Close`.** Each stays addable without a break.
- **A thread's identity beyond its tid**: names, a parent, or the instance's own thread in `Threads`.
- **The CLI.** `burroughs run` stays on `Run`.

## Postscript, 2026-12-04 — `Close` ends a thread parked in `fd_read` on stdin, and this is a pointer

[ADR 0157](0157-a-preview-1-fd-read-on-stdin-waits-on-its-context-while-a-goroutine-reads-only-what-it-asked-for-so-close-ends-a-thread-parked-there-and-a-cancelled-read-keeps-its-bytes.md) is the `fd_read` that watches its context, which this record named in its Consequences and left in Not decided here ([#1492](https://github.com/scttfrdmn/burroughs/issues/1492)): a goroutine per read that reaches the source, and a cancelled read's bytes kept for the next read rather than lost, so the case named above is ended, and the text above is unchanged, as the record.

## Postscript, 2026-12-04 — `Run`'s host-trap classification was taken by row B, and this is a pointer

[ADR 0156](0156-wasip1config-run-ends-on-the-first-trap-of-a-thread-its-guest-started-by-a-declaration-its-own-spawn-door-makes-while-the-handle-keeps-adr-0071s-answer.md) is the slice the second bullet above names. `Run` answers a host trap as this record's §3 answers it on the handle: a `*Trap` with the engine's host-trap text as its reason ([#1474](https://github.com/scttfrdmn/burroughs/issues/1474)). The bullet is unchanged, as the record of what was open when this was accepted.
