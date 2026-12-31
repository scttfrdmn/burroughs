# 0209 — Y's gap is attributed by ablation: one measurement-only build per Burroughs change to wazevo, an arm with all three removed, the tier's own layout floor, and a pre-registered reading of #1931's second trigger

Date: 2026-12-30 · Status: **accepted**, as A1 of the v0.27.0 plan
([#1933](https://github.com/scttfrdmn/burroughs/issues/1933), row
[#1943](https://github.com/scttfrdmn/burroughs/issues/1943)). Scott approved that plan in plan mode on 2026-12-30,
with two answers: *"All four tracks"* and *"Issues under #1931"*. The plan's A1 reads: *"Each arm is a
measurement-only build that removes one Burroughs change."*
- **Provenance:** the approval was given in plan mode and has no comment to cite, so commits resting on it are
  `Ratio-Class: carried`.
- **What it does not touch:**
  - no contract text, no public symbol, no default, and no gate's default;
  - no threshold: ADR 0196's X and Y are unchanged, and this reading judges neither;
  - no stamped ADR is reversed.

  The ablation tags build arms for measurement only. Nothing ships with one, and no lane runs under one.

## Context

**Y's first reading** (#1904; janus, pueue `measured` group, task 424, at 47892689):
- the tier ÷ wazero geomean is 1.340 over Set P;
- three programs are above 1.50: nbody 1.798, mandelbrot 1.741 and spectralnorm 1.636;
- `empty` took 0.7354 s on the tier against wazero's 0.5525 s;
- the layout floor F, +0.21%, was read on the interpreter arm only, because the tier arm carries no pad.

**Both arms run wazevo's pipeline** (ADR 0202, route 5b). So the gap is in what Burroughs changed or added. Four
changes are candidates, read from the seams family (#1949):

| Change | Where | What it costs |
|---|---|---|
| NaN canonicalisation, amd64 only | `canonNaN`, `frontend/burroughs.go` | an `fcmp` and a `select` per float result |
| The poll | `insertPoll` | a countdown and a stop-request load at every function entry and loop header (ADR 0206) |
| The call-depth count | `enterCallDepth`, `leaveCallDepth` | a load, compare, store and restore per call |
| The runtime half | — | import calls through the interpreter's call path, memory rebinding after each exit, and the interpreter's WASI in place of wazero's |

**#1931's trigger 2** proposes owning the pipeline if *"attribution puts Y's gap in the pipeline"*. Before this ADR,
no reading could say whether it does.

## Options

1. **A profiler on janus.** Declined as the primary instrument. `perf` sees compiled code as anonymous addresses, so a
   symbol map would have to be emitted first, and a sample attributes time to an instruction, not to the change that
   put it there.
2. **Chosen: ablation.** One build per change, with that change removed and nothing else. The arm's delta from the
   tier arm is the change's cost, read by the protocol Y is read by.

## The arms

Every arm is a `burroughs` binary built from one commit by `scripts/xbench-pad.sh`, which already builds the tier arm.

| Arm | Build | What it removes |
|---|---|---|
| `tier` | `-tags burroughs_compiler` | nothing; Y's arm |
| `tier-pad` | the tier arm with xbench-pad's inert pad, written over `internal/interp` and `internal/compile` | nothing; the tier's own layout floor, F_tier |
| `tier-nonan` | `+burroughs_ablate_nan` | NaN canonicalisation: `canonicaliseNaN` is false on amd64 |
| `tier-nopoll` | `+burroughs_ablate_poll` | the poll: `insertPoll` emits nothing |
| `tier-nodepth` | `+burroughs_ablate_depth` | the call-depth count; the stack's 64 MiB ceiling still bounds a recursion |
| `tier-none` | all three ablation tags | all three |
| `wazero` | wazero v1.12.0, as in Y | — |

**Each arm's output is checked first.** Each ablation could change an answer:
- **NaN:** a program that observes a NaN's bits could print differently. Set P's programs print floats through
  `strconv`, which prints every NaN as `NaN`, so the check is expected to pass. If one fails, that program is
  reported, not timed.
- **The poll:** without it, a goroutine in compiled code yields to the host's collector only at an exit. A collection
  can then wait longer, but no answer changes. `burroughs run` makes no `Stop`.
- **The depth:** with the depth count ablated, the stack's ceiling is the bound, and Set P recurses nowhere near it.

**Each tag carries a witness, with a neuter.** The backend's listing of one compiled function shows the change gone,
and the neuter, a build without the tag, shows it present. So an arm cannot silently measure nothing.

**The runtime half is read, not ablated.** Removing it would remove the tier. Two reads stand in for it:
- **An exit count per program:** an unmeasured build under `burroughs_exitcount` prints, at exit, each exit code's
  count. It runs on `janus` under pueue's `build` group.
- **The `empty` row,** which is startup, on every arm.

## The protocol

ADR 0196's, unchanged:
- janus, pueue's `measured` group;
- interleaved rounds, with -rounds a multiple of the seven arms;
- benchstat, and provenance recorded: host, group, task, and concurrent tasks.

The task must post-date the merge of this ADR's implementation.

## The reading, pre-registered here before any figure

**Per program:**
- **A change's share of the gap:** `(t_tier − t_arm) / (t_tier − t_wazero)`.
  - A share whose benchstat delta is within the tier's layout floor, F_tier, is read as 0.
  - A program whose gap (`t_tier − t_wazero`) is itself within F_tier has no shares, and is reported as at parity.
- **The residual:** `t_none / t_wazero`. It is also corrected for startup, as `(t_none − Δ_empty) / t_wazero`, with
  `Δ_empty = t_none(empty) − t_wazero(empty)`.

**Trigger 2 is read as fired only if both hold:**
1. the startup-corrected residual's geomean exceeds 1.10, Y's own bar;
2. the exit count, priced at a per-exit cost measured beside it, accounts for less than half of that excess.

What is left is then in the pipeline or in a runtime-half cost the exit count does not see. #1931 proposes
superseding ADR 0202 on that reading. Otherwise trigger 2 is read as not fired, and the reading says which change
holds the gap.

The reading goes on A2 (#1944) and on #1931. A3 (#1945) repairs the largest share, if the repair is in reach.

## Consequences
- **A1's implementation:**
  - three ablation tags, each one file per seam, under `internal/compile`, each with its listing witness;
  - `xbench-pad.sh` builds the tier's pad arm and the four ablation arms;
  - the exit-count build.

  No lane runs under an ablation tag, and `make ci` builds each one, so none rots.
- **The owned pipeline's oracle and Go-directed families** (#1950, #1952) get their first cost readings.
