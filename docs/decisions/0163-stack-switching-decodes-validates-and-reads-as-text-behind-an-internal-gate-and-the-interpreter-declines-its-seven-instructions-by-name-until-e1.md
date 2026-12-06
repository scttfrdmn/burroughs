# 0163 — Stack switching decodes, validates and reads as text behind an internal `Features.StackSwitching`, and the interpreter declines its seven instructions by name until E1

Date: 2026-12-05 · Status: **accepted** on the v0.19.0 plan ([#1517](https://github.com/scttfrdmn/burroughs/issues/1517)), approved by Scott in session on 2026-12-05. It is row D1 ([#1525](https://github.com/scttfrdmn/burroughs/issues/1525)). The approval was given in session and is recorded by the actor it was given to, so it has no independent provenance, and every commit resting on it is `Ratio-Class: carried`. **No contract text changes**: §7's S-1 to S-4 are the subjects of the plan's later rows, and this record reaches none of them. **No public surface is added**: the gate is a field of `internal/binary`'s `Features`, with no environment variable and no public `Feature` (Scott's ruling 2 on #1517). **No stamped ADR is reversed.** The record is committed before its implementation, which follows in the same slice.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)). Citations into the stack-switching pin name a symbol too, for the reason (g) gives.

## Context

H1 (#1518, [ADR 0007](0007-opcode-table-authority.md)'s 2026-12-05 amendment) pinned `WebAssembly/stack-switching` at `f0b43ef`, copied its four vectors into a lane off the board (`TestStackSwitchingProposalLane`), and declared the generators' named-arm clauses for 0xe0–0xe6, **held** by `testenv.RefPin.Held` for two findings that are this record's: the handler-vector reader `vec on_clause s` is outside the immediate vocabulary, so `resume`, `resume_throw` and `resume_throw_ref` extract one immediate short, and the seven arms have no gate rows. The lane's first reading is 0 pass, 157 fail and 5 unsupported over 162 commands: every failure is at the text reader or the encoder (`unknown operator cont`), and the 5 unsupported are `assert_suspension`, a command the harness has no reader for.

What the engine had before this record, read from the code: function references are in `Features.GC` and tags in `Features.ExceptionHandling` (both off by default); gates are checked in the decoder only (`gatemap.go`'s `gateCheck`, and `sections.go`'s type and section readers); `internal/validate` and `internal/interp` read no `Features`. Validate's `checkTagType` refuses a tag type with results (`ErrNonEmptyTagResult`), which the proposal allows. Five sites in `internal/validate` and one in `internal/interp` assume that a composite type which is not a struct or an array is a function: `abstractOfCompType`, `matchCompType`, `sameCompType` and `topOfAbstract`'s `default:` arms, `checkCompType`'s missing arm, and `interp`'s `speller.comptype`. A fourth kind would be misfiled at each.

## Decisions

### (a) `Features.StackSwitching`, and what it does not open

A bool, off in `DefaultFeatures`, with no environment variable and no public `Feature`. **It implies neither GC nor exception handling, and it is not refused when they are off.** It governs exactly the constructs the proposal introduces: the `cont` composite type, the `cont`/`nocont` heap types and their `contref`/`nullcontref` abbreviations, the seven opcodes, and tag types with results (e). Every construct another gate owns stays that gate's: `(ref $ct)` and `(ref null cont)` need GC's `-0x1c`/`-0x1d` prefix, a tag needs exception handling's section 13 or import kind 4, and `resume_throw_ref`'s operand is exception handling's `exnref`. So a decode with `StackSwitching` on and GC or EH off refuses each such construct with **that** gate's name. This is #395's arrangement for `exnref` (EH alone) against `(ref exn)` (EH and GC), and it is chosen over the two alternatives because each costs a property: an implied gate would make the lanes unable to hold the gates apart, and a refusal when the decoder is configured would refuse a module that uses only the proposal's GC-free part — `(type $ct (cont $ft))`, `contref` and `cont.new` over a `ref.func` spell no GC encoding. The stack-switching lane turns all three on.

### (b) The gate map

Seven individual-opcode rows in `gatedOpcodes`, prefix 0x00, one per opcode, each citing its row of the proposal's opcode table (`spec-stack-switching/proposals/stack-switching/Explainer.md`, under *Instructions* in *Binary format*), with a `what` that names the feature and the instruction (`stack switching (cont.new)`), so the decline reads *"stack switching (cont.new): feature gate disabled"*. One `gatedNonOpcodes` entry names the type constructs and the site that checks each: the `cont` composite type (`0x5d`, sleb `-0x23`, `decodeRecType`'s comptype reader), and the `cont`/`nocont` heap types (`-0x18`/`-0x0b`, bytes `0x68`/`0x75`, in `decodeRefType` and `decodeHeapType`), cited to the same document's *Composite types* and *Heap Types* tables. `featureErr("stack switching")` is their decline. `enabled` gains the field's arm.

### (c) The type representation

- `binary.CompCont`, a fourth `CompKind`, and `CompType.Cont`, the function type index a `cont $ft` names: unresolved, for `Func.TypeIndex`'s reason (index validity is validation's).
- `binary.HeapCont` and `binary.HeapNoCont`, derived from their wire forms as the other twelve are (`-0x18 & 0x7F`, `-0x0B & 0x7F`), in `abstractHeapNames` as `cont` and `nocont`, in `IsRef`'s list, and in `AbstractRefType`'s domain, which becomes fourteen.
- `bottomHierarchyTop` gains `nocont → cont`, and `topOfAbstract` gains the fifth hierarchy, `cont`/`nocont → cont`, as an explicit arm. `abstractSubtype` needs no row: the proposal's hierarchy has no proper pair between abstract types other than its bottom.

### (d) Explicit arms where a `default:` assumed a function

Each site in Context gains a `CompCont` arm, and each func arm becomes an explicit `CompFunc` case where it was the `default:`:

- `abstractOfCompType`: `CompCont → HeapCont` (`abs_of_comptype`'s `ContT` arm in the pin's `match.ml`).
- `matchCompType`: `ContT ut1, ContT ut2 -> match_heaptype c (UseHT ut1) (UseHT ut2)`, so a continuation type matches another when its function type index matches the other's, through `matchHeap` on the two indexed forms. Cross-kind is false, as today.
- `sameCompType`: equal when the two function type references are the same under the rolled scopes (`sameRef`).
- `checkCompType`: `check_comptype`'s `ContT ut` arm, `func_type c (idx_of_typeuse ut)` — an index outside the group's scope is `unknown type`, and one naming a non-function type is `non-function type N`, which is `cont.wast`'s expected string for `(type $ct (cont $ct))`.
- `interp`'s `speller.comptype` renders `cont $ft`, so a link-time message never calls a continuation a function.

**The audit's other sites**, read rather than assumed: `funcType`, `structTypeAt` and `arrayTypeAt` test their kind explicitly and refuse a continuation correctly; `interp`'s `matchConcreteAbstract` and `Payload` enumerate their kinds with no `default:` and answer false or none; `interp`'s `newTags`, `declaredFuncType` and the linker's import check test `!= CompFunc` and refuse. None misfiles.

### (e) Tag types with results: a decoded-module flag

The proposal relaxes a core validation rule rather than adding syntax, and it is the only construct here of that kind: `check_tagtype` in the stack-switching pin's `valid.ml` drops core's `require (ts2 = [])`. So validate has to learn the gate, and it learns it from **the module**: `binary.Module.StackSwitching`, set by `DecodeModule` from the decoder's `Features.StackSwitching` and read by `checkTagType` alone. With it false the rule is core's, and `ErrNonEmptyTagResult` is unchanged on the board.

The alternatives, with their costs:

- **A validate option** (`validate.Module(m, opts)`). Every caller of `validate.Module` — the public doors, the component path, the harness's three entry points — would have to thread the decoder's configuration to a second place, and a door that forgot would refuse what its own decoder admitted. Two configurations that can disagree, for one fact.
- **The decoder refusing tag results with the gate off.** It would move a validation verdict into the decoder, and the board's `non-empty tag result type` vectors would read `gated` instead of passing: a gate manufacturing a verdict the spec assigns to validation.

The flag is a fact about the grammar the image was read under, and it travels with the artifact it describes, so the two layers cannot disagree. It is not a general `Features` copy on the module: a field per relaxation keeps "validate reads no `Features`" true, and the next relaxation has to be argued for its own field.

### (f) The handler vector

- **Vocabulary.** `opcodegen` gains `ImmOnClauseVec`, `vec_on_clause`, matched from `vec on_clause s`. With it, 0xe3–0xe5 extract as `[idx, vec_on_clause]`, `[idx, idx, vec_on_clause]` and `[idx, vec_on_clause]`, and `TestHeldClausesComposeOverTheRealPins`, which pinned the short reading, is re-pointed at the release: the clauses compose into the shipped table, `RefPin.Held` and the three clauses' `held` are cleared in the same change, and `optable.go`, `keywords.go`, `opcodes.go` and the gate census are regenerated by their make targets.
- **Decoder.** `immOnClauseVec` reads `vec on_clause` as the pin's `on_clause` reads it: a byte, `0x00` followed by a tag index and a label index, `0x01` followed by a tag index, anything else `malformed handler clause`. It stages no word, appends per element (grave #138's law), and files the vector in a new side table, `Func.Handlers` (`map[int][]Handler`, keyed by instruction index), read through `Func.HandlerVector`'s two-result form for `Catches`' reason: a `resume` with no clauses is legal and is not an absent vector. `Handler` is `{Kind HandlerKind; TagIndex, LabelIndex uint32}`, with `OnLabel = 0x00` and `OnSwitch = 0x01`, the wire bytes. `immStagedBits` costs it zero.
- **`Instr`'s words.** `cont.new`, `suspend` and `resume_throw_ref`'s type or tag index are `Imm0`; `cont.bind`, `resume_throw` and `switch`'s two indices are `Imm0` and `Imm1`, in wire order.

