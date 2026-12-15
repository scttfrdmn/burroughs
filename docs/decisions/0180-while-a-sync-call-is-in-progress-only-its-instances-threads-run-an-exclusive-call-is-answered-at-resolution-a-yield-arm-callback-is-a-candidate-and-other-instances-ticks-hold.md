# 0180 — While a sync call is in progress, only its instance's Threads run: an exclusive call is answered at resolution, a YIELD-arm callback is a candidate, and other instances' ticks hold

Date: 2026-12-15 · Status: **accepted**, as A4 of the v0.22.0 plan ([#1687](https://github.com/scttfrdmn/burroughs/issues/1687), [#1700](https://github.com/scttfrdmn/burroughs/issues/1700)). Scott approved that plan in plan mode on 2026-12-14. Its row for A4 reads *"An ADR is written if the reading changes ADR 0101's scheduler rule"*, and this is that ADR. No contract text changes and no public symbol is added. This record reverses no stamped ADR:
- [ADR 0101](0101-a-component-instance-executes-one-task-at-a-time-through-a-run-slot-released-only-where-the-reference-suspends.md)'s point 5 kick stands for every call that is not exclusive. Point 3 below holds that kick only under the suite driver's marker. The amendment is the one the plan's approval names.
- [ADR 0136](0136-a-callee-resolves-its-caller-at-task-return-and-runs-on-to-its-exit-and-a-host-call-of-an-export-carries-an-own-each-way-through-a-table-of-its-own.md)'s *"`CallValues` and `Component.Call` are answered at the exit"* stands for a public call. Point 1 answers an exclusive call at the return, as ADR 0178 traps only an exclusive call.
- [ADR 0100](0100-phase-1-of-the-shared-everything-threads-family-is-modelled-behind-gate-cm-threads-each-form-landing-only-once-it-has-a-committed-oracle.md)'s sync branch keeps its rule, `trap_if(not candidates)`. Point 2 adds a candidate the reference counts, and closes part of the edge that amendment recorded as open.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

Four rows of the component-model lane are A4's subject:
- `async/during-sync-call-exclusive-resume.wast` rows 59 and 102;
- `async/during-sync-call-may-block-if-other-ready-threads.wast` row 206;
- `async/during-sync-call-no-sibling-resume.wast` row 156, #1640's flake.

wasmtime 49.0.3's `wast` passes all three files. The readings are on #1700.

The model at fcdecfa3 states three rules that bear on them:
- **A sync-typed task that blocks runs only its own instance's ready Threads.** `canon_lift`'s tail is `if not ft.async_: while task.state != RESOLVED: candidates = { t for t in inst.threads if t.ready() }; trap_if(not candidates); random.choice(...).resume()` (def:canon_lift).
- **A callback task at its YIELD arm is ready** once no task holds `exclusive_thread`. The arm is `thread.wait_until(lambda: inst.exclusive_thread is None)` (def:canon_lift), and `Thread.ready` holds for a waiting Thread whose `ready_func` holds.
- **A ready Thread outside a sync tail runs only at the top.** `Store.tick` asserts `nesting_depth == 0` (def:Store.tick), so it runs no Thread while a call is executing. An embedder's `Store.invoke` is answered by `on_resolve`, which `Task.return_` calls at `task.return` (def:Task.return_).

Burroughs diverged in three places, one per rule, each read in a scratch prototype before this record:

1. **59, 102 and 206 hang at their first call.** `arm` (or `setup`) is an async callback task that resolves and then YIELDs until a later sync call wakes it, and `CallValues` answers at the task's exit. wasmtime's `Func::call_async`, which its `wast` uses, returns at the resolution and leaves the task in the store.
2. **The rows after them, once answered, trap.** Rows 60 and 207 trap *"cannot block a synchronous task before returning"* where the model returns 42. The sync branch (`cmScheduler.serve`) traps a suspended sync task's implicit Thread whenever its chain ends with an empty ready queue. A callback task at its YIELD arm is in no queue, so `sync-block` traps before `ping-cb` can wake it.
3. **156 is flaky.**
   - `Sibling.arm` leaves 8 `resume-later`'d Threads, each of whose bodies is `unreachable`.
   - Its return frees Sibling's run slot, and ADR 0101's point 5 kicks Sibling's scheduler, which is Burroughs' `Store.tick`.
   - The first Thread's trap then locks the store, in a race with `run`'s return.
   - In the model those Threads wait for a tick, and no tick runs while `run` executes. The 40-run rate test read 14 of 40 failing.

## Options

**For 1, the answer:**
- (a) **Answer every embedder call at the resolution.** *Costs:* `Component.Call` documents its cancellation as *"from a task that ended"*, and ADR 0136 kept it answered at the exit. Guest code would also run with no call in flight on every public path. That is public behaviour, and no consumer asks for it.
- (b) **Answer an exclusive call at the resolution**, under ADR 0178's marker (`WithExclusiveCall`). It is a property of `Func::call_async`, which also holds the store exclusively. The task runs on, on its own goroutine.
- (c) A second marker. *Costs:* it would be a second internal surface for one caller, the lane, which drives both properties as one driver does.

**For 2, the candidate:**
- (a) **Any async lift in flight is a candidate**, as `syncTail` already counts one for a sync *wait*. *Costs:* measured, it hangs row 171. Its `arm` is a cross-component callee past its first segment, so ADR 0095's F1 fence admits it only while its caller executes no guest code. The caller holds its slot across the sync call, so the task can never run.
- (b) **A callback task at its YIELD arm whose next segment needs no fence.** It is marked at the entry that returned YIELD, under the run slot, and unmarked at the entry that returns anything else. *For:* it is the model's candidate where Burroughs can run it.

**For 3, the tick:**
- (a) **Hold every kick while a sync-typed task is in progress.** *Costs:* row 60's wake is a kick. `ping-cb` readies `sync-block`'s Thread and EXITs, and the kick at its release is the sync tail's own resumption. A prototype whose test for "blocked" left the ready state out held that kick, and row 60 hung.
- (b) **Under an exclusive call, while any sync-typed task is in progress in the store, hold the kick of an instance that has no blocked sync-typed task.** A blocked sync-typed task is one whose implicit Thread is suspended, waiting or ready. The held kicks are delivered when the store's last sync-typed task ends.
- (c) Hold kicks for every call. *Costs:* concurrent embedder calls, which ADR 0101 serves on a parallel host, would wait on each other's sync tasks, and the model has one caller.

## Choice

**(b) for each.**

### 1. An exclusive call is answered at its task's resolution

`invokeWithPending` runs an exclusive call's async lift on its own goroutine (`runLiftTaskAnsweredAtReturn`). The call returns at the first of two events:
- **the task's resolution**, read from `resolvedCh`, which A2's `resolveLocked` closes. The call returns the task's result, or `ErrCancelled` for a cancelled resolution;
- **the loop's end**, with what it returned.

The task's implicit Thread gives up the call's embedder claim when the call is answered, so ADR 0178's judgement counts it as a Thread no call is waiting for. The loop then runs on. A trap it meets later locks the store (`storeLock.set`), and the next call reports the lock. Close ends the loop as it ends any entry waiting for the run slot (ADR 0139). The call's context, cancelled by its caller after the answer, is refused by `requestCancelLocked`, since the task has already resolved.

**The goroutine is a new engine site, and this record authorises it** (`internal/testenv`'s census, `TestEveryEngineGoroutineIsAtASiteADecisionAuthorises`). One goroutine is started per exclusive call of an async export. It runs the loop the calling goroutine ran before, `runLiftTaskToResolution`, and what it changes is who waits for that loop, not what the loop does:
- **It adds no boundary crossing.** Its guest code runs only inside the loop's entries, each under the instance's run slot (ADR 0101), so it never executes beside another task's guest code in the instance. A later call on the calling goroutine takes the same slot. The task's result is read under `asyncHandles.mu`, where `resolveLocked` wrote it.
- **#662's table twin is not newly reachable.** No agent is started, so no second image can be held: a `table.set` through an abandoned image needs a grower and a sibling agent, and this goroutine is neither.
- **It ends three ways:** the loop returns at the task's exit; a trap ends it and locks the store; or `Close` ends it as it ends an entry waiting for the run slot (ADR 0139).

### 2. A callback task at its YIELD arm is a sync task's candidate

`liftTask.yieldArm` is set by the entry whose callee or callback returned YIELD, in `compFunc.entryLeave` before the entry slot is released. It is cleared by the entry that returns anything else.

**The sync branch counts an unfenced task so marked as a candidate** (`cmScheduler.liftCandidate`). A sync task whose chain ends with one parks without a trap, and the task's next entry runs.

**An entry that leaves the YIELD arm re-judges** (`asyncHandles.judgeKick`). With a sync-typed task blocked in the instance, it sends the scheduler a tick. If no candidate remains, the scheduler's idle chain traps the suspended sync task (`suspendedSyncWithoutCandidate`), which is the reference re-entering its loop and finding nothing. This closes, for this case, the edge ADR 0100's sync-branch amendment recorded: *"The reference would re-enter its sync loop whenever control came back, and would trap if nothing were ready then."*

### 3. An exclusive sync-typed call holds every other instance's tick

`storeLock.syncTasks` counts the sync-typed tasks in progress in the store, from `invokeSync`'s entry to its exit. `asyncHandles.kick` holds a kick, and records it in `storeLock.heldKick`, when three things are true:
- every call in flight is exclusive;
- a sync-typed task is in progress;
- this instance has no blocked sync-typed task (`threadTable.hasBlockedSyncTaskLocked`).

When the count returns to zero, `storeLock.syncTaskEnd` kicks every instance of the store. A held kick is the model's `Store.tick` waiting for nesting depth 0, and the kick of an instance with a blocked sync-typed task is that task's sync tail, which runs its own instance's ready Threads.

## Consequences

- **The four rows pass, and so do the three they blocked** (60, 103, 207). Row 171 still traps, and 156 runs deterministically.
- **Named limits:**
  - **A public call is answered at the exit and kicks as before**, by ADR 0136 and ADR 0101. A public opt-in, such as a `Call` that is answered at the return, is declined until a consumer asks for it. A host that needs the answer at the return has `callReturning`, which `serve` uses.
  - **A fenced callback task at its YIELD arm is not a candidate.** The model can resume it inside its caller's sync call, and Burroughs' F1 fence cannot. A sync task waiting on one alone traps, which is the behaviour before this record. Row 171 reads the trap on both oracles.
  - **A callback task parked in WAIT with an event pending is not counted either.** The model counts it through `wait_from_callback`'s `ready_func`. This also errs towards the trap Burroughs already gave. No row constructs it.
  - **A held kick is delivered at the last sync-typed task's end**, not at the next call. The model leaves the tick to its host, and wasmtime ticks during the next `call_async`. Both orders are in the model's set.

## The build, as measured

On darwin/arm64, at A2's head. The code is in `internal/component/synccall.go`, with the entry's mark in `compFunc.entryLeave` and the hold in `asyncHandles.kick`.

- **The lane:** 1101 pass, 9 fail, 386 unsupported, 384 blocked and 1 nyi-fail, 20 of 20 runs.
  - Rows 59, 102 and 206, and #1640's row 156, leave the map. The pass floor rises to 1101, and the map then holds no `flaky` row, so the floor has no slack. The blocked ceiling falls from 387 to 384, since rows 60, 103 and 207 now run.
  - The 9 fails are A5's and A6's rows.
- **#1640's rate test,** 40 runs of `during-sync-call-no-sibling-resume.wast`: 0 of 40 fail. It read 14 of 40 before.
- **The witnesses** are in `syncthreads_test.go`, and each was neutered and run:
  - `TestAnExclusiveCallIsAnsweredAtItsTasksResolution`. With point 1 dropped, the exclusive call does not end.
  - `TestASyncTaskIsWokenByACallbackTaskAtItsYieldArm`. With `liftCandidate` false, `sync-block` traps *"cannot block a synchronous task"*. With `judgeKick` a no-op, the exit arm's `sync-block` does not end.
  - `TestAnExclusiveSyncCallHoldsAnotherInstancesTick`, 20 fresh stores. With `holdKick` false, it fails on the store's lock 3 of 3.
- **Unchanged:** `internal/component`'s tests, the root package's, `cmd/burroughs`' (with the WASI 0.3 lane at 53 pass and 2 mapped), `internal/spec`'s and `internal/testenv`'s.

## Rollback

Each point stands alone:
- Point 1: run every async lift through `runLiftTaskToResolution`, and rows 59, 102 and 206 hang again.
- Point 2: drop `liftCandidate` from the sync branch, and rows 60 and 207 trap.
- Point 3: drop the hold from `kick`, and 156 is flaky again.

None of them moves a public path.
