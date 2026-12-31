# 0207 — threads on the tier: a shared memory is one binding every agent reads, atomics keep the reference's trap order, wait and notify run the interpreter's own instructions, and each spawned agent has its own module context

Date: 2026-12-30 · Status: **accepted**, as H1 of the v0.27.0 plan
([#1933](https://github.com/scttfrdmn/burroughs/issues/1933), row
[#1936](https://github.com/scttfrdmn/burroughs/issues/1936)). Scott approved that plan in plan mode on 2026-12-30,
with two answers: *"All four tracks"* and *"Issues under #1931"*. The plan's H1 reads: *"shared memory, atomics, wait
and notify through the interpreter's futex, spawn, and per-agent globals"*.
- **Provenance:** the approval was given in plan mode and has no comment to cite, so commits resting on it are
  `Ratio-Class: carried`.
- **What it does not touch:** no contract text, no public symbol, no default, and no gate's default. The tier stays
  behind the `burroughs_compiler` build tag, off ([0203](0203-gate-compiler-is-a-build-tag-its-tier-compiles-a-module-whole-or-declines-it-to-the-interpreter-and-its-lane-runs-the-tree-under-the-tag-with-the-interpreters-answers-as-oracle-and-a-compiled-count-as-reach.md)).
  No stamped ADR is reversed. [0204](0204-a-go-programs-module-compiles-on-the-interpreters-memory-calls-its-imports-through-the-interpreters-call-path-reads-a-static-table-shadow-owns-its-private-globals-and-runs-only-on-its-own-tier.md)'s
  rules hold: one instance runs on one tier, imports go through the interpreter's call path, and the tier owns a
  compiled instance's private globals.

## Context

The v0.26.0 plan deferred threads by Scott's *"Defer threads"*, and 0204 declines them by name: `shared memory`,
every `0xFE` instruction, and the `"burroughs" "spawn"` import. X cannot be read without them. 19 of the census's 28
requirement rows are the threaded `wasip3` profile, and H0's census (#1935) found that the single-profile builds use
atomics too.

**H0's census** (posted on #1935, read at 135dbc2d) found the following.
- **The Go modules use 11 opcodes outside the subset, all `0xFE`.** Nine are i64 loads, stores, adds, compare-exchanges
  and an exchange. The other two are `memory.atomic.wait32` and `memory.atomic.notify`.
- **The §4 litmus battery uses three i32 forms:** `i32.atomic.load`, `i32.atomic.store` and `i32.atomic.rmw.add`.
- **Every threaded build declares its memory, and declares it shared,** with a maximum of 65536 pages.
- **Every Go module has 8 mutable, private globals.**
- **Spawn arrives through two doors:**
  - `"burroughs" "spawn"`, for wasip1;
  - `burroughs:threads/spawn@0.1.0`, a canon import, for components.

**What the ported frontend already does:**
- It lowers the whole `0xFE` set (`frontend/lower.go`, `OpcodeAtomicPrefix`).
- For a shared memory, it reads the length with an atomic load before every access and never caches it
  (`getMemoryLenValue`).
- `wait` and `notify` call trampolines named in the execution context.
- The backends emit sequentially consistent sequences:
  - **amd64:** an atomic store is an `xchg`;
  - **arm64:** loads and stores are `ldar` and `stlr`, and read-modify-writes are FEAT_LSE's.

**Four of the frontend's choices differ from what Burroughs must answer:**
1. **Checks before an atomic access run bounds first, then alignment** (`atomicMemOpSetup`). The reference checks
   alignment first (`check_align addr; Memory.load_num`, the order `execFE` keeps). So an unaligned access that is
   also out of bounds would trap `out of bounds memory access` on the tier and `unaligned atomic` on the interpreter.
2. **`wait` and `notify` check bounds and alignment inline,** before the trampoline. `wait`'s reference order is
   `check_align; check_shared; Memory.load_num` (`atomicWait`), and its futex is the interpreter's. That futex is
   where the thread is marked blocked (`futex.go`, `enterBlocked`), which a §3 `Stop` waits on.
3. **A shared memory's length is read from the module context,** in a slot each instance owns. Here a memory is the
   interpreter's `memory`. Its length is the published image's (`memImage`, decision 0058), and any agent can grow it,
   compiled or not, in this instance or in another that imports the memory.
4. **Globals live in the module context, one per instance.** Under T-6 a spawned agent has its own copies of an
   instance's non-shared globals (decision 0089, `threadGlobals`). The interpreter's rule is per thread: only the
   instance a thread was spawned on gives that thread its own copies.

**#1925** asks what holds §4's guarantee for an unshared instance's private globals, when two agents invoke it
concurrently from the embedder.

## Options and choices

### 1. A shared memory's length

- **(a) The interpreter's image, read from compiled code.** Declined. The image is a Go heap object. Once a grow
  publishes a successor, nothing keeps the old image alive. Compiled code that has loaded the old pointer and not yet
  read its length could then read freed memory. The collector cannot see compiled code's registers.
- **(b) A slot in each agent's module context, kept current by the tier's own grow exit.** Declined. A grow by an
  interpreted agent, or by another instance that imports the memory, would leave it stale.
- **(c) Chosen: one binding per memory, written by the memory itself.**
  - The binding is a pointer-free pair, `{base, length}`, in wazevo's memory-instance layout
    (`memoryInstanceBufOffset`, `memoryInstanceBufSizeOffset`).
  - The interpreter's `memory` holds a reference to it, and its `grow` stores the new length with an atomic store,
    after the new image is published.
  - `adapt` presents a shared memory to the frontend as an imported memory. Every agent's module context then names
    the one binding, and compiled code takes the frontend's imported, shared path: an atomic load of the length
    before each access.
  - **The base never moves.** A shared memory carries the `noMove` mark (decision 0056), which `grow` never relocates,
    and grows inside its reservation (decision 0076).

  **A second record of the size, against 0078's deletion of one.** 0078 deleted a size that Go code read without
  synchronisation. This one is written only after the image it describes is published, and is read only by code that
  cannot hold a Go pointer. Its writer is the one place a size changes. A witness reads it against `memory.size`
  after a grow by an interpreted agent of another instance.

  An unshared memory keeps 0204's binding, rewritten after every exit, because only one agent can reach it.

### 2. Atomic instructions

- **(a) Admit H0's set only.** Declined. It is no less work than the whole set, since the frontend and both backends
  lower every `0xFE` opcode already. It would also leave the threads proposal's suite with nothing to judge under the
  tag.
- **(b) Chosen: admit the whole `0xFE` set,** with its trap order changed to the reference's.
  - `atomicMemOpSetup` checks alignment on the effective address before it checks bounds. The memory's base is
    page-aligned, so the effective address has the native address's alignment. The change is marked as changed for
    Burroughs.
  - An unaligned access exits with `ExitCodeUnalignedAtomic`, which maps to the interpreter's `trapUnalignedAtomic`.
  - **The oracle is the threads proposal's board, under the tag.**
- **arm64's floor:**
  - FEAT_LSE is required for a module that uses a read-modify-write or a compare-exchange.
  - It is read per OS: Linux's `AT_HWCAP` from `/proc/self/auxv`, and darwin's `hw.optional.arm.FEAT_LSE` sysctl.
  - Such a module, on a CPU without the feature, declines by name (`cpu`). Every other module still compiles.
  - amd64's floor does not change, since `lock`-prefixed instructions are base ISA.

### 3. `wait` and `notify`

- **(a) wazevo's trampolines, with a futex of the tier's own.** Declined. It would be a second futex beside the
  interpreter's, and an interpreted waiter and a compiled notifier on one memory would not see each other.
- **(b) Chosen: an exit that runs the interpreter's own instruction.**
  - The frontend lowers `wait` and `notify` to an exit carrying the raw operands and the memarg's offset, with no
    inline checks. The change is marked.
  - Go pushes the operands on the agent's stack and runs `execFE` with the instruction. This is how a long bulk
    instruction already runs (0204, Amendment 1).
  - So the trap order, the shared check, the compare under the queue's lock, the blocked mark and the timeout are the
    interpreter's.

### 4. Each agent's globals

- **(a) Globals behind a pointer in the execution context.** Declined. Every `global.get` and `global.set` would gain
  a load, and Go's wasm port reads and writes its stack pointer, global 0, in every function.
- **(b) Chosen: a module context per spawned agent.**
  - An agent spawned on a compiled instance gets its own copy of the instance's module context:
    - its globals are the values `threadGlobals` computes for that thread;
    - its import slots name its own context;
    - its table shadow's function records name its own context.
  - The memory binding is the instance's one binding (choice 1), and no codegen changes.
  - **Which context a call uses follows the interpreter's rule.** On a thread whose `globalsOf` is this instance, the
    call uses the thread's context. On any other thread, it uses the instance's.
  - An agent's context is made before the thread joins its world, so a refusal leaves nothing behind, as `spawn`'s
    other refusals do.

### 5. Spawn

- **The wasip1 door.**
  - `adapt` stops declining `"burroughs" "spawn"`.
  - A call to it is an import call: `CallImport`, then `runHost`, then wasi's host function, then `SpawnFromHost`.
    So the spawner's blocked mark and the round it waits out are the interpreter's.
  - The new thread's `runEntry` runs the entry on the tier, in the agent's context, when the instance is compiled,
    and on the interpreter when it is not.
- **The component door** is C2's (#1940). Its spawn reaches `runEntry` the same way, so only `canon import`'s decline
  stands between it and the tier.

### 6. #1925: two agents invoking one unshared compiled instance

- **(a) Atomic loads and stores for every global.** Declined. On amd64 a sequentially consistent store is an `xchg`,
  and it would land on Go's stack-pointer global twice per call.
- **(b) Refusing a second concurrent entry.** Declined. The interpreter accepts one, so an answer would differ.
- **(c) Chosen: plain, aligned, 64-bit accesses, which are single-copy atomic on both ISAs, stated and witnessed.**
  - The module context is a `[]uint64`, so every global's slot is 8-byte aligned.
  - No Go code reads a compiled instance's private globals while compiled code runs: 0204 declines exported mutable
    globals, and an instance runs on one tier.
  - So the guarantee the guest sees, a value no agent wrote is never read, holds without a Go-level atomic. 0063's
    other half, that Go's race detector stays silent, holds because the detector sees no compiled access.
  - A v128 global stays declined, with SIMD.

  **The witness** is the numeric tear control run on the tier, with the two agents' overlap asserted. That is what
  #1923 found it needs.

### 7. What stays declined

Unchanged: references beyond a static `funcref` table, SIMD, exceptions, GC, stack switching, memory64, table64 and
multi-memory. `canon import` stays declined until C2.

## Witnesses, each failing under its neuter

| Slice | Witness | Neuter |
|---|---|---|
| H2 | a compiled agent's `wait` is woken by a compiled agent's `notify`, and a `Stop` reaches the waiter | the exit runs the wait without the interpreter's blocked mark, so the stop waits out its deadline |
| H2 | an unaligned atomic access that is also out of bounds traps `unaligned atomic` on both tiers | bounds checked before alignment, as wazevo orders them |
| H2 | after an interpreted agent of another instance grows a shared memory, a compiled agent's access past the old length succeeds | `grow` stops storing the binding's length |
| H2 | the litmus battery's modules compile, which is reach, and its rows pass under the tag | (the battery's own neuters) |
| H3 | two spawned agents keep their own global 0, and the parent's is unchanged | every agent uses the instance's context |
| H3 | the numeric tear control runs on the tier with the two agents' overlap asserted (#1925) | the control's module declined to the interpreter |
| H3 | a threaded wasip1 Go program (`threads012.wasm`, and go-notebook's `ensemble.wasm`) compiles whole and gives the same output with the tier on and off | (output compared) |

## Consequences

- **H2 (#1937):**
  - `adapt` admits a shared memory and the `0xFE` set;
  - the interpreter's `memory` gains the binding's reference, written by its `grow`, a nil check in a default build;
  - `reachFloor` is re-based exactly, per ISA.
- **H3 (#1938):** `adapt` admits `"burroughs" "spawn"`, the compiled instance gains a context per spawned agent, and
  `runEntry` gains the tier's check. #1925 is answered and shut there.
- **The interpreter gains three changes outside the tag's files:**
  - `memory.grow`'s store to a binding;
  - `runEntry`'s tier check;
  - the context choice on a spawned thread's crossings.

  Each compiles to a no-op through `tier_off.go` in a default build, so every default lane reads as before.
- **The owned pipeline's requirements** (O1, #1946) gain four seams from this ADR: the trap order of atomics, the
  exits for `wait` and `notify`, a shared memory presented as imported, and one context per agent.

## Amendment 1: what H3 found

Recorded with H3's implementation (#1938). No choice above changes.

1. **`runEntry` gained no tier check, because it needed none.** It runs an entry through `invoke`, and `invoke` already
   crosses onto a compiled instance's tier (ADR 0204). So the H3 bullet's *"`runEntry` gains the tier's check"*, and
   the second of the three changes listed above, describe a change that was never made. The interpreter's changes
   outside the tag's files are two:
   - `memory.grow`'s store to a binding (H2);
   - the context made at spawn, beside `threadGlobals`, as `thread.tier`. It is zero-width in a default build.

   The context choice is in `runTier`, the one place an interpreter crossing calls `compile.Instance.Call`. A thread
   whose `globalsOf` is the instance runs in its own context, and any other thread runs in the instance's.
2. **A spawned agent's context is the module's second compiled instance**, built by `compile.Instance.Agent` from the
   agent's globals and the instance's tables, host imports and memory binding. So its import slots and its table
   shadow's records name its own context, as choice 4 requires, by the same code that builds the instance's.
3. **T-6's battery rows still run on the interpreter under the tag.** Their module now compiles, but it links `spawn`
   through a canon-lowered host import, and `tierInit` declines a canon import until C2 (#1940). T-6 on the tier is
   held instead by H3's own witness, which spawns through `Instance.Spawn` and asserts fresh initialisation, per-agent
   values and the parent's unchanged value.
4. **Clause 2's witness is kept on the interpreter in a tagged build.** Its guest compiles whole since H3, but the
   reading's ordering premise fails on the tier: sibling A's compiled 8,000,000-iteration spin ends inside the 400 ms
   hold, and B then advances on the P that A freed (`testdata/clause2/PROVENANCE`). The bound is compiled into the
   guest, so running the witness on both tiers needs a fork rebuild with a bound the tier cannot finish inside the
   hold. That is the same reason #1923 turned the tier off for the tear controls.
5. **C1's chunks-in-flight witness is kept on the interpreter in a tagged build, for the same reason,** found by
   CI on H3's PR.
   - **What failed:** on the tagged step's ubuntu-24.04 leg, fannkuch-redux at size 7 and width 4 read a mark of 1.
     The engine read 2 agents executing at once. The compiled chunks neither allocate nor yield, and finished before
     a second was entered.
   - **Whose floor it is:** the floor of 2 was set against the interpreter's population (ADR 0199). On darwin/arm64
     the same row read 4 on 10 of 10 tagged runs.
   - **What the tier keeps:** a tagged witness asserts the module compiles whole and computes the Game's three
     answers on the tier at width 4.
   - **Why ensemble's floor stays on the tier:** its cells' overlap comes from collections parking a mid-cell M. Its
     width-4 row read 4 on 3 of 3 tagged runs, in the same time as its width-1 row.
