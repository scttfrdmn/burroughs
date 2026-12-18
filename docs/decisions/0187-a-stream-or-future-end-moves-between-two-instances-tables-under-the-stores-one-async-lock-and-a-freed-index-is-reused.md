# 0187 — A stream or future end moves between two instances' tables under the store's one async lock, and a freed index is reused

Date: 2026-12-18 · Status: **accepted**, as B1 of the v0.23.0 plan ([#1731](https://github.com/scttfrdmn/burroughs/issues/1731), [#1674](https://github.com/scttfrdmn/burroughs/issues/1674)). Scott approved that plan in plan mode on 2026-12-17. It requires an ADR before the code of each row that chooses a design, and it names this row's choice: whose lock a pending copy is under. The deliberation is [#1749](https://github.com/scttfrdmn/burroughs/issues/1749).

No contract text changes, no public symbol is added, and this record reverses no stamped ADR. It narrows #1281's refusal: a stream or future end of a number element now moves rather than being refused by name.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

#1674 holds 24 rows of the component-model lane's `async/` directory. Each is declined because a stream or future end crosses a cross-component call.

- **The reference.** An end crosses a call as an index in one instance's table. The callee's lift takes it out of that table with `def:lift_async_value`, whose traps are: the wrong kind, the wrong element type, an end that is not IDLE, and an end in a waitable set. The caller's lower then puts it into the receiving table with `def:lower_async_value`. The end's copy state stays with the end.
- **The engine.** `crossHandlesOf` moves an `own` and refused an end by name (`whyNotMoved`), because the end's copy state would sit under two tables' locks. Each instance's `asyncHandles` had its own mutex. Every copy path (`streamWrite`, `streamRead`, `driveStreamCopyLocked`, the future's) assumes that one mutex covers both the table and the ends it holds.

## Options

- (a) **One lock for the store.** Every instance's `asyncHandles` shares the store's mutex, so an end's state is under the same lock wherever its index lives.
- (b) **A lock per end, or per stream.** Every built-in takes the table's lock to find the end, then the end's lock. That changes the lock in every `…Locked` function that reads an end under `h.mu`.
- (c) **The end stays under its creator's lock.** The receiving table records the end and its owner's lock. One built-in then takes two instances' locks, and the order between them becomes a deadlock rule.

## Choice

**(a).** The reference has one store and one runner. (a) changes no invariant the copy paths hold. It costs contention in a composition, which (b) and (c) would buy back with a new lock order.

### 1. The store's one lock

`asyncHandles.mu` is a `*sync.Mutex`, and a nested instance's table is made under its parent's (`newAsyncHandlesUnder`, in `walkComponentIn`). Every condition variable built on it takes the pointer.

**The mutex is not reentrant, so a path that held one instance's lock and took another's would now deadlock.** A scan of the package's non-test files found none, both as lexical nesting and as a call, under a held lock, to a function that takes `mu`. The calls it found under a held lock take host registries' mutexes, which are other locks.

A single component's instance is its store's only instance, so its lock is unchanged.

### 2. The move

- **The plan.** `crossHandlesOf` plans a top-level stream or future parameter or result whose element is none or a number (`numberElemOf`, `crossEndOf`), at its flat word.
- **The sync arm.** `moveParams` and `moveResult` move it as they move an `own`.
- **The async arms.** A parameter moves at the callee's entry, as a pending lower (`lowerPending`).
- **The move itself.** `moveEnd` takes the end out with the lift's traps, in the reference's order (`takeEndLocked`), and adds it to the receiving table (`giveEndLocked`). It requires the two tables to share one mutex, and declines by name if they do not.
- **Refused by name:**
  - an async lower's result end, which reaches the caller's resolution as a value that carries no end ([#1746](https://github.com/scttfrdmn/burroughs/issues/1746));
  - a non-number element, whose copy between two instances lifts and lowers each element ([#1747](https://github.com/scttfrdmn/burroughs/issues/1747));
  - ends in a parameter list that spills.

### 3. A freed index is reused, the last freed first

`addLocked` pops a free list and `removeLocked` pushes onto it (def:Table.add, def:Table.remove). Every drop of a subtask, a stream end, a future end or a waitable set goes through `removeLocked`, as does an end's move out. The table had appended always. `async/cancel-stream.wast:222` takes a second stream across the call after dropping its first, and asserts that it lands at the freed index.

### 4. What the move exposed, repaired

Five orders became reachable across two instances, and each read a wrong answer.

- **The copy reads its source through the writer's caller** (`driveStreamCopyLocked`). It read both buffers through the reader's, which named one memory while both ends were one instance's. Row: `cancel-stream:222`.
- **An IDLE writer is notified of its reader's drop** (def:End.drop). It stays IDLE until it takes the event, so its next write takes the DROPPED inline (`armIdleDroppedLocked`). Only a pending write was notified before. Row: `idle-drop:556`.
- **A write is COPYING until its event is taken** (def:drop's `copying_or_cancelling`). `streamDropWritable` trapped only an unresolved write, so a writer whose parked write a reader had partly copied dropped cleanly with its event untaken. Row: `drop-stream:160`.
  - **The same order is reachable within one instance on main.** `stream-drop-untaken.wasm` reads it: wasmtime 49.0.3 traps *"cannot drop busy stream"* and then reads 42 once the event is taken, 10 of 10 each.
- **A cancel requests its own subtask's task only** (def:canon_lower:"subtask.on_cancel = callee(on_start, on_resolve)"), and only while the callee instance hosts that task as cancellable. The adapter requested every hosted task's cancellation (`requestCancelAllLocked`). Rows: `cancel-targeted-resume:607` and `cancel-targeted-resume:97`.
- **A cancel's hand-back holds the canceller's fence against every other callee segment** (`fenceWriterHold`). The pin's `request_cancellation` resumes the callee inside the canceller's call, so another callee of the canceller does not run until the canceller blocks. `suspending` gave the canceller's writer up for the wait, so `607`'s poll read SUBTASK where the suite asserts NONE, in 4 of 6 runs.
  - The hold ends at the hand-back, or after the store wait when the delivery resolved the callee.
  - **wasmtime 49.0.3 differs here.** It runs the other callee during the cancel and traps `607`. `handback-hold.wasm` reads 411 on it, 10 of 10, where the pin reads 401. The pin is the oracle, and the reading records both answers in [ADR 0102](0102-the-pinned-reference-defines-the-semantics-and-a-toolchains-stricter-refusal-is-followed-unless-burroughs-implements-and-witnesses-what-the-pin-admits.md)'s form.

### 5. One decline

A switch made inside a hand-back window whose canceller waits for it is declined by name in `giveBack` ([#1745](https://github.com/scttfrdmn/burroughs/issues/1745)). The hand-back ends when the cancelled callback returns. A Thread that callback switched to, and that then suspends, ends nothing, so the canceller waits. Row: `cancel-resumed-callback-switch:151`. wasmtime reads 42.

## Not taken

- **The async arms' result end (#1746).** It needs `task.return`'s lift to hand an end through to the caller's store. The async arms refuse an `own` result for the same reason (#1281).
- **A lock per end, (b).** It is what (a) would be replaced by, if a composition's contention is measured to matter. Nothing measures it: no benchmark composes two async instances.

## Consequences

- **The lane.** Twenty of #1674's rows answer. Four are mapped to the issues above: `151` to #1745, `partial-stream-copies:238` to #1746, and `passing-resources:175` and `passing-resources:176` to #1747. The last two need #1251's guest resources first, so #1674 closes with no row of its own.
- **The witnesses:**
  - `TestACrossComponentEndMovesBetweenTables` runs #1281's three end fixtures against wasmtime's committed 1010301, 10 runs each. They were refused by name from #1281 until this record.
  - `TestCrossHandlesOfMovesATopLevelHostOwnOrNumberEnd` reads the plan.
  - `TestADropOfAPartlyCopiedWriteTraps` runs `stream-drop-untaken.wasm`.
  - `TestACancelsHandBackRunsNoOtherCallee` runs `handback-hold.wasm`, with the seam `beforeHandBackRetake` holding the window open.
- **Two witnesses' premises change:**
  - `TestAgentsOfASharedMemoryInstanceExecuteAtOnce` asserted 64 distinct waitable-set indices. Reuse makes an index repeat once its set is dropped. An index handed to both agents at once still traps the second drop, which the run reads.
  - `TestACrossComponentHandleThatDoesNotMoveIsRefusedByName` reads the borrow alone.
- **Contention.** A composition's instances serialize their async built-ins on one lock.

## The build, as measured

On darwin/arm64 at go1.26.12:
- **The component-model lane:** 1132 pass, 0 fail, 364 unsupported, 384 blocked and 1 nyi-fail. It read 1112 pass and 384 unsupported before. The bounds move with it.
- **The WASI 0.3 lane** is unchanged, at 53 pass and 2 mapped.
- **The packages:** `internal/component` passes.
- **Neuters, each named at its site:**
  - point 2, plan no end: the three end fixtures read 2c4371d's 1010199;
  - point 3, always append: `cancel-stream:222` traps;
  - point 4, the reader's caller as the source: `cancel-stream:222` traps;
  - point 4, notify only a pending write: `idle-drop:556` traps;
  - point 4, make the IDLE writer DONE at the notice: `TestAWritersDropUnlinksItsReader`'s write after the drop traps *"not IDLE"*;
  - point 4, the old drop rule: `untaken` reads 7 and `drop-stream:160` returns;
  - point 4, request every hosted task: `607` ends with the lock over its worker's `unreachable`, 3 of 3;
  - point 4, request whether or not the task is hosted: `cancel-targeted-resume:97` hangs, 3 of 3;
  - point 4, drop the hold: `607` fails in 5 of 6 runs, and `handback-hold` reads 411 in 3 of 3 held runs and 2 of 3 unheld;
  - point 5, drop the decline: `151` hangs to the lane's bound in 3 of 4 runs. In the fourth, the lane itself did not end within `go test`'s 10 minutes.

## Rollback

Revert the slice. Each instance has its own lock again, an end is refused by name at the call, the table appends, and the twenty rows decline again.
