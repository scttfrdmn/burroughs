# 0151 — A spawn made from inside a host call waits out a stop round rather than refusing, because its spawner is already at a safepoint and the refusal reached the guest as a trap

Date: 2026-12-03 · Status: **accepted**, 2026-12-03, in the slice. The mechanism is inside `internal/interp` (`Instance.SpawnFromHost`, `world.admitWaiting`) and `internal/wasi` (the spawn door). **No public surface is added**: `internal/interp` and `internal/wasi` are internal packages, and nothing in the root package changes. **No contract text changes.** **No stamped ADR is reversed**: [ADR 0068](0068-spawn-drops-0056s-walk-and-refuses-the-two-cases-a-per-instance-world-cannot-express-because-a-thread-belongs-to-exactly-one-stop.md), whose own status is proposed, keeps its refusal for `Spawn` and `SpawnAgent`, and this decision is what keeps that ADR's sentence about a guest that spawns true (Consequences). So by the #647 review (*"Report decisions taken, not rulings requested. Escalate only for: contract (§) text, public API surface, reversing a stamped ADR"*) it is decided here and reported as a decision taken. The record is the actor's, so the commits resting on it are `Ratio-Class: carried`. It is committed before its implementation, which follows in the same slice. Filed against [#1476](https://github.com/scttfrdmn/burroughs/issues/1476), row W0 of the v0.18.0 plan ([#1480](https://github.com/scttfrdmn/burroughs/issues/1480)).

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

### The hazard

The guest-side spawn door (#1122, v0.12.0; `internal/wasi`'s `spawnDoor.extern`) is a host function. So it runs inside `callHost` (`internal/interp`), after `thread.enterBlocked` has marked the spawner blocked and before `thread.leaveBlocked` clears the mark. It called `Instance.Spawn`, which admits the new thread through `world.admit`, and `admit` refuses with `ErrStopInProgress` while `world.resume` is non-nil.

A `Stop` that begins after the spawner's mark and before `admit` therefore makes the spawn fail. The door returned the refusal as its error, so `callHost` took its trap branch and the spawning agent trapped with `ErrHostTrap` wrapping `ErrStopInProgress`:

- a spawned spawner retires with that trap, and `world.retire` records it as the instance's fault ([ADR 0071](0071-t-5-is-live-only-membership-a-bounded-status-record-a-fault-in-two-channels-and-a-sentinel-panic-for-the-terminal-unwind.md)), so `Instance.Fault` reports a guest trap that the guest did not cause;
- the instantiation thread's `Invoke` returns the trap, and the WASI runner reports `_start` as failed.

For a Go guest built by the Phase 4 fork the door is `newosproc`, so the M that asked for a new M traps instead, for a stop the guest had no part in.

The `Stop` that does this exists today only inside `internal/interp`, and no non-test code in the tree calls it. It becomes reachable from the public API with row A2 of the same plan, which makes stop and resume public for threads a guest starts (#657, option A; ruling 1 of #1480): `WASIP1Config.Start`'s handle stops a run whose guest may have the door. Row A1's core `Instance` gains a `Stop` too ([#1477](https://github.com/scttfrdmn/burroughs/issues/1477)), and `Instantiate` links no spawn import, so no guest of a core instance can be mid-spawn.

### Why the refusal exists

`Stop` broadcasts `stopReq`, once, under `world.mu`, to the membership it observes. A member admitted mid-round is never sent that request. It would run guest code inside a round the host believes is in effect, and `atSafepointLocked` would count it as running ([ADR 0074](0074-stop-waits-on-sp-1s-own-predicate-over-the-caller-marks-because-an-arrival-is-a-caller-and-the-protocol-named-neither-end-of-it.md)). The refusal is sound, and the question is only what the spawner should do instead of receiving it.

### Two sentences this falsified, both written before the door existed

- ADR 0068, Choice: *"Neither refusal is reachable from a guest that spawns its own function while running, which is the shape T-1 describes."*
- `ErrStopInProgress`'s doc comment (`internal/interp/thread.go`): *"Unreachable from a guest that spawns while running, since a running guest means no round is in flight on its own thread; reachable only from an embedder spawning between `Stop` and `Resume`."*

Both reasoned about a guest spawning *while running*. Through the door, a guest spawns while it is **blocked in a host call**, and a blocked thread is one a round does not wait for (§3 SP-2).

## Options

1. **Keep refusing, and have the door answer the guest with "no thread".** The `(i32) -> (i32)` door could return a tid of 0. The fork's `newosproc` has no failure path to take: the runtime would wait for an M that never runs. The trap becomes a hang in the guest's runtime. Rejected.
2. **Admit mid-round, born stopped**: `addLocked` sets `stopReq` on a member admitted while `world.resume` is non-nil, and its first frame entry parks it. `ErrStopInProgress`'s own doc names this as a repair that *"would serve"*. It changes every spawn path, not only the door's, so `Spawn` stops refusing and `TestSpawnRefusesTheCasesItCannotAnswer`'s stop arm moves. It also lets membership change during a round: a host that has stopped the world to inspect it sees a thread appear that was not there when the round began. That is §3 SP-4's dynamic-membership question, which ADR 0068 declined to pre-decide, and it would be decided here as a side effect. Rejected.
3. **Make `Stop` wait for a spawn in flight.** A stop would then complete only after a host function returned, which is what §3 SP-4 rules out (*"a stop with N threads parked in host calls completes without waking them"*). Rejected.
4. **The door's spawn waits out the round inside the host call.** Chosen.

Option 4 costs the round nothing. The spawner is already at a safepoint: it holds a blocked mark, so `Stop` counts it stopped without waiting for it (§3 SP-2), and a stop completes without waking it (§3 SP-4). Waiting there is what a thread parked at a safepoint already does: it receives on the round's release channel, outside the lock. Membership does not change during the round, because the new thread is admitted only after the round ends.

## Choice

1. **`Instance.SpawnFromHost(c *Caller, entry uint32, arg int32, hooks AgentHooks) (ThreadID, error)`**, in `internal/interp/thread.go`. It is `Spawn` for a spawn made from inside a host function, with `stackHint` 0, taking `AgentHooks` as `SpawnAgent` does. **The `*Caller` is the precondition, stated in the type**: `callHost` builds a `Caller` and hands it to the host function inside the blocked mark, so a function holding one is inside that mark. A nil `Caller` is refused with `ErrEngineInvariant`. Every other refusal is `Spawn`'s.
2. **`world.admitWaiting`**, in `internal/interp/safepoint.go`, is `admit`'s variant. It loops:
   - under `world.mu`, if the world is closed, it refuses with `ErrClosed`;
   - if `world.resume` is nil, it admits the thread (`addLocked`) in the same critical section, which is `admit`'s indivisibility argument unchanged;
   - otherwise it takes the round's channel `r := world.resume`, releases the lock, and receives on `r` **outside the lock** (§4 B-MM-3). On waking it loops, because a new round may have begun between `Resume`'s close and its next acquisition.

   A seam, `spawnWaitsForTest`, is called on the spawner's goroutine after the lock is released and before the receive, so a witness can wait on the place rather than on a duration. `SetSpawnWaitsForTest` installs it for the witness in `internal/wasi`.
3. **`Stop`'s refusal of a second concurrent round wraps `ErrStopInProgress`**, whose doc and message widen from a spawn's refusal to *"a stop round is in progress"*. One sentinel now names the state that two operations refuse on. Row A1 makes the same wrap in its own worktree, and the two are reconciled at rebase.
4. **The wasi door calls `SpawnFromHost`.** On `ErrClosed` it returns a well-typed value (no results, or a tid of 0) and a **nil error**, and the spawner then retires as `ErrTerminated`, not as a trap. The reason is mechanical:
   - `Close` sets `closed` and, in the same critical section, `exitReq` and `stopReq` on every live thread. The spawner is live, because it is in a host call. So by the time `admitWaiting` reads `closed`, the spawner's terminal marks are set.
   - With a nil error, `callHost` takes its normal path: `enterGuest`, then `leaveBlocked`, whose poll reaches `parkAtSafepoint`, which reads `exitReq` and terminates the thread. It retires with `ErrTerminated`, which `world.retire` keeps out of the fault slot. The value the door returned is never pushed.
   - With `ErrClosed` as its error, `callHost` would take its trap branch (`unmarkBlocked`, no poll), and the spawner would retire with a trap wrapping `ErrClosed`. `world.retire` would record that as the instance's fault, and an embedder that called `Close` would read `Fault` and be told its guest trapped. That is the sentence `ErrTerminated`'s doc forbids.

   **The premise is that the spawner belongs to the world that closed**, and for the door it holds by construction: the door is served to one module, its `in` is that run's only instance, and only that instance's threads run the guest code that calls the import.
5. **The component door stays on `SpawnAgent`.** `internal/component`'s `asyncHandles.spawnAgent` is reached through a canon built-in, so it runs in `callAdapter`, which holds **no blocked mark** ([ADR 0084](0084-the-component-loader-and-canonical-abi-lift-lower-for-value-types-sync-only-behind-gate-components.md)): the spawning agent counts as executing guest code. A wait there would have `Stop` waiting for the spawner while the spawner waited for `Stop`'s round to end, and the stop would expire at its deadline. And no public `Stop` reaches a component's core instance: rows A1 and A2 make stop public for a core `Instance` and a WASIP1 process, and no other non-test code calls `Instance.Stop`. **The trigger** for revisiting it is a public stop over a component instance. Its door would then need the wait inside `CanonCaller.Blocking`, which is the canon path's blocked mark.

## Consequences

**ADR 0068's sentence is true again for the door.** `ErrStopInProgress` is not reachable through it, because the door waits instead. `ErrForeignEntry` is not reachable through it either: a WASI module's imports are host functions, and a host function named as `mstart` is refused as `ErrThreadEntry`, which is not one of the two refusals the sentence names. A postscript on ADR 0068 points here. `ErrStopInProgress`'s doc comment is rewritten in the same slice.

**`Spawn` and `SpawnAgent` still refuse**, so `TestSpawnRefusesTheCasesItCannotAnswer`'s stop arm does not move. An embedder that spawns between its own `Stop` and `Resume` is told so, which is still the right answer for a caller that is not inside a host call.

**What a waiting spawner holds, and what ends the wait:**

- Its host call is counted in `world.hostCalls`, so `Close` waits for it. `Close` also closes the round's channel, so the wait ends, `admitWaiting` sees `closed`, and the spawner retires through Choice 4.
- Its blocked mark makes `Stop` count it stopped.
- A guest-requested teardown ([ADR 0090](0090-proc-exit-is-instance-scoped-and-its-teardown-is-a-request-routed-into-the-shutdown-mechanism-that-already-exists.md)) during a held round does not end the wait. A thread parked at a safepoint in that round does not leave it either, so the two are consistent: both wait for `Resume` or `Close`. The WASI runner's own `Close` ends both.
- A round whose `Stop` returned `ErrStopDeadline` is still in progress, so the spawn waits for the `Resume` that is the documented next call either way.

**Misuse degrades a stop, and does not hang one.** A `*Caller` can also be taken from inside a `CanonCaller` (`&cc.Caller`), which is not inside a blocked mark. A spawn waiting there would make a concurrent `Stop` expire at its deadline, and the spawn would complete after `Resume`. No site in this tree does it, and the limit is named rather than guarded.

**T-6's per-thread globals are built before the wait**, as `spawn` builds them before admission. Their initializers are constant expressions, which read only immutable globals, so they read the same values before the wait as after it.

## Witnesses

- `TestASpawnInsideAHostCallWaitsOutAStop` (`internal/interp`): a host function calls `Stop`, which returns nil because its caller is blocked, then spawns through `SpawnFromHost`. The wait seam fires, the test resumes, the spawn is admitted, and the guest completes. **Neuter: `admitWaiting` refuses as `admit` does**, and `Invoke` returns a host trap wrapping `ErrStopInProgress`.
- `TestACloseDuringAWaitingSpawnEndsTheSpawnerAsTerminated` (`internal/wasi`): the spawner is itself a spawned agent. Its spawn waits out a stop, the test calls `Close` instead of `Resume`, and `Fault` must stay nil. **Neuter: the door returns `ErrClosed` as its error**, and `Fault` reports the shutdown as a trap.
- **Must not move:** `TestStopRefusesASecondConcurrentStop`, which gains an `errors.Is(err, ErrStopInProgress)` assertion; every test in `internal/interp`'s `spawn_test.go`, `t5_test.go`, `sp1_test.go` and `safepoint_test.go`; and `internal/wasi`'s threads witnesses.

## The pre-registration

Only the door's spawn admission changes. With no round in progress, `admitWaiting` takes the lock, makes two checks and calls `addLocked`, which is `admit`'s work, and the wait is taken only during a round. The door adds a nil test of its seam and an `errors.Is` on the spawn's error. No call path, other host call or back-edge changes. **Forecast: no Serve, call or spawn benchmark row rises by more than 2%.** The falsifying observation is any such row rising by more than 2% in the janus A/B, which the chair takes.
