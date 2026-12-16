# 0182 — A cross-component callee starts when it is admitted: a waited entry's lower answers STARTING, its start is a STARTED event published at its segment's end, and a cancel ends the wait

Date: 2026-12-16 · Status: **accepted**, as A6c of the v0.22.0 plan ([#1687](https://github.com/scttfrdmn/burroughs/issues/1687), [#1702](https://github.com/scttfrdmn/burroughs/issues/1702)). Scott approved that plan in plan mode on 2026-12-14. It says an ADR comes first wherever a slice chooses a design, and A6's readings on #1702 named this mechanism's design question before any code. No contract text changes and no public symbol is added. This record reverses no stamped ADR:
- [ADR 0095](0095-a-cross-component-async-call-is-a-siblings-lift-adapted-to-the-lower-side-the-substrate-already-wants-run-on-one-goroutine-per-call.md)'s F0 and F1 stand. *"An entry that must wait"* still ends the first segment, and point 2 publishes the late start's event where F1's reader is released.
- [ADR 0123](0123-a-tcp-socket-is-a-host-resource-over-a-shared-connection-connect-is-an-async-method-whose-spilled-parameters-are-loaded-flat-and-send-and-receive-are-host-stream-goroutines-behind-a-network-grant.md)'s load of spilled parameters at the lower stands, and point 1 keeps every read of the caller's memory there.
- [ADR 0178](0178-an-exclusive-call-whose-store-is-at-rest-with-nothing-ready-and-no-host-operation-pending-is-deadlocked-and-the-verdict-traps-as-wasmtimes-call-async-does.md)'s verdict and its rules stand. Point 4 repairs two of its marks, so that each says what the rule reads it as saying.
- [ADR 0181](0181-a-subtask-cancel-resumes-a-callee-at-its-wait-or-yield-arm-in-either-form-on-the-cancellers-chain-and-the-async-form-answers-what-that-resumption-made-of-the-subtask.md)'s `resumes` gains a second case (point 3), the model's other arm of the same call.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

`async/reentrance.wast` row 346 is A6c's subject. wasmtime 49.0.3's `wast` passes the file, and the readings are on #1702.

The root's `a`, an async-typed callback lift, makes an async call of `$C.c`, which makes an async call back into the root's `b`. `a`'s first segment holds the root's entry throughout. So `b` cannot enter, and its subtask is still STARTING when `c`'s lower returns. The row checks that, and Burroughs answered STARTED.

The model at fcdecfa3 states the rule:
- **A callee waits to enter before it starts.** `canon_lift`'s Thread calls `enter_implicit_thread` first, which waits while the instance has backpressure, including an exclusive task holding it (def:Task.enter_implicit_thread:"if has_backpressure() or self.inst.num_waiting_to_enter > 0:"). Only then does `task.start()` call the lower's `on_start`.
- **`on_start` is the move to STARTED, and after the lower returned it is an event** (def:canon_lower.on_start:"subtask.state = Subtask.State.STARTED"). Once the lower answers STARTING, `maybe_on_progress` sets the subtask's pending event, which reads the subtask's state when it is delivered. So the resolution replaces it if that comes first.
- **A caller runs only between its callees' segments.** One thread runs at a time, so a caller that wakes sees a callee's segment whole. A callee that starts and returns in one segment is RETURNED by the time its caller can take an event.
- **A cancel of a task still waiting to enter resumes it there, and it never starts.** `request_cancellation`'s INITIAL arm resumes the implicit Thread directly (def:Task.request_cancellation:"if self.state == Task.State.INITIAL:"). `enter_implicit_thread` then delivers the cancel and cancels the task, and `on_resolve(None)` finds the subtask STARTING, so it resolves CANCELLED_BEFORE_STARTED. Either form of `subtask.cancel` answers 3 inline.

Burroughs diverged in three places, each read in a scratch build before this record:

1. **The adapter called `onStart` in the lower,** before the callee's goroutine started (`liftAsAsyncImpl`). So the subtask was STARTED before the callee had entered, and a lower whose callee had to wait answered STARTED.
2. **A subtask's only event was its resolution** (`subtask.pendingEventLocked`). Nothing could have delivered a STARTED, and with point 1 the state was never reachable.
3. **A cancel did not end a wait to enter.** The task waited for admission, then started and entered the guest, where the model never runs it. A sync canceller whose own call held the entry waited on itself until `subtaskCancelBound`.

## Options

**For 1, when the subtask starts:**
- (a) **In the lower**, as before. The row fails.
- (b) **At the callee's admission, with the caller's arguments read there too**, as the model's `on_start` lifts them. The read would run on the callee's goroutine after the lower returned, and a bad pointer would fail the callee, which resolves the caller with no value: #1717's false-pass shape.
- (c) **At the callee's admission, with the caller's arguments read in the lower, as now.** The state moves where the model moves it, and every read of the caller's memory stays on the caller's goroutine, where a bad pointer traps the caller.

**For 2, how a late start is seen:**
- (a) **Not at all.** A caller waiting on a subtask that starts and then blocks would wait forever.
- (b) **A pending STARTED event, published at the start.** The caller's wait takes an event outside its run slot, so it could take STARTED while the callee is still in the segment that returns.
- (c) **A pending STARTED event, published at the end of the segment that made the start**, and read at delivery as the model's `subtask_event` reads the state.

**For 3, a cancel during the wait:**
- (a) **Delivered at admission**, as before. The guest runs where the model never runs it.
- (b) **The wait ends, and the task never enters.**

## Choice

**(c), (c) and (b)**, and point 4, which repairs two marks the first three made reachable.

### 1. A cross-component callee starts at its admission, and its arguments are read in the lower

The lower hands the adapter its caller's words (`subtask.words`), and the adapter crosses them there as before (`asyncCrossArgs.forCallee`). The move to STARTED is the task's (`liftTask.start`), and `asyncHandles.enterTask` makes it once, when the first entry is admitted. An entry that does not wait is admitted inside the first segment, so the lower reads STARTED as before. One that waits ends the first segment at the wait (F0), so the lower answers STARTING.

**The divergence kept, stated:** the model lifts the caller's arguments at `on_start`, and Burroughs reads them at the lower. They differ only for a caller that writes its argument memory between a STARTING answer and the callee's start, and the model leaves that memory the caller's to keep until STARTED.

### 2. A late start's STARTED event is published when its segment ends

The wait marks the start late (`liftTask.lateStart`, `subtask.lateStart`) before it ends the first segment, so the lower answers STARTING whichever lands first (`subtask.answerStateLocked`). The start then owes an event (`subtask.startOwed`). It is published where the callee's implicit Thread releases its reader of the caller's fence (`fenceRelease`, `subtask.publishStartLocked`), which is the end of the segment the start was made in. A callee that resolved in that segment publishes nothing, and its caller takes RETURNED.

**Not at the start, which was built and measured first.** Published there, the event was taken while the callee was still in the segment that returns. Under `-race` the witness's starting row read STARTED with no result stored, and its progress row's cancel answered BLOCKED, the callee not yet at its WAIT arm. The plain build passed every time.

### 3. A cancel ends the wait to enter

`enterTask`'s wait also ends on the task's cancel request, while the task has never entered. The entry is refused, the task ends with no result, and the adapter resolves the parent's subtask with nothing. The subtask never started, so `onResolve`'s cancel arm resolves it CANCELLED_BEFORE_STARTED.

ADR 0181's `resumes` is also true for a task waiting to enter, which is the model's INITIAL arm. So the async form waits for that end and answers 3 inline, as the sync form does. The wait's mark moves ahead of the first segment's end, so a canceller released by that end finds it set.

### 4. Two of ADR 0178's marks say what its scan reads them as

Row 346 is the first row to reach either. Each mark is repaired, and the rule is not touched:
- **The entry's holder is named** (`asyncHandles.entryHolder`). A task waiting to enter is at rest only behind a holder other than itself. The semaphore's length alone read a waiter that had just taken the entry, before it named itself, as at rest behind itself, and the row trapped "deadlock detected".
- **A park's delivery takes its mark off under the same lock** (`asyncHandles.awaitEvent`). The deferred clear ran after the unlock, so a scan between the two read a task about to run as parked with nothing pending. The row trapped about once in a few hundred runs under `-race`, its callee's `resolveEnd` asking in that window.

**Not taken: a waited entry on a chain of its own.** The entry after a wait still runs on its caller's chain (`liftTask.takeFirstChain`), as it did before this record. F1's re-entry rule then admits the caller's writer while that entry's reader is in flight. No row reaches it: a caller woken in the middle of such a segment needs a wake from a cross-component future, which #1674 declines. It is filed with that trigger as #1720.

## Consequences

- `async/reentrance.wast:346` passes and leaves the map. The lane's pass floor rises by one, and its one remaining `async/` fail is `reentrance:658`, A6d's.
- `TestACalleeThatWaitsToEnterStartsWhenItEnters` is the witness, at `start-deferred.wat`'s four rows in both gate states, each wasmtime 49.0.3's reading 10 of 10. `TestATakenParkIsNotAtRest` witnesses point 4's park repair, with two seams.
- A cancel of a task waiting to enter answers 3 where it hung or answered BLOCKED. ADR 0094's amendment 2 noted that status 3 was unreachable in this adapter. That no longer holds, and the comment that said it is rewritten.

## The build, as measured

On darwin/arm64 at go1.26.12:
- **The lane** (`TestComponentModelSuite`): 1111 pass, 1 fail, 384 unsupported, 384 blocked and 1 nyi-fail. The fail is `reentrance:658`, A6d's.
- **The witness** passes 10 of 10 under `-race` and 20 of 20 plain, with `TestAnAsyncCancelResumesAnArmedCallee` alongside it. Row 346 passes 600 of 600 under `-race`. Before point 4's park repair it failed once in 300, and the verdict was reached six times.
- **Neuters, each named at its site:**
  - point 1, `onStart` in the lower again: every witness row fails in both gate states. The starting row reads 801,
    the progress row does not return within its bound, both cancel rows read 577, and row 346 traps `unreachable`;
  - point 2, skip the late mark: the progress row does not return within its bound. The starting row and row 346 still pass, because the lower reads the state before the wait ends;
  - point 2, publish nothing: the progress row does not return within its bound;
  - point 2, publish at the start: under `-race`, in 20 runs, the starting row reads 16 in 19 and the progress row 3856 in 18. The plain build passes 20 of 20, so `make race` is the gate that sees it;
  - point 3, drop the wait's cancel arm: neither cancel row returns within its bound;
  - point 3, drop `resumes`'s second case: the cancel-starting row reads 752, the async cancel answering BLOCKED;
  - point 4, the semaphore's length for the holder: row 346 traps "deadlock detected" in 9 of 10 runs;
  - point 4, the park's mark left to its deferred clear: `TestATakenParkIsNotAtRest` traps "deadlock detected" in 5 of 5.

## Rollback

Each point stands alone:
- Point 1: call `onStart` in the lower again, and row 346 fails.
- Point 2: drop the progress event, and the witness's progress row hangs.
- Point 3: drop the wait's cancel arm, and both cancel rows hang.
- Point 4: undo either repair, and row 346 traps "deadlock detected" at the rate above.

None of them moves a public path.
