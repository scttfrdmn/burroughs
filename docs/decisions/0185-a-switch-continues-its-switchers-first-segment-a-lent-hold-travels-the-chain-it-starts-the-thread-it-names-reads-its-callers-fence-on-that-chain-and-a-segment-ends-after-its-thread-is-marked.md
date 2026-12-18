# 0185 — A switch continues its switcher's first segment, a lent hold travels the chain it starts, the Thread it names reads its caller's fence on that chain, and a segment ends after its Thread is marked

Date: 2026-12-18 · Status: **accepted**, as D3 of the v0.23.0 plan ([#1731](https://github.com/scttfrdmn/burroughs/issues/1731), [#1740](https://github.com/scttfrdmn/burroughs/issues/1740)). Scott approved that plan in plan mode on 2026-12-17. It requires an ADR before the code of each row that chooses a design. It names D3's repair: the named Thread runs under the lender's hold, the first segment's end moves to the end of the chain the switch starts, and `errLentSwitch` goes. D7 ([#1736](https://github.com/scttfrdmn/burroughs/issues/1736)) and D8 ([#1739](https://github.com/scttfrdmn/burroughs/issues/1739)) were added to the plan as decisions taken, each recorded on #1731, to be decided here. [#1743](https://github.com/scttfrdmn/burroughs/issues/1743) was found and filed while building it.

No contract text changes, no public symbol is added, and this record reverses no stamped ADR:
- [ADR 0183](0183-an-async-lower-of-an-async-typed-sync-lift-returns-at-the-callees-first-suspension-and-a-first-segment-that-suspends-over-its-callers-hold-leaves-that-hold-with-the-caller.md)'s three points stand.
  - Its one refusal, `errLentSwitch`, is what the plan scheduled to go, and point 2 replaces it.
  - Its first corollary, that a lent suspension's Thread is marked before its segment ends, is widened to every suspension by point 4. That corollary kept the old order outside a lent hold, *"since no lender runs on at its segment's end"*. A caller does run on there, on the segment's own chain.
- [ADR 0095](0095-a-cross-component-async-call-is-a-siblings-lift-adapted-to-the-lower-side-the-substrate-already-wants-run-on-one-goroutine-per-call.md)'s amendment, F1, stands: a fenced task's Thread runs only while its caller instance executes no guest code. Point 3 reads one case F1 did not name: a Thread run inside its caller's own call.
- [ADR 0101](0101-a-component-instance-executes-one-task-at-a-time-through-a-run-slot-released-only-where-the-reference-suspends.md)'s Option A stands. Every handoff still carries the run slot, and the scheduler is still the one goroutine that resumes a Thread.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

The reference resumes a chain, not a Thread. `Thread.resume` loops `while thread is not None`, and `block(switch_to = other)` hands the loop `other` (def:Thread.resume, def:block). So a Thread that a switch names runs inside the same `thread.resume()` as the switcher, and that `resume()` returns only when the chain blocks or exits naming nothing. A cross-component async lower's first segment is such a `resume()` (def:canon_lower), so the lower answers only at the chain's end.

Burroughs runs each Thread on its own goroutine, and the scheduler drives the chain (`cmScheduler.drive`). Three of its rules end the switch's chain early, or keep a named Thread from running in it:

| Row | Issue | Shape | wasmtime 49.0.3 | Burroughs before |
|---|---|---|---|---|
| D8 | #1739 | A first segment switches to a Thread it created, which sets a global and exits. The caller then reads the global. | 17 | 10: `park` ends the segment at the switch, so the lower answers first, and the created Thread is fenced on the executing caller |
| D3 | #1723 | The same, over its caller's hold of the instance (ADR 0183's point 3) | 49 | traps `errLentSwitch` |
| D7 | #1736 | A caller's sync call switches to a suspended callee of the same caller | 11 | hangs: the named Thread waits on its caller's fence, and the caller is the switcher's own caller |

## Options

**For where a first segment ends at a switch:**
- (a) **At the park, as now.** The lower answers before the named Thread runs (D8).
- (b) **At the end of the chain the switch starts,** as `resume()` returns there. That end is a handoff that names no Thread, a trap the chain does not hand back, or the chain resuming the switcher, which then carries on in its segment.

**For a lent hold beneath the switch (D3):**
- (a) **Refuse, as now.**
- (b) **Run the named Thread on the lender's chain,** so the lender's levels sit beneath it. A Thread's chain is its identity in every instance its call stack holds, and its entries release by it (`releaseRunFor`), so changing it mid-life strands those entries.
- (c) **Carry the lender's levels on the chain's record.** The switcher gives up its own levels, the lender's go onto the record, and the slot goes to the scheduler as any handoff's does. At the chain's end the lender's levels are put back before the segment ends. If the chain resumes the switcher, they are merged back beneath it, as they were.

**For a named Thread's fence (D7):**
- (a) **Exempt any reader whose chain holds the caller instance's run slot.** A first segment runs on its caller's chain (F0's corollary), so a Thread resumed later by a tick keeps that chain, and its caller can be executing guest code on it. That reader would be admitted while the caller runs.
- (b) **Admit the reader of a Thread a switch names, on the switcher's chain, when that chain holds the caller instance's run slot.** The switcher is executing in this instance on that chain. So the caller is blocked up the switcher's stack in a call, and in the reference the named Thread runs inside that call.

## Choice

**(b), (c) and (b),** with a fourth point that the first three needed.

### 1. A switch made in a first segment does not end it

`giveBack` opens a chain record (`segChain`, through `asyncHandles.openSegChain`) at a switch made in a task's first segment while a lower waits on it. A switch inside an open chain continues it, so an instance has at most one. Its segment does not end at the park (`asyncHandles.endSegmentAt` skips a chained segment). It ends where the chain does:
- **At a handoff that names no Thread** (`drive`, at `cur == nil`, through `asyncHandles.endSegChain`). That is a suspend or yield with nothing named, a wait, a created Thread's exit, or a trap whose owner the scheduler does not resume.
- **At the chain resuming its opener** (`cmScheduler.giveTo`). The opener carries on in its segment, which then ends at its next suspension, as any segment's does.

**One refusal: a switch to another task's implicit Thread** (#1743), refused by name in `giveBack` before anything changes (`segChainRefuses`, `errSegChainImplicit`). That Thread ends the chain by returning from its lift. Its return frees the slot with no handoff (`releaseRunFor`), so nothing would end the segment, and a lender's levels would not go back onto the slot. The opener is the one implicit Thread a chain may resume, so `drive` asserts that no other reaches it.

The shape was found while building this record. It is a lent shape, and main traps #1723's refusal on it. wasmtime reads 500, which `testdata/switch-chain-implicit.reading` keeps as the repair's target. The pin is not read: #1743 records a reading of def:Thread.resume that would give 511, so which is the oracle is settled there before any repair.

### 2. A lent hold travels the chain and comes back

Over a lent hold, `openSegChain` saves only the switcher's own levels, and the record carries the lender's: its chain, depth and current task (`lentLevels`). The slot goes to the scheduler as any handoff's does.
- **At the chain's end,** `endSegChain` puts the lender's levels back onto the slot and then ends the segment. `drive` returns without running the ready queue, since the lender holds the slot. The reference's `Store.tick` runs only once the lower's caller has gone on.
- **If the chain resumes its opener,** `giveTo` merges the lender's levels back beneath it and restores its `lent` record, so its next suspension splits them again (ADR 0183's point 3).

Option (b) is not taken: a Thread's chain is its identity, and changing it would strand the entries made on it.

### 3. A named Thread reads its caller's fence on the switcher's chain

`fenceAdmit` takes the chain's first switcher (`via`). Where the switcher's saved chain holds the caller instance's run slot (`asyncHandles.fenceReaderWithin`), the named Thread's reader is counted on that chain, whatever writers are in flight. The holder is a writer on that chain, and a writer on a segment's chain is admitted (the re-entry rule), so the Thread's stores and calls into the caller land. The key stays the chain's first switcher for the whole chain, since in the reference the chain is one thread of execution. A Thread the ready queue gives keeps F1's rule, so option (a)'s unsound case stays fenced.

**This point rests on point 1.** The admission is sound because the switcher's chain still holds the caller's slot, and it holds the slot because the segment has not ended. With point 1's chain test dropped, the segment ends at the switch and the caller runs on, and point 3 admits the named Thread beside it. The unlent row still reads 17 under that neuter, because the caller's `get` waits for the callee's slot, not because the order is right.

### 4. A segment ends after its Thread is marked and holds no level

`endSegmentAt` is the one place a suspension ends its task's first segment, outside a chain and outside a lent hold. `giveBack` calls it after `park` has marked the Thread and the save has taken its levels. The wait in `suspending` calls it after the waiting mark. `park` no longer ends the segment.

A first segment runs on its caller's chain (F0's corollary). So the caller, running on at the end, re-enters this instance's slot on that chain while the chain still holds it, and finds the suspending Thread not yet suspended. The seam run found it: `TestASwitchChainsSegmentEndsAfterItsLastThreadIsMarked`'s in-call row trapped *"thread.yield-then-resume: Thread 1 is not suspended"* under the old order. ADR 0183's first corollary made this order for a lent hold only.

**Grave #1734's witness moves with it.** That grave's Close fell between `park`'s segment end and its mark. Now the mark is first, so a Close the caller makes is after it. `park`'s late kill stays, for a Close made from another goroutine while the call runs, and `TestAMarkMadeAfterClosesSweepIsKilled`'s three rows are reached that way. The end-to-end `suspend` row of `TestACloseInsideASuspensionsSegmentEndEndsItsThread` passes with either repair alone, and fails only with both undone.

## Not taken, each recorded

- **Ending the chain at an implicit Thread's release** (#1743). That end would put the lender's levels back, or end the segment, at a depth-0 release in `releaseRunFor`. It is refused by name instead, because its oracle is unsettled.
- **A second chain inside an open one.** A Thread of the chain that calls out and back into the instance can begin another task's first segment. A switch there does not open a second record (`openSegChain` returns false), so its segment ends at the switch, as before this record. No fixture reaches that shape, and it is noted on #1743, which shares its mechanism.
- **A trap resumed into an owner that is not the opener** (`cmScheduler.trap`). It would leave an open chain to a return, like #1743's shape. No fixture reaches it, and it is noted on #1743 too.

## Consequences

- `errLentSwitch` and its witness, `TestASwitchThatEndsAFirstSegmentOverItsCallersHoldIsRefused`, are gone. Every shape the refusal covered either runs under the lender's hold or traps under #1743's reason.
- D3, D7 and D8 read wasmtime 49.0.3's answers:
  - `switch-chain.wasm` reads `unlent` 17, `back` 249, `in-call` 11 and `in-call-via` 11;
  - `lent-switch.wasm` reads 49;
  - `lent-switch-back.wasm` reads 249.
- A lower over a switch in its callee's first segment answers later than before: at the chain's end, not at the switch. That is the reference's order.
- Both lanes' boards are unchanged.

## The build, as measured

On darwin/arm64 at go1.26.12:
- **The lanes:** the component-model lane is unchanged, at 1112 pass, 0 fail, 384 unsupported, 384 blocked and 1 nyi-fail. The WASI 0.3 lane is unchanged, at 53 pass and 2 mapped.
- **Main at 12d23ea9:**
  - `unlent` reads 10 and `back` 100;
  - `in-call` and `in-call-via` do not return;
  - `lent-switch` and `lent-switch-back` trap `errLentSwitch`.
- **The witnesses** (`TestASwitchContinuesItsSwitchersSegment`, `TestALentSwitchRunsUnderItsLendersHold`, `TestALentSwitchBackKeepsTheLendersHoldBeneathItsSwitcher`, `TestASwitchChainsSegmentEndsAfterItsLastThreadIsMarked` and `TestASwitchToAnotherTasksImplicitThreadInAFirstSegmentIsRefused`), with ADR 0183's and grave #1734's, pass 10 of 10 under `-race`.
- **Neuters, each named at its site:**
  - point 1, no chain test in a segment's end: `back` reads 100, and both lent rows trap `unreachable`. `unlent` still reads 17, as point 3 says;
  - point 1, the lent end going on to the ready queue: `lent-switch` does not return within 10 s;
  - point 1, #1743's refusal dropped: the probe reaches `drive`'s assertion, which panics;
  - point 2, no restore at the chain's end: `lentHoldReturned` finds `$A`'s run slot still held;
  - point 2, no merge when the chain resumes its opener: the merge witness reads the lender's slot empty, its chain nil and its depth 0, 3 of 3;
  - point 3, no switcher's admission: `in-call` and `in-call-via` do not return within 10 s;
  - point 3, the key on the last switcher: `in-call-via` does not return within 10 s;
  - point 4, `park` ending the segment before the mark: `in-call` traps *"Thread 1 is not suspended"*;
  - point 4, the wait ending its segment before its mark outside a lent hold: nothing fails, in the package or the lanes. That half of the move is unwitnessed. It is kept because the order is the one point 4 states for every suspension, and the same caller runs on at that end;
  - ADR 0183's first corollary, re-run under this record's order: a lent suspension ending its segment before its mark, under the seam, traps *"Thread 2 is not suspended"* in `parkLent`'s rows and *"cannot block a synchronous task"* in the wait row, 3 of 3 each;
  - grave #1734, `park`'s late kill dropped: `TestAMarkMadeAfterClosesSweepIsKilled`'s `park` row fails 3 of 3, and the end-to-end `suspend` row passes. With the old order as well, the `suspend` row's Close takes 10 s, 2 of 2.

## Rollback

Revert the slice. `errLentSwitch` and its witness come back, and D3, D7 and D8 read as before.
