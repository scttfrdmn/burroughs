# 0198 — A handle parameter crosses an async cross-component call on the callee's entry, its borrows are checked at the callee's return, and its lends end where the resolution is delivered

Date: 2026-12-23 · Status: **accepted**, as A5 of the v0.25.0 plan ([#1845](https://github.com/scttfrdmn/burroughs/issues/1845), part of [#1763](https://github.com/scttfrdmn/burroughs/issues/1763)). Scott approved that plan in plan mode on 2026-12-22. It requires an ADR before the code of each row that chooses a design, and this row chooses when a handle parameter moves on an async call, where its borrow count is read, and when its lends end.

No contract text changes, no public symbol is added, and this record reverses no stamped ADR. It builds what [ADR 0188](0188-a-guest-defined-resource-type-is-minted-per-instantiation-its-handles-share-the-instances-table-and-its-destructor-runs-as-a-sync-call-into-the-defining-instance.md) left refused by name in its point 6: a handle on an async lower.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

`async/drop-cross-task-borrow.wast` holds #1763's last three rows, `:305`, `:307` and `:309`. Each lends a `borrow<R>` of a guest-defined resource across a call whose callee is an async lift:
- `dont-drop` is an async lower, `(canon lower … async)`. Its callee stashes the borrow handle and waits;
- `drop-other-and-self` and `drop-wrong-one` are sync lowers of async lifts (ADR 0192's arm).

The callee drops the borrow from another of its tasks (`drop-handle`), or drops both, or drops the wrong one. The row then reads whether the callee's `task.return` traps on a borrow it still holds (`:309`, *"borrow handles still remain at the end of the call"*) or returns (`:305` reads 42 and `:307` reads 43).

Both arms refuse the signature by name today, at bind:
- `bindCrossComponent`'s async arm: *"an async cross-component lower moves no handle"*;
- `syncLowerOfAsyncLift`: *"a sync lower of an async lift moves no handle"*.

The refusal is wider than these rows. It covers an `own` parameter as well, for the same reason: neither arm had a place to move a handle, or a scope to count a borrow in.

**The model, at the pin** (`definitions-fcdecfa312c904f46546ab9bc68a686a5c4157f9.py`):
- **The caller's handles are lifted in `on_start`,** with `cx.borrow_scope` the subtask (def:canon_lower). `def:lift_own` removes an own from the caller's table, and `def:lift_borrow` lends a borrow to the subtask (`def:Subtask.add_lender`, `h.num_lends += 1`).
- **`on_start` runs as the callee's task starts** (def:Task.start, `return self.on_start()`), so a call cancelled before it starts lifts nothing.
- **The callee's lift lowers them** with `cx.borrow_scope` the callee's task (def:canon_lift). `def:lower_flat_borrow` hands the defining instance the rep (def:pass_rep_not_handle), and any other instance a borrow handle counted in the task (def:add_borrow, `h.borrow_scope.num_borrows += 1`).
- **The count is read at the callee's return.** `def:Task.return_` and `def:Task.cancel` each `trap_if(self.num_borrows > 0)`. A borrow handle's drop lowers its own scope's count (def:canon_resource_drop), whichever task drops it.
- **The lends end where the resolution is delivered** (def:Subtask.deliver_resolve, `h.num_lends -= 1`). A sync lower delivers after its wait, and an async lower delivers on the inline RETURNED answer, on the subtask's event, or on `subtask.cancel`'s resolved arm.

ADR 0188's point 5 built this for a sync call. There, the call is the scope, and `crossLends` lends in the adapter, checks at the callee's return (`crossLends.returned`) and releases when the call returns (`crossLends.release`), because a sync call's resolution is delivered as it returns. ADR 0187 moved a stream or future end on an async call's callee entry (`lowerPending`), so an end whose callee never starts stays the caller's.

## Options

**When the handle moves:**
- **(a) In the lower, where the caller's words are crossed** (`asyncCrossArgs.forCallee`). This is simplest, but a callee that waits to enter and is cancelled before it starts would have taken the caller's own, where the model's lifts nothing.
- **(b) On the callee's entry, as an end moves** (`lowerPending`). The model's point is `on_start`, which is the entry's admission.

**Where the borrow count is read:**
- **(c) At the callee's `task.return` and `task.cancel`,** as the model reads it, through the callee's task.
- **(d) At the resolution,** in the adapter. A callback callee's `task.return` resolves its caller and runs on, so a count read there would be read after the callee's own trap point, from another agent.

**When the lends end:**
- **(e) At the resolution** (`onResolve`). A caller could then drop its own between the resolution and its delivery, which the model traps (`trap_if(h.num_lends != 0)`). **This is wasmtime 49.0.3's point:** it admits that drop, reading 0 where the pin traps (`guest-borrow-async.reading`'s `undelivered` row).
- **(f) Where the resolution is delivered,** at each of the model's delivery points.

The pinned reference defines the semantics ([ADR 0102](0102-the-pinned-reference-defines-the-semantics-and-a-toolchains-stricter-refusal-is-followed-unless-burroughs-implements-and-witnesses-what-the-pin-admits.md)), so where wasmtime differs, the reading records both, with a `pin` row the test asserts. No suite row reads this order, so the choice rests on the pin's text alone.

## Choice

**(b), (c) and (f).** A handle parameter moves where the model moves it, its borrow count is read where the model reads it, and its lends end where the model ends them.

1. **The plan carries the handles.** `asyncCrossArgs` gains the call's own and borrow parameters, and `forCallee` turns each into a pending lowering at its word, as it turns an end into one. One `crossLends` per call holds the lends: `from` is the caller's table and `to` is the callee's.
2. **Each moves on the callee's entry** (`lowerPending`), inside the task that admits it:
   - an own, by `hostResources.give`, as the sync arm moves it;
   - a borrow, by `crossLends.lend`, which hands the definer the rep and anyone else a borrow handle counted in the call's scope (ADR 0188's point 5).

   A call cancelled before its entry moves nothing.
3. **The callee's task holds the scope.** The lift task records the call's `crossLends` (`liftTask.lends`).
   - **Its `task.return` reads the count before it resolves anyone,** after the already-resolved trap as the model orders them, with ADR 0188's trap text (`crossLends.returned`).
   - **Its `task.cancel` reads it too,** after the state's trap (`crossLends.cancelled`).
   - **An async lower of a sync lift lends nothing.** The walk refuses an async lower of a sync-typed function (`refuseAsyncLowerOfSyncType`), so that arm's callee is one whose signature did not resolve, which classifies no handle. An async-typed sync lift is point 5's.
4. **The subtask holds the lends,** and every point that marks its resolution delivered ends them (`subtask.deliverLocked`, then `crossLends.release`):
   - the async lower's inline RETURNED answer (`asyncLowerFuncWith`);
   - the subtask's event (`subtask.pendingEventLocked`);
   - `subtask.cancel`'s resolved arms (`beginSubtaskCancel`, and `subtaskCancel`'s answer once a cancel it started resolves);
   - the sync lower's return after its wait (`awaitSyncLower`).

   The release takes the caller's `hostResources.mu` under `asyncHandles.mu`. `hostResources.mu` is a leaf lock: no code holding it takes another engine lock, so the nesting has one order.
