# 0142 — An instruction's signature is read from a per-opcode table its mnemonic derivation fills once at init, and a module's import counts are counted once at decode

Date: 2026-11-29 · Status: **accepted**, 2026-11-29, in the slice. Everything here is an engine mechanism inside `internal/validate` and `internal/binary`. No contract text changes. No public surface is added: the new state on `binary.Module` is an unexported field, and `internal/` is no embedder's dependency. No stamped ADR is reversed. So by the #647 review (*"Report decisions taken, not rulings requested. Escalate only for: contract (§) text, public API surface, reversing a stamped ADR"*) it is decided here and reported as a decision taken. The row is E4 of the v0.17.0 plan ([#1422](https://github.com/scttfrdmn/burroughs/issues/1422)), added from R1's ranking as a scheduling decision recorded on that issue, and the cost it removes is R1's measurement ([#1423](https://github.com/scttfrdmn/burroughs/issues/1423)). The record is the actor's, so commits resting on it are `Ratio-Class: carried`. Filed against [#1435](https://github.com/scttfrdmn/burroughs/issues/1435).

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

R1's CPU profile of a `p3svc` pool instance on janus puts **40.4% of its samples in `validate.signature`** ([#1423](https://github.com/scttfrdmn/burroughs/issues/1423)). The function types every numeric, comparison, conversion and memory-access instruction, which is most of a Go guest's code, and it does so by **parsing the instruction's mnemonic each time it meets one** (`internal/validate/sig.go`, `signature`):

- a map lookup for the name (`binary.OpMnemonic` or `binary.PrefixedOp`), then `strings.ReplaceAll`, `strings.Cut`, and string-keyed lookups in the three operator classes (`unaryOps`, `binaryOps`, `compareOps`);
- a fresh `sig` whose two slices are allocated for every instruction;
- for a load or store, `checkMemop` (`internal/validate/align.go`), which asks `binary.HasMemarg` twice (two map lookups and a loop each), parses the name again for the natural width (`naturalWidth`, a second `ReplaceAll`), and splits it with `strings.FieldsFunc` for the atomic mode (`atomicAccess`);
- and `addrTypeAt`, which calls `binary.Module.ImportedMems`, which **walks the module's whole import list** (`importedCount`) to find where the defined memories start. `global.get` and `global.set` walk it again through `ImportedGlobals` (`globalTypeAt`).

Every one of those answers is a fact about the opcode, or about the module's import section, and **neither changes after decode**. So the work is the same for every occurrence of an opcode in every function. A local profile on darwin/arm64 (main at 02ac9e35, `BenchmarkServeInstanceCreate/fixture=p3svc`, `-benchtime 5x`; shares of CPU samples, not a measurement) puts `importedCount` at 24.1% flat, 19.7% of it through `ImportedMems` in `addrTypeAt`, and `strings.ReplaceAll` at 8.8%.

**The interpreter pays the import walk too.** Every `call` resolves its callee through `Instance.resolveCall`, which asks `binary.Module.DefinedFunc`, which calls `ImportedFuncs`. R1 ranks that walk at 10.8% of a `p3serve` hello request.

**The direction is ADR 0002's.** A Go guest is megabytes of code that loads once and runs for hours, so per-instruction work at load scales with the guest and per-opcode work does not. E1 ([#1425](https://github.com/scttfrdmn/burroughs/issues/1425)) leaves one load per `Component`, by ADR 0141, which is unmerged as this is written and is cited by number, not linked, so that this record's links resolve on either side of its merge. That load is what serve's readiness, `burroughs run` and `LoadComponent` still wait for, and this shortens it. **ADR 0141 also fixes a constraint on this one:** the decoded module is shared across every instance a `Component` makes, and nothing may write it after load.

## Options

### How the signature table is built

1. **At package init, by the derivation that exists.** `sig.go`'s parser runs once per row of the authority's tables, and its answers are stored by prefix and opcode. *For:* the table's content is the derivation's output by construction, so `sig.go`'s argument (*derived, not transcribed*, because every error in a transcribed row is accept-direction and invisible on the board, contract §9 G-3) holds unchanged. No new instrument is needed to keep the table in agreement with `optable.go`, whose drift `make opcode-drift` already checks. *Costs:* the parser runs at every process start, once per row of the five tables.
2. **A generated Go file**, emitted from `optable.go` by a generator. *For:* no init cost, and the table is readable as source. *Costs:* a second generated artifact downstream of the first, with its own drift control and make target. That is instrument overhead buying a few microseconds of init and no property that Option 1 lacks.
3. **Hand-written rows.** *Costs:* exactly what `sig.go`'s header rules out, about 180 rows each able to be wrong in the direction the board scores green.
4. **Memoized at first use** (a `sync.Once`, or per-opcode atomics). *For:* no cost to a process that never validates. *Costs:* a write during validation. Validation runs on whichever goroutine loads a module, and nothing serialises loads, so the hot path needs a synchronised read or a once-guard. Option 1 needs neither: Go's package initialisation runs it once, before any caller.

### What a table entry holds

- **(i) The signature alone,** with a load's address operand still built per instruction. *Costs:* a load or store still allocates, because its address type is a module fact (i32 or i64, `addrTypeOf`).
- **(ii) The signature at both address types,** and the address type chooses between two stored signatures. *For:* no allocation on any table-typed instruction.
- **(iii) Option (ii), plus `checkMemop`'s per-opcode facts:** whether the row carries a memarg, its natural width, and its atomic mode. *For:* `checkMemop`'s parsing is the same class of work, at the same per-instruction rate, and it is reached from `vecSignature`'s four memory arms and `atomicSignature` as well as from `signature`'s two. *Costs:* `checkMemop` stops taking a name, so its seven call sites change.

### Where the import counts are computed

- **(a) Once, at the end of `Decoder.DecodeModule`,** after its last verdict. One pass over `Imports` fills an unexported per-kind array on the module and marks it counted. A module that `DecodeModule` did not finish has no counts, and its accessors walk `Imports` as before and write nothing. That covers a test's struct literal and the bare `Decoder` that section-level tests drive. *For:* the counts exist before the module is returned, so no accessor ever writes and ADR 0141's sharing is untouched. *Costs:* a stored copy of a fact `Imports` already holds, which is what `ImportedFuncs`' comment objected to. It stays true while nothing writes `Imports` after decode. The decoder's `decodeImport` is the only writer in the tree. That was found by a search, which is an enumeration by a scan and not by construction.
- **(b) Incrementally in `decodeImport`,** as each import is appended. *Costs:* two writes at one site that must agree. (a) derives the counts from the finished slice in the loop the walk already was.
- **(c) Lazily, at first access.** *Costs:* a write during execution on a module ADR 0141 shares, which that ADR's *"nothing writes after load"* forbids. It is also a data race unless synchronised, on the path this ADR is making cheaper.
- **(d) In `validate.Module`.** *Costs:* the validator would write into the module it judges. Not every reader of a module validates it first: `internal/interp`'s tests instantiate decoded modules directly.
- **(e) An exported count, or a constructor every producer must call.** *Costs:* a forgotten call gives wrong counts silently, where (a)'s fallback gives right ones slowly.

## Choice

**Option 1, entry (iii), and counts (a).**

### The table

- **Domain:** `opFacts`, one entry per row of every region the authority defines, in `opTable[prefix][op]`. Prefix 0 is the single-byte table, over 0x00–0xFF as `binary.OpMnemonic` answers. Each prefixed region's domain is `binary.PrefixedRegionOpcodes` over every prefix byte, not a list of today's four, for the reason `binary.HasMemarg`'s comment records.
- **Holes:** a hole in a region, a prefix that is no region, and an opcode past a region's end all read as the zero entry. The zero entry declines and carries no memarg, which is the old derivation's answer for a row with no name.
- **The builder is the old derivation, unchanged in logic and moved in time.** Run once per row, `deriveForm` is `signature`'s parse with the module removed, and `naturalWidth` and `atomicAccess` are `checkAlignment`'s parses. `signature(m, in)` keeps its name, its parameters and its three-valued error. It reads the entry, resolves the address type through `checkMemop` where the form needs one, and returns the stored signature for that address type. `memory.size` and `memory.grow` still go through `memoryIndexOp`.
- **The stored slices are shared by every instruction of their opcode,** so a caller must not write them. Both callers, `instr` and `bulkInstr`, read them only (`popExpectAll`, `pushAll`). Each slice is built with its capacity equal to its length, so an `append` by a future caller copies rather than writing into the table.
- **Equivalence is proved against main's derivation, not against itself.** A test keeps a verbatim copy of main's `signature`, `checkMemop`, `checkAlignment`, `naturalWidth`, `atomicAccess` and `addrTypeAt` (with its import walk) as the oracle. It compares the table's answer, signature and error text alike, for every prefix byte and every opcode from 0 to 0x1ff, which is past the widest region's end. Every named row is compared under module shapes covering no memory, a 32-bit memory, a 64-bit one, an imported one before a defined one, and a shared one, and under memargs that pass, that over-align, that under-align an atomic, that overflow a 32-bit offset, and that name a second memory.

### The counts

- **`Module.imports`, a per-kind array and a `counted` flag,** set by `countImports` at the end of `DecodeModule`, after `trimEnds`, where no verdict is left to return. `ImportedFuncs`, `ImportedTables`, `ImportedMems`, `ImportedGlobals` and `ImportedTags` read it through `importedCount`, and `DefinedFunc` reads `ImportedFuncs`.
- **So `resolveCall` uses the cache with no edit of its own.** Its `DefinedFunc` and its `ImportedFuncs` both become array reads, as does every instantiation-time offset in `internal/interp` (`Instance.build`, `InstantiateLinked`).
- **The array's length is the number of extern kinds,** named once beside the kind constants. A witness asserts that every named kind fits in it, so a sixth kind added to the decoder without the array growing fails a test, not a decode.

### What is not changed

- **`vecSignature` and `atomicSignature` still find their families per instruction**, `vecSignature` by two map lookups (`binary.PrefixedOp`, `vecFamily`) and `atomicSignature` by parsing the name (`atomicForm`). Their memory arms gain the table through `checkMemop`. R1's profile ranks neither.
- **Finding the k-th import of a kind still walks `Imports`:** `addrTypeAt` for an imported memory, and `funcTypeIndexIn`, `tableTypeAt`, `globalTypeAt` and `tagTypeAt`. What stops is the walk to count. The local profile puts `funcTypeIndexIn` at about 1% of samples, and a `p3svc` guest's memory is defined, so `addrTypeAt`'s walk is not reached there.
- **`mnemonic`**, which renders an instruction for an error message, still reads `binary`'s tables. It runs only on an error.

## Consequences

- **A table-typed instruction costs two array reads, with no string operation, no map lookup and no allocation.** A load or store adds `checkMemop`'s module lookup, which is now an array read of the memory imports' count.
- **Every import-count accessor is an array read on any module `DecodeModule` returned.** That is all of production's: `burroughs.go`, `wasi.go`, `cmd/burroughs`, `internal/component`'s loader and `internal/wasi`'s runner all decode through it.
- **`naturalWidth`, `atomicAccess`, `numType`, `conversionSource` and the operator classes now run only at init.** Their tests (`TestNaturalWidthsMatchTheReference`, `TestAtomicModeMatchesTheThreadsReference`, `TestEveryNumericOpcodeHasASignature`, `TestOperatorClassesAreDisjoint`) still check them, and so still check the table they fill.
- **Named limits:**
  - **The oracle is frozen at main's derivation.** A later change to the derivation, such as a proposal adding an opcode, fails the equivalence test until that change updates the oracle or retires it. That is the test doing its job, but it is a cost every such change pays.
  - **The counts' agreement with `Imports` rests on nothing writing `Imports` after decode,** which no control asserts. A test that decodes a module and then edits its imports would read stale counts.
  - **The shared slices are protected against `append` and not against an indexed write.**

## Rollback

Revert the two code changes. `signature` then parses per instruction, as on main. Without `countImports`' call in `DecodeModule` the accessors walk `Imports`, because the fallback is the old code. Each half can be reverted alone.
