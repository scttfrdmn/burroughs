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

## Amendment 1 (2026-12-28, the poll's implementation, #1885): what the implementation found

Recorded in P1's implementation PR, before it merged. None of it changes the Decision's intent: the poll's call is not
a call to the allocator, its trampoline saves every register the allocator can assign, and the two conditions branch
separately.

1. **The trampoline has no stack bounds check of its own, and has the stack-grow sequence's shape.** The Decision gave
   it the Go-function trampoline's check (`insertStackBoundsCheck`). That check calls the stack-grow sequence when the
   stack is short, and on arm64 the grow sequence saves `saveRequiredRegs`, which leaves out x8 to x17, x29 and v8 to
   v17. A grow is otherwise only a prologue's, where no caller-saved register holds a live value. At the poll they do,
   so a grow inside the trampoline would lose them. So:
   - the function that polls counts the poll's stack in its own budget, `pollCallFrame`, which is 32 bytes on both
     ISAs: the call site's 16-byte save area, then a call's 16. Its prologue's bounds check already covers that;
   - the trampoline (`CompilePollTrampoline`, a new `backend.Machine` method) takes no stack beyond it. It saves,
     exits with `ExitCodeCheckModuleExitCode`, and restores on re-entry, as `CompileStackGrowCallSequence` does. It has
     no Go-call slice, because Go reads nothing from the poll's stack;
   - so no grow can happen while the trampoline is live, and the Decision's *"Nothing walks a stack across it"* holds
     without exception.
2. **The call sites.** Each moves the trampoline's address off its register before the execution context moves into
   the context register, because the allocator may have put the address there.
   - **arm64:** one instruction kind, `pollCall`, encoded as five words. They are `stp x0, lr, [sp, #-16]!`, then
     `mov x27, addr`, `mov x0, ctx`, `blr x27`, and `ldp x0, lr, [sp], #16`. x27 is the backend's temporary, which the
     allocator never assigns.
   - **amd64:** `pollCall` is expanded after allocation, as the backend's other sequences are, so RSP moves only after
     every RSP-relative spill slot is placed. The expansion is `sub $16, %rsp`, then `mov %rax, 8(%rsp)` and
     `mov addr, (%rsp)`. Then comes `mov ctx, %rax` (unless ctx is rax), then `call *(%rsp)`, `mov 8(%rsp), %rax`, and
     `add $16, %rsp`.
3. **The save set is derived, not listed:** every register in the backend's `regInfo.AllocatableRegisters` but the
   context register (x0, rax). That is 58 on arm64, lr included, since lr holds the trampoline's own return address
   while Go runs. It is 29 on amd64. Both fit the execution context's 64 slots, which the trampoline asserts.
4. **The stop request is tested as its own value:** `brnz` on the loaded word, which arm64 lowers to one `cbnz`. It is
   not compared against a zero first.
5. **The witness, `TestEveryRegisterSurvivesAPollThatFires`,** keeps 20 i64 and 20 f64 values live across a call-free
   loop and fires the poll two ways.
   - **The stop request held set:** every trip leaves to Go.
   - **The countdown:** it runs out once in each `PollInterval` trips, not on every trip as the Decision worded it,
     because making it run out every trip would need a seam into the engine's countdown.
   - **The test's poll keeps 24 float64 values live in Go,** standing in for the goroutines a yielding thread runs.
     Without it the float half could not fail, because the poll's own Go side touches no float register. With only
     the callee-saved floats saved, the float half passed until the stand-in was added.
   - **A lost loop counter hangs rather than miscounts,** so the loop is bounded at 30 s.
   - **The neuters' records.** Each was run on the slice's first commit, before item 6's fix and before the rebase
     onto A1, with the neuter applied to the tree. janus's runs were in pueue's `build` group.

     | Neuter | Platform | Held stop | Countdown |
     |---|---|---|---|
     | Only the callee-saved set (and lr on arm64) | darwin/arm64 | hung; failed at the 30 s bound | hung; failed at the 30 s bound |
     | Only the callee-saved set | linux/amd64, task 417 | hung; failed at the 30 s bound | integer sum 167733673830224, want 660851440 |
     | Every integer register, callee-saved floats only | darwin/arm64 | float sum 312868.125, want 457090 | passed |
     | Every integer register, callee-saved floats only | linux/amd64, task 418 | float sum 43056375.5625, want 457090 | passed |

     In the float neuter the countdown case passes on both ISAs, because nothing its exit runs in Go touches a float
     register. So the float half is witnessed by the held stop, and the integer half by both cases.
