# 0164 — A continuation is a fiber on the heap that one swap installs, `resume` and `suspend` are turns of the frame loop, and one-shot is a generation compare-and-swap

Date: 2026-12-08 · Status: **accepted** on the v0.19.0 plan ([#1517](https://github.com/scttfrdmn/burroughs/issues/1517)), approved by Scott in session on 2026-12-05, which schedules this record before E1 ([#1526](https://github.com/scttfrdmn/burroughs/issues/1526)) and pre-registers E1's forecast in it. Its cross-agent decision (i) is the mechanism Scott's ruling (a) on [#1531](https://github.com/scttfrdmn/burroughs/issues/1531) assigns to this record, *"cross-agent resume is a Burroughs-specific extension, behind the internal-only gate, decided in E1's continuation ADR"*, given in session on 2026-12-06. Both approvals were given in session and are recorded by the actor they were given to, so they have no independent provenance, and every commit resting on this record is `Ratio-Class: carried`. **No contract text changes**: (i) reads S-4 and B-MM-1 as written and says why no §7 sentence is needed, which is the question the ruling sends to Scott if the answer is yes. **No public surface is added**: the gate stays internal (Scott's ruling 2 on #1517). **No stamped ADR is reversed.** [ADR 0162](0162-a-wasm-frame-is-a-record-on-its-stack-rather-than-a-go-frame-so-a-call-a-return-and-a-tail-call-are-turns-of-one-frame-loop-and-adr-0026s-option-c-is-taken-on-the-trigger-it-named.md)'s record stack gains a fourth record kind, which extends it. The record is committed before its implementation, which follows in the same slice. **Amended 2026-12-08 on Scott's ruling, after E1's judged runs: E1 lands with membench `V128StoreAligned` at its measured cost** ([the amendment](#amendment-e1-lands-with-v128storealigned-at-its-measured-cost)). **Amended again 2026-12-08, before E2's code, with E2's decisions (k)–(m)**, which are decisions taken under the plan and not a ruling ([the E2 amendment](#amendment-2026-12-08-1527-e2s-decisions-contbind-resume_throw-and-resume_throw_ref)). **And before E3's code, with E3's decisions (n)–(p)**, likewise decisions taken ([the E3 amendment](#amendment-2026-12-08-1528-e3s-decisions-switch-and-the-declines-retirement)). **And 2026-12-09, before S2's bench, with its forecast (q)–(r)** ([the S2 amendment](#amendment-2026-12-09-1530-s2s-forecast-written-before-switchbench-has-run)), **and after its registered run broke (r) 1 on two rows, with the terms and the re-run's forecast (s)–(u)** ([the S2 diagnosis](#amendment-2026-12-09-1530-rs-flatness-forecast-broke-on-two-rows-the-two-terms-and-the-slope-it-is-read-on-next)). **And 2026-12-10, before S5's rows exist, with S5's forecast (v)–(x)**, under the v0.20.0 plan ([#1570](https://github.com/scttfrdmn/burroughs/issues/1570)) ([the S5 amendment](#amendment-2026-12-10-1574-s5s-forecast-s-1-and-s-2-at-a-goroutines-scale-written-before-its-rows-exist)), **and after its registered run broke (w) 1 and (w) 4 on one half each, with the terms (y)–(z)** ([the S5 reading](#amendment-2026-12-10-1574-s5s-run-broke-w-1-and-w-4-on-one-half-each-and-the-term-each-names)).

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)). Citations into the stack-switching pin (`f0b43ef`) name a symbol in `interpreter/exec/eval.ml` too, for the reason [ADR 0163](0163-stack-switching-decodes-validates-and-reads-as-text-behind-an-internal-gate-and-the-interpreter-declines-its-seven-instructions-by-name-until-e1.md) (g) gives.

## Context

What exists before this record, read from the code at `23c68f6a`:

- **ADR 0162's frame stack.** Every wasm frame is a `callRec` on its stack's `recs`, and `runFrame`'s frame loop reads the top record at each turn's head. A call publishes the caller's `pc` and `ctrl` (`callFrom`) and pushes a record (`pushCall`). A return pops it (`popCall`), and a non-frame kind (`recRoot`, `recBarrier`) ends the driver. `execute` runs the loop and hands an error to `unwind`, which pops records and tries `catchThrown` against each caller's saved `ctrl`.
- **F4's fiber.** `stack` embeds a `fiber` holding every per-frame field: operands and their push sequence, labels, locals, the frame pool and the records. `swapFiber` is the one place a whole fiber moves (`TestEveryFiberIsMadeInsideItsOwner`). The stack is **320 B**, the size class `TestAnInvokeAllocatesInBasesSizeClasses` bounds it to, because every `Invoke` allocates one.
- **D1 (ADR 0163).** The seven instructions decode and validate behind `Features.StackSwitching`. A resume's handler clauses are `Func.Handlers`, keyed by instruction index. The interpreter declines all seven with `ErrContinuationUnimplemented`, and the harness reads `assert_suspension` with an `isSuspension` that answers no until this slice.
- **A GC object** is a 40-byte `gcObj{mod, typeIdx, fields}`, allocated alone by `Instance.alloc`, and a reference to one is `ref{Obj: o}`.

What the reference does (the pin's `eval.ml`, read for this record):

- A continuation is `ContRef of (int32 * ctxt) option ref`: an arity and a captured context, consumed by setting the cell to `None`. `cont.new` builds it over `Invoke f`, trapping `"null function reference"` on a null.
- `resume` traps `"null continuation reference"` or `"continuation already consumed"`, builds a `handle_table` from its clauses with tags resolved in the **resumer's** instance, consumes the cell, and runs `Prompt (hs, ctxt args)`.
- `suspend` emits `Suspending (tag, args, None, …)`, which passes outward through every label, frame and `try_table` (an exception handler never intercepts a suspension) and through every `Prompt` whose suspend list does not hold the tag (`List.mem_assq`, physical equality). At the first that does, the context up to that `Prompt` becomes a new continuation whose arity is the tag's result count, and the handler's label is branched to with the tag's arguments and then the continuation on top. The handler is not reinstalled.
- A `Prompt` whose body finishes yields its values as `resume`'s results. A `Prompt` is transparent to traps and exceptions (its `is_jumping` arm).
- A suspension that reaches the top-level `eval` is `Suspension.error … "unhandled tag"`, its own outcome and not a trap. A host-to-wasm `invoke` starts a fresh configuration with no `Prompt`, so a suspension cannot cross a host frame, and inside one it is unhandled.
- A continuation's dynamic type is the abstract `cont` (`type_of_ref`'s `ContRef _ -> ContHT`), never its concrete type.

## Options

For the object a continuation is:

- **A. A goroutine per continuation.** Rejected by the plan (#1517) and by ADR 0162: every switch is a scheduler handoff (S-2), frames in Go locals cannot be walked (S-3), and a spawned agent's guest code would leave its locked OS thread (T-1).
- **B. A copy of the records.** `suspend` copies the frames between the handler and itself into a heap object, and `resume` copies them back. *Costs:* a switch costs in proportion to the captured depth, which is exactly what S-2's checkable reading forbids (the plan's S2 row: switch cost flat in depth).
- **C. A fiber per continuation, moved by a swap.** Each continuation owns a whole fiber, and a switch exchanges it with the agent's through `swapFiber`. *Costs:* a fiber's size is copied twice per switch, whatever the depth, and a nested chain of continuations has to be installed and removed in one step or the cost grows with the nesting.