### (g) The typing rules

From `check_instr`'s seven arms, `check_resume_table`, `cont_type`, `conttype_of_heaptype` and `check_cast` in the stack-switching pin's `interpreter/valid/valid.ml`, cited by symbol:

| instruction | type |
|---|---|
| `cont.new $ct` | `[(ref null $ft)] → [(ref $ct)]`, `$ct = cont $ft` |
| `cont.bind $ct $ct'` | `[ts11 (ref null $ct)] → [(ref $ct')]`, where `$ct`'s `ts1 = ts11 ts12`, and `ts12 → ts2` matches `$ct'`'s function type |
| `suspend $t` | the tag's `[ts1] → [ts2]` |
| `resume $ct hdl*` | `[ts1 (ref null $ct)] → [ts2]`, `hdl*` checked against `ts2` |
| `resume_throw $ct $e hdl*` | `[ts0 (ref null $ct)] → [ts2]`, `ts0` the tag `$e`'s parameters |
| `resume_throw_ref $ct hdl*` | `[exnref (ref null $ct)] → [ts2]` |
| `switch $ct1 $e` | `[ts11' (ref null $ct1)] → [ts21]`, where `$ct1`'s last parameter is a `(ref null? $ct2)`, `$e`'s type is `[] → [t]`, `ts12 <: t` and `t <: ts22` |

`cont_type` answers `non-continuation type N` for a type index that is not a continuation type. A handler `(on $t $l)` requires label `$l`'s types to end in a reference to a continuation type whose function type `ft'` satisfies `(ts4 → ts2) <: ft'`, with `ts3 ++ [that reference]` matching the label (the tag is `[ts3] → [ts4]`); a label whose last type is not an indexed reference is `type mismatch`. `(on $t switch)` requires the tag's parameters to be empty. **The cast restriction:** `ref.test`, `ref.cast`, `br_on_cast` and `br_on_cast_fail` refuse a target type that matches `(ref null cont)`, with `invalid cast to continuation types`.

The fetch at `f0b43ef` is a full checkout, so `valid.ml` and `match.ml` are on disk at the pinned revision. **The fetch script asserts both from this record on**, in its authorities list: that is the extra-assertion direction `TestEveryPinsFetchScriptAssertsItsAuthorities` calls harmless, and it means the authority these rules came from is checked present on every fetch. They are **not** licensed in `testenv`'s floors here. Licensing a third validator would bring it under `internal/validate`'s per-pin citation controls (`wantRefSubjects` and the range and subject checks), which need a measured vocabulary for it; that is a slice of its own, and until it lands citations into the pin's validator name a symbol and carry no line.

### (h) The text format

- **Types:** `(cont $ft)` as a `comptype`, inside `sub` too; `cont` and `nocont` as heap types; `contref` and `nullcontref` as the abbreviations of `(ref null cont)` and `(ref null nocont)`. Tag types with results already read (`tagField` reads a `functype`).
- **Instructions:** `cont.new` (type), `cont.bind` (type, type), `suspend` (tag), `switch` (type, tag) as `plaininstr` shapes, with `plaininstrShapes` and `idxPairLookupKinds` rows read from the pin's `parser.mly`. `resume` (type), `resume_throw` (type, tag) and `resume_throw_ref` (type), each followed by handler clauses `(on $t $l)` and `(on $t switch)`, in both the flat form (`resume_instr_instr_list`) and the folded form (`expr1`'s three arms, `resume_expr_handler`). A clause's tag resolves in the tag space and its label against the lexical label stack.
- **The encoder** writes each form as the decoder reads it (f).
- **`assert_suspension`**, `(assert_suspension action "text")` as the pin's grammar spells it, becomes `KindAssertSuspension`, needing the interpreter. It is a real reader: it passes only when the engine's `IsSuspension` says the action ended in an unhandled suspension and the text matches as a prefix (ADR 0045's rule; the pin's runner reports `"unhandled tag"`). Until E1 nothing can satisfy it, and its vectors read as (i) says.

