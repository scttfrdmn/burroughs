# 0204 — a Go program's module compiles on the interpreter's memory, calls its imports through the interpreter's call path, reads a static table shadow, owns its private globals, and runs only on its own tier

Date: 2026-12-28 · Status: **accepted**, as T1 of the v0.26.0 plan
([#1893](https://github.com/scttfrdmn/burroughs/issues/1893), row
[#1896](https://github.com/scttfrdmn/burroughs/issues/1896)). Scott approved that plan in plan mode on 2026-12-28,
with two answers: *"Go programs + amd64 + Y"* and *"Defer threads"*.
- **Provenance:** the approval was given in plan mode and has no comment to cite, so commits resting on it are
  `Ratio-Class: carried`.
- **What it does not touch:** no contract text, no public symbol, no default, and no gate's default. The tier stays
  behind the `burroughs_compiler` build tag, off ([0203](0203-gate-compiler-is-a-build-tag-its-tier-compiles-a-module-whole-or-declines-it-to-the-interpreter-and-its-lane-runs-the-tree-under-the-tag-with-the-interpreters-answers-as-oracle-and-a-compiled-count-as-reach.md)).
  No stamped ADR is reversed. [0202](0202-the-compiler-tier-is-machine-code-from-an-ssa-pipeline-ported-from-wazeros-onto-burroughss-own-entry-exit-and-yield-on-amd64-and-arm64-and-every-other-platform-runs-the-interpreter.md)'s
  seams 2, 4 and 6 are given their first shapes here, and its seam 5 (the memory model) and seam 8 (agents) are left
  to the plan after this one, by Scott's second answer.

## Context

**0203's first slice compiles no Go program.** Its subset declines a module with a memory, an import, a table, a
mutable global, or a data or element segment. 0203 fixed the order of the slices after it: memory, then imports and
host calls, then tables and `call_indirect`, then mutable globals under §4, then amd64.

**T0's census says what a Go program needs** ([#1896](https://github.com/scttfrdmn/burroughs/issues/1896), comment
8142294748). It read Set P's twelve modules and `empty`, as stock Go builds them, and every one has the same shape:
- **imports:** only `wasi_snapshot_preview1` functions, with no imported memory, table or global;
- **exports:** `_start` and `memory`, and nothing else;
- **memory:** one, defined, unshared and 32-bit, exported, and grown with `memory.grow`;
- **table:** one `funcref` table, defined and not exported, filled by one active element segment and never written
  after it, since no module uses any `table.*` instruction;
- **globals:** eight, every one mutable, none imported or exported;
- **instructions outside 0203's subset:** 20 load and store opcodes, `memory.size`, `memory.grow`,
  `memory.copy`, `memory.fill`, `call_indirect` and `global.set`. There is no `memory.init`, `data.drop`,
  `return_call`, `ref.*`, SIMD, atomic or exception instruction.

**The ported frontend already lowers all of it** (`internal/compile/frontend/lower.go`), as wazevo does. A local
memory's base and length live in the module context, at `LocalMemoryBegin`, and are reloaded after every call. A
defined global's value lives inline in the module context, at `GlobalsBegin`, 16 bytes per global. An imported global
is a pointer there instead. `call_indirect` loads a table's element array through `TablesBegin`, and checks the
callee's type ID against the module's at `TypeIDs1stElement`. `memory.copy` and `memory.fill` call Go's
`runtime.memmove` through the execution context's `memmoveAddress`. What does not exist is everything behind those
loads: the values in the module context, the exits that change them, and the bindings to the interpreter's
`memory`, `table`, `global` and `HostFunc`.

**The interpreter runs another instance's function inline.** `resolveCall` (`internal/interp/call.go`) returns
`funcTarget{inst: target, fn: fn}` for an import that another instance defines, and the interpreter executes the
callee's body itself. A compiled instance's function, called from an interpreted importer or through a table, would
therefore run on the interpreter, against the interpreter's copy of every global, while the same instance's other
calls ran on the tier against the module context's copy. That is two values for one global.

**Instantiation stays the interpreter's.** `tierInit` (`internal/interp/tier_on.go`) runs after `build`, so the
imports are linked, every data and element segment is written, and the start function has run on the interpreter,
before the tier sees the instance.

## Options

The choice in each seam is between binding the tier to the interpreter's own state and giving the tier state of its
own.

1. **Bind everything to the interpreter's state.** The tier reads memory, every global and the table through
   pointers to the interpreter's objects.
   - **What it buys:** one copy of everything, so mixed execution is coherent by construction.
   - **What it costs:** a load through a pointer for every global access. In the census, `global.set` and `global.get` are
     the 13th and 14th commonest instructions, 448,079 and 393,937 of 17.5 million.
     The table would also need a pointer-free form anyway, since compiled code may not hold Go pointers (0202, seam 6).
2. **Give the tier its own copy of what only it can reach, and bind the rest.** Memory is bound, because host
   functions read and write it. A module-private global and a static table are the tier's own, because nothing else
   can reach them, provided that every call into the instance runs on the tier.
   - **What it buys:** the frontend's inline global and its static shadow, at their full speed.
   - **What it costs:** a rule that the interpreter never runs a compiled instance's code, and declines for every
     shape the rule cannot cover: an exported or imported mutable global, and an exported, imported or written table.

## Decision

**Option 2.** Every shape the census found is covered by it, and every shape it declines is one no Set P module has.

### One instance, one tier
- **Every call into a compiled instance runs on the tier.** Where the interpreter would run a function of another
  instance inline, whether through `call`, a tail call, `call_indirect` or `call_ref`, it calls that instance's tier
  instead when the instance is compiled. A default build compiles this to nothing, and under the tag it is one nil
  check on a cross-instance call.
- **The depth is carried across the crossing.** The call starts at the caller's frame count, in either direction, so
  a recursion that alternates tiers still traps `call stack exhausted` at 10000 frames.

### Memory
- **The tier works on the interpreter's own image.** The module context's base and length are written from the
  memory's published image (`memory.img`, `internal/interp/memory.go`) at each entry, and again after every exit,
  before the tier re-enters.
- **Bounds are checked explicitly,** as the frontend does now, because the Go runtime owns the signal handlers (0202,
  seam 4).
- **`memory.grow` is an exit.** It calls the interpreter's own grow, so 0076's reservation and 0073's refusal to
  relocate hold unchanged. It writes the result and the new base and length, and then re-enters.
- **`memory.copy` and `memory.fill`** call `runtime.memmove` through `memmoveAddress`, as wazevo does. The address
  comes from a `//go:linkname`, which the runtime admits for that symbol by name, with wazero among its listed users
  (`runtime/stubs.go`). `memory.fill` uses the frontend's own lowering, a loop that doubles a filled prefix with
  `memmove`.
- **An imported memory** is bound the same way, with its base and length in the same module-context slots. This is
  exact for a single agent, because the only things that can grow the memory during a call are an exit and the
  instance's own `memory.grow`, and both rewrite the slots.
- **Declined:** a shared memory, a 64-bit memory, more than one memory, `memory.init` and `data.drop`.

### Imports and host calls
- **A call to an imported function is an exit.** Each import's slot in the module context points at a trampoline
  that saves the arguments, exits with the import's index, and returns into compiled code when Go re-enters.
- **The exit runs the interpreter's own call path.** Go resolves the import with `resolveCall`, and dispatches as the
  interpreter's `call` does:
  - **a host function** runs through the same path the interpreter uses, so its caller is marked blocked (0069),
    `Stop` and `Close` see the same marks, and a host function's error, `proc_exit`'s unwind among them, is returned
    to the embedder unchanged;
  - **another instance's function** runs on that instance's tier, if it is compiled, or on the interpreter.
- **After the call, Go rewrites the memory slots,** writes the results, and re-enters. A host function may have grown
  or written the memory, and the reload is what makes either visible.
- **An error from the callee** abandons the compiled call. Its stack belongs to the `call` that owns it, which is
  reset before reuse, so nothing of the abandoned frames is kept.
- **Declined:** an imported table, an imported tag, and an imported mutable global. An imported immutable global is
  copied by value at `tierInit`, as a defined one already is.

### Tables
- **A static table gets a shadow built once, at `tierInit`.** That is a pointer-free array the frontend's
  `call_indirect` reads: for each slot, the callee's code address, its module context, and its type ID.
  - **A defined function** points at its compiled code.
  - **An imported function** points at its import trampoline.
  - **A null slot** holds a null entry, which traps `uninitialized element`.
- **Type IDs are the module's own canonical numbering.** Two function types with the same parameters and results get
  one ID. That is exact while every callee comes from this module's own index space, which a static, unexported,
  unimported table guarantees.
- **A table is static** when it is defined, is neither exported nor imported, and no function in the module uses a
  `table.*` instruction or `elem.drop`. Any other table declines the module until a later slice keeps a shadow
  current.
- **The three traps keep the reference's order:** `undefined element`, then `uninitialized element`, then
  `indirect call type mismatch` (`callIndirect`, `internal/interp/call.go`).

### Mutable globals
- **A defined global that is not exported is the tier's own.** Its value is copied from the interpreter's global into
  the module context at `tierInit`, after the start function has run. From then on, only the tier reads or writes
  it. That is sound because of the one-instance-one-tier rule above, and because nothing outside the instance can
  name an unexported global.
- **Declined:** an exported mutable global, and an imported one. 0202's seam 8 notes that wazevo's module context
  holds mutable globals with no atomic access. That stays true here, because by Scott's answer a module with a shared
  memory or an atomic instruction is declined. Mutable globals under §4 are the threads plan's.

### What stays declined
- threads: a shared memory, atomics, `memory.atomic.*`, and spawn;
- every reference type beyond a static `funcref` table, including `ref.func`, `ref.null`, `call_ref`, `externref` and
  GC;
- SIMD, exceptions and stack switching;
- `return_call` to an import, until a slice has a witness for it;
- components, whose canonical ABI calls the interpreter's core instances.

### Witnesses each slice carries
Each witness fails under its neuter.
- **Memory:** a module grows its memory on the tier, and the interpreter's `memory.size` agrees. A host function then
  reads a value the tier stored past the old end. Neuter: skip the slot rewrite after the grow exit.
- **Host calls:** a `Stop` reaches an agent parked inside a host function that the tier called, and the agent
  resumes. A host function's error reaches the embedder unchanged. Neuter: call the host function without the blocked
  mark, and the stop waits for its deadline.
- **Tables:** `call_indirect` through the shadow traps `indirect call type mismatch`, `uninitialized element` and
  `undefined element` where the interpreter does, in the reference's order. Neuter: drop the type-ID check.
- **Globals:** compiled code writes a private mutable global, a later call reads it back on the tier, and an
  interpreted importer's call into the instance sees the same value, through the one-instance-one-tier rule. Neuter:
  let the interpreter run the callee inline.
- **Set P (T6):** all twelve programs compile whole and give stock Go's output with the tier on and off.

## Consequences

- **`adapt` widens one slice at a time,** in the order above, and `reachFloor` is re-based exactly in each slice's PR.
- **The interpreter gains one change outside the tag's files:** the cross-instance call checks for a compiled callee.
  In a default build that check compiles to nothing, through `tier_off.go`'s no-op, and every default lane reads as
  before.
- **The spec suite reaches further than Go needs.** Its many modules that import a memory or functions start
  compiling. Its exported mutable globals and its written or exported tables keep declining, by name, and the lane
  prints them.
- **Threads, §4 on the tier, components on the tier and Set R** are the next plan's. So is a table shadow kept
  current under writes, which the spec suite's table modules would need.

## Amendment 1 (2026-12-28, the memory slice, #1897): what the memory slice found

1. **A `memory.copy` or `memory.fill` longer than one chunk leaves compiled code.** It runs as the interpreter's own
   instruction, which polls between 64 KiB chunks (contract §3 SP-1, ADR 0104). Under the tag,
   `TestAStopLandsInsideABulkFill` and `TestAStopLandsInsideABulkCopy` found no stop inside a fill or a copy while
   both were one `memmove`: the tier had lengthened a stop's wait from one chunk to the whole instruction. Up to one
   chunk the instruction stays inline, as one `memmove` or wazevo's doubling fill, because the interpreter does not
   poll inside one chunk either. The two constants are held equal by a test, and the long arm's neuter fails both
   stop tests.
2. **Compiled code's accesses are plain, and ADR 0064 records it.** `tierHost.Memory` joined the population ADR
   0064's control enumerates, as a `plain` row, and that decision's amendment for the tier says why plain is
   admissible.
3. **The poll's exit does not rewrite the memory slots.** "After every exit" in the Memory section above reads as
   every exit that can change them: the grow exit now, and the import exit in T3. Compiled code does not reload the
   slots after a poll, and for a single agent nothing can grow the memory while its only thread is parked.
4. **A memory index is read as a LEB128.** The ported frontend stepped one byte past `memory.size`'s, `memory.grow`'s,
   `memory.copy`'s and `memory.fill`'s index, and read a memory argument's multi-memory index as its offset. A module
   with one memory may still encode its index 0 in the multi-memory form, so the frontend now reads it.
5. **The Host is bound once per instance, and each call passes its stack.** The first draft allocated a host per
   call, and `TestAnInvokeAllocatesInBasesSizeClasses` found the fourth allocation on an empty Invoke under the tag.
   The interpreter's instance is the Host, under a second type name, and the call's stack travels as an opaque agent.

## Amendment 2 (2026-12-28, the imports slice, #1898): what the imports slice found

1. **A direct call's relocation was resolved by the local function index.** The ported pipeline keyed each body's
   code offset by its index among the defined functions. A call names its callee by the module's index, imports
   first, so the two agree only with no imports, which every module before this slice had. With one import, a call
   landed on the function after its callee. The table is now indexed as wazevo indexes it, and `ResolveRelocations`
   is told the import count. The slice's own compile-package test found it.
2. **An imported memory and an imported immutable global reach the frontend as defined ones.** The interpreter's
   instance holds the exporter's own memory at index 0, so binding it as a defined memory is the Memory section's
   "bound the same way", with no second path in compiled code. An imported global keeps its place at the front of
   the index space and is copied by value at `tierInit`. The adapted module's import section holds only functions.
3. **The poll and the stop request are the agent's thread's.** A call from another instance runs on the caller's
   thread, as the interpreter runs it, so the poll exit parks that thread and every inline poll reads its stop
   request. The memory slice parked the instance's own thread, which is the same thread for an embedder's call,
   then the only way in.
4. **The interpreter's crossings into a compiled instance are seven call sites.** They are `call`,
   `call_indirect`, `call_ref`, the three tail calls, and `invoke`, which runs a start function's callee in another
   instance, a canon lower's realloc, and a compiled call's own import calls. A tail call into a compiled instance runs
   on the tier at the frame's depth, which a tail call keeps, and the frame then returns its results, as
   `return_call`'s host arm does. An error from under it is raised by the frame loop, whose unwind pops the frame
   first, so an exception escapes the `try_table` the tail call sat inside, as it does on the interpreter.
5. **An import call into another instance is a nested driver, and it counts itself as a barrier.** On a
   continuation's fiber it counts itself there while it runs, as a canon lower's realloc does (ADR 0164 (f)). A
   suspend whose handler is below a compiled frame is therefore refused as an unhandled suspension. It is not allowed
   to capture compiled frames and the Go frames over them, which no fiber can hold. That is a declined shape under
   "stack switching" above, and the interpreter alone handles the same store's suspension. The realloc's doc and
   `recBarrier`'s both called the realloc the one nested driver, and both now name the two.
6. **The tier's own errors are marked.** `compile.ErrInvariant` wraps every error `Call` makes itself, and the
   interpreter reports those as `ErrEngineInvariant`. An import call's error is returned unchanged, so a host
   function's error, and a trap or an exception from an interpreted callee, reach the embedder or the interpreted
   frames below as the interpreter delivers them.
7. **Declined by name:**
   - `canon import`: a core instance an adapter fills an import of, which is how a component's core instance looks
     from the interpreter's side. It is checked at `tierInit` before anything is compiled.
   - `spawn`: the `"burroughs" "spawn"` door.
   - `imported table`, `imported tag` and `imported mutable global`.
   - `return_call to an import`.
8. **A compiled call's import call is not a guest entry.** `TestEveryGuestEntryIsCounted` found the new `invoke`.
   It is classified as inside the entry it is part of, since the interpreter's call arm runs the same callee as a
   frame of the calling entry.

## Amendment 3 (2026-12-28, the tables slice, #1899): what the tables slice found

1. **The interpreter names a `call_indirect`'s trap.** Compiled code checks the bounds, the null slot and the type
   ID in the reference's order, and a failed check leaves to Go with the element, type and table index. Go pushes
   the element on the agent's stack and runs the interpreter's own `resolveCallIndirect`, whose error is the trap. Its
   text is therefore the interpreter's, `expected … but got …` included. A resolution that succeeds is the two tiers
   disagreeing about a shadowed table, and it is reported as an engine invariant.
2. **The operands travel in the execution context, not in the exit code.** The arm64 backend loads an exit code as
   one 16-bit immediate. The first draft packed the type and table index into the exit code's upper bits, and the
   invariant in item 1 caught the loss on `table_copy.wast`: a call through table 1 came back naming table 0. The trap
   arm now stores all three in one execution-context word, and a call that passes its checks pays only the branches,
   as before.
3. **The depth bound is per callee, and it is data.** The interpreter's `call_indirect` resolves its callee before it
   checks the budget, and runs a host callee with no check at all. So each function's record holds its bound in the
   four bytes past its type ID: the interpreter's for a wasm callee, and one no depth reaches for a host one. The
   first draft compared twice and combined the results, which the backend refuses as an exit's condition. It
   panicked the pipeline on 19 board modules, which the lane counted as `compile panic`.
4. **Structural type IDs are exact only for a final type alone in its recursion group.** For such a type,
   `match_deftype` and the host arm's structural equality are both "same parameters and results". A grouped or open
   type is a different type from its structural twin. So a module with a table declines a grouped or open type, as
   `table type`. That narrows the Tables section's "two function types with the same parameters and results get one
   ID" to the types where it holds.
5. **Element segments no longer decline a module.** The interpreter runs the active ones at instantiation, as it runs
   data segments. Passive and declarative ones are inert without `table.init` and `elem.drop`, which stay outside the
   subset. The shadow is read from the interpreter's tables at `tierInit`, after the segments and the start function
   have run. Each slot is passed as a function index in the instance's own space, or -1 for null, so the compile
   package reads no interpreter type. A slot naming another instance's function is refused there, as `instance`. No
   module the tier compiles can hold one, since `ref.func` and element segments name the instance's own functions.
6. **Declined by name:**
   - `exported table`;
   - `table64`;
   - `table`: a table of anything but `funcref`, or more than 2^16 tables or types;
   - `table type`, per item 4.

   `return_call_indirect` stays outside the subset.
7. **The witnesses:**
   - **The Tables witness above,** with a structural twin type added. The neuter that was run keys the type IDs by
     index, so the twin's rows fail as an engine invariant, where the interpreter answers.
   - **A second witness for item 3.** At the deepest frame the budget allows, a wasm callee through the table is
     exhausted and a host callee answers, on both tiers. Its neuter gives the host callee the wasm bound.

## Amendment 4 (2026-12-28, the globals slice, #1900): what the globals slice found

1. **The slice is `global.set` and a flag.** The ported frontend already keeps a mutable global in the module
   context. It also re-reads every mutable global after each call, which is how an import call that re-enters the
   instance on its tier is seen by the caller's frame. So `adapt` passes each defined global's mutability through,
   and `global.set` joins the subset.
2. **The interpreter's copy goes stale, and nothing reads it.** The copy is taken at `tierInit`, after the start
   function has run. After that, every reader of a private global is a compiled frame: interpreted callers cross to
   the tier at the seven call sites of Amendment 2, item 4. `Instance.Global` and the harness's `get` read exported
   globals only, and those are declined when mutable. Spawned threads, whose per-thread globals (ADR 0089) are
   copied from the instance's, stay declined.
3. **Declined by name:** `exported mutable global`. An imported mutable global was declined in the imports slice.
4. **The witness is the Globals witness above.** A start function's value is copied in, and the tier's writes are
   read back through an interpreted importer's calls. Its neuter lets the interpreter run the callee inline, and the
   two tiers then keep two values.

## Amendment 5 (2026-12-28, Set P on the tier, #1901): what T6 found

1. **The four slices were enough.** T6 widens nothing. Set P's twelve programs and `empty`, built by stock Go,
   each compile whole on arm64 and give stock Go's output on the tier. T0's census had predicted it.
2. **A program's reach is read from outside its process.** The tagged CLI prints one line on stderr when
   `BURROUGHS_COMPILER_REPORT` is set: `burroughs: compiler tier: N compiled, M declined`, with each decline's reason
   and count. It is the last thing the CLI writes. Like `BURROUGHS_COMPILER`, it exists only in a tagged build, so a
   default build has no such variable.
3. **`xbench` has a tier arm** (`tier`). It is REV built with `-tags burroughs_compiler` in the pad arm's worktree,
   and it runs where the tier has a backend.
   - **Its check refuses a program that did not run whole on the tier:** no report, no module compiled, or any module
     declined. Otherwise a program could pass its output check on the interpreter under the tier's name. A passing
     check prints each program's reach.
   - **Its environment drops any inherited `BURROUGHS_COMPILER`,** so an inherited `0` cannot time the interpreter
     under the tier's name. The report is asked for only on untimed runs, so no timed round pays for it.
4. **The arm that must agree is the default build's interpreter.** That is xbench's `burroughs` arm, built from the
   same REV. This section asked for the outputs *"with the tier on and off"*. The tagged binary with
   `BURROUGHS_COMPILER=0` would run the same interpreter with a check that returns at once, at an hour of interpreter
   time per check on Set P. That off path is the lane's to witness, by instantiation (`make test-compiler`). Every arm
   is also judged against stock Go's output, which is the oracle the check exists for.
5. **The rounds follow the arm count.** ADR 0196's item 4 asks for a multiple of the arm count, and its *"12 by
   default"* was written for four arms. Five arms refuse 12. `scripts/xbench.sh`'s default is now the smallest
   multiple of the arm count that is at least 12: 12 with four arms, and 15 with five. *"At least 10"* and *"a
   multiple"* hold unchanged.
6. **The reading** (2026-12-28, darwin/arm64, local and unmeasured; a check and not a figure). `scripts/xbench.sh
   check` at db8e33d8 reported *"13 programs agree on 5 arm(s)"*. A second check, with the reach line printed, read
   `1 compiled, 0 declined` for every program at both its test and timed sizes. The reach witness's neuter is the
   untagged binary given as the tier arm. On `nbody` it is refused with *"the tier arm printed no compiler tier
   report, so it was not built with -tags burroughs_compiler"*.
7. **amd64's tier arm is A1's.** Until then `xbench.sh` adds the arm only on arm64, so a check on janus has four arms,
   as before.
