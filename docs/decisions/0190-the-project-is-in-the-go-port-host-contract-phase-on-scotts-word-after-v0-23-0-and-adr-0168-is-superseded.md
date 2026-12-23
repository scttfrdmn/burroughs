# 0190 — The project is in the v4 phase, the Go port's host contract, on Scott's word after v0.23.0, and ADR 0168 is superseded

Date: 2026-12-19 · Status: **accepted**, 2026-12-19, on Scott's word in session: *"recommendation accepted"* ([recorded on #1777](https://github.com/scttfrdmn/burroughs/issues/1777#issuecomment-7882910349) by the actor it was given to).
- **What he answered:** the recommendation on #1777 as given in session. It was the issue's option (b), with two refinements that the record on #1777 states. The issue's options were:
  - (a), a compiler tier;
  - (b), the Go port's host contract;
  - (c), hardening;
  - (d), no new rung.

  Each option's cost was stated on the issue.
- **Amended before merge,** on Scott's word in session on 2026-12-20: *"add your two recommended amendments"* ([recorded on #1777](https://github.com/scttfrdmn/burroughs/issues/1777#issuecomment-7893188517)). They are the end point's second and third conditions for a reference requirement, recommended on reading this ADR's draft in #1801.
- **Provenance:** both words and their records are the actor's account of a session, so the commits resting on them are `Ratio-Class: carried`. *Durability is not independence.*

## Context

[ADR 0168](0168-the-project-is-in-the-component-model-phase-on-scotts-word-after-v0-20-0-discharged-v2s-closing-conditions-and-adr-0161-is-superseded.md) records that the project is in the v3 phase, component model and WASI 0.3. It says how it is to be replaced: *"This ADR is the thing to supersede when the phase changes again."* This is that record.

**v3 was the ladder's last rung, unlike v0 to v2 at their moves.** So this move is two decisions. The first is that the phase leaves v3. The second is what rung it moves to, which no earlier text had drawn. The v0.23.0 plan ([#1731](https://github.com/scttfrdmn/burroughs/issues/1731)) filed the second as its row N1, [#1777](https://github.com/scttfrdmn/burroughs/issues/1777), so that the ruling could be ready at the cut.

