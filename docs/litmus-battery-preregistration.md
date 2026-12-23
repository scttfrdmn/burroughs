# The §§2–5 litmus battery — pre-registered allowed-outcome sets

**A green from this battery means agreement with an oracle this project wrote, which is weaker than
every green before it.** Every other suite in this tree is checked against upstream material we did not
author — that is contract §0's neutrality guarantee. This one is checked against allowed-outcome sets
derived by hand from the contract's own clauses, so a misreading of a clause becomes a wrong verdict
with no second opinion. Two further limits belong in the same breath: a litmus battery is a
**falsifier, never a certificate** — an observed forbidden outcome refutes conformance, while a clean
run bounds nothing about the interleavings that did not occur — and no amount of repetition converts the
absence of a witness into proof. Every verdict this battery emits is therefore spelled *"not observed in
N runs on both architectures"* and never *"conforms"*.

This file is **data**. Nothing in it runs, and no test in this tree passes because of it. The one green
in its neighbourhood belongs to `TestEveryClauseInSectionsTwoThroughFiveIsPreregistered`, which checks
this document against the contract and asserts nothing whatever about the engine.

## Provenance, and why the tables precede the mechanism

The oracle question was ruled by Scott on [#399](https://github.com/scttfrdmn/burroughs/issues/399),
2026-08-18: contract §§2–5 as the specification cited by clause, allowed-outcome sets authored and
pre-registered *before* the implementation exists, arm64 versus amd64 as the **external arbiter**,
`-race` as the host half, and a differential against a mainstream engine refused — because §4's whole
provenance is D20, the browser host as the known non-conformer, so a differential oracle would ratify
the defect the contract exists to forbid. ADR 0055 is that ruling's tombstone; this file is its
implementation.

**The PR that lands a mechanism may not edit this file.** Editing an outcome set is permitted only in
its own PR, stating what was wrong about the clause reading — because a forecast rewritten by the run it
forecasts is not a forecast. That is the whole value of landing these tables while the engine cannot yet
run a single one of them: written later, they would be written by someone who had seen the mechanism.

## How to read an entry

One `###` entry per clause in §§2–5 — all twenty, including the ones no litmus case can reach, so
that a clause with no case is **visible** rather than absent. Each entry carries:

- **Quotation.** The clause as the contract writes it, verbatim, as a blockquote, checked as a
  contiguous substring of the clause's own text — so a contract amendment breaks this file rather than
  letting it drift silently away from what it claims to quote.
- **Shape**, one of: `outcome` (an observation tuple with allowed and forbidden sets), `timing` (a
  verdict on a distribution against a pre-registered ceiling), `structural` (a property of the tree,
  discharged by a control rather than by a race), or `contract-deferred` (the clause's content is a §10
  open question, so no outcome set can exist yet).
- **Blocked by**, naming what must exist before the entry's cases can run at all.

Each `outcome` and `timing` clause then carries one or more `#### Case` blocks with **Discharges**,
**Allowed**, **Forbidden**, **Witness** (the interleaving that must occur, and what makes the harness
capable of producing it — agent count, round count, whether a bounded spin must be removed), **Floor**
(the fraction of runs that must reach the interleaving, below which the case **fails as un-witnessed**
rather than passing — a case that cannot say this cannot distinguish *conforming* from *never raced*),
**Arbiter** (which architecture is expected to discriminate, and where the honest answer is *neither,
this is a scheduling claim*), and **Status**.

**Status** is `blocked — #N` or `implemented — TestName`. When a case is implemented its status names
the test, and the named test must resolve to a real declaration or the control fails. A case whose
blocker has been discharged while its status still reads `blocked` is the way this document is most
likely to rot, which is why the sequencing below says out loud which two issues will make that happen.

## Building a case: the per-case discipline

An entry becomes `implemented` only through these steps, in order. They are recorded here rather than
left to habit because a litmus witness runs concurrent code by construction, and the failure modes below
are the ones that make a case *look* landed while certifying nothing.

1. **Pre-register before code.** The expected outcome on each model, the control that must be watched
   dying, the repetition count, and the **arbiter named honestly** — hardware/proposal text, `-race`,
   protocol, or *the contract's own text with no external arbiter* (over half this battery is the last
   kind; say so per case rather than in the aggregate).
2. **Build the case on both models** — an amd64 (x86-TSO) and an AArch64 (weak) runner — or it is not
   landed; a one-model result is reported as a one-model result.
3. **Watch the control die, and read the red for the defect's signature**, not merely for being red. A
   control that hangs instead of failing names nothing.
4. **Interrogate a first-run pass.** A weak-memory violation is probabilistic; a clean run can mean the
   window never opened. Say what opened it — and where the pass is near-certain (a *mechanism-covered*
   case, whose implementation was written against the clause), the control carries the whole weight, so
   its red must prove the window opens.
5. **Run the case under `-race` before pushing.** This is not optional and not `make check`'s job: a
   litmus witness runs concurrent code, and **the instrument's own correctness is part of the evidence.**
   A witness whose own read races the value it observes can report either value and be green by luck —
   worse than a red, because the case lands claiming to certify a clause it cannot observe reliably. `make
   check`'s `test` does not run `-race`; CI's race job does, so a race here is caught late unless run
   locally per case. **On macOS the *full-package* `-race` run can fail for reasons unrelated to any race**
   (`fatal error: too many address space collisions for -race mode`, from the mmap-heavy grow tests), so
   the **per-case** `-race` run is the signal on that box; CI's Linux runners are the full-package
   authority.
6. **Land, then check the pre-registration as a set** for that case — every registered expectation
   hit/miss recorded.

