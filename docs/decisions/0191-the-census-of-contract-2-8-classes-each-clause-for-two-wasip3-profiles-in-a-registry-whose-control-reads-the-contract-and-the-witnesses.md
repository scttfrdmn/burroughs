# 0191 — The census of contract §§2–8 classes each clause for two `wasip3` profiles, in a registry whose control reads the contract and the witnesses

Date: 2026-12-20 · Status: **accepted**, as K0 of the v0.24.0 plan ([#1804](https://github.com/scttfrdmn/burroughs/issues/1804)). Scott approved that plan in plan mode on 2026-12-20. It requires an ADR before each design's code, and it names this row's choice: the census method. Two of this record's choices are Scott's answers on the plan, quoted on #1804: *"wasip3, two profiles"* and *"A table under §10.6"*. Both are recorded by the actor they were given to, so every commit resting on them is `Ratio-Class: carried`. The deliberation is [#1806](https://github.com/scttfrdmn/burroughs/issues/1806).

No contract text changes, no public symbol is added, and this record reverses no stamped ADR.

## Context

[ADR 0190](0190-the-project-is-in-the-go-port-host-contract-phase-on-scotts-word-after-v0-23-0-and-adr-0168-is-superseded.md) put the project in v4, which answers contract §10.6: *"which of §§2–8 become the reference host requirements in an eventual Go port proposal, and which stay Burroughs extensions."* Its end point is running programs. A clause is a reference requirement when three things hold:
1. a Go program built by the fork exercises it on a public path, with stock Go's output as the oracle;
2. the witness shows that the clause was reached;
3. the other mechanisms a Go port could use instead are enumerated, and each is ruled out with its reason.

Otherwise the clause is an extension, recorded with its reason.

That is a property of each clause, and there are 34 clauses in §§2–8. T-5's five sub-clauses are read separately, because they were stamped separately (ADR 0071). That makes 39 readings. Without one place that holds the classification and checks its claims, the answer would live in issue comments, which no instrument reads. A requirement whose witness was later renamed, or never cited the clause, or had no neuter, would still read as witnessed. That is the vacuity failure ADR 0190's second condition was amended in to prevent, one level up: there, a witness that does not show its clause was reached; here, a census that does not show its witness exists.

## Decision

**1. Two profiles, both `GOOS=wasip3`** (Scott's answer). Every clause is classed once for each:
- **`single`, the single-agent port.** A `wasip3` component the fork builds without `burroughsspawnp3`, run on defaults through `burroughs run`, `burroughs serve` or the `Component` API. On that path a component executes guest code on one agent at a time. It is the stock-shaped port that an upstream proposal (golang/go #77141) would start from.
- **`threaded`, the threaded port.** A `wasip3` component the fork builds with `burroughsspawnp3`, run through the same entry points with `gate:cm-shared-memory` opted in (`BURROUGHS_CM_SHARED_MEMORY=1`). The gate stays off by default, and this record flips nothing.

A `wasip1` witness is supporting evidence only. It may be cited in a reason, and it is never a requirement's witness.

**2. A row's test is ADR 0190's three conditions, made checkable.** A row is a clause, a profile and one of three classes:
- **`requirement`:**
  - its witness is a Go test function that runs a fork-built `wasip3` guest on that profile's path, with stock Go's native output as the oracle;
  - the test asserts a place-read showing the clause was reached, and its doc comment cites the clause ID and carries a `NEUTER` line recording that assertion's neuter;
  - its citation points to the census reading on [#1807](https://github.com/scttfrdmn/burroughs/issues/1807) that enumerates the alternatives and rules each one out.
- **`extension`:** its reason is a sentence, and its citation points to the reading. Where the fork exercises the clause, the reason names the fork's choice.
- **`open`:** its citation names the issue that will settle it. `open` exists only while the census is read. D1 ([#1810](https://github.com/scttfrdmn/burroughs/issues/1810)) tightens the control to refuse it.

**A clause that names both a mechanism and its door is one row, read in two halves.** Examples are T-1, with its spawn primitive and its `burroughs` imports, and M-2, with its decommit hook and *"or equivalent host call"*. When the mechanism is required but the door is Burroughs's own, the class is `requirement`, and the reason says the door is an extension. One row per clause keeps the registry and the §10.6 table the same shape as the contract.

**3. The registry is `internal/testenv/testdata/host-clause-census.tsv`.** Its columns are clause, profile, class, witness, citation and reason. A witness is written as `path/to/file_test.go:TestName`, or `-` where there is none.

It is an input to the control, not a status file. Each row asserts a classification the control verifies, and an `open` row names the issue whose state, on GitHub, is the status. The §10.6 table (D1) is checked against it rather than re-typed, so the two cannot drift.

**4. The control is `TestEveryHostClauseIsCensused`** (`internal/testenv/census_test.go`). Its vocabulary comes from the contract:
- it reuses `contractClauses` (`internal/testenv/clause_test.go`) for top-level clauses;
- it adds a reader for the sub-clause form `- **T-5.1 (…).**`, which `contractClauseRE` does not match, and keeps §§2–8.

It fails when:
- a clause and profile pair has no row, or more than one;
- a row names a clause the contract does not define, a profile other than the two, or a class other than the three;
- a `requirement` row's witness file or function does not exist, or its doc comment does not cite the clause, or carries no `NEUTER` line. The doc comment is read with `go/parser`;
- an `extension` row has no reason;
- any row has no citation.

Its findings come from one pure function over the parsed rows. `TestTheCensusControlFailsEachWay` feeds that function one bad row per failure, so each neuter is permanent rather than a run recorded once.

**What it cannot check is stated:** whether a place-read really shows its clause was reached, and whether an enumeration of alternatives is complete. Both are judgments. The readings on #1807 carry them, and the control checks only that a judgment was made and cited.

**5. The §10.6 table comes last** (Scott's answer). D1 adds it under §10.6, with one line per row giving the clause, profile, class and one-line reason. It extends this control so that the table equals the registry, and refuses `open`.

## Consequences

- K0's PR lands the control and the registry. All 78 rows start `open`, citing #1807. K1 then classes them as it reads each section.
- A requirement cannot be recorded before its witness exists, because the control fails. So the registry never claims more than the tree holds.
- A witness renamed or deleted after it was cited fails the control in the PR that renames it.
- An amendment that adds a clause to §§2–8 fails the control until the census reads it.
- No engine code changes.
