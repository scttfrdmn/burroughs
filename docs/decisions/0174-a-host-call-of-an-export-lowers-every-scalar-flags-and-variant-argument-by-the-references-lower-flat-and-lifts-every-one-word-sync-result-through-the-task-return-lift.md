# 0174 — A host call of an export lowers every scalar, flags and variant argument by the reference's `lower_flat`, and lifts every one-word sync result through the `task.return` lift

Date: 2026-12-14 · Status: **accepted**, as the first slice of C3 of the v0.21.0 plan ([#1617](https://github.com/scttfrdmn/burroughs/issues/1617), [#1605](https://github.com/scttfrdmn/burroughs/issues/1605)), which Scott approved in plan mode on 2026-12-12. The plan named the row, which moves `test/values/`'s `unsupported` column. This record decides how. The approval was given in session and recorded by the actor it was given to, so it has no independent provenance (*a `Status:` field is a citation to an approval*, [the law](../laws/decisions-and-thesis.md#a-status-field-is-a-citation-to-an-approval-and-approvals-are-artifacts-with-provenance)).

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

The component-model lane ([ADR 0172](0172-the-component-model-suites-lane-runs-each-command-against-internal-component-at-the-default-gates-judges-answers-not-messages-and-maps-every-fail-to-a-filed-defect.md)) calls an export through `Instantiated.CallValues` (`internal/component/callvalues.go`). On main 0f8add3d, `test/values/` reads pass 89, fail 0, unsupported 55, blocked 84. The largest share of its `unsupported` rows is two refusals in that path:

- **`lowerOneArg`** lowers `u32`, `string`, `list` and `record` arguments, and refuses every other kind by name: *"this engine lowers u32, string, list and record arguments"*. `concat.wast` and `numerics.wast` pass `bool`, `char`, `u64`, `flags`, `enum`, `option`, `result` and `variant` arguments.
- **`liftFlatCoreResult`** lifts a sync lift's one-word result only when it is `u32`, and refuses a `bool`, a narrower or signed integer, a `char` or a `flags` by name.

**Both are scope, not design.** ADR 0085's rule is that a kind arrives when a guest needs it, and `callvalues.go`'s own comment says the path is *"deliberately NOT a general marshalling surface"* until one does. The upstream suite is that guest now.

**The mechanisms already exist, each verified against the pinned model** (`definitions.py` at 2e7895c, [ADR 0102](0102-the-pinned-reference-defines-the-semantics-and-a-toolchains-stricter-refusal-is-followed-unless-burroughs-implements-and-witnesses-what-the-pin-admits.md)):

- the codec's model heap lowers every kind by `lower_flat` (`internal/component/canon/codec.go`'s `(*heap).lowerFlat`, and `lowerFlatVariant` for the join), and `TestCodecMatchesReferenceModel` drives it over `gen/cases.json`;
- `liftFlatValue` (`internal/component/async_lift.go`) lifts every kind from flat words for `task.return`, through the codec's `LiftFlatScalar` and `LiftFlatVariant`.

But the model heap's lowering is a method on the differential's own allocator. The engine's argument walk, `lowerOneArg`, is a second walk, which defers each memory-resident piece to the callee's task ([ADR 0098](0098-a-string-argument-is-lowered-inside-the-callees-task-through-an-ordinary-call-to-the-guests-cabi-realloc.md)).

## Options

1. **Extend `lowerOneArg` through framings the codec exports and its differential verifies.** The codec exports `LowerFlatScalar` and `LowerFlatVariant`, the mirrors of `LiftFlatScalar` and `LiftFlatVariant`. The model heap's `lowerFlat` calls them, so the differential verifies the code the engine runs. `lowerOneArg` calls them, and lowers a variant's payload through itself, so a payload's string or list is still deferred to the callee's task. The one-word result lift goes through `liftFlatValue`.
2. **Lower arguments through the codec's model walk, over a guest-memory heap.** Rejected. It would allocate a string's bytes at the call, outside the callee's task, which ADR 0098 refuses: the model lowers a lift's parameters inside the callee's task, on the entry it then runs on (`def:canon_lift`).
3. **Write the new arms in `lowerOneArg` directly.** Rejected. It is a third copy of the scalar conversions and the variant join, and `LiftFlatScalar`'s own comment records what a hand copy cost on the lift side: a `u32`-only regression (#903).

## Choice

**Option 1.**

- **`canon.LowerFlatScalar(v)`** is `lower_flat` for the one-word kinds (`def:lower_flat`):
  - `bool`, the integers up to 32 bits, `char` and `flags` lower to one `i32`, the signed kinds as two's complement (`def:lower_flat_signed`);
  - `u64` and `s64` lower to one `i64`;
  - `f32` and `f64` lower to their own core types, with a NaN canonicalized, as the codec's model heap already does.
- **`canon.LowerFlatVariant(v, lowerPayload)`** is `lower_flat_variant`'s framing (`def:lower_flat_variant`).
  - It despecializes an `enum` or `option` to its variant (`def:despecialize`).
  - It emits the case index, then the payload's words widened to the joined slot types (`def:flatten_variant`), then zero padding.
  - The payload's own words come from the caller, which is how the engine keeps a payload's string deferred.
- **A deferred piece is patched in its slot's own core type.** A string's pointer in a variant whose joined slot is `i64` is written as an `i64` carrying the same bits, which is the model's `('i32', 'i64')` widening. Every other pointer slot stays `i32`, as before.
- **A sync lift's one-word result** of any kind goes through `liftFlatValue`, with no heap, since a one-word value has no memory to read. A `char` outside the scalar range traps, as the model does (`def:convert_i32_to_char`).

## Consequences

- **The public surface does not move.** [ADR 0097](0097-the-public-compound-value-surface-componenttype-plus-string-list-and-record-stamped-on-a-four-point-summary-with-three-changes.md)'s public kinds are `u32`, `string`, `list` and `record`, and a public caller cannot construct any other. This widens the internal path the lane drives, and no kind an embedder can pass or receive.
  - **One refusal moves, and its sentinel does not.** `Component.Call` of an export with a one-word result of another kind still returns `ErrUnsupported`, after the guest has run, as before. Before, the internal lift refused the word. Now it lifts it, and the public boundary refuses the kind: *"which this release cannot carry across the public boundary"*. `TestAllowHTTPReachesBothConfiguredPaths` reads `wasi:cli/run`'s `result` that way, and matched the old text until this slice.
- **Still refused by name, each with its own row:**
  - an `own` or `borrow` inside a variant, and a `tuple` argument;
  - a parameter list past `MAX_FLAT_PARAMS` (`def:MAX_FLAT_PARAMS`, `paramSpill`);
  - a `utf16` or `latin1+utf16` string encoding.
  Each remaining `unsupported` row in `test/values/` is mapped to an issue in C3's record on #1605.
- **Witnesses:**
  - the lane, whose `test/values/` rows move from `unsupported` to pass or to a mapped fail, with its board constants re-based in the same PR;
  - `TestCodecMatchesReferenceModel`, which now verifies the two exported framings through the model heap;
  - a unit test over a variant whose string payload sits in an `i64` slot, with a neuter run.
