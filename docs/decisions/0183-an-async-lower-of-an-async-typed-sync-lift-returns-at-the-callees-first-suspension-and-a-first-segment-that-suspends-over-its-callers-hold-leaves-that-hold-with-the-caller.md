# 0183 — An async lower of an async-typed sync lift returns at the callee's first suspension, and a first segment that suspends over its caller's hold leaves that hold with the caller

Date: 2026-12-16 · Status: **accepted**, as A6d of the v0.22.0 plan ([#1687](https://github.com/scttfrdmn/burroughs/issues/1687), [#1702](https://github.com/scttfrdmn/burroughs/issues/1702)). Scott approved that plan in plan mode on 2026-12-14. It says an ADR comes first wherever a slice chooses a design, and A6d's readings on #1702 named this mechanism's design question before any code. No contract text changes and no public symbol is added. This record reverses no stamped ADR:
- [ADR 0095](0095-a-cross-component-async-call-is-a-siblings-lift-adapted-to-the-lower-side-the-substrate-already-wants-run-on-one-goroutine-per-call.md)'s F0 and F1 stand. Point 2 gives a sync callee the first segment F0 gives a callback callee, and its later segments are F1's.
- [ADR 0101](0101-a-component-instance-executes-one-task-at-a-time-through-a-run-slot-released-only-where-the-reference-suspends.md)'s rule that *"a suspension releases the whole slot, whatever the depth"* stands where its premise holds: the outer entries of the suspending chain are blocked in host code, not executing. Point 3 is the hold where they are not. An async lower waits on a first segment and returns when it ends, so the lender's frames run on. That case was already reachable on main by a callback callee (Context), and there the rule left the lender executing with no hold.
- [ADR 0121](0121-wait-for-and-wait-until-are-async-host-imports-on-the-hosts-monotonic-clock-cancelled-inline-and-stopped-by-close-and-a-sync-lifted-function-blocks-or-traps-by-its-type.md)'s choice 3 stands: a sync-lifted function's wait is judged by its type (grave #1267). Point 1 is the scheduler's sync branch, which judges a suspension, not a wait.
- [ADR 0178](0178-an-exclusive-call-whose-store-is-at-rest-with-nothing-ready-and-no-host-operation-pending-is-deadlocked-and-the-verdict-traps-as-wasmtimes-call-async-does.md)'s G3 and G4 stand. Point 2 counts its callee's progress as the store's own, and counts the resolve in transit across the teardown.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

`async/reentrance.wast` row 658 is A6d's subject. wasmtime 49.0.3's `wast` passes the file, and the readings are on #1702.

The host calls `$A.run`, which is sync-typed and sync-lifted. `run` makes a sync call of `$B.mid`, and `mid` async-lowers `$A.inner`, which is async-typed but sync-lifted. `inner` suspends, `mid` must read STARTED, and `run` then `thread.yield-then-resume`s `inner`, which returns 42. `$B.check` polls the subtask as RETURNED.

The model at fcdecfa3 states the rule:
- **Only a sync-typed function's lift drives its callee past a `block()`.** `canon_lift` runs the callee in `thread.resume()`, which returns at the callee's first `block()`. The drive loop, and its `trap_if(not candidates)`, are inside `if not ft.async_:` (def:canon_lift:"if not ft.async_:"). So an async-typed callee that suspends returns control to the lower.
- **The async lower answers what the subtask is,** STARTED here (def:canon_lower). A sync lower waits for the resolution instead (def:canon_lower:"thread.wait_until(subtask.resolved)").
- **A `block()` returns control to the lower with nothing else run.** The lender's code goes on, and the suspended Thread runs again only when something names it. A `block(switch_to)` runs the named Thread first, inside the same `thread.resume()`.

Burroughs diverged in three places, each read in a scratch build before this record:

1. **The scheduler's sync branch trapped the suspension** (`cmScheduler.serve`, `hb.from.task == nil`): *"cannot block a synchronous task before returning: it suspended with no other Thread ready to run"*. The branch is keyed on the lift's form, and the callee here is a sync lift.
2. **An async lower of a sync lift ran the callee to completion inside the lower,** on the caller's goroutine (`bindCrossComponent`'s `!callee.async` arm, #1050). A goroutine that runs the callee cannot stop at its suspension, so the lower could never answer STARTED.
3. **A first segment that suspends over its caller's hold gave the whole hold away.** A callee's first segment runs on its caller's chain (F0's corollary). Where that chain already held the callee instance's run slot, the entry re-enters it one level deeper. The suspension then saved every level and handed the slot to the scheduler, as ADR 0101 says. But the lower returns at that suspension, so the caller's code runs on in the instance with no hold. This was already reachable on main by a callback callee. A variant of row 658 whose `inner` is callback-lifted panicked *"park appended to the ready queue with the run slot not held"*, where wasmtime reads 42.

## Options

**For 1, which suspensions the sync branch judges:**
- (a) **Every sync lift's, as before.** Row 658 traps.
- (b) **A sync-typed function's only**, as the wait's judgement is keyed (ADR 0121). The readings on #1702 proposed this. It also exempts an async-typed sync lift that a sync lower or a host call made, where something does wait on the callee, and no row or witness reads that case.
- (c) **Every sync lift's except one an async lower started.** That is exactly the callee the model's `canon_lift` returns from, and whose caller runs on.

**For 2, how the lower returns at the first suspension:**
- (a) **The inline arm, with the lower stopping at the suspension.** It runs on the caller's goroutine, which is the callee's stack, so it cannot.
- (b) **The callee on a goroutine of its own, with the lower waiting for its first segment**, as `liftAsAsyncImpl` does for a callback callee (F0). The caller is resolved from the callee's goroutine after the call returns.
- (c) **As (b), with the caller resolved inside the callee's slot**, between the result's lift and `post-return`, as the model's `task.return_` precedes `post_return`.

**For 3, what a suspension over a lent hold gives up:**
- (a) **The whole slot, as before.** The lender runs with no hold.
- (b) **Only the suspending Thread's own levels, with the slot handed to the scheduler.** The scheduler would run a ready Thread while the lender also runs.
- (c) **Only its own levels, with nothing handed on.** The lender keeps the levels it held before the entry and runs on under them. Its release frees the slot and kicks the scheduler, as any release does.

## Choice

**(c), (c) and (c)**, with two corollaries of point 3 and one refusal.

### 1. The sync branch skips a sync lift an async lower started

The implicit Thread of a sync lift that an async cross-component lower started carries that lower's first-segment record (`cmThread.seg`). The sync branch (`cmScheduler.serve`) and its twin (`suspendedSyncWithoutCandidate`) skip such a Thread. Nothing waits on that callee: its lower has returned, and its caller runs on.

**Keyed on the lower, not the type, which refines the readings on #1702.** Under a sync lower the caller waits (def:canon_lower:"thread.wait_until(subtask.resolved)"). The reference then judges that wait by the caller's type, in the caller's instance. Keyed on the callee's type, the branch would also stop trapping that case, and no row or witness reads it. So the branch is unchanged for every origin but an async lower's, and that case is not re-read in this record.

### 2. The async lower of an async-typed sync lift waits for the callee's first segment

`bindCrossComponent` sends an async-typed sync lift to `syncLiftAsAsyncImpl`. A sync-typed one stays on the inline arm, since its `canon_lift` drives it to the end anyway. The callee runs on its own goroutine, through `invokeWithPending`, with a first-segment record (`liftTask.firstSeg`, `fenceCaller`) carried in the context (`withSeg`) to `invokeSync`. `liftTaskOf` finds the record for the implicit Thread and the Threads it creates. So `park` and `suspending` end the segment at the callee's first suspension, as they do for a callback callee, and F1 fences its later segments.

The lower waits for that end:
- **A callee that fails within the segment is the lower's trap,** as the inline arm's was.
- **The caller is resolved inside the callee's slot** (`liftTask.onReturn`, called by `invokeSync` before `post-return`). The store lands on the chain of the Thread's held reader of the caller's fence (F1), as a callback callee's exit's does.
- **Resolved after the release, a caller resumed by that release could poll its subtask unresolved.** Its store was keyed by the caller's own chain, which the caller's fence admits.
- **The resolve is counted in transit** from before the Thread leaves the table to after the store has landed (ADR 0178's G4, `invokeSync`'s teardown and the goroutine's), and the callee's progress is the store's own (G3, `subtask.guestCallee`).
- **Its cancel does nothing, so a cancel answers BLOCKED.** The reference's request against a STARTED task resumes the implicit Thread only where it is `cancellable` and ready (def:Task.request_cancellation), and a sync lift's suspended Thread is neither.

**The goroutine is a new engine site, and this record authorises it** (the module's goroutine census, `TestEveryEngineGoroutineIsAtASiteADecisionAuthorises`). There is one per call, and it runs the callee's lift that the calling goroutine ran before:
- **It adds no boundary crossing.** The callee's guest code runs only under its instance's run slot (ADR 0101), and the caller's subtask is resolved through the same `onResolve`, under `asyncHandles.mu`.
- **#662's table twin is not newly reachable.** It starts no agent: the call runs as the core instance's host thread, as every Invoke does, so no second image is held.
- **It ends** when the callee's call returns, resolved or trapped. It also ends when Close kills the callee's parked Thread (`killParked`), or ends its wait for the run slot (ADR 0139). `TestCloseEndsASuspendedSyncCalleesGoroutine` runs the Close path.

### 3. A first segment that suspends over its lender's hold gives up only its own levels

An entry records the lender's part of a hold its take re-entered (`asyncHandles.noteLent`, `cmThread.lent`): the depth the lender's chain held, and the task current under it. Both take sites record it, the sync lift's (`invokeSync`) and the callback lift's (`compFunc.takeEntrySlot`). A suspension that ends such a segment saves only its own levels and leaves the rest with the lender (`asyncHandles.splitLent`). It hands nothing to the scheduler, at a stackful wait (`suspending`) and at a suspend or yield (`cmScheduler.giveBack`, `threadTable.parkLent`). The lender runs on under its levels once its lower returns, and the suspended Thread re-takes its own levels by contention when it is named or woken.

**Two corollaries:**
- **The Thread is marked before its segment ends.** The lender runs on at that end, and may name the Thread at once. Its `yield-then-resume` requires it suspended (def:canon_thread_yield_then_resume:"trap_if(not other_thread.suspended())"), and its own wait's sync tail must find the waiter's `ready_func`. So `parkLent` and `suspending` mark the Thread first and end the segment after. A Thread parked outside a lent hold keeps the old order, since no lender runs on at its segment's end.
- **A Thread taking the slot back after its wait is a sync tail's candidate** (`cmThread.retaking`, read by `threadTable.judge`). Its wait is over, so it is the reference's waiting Thread whose `ready_func` is true, though its state already reads running. Without the mark, the row's caller writes the future the callee waits on, then waits itself while the callee is still taking the slot back, and its sync tail finds no candidate.

**One refusal:** a suspension over a lent hold that names a Thread to switch to is refused by name (`errLentSwitch`). The reference runs the named Thread before the lower returns, under the hold this record leaves with the lender. Running it there would need the lender's goroutine to wait for a Thread of another chain. No suite row reaches it, so it is filed as #1723 with wasmtime's reading, and the refusal is witnessed.

**Not taken, each filed:**
- **Exclusivity for an async-typed sync lift** (#1724). The model's `needs_exclusive()` is true for a sync lift (def:Task.needs_exclusive), so such a callee holds `exclusive_thread` across its suspension, and a second call into the instance waits to enter: wasmtime answers it STARTING. Burroughs takes no exclusive hold for a sync lift. Row 658 does not read it, because its only other entry into `$A` is the lender's own.
- **A reader for the re-take after a lent wait** (#1725). The wait ended the first segment, so what follows is a later segment, which F1 fences. A scratch build took a reader there, on the lender's chain, and no row or witness distinguished it from taking none: the reading was 20 of 20 under `-race` either way. Code nothing reads is not kept, so the re-take takes none, as before this record.

## Consequences

- `async/reentrance.wast:658` passes and leaves the map. The lane's pass floor rises by one, and it has no `fail` row left.
- **Three witnesses:**
  - `TestAFirstSegmentThatSuspendsOverItsCallersHoldLeavesItThere` runs `lent-hold.wat`'s three rows in both gate states: a sync-lift, a callback-lift and a stackful-wait `inner` on row 658's shape;
  - `TestASwitchThatEndsAFirstSegmentOverItsCallersHoldIsRefused` runs `lent-switch.wat`, whose refusal is expected, with wasmtime's reading committed;
  - `TestAnAsyncLowersSyncCalleeThatSuspendsIsNotJudged` runs `async-sync-lift.wat`, whose callee suspends with no hold lent beneath it.

  wasmtime 49.0.3's readings are committed, 10 of 10 per line. `async-sync-lift` was read with `wast`, since its two calls share one instance.
- **Two test seams hold a window open,** so an order is witnessed every run rather than once in a hundred:
  - `TestALentSuspensionIsMarkedBeforeItsSegmentEnds` holds the window between a segment's end and its Thread's mark (`afterSegmentEnd`);
  - `TestAnAsyncLowersCallerIsResolvedInsideTheCalleesSlot` holds the window after the callee's slot is released (`afterSyncLiftReturn`).
- `TestCloseEndsASuspendedSyncCalleesGoroutine` closes an instance whose sync callee is suspended, and the goroutine's call returns.
- The host-wait census names the lower's wait (`syncLiftAsAsyncImpl`) and `giveBack`'s second wait to be resumed.
- A callback callee whose first segment suspends over its caller's hold no longer panics.

## The build, as measured

On darwin/arm64 at go1.26.12:
- **The lane** (`TestComponentModelSuite`): 1112 pass, 0 fail, 384 unsupported, 384 blocked and 1 nyi-fail. The nyi-fail is `values/post-return:309`, which predates this record.
- **The three fixture witnesses** pass 100 of 100 under `-race` and 300 of 300 plain. The two seam witnesses pass 3 of 3 under `-race`, and the Close witness 20 of 20, plain and under `-race`.
- **Neuters, each named at its site:**
  - point 1, drop the `seg` test: the second call of `async-sync-lift` finds the store locked by *"cannot block a synchronous task"*, 10 of 10. The lane does not see it: row 658's callee suspends over a lent hold, which sends no handoff;
  - point 2, the inline arm again: row 658 traps *"cannot block a synchronous task"*, as do the sync-lift row and the switch the refusal's witness expects. The wait row does not return within its bound, 3 of 3 each;
  - point 2, resolve from the lower's goroutine after the call returns: under its seam, the sync-lift and wait rows trap `unreachable`, 3 of 3 plain and under `-race`, their checks polling before the store. Without the seam it showed in 2 of 50 plain runs and none of 20 under `-race`;
  - point 2's goroutine, `giveBack`'s parked wait with no kill case: the goroutine's call has not returned 5 s after Close, 3 of 3;
  - point 3, drop `invokeSync`'s note: row 658 and the sync-lift row panic *"park appended to the ready queue with the run slot not held"*;
  - point 3, drop `takeEntrySlot`'s note: the callback-lift row panics *"park appended to the ready queue with the run slot not held"*;
  - the first corollary, `park` for a lent suspension: under the seam, the sync-lift and callback-lift rows trap *"thread.yield-then-resume: Thread 2 is not suspended"*, 3 of 3;
  - the first corollary, `suspending` ending the segment first: under the seam, the wait row traps *"cannot block a synchronous task"*, 3 of 3. Without the seam neither order showed in 100 runs under `-race`;
  - the second corollary, drop `retaking`: the wait row traps *"cannot block a synchronous task"* in 96 of 100 runs under `-race`;
  - the refusal, park the switch instead: the switch row traps `unreachable`, 3 of 3. The lender ran on before the named Thread did;
  - the twin, `suspendedSyncWithoutCandidate`'s `seg` test: nothing fails. It mirrors point 1's test, and no row reaches it.

## Rollback

Each point stands alone:
- Point 1: drop the `seg` test, and `async-sync-lift`'s second call traps.
- Point 2: send an async-typed sync lift to the inline arm again, and row 658 traps.
- Point 3: drop both notes, and the lent-hold rows panic.

None of them moves a public path.
