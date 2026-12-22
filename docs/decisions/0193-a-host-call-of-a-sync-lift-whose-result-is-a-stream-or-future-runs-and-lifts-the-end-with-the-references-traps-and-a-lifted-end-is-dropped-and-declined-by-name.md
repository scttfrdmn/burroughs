# 0193 — A host call of a sync lift whose result is a stream or future runs, and lifts the end with the reference's traps, and a lifted end is dropped and declined by name

Date: 2026-12-21 · Status: **accepted**, as B2 of the v0.24.0 plan ([#1804](https://github.com/scttfrdmn/burroughs/issues/1804)). Scott approved that plan in plan mode on 2026-12-20. Its B rows read *"Each takes an ADR where it chooses a design"*. The approval was given in plan mode and has no comment to cite, so commits resting on it are `Ratio-Class: carried`. No contract text changes and no public symbol is added. This record reverses no stamped ADR:
- [ADR 0136](0136-a-callee-resolves-its-caller-at-task-return-and-runs-on-to-its-exit-and-a-host-call-of-an-export-carries-an-own-each-way-through-a-table-of-its-own.md) refuses a host call of an async export whose result carries an own, before the call. It still does.
- [ADR 0187](0187-a-stream-or-future-end-moves-between-two-instances-tables-under-the-stores-one-async-lock-and-a-freed-index-is-reused.md)'s `takeEndLocked` is reused whole. Its caller was a cross-component call's result, and here it is a host call's.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

[#1673](https://github.com/scttfrdmn/burroughs/issues/1673) is 13 `assert_trap` rows of the component-model lane: `async/trap-if-done.wast` 501 to 523 (ten rows), `async/trap-if-transfer-in-waitable-set.wast:49` and `:51`, and `async/idle-drop.wast:572`. Each invokes an export whose result is a `stream<u8>` or `future<u8>`, lifted with the sync ABI. Seven of the eight exports are async-typed, and `idle-drop`'s is sync-typed.

- **The engine refuses each before the export runs.** `Instantiated.callValues` asks `compFunc.sigTypes`, and its `unmodeled` fact covers a stream or future, so the call declines *"export … carries future, which this engine's Canonical ABI does not model"*.
- **The reference runs the export.** Its trap is raised in one of two places:
  - in the export's own code, before it returns (the rows called with `false`, and `trap-if-transfer-in-waitable-set`'s setup);
  - in `def:canon_lift`'s lift of the result, through `def:lift_async_value`. Its four traps are: not a readable end, a different type, not IDLE, and joined to a waitable set. That covers the rows called with `true`, both of `trap-if-transfer-in-waitable-set`'s rows, and `idle-drop:572`.
- **#1673 records wasmtime 49.0.3 passing `trap-if-done` and `trap-if-transfer-in-waitable-set` at its defaults.**
- **A host has no table for the end.** A lifted end the host holds needs a host-side value, which is new public surface on `canon.Value` and on `CallValues`, and is Scott's. #1673's own text says the rows can pass once the traps are reached, before the end is usable from the host.

## Options

- **(a) Keep the refusal before the call.** *Costs:* the 13 rows stay declined, and a guest's own trap is never reached.
- **(b) A host-held end on `canon.Value`.** *Costs:* new public API, and with it every use a host would make of the end: read, cancel, drop. That is an embedder's dependency, and it needs a consumer to be designed against.
- **(c) Run the call, and lift the end as the reference lifts it. Where the lift succeeds, drop the end, as a host that cannot hold it would, and decline the call by name.** *For:* the traps the rows judge are reached on the reference's own path, and `takeEndLocked` is that lift already. *Costs:* a call that lifts cleanly ran the export before it was declined, so the decline comes after guest code ran.

## Choice

**(c).** The points:

1. **Scope.** A host call through `CallValues` of an export that is lifted with the sync ABI, whose result is a top-level `stream` or `future` of a number element or none, and whose parameters carry no unmodeled kind.
   - **An async (callback) lift stays refused before the call.** Its `task.return` cannot lift a stream or future, so running it would trap the guest for the host's limit, which is ADR 0136's reason for an own.
   - **A non-number element stays refused before the call,** as `crossEndOf` refuses one (#1747).
   - **`callReturning` and `walker.invoke` keep their refusals.** Neither is a lane path.
2. **The lift is in the callee's slot.** After the core call returns, and before `post-return` or the slot's release, as the spilled result's lift is. The call's context carries the result's end plan to `invokeSync` (`withHostResultEnd`), for the one lift it names.
3. **The lift is `takeEndLocked`, under the callee's table lock.** Its traps are the reference's four, and a trap is the call's own. It locks the store as every embedder trap does (`lockOnEmbedderTrap`, grave #1786).
4. **A lifted end is dropped as a guest drop drops it.** It leaves no set, since the lift refused one in a set. Its writer is unlinked and notified DROPPED unless it is DONE or already has an event, as `stream.drop-readable` and `future.drop-readable` do. The two built-ins' drop steps move into `dropReadableStreamLocked` and `dropReadableFutureLocked`, which both paths call.
5. **The call then declines by name,** `ErrUnsupportedForm`, saying the end was lifted and dropped. A decline does not lock the store (`storeLock.finish`), and the export's task is over, so the instance stays callable.

## Readings

Taken on darwin/arm64 on 2026-12-21, against main at 1f3a7969.

- **All 13 of #1673's rows pass,** and every other row of the lane reads as on main, compared row by row. The lane read 1437 pass and 156 unsupported in three runs.
- **The witness** is `TestAHostCallOfAStreamOrFutureResultLiftsItsEnd`, with its neuters in its doc comment. Its `idle` row reads the drop from the writer's side: DROPPED, where a live reader would leave the write BLOCKED.
- **The component and `cmd/burroughs` packages pass.** The WASI 0.3 lane reads 53 pass and 2 mapped, as on main.

## Consequences

- **The lane's board moves.** The unsupported ceiling falls from 169 to 156, and the pass floor rises from 1424 to 1437. #1673 is shut by the PR that lands this.
- **A clean lift now runs guest code before its decline.** The export's side effects happen, and its writer sees the reader dropped. That is the reference's outcome for a host that drops what it receives, and no row asserts past it.
- **A host-held end stays undecided.** It is new public surface, and the trigger to design it is a consumer that needs to read an end it was given.
