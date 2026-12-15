# 0177 — A component is validated at load: each rule is checked where the decoder reads its data, or in one pass over the decoded form when it spans definitions, and every rejection is `ErrInvalid`

Date: 2026-12-15 · Status: **accepted**, as V0 of the v0.22.0 plan ([#1687](https://github.com/scttfrdmn/burroughs/issues/1687), [#1690](https://github.com/scttfrdmn/burroughs/issues/1690)), which Scott approved in plan mode on 2026-12-14. The plan proposed this record's shape, a validation pass over the decoded `Component` that reuses the decode structures and moves no public API. This record settles the two points the plan left open: where a rule whose data the decoder drops is checked, and what a rejection reads as at the public doors. No contract text changes, no exported symbol of the root package is added, and no stamped ADR is reversed. ADR 0141's consequence for a nested component's load error is narrowed (choice 4), and 0141 was accepted in its slice.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

The component-model lane ([ADR 0172](0172-the-component-model-suites-lane-runs-each-command-against-internal-component-at-the-default-gates-judges-answers-not-messages-and-maps-every-fail-to-a-filed-defect.md)) maps 229 `assert_invalid` rows as `fail`: components the suite rejects, which load and instantiate here ([#1634](https://github.com/scttfrdmn/burroughs/issues/1634)). They are wrong answers in a default-on gate, and v3's second closing condition asks for none.

**The loader has no validation pass.** What it checks is scattered:
- at load, `checkForwardRefs` (a reference names an earlier definition) and `checkCanonOpts` (#1314's canonopt rules that need no resolved space);
- while reading, a few rules inside the readers: an empty record (#928), and an empty or over-long `flags`;
- at the walk, the `refuse*` helpers and the lazy resolution in `resolveVal` and `typeAt`, which check what the walk needs in order to run.

So a rule whose subject the walk never reaches is never checked. That covers a nested component nothing instantiates, a type nothing lifts, and a name nothing looks up.

**The decoder keeps a guest-driven depth** (`types.go`, the header). An `InstanceType` keeps its export declarations and its type exports, but the local declarations that built its type space are read and dropped. A nested component type (0x41) and a core type inside an instance type are declined by name ([#1636](https://github.com/scttfrdmn/burroughs/issues/1636)), so the rows that use them read `unsupported`, not `fail`, and are not this record's subject.

**A nested component's load error is kept until the walk** ([ADR 0141](0141-a-component-is-decoded-and-validated-once-and-every-instance-a-component-makes-is-walked-from-that-one-loaded-form-which-nothing-writes-after-load.md), `Component.loadNested`). So an invalid nested component that its parent defines and never instantiates loads.

**The rule families**, sorted from the lane's fail rows at fcdecfa3 (the v0.22.0 plan's table; one slice each):

| Slice | Family | Rows | What a rule needs |
|---|---|---|---|
| V1 ([#1691](https://github.com/scttfrdmn/burroughs/issues/1691)) | names | 61 | a name or label, and the names of its scope |
| V2 ([#1692](https://github.com/scttfrdmn/burroughs/issues/1692)) | indices, kinds, core types | 33 | an index, and the space it indexes |
| V3 ([#1693](https://github.com/scttfrdmn/burroughs/issues/1693)) | instantiation and subtyping | 38 | an argument's type, and the nested component's import type |
| V4 ([#1694](https://github.com/scttfrdmn/burroughs/issues/1694)) | resources | 48 | a resource type's identity and where it was defined |
| V5 ([#1695](https://github.com/scttfrdmn/burroughs/issues/1695)) | external visibility | 34 | which types an import's or export's type reaches, and whether each is named |
| V6 ([#1696](https://github.com/scttfrdmn/burroughs/issues/1696)) | canon options and async types | 15 | a canon definition's options and its function type |

**The authority** is the suite's commands and the validation prose of the pinned spec, fcdecfa3. At that pin, that prose is in `Text.md`, not `Explainer.md`: § Type Checking, § Import and Export Definitions (Kebab Case, Name Annotations, Semver, Name Uniqueness, Canonical Interface Name, External Visibility of Types), and the validation bullets of `Binary.md`. Where the prose is silent, wasm-tools 1.258.0 and wasmtime 49.0.3 are a second reading, recorded as such. Their messages are informational: the lane judges answers and only records whether the message agrees (ADR 0172).

## Options

1. **A second decoder that reads the whole grammar into a full tree** (wasmparser's shape), and validates that tree. *Costs:* two decoders of one grammar, which is the defect grave #885 paid for (`resultList`'s comment). The two would drift, and the validator would judge bytes the engine reads differently.
2. **Validate only after load, over the decoded form**, extending the form with every datum any rule needs. *Costs:* the loaded form, which every instance shares (ADR 0141), would carry fields no instance reads. Examples are every label set and every local declaration's name, kept only for a uniqueness check that could have run while they were in hand.
3. **Check a rule where its data is in hand.** A rule whose data is local to one read is checked by the reader as it reads: a name's grammar, a label set's uniqueness, a variant's non-emptiness, an index into a scope the reader holds. A rule that spans definitions is checked in one pass over the decoded form after load: a referenced type's kind, an instantiation's subtyping, a resource's identity, an export's visibility, a canon definition's options. The decoded form is extended only where a spanning rule needs a datum it drops.

## Choice

**Option 3.**

1. **The pass.** `(*Component).validate` (a new `validator.go` in `internal/component`; not `validate.go`, which would make every bare `validate.go:N` citation to `internal/validate` ambiguous) runs in `LoadWithFeatures` after `checkCanonOpts`. It walks `Defs` in stream order with a per-space count, as `checkForwardRefs` does, so each definition is judged against exactly the definitions before it. It applies every spanning rule. Nothing is decoded again: it reads `Defs`, `Types`, `Imports`, `Exports`, `Canons`, `Instances`, `Aliases` and the nested components' loaded forms, and resolves through `types.go`'s existing resolution (`typeAt`, `spaceDefAt`, `resolveVal`).
2. **The readers.** A rule checked while reading is one named helper per rule (for example, a name's grammar, or a scope's uniqueness), called from the reader that holds the data. So the rule set stays a list a reader can search, and each helper's comment cites its paragraph of the authority. A rule already checked at read without the sentinel (the empty record, `flags`) is moved onto it when its family's slice reaches it.
3. **One sentinel, `ErrComponentInvalid`**, exported from `internal/component`, so no caller outside the module can name it. Every validation rejection wraps it, at read or in the pass. The root package's three load doors map it to the existing public `ErrInvalid`, as they map `ErrCanonOptionInvalid` and `ErrCoreModuleInvalid`. So a component the spec rejects reads `ErrInvalid` at the public boundary, as an invalid core module does. No public identifier is added, and a component that was rejected before keeps its classification. A malformed binary (a byte the grammar does not admit) is not a validation rejection. It keeps its plain decode error, as `assert_malformed`'s rows have it.
4. **A nested component's invalidity is its parent's.** `loadNested` runs before the pass, and a nested component whose load fails for any reason but a decline fails its parent's load, wrapped with the nested component's index. A decline is `ErrUnsupportedForm`, `ErrCoreModuleDeclined` or a gate's sentinel. A decline stays deferred to the walk, as ADR 0141 has it, so a parent that defines and never instantiates a nested component using a declined form still loads. This narrows ADR 0141's consequence, and its choice stands: a component is decoded and validated once, and nothing writes the loaded form after load.
5. **A message names the rule and the offending name or index.** Where the suite's expected text states the rule, the message contains it, so the lane's agreement column can read it; nothing gates on that column.
6. **A rule applies to what the decoder admits.** A rule over a construct the decoder declines is not reached, and its rows stay `unsupported`. A rule over an admitted construct applies whichever gate admitted it.
7. **One slice per family, in the plan's order.** Each slice deletes its rows from `internal/spec/testdata/component-model-triage.tsv`, and raises the lane's pass floor (`boardBound`). Each new rule's site carries a NEUTER run: the check removed, and the lane rows that return to `fail` named.

## Consequences

- **A component the spec rejects no longer loads.** The 229 rows move to `pass` as their slices land, and the public doors report `ErrInvalid`. An embedder that ran such a component now gets an error at load. The spec's validation phase requires that, and it is the direction a stricter engine can move in without a stamp.
- **Over-rejection is the risk, and five witnesses stand against it.** Each slice must keep all five unchanged:
  - the lane's passing `component`, `assert_return` and `assert_trap` rows, where a rejection fails the lane through its floor;
  - `make cmcorpus`'s 680 identical rows over the committed wasm-tools images;
  - every committed component fixture under `internal/component/testdata`, through the package's tests;
  - the Go guests that `cmd/burroughs`'s fixtures build;
  - the W1 wasip3 lane, 53 pass and 2 mapped.
- **Load costs one more pass, linear in the definitions.** Nested components are validated once, with the loaded form they already share.
- **The decoded form grows only for the spanning rules.** V4's and V5's rules are the expected readers: a resource's defining scope, and whether a type is named. Every such field is written at load and read-only after (ADR 0141).
- **What is left:** the rows behind a decline (#1636's nested component types and instance-type core types) move only when those forms are modeled. The validation prose that moved between the pins (version suffixes, outer aliases of resources, `map`'s handle-free values; A0, #1689) is read where V1 and V4 reach it.

## Rollback

Each slice is its own PR, and reverting one restores its rows to the map as `fail`. The sentinel's mapping at the root is one clause per door. Removing it leaves a rejection unclassified at the root, which returns an error it does not recognize as it is.
