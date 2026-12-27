# 0203 — gate:compiler is a build tag, its tier compiles a module whole or declines it to the interpreter, and its lane runs the tree under the tag with the interpreter's answers as oracle and a compiled count as reach

Date: 2026-12-24 · Status: **accepted**, as B5 of the v0.25.0 plan
([#1845](https://github.com/scttfrdmn/burroughs/issues/1845), row
[#1852](https://github.com/scttfrdmn/burroughs/issues/1852)). Scott approved that plan in plan mode on 2026-12-22.
Its B5 row reads *"`gate:compiler` is added, off by default. One executor seam sits between the interpreter and the
tier (go-notebook's `Node` pattern). A differential lane runs every suite on both tiers and fails on any differing
answer. The tier compiles a first subset and hands the rest to the interpreter. No flip."*
- **Provenance:** the approval was given in plan mode and has no comment to cite, so commits resting on it are
  `Ratio-Class: carried`.
- **What it does not touch:** no contract text, no public symbol, no default. The tier is not in a default build at
  all. No stamped ADR is reversed: [0202](0202-the-compiler-tier-is-machine-code-from-an-ssa-pipeline-ported-from-wazeros-onto-burroughss-own-entry-exit-and-yield-on-amd64-and-arm64-and-every-other-platform-runs-the-interpreter.md)
  chose the form, and this ADR is its first slice. §10.1's text, which 0202 proposed, is held for Scott's sign-off on
  [#1851](https://github.com/scttfrdmn/burroughs/issues/1851), and nothing here depends on it. *(Signed off, amended,
  on 2026-12-27, after this ADR and its first slice merged. 0202's marker records the three changes. The words are
  kept as they were true when written.)*

## Context

**0202 chose the form and left four things to this ADR:** the gate's shape, the executor seam, the lane, and what
the first slice compiles. It also left two figures to measure here: the yield's interval, and what the poll costs.

**The tree already has a gate of this shape.** `gate:endtable` is a build tag, `burroughs_endtable`. Its lane is
`make test-endtable` locally, in `check`'s gates, and a step in every leg of CI's `build` job, each running
`go test -shuffle=on -tags burroughs_endtable ./...`. The default build does not contain its mechanism, so its off
state is structural, and its lane runs every test in the tree with it in.

**A differential lane over the spec suite is mostly the suite.** Almost every `assert_return` fixes its answer, and
the execution board's fail ceiling is 0 (`execFailCeiling`, `internal/spec/spec_test.go`). So a wrong answer from the
tier fails a row the interpreter passes, and the board goes red. What the suite does not fix is where a lane needs its
own comparison:
- the Go programs and census witnesses, whose oracle is stock Go's output;
- the implementation-defined results 0202 names, such as the call depth at which the stack is exhausted.

**A lane is vacuous if the tier declines everything.** With module granularity, a tier that compiled no module would
pass every row on the interpreter. So the lane needs a count of what the tier compiled, held above a floor.

**The interpreter's depth bound is 10000 frames** (`callBudget`, `internal/interp/call.go`), and a tail call consumes
none. wazevo bounds its stack in bytes, so the tier counts frames to give the same answer.

## Decision

### The gate
- **`gate:compiler` is the build tag `burroughs_compiler`.** Without it, the tier's packages are not compiled into the
  engine, and `Instantiate` is the interpreter's, unchanged.
- **With it, the tier is used for every module it can compile.** An environment variable,
  `BURROUGHS_COMPILER=0`, turns it off inside a tagged build, so one binary can run both tiers, which the lane's
  comparison arm needs. The variable is internal and read only under the tag.
- **The flip** would make the tag's behaviour the default. It is its own stamp-tier event, with its forecast
  pre-registered and its rollback stated, and it is in no slice this ADR earns.

### The seam
- **One seam, at instantiation, per module.** `Instantiate` asks the tier to compile the validated module. The tier
  either returns an executor for the whole module or declines with a reason. A decline runs the module on the
  interpreter exactly as today.
- **The executor is the other arm of the interpreter's call path.** `invokeIndex` (`internal/interp/interp.go`) hands
  a call to the module's executor. Everything around the call stays the interpreter's: export lookup,
  `ErrThreadFault`'s report, `Close`, `Stop`, the caller marks, and the `*Trap` values.
- **A decline is recorded, never silent.** Under the tag, each decline's reason is counted by name, so the lane can
  print what was not compiled and why.

### The first slice
- **One ISA: arm64,** on linux and darwin. CI's `build` job has two arm64 legs, `ubuntu-24.04-arm` and `macos-15`,
  and the development machine is darwin/arm64. amd64 is the second slice. `janus.local` is amd64, so no figure
  against 0196's thresholds is taken until amd64 lands.
- **The ported pipeline:** wazevo's `ssa`, `backend`, `backend/regalloc` and `backend/isa/arm64` packages, copied
  under `internal/compile/` at v1.12.0, with their notices and a change notice on every modified file. Its
  `frontend` is ported with an adapter from Burroughs's `binary.Module`. Its engine package is not copied.
- **The subset the first slice compiles:**
  - numeric instructions on `i32`, `i64`, `f32` and `f64`, with their traps;
  - locals, `block`, `loop`, `if`, `br`, `br_if`, `br_table`, `return`, `unreachable` and `nop`;
  - direct calls within the module, including `return_call`;
  - immutable globals.

  A module that uses anything else is declined whole: a memory, a table, an import, a mutable global, a reference,
  SIMD, threads, exceptions, GC or stack switching. That is enough for the spec suite's numeric and control files to
  run on the tier. It is not enough for any Go program, and that is the next slices' job, in this order: memory, then
  imports and host calls, then tables and `call_indirect`, then mutable globals under §4, then amd64.
- **The runtime half's first seams,** per 0202:
  - the entry and exit trampolines, which are the tree's first `.s` files;
  - a pointer-free stack for each call;
  - traps mapped to the interpreter's `*Trap` values, by kind, so an `assert_trap` row reads the same;
  - a frame counter that traps `call stack exhausted` at the interpreter's 10000, with tail calls consuming none;
  - the poll at every loop header and function entry: an inline load of the stop request, and a countdown.
  - *Amended in the first slice: a NaN result is the interpreter's canonical NaN, by the FPCR's default-NaN bit
    (Amendment 1, item 2).*

### The lane
- **`make test-compiler`** runs `go test -shuffle=on -tags burroughs_compiler ./...`. It joins `check`'s gates beside
  `test-endtable`. CI runs it as a step in every leg of the `build` job, beside `test-endtable`'s step, after the
  corpus is vendored. Every test in the tree runs with the tier used wherever it compiles.
- **On an ISA the tier does not have,** which is amd64 in the first slice, every module is declined with the reason
  naming the ISA. The lane then runs the interpreter under the tag: it checks that the tagged build compiles and
  changes nothing, and it reaches nothing.
- **Its oracle is the interpreter's answers.**
  - The spec boards under the tag are held by the same bounds as the default build's, with the same fail ceilings.
  - The tier must also compile at least a stated floor of the board's modules. The floor is per ISA: arm64's is set
    from the first slice's own count, and amd64's is 0 until amd64 lands, written in the floor's table rather than
    skipped.
  - A seeded wrong answer must fail the lane, naming its row (below).
- **The comparison arm,** for answers no suite fixes: a test under the tag runs each module the tier compiles twice,
  once per tier with `BURROUGHS_COMPILER` toggled, and compares every result and trap. *Amended in the first slice:
  it runs every core-board invocation, and its first run found NaN payloads differing (Amendment 1, item 2).*

### Witnesses the first slice carries
- **The lane's neuter:** a seeded wrong answer behind a further tag, `burroughs_compiler_seeded`, which makes
  `i32.add` give its sum plus one. The lane fails on the rows that reach it, and names them. *Amended in the first
  slice: `i32.mul` and its product plus one, because the add hung the board (Amendment 1, item 1).*
- **Reach:** the compiled count, printed by the board test under the tag and held above its floor. Its neuter is a
  tier that declines every module, and then the floor fails. *Amended in the first slice: printed by a board walk of
  its own, and the floor is an exact re-base (Amendment 1, item 3).*
- **Stop:** §3's stop reaches an agent in a call-free compiled loop. Its neuter removes the poll, and then the stop
  waits for its deadline.
- **Yield:** a call-free compiled loop runs on one goroutine while another calls `runtime.GC()`. The collection
  returns within a bound far under the loop's length. Its neuter removes the countdown, and then the collection waits
  for the loop.
- **Depth:** a recursion past 10000 frames traps `call stack exhausted` on both tiers, and a `return_call` loop past
  10000 does not trap.

### What the first slice measures
- **The poll's cost:** `loopbench` (`internal/interp/loopbench`) on the tier, once with the poll and once with it
  removed, on darwin/arm64, local and unmeasured. The countdown's interval is chosen from it and recorded in the
  slice's PR. *Recorded here as well (Amendment 1, item 4).*
- **No 0196 figure.** X and Y are judged on Set R and Set P, whose programs are Go programs, and none of them compiles
  in the first slice.

## Consequences

- **`NOTICE` gains wazero's attribution** in the first slice's PR, as 0202 records.
- **The default build is unchanged:** every lane, board and benchmark on default builds reads as before, and
  `DefaultFeatures` is untouched.
- **`check` and CI's `build` legs gain one full test pass under the tag,** the price `test-endtable` already pays.
- **Each later slice widens the subset** and keeps the lane green, with the floor rising with it. The census's
  witnesses join the tier's path once memory, imports and threads compile. That is 0194's end point, not this
  slice's.
- **The first slice is the first engine code of v5.** One ADR earns one implementation, and this is it.

## Amendment 1 (2026-12-24, the first slice, #1852): what the first slice found

1. **The seeded wrong answer is `i32.mul`'s product plus one, not `i32.add`'s sum plus one.** Under the add, the core
   board hung in `float_exprs.wast`. Its `tau` counts its loop down by an `i32.add` of -1 and leaves at zero, and with
   the sum plus one the counter never moves. So the lane failed by the test timeout, and named no row. Under the mul it fails 25 rows in `i32.wast`, `int_exprs.wast`, `labels.wast`
   and `switch.wast`, and names each by its line. A wrong answer that can make a loop run forever is a poor neuter for
   a lane that names rows. The one chosen changes a value that no board loop steps by.
2. **A NaN result is the interpreter's canonical NaN on both tiers.** The comparison arm's first run found 1381 of the
   core board's 56864 invocations answered differently. Each was a NaN result's payload, which the rows accept:
   `nan:arithmetic` admits any quiet NaN. The interpreter canonicalises every arithmetic NaN result (`canon32` and
   `canon64`, `internal/interp/exec.go`). Compiled code gave the hardware's propagated payload.
   - The repair is the FPCR's default-NaN bit. With it set, every NaN an arm64 arithmetic instruction produces is the
     default NaN, which is the interpreter's canonical one, and no instruction is added. The entry assembly
     (`internal/compile/entry_arm64.s`, moved out of the ported backend) sets the bit at both entries into compiled
     code. It restores the caller's FPCR on every return to Go, because the FPCR is per thread and a goroutine can
     move between threads at any exit. Bit moves keep their payloads on both tiers.
   - After it, the arm finds no difference. Its witness asserts the canonical result, and the caller's FPCR after a
     return, a trap and an exit at a poll. Neutering the set and neutering a restore each fail it.
   - **amd64 has no such mode,** so its slice canonicalises per instruction, or the arm fails there.
3. **Reach is printed by a board walk of its own,** `TestTheCompilerTierReachesTheCoreBoard`
   (`internal/spec/tier_on_test.go`), and not by `TestPhase1Files`. Other controls cite that test's file by line,
   and a hook inside it moved every line below it. The walk is the board's own files, run as the board runs them. It
   names every failing row by its line, and it holds `reachFloor`, the 31st board bound.
   - The floor is an exact re-base: 654 modules on both arm64 platforms and 0 on every other. A slice that widens the
     subset raises it in the same PR.
   - The first slice's declines, by reason: memory 745, table 266, import 215, value type 210, instruction 118, no
     function 60, data segment 17, element segment 2 and mutable global 2.
4. **The poll's cost and the interval.** These are `loopbench` figures on darwin/arm64 (Apple M4 Pro), local and
   unmeasured, so they are not results.
   - With the poll against without it, the cost is +58.64% (tight) and +77.34% (wide), by benchstat over 10
     interleaved rounds. That is more than its instructions account for, and it is filed as
     [#1885](https://github.com/scttfrdmn/burroughs/issues/1885), with its trigger.
   - **`PollInterval` stays 1<<20.** At 1<<14, loopbench costs +20.64% (tight) and +9.71% (wide) more, for a
     collection latency of 0.29–0.43 ms against 1<<20's 2.3–2.9 ms (the yield witness, five runs each). An exit costs
     about 2.5 µs. At 1<<20 a tight loop leaves once every 0.8 ms or so, which is about 0.3%.
