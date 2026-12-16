# 0181 — A subtask.cancel resumes a callee at its WAIT or YIELD arm in either form, on the canceller's chain, and the async form answers what that resumption made of the subtask

Date: 2026-12-16 · Status: **accepted**, as A6a of the v0.22.0 plan ([#1687](https://github.com/scttfrdmn/burroughs/issues/1687), [#1702](https://github.com/scttfrdmn/burroughs/issues/1702)). Scott approved that plan in plan mode on 2026-12-14. It says an ADR comes first wherever a slice chooses a design, and A6's readings on #1702 named this mechanism's design question before any code. No contract text changes and no public symbol is added. This record reverses no stamped ADR:
- [ADR 0136](0136-a-callee-resolves-its-caller-at-task-return-and-runs-on-to-its-exit-and-a-host-call-of-an-export-carries-an-own-each-way-through-a-table-of-its-own.md)'s hand-back exception stands: inside upstream #726's window, the on-return hook answers nothing. Its reason was *"an async canceller has been released at once and runs on"*. Since point 1 below, that holds only for a request that does not resume its callee, and that is the case the exception still guards.
- The divergence #999 recorded, an async `subtask.cancel` that released the hand-back at once, ends for a callee the request resumes. It stands for one it does not, which is the model's own reading of that case.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

Two rows of the component-model lane are A6a's subject:
- `async/cancel-subtask.wast` row 205;
- `async/reentrance.wast` row 521.

wasmtime 49.0.3's `wast` passes both files. The readings are on #1702.

The model at fcdecfa3 states the rule both rows test:
- **`request_cancellation` resumes the callee when its implicit Thread is cancellable and ready** (def:Task.request_cancellation:"if self.implicit_thread.cancellable and self.implicit_thread.ready():"). Control comes back when the callee's callback exits or blocks, which is upstream #726's hand-back.
- **Only a callback's WAIT or YIELD arm makes a Thread cancellable** (def:canon_lift.thread_func:"thread.cancellable = True"). A stackful wait, and a wait inside a callback, are not.
- **A Thread at either arm is ready only while no task holds its instance's `exclusive_thread`** (def:WaitableSet.wait_from_callback:"return (thread.task.inst.exclusive_thread is None", and the YIELD arm's def:canon_lift.thread_func:"thread.wait_until(lambda: inst.exclusive_thread is None)").
- **Both forms of `subtask.cancel` make the same request** (def:canon_subtask_cancel). The sync form then waits for the resolution. The async form answers the subtask's state if the request resolved it, and BLOCKED otherwise.

So in both rows the async cancel answers CANCELLED_BEFORE_RETURNED (4). Burroughs diverged in two places, each read in a scratch build before this record:

1. **The async form released the hand-back at once and answered BLOCKED** (`subtaskCancel`), for a callee the model had already resolved. Both rows' `(i32.ne (i32.const 4) …)` checks reach `unreachable`.
2. **The callee's TASK_CANCELLED entry ran on a fresh run chain.** At row 521, `run` calls `$Callee.reenter`, a sync-typed export, which calls back into the root to cancel `park`. The canceller's chain holds `$Callee`'s run slot through `reenter`'s frame. With point 1 alone, the callee waited in `takeRunSlot` for that slot, and the canceller waited for the callee's hand-back, until `subtaskCancelBound`. The model runs the callee on the canceller's own thread, so the slot is the canceller's to lend.

## Options

**For 1, when the async form waits:**
- (a) **Never**, as before. The rows fail.
- (b) **Whenever a transfer is armed**, as the sync form waits. Measured in the scratch build: row 205's second cancel hangs. Its callee `g` is blocked in a sync wait, which is not cancellable, so it hands back only when its task ends. That end comes after the cancel returns.
- (c) **Only where the request resumes the callee**: its implicit Thread is at a WAIT or YIELD arm, and no task holds its instance's entry. This is the model's predicate.

**For 2, the chain of the callee's TASK_CANCELLED entry:**
- (a) **A fresh chain**, as before. Row 521 hangs.
- (b) **The canceller's chain, lent for that one entry**, as F0's corollary lends the caller's chain to a first segment ([ADR 0095](0095-a-cross-component-async-call-is-a-siblings-lift-adapted-to-the-lower-side-the-substrate-already-wants-run-on-one-goroutine-per-call.md)'s amendment). A slot the chain holds is re-entered, and any other is taken as before.

## Choice

**(c) and (b).**

### 1. The request records whether it resumes the callee, and the async form waits only then