**C**, with the chain handled by (b)'s rotation, so every switch is one swap.

## Decisions

### (a) The object

```go
type contObj struct {
	hdr      gcObj         // what a reference names: ref{Obj: &c.hdr, Addr: gen}
	state    atomic.Uint64 // gen<<2 | phase
	fib      fiber         // (b) says whose fiber this is at each moment
	target   funcTarget    // a fresh continuation's function, cleared at its first resume
	ft       *binary.FuncType // that function's type: its results are the continuation's
	args     []binary.ValType // what a resume pushes: the function's params, then each suspend's tag results
	barriers int32         // nested drivers running on this continuation's own fiber, (f)
}
```

- **A continuation reference is `ref{Obj: &c.hdr, Addr: gen}`**, so `ref` stays 40 bytes and `TestRefWidthIsMeasuredNotAssumed` is untouched. `Addr` carries the generation (g), the opaque `uint32` its own comment already defines.
- **`gcObj` gains `cont *contObj`**, nil for every struct and array and pointing back at the object for a continuation. It is how an operation reaches the continuation from the reference, with no `unsafe`. The struct goes from 40 to 48 bytes, and **the allocation does not grow**: Go has no 40-byte size class, so `alloc`'s `&gcObj{…}` already took a 48-byte slot. A witness reads that from the allocator (below) rather than from this paragraph.
- **The dynamic type is the abstract `cont`.** `typeOfRef` answers `HeapCont` for an object with `cont` set, which is `type_of_ref`'s `ContRef _ -> ContHT`. The header's `mod` and `typeIdx` keep `cont.new`'s type for diagnostics only. A suspend does not rewrite them, since no operation reads a continuation's concrete type: D1 refuses every cast to one.
- The plan's sketch had `parent`, `handlers` and `baseDepth` fields. (b) derives the first two, and (h) replaces the third.

### (b) Whose fiber a fiber is, and the rotation

**`fiber` gains `cont *contObj`: the continuation whose fiber it is**, nil for an agent's root fiber. Because the stack embeds its fiber, `s.cont` is the running continuation. With one swap per switch, this invariant holds:

- **While `c` runs, `c.fib` holds its parent's fiber**, so `c.fib.cont` is its parent, and the top record of `c.fib` is the frame whose `resume` started `c`.
- **While `c` is suspended, `c.fib` holds the innermost fiber of the chain it heads**, so `c.fib.cont` is the continuation that was running at the suspend.

Take a chain running as `cⱼ … cₖ`, where each was resumed by the one before it, and `cₖ`'s `suspend` is handled at the resume that started `cⱼ`. One `swapFiber(&cⱼ.fib)` gives the agent the handler's fiber, and `cⱼ` the suspending fiber `Fₖ`. Every inner `cₘ` still holds `Fₘ₋₁`, so the chain is intact and its head names its innermost member. Resuming `cⱼ` later is one swap too: the agent gets `Fₖ` back, so `s.cont` is `cₖ`, and `cⱼ` holds the new resumer's fiber, which makes it `cⱼ`'s parent. **Install, suspend and completion each cost one swap, at any nesting depth.** The reference's re-entry of the inner `Prompt`s, its `compose (ctxt code) (vs', es')`, is this structure.

**The stack stays at 320 B.** The 8 bytes `cont` adds are paid by narrowing `mayNotLeave` from `int` to `int32` beside `cmThreadIdx`, which had four bytes of padding after it. `mayNotLeave` is a nesting count of lift reallocs, so 2³¹ is not a bound it can reach. The fiber's first 128 bytes, the seven fields F4 kept at base's offsets, do not move.

### (c) `resume`

At `resume $ct hdl*`, in the frame loop:

