# 0175 — A read directory of the component-model lane maps every declined command to a filed defect or to the ruling that keeps it refused, and a blocked command through the command that blocks it

Date: 2026-12-14 · Status: **accepted**, as C3's mapping slice of the v0.21.0 plan ([#1617](https://github.com/scttfrdmn/burroughs/issues/1617), [#1605](https://github.com/scttfrdmn/burroughs/issues/1605)), which Scott approved in plan mode on 2026-12-12. The plan's closing condition 3 asks that *every non-pass is mapped to a named refusal or a filed defect*, and C3 is *done when `test/values/` has no `unsupported` row the reader could ask, and every non-pass is mapped*. This record decides how a non-pass that is not a fail is mapped. The approval was given in session and recorded by the actor it was given to, so it has no independent provenance (*a `Status:` field is a citation to an approval*, [the law](../laws/decisions-and-thesis.md#a-status-field-is-a-citation-to-an-approval-and-approvals-are-artifacts-with-provenance)). It amends [ADR 0172](0172-the-component-model-suites-lane-runs-each-command-against-internal-component-at-the-default-gates-judges-answers-not-messages-and-maps-every-fail-to-a-filed-defect.md)'s decision 6, whose map held fails only.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

ADR 0172's lane gives each command one of four verdicts, and its triage map pins one of them. A `fail` with no row fails the lane, and so does a `fail` row whose command passed. `unsupported` and `blocked` are held only by exact ceilings on their counts. So the lane can say how many commands it declines, and not whether each decline is a refusal the project keeps or work it owes.

At C3's first slice (#1659, c1cc19a8 on main) and #1660's repair, which lands in this record's PR, `test/values/` reads:
- 126 pass and 0 fail;
- 18 `unsupported`;
- 84 `blocked`;
- 1 fail in `nyi.txt`'s files.

**Two of values/'s files are in upstream's `nyi.txt`:** `post-return.wast` and `transcode-memory64.wast`. Their 6 declines and 63 blocked commands are upstream's own exclusion, counted as such and mapped by no row (ADR 0172, decision 6). `post-return.wast:4` alone blocks 60 of them: its definition uses `canon stream.forward`, which the reader declines as having no witness at the pinned tool.

**The other 12 declines fall in four classes:**

| Rows | The decline | What it is |
|---|---|---|
| 8 | a `utf16` or `latin1+utf16` string crossing a lift or lower | the Canonical ABI's transcoding, not built ([#1663](https://github.com/scttfrdmn/burroughs/issues/1663)) |
| 2 | a sync cross-component call past `MAX_FLAT_PARAMS` parameters | the spilled-parameter lowering, not built ([#1664](https://github.com/scttfrdmn/burroughs/issues/1664)) |
| 1 | a `map<K,V>` value type (🗺️) | CM 0.3.1, deferred by Scott's ruling 2 on [#1370](https://github.com/scttfrdmn/burroughs/issues/1370) |
| 1 | an async lift with no callback | the stackful arm, deferred to its first guest by [ADR 0086](0086-the-async-canonical-abi-behind-gate-async-opens-phase-3.md) |

The other 21 blocked commands end at 10 of those 12.

So the classes are of two kinds:
- **Two are work the engine owes,** each a filed defect.
- **Two are refusals the project keeps,** each by a recorded ruling.

None is a reader decline. The reader asks every command in values/ outside `nyi.txt`'s files.

## Options

1. **Per command, as fails are mapped.** The map gains two classes for `unsupported` commands:
   - `declined`, which cites the filed defect whose repair would answer it;
   - `refused`, which cites the ruling that keeps it refused.
   A blocked command is mapped through the command that blocks it. The rule holds in the directories the lane has read, which grow by one per C slice.
2. **Per decline message.** Map each folded message (the board's *"unsupported, by reason"*) to a disposition. It is shorter, but it has three costs:
   - A message cannot go stale per command.
   - A new command that declines with an old message is mapped without anyone reading it. That absorbs new work into an old row, which is the failure the per-row map exists to prevent.
   - ADR 0172's map is per row, so a second keying would be a second map with its own staleness rule.
3. **Every directory at once.** The lane declines 394 commands. Most of the 376 outside values/ are what C4–C8 are scheduled to move, by reader work or by the repairs those slices choose. Mapping them now would write rows the next slices delete, and would classify reader work as owed engine work. The plan scopes C3–C8 per directory, so the mapping is scoped the same way.

## Decision

**Option 1.**

1. **A map row is `file:line`, head, class and citation. There are four classes.**
   - `fail` and `flaky` are ADR 0172's, unchanged.
   - `declined`: the command is `unsupported`, and the citation is a filed defect, `#N`.
   - `refused`: the command is `unsupported`, and the citation is the ruling that keeps it refused. That is either an issue that carries a ruling, `#N`, or a decision record, `ADR NNNN`, which must resolve to exactly one file in `docs/decisions/`.
2. **The lane names the directories it has read,** in `cmReadDirs`. C3 makes it `values`, and each later C slice adds its own directory. Outside `nyi.txt`'s files, a read directory obeys three rules:
   - Every `unsupported` command has a `declined` or `refused` row.
   - A `declined` or `refused` row whose command is no longer `unsupported` is stale and fails the lane, so a repair deletes its rows in the PR that moves them.
   - Every `blocked` command's chain of `line N` attributions ends at a command that has a row. A blocked command needs no row of its own, because it has no answer of its own to map. A chain the lane cannot follow fails.
3. **A reader decline is mapped `refused` or not at all.**
   - A *"not read yet"* decline is reader work, and a read directory may not hold one. It is the slice's work, not a row.
   - A *"has no witness"* decline is a form the pinned wasm-tools cannot encode (ADR 0171), and it may be `refused`.
   - Both rules are vacuous in values/, which holds no reader decline outside `nyi.txt`'s files. Later directories hold both kinds.
4. **Outside a read directory, a `declined` or `refused` row fails the lane,** because nothing would judge it.

## Consequences

- **values/'s map is 12 rows:**
  - 10 `declined`, to #1663 and #1664;
  - 2 `refused`, to #1370 and ADR 0086.

  Its other 21 blocked commands end at 10 of them. **Every non-pass in values/ is mapped,** and none is a decline the reader could answer. That is C3's done condition, and condition 3 for this directory.
- **No count moves.** The board, the pass floor and both ceilings are as #1660 leaves them. This slice judges what the lane already reads.
- **The board prints one line per read directory:** its declined and refused counts, and how many blocked commands end at a mapped one.
- **The defects behind the table are on the tracker.**
  - #1663 and #1664 were filed by this slice.
  - [#1665](https://github.com/scttfrdmn/burroughs/issues/1665), `backpressure.inc`, was filed from a row of `post-return.wast` before the slice read that the file is in `nyi.txt`. Its defect stands, and it maps no values/ row.
  - [#1660](https://github.com/scttfrdmn/burroughs/issues/1660) was a trap the engine declined, so it was a wrong verdict rather than a decline, and it was repaired before this slice rather than mapped.
- **Neuter runs, recorded at the judge:**
  - Deleting `values/variants:83`'s row fails the lane on that command as an unmapped decline, and on its four blocked commands as blocked by a command with no row.
  - Mapping the passing `values/realloc:124` as `declined` fails the lane on it as a stale row.
  - Adding `linking` to `cmReadDirs` fails the lane on each of that directory's 61 declines and its 65 blocked commands.
- **The second reading** (wasmtime 49.0.3's `wast` per directory) is not this record's. It reads differences in verdict, and it is C3–C8's instrument for a disagreement that a mapping cannot see.