- **`liftTask.atArm`** is set by the callback loop's WAIT and YIELD arms (`asyncHandles.markArm`), before the arm ends its segment. So a caller released by that end reads it set. `enterTask` clears it as the next entry is admitted. A stackful task never sets it.
- **`cancelTransfer.resumes`** is computed when the request arms the transfer (`liftTask.armTransferLocked`), under the callee's lock: `atArm`, and no task holding the callee instance's entry (`asyncHandles.lift`). That is Burroughs' `exclusive_thread is None`.
- **The async form waits for the hand-back where the transfer resumes** (`subtaskCancel`). If the delivery resolved the task, it waits for the resolution's store, unjudged, as the sync form already does after a resolving hand-back, and answers the state. Otherwise it releases the callee and answers BLOCKED. A transfer that does not resume is released at once, as before.
- **The resolution's wake is armed for both forms** (`beginSubtaskCancel`). It was armed for the sync form alone, so the first build's async wait for the store never woke.

### 2. A resumed callee's TASK_CANCELLED entry runs on the canceller's chain

`subtaskCancel` records its chain on the subtask (`subtask.cancelChain`) before the request. The adapter's `onCancel` hands it to the arming, which lends it to the task (`liftTask.handBackChain`) when the transfer resumes. The next entry takes it (`compFunc.entryChain`), and the hand-back clears it, so it is lent for that entry alone. The entry is in the hand-back window, so it takes no fence reader, as before.

The canceller is suspended in the hand-back wait throughout, so the callee's entry and the canceller never execute on the chain at once. That is the shape F0's first segment already has.

### 3. A seam keeps ADR 0139's witnesses able to build their cycle

`TestCloseEndsACrossInstanceRunSlotDeadlock` and its teardown twin build #1398's cycle from task-return-early's cancel-poll row, through the seam `answerInsideHandBack`. Since point 1, that row's async cancel waits for the hand-back, and the cycle does not form: 0 of 20 runs reached it, in both gate states. A second seam, `cancelNeverResumes`, makes a request resume no callee, as before this record. The witnesses set both, and they reach the cycle again.

## Consequences

- **Row 521 passes.** Row 205's first cancel now answers 4, and the row runs on to its second call. That call passes a `future` across components, which #1674 declines by name. So 205 moves from `fail` under #1637 to `declined` under #1674, and the unsupported ceiling rises by one, for that reason.
- **ADR 0136's cancel-poll row reads 4615**, 20 of 20 runs in both gate states. Its neuter, answering inside the window through `answerInsideHandBack`, now reads 4615 too: the canceller waits for the hand-back, so the deadlock that neuter found does not form. The exception is still reached, with `cancelNeverResumes`, by ADR 0139's witnesses.
- **Named limits:**
  - **The sync form still waits for every armed transfer**, resumed or not. That is the cost `armTransferLocked` already states. Only the chain lending is new for it, and only for a resumed callee.
  - **`atArm`'s clear at `enterTask` has no witness.** While an entry is in progress, `asyncHandles.lift` names it, so `resumes` reads false through the entry-holder test alone. The clear covers a window no row reaches: another task's entry and exit while this task is blocked inside its own.
  - **A host impl has no transfer**, so a cancel of a host subtask is unchanged.

## The build, as measured

On darwin/arm64, stacked on A6b. The code is in `internal/component/async_subtask.go` (`subtaskCancel`, `beginSubtaskCancel`), `async_lift.go` (`armTransferLocked`, `markArm`, `takeHandBackChain`, `handBack`), `link_component.go` (`entryChain`, the WAIT and YIELD arms) and `cross_component.go` (the adapter's `onCancel`).

- **The lane:** 1110 pass, 2 fail, 384 unsupported, 384 blocked and 1 nyi-fail. Row 521 leaves the map, and row 205 is remapped `declined #1674`. The 2 fails are A6c's and A6d's rows.
- **The witness** is `TestAnAsyncCancelResumesAnArmedCallee`, over `cancel-resume.wasm`'s seven rows, in both gate states. wasmtime 49.0.3's readings are committed, 10 of 10 per line, and the model reads the same. Each neuter was run:
  - **The async form releasing at once again:** cancel-cancel and cancel-return answer BLOCKED, and lane rows 205 and 521 fail.
  - **`resumes` ignoring the entry's holder:** cancel-held does not return within the runner's 10 s bound. The callee's delivery waits for the entry its sibling holds, and the canceller waits for that delivery.
  - **The chain lending dropped:** lane row 521 hangs to its bound, and no witness row moves. None of them cancels from inside a call that holds the callee's slot, so the lane row is this point's only witness.
- **Unchanged:** `internal/component`'s tests, `cmd/burroughs`' (with the WASI 0.3 lane at 53 pass and 2 mapped), `internal/spec`'s and `internal/testenv`'s.

## Rollback

Each point stands alone:
- Point 1: release every async transfer at once, and rows 205 and 521 fail again.
- Point 2: drop `entryChain`'s hand-back arm, and row 521 hangs.
- Point 3 is a test seam, and moves nothing outside tests.

None of them moves a public path.
