# 0179 — A callback task's implicit Thread may exit before its task resolves: the exit traps nothing, a guest caller's subtask stays unresolved, and an embedder's call waits for the resolution

Date: 2026-12-15 · Status: **accepted**, as A2 of the v0.22.0 plan ([#1687](https://github.com/scttfrdmn/burroughs/issues/1687), [#1698](https://github.com/scttfrdmn/burroughs/issues/1698)), which Scott approved in plan mode on 2026-12-14. The plan's A0 moved the reference pin to fcdecfa3 under the same approval, and this record takes that pin's rule. No contract text changes, no public symbol is added, and no stamped ADR is reversed:
- [ADR 0136](0136-a-callee-resolves-its-caller-at-task-return-and-runs-on-to-its-exit-and-a-host-call-of-an-export-carries-an-own-each-way-through-a-table-of-its-own.md) was accepted in its slice. Its sentence *"an EXIT with no `task.return` still traps there"* described the exit it left unchanged, and the pin's move has overtaken it.
- [ADR 0128](0128-a-guest-wait-holds-a-timer-that-never-fires-so-gos-deadlock-detector-cannot-end-the-host-and-a-wait-nothing-can-wake-blocks-for-ever.md)'s hang is what an embedder's call that can never be answered now meets.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

At 2e7895c, `Task.unregister_thread` trapped when a task's **last** Thread left it unresolved. Upstream 9ff90fd removed that `trap_if`, so at fcdecfa3 a Thread's exit traps nothing. A task whose Threads have all gone stays unresolved for ever, and the task's waiter decides what happens. `exit-without-resolving.wast` states the rule, and its rows read it through each kind of waiter:
- row 81: a sync-typed caller's sync wait traps *"cannot block a synchronous task before returning"*;
- row 86: an async-typed caller's WAIT traps *"deadlock detected"*;
- rows 91 and 92: a caller that does not wait returns 42, twice.

`cancel-targeted-resume.wast:97` has a callee whose implicit Thread EXITs while an explicit Thread of the task, its keeper, is still live. The keeper later resolves the task with `task.return(43)`.

Burroughs trapped at the **implicit** Thread's EXIT (`runLiftTask`'s EXIT arm), which was wrong on every oracle for row 97, and locked the store. wasmtime 49.0.3 predates 9ff90fd. It returns 42 on row 97 and traps *"async-lifted export failed to produce a result"* where a task's last Thread exits unresolved. The readings are on #1698.

`runLiftTask` has three kinds of caller: the cross-component adapter (`liftAsAsyncImpl`), an embedder's call (`invokeAsyncLiftWith`, `invokeWithPending`), and a host call of an export (`callReturning`).

## Options

1. **The exit traps where the task's last Thread exits unresolved.** That is 2e7895c's rule, kept against the pin. *Costs:* rows 91 and 92 assert no trap, and the pin is the oracle the plan moved to.
2. **No exit traps, and every caller waits for the task to resolve.** *Costs:* a guest caller does not wait in the adapter. It waits on its subtask, or does not wait at all, as rows 91 and 92 do.
3. **No exit traps, and each caller waits in its own way.** The adapter leaves the parent's subtask unresolved. An embedder's call, and a host call, wait for the task to resolve, for the store's lock, or for the call's context.

## Choice

**Option 3.**

1. **The EXIT arm returns `errExitedUnresolved`**, a sentinel that is not a trap, where the task has not resolved. The implicit Thread leaves as on every exit, and the task's other Threads run on.
2. **The adapter resolves nothing for it.** The parent's subtask stays unresolved. ADR 0136's hook answers it if an explicit Thread of the task later calls `task.return`, as row 97's keeper does. If none does, the parent's wait decides:
   - row 86's async-typed WAIT is [ADR 0178](0178-an-exclusive-call-whose-store-is-at-rest-with-nothing-ready-and-no-host-operation-pending-is-deadlocked-and-the-verdict-traps-as-wasmtimes-call-async-does.md)'s deadlock under an exclusive call, and a hang under a public one;
   - row 91's caller returns.
3. **An embedder's call waits for the resolution (`runLiftTaskToResolution`).** `liftTask.resolvedCh` closes when the task resolves, at `task.return` or `task.cancel` (`resolveLocked`). The call returns the task's result, or `ErrCancelled` for a cancelled resolution. It also ends on the store's lock, which a later Thread's trap sets, or on the call's context. A task none of whose Threads remain never resolves, so the call is ADR 0128's hang. ADR 0178 cannot judge it, because the call's implicit Thread is no longer in any record.
4. **A host call of an export waits the same way**, so `callReturning` still returns at the task's end, after its `onReturn` has been called.

## Consequences

- **Rows 97, 91 and 92 pass, and row 86 traps through ADR 0178's rule** rather than through the exit trap. The lane moves from 1092 to 1095 pass, with `cancel-targeted-resume.wast:97` leaving the map. `nyi.txt` lists `exit-without-resolving.wast`, so its rows are counted apart: the lane's nyi-fail count falls from 3 to 1, since rows 91 and 92 pass. Row 81 stays declined by name, as a sync lower of an async lift (#1675).
- **The witnesses:**
  - `TestAnEmbeddersCallIsAnsweredByAThreadThatOutlivesTheImplicitOne`: row 97's callee called by the embedder returns the keeper's 43.
  - `TestACalleeThatExitsUnresolvedLeavesItsParentWaiting`: task-return-early's no-return row, through an exclusive call, traps "deadlock detected" in both gate states. It had asserted wasmtime 49.0.3's trap at the exit.
- **A trap on an explicit Thread after the implicit one has gone** has no registered owner, so it is kept as an orphan trap and locks the store (`routeFault`). The embedder's wait ends on that lock.
- **An embedder's call that can never be answered hangs**, where it had trapped. That is ADR 0128's reading for a wait nothing can wake, and the call's context ends it. Public behaviour changes here, and the CHANGELOG says so.

## Rollback

Return the trap from the EXIT arm, and drop the adapter's arm and `runLiftTaskToResolution`'s wait. The three rows return to the map.