6. **A branch on a split critical edge kept no compare fused into it, in every compiled function.** The countdown's
   `icmp` and its `brnz` lowered as a materialised compare and a test: `cset` and `cbnz` on arm64, and `setl`,
   `movzbq`, `test` and `jne` on amd64. The backend fuses a compare into a branch only when both are in one
   instruction group. `splitCriticalEdge`, in wazero v1.12.0's `ssa` passes, gives the branch it puts in the original's
   place group 0, so no compare could fuse into a conditional branch on a split edge, the poll's or any other. The
   new branch now takes the original's group (`pass_blk_layouts.go`, marked as changed for Burroughs).
   - **The witness,** `TestASplitEdgesBranchKeepsItsComparesGroup`, lowers a loop whose exit and two polls branch on
     compares, and asserts each conditional branch's group equals its compare's. Under the neuter, the line removed,
     all three branches were in group 0, against their compares' 1, 9 and 16.
   - **The code:** the countdown's test is one `cmp` and `b.lt` on arm64, and `cmp $0` and `jl` on amd64 (janus,
     task 421). loopbench's Tight function on arm64 is 204 bytes, from 212.
   - **The lane** is green with `reachFloor` unchanged on both ISAs, and the comparison arm finds no difference. The
     change reaches every module the tier compiles, so the lane's 865 modules are its witness on behaviour, and the
     test above its witness on the mechanism.
   - **It is upstream's defect too.** Reporting it to wazero is outward-facing, so it is Scott's, and nothing here
     depends on it.
7. **The reading.** loopbench, ten interleaved rounds through `scripts/ab.sh`, at the slice's head before its rebase
   onto A1. Every arm is unmeasured: darwin/arm64 is the author's machine, and linux/amd64 is janus's `build` group
   (task 422). The base arms are the old poll, at A1's head (a512b704, merged as 000938bc), and no poll at all, a
   throwaway arm whose `insertPoll` returns at once.

   | Base → head | ISA | Tight | Wide |
   |---|---|---|---|
   | old poll → this slice | arm64 | ~ (77.29 → 77.61µs) | **−40.10%** (385.8 → 231.1µs) |
   | old poll → this slice | amd64 | **−18.30%** (141.9 → 116.0µs) | **−26.10%** (282.0 → 208.4µs) |
   | no poll → this slice | arm64 | +50.01% (51.88 → 77.82µs) | ~ (232.2 → 231.4µs) |
   | no poll → this slice | amd64 | +117.43% (53.48 → 116.28µs) | ~ (208.6 → 208.7µs) |

   - **#1885's hypothesis holds.** Its reading was +58.64% on Tight and +77.34% on Wide against no poll, on
     arm64. Wide's cost is gone on both ISAs: with the call out of the allocator's sight, the loop's live values stay
     in registers.
   - **Tight's cost is the poll's own instructions,** a load, a subtract, a store, two loads for the stop request and
     two branches, against a loop body of a few. It is recorded here, beside M1's reading, and not repaired: removing
     it means polling less often than once a trip, which is a different decision.
   - **Item 6 is what turned amd64's Tight from a loss into a gain.** Before it, this slice read +14.24% on Tight
     against the old poll on janus (142.1 → 162.3µs, task 419), and item 6 alone reads −28.28% (162.6 → 116.6µs,
     task 422). On arm64 item 6 alone reads no difference on either loop.
