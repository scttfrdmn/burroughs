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

## Amendment 2 (2026-12-31, #1963): the countdown counts instructions, and each poll is weighed by its region

Recorded in #1963's repair PR, before it merged. The Decision's intent is unchanged. The poll stays at every function
entry and loop header, its call is still out of the allocator's sight, and its two conditions still branch separately.
Only the countdown's unit changes.

1. **The defect.** Each poll subtracted one, so compiled code returned to Go once in `PollInterval` (1<<20) polls,
   however much work lay between two of them. Go cannot preempt compiled code, so a stop-the-world waits for the
   countdown, and it waited 1<<20 trips of a loop whatever the loop's length.
   - **The specimen** is `TestAThreadIsAtASafepointOnlyWhenEveryCallerOnItIsSuspended`. Its loop body is 40000
     unrolled `i32.atomic.rmw.add`, and its module has compiled on the tier since H2 (#1937), because its memory is
     shared.
   - **What it did:** on #1962's CI it held a collection until `internal/interp`'s 660 s timeout. The dump shows a GC
     worker `[stopping the world]` and the compiled loop `[running]`.
   - **What it falsified** is the Decision's *"a collection does not wait for"* a call-free loop, for loops with long
     bodies. 0203's yield witness spins a loop of 9 instructions, so it could not see this.
   - **Not reproduced in isolation.** Under `GOGC=5`, ten runs of the test alone passed with the weights neutered. The
     hang needs a collection to start inside the loop's window, which the package's other tests supplied on CI. The
     mechanism's witness is item 4.
2. **The repair.** Each poll subtracts its region's opcode count, as the frontend lowered it: a loop header its loop's
   body, from the `loop` to its `end`, and a function entry the whole body. The subtracted constant is set when the
   region's `end` is lowered (`weighPoll`, `frontend/burroughs.go`). Nothing reads it before the function is lowered,
   so this is the same as having known it at the poll. `PollInterval` becomes a count of instructions.
   - **Why that is a bound.** Wasm's control flow is structured, so the only backward edges go to loop headers, and
     every loop header polls. So a path from a poll that meets no other poll moves only forward through its frame's
     code. A frame's work between two of its polls is therefore at most the last poll's region, and a callee's work is
     charged to the callee's own polls. A nested loop's opcodes are counted in its enclosing region too, so the weight
     is a bound, not one path's count.
   - **The fast path keeps its instructions.** The subtrahend is a different constant, and no instruction is added. On
     arm64, a weight past `sub`'s 12-bit immediate is first moved into a register. Only a region over 4095 opcodes
     has such a weight, and there one instruction is a negligible share of the region.
3. **`PollInterval` is 1<<23**: 0203's 1<<20 times the 9 instructions of the loop its latency was read on, rounded
   down to a power of two. A loop of that shape returns to Go about as often as it did.
   - **Under the weights,** 0203's yield witness's collection took 2.6 ms.
   - **With every weight neutered to one,** it took 23.5 ms: 1<<23 polls of that loop, the old interval's unit at the
     new size.
4. **The witness is `TestACollectionDoesNotWaitForALongCompiledRegion`**, which has two rows. Each takes 300000 trips
   of a 20000-instruction region, and a collection requested during the run must return with at least 100 ms of it
   left.
   - **A long loop body:** under the weights, 346 ms of the run was left (darwin/arm64).
   - **A short loop calling a long function:** 717 ms was left.
   - **Its neuters**, run on darwin/arm64:
     - **Every weight one:** both rows failed. The collections took 345 ms and 754 ms, and returned after the code.
     - **Entry polls' weights one:** only the long function's row failed.
     - **Loop headers' weights one:** only the long loop body's row failed.
   - **The trip count is a constant,** so a slow runner lengthens the run without shrinking what is left of it. The
     test asserts that with every weight one, no run's countdown can run out.
   - **`TestEveryRegisterSurvivesAPollThatFires`'s countdown row** now takes 3<<20 trips, not `3*PollInterval`. Its
     loop's polls charge 169 instructions a trip, so the countdown runs out dozens of times in it.
5. **The reading.** `loopbench` on the tier, ten interleaved rounds through `make ab`, main (3877a008) against this
   change, on darwin/arm64, local and unmeasured. The host's load was about half its cores throughout, so the figures
   are not results:
   - **Tight:** ~, 77.31 → 77.09µs (p=0.796);
   - **Wide:** ~, 232.4 → 232.1µs (p=0.353).

   Loopbench's loops are not Go's shape, so the Go programs' fired polls are counted as well.

   5a. **Go programs return to Go far more often, and it costs under 0.3% of a run.** Go's wasm port wraps each function
   in one resume loop, so a loop header's weight is a whole function, while a trip runs a few of its blocks. The
   exit-count build (`burroughs_exitcount`, ADR 0209) counted each program's fired polls at its timed size, for main
   (3877a008) and for this change (2154c23b, this change on 3877a008, before its rebase onto H3), on darwin/arm64, unmeasured. Main's counts
   equal janus task 432's at b478aafd, so they are the module's and not the host's.

   | Program | Fired polls, main → this | Run | Priced at 97 ns |
   |---|---|---|---|
   | fasta | 211 → 23446 | 1.56 s | 0.15% |
   | mandelbrot | 301 → 36667 | 1.30 s | 0.27% |
   | nbody | 192 → 8038 | 1.31 s | 0.06% |
   | spectralnorm | 299 → 19118 | 1.26 s | 0.15% |

   - **The price** is two local benchmarks, unmeasured, which were not committed. A poll whose stop request is held
     costs 43.9 ns a trip over the countdown's 0.50 ns: the trampoline's exit and return. `runtime.Gosched()` costs
     53.4 ns.
   - **The trade is kept.** A larger interval would cut the cost and lengthen every wait. At 1<<23, a collection's
     wait is bounded by 1<<23 instructions for any loop. For a Go program that is about 35 µs, from mandelbrot's
     rate, where at 1<<20 polls it was 1.30 s / 301, about 4 ms.
   - **No forecast is registered against a timed run.** A3's post-merge `--ablate` run on janus's `measured` group
     (#1945) will carry this change. It times arms of one engine, so it cannot separate this change from A3's own.
     Its poll share is reported beside A2's. The table above is this change's reading.
6. **What it does not touch:** no contract text, no public symbol, no default, and no gate's default. The tier stays
   behind the `burroughs_compiler` build tag, off. No stamped ADR is reversed. 0203's choice of interval is restated in
   the new unit, not reversed.

## Amendment 3 (2026-12-31, #1965): the yield is a call whose prologue honours a pending preemption

Recorded in #1965's repair PR, before it merged. The poll's place, its countdown and its trampoline are unchanged.
Only what the slow path calls when the countdown runs out changes.

1. **The defect.** The slow path called `runtime.Gosched()`, and then re-entered compiled code through
   `afterGoFunctionCallEntrypoint`. Gosched is inlined into `Call`'s loop, and that entry is assembly with no stack
   check, so nothing on the path checked a preemption request that was already pending.
   - **A stop-the-world was honoured,** because `schedule()` stops a P while `gcwaiting` is set.
   - **A collection's stack scan was not.** `suspendG` waits for the goroutine to stop at a safe point, and async
     preemption cannot land in compiled code. Gosched left the goroutine runnable only for the microseconds before
     its P ran it again, so the scan caught it only by sampling inside that window. Under OS-level CPU contention it
     missed for up to seconds.
   - **The specimen** is Amendment 2's witness. Its long-loop row failed on three of six Linux CI legs after #1964
     merged: main's ubuntu-24.04, and both of #1962's. The collections took 356–610 ms of runs of 456–652 ms. #1914's
     stretched collections, on a loaded arm64 runner, were probably the same defect; that issue repaired the witness's
     verdict instead.
2. **The repair.** The slow path calls `pollYield`, a `//go:noinline` function that calls Gosched. It makes a call, so
   it has a stack-check prologue, and a pending request has set the goroutine's guard. So the call enters the
   runtime's `newstack`, where a stack scan's request parks the goroutine (`preemptPark`) until the scan resumes it,
   and a stop-the-world's yields. With no request pending, it is Gosched as before.
   - The prologue was read in the darwin/arm64 listing: `CMP R16, RSP` and `BLS` to `runtime.morestack_noctxt`.
     `-gcflags=-m` reports Gosched inlined into it.
3. **The reading.** The witness was run in a linux/arm64 container (`--cpus=4`, under 12 busy shell loops), six runs
   a binary. Both binaries were built with `go test -c` on darwin, at 021a8d9e, the second with this change:

   | Yield | Long loop body's collection | Long function's collection |
   |---|---|---|
   | Gosched, called directly | 1.245 s, 108 ms, 15 ms, 608 ms, 32 ms, 34 ms | 142 ms, 27 ms, 23 ms, 1.727 s, 10 ms, 2.430 s |
   | `pollYield` | 11 ms, 26 ms, 31 ms, 17 ms, 18 ms, 18 ms | 29 ms, 108 ms, 106 ms, 16 ms, 9 ms, 11 ms |

   In a quiet container, and on darwin, both binaries' collections were 2–9 ms.
4. **The witness's limit.** The defect needs contention from outside the process. Go code that competes inside it is
   preemptible, and keeps the goroutine runnable longer, which closes the window rather than widening it. So no
   in-test neuter fails deterministically. The CI row is the standing witness, and it failed under the defect on
   three of six legs. The table above is the neuter's reading.
5. **What it does not touch:** no contract text, no public symbol, no default, and no gate's default.
