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
