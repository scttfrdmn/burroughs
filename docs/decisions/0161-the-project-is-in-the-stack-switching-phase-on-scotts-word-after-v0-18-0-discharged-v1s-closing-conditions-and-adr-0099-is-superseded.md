# 0161 — The project is in the stack-switching phase, on Scott's word after v0.18.0 discharged v1's closing conditions, and ADR 0099 is superseded

Date: 2026-12-04 · Status: **accepted**, 2026-12-04, on Scott's word in session after the v0.18.0 cut: *"recommendation accepted"*, to the recommendation *"(a) Move it at the cut. Recommended."* ([recorded on #1514](https://github.com/scttfrdmn/burroughs/issues/1514#issuecomment-7431147624) by the actor it was given to).
- The recommendation was put to him in the release PR [#1513](https://github.com/scttfrdmn/burroughs/pull/1513)'s *Decisions needed* and in session. It named the proposition, *move the phase line from v1 to v2 at the cut*, and option (b), *hold at v1*, with what each costs.
- The word and its record are both the actor's account of a session, so the commits resting on them are `Ratio-Class: carried`. *Durability is not independence.*

## Context

[ADR 0099](0099-the-project-is-in-the-threads-phase-recorded-outside-the-agent-brief-because-a-phase-claim-needs-a-citable-home.md) records that the project is in the v1 threads-and-safepoints phase. It says how it is to be replaced: *"If the project's phase changes again, that is a principal's decision and will need its own record — and this ADR is then the thing to supersede."* This is that record.

**v0.18.0's plan ([#1480](https://github.com/scttfrdmn/burroughs/issues/1480)) set v1's closing conditions, and each is discharged:**
- #13, #515, #657, #674, #1165 and #1047 are shut;
- milestone 3 (`v1 threads + safepoints`) is empty and closed, at 33 issues;
- [ADR 0004](0004-versioning-and-contract-independence.md) is amended, so closing v1 is a `0.x` release and `v1.0.0` waits for Scott's separate word;
- C6 is green on main on the Linux, macOS and Windows lanes;
- `CLAUDE.md`'s *"what v1 still lacks"* list is rewritten.

The signed tag `v0.18.0` is on 26af2d53. Its block says *"The phase line stays at v1 until Scott moves it. This release does not move it."* Both sentences were true when the tag was cut.

## Decision

**The project is in the v2 stack-switching phase** (contract §7: growable continuations, a morestack analog), and this ADR is where that is recorded.

**What advanced the phase line is Scott's word, and only that.** The obvious candidates are both wrong, as they were for ADR 0099:
- **Not the `v0.18.0` tag.** Its block says it does not move the line.
- **Not the discharge of v1's conditions on its own.** Discharged conditions are what a move rests on, not the move. The plan said so (*"the phase line → v2 only on Scott's word"*), and so did the release block, the README and `CLAUDE.md`.

The move rests on the discharge, and it was made by the one principal whose call it is.

**What the phase being v2 does and does not mean:**
- **No v2 artifact exists.** Nothing of contract §7 is built. v2's work needs its own plan, scheduled on milestone 4 (`v2 stack switching`), and a decision doc before any code, by behaviour 3.
- **"Do not reach ahead of the phase without a decision doc" now reads from v2.** v3's work continues behind its gates, as it has since [ADR 0086](0086-the-async-canonical-abi-behind-gate-async-opens-phase-3.md). That is still ahead of the phase line, and still by decision doc.
- **`v1.0.0` is untouched.** ADR 0004's 2026-12-03 amendment reserves it for Scott's separate word. Leaving the v1 phase is not the same as cutting `v1.0.0`, just as being in it was not.
- **v1's named gaps stay named.** SP-1 reading (b), a fork guest that spins without allocating ([#1064](https://github.com/scttfrdmn/burroughs/issues/1064)), and `array.new*`'s stop latency behind `gate:gc` ([#1138](https://github.com/scttfrdmn/burroughs/issues/1138)) were ruled not to be v1 conditions. They stay open as limits, not as v1 work.

## Consequences

The record agrees with itself in five places, each changed in the PR that lands this ADR:
1. **`CLAUDE.md`'s *Current phase*** reads v2 and cites this ADR. The paragraph it replaces is not deleted. It becomes the record of when v1 began, because a ladder page that forgets its history repeats it.
2. **The README's status** names the phase as v2 and cites this ADR.
3. **ADR 0099 gains a *Superseded* section** pointing here. Its body and `Status:` are kept as written, as ADR 0100's partial supersession was, so the record shows what was decided and on what premise.
4. **`v0.18.0`'s CHANGELOG block gains a marker** after *"This release does not move it."*, as ADR 0099 gave `v0.4.0`'s block. The sentence stays: a release note records what was claimed at the time, and what it gains is a reader's way out. The tag's own copy is unchanged.
5. **`CHANGELOG.md`'s `[Unreleased]`** gains a Changed entry.

**No code changes.** This is a records decision. The check is that the five agree: `CLAUDE.md`, this ADR, the README, ADR 0099's section and the `v0.18.0` marker.

**This ADR is the thing to supersede** when the phase changes again, for ADR 0099's reason: a phase claim needs a citable home with a number.

## Superseded, 2026-12-11: the project is in the v3 component-model phase (ADR 0168)

**This record is superseded** by
[ADR 0168](0168-the-project-is-in-the-component-model-phase-on-scotts-word-after-v0-20-0-discharged-v2s-closing-conditions-and-adr-0161-is-superseded.md),
as its own Consequences said a phase change would do. Scott moved the phase line from v2 to v3 in session on
2026-12-11, after `v0.20.0` discharged the closing conditions of v2's plan
([#1570](https://github.com/scttfrdmn/burroughs/issues/1570)). His ruling on
[#1598](https://github.com/scttfrdmn/burroughs/issues/1598) counts §7 S-3 as held by the engine-maintained map.

The body above and its `Status:` are kept as written. It was true from 2026-12-04 to 2026-12-11, and the record shows
what was decided and on what premise. Its *"No v2 artifact exists"* was overtaken before this supersession: §7's
engine half landed in `v0.19.0` and its consumer's reach in `v0.20.0`.
