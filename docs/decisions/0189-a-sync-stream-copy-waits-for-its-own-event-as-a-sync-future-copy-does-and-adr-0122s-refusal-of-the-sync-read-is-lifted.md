# 0189 — A sync stream copy waits for its own event, as a sync future copy does, and ADR 0122's refusal of the sync read is lifted

Date: 2026-12-18 · Status: **accepted**, as B5 of the v0.23.0 plan ([#1731](https://github.com/scttfrdmn/burroughs/issues/1731), [#1272](https://github.com/scttfrdmn/burroughs/issues/1272)). Scott approved that plan in plan mode on 2026-12-17. It requires an ADR before the code of each row that chooses a design, and it names this row's: *"The sync `stream.read` waits inside the copy, through `c.Blocking` and `h.suspending`, and the sync tail judges it by type (grave #1267's rule). This lifts ADR 0122's refusal."* The deliberation is [#1771](https://github.com/scttfrdmn/burroughs/issues/1771).

No contract text changes, and no public symbol is added. This record supersedes one consequence of [ADR 0122](0122-the-host-produces-a-stream-by-reading-on-demand-on-a-goroutine-that-delivers-under-the-run-slot-stream-read-is-bound-and-a-writers-drop-unlinks-its-reader.md), its point 1's *"the sync form is refused at instantiate, by name"*, on the plan's approval, which names that supersession. The rest of ADR 0122 stands.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

#1272 holds 53 rows of the component-model lane, each declined at instantiate because its component carries a synchronous `stream.read`: 24 in `async/trap-if-block-and-sync`, 14 in `async/trap-if-sync-and-waitable-set`, 13 in `async/idle-drop`, and 1 each in `async/sync-streams` and `async/during-sync-call-blocking-ops`.

- **The reference.** `def:copy` is one function for all four copies. After its traps (may-leave, the end's kind and type, `trap_if(end.state != End.State.IDLE)`, then `trap_if(end.in_waitable_set() and not opts.async_)`), it makes the copy (`end.copy(buffer)`). If no event is pending, the async form returns BLOCKED, and the sync form waits (`end.wait_for_pending_event()`). That wait marks `has_sync_waiter`, which `def:cancel_copy` and `def:canon_waitable_join` trap on.
- **The engine.**
  - `stream.read` (0x0f) was bound in its async form only, and its sync form refused at instantiate (`unbuiltAsyncSurface`).
  - `stream.write` (0x10)'s form was dropped by the decoder, so its sync form was bound as the async one and returned BLOCKED to a caller that cannot take it.
  - The future copies have waited for their own event since #1352: a `syncWait` on each end, signalled where the end's event is armed, and `awaitFutureCopy`, a `c.Blocking` excursion through `h.suspending`.

## Options

- (a) **Mirror #1352's future copies in both stream directions.** Each stream end carries a `syncWait`, signalled where its event is armed. The read and the write take their form. A sync copy that parks takes an event a copy already armed, or waits for one. Both cancels trap on a sync waiter. The decoder keeps 0x10's form, and the refusal goes.
- (b) **Build the sync read only, and refuse a sync write by name.** It is smaller. But the lane's `sync-streams` row needs both directions, and the decoder's dropped form is a wrong answer today wherever a sync write parks.
- (c) **Keep the deferral.** The rows stay declined, and the sync write's wrong answer stays.

## Choice

**(a).** It is `def:copy` as written, built from parts this engine has, and every rule that governs a sync future copy governs a sync stream copy too.

### 1. Each stream end has a sync waiter

`writableStreamEnd` and `readableStreamEnd` each carry a `syncWait`, the future ends' type. It is signalled wherever the end's event is armed: `writableStreamEnd.completeWriteLocked` and `readableStreamEnd.armLocked`. Every arm of a stream copy reaches one of the two, a host producer's delivery and a directory's serve included. An IDLE writer's drop notice (`armIdleDroppedLocked`) has no copy in flight, so no sync waiter can be on its end.

### 2. The copies take their form

`streamReadForm` and `streamWriteForm` are the copies in the form `async` names. `streamRead` and `streamWrite` are their async forms, so callers that name no form are unchanged. In `def:copy`'s order, a sync copy of an end joined to a set traps, after the state check and before the buffer's (`syncCopyOfJoinedEnd`). A copy that parks returns BLOCKED in the async form. In the sync form it goes through `parkedLocked`, under the lock that decided it parked: an event a copy already armed is taken, and otherwise the end's sync waiter is marked. The caller then waits with the lock released (`awaitSyncCopy`, which was `awaitFutureCopy`).

A directory read's serve (ADR 0134) releases the lock for its guest code and takes it again to arm the copy. It decides under that second hold, so no cancel comes between its decision and the mark.

### 3. Both cancels trap on a sync waiter

`stream.cancel-read` and `stream.cancel-write` trap on `has_sync_waiter` after their state check and before the joined-set check, in `def:cancel_copy`'s order (`syncWaiterTrap`). `waitable.join` reads any waitable's sync waiter already, and the stream ends now have one.

### 4. The decoder keeps 0x10's form, and the refusal goes

The 0x10/0x16/0x17 arm keeps `AsyncForm` for all three. `unbuiltAsyncSurface`'s refusal of a sync 0x0f is removed. `streamBuiltinFunc` binds 0x0f and 0x10 in the form the canon names.

## Consequences

- The 53 rows reach the engine. A wrong answer a newly answered row exposes is repaired in this slice, or that row keeps a decline, named (the plan's B-row rule). The rows exposed three, none of them in a row that copies a stream, so each was reachable on main:
  - Grave [#1772](https://github.com/scttfrdmn/burroughs/issues/1772): a created Thread whose wait the store's lock ends reported its exit as a handoff carrying the run slot, which it did not hold, and `Close` waited on the scheduler's `free` for ever. It was reachable at 946a8807 with no sync copy at all. Repaired (`cmThread.slotless`).
  - Grave [#1775](https://github.com/scttfrdmn/burroughs/issues/1775): a sync `subtask.cancel` of a cross-component callee blocked inside its entry waited for a hand-back the callee never makes, where the reference's request resumes no such Thread and its canceller meets the sync tail. Repaired (`cancelTransfer.blocked`).
  - [#1776](https://github.com/scttfrdmn/burroughs/issues/1776): a sync cross-component call into an async-typed function whose implicit Thread blocks is judged, in the reference, at the caller's sync tail over the caller's instance. This engine runs the callee with the caller's run slot held, so it cannot. The call is declined by name (`crossSyncBlockRefusal`), from a sync-typed caller only, since an async-typed caller has no sync tail. Repairing it changes how a sync cross-component call holds its caller's slot, which takes its own ADR.
- `TestStreamReadIsBoundAndItsSyncFormRefused` is now `TestStreamReadIsBoundInBothForms`.
- `stream-write-synth.wasm` (#758) carried a sync `stream.write` and asserted the BLOCKED that the dropped form gave, so `TestSynthStreamWriteBindsAndReturnsBlocked` waited for ever in the sync write's wait. Its witness is of the async park. The fixture's source, recovered with `wasm-tools print` and committed as `stream-write-synth.wat`, adds the write's `async`. Of the tree's 316 committed component binaries, disassembled with `wasm-tools print`, it was the one with a sync stream copy that this engine answered, `stream-read-sync.wasm`'s having been refused.

## The build, as measured

- **The lane**, on this branch's base (B4, #1770, whose last commit is 071d3858): 1404 pass, 0 fail, 191 unsupported, 285 blocked, 1 nyi-fail, where it read 1304, 0, 231, 345 and 1. Run four at a time, it passes 400 of 400 runs. Of #1272's 53 rows, the triage map keeps 13 declines, each mapped to a filed issue: #1776's 10, #1673's 1 and #1675's 2. A first draft of `crossSyncBlockRefusal` that did not test the caller's type also declined `async/trap-if-done`'s :497 and :511, which pass.
- **The witnesses**, each against wasmtime 49.0.3's committed reading and each passing `-race -count=20`: `TestASyncStreamCopyWaitsAsThePinDoes` (14 rows), `TestALockEndedThreadsExitLeavesCloseFree` (2) and `TestASyncCancelOfABlockedCalleeMeetsTheSyncTail` (2). Their neuters are named at their sites.

## Rollback

Restore the refusal in `unbuiltAsyncSurface` and drop 0x10's kept form. The rows return to their decline, and the sync write to the async form's BLOCKED. #1772's and #1775's repairs stand on their own, and so does #1776's decline.
