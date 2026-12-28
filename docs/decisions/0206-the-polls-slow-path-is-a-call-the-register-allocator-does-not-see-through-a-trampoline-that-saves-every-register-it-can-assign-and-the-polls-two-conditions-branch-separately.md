# 0206 — the poll's slow path is a call the register allocator does not see, through a trampoline that saves every register it can assign, and the poll's two conditions branch separately

Date: 2026-12-28 · Status: **accepted**, as P1 of the v0.26.0 plan
([#1893](https://github.com/scttfrdmn/burroughs/issues/1893), row
[#1885](https://github.com/scttfrdmn/burroughs/issues/1885)). Scott approved that plan in plan mode on 2026-12-28,
with two answers: *"Go programs + amd64 + Y"* and *"Defer threads"*. The plan's P1 reads: *"If it holds, move the
slow path out of line, so the loop keeps the inline load and countdown."*
- **Provenance:** the approval was given in plan mode and has no comment to cite, so commits resting on it are
  `Ratio-Class: carried`.
- **What it does not touch:** no contract text, no public symbol, no default, and no gate's default. The tier stays
  behind the `burroughs_compiler` build tag, off ([0203](0203-gate-compiler-is-a-build-tag-its-tier-compiles-a-module-whole-or-declines-it-to-the-interpreter-and-its-lane-runs-the-tree-under-the-tag-with-the-interpreters-answers-as-oracle-and-a-compiled-count-as-reach.md)).
  No stamped ADR is reversed. The poll stays where 0202 and 0203 put it, at every function entry and loop header,
  with the same countdown and the same stop request.

## Context

The poll ([0203](0203-gate-compiler-is-a-build-tag-its-tier-compiles-a-module-whole-or-declines-it-to-the-interpreter-and-its-lane-runs-the-tree-under-the-tag-with-the-interpreters-answers-as-oracle-and-a-compiled-count-as-reach.md),
frontend `insertPoll`) decrements a countdown, reads the calling thread's stop request, and calls the
check-module-exit-code trampoline when either says so. #1885 measured it with `loopbench` on darwin/arm64, locally and
unmeasured: +58.64% on `Tight` and +77.34% on `Wide`, at a countdown that never ran out. P1's first reading, on
`janus.local` in pueue's `build` group, read the compiled loops on linux/amd64. It is posted on #1885:
- **The loop's live values live in stack slots.** In `tight`, `$n` is reloaded after the poll and stored at the back
  edge on every trip. In `wide`, `$n` and `$acc` both are, and the back edge shuffles them through a third slot.
- **The reason is the call on the slow path.** The register allocator (`backend/regalloc`, `releaseCallerSavedRegs`)
  releases every caller-saved register at any instruction that reports itself a call, whether or not the call is
  taken. The check-module-exit-code trampoline is wazevo's Go-function trampoline, and it saves only the callee-saved
  set (`calleeSavedVRegs` on amd64, `calleeSavedRegistersSorted` on arm64), so the allocator is right to assume the
  rest are lost.
- **The fast path is fourteen instructions,** because the frontend joins its two comparisons with a `bor`. The
  backend materialises each comparison with `setcc` and `movzx`, then joins them and tests the result, where two
  compare-and-branches would do.

wazevo already has a call the allocator does not see. The stack-grow sequence is emitted by the backend after
allocation, in the prologue, and calls a trampoline (`CompileStackGrowCallSequence`) that saves and restores a fixed
register set itself.

## Options

1. **Keep the call and report its cost beside M1.** Declined. The cost is in every 0196 figure on both ISAs, and
   P1's reading shows it is the allocator's response to the call, not the poll's own instructions.
2. **Poll less often:** at function entry only, or on every Nth back edge by a second counter. Declined. 0202 puts a
   poll at every loop header because a call-free loop must reach §3's stop and let a collection proceed, and a
   second counter is a second load and store in the same loop.
3. **A resumable exit in place of the call.** wazevo's exit sequences are not resumable: they restore Go's stack and
   frame pointers and return to the entry's caller. A resumable one would have to save every live register, which is
   option 4's trampoline with more code, and #1885's one attempt at it was declined by the subset.
4. **A call the allocator does not see.** The slow path becomes a backend instruction that does not report itself a
   call, through a trampoline that saves and restores every register the allocator can assign. Chosen.

## Decision

### The slow path

- **The frontend marks the poll's call.** `insertPoll` still emits a `CallIndirect` through the check-module-exit-code
  trampoline's address, with a signature whose new field `PreservesRegisters` is set (`ssa.Signature`, Changed for
  Burroughs). Nothing else in the frontend sets it.
- **Each backend lowers a marked call to its own instruction kind,** which is not `call` or `callIndirect`, so the
  allocator neither releases caller-saved registers nor treats it as a call site. It uses the execution context's
  register and defines nothing.
  - On amd64 it moves the execution context into `rax` around the call, saving and restoring the `rax` it found.
  - On arm64 it does the same with `x0`, and saves and restores `lr`, which `blr` overwrites.
- **The poll trampoline saves every register the allocator can assign** on its ISA (each backend's `regInfo`),
  where the Go-function trampoline saved only the callee-saved set. It checks its own stack bounds first, as that
  trampoline does (`insertStackBoundsCheck`), because the calling function's frame budget does not count it. It then
  exits to Go as that trampoline does, with `ExitCodeCheckModuleExitCode`, and Go's side is unchanged: it resets the
  countdown, yields, parks on a stop, and re-enters at the trampoline's return. It is compiled once per module beside
  the Go-function trampolines (`compileShared`).
- **Nothing walks a stack across it.** The tier names a trap through the interpreter, not through a compiled stack
  trace. amd64's frame-pointer walk runs only at a stack grow, and no grow can happen while the poll trampoline is
  live, because a grow is a function prologue's. So the trampoline's frame is laid out for its own save and restore
  alone.

### The fast path

- **The two conditions branch separately to the slow block:** the countdown's sign, then the stop request. Nothing
  joins them into a value. The countdown is still decremented and stored first, and the stop request still read on
  every poll, so what a poll observes does not change.

### Witnesses

Each has a neuter that fails:
- **every register survives a poll that fires:** a function keeps more values live across a loop than either ISA has
  callee-saved registers, in both integer and float registers, with a countdown that runs out on every trip, and
  returns their sum. The neuter is the poll trampoline saving only the callee-saved set, which corrupts the sum;
- **a stop reaches a call-free loop, and a collection does not wait for one:** 0203's witnesses, unchanged, on both
  ISAs;
- **the lane:** the core board's comparison arm finds no difference, and `reachFloor` does not move.

The cost is re-read with `loopbench` on both ISAs, locally and unmeasured, with the poll and without it, as #1885
read it. It is reported, not judged, and M1 reads Y after this lands.

## Consequences

- **A loop keeps its values in registers across the poll** on both ISAs, and the poll's fast path is the countdown's
  load, subtract and store, the stop request's two loads, and two branches.
- **A fired poll costs more:** a save and restore of every assignable register, where the Go-function trampoline's
  saved the callee-saved set. A fired poll is one in `PollInterval` trips, or a stop.
- **The copied backends carry a Burroughs instruction kind each,** marked in place, and `ssa.Signature` carries one
  field. A later wazero change to call lowering is merged around them.
