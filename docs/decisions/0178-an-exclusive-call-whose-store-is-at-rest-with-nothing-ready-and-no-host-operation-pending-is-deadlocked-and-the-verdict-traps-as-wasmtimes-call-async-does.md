# 0178 — An exclusive call whose store is at rest, with nothing ready and no host operation pending, is deadlocked, and the verdict traps as wasmtime's call_async does

Date: 2026-12-15 · Status: **accepted**, as A3 of the v0.22.0 plan ([#1687](https://github.com/scttfrdmn/burroughs/issues/1687), [#1699](https://github.com/scttfrdmn/burroughs/issues/1699)), which Scott approved in plan mode on 2026-12-14.
- **What the plan proposed:** *"a call traps with 'deadlock' when its event loop has no runnable thread and no pending host operation (timers, I/O, host waits)"*.
- **What this record settles:** which calls have an event loop to judge, how the judgement is read without a snapshot, and what it may not count.
- **What it changes and does not:** no contract text changes, and no public symbol is added.
- **Why no stamped ADR is reversed:** the plan's rule is narrowed to the one call it can judge soundly, so [ADR 0128](0128-a-guest-wait-holds-a-timer-that-never-fires-so-gos-deadlock-detector-cannot-end-the-host-and-a-wait-nothing-can-wake-blocks-for-ever.md)'s hang stands for every public entry point.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

Three rows of the component-model lane hang where the suite asserts wasmtime's `deadlock detected: event loop cannot make further progress`: `async/deadlock.wast:73`, and `async/switch-to-ready-callback.wast:359` and `:367` ([#1637](https://github.com/scttfrdmn/burroughs/issues/1637)). In each, a call reaches an async-typed task that waits on something no Thread of the store will ever make ready. The readings recorded on #1699:
- **wasmtime 49.0.3's `wast` passes all three.**
- **The model at fcdecfa3 has no deadlock rule.** `Store.tick` with no candidate does nothing. `canon_lift`'s sync tail, `trap_if(not candidates)`, sits inside `if not ft.async_`. Every task in these rows is async-typed, so the model's answer is a call that never resolves.
- **Burroughs hangs.** A stackful wait of an async-typed task is unjudged (grave #1267). A callback park's bound (`liftParkBound`, #871) is a backstop far above any real wait, not a verdict.

**So the trap is the embedder's choice, not the model's, and wasmtime makes it by API, not by guest.** Measured with wasmtime 49.0.3 (`.oracle/`), with the async features on:
- `deadlock.wast:73`'s component and #1303's `unwakeable-wait.wasm` both **trap** "deadlock detected" under `wasmtime wast`.
- Both **hang** under `wasmtime run`, killed at a 3 s bound (exit 124):
  - `deadlock.wast:73`'s component through `--invoke 'f()'`, with `-S p3=n`, with `-S inherit-stdin=n`, and with both;
  - `unwakeable-wait.wasm` as a p3 command, without p3, and through `--invoke 'run()'`.

wasmtime's source at the v49.0.3 tag says why:
- `Func::call_async` (`crates/wasmtime/src/runtime/component/func.rs`) runs the call under `run_concurrent_trap_on_idle`.
- The public `run_concurrent` (`concurrent.rs`) runs `do_run_concurrent(fun, false)`.
- `poll_until` raises `Trap::AsyncDeadlock` only when `trap_on_idle` is set, the host-future set is empty, and the call's future is still pending.
- `wasmtime run` drives both `--invoke` and the p3 command through the public `run_concurrent`.

**`call_async` holds its store exclusively.** It takes the store mutably, so no other call can begin while it runs, and nothing still to come can wake its waiter. `run_concurrent`'s caller may hold futures of its own that the store cannot see, so idle is not deadlock there.

**[ADR 0128](0128-a-guest-wait-holds-a-timer-that-never-fires-so-gos-deadlock-detector-cannot-end-the-host-and-a-wait-nothing-can-wake-blocks-for-ever.md) is stamped:** *"The wait hangs, as the pin and wasmtime 49.0.3 do"*. It names `ComponentConfig.Run`, `Instance.Call`, `burroughs run` and a parked `Component.Call`, and its witnesses read the hang through them. Its premise is `wasmtime run`'s reading, which still holds for `wasmtime run`.

**Burroughs has no event loop to ask.** A store is one `Instantiated`: the root walker and every instance it composes. After the walk they share one `storeLock` (`shareLock`). Calls into one store may run at once, on their own goroutines. Each executes guest code on its own stack until it parks. #1699's inventory found three facts that shape the choice:
- **There is no atomic snapshot.** No path nests one instance's `asyncHandles.mu` with another's, or a thread table's lock with its handles' lock. A scan therefore reads each instance at a different moment.
- **`threadRunning` does not mean executing.** A Thread is in that state while it waits for the run slot, for a task's entry, for a fence or a sync child call, and inside a futex wait.
- **The host-work count has four gaps.** `asyncHandles.hostWaitPendingLocked` is the park bound's waker test (ADR 0121, ADR 0148). It misses four wakers:
  - a TCP send, or a file write-via-stream writer, between two writes (G1);
  - an HTTP request body after its response (G2);
  - a generic async host impl (G3);
  - a cross-component resolve between the callee's teardown and the caller's store (G4).

  A callback task parked in `awaitEvent`, or waiting in `enterTask`, also leaves no mark a scan could read.

## Options

**The mechanism:**
1. **A timer.** Extend the park bound to stackful waits and lower it. *Costs:* a timer is not a verdict. It traps a slow host or a loaded machine and misses nothing faster. A lane row would pass by waiting rather than by being judged.
2. **A per-instance judgement**, as the sync tail is. *Costs:* deadlock is a property of the store. A wait in one instance is woken by another instance's Thread or host work, so one instance's view says nothing about the store's.
3. **An exact count of goroutines doing work for the store**, kept at every transition. A goroutine counts while it executes and stops while it parks, and zero is deadlock. *Costs:* each of the 18 kinds of park, and every waker, must move the count exactly, including those not yet written. One missed decrement is a hang, and one missed increment is a false trap.
4. **A conservative scan, read twice and bracketed by a generation.** Where a goroutine comes to rest, read every instance, and judge the store at rest only by positive evidence.

**The scope:**
- **(a) Every embedder call.** *Costs:* it reverses ADR 0128's stamp for `ComponentConfig.Run`, `burroughs run` and `Component.Call`, where `wasmtime run` hangs. It is also unsound. A public call may be joined by a later call that wakes it: `TestAHostCallIsAnsweredAtTaskReturnWhileTheTaskRuns` parks on a future that its later `release` call writes, and (a) traps it.
- **(b) An exclusive call only:** a call whose caller makes no other call into the store until it returns, as `call_async` holds its store. *Costs:* no public entry point reaches it. Exposing it is a public-API decision, declined until an embedder asks for a trap in place of the hang.

## Choice

**Option 4, scoped by (b).**

1. **Only an exclusive call is judged.**
   - `WithExclusiveCall` marks a call's context (an `internal/component` function, not public).
   - `storeLock` counts the calls in flight (`calls`) and the exclusive ones among them (`exclusive`). Both are counted from a call's entry to its finish (`beginCall`).
   - The verdict is asked only while `calls > 0` and every call in flight is exclusive.
   - The component-model lane's driver marks every call, as the suite's driver makes one command's call at a time.
   - `Component.Call`, `ComponentConfig.Run`, `CallRun` and `burroughs run` do not mark their calls, so ADR 0128's hang stands for them, as `wasmtime run`'s does.
2. **At rest is positive evidence, in every instance of the store, read under that instance's own locks (`atRest`).** Anything the scan cannot classify as at rest returns no verdict. Each instance must show:
   - **The Thread records**, under the table's lock:
     - nothing in the ready queue, and no promoted task awaiting re-entry;
     - each record `threadWaiting` with its `waitReady` false, or `threadSuspended`;
     - or the record is a callback task's implicit Thread in `threadRunning`, at rest only by its task (next item).

     Any other record is not at rest, whatever it is doing.
   - **The callback tasks:** each one those records name is either parked in `awaitEvent` with no pending event or cancellation, or waiting in `enterTask` behind an entry held now. An entry held by a task of this instance is at rest by these same rules.
   - **The instance's slots:** the run slot free (no chain, no scheduler holding it), and no fence writer counted.
   - **Host work:** no host operation pending (`hostWaitPendingLocked`), and no host store queued in an in-host window, the instance's or any agent's.
   - **Host peers (`hostPeerLocked`):** no unresolved subtask whose callee is not a guest lift of this store (G3), and no stream or future end with a host peer, present or still to come (G1, G2).
3. **The marks:**
   - `liftTask.parked`, written by `awaitEvent` under the instance's lock and cleared on every way out. A scan reads the park's readiness with the predicate the park uses.
   - `liftTask.entering`, written by `enterTask` while it waits.
   - `cmThread.embedder`, on the first implicit Thread a call's entry registers (`claimEmbedderCall`), so the scan can count the calls it found at rest.
   - `subtask.guestCallee`, on a cross-component lift's subtask, whose progress the callee's own records show.
4. **Two scans, bracketed by a generation (`judgeDeadlock`):**
   - **The scans:** the judge reads the generation and the counts, then scans every instance twice. Each scan must find every instance at rest, with as many calls' Threads at rest as there are calls in flight.
   - **The check after:** the generation, `calls` and `exclusive` must be unchanged, and no cross-component resolve may be in transit (G4's count, `resolving`). A callee raises it before its teardown unregisters it (`liftTask.resolveOwed`), and lowers it once its parent's subtask has resolved.
   - **What moves the generation:** a call's entry and its finish, and a resolve's landing.
   - **The transit count is a race guard.** Its window, between a callee's teardown and its parent's resolve, is one no witness reaches, and dropping the count's test fails nothing.
   - **Why this is sound:** no path holds two instances' locks, so a scan reads each instance at a different moment. A wake that lands in an instance already read is made by an actor that was not at rest when its own instance was read, in one scan or the other: a Thread running, a host operation pending, or a resolve in transit. Each of those voids the verdict. Otherwise the wake landed before the second scan read the woken instance, which is then not at rest. The one actor that needs no waker to begin is a call, and its entry moves the generation.
5. **Where the verdict is asked:** where a goroutine of the store has just come to rest. That is a held wait's suspension once it frees the slot, `awaitEvent`'s park once its mark is written, a scheduler once it frees the slot (`serve`, `acquireAndRun`), `enterTask` once its mark is written, and a spawned agent's wait (`agentWait`). A missing ask is a missed verdict, which is a hang, as before. It is never a false verdict. The neuter runs:
   - the held wait's ask is reached by `deadlock.wast:73` and by the empty-set witness;
   - `awaitEvent`'s by the parks-last witness;
   - `serve`'s by `switch-to-ready-callback.wast:367`;
   - `enterTask`'s, and its mark, by `:359` and `:367`;
   - `acquireAndRun`'s and `agentWait`'s are silent, since no witness has either as the store's last rest.
6. **The verdict is a trap that locks the store.** `storeLock.set` is called with the reason `deadlock detected: event loop cannot make further progress`, wasmtime's text. Every guest wait that can hold a call parked selects on the lock, so each parked call ends with `ErrInstanceLocked` wrapping the trap. **A wait the lock ended does not re-take the slot** (`suspending`): its Thread runs no more guest code, and a re-take can wait for ever on a fence whose reader is a Thread the lock left parked. Parked created Threads are reclaimed by `Close`, as after any trap (ADR 0105).
7. **A start function's wait is outside this record.** A3a judges it by the sync tail ([#1699](https://github.com/scttfrdmn/burroughs/issues/1699)), as wasmtime's `start_instance` traps on idle. The park bound stays as the backstop for whatever this record does not reach.

## Consequences

- **The three rows trap rather than hang, and every public entry point keeps ADR 0128's hang.** The witnesses:
  - **`TestAnExclusiveCallThatCannotProgressTrapsDeadlock`:** #1303's stackful wait, exported plainly. On an empty set it traps. Holding a pending `wait-for` timer, it is not judged, and it returns when the timer fires.
  - **`TestADeadlockWhoseLastRestIsACallbackParkTraps`:** `deadlock.wast:73`'s pair, with the callee's park moved after the caller's wait. wasmtime's `wast` traps it too.
  - **The public hang's witnesses, unchanged:** ADR 0128's `TestAnUnwakeableWaitHangsThroughTheLibrary` and `TestAnUnwakeableWaitHangsThroughBurroughsRun`, and `TestComponentCloseEndsACallBlockedInAWaitableSetWait` (the root package), whose call must park before `Close` ends it.
  - **The exclusive test's own neuter:** drop it, and those three fail, with `TestAHostCallIsAnsweredAtTaskReturnWhileTheTaskRuns` and two arms of `TestASyncFutureCopyBlocksAsThePinDoes`.
- **The plan's concurrent-calls witness does not apply.** It asked for two calls where one wakes the other, with no verdict. Under (b) a second call in flight is either exclusive, which breaks the first call's premise, or not exclusive, which withholds the verdict. The mixed case has no witness of its own.
- **A missed verdict is a hang, as before.** Item 2 errs that way wherever the tree cannot show rest:
  - a held slot with no executing guest;
  - a futex wait, which is invisible to the component package;
  - a served instance, whose open service counts as pending (ADR 0148);
  - any host-held end.

  Each such case stays where it is today. #1640's row is not one: it fails at the same rate with and without this record, A3a's tree 22 of 40 runs and this one 20 of 40, by a guest `unreachable` (A4's subject).
- **A false verdict needs a broken promise.** An exclusive call's caller that makes a second call while the first is parked may find the store locked. wasmtime cannot express this case, since `call_async` holds the store.
- **Cost:** a public call pays two atomic adds at entry and two at its finish. Each ask pays up to three atomic loads before it returns. The scans run only while every call in flight is exclusive. They are linear in the store's instances and their Thread records, and run on each transition into rest.
- **Missed verdicts are not counted.** Four kinds of waker are judged conservatively rather than measured: G1's and G2's host ends, G3's host subtasks, and every open service. Each only withholds a verdict, so none can make a false one.

## Rollback

The lane's mark is one context wrap in its call. Removing it restores the hang on the lane, and the rows return to the map as `fail`. Removing the asks does the same for every caller.
