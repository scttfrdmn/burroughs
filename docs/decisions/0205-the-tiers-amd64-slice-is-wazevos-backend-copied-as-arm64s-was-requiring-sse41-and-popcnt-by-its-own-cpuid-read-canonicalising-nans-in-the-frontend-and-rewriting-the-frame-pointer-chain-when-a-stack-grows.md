# 0205 — the tier's amd64 slice is wazevo's backend copied as arm64's was, requiring SSE4.1 and POPCNT by its own CPUID read, canonicalising NaNs in the frontend, and rewriting the frame-pointer chain when a stack grows

Date: 2026-12-28 · Status: **accepted**, as A0 of the v0.26.0 plan
([#1893](https://github.com/scttfrdmn/burroughs/issues/1893), row
[#1902](https://github.com/scttfrdmn/burroughs/issues/1902)). Scott approved that plan in plan mode on 2026-12-28,
with two answers: *"Go programs + amd64 + Y"* and *"Defer threads"*.
- **Provenance:** the approval was given in plan mode and has no comment to cite, so commits resting on it are
  `Ratio-Class: carried`.
- **What it does not touch:** no contract text, no public symbol, no default, and no gate's default. The tier stays
  behind the `burroughs_compiler` build tag, off ([0203](0203-gate-compiler-is-a-build-tag-its-tier-compiles-a-module-whole-or-declines-it-to-the-interpreter-and-its-lane-runs-the-tree-under-the-tag-with-the-interpreters-answers-as-oracle-and-a-compiled-count-as-reach.md)).
  No stamped ADR is reversed. [0202](0202-the-compiler-tier-is-machine-code-from-an-ssa-pipeline-ported-from-wazeros-onto-burroughss-own-entry-exit-and-yield-on-amd64-and-arm64-and-every-other-platform-runs-the-interpreter.md)
  names amd64 among the tier's platforms, and its seam 7 says the copy's CPU feature reads are replaced. This ADR
  gives that replacement its form.

## Context

**0203 put amd64 after the subset grows on arm64.**
[0204](0204-a-go-programs-module-compiles-on-the-interpreters-memory-calls-its-imports-through-the-interpreters-call-path-reads-a-static-table-shadow-owns-its-private-globals-and-runs-only-on-its-own-tier.md)
orders the four slices that grow it to what a Go program needs, on arm64. On amd64, `tier_other.go` declines every
module inside the subset with the reason `isa`. `janus.local`, where [0196](0196-v5-is-measured-end-to-end-on-two-program-sets-against-the-interpreter-and-wazeros-compiler-with-both-thresholds-pre-registered-and-a-layout-floor-on-every-run.md)
measures, is amd64, so no figure against 0196's thresholds exists until this slice lands.

**The arm64 port changed nothing in wazevo's backend that is about arm64.** Every file under
`internal/compile/backend/isa/arm64` differs from wazero v1.12.0's only by its notice, its build constraint, its
import paths, gofumpt's formatting, naked returns made explicit for the linters, and one constant that replaced
`wasmdebug.MaxFrames`. What Burroughs owns lives elsewhere:
- in the frontend (`internal/compile/frontend/burroughs.go`): the depth count, the poll, the exits;
- in package `compile`: the runtime half, the call loop, the stack, and the entry (`entry_arm64.s`).

**wazevo's amd64 backend is 11,689 lines of non-test Go** in `backend/isa/amd64` at v1.12.0, and imports outside
the backend's own packages are two:
- `internal/platform`, for `CpuFeatures`, which reads `golang.org/x/sys/cpu`. The engine's `go.mod` is empty, so it
  cannot be copied (0202, seam 7).
- `internal/wasmdebug`, for `MaxFrames` only, as on arm64.

**What the backend reads from the CPU, and what it assumes:**
- **BMI1 and ABM** are its only reads. With BMI1 it emits `TZCNT` for `ctz`, and with ABM `LZCNT` for `clz`. Without
  them it emits `BSF` and `BSR` with a fix-up for a zero input.
- **It assumes the rest.** `ceil`, `floor`, `trunc` and `nearest` emit `ROUNDSS` and `ROUNDSD`, which are SSE4.1.
  `popcnt` emits `POPCNT` with no fallback. Its vector lowering, which the subset declines, also emits SSSE3's
  `PSHUFB` for a splat and a shuffle. No scalar lowering emits it.
- **wazero itself requires only SSE4.1** before it compiles on amd64 (`compilerPlatformSupports`, in
  `internal/platform/platform.go`). SSE4.1 does not imply
  POPCNT: Intel's Penryn has the first and not the second. On such a CPU, wazero's code would raise an invalid-opcode
  fault at the first `popcnt`.

**amd64 has no default-NaN mode.** On arm64 the entry sets the FPCR's DN bit, so every NaN an arithmetic instruction
makes is the interpreter's canonical NaN, at no cost per instruction (0203, Amendment 1, item 2). SSE has nothing like
it:
- an invalid operation produces a NaN with its sign bit set, `0xffc00000`, which is not the interpreter's
  `0x7fc00000`;
- a NaN operand propagates with its payload, quieted.

The interpreter canonicalises the result of every arithmetic instruction (`canon32` and `canon64`,
`internal/interp/exec.go`), so without a repair the comparison arm differs wherever a NaN's bits are observed.

**amd64's frames chain their frame pointers through the stack.** Each frame saves its caller's `RBP` as an absolute
address. wazevo grows a stack by copying it, and on amd64 then walks the copy's chain and rewrites each saved `RBP`
by the distance the stack moved (`amd64.AdjustClonedStack`). arm64's copy needs no such pass. `compile`'s `grow`
copies the live part and has no such pass, because it was written for arm64.

**Three of CI's legs are linux or darwin, and only one is amd64.** The `build` job's legs are `ubuntu-24.04`
(amd64), `ubuntu-24.04-arm` and `macos-15` (arm64). Windows runs in its own job, which does not run the compiler lane.
No host this project uses is darwin/amd64.

## Options

1. **Copy `isa/amd64` as `isa/arm64` was copied, and replace `platform.CpuFeatures` with Burroughs's own read.**
   Chosen. It is the method 0202 chose, and the arm64 port shows that the backend needs nothing changed to sit
   under Burroughs's runtime half.
2. **Write an amd64 backend.** Declined. It is the work 0202's choice of a port exists to avoid.
3. **Read CPU features through the `amd64.v2` build tag** (set when `GOAMD64` is `v2` or higher, which includes
   SSE4.1 and POPCNT). Declined. Go's default is `v1`, so a default build of the tag would have no tier on
   amd64. A requirement on how an embedder builds Go is an API decision, and not this slice's.
4. **For NaNs, canonicalise in the backend's lowering, after each instruction.** Declined. The same select in the
   frontend is one change that every ISA without a default-NaN mode shares, it is visible to the SSA optimiser, and
   it leaves the copied backend unchanged. Cranelift's `enable_nan_canonicalization` setting, which wasmtime exposes
   as `Config::cranelift_nan_canonicalization`, does the same in its IR, before lowering.
5. **For NaNs, canonicalise only where a NaN's bits can be observed** (a store, a reinterpretation, a `copysign`,
   an `abs` or `neg`, a call, a return, a global). Declined for this slice. The rule is correct only with a use
   analysis that follows block parameters, and its witness would have to cover every observation point. It is a
   later slice's, if M1's reading shows the per-instruction cost.

## Decision

### The copy

- `backend/isa/amd64` is copied from wazero v1.12.0 into `internal/compile/backend/isa/amd64`, by the arm64 port's
  rules: wazero's notice and a line naming the file it came from, the `burroughs_compiler` constraint, Burroughs's
  import paths, and gofumpt. A change beyond those is marked in place with *"Changed for Burroughs"*.
- `wasmdebug.MaxFrames` is replaced by a constant, as on arm64.
- `platform.CpuFeatures` is replaced by the read below. No other line of the backend changes.
- wazevo's tests for the backend are not copied, as arm64's were not. The backend is witnessed through the tier, by
  the lane and the witnesses below.

### CPU features

- **A CPUID read in Go assembly** (`cpuid_amd64.s`, beside the copy) answers leaf 1 and leaf 7, sub-leaf 0, and
  extended leaf `0x80000001`. It replaces `x/sys/cpu`'s read, which is the same instruction.
- **The tier requires SSE4.1 and POPCNT.** These are the features the scalar lowering emits with no fallback. SSSE3,
  which only the vector lowering emits, is the SIMD slice's to require, when SIMD joins the subset. On a CPU
  without one of them, every module inside the subset is declined with the reason `cpu`, and its detail names the
  missing feature. As with `isa`, the subset is checked first, so a module outside it is counted by its own reason.
  The interpreter runs the module. POPCNT is required where wazero does not require it, for the reason in Context.
- **BMI1 and LZCNT are used where present,** as wazevo uses them, and the fallbacks run where they are not. LZCNT is
  read from its own bit (extended leaf `0x80000001`, `ECX` bit 5). wazero infers it from BMI1, BMI2 and POPCNT,
  because `x/sys/cpu` does not report it, and the inference is not the bit.
- The features are read once, at package initialisation. A test seam can clear them, so the decline and the
  fallbacks run on hardware that has every feature.

### NaNs

- **The frontend canonicalises the result of every arithmetic float instruction when its backend has no default-NaN
  mode.** That covers `add`, `sub`, `mul`, `div`, `min`, `max`, `sqrt`, `ceil`, `floor`, `trunc` and `nearest` at
  both widths, `f32.demote_f64` and `f64.promote_f32`. These are the instructions whose results the interpreter
  canonicalises.
- **The repair is a select.** A result `v` becomes `select(fcmp ne v v, canonical, v)`, with the interpreter's
  canonical NaN as a constant of `v`'s width. `abs`, `neg`, `copysign`, the reinterpretations, loads and stores are
  bit moves, and keep their payloads on both tiers.
- **The switch is per ISA,** set in the file that constructs the backend. arm64's says it has a default-NaN mode,
  which its entry sets, and amd64's says it has none. The copied backend is not asked, and there is no runtime flag.
- **What it costs is reported, not judged.** It is two or three instructions on every float result. M1's reading of
  Y is the first figure that can show it. Option 5's elision is the repair if that figure shows it, under its own
  witness.

### Entry, exits and the stack

- **`entry_amd64.s` is wazevo's `abi_entry_amd64.s`,** moved into package `compile` so the execution context's
  offsets come from `go_asm.h`, as `entry_arm64.s`'s do. amd64 has no FPCR to set and restore, so `entrypoint`
  keeps wazevo's jump to the preamble. The preamble and every exit sequence return to `entrypoint`'s caller, as on
  wazevo. Compiled code does not change `MXCSR`.
- **The runtime half is shared by both ISAs.** `call_arm64.go`, `tier_arm64.go`, `execmem_unix.go` and
  `memmove_arm64.go` become ISA-neutral files under one constraint. What differs by ISA is a small file per ISA:
  - the backend's constructor;
  - where an exit's argument slots start above the recorded stack pointer: 16 bytes on arm64, which records the
    frame size and the slot count, and 8 on amd64, which records only the size (each backend's
    `GoCallStackView`);
  - the copied stack's fix-up: none on arm64, `amd64.AdjustClonedStack` on amd64, called by `grow` after the copy;
  - whether the backend has a default-NaN mode.
- **The execution context's layout is shared.** Its Burroughs fields, such as `savedFPCR`, stay in it on amd64,
  unused there, so one layout test covers both ISAs.

### Where it runs

- **linux/amd64.** It is the platform CI's `ubuntu-24.04` leg and `janus.local` run.
- **darwin/amd64 and windows/amd64 keep declining `isa`.** 0202's list names both, and this slice does not
  reach them. No host this project uses is darwin/amd64, so nothing could witness the tier there. Windows needs
  `VirtualAlloc` for executable memory (0202, seam 7) and a lane in the Windows job, and that is a later slice's.

### The lane and the floors

- **The floor becomes per ISA.** `reachFloor` (`internal/spec/tier_on_test.go`) is keyed by `GOARCH`, and amd64's is
  re-based from its own count in the slice's PR. The slice expects amd64's count to equal arm64's, and any
  difference is named by its decline reason in that PR.
- **The comparison arm runs on amd64** with no difference on the core board, and the seeded neuter fails rows by name
  on `ubuntu-24.04`.

### Witnesses the slice carries

Each has a neuter that fails:
- **reach:** the core board's compiled count on amd64 at its floor. The neuter, every module declined, fails it;
- **NaNs:** a NaN with a payload through each canonicalised instruction gives the interpreter's bits on amd64. The
  neuter, amd64's switch saying it has a default-NaN mode, gives the quieted payload, or `0xffc00000` for an
  invalid operation;
- **CPU:** with the feature seam cleared, a module is declined `cpu`, naming SSE4.1. The neuter, the check skipped,
  compiles it. `clz` and `ctz` with BMI1 and LZCNT cleared answer as the interpreter does for zero and for each
  single-bit input;
- **the stack:** after a call grows its stack, every saved frame pointer in the chain lies inside the new stack. The
  neuter, `grow` without the fix-up, leaves the chain in the old one;
- **Set P:** `xbench check` with the tier arm passes on all twelve programs on `janus.local`, through pueue's
  `build` group, because it is unmeasured, with each program's decline count 0.

Before the PR, the slice's claims are confirmed on amd64 by `scripts/xcheck-amd64.sh`, which runs on `janus.local`
natively, and the PR names that instrument.

## Consequences

- **The tier runs on both ISAs CI's `build` job has,** and M1 can read Y on `janus.local`.
- **amd64 pays for canonical NaNs, and arm64 does not.** The cost is in every float-heavy figure M1 reads on janus,
  and it is reported beside the reading.
- **On amd64 the tier needs Intel's Nehalem (2008) or AMD's Bulldozer (2011) or later,** the first of each with
  SSE4.1 and POPCNT both. An older CPU runs the interpreter, declined `cpu`.
- **darwin/amd64 and windows/amd64 stay on the interpreter,** and 0202's platform list is reached in part, with each
  remaining platform's reason recorded here.
- **The copied backend stays wazevo's,** so a later wazero fix applies to it as it would to arm64's.

## Amendment 1 (2026-12-28, the amd64 slice, #1903): what the slice found

1. **The select costs ten instructions, not two or three.** The Decision priced the NaN repair at *"two or three
   instructions on every float result"*. That figure counted a compare and a conditional move. On amd64 the backend
   lowers `fcmp ne v v` to `ucomiss`, two `setcc`s and an `or`. It does not fuse an `fcmp` into a select (its own
   `TODO`). So the select tests the flag again, and SSE's conditional move is a branch over a `movss`, made after
   register allocation. Read from the compiled `f32.add` on `janus.local`, the repair after the `addss` is:
   `ucomiss`, `setp`, `setne`, `or`, `movzx`, a `mov` and a `movd` to build the canonical NaN, `test`, `je` and
   `movss`. That is ten instructions, one of them a branch. The cost is still reported, not judged: M1's reading on
   janus carries it. Fusing the compare into the select is a later slice's, if that reading asks for it.
2. **`select t*` was read at two bytes.** wazevo's frontend stepped past the type vector on the premise that
   validation fixes its length at one. Validation fixes the value, not the encoding, so a valid module that spelled
   the length 1 as a non-minimal LEB128 failed to compile, and was declined, on both ISAs. The interpreter's own
   control-flow tests give it `select (result)`, a zero-length vector, on a path that does not validate. There the
   frontend read the function's `end` as the type, and on amd64 the compiled function ran into the bytes past it.
   That fault was this slice's first native reading. The frontend now reads the vector at its encoded length
   (`skipSelectTypes`), on both ISAs. Its witness is `TestATypedSelectsVectorIsReadAtItsEncodedLength`, one valid row
   and one unvalidated row, and both rows fail under wazevo's step on both ISAs.
3. **The CPUID read has an oracle.** The Decision's CPU witness clears the feature seam. A cleared seam shows what a
   missing feature does, not that the read is right, and the CPUs this project uses have every feature the read
   asks about. So a second witness compares the read with the kernel's: `/proc/cpuinfo`'s `sse4_1`, `popcnt`, `bmi1`
   and `abm`, which is the kernel's name for LZCNT. Its neuter, the instruction returning zero, fails all four on
   janus. `clz` and `ctz` are witnessed both ways: with BMI1 and LZCNT cleared they answer as `math/bits` does,
   zero included, and the cleared compilation differs from the CPU's own. That difference is what shows the
   features reach the backend, and its neuter, the backend's features fixed rather than read, makes the two the
   same.
4. **The frame-pointer witness is white-box.** An unmoved chain returns its caller onto the old stack. That is
   wrong only once the collector reuses the old stack's memory, so a compiled program that grows its stack passes
   under the neuter until that happens. The witness gives `grow` a stack holding a chain of three frames, and
   checks every link in the copy against the new stack. Under the neuter the first link names the old stack.
5. **The floors stay keyed by platform.** The Decision said `reachFloor` would be *"keyed by `GOARCH`"*. It was
   already keyed by `GOOS/GOARCH`, which can tell darwin/amd64, which has no tier, from linux/amd64, which does. So
   only linux/amd64's row moves: from 0 to 865, its own count, read on janus. That equals arm64's, as the Decision
   expected, so there is no difference to name.
6. **The seeded neuter ran on janus, not on CI.** The Decision put it on `ubuntu-24.04`. CI's tagged step builds
   without `burroughs_compiler_seeded`, on every leg, as it did on arm64's. So the neuter ran through
   `scripts/xcheck-amd64.sh` on janus, natively: 52 rows differ, named by file. That is arm64's count. The comparison
   arm compared 56,864 invocations with no difference.
7. **One copied file is renamed.** wazevo's `backend/isa/amd64/stack.go` is copied as `unwind_stack.go`, which is
   arm64's name for its counterpart. The tree cites `internal/validate`'s `stack.go` by its bare name, and a second
   `stack.go` made five of those citations name no file. `internal/testenv`'s positional census caught it. The
   file's header names the file it came from and the rename.
8. **The yield witness judges an order, not a ratio** (#1914). 0203's witness held the collection to a quarter of
   the loop's time. A loaded `ubuntu-24.04-arm` runner, on T5's PR, stretched a prompt collection to 2.9 s against a
   5.5 s loop. Since the slice runs that witness on a second ISA, it now asks how much of the loop is left when the
   collection returns, at least 100 ms. Under its neuter, a countdown that never runs out, the collection returns
   after the loop.
9. **The reading** (2026-12-28, linux/amd64 on `janus.local`, pueue's `build` group, unmeasured), at 81af3633. That
   is the slice's commit before its rebase onto main, which brought in two tests, a decision doc and nothing the tier
   runs.
   - The tagged suite passes natively: `go test -shuffle=on -tags burroughs_compiler ./...`, task 415.
   - `scripts/xbench.sh check --rev 81af3633` reports *"13 programs agree on 5 arm(s)"* (task 416). Each program's
     reach reads `1 compiled, 0 declined` at both sizes, which is 26 lines.
   - The witnesses of items 2 to 4 and the NaN witness fail under their neuters: tasks 408 and 409 hold those runs,
     and task 410 holds the lane's. Item 8's neuter was run on darwin/arm64. The countdown it changes is set in
     `call_native.go`, which both ISAs share.

## Amendment 2 (2026-12-31, A3 of the v0.27.0 plan, #1945): option 5, in a local form

**Why now.** The Decision said that option 5's elision *"is the repair if that figure shows it, under its own
witness"*. A2's reading shows it ([#1944](https://github.com/scttfrdmn/burroughs/issues/1944); janus, pueue's
`measured` group, task 435, at a0f6b710, by [0209](0209-ys-gap-is-attributed-by-ablation-one-measurement-only-build-per-burroughs-change-to-wazevo-an-arm-with-all-three-removed-the-tiers-own-layout-floor-and-a-pre-registered-reading-of-1931s-second-trigger.md)'s
rule):
- Removing NaN canonicalisation moves Set P's geomean by −9.28%, the largest of the three changes.
- It holds the largest share of four programs' gaps to wazero: mandelbrot 0.77, nbody 0.75, turing 0.64 and
  spectralnorm 0.54.

Amendment 1, item 1, explains why the cost is that large: each canonicalisation is ten instructions, one of them a
branch.

**The rule.** A pass in the copied SSA package elides a canonicalisation that no use can observe. It runs after
nop elimination and before dead-code elimination, which then removes the elided compare and select.
- **A canonicalisation** is any `s = select(fcmp ne r r, k, r)` whose `k` is a constant. When `r` is a NaN, `s` is `k`
  whatever `r`'s payload was, so the shape erases a payload whoever wrote it. The frontend's `canonNaN` writes it
  with the interpreter's canonical NaN as `k`.
- **`s` is elided, and its uses take `r`,** when every use of `s` is one of these:
  - an instruction whose result does not depend on a NaN operand's payload or sign: a float compare, or a conversion
    to an integer, which traps or saturates on every NaN;
  - one of the thirteen arithmetic instructions the Decision names, whose own result is canonicalised by the same
    shape. Each gives a NaN whenever an operand is a NaN.
- **Every other use observes the bits,** and keeps the canonicalisation:
  - a store, which covers a global;
  - a call's argument, or a return;
  - a block argument;
  - a select;
  - a reinterpretation;
  - `abs`, `neg` and `copysign`, in either of `copysign`'s operands. A NaN's sign reaches their results, and
    `copysign(1, s)` reads `s`'s sign whether or not `s` is a NaN.

**Why it is right, by induction over the uses.** Take the values an observing use reads. Each one is either a kept
canonicalisation's result, or a value the pass never touched: a load, a parameter, a bit move's result. Take any
value whose canonicalisation was elided. It reaches only payload-insensitive uses, and arithmetic whose own result
is canonicalised in its turn. Where it is a NaN on one tier, it is a NaN on the other, and a value that is not a NaN
has the same bits on both tiers. So the tiers agree on every bit an observing use reads.

**Why it is local, and what that costs.** The Decision declined option 5 because *"the rule is correct only with a
use analysis that follows block parameters"*. This rule follows none. A block argument observes, so it needs no
analysis past one instruction's uses. The cost is that a loop-carried value keeps its canonicalisation once per
iteration. Following block parameters is a later slice's, if the reading below shows what remains is there.

**What it elides, read before any code is committed.** This was read from a prototype of the pass at 3877a008, on
darwin/arm64, with canonicalisation forced on as amd64 has it. It counts the canonicalisations left in each
function's SSA after the passes, in the Game's programs built as xbench builds them. These are static counts, not
weighted by execution:

| Program | Functions read | Kept without the pass | Kept with it |
|---|---|---|---|
| nbody | `main.advance`, `main.energy`, `main.nbody` | 60 | 17 (`main.advance`: 31 → 9) |
| mandelbrot | `main.main` | 15 | 6 |
| spectralnorm | `main.eval_AtA_times_u`, `main.main` | 12 | 7 |
| fasta | `main.randomFasta` | 2 | 2 |

**Where it runs.** The pass matches the shape and not an ISA. arm64's frontend writes no canonicalisation, because
the entry sets the default-NaN mode, so arm64's code is unchanged. The ablation arm `tier-nonan` writes none either.

**Witnesses, each failing under its neuter:**
1. **A chain at every observation.** A payload NaN, and an invalid operation's negative NaN, go through a chain of
   arithmetic whose inner canonicalisations the pass elides. The chain reaches each observing use above in turn,
   and also `f32.demote_f64` and `f64.promote_f32` in the chain. Every observed value has the interpreter's bits.
   - On amd64 the comparison is in the bits.
   - On arm64 the same rows pass trivially, under the default-NaN mode.
   - **Neuter:** the pass treats every use as payload-insensitive. It runs on janus, and every observation row must
     fail, so the witness is known to cover each one.
2. **The yield.** A function's canonicalisations are counted in its SSA after the passes, with canonicalisation
   forced on, on both ISAs. A chain ending in a return keeps exactly one. A chain read only by a compare keeps none.
   **Neuter:** the pass not run, which keeps every one.
3. **The lanes.** The tagged core board's comparison arm runs on amd64 on janus. The spec suite's NaN rows are among
   its 56,864 invocations, and no answer may differ from the interpreter's.

**The reading, pre-registered here, before any figure is taken.**
- After the implementation merges, xbench's `--ablate` arms are run again on janus's `measured` group, by 0209's
  protocol.
- NaN canonicalisation's share of each program's gap is posted on #1945 beside A2's.
- **Forecast:** the share falls in each of the four programs above. It is reported, not judged, and it sets no
  threshold.

**What it does not change:**
- the thirteen instructions canonicalised;
- the frontend's select;
- the copied backend;
- any answer.

Fusing the compare into the select (Amendment 1, item 1) stays a later slice's.
