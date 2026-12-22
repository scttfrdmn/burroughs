# 0194 — The rung after v4 is v5, a compiler tier behind a gate with the interpreter as its oracle, on Scott's word, and the phase line stays at v4

Date: 2026-12-21 · Status: **accepted**, 2026-12-21, on Scott's word in session: *"proceed as recommended"* ([recorded on #1833](https://github.com/scttfrdmn/burroughs/issues/1833#issuecomment-7932540237) by the actor it was given to).
- **What he answered:** *"Do you approve the §10.6 table as worded, M-2 changed from MUST to SHOULD in the same PR, and a compiler tier behind a gate as the rung after v4?"* This ADR records the third part. The first two are contract text, recorded on #15, #1810 and #1809 and landed in #1830.
- **The recommendation he accepted** was #1833's option (a), with its end point as the issue words it. The options were:
  - (a), a compiler tier behind a gate, with the interpreter kept as its oracle;
  - (b), interpreter dispatch only;
  - (c), hardening;
  - (d), no new rung after v4.

  Each option's cost is stated on the issue.
- **Provenance:** the word and its record are the actor's account of a session, so the commits resting on them are `Ratio-Class: carried`. *Durability is not independence.*

## Context

[ADR 0190](0190-the-project-is-in-the-go-port-host-contract-phase-on-scotts-word-after-v0-23-0-and-adr-0168-is-superseded.md) drew v4 and named a compiler tier as *"the candidate for the rung after v4"*, to be drawn on the ladder when it is ruled. It gave the reason for the order: settling which §§2–7 mechanisms a Go port requires narrows what a compiler must carry, and gives a compiler the end point that §1.1 leaves open. §1.1 rules out *"Peak throughput parity with Cranelift/V8 optimizing tiers"* as a goal, so a compiler cannot be judged by parity.

v4's census ([ADR 0191](0191-the-census-of-contract-2-8-classes-each-clause-for-two-wasip3-profiles-in-a-registry-whose-control-reads-the-contract-and-the-witnesses.md)) now has every row classed, and §10.6 is resolved. Its registry names the fork-built Go programs that witness each requirement on both `wasip3` profiles, each judged by stock Go's output. Those programs are the reference set ADR 0190 named. N1 of the v0.24.0 plan ([#1804](https://github.com/scttfrdmn/burroughs/issues/1804)) put the rung to Scott before the cut, as [#1833](https://github.com/scttfrdmn/burroughs/issues/1833).

Contract §10.1, value representation and dispatch, is still open: *"switch dispatch vs closure-compilation vs generated code; in-place interpretation (Wizard-style) vs internal rewrite."* [ADR 0002](0002-interpreter-strategy.md) chose the interpreter for v0.

## Decision

**The rung after v4 is v5: a compiler tier, behind a gate, with the interpreter kept as its oracle.** Its end point is #1833's, unamended:

1. **Every suite and lane is green on the tier,** with the same triage maps as the interpreter, and no row's answer differs between the two tiers.
2. **Every requirement witness of the census passes on the tier,** on both `wasip3` profiles, with stock Go's output and its reached-assertion.
3. **The reference set's programs run faster under the tier than under the interpreter.** That is measured with benchstat on `janus.local`, through pueue's `measured` group. **The threshold is pre-registered in the tier's first decision doc, before its first measurement.** No figure is named here, for behaviour 4's reason: a forecast cannot be pre-registered inside the slice that creates the numbers.
4. **The tier's flip to default-on is its own stamp-tier event,** as every gate's is.

**What this decides, and what it does not:**
- **It draws the rung. It does not move the phase line.** The phase is v4 until Scott moves it. v4's closing conditions are read against main at the v0.24.0 cut, on #1804, and moving the line after that is his word, as it was at every earlier move.
- **It does not answer §10.1.** The tier's form, closure compilation against generated code, is its first decision doc, made once v5 is the phase. Generated machine code in pure Go is a different engine from closure compilation, so v5's cost cannot be stated until that choice is made. If generated code proves too costly in pure Go, closure compilation is a tier in its own right, and the end point above judges either.
- **No v5 work starts while the phase is v4,** except by a decision doc that approves reaching ahead, as CLAUDE.md requires.
- **No gate flips.** The tier's gate does not exist yet.
- **`v1.0.0` is untouched.** ADR 0004's 2026-12-03 amendment reserves it for Scott's separate word.

**Why (a) and not the others** (each argued on #1833):
- **(b), interpreter dispatch only,** is cheaper, but it answers §10.1 only for the engine that exists, and it leaves the tier's question deferred rather than answered. ADR 0190's candidate was a compiler tier.
- **(c), hardening,** edits a §1 non-goal, which is contract text, and no upstream suite judges its conditions.
- **(d), no new rung,** names no end point. The lane's remaining declines go on beside v4 and v5 as 0.x releases in any case.

## Consequences

The record agrees with itself in four places, each changed in the PR that lands this ADR:
1. **`CLAUDE.md`'s phase ladder** gains v5's rung, citing this ADR. The v4 paragraph's sentence naming a compiler tier as the candidate now names it as the drawn rung. *Current phase* still reads v4.
2. **The README's** *"no rung on the published ladder adds one"* is false once the rung is drawn. It now says that v5, the rung after v4, is a compiler tier behind a gate.
3. **The label list in `CLAUDE.md`** names `phase:v5`.
4. **`CHANGELOG.md`'s `[Unreleased]`** gains a Changed entry. The phase-move entry's *"is not drawn on the ladder until it is ruled"* is marked as the state at the move.

In the tracker:
- milestone `v5 compiler tier` and the `phase:v5` label exist, with no issue on the milestone until the phase line moves;
- #1833 is shut by the PR that lands this ADR.
