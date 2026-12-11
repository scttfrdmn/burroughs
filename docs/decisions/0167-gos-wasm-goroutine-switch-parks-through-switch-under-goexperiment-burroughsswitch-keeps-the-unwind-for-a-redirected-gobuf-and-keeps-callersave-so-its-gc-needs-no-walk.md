# 0167 — Go's wasm goroutine switch parks through `switch` under GOEXPERIMENT `burroughsswitch`, keeps the unwind for a redirected gobuf, and keeps callerSave so its GC needs no walk

Date: 2026-12-10 · Status: **accepted** as the actor's design under Scott's answer 3 of 2026-12-10, *"Fork guest witness"*, given in session in plan mode on the v0.20.0 plan and recorded on [#1570](https://github.com/scttfrdmn/burroughs/issues/1570) by the actor it was given to, so it has no independent provenance (*a `Status:` field is a citation to an approval*, [the law](../laws/decisions-and-thesis.md#a-status-field-is-a-citation-to-an-approval-and-approvals-are-artifacts-with-provenance)). The answer created the GOEXPERIMENT and put the fork's slices and its witness in the plan. The design below is not contract text, public API surface or a stamped ADR's reversal, so it is decided here under the #647 ruling rather than escalated. Row D7 ([#1575](https://github.com/scttfrdmn/burroughs/issues/1575)); implemented by K1 ([#1576](https://github.com/scttfrdmn/burroughs/issues/1576)) and K2 ([#1577](https://github.com/scttfrdmn/burroughs/issues/1577)); measured by M1 ([#1578](https://github.com/scttfrdmn/burroughs/issues/1578)). Follows G1's reading on [#1533](https://github.com/scttfrdmn/burroughs/issues/1533). Under [ADR 0087](0087-the-threaded-p3-fork-charter-a-geoexperiment-over-an-async-base-whose-threaded-tier-has-no-independent-engine.md)'s track rules.

## Context

Go's wasm backend switches goroutines by unwinding the wasm stack and rebuilding it lazily (G1, #1533):
- **Every Go function is resumable at its calls.** A call writes its return address to the goroutine's linear-memory stack, and the function dispatches on entry through a `br_table` to the block after that call.
- **`runtime·gogo` unwinds.** It sets `g` and `SP` from the gobuf, writes the target PC at `-8(SP)`, and returns `1`. Every caller returns `1` in turn, down to `wasm_pc_f_loop`, which `call_indirect`s the target at its resume point.
- **The rebuild is lazy, one frame per return.** When the re-entered function returns, the loop re-enters its caller, and so on.
- **The invariant this rests on is `callerSave`.** Every call op clobbers every wasm local, so no value is live in a local across a call.

The stack-switching proposal's `switch` suspends the running stack and installs another with no frames copied, which contract §7 S-2 asks to be flat in depth. `switchbench` measured that on janus (S2, #1530). This record is the fork's use of it.

**Every Burroughs mechanism this design needs is on main:**
- **the reach:** a `wasip1` guest supplies `FeatureStackSwitching` (ADR 0166, A2 #1572);
- **the crossing goroutine migration makes:** a `switch` on one agent to a continuation another agent suspended, witnessed with its one-shot race by E4 (#1573);
- **the contref table:** an ordinary instance table every agent of the instance reaches (ADR 0164 (i)).

S-1's sizing at a goroutine count in the thousands is S5's subject (#1574), and it is not a precondition of K1.

## Decision

### The GOEXPERIMENT

**`burroughsswitch`**, created on Scott's answer 3. It is independent of `burroughsspawn` in the toolchain's experiment set:
- K1 builds with `burroughsswitch` alone, on one agent (`GOMAXPROCS=1`);
- K2 builds with both, so goroutines migrate across agents.

With it off, the fork emits exactly what it emits today. M1's unwind arm is that build.

### Emission (`cmd/internal/obj/wasm`, `cmd/link/internal/wasm`)

- **One continuation type for every goroutine,** `$ct = cont [(ref null $ct)] -> []`, the proposal's green-threads shape. A `switch` hands its target the switcher's reference.
- **One tag,** `$sw : [] -> []`.
- **A table of `(ref null $ct)`,** because a contref cannot live in linear memory. It is an ordinary instance table, not a shared one.
- **The goroutine root,** a function of type `[(ref null $ct)] -> []` that stores the reference it receives, then runs `wasm_pc_f_loop` on its stack. A fresh goroutine's continuation is `cont.new` over it.
- **A per-agent root.** Each agent's entry, `_start` for the first M and the spawn door's `mstart` for every other, `resume`s its M's `g0` continuation under `(on $sw switch)`, because `switch` needs that handler on the stack.

### Runtime

- **`g` gains a table slot.** The slot is assigned when the `g` is allocated and returned to a free list when it is freed, so table growth follows the live `g` count. Continuations are one-shot, so a switch's target stores the reference it receives into the switcher's slot.
- **`mcall` becomes a switch to `g0`'s continuation.** Today `mcall` moves `SP` to `g0`'s stack and calls `fn` on the same wasm stack. That would leave a parked goroutine's continuation suspended inside `g0`'s `schedule` frames, on a linear stack every later `schedule` reuses (G1).
- **`g0`'s continuation discards its frames on each entry.** It is resumed inside the `switch` its last `gogo` made, and `schedule` never returns. So it unwinds its own shallow stack to a root loop that calls `mcall`'s `fn(g)`.
- **`gogo` has two arms, and a gobuf is classified by whether its PC is the park's own resume point:**
  1. **natural:** the target goroutine is parked inside `mcall`, and its gobuf's PC is the resume point that park recorded. `gogo` switches to its continuation, and `mcall` returns to its caller natively, with no unwind and no rebuild;
  2. **redirected:** anything else, which G1 names as `recovery`, `morestack`'s `newstack` and `Goexit`. If the target is the running goroutine, `gogo` takes today's arm: write the PC and unwind to the goroutine's own `wasm_pc_f_loop`. If it is another goroutine, `gogo` switches to its continuation with the redirect marked on the `g`, and the resumed `mcall` takes today's arm on its own stack.

  **K1 sweeps every `gogo` caller and every writer of `gobuf.pc`,** which G1 did not do, and records each one's class on #1576. A writer the sweep cannot classify stops K1 and is reported.
- **A fresh goroutine** has no continuation until its first `gogo`. That `gogo` makes one with `cont.new` over the goroutine root and switches to it. The root's `wasm_pc_f_loop` dispatches to the gobuf's PC as it does today.
- **`goexit` clears the slot.** The exiting goroutine's last switch hands `g0` its reference, and `g0` drops it, so the continuation is unreachable and the engine's weak registry prunes it (ADR 0165 (b)).
- **`systemstack` is unchanged.** It swaps `SP` and `g` around a native call and never parks.
- **The export pin stays.** A host call into a `//go:wasmexport` runs on the entered agent's root, and its completion must return to that root's `resume`. So the wrapper's `lockOSThread` bracket stays. G1 named this constraint, and it is the one [ADR 0162](0162-a-wasm-frame-is-a-record-on-its-stack-rather-than-a-go-frame-so-a-call-a-return-and-a-tail-call-are-turns-of-one-frame-loop-and-adr-0026s-option-c-is-taken-on-the-trigger-it-named.md)'s barrier record expresses in the engine.

### What is kept

- **`callerSave` is kept,** so no value is live in a wasm local at any park point. Go's GC therefore finds every pointer in linear memory, as today, and needs nothing from §7 S-3's walk (#14). Dropping `callerSave` is the code-quality payoff switching makes possible, and it is the trigger G1 named for the walk. It is not taken here.
- **The fork's preemption is untouched.** K1 and K2 change the switch path only, and nothing from the fork's preemption files is read. If the design turns out to need a change there, the slice stops and reports it, and nothing is built past that point.
- **ADR 0087's rules:**
  - the fork's code stays in its private tree, and nothing of it is committed here but a built artifact with its provenance (C8, #1579);
  - a missing Burroughs mechanism is filed and goes to Scott before anything is built against it.

## M1's forecast, written before any fork code under this record exists

### What the plan's sentence got wrong

The plan (#1570) forecast *"park and unpark flat in the parked stack's depth under switch, and linear under unwind"*. **The second half is false of a goroutine that parks repeatedly at one depth,** and G1's reading already says why: the unwind arm rebuilds the wasm stack one frame per *return*.
- A goroutine woken at depth d is re-entered at its innermost frame. The rebuild only reaches the frames it returns through, here the runtime's few frames between the user's loop and `mcall`, before it calls back down and parks again.
- So its next park unwinds those few frames, not d.
- **The unwind arm's park cost is linear in the frames re-entered since the last park, not in the goroutine's depth.** It is linear in depth only when the goroutine returns through its frames between parks.

So M1 has two rows, and each arm has a different shape in each.

### The rows

K2's guest source carries both rows as Go benchmarks. It is built twice at one fork commit: arm S with `burroughsswitch` on, and arm U with it off. `burroughsspawn` is on in both, and each arm runs at `GOMAXPROCS=1`, so neither row pays for migration. **K2's reading falsified that premise under `burroughsspawn`, so the arms are built without it** (*K2's reading*, below). The test binary is a `wasip1` command, so each row runs as `burroughs run --features=stack-switching <arm>.wasm -- -test.bench=<row>` and prints benchmark lines benchstat reads. Each row runs at a parked depth d of 1, 10, 100 and 1000.

- **ParkSteady:** a goroutine descends d frames, then loops on a receive and a send with a driver goroutine. One op is one unpark and one park of the deep goroutine, plus the driver's.
- **ParkCycle:** each op, the goroutine descends d frames, parks on a receive, is woken, and returns through all d frames.

### The forecast

1. **ParkSteady is flat in d in both arms.** In each arm, the depth-1000 median is within ±10% of the depth-1 median.
   - In S, no switch copies a frame (S2's slopes, task 353).
   - In U, the frames unwound per park are the ones re-entered since the wake, and that count does not depend on d.
2. **ParkCycle is linear in d in both arms,** because the descent is d calls in each.
   - **U's slope exceeds S's by at least 1.5×.** Slope is the per-frame cost, (t(1000) − t(100)) / 900. **M1's reading
     broke this by 0.6%, and names S's call, not its park, as the term** (*M1's reading*, below).
   - Per frame, U pays the call and return S pays, plus a return of `1` in the unwind and a `call_indirect` with a `br_table` dispatch in the rebuild. That is two dispatches over S's two, so the forecast's 1.5× leaves room for the call and return being the larger cost.
3. **The crossover is between depth 1 and depth 100 on ParkCycle.** S is faster than U at d = 100 and d = 1000. At d = 1, the two are within 2× of each other in either direction.

**Not forecast:** the ratio between S and U on ParkSteady. S pays two switches and `g0`'s root loop per park. U pays an unwind and a rebuild of the runtime's few frames. No figure for an unwind return or a `call_indirect` re-entry has been taken on this engine, so no direction is claimed. The ratio is recorded, not judged.

### The protocol

- janus.local and orion.local (cleared for arm64 on 2026-10-28), each in pueue's `measured` group;
- ten interleaved rounds per row and depth, read with benchstat;
- a null arm, U against U, within ±2% per row;
- each host judged separately, with its task id and concurrent-task count recorded.

If orion is not free, arm64 is reported as unmeasured, in those words.

**What a broken forecast does:**
- **A broken (1) on arm S holds the cut** until the depth-dependent term in S is found and named, because it would be a §7 S-2 departure in the consumer that S-2 is for.
- **Any other break is reported with its attribution and holds nothing.** M1 is recorded either way, which is closing condition 3 of the plan.

## Not decided here

- **Dropping `callerSave`.** That is the walk's trigger (#14, ADR 0165 (h)), on milestone 4 unscheduled.
- **The component path.** The fork's `GOOS=wasip3` guests are refused `FeatureStackSwitching` (ADR 0166) until ADR 0164 (f)'s question is answered.
- **Upstreaming.** Nothing here is proposed to Go.

## Consequences

- **A goroutine parked under arm S holds its whole wasm stack in its continuation's fiber.** Today that stack is unwound at every park, so the engine holds only the frames re-entered since. That is engine memory per parked goroutine, proportional to its native depth, and it is S5's sizing question (#1574) at a goroutine's scale.
- **Every stack growth still unwinds,** in both arms, because `morestack`'s `newstack` redirects the gobuf.
- **An artifact built under `burroughsswitch` runs only on an engine with cross-agent continuations,** which is Burroughs (ADR 0164 (i)). That is ADR 0087's tier statement again, and no independent engine checks it.

## Witnesses

- **K1, one agent:** a guest covering goroutine ping-pong, N goroutines parked at depth, `panic` and `recover` across a park, a deep recursion that grows the stack, and `Goexit`. Its stdout is compared with stock Go's native output by `cmp`. It is built twice, byte-identical, and run through `FeatureStackSwitching`.
- **K2, across agents,** at `GOMAXPROCS=4`. A count of switches whose target was last suspended on another agent is above 0, and at `GOMAXPROCS=1` it is 0. No such count exists in the engine today, so K2 adds it as a test-only hook, which is engine code in its own PR. **The zero half was falsified by K2's reading below**, and the witness keeps a different one.
- **C8, the release witness:** K2's committed binary with its `PROVENANCE`, in threads012's form.

## K2's reading ([#1577](https://github.com/scttfrdmn/burroughs/issues/1577), 2026-12-10)

**Where it was taken:**
- **The fork:** its private tree, branch `wasip3/k2`, code commits `df62ebb4b3` and `a0f8d2582e` on K1's `aa503dab2f`, with the toolchain rebuilt for `cmd/link`.
- **The guest:** a goroutine-heavy program with threads012's rendezvous. Its argument is `GOMAXPROCS`.
- **Three builds of it,** each built twice and byte-identical: `burroughsspawn,burroughsswitch` (on), `burroughsspawn` alone (off), and `burroughsswitch` alone (switch-only).
- **The engine:** each build run through `internal/wasi`'s `Run`, with stack switching, GC and exception handling on, which is what `FeatureStackSwitching` opens (ADR 0166). The engine is this tree at `1e20df6a`, counting with `CountCrossAgentSwitches`. That is the hook's commit on `d023646d`, before its rebase onto `58153344`, where it is `90e299b8` with the same diff. `58153344` changed no engine file.
- **The machine:** darwin/arm64, interactively, so no timing below is a result.
- **The oracle:** stock go1.27.5's native output at the same argument, compared by `cmp`.

| build | `GOMAXPROCS` | stdout | cross-agent switches | peak live agents |
|---|---|---|---|---|
| on | 4 | stock's, 3 of 3 | 12222, 13130, 11480 | 6 |
| on | 1 | stock's | 16 | 3 |
| off | 4 | stock's | 0 | 5 |
| off | 1 | stock's | 0 | 3 |
| switch-only | 1 | stock's | 0 | 1 |

**K2 adds three things to the design above:**
- **Each spawned M has its own root.** `mstart` exports an M root that stores the M's mp in a third global and resumes a `g0` root over the stock entry under `(on $sw switch)`, as `_start`'s root does for the first M.
- **The table declares a minimum of 4096 under `burroughsspawn`, because it cannot grow once a second M exists.** [ADR 0075](0075-a-table-reserves-to-its-declared-max-under-a-measured-ceiling-and-refuses-to-relocate-with-a-sibling-agent.md) refuses to relocate a table a sibling agent could hold. So a K2 program can allocate at most 4096 `g`s, `g0`s included, and the next one throws by name. The neuter that declared 0 died that way at the first growth.
- **`gogo` files the switcher under its M's `g0` slot, not the running continuation's,** and that changes which arm a preempted goroutine takes.
  - A preemption runs `schedule` on the preempted goroutine's own continuation while that goroutine is already runnable. With several Ms, another M can start it before this one switches away, so filing under its slot would write that slot from two agents. `g0`'s own continuation is suspended in a `gogo` and only ever resumed to unwind, so the borrowed one serves in its place.
  - A preempted goroutine's slot therefore stays null, and its next `gogo` takes the fresh arm. The redirected arm is left to `recovery`'s rewrite.

**The zero half is falsified.** Under `burroughsspawn`, a run at `GOMAXPROCS=1` has 3 agents, not one, and 16 of its switches cross between them. Two independent counts agree on the 16:
- the engine's count;
- a scratch count in the fork's `execute` of goroutines resumed on another M than their last one. It was never committed.

The fork's count names the mechanism. 14 of the 16 goroutines last parked in *"wait for GC cycle"*, and the sweeper and the scavenger once each: a GC cycle hands the one P between Ms.

So the witness's zero half is the switch-only build, on one agent, where the count is 0 and the stdout is stock's. At `GOMAXPROCS=1` under `burroughsspawn`, the count is reported, not asserted.

**M1's rows are built without `burroughsspawn`.** The rows section says each arm runs at `GOMAXPROCS=1`, *"so neither row pays for migration"*. Under `burroughsspawn` that is false at every GC cycle. Built with `burroughsswitch` on and off and no spawn, both arms run on one agent, which is the premise the forecast was written on. The forecast's numbers are unchanged.

## M1's reading ([#1578](https://github.com/scttfrdmn/burroughs/issues/1578), 2026-12-11)

**Where it was taken:**
- **The fork:** its private tree, branch `wasip3/k2` at K2's code, with no code change for M1. The record is `7b27a301b8`,
  `phase4/switch-m1.md`.
- **The source:** K2's guest, with both rows as Go benchmarks in a `_test.go` beside it.
- **The arms,** built as `go test -c` binaries, each built twice and byte-identical: S with `burroughsswitch`, U without
  it, and neither with `burroughsspawn`.
- **The engine:** this tree at `58153344`, as `burroughs run --features=stack-switching`. That is before K2's count
  (#1587), which costs arm S one atomic load per capture and per switch.
- **The host:** janus.local, pueue `measured` task 364, with no other task queued or running when it was submitted.
- **The protocol:** ten rounds, each running U, S and the null arm U2 once, in an order rotated by the round. Each row is
  read by its median.

| row | depth | U | S | S/U | null (U2/U) |
|---|---|---|---|---|---|
| ParkSteady | 1 | 345.6 µs | 356.4 µs | 1.031 | −0.12% |
| ParkSteady | 10 | 345.3 µs | 351.7 µs | 1.018 | +0.02% |
| ParkSteady | 100 | 345.2 µs | 351.3 µs | 1.018 | −0.18% |
| ParkSteady | 1000 | 345.4 µs | 351.9 µs | 1.019 | −0.01% |
| ParkCycle | 1 | 371.2 µs | 375.9 µs | 1.013 | +0.00% |
| ParkCycle | 10 | 382.0 µs | 383.7 µs | 1.005 | −0.01% |
| ParkCycle | 100 | 491.4 µs | 457.9 µs | 0.932 | −0.15% |
| ParkCycle | 1000 | 1588.8 µs | 1193.7 µs | 0.751 | −0.02% |

**Against the forecast:**
1. **ParkSteady is flat in d in both arms: holds.** t(1000) against t(1) is −0.06% in U and −1.26% in S. So nothing holds
   the cut.
2. **U's ParkCycle slope is at least 1.5× S's: broken, by 0.6%.**
   - U's slope is 1219.3 ns per frame and S's is 817.6, a ratio of 1.491.
   - Both arms are linear: from depth 10 to 100, the slopes are 1215.4 and 823.6.
3. **The crossover is between depth 1 and depth 100: holds.** S/U is 0.932 at d = 100, 0.751 at d = 1000, and 1.013 at
   d = 1.
- **The null arm is within ±2%: holds,** at worst 0.18%.
- **Not forecast, and recorded:** on ParkSteady, S is 1.8 to 3.1% slower than U.
- **benchstat's reading,** taken after #1590 merged, over task 364's U, S and U2 logs. The protocol named benchstat, and
  this section was first written from medians alone. Every S/U row differs at p ≤ 0.001 (n = 10), every U2/U row reads
  `~` (p ≥ 0.28), and its medians are the table's, row for row.

**(2)'s break is S's call, not S's park.** A park through `switch` adds nothing per frame: S's ParkCycle slope (817.6)
equals S's descent with no park at depth (819.9, run 1 below). U's slope is its descent (761.7) plus about 457 ns per frame
for the unwind and the rebuild. The ratio fell short because S pays more for the same descent, on guest code that is
byte-identical in both arms apart from its PC constants:
- **+7.6% per frame** in run 1's ParkCycle, where neither arm unwinds;
- **+5.9% per frame** in a descent with no park (task 365).

So the excess is the engine's. Every goroutine in arm S runs on a continuation's stack, and arm S's module also declares GC
types and a contref table. The reading does not separate those two, and #1589 is where they are separated. With S's calls
at U's cost, the ratio would be about 1.60.

**Run 1 (task 363) is not M1's ParkCycle, and is kept as the record of why:**
- **It never parked at depth.** On one P, a receive parks only if no sender is already waiting, and that build's warm-up
  let the driver send first. So its worker took the value without parking, and from then on parked at the top of its
  stack.
- **A count caught it.** U's `call_indirect`s per op were 16 at d = 1 and at d = 1000. A park at depth d under the unwind
  arm rebuilds d frames, so the count must be about d. The counter was scratch, in an extracted copy of the engine.
- **The repair pins the phase.** The worker sets a flag just before its receive, and the driver yields until it is set.
  After it, at d = 1000, U makes 1017 `call_indirect`s per op and S makes 8, with 4 `switch`es.
- **Its ParkSteady agrees with run 2's** within 0.3% on every row.

**arm64 is unmeasured.** orion.local did not resolve at any check during the session. The protocol names no other arm64
host, and a second lab host is a decision doc's business.

**This section discharges closing condition 3 of the plan (#1570), M1 recorded.**