### (i) The interpreter before E1

`internal/interp`'s dispatch gains an explicit arm for 0xe0–0xe6 that returns `interp.ErrContinuationUnimplemented`, wrapping both its own name and `binary.ErrUnimplementedProposal`, with the instruction named: *"interp: stack switching: resume (0xe3): continuations are not implemented by this engine"*. That is #1120's precedent — refused by name, classified `ErrUnsupported` at the public doors, never `ErrUnsupportedOp`'s "no arm" and never a trap. `ErrUnimplementedProposal`'s doc gains the second shape: a proposal whose decoding and validation exist and whose execution does not yet.

**The harness scores it `unimplemented`**, and that needs a mechanism the brief assumed and the harness did not have: before this record the fourth verdict was booked only from `Needs` at classification, so an engine error at run time could only be a fail. So:

- `Engine.IsUnimplemented` maps an action's error to the capability the engine says it lacks, and the action arm books it as `unimplemented` against that capability, after the gate check and before any expectation is judged.
- `CapContinuations` is registered in `capabilityIssues` (#1526, retiring when E1–E3 execute the seven instructions: the interp arm is deleted, the entry with it, and the lane's `unimplemented` column reads 0), with `RunTime` set. A run-time entry's population is the lane whose engine returns it, never the board's `Needs`, so `TestEveryNeededCapabilityIsRegistered`'s used-members arm skips it **by name, logged**, and `TestStackSwitchingProposalLane` asserts what that arm would have: every `unimplemented` vector on the lane is booked against `CapContinuations`, and the count is pinned per file. Booking an unregistered capability panics, guard 2's rule extended to the new arm.

So a module command in `cont.wast` or `resume_throw.wast` decodes, validates and instantiates, and an action reaching a continuation instruction reads `unimplemented`, not a crash, a fail or a fake pass.

### (j) The gate controls

- **`TestEveryFeatureFieldIsReadableByName`** — `enabled`'s new arm.
- **`TestEveryGateMapsAtLeastOneConstruct`** — the seven rows and the `gatedNonOpcodes` entry.
- **`TestEveryGateOffDeclinesSomething`** — a probe: `suspend 0` with every other gate on.
- **`defaultGatePolicy`** — an off-row whose reason is Scott's ruling 2 on #1517 and that a flip needs GC's and EH's first.
- **`TestEachDefaultOffGateOnItsOwnLane`** — the gate alone answers nothing on the board, which this control reads as *a gate the board cannot see*. That is true of this gate by construction: its vectors are the lane's. So the control gains a declared off-board row, `StackSwitching → the stack-switching lane`: on the board it asserts the gate answers **exactly** zero and fails nothing (the stronger statement, not a skip); on the lane, with GC and EH on, it asserts that turning the gate on answers declined vectors and fails none the gate-off lane does not. The answered-none arm is relocated to where the gate's subject is, not removed.
- **`TestAllGatesOnLeavesNothingGated`** — unchanged: the board holds no stack-switching construct, so the all-on board is the one it was.
- **`TestGateCensusIsClassifiedArmByArm` / `make gate-census`** — seven new rows, 0xe0–0xe6 under `StackSwitching`.
- **`TestNoAdmittedOpcodeReachesADeclineArm`** — a `gate:stack-switching` lane (GC, EH and the gate on, over a module with a continuation type and a tag), so each of the seven reaches its typing rule and none reaches a decline arm.

## Consequences

- The board does not move: no file among the 256 holds a stack-switching construct, and the gate is off. The all-gates-on board and the threads lane do not move either.
- The lane's `unsupported` column falls by 5, to 0, when the `assert_suspension` reader lands: those five become `unimplemented`.
- `validation.wast` and `validation_gc.wast` are the exit's two green files. `cont.wast` and `resume_throw.wast` read their execution vectors `unimplemented`.
- **E1 inherits:** the decoder's retained forms (`Handlers`, the `Imm0`/`Imm1` layout), `CapContinuations`' retirement, and `assert_suspension`'s `IsSuspension` predicate, which E1 implements.

### Witnesses, with their neuters pre-registered

- **`TestStackSwitchingIsRefusedByNameWithTheGateOff`** (`internal/binary`): one module per construct — the `cont` comptype, `contref`, `nullcontref`, `(ref null cont)` under GC, each of the seven opcodes — decodes with every other gate on and the gate on, and is refused with the gate off by an error that `errors.Is` `ErrFeatureDisabled` and whose text names `stack switching` and contains neither `malformed` nor `illegal opcode`. *Neuter:* `enabled`'s arm returning `true`, and every opcode row fails.
- **The lane re-pinned** from its printed literal, per file, with the direction of each column stated in the PR.
- **`TestNoAdmittedOpcodeReachesADeclineArm`**'s new lane. *Neuter:* one arm's typing rule made to fall through to the decline, and the lane names it.

## Not decided here

- **Executing the seven instructions** — E1–E3 (#1526, #1527, #1528), on the continuations decision the plan schedules before E1.
- **Licensing the pin's `valid.ml` and `match.ml`** for line citations, with `internal/validate`'s per-pin citation controls extended to a third validator. Trigger: a slice that needs a line citation into either.
- **Public reach of the gate**, by Scott's ruling 2 on #1517: decided when a consumer (the Phase 4 fork) needs it.
- **A flip**, which needs GC's and EH's flips first and its own stamp (#1517, *Not in v0.19.0*).

## Rollback

Revert the slice. The gate is off by default and internal, so nothing outside the lanes and internal tests observes it; the generators' clauses return to held, and the tables regenerate to their `dbfa7b02` bytes.

## Amendment (2026-12-05, #1525): what the implementation found that this record did not say

Appended rather than edited in place, per the 0003 precedent. No decision above changes.

- **(j)'s `TestAllGatesOnLeavesNothingGated` line is wrong about the all-on lane.** It said the all-on board would not move because the board holds no stack-switching construct. But (e) is a *relaxation* of a core rule, not new syntax, so it reaches core vectors. The all-on lane turns every gate on, this one included, and `tag.wast:18` and `:22` (`non-empty tag result type`) validate there, as the proposal says they should: the pin's own `test/core/exceptions/tag.wast` comments both out with "NOTE(dhil): This test is invalid as our proposal allows non-empty". So the all-on lane's pass floor falls by 2 and its fail ceiling rises from 0 to 2. `TestGrave206KnownFailures` pre-registers the two lines with that citation. `Gated` stays 0, and the default board does not move, because there the gate is off and both vectors are still refused. Leaving the gate out of the all-on lane was the alternative. It was not taken because it would hide exactly this effect, which is what the lane exists to show.
- **(f)'s re-pointed control is named `TestTheStackSwitchingClauseShipsAtFullWidth`.** It is the release's control, and `TestHeldClausesComposeOverTheRealPins` no longer exists.