**v3's closing conditions were the v0.21.0 plan's** ([#1617](https://github.com/scttfrdmn/burroughs/issues/1617)), with Scott's end point *"Read and mapped"*. They were read as met against main twice:
- on #1687, at `v0.22.0` (comment 7787772555);
- on #1731, at ae0dcff8, after every row of the v0.23.0 plan landed (comment 7861746438).

The signed tag `v0.23.0` is on `2569a877`. Its block says that the successor rung's options are on #1777, and that *"Moving the phase line is Scott's."* That was true when the tag was cut.

## Decision

**The project is in the v4 phase, the Go port's host contract** (contract §10.6), and this ADR is where that is recorded.

**v4's end point is running programs, not a classification.** Each clause of contract §§2–8 ends in one of two states:
- **A reference host requirement**, when all three of these hold:
  - a Go program built by the fork ([ADR 0087](0087-the-threaded-p3-fork-charter-a-geoexperiment-over-an-async-base-whose-threaded-tier-has-no-independent-engine.md)) exercises it on a public path, and stock Go's output for that program is the oracle. C8's witness ([#1579](https://github.com/scttfrdmn/burroughs/issues/1579), [ADR 0167](0167-gos-wasm-goroutine-switch-parks-through-switch-under-goexperiment-burroughsswitch-keeps-the-unwind-for-a-redirected-gobuf-and-keeps-callersave-so-its-gc-needs-no-walk.md)) already has this shape;
  - **the witness shows that the clause was reached**, not only that the output matches;
  - **the other mechanisms a Go port could use instead are enumerated, and each is ruled out with its reason.**
- **A Burroughs extension:** it is recorded as one, with its reason. A clause the fork exercises, but that fails the third condition, is an extension, recorded with the fork's choice named.

**Why the second condition** (amended before merge, below). Stock Go's `wasip1` port is single-threaded, so matching output establishes that the answers are right, not that a §2 thread or a §4 ordering took place. A program that serialised every agent would match. That is the vacuity failure in [`controls.md`](../laws/controls.md#a-comparison-against-an-empty-set-succeeds-so-a-control-that-compares-needs-a-vacuity-check). [#1448](https://github.com/scttfrdmn/burroughs/issues/1448) is the precedent: the guest threads witness asserts the parallelism at a rendezvous.

**Why the third** (amended before merge, below). The fork binds Go's runtime seams to mechanisms it chose: `newosproc` to `thread.spawn`, the GC's stop-the-world to `Stop`, and `netpoll` to the async readiness built-ins. A clause it exercises may be the fork's choice rather than the port's need. Without the third condition, the classification would flatter Burroughs, because every clause it offers would read as required.

The engine changes only where such a program finds a missing mechanism. Stated this way, the rung's product is witnesses and engine repairs, as behaviour 1 requires. Decision docs and contract text are overhead on that product, not the product. Stock Go's output is also an oracle independent of this project, which ADR 0087 says the fork's threaded tier otherwise lacks.

**Why this rung, and in this order:**
- **It is the open question the thesis names.** Burroughs is language-directed for Go, and §10.6 is the one §10 item that asks what a Go port needs of a host. Its consumer, the fork, already exists.
- **It comes before a compiler tier, not instead of one.** A compiler tier (#1777's (a), contract §10.1) must carry every §§2–7 mechanism again: the safepoint poll, futex wait/notify, `Stop`, `switch` and the walk's map. Settling which of them a Go port requires first narrows what a compiler must carry. It also gives a compiler the end point that §1.1 leaves open, since §1.1 rules out peak parity with Cranelift or V8. That end point is the Go port's programs on the reference set. A compiler tier is the candidate for the rung after v4, and that rung is drawn on the ladder when it is ruled, not here.
- **The lane's remaining declines go on beside it,** as 0.x releases, each judged by its upstream oracle. That is #1777's (d) work, without (d)'s ladder that names no end point.

**What advanced the phase line is Scott's word, and only that.**
- **Not the `v0.23.0` tag.** Its block leaves the line to him.
- **Not the discharge of v3's conditions on its own.** The conditions were met at `v0.22.0`, and he held the line at v3 for one more release (#1731). With no rung after v3 drawn, the line had nowhere to move until he named one.

**What the phase being v4 does and does not mean:**
- **v4 has no closing conditions yet.** They need their own plan, scheduled on milestone 23 (`v4 Go port host contract`). That plan starts by reading §§2–8 clause by clause against main and the fork, and schedules a witness for each clause it calls a requirement. Each design gets a decision doc before its code, by behaviour 3. [#15](https://github.com/scttfrdmn/burroughs/issues/15), §10.6's own decision issue, is moved to milestone 23 as its first decision.
- **§10.6's resolution is contract text,** so it needs Scott's sign-off, clause by clause or as one amendment. This ADR resolves nothing in §10. It names the phase in which §10.6 is answered.
- **Anything proposed to Go upstream is outward-facing,** and stays Scott's.
- **The fork stays private.** Witnesses are built programs that run in this repository's lanes, as C8 does, and its remote is never named.
- **v4's artifacts are not all new.** The fork's charter (ADR 0087) and its witnesses on main were built ahead of the phase line, by decision doc. Since `v0.17.0`, a Go `net/http` service the fork builds for `GOOS=wasip3` runs under `burroughs serve`. Since `v0.20.0`, a Go program the fork builds parks its goroutines through `switch` across agents. Those are the first witnesses v4's plan reads.
- **"Do not reach ahead of the phase without a decision doc" now reads from v4.** Work on no rung, such as a compiler, still needs a decision doc first.
- **v3's carried limits stay named,** as filed issues and not as v3 work: the lane's remaining declines, by defect, and #1743, #1768, #1791, #1795 and #1797. None is on milestone 5.
- **No gate flips.** Every gate off by default stays off. Each flip is its own stamp-tier event (behaviour 4).
- **`v1.0.0` is untouched.** ADR 0004's 2026-12-03 amendment reserves it for Scott's separate word.

## Consequences

The record agrees with itself in five places, each changed in the PR that lands this ADR:
1. **`CLAUDE.md`'s phase ladder** gains v4's rung. Its *Current phase* reads v4 and cites this ADR, and its label list names `phase:v4`. The v3 paragraph it replaces is kept as the record of v3's phase, as v2's and v1's were kept.
2. **The README's status** names the phase as v4 and cites this ADR.
3. **ADR 0168 gains a *Superseded* section** pointing here. Its body and `Status:` are kept as written.
4. **`v0.23.0`'s CHANGELOG block gains a marker** after *"Moving the phase line is Scott's."* The sentence stays as written, and the tag's own copy is unchanged.
5. **`CHANGELOG.md`'s `[Unreleased]`** gains a Changed entry.

In the tracker:
- milestone 23 and the `phase:v4` label exist, and #15 is on the milestone;
- milestone 5 has no open issue, and it closes when this ADR merges, as milestone 4 did;
- #1777 shuts, and milestone 22 closes with it.

The site's roadmap names v4 after this merges, through its fact pass and Scott's go for the push.

**No code changes.** This is a records decision. The check is that the five places agree.

**This ADR is the thing to supersede** when the phase changes again, for ADR 0099's reason: a phase claim needs a citable home with a number.

## Superseded, 2026-12-22: the project is in the v5 phase, a compiler tier (ADR 0195)

**This record is superseded** by
[ADR 0195](0195-the-project-is-in-the-compiler-tier-phase-on-scotts-word-at-the-v0-25-0-plans-approval-go-assembly-is-pure-go-and-adr-0190-is-superseded.md),
as its own Consequences said a phase change would do. Scott moved the phase line from v4 to v5 in plan mode on
2026-12-22, at the approval of the v0.25.0 plan ([#1845](https://github.com/scttfrdmn/burroughs/issues/1845)), after
the `v0.24.0` cut. ADR 0194 had already drawn v5's rung.

The body above and its `Status:` are kept as written. It was true from 2026-12-19 to 2026-12-22, and the record shows
what was decided and on what premise. Three of its sentences were overtaken before this supersession:
- *"v4 has no closing conditions yet"*: the v0.24.0 plan ([#1804](https://github.com/scttfrdmn/burroughs/issues/1804))
  proposed them, and they were read as met at the cut.
- *"§10.6's resolution is contract text, so it needs Scott's sign-off"*: he signed it on
  [#15](https://github.com/scttfrdmn/burroughs/issues/15) on 2026-12-21.
- *"A compiler tier is the candidate for the rung after v4"*: ADR 0194 drew it.

v4's remainder runs beside v5 on milestone 23, as Scott's answer put it.
