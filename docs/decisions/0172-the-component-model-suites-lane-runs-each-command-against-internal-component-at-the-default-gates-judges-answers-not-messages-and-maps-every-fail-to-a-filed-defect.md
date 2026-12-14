# 0172 — The component-model suite's lane runs each command against `internal/component` at the default gates, judges answers rather than messages, and maps every fail to a filed defect

Date: 2026-12-13 · Status: **accepted**, as C2 of the v0.21.0 plan ([#1617](https://github.com/scttfrdmn/burroughs/issues/1617)), which Scott approved in plan mode on 2026-12-12. The plan named the lane; this record decides how its commands are judged and how its non-passes are mapped. The approval was given in session and recorded by the actor it was given to, so it has no independent provenance (*a `Status:` field is a citation to an approval*, [the law](../laws/decisions-and-thesis.md#a-status-field-is-a-citation-to-an-approval-and-approvals-are-artifacts-with-provenance)). Its issue is [#1604](https://github.com/scttfrdmn/burroughs/issues/1604).

**Amended 2026-12-14 by [ADR 0175](0175-a-read-directory-of-the-component-model-lane-maps-every-declined-command-to-a-filed-defect-or-to-the-ruling-that-keeps-it-refused-and-a-blocked-command-through-the-command-that-blocks-it.md)** (C3, [#1605](https://github.com/scttfrdmn/burroughs/issues/1605)). Decision 6's map gains two classes for `unsupported` commands, `declined` and `refused`. In a directory the lane has read, every decline has a row, and every blocked command ends at one that has. The body below is kept as written.

## Context

v3's second closing condition is *the component-model suite read and mapped*, on terms the plan states:
- every non-pass is a named refusal or a filed defect;
- there are zero wrong answers in the default-on gates' population;
- it is read on TSO and on a weak memory model.

[0171](0171-the-component-suites-front-end-is-a-go-reader-of-component-text-in-internal-text-and-wasm-tools-1-258-0-is-a-committed-witness-its-bytes-must-equal-with-custom-sections-stripped.md) gave the lane its front end: `text.EncodeComponent` reads every text component in the suite at `fcdecfa3`, and `make cm-tests` fetches the suite into every unit-test job.

**What the suite asks.** Its 81 files hold 1881 commands:

| Command | Count |
|---|---:|
| `assert_return` | 527 |
| `assert_invalid` | 451 |
| `(component instance …)` | 289 |
| top-level `(component …)` | 229 |
| `assert_trap` | 183 |
| `(component definition …)` | 116 |
| `assert_malformed` | 85 |
| bare `invoke` | 1 |

- An `invoke` names an export of the most recent instance. Its arguments and expected results are written in the wast crate's value syntax (`u32.const`, `record.const`, `variant.const`, …), with no types.
- Every expected message is wasmtime's text. The README runs the suite with wasmtime and seven `-W` flags.
- `nyi.txt` lists 7 files that *"land ahead of the implementation and fail for a while"*.

**What the engine offers.**
- `internal/component` loads (`LoadWithFeatures`), instantiates, and calls an export with `canon.Value`s (`CallValues`). The codec covers the kinds the suite's values use.
- The public `ComponentValue` carries four kinds (u32, string, list, record).
- A decline is named by a sentinel: `ErrUnsupportedForm`, `ErrLinkRefused`, `bin.ErrFeatureDisabled`, the gate errors, or `ErrAsyncNotImplemented`. A trap is an `*interp.Trap`.
- **There is no plan-named `ComponentConst` grammar.** The plan and #1604 assumed one, and nothing in the tree has that name.

## Options

1. **Run each command against `internal/component` and judge each one.** This mirrors how the core lane drives `internal/interp`. Values are built against the export's own parameter types, and results are compared in one rendering.
2. **Run each file against the public API.** Four value kinds would leave most `assert_return`s unaskable, and the public boundary adds nothing a conformance verdict needs.
3. **Judge per file, as wasmtime's runner does.** A file is green only when every command is. A per-file verdict hides which command differs and makes the board unable to move until a whole file does, so the board cannot be the work plan.

## Decision

1. **The lane is `TestComponentModelSuite` in `internal/spec`. It runs every command of every file in order against `internal/component`, at `bin.DefaultFeatures()`.**
   - So its verdicts are the default-on gates': `components`, `async` and `cm-threads`.
   - A construct behind a gate that is off is declined by name.
   - Two internal accessors serve the lane, with no public surface: `canon.Value.Scalar` returns a scalar's bits, and `Instantiated.ExportParamTypes` returns an export's parameter types.
2. **Each command gets one of four verdicts:**
   - **pass:** the engine gave the answer the command asserts.
   - **fail:** the engine answered, and the answer is not the one asserted.
   - **unsupported:** the text reader (ADR 0171) or the engine declined the command by name, before giving an answer. The engine's decline may arrive inside a trap, as a host-side refusal does; it is still a decline.
   - **blocked:** the command needs an instance that an earlier command did not bring up. It is attributed to that command's line.
3. **What each command asserts:**
   - **`(component …)`** loads and instantiates. A definition loads, and `(component instance $i $C)` instantiates `$C`.
   - **`invoke`** returns without failing.
   - **`assert_return`** returns results equal to the written values. Arguments are built against the export's parameter types. Both sides are rendered in one form: integers by value, floats by their bits with NaN canonical, flags as a set, and a record whose labels are `0…n-1` as a tuple.
   - **`assert_trap`** gives an `*interp.Trap`, from the call, or from instantiation when it wraps a component.
   - **`assert_invalid` and `assert_malformed`** are refused at load or at instantiation, by an error that is not a decline. A malformed `quote` form is also refused if the reader refuses it.
4. **Messages are counted, not judged.** The suite's messages are wasmtime's text, and no reference text exists for component errors (contrast 0003, where the reference interpreter's messages are the oracle). The board prints how many of the checked messages contain the expected text. A refusal for the wrong rule is a defect a later slice can find by reading that count, not by this lane's verdict.
5. **A call or instantiation that does not answer within 2 s is a fail,** and the instance is dropped. The slowest file that answers takes milliseconds. A hung call spins a core until its file's instances close, so a longer bound buys only load on the runner (the lesson of #1591's row).
6. **The triage map is `internal/spec/testdata/component-model-triage.tsv`. Every fail outside `nyi.txt`'s files has one row naming a filed defect.**
   - **Class `fail`:** the row fails on every run.
   - **Class `flaky`:** the row may pass. Its defect is the nondeterminism.
   - **Fails the test:** a fail with no row, and a `fail` row whose command did not fail (a stale map).
   - **`nyi.txt`'s files are run like any other,** and their non-passes are counted on the board as upstream's own exclusion, with no map rows.
7. **The board prints counts by head and by directory, and the declines by their folded message.**
   - Its `pass` count is held at an exact floor, with slack equal to the number of `flaky` rows.
   - Its `unsupported` and `blocked` counts are held at exact ceilings.
   - The `fail` count needs no bound, because the map pins it row by row.
8. **The lane runs where the suite is fetched.** CI's unit-test jobs cover x86-64 and AArch64 Linux, macOS arm64, and Windows. The boards must agree, or the difference is named in the map's OS form.

## Consequences

- **The first reading** (macOS arm64), over 1881 commands, is:
  - 828 pass, or 829 when the flaky row passes;
  - 372 fail, of which 39 are in `nyi.txt`'s files;
  - 303 unsupported;
  - 378 blocked.
- **The other 333 fails map to seven filed defects:**
  - the validator accepting invalid components (#1634, 229);
  - the binary decoder accepting bad binaries (#1635, 21);
  - declines that carry no sentinel (#1636, 31);
  - the async runtime (#1637, 28);
  - the values runtime (#1638, 19);
  - the resources runtime (#1639, 4);
  - one nondeterministic row (#1640).
- Every one of them is a wrong answer in a default-on gate, or a decline delivered as a rejection, so condition 2's *zero wrong answers* is not met at this reading. The map is the work plan the C3–C8 slices consume.
- **Neuter runs:**
  - dropping `values/variants:73`'s row fails the lane as an unmapped fail;
  - mapping the passing `async/during-sync-call-no-sibling-resume:155` as a fail fails it as a stale row.
- A repair moves a row from `fail` to `pass`, and its PR deletes the row, because a stale row fails the lane. A repair that makes a decline carry its sentinel moves rows to `unsupported`, and the ceiling moves with it in that PR.
- The `blocked` column shrinks only when the command blocking its rows passes. A command that blocks many rows is worth more than its own row.
- The second reading, wasmtime 49.0.3's `wast` per directory, is the C3–C8 slices' instrument and is not built here.