If a case's shape is unrunnable as written, report the trace; do **not** rewrite the registration to fit
what runs (`b-mm-1`'s documented hole is the precedent). A mismatch between the instrument's shape and the
clause's text is a finding, not a formatting problem.

## Coverage, fixed in advance

**Aligned accesses only. Unaligned is named as uncovered.** Every case below observes naturally aligned
words; the unaligned path is byte-wise and its tear-freedom is asserted by nothing. This is Scott's order on
the #567 stamp, written here rather than discovered by someone reading a green as covering more than it does.

**The reason clause this sentence used to carry was false, and the correction widens the uncovered
region.** It read *"because that is the population ADR 0054's mechanism makes atomic"*, which is not the
partition the mechanism draws. Measured in the tree while B-MM-2's witness was being redesigned
([#627](https://github.com/scttfrdmn/burroughs/issues/627)): ADR 0054 makes **typed word accesses** atomic
at widths 1, 2, 4 and 8 when aligned — wider than "the aligned population", since `atomicLoadWord` serves
4 and 8 and `atomicCell` covers 1 and 2 — while the **bulk family** (`memory.fill`, `memory.copy`,
`memory.init`) and the **SIMD family** (`v128.store`, `v128.store*_lane`, and the SIMD reads) are plain at
*every* alignment. So alignment was never the boundary, and three of the plain sites are reachable from
instructions that need no gate at all.

Two things follow for this document, and only the first is a narrowing:

1. **The aligned-only scope is unchanged as a scope.** Every case still observes naturally aligned words,
   which is what Scott's order fixed. What changed is that "aligned" no longer *implies* "atomic", so a
   case cannot infer an access is synchronised from its address.
2. **B-MM-2's witness turns that into an instrument rather than a gap.** A litmus case whose oracle is
   `-race` needs one non-atomic side to have anything to report, and after ADR 0054 the bulk family is the
   only guest-reachable place a plain write remains. The case below uses it deliberately, and carries the
   coupling that #627's repair would make it vacuous.

The Go-runtime torture set (STW under load, checkdead soundness in both directions, the sleeper-deadlock
inverse control, and positive controls for the classifiers) is **not here**. Its oracle is Go's runtime
behaviour rather than the Burroughs contract, which is the split-at-the-oracle-seam shape, so it is
[#406](https://github.com/scttfrdmn/burroughs/issues/406) instead.

## Sequencing, and the three blockers that are not the same blocker

Nothing in this file can run today, and the reasons are ordered:

1. **These tables** — this slice. They assert nothing about the engine, and they are cheapest before the
   mechanism exists.
2. **Spawn** — [#554](https://github.com/scttfrdmn/burroughs/pull/554). `Instance.Spawn` is not on
   `main`, so the tree has exactly one agent and every case below needs two.
3. **Suspend and wake** — [#543](https://github.com/scttfrdmn/burroughs/issues/543).
   `memory.atomic.wait`'s blocking path returns `ErrUnsupportedOp` because this engine has no scheduler
   to suspend, and `memory.atomic.notify` wakes nothing — correctly, because nothing can be waiting.
   **Spawn does not fix this.** Two agents can race over plain memory without either ever suspending, so
   #554 unblocks B-MM-1 and H-1 while B-MM-2 — the sibling-field-after-wake case the contract names by
   hand — stays blocked behind #543.
4. **The battery.**

That #543 is a *second* blocker, distinct from #554, is stated here where it is cheap rather than where
it is a surprise.

### Amended: step 2's premise was false, and there is a third blocker it was hiding

The four steps above are left as written — they are the registration — and this section is what came out when
they were read against the tree, on Scott's *"#10 next"* at the #601 review. #543 closed with
[#594](https://github.com/scttfrdmn/burroughs/pull/594), which made step 3's discharge the occasion to
re-derive the rest.

**Step 2's parenthetical is false, and that is [grave
#606](https://github.com/scttfrdmn/burroughs/issues/606).** *"The tree has exactly one agent"* described the
absence of the spawn primitive and was written as though it described the tree — **a blocker is a claim about
the tree, and a claim about the tree is checkable now.** A shared memory is **imported**, so two instances
can hold one `*memory` — the fact
[ADR 0052](decisions/0052-the-4-boundary-edge-is-one-package-level-sequentially-consistent-counter-because-a-shared-memory-spans-instances.md)
already turned on when it put §4's boundary counter at package scope — while each instance keeps its own
`thread` and its own `world`. Two goroutines driving `Invoke` on two such instances are two agents with
distinct thread identities over one address space, sharing one futex queue.
[ADR 0062](decisions/0062-the-litmus-batterys-two-agents-are-two-instances-sharing-an-imported-memory-because-a-shared-memory-spans-instances-and-spawn-does-not-gate-that.md)
records the vehicle and the experiment that verified it, and it names the one case the vehicle **must not** be
used for: `t1-n-agents-block-simultaneously` would pass on it while leaving T-1's clause unsatisfied, because
Go parks N goroutines happily and the clause is about 1:1 OS threads.

**The third blocker was the host-call surface**, [#602](https://github.com/scttfrdmn/burroughs/issues/602),
**and it has landed** —
[ADR 0069](decisions/0069-a-host-function-is-a-caller-and-a-value-slice-a-host-call-marks-its-thread-blocked-and-shutdown-is-its-own-terminal-method.md)'s
`HostExtern`, the blocked mark, and `Instance.Close`. Five cases below park an agent in a *blocking host
call*, and the surface they were waiting for now exists in both directions, guest-memory accessors included.
Their `Blocked by` rows named #554, were re-pointed to #602, and are re-pointed again here.

**All three mechanical blockers are now discharged, and every one of the five cases is still unwritten**, so
the five rows read `blocked — #10`: the battery's own issue, because what remains is writing them and there
is no other subject left to name. **That is a degenerate state and the grammar has no better one.** Check 7
of `internal/testenv/litmus_test.go` admits exactly two statuses — `blocked — #N` and
`implemented — TestName` — so a row whose mechanism has arrived and whose test has not cannot say so in the
one field a control reads, and its own comment names this as the rot it *"cannot see from the inside"*: the
census line printing *N blocked, 0 implemented* after the blockers close is a document describing a battery
nobody wrote. Pointing the rows at #10 is honest about who owes the work and buys nothing else; a third
status is a change to that control and to this grammar, and it is #10's own slice to make or refuse rather
than a re-pointing's. **The rows were re-pointed in the slice that closed #602 rather than left for the
battery's** because leaving them would cite a closed issue as a live blocker — a citation this project's own
merge falsified, which is the author's repair and not the population's.

**Statuses reading `blocked — #543` were stale from the moment #594 merged, and no control saw it.** The
inverse tripwire in `internal/testenv/litmus_test.go` requires the *form* `blocked — #N` and never asks
whether `#N` is open; `citecheck` is diff-scoped. That gap is
[#605](https://github.com/scttfrdmn/burroughs/issues/605), which also carries the sharper instance found here:
T-1 read `Blocked by: #554` above a case status of `blocked — #543`, two blockers for one row, and nothing
compares the two fields.

> *2026-12-22, words above kept:* the first half of that gap is closed. `scripts/blockercheck.sh` (#745) fails on a
> `blocked — #N` whose #N is closed, and every case in this battery reads implemented. #605 is shut in the
> open-queue sweep (#1844). Nothing compares a `Blocked by:` field with its case's status, and with no case blocked,
> nothing needs to.

---

## §2. Threads

### T-1 — the spawn primitive

> The engine MUST provide a thread-spawn host primitive of the shape `spawn(entry_func, arg,
> stack_hint) → tid`, creating a wasm thread backed 1:1 by an OS thread, sharing the module's shared
> linear memory.

- **Shape:** outcome
- **Blocked by:** nothing — #554 closed with [ADR 0068](decisions/0068-spawn-drops-0056s-walk-and-refuses-the-two-cases-a-per-instance-world-cannot-express-because-a-thread-belongs-to-exactly-one-stop.md), and the vehicle is `Instance.Spawn` itself.

#### Case `t1-n-agents-block-simultaneously`

- **Discharges:** T-1
- **Allowed:** `blocked == N`, for `N = 8` agents each parked in `memory.atomic.wait32` on a distinct
  naturally-aligned word of one shared memory.
- **Forbidden:** `blocked < N`. A pool, an event loop, or an M:N mapping cannot hold N agents parked at
  once; 1:1 OS threads can. `blocked > N` is an instrument fault, not a verdict.
- **Witness:** all N agents must reach their wait before the observation. The harness spawns N, then
  polls a host-side parked counter until it reads N or a deadline expires; **the deadline expiring is
  the forbidden outcome, not a discard.**
- **Floor:** every run must reach `blocked == N` or report the deadline. There is no interleaving to
  miss here, so a discard would be an instrument fault.
- **Arbiter:** neither — this is a scheduling claim, and both architectures are expected to agree. Run
  on both anyway, because "expected to agree" is a prediction this suite is in a position to check.
- **Status:** implemented — TestNAgentsAreAllParkedInAWaitAtOneInstant

**What the implementation measured, recorded against the registration rather than instead of it.** The row
read `blocked — #554` until this slice, and before that `blocked — #543` until #605's derivation found a
second blocker for a row whose clause names #554. **This case is the one the ADR 0062 vehicle is forbidden
to run**, and the prohibition is what made the blocker load-bearing rather than a formality: two instances
driven by two goroutines report `blocked == N` for any N, because Go parks N goroutines happily, so the case
would have scored a pass on precisely the M:N mapping its forbidden set exists to exclude. The implemented
case therefore rides `Instance.Spawn`, and lives in `internal/interp/battery_spawn_test.go` rather than
beside the ADR 0062 rows, so that the file a reader opens names the vehicle that ran.

Four things the registration did not anticipate, all four measured by injection into the engine — never into
the harness — with each injection run over the whole package rather than over this test alone:

- **Of the forbidden set's three readings, this case witnesses two.** A capacity-4 pool acquired *inside*
  `spawn`'s goroutine reports `4 of 8` with the per-address depths `[0 0 0 1 1 0 1 1]`; at capacity 1 —
  which is the **event loop** reading — it reports `1 of 8`. Both kill this test and nothing else in the
  package. The third reading, an **M:N mapping**, is *not* discriminated: Go's scheduler is M:N and parks 8
  goroutines happily, so the sentence *"a pool, an event loop, or an M:N mapping cannot hold N agents parked
  at once"* is false of the third term in this language. 1:1-ness comes from `spawn`'s `runtime.LockOSThread`
  and is **structural** rather than witnessed here.
- **A wait that serializes *after* the enqueue survives.** A package-level mutex held across
  `memory.wait`'s `select` passes the whole package, because the parked counter is the futex queue and an
  agent joins the queue before it parks. Recorded as a bound on the reading rather than repaired: eight
  agents each holding an OS thread inside the instruction is what T-1 asks for whatever the engine
  serializes internally, so the survivor is arguably not a violation at all.
- **A pool has a second shape that wedged the harness, and the repair is in this slice.** A capacity-4
  semaphore acquired *before* the goroutine blocks the **spawner**, so the fifth `Spawn` never returns and
  the unbounded spawn loop produced the test binary's own 120s panic and a goroutine dump instead of a
  verdict. The loop now runs off a goroutine under a 30s bound and reports `only 4 of 8 Spawn calls
  returned` — grave [#608](https://github.com/scttfrdmn/burroughs/issues/608)'s rule one clause over, *no
  answer is spelled FAIL*.
- **The forbidden count has a fourth route, so the message stopped enumerating causes.** A clamp turning the
  `-1` operand into a finite timeout lands here at `0 of 8`, and a wait that returns without parking is none
  of the registration's three readings. The failure message names the outcome and offers the readings as
  readings.

### T-2 — no main-thread special case

> There is **no main-thread special case**. Every thread, including the first, MUST be permitted to
> block in `memory.atomic.wait` and in blocking host calls. No agent is forbidden from sleeping.

- **Shape:** outcome
- **Blocked by:** nothing — #554 closed with ADR 0068, which is the **spawned child** this clause's case
  needed and which #543/#594's suspend path could not supply on its own. The witness below names one, and a
  witness is part of a registration rather than a suggestion about how to build it — two peer instances would
  discharge a *no main-thread special case* clause with an interleaving containing no child at all.

#### Case `t2-the-first-agent-waits-and-a-child-wakes-it`

- **Discharges:** T-2
- **Allowed:** the instantiating agent's `memory.atomic.wait32` returns `0` (woken), after a spawned
  child stores the expected word and notifies.
- **Forbidden:** a trap; `ErrUnsupportedOp`; a return of `2` (timed out) under an infinite timeout; a
  return of `0` with no notify having been issued.
- **Witness:** the first agent must enter the wait before the child's store, which the harness arranges
  by having the child spin on a host-side flag the first agent sets immediately before waiting. That
  flag is host state, not guest memory, so setting it cannot itself supply the edge under test.
- **Floor:** at least 90% of runs must report `0`; below that the case fails as un-witnessed, since a run
  whose wait returned `1` (not-equal) never tested the clause.
- **Arbiter:** neither — a scheduling claim.
- **Status:** implemented — TestTheInstantiatingAgentWaitsAndASpawnedChildWakesIt

**What the implementation measured, recorded against the registration rather than instead of it.** The case
lives in `internal/interp/battery_spawn_test.go` beside T-1's, for T-1's reason: the vehicle is
`Instance.Spawn`, and the file a reader opens should name the vehicle that ran. `K = 200` rounds is the
implementation's number — the registration fixes a floor and not a round count — with a fresh futex word per
round so no round inherits the previous one's queue.

- **The registered means does not deliver the registered floor, and the number is here rather than in an
  amended threshold.** With the flag set by a host call executed immediately before the wait instruction —
  the witness exactly as registered — 99–100% of rounds reported `0` on the default path and only 81–87.5%
  under `-race`, which breaches the 90% floor **on the instrument CI actually runs**. What landed keeps the
  requirement and replaces the means: the child's `armed` host function reports ready when it observes the
  round's word **in the futex queue**, which is the edge the flag was standing in for rather than a proxy
  for it. The registration's own argument for the flag survives the substitution — the queue is engine state
  read host-side, not a guest-memory write, so observing it still cannot supply the edge under test.
  Amending the floor after measuring it was the other available repair, and the ordering is the whole
  difference between the two.
- **With that gate, the floor is satisfied analytically and the discard is unreachable — and both checks are
  kept.** The child stores only after the wait is queued, so a return of `1` (not-equal) cannot occur and the
  witnessed fraction is 200 of 200 by construction. **That fraction is therefore not a measurement**, and is
  not reported as one. The floor check stays for what would falsify it: a gate that regresses to a timing
  guess, at which point the fraction becomes a measurement again and the registered 90% is the bar it faces.
- **The child is released unconditionally once the wait returns, and that arm is what turns this row's own
  defect into a verdict.** Under the defect T-2 forbids — a refusal on the instantiation thread — a child
  gated on the wait's *success* would spin forever and `Join` would never return, producing the test binary's
  120s panic and a goroutine dump instead of a FAIL. So the release is set from the wait's outcome in hand,
  whatever that outcome is: grave [#608](https://github.com/scttfrdmn/burroughs/issues/608)'s rule, that no
  answer is spelled FAIL.
- **The forbidden reading `0` with no notify issued is checked against the guest's own notify return.** The
  child stores its `memory.atomic.notify` result at the round's result word, biased by one, and the host
  reads it back after `Join`; a `0` there beside a wait result of `waitWoken` is the forbidden pair and
  reports naming both engine readings rather than one. The bias exists because `waitWoken` is `0` and a fresh
  linear-memory word is `0`, so an unbiased result word would be satisfied by a word nobody wrote.
- **Injection: a main-thread special case kills 17 tests in the package, this one first and with the only
  message naming T-2.** Refusing the wait on the instantiation thread is the clause's own negation, and the
  collateral is the finding: the clause is load-bearing well beyond this row, so this case's value is not
  that it is the only detector but that it is the only one whose failure says which contract sentence broke.
  T-1's clamp injection — the `-1` operand made finite — kills exactly the two cases in this file and nothing
  else, since here it surfaces as a return of `2` under an infinite timeout, T-2's forbidden reading verbatim.

### T-3 — futex-backed wake latency

> `memory.atomic.wait` / `notify` MUST be futex-backed with OS-native wake latency, not
> event-loop-turn latency.

- **Shape:** timing
- **Blocked by:** nothing — #543 closed with #594, and the two agents are ADR 0062's vehicle.

#### Case `t3-wake-latency-is-microsecond-scale`

- **Discharges:** T-3
- **Allowed:** median wake latency **below 1ms** over `K = 1000` wake events, measured host-side from the
  notifying agent's return to the woken agent's first executed instruction.
- **Forbidden:** median at or above 1ms.
- **Witness:** one waiter, one waker, K rounds, the waiter re-arming between rounds. The median is
  reported on every run whether or not it is asked to fail — a timing case that prints only on failure
  cannot show a drift toward its own ceiling.
- **Floor:** all K rounds must complete; a round whose wait returned not-equal is re-run rather than
  discarded, and the re-run count is reported.
- **Arbiter:** neither. **This ceiling is a mechanism discriminator, not a performance target**, and it
  is taken from the clause's own contrast: an event-loop turn is milliseconds-scale and a futex wake is
  microseconds-scale, so 1ms separates the two mechanisms by an order of magnitude in either direction
  and is machine-dependent only inside a band it does not care about. A number tuned to this machine's
  actual latency would be a performance gate wearing a conformance hat.
- **Status:** implemented — TestAWakeArrivesAtFutexLatencyAndNotEventLoopLatency

**What the implementation measured, recorded against the registration rather than instead of it.** The case was
watched die against an injected engine — `wait`'s `select` replaced by a 1 ms `time.Sleep` poll, which is the
event-loop-turn mechanism the clause names — and it failed on all three runs at a median of 1.134 ms, against
a futex median of 250 ns on the same machine. Two readings the registration did not anticipate, both in
[ADR 0062](decisions/0062-the-litmus-batterys-two-agents-are-two-instances-sharing-an-imported-memory-because-a-shared-memory-spans-instances-and-spawn-does-not-gate-that.md):

- **The ceiling's margin is 13.4% on the failing side and about 4 000× on the passing side.** A poll loop on a
  500 µs tick would pass. That is the *"order of magnitude in either direction"* above being true of the futex
  arm and not of the turn arm, and it bounds what a green here means.
- **The floor's re-run count is structurally zero, and is reported in that word.** Each round waits on a fresh
  address, a fresh address holds zero, and zero is what the wait expects — so the not-equal arm is unreachable
  by construction rather than unobserved. `TestAWaitWhoseCellChangedDoesNotQueue` is where that arm is covered.

### T-6 — a guest's non-shared global storage is per-agent

> A guest's non-shared global storage is per-agent. Each agent created under T-1 has its own storage for
> every global the module *defines*; an imported global names a cell the exporting instance owns, and its
> storage is not duplicated. The engine initializes a spawned agent's defined globals from the module's
> initializers, as at instantiation. The agent the host observes through the public boundary is the
> instance's initial agent, whose storage is the instance's.

- **Shape:** outcome
- **Blocked by:** nothing — landed with [ADR 0089](decisions/0089-non-shared-globals-are-per-agent-because-a-guests-per-thread-state-is-its-whole-global-set-and-t-4-sized-it-at-one.md) (#807), on the #806 stamp.

**The first §2 clause the fork's own work put a case behind**, and the occasion is worth recording because
it is not a reading of §2: Go's wasm backend keeps its entire register bank in mutable globals (`SP`→0,
`CTXT`→1, `g`→2, `RET0..3`→3–6, `PAUSE`→7), so a shared global space meant a second M's first two
instructions erased the first M's stack pointer. Four facts were witnessed before the clause was drafted;
they are on [#805](https://github.com/scttfrdmn/burroughs/issues/805).

**Storage is per (agent, INSTANCE), which the clause's "the module *defines*" carries and a reader can
miss.** A global index is module-local, so an agent running an *imported function* executes a body whose
indices are read in the exporting module's index space. The engine keys an agent's storage to the
instance it is indexed in; a foreign instance's defined globals therefore stay shared across agents,
which is recorded at `thread.globalsOf` with its trigger (a guest that spawns *and* calls into another
instance's mutable globals).

#### Case `t6-a-spawned-agents-global-write-is-not-observable-by-its-spawner`

- **Discharges:** T-6
- **Allowed:** the spawner reads **111** — its own write — from a defined `(global $g (mut i32))` after a
  spawned agent has demonstrably written 222 to that global's index.
- **Forbidden:** the spawner reads **222**. That is the pre-T-6 reading, and it is the exact mechanism
  that corrupts a second M's `SP`. Any other value is an instrument fault.
- **Witness:** the child's execution is observed through a **rendezvous in the shared memory**, not
  through the global — the parent spins on an atomic cell the child stores to, and only then reads the
  global. A case that synchronised *through the global under test* could not distinguish per-agent
  storage from a write that never happened.
- **Floor:** every run must close the rendezvous or report the deadline; the deadline expiring is a
  **forbidden outcome, not a discard**, because it means no agent ran the child.
- **Arbiter:** neither — per-agent storage is a property of the engine's own allocation, not of the
  hardware's memory model. Run on both anyway, on the same grounds as T-1's case: "expected to agree" is
  a prediction this suite can check.
- **Status:** implemented — TestASpawnedAgentsWriteToADefinedGlobalIsNotObservableByItsSpawner

#### Case `t6-a-spawned-agents-global-is-freshly-initialized-not-inherited`

- **Discharges:** T-6 (*"initializes … from the module's initializers, as at instantiation"*)
- **Allowed:** the child reads **7** — the declared initializer — from its own storage, after the spawner
  has written 99 to that global.
- **Forbidden:** the child reads **99** (copy-on-spawn). **Both readings satisfy "per-agent"**, and no
  argument about the mechanism's shape separates them, which is why this is its own case rather than an
  assertion inside the one above.
- **Witness:** the child stores what it read into a second memory cell before closing the rendezvous, so
  the value under test crosses to the observer through memory rather than through a return.
- **Floor:** as above — the rendezvous must close or the deadline is the verdict.
- **Arbiter:** neither, for the case above's reason.
- **Status:** implemented — TestASpawnedAgentsDefinedGlobalIsFreshlyInitializedNotInherited

#### Case `t6-an-imported-global-stays-shared-across-agents`

- **Discharges:** T-6 (*"an imported global names a cell the exporting instance owns"*)
- **Allowed:** the spawner reads **222** — the child's write — from an **imported** mutable global.
- **Forbidden:** the spawner reads **111**. A per-agent copy of an import would answer a different
  question than the module asked.
- **Witness:** the rendezvous shape above. **This is the one arm whose correct answer is also the pre-T-6
  answer**, which is why it needs its own case: a mechanism that copied every slot would pass every other
  case in this entry.
- **Floor:** as above.
- **Arbiter:** neither.
- **Status:** implemented — TestAnImportedGlobalStaysSharedAcrossAgents

**Its first injection was a NO-OP, and that is recorded rather than counted as a falsification.** Setting
`off := 0` in `threadGlobals` — "treat imports as definitions" — left the case **passing**, and not
because the case is strong: the module imports its global and defines none, so the loop never runs and
`off` cannot matter. **An injection that cannot reach the code under test reads exactly like a control
that survived.** The injection that does reach it copies the imported slots explicitly, and under that
one the case fails with `parent read 111 ... want 222`.

**The scope claim has its own witness, because a clause's scope can be as unfalsifiable as its body.**
T-6 says *non-shared*, so it stays correct when the shared-everything-threads encoding is accepted; the
claim that the category is **total today** rests on the decoder refusing that encoding.
`TestASharedGlobalIsRefusedByName` witnesses the refusal firing on hand-built bytes for mutability bytes
`0x02` and `0x03` (bit 1 = shared), with `0x00`/`0x01` asserted to decode so the refusals are not
vacuous. Not a litmus case — a decode verdict is not an interleaving.

**The mechanism's measured cost, recorded against the clause rather than only in the ADR.** #807's
forecast of no significant regression was **falsified**: `globalbench` geomean **+1.55% on x86-64**
(`janus.local:measured`, 0 concurrent tasks at submit) and **+1.79% on arm64**. The premise died inside
the slice — the per-(agent, instance) repair restored the branch the design had avoided — and `GetV128`
flips sign between architectures, reported and not explained. [#809](https://github.com/scttfrdmn/burroughs/issues/809)
carries the per-frame resolution behind a trigger.

### T-4 — the per-thread slot


> The engine MUST provide a per-thread slot readable at register-like cost (the `g` register analog),
> stable across host calls and stack switches.

- **Shape:** structural
- **Blocked by:** nothing *for this battery*, and the line this replaces over-claimed. It read
  *"the mechanism landed with ADR 0050 (#514)"*, which a reader takes as T-4 satisfied; what landed was
  the **field's placement**, and `thread.slot` was `//nolint:unused` — neither read nor written — with the
  guest-visible accessor unwritten. **Corrected 2026-09-19 (#807):** ADR 0089 **dissolves** that accessor
  rather than deferring it, because under **T-6** a guest wanting a per-thread slot at register-like cost
  declares a mutable global, which now *is* one. The field is deleted; T-4 keeps register-cost and
  stability, and **T-6 owns the extent** of per-agent global state (T-4's dated append says so in §2).
- **Why no litmus case:** "register-like cost" is a cost claim, and a cost claim's oracle is a benchmark
  rather than an outcome tuple — no interleaving can witness it. The stability half (*"stable across host
  calls and stack switches"*) **is** outcome-shaped, but §7's stack switching does not exist, so the case
  would have half a subject. Registered as **uncovered by this battery**, discharged by ADR 0050's
  measured bill and the single-pointer reach in `internal/interp/thread.go`; when §7 lands, the stability
  half is a case to add in the PR that lands it.

### T-5 — thread exit, join, detach

> A thread **exits** when its entry function returns or traps, and exit is the only termination directed
> at an individual thread: there is no cancel and no kill aimed at one thread. Exit, join, and detach
> semantics are T-5.1–T-5.5 below rather than inherited implicitly from the host OS.

- **Shape:** structural
- **Registration changed when the clause did**, which is the one thing this entry records that no other
  entry has to: the quotation above is the *amended* T-5, and the ellipsis that used to stand in the
  middle of it was not a shortening of the old clause but a span the amendment filled in. An elided
  quotation also cannot be checked — check 3 is a substring test, deliberately, so `…` inside a
  blockquote is unverifiable by construction and read as a paraphrase.
- **Blocked by:** nothing. §10.3 was resolved by Scott's stamp on
  [#12](https://github.com/scttfrdmn/burroughs/issues/12) (ADR 0071), which replaced the deferral with
  T-5.1–T-5.5.
- **What it said while the clause was deferred**, recorded rather than overwritten because a
  pre-registration whose entries can be silently rewritten registers nothing: *"Blocked by: contract
  §10.3, which is Scott's and chat-Claude's to close rather than this battery's. The clause's normative
  content is that the semantics be written down, and they are not written down yet. An allowed-outcome
  set authored now would be this project inventing the semantics in a test file, which is
  decision-before-code inverted. When §10.3 closes, T-5 gets its cases in the PR that closes it."* That
  is the promise this entry now discharges.
- **Why no outcome set:** even now, the five sub-clauses are each a statement about one thread's own
  lifecycle and about what the *host* can observe of it — a join's answer, a retained trap's two
  channels, shutdown's wait — so their oracles are direct assertions on engine API, not allowed-outcome
  tuples over an interleaving. The one clause with a genuine race in it is T-5.4's *"no guest instruction
  executes after shutdown returns"*, whose witness is a counter read after `Close`, and that lives with
  T-5's own tests in the PR that implements them rather than in this battery. Registered as **covered by
  T-5's tests, uncovered by this battery**, so the distinction is on the page rather than inferred from
  a blank.

## §3. Safepoints and preemption

### SP-1 — engine-native preemption

> Preemption is **engine-native**. The engine MUST implement epoch/safepoint checks (loop back-edges
> and call sites) such that a host request `stop(deadline)` brings every guest thread to a safepoint
> within a bounded, configurable interval. The guest runtime MUST NOT need to self-instrument its own
> code generation to be stoppable.

- **Shape:** outcome
- **Blocked by:** #554, and the epoch mechanism itself, which is unwritten.

#### Case `sp1-stop-brings-every-agent-to-a-safepoint-by-the-deadline`

- **Discharges:** SP-1
- **Allowed:** `stop(deadline)` returns within `deadline`, and every one of `N = 8` agents running an
  unbounded loop is reported at a safepoint.
- **Forbidden:** `stop` returning after `deadline`; any agent's per-agent progress counter advancing after
  `stop` has returned, read twice 10ms apart.
- **Witness:** each agent must be *inside* its loop at the moment of the request, which the harness
  arranges by waiting until every agent's counter has advanced at least once. **The loop body is
  arithmetic only, containing no host call** — a guest whose loop called out would be stopped at the
  boundary rather than by an epoch check, so a case that let a host call in would pass without testing
  the clause.
- **Floor:** every run must observe all N counters advancing before the request; a run that does not is an
  instrument fault.
- **Arbiter:** neither — a scheduling claim.
- **Status:** implemented — TestSP1StopBringsEveryAgentToASafepointByTheDeadline

  > Corrected 2026-10-24 (item A of the §4 plan on #10, the chair's third ruling of 2026-10-24). The case
  > landed in #1061 on 2026-10-18 (`internal/interp/sp1_test.go`), built standalone as ADR 0104's ruling 2
  > allowed, and this row went on reading `blocked — #10` for six days. `make blockercheck` could not see it:
  > it asks whether a blocker is still open, and #10 is the battery's own tracking issue, so it stays open
  > until the battery is done. The inverse check, `TestALitmusCaseMarkedBlockedHasNoTestClaimingIt`, now fails
  > a row that reads blocked while a test claims to be its case. It was watched failing on this row first.
  > The earlier re-pointing note is kept below.

  > Re-pointed from #554 (2026-09-16). #554 (T-1's spawn) is closed and T-1 is implemented
  > (`TestNAgentsAreAllParkedInAWaitAtOneInstant`); the mechanism SP-1 needs — Spawn supplying N agents in
  > one world, Stop with a deadline, back-edge safepoint polling (ADR 0059/0067) — is on `main`. So SP-1's
  > blocker is now the same as SP-2/SP-4/H-1/H-3: writing the case (#10), not a missing mechanism. Caught by
  > `make blockercheck`'s first batch run (F1) — a stale `blocked — #554` over a closed blocker.

### SP-2 — a parked thread is at a safepoint

> A thread blocked in a host call or in `memory.atomic.wait` counts as **at a safepoint** for
> stop-the-world purposes, and the engine MUST guarantee it cannot touch guest memory until it re-enters
> through a boundary that observes the stop

- **Shape:** outcome
- **Blocked by:** nothing mechanical, as of #602. Re-pointed twice — #554, then #602 — and this is the
  re-point that runs out of blockers: the witness parks in a blocking host call whose *return path* is the
  thing that writes, and `HostExtern` supplies it, marking the parked thread `blocked` for the call's whole
  duration, which is ADR 0067's `blocked == callers` predicate and therefore SP-2's arrival half. `Spawn`
  supplies the N agents in one `world`, which is why ADR 0062's two-instance vehicle is not needed here and
  would not have served: two instances are two worlds and one `Stop` cannot reach N agents.
  **What remains is writing the case**, which is #10. Whether the case then *witnesses* the clause on these
  mechanisms is the battery's own finding and is not claimed here — a mechanism existing is not a case
  passing, and this document has already recorded once that *"a mechanism arriving is not what satisfies a
  clause"*.

#### Case `sp2-a-parked-agent-touches-no-guest-memory-during-the-stop`

- **Discharges:** SP-2
- **Allowed:** with `N = 4` agents parked in a blocking host call that writes a known naturally-aligned
  word on return, `stop(deadline)` returns, and each of those words still reads its pre-stop value for as
  long as the stop is held.
- **Forbidden:** any of the N words changing while the stop is held. Also forbidden: `stop` reporting fewer
  than N agents at a safepoint, since a parked agent *counts as* at one.
- **Witness:** the host call must be parked, and its return path must be the thing that writes. The harness
  holds the call in the host until after the stop is taken, releases it, and observes that the write lands
  only after the stop is lifted.
- **Floor:** every run must confirm all N parked before the request.
- **Arbiter:** ~~arm64~~ → **neither (re-registered 2026-09-12; ADR-0054 trace, #742 F2).** *SP-2 is **not**
  vacuous — its subject survives — but its arbiter was mis-registered.* The write is on the **host-call
  return path**: it is a **host-side write** to guest memory, which ADR 0054 (governing *guest typed
  instruction* accesses) does not reach, so SP-2 is not stillborn like `b-mm-1`. But its discrimination is
  the **stop protocol**, not a weak-memory reorder: the forbidden outcome is the parked agent's write
  **landing while the stop is held**, which is the re-entry gate failing to observe the stop — observable
  by **value on any architecture** (read the word while stopped; it must hold its pre-stop value), exactly
  like SP-4. "The write becomes visible early" is a protocol violation (the agent ran when it should have
  been held), not an arm64 store-reorder. So the arbiter is **neither** — a scheduling/protocol claim.
- **Status:** implemented — TestSP2AParkedAgentTouchesNoGuestMemoryDuringTheStop

  > Landed 2026-09-16. N=4 agents park in a blocking host call whose return path writes a word; `Stop`
  > returns with all parked (the arrival half), releasing the calls while the stop is held lands no write
  > (leaveBlocked's poll — the re-entry gate, whose own comment cites SP-2 — parks the re-entering agent
  > until Resume), and every write lands after Resume. **Mechanism-covered, test-uncovered before this**
  > (#742's fourth position): the poll was written against SP-2 and cites it, but no runtime test witnessed
  > it at this shape. **Control watched dying**: with leaveBlocked's poll removed, a released-during-stop
  > agent's write landed *during the held stop* (word = writeVal in the sample window, strictly after `Stop`
  > returned and before `Resume`) — the defect signature, not a release race, which is what the control
  > carries here since the pass was near-certain. Both models via CI; arbiter neither (value-observed, no
  > external arbiter).
  >
  > **The case covers the canonical-ABI shape only, and that was grave
  > [#1488](https://github.com/scttfrdmn/burroughs/issues/1488).** Its agents park in `CanonCaller.Blocking` and
  > write *after* `Blocking` returns, behind `leaveBlocked`'s poll. A plain `HostExtern` function runs inside
  > `callHost`'s blocked mark for its whole body and touched guest memory *inside* it, with no gate: preview 1's
  > `poll_oneoff` wrote its event count after its timer, during a held stop. The case below is that shape.

#### Case `sp2-a-plain-host-calls-own-access-waits-out-the-stop`

- **Discharges:** SP-2
- **Allowed:** an agent inside a plain host call (`HostExtern`, dispatched by `callHost`) touches guest memory
  through its `Caller` only while no stop is held. An access the function makes while a stop is held waits
  until `Resume`. The two specimens are `poll_oneoff`'s event count, written after its timer expires during
  the stop, and `fd_read`'s bytes, written after stdin delivers during the stop. Each word reads its
  pre-stop value for as long as the stop is held, and the guest reads the written value after `Resume`.
- **Forbidden:** the word changing while the stop is held. Also forbidden: `Stop` returning while an access
  that passed its gate before the broadcast is still in flight, and a `Close` that ends the round letting the
  access land, or ending the agent as a trap rather than as terminated.
- **Witness:** the stop is taken inside the host call, at `pollOneoff`'s wait seam or inside stdin's `Read`,
  and the delivery comes while it is held. The harness reads the word through the exported memory at the
  place the access waits (`hostTouchWaitsForTest`), then resumes and reads the guest's exit code, which is the
  word as the guest sees it.
- **Floor:** every run must confirm that the access reached its wait (the seam fired) before the word is read.
  A run where it did not is a FAIL that reports the word, not a pass.
- **Arbiter:** neither, for the first case's reason: the forbidden outcome is the gate failing to observe the
  stop, which a value read shows on any architecture.
- **Status:** implemented — TestAPollOneoffEventCountWaitsOutAHeldStop

  > Landed 2026-12-03 ([ADR 0155](decisions/0155-a-host-functions-guest-memory-access-waits-out-a-stop-round-while-its-host-call-is-open-because-a-plain-host-call-holds-its-blocked-mark-across-the-access.md),
  > grave #1488). The `Caller` accessors wait out a round while their host call is open, and `Stop` drains
  > the accesses already past their gate. The sibling witnesses are
  > `TestAnFdReadDeliveredDuringAHeldStopLandsAfterResume` (stdin's bytes), and
  > `TestACloseDuringAWaitingAccessEndsTheAgentAsTerminated` (a `Close` refuses the access, and the agent
  > ends terminated). `TestStopWaitsForAHostAccessAlreadyInFlight` covers the drain. **Control watched
  > dying**: with the gate removed, the event count read 1 and the buffer `0xa5a5a52a` while the stop was
  > held, which is the grave's own signature. With the drain removed, `Stop` returned while a write that had
  > passed its gate was held in flight.

### SP-3 — the timer channel is disjoint from guest sync state

> The engine MUST expose a deadline/timer wake facility as a first-class API whose delivery channel is
> **disjoint from guest-visible synchronization state**. Engine timer machinery MUST NOT write to memory
> locations that guest scheduler notes alias.

- **Shape:** structural
- **Blocked by:** nothing. It read *"the timer facility, which is unwritten"*. Scott's ruling on
  [#1047](https://github.com/scttfrdmn/burroughs/issues/1047) (in session, 2026-12-03) made that false: the
  facility is the existing timer waits. Those are preview-1 `poll_oneoff`'s clock subscriptions, WASI 0.3
  `wait-for` and `wait-until`, `memory.wait`'s timeout, and the host wakes. SP-3 is **discharged** by
  [ADR 0154](decisions/0154-sp-3-is-discharged-by-the-existing-timer-waits-behind-a-census-of-every-engine-timer-site-and-a-held-stop-snapshot-which-pass-once-a-host-calls-own-write-waits-out-the-stop.md),
  behind the control below, which is read two ways:
  - **A census of every engine timer site's delivery:** `TestEveryEngineTimerDeliversOutsideLinearMemory`.
  - **A snapshot of linear memory at a held stop as the timer fires**, one per kind of wake that reaches an agent:
    - `TestNoTimerDeliveryWritesLinearMemoryWhileAStopIsHeld` (`poll_oneoff`);
    - `TestAFutexTimeoutWritesNoLinearMemoryWhileAStopIsHeld` (`memory.wait`);
    - `TestAWaitForTimerWritesNoLinearMemoryWhileAStopIsHeld` (`wait-for`).

  Each control was watched dying under its neuter.

  > **Control watched dying, and what it first found.** The snapshot first failed on `poll_oneoff`: its event
  > count was written while the stop was held. That read SP-3 as a named gap until the chair ruled the write an
  > SP-2 violation (grave #1488), repaired by
  > [ADR 0155](decisions/0155-a-host-functions-guest-memory-access-waits-out-a-stop-round-while-its-host-call-is-open-because-a-plain-host-call-holds-its-blocked-mark-across-the-access.md).
  > The snapshot's pre-registered neuter is that write made to bypass the stop check, and it reads the count
  > changing during the stop, which is the first draft's reading. The census allows the one write a delivery
  > reaches, a plain host call's own `Caller` write, only on a row marked `gated`. Two HTTP-timeout `AfterFunc`
  > sites are named in ADR 0154 as questionable: each one cancels a round trip, and the round trip's goroutine
  > then stores its result off any agent.
- **Why no litmus case:** the clause forbids an *aliasing*, and no interleaving can witness the absence of
  one — a race that never fires is what a conforming engine and a lucky non-conforming one both look like.
  The provenance says as much: the browser host's bell cost a full investigation *on suspicion* of
  aliasing. So SP-3's discharge is a control over the timer path's write set — every address the timer
  machinery writes must lie outside every linear memory — registered here so that landing the timer
  facility without that control is a visible omission rather than an oversight. Its shape's sibling is
  `TestEveryEngineGoroutineIsAtASiteADecisionAuthorises`: a syntactic total over engine code rather
  than a reachability argument.

### SP-4 — stop composes with parked agents

> `stop()` MUST compose with §2: stopping the world with N threads parked in host calls completes
> without waking them.

- **Shape:** outcome
- **Blocked by:** nothing mechanical, as of #602, for SP-2's reasons: the witness's N agents park in a
  blocking host call that records its own wake, `HostExtern` is that call, and `Spawn` puts all of them in the
  one `world` a single `Stop` reaches. Writing the case is #10.

#### Case `sp4-stop-completes-without-waking-parked-agents`

- **Discharges:** SP-4
- **Allowed:** `stop(deadline)` returns within `deadline` with all `N = 4` parked agents still parked — a
  host-side wake counter of `0`.
- **Forbidden:** a wake counter above `0`; `stop` failing to return within `deadline`. **Both halves are
  named**, because an engine that satisfied this clause by waking everybody would otherwise score a pass
  on "completes".
- **Witness:** N agents parked in a blocking host call that records its own wake, plus one agent in a hot
  loop so the stop has something to stop.
- **Floor:** every run must confirm all N parked before the request.
- **Arbiter:** neither — a scheduling claim.
- **Status:** implemented — TestSP4StopCompletesWithoutWakingParkedAgents

  > Landed 2026-09-16. N=4 agents park in a blocking host call, one agent runs a hot loop; `Stop` returns
  > within the deadline (the spinner reaches a back-edge safepoint, the four count as at one) and the wake
  > counter reads 0. **Mismatch finding**: the single-agent `TestStopCompletesWhileAgentParkedInWaitableSetWait`
  > was briefly labelled SP-4's partial producer, but it parks in a guest-called *built-in* (`waitable-set.wait`)
  > — SP-5's shape (whose full case is deferred to #771), not SP-4's host-call shape — and covers none of
  > SP-4's distinctive content. Folding it in would have certified SP-4 with a test for a different clause;
  > SP-4 got its own witness instead. **The wake counter is a measured zero**: it increments only on the
  > blocking select's `ctx.Done` arm (a forced wake), never on the intended `release`, and reads 0 through
  > normal completion — witnessed live by the **control** (adding `t.cancelCtx()` for blocked threads to
  > `Stop`'s loop), which drove it to 4 while the stop was held, the defect signature. Both forbidden halves
  > checked (no wake, and Stop returns). Arbiter neither; both models via CI; race-free under -race.

### SP-5 — stop composes with agents suspended in guest-called built-ins

> An agent suspended in a blocking excursion — whether in a host call under §5 or in a guest-called built-in
> under H-4 — is not executing guest code and is at a safepoint for the purposes of SP-1. `Stop`'s deadline
> is therefore satisfiable while agents are suspended; a suspended agent does not require resumption to reach
> a safepoint, and SP-1's and SP-2's predicates are unaffected.

- **Shape:** outcome
- **Blocked by:** none since 2026-10-26 (#771). It read *"slice 1 — the `gate:async` substrate does not exist
  yet"*; that substrate landed, and this is SP-4's case for the guest-called-suspend category, witnessed on an
  agent suspended in `waitable-set.wait`.

#### Case `sp5-stop-completes-with-agents-suspended-in-builtins`

- **Discharges:** SP-5
- **Allowed:** `stop(deadline)` returns within `deadline` with all `N = 4` agents suspended in a guest-called
  built-in still suspended — no agent resumed to reach the safepoint.
- **Forbidden:** `stop` failing to return within `deadline`; any agent requiring resumption to be stopped —
  which would make async suspension a non-safepoint and STW-under-async unreachable. **Both halves named.**
- **Witness:** N agents suspended in `waitable-set.wait`, confirmed before the request, plus one agent in a
  hot loop so the stop has something to stop.
- **Floor:** every run must confirm all N suspended before the request.
- **Arbiter:** neither — a scheduling claim.
- **Status:** implemented — TestSP5StopCompletesWithAgentsSuspendedInBuiltins

  > Landed 2026-10-26 (#771). The witness is `cmthreads/parked-runner.wasm`: one async-callback task, four Threads
  > parked in `waitable-set.wait` (confirmed under a stop before the request), and a runner Thread counting in a
  > loop. The oracle is the pin, which reads `value 1000`. Stock wasmtime reaches #1045's bug here, so its reading
  > does not count (ADR 0102); a #1045-patched build agrees with the pin, as corroboration only. **Control,
  > watched:** the wait without its `c.Blocking` excursion fails the case 2 of 2 under `-race`, at the first stop
  > after a Thread parks. Both forbidden halves are checked (no wake, and Stop returns within 1s). 10,000 `-race`
  > iterations on darwin/arm64 and 10,000 on janus x86-64 passed, with no failure and no dump.

### SP-6 — a resumed agent sees writes made while the world was stopped

> Writes performed while every agent is stopped — by the stopping agent or by the host between `Stop`
> completing and `Resume` being called — are visible to every resumed agent without further synchronization,
> across the whole of the shared address space, and are ordered before any memory operation the resumed
> agent performs after `Resume` returns.

- **Shape:** outcome
- **Blocked by:** #10 — the case is not yet written; the SP-6 clause itself landed with #743's append, so the
  case is ready to write (no mechanism missing). This is the STW-resume publication edge the threaded tier's
  GC depends on (recon #742, F2), and B-MM-1's landed cases do not witness it.
  *2026-12-22, words kept:* written since, and its **Status** below reads implemented. #10 is shut in the
  open-queue sweep (#1844).

#### Case `sp6-a-resumed-agent-sees-writes-made-during-the-stop`

**Re-registered 2026-09-12 (dated; ADR-0054 trace, #742 F2 — the same recast `b-mm-1` took).** *SP-6 is
**not** vacuous, but its arbiter was mis-registered as arm64 and its read mis-described as "ordinary."* The
write during the stop is by the stopping agent or the host (a GC moving objects) — a **host-side plain
write**, which ADR 0054 does not reach, so it survives. But the resumed agent's read of a guest word is a
typed access, which ADR 0054 makes **SC, not "ordinary"**; the arm64 **value-observation** window at an SC
read is ~zero (`b-mm-2`/#603), so the witness is a **`-race`** verdict — a plain host/GC write during the
stop racing the resumed guest's read when the `Resume` acquire edge is missing — not an arm64 outcome.

- **Discharges:** SP-6
- **Allowed:** no `-race` report on the located pair — a stop-time plain host write to a guest word against
  the resumed agent's read of that word.
- **Forbidden:** a `-race` report on that pair, when the `Resume` acquire edge over the whole address space
  is missing. Silence about the located pair is the pass; a located report is the fail (`b-mm-2`'s framing).
- **Witness:** a **plain host write** to a guest word while the world is stopped (the GC's move, modeled
  host-side); the resumed agent reads that word after `Resume`. The read is a guest typed load — SC after
  ADR 0054, which is why the arm64 value window is ~zero and the oracle is `-race`, not a hardware outcome.
  Same arbiter limit as `b-mm-1`'s recast: `-race` certifies the host boundary has no data race under the
  schedules explored; it does not certify the guest-visible memory model, and a §4 gap surfacing as guest
  heap corruption can coexist with a clean run. Fresh words per round; `R` at the `b-mm-2` scale.
- **Floor:** every round confirms the write landed before `Resume` and the resumed read reached the word,
  so the detector's silence is about a formed pair; fresh words per round.
- **Arbiter:** **`-race` (Go's memory model), both arches — NOT the hardware** (see the limit under Witness).
- **Status:** implemented — TestSP6AResumedAgentSeesWritesMadeDuringTheStop

  > Landed 2026-09-16 as a **STRUCTURAL** guarantee — a stronger outcome than the drafted `-race` case, and
  > established by running. The positive passes under `-race`: N spread words written host-side during the
  > stop are ordered before the resumed guest loads, no located report. But the registered control — *a
  > Resume that omits the acquire edge → a `-race` report* — **does not die**: removing the named edge
  > (`parkAtSafepoint`'s `<-release` / `Resume`'s `close(release)`) leaves the guarantee intact under
  > `-race`, because the edge is carried **redundantly** by the atomic `stopReq` store→load a resuming agent
  > must execute to un-park at all. So the acquire edge is **inherent to how resume works**, not a deletable
  > line. This corrected the drafting above, which named the channel as the sole edge ("the edge is the
  > channel pair"); `safepoint.go`'s comment is corrected in the same change to name both edges and that
  > `stopReq`'s ordering is load-bearing (the #742 tagging-finding class, applied to a comment).
  >
  > **Vs H-1**: both structural, but SP-6 has the stronger witness. H-1 holds by the execution model
  > (goroutine-per-agent), witnessed by an adversary failing to starve. SP-6 holds by the resume path's own
  > synchronization, witnessed **twice** — the positive under `-race`, and the named edge's removal leaving
  > it intact. The only falsifying instrument is a resume that learns of stop-lift without synchronization —
  > a different engine — same class as B-MM-1's hole. `-race` arbiter, both arches, run per case.

## §4. The boundary memory model

### B-MM-1 — the boundary is an acquire/release edge over the whole address space

> Every host→guest transition — host-call return, trap resume, async wake, stack-switch resume — MUST
> constitute an **acquire edge over the entire shared address space** for the resuming agent. Every
> guest→host transition MUST constitute the corresponding release edge.

- **Shape:** outcome
- **Clause status (2026-09-16) — a split, NOT a close. Read per crossing.** B-MM-1 names four host→guest
  crossings, and the amendment on #743 adds `Resume`-after-`Stop`. Their states differ, and "B-MM-1 is closed"
  overreads all of them:
  - **async wake** — witnessed, **structural-by-identity** (the case `b-mm-1-async-wake-is-an-acquire-edge`
    below): the acquire edge *is* the wake delivery, so there is no version of this engine that wakes without
    ordering.
  - **Resume-after-Stop** (the amendment's further crossing) — witnessed at §3 **SP-6** (#779),
    **structural-by-redundancy**: the named channel edge is deletable because `stopReq` carries it too.
  - **host-call return** — an **open hole, no instrument** (the `-race` defeat, #742): its A→B channel is a
    harness flag, nothing on an engine edge to break. *Superseded 2026-10-24: both halves are now witnessed. The
    acquire half is `b-mm-1-a-host-write-is-visible-after-a-host-call-return`, with a host publisher. The
    composed guest→guest message is the re-registered `b-mm-1-message-passing-across-a-host-call-return`, over
    two instances, where ADR 0052's counter is the only edge.*
  - **trap resume** and **stack-switch resume** — **unwitnessed** (stack switching is v2, §7; a trap unwinds
    rather than resuming into a memory-publishing crossing). *Superseded 2026-10-24 by the two registrations
    below (items B and C of the §4 plan on #10, the chair's third ruling of 2026-10-24). The line is kept so the
    earlier "unwitnessed" reading stays visible.*
  - **trap resume — structural, not applicable: the crossing does not exist in this engine.** A trap unwinds
    the call it occurred in, and nothing re-enters the guest at the trapping point. For components, ADR 0105
    goes further: a trap **locks the instance**, so every later call is refused with `ErrInstanceLocked`
    rather than being admitted at all. So there is no host→guest transition that resumes after a trap, and
    no outcome tuple to write. A case built anyway would observe an ordinary call entry and name it a trap
    resume. **Expiry:** the first mechanism that resumes a guest after a trap (a resumable trap, or a
    trap-handler proposal landing behind a gate) reopens this crossing, and it gets a case then.
  - **stack-switch resume — deferred to v2.** The crossing belongs to contract §7, and the engine has no
    stack switching, so there is nothing to resume. **Expiry:** `gate:stack-switching`'s first mechanism
    slice. That slice owes this crossing a case before its flip, as behaviour 4 requires of any default it
    would make. *Superseded 2026-12-09: the case `b-mm-1-stack-switch-resume-on-a-second-agent` below is
    registered under S4 ([#1531](https://github.com/scttfrdmn/burroughs/issues/1531)), and the line is kept so the
    deferral stays visible. On 2026-12-10 the case
    `b-mm-1-stack-switch-to-a-continuation-suspended-on-another-agent` below was registered under E4
    ([#1573](https://github.com/scttfrdmn/burroughs/issues/1573)), for the same crossing reached by `switch`.*
  So structural-by-identity and structural-by-redundancy are two strengths of the same category, and the
  charter carries both — one crossing is closed the strongest way available, one the redundant way, one is an
  open hole, and two are unbuilt. *As of 2026-10-24 the two unbuilt crossings have stated states: trap resume
  is not applicable (it does not exist here), and stack-switch resume is deferred to v2. Each carries its own
  expiry.*
- **Blocked by:** nothing, as of #602. Re-pointed from #554 and then discharged: the witness below passes its
  message through host `publish`/`poll` calls, so spawn was neither necessary (ADR 0062's vehicle supplies the
  two agents) nor sufficient (there was nothing to call), and `HostExtern` is now the thing to call. The
  crossing the case is *about* is on main and counted — `callHost`'s `leaveGuest`/`enterGuest` pair, asserted
  by `TestEveryBoundaryCrossingIsPaired`, which is a **presence** oracle and precisely not this case: it
  witnesses that the edge was established, never that a write before it is visible after it. That gap is what
  the case below is for, and writing it is #10.

#### Case `b-mm-1-message-passing-across-a-host-call-return`

**Re-registered 2026-09-12 (dated; the original registration is kept visible below it, per the discipline
that a pre-registration silently rewritten to match what runs is not a pre-registration).**

***Original registration (superseded — stillborn under ADR 0054, the #603 shape).*** *It read: **Allowed**
`(p,d)` ∈ {`(0,0)`,`(0,1)`,`(1,1)`}; **Forbidden** `(1,0)` (B's `poll` returned 1 but B read the pre-publish
value); **Witness** A **stores** `1` to a naturally-aligned data word (a typed `i32.store`) and calls host
`publish`, B spins on host `poll` and on the first `1` **loads** the data word (a typed `i32.load`); **R =
100_000**; **Arbiter arm64** (`(1,0)` a store-reorder TSO forbids).*

***Why it was insufficient:*** *ADR 0054 (amended #627) makes every aligned **typed word access**
sequentially consistent — a guest has no plain aligned typed store. So A's `i32.store` is an SC store and
B's `i32.load` is an SC load, and `(1,0)` is forbidden by **SC, not by B-MM-1's boundary fence**: an SC
store is globally ordered before A's `publish`, which the floor orders before B's `poll==1`, so B's SC load
must observe it. The forbidden outcome is unreachable, and the watched-dying injection (break the boundary
edge) **cannot fire** — SC already forbids `(1,0)`. A control that cannot be watched dying names nothing.
This is exactly `b-mm-2`'s stillbirth (#603): the value-observation window at SC is ~zero, no `R` closes it.*

- **New registration — the `-race` recast (the `b-mm-2` rescue).**
- **Discharges:** B-MM-1
- **Allowed:** no `-race` report naming the located pair — A's plain `memory.fill` write against B's
  post-`poll` read of the same word. (A report with no located pair, e.g. the host flag alone, is
  instrument noise, not the finding — `b-mm-2`'s rule.)
- **Forbidden:** a `-race` report on that located pair, produced when the host-call boundary's
  acquire/release edge is missing. Framed as the `b-mm-2` cases are: the detector's silence about the
  located pair is the pass, a located report is the fail.
- **Witness:** A writes the data word with a **plain `memory.fill`** (the bulk family is plain at every
  alignment, ADR 0064) then calls host `publish`; B spins on host `poll` and on the first `1` reads the
  word — a race between a plain write and an SC read is still a race, so the plain write is what the
  detector can see. Fresh words per round; `R` at the `b-mm-2` scale (~1000, tuned when written). **The
  arbiter limit (#742, at the case level):** `-race` observes the **host's** memory operations — it
  certifies Burroughs' Go implementation of the boundary has no data race under the schedules explored. It
  does **not** certify the guest-visible memory model, and cannot observe an ordering correct in Go's model
  but violating §4's guarantee to the guest. The failure mode this case exists to catch — a §4 gap
  surfacing as guest heap corruption — is precisely one a clean `-race` run can coexist with. A plain
  carrier plus `-race` is the strongest instrument available here; it is **not** a weak-memory litmus
  discriminating outcomes on hardware.
- **Floor:** every round must observe `poll == 1` and read the published word, so the detector's silence is
  silence about a pair that formed; fresh words per round so round *i*'s write does not race round *i−1*'s
  read (the harness's race, not the engine's).
- **Arbiter:** **`-race` (Go's memory model), both arches — NOT the hardware** (see the limit under
  Witness).
- **`-race` is DEFEATED — RUN, not reasoned (2026-09-12); b-mm-1 is unwitnessed by `-race`.** The recast
  above was built and run under `go test -race`, both host-flag configs (the trace, a finding — NOT a
  subsumption into `b-mm-2`, per the chair):
  - **atomic host flag → `-race` SILENT** even with **no engine boundary edge at all** — the atomic flag's
    own happens-before orders A's fill before B's read, so a broken engine boundary is *equally* silent.
    **The case cannot be watched dying** (this track's law: a control that cannot be watched dying names
    nothing).
  - **plain host flag → `-race` FIRES in the CORRECT (unbroken) case** — two `DATA RACE` reports, the flag
    itself (instrument noise) and the data word. The case **fails when it should pass**.
  - **Root cause (empirical):** `b-mm-1`'s A→B channel is the **host flag — a Go variable, i.e. harness
    synchronization, not an engine boundary mechanism.** `publish` runs on A's goroutine, `poll` on B's;
    neither crosses A→B, so **there is no engine A→B edge to break** (the injection that makes `b-mm-2`
    work). `b-mm-2` works only because the futex notify/wait *is* the engine's channel **and** the clause's
    subject.
  - **So `b-mm-1` is unwitnessed-by-`-race`, and is NOT subsumed by `b-mm-2`** (that would retire a
    registered guarantee and let the battery reach "complete" with zero weak-memory witnesses).
- **RULED (Scott, 2026-09-12): a documented hole — and the hole is this REGISTRATION's, not the
  instrument's.** B-MM-1 as registered here **has no engine-carried A→B channel to instrument**: `publish`
  and `poll` are separately-scheduled host goroutines and the flag between them is *harness*
  synchronization, so there is nothing on an engine edge for a witness to break. `b-mm-2` witnesses *its*
  clause only because the futex notify/wait is **simultaneously the engine's channel and the clause's
  subject**. This diagnosis — not "`-race` couldn't see it" — is the reason; option (a), a real AArch64
  weak-memory value carrier, was ruled *not* pursued because it inherits the identical defect (it still
  needs the host flag to sequence publish/poll) and `#603`'s ~zero value-observation window makes it worse,
  not better. **The guarantee remains registered and UNWITNESSED; it does not become "covered," and the
  battery cannot be reported complete while it stands** — that is the point of a visible hole. This is the
  battery's **first hole** and its **defining limitation**: the host-call-return acquire edge is the
  crossing Go's GC leans on hardest, and no available instrument witnesses it.
- **Reopening condition (this hole's expiry, like S-1's note):** if a future case gives the engine an
  **A→B channel that carries a value across a host-call return** — plausibly the **async tier's subtask
  completion path**, which *is* an engine-carried A→B edge — B-MM-1 becomes witnessable and the hole
  closes. Registered now so the hole does not read as permanent. **Met at the async-wake crossing, 2026-09-16
  — see the case below; this host-call-return crossing stays a hole.**
- *Status until 2026-10-24, kept visible: `blocked — #742` (documented hole, ruled 2026-09-12; the
  host-call-return crossing is unwitnessed by any available instrument — see above. The sibling async-wake
  crossing is discharged by the case below.)*
- **Re-registered 2026-10-24 (the chair's fourth ruling of 2026-10-24): the hole's reopening condition is met, and
  the registrations above are kept as they were.** Scott's 2026-09-14 condition was *"an edge whose publisher AND
  consumer are both guest agents"*.
  - The probe recorded on [#10](https://github.com/scttfrdmn/burroughs/issues/10) found one: ADR 0052's
    package-level counter, which every `enterGuest`/`leaveGuest` `Add`s. With it removed, `-race` reported the
    located pair on darwin/arm64 and on linux/amd64 (janus, pueue task 90). With it live, the run was silent
    (task 89).
  - **What the 2026-09-12 diagnosis got wrong:** the missing piece was not an engine edge but a neutral signal.
    Its host flag decided the verdict itself, ordering the write as an atomic and racing itself as a plain
    variable.
  - **Within one instance there is a second, redundant edge,** in the host-call path's world bookkeeping, so
    only a two-instance case can be watched dying.
- **Discharges:** B-MM-1
- **Allowed:** no `-race` report naming the located pair: A's plain `memory.fill` write in `execMemoryFill`,
  against B's post-return load in `memAccess` at the same address.
- **Forbidden:** a `-race` report on that located pair.
- **Witness:** **two instances over one shared memory.** The publisher instance exports the memory, and the
  consumer instance imports it, so each is its own world.
  - A (the publisher) does `memory.fill` on a fresh word and then calls host `pub`, a guest→host transition.
  - B (the consumer) calls host `sleep`, which waits 20ms and returns (a host→guest transition), then loads the
    word.
  - The signal is the sleep, so ADR 0052's counter is the only happens-before from A's write to B's read.
  - Fresh 16-byte-aligned words per round, R = 40.
- **Floor:** **the sleep is a timing assumption, not an edge.** A round in which B reads before A's fill has
  happened (B reads anything but `0x01010101`) witnessed nothing. It is counted **inconclusive**, never as a pass.
  More than 10% of rounds inconclusive (above 4 of 40) fails the case. With the delay set to 0, all 40 rounds read
  inconclusive and the case failed on the bound.
- **Arbiter:** **`-race` (Go's memory model), both arches. It is not the hardware** (#742, #795).
- **Watched dying:** `enterGuest` and `leaveGuest` emptied produced the located report, `execMemoryFill` against
  `memAccess`, on darwin/arm64 and on linux/amd64. That held for the probe (janus tasks 89 and 90) and for the
  committed case (janus task 102 neutered; task 101 live and clean).
- **Status:** implemented — TestBMM1AMessagePassesAcrossAHostCallReturnBetweenTwoGuests

#### Case `b-mm-1-a-host-write-is-visible-after-a-host-call-return`

**Registered 2026-10-24, under item D of the §4 plan on [#10](https://github.com/scttfrdmn/burroughs/issues/10)**
(the chair's third ruling of 2026-10-24). This is a new case, not a rewrite of the hole above it. The reading it
rests on is recorded on #10.

B-MM-1's first sentence promises *"the resuming agent"* an acquire edge *"over the entire shared address space"*,
and it names no writer. So a host publisher's writes, when ordered before a host-call return, are within its scope.
The clause's second sentence, the release edge at a guest→host transition, is not this case's subject: a host
publisher makes no such transition. So the hole above stays the release half's. *(As of the same day, it no
longer does: the case above was re-registered and built under the chair's fourth ruling of 2026-10-24.)*

- **Discharges:** B-MM-1 (the acquire half, at host-call return)
- **Allowed:** no `-race` report naming the located pair. The pair is the host's plain `memory.write` under
  `Caller.Write`, against the guest's post-return load in `memAccess` at the same address.
- **Forbidden:** a `-race` report on that located pair. As in the `b-mm-2` cases, the detector's silence about the
  pair is the pass and a located report is the fail.
- **Witness:** the guest calls host `wait`. `wait` starts a host goroutine that writes a fresh word through
  `Caller.Write`, then sleeps, then returns. The guest then loads the word.
  - **The signal is a delay, because every other signal decides the verdict itself.** The 2026-09-12 attempt
    failed both ways. An atomic host flag ordered the write itself, so the neuter was silent. A plain flag raced
    itself, so the unbroken case failed.
  - A sleep neither synchronises nor races. That leaves the engine's boundary edge as the only happens-before
    from the write to the read: the write's `leaveGuest` and the return's `enterGuest`, both on ADR 0052's
    package-level counter.
  - Fresh 16-byte-aligned words per round, R = 20.
- **Floor:** every round reads the published value. A round that does not means the publisher wrote after the
  return. Then the write and the read are concurrent in the unbroken engine too, and the round is an instrument
  fault, not a finding.
- **Arbiter:** **`-race` (Go's memory model), both arches. It is not the hardware** (the #742 limit, and #795's).
- **Watched dying:** `enterGuest` and `leaveGuest` emptied produced the located report on darwin/arm64 and on
  linux/amd64 (janus, pueue task 90). The live engine was silent on both, and the floor held (janus task 89).
- **Status:** implemented — TestBMM1AHostWriteIsVisibleAfterAHostCallReturn

#### Case `b-mm-1-async-wake-is-an-acquire-edge`

**The reopening condition met (2026-09-16), closing the async-wake crossing as STRUCTURAL — not as a
discriminated weak-memory witness.** The Q4 ruling (#742, 2026-09-16) settled it: B-MM-1's four crossings are
all host→guest, so the publisher is engine code by definition; "async wake" is named among them, and the
async subtask-completion path is one. The earlier reopening framing that spoke of "both ends guest agents"
imported SP-6's subject into B-MM-1's and was unsatisfiable by construction — corrected on #742, dated,
original visible. This case closes the async-wake crossing ONLY; the host-call-return crossing stays the hole
above (no engine-carried A→B channel — the `-race` defeat stands), and the battery's one *discriminating*
memory-model witness remains B-MM-2. B-MM-1 is certified by construction with a witness, not by discrimination.

- **Discharges:** B-MM-1
- **Allowed:** `run` returns `0xF` (all four spread words seen across the async wake) with no `-race` report —
  the host writes ordered before the resumed guest's loads by the wake edge.
- **Forbidden:** any spread-word bit clear (the resumed agent read a stale, pre-write value across the wake),
  or a `-race` report on the host-write/guest-read pair. The failing bit names which spread word was stale.
- **Witness:** `TestBMM1AsyncWakeIsAnAcquireEdgeOverTheAddressSpace` (internal/component, the real slice-1
  async machinery, fixture `async-wake-bmm1-synth.wasm`). A guest async-lowers a blocking call and parks in
  `waitable-set.wait`; the host writes four words spread low/mid/high across the page (0x100/0x4000/0x8000/
  0xF000, disjoint sentinels) while the agent is parked, then resolves the subtask (the async wake). The agent
  resumes, reads the four with guest typed loads, and returns a match mask — `0xF` iff all four were seen.
- **Scope is SAMPLED, not whole — say which.** The clause is the *entire* shared address space; the witness
  **samples** it at four named points — `0x100` (low), `0x4000` and `0x8000` (mid), `0xF000` (high) across the
  64KiB page — and does not cover every address (no finite test can). The test's name says "over the address
  space"; the accurate claim is *this named four-point sample of it*, and that is the claim of record, not the
  name. A stale word at any sampled point clears its mask bit and fails the case; an unsampled address between
  them is not observed.
- **Structural-by-IDENTITY — a stronger sub-kind than SP-6's structural-by-redundancy.** SP-6's acquire edge
  was carried *redundantly* (a deletable channel, `stopReq` behind it), so its named-edge-removal control
  passes by falling back to the other carrier. This crossing's acquire edge is **identical to the wake
  delivery**: the parked guest resumes by receiving on the set's `wake` channel, and a Go channel close
  happens-before its receive, so waking IS the acquire over everything the waker wrote before the close.
  **There is no version of this engine that wakes without ordering** — the two are the same operation. Both
  are structural, and the charter should carry the distinction: SP-6 by redundancy, this by identity. The
  falsifying instrument is a wake path that delivers WITHOUT a happens-before edge — a plain flag polled
  without synchronization, i.e. a different engine.
- **The named-edge-removal control does NOT apply here — and that is the finding (RUN, not reasoned).** Two
  edges carry the ordering (the `wake` channel close→receive; asyncHandles' mutex, which the engine comments
  named). Neither can be removed to leave the other cleanly witnessing the guest-memory edge, because both are
  load-bearing for the wake itself: (a) **wake channel removed + the guest forced to genuinely park → the
  invoke TIMES OUT** (the parked guest is never notified) — the channel is the resume, its removal breaks the
  mechanism (the SP-6 compound-control stop-condition; the broken injection is not landed); (b) **the mutex
  removed from `onResolve` → `-race` FIRES on the subtask/handle-table struct** (`st.state`/`st.resolved`,
  `pendingEventLocked`'s reads) — a Go-struct race, a confound, not the guest-memory edge. Both *confirmed by
  running*. So the pass is examined by the identity above (the wake IS the acquire), not by a control that
  dies; the engine comments naming only the mutex are corrected to name both edges (`async_waitset.go`,
  `async_lower.go`), as SP-6 corrected `safepoint.go` — the #742 tagging-finding class, applied to a comment.
- **Floor:** every run must take the blocking arm (the impl defers; the lowered call returns a subtask, not
  `RETURNED`), so the async-lower → `waitable-set.wait` → resume round trip is real and the wake is exercised,
  not shortcut by an inline resolution; and all four spread words are read, so the mask is defined over four
  observations rather than a subset.
- **Arbiter:** **`-race` (Go's memory model), both arches** — as B-MM-1's recast is, and for the same limit
  (`-race` certifies Burroughs' Go implementation of the edge, not the guest-visible weak-memory model).
- **Status:** implemented — TestBMM1AsyncWakeIsAnAcquireEdgeOverTheAddressSpace

#### Case `b-mm-1-stack-switch-resume-on-a-second-agent`

**Registered 2026-12-09, under S4 of the v0.19.0 plan ([#1531](https://github.com/scttfrdmn/burroughs/issues/1531)),
before its witness is written.** It answers the deferral above, *"stack-switch resume — deferred to v2"*, whose expiry
was `gate:stack-switching`'s first mechanism slice. The mechanism is
[ADR 0164](decisions/0164-a-continuation-is-a-fiber-on-the-heap-that-one-swap-installs-and-one-shot-is-a-generation-compare-and-swap.md).
Its (i) names the crossing's edge: the suspend's store to the continuation's state word is the release, and the
resume's compare-and-swap is the acquire. It also says no shared table is needed, because the agents of one instance
share its tables.

**The reference needs a carrier, and the carrier is an edge too.**
- A continuation reference exists only after the suspend, on the suspending agent. So it reaches the resuming agent
  through a table slot, which the guest writes after the suspend and the resumer reads before the resume.
- A slot is a plain access, so the guest must order it. This case orders it with an atomic flag.
- **Any race-free carrier orders the suspender's earlier writes before the resumer's later reads**, by program order
  and the carrier's own edge. So the state word's edge is redundant with the carrier, and **the memory half is
  structural-by-redundancy**, like SP-6's crossing. The removal of the named edge is registered below as expected
  *silent*, to be run rather than reasoned.
- **The half that discriminates is one-shot:** two resumes racing on one reference, where only the compare-and-swap
  decides which one runs.

- **Discharges:** B-MM-1 (the stack-switch resume crossing), with contract §7 S-4 applying it to stack switches.
- **Allowed:** in every round of the first half, the resume on agent B returns the word agent A filled before its
  suspend. In every round of the racing half, exactly one of the two resumes returns that word, and the other traps
  `continuation already consumed`. There is no `-race` report.
- **Forbidden:** any of these:
  - a resume on B that returns anything but the filled word, which would mean B read a pre-suspend value across the
    resume;
  - in the racing half, both resumes returning, or neither;
  - any `-race` report.
- **Witness:** one instance with a shared memory and a table of `(ref null $k)`, decoded with
  `gate:stack-switching`, GC, exception handling and threads on.
  - Agent A invokes `publish`. A fresh continuation fills a fresh 16-byte-aligned word with a plain `memory.fill`
    and suspends. A's handler stores the reference in a fresh slot and sets that slot's flag with
    `i32.atomic.store`.
  - In the first half, agent B, a second agent of the same instance, spins on `i32.atomic.load` of the flag. It then
    reads the slot and resumes the reference, and the continuation loads the word on B and returns it.
  - In the racing half, two agents spin on one slot's flag, and both resume the same reference.
  - R is 200 rounds per half, to be tuned when written.
- **Floor:** every resumer observes its flag and reads a non-null reference before it resumes, so every round forms
  the crossing.
  - Whether the two racing resumes overlap is not observed, and the compare-and-swap must decide either way.
  - The second neuter below is what shows the overlap happens often enough for the half to discriminate.
- **Arbiter:** the outcome above, plus **`-race` (Go's memory model), both arches**. It is not the hardware (#742,
  #795).
- **Watched dying, registered before the witness:**
  1. **The state word's edge removed**, on the first half only: the word becomes a plain field behind the same
     three methods, so the suspend's store and the resume's compare-and-swap are plain accesses. **Expected
     silent**, because the guest's flag still orders the fill before the load. It is recorded as the
     structural-by-redundancy reading.
  2. **One-shot broken:** the resume's compare-and-swap is replaced by an atomic load and an atomic store. **Expected
     to fail the racing half**, by both resumes returning in some round, or by a `-race` report on the fiber they
     would then share.
- **Watched dying, run (2026-12-09), against the two registrations above.** Both came out as registered.
  1. **The state word made plain:** the first half stayed silent under `-race`, 3 of 3 runs on darwin/arm64. That is
     the structural-by-redundancy reading, run.
  2. **One-shot broken:** the racing half failed 3 of 3 runs without `-race` on darwin/arm64, with both resumes
     running, or the two resumers sharing one fiber. It also failed 3 of 3 runs on linux/amd64 (janus `build`, pueue
     task 354). Every `-race` run reported races, the first written in `swapFiber` under `resume`.
  R stays at 200. The neutered racing half failed by round 41 in every run that named a round.
- **Status:** implemented — TestBMM1AStackSwitchResumeOnASecondAgentSeesTheSuspendersWrites

#### Case `b-mm-1-stack-switch-to-a-continuation-suspended-on-another-agent`

**Registered 2026-12-10, under E4 of the v0.20.0 plan ([#1573](https://github.com/scttfrdmn/burroughs/issues/1573)),
before its witness is written.** The case above witnesses the crossing a cross-agent `resume` makes. A cross-agent
`switch` is the crossing goroutine migration needs (G1, [#1533](https://github.com/scttfrdmn/burroughs/issues/1533)):
an M is an agent, and a goroutine parked on one M is switched to from another. Nothing witnesses it.
- `switch` reaches the crossing by a different path from `resume`. It suspends the running computation and installs
  its target in one step, with no handler code between them.
- [ADR 0164](decisions/0164-a-continuation-is-a-fiber-on-the-heap-that-one-swap-installs-and-one-shot-is-a-generation-compare-and-swap.md)
  (i)'s edge holds for it by construction: the suspending `switch` stores the state word of the computation it
  suspends, which is the release, and a later `switch` to that reference claims it with its own compare-and-swap,
  which is the acquire. That compare-and-swap is `switchTo`'s, not the one `resume` makes.

**The shape is the one the fork will emit, hand-written in WAT.** The fork's design is D7's to decide
([#1575](https://github.com/scttfrdmn/burroughs/issues/1575)); this case asks only the engine, in this shape:
- each agent's root `resume`s a fresh continuation under `(on $sw switch)`, as the fork's per-agent root will;
- one continuation type, `$ks`, of `[(ref null $ks)] -> [i32]`, and one tag `$sw` of `[] -> [i32]`, so a `switch` hands
  its target the switcher's reference and answers the reference it is later switched back with;
- the references travel through a plain instance table every agent reaches (ADR 0164 (i)), behind an atomic flag per
  slot.

**Each round's flow.**
- **On agent A, `park`:** the root runs `$g`, which fills a fresh 16-byte-aligned word with a plain `memory.fill` and
  then `switch`es to a fresh scheduler continuation. The scheduler receives `$g`'s reference, stores it in a fresh
  slot, raises the slot's flag with `i32.atomic.store`, and returns, which ends A's root.
- **On agent B, `steal`:** B spins on the flag with `i32.atomic.load`. It then runs its own root continuation, which
  reads the slot and `switch`es to `$g`. `$g` continues on B, loads the word, and returns it, which ends B's root.

**The memory half is structural-by-redundancy, as in the case above.** The flag orders A's fill before B's load by
program order and its own edge, so the state word's edge is not the only one. The neuter below that removes it is
registered as expected *silent*, to be run rather than reasoned. **The racing half discriminates**: two agents switch
to one reference, and only `switchTo`'s compare-and-swap decides which one runs it.

- **Discharges:** B-MM-1 (the stack-switch crossing, by `switch`), with contract §7 S-4 applying it to stack switches.
- **Allowed:** only these, in every round of each half:
  - in every round of the first half, `steal` on B returns the word A filled before its `switch`;
  - in every round of the racing half, exactly one of two `steal`s on one slot returns that word, and the other traps
    `continuation already consumed`;
  - in every round of the stop half, `Stop` returns nil within its deadline with `$g` suspended in its slot and B
    spinning in the guest, the stop counts one caller and one parked, and after `Resume` the round completes as in
    the first half;
  - no `-race` report.
- **Forbidden:** any of these:
  - a `steal` that returns anything but the filled word, which would mean B read a pre-switch value across the
    crossing;
  - in the racing half, both `steal`s returning the word, or neither;
  - a `Stop` that errors, or a round that does not complete after `Resume`;
  - any `-race` report.
- **Witness:** one instance with a shared memory and a table of `(ref null $ks)`, decoded with `gate:stack-switching`,
  GC, exception handling and threads on.
  - The first half runs `park` on A and then `steal` on B, R rounds, a fresh slot and word each.
  - The racing half runs `park` on A and then two `steal`s on one slot, on two agents.
  - The stop half runs `park` on A to completion, so `$g` is suspended in its slot. Then B runs `stealGated`, which
    raises an arrival word with an atomic store and spins on the slot's gate. With B's arrival read, the test calls
    `Stop`, reads the counts, calls `Resume`, and opens the gate. B then switches to `$g` as in the first half.
  - R is 200 rounds per half, to be tuned when written.
- **Floor:** every round forms the crossing it is about:
  - every `steal` observes its flag and reads a non-null reference before it switches, so every round forms the
    crossing;
  - whether the two racing `switch`es overlap is not observed, and the compare-and-swap must decide either way; the
    second neuter below is what shows the overlap happens often enough for the half to discriminate;
  - in the stop half, `park` has returned and B's arrival has been read before `Stop` is called, so the stop lands
    with B in the guest and a suspended continuation in the table, rather than before either exists.
- **Arbiter:** the outcome above, plus **`-race` (Go's memory model), both arches**. It is not the hardware (#742,
  #795).
- **Watched dying, registered before the witness:**
  1. **The state word's edge removed**, on the first half only, as in the case above: the word becomes a plain field
     behind the same three methods. **Expected silent**, because the guest's flag still orders the fill before the
     load. It is recorded as the structural-by-redundancy reading.
  2. **`switchTo`'s one-shot broken:** its compare-and-swap is replaced by an atomic load and an atomic store, and
     `resume`'s is left alone. **Expected to fail the racing half**, by both `steal`s returning in some round, or by a
     `-race` report on the fiber they would then share.
- **Forecast: no engine change.** If the witness fails with the engine as it is, that is a missing mechanism, and
  ADR 0164 is amended before any repair.
- **Watched dying, run (2026-12-10), against the two registrations above.** Both came out as registered, and the
  forecast held: the witness passed on its first run with no engine change, and 3 of 3 `-race` runs were silent.
  1. **The state word made plain:** the first half stayed silent under `-race`, 3 of 3 runs on darwin/arm64. That is
     the structural-by-redundancy reading, run.
  2. **`switchTo`'s one-shot broken:** the racing half failed 3 of 3 runs without `-race` on darwin/arm64. Two
     panicked in the frame loop, and one failed at round 26 with `steal` leaving no value on the stack, each a shape
     of two agents running on one fiber. Every `-race` run reported races, the first in `swapFiber`.
  Neither neuter was run on linux/amd64; CI runs the witness itself on both architectures. R stays at 200.
- **Status:** implemented — TestBMM1AStackSwitchToAContinuationSuspendedOnAnotherAgentSeesItsWrites

### B-MM-2 — a wake synchronizes every write, not the futex word

> A wake delivered to a waiting agent MUST synchronize **all** writes that happened-before the wake on
> the waking agent — not only the futex word. "The notified word only" is expressly non-conforming.

- **Shape:** outcome
- **Blocked by:** nothing, and both cases are landed —
  [#628](https://github.com/scttfrdmn/burroughs/issues/628) for the named one against the witness amended
  below, [#631](https://github.com/scttfrdmn/burroughs/issues/631) for the second. Neither ever waited on the
  multiple-memories gate, and this line said the second one did until [grave
  #630](https://github.com/scttfrdmn/burroughs/issues/630); what #631 turned out to be was the vehicle's
  `Features` literal becoming a parameter and its identity assertion running index by index.
- **Amended:** 2026-09-04, discharging [#603](https://github.com/scttfrdmn/burroughs/issues/603). The witness,
  the outcome set, the floor and the arbiter all changed, and **what was wrong was the clause reading, not the
  numbers** — see *What was wrong about the reading* below, which ADR 0055 requires an amendment to state.

#### Case `b-mm-2-sibling-field-after-wake`

This is the case the contract names by hand, and D20 is its provenance: on the browser host,
`Atomics.notify` establishes happens-before for the notified word only, and a sibling field's store can lag
the woken agent's resume even when the read occurs under a freshly acquired lock.

- **Discharges:** B-MM-2
- **Allowed:** **no race report naming the sibling extent.** The observation is the Go race detector's
  verdict over the pair *(A's write to the sibling, B's read of it after waking)*, and the conforming
  observation is its silence about that pair. The value tuple survives as the weaker half and is the floor
  below, not the verdict.
- **Forbidden:** a report whose two halves are A's sibling write and B's post-wake sibling read, **at an
  address inside the sibling extent**. Located rather than counted, because the injection that watches this
  case die is itself racy and produces a second report about its own flag — *a report with no located pair
  is the instrument's noise, not the engine's finding*. A round in which B's wait returns anything but
  woken is an instrument fault under an infinite timeout, per the floor.
- **Witness:** A `memory.fill`s `1` over a naturally-aligned 4-byte sibling extent — a **plain** guest
  write, which after ADR 0054 the bulk family is the only guest-reachable source of — and then notifies. A
  **never stores to the futex word at all**: each round uses a fresh 16-byte-aligned pair, and a fresh word
  holds `0`, which is the value B waits for. B waits on the futex word for `0`, wakes, and loads the sibling
  once. B is inside the wait before the notify, arranged by the host-side arming spin (`litmusArmed`), which
  observes strictly *before* A's write and so runs B→A — the opposite direction from the edge under test.
  Fresh addresses per round are load-bearing rather than tidy: with one reused pair, round *i*'s fill races
  round *i−1*'s read and the detector reports the **harness's** race. `R = 1000` rounds.
- **Floor:** every round must report `r == 0`, and every round must read the published sibling value.
  Both halves are structural rather than statistical — a fresh word cannot be not-equal, and the fill
  precedes the notify in A's program order — and they are asserted anyway, because **the detector's silence
  is informative only if the two accesses landed on one address**, which is exactly what the published value
  establishes. `R` is reported; it is not a window budget.
- **Arbiter:** **both architectures, and the arbiter is Go's memory model via `-race`** — not the hardware.
  This is the one §4 case that does *not* rest on arm64 discriminating, because the defect it forbids is a
  missing happens-before edge in the host language rather than a reordering some machine performs. That
  makes it the strongest arbiter in this document and the reason the case was worth re-registering rather
  than retiring: `-race` owes nothing to our reading of the contract.
- **Status:** implemented — TestAResumedAgentSeesASiblingFieldWrittenBeforeTheNotify

#### What was wrong about the reading

ADR 0055 requires an amendment to say this rather than only to make the edit. **The original outcome set
assumed a plain aligned guest store existed to carry the witness, and ADR 0054 had removed it.** The
witness's `i32.atomic.store` to the futex word is sequentially consistent (ADRs 0051/0054), so the release
edge lived in the guest program rather than in the engine's wake — #603 measured that directly, with the
engine's wake edge deleted by hand: **2,000,000 rounds, zero `(0,0)`**. The clause was being tested against
an edge the guest supplied.

Three consequences, and the third is the one that changed the instrument rather than the numbers:

1. **A bigger `R` was never the repair.** #603's interpreter-free positive control measured the phenomenon
   at about 6 × 10⁻⁷ per round with *zero* distance between the flag and the read, while the interpreter
   interposes microseconds of dispatch against a nanosecond window. No achievable `R` reaches an expected
   count of 1, so the value-tuple oracle is unavailable at any budget — a finding about the channel, not
   about the sample size.
2. **The old floor measured the wrong event.** *"At least 80% of rounds report `r == 0`"* was satisfied by
   **every** round of the injected run, so it certified that the wake happened and said nothing about
   whether the visibility window was exercised. The floor above replaces it with the premise the new verdict
   actually needs: address identity.
3. **The oracle was already in this document, one clause up.** B-MM-3's second half writes plainly *on
   purpose* — *"routing it through `memory.write` would leave two atomics and a detector with nothing to
   say"* — and reads its verdict from `-race`. B-MM-2 had the same problem and a solution sitting beside it;
   *lessons are indexed by shape, not by file*, and re-deriving this one cost #603's two-million-round run.
   Where a value comparison needs a 6 × 10⁻⁷ event, the detector's happens-before check answers **per round
   and deterministically**, which is why `R` falls from 100 000 to 1000 and is now about schedule diversity
   rather than about hitting a window.

**The feasibility of this witness was probed before it was registered, and that ordering is a partial spend
of what ADR 0055 buys.** Two arms on darwin/arm64, 200 rounds, ADR 0062's vehicle, probe deleted rather than
committed: the conforming engine produced **no report**, every round woken and every sibling read published;
with `notify`'s channel send and `wait`'s receive replaced by a plain unsynchronised `bool`, the detector
**reported the pair** — the write in `internal/interp/bulk.go:execMemoryFill` against the woken agent's
load in `internal/interp/memory.go:memAccess`, one address, two goroutines. What the probe did
*not* do is choose the verdict: the forbidden outcome is the negation of the clause's own words, and `R`
follows from the detector being deterministic. The distinction is worth stating because it is the only thing
separating a registration from a fit, and because a probe that goes unmentioned is indistinguishable from
one that was never run.

**The carrier is an open finding, and this case goes vacuous silently if it is repaired.** The sibling write
is plain only because `memory.fill` is
([#627](https://github.com/scttfrdmn/burroughs/issues/627)). Route the bulk family through the atomic regime
and the detector has two atomics and nothing to report, while this case keeps passing — the *subject
dissolves and the control does not notice*. #627 carries the mirror obligation, and #628 owes the coupling in
the test's own comment; it is recorded in three places because no instrument's domain spans them.

#### Case `b-mm-2-the-sibling-lives-in-a-second-shared-memory`

- **Discharges:** B-MM-2
- **Allowed:** as `b-mm-2-sibling-field-after-wake` — no race report naming the sibling extent — with the
  sibling extent in a *different* shared memory from the futex word.
- **Forbidden:** a located report on that extent, for the named case's reason plus the reason this case
  exists separately: the clause says *all* writes, and a per-memory edge would satisfy the named case while
  publishing nothing about a second memory.
- **Witness:** identical to the named case as amended — a plain `memory.fill` over the sibling extent, no
  store to the futex word, fresh pairs per round — over a module with two shared memories, the sibling
  extent in the second. Registered as its own case because the clause says *all* writes while D20's shape is
  same-memory: an engine could establish a per-memory edge, pass the named case, and still publish nothing
  about a second memory. `R = 1000` rounds.
- **Floor:** as amended above — every round woken, every round reading the published value, both structural
  and both asserted.
- **Arbiter:** as amended above — **both architectures, via `-race`.** The per-memory-edge defect this case
  exists for is a missing happens-before edge like the named case's, so the detector reaches it too.
- **Status:** implemented — TestAResumedAgentSeesASiblingFieldInASecondSharedMemory

  It inherits the amendment above rather than the three findings that prompted it, since its witness is
  *"identical"* and the named case's witness changed.

  **Two premises this case cannot argue, so it reads them.** The registered witness leaves the sibling
  extent's *address* free, and the implementation puts it at the same offset as the futex word — one number
  naming two locations, which is what a second memory is. That makes every assertion in the case
  indifferent to a memory index dropped anywhere between the text and `execMemoryFill`: the fill and the load
  would agree with each other in memory 0 and the case would be the named one wearing a second memory's name.
  So each round reads both memories back — memory 1 holds the published byte, memory 0's word is still the `0`
  the waiter matched — and the vehicle asserts the two memories are distinct objects, which is a claim about
  `allocate` rather than about the linker. Watched die by three separate injections, one per assertion.

  **This row's previous blocker was wrong twice, which is [grave
  #630](https://github.com/scttfrdmn/burroughs/issues/630).** It read *"blocked — #628, and the
  multiple-memories gate"*. The gate half names a `binary.Features` bool **the harness already sets** — the
  vehicle decodes with `Threads: true` for the same reason — so a proposal's default has never been what a
  battery case is blocked on, and a two-shared-memory module with an explicit-index `memory.fill` and a
  `memory.atomic.notify` builds today. That is grave #606's shape one document down: *a blocker that names a
  proposal gate is a claim about the harness, not about the default*, and #607's five re-derived blockers
  missed this one because that sweep was keyed on `Spawn` rather than on the shape. The #628 half was
  forbidden by #628's own body — *"so the row's blocker does not silently become this number"* — and would
  have become a `blocked` row citing a closed issue the moment the named case landed.

### B-MM-3 — no engine lock across a resume

> The engine MUST NOT hold engine-internal locks across a guest resume, and MUST NOT resume a guest
> agent in a state where a previously acquired guest lock is held without the acquire edge of B-MM-1
> having been established.

- **Shape:** structural
- **Blocked by:** nothing.
- **Why no litmus case:** the clause forbids a *state at the moment of resume*, and an interleaving that
  happens not to deadlock is indistinguishable from a resume that never held a lock. **B-MM-3 adds no
  outcome tuple of its own**, and that survives the change below unchanged, because it is a fact about
  what an outcome tuple can witness rather than about how many locks exist.

- **The `sync` prohibition has been relaxed, and this is the entry that said it would be written here.**
  The original text discharged the clause with `TestNoSyncPrimitiveIsUsedInEngineCode`, *"a total over
  engine code — no `sync` import at all, so there is no lock to hold across anything"*, and closed with:
  *"if the `sync` prohibition is ever relaxed, this entry is where the case it would then need must be
  written."* It was relaxed by **[#515](https://github.com/scttfrdmn/burroughs/issues/515)**, whose
  stop-the-world state needs a mutex, and the tripwire fired on it — correctly, since the first draft of
  `Resume` closed the release channel under a deferred unlock and `close` *is* the guest resume.

  What discharges the clause now is two instruments rather than a total over an empty set:

  - **First half — no lock held across a resume:** `TestNoEngineLockIsHeldAcrossAChannelOperation`, still
    structural, still repo-wide and unexempted. It asserts that a critical section contains **no channel
    operation at all** — a `close` is the resume, a receive is a deadlock rather than a violation, and a
    send is the same hazard resting on a buffer-size argument that SP-4's dynamic membership would
    falsify. The interval is syntactic and deliberately over-reports.
  - **Second half — the acquire edge on the resume:** `TestAResumedGuestSeesAHostWriteFromTheStop`, which
    is behavioural and runs the clause's own sequence — guest in a loop, host stops it, host writes guest
    memory while it is parked, host resumes, guest observes the write. `-race` is the authority and the
    returned value is the weaker half. The host store is a **plain** byte store on purpose: ADR 0054 made
    aligned guest accesses atomic, so routing it through `memory.write` would leave two atomics and a
    detector with nothing to say, whether or not any edge existed.

  So the overlap with `b-mm-1-message-passing-across-a-host-call-return` is now a *second observation* of
  B-MM-1 at a different boundary rather than a borrowed one, and it is still not a new tuple.

### B-MM-4 — publication semantics are documented, default sequentially consistent

> Each host call's memory-publication semantics MUST be documented in its signature. The default, absent
> annotation, is sequentially consistent.

- **Shape:** structural
- **Blocked by:** nothing.
- **Why no litmus case:** the normative content is a documentation requirement plus a default, and no race
  can witness whether a signature carries a comment. The default's *behaviour* is
  `b-mm-1-message-passing-across-a-host-call-return`, which observes exactly the sequentially consistent
  boundary an un-annotated host call promises. The documentation half is discharged at
  `internal/interp/boundary.go`, whose comment states the default and where it is established; the
  per-host-call annotations arrive with the host-call surface, **which has now landed** (#602, ADR 0069).
  Registered so that a host call landing without its annotation is a visible omission — and the first one
  landed **unannotated**, which is the *conforming* outcome rather than the omission this row watches for:
  the clause's own default is sequential consistency absent annotation, `callHost`'s pair is sequentially
  consistent, so silence is the correct annotation and saying so in a `// Publication:` line would be
  stating the default. The same holds of `Caller.Read` and `Caller.Write` (the #651 ruling). The row stays
  registered because what it is aimed at is the *first* boundary call whose publication semantics are
  weaker than SC, and there is still none.

### B-MM-5 — the guarantees are testable

> These guarantees are **testable**: the conformance suite (§9) MUST include a litmus battery for
> boundary edges — including the sibling-field-after-wake case — run on both a TSO and a weakly-ordered
> platform.

- **Shape:** structural
- **Blocked by:** nothing, as of #628. The clause asks for a litmus battery *including the
  sibling-field-after-wake case*, so the case it names by hand is what gated it, and that case is now
  implemented above with a `-race` verdict on both architectures. Two earlier readings of this line were
  wrong in opposite directions and both are worth keeping: `blocked — #554 and #543` described **the
  mechanism's absence**, and a mechanism arriving is not what satisfies a clause about coverage; `blocked —
  #628` was right about the gate and outlived it.

  **What would make a discharge here an over-claim is the plural in *"boundary edges"***, so the reading is
  stated rather than assumed: the clause requires the suite to *include a battery* covering them and to
  include one case by name. It does not require every §4 row to be landed — read that way, B-MM-5 could only
  ever discharge last and would be a proxy for the whole of §§2–5 rather than a coverage requirement, which
  is a clause standing in for its neighbours. §4's own remaining rows say what is still owed on their own
  lines: B-MM-1's case and B-MM-4's host-call annotations, both of which were owed to #602 and are now owed
  to #10 — the surface landed, the case and the first `// Publication:` annotation did not. B-MM-4's default
  is *satisfied* by silence, so the host call landing unannotated is conforming rather than owed; what is
  owed is the first call that needs the annotation having one.

  **What the narrow reading costs, and where the obligation went.** Scott's affirmation of it came with a
  caveat to record at this site, and it is this: **B-MM-5 was the only clause-level pressure toward the
  remaining nine of eleven registered cases.** Read plurally it would have held this row open until the last
  of them landed; read narrowly it discharges on one, and the pressure toward the other nine now lives
  **wholly in [#10](https://github.com/scttfrdmn/burroughs/issues/10)**, whose completion is bounded by the
  cases registered in this file. Nothing in §§2–5 forces them individually. So #10 is not a tracking issue
  here but the whole of the forcing function, and a reader who finds every §4 row discharged should check the
  case list rather than the clause list. Stated at the discharge because *completion quietly loses its
  forcing function* otherwise — the narrow reading is right about what the clause says and silent about what
  used to be true while it was open. (Scott's order, reviewing the slice that discharged this row. Given in
  session and held by no artifact — #632's thread is empty, so it is repeated here rather than cited, and
  being recorded by the actor it was given to is not provenance either: *durability is not independence*, so
  the commit carrying it is `Ratio-Class: carried`.)

  **This clause is why B-MM-2 was re-registered rather than reclassified.** The obvious reading of #603's
  findings is that no interleaving can witness B-MM-2 in this engine, which would make it `structural` — and
  that reading is foreclosed here, in normative text: §4 B-MM-5 requires the suite to *include* the
  sibling-field-after-wake case, so discharging B-MM-2 by deleting the case it names would discharge one
  clause by falsifying another. A closure condition must not retroactively unmake a stamped requirement,
  which is `CLAUDE.md`'s phase-ladder shape one level down. The `-race` oracle is what let both clauses stay
  true at once; had it not existed, the honest move would have been a `type:contract` question for Scott, not
  a shape field edited to fit.
- **Why no litmus case:** the clause's subject is this file and the suite it describes, so a case
  discharging it would be a suite testing its own existence. Its three named requirements are checked where
  each can be: the battery's existence and the sibling-field-after-wake case by
  `b-mm-2-sibling-field-after-wake` above, and *"run on both a TSO and a weakly-ordered platform"* by the
  CI matrix, which already builds and tests on `ubuntu-24.04` (amd64, TSO) and `ubuntu-24.04-arm` (arm64,
  weakly ordered) on every push. **The clause is satisfied by the suite property, not by a row**, and the
  row that would claim otherwise is the vacuous kind.

## §5. Blocking host calls

### H-1 — a blocking host call blocks its thread only

> A blocking host call blocks **its thread only**. No global loop, no starvation of sibling agents, no
> requirement that the guest reach an event-loop turn for siblings to make progress.

- **Shape:** outcome
- **Blocked by:** nothing, as of #602. Re-pointed from #554 and then discharged: the clause's subject *is*
  the blocking host call, so no vehicle for the agents could ever have unblocked it, and ADR 0069's ruling
  that blocking is *unconditional* — no opt-in flag — is what makes the clause's subject exist rather than a
  mode of it. Writing the case is #10.

#### Case `h1-a-parked-agent-does-not-starve-its-siblings`

- **Discharges:** H-1
- **Allowed:** with agent A parked in a blocking host call for a held interval `T = 100ms`, sibling agent
  B's progress counter advances — any nonzero advance.
- **Forbidden:** B's counter advancing zero times over `T`. The clause's content is that A's park does not
  require an event-loop turn for B to run, so **zero is the whole failure and a merely slow B violates
  nothing here.** B's advance count is reported on every run, so a collapse toward zero is visible before it
  arrives.
- **Witness:** A must be parked, confirmed host-side, before B's counter is sampled; B's loop contains no
  host call, so its progress cannot be an artifact of the boundary.
- **Floor:** every run must confirm A parked before sampling.
- **Arbiter:** neither — a scheduling claim.
- **Status:** implemented — TestH1ABlockingHostCallDoesNotStarveSiblings

  > Landed 2026-09-16 as a STRUCTURAL guarantee, witnessed by running (Scott's ruling: run the attempt, do
  > not argue the gap). **Mismatch corrected first**: the single-agent `TestWaitableSetWaitParksOnlyThe`
  > `CallingAgentSiblingRuns` labels itself "H-1/H-4" but parks in `waitable-set.wait` — a guest-called
  > *built-in*, H-4's shape — so it does not witness H-1's *host-call* shape; H-1 got its own witness.
  > **The forbidden cannot be produced.** The reading was that goroutine-per-agent makes B share no lock with
  > A's parked goroutine (`poll()` is a lock-free `stopReq` read); the run confirms it. The positive arm: A
  > parks in a blocking host call, B (a bounded guest loop, no host call in it) completes. The evidence arm —
  > a **control watched failing to die** — constructs the strongest starvation attempt available:
  > `GOMAXPROCS=1` with A busy-HOLDING its OS thread in the host call, never yielding. B **still completes**,
  > at a ~2x slowdown but never zero progress (Go async preemption schedules B). A merely slow B violates
  > nothing (this registration says so), so the slowdown is logged, not asserted. **What it would take to
  > falsify it:** a different engine — a cooperative/single-worker scheduler where a blocking call blocks the
  > loop — which is the *only* instrument that could produce the forbidden, and the regression this test would
  > catch. A guarantee that holds by construction, with the construction witnessed rather than asserted, is
  > the stronger evidence for the threaded tier. Run under -race; arbiter neither.

### H-2 — no surprise reentrancy

> Host calls MUST NOT re-enter the guest on the caller's stack (no surprise reentrancy). Callbacks, if
> ever offered, are delivered via §6 readiness, never by nested guest entry.

- **Shape:** structural
- **Blocked by:** nothing.
- **Why no litmus case:** the clause forbids a *call shape*, which is a property of the host-call surface
  rather than of an interleaving — a single agent can violate it, so no race is needed to see it and no race
  can prove its absence. `TestEveryBoundaryCrossingIsPaired` and
  `TestEveryStackCreationSiteCrossesTheBoundary` are the existing halves: they make every guest entry go
  through `enterGuest`/`leaveGuest` and count the crossings per call shape, so a nested entry inside a host
  call would show as an unpaired or over-counted crossing. Registered because that is a *presence* oracle —
  it sees a crossing that happened, and the clause forbids one particular caller. The gap is stated rather
  than claimed closed.

### H-3 — cancellation

> Cancellation: a thread parked in a blocking host call MUST be interruptible by engine shutdown and MAY
> be interruptible by a guest-visible cancel primitive.

- **Shape:** outcome
- **Blocked by:** nothing, as of #602, for H-1's reason — and the specific thing this case needed, the
  cancellation error a parked call returns, is part of what landed: `Instance.Close` cancels every member's
  `context.Context` and waits on the in-flight host calls rather than on a deadline, so a cancelled call has an
  error channel to report through. This case forbids a cancelled call reporting *success*, which is why the
  error channel was named as part of the surface rather than a detail after it. Writing the case is #10.

#### Case `h3-shutdown-interrupts-a-parked-agent`

- **Discharges:** H-3, the MUST half only.
- **Allowed:** with `N = 4` agents parked in a blocking host call, engine shutdown causes every one of the N
  calls to return within `deadline`, each reporting a cancellation error.
- **Forbidden:** any call failing to return within `deadline`; **any call returning *success***, which would
  report a completed operation that never completed and is worse than a hang, because nothing downstream can
  tell.
- **Witness:** all N confirmed parked host-side before shutdown is requested.
- **Floor:** every run must confirm all N parked.
- **Arbiter:** neither — a scheduling claim.
- **Status:** implemented — TestH3ShutdownInterruptsParkedAgents

  > Landed 2026-09-16. N=4 agents park in a blocking host call (blocked on ctx.Done — only Close ends them);
  > `Close` returns within the deadline and each call returns a cancellation error (ErrTerminated), none
  > returning success. **Shape verified, not the tag** (#742's tagging finding): grown from the right-shape
  > witness `TestCloseTerminatesTheAgentInABlockingExcursion` (T-5.4, N=1, a blocking excursion), NOT the
  > async `TestCloseTerminatesAgentParkedInWaitableSetWait`, which parks in a guest-called built-in (H-4/SP-5
  > shape). **Control watched dying**: making `cancelCtx` a no-op left the parked calls uninterrupted, so a
  > bounded `Close` timed out at the deadline — the forbidden "a call failing to return." Close is run with a
  > bounded wait so the control fails as a *named timeout*, not an infinite hang (which would name nothing).
  > Both forbidden halves checked: no hang (Close returns) and no success (each returns ErrTerminated). Arbiter
  > neither; run under -race.

#### Case `h3-a-guest-cancel-is-subtask-cancel`

- **Discharges:** H-3, the MAY half, on the component path. Contract §10.4 is resolved by Scott's stamp on #13
  (ADR 0160): the guest-visible cancel is the Component Model's own `subtask.cancel`, and the contract defines no
  primitive beside it.
- **Allowed:** a guest that async-lowers a host call that parks (WASI 0.3's `wait-for` of 10 s) and cancels the
  pending subtask with `subtask.cancel` sees it end cancelled (`CANCELLED_BEFORE_RETURNED`, 4), without the host
  call's own wait having run out, as wasmtime 49.0.3 reads the same component.
- **Forbidden:** the cancel waiting out the host call; **the subtask ending `RETURNED`**, a success for a call that
  never completed, for the MUST case's reason.
- **Witness:** the subtask is pending when it is cancelled: the cancel first reads `STARTED`.
- **Floor:** every row's cancel answers inside the hang guard, far short of the 10 s wait it cancels. The neuter,
  `hostWait.cancel` returning at once without resolving, makes every sync cancel wait out the shortened
  `subtaskCancelBound`.
- **Arbiter:** wasmtime 49.0.3, through the committed reading `wait-cancel.reading` of the same component.
- **Status:** implemented — TestWaitCancelMatchesWasmtime

  > Registered with §10.4's resolution (ADR 0160, #13), as the PR that resolves it. The witness landed with E5
  > (#1233, ADR 0121), so this case is written against a run that already exists, not designed ahead of one.
  > The rows `order` and `cancel-sync-async-typed` match wasmtime's reading: `STARTED`, then 4. Two rows are
  > ADR 0121's recorded divergences, and both are cancellations, not successes:
  > - a sync-typed sync cancel reads 20 (`STARTED`, then 4), where wasmtime traps *"cannot block a synchronous
  >   task"*;
  > - an async cancel reads 4 inline, where wasmtime delivers it as the next event.
  >
  > **Preview 1 has no guest-visible cancel**, and the ruling sends the MAY to v3 rather than inventing one, so
  > no case is registered there. This paragraph read *"contract-deferred to §10.4 and gets its cases in the PR
  > that closes it"* until that PR.

### H-4 — a guest-called suspension blocks its agent only

> A suspension arising from any of these built-ins suspends the calling agent only: sibling agents in the
> same instance remain runnable, and the runtime introduces no sibling starvation.

- **Shape:** outcome
- **Blocked by:** none since 2026-10-26 (#771). It read *"#739 — the `gate:async` substrate (slice 1) does not
  exist yet"*; that substrate landed, and this is H-1's case for the guest-called-suspend category, witnessed on
  an agent suspended in `waitable-set.wait`.

#### Case `h4-a-suspended-agent-does-not-starve-its-siblings`

- **Discharges:** H-4, the no-sibling-starvation half.
- **Allowed:** with agent A suspended in a guest-called built-in for a held interval `T = 100ms`, sibling
  agent B's progress counter advances — any nonzero advance.
- **Forbidden:** B's counter advancing zero times over `T`; **zero is the whole failure** (H-1's reading, for
  the guest-called suspension) — a merely slow B violates nothing here. B's advance is reported every run.
- **Witness:** A confirmed suspended in the built-in before B is sampled; B's loop contains no suspending
  built-in, so its progress is not an artifact of the substrate.
- **Floor:** every run must confirm A suspended before sampling.
- **Arbiter:** neither — a scheduling claim.
- **Status:** implemented — TestH4ASuspendedAgentDoesNotStarveItsSiblings

  > Landed 2026-10-26 (#771), on SP-5's fixture with N = 1. A is the one parked Thread; B is the runner, readied
  > only once A has parked, and its loop contains no suspending built-in. Every read is taken under a stop.
  > **Control, watched:** the wait keeping the run slot fails the case 2 of 2 under `-race`, with zero advance.
  > B's advance in 100ms over 10,000 `-race` iterations: darwin/arm64 min 29,565 (median 60,005), and janus
  > x86-64 min 16,443 (median 30,196). No failure and no dump on either.

**Why the self-deadlock half has no litmus case:** the clause's last sentence is a *non-guarantee* — the
runtime does not detect the all-agents-suspended-on-unsatisfiable-waitable-sets case; `Close` and the fault
path are its only exits. That is a stated property of the surface (a single instance can reach it with no
race), not an interleaving, so no witness can prove its absence and none is registered — H-2's structural
shape, one clause down. It is written rather than discovered as a bug because slice 1's first hang is exactly
when a reader must be able to tell a deadlocked guest from an engine defect.