1. Pop the reference. A null traps `"null continuation reference"`.
2. Load `state`. If its generation is not the reference's `Addr`, or its phase is neither fresh nor suspended, trap `"continuation already consumed"`. Otherwise compare-and-swap it to running, and a lost race traps the same way.
3. Publish the resumer's `pc + 1` and `ctrl` with `callFrom`, which gives the depth.
4. A fresh continuation whose target is a host function runs it in place with `runHost`, with no swap, and is done. A host function cannot suspend (`eval.ml`'s `HostFunc` arm runs it atomically), so no handler can be asked.
5. Otherwise `swapFiber(&c.fib)`, and move the `args` values from the resumer's fiber, now `c.fib`, onto the agent's (e).
6. A fresh continuation then pushes its function's record with `pushCall(…, recCont)`, after the depth check `opCall` makes. A failure there leaves the fiber the way completion does (d), so no swapped-in fiber is left without a record.
7. `continue frames`. The loop reads the new top record: the function's first instruction, or the instruction after the `suspend`.

The handlers are not copied anywhere. They are the resume instruction's own `Func.HandlerVector(pc)`, read when a suspend asks (d), from the resumer's record.

### (d) `suspend`, completion, and an exception leaving a continuation

**The search.** At `suspend $t`, with `tag` the resolved `*tagInst`, walk `c = s.cont`, then `c = c.fib.cont`, while `c` is not nil and has no barrier (f). At each `c`, the top record of `c.fib` is the resumer, and its `fn.HandlerVector(pc - 1)` is its clauses. The first `OnLabel` clause, in wire order, whose tag resolves in the **resumer's** instance to `tag` matches. Identity is the reference's: `handle_table` resolves in `c.frame.inst`, and `List.mem_assq` compares physically. `OnSwitch` clauses are skipped, as `Suspending (_, _, None, _)` matches only the suspend list.

**A match at head `h`:**

1. Publish the suspend's `pc + 1` and `ctrl` on the suspending frame's record.
2. Set `h.args` to the tag's results: they are what the next resume pushes, and they become `suspend`'s results.
3. `swapFiber(&h.fib)`: the agent has the handler's fiber, and `h` holds the suspending one.
4. Move the tag's parameters from `h.fib` onto the agent's fiber. The move truncates `h.fib`'s arrays, which is a write to `h`.
5. Store the state at generation + 1 and suspended. This is the release edge (i), so it comes after every write to `h`, the move's included: from this store on, another agent may resume `h` and swap its fiber.
6. Push `ref{Obj: &h.hdr, Addr: gen + 1}`, and branch to the clause's label with `branchTo` against the resumer's `ctrl`, as `catchThrown` does. A branch to the function's outermost label is `IsReturn` and returns through `returnCall`.

**No match** is `*Suspension`, a new exported error type whose `Error()` begins `"unhandled tag"`. It unwinds like a trap, through every continuation it is inside. The harness's `isSuspension` becomes `errors.As` against it, the predicate ADR 0163's consequences hand this slice.

**Completion.** A continuation's bottom record has kind `recCont`. `popCall`'s non-frame arm sends that kind to the continuation's return:

1. Give back the frame and check result arity, as a frame return does.
2. `swapFiber(&c.fib)` with `c = s.cont`, and store phase done.
3. Move `c.ft.Results` from `c.fib` onto the parent's fiber.

It reports `again`, so the frame loop goes on in the resumer, past the `resume`. This is `Prompt (hso, (vs', [])) -> vs'`. A tail call from the bottom function keeps the record's kind, as `tailRec` keeps every kind.

**An exception or a trap leaving a continuation.** When `unwind` pops a `recCont`, it leaves the fiber as completion does, without moving values. Then it goes on in the parent: an `*Uncaught` is tried against the resumer's record, whose `ctrl` is the resume site's. This is the `Prompt`'s `is_jumping` arm: transparent. A continuation unwound this way is done. Its reference was consumed by the resume that started it.

### (e) Moving values between fibers

Values move by type list. `moveIn(c, ts)` reads the top values that `ts` types from `c.fib`'s operand arrays, at two cursors, one per array. It pushes them onto the agent's fiber in `ts`'s order, through the typed pushes, and truncates the source and its sequence arrays.

- **The typed pushes** (`pushNum`, `pushV128`, `pushRef`) rebuild the destination's push-sequence tracking in order. That tracking is what `drop` and `select` read to tell which array holds the top (ADRs 0023 and 0024). A slice copy would carry the source's sequence numbers into a fiber whose counter never issued them.
- **No scratch buffer.** The values are read in place from the fiber they leave. A buffer on the stack would cost the 320 B class, and one on the heap would allocate per switch.

### (f) Host frames: a barrier ends the search

A nested driver on a stack is `CanonCaller.Realloc`'s `invoke(…, recBarrier)`, the only one ADR 0162 has. If it runs on a continuation's fiber, it counts itself on that continuation, and uncounts itself when its driver returns, whatever the outcome. The search (d) stops at a continuation with a nonzero count. So a suspension that would capture a Go frame is unhandled, which is the reference's outcome for the same program: its host `invoke` starts a fresh configuration with no `Prompt`.

F4 left one question about this path to E1, in `stack`'s doc: an async lower's later realloc runs on its caller's stack after the adapter has returned. No component path decodes with this gate on, since the gate is internal, so no such realloc can run on a continuation's fiber in this slice. Public reach for the gate reopens the question.

The plan's sketch said such a search *"traps by name"*. The reference makes it a suspension, not a trap, so it is `*Suspension` here. An `Invoke` from a host function gets a new stack, whose root fiber has no continuation, so the same holds there by construction.

### (g) One-shot

`state` is `gen<<2 | phase`, with four phases: fresh, suspended, running and done. `resume` is a compare-and-swap from fresh or suspended to running at the reference's generation, and `suspend` stores generation + 1. So every reference a suspend has superseded, and every reference to a running or finished continuation, fails the compare. That is the reference's `cont := None`, with the object reused, so a suspend allocates nothing.

**The generation is 32 bits, because `Addr` is.** A suspend that would wrap it replaces the head with a new object:

1. Allocate a new head and take the old one's fiber with two swaps, `swapFiber(&n.fib)` then `swapFiber(&h.fib)`.
2. Re-point the one link that names the old head: the fiber whose `cont` is `h`.
3. Store the old head done.

Every stale reference then names an object that can never be resumed. Without this, a reference held across 2³² suspends would match again. A witness drives the wrap through a test door that sets the generation.

### (h) The depth budget

A fresh continuation's function is pushed at the resumer's depth + 1, so a resume chain counts toward `callBudget`, as `eval.ml` nests a `Prompt`'s frames inside its resumer's configuration. **A suspended continuation keeps the depths its frames had.** A resume does not rebase them, because rebasing costs in proportion to the depth, the cost (c) exists to avoid. So the budget bounds each continuation's frames from its first resume. The memory a guest's suspended continuations hold is heap that the guest allocated, bounded as its GC objects are, and this record adds no limit of its own. That is a stated limit, not a guarantee.

### (i) A continuation on a second agent

Ruling (a) on #1531 asks this record three things: whether a shared table of `contref` validates under the gate, what S-4's edge is, and how a module that relies on it is told apart from a standard one.

- **No shared table is needed, and none is admitted.** Burroughs' agents share their instance: `thread.spawn` refuses an entry outside the spawning instance (`ErrForeignEntry`, ADR 0068), and its agents run that instance's functions over its tables. So a plain `(table … (ref null $ct))` already reaches every agent. Tables stay unshareable (`ErrSharedTable`), and nothing about validation changes.
- **The edge is the state word.** The suspend's store at (d) step 5 is the release, and the resume's compare-and-swap at (c) step 2 is the acquire. Both are `sync/atomic` operations, which Go's memory model makes sequentially consistent. So every write the suspending agent made before the suspend happens before everything the resuming agent does after the resume. That is B-MM-1's acquire edge at a stack-switch resume, and S-4 applies it to stack switches as written. The table write and read that carry the reference need their own ordering from the guest, as any value passed between agents through a non-atomic table does.
- **What is Burroughs-only** is the second agent: its spawn is `"burroughs" "spawn"` or `Instance.Spawn`, which only this engine provides. The continuation half of such a module is the standard proposal's.
- **No §7 text is needed.** S-4 says stack switches are boundary transitions for §4 purposes, with B-MM-1 applying. B-MM-1 names stack-switch resume among its crossings and puts the acquire edge on the resuming agent. A resume on a second agent is the case where that edge has a subject. Neither clause says a continuation stays on one agent. This is the record's reading, and it is the question the ruling sends to Scott if it is wrong.

S4 (#1531) registers the case and builds its witness, which includes the racing second resume its issue names. This slice makes the edge exist, and its own one-shot witnesses run on one agent.

### (j) What E1 leaves declined

`cont.bind`, `resume_throw` and `resume_throw_ref` are E2's (#1527), and `switch` is E3's (#1528). They keep D1's decline arm, so `CapContinuations` stays registered until E3, and the lane's `unimplemented` column falls to those four instructions' vectors. A §3 Stop's walk reads the running fiber's records alone. Walking suspended continuations is S-3's, decided at W1 (#14).

## Forecast, written before the numbers exist

**Protocol.** ADR 0162's: janus.local, the `measured` group, the toolchain `go.mod` pins, ten interleaved rounds and a null arm, benchstat, one callbench row per A/B. The A/B is against the commit E1 lands on, and its head is declared on #1526 before the run. **arm64 is unmeasured unless orion is in the run.** If it is not, the report says so in those words.

**E1** changes nothing a non-continuation instruction executes. Its frame-loop arms call out of line, `popCall`'s and `unwind`'s new arms sit behind the existing non-frame kind test, and the stack keeps its size and its first 128 bytes. So every line is null: a move of 1% or more at p < 0.05 breaks it.

1. loopbench `Tight` and `Wide`, and every membench row.
2. invokebench `Empty`.
3. callbench `Leaf` (`ns/call`) and `ThrowAcross8` (`ns/throw`), the latter because `unwind` gains an arm.

A null broken on the fast side is reported with its attribution and triggers nothing, as Scott ruled for ADR 0162's unit. A null broken on the slow side holds the slice: the arm that moved is found by the static diff of `runFrame`, `popCall` and `unwind` against base, and repaired before merge. A switch's own cost is not forecast here. It is S2's subject (the plan's `switchbench`), measured against the reference row the plan names.

## Witnesses, with their neuters pre-registered

- **The lane re-pinned from its printed literal**, with each column's direction stated in the PR. The exit is the plan's: `cont.wast`'s vectors over `cont.new`, `resume` and `suspend` pass, and none fails.
- **The generation wrap** (g): a continuation is suspended with its generation set by a test door to 2³² − 1, so the next suspend wraps. A reference held from generation 0 then traps as consumed. *Neuter:* the wrap branch removed, so the object itself returns to generation 0, and the old reference resumes it.
- **The barrier** (f): a suspend inside a realloc on a continuation's fiber, with a matching handler outside the realloc, is `*Suspension`. *Neuter:* the count not taken, and the handler outside is reached.
- **The allocation** (a): `alloc` takes 48 bytes per object, read as B/op from `testing.Benchmark`, and so did base's 40-byte struct. *Neuter:* a 16-byte field added to `gcObj`, and the read is 64.
- **The stack's class**: `TestAnInvokeAllocatesInBasesSizeClasses` is unchanged and passes. *Neuter:* `mayNotLeave` back to `int`, and the stack is 328 B, past its bound.
- **The rotation** (b): a three-deep chain suspends to its outermost handler, is resumed from a different frame, and completes, and each level's results reach its own resumer. *Neuter:* the suspend swapping with the innermost continuation rather than the head, which leaves the agent on the wrong fiber.

## Consequences

- The board, the all-gates board and the threads lane do not move: the gate is off there.
- `cont.wast`'s continuation vectors over the three instructions read pass. Those that need `cont.bind`, `resume_throw` or `switch` stay `unimplemented` until E2 and E3.
- **E2 inherits** `moveIn`, the handler read and the `recCont` record. `resume_throw` and `resume_throw_ref` raise at the continuation's suspend point after the swap, and `cont.bind` is a partial `moveIn` into a new object.
- **E3 inherits** the search, with `OnSwitch` clauses, and a swap whose target is a second continuation rather than the handler's fiber.
- **S1 inherits** a `cont.new` that allocates one object, with every fiber array grown on first use.
- **S4 inherits** (i)'s edge.
- **W1 inherits** a suspended continuation that is a heap object holding a fiber, walkable through its records and the chain's `cont` links.
- **Postscripts** go in E1's PR, by symbol: `callRec`'s kind list, `popCall`, `unwind`, `stack.mayNotLeave`, `gcObj`, and `isSuspension`'s doc.

## Rollback

Revert the slice. The gate is off by default and internal, so nothing outside the lanes and internal tests reaches a continuation. Every non-continuation path returns to its `23c68f6a` code, apart from `mayNotLeave`'s width and `gcObj`'s field, which revert with it.

## Postscript, 2026-12-08: the first A/B broke the null on the slow side, and the repair

The A/B was declared on [#1526](https://github.com/scttfrdmn/burroughs/issues/1526) before it ran: head `7b3dcebc` against `23c68f6a`, on janus.local `measured`, tasks 342–345, each submitted with 0 tasks running.

- **Three lines broke on the slow side:**
  - invokebench `Empty` +2.10% (p=0.035), with the null arm `~`;
  - membench `InitUnaligned` +1.40% (p=0.004);
  - membench `V128StoreAligned` +2.06% (p=0.009).
- **Two lines moved on the fast side, which triggers nothing:** membench `V128StoreUnaligned` −1.90% (p=0.002), and callbench `Leaf` −1.30% `ns/call` (p=0.000).
- `ThrowAcross8` read −0.41% `ns/throw`, and loopbench read `~`.

The forecast above holds the slice in that case. The static diff against base (amd64, go1.26.11, `go tool objdump`, displacements and immediates normalised) found three sites:

- **`invoke` carried (f)'s barrier count on every `Invoke`:** eight instructions. The count moved to `CanonCaller.Realloc`, around the one nested driver, and `invoke` is instruction-identical to base.
- **`runFrame`'s arm called `contOp` and continued the frame loop.**
  - That loop gained 104 instructions and differed from base in 2084 lines, renamed registers throughout.
  - The arm now calls `contTurn`, which the compiler does not inline. It publishes the pc and view and returns `errContOp`, and the driver (`execute`) runs the instruction and re-enters the loop.
  - The repaired loop differs from base in 172 lines, in about ten arms. With base's decline text in the arm the loop is instruction-identical, so those lines are the arm's.
  - Inlined, `contTurn` differs in 1150 lines: that is the directive's neuter.
- **`popCall` passed its record to `contReturned`**, which made it compute the record's address before its kind test, on every frame's return. `contReturned` now re-derives the record.

The forecast's *"Its frame-loop arms call out of line"* still holds, in a different shape. The arm makes one call and returns. The instruction runs between two runs of the frame loop rather than as a turn inside it. Decisions (a)–(j) do not change. The repaired head takes its own A/B under this record's protocol and forecast, declared on #1526 before the run.

## Amendment: E1 lands with `V128StoreAligned` at its measured cost

**Scott's ruling, in session on 2026-12-08, on PR #1550's *Decisions needed*:** *"Land, record it"*. It is recorded on [#1526](https://github.com/scttfrdmn/burroughs/issues/1526#issuecomment-7529043077) by the actor it was given to, so it has no independent provenance (*a `Status:` field is a citation to an approval*, [the law](../laws/decisions-and-thesis.md#a-status-field-is-a-citation-to-an-approval-and-approvals-are-artifacts-with-provenance)). It amends the forecast's hold for one line, and no line's threshold.

**The repaired head's run**, 8c41d35e on tasks 346–349, declared before it ran:
- `Empty`, loopbench, callbench and the other membench rows held.
- Two lines broke on the slow side: membench `InitUnaligned` **+2.82%** (p=0.035) and `V128StoreAligned` **+1.28%** (p=0.029).
- Neither has an instruction difference on its path. The functions they run moved by half a 64-byte line, because the repair left `runFrame` 32 bytes shorter after rounding.

**The attribution run**, task 350, declared before it ran with its reading:
- The arm is a local, never-merged 89843f17: 8c41d35e's code, plus two inert pads that put 390 of the package's 408 functions at base's 64-byte phase.
- `InitUnaligned` read `~` (p=0.579), so it is layout.
- `V128StoreAligned` read **+2.12%** (p=0.000), slower than base in all ten rounds, though every function on its path is identical to base in code, displacements included, and in phase.
- What still differs is absolute addresses: text beyond its 64-byte phase, and data. The arm does not match them. The reading declared before the run made a surviving break the code's, so the slice was held for this ruling.

**The ruling:**
- **E1 lands with `V128StoreAligned` at its measured +1.28% as built, and +2.12% with layout matched.** The row is synthetic: straight-line `v128.store`s, one per three instructions, on a path E1 does not change.
- **A slow-side break in a later slice's forecast still holds that slice.** This ruling is about one line of one run, and the threshold stays at 1%.
- **Nothing pads the tree to match a base's layout.** The arm is evidence only.

## Amendment (2026-12-08, #1527): E2's decisions, `cont.bind`, `resume_throw` and `resume_throw_ref`

The v0.19.0 plan ([#1517](https://github.com/scttfrdmn/burroughs/issues/1517)) schedules E2 under this record. Its sketch in *Consequences* left three things to decide. This amendment is committed before E2's code and decides them, as decisions taken. None reverses (a)–(j). (j)'s *"D1's decline arm"* has been `contOp`'s declining case since E1, and after this slice that case keeps only `switch`.

### (k) `cont.bind`: the same object at the next generation, with the bound values on its fiber

The pin's `ContBind` makes a new `ContRef` and sets the old one to `None`. **Here the new reference is the same object at the next generation**, the move (g) makes for a suspend. A guest cannot read a continuation reference's identity, since `cont` is not a subtype of `eq`. So the old reference failing the compare is all of `None` that a guest can observe, and a bind allocates nothing. A bind that would wrap the generation moves the continuation to a new object through `retireHead`, as a suspend does.

**The bound values are the first parameters the next resume would push.** They move onto the continuation's own fiber through the same swap and `moveIn` a resume makes, and a second swap goes back. The continuation's `args` keeps the rest. The bound count is `len(args)` minus the number of parameters in `$ct2`'s function type, which is the pin's `n - length ts'`. So:

- A fresh continuation's function pops every parameter from its fiber (`pushCall`): first the bound ones, then above them the ones its resume moves.
- A suspended continuation's `suspend` finds its results on its fiber in the same order.
- **A fresh continuation over a host function** runs on the resumer's fiber (c). So its resume moves the rest onto the continuation's fiber, then moves every parameter back to the resumer's. Only a bound host continuation takes that path, and E1's resume of an unbound one is unchanged.

The bind claims the continuation with the resume's compare-and-swap, to running. After the moves, it stores the next generation in the old phase. That store is (i)'s release, so a resume on a second agent sees the bound values.

### (l) `resume_throw` and `resume_throw_ref`: raised in the frame the continuation would resume

Both consume the continuation with the resume's compare-and-swap. Then they raise their exception through one helper, `raiseAtTop`, against the top record's saved view: the inline match a call arm makes for a host callee. E1's `resumeFailed` was the same match for the resumer's record, and it becomes this helper. The pin's `ctxt` decides which record is on top:

- **Fresh:** the function has not started. The pin composes `Throwing` before `Invoke f` inside the prompt, and the prompt passes an exception, so the exception is raised in the resumer's frame, at the instruction. The object is stored done and its target cleared, with no swap.
- **Suspended:** one swap, as a resume makes, and the exception is raised in the frame that suspended, at its `suspend`, against the view `suspend` saved. If that frame does not catch it, it unwinds through the continuation's records to its bottom, leaves the continuation (`unwind`'s `recCont` arm), and reaches the resumer's handlers.

The instruction's clauses are its `Func.HandlerVector`, decoded since D1. So a suspend after a caught throw finds them through `handlerFor`, as it finds a `resume`'s. `resume_throw` pops its tag's payload after the compare-and-swap, as `throw` does. `resume_throw_ref` traps in the pin's order: a null exception reference first, whatever the continuation reference is, then a null continuation, then a consumed one.

### (m) E2's forecast is static

The plan schedules a janus A/B for F1, F3, F4 and E1, and none for E2. E2's code is in `cont.go`, behind `contOp`, and in `resume`'s host branch. **So the forecast is that `runFrame`, `popCall`, `unwind`, `execute`, `invoke` and `pushCall` are instruction-identical to E1's**, with addresses, displacements and immediates normalised, read on amd64 from `go tool objdump`. A difference in any of them holds the slice until it is removed. A shift in function phase is not E2's cost: the amendment above rules that nothing pads the tree, and [the law](../laws/evidence-and-instruments.md#an-ab-across-a-build-tag-gives-both-lanes-a-tag-of-equal-length-because-the-tag-string-is-itself-in-the-binary) that *the fix is removal, not subtraction* says why a timing run cannot attribute a phase shift to code.

### E2's witnesses, with their neuters pre-registered

- **The lane:** `resume_throw.wast` reads 0 unimplemented, and so do `cont.wast`'s vectors over `cont.bind`.
  - *Neuter 1:* the bound values moved onto the binder's own fiber rather than the continuation's. `cont.wast`'s bind vectors fail.
  - *Neuter 2:* the suspended case's raise made before its swap. `throw_handled` fails.
- **The bind wrap** (k): a test door sets a continuation's generation to 2³² − 1, so binding it moves it to a new object. The old reference traps as consumed, and the new one resumes. *Neuter:* the wrap branch removed.
- **A bound host continuation** (k): `cont.new` over an imported host function with two parameters, with one bound. It resumes with the other, and the host function reads both in order. *Neuter:* the host branch's two moves removed.
- **The trap order** (l): `resume_throw_ref` with a null exception reference and a null continuation traps `null exception reference`. *Neuter:* the continuation checked first.
- **The clauses** (l): a continuation catches a `resume_throw`'s exception, then suspends with a tag that only the `resume_throw`'s own clause handles, and the handler's branch is taken. *Neuter:* `handlerFor` reading clauses only at a `resume`.

## Amendment (2026-12-08, #1528): E3's decisions, `switch` and the decline's retirement

The plan schedules E3 under this record. *Consequences* sketched it as *"the search, with `OnSwitch` clauses, and a swap whose target is a second continuation rather than the handler's fiber"*. This amendment is committed before E3's code, and it decides the rest as decisions taken. None reverses (a)–(m).

### (n) `switch`: a suspend's capture and a resume's install, under the same resumer

The pin's `Switch` arm traps on a null or consumed target at the instruction. Then it raises `Suspending` with the target attached. The first enclosing `Prompt` whose switch list holds the tag identically (`List.memq`) consumes the target. It wraps the switching computation, up to that prompt, as a new continuation, and runs the target **in the same prompt**, with the switch's arguments and the new continuation last. No handler code runs, and no branch is taken. So, in this engine's terms:

1. **Check the target without claiming it.** A null traps "null continuation reference", and a reference that fails the generation or phase test traps "continuation already consumed", both before any search, as the pin's instruction-time arms do.
2. **Search**, with `handlerFor` reading `OnSwitch` clauses, where a suspend reads `OnLabel` ones. The barrier (f) and the root end it as they end a suspend's. No match is the unhandled-suspension outcome, `*Suspension`, and **the target is left unclaimed**. The pin consumes it only in the prompt that handles the switch, so a later resume of the same reference still runs.
3. **Claim the target** with the resume's compare-and-swap. A lost race, which only a second agent can cause, traps as consumed.
4. **Capture** exactly as `suspend` does, through one helper the two share. The switcher's record saves its pc and view, the handling continuation `h` takes the next generation (or `retireHead`'s new object on a wrap), and one swap leaves the agent on `h`'s resumer's fiber. `h`'s `args` become the switch's results: the parameters of the continuation type that the target's last parameter names.
5. **Install** exactly as `resume` does: one swap onto the target's fiber, and its `args` but the last moved from the switcher's fiber. The new reference to `h` is pushed last. A fresh target's function is then pushed at the resumer's depth + 1, under the budget (h). A fresh target over a host function runs on the resumer's fiber, as (c) runs one, and its results are the resumer's.
6. **Store `h` suspended** after every move from its fiber. That store is (i)'s release.

The handlers the target runs under are the resumer's instruction's clauses, read from the resumer's record. So *"the same prompt"* needs no state of its own. A switch costs two swaps and two moves, whatever the depth of either chain, which is S-2's subject for S2 (#1530) to measure.

### (o) The decline retires

With `switch` executing, nothing in the engine declines a continuation instruction. In E3's commit, as CapWatReader's retirement did:

- `contOp`'s declining case, `continuationUnimplemented` and `ErrContinuationUnimplemented` are deleted. `contOp`'s *"not one of the seven"* invariant stays.
- `CapContinuations`'s registry entry is deleted, `engineCapabilities` declares it, and the lane's `unimplemented` column must read 0.
- The board's `isUnimplemented` arm for it goes, and with it the run-time owner entry.
- `binary.ErrUnimplementedProposal`'s *"second shape"* paragraph records that its second shape retired.

### (p) E3's forecast is static

As (m): E3's code is in `cont.go`, behind `contOp`, so `runFrame`, `popCall`, `unwind`, `execute`, `invoke` and `pushCall` are forecast to be instruction-identical to E2's, normalised as (m) read them, data-symbol offsets included. A difference in any of them holds the slice until it is removed.

### E3's witnesses, with their neuters pre-registered

- **The lane:** all four files read 0 fail and 0 unimplemented. That is the proposal's own suite green, the gate's acceptance condition (§9). *Neuter:* the install's `moveIn` skipped, so the target runs without its arguments, and `cont.wast`'s switch vectors fail.
- **The trap order** (n, step 1): a switch to a consumed target, with no switch handler anywhere, traps "continuation already consumed" and not `*Suspension`. *Neuter:* the search made before the check.
- **The target left unclaimed** (n, step 2): an unhandled switch is `*Suspension`, and the same target reference then resumes. *Neuter:* the claim made before the search.
- **The search passes a suspend's clause** (n, step 2): a switch inside an inner resume that has an `OnLabel` clause for the tag, under an outer resume with the `OnSwitch` clause, installs the target under the outer resumer. The target's result reaches the outer resume. *Neuter:* `handlerFor` matching either kind of clause.
- **The retirement** (o): `TestNoCapabilityOutlivesItsComponent` passes with `CapContinuations` declared and unregistered.

## Amendment (2026-12-09, #1530): S2's forecast, written before `switchbench` has run

S2 measures contract §7 S-2, which says switch cost *"SHOULD be O(register save/restore) with no host-call round trip on the switch path"*. The plan reads that as a checkable claim: **a switch's cost is flat in stack depth**, because a switch copies no frames. Option B above is the design that would copy them. The *Forecast* section above left a switch's own cost to this row, so this is that forecast. It is committed before `internal/interp/switchbench` is written or run, on any host.

### (q) The rows, and what depth means in each

`internal/interp/switchbench` has three rows, each run at depth 1 and at depth 1000. Each row reports its own unit through `b.ReportMetric`, as `callbench`'s do. One op is one `Invoke` that repeats the row's step a fixed number of times, so `Invoke`'s own cost is diluted.

- **SuspendResume** reports `ns/trip`. One trip is a `suspend` that a resume's clause handles, plus the `resume` that installs the continuation again: two swaps.
- **Switch** reports `ns/switch`. Two continuations under one resume's `(on $tag switch)` clause switch to each other, and each switch is counted.
- **NewToCompletion** reports `ns/cont`. One step is a `cont.new` over a leaf, a `resume` and the leaf's return.

**What depth means differs by row, and in each it is the depth a copying design would pay for:**
- In SuspendResume and Switch, depth is the number of frames the switching continuation holds above its own bottom record when it switches, in Switch for both continuations. Those are the frames option B would copy, and the ones (n) says a switch does not touch: *"two swaps and two moves, whatever the depth of either chain"*.
- In NewToCompletion, depth is the number of frames below the `resume`, on the resumer's fiber. A fresh continuation holds one frame, so the only depth it could pay for is the resumer's.

### (r) The forecast

The figures are read on janus's `measured` group (pueue), with go1.26.11 and `-count=10`, from `benchstat`'s medians. The host, group, task id and concurrent-task count are recorded with them, per the fleet's provenance rule.

1. **Flat in depth, which is S-2's checkable reading.** For each row, the depth-1000 median is within ±5% of the depth-1 median. A copy of 1000 frames would cost on the order of a thousand times a swap, so ±5% leaves room for the cache effects of a larger live fiber and still refuses any copying term.
2. **Below the reference.** Each row's per-switch figure is below `BenchmarkSwitchWasm`'s per-handoff figure, read in the same pueue task: its `ns/op` divided by the twenty goroutine handoffs its doc counts in one op. The division leaves the fixture's guest code inside the reference figure, so it overstates a handoff. That makes this forecast easier to meet, and the report says so rather than quoting the two as a like-for-like ratio. SuspendResume's `ns/trip` is two switches, so its per-switch figure is half of it. NewToCompletion's `ns/cont` is two switches plus a `cont.new` and a return, and it is compared whole.

**A broken flatness forecast holds S2** until the depth-dependent term is found, named, and either removed or recorded as S-2's departure for W1 (#14), which reads these figures as #14's *"measurements in hand"*. **A broken reference forecast is reported and holds nothing.** S-2 is a SHOULD over the design's shape, and the goroutine handoff is the cost the rejected option A would have paid, not a bound the contract states.

**arm64:** orion's `measured` group runs the same task if orion is free, and its figures are reported beside janus's under the same forecast. Scott cleared orion for this repository's arm64 runs in session on 2026-10-28 (*"run on orion it is not being used"*). That is recorded by the actor it was given to, so it has no independent provenance, and the commits resting on it are `Ratio-Class: carried`. If orion is not free, arm64 is reported as unmeasured.

**No A/B.** S2 adds a package and changes no engine code, so no arm differs from another.

## Amendment (2026-12-09, #1530): (r)'s flatness forecast broke on two rows, the two terms, and the slope it is read on next

Written after (r)'s registered run and its diagnosis, and before `switchbench` changes or runs again.

### (s) What broke, and what each term is

**The registered run broke (r) 1 on two rows of three.** It ran on janus `measured`, pueue task 351, with 0 tasks concurrent at submit, go1.26.11 linux/amd64 and `-count=10`. Medians, depth 1 against depth 1000:

| row | depth 1 | depth 1000 | Δ | (r) 1 |
|---|---|---|---|---|
| SuspendResume | 212.5 ns/trip | 216.8 ns/trip | +2.00% | holds |
| Switch | 163.2 ns/switch | 179.4 ns/switch | +9.93% | **broken** |
| NewToCompletion | 1.426 µs/cont | 1.658 µs/cont | +16.27% | **broken** |

(r) 2 holds on every row. `BenchmarkSwitchWasm` read 88.15 µs/op in the same task, which is 4.41 µs per handoff. Every row's per-switch figure is below that, and the overstatement (r) 2 names still applies.

The diagnosis ran on janus `measured` too, as pueue task 352, from a scratch file that is not committed. It is posted on #1530. It found two terms, and **neither is a switch copying frames**:

- **Switch's term is the `Invoke`'s fixed cost.** Each `Invoke` makes two fresh continuations, and each descends 1000 frames and grows its fiber on the way. That is 1.785 MiB and 6096 allocations per op at depth 1000, against 15.76 KiB and 46 at depth 1, and it triggers about one collection per op where depth 1 triggers none. The package's premise was that *"a deep row's one descent"* is negligible beside 2·`rounds` switches, and that premise was false at 50,000 rounds. At ten times the rounds, depth 1000 reads 160.2 ns/switch against depth 1's 157.8, a +1.5% gap. The slope between the two round counts is about 157.8 ns/switch at depth 1 and 158.2 at depth 1000.
- **NewToCompletion's term is the collector's.** Its first run allocates about 4.1 KB for each fresh continuation:
  - its first record array, `minRecs` = 16 records, about 2.6 KB;
  - its first label array, about 1 KB;
  - the 384-byte object;
  - a frame.

  So every step allocates, and collections run throughout the row. Collections per op rise from 76.3 at depth 1 to 106.0 at depth 1000. `GODEBUG=gctrace=1` names the reason, read on darwin/arm64 outside any queue, so its counts are a diagnosis and not a result. The heap goal is Go's 4 MB minimum at both depths, and the depth-1000 root stack keeps about 1 MB live after each mark. That cuts the headroom from about 4 MB to about 3 MB, so the same allocation triggers more collections, and each of them marks more. With the collector off, the row reads 1.679 µs ±21% at depth 1 and 1.720 µs ±14% at depth 1000. Those do not separate, but the spread is too wide to be evidence on its own. The collection count is the evidence.

### (t) The decisions

1. **Switch's term is removed from the reading, and the registered figure stays.**
   - Every row also reports `slope-ns/<unit>`. Each op runs the row's `Invoke` twice, once at its step count and once at a tenth of it, and the slope is the difference of the two times over the difference of the two step counts. The descent, the fiber growth and the collections they trigger are the same in both `Invoke`s, so they cancel.
   - `ns/<unit>` is kept and timed on the long `Invoke` alone, so it is (r)'s registered figure and is still judged under (r).
   - Every row also reports `gcs/op`, so a collector term is seen in every run rather than only in a diagnosis.
2. **NewToCompletion's term is recorded as S-2's departure for W1 (#14).**
   - No switch copies a frame, but the collector costs each step more as the live frame stack grows, because a continuation's first run allocates and every collection marks the whole stack.
   - How a collector sees a continuation's frames is #14's subject, so the departure is W1's to price.
   - Removing the term is not S2's call. It would change how a fiber is sized at its first growth, through `minRecs` and `minLabels`, which every fiber's growth shares, the root's included. So the lever is named here and left alone.

### (u) The re-run's forecast

It runs on the same host, group, toolchain and count as (r), plus orion's `measured` group if orion is free, and each host's result is judged separately.

1. **SuspendResume's and Switch's `slope-ns/<unit>` are flat:** each row's depth-1000 median is within ±5% of its depth-1 median.
2. **NewToCompletion's slope is not flat, and its `gcs/op` is higher at depth 1000 than at depth 1.** That is the departure (t) 2 records. If the slope reads flat, the departure stays recorded from tasks 351 and 352, and the report says the re-run did not reproduce it.
3. **The registered `ns/<unit>` figures are judged under (r) unchanged.** Switch and NewToCompletion are expected to break again, and (r) 2 is read on them as before.

**A broken (u) 1 holds S2**, under (r)'s rule.

## Amendment (2026-12-10, #1574): S5's forecast, S-1 and S-2 at a goroutine's scale, written before its rows exist

S5 is row S5 of the v0.20.0 plan ([#1570](https://github.com/scttfrdmn/burroughs/issues/1570)). G1 ([#1533](https://github.com/scttfrdmn/burroughs/issues/1533)) left *"S-1's sizing for a goroutine count in the thousands"* open. [ADR 0167](0167-gos-wasm-goroutine-switch-parks-through-switch-under-goexperiment-burroughsswitch-keeps-the-unwind-for-a-redirected-gobuf-and-keeps-callersave-so-its-gc-needs-no-walk.md) makes it a consumer's question: under `burroughsswitch` a parked goroutine holds its whole wasm stack in its continuation's fiber. S2 measured one switch with almost nothing live, and this row measures what thousands of live suspended continuations cost the engine and the collector. It is committed before the rows are written or run, on any host.

### (v) The rows

`switchbench` gains `BenchmarkLive`, at N = 0, 1000 and 10000 live suspended continuations, each at depth d = 1 and d = 32. The guest's `park` makes N continuations, each over a body that recurses to d frames above its bottom record and suspends. A handler stores each reference in an instance table, so all N stay live and suspended. `drop` nulls the table. One op is one `park`, the readings below, and one `drop`. Each op reports:

- **`B/cont`:** the heap's in-use bytes after a `runtime.GC()` with the N live, minus the same after `drop` and another collection, over N. This is S-1's per-continuation footprint at depth d.
- **`ns/first-suspend`:** `park`'s time over N. Each continuation's first run and first suspend are in it, and so is the registry's enlist (ADR 0165 (b)).
- **`ms/gc`:** one `runtime.GC()` with the N live.
- **`ns/cont` and `gcs/new`:** NewToCompletion's loop of 50,000 fresh continuations, run with the N live, its time per continuation and its collections. This is (t) 2's departure, read at a goroutine count.

N = 0 is each depth's baseline, in the same task. It reports no `B/cont`.

### (w) The forecast

Read on janus's `measured` group, with go1.26.11 and `-count=10`, from benchstat's medians, with the host, group, task id and concurrent-task count recorded. orion's `measured` group runs the same task if it is free, and each host is judged separately. If orion is not free, arm64 is reported as unmeasured.

1. **A continuation's footprint is a few kilobytes, and flat in N.**
   - At d = 1, `B/cont` is between 3 KiB and 6 KiB. The basis is (s)'s inventory of a first run: a 16-record array of about 2.6 KB, a label array of about 1 KB, the 384-byte object and a frame.
   - At each depth, 10000's `B/cont` is within ±10% of 1000's.
   - At d = 32, `B/cont` is between 2× and 5× d = 1's. 33 or more records outgrow the first array twice, 16 to 32 to 64 (`growRecs` doubles), and only the 64-record array is live, at four times the first one's bytes. So the record array alone takes d = 1's 4.1 KB to about 12 KB, and the label array's growth adds to that.
2. **A first suspend's cost is flat in N.** At each depth, 10000's `ns/first-suspend` is within ±15% of 1000's. The registry's enlist is amortized constant: an enlist that finds the slice full prunes it, and doubles it when the prune frees less than half (ADR 0165), which with every entry live is every time.
3. **A collection's time grows linearly in the live count.** At each depth, (`ms/gc` at 10000 − at 0) is between 5× and 15× (`ms/gc` at 1000 − at 0). Linear is 10×, and the band is wide because 1000's increment is small beside the cycle's fixed cost.
4. **More live continuations make a fresh one dearer and collections rarer.** This is Go's pacer at `GOGC=100`, not the engine:
   - the heap goal is twice the live heap, or 4 MB when that is less;
   - at N = 0 the live heap is under 4 MB, so the goal is the floor, and S2's NewToCompletion collects about 83 times per op;
   - with N live, the goal rises with N, so `gcs/new` falls, but each collection marks the whole live set.

   **Forecast:** at each depth, `gcs/new` is lower at 1000 than at 0 and lower again at 10000. `ns/cont` is higher at 1000 and at 10000 than at 0. Fewer collections are not less collector work here: per byte allocated, the mark work rises toward one byte marked per byte allocated as the live heap leaves the floor.

**What a broken clause does.** Each break is reported with its attribution. A break of (1) or (2) is diagnosed before the cut, because each sizes the fork's goroutines (ADR 0167). A repair happens only on the A/B protocol, after the diagnosis names the term. A break of (3) or (4) holds nothing.

### (x) No A/B, and the guards

S5 adds a benchmark and changes no engine code, so no arm differs from another. The guest's answers are checked in CI, as S2's are:
- `park` answers N, and its table holds N non-null references;
- a continuation `park` made is suspended, not done, so a later `resume` of it would run;
- each depth is frames: `park` at a depth past the call budget traps `call stack exhausted`.

## Amendment (2026-12-10, #1574): S5's run broke (w) 1 and (w) 4 on one half each, and the term each names

Written after (w)'s registered run and its diagnosis. Nothing in (v) to (x) is edited.

### (y) The reading

The registered run is pueue task 361 on janus `measured`:
- 0 tasks concurrent at submit;
- go1.26.11 linux/amd64, `-count=10`, at `1484a7d7`. That is the rows' commit before the branch was rebased past #1582, which changed only ADR 0167 and `CHANGELOG.md`. So its Go tree is the one the rows' PR merges.

orion did not resolve, so arm64 is unmeasured. Medians:

| row | N | d = 1 | d = 32 |
|---|---|---|---|
| `B/cont` | 1000 | 6.531 KiB | 22.02 KiB |
| `B/cont` | 10000 | 6.531 KiB | 22.02 KiB |
| `ns/first-suspend` | 1000 | 3.339 µs | 14.53 µs |
| `ns/first-suspend` | 10000 | 3.174 µs | 14.65 µs |
| `ms/gc` | 0 | 0.3951 | 0.4171 |
| `ms/gc` | 1000 | 1.185 | 1.901 |
| `ms/gc` | 10000 | 6.942 | 10.88 |
| `ns/cont` | 0 | 1.645 µs | 1.712 µs |
| `ns/cont` | 1000 | 1.463 µs | 1.364 µs |
| `ns/cont` | 10000 | 1.452 µs | 1.207 µs |
| `gcs/new` | 0 | 93.08 | 98.50 |
| `gcs/new` | 1000 | 24.63 | 9.0 |
| `gcs/new` | 10000 | 3.0 | 1.0 |

Clause by clause:

1. **Broken on its first half.** d = 1's `B/cont` is 6.531 KiB, above the 6 KiB ceiling. Flat in N holds, at 0.0% at both depths. d = 32 is 3.37× d = 1, inside 2× to 5×.
2. **Holds.** 10000 against 1000 is −4.9% at d = 1 and +0.8% at d = 32.
3. **Holds,** at 8.29× for d = 1 and 7.05× for d = 32.
4. **Broken on its second half.**
   - `gcs/new` falls with N at both depths, as forecast.
   - `ns/cont` was forecast to rise with N live, and it falls: −11% at 1000 and −12% at 10000 for d = 1, and −20% and −29% for d = 32.

### (z) The terms, and the decisions

The diagnosis ran on janus `measured` as pueue task 362, at 0 tasks concurrent, from a scratch file that is not committed. It is posted on [#1574](https://github.com/scttfrdmn/burroughs/issues/1574).
- With `runtime.MemProfileRate = 1`, it parks 1000 continuations and attributes the in-use bytes between the park and the drop to their allocation sites.
- The sites sum to 6688 B at d = 1 and 22544 B at d = 32, which are the registered 6.531 KiB and 22.02 KiB to the byte.

**(w) 1's term is a second label array, and the forecast's premise is where it went missing.** Per parked continuation:

| term | d = 1 | d = 32 |
|---|---|---|
| label arrays (`roomForLabels`) | 3072 B in 2: 14 and 28 labels | 7168 B in 3: 14, 28 and 56 labels |
| record array (`growRecs`) | 2688 B: 16 records | 9472 B: 64 records |
| the object (`contNew`) | 384 B | 384 B |
| frame structs and their slice (`takeFrame`) | 256 B in 2, and 16 B | 4224 B in 33, and 512 B |
| locals region (`takeLocals`) | 256 B | 768 B in 2 |
| operand array | 16 B | 16 B |
| **total** | **6688 B** | **22544 B** |

- **(s)'s inventory was a one-frame continuation's.** NewToCompletion's `$leaf` makes no call, so it has one frame and one label array. S5's `$body` at d = 1 is two frames, because depth counts the frames above the bottom one ((v)). The forecast carried the one-frame inventory to it.
- **A continuation's second frame always takes a new label array, and both arrays stay live.**
  - The first array is exactly `minLabels`, a root block's count (#1521), and the first frame takes some of that room.
  - So the next frame enters with less than `minLabels` above its top, and `roomForLabels` gives it an array of its own, twice as large.
  - By ADR 0143's design nothing is copied, and the frame below keeps its view in the old array.
  - A suspended continuation's frames keep their views too, so every array they grew through is live while it is parked.
- **Go's allocation header moves the record array up a size class.** A pointerful object over 512 B carries an 8-byte header. So 16 records of 144 B, which is 2304 B, take the 2688 B class. A label array of `minLabels` fits its class with the header, as #1521 sized it.
- The rest, 544 B at d = 1, is the frame structs, the locals region and two small slices. (s) counted one frame of it.

**(w) 4's term is the host's spare cores.**
- The forecast's mechanism is collector work per byte allocated. But `ns/cont` is the timed goroutine's wall time, and on janus's 32 Ps the background mark workers take a cycle's marking off it. So fewer collections cost it less, however much each one marks.
- Task 362 also ran `BenchmarkLive` at `-cpu=1`, `-count=5`, as a diagnosis rather than a registered result. There:
  - `ns/cont` rose with N, as (w) 4 forecast: +46% at d = 1 and +62% at d = 32, both at 10000, and +31% at 1000 for d = 32;
  - at 1000 for d = 1 it read −3%;
  - `gcs/new` fell as it did at 32 Ps, and `B/cont` read 6688 B and 22544 B.

**The decisions:**

1. **No repair in S5.**
   - The term is ADR 0143's view design, which is what keeps a warm call from allocating.
   - Each of its levers changes every fiber's growth, the root's included, as (t) 2 said of `minRecs`.
   - (w)'s rule holds a repair to the A/B protocol, and no consumer figure yet says this footprint binds.
   - The levers are filed with that trigger, unscheduled, as [#1583](https://github.com/scttfrdmn/burroughs/issues/1583).
2. **The figure that ADR 0167's goroutines pay is the measured one,** and M1 ([#1578](https://github.com/scttfrdmn/burroughs/issues/1578)) and K2 ([#1577](https://github.com/scttfrdmn/burroughs/issues/1577)) read against it:
   - 6.53 KiB parked at d = 1 and 22.0 KiB at d = 32, flat in N to 10000;
   - it is engine heap, beside whatever the goroutine holds in linear memory.
3. **(w) 4's break holds nothing, under (w)'s rule.** M1's guest is a Go program whose collector shares its host the same way, so M1 records the host's P count beside its figures.
