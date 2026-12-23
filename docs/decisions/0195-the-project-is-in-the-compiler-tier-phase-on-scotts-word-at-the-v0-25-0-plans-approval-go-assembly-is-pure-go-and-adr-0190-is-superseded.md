# 0195 — The project is in the v5 phase, a compiler tier, on Scott's word at the v0.25.0 plan's approval, Go assembly counts as pure Go, and ADR 0190 is superseded

Date: 2026-12-22 · Status: **accepted**, 2026-12-22, on Scott's answers in plan mode at the approval of the v0.25.0
plan ([#1845](https://github.com/scttfrdmn/burroughs/issues/1845)), [recorded on
#1847](https://github.com/scttfrdmn/burroughs/issues/1847#issuecomment-7974695090) by the actor they were given to.
- **The phase line.** Asked *"Should the line move to v5 when this plan is approved, with the v4 remainder (queue
  sweep, #1498, #1831, three declines) running beside it?"*, he answered *"Move to v5 at approval"*. The other option
  was *"Hold at v4, reach ahead by ADR"*.
- **Pure Go.** Asked *"Does Go assembly count as "pure Go" for Burroughs?"*, he answered *"Yes, assembly allowed, no
  cgo"*. The other options were *"No, Go source only"* and *"Decide in the §10.1 ADR"*.
- **Provenance:** the answers and their record are the actor's account of a session, so the commits resting on them
  are `Ratio-Class: carried`. *Durability is not independence.*

## Context

[ADR 0190](0190-the-project-is-in-the-go-port-host-contract-phase-on-scotts-word-after-v0-23-0-and-adr-0168-is-superseded.md)
records that the project is in the v4 phase, the Go port's host contract. It says how it is to be replaced: *"This ADR
is the thing to supersede when the phase changes again."* This is that record.

**v4's closing conditions were the v0.24.0 plan's** ([#1804](https://github.com/scttfrdmn/burroughs/issues/1804)). All
six were read as met against main at `2278320f`, for the cut (comment 7938168662). The tag `v0.24.0` is on `db0dd6bf`.
Its block says *"Moving the phase line is Scott's."* That was true when the tag was cut.

**The rung was already drawn.** [ADR
0194](0194-the-rung-after-v4-is-v5-a-compiler-tier-behind-a-gate-with-the-interpreter-as-its-oracle-and-the-phase-line-stays-at-v4.md)
made v5 a compiler tier behind a gate, with the interpreter kept as its oracle. It left the phase line at v4, and it
said *"No v5 work starts while the phase is v4, except by a decision doc that approves reaching ahead."* The v0.25.0
plan put the choice between moving the line and reaching ahead to Scott, and he chose the move.

**"Pure Go" was never defined for assembly.** [ADR 0001](0001-project-genesis.md)'s fourth decision is *"Pure Go, no
cgo."*, and `CLAUDE.md`'s conventions say *"No cgo. Pure Go."* No `.s` file exists in the module, so the question had
never come up. It does now. One candidate for §10.1's form is generated machine code, which needs executable memory and
small entry and exit trampolines, normally written in Go assembly. Asking first means the form's decision doc weighs
the candidate as admitted, instead of either ruling it out by a reading nobody made or admitting it by one.

## Decision

**The project is in the v5 phase, a compiler tier** (contract §10.1), and this ADR is where that is recorded.

**v5's end point is ADR 0194's, unamended.**
1. Every suite and lane is green on the tier, and no row's answer differs between the two tiers.
2. Every requirement witness of the census passes on the tier.
3. The reference set's programs run faster under the tier than under the interpreter, by a threshold pre-registered
   in the tier's first decision doc.
4. The flip is its own stamp-tier event.

Scott's performance bar is registered beside condition 3, not in place of it: *"I would desire matching existing
engines (single threaded) for now, if we do better, great."* His plan-mode answer names the engine as *"wazero's
compiler, wasmtime as context"*. Both thresholds are fixed by the method's decision doc, row B1 of the v0.25.0 plan
([#1848](https://github.com/scttfrdmn/burroughs/issues/1848)), before its first measurement.

**Go assembly counts as pure Go.** The rule reads as follows:
- **Admitted:** Go source and Go assembly, meaning `.s` files that the Go toolchain assembles, in the engine module.
- **Still excluded:** cgo, a C toolchain at build time, and any dependency in the engine's `go.mod`. ADR 0001's rule
  is not reversed. This reads its words for a case they did not name.
- **Not decided here:** where assembly is used, and what each architecture without it falls back to. Go assembly is
  per `GOARCH`, so every `.s` file has to answer that. It is the business of §10.1's form, row B4
  ([#1851](https://github.com/scttfrdmn/burroughs/issues/1851)).

**What advanced the phase line is Scott's word, and only that.**
- **Not the `v0.24.0` tag.** Its block leaves the line to him.
- **Not the discharge of v4's conditions on its own.** At v3, the conditions were met at `v0.22.0` and he held the line
  for one more release (ADR 0190). Discharged conditions are what a move rests on, not the move.

**What the phase being v5 does and does not mean:**
- **v5's first plan is the v0.25.0 plan** (#1845). Its v5 rows are on milestone 25 (`v5 compiler tier`): the method
  (B1), the cross-engine harness (B2), the baselines (B3), §10.1's form (B4), and the first tier slice behind
  `gate:compiler` (B5). Each design gets a decision doc before its code, by behaviour 3.
- **§10.1's resolution is contract text,** so it needs Scott's sign-off. This ADR resolves nothing in §10. It names the
  phase in which §10.1 is answered.
- **v4's remainder runs beside v5,** as Scott's question put it. Track A of the plan (the open-queue sweep #1844,
  #1498, #1831, and the declines #1668, #1663 and #1763) stays on milestone 23. Milestone 23 closes when those rows are
  settled, not at this merge, because work scheduled on it is still open.
- **Contract §1's non-goals stand as written.** Scott's two other plan-mode answers keep them both:
  - Non-goal 1 excludes *"Peak throughput parity with Cranelift/V8 optimizing tiers"*. The parity bar is wazero's
    compiler, which is neither, so it is consistent with non-goal 1.
  - Non-goal 2 excludes browser embedding. The plan's browser recon is *"Separate host, outside Burroughs"*: a shim in
    its own repository, which reads the census as its requirements list. Nothing in the engine module runs in a browser.
- **"Do not reach ahead of the phase without a decision doc" now reads from v5.** No rung is drawn after v5.
- **The fork stays private.** Its witnesses are built programs in this repository's lanes, and its remote is never
  named.
- **No gate flips.** `gate:compiler` does not exist until B5, and it lands off. Every gate off by default stays off,
  and each flip is its own stamp-tier event (behaviour 4).
- **`v1.0.0` is untouched.** ADR 0004's 2026-12-03 amendment reserves it for Scott's separate word.

## Consequences

The record agrees with itself in seven places, each changed in the PR that lands this ADR:
1. **`CLAUDE.md`'s *Current phase*** reads v5 and cites this ADR. The v4 paragraph it replaces is kept as the record of
   v4's phase, as v3's, v2's and v1's were kept.
2. **`CLAUDE.md`'s conventions line** *"No cgo. Pure Go."* says that Go assembly is admitted, and cites this ADR.
3. **The README's status** names the phase as v5 and cites this ADR. Its *"No cgo and no compiler"* says that the
   compiler is v5's work and that none of it is built.
4. **ADR 0190 gains a *Superseded* section** pointing here. Its body and `Status:` are kept as written.
5. **ADR 0001's fourth decision gains a dated marker** pointing here. Its words are kept.
6. **`v0.24.0`'s CHANGELOG block gains a marker** after *"Moving the phase line is Scott's."* The sentence stays as
   written, and the tag's own copy is unchanged.
7. **`CHANGELOG.md`'s `[Unreleased]`** gains a Changed entry.

ADR 0194's title says *"the phase line stays at v4"*. It is left as written. It was true when it was written, its end
point is v5's, and the record of what moved the line is here.

In the tracker:
- milestone 25 holds the v0.25.0 plan's tracks B, C and D;
- #1847 shuts with this PR.

The site's roadmap names v5 after this merges, through its fact pass and Scott's go for the push.

**No code changes.** This is a records decision. The check is that the seven places agree.

**This ADR is the thing to supersede** when the phase changes again, for ADR 0099's reason: a phase claim needs a
citable home with a number.
