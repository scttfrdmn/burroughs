# 0202 — the compiler tier is machine code from an SSA pipeline ported from wazero's onto Burroughs's own entry, exit and yield, on amd64 and arm64, and every other platform runs the interpreter

Date: 2026-12-24 · Status: **accepted**, as B4 of the v0.25.0 plan
([#1845](https://github.com/scttfrdmn/burroughs/issues/1845), row
[#1851](https://github.com/scttfrdmn/burroughs/issues/1851)). Scott approved that plan in plan mode on 2026-12-22.
Its B4 row reads *"The choice is made from B3's gap and each form's cost. Resolving §10.1's text is contract text, so
it is held for Scott's sign-off."* On assembly his answer was *"Yes, assembly allowed, no cgo"*.
- **Provenance:** the approval was given in plan mode and has no comment to cite, so commits resting on it are
  `Ratio-Class: carried`.
- **What it does not touch:** no contract text changes in this ADR's PR. §10.1's text is proposed below and held for
  Scott's sign-off. No public symbol is added, no gate is added (that is B5,
  [#1852](https://github.com/scttfrdmn/burroughs/issues/1852)), and no stamped ADR is reversed.
  [0002](0002-interpreter-strategy.md) stands as the interpreter's form, and its recorded negative on closure
  compilation is one of this ADR's inputs.

## Context

**The gap is 74.9× on Set P.** B3 ([#1850](https://github.com/scttfrdmn/burroughs/issues/1850), task 398 on janus
`measured`, posted in comment 8035357532) timed the interpreter against wazero v1.12.0's compiler and wasmtime 49.0.3
on [0196](0196-v5-is-measured-end-to-end-on-two-program-sets-against-the-interpreter-and-wazeros-compiler-with-both-thresholds-pre-registered-and-a-layout-floor-on-every-run.md)'s
sets.
- **Against wazero,** the per-program ratios run from 41.9× (turing) to 117.3× (fannkuchredux), and the geomean over
  Set P's twelve programs is 74.9×. Against wasmtime the geomean is 190×.
- **What the thresholds need:** X needs the tier at half the interpreter's time on Set R, a 2× speedup. Y needs it
  within 1.10× of wazero's geomean on Set P with no program over 1.50×, which from B3 is a speedup of about 68× over the
  interpreter, and 78× on fannkuchredux.
- **Startup:** the interpreter runs an empty `main` in 0.159 s, wazero in 0.549 s, and wasmtime in 0.138 s. wazero's
  figure includes compiling the module, because the harness runs it with no `-cachedir`. Every figure is end-to-end, so
  a tier's compile time is inside its own.

**No interpreter form in the record moves a figure by 2×.** 0002 measured four program representations and dispatch
forms on one benchmark: the rewrite at ~11.9 µs, in-place at ~17.3 µs, in-place with a side table at ~21.9 µs, and
closure compilation at ~21.5 µs and 72 B/op. Their whole spread is under 2×, and the shipped form is the fastest of
them. A faster interpreter could at best reach X's edge. It cannot reach Y.

**The arm Y is judged against is an optimizing compiler.** wazero's compiler at v1.12.0 is wazevo
(`internal/engine/wazevo`): a frontend that lowers Wasm into SSA, an SSA package with its passes, a register allocator,
and an instruction-selecting backend for each of amd64 and arm64. Its non-test Go is 40,984 lines:

| package | lines |
|---|---|
| `frontend` | 5,731 |
| `ssa` | 5,678 |
| `backend` | 972 |
| `backend/regalloc` | 1,532 |
| `backend/isa/amd64` | 11,660 |
| `backend/isa/arm64` | 11,578 |
| `wazevoapi` | 960 |
| the engine package itself | 2,873 |

It lowers SIMD, the threads proposal's atomics, tail calls and exception handling (`try_table`, `throw`), and neither
GC nor stack switching (read in `frontend/lower.go` at v1.12.0). It is Apache 2.0, as Burroughs is.

**Its coupling to the rest of wazero is in three packages, not all of them.** The `ssa`, `backend`, `regalloc` and
ISA packages import nothing from wazero but its `platform` package. What a port has to adapt is in the `frontend`,
which decodes function bodies itself and reads wazero's `wasm.Module`; in `wazevoapi`, whose offsets lay out the
module and execution contexts compiled code loads from; and in the engine package. wazero's module requires
`golang.org/x/sys` in `internal/platform`, for `mmap`, `mprotect` and their Windows counterparts, and for CPU features
through `x/sys/cpu`. On arm64 with threads enabled it compiles only where the CPU has the LSE atomics
(`compilerPlatformSupports`), because its arm64 backend emits no other atomic sequence.

**Machine code entered from Go cannot be preempted by Go.** wazevo enters its code through a Go assembly function marked
`NOSPLIT|NOFRAME` that moves the stack pointer onto a stack it allocated as a `[]byte`. Go's runtime treats an assembly
function as unsafe for asynchronous preemption, so the code it jumps to is never interrupted. wazero's own rationale
records this (RATIONALE.md, *Why it's safe to execute runtime-generated machine codes against async Goroutine
preemption*), and records its consequence one section later: a check that never leaves native code *"may lead to a
state where the other goroutines never get the chance to run"*. The interpreter is Go code, so Go can preempt it
anywhere. A tier changes that.

**A tier that cannot load in process is not a tier.** Go's `plugin` package builds only with cgo
(`src/plugin/plugin_dlopen.go`'s constraint is `(linux && cgo) || (darwin && cgo) || (freebsd && cgo)`), and the
no-cgo rule stands. So code that `go build` produces from a Wasm module cannot be loaded into a running engine. It is
a separate binary, built with a Go toolchain present, and the interpreter cannot be its oracle on the same `Instance`.

## Options

1. **A faster interpreter:** a register-form rewrite, superinstructions, or both, still dispatched by a `switch`.
   - **Cost:** the lowest. It is pure Go and needs no new platform code.
   - **Ceiling:** 0002's spread says under 2×. It might meet X, and it cannot meet Y.
2. **Closure compilation.** 0002's recorded negative: no faster than plain in-place, and allocating, because `*frame`
   escapes. Its reproducer is in `internal/interp/dispatchbench`, and its ceiling is option 1's.
3. **Ahead-of-time Wasm to Go source, then `go build`,** go-notebook's codegen pattern.
   - **What it would buy:** Go's own optimizer, on every platform Go targets.
   - **Why it is not this tier:** it cannot load in process without cgo, so it is a separate product. It needs a Go
     toolchain at run time, and its build time is inside every end-to-end figure.
   - **Where it stays open:** as a tool outside the engine. Nothing here forecloses it.
4. **Machine code from a single-pass compiler,** with no SSA and no register allocator beyond caching the operand
   stack.
   - **Cost:** the platform work every machine-code form needs, plus a compiler of moderate size.
   - **Ceiling:** it likely meets X. It is unlikely to meet Y, because it would have to match an optimizing compiler's
     output without doing the passes that produce it, and nothing in the record says that can be done.
5. **Machine code from an SSA pipeline with register allocation,** the form of the arm Y is judged against. There are
   two routes to it:
   - **5a, written here.** Its size is of the order of wazevo's pipeline, 37,151 lines, before any of Burroughs's own
     seams. It would be owned code designed around those seams from the first line, and the longest way to Y.
   - **5b, ported from wazevo.** The pipeline (`frontend`, `ssa`, `backend`, `regalloc` and both ISAs) is copied under
     `internal/` with its notices, and its runtime half (the engine package, the execution context and the exit codes)
     is replaced by Burroughs's own. It reaches Y's form soonest. Its costs are foreign code with its own design
     assumptions, the adaptation at every seam, and a copy that does not track wazero's fixes on its own.

## Decision

**Option 5, by route 5b.** The tier is machine code generated by wazevo's pipeline, ported, onto a runtime half that is
Burroughs's. The interpreter stays as it is. It is the tier's oracle everywhere and its fallback wherever the tier
does not run.

**Why 5 and not 4:** Y is Scott's bar, and only 5 has the form that meets it. X alone would admit 4. Building 4 first
would put two compilers in the tree, one of them to be retired.

**Why 5b and not 5a:** the pipeline is the part where an optimizing compiler's lead lives, and it is the part least
specific to Burroughs. The runtime half is the part most specific to Burroughs, and it is written here. A copy is
judged by the same oracle as owned code: every suite on the differential lane, with the interpreter's answers as its
reference. A defect the copy brings fails a row there as any defect would.

### What is Burroughs's: the runtime half

Each of these is a seam the copy's own engine package fills differently, or not at all:

1. **Entry.** A Go assembly trampoline moves the stack pointer onto a pointer-free stack the engine allocated as a
   `[]byte`, one for each agent. The Go collector never sees a frame of compiled code. Burroughs has no `.s` file yet,
   and these are the first, admitted by Scott's answer and ADR 0195.
2. **Exit.** Every host call, trap, `memory.grow`, table growth and safepoint park leaves compiled code with an exit
   code, runs on the Go stack, and re-enters through a second trampoline. A host function is a Go call, as it is under
   the interpreter, and a trap is the same `*Trap` value.
3. **Yield, the seam that is new.** Compiled code leaves to Go at a bounded interval, not only when it is asked to.
   - **What it is:** §3's poll, at every loop header and function entry, loads the agent's stop request as the
     interpreter's does, and also counts down. When either fires, the code exits, and Go's own preemption check runs
     on the way back in.
   - **Why it is needed:** a collection stops the world, and an agent in compiled code keeps its processor until it
     leaves. So one agent in a call-free loop would stall every collection, and every goroutine the collection had
     already stopped, for as long as the loop ran. With GOMAXPROCS agents in such loops, no goroutine would be left to
     set a stop request either. That is #1814's shape one level down: there the guest's own collector hangs on a
     spinning guest goroutine, and here it would be the host's collector on a spinning agent.
   - **Why wazevo's own check is not reused:** with `ensureTermination` set, wazevo puts a call at each loop header
     to a trampoline that always exits to Go, where `FailIfClosed` loads one flag, and re-enters. That is a round trip
     to Go on every iteration of every loop. Burroughs's poll is an inline load and a decrement, and exits only when
     one fires.
   - **What fixes the interval:** B5 measures it, and a witness holds it (below).
4. **Memory.** Bounds are checked explicitly, as wazevo does, because the Go runtime owns the signal handlers and a
   fault in code Go did not compile ends the process. The image's base and length are reloaded after every exit,
   because growth is an exit. A memory grows in place inside its reservation
   ([0076](0076-a-memory-reserves-address-space-through-an-anonymous-mapping-and-the-go-allocator-becomes-the-fallback-rather-than-the-mechanism.md)),
   and relocates only when no sibling agent could hold its image
   ([0073](0073-grow-refuses-to-relocate-when-a-sibling-agent-could-hold-the-old-image-and-the-boundary-accessors-take-the-growth-lock.md)).
5. **The memory model.** Plain accesses compile to the ISA's plain loads and stores, and atomics to its atomic
   sequences. §4's litmus battery runs on the tier on both ISAs, and on arm64 hardware for arm64's claims, because
   arm64 is weakly ordered and amd64 is not. The race detector does not see compiled code's accesses, so the race
   lanes' §4 evidence stays the interpreter's.
6. **References.** 0002's pinned consequence holds: a Go pointer never lives in a register or on a stack of compiled
   code. A function table gets a pointer-free shadow (code address, type, instance context) that compiled code reads.
   `externref` and GC references stay in Go-visible slots, and a module that holds them runs on the interpreter until
   a later ADR says otherwise.
7. **Executable memory.** Code is written to an anonymous mapping and then made read-execute: `syscall.Mmap` and
   `syscall.Mprotect` on Unix, and `VirtualAlloc` and `VirtualProtect` through `kernel32` on Windows, the way
   `reserve_windows.go` already reaches `VirtualAlloc`. The engine's `go.mod` stays empty, so the copy's use of
   `golang.org/x/sys` is replaced, and that includes its CPU feature reads. Where the tier cannot learn that a CPU
   has what its code needs (on arm64, the LSE atomics for a module with threads), the module runs on the interpreter.
8. **Agents.** Compiled code is shared across agents and read-only. Each agent has its own stack and execution
   context, as each has its own fiber under the interpreter. **wazevo's runtime half was not built for agents, and
   the port does not inherit it.**
   - **Globals:** its shared module context holds mutable globals inline, with no atomic access, while the
     interpreter's global reads and writes are §4's (its `globaltear` tests).
   - **Growth:** an unshared `memory.grow` there rewrites the base under any other caller.
   - **References:** `FunctionInstanceReference` appends to a slice with no lock of its own.

   Each of these is a seam the runtime half fills under §4 and 0073, and B5's first subset runs one agent.

### Where the tier runs

- **Platforms:** amd64 and arm64, on linux, darwin and windows. Every other `GOARCH` and `GOOS` runs the interpreter,
  and the gate's on state is not an error there: the tier declines and the interpreter runs. How that is reported is
  B5's to decide, and a public symbol for it would be Scott's.
- **Granularity:** a module at first. A module compiles when every function in it uses only what the tier compiles,
  and otherwise runs entirely on the interpreter, so the first slices have no calls between tiers. A per-function
  seam is a later ADR's, with the census's witnesses as the reason to write it.
- **When:** at instantiation, before the first call, so a compile error is an instantiation error and never a
  mid-run one. A lazier policy that compiles only hot functions could beat wazero's startup, and is a later
  measurement's question.
- **The first subset:** what stock Go's `wasip1` output uses, so Set P runs on the tier as early as it can. Stack
  switching, GC and the component model's core modules follow. ADR 0194's end point asks for every census witness on
  the tier, so the fork's threaded and `burroughsswitch` programs are on the tier's path, not off it.
- **Where the spec leaves a result to the implementation,** such as the depth at which the call stack is exhausted,
  the tier gives the interpreter's answer, so the differential lane needs no mapping for it. wazevo bounds its stack
  in bytes (`callStackCeiling`), not in frames, so matching the interpreter's depth is the runtime half's to do.

## The contract text, proposed and held

§10.1 still reads as an open question, although the tracking index
([#16](https://github.com/scttfrdmn/burroughs/issues/16)) has recorded it resolved by 0002 since 0002 was stamped.
The text proposed for Scott's sign-off, in the form §10.2 to §10.5 already use:

> 1. Value representation & dispatch — **resolved** (ADRs 0002 and 0202): the interpreter is an internal-form rewrite
>    dispatched by a `switch`, over bare `uint64` slots with a parallel reference array (0002). The compiler tier,
>    behind `gate:compiler`, is machine code generated from an SSA pipeline on amd64 and arm64 and entered through Go
>    assembly. The interpreter is its fallback on every other platform and its oracle on all of them. Kept in place
>    for item 3's reason.

Until Scott signs it off, §10.1's text is unchanged, and this ADR is the record of the choice.

> **Signed off, amended, on 2026-12-27.** Scott answered *"Your recommendation is approved"* in session, on the
> recommendation recorded on [#1851](https://github.com/scttfrdmn/burroughs/issues/1851) (comment 8130839982). The
> contract carries the text with three changes from the proposal above:
> - *"generates machine code for amd64 and arm64"* replaces *"is machine code … on amd64 and arm64"*, because B5's
>   first slice builds arm64 only;
> - *"The interpreter runs every module the tier declines and every platform it does not target"* replaces *"The
>   interpreter is its fallback on every other platform"*, after ADR 0203's whole-module decline;
> - *"ported from wazero's"* is added, as `NOTICE` and this ADR say.
>
> The words above are kept as they were proposed.

## Consequences

- **B5 ([#1852](https://github.com/scttfrdmn/burroughs/issues/1852)) is the first slice.** It adds `gate:compiler`,
  off, the executor seam, the differential lane, the entry and exit trampolines on one ISA, and the first subset. Its
  own ADR settles what this one leaves to measurement, and it carries these witnesses:
  - **The differential lane fails on a seeded wrong answer,** naming the row, and every existing lane is unchanged.
  - **Yield:** a call-free loop compiled on one agent, while another goroutine calls `runtime.GC()`. The collection
    returns within a bound far under the loop's length. Its neuter, the countdown removed, makes the collection wait
    for the loop.
  - **Stop:** §3's stop reaches an agent in a call-free compiled loop.
- **The first copied file amends `NOTICE`.** Apache 2.0 §4 asks that the copy keep wazero's copyright and attribution
  notices, mark the files changed, and carry wazero's `NOTICE` text into Burroughs's. No file is copied in this ADR's
  PR.
- **The copy is pinned.** It is read at wazero v1.12.0, the version B3's arm ran, and a later upstream fix is ported
  by its own slice, judged by the same lane.
- **X and Y are judged as 0196 registered them,** on the tier's own revisions, with the layout floor beside each
  verdict. Nothing here changes a threshold.
- **The flip is its own stamp-tier event,** under behaviour 4, with its forecast pre-registered and its rollback
  stated, and it is not in any slice this ADR earns.
