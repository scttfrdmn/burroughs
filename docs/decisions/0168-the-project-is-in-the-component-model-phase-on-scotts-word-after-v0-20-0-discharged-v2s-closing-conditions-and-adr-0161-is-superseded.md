# 0168 — The project is in the component-model phase, on Scott's word after v0.20.0 discharged v2's closing conditions, and ADR 0161 is superseded

Date: 2026-12-11 · Status: **accepted**, 2026-12-11, on Scott's word in session: *"a"* ([recorded on #1598](https://github.com/scttfrdmn/burroughs/issues/1598#issuecomment-7640520915) by the actor it was given to).
- **What he answered:** #1598, filed after the v0.20.0 cut so that the decisions queue held it. Its option (a) read *"Count S-3 as held by the engine-maintained map. v2's conditions are then all held, and the phase line can move to v3. Milestone 4 closes with #1559, #1563 and #1592 carried open with their triggers, as milestone 3 closed."* Milestone 3 closed empty, so the three issues stay open and leave the milestone. Option (b) was to wait for a consumer of the walk, and each option's cost was stated on the issue.
- **Provenance:** both the word and its record are the actor's account of a session, so the commits resting on them are `Ratio-Class: carried`. *Durability is not independence.*

## Context

[ADR 0161](0161-the-project-is-in-the-stack-switching-phase-on-scotts-word-after-v0-18-0-discharged-v1s-closing-conditions-and-adr-0099-is-superseded.md) records that the project is in the v2 stack-switching phase. It says how it is to be replaced: *"This ADR is the thing to supersede when the phase changes again."* This is that record.

**v2's closing conditions came from the v0.20.0 plan ([#1570](https://github.com/scttfrdmn/burroughs/issues/1570)).** They were read against main at the cut, in #1570's comment 7612743281:
1. **§7 S-1 to S-4 are reachable by a consumer on a public path.**
   - S-1, S-2 and S-4 are exercised on the `wasip1` path through `FeatureStackSwitching` ([ADR 0166](0166-stack-switching-is-reachable-on-the-wasip1-path-through-one-named-capability-that-opens-gc-and-exception-handling-with-it-and-the-component-path-refuses-it-by-name.md)), by C8 and E4.
   - **S-3, the walk, is held by the engine-maintained map** ([ADR 0165](0165-a-continuation-walk-is-engine-maintained-the-record-stack-is-the-map-a-weak-registry-enumerates-the-suspended-and-the-guest-keeps-its-own-pointer-maps.md)), witnessed on main by W2. Scott's ruling on #1598 is that this is what the condition asks for. A public walk waits for a consumer, because the fork keeps `callerSave` and so needs none ([ADR 0167](0167-gos-wasm-goroutine-switch-parks-through-switch-under-goexperiment-burroughsswitch-keeps-the-unwind-for-a-redirected-gobuf-and-keeps-callersave-so-its-gc-needs-no-walk.md)).
2. **A fork-built Go program parks goroutines through `switch` across 2 or more agents, with stock Go's output.** Held by C8 ([#1579](https://github.com/scttfrdmn/burroughs/issues/1579), merged as `6a750466`).
3. **M1 is recorded.** Held: ADR 0167's *M1's reading*. arm64 is unmeasured.
4. **Every milestone 4 issue is landed or carried with a stated trigger.** Held. #1559, #1563 and #1592 are carried, each with its trigger stated on the issue.

The signed tag `v0.20.0` is on `0a0e3a12`. Its block says *"The phase line stays at v2"*, and that *"the phase line moves on Scott's word"*. Both sentences were true when the tag was cut.

## Decision

**The project is in the v3 phase, component model and WASI 0.3** (contract §6), and this ADR is where that is recorded.

**What advanced the phase line is Scott's word, and only that.** It was neither of the obvious candidates, as it was neither for ADR 0161:
- **Not the `v0.20.0` tag.** Its block says the line stays at v2.
- **Not the discharge of v2's conditions on its own.** Condition 1's reading of S-3 was a question only Scott could answer, and #1598 put it to him. The move rests on his answer and on the discharge, and he is the one principal whose call it is.

**What the phase being v3 does and does not mean:**
- **v3's artifacts already exist, unlike v2's at ADR 0161.** They were built ahead of the phase line by decision doc, from [ADR 0086](0086-the-async-canonical-abi-behind-gate-async-opens-phase-3.md) on. Since `v0.14.0` a component is served WASI 0.3, and since `v0.17.0` `burroughs serve` runs a Go `net/http` service.
- **v3 has no closing conditions yet.** They need their own plan, scheduled on milestone 5 (`v3 component model + WASI 0.3`). That plan starts by reading contract §6 against main and schedules what is missing, with a decision doc before each design's code, by behaviour 3.
- **"Do not reach ahead of the phase without a decision doc" now reads from v3,** the ladder's last rung. Work on no rung, such as a compiler, still needs a decision doc first.
- **v2's carried limits stay named,** as filed issues and not as v2 work. Each leaves milestone 4 with its trigger stated:
  - #1559 and #1563, the walk's limits: Go's wasm backend no longer clobbering locals at calls;
  - #1592, the component path's refusal of `FeatureStackSwitching`: a component guest that needs the capability.

  Milestone 4 then closes empty, as milestone 3 did.
- **No gate flips.** `gate:stack-switching`, `gate:gc` and `gate:exception-handling` stay off by default. Each flip is its own stamp-tier event, by Scott's answer 1 on #1570.
- **`v1.0.0` is untouched.** ADR 0004's 2026-12-03 amendment reserves it for Scott's separate word.

## Consequences

The record agrees with itself in five places, each changed in the PR that lands this ADR:
1. **`CLAUDE.md`'s *Current phase*** reads v3 and cites this ADR. The v2 paragraph it replaces is kept as the record of v2's phase, as v1's was kept.
2. **The README's status** names the phase as v3 and cites this ADR.
3. **ADR 0161 gains a *Superseded* section** pointing here. Its body and `Status:` are kept as written.
4. **`v0.20.0`'s CHANGELOG block gains a marker** after *"The phase line stays at v2."* The sentence stays as written, and the tag's own copy is unchanged.
5. **`CHANGELOG.md`'s `[Unreleased]`** gains a Changed entry.

In the tracker, milestone 4 closes once #1559, #1563 and #1592 have left it, each with a comment naming its trigger.

**No code changes.** This is a records decision. The check is that the five places agree.

**This ADR is the thing to supersede** when the phase changes again, for ADR 0099's reason: a phase claim needs a citable home with a number.

## Superseded, 2026-12-19: the project is in the v4 phase, the Go port's host contract (ADR 0190)

**This record is superseded** by
[ADR 0190](0190-the-project-is-in-the-go-port-host-contract-phase-on-scotts-word-after-v0-23-0-and-adr-0168-is-superseded.md),
as its own Consequences said a phase change would do. Scott moved the phase line from v3 to v4 in session on
2026-12-19, after the `v0.23.0` cut, ruling on [#1777](https://github.com/scttfrdmn/burroughs/issues/1777). v3 was the
ladder's last rung, so the ruling also drew v4's.

The body above and its `Status:` are kept as written. It was true from 2026-12-11 to 2026-12-19, and the record shows
what was decided and on what premise. Its *"v3 has no closing conditions yet"* was overtaken before this supersession:
the v0.21.0 plan ([#1617](https://github.com/scttfrdmn/burroughs/issues/1617)) proposed them, and they were read as met
at `v0.22.0` and again at `v0.23.0`. Its *"now reads from v3, the ladder's last rung"* is overtaken by v4's rung.
