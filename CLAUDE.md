# CLAUDE.md — Burroughs

You are taking over **Burroughs** (burroughs.run): a WebAssembly runtime in pure Go,
language-directed for Go itself. The B5000 favored ALGOL; Burroughs favors Go. This scaffold
was set up by chat-Claude with Scott; you are the implementation agent.

[`docs/burroughs-contract-v0.1.md`](docs/burroughs-contract-v0.1.md) is **normative** — read it
before writing any code. You MUST NOT edit its normative text (§§0–9) without Scott's explicit
sign-off; §10 open questions are resolved *by decision doc*, never silently in code. Posture:
**correctness-neutral, performance-partisan** (§0) — the upstream spec suite is the neutrality
guarantee, and partisanship lives in API surface and optimization priorities only.

**This file is a brief and a pointer page.** Five behaviours below change what you do; the rest
of the corpus lives in `docs/laws/` and is read when its subject is in play. **No measured
figure lives here** — any sentence asserting a measured quantity is generated or deleted
(Scott's rider, [ADR 0029](docs/decisions/0029-the-public-boundary-run-on-a-validated-path-decline-as-a-third-outcome-and-a-value-that-converts.md)).
Ask the instrument: `go test ./internal/spec/ -run TestPhase1Files -v` prints the board,
`make ratio RATIO=<rev>` the engine/instrument lines.

## Phase ladder

- **v0 — interpreter.** Decoder → internal form
  ([0002](docs/decisions/0002-interpreter-strategy.md)) → validator → interpreter, Wasm MVP core
  suite green with **every 3.0-feature gate present and its default a recorded decision** — off by
  behaviour 4 below unless its own flip event, with its own stamp, says otherwise. No compiler.
  This read *"gates present and off"* until #464/#466, when reconciling v0's closure conditions
  found that clause falsified by two flips Scott had himself stamped (SIMD, ADR 0025; relaxed SIMD,
  ADR 0028). **A closure condition must not retroactively unmake a stamped decision**, which is the
  foreclosing-words shape one level up: a sentence written before a flip, left standing after it,
  telling the next reader the tree is in a state it is not. (Ruling: Scott, on the #465 review.)
- **v1 — threads + safepoints.** Contract §§2–5: OS-thread spawn, futex wait/notify,
  engine-native epochs/STW, the §4 boundary memory model with its litmus battery.
- **v2 — stack switching.** Contract §7: growable continuations, morestack analog.
- **v3 — component model + WASI 0.3.** Contract §6.
- **v4 — the Go port's host contract.** Contract §10.6: each clause of §§2–8 is either a reference host
  requirement or a Burroughs extension recorded with its reason. A clause is a requirement when a Go program the fork
  builds exercises it on a public path, with stock Go's output as its oracle, the witness shows the clause was
  reached, and every other mechanism a Go port could use instead is ruled out with its reason
  ([0190](docs/decisions/0190-the-project-is-in-the-go-port-host-contract-phase-on-scotts-word-after-v0-23-0-and-adr-0168-is-superseded.md)).
- **v5 — a compiler tier.** Contract §10.1, behind a gate, with the interpreter kept as its oracle. Its end point:
  every suite and lane green on the tier with no answer differing between tiers, every census requirement witness
  passing on it on both `wasip3` profiles, and the reference set's programs faster under it than under the
  interpreter, by a benchstat threshold pre-registered in its first decision doc
  ([0194](docs/decisions/0194-the-rung-after-v4-is-v5-a-compiler-tier-behind-a-gate-with-the-interpreter-as-its-oracle-and-the-phase-line-stays-at-v4.md)).

Current phase: **v5**, by Scott's word in plan mode on 2026-12-22, approving the v0.25.0 plan
([#1845](https://github.com/scttfrdmn/burroughs/issues/1845), milestone 26) after the `v0.24.0` cut
([0195](docs/decisions/0195-the-project-is-in-the-compiler-tier-phase-on-scotts-word-at-the-v0-25-0-plans-approval-go-assembly-is-pure-go-and-adr-0190-is-superseded.md),
superseding 0190). Asked whether the line should move at approval with v4's remainder beside it, he answered *"Move to
v5 at approval"*. **v5's end point is 0194's:**
- every suite and lane green on the tier, with no answer differing from the interpreter's;
- every census requirement witness passing on it;
- the reference set faster under it than under the interpreter, by a threshold pre-registered in its first decision
  doc;
- its flip its own stamp-tier event.

**Scott's bar is registered beside the speedup, not instead of it:** parity, single-threaded, with wazero's compiler,
with wasmtime as context. That is consistent with §1's first non-goal, which stands. **v5's first plan is the v0.25.0
plan**, and its v5 rows are on milestone 25 (`v5 compiler tier`):
- B1, the method's decision doc, which pre-registers both thresholds
  ([#1848](https://github.com/scttfrdmn/burroughs/issues/1848));
- B2, a cross-engine harness;
- B3, the baselines;
- B4, §10.1's form by decision doc, its contract text on Scott's sign-off;
- B5, `gate:compiler`, off, with a differential lane.

Its other tracks measure threads for throughput for the first time (C), and recon a browser host for the fork's
threaded port (D). That host is *"Separate host, outside Burroughs"*, by Scott's answer, so §1's second non-goal
stands, and nothing in the engine module runs in a browser. **v4's remainder runs beside v5** on milestone 23, and
#1831 is what is left of it. The open-queue sweep (#1844), #1498 and the declines #1668, #1663 and #1763 are shut, and
what #1763 left refused is filed as #1869 with its triggers. This sentence listed all six as running until they were
shut. **Go assembly counts as pure Go**
(Conventions, below). No rung is drawn after v5. No gate flipped with the move. Do not reach ahead of the phase without
a decision doc approving it. The ladder is a sequence of *artifacts*, not of instruments: the harness, the controls,
and the generated tables are how those artifacts are known to be right; they are never the deliverable.

v4 was the phase from 2026-12-19 to 2026-12-22, by Scott's word in session on 2026-12-19, ruling on
[#1777](https://github.com/scttfrdmn/burroughs/issues/1777) after the `v0.23.0` cut
([0190](docs/decisions/0190-the-project-is-in-the-go-port-host-contract-phase-on-scotts-word-after-v0-23-0-and-adr-0168-is-superseded.md),
superseding 0168). The paragraph below is v4's record as it stood at the move. v3 was the ladder's last rung, so the ruling drew v4's as well. **v4's end point is running programs,
not a classification.** A clause of §§2–8 is a reference requirement only when a Go program the fork builds
([0087](docs/decisions/0087-the-threaded-p3-fork-charter-a-geoexperiment-over-an-async-base-whose-threaded-tier-has-no-independent-engine.md))
exercises it on a public path, judged by stock Go's output, **and** two more conditions hold, both amended in before
the ADR merged, on Scott's word of 2026-12-20. **The witness shows the clause was reached**, because stock Go's `wasip1`
port is single-threaded, so matching output alone cannot tell a §2 thread from a serialised one. **Every other
mechanism a Go port could use instead is enumerated and ruled out**, because the fork's bindings are its own choices,
and without this the classification flatters Burroughs. Otherwise the clause is recorded as a Burroughs extension,
with its reason and, where the fork exercises it, the fork's choice named. The engine changes only where such a
program finds a missing mechanism. **v4's closing conditions are proposed on the v0.24.0 plan**
([#1804](https://github.com/scttfrdmn/burroughs/issues/1804), milestone 24, approved by Scott in plan mode on
2026-12-20), with its work rows on milestone 23 (`v4 Go port host contract`). Its census reads §§2–8 clause by clause
against main and the fork
([0191](docs/decisions/0191-the-census-of-contract-2-8-classes-each-clause-for-two-wasip3-profiles-in-a-registry-whose-control-reads-the-contract-and-the-witnesses.md)),
and every row is classed. **§10.6 is resolved** by Scott's stamp on
[#15](https://github.com/scttfrdmn/burroughs/issues/15) of 2026-12-21: the census table under §10.6, which a control
holds equal to the registry. The same stamp amended §8 M-2's MUST to a SHOULD with its trigger
([#1809](https://github.com/scttfrdmn/burroughs/issues/1809)). Anything proposed to Go upstream is Scott's. This
sentence said *v4 has no closing conditions yet* until #1804, and *§10.6's resolution needs Scott's sign-off* until his
stamp. The fork stays private: its witnesses are built programs in this repository's lanes, and its remote is never named. **The
rung after v4 is v5, a compiler tier (§10.1)**, drawn by Scott's word on
[#1833](https://github.com/scttfrdmn/burroughs/issues/1833) of 2026-12-21 (0194). The phase line stays at v4 until he
moves it, and §10.1's form is v5's first decision doc. This sentence named a compiler tier *the candidate for the rung
after v4, drawn on the ladder when it is ruled* until that ruling. The lane's remaining
declines go on beside v4 as 0.x releases. Milestone 5 is closed. No gate flipped with the move.
Scott moved the line on 2026-12-22, at the v0.25.0 plan's approval (0195).

v3 was the phase from 2026-12-11 to 2026-12-19, by Scott's word in session on 2026-12-11. The signed `v0.20.0` tag
discharged every closing condition of v2's plan ([#1570](https://github.com/scttfrdmn/burroughs/issues/1570)), and his
ruling on [#1598](https://github.com/scttfrdmn/burroughs/issues/1598) counts §7 S-3 as held by the engine-maintained map
([0168](docs/decisions/0168-the-project-is-in-the-component-model-phase-on-scotts-word-after-v0-20-0-discharged-v2s-closing-conditions-and-adr-0161-is-superseded.md),
superseding 0161). The paragraph below is v3's record as it stood at the move. **v3's artifacts already exist**, built
ahead of the phase line by decision doc (below).
**v3's closing conditions are proposed on the v0.21.0 plan** ([#1617](https://github.com/scttfrdmn/burroughs/issues/1617),
milestone 20, approved by Scott in plan mode on 2026-12-12). His answer on its end point was *"Read and mapped"*: each §6
clause is witnessed on a public path or recorded vacuous with its reason. The upstream component-model suite and
wasi-testsuite's wasip3 tests run on lanes, with every non-pass mapped to a named refusal or a filed defect and zero
wrong answers in the default-on gates. §10.2 is resolved. Its work rows are on milestone 5 (`v3 component model + WASI
0.3`). Both lanes are on main, read and mapped. The first was wasi-testsuite's (W1, [#1602](https://github.com/scttfrdmn/burroughs/issues/1602),
[0169](docs/decisions/0169-the-wasi-testsuite-wasip3-lane-drives-the-burroughs-cli-as-upstreams-adapters-drive-a-runtime-and-every-non-pass-is-a-named-refusal-or-a-filed-defect.md)).
The component-model suite's was read by directory, C2 to C8 (ADRs 0172 and 0175). **`v0.21.0` is the release that
carries that plan's every row.** Its lanes' mapped fails were wrong answers in default-on gates, and the v0.22.0 plan
([#1687](https://github.com/scttfrdmn/burroughs/issues/1687), milestone 21, approved by Scott in plan mode on
2026-12-14) repaired them. **`v0.22.0` is the release that carries that plan's every row.** Since it, neither lane
has a `fail` or a `flaky` row, and v3's five closing conditions are read as met against main on #1687. Scott held
the line at v3 for one more release, and the v0.23.0 plan ([#1731](https://github.com/scttfrdmn/burroughs/issues/1731),
milestone 22, approved by Scott in plan mode on 2026-12-17) repaired six async divergences found off the lanes' rows
and built the five largest declines. **`v0.23.0` is the release that carries that plan's every row.** v3's conditions
are read as met again on #1731, and the rung after v3 is [#1777](https://github.com/scttfrdmn/burroughs/issues/1777),
in Scott's queue. Moving the phase line is Scott's. No gate flips in any of the three releases.
This sentence said *no such plan exists yet* until #1617, *the first lane is wasi-testsuite's* until the release
that read both, *the zero-wrong-answers condition is open* until the release that repaired them, and *no gate flips
in either release* until a third release joined them. v2's carried limits are filed issues with their triggers:
#1559 and #1563 for the walk, and #1592 for the component path's refusal of `FeatureStackSwitching`. Milestone 4 is
closed. No gate flipped with the move. Scott moved the line on 2026-12-19, to a rung his ruling on #1777 drew (0190).

v2 was the phase from 2026-12-04 to 2026-12-11, by Scott's word in session on 2026-12-04, after the signed `v0.18.0`
tag discharged every closing condition of v1's plan ([#1480](https://github.com/scttfrdmn/burroughs/issues/1480)) and
milestone 3 closed at 33 issues ([0161](docs/decisions/0161-the-project-is-in-the-stack-switching-phase-on-scotts-word-after-v0-18-0-discharged-v1s-closing-conditions-and-adr-0099-is-superseded.md),
superseding 0099). The paragraph below is v2's record as it stood at the move. **v2's continuations run, behind an internal gate:** contract §7's engine half is
the v0.19.0 plan ([#1517](https://github.com/scttfrdmn/burroughs/issues/1517), milestone 18, approved by Scott in
session on 2026-12-05), with a decision doc before each design's code; §7 work it does not schedule stays on
milestone 4 (`v2 stack switching`). Its first rows were harness — the stack-switching proposal's pin and lane (#1518)
and a Wasm-to-Wasm call benchmark (#1519). The first artifact was D1
([#1525](https://github.com/scttfrdmn/burroughs/issues/1525),
[0163](docs/decisions/0163-stack-switching-decodes-validates-and-reads-as-text-behind-an-internal-gate-and-the-interpreter-declines-its-seven-instructions-by-name-until-e1.md)):
the proposal decodes, validates and reads as text behind `gate:stack-switching`, off by default and internal only.
Since E1 ([#1526](https://github.com/scttfrdmn/burroughs/issues/1526),
[0164](docs/decisions/0164-a-continuation-is-a-fiber-on-the-heap-that-one-swap-installs-and-one-shot-is-a-generation-compare-and-swap.md)),
the interpreter runs `cont.new`, `resume` and `suspend` on the frame stack, and since E2
([#1527](https://github.com/scttfrdmn/burroughs/issues/1527)) `cont.bind`, `resume_throw` and `resume_throw_ref`.
Since E3 ([#1528](https://github.com/scttfrdmn/burroughs/issues/1528)) it runs `switch`, the last of the seven, and the
proposal's own suite is green on its lane: the gate's acceptance condition, not its flip, which stays out of v0.19.0.
Since W2 ([#14](https://github.com/scttfrdmn/burroughs/issues/14),
[0165](docs/decisions/0165-a-continuation-walk-is-engine-maintained-the-record-stack-is-the-map-a-weak-registry-enumerates-the-suspended-and-the-guest-keeps-its-own-pointer-maps.md))
a walk at a §3 stop presents every running stack and every suspended continuation's, internally, and §10.5 is resolved
in the contract's text. **`v0.19.0` is the release that carries the plan's every row.** §7 work past it, a consumer's
reach and the fork's half, is the v0.20.0 plan ([#1570](https://github.com/scttfrdmn/burroughs/issues/1570),
milestone 19, approved by Scott in plan mode on 2026-12-10), with its work rows on milestone 4. Since A2
([#1572](https://github.com/scttfrdmn/burroughs/issues/1572),
[0166](docs/decisions/0166-stack-switching-is-reachable-on-the-wasip1-path-through-one-named-capability-that-opens-gc-and-exception-handling-with-it-and-the-component-path-refuses-it-by-name.md))
the gate is not internal only: a `wasip1` guest reaches it by naming `FeatureStackSwitching`, which opens GC and
exception handling with it, and the component path refuses that capability by name. Since C8
([#1579](https://github.com/scttfrdmn/burroughs/issues/1579),
[0167](docs/decisions/0167-gos-wasm-goroutine-switch-parks-through-switch-under-goexperiment-burroughsswitch-keeps-the-unwind-for-a-redirected-gobuf-and-keeps-callersave-so-its-gc-needs-no-walk.md))
a Go program the fork builds under `burroughsswitch` parks its goroutines through `switch` across agents on that path,
with stock Go's output. **`v0.20.0` is the release that carries that plan's every row.** No gate flips in it. v2's
closing conditions are read against main on #1570, and the phase line moves on Scott's word. He moved it on
2026-12-11 (0168).
This sentence said *no continuation runs yet* until the slice that ran one, *no v2 artifact has landed yet* before
that, *it declines `switch` by name* until E3, and *no such plan exists yet* until #1570.

v1 was the phase from the signed `v0.4.0` tag of 2026-08-28 — *"v0's closure set is complete"*, all twelve
conditions discharged (#464, #499), the `v0 interpreter` milestone closed at 99 issues — to 2026-12-04. The
paragraphs below are v1's record, kept because they are where its lessons were paid for.

**v3's artifacts ran ahead of the phase line, by decision doc, while the phase was v1.**
[0086](docs/decisions/0086-the-async-canonical-abi-behind-gate-async-opens-phase-3.md) opened phase 3's work behind a
gate, and [0099](docs/decisions/0099-the-project-is-in-the-threads-phase-recorded-outside-the-agent-brief-because-a-phase-claim-needs-a-citable-home.md)
recorded the phase as v1 until 0161 superseded it. Since `v0.14.0` a component is served WASI 0.3, and since
`v0.17.0` `burroughs serve` runs a Go `net/http` service with concurrent requests. Neither moved the phase line,
which is Scott's to move. v3's work stayed ahead of the phase line through v2, by decision doc, until 0168 moved the
line to it. This sentence read *"v3's work is still ahead of the phase line, now v2"* until that move.

**v1's artifacts have started, and this paragraph said they had not for as long as that was false.** It
read *"the §§2–5 boundary work … has not started"* — true when written, and left standing across the
work that falsified it, which is the foreclosing-words shape the ladder above names one level up: a
sentence telling the next reader the tree is in a state it is not. What is on main: `thread.spawn`
([0068](docs/decisions/0068-spawn-drops-0056s-walk-and-refuses-the-two-cases-a-per-instance-world-cannot-express-because-a-thread-belongs-to-exactly-one-stop.md)),
futex wait/notify (§2, [#543](https://github.com/scttfrdmn/burroughs/issues/543)), the safepoint poll
and the caller count SP-2's predicate needed
([0059](docs/decisions/0059-the-safepoint-poll-is-guarded-at-the-pc-assignment-because-a-back-edge-is-a-runtime-comparison-and-straight-line-code-pays-nothing.md),
[0067](docs/decisions/0067-a-caller-count-joins-the-blocked-mark-because-sp-2s-predicate-is-about-callers-and-a-thread-is-not-one.md)),
host functions with `Instance.Close`
([0069](docs/decisions/0069-a-host-function-is-a-caller-and-a-value-slice-a-host-call-marks-its-thread-blocked-and-shutdown-is-its-own-terminal-method.md)),
§4's data-race repairs (0053–0066), and T-5's exit/join/detach — `Instance.Join`, `Instance.Fault`, and a
`Close` that ends every thread and waits
([#12](https://github.com/scttfrdmn/burroughs/issues/12),
[0071](docs/decisions/0071-t-5-is-live-only-membership-a-bounded-status-record-a-fault-in-two-channels-and-a-sentinel-panic-for-the-terminal-unwind.md)),
which this list called *"what is not"* until the slice that landed it, and the abandoned image's lost write
— an unshared memory grown while a sibling agent holds an older image, which this list called part of *"§4's
litmus battery"* until answering it needed no §4 clause at all
([#586](https://github.com/scttfrdmn/burroughs/issues/586),
[0073](docs/decisions/0073-grow-refuses-to-relocate-when-a-sibling-agent-could-hold-the-old-image-and-the-boundary-accessors-take-the-growth-lock.md)).
and SP-1's arrival protocol replaced by the predicate the marks already express, which this list called
*"the arrival-protocol repair `Stop` needs before the flip"* until the slice that landed it
([#656](https://github.com/scttfrdmn/burroughs/issues/656),
[0074](docs/decisions/0074-stop-waits-on-sp-1s-own-predicate-over-the-caller-marks-because-an-arrival-is-a-caller-and-the-protocol-named-neither-end-of-it.md)).
§4's litmus battery past what spawn needed
([#10](https://github.com/scttfrdmn/burroughs/issues/10)) was the last entry this list called *"what is
not"*: the flip's last outstanding half, then *"outstanding and no longer scheduled"* by Scott's #670 ruling.
It was rescheduled and completed in [#1114](https://github.com/scttfrdmn/burroughs/pull/1114), as the paragraph
below records. This paragraph went on saying it was outstanding after that, which is the shape it names. So the
list's *"what is not"* holds none of the flip's condition, and what v1 lacked last was its public surface, below,
which `v0.18.0` landed.
§8 M-1's address-space reservation is on main too
([#672](https://github.com/scttfrdmn/burroughs/issues/672),
[0076](docs/decisions/0076-a-memory-reserves-address-space-through-an-anonymous-mapping-and-the-go-allocator-becomes-the-fallback-rather-than-the-mechanism.md)).
It is not a §§2–5 artifact, and Scott named it, when he unscheduled the battery, *"the dissolving move at
platform level"*. `v0.4.0`'s release note — *"it is not v1 …
v0 closing means v0's conditions are discharged, not that the next phase has begun"* — was likewise
true about the artifacts when written and is overtaken rather than wrong. What advanced the phase line
was neither: v0's conditions are discharged and its milestone is closed, so *no* value naming v0 is
true. (Ruling: Scott, on the #534 review — dissolve #527 rather than adjudicate it, since both of its
readings turn on which phase is current.)

**`gate:threads` is flipped, default-on since `v0.10.0`**
([0106](docs/decisions/0106-gate-threads-defaults-on-with-burroughs-threads-0-as-the-rollback-because-the-4-battery-has-no-hole-and-the-off-state-stays-witnessed.md),
accepted 2026-10-25 on Scott's *"I do not object"*, recorded on
[#10](https://github.com/scttfrdmn/burroughs/issues/10)). This paragraph read *"`gate:threads` is not
flipped, and its condition is stated rather than parked"* for a day after the flip, and the one below it
said the battery was unscheduled. That was the foreclosing-words shape the ladder above names, at this
page's own head. The chair's fourth ruling of 2026-10-26 found it. **Scott's condition was met in both halves,
each by a recorded event:**
- #586 was resolved by
  [0073](docs/decisions/0073-grow-refuses-to-relocate-when-a-sibling-agent-could-hold-the-old-image-and-the-boundary-accessors-take-the-growth-lock.md);
- the battery he unscheduled on the #670 review was rescheduled with the end point below, and completed in
  [#1114](https://github.com/scttfrdmn/burroughs/pull/1114).

The flip was its own stamp-tier event (behaviour 4). It opened the threads grammar, not threads: at the flip,
no public path could start a second agent over a shared memory
([#1121](https://github.com/scttfrdmn/burroughs/pull/1121)'s witnesses, one per entry point).
**Guest-started threads followed in `v0.12.0`**
([#1122](https://github.com/scttfrdmn/burroughs/issues/1122)): a WASI preview-1 module that imports
`"burroughs" "spawn"` and exports `mstart` starts agents on OS threads over its shared memory, through
`WASIP1Config.Run` and `burroughs run`. Since [#1448](https://github.com/scttfrdmn/burroughs/issues/1448), its
end-to-end witness asserts that parallelism at a rendezvous. This paragraph called them *"the next milestone's
work"* for five releases after they landed.

**v1's public surface for hosts landed in `v0.18.0`, and with it every closing condition of v0.18.0's plan
([#1480](https://github.com/scttfrdmn/burroughs/issues/1480)) is discharged.** This list read *"what v1 still lacks"*
until the release that landed both of its entries:
- §2's thread surface, with the host-side join T-5.2 requires, is public for threads a guest starts.
  `WASIP1Config.Start`'s handle joins, fault-checks, stops, resumes and closes them, and the core `Instance` has the
  same lifecycle ([#657](https://github.com/scttfrdmn/burroughs/issues/657), ADRs 0150 and 0152). Scott's ruling
  declined embedder host functions ([#804](https://github.com/scttfrdmn/burroughs/issues/804)) and a host-started
  spawn, so B-MM-4, H-1 and H-2 stay vacuous for an embedder;
- §8 M-1 holds on Windows, through `VirtualAlloc`/`MEM_RESERVE`
  ([#674](https://github.com/scttfrdmn/burroughs/issues/674), ADR 0153).

**Scott moved the phase line to v2 on 2026-12-04, after the cut** (ADR 0161). This line read *"The phase line
stays at v1 until Scott moves it"* from the release PR until his word. Discharged conditions are what the move
rested on, not the move.

## Where the work is tracked

**GitHub is the tracker.** The repo's markdown footprint is frozen at standard repo files;
project state lives in issues, milestones, and PRs. Milestones are the phase ladder (`v0
interpreter`, one `v0.x` per proposal gate, then `v1`, `v2`, `v3`, `v4`, `v5`), and **an issue attaches to one
when it is scheduled, not when it is filed** — a milestone is a commitment to do the work in a
phase, so requiring it at filing time prices filing at the cost of scheduling and the unscheduled
backlog becomes 32 standing violations of a rule nothing was gaining from (#324, retired by Scott).
An unmilestoned issue is a filed issue, which is the state most of them should be in. Labels stay
small: `phase:v0`…`phase:v5`, `gate:<proposal>`, `type:decision`, `type:grave`,
`type:harness`, `type:contract`, and **`decision-needed:scott`** — that last one, assigned to
Scott, *is* the decisions-needed queue, now queryable. **Queryable by the issues API, and never by
`gh issue list --label`**, which answers from a search index that lags the label mutation: a queue you
have just drained reads as full, in a report to the principal whose queue it is. Recipe, and the
two ways the API arm still under-reports: [reading the tracker's
state](docs/laws/operations.md#reading-the-trackers-state-the-queue-comes-from-the-issues-api-never-from-a-cached-listing).
**The decisions queue is reported again.** It was parked from Scott's #562 review, and he ended the parking
in session on 2026-10-28: *"no objection to all five, go ahead on the repo"* (relayed in the chair's addendum
of that day; [#1143](https://github.com/scttfrdmn/burroughs/issues/1143)). The paragraph that stood here
recorded the parking and its end point, which moved three times. Its lesson outlives it: *a parked subject
cannot be another subject's end point.* Graves are closed issues labeled
`type:grave`, lesson in the closing comment, with a comment at the fix site citing the number.

Do not reintroduce `PROGRESS.md`, `docs/reports/`, or any status file.

## The brief

Five behaviours, chosen because each one changes what a PR *does* before any lesson is recalled.
Their bodies — specimens, minting records, the token each was granted on — are in `docs/laws/`.

1. **The phase's product is the work; instruments are overhead on it.**
   ([body](docs/laws/product-and-overhead.md#the-phases-product-is-the-work-instruments-are-overhead-on-it))
   v0's product is a **running interpreter**. A control, a census, a board bound, a changelog
   gate, a citation sweep: each is overhead that must be *charged to* a piece of product work,
   accounted per PR.
   - **Every PR states its `unsupported` delta, and a zero is a confession** — stated in that
     word, naming the product work it is overhead *for*. The column moves only when what the
     harness *can ask* changes, so where a PR cannot change that, the zero is **structural**, is
     said to be structural, and the reward figure that does have a subject is named instead.
   - **The instrument-only counter is retired; the ratio outlives it.** Two consecutive
     instrument-only PRs was a stop condition until the #647 review retired it: *"the
     instrument/product counter is retired. Keep quoting the ratio; gate nothing on it."* What the
     counter was built for was a tree at 0 fail, where the gradient inverts toward instruments and
     nothing priced the drift; what retires it is that the ratio prices the same drift every PR
     with no threshold to argue over. A PR may still *name* its class where the class is
     interesting, and **nothing is gated on the count** — no stop condition, no principal's
     discharge to seek, and no self-classification hazard, because a figure nothing acts on cannot
     be gamed. *The actor never chooses the instrument that judges the actor* stands for every
     **live** instrument, which is why the comparator survived and only the gate went.
   - **Instrument-to-engine ratio is quoted, not felt** — every PR, from `make ratio RATIO=<rev>`
     (`scripts/ratio.sh`), uniform comparator (engine = code in the module path; instrument =
     tests, generators, harness), **never compared to a threshold**, and with its provenance
     split: a `Ratio-Class: carried` or `Ratio-Class: ordered <citation>` trailer per commit,
     absence counted `unattributed`.

2. **The PR *is* the report.** Work happens in PRs, even self-merged ones, and the description
   carries exactly these sections: **Board** (suite counts, build status, plus the two figures
   above) · **Landed** · **Decisions taken** · **Decisions needed from Scott** · **Graves** ·
   **Done since last review** · **Next**. Two principals review: **Scott** (owner, all decisions)
   and **chat-Claude** (contract author, architecture review), who is reached through Scott. Keep it
   terse and factual, written for a reader who wasn't in the session, and a PR that would change the
   contract says so in **Decisions needed** and labels the issue `type:contract`. **Decide and
   proceed** — the #647 review narrowed what reaches Scott to three subjects, and everything else is
   decided in the slice and reported as taken: *"Report decisions taken, not rulings requested.
   Escalate only for: contract (§) text, public API surface, reversing a stamped ADR."* This replaces
   *"anything Scott must decide is flagged, never decided for him"*, which was true while the
   escalation set was open and is now false as written: outside those three, a flagged question is
   **work not done**, and the load-bearing section became **Decisions taken**. The three are what
   they are because each is a thing the actor cannot unwind alone — normative text, an embedder's
   dependency, and another principal's stamp. **A Landed section is a changelog
   entry wearing a different hat** — update `CHANGELOG.md`'s `[Unreleased]` in the same PR.
   **Done since last review** is Scott's, ordered on the #387 review after he asked three times for
   the disposition of work that was already on main: *"I asked three times for something that was
   already on main, which is my time and yours spent on a lookup you'd already done."* It names the
   work landed between his last review and this report — every issue closed and every named ask
   discharged, one line each — because **a report that only looks forward makes the reader do the
   lookup**, and *Next* cannot answer a question about the past.

3. **Decision-before-code.** ([body](docs/laws/decisions-and-thesis.md#decision-before-code))
   Design choices get `docs/decisions/NNNN-*.md` — context, options, choice, consequences —
   *before* implementation. Deliberation lives in the issue (`type:decision`); the ADR is the
   tombstone, an accepted record only. A decision doc is not product work either, so **one ADR
   earns one implementation**, and an ADR whose implementation has not started is a reason to
   write code rather than another ADR. **An ADR's `Status:` is a citation to an approval**
   ([body](docs/laws/decisions-and-thesis.md#a-status-field-is-a-citation-to-an-approval-and-approvals-are-artifacts-with-provenance)):
   held open until a stamp exists to point at, because a forged provenance about the project's
   own governance is worse than a wrong option.

4. **Nothing defaults on without its own suite green.** ([body](docs/laws/gates.md#gates))
   Proposals land behind build tags / config gates; acceptance is the proposal's own suite green
   (contract §9). **A flip is never in the mechanism's PR — it is its own stamp-tier event.**
   Mechanism is product and self-merges on a bound green; a flip is governance and holds for a
   principal's stamp, with its forecast **pre-registered** and its rollback stated, because you
   cannot pre-register a forecast inside the PR that creates the numbers.

5. **Wait on the verdict, never on a timer — and wait in the background.** Resolve the CI run
   from the pushed SHA, watch it with `run_in_background`, and read the conclusion from the run:
   `gh pr checks --watch` races the run's creation and reports the previous commit's green, and
   *a command's exit status belongs to whatever ran last*. `sleep` is never how you wait for a
   signal that exists. The recipe, its two-meanings-of-no branch, and the three mistakes in the
   order they were made: [operations.md](docs/laws/operations.md#waiting-on-ci).
   **And a launched process is a claim that something will end it** — Scott's rule on the #658 review,
   after a session launched several watchers, relaunched them after an external kill, and at one point
   had two on one run. The wait is launched through `scripts/detach.sh`, which records its pid and
   process group in the stamp file *before* starting and bounds the run four ways; the liveness subject
   is the **session**, because the shell that types a background command is measurably gone within
   seconds while its child runs on. [The rule and its
   four parts](docs/laws/operations.md#a-launched-process-is-a-claim-that-something-will-end-it).

## The law corpus — `docs/laws/`

Lessons are indexed by **shape**, so a defect that feels familiar has probably been paid for
already: read the family whose subject is in play, and sweep backwards through it when a grave
is dug.

- [product-and-overhead.md](docs/laws/product-and-overhead.md) — what gets selected, and what
  the selection is charged to.
- [decisions-and-thesis.md](docs/laws/decisions-and-thesis.md) — ADRs, stamps, and whether a
  decision is this project's to make.
- [gates.md](docs/laws/gates.md) — what a gate may and may not do to the grammar.
- [engine.md](docs/laws/engine.md) — the suite is the oracle, no cgo, parsers prove progress,
  honest boards.
- [boards-and-buckets.md](docs/laws/boards-and-buckets.md) — reading a board: buckets as the
  work plan, third verdicts, skips.
- [controls.md](docs/laws/controls.md) — a control's own failure modes: stillbirth, vacuity,
  scope, attribution.
- [evidence-and-instruments.md](docs/laws/evidence-and-instruments.md) — verdict channels,
  coverage claims, second-order honesty, and reading a write's payload back rather than its
  status flag.
- [errors-and-testimony.md](docs/laws/errors-and-testimony.md) — error messages, comments, and
  ADRs as testimony.
- [citations.md](docs/laws/citations.md) — every citation resolves, and the sweeps that check it.
- [graves-and-sweeps.md](docs/laws/graves-and-sweeps.md) — graves, sweeps, artifacts becoming
  oracles.
- [operations.md](docs/laws/operations.md) — the recipes: [waiting on
  CI](docs/laws/operations.md#waiting-on-ci), [local cross-architecture
  verification](docs/laws/operations.md#local-cross-architecture-verification), [post-squash
  divergence](docs/laws/operations.md#after-a-squash-merge-local-main-diverges-from-originmain--verify-dont-force),
  [the PR body's own sweeps](docs/laws/operations.md#opening-a-pr-the-body-is-a-scanned-population-and-make-check-cannot-see-it),
  [sourcing a claim about the
  queue](docs/laws/operations.md#reading-the-trackers-state-the-queue-comes-from-the-issues-api-never-from-a-cached-listing).

Three controls in `internal/testenv` keep this page — and now the whole corpus — from rotting into
dead pointers, and they are three because they fail for unrelated reasons (grave #34):
`TestMarkdownLinksResolve` that every link in **every markdown file in the tree** names a file that
exists and an anchor some heading slugs to, `TestMarkdownLinkTargetsAreNotWrapped` that no
destination is broken across a line (which renders as literal text rather than as a link), and
`TestLawFamiliesAreReachable` that every family in the corpus is linked from here. The first was
`CLAUDE.md`-scoped until #466: the corpus cites itself, `CHANGELOG.md` cites the law a change
minted, and a heading rename breaks incoming citations no control could see. **The half still
uncovered is a citation carrying no anchor at all** — the file resolves, so nothing fires, and the
prose can still name a law that does not exist.

## Conventions

- Module `github.com/scttfrdmn/burroughs` (the vanity `burroughs.run` path is a later decision —
  [0001](docs/decisions/0001-project-genesis.md) records this). Go ≥ 1.26. **No cgo. Pure Go.** Go assembly, meaning
  `.s` files the Go toolchain assembles, counts as pure Go, on Scott's answer *"Yes, assembly allowed, no cgo"*
  ([0195](docs/decisions/0195-the-project-is-in-the-compiler-tier-phase-on-scotts-word-at-the-v0-25-0-plans-approval-go-assembly-is-pure-go-and-adr-0190-is-superseded.md)).
  cgo, a C toolchain and any dependency in the engine's `go.mod` stay excluded. Where assembly is used, and what an
  architecture without it falls back to, is §10.1's form's decision doc.
- **`make ci` is the gate, and `make check` is not** — `check` is the fast inner loop (fmt-check,
  build, vet, lint, test, test-endtable, deadcode); **`ci` is what must be green before any report**,
  and it is `check`'s gates plus the nine CI runs that `check` does not. The split was ordered on the
  #829 review after `make strict` reddened CI on a tree `check` had just passed green. **`strict` could
  not simply be folded into `check`**: it runs the tree under `BURROUGHS_NO_SKIP=1`, which revokes the
  corpus licenses, so a clone without the vendored suite fails rather than skips — measured, with the
  corpus moved aside, at **102 failures**. Speed was never the obstacle the ruling anticipated
  (`check` 2:04, `strict` 1:25); the precondition was. `check` now prints on success the gates it did
  **not** run, so its green cannot be read as a green tree, and
  `TestCIGatesCoverWhatCIInvokes` derives CI's Makefile-reachable set from `ci.yml` — both `make
  <target>` invocations and the targets owning the scripts CI runs — so `ci`'s list cannot drift from
  CI's. That control exists because the first draft of the list, written by reading the workflow, named
  five targets CI does not invoke and **omitted three it does**. It is the local mirror of CI **on a
  precondition: where the Makefile observes a superset of what CI observes.** Inside that region a surprise in CI is a bug in the Makefile;
  outside it the surprise *is* the gap, and the gap is what to name rather than a Makefile bug to hunt
  ([the precondition, with its
  instances](docs/laws/operations.md#the-maxims-precondition-the-mirror-holds-where-the-makefile-observes-a-superset-of-ci)).
  The instances are unnumbered by ruling, because stating the precondition is what retires the
  question: a count of exceptions was written, amended, and stale twice before this page stopped
  keeping one. Containment fails **both** ways — CI sees what `make` cannot (a fetched artifact's
  presence is machine state, not repo state), and `make` sees what CI cannot (`make strict` printed a
  red run's testimony where its `-e`-shelled twin printed nothing, and the `deadcode` gate could not
  host its own repair at all, grave #544) — so *which half is worse* is asked, not assumed.
  `make fuzz`, `make bench`, `make ab`, `make vuln`, `make cite`, `make close` for the rest —
  **`bench` is one arm and `ab` is the comparison**, and the split is the repair for a target that
  demanded a p-value and ran the one `benchstat` invocation that cannot print one (grave #612). Tools are
  pinned in `tools/go.mod` via `tool` directives, never in CI YAML
  ([0005](docs/decisions/0005-tooling-gates.md)), and the engine's own `go.mod` stays
  dependency-free. Suppression is **noticed-and-named or not at all**; **benchstat or it didn't
  happen**; fuzz corpora seed from the spec suite at run time and crashers are committed. A
  toolchain bump is its own gated PR.
- Versioning is **SemVer 2.0.0** with minors mapped to milestones, so the version number is a
  conformance statement rather than a mood; the contract versions independently and every release
  states which contract version it implements
  ([0004](docs/decisions/0004-versioning-and-contract-independence.md)). `CHANGELOG.md` follows
  **Keep a Changelog 1.1.0**, hand-maintained, newest first, `[Unreleased]` at the top — gate
  flips are **Added** with their `gate:` name, graves are **Fixed** with their `type:grave` link.
- License **Apache 2.0**, © 2026 Scott Friedman. `LICENSE` is the verbatim upstream text; the
  copyright line lives in `NOTICE` (Apache 2.0 §4(d)).
- Fetched/vendored material (the spec suite) lives under gitignored paths; never commit upstream
  test corpora.
- **An agent worktree lives outside the repo tree, or is removed when its agent finishes.** Three
  were found inside `.claude/worktrees/` — 126M holding full copies of the engine whose work had
  already squash-merged — and being untracked bought nothing: a stale duplicate is invisible to
  `git status` and **in every grep's domain**, so it answers searches with a past version of the
  tree. It had already cost one measurement (a caller search returned hits from the copy). Untracked
  is not out of the way; *an artifact that answers a question is an oracle whether or not anyone
  appointed it one*, and the reason this is one line rather than a control is that a control would
  have to run inside the tree it is checking for copies of itself.
- **`MEMORY.md`, the known limitation.** The agent's session memory is loaded beside this file and
  lives outside the repository, so no instrument here can assert anything about it: every control in
  `internal/testenv` has `CLAUDE.md` in its domain and `MEMORY.md` in nobody's. Stated because a gap
  named on the page is a gap a reader can price, and because the alternative was an open issue no
  work in this tree could ever discharge (#319, retired for exactly that reason).

## The lab-hardware section is a verbatim copy, and the no-figures rider does not reach it

What follows is copied byte-for-byte from the fleet's own page, and is **replaced wholesale
rather than merged** when that page moves ahead of this one. Kept above the heading so a
re-copy of the section does not delete it. What a reader arriving at the core counts, memory
sizes and driver versions below has grounds to ask about:

- **The no-measured-figure rider at the top of this file does not govern that block.** Its
  subject is *this project's* measured quantities — board counts, suite tallies, benchmark
  deltas — which rot silently because the tree they describe keeps moving, so they are
  generated or deleted rather than written down. The hardware inventory below is an external
  fact with an external owner. It goes stale when the *fleet* changes, and the repair is
  re-copying the block, not asking an instrument here for a figure it cannot take.
- **Nothing in `internal/testenv` can assert anything about it**, for `MEMORY.md`'s reason one
  level out: the authority is a file outside this repository, so no control here has it in its
  domain. Drift between this copy and the fleet's page is invisible from inside the tree, and
  that is the standing price of holding a copy at all rather than a defect to file.
- **The fleet table is an inventory, not this project's runners.** A host appears in it because
  it has a daemon, which is a fact about the host and not an instruction here. **This repo uses
  `janus.local`** — `XCHECK_HOST` / `LABHOST`'s default, and the machine every landed x86-64
  figure in `docs/decisions/` was taken on. *The queues are per host precisely so that a project
  uses the boxes it uses*, so the rest of the table is capacity this project has no standing
  claim on, and reaching for a second lab host is a decision doc's business rather than a
  convenience: it changes which hardware a figure was taken on. (Scott's order, 2026-09-03,
  recorded by the actor it was given to — so no independent provenance, and any commit resting
  on it stays `Ratio-Class: carried`.)

## Running tests and benchmarks on lab hardware

Lab machines are shared by several projects at once. Historically nothing
coordinated them, so two projects would land on the same box simultaneously and
each would see the interference as unexplained performance divergence in its own
results. All runs on lab hardware now go through **pueue**, a per-machine job
queue with a daemon on every host.

**Rule: nothing that gets measured runs outside the queue.** Anything whose
timing, throughput, or memory-bandwidth numbers will be recorded, compared, or
committed must be submitted to an exclusive group. Interactive pokes and
one-off debugging are fine to run directly, but their numbers are not results.

### Fleet and groups

A group is a named queue on one host with its own concurrency limit. Every host
has exactly three:

- **`measured`** — parallel=1. The single measurement slot on that box. Every
  run whose numbers get recorded goes here, *whatever* it exercises: Metal,
  CUDA, ROCm, or plain CPU.
- **`build`** — wide. Anything unmeasured: compiles, unit tests, lint.
- **`default`** — parallel=1. A deliberate fallback, so a job someone forgets to
  assign a group serializes instead of quietly stomping a benchmark.

`fleet.conf` is the source of truth; this table is a convenience copy.

| Host | Hardware | Accelerator | `measured` | `build` |
|---|---|---|---|---|
| `juno.local` | M4 Max, 16 core, 64GB | Metal | yes | 6 |
| `orion.local` | M4 Pro, 14 core, 48GB | Metal | yes | 6 |
| `maya.local` | M4, 10 core, 16GB | Metal | **no** | 4 |
| `indigo.local` | M4, 10 core, 32GB | Metal | **no** | 4 |
| `castor.local` | DGX Spark, GB10, 20 core, 121GB | CUDA `sm_121` (unified mem) | yes | 8 |
| `pollux.local` | DGX Spark, GB10, 20 core, 121GB | CUDA `sm_121` (unified mem) | yes | 8 |
| `antares.local` | Ryzen AI MAX+ 395, Radeon 8060S, 60GB | ROCm/HIP `gfx1151` (unified mem) | yes | 8 |
| `vesta.local` | Ryzen 9 7950X3D, RTX 4070 Ti SUPER, 61GB | CUDA — no toolkit installed | yes | 8 |
| `ceres.local` | Ryzen 9 9950X3D, RTX 5090, 123GB | CUDA `sm_120` | yes | 8 |
| `janus.local` | i9-9960X, 32 core, 62GB, 2× TITAN RTX | CUDA `sm_75` | yes | 8 |

**`maya` and `indigo` are `build`-only on purpose.** Their GUI console user is
somebody else, so they are in daily interactive use. pueue serializes queued jobs
against each other; it cannot serialize against a person. A measurement slot on a
machine you don't control is worse than none — it produces numbers that look
valid. Send compiles there, never benchmarks.

The group is not named after the device on purpose. **Exclusivity in pueue is
per group, not per host** — two parallel=1 groups on one box run at the same
time as each other, which is precisely the interference this setup exists to
prevent. Verified on 4.0.4: a task in `gpu` and a task in a second exclusive
group both went `Running` in the same second. So there is one exclusive group
per machine and it takes all measured work.

### CPU-only runs on a GPU box

Yes — submit them to that host's `measured` group like anything else. Do **not**
add a separate CPU group to get a second slot; you would get concurrency, not
isolation. A CPU-only run in `measured` waits for the GPU run ahead of it and
vice versa, which is what you want, because "CPU-only" never means "isolated":

- On `castor` / `pollux` (GB10) and `antares` (Strix Halo) the CPU and the
  accelerator share one LPDDR5X memory system. A bandwidth-hungry CPU run and a
  GPU run degrade each other badly. Exclusivity matters *more* here, not less.
- Even on `vesta` / `ceres` / `janus` with discrete VRAM, they share cores for
  the host-side driver threads, PCIe, and power/thermal headroom — a 32-thread
  CPU run will move a GPU benchmark's numbers.

If you genuinely want two things overlapping on one box, that is what `build`
is for, and its results are not results.

### CUDA

| Host | Toolkit | `nvcc` | Driver | Arch |
|---|---|---|---|---|
| `castor.local` | 13.2.2-1 | V13.2.86 | 595.84 | `sm_121` |
| `pollux.local` | 13.2.2-1 | V13.2.86 | 595.84 | `sm_121` |
| `ceres.local` | 13.2.2-1 | V13.2.86 | 595.71.05 | `sm_120` |
| `janus.local` | 12.9 | V12.9.86 | 610.57.04 | `sm_75` |
| `vesta.local` | **none** | — | 595.84 | `sm_89` |

`janus` is Rocky 9 and deliberately not on 13.2: its TITAN RTXs are Turing
(`sm_75`), a different generation from the Blackwell/GB10 hosts, so cross-host
number comparison isn't meaningful there anyway. Its driver (610.57.04, supports
CUDA 13.3) is well ahead of its 12.9 toolkit, which is the safe direction — the
error-222 trap below only bites when the driver is *behind* the toolkit.

`/usr/local/cuda/bin` is prepended to PATH in `~/.bashrc` — deliberately there and
not in an interactive rc, because pueue captures the environment at submit time
from the non-interactive ssh env, so a login-shell-only PATH is invisible to every
queued build. `/usr/local/cuda` is an `update-alternatives` symlink, so naming it
rather than a versioned directory means bumping the alternative moves the fleet.

Watch for a second `nvcc`: Ubuntu's own `nvidia-cuda-toolkit` package installs one
at `/usr/bin/nvcc` a whole major version behind (12.0.140 next to a 13.2 install on
`ceres`) and it wins on the default PATH. That package is still installed on
`ceres`; the PATH order is what keeps it from being used.

**Prefer `-arch=sm_NN` over relying on PTX JIT.** Not required any more, but still
right for benchmarking: JIT-compiling PTX at first kernel launch puts a compile
cost inside your timings. It used to be mandatory on the Sparks, and the failure
mode is worth recognising because it will recur if driver and toolkit ever drift
apart again — a default-arch build compiles cleanly and then dies at launch with

```
CUDA error 222: the provided PTX was compiled with an unsupported toolchain.
```

which means the driver's JIT is older than the toolkit that emitted the PTX. Check
`cudaDriverGetVersion` against `cudaRuntimeGetVersion`: if the driver number is
lower, that's the bug. Compiling native SASS sidesteps it; matching the driver to
the toolkit fixes it properly.

`vesta` has a driver but **no CUDA toolkit at all** — it can run CUDA binaries, not
build them.

Hostnames are `.local` (mDNS) throughout. Some also resolve bare, but the
manifest and every example use the `.local` form.

### Submitting

```bash
# fire and forget — a notification arrives when it finishes
ssh juno.local "pueue add -g measured -w ~/src/umami -l umami/$(git rev-parse --short HEAD) -- ./bench.sh --full"

# watch it
ssh juno.local "pueue status"
ssh juno.local "pueue follow 12"      # live stdout, like tail -f
ssh juno.local "pueue log 12"         # after the fact

# submit and block on the result (see scripts/labrun below)
scripts/labrun juno.local measured -- ./bench.sh --full
```

`-w` sets the working directory, `-l` a human label, and everything after `--`
is the command. Do not wrap the command in `tmux` — pueue already detaches it,
captures stdout and stderr, and survives your ssh session ending. Wrapping in
`tmux new-session -d` breaks queueing, because the task returns immediately and
frees the slot while the real work is still running.

### `scripts/labrun` — submit, wait, propagate the exit code

Use this for anything scripted or CI-like. It exists because **`pueue wait`
exits 0 even when the task failed**, so a naive submit-and-wait silently passes.

```bash
#!/usr/bin/env bash
# labrun <host> <group> -- <command...>
set -euo pipefail
host=$1; group=$2; shift 2
# not `[ ... ] && shift` — under set -e a false test there exits the script
if [ "${1:-}" = "--" ]; then shift; fi
label="$(basename "$PWD")/$(git rev-parse --short HEAD 2>/dev/null || echo nogit)"
remote_dir=${LABRUN_DIR:-$PWD}

# Two levels of quoting, both required. pueue re-joins argv with plain spaces and
# runs the result through a shell, so the command has to arrive as ONE
# already-shell-safe argument or its grouping is silently lost — `sh -c 'exit 42'`
# becomes `sh -c exit 42`, which exits 0 and reports Success.
cmd=$(printf '%q ' "$@")
id=$(ssh "$host" "pueue add -g '$group' -w '$remote_dir' -l '$label' -p -- $(printf '%q' "$cmd")")
echo "submitted $host:$group task $id ($label)" >&2
ssh "$host" "pueue wait -q $id" >/dev/null

read -r code state < <(ssh "$host" "pueue status --json" | uv run --no-project python3 -c '
import json,sys
t=json.load(sys.stdin)["tasks"][sys.argv[1]]
d=(t.get("status") or {}).get("Done")
if not d: print("99 Unfinished"); raise SystemExit
r=d["result"]
if r=="Success": print("0 Success")
elif isinstance(r,dict) and "Failed" in r: print(r["Failed"],"Failed")
else: print(1, r if isinstance(r,str) else list(r)[0])
' "$id")
[ -n "${code:-}" ] || { code=98; state=NoResult; }

ssh "$host" "pueue log $id --lines 40" >&2
echo "task $id: $state (exit $code)" >&2
exit "$code"
```

### Python: uv, always

**uv is the only Python toolchain on the fleet.** Never call the system
`python3` directly, and never use pyenv, conda, or a hand-rolled venv. Every
host is bootstrapped with a pinned uv (0.12.9) and a pinned uv-managed
interpreter (3.13.15 — the patch is pinned too) installed as the default
`python3` in `~/.local/bin`, ahead of `/usr/bin` and Homebrew. `UV_MANAGED_PYTHON=1` is
exported fleet-wide, so uv will refuse to fall back to an OS interpreter even if
one is closer at hand.

The point is the same as pinning pueue itself: an interpreter that is 3.9 on one
box and 3.14 on another turns into performance divergence that looks like it
came from your code.

```bash
# in a project with a pyproject.toml — uv resolves and syncs the environment
ssh juno.local "pueue add -g measured -w ~/src/umami -- uv run pytest -q bench/"

# a throwaway snippet with no project around it
uv run --no-project python3 -c 'import json,sys; ...'

# stdlib isn't enough? declare deps inline, no venv to manage
uv run --no-project --with numpy python3 analyze.py
```

`--no-project` matters more than it looks: without it, `uv run` walks up from
the working directory, finds a `pyproject.toml`, and syncs that project's
environment before running your one-liner. Inside a queued job that is a
surprise write and a surprise delay.

Do not export `UV_PYTHON` to force a version fleet-wide. It overrides
`requires-python` rather than deferring to it, so any project pinned to a
different version fails outright. Pin the provider, let the project pick the
version.

### Recording provenance

Every recorded result must carry the host, the group, and whether the box was
otherwise busy. Contention that isn't recorded turns into a mystery later.
Capture at minimum:

```bash
ssh "$host" "pueue status --json"   # concurrent tasks at submit time
uname -sm; hostname -s              # on the runner
```

and store `host`, `group`, `task_id`, and the concurrent-task count alongside
the numbers.

### Gotchas that will bite

- **`pueue wait` always exits 0.** Check the task result explicitly.
- **On Secure Boot hosts, never `dkms install --force` an NVIDIA module.** All the
  Linux GPU hosts have Secure Boot enabled. Ubuntu's prebuilt
  `linux-modules-nvidia-*` packages are signed with an enrolled key; a DKMS build
  is signed with a local key that is not, so it loads fine on paper and then fails
  at boot with `modprobe: ERROR: could not insert 'nvidia': Key was rejected by
  service` — GPU gone. If a kernel upgrade leaves DKMS and the prebuilt package
  fighting over the same module ("already installed, override by specifying
  --force"), the fix is `dkms uninstall nvidia/<ver> -k <kernel>` to restore the
  signed original, *not* `--force`. Install the driver and
  `linux-modules-nvidia-<ver>-open-nvidia-hwe-24.04` in one apt transaction and the
  collision doesn't arise.
- **A driver bump on the Sparks drags a new kernel with it.** The `nvidia-hwe`
  stack moves together, so verify `modinfo -k <new-kernel> nvidia` resolves to
  `kernel/nvidia-595-open/nvidia.ko` (signed, prebuilt) and not `updates/dkms/`
  *before* rebooting. Rebooting into a kernel with no matching module is precisely
  what leaves a box in janus's state.
- **Two parallel=1 groups on one host do not exclude each other.** They run
  concurrently, so adding a second exclusive group to "separate" CPU from GPU
  work buys you nothing but a false sense of isolation. One `measured` group per
  host, always. Verified on 4.0.4.
- **Commands run through a shell — twice.** pueue joins the argv you give it back
  into a single string with plain spaces, then hands that to your shell, so inner
  quoting must survive two levels of parsing. `pueue add -- sh -c 'exit 42'`
  arrives as `sh -c exit 42`, which exits **0 and reports Success**. Verified on
  4.0.4. Wrap the whole command in quotes (`pueue add -- "sh -c \"exit 42\""`),
  or use `-e/--escape`, or just use `labrun`, which handles it. Also put `--`
  before the command so pueue doesn't eat your flags.
- **The environment is captured at submit time**, from the non-interactive ssh
  environment — not your interactive shell. Anything set in `.zshrc` will not be
  there. Pass what you need explicitly on the command line.
- **Client and daemon versions must match** (pinned fleet-wide to 4.0.4). If
  pueue starts erroring after an upgrade, the daemon needs a restart.
- **uv and the interpreter are pinned too.** `pueue-fleet.sh doctor` reports
  both, and flags a `python3` that isn't uv-managed. Bump `UV_VERSION` /
  `UV_PYTHON` in `fleet.conf` and re-run `bootstrap` (or `python`) — never
  upgrade one host by hand.
- **Labels are not available to the completion notification** — only id, group,
  command, path, result, exit code, and timing. Keep `-w` pointed at the repo
  root so the notification can identify the project by directory.
