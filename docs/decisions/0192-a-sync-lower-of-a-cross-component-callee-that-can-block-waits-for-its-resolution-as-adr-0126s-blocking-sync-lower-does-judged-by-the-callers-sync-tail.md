# 0192 — A sync lower of a cross-component callee that can block waits for its resolution as ADR 0126's blocking sync lower does, judged by the caller's sync tail

Date: 2026-12-21 · Status: **accepted**, as B1 and B3 of the v0.24.0 plan ([#1804](https://github.com/scttfrdmn/burroughs/issues/1804)). Scott approved that plan in plan mode on 2026-12-20. Its B rows read *"Each takes an ADR where it chooses a design"*, and this is the design both rows turned out to need. The approval was given in plan mode and has no comment to cite, so commits resting on it are `Ratio-Class: carried`. No contract text changes and no public symbol is added. This record reverses no stamped ADR:
- [ADR 0126](0126-a-sync-lower-of-an-async-host-import-blocks-until-it-resolves-and-ip-name-lookup-is-served-through-it-behind-its-own-grant.md)'s wait is reused whole. Its callee was a host impl, and here it is a guest's lift.
- [ADR 0183](0183-an-async-lower-of-an-async-typed-sync-lift-returns-at-the-callees-first-suspension-and-a-first-segment-that-suspends-over-its-callers-hold-leaves-that-hold-with-the-caller.md)'s point 2 (`syncLiftAsAsyncImpl`) and [ADR 0095](0095-a-cross-component-async-call-is-a-siblings-lift-adapted-to-the-lower-side-the-substrate-already-wants-run-on-one-goroutine-per-call.md)'s adapter (`liftAsAsyncImpl`) start the callee, unchanged.
- [ADR 0172](0172-the-component-model-suites-lane-runs-each-command-against-internal-component-at-the-default-gates-judges-answers-not-messages-and-maps-every-fail-to-a-filed-defect.md)'s `flaky` class maps two rows whose readings are orders the reference allows (point 6).

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

Two declines of the component-model lane are one shape: a sync `canon lower` whose callee is another component's function that may not resolve in its first segment.
- **#1675, 14 rows:** the callee is an async (callback) lift. `bindCrossComponent` bound the lower to a refusal, *"a sync canon lower cannot target an async lift"*.
- **#1776, 10 rows:** the callee is an async-typed function lifted with the sync ABI, which blocks. The inline arm ran it on the caller's goroutine with the caller's run slot held, and `crossSyncBlockRefusal` declined its block.

The pin's `canon_lower` is the same for both (def:canon_lower):

```python
subtask.on_cancel = callee(on_start, on_resolve)
...
if not opts.async_:
  if not subtask.resolved():
    thread.wait_until(subtask.resolved)
  subtask.deliver_resolve()
  return subtask.flat_results
```

The callee runs until its first `block()`, and the caller's Thread then waits for the resolution. That wait is a suspension, judged by the caller's own sync tail over the caller instance's Threads (def:canon_lift:"trap_if(not candidates)"). An async-typed caller has no sync tail and simply waits.

The refusal's comment gave two reasons. Running the callee's callback loop on the caller's goroutine would park an agent inside guest execution (§5 H-1). And wrapping that in `c.Blocking` would mark guest code as host code for a concurrent `Stop`. Both reasons are about running the **callee** on the caller's goroutine. Neither is about the caller waiting.

## Options

- **(a) A continuation for the caller's wait.** The caller's guest stack suspends on a fiber (ADR 0164), and the instance's scheduler runs on. *Costs:* the component path refuses stack switching (#1592), and the caller is inside a core call the interpreter makes on its goroutine.
- **(b) Return to a scheduler loop the caller is under.** *Costs:* there is none. A guest-to-guest sync call runs on the caller's goroutine, inside its own core call, with no loop above it to return to.
- **(c) ADR 0126's wait.** The callee starts as an async lower starts it, on its own goroutine. The caller waits in `c.Blocking(h.suspending(…, judged))`, and lowers the result itself afterwards. *For:* every part exists. Both impls run the callee off the caller's goroutine, and the wait is the one a sync lower of an async host import already makes.

## Choice

**(c).** `syncLowerOfAsyncLift` (cross_component.go) binds the lower, through `syncLowerOfAsyncWith` (async_synclower.go).

1. **The callee starts as an async lower starts it.** A callback lift starts through `liftAsAsyncImpl`, and an async-typed sync lift through `syncLiftAsAsyncImpl`. Either runs the callee's first segment on its own goroutine, and the lower waits for that segment to end. The subtask is ADR 0126's, which is in no handle table, and it carries the caller's words for the impl to cross (`subtask.words`).
2. **The caller waits as ADR 0126's caller does** (`awaitSyncLower`). The wait is `wait_until(subtask.resolved)`: inside `c.Blocking`, so a stop sees the agent blocked, and inside `h.suspending`, which gives up the run slot and ends a first segment the caller is in. **It is judged.** A sync-typed caller whose instance has no ready Thread traps with the reference's text, and an async-typed caller waits.
3. **The result is lowered by the caller, after the wait** (`lowerSyncResult`). The callee's `onResolve` records the value and closes the subtask's wake. It writes no guest memory, so no store lands in the caller's memory from another agent.
4. **§5 H-1 holds, and so do the refusal's two reasons.** While the caller is in its wait, no guest code runs on its agent. The callee's segments run on their own goroutines, under their own instance's marks. So no agent parks inside guest execution, and the blocked mark covers host code only.
5. **The scope is the async arms'.** No own moves (#1281), and no stream or future result is carried (#1746), so either is refused by name at the call.
   - An async-typed sync lift whose signature moves an own, or returns a stream or future end, keeps the inline arm, which moves both. Its block stays declined by `crossSyncBlockRefusal`.
   - No lane row or package test reaches that refusal now. Its comment says so.
6. **Two rows are mapped `flaky`, because the reference allows both of their readings** ([#1831](https://github.com/scttfrdmn/burroughs/issues/1831)).
   - The rows are `async/async-calls-sync.wast:250` and `:251`. Their guest checks that four calls through two instances reach a shared callee in the order their subtasks were made.
   - `Store.tick` resumes a `random.choice` of the ready Threads (def:Store.tick), and one of its choices swaps the second pair.
   - wasmtime 49.0.3's first-in-first-out scheduler never makes that swap. Burroughs runs the two instances' chains at once, so it makes either order.
   - #1640 was repaired by a rule the reference states. Here the reference states none.
7. **Cancellation and Close are ADR 0126's.** No guest holds an index to cancel the subtask with. Close ends a pending wait, through the Thread's kill and the registry's stop.
8. **The store's lock exists before the walk runs any guest code.** The root walker makes it, and a nested walker takes its scope's, as ADR 0187's table mutex is taken. `newInstantiated` installed it with `shareLock` after the walk.
   - **Why it moved:** this arm lets a start function's sync call return while the callee's goroutine runs on to its last step, `resolveEnd`, which reads the callee's lock. Under `-race`, the gate on this PR's first head reported that read racing `shareLock`'s write, in `TestAStartFunctionsSyncCallOfABlockingAsyncLiftTraps`'s control.
   - **The race had a semantic cost too.** A transit counted on no lock at its begin and on the store's at its end leaves `resolving` below zero, and every later deadlock verdict is withheld.
   - **The window is older than this arm, by reading.** An async lower in a start function wakes its caller at the first segment's end, before the same read. No witness ran that case.
   - **A trap in a start function now locks the store** (ADR 0105), where a nil lock ignored it. The walk fails either way, and the lane reads as it did.

## Readings

On darwin/arm64, against main at 21673cf4:
- **Pass:** 20 of the two issues' 24 rows, and `async/exit-without-resolving.wast:81`, which no triage row mapped. Run alone, 20 times per file, `cross-abi-calls`, `dont-block-start`, `drop-waitable-set`, `during-sync-call-blocking-ops` and `trap-if-block-and-sync` pass every row in every run.
- **Moved to #1746:** `async/cross-task-future.wast:103`, `async/sync-streams.wast:208` and `async/zero-length.wast:223`. Each now runs to a result that carries a stream or future, which the arm refuses by name.
- **Flaky:** `async/async-calls-sync.wast:250` and `:251`, under point 6.
- **No regression.** Every other row reads as on main. A first prototype sent every async-typed sync lift to the new arm, and six rows that pass on main declined there: `cancel-stream:222` and five rows of `trap-if-done`. Each callee returns a stream or future end, which the inline arm moves and the new arm does not. Point 5 keeps those callees on the inline arm.
- **The witness** is `TestASyncLowerOfACrossComponentAsyncLiftWaitsForItsResolution`, with its neuters in its doc comment. `TestAStartFunctionsSyncCallOfABlockingAsyncLiftTraps` holds `dont-block-start.wast:24`'s shape.

## Consequences

- **The lane's board moves.** The unsupported ceiling falls from 191 to 169, and the pass floor rises from 1404 to 1424, the passes read with both flaky rows failing, and those two rows are its slack. #1675 and #1776 are shut by the PR that lands this.
- **A sync call into an async-typed sync lift now starts a goroutine,** where the inline arm made none. A call that never blocks pays that cost too. No A/B was taken, so this record makes no claim about the size of the cost.
- **#1831 carries the flaky rows**, with its options and its trigger.
- **`shareLock` is gone** (point 8). The neuter `TestALockdownEndsATaskInAComposedInstance` records is now a nested walker that makes its own lock, and it fails as before.