5. **Kept refused, by name:**
   - **a handle in an async call's result.** No row reaches one, and its move is `task.return`'s lift into the caller's table, which is another slice's;
   - **a handle inside a spilled parameter list.** A spilled list is stored as a value, which moves no handle, as ADR 0187 refuses an end there;
   - **an own or borrow parameter of an async-typed sync lift, on either async arm** (`asyncTypedSyncHandleRefusal`). Its caller is resolved inside `invokeSync` once its core function returns ([ADR 0183](0183-an-async-lower-of-an-async-typed-sync-lift-returns-at-the-callees-first-suspension-and-a-first-segment-that-suspends-over-its-callers-hold-leaves-that-hold-with-the-caller.md)'s point 2), so the callee's borrows have no point at which a count read at its return could trap the call. No row reaches one.

## Consequences

- **The lane:** the three rows answer. The bounds move in the slice.
- **An own parameter crosses both async arms,** where it was refused by name. No row asked for this. It is built because the plan, the entry and the move are the borrow's own, and refusing it would keep half of the arm's handles on a refusal that no longer has a reason.
- **ADR 0188's point 6 is narrowed:** a handle on an async lower is now refused only in a result, in a spilled list, and as a parameter of an async-typed sync lift.
- **#1763's six lane rows all pass.** These were its last three. What it names with no row stays refused by name: an own in an async call's result (point 5), and a guest own handed to an embedder, which is refused after `def:lift_own`'s traps.

## The build, as measured

On darwin/arm64, 2026-12-23, over the tree with A3 to A5 and the `handle-table:324` repair beneath it.

- **The lane:** `async/drop-cross-task-borrow.wast:305`, `:307` and `:309` pass, and their three rows leave the triage map. The bounds move from 1505 pass, 133 unsupported and 238 blocked to **1508, 130 and 238**, with 0 `fail` outside the two flaky rows (#1831).
- **The witness:** `TestAnAsyncCallsLendEndsWhereItsResolutionIsDelivered`, over `guest-borrow-async.wasm`, against wasmtime 49.0.3's committed reading (10 of 10 per row) and, on `undelivered`, the pin's. It has seven rows:
  - `inline`, `event`, `sync` and `cancel-drop` drop the caller's own after a delivery point, which is admitted;
  - `early` drops it with the call in flight, which traps;
  - `undelivered` drops it after the resolution, before its delivery: the pin traps, wasmtime reads 0, and Burroughs traps;
  - `cancel-keep` calls `task.cancel` holding a borrow handle, which traps.
- **The neuters, each run and each named at its site:**
  - the move on entry (`lowerPending`'s cross arm, patching the caller's index unmoved): `drop-cross-task-borrow.wast:305` and `:307` trap at the callee's borrow of an index its table does not hold;
  - `task.return`'s count: `:309` returns where the suite asserts the trap;
  - `task.cancel`'s count: `cancel-keep` reads 4;
  - the release at delivery: `inline`, `event` and `sync` trap at the caller's drop;
  - the release moved to `task.return`, which is choice (e): `undelivered` reads wasmtime's 0;
  - each arm's refusal of every handle, as before: the async lower declines all three rows, and the witness's six async-lower rows, and the sync lower of an async lift declines `:307` and `:309` and the `sync` row.

## Rollback

Revert the slice. Both arms refuse a handle parameter by name again, and the three rows decline again.
