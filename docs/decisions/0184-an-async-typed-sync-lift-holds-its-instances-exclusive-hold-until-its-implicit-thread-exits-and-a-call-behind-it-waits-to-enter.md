# 0184 — An async-typed sync lift holds its instance's exclusive hold until its implicit Thread exits, and a call behind it waits to enter

Date: 2026-12-17 · Status: **accepted**, as D2 of the v0.23.0 plan ([#1731](https://github.com/scttfrdmn/burroughs/issues/1731), [#1737](https://github.com/scttfrdmn/burroughs/issues/1737)). Scott approved that plan in plan mode on 2026-12-17. It says each row that chooses a design takes an ADR before its code, and #1737 records the row's readings before any code. No contract text changes and no public symbol is added. This record reverses no stamped ADR:
- [ADR 0101](0101-a-component-instance-executes-one-task-at-a-time-through-a-run-slot-released-only-where-the-reference-suspends.md)'s two slots stand. `entrySem` is still `exclusive_thread`, and it is still taken before the run slot. Point 1 gives it a second kind of holder.
- [ADR 0178](0178-an-exclusive-call-whose-store-is-at-rest-with-nothing-ready-and-no-host-operation-pending-is-deadlocked-and-the-verdict-traps-as-wasmtimes-call-async-does.md)'s verdict and rules stand. Point 4 adds the new holder and its waiters to the scan's records, so the rule reads them as it reads a callback task's.
- [ADR 0182](0182-a-cross-component-callee-starts-when-it-is-admitted-a-waited-entrys-lower-answers-starting-its-start-is-a-started-event-published-at-its-segments-end-and-a-cancel-ends-the-wait.md)'s late start stands, and point 2 applies it to a second kind of entry.
- [ADR 0183](0183-an-async-lower-of-an-async-typed-sync-lift-returns-at-the-callees-first-suspension-and-a-first-segment-that-suspends-over-its-callers-hold-leaves-that-hold-with-the-caller.md)'s three points stand. This record takes the first of its *not taken* items (#1724). An admitted entry's cancel still does nothing.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

#1724 is D2's subject. The model at fcdecfa3 states the rule:
- **`needs_exclusive()` is true for a sync lift.** It reads `not self.opts.async_ or self.opts.callback` (def:Task.needs_exclusive).
- **`enter_implicit_thread` waits while another Thread holds `exclusive_thread`, then sets it,** for an async-typed function only (def:Task.enter_implicit_thread). The Thread is added to the table after the wait.
- **`exit_implicit_thread` clears it** (def:Task.exit_implicit_thread), so the hold lasts across the callee's suspensions.
- **A cancel of a task still INITIAL resumes it to cancel before it starts** (def:Task.request_cancellation:"if self.state == Task.State.INITIAL:").

Burroughs took `entrySem` for a callback lift only (`asyncHandles.enterTask`). A sync lift took the run slot, which every suspension releases. So a second call entered at once, while a suspended async-typed callee still held the reference's exclusive hold.

`sync-lift-exclusive.wat` has four rows. In each, `$A`'s callback task async-lowers an async-typed sync lift of `$B` that suspends:

| Row | Then | wasmtime 49.0.3 | Burroughs before |
|---|---|---|---|
| `resumed` | async-lowers `kick`, async-typed | 10: `kick` waits, STARTING | 11: `kick` enters at once |
| `after` | async-lowers `late`, which returns 7 once the holder has returned and 9 before; waits for it | 107 | 129: `late` enters at once and reads 9 |
| `stuck` | async-lowers `cbk`, a callback lift, and WAITs on it | traps `deadlock detected` (wast) | traps `unreachable`: `cbk` enters at once, where its caller asserts STARTING |
| `cancelled` | async-lowers `late` behind the holder, then cancels it with the sync `subtask.cancel` | 103: CANCELLED_BEFORE_STARTED | traps: `late` returned inside its lower, so its subtask has no handle |

One sequence on one instance is read too: after `resumed`, an embedder's call of `$B.late` traps `deadlock detected` under wast.

## Options

**For the hold:**
- (a) **`entrySem`**, the callback lift's `exclusive_thread`, given a second kind of holder.
- (b) **A semaphore of the sync lift's own.** A callback task could then enter while a sync lift held its hold, which the reference forbids: it has one `exclusive_thread`.

**For when the Thread is registered:**
- (a) **Before the wait, as now,** with the record marked as entering. A waiting entry would take a Thread index the reference allocates only at admission.
- (b) **After admission, as the reference's `threads.add` follows the wait.** The deadlock scan cannot see a waiter that has no record, so the waiters are counted.

**For the start:**
- (a) **In the lower, as now** (`args.forCallee(c, onStart())`). A waiting entry would read STARTED, and a cancel against it would be CANCELLED_BEFORE_RETURNED.
- (b) **At admission, ADR 0182's rule.** The lower crosses the caller's words itself.

## Choice

**(a), (b) and (b)**, in five points.

### 1. The hold is `entrySem`, taken for an async-typed function's sync lift

`compFunc.invokeSync` takes it through `asyncHandles.enterExclusive` before it registers the implicit Thread, and so before the run slot. That is `entrySem`'s order wherever both are taken. A free hold is taken before anything else is asked. The holder is named once its Thread is in the table (`holdExclusive`, `asyncHandles.entrySync`), as `entryHolder` names a callback task.

The holder's exit is `leaveExclusive`: the name is cleared, the Thread leaves the table, and `entrySem` is released, in that order. An entry the release admits then allocates its Thread after this one is freed, as the reference does. A sync-typed lift takes no hold (def:Task.enter_implicit_thread:"if self.ft.async_:").

### 2. A wait to enter ends the first segment, and the callee starts late

An entry that finds the hold taken marks its first-segment record late (`liftTask.lateStart`) and ends the segment. Its lower then answers STARTING. The lower crosses the caller's words from `subtask.words` (`syncLiftAsAsyncImpl`), as `liftAsAsyncImpl` does, and the start is the record's (`liftTask.start`). `invokeSync` makes the start at admission, after the Thread is registered. A late start's STARTED event is published where the implicit Thread's segment ends (`liftTask.publishStart`, called by `fenceRelease`).

An entry that did not wait starts inside the first segment, so its lower answers STARTED, as before.

### 3. A cancel ends the wait

The lower's `onCancel` is `asyncHandles.cancelWaitingEntry`, which ends a waiting entry's wait. The entry returns `ErrCancelled` before it starts, and the lower's goroutine resolves the subtask with nothing, which the cancel arm reads as CANCELLED_BEFORE_STARTED. A cancel delivered just as the hold is taken is honoured, and the hold is released, because the canceller saw the entry waiting. Against an admitted entry the cancel does nothing, so a cancel answers BLOCKED (ADR 0183's point 2).

### 4. The deadlock scan reads the new holder and its waiters

- **A callback task waiting to enter behind a sync holder is at rest** when the holder's record is: the scan's entering check accepts `entrySync` as a named holder (`asyncHandles.atRest`). The `stuck` row reads this.
- **A waiting sync entry has no record,** so it is counted (`asyncHandles.syncEntering`). With no holder named, the scan reads the instance as not at rest.
- **An embedder's waiting call counts as an embedder call the instance holds** (`asyncHandles.syncEnteringEmbedders`), as its implicit Thread would once admitted.
- **The wait selects on the store's lock** (`storeLock.wait`). It ends with the lock's error when another call traps, or when the scan judges it deadlocked.

### 5. The wait ends at the call's context, and Close ends it through the holder

The wait ends at the call's context, which an embedder's call carries (#880's rule). **It selects on no stop of Close's.** Close ends the holder, by killing the parked Thread or ending its host wait, and the holder's exit releases the hold. The entry it admits then finds Close's stop at the run slot (ADR 0139).

## Not taken, each recorded

- **The late entry's own chain, and its reader of the caller's fence.** A late entry runs on its caller's chain (`runChainFrom`), as a callback task's late entry does. A scratch build took a fresh chain under a reader of the caller's fence (F1), and nothing distinguished it. The witnesses passed 3 of 3 plain and 3 of 3 under `-race` either way. Nothing the guest does reaches the difference until a future crosses a cross-component call. That is #1720's case (D5), after #1674, so the reader goes with D5, for both paths, where its witness can read it. #1720 records the sync path's twin.
- **Close's stop, and the waiting caller's engine, as cases of the wait.** A scratch build selected on both. `TestCloseEndsAnEntryWaitingForTheExclusiveHold` read the same with and without the stop, since Close ends the holder first. Code nothing reads is not kept.
- **The control row of a sync-typed second call.** It hung on main, where wasmtime reads 11, for a reason that is not D2's. A callee resumed by a switch inside its caller's own sync call waits on that caller. It is filed as #1736 (D7), and D2's fixture does not use that shape. A sync-typed call's entry with no hold is witnessed by `async-sync-lift`'s `kick` (`TestAnAsyncLowersSyncCalleeThatSuspendsIsNotJudged`).

## Consequences

- **The witnesses:**
  - `TestAnAsyncTypedSyncLiftHoldsItsInstanceExclusively` runs the four rows against `sync-lift-exclusive.reading`. The value rows are one call per instance, as `wasmtime run` makes. `stuck` is an exclusive call, as wast's `call_async` is.
  - `TestAnEmbeddersWaitToEnterIsJudgedADeadlock` runs the sequence: an exclusive call of `$B.late` behind the suspended holder traps `deadlock detected`.
  - `TestAWaitToEnterEndsAtItsCallsContext` is a plain call of `$B.late` behind the holder, which returns `ErrCancelled` at its context's end. It is Burroughs-only.
  - `TestCloseEndsAnEntryWaitingForTheExclusiveHold`: after `resumed`, Close ends both the holder's goroutine and its waiter's.
- **`TestAPendingSyncLoweredCallOutlivesTheParkBound` is reordered.** Its `block` is async-typed and sync-lifted, so it holds the hold while its sync lower is pending. Its `park`, a callback task, would now wait to enter behind it, which is the reference's answer. So `park` parks first and `block` enters beside it, since `park`'s WAIT releases the hold. A waker the test holds (`hostWaitsResolving`) covers the gap until `block` is pending, and it is dropped before the exposure. The neuter it names, the sync lower's term dropped from `hostWaitPendingLocked`, still fails it, 3 of 3.
- **The goroutine census is unchanged:** no new goroutine, and `syncLiftAsAsyncImpl`'s still ends at Close.

## The build, as measured

On darwin/arm64 at go1.26.12:
- **The lanes:** the component-model lane is unchanged, at 1112 pass, 0 fail, 384 unsupported, 384 blocked and 1 nyi-fail. No row of it reaches an async-typed sync lift's second call. The WASI 0.3 lane is unchanged, at 53 pass and 2 mapped.
- **The four witnesses** pass 20 of 20 under `-race` and 100 of 100 plain.
- **Neuters, each named at its site:**
  - point 1, take no hold: every row reads main's answer. `resumed` reads 11 and `after` 129, `stuck` traps `unreachable`, `cancelled` traps on a handle 0, and the Close witness reads 11;
  - point 2, the wait not ending the segment: `resumed`, `after` and `cancelled` do not return within 10 s;
  - point 2, the start made in the lower: `cancelled` reads 104, CANCELLED_BEFORE_RETURNED. The lower still answers STARTING, as the late mark says (`answerStateLocked`);
  - point 3, a cancel that delivers nothing: `cancelled` does not return within 10 s;
  - point 4, the entering check reading only a callback holder: `stuck` does not return within 10 s;
  - point 4, no waiting embedder counted: the sequence's exclusive call does not return within 10 s;
  - point 4, the wait without the lock's case: the same;
  - point 4, the waiters' count dropped from the scan: nothing fails, in the witnesses 20 of 20 plain and 10 of 10 under `-race`, nor in the lane. It guards the window between a holder's release and its waiter's admission. Today the holder's own marks also hold that window: a lower's resolve in transit (ADR 0178's G4), an embedder's call not yet counted, or a sync caller still executing. It is kept because a verdict there would be a false one, where a missing guard elsewhere costs a hang;
  - point 5, the wait with no context case: `TestAWaitToEnterEndsAtItsCallsContext` does not return within 10 s.

## Rollback

Point 1 alone is the behaviour: drop the hold in `invokeSync`, and every row reads main's answer again. Points 2 to 5 serve it and do nothing without it. None of them moves a public path.
