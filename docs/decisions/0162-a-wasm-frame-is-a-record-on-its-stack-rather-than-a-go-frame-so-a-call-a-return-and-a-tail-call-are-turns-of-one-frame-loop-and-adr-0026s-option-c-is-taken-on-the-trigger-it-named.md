# 0162 — A wasm frame is a record on its stack rather than a Go frame, so a call, a return and a tail call are turns of one frame loop, and ADR 0026's option C is taken on the trigger it named

Date: 2026-12-05 · Status: **accepted** 2026-12-06 — Scott's stamp, in session: *"I approve stamp of 1520"*, recorded on [#1520](https://github.com/scttfrdmn/burroughs/issues/1520#issuecomment-7464214814) by the actor it was given to, so it has no independent provenance (*a `Status:` field is a citation to an approval*, [the law](../laws/decisions-and-thesis.md#a-status-field-is-a-citation-to-an-approval-and-approvals-are-artifacts-with-provenance)). It was drafted `proposed` on 2026-12-05 and held for that stamp, with no code resting on it landing first, because it retires a stamped ADR's mechanism: [ADR 0026](0026-a-tail-call-is-a-fourth-control-transfer-value-the-frame-owners-trampoline-re-enters.md)'s trampoline and its `*tailCall` sentinel, stamped on PR #252. ADR 0026 rejected this record's option *"for v0, and deliberately not foreclosed"* and named the consumer that forces it, and this record takes the option on that trigger. That 0026 foresaw the change does not make retiring its mechanism the actor's to decide: the #647 review's escalation set is *"contract (§) text, public API surface, reversing a stamped ADR"*. Scott approved the v0.19.0 plan ([#1517](https://github.com/scttfrdmn/burroughs/issues/1517)) in plan mode on 2026-12-05, and the plan names this record as needing its own stamp, so that approval is not cited as this one. **No contract text changes and no public surface is added.** The record is the actor's, so commits resting on it are `Ratio-Class: carried`. Filed against [#1520](https://github.com/scttfrdmn/burroughs/issues/1520), the plan's decision row. Its slices are F1 ([#1521](https://github.com/scttfrdmn/burroughs/issues/1521)), F2 ([#1522](https://github.com/scttfrdmn/burroughs/issues/1522)), F3 ([#1523](https://github.com/scttfrdmn/burroughs/issues/1523)) and F4 ([#1524](https://github.com/scttfrdmn/burroughs/issues/1524)), each measured against the base arm F0 builds ([#1519](https://github.com/scttfrdmn/burroughs/issues/1519)). **Amended 2026-12-06 on Scott's ruling, after F1's forecast broke twice: F1 to F3 are judged as one unit** ([the amendment](#amendment-f1-to-f3-are-judged-as-one-unit)). **Amended again 2026-12-07 on his rulings on the two judged runs:** a null broken on the fast side does not trigger D, and the unit lands with invokebench `Empty` at its measured +2.37% ([the second amendment](#amendment-the-judged-unit-lands-with-empty-at-its-measured-cost)). **Amended 2026-12-09 on his ruling (a) on [#1562](https://github.com/scttfrdmn/burroughs/issues/1562): a handler search that reaches a `barrier` is an unhandled suspension, not a named trap**, so the two sentences that said it traps are superseded ([the postscript](#postscript-2026-12-08-a-search-that-reaches-a-barrier-is-a-suspension-not-a-trap)).

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

### What a call is today

**Every wasm call nests a Go call.** `runFrame`'s call arm (`exec.go`) calls `call`, `callIndirect` or `callRef` (`call.go`), which resolves the callee and calls `invoke`, which builds the frame and calls `enterFrame` (`tailcall.go`), which calls `runFrame`. [ADR 0143](0143-a-frames-control-labels-and-numeric-locals-live-on-its-stack-beside-its-operands-and-the-frame-owner-gives-them-back-when-the-frame-ends.md) put a frame's operands, control labels, numeric locals and frame struct on the per-invocation `stack`. What is still held only in Go locals is the frame's **position**: `runFrame`'s receiver, `fn`, `body`, `ends`, `base`, its `ctrl` view, `pc`, `results`, `refResults` and `depth`, and `invoke`'s locals-region mark and frame pointer. Four mechanisms rest on that:

- **A return returns.** `returnFrom` truncates to the frame's base, `runFrame` returns nil, and `invoke` gives back the locals window and the frame struct and checks that the callee left exactly its declared results.
- **A tail call is ADR 0026's trampoline.** `tailFrom` builds the callee's frame on the heap (`buildFrame`), truncates to the dying frame's base and returns the `*tailCall` sentinel, and `enterFrame`'s loop re-enters `runFrame` at the same Go depth with the same `depth` and declared results.
- **An exception is [ADR 0022](0022-an-exception-is-a-tag-plus-a-payload-thrown-values-propagate-as-a-third-error-kind-and-tags-index-like-mems-tables-globals.md)'s third error kind.** An `*Uncaught` leaves a callee's `runFrame` as its error, and the caller's call arm runs `raiseOrCatch` against its own local `ctrl`.
- **The call-site poll** (contract §3 SP-1) is `st.t.poll()` at the top of `enterFrame`'s loop, so every frame entry and every tail re-entry polls ([ADR 0059](0059-the-safepoint-poll-is-guarded-at-the-pc-assignment-because-a-back-edge-is-a-runtime-comparison-and-straight-line-code-pays-nothing.md)'s *one site*, and [its amendment 3](0059-the-safepoint-poll-is-guarded-at-the-pc-assignment-because-a-back-edge-is-a-runtime-comparison-and-straight-line-code-pays-nothing.md#3--enterframes-trampoline-is-a-back-edge-runframe-cannot-see)). Back-edges poll in `jumpTo`.

`callBudget` is 10000, and its doc gives as its first reason that it *"fires before the Go stack it runs on does"*: a wasm frame costs a Go frame.

**One path re-enters guest code from host code on the same stack.** `CanonCaller.Realloc` (`host.go`) runs the canon options' realloc through `invoke` on the adapter's caller's stack at the adapter's depth: contract §5 H-2's carve-out, pinned by `TestAHostFunctionHasNoPathBackIntoTheGuest`. Every other route from host code into guest code makes a new stack: an embedder's `Invoke` from a host function, a component callback, a cm-threads Thread, and a spawned agent (`runEntry`).

### Why §7 needs another shape

Contract §7 is the current phase ([ADR 0161](0161-the-project-is-in-the-stack-switching-phase-on-scotts-word-after-v0-18-0-discharged-v1s-closing-conditions-and-adr-0099-is-superseded.md)). A continuation is a suspended chain of frames, resumed later from somewhere else, and three of §7's clauses are about that chain:

- **S-3**: *"All continuation stacks MUST be enumerable and walkable at a §3 stop, so the guest GC can scan them."* A chain whose positions are Go locals cannot be enumerated by the engine. Go offers no walk of another goroutine's locals, and an agent parked at a stop is such a goroutine.
- **S-1**: a continuation *"is created with an initial size and grows via an engine hook — the `morestack` analog"*. A chain held in Go frames can leave the point it was suspended at only by parking its goroutine or by unwinding.
- **S-2**: switch cost *"SHOULD be O(register save/restore) with no host-call round trip on the switch path"*.

### What ADR 0026 said

ADR 0026's [option C](0026-a-tail-call-is-a-fourth-control-transfer-value-the-frame-owners-trampoline-re-enters.md#options-considered) was *"the explicit frame stack: `[]callFrame` in one dispatch loop, no Go recursion per wasm frame (rejected for v0, and deliberately not foreclosed)"*: *"This is the endgame `call.go`'s comment already defers and §7 needs … a continuation cannot be captured out of the Go stack. Rejected here because the consumer that forces it is v2's stack switching, not tail calls"*. Its Direction chose B so that *"the v2 conversion that S-3 forces is a change of what the loop iterates over rather than a rewrite of the dispatch core"*. Scott's [stamp](0026-a-tail-call-is-a-fourth-control-transfer-value-the-frame-owners-trampoline-re-enters.md#stamp) named that as a ground: *"Option C rejected for v0 only, with its forcing consumer named (v2's §7 continuations) … the door is not closed, it is labeled."* `call`'s doc in `call.go` says the same, under *"Why this recurses rather than pushing onto an explicit frame stack"*, and calls the consumer *"v1's stack switching (contract §7)"*. That phase name is stale: §7 is v2.

### What ADR 0143 paid to learn

ADR 0143's first build read and wrote the label array through `st` at every label operation, and its janus A/B read `ServeBigBody/fixture=p3serve` **+6.39%** ([the first A/B](0143-a-frames-control-labels-and-numeric-locals-live-on-its-stack-beside-its-operands-and-the-frame-owner-gives-them-back-when-the-frame-ends.md#the-first-ab-forecast-3-broken-by-one-row)). On amd64 the push and the branch reloaded `st` from its spill slot and went through it to the array's header, where main's code worked on `ctrl`'s own spill slots. The repair made the labels a Go local of `runFrame` again. So the design constraint here is: **the frame state the instruction loop assigns stays a Go local of that loop**, and nothing it reads per instruction is reached through `st`.

## Options

- **A. A goroutine per continuation**, ADR 0100's cm-threads model one level down: a continuation's frames recurse on their own goroutine, and a switch hands off between goroutines. *Costs:*
  - S-2 is not met: every switch is a scheduler handoff by construction. `BenchmarkSwitchWasm` (`internal/component`) already prices that handoff on cm-threads' fixture. No figure from it is quoted here, and the argument needs none.
  - S-3 is not met: the frames are Go locals of a parked goroutine.
  - §2 T-1 is broken for a spawned agent. Its goroutine calls `runtime.LockOSThread` (`spawn`, `thread.go`) so that the agent is backed 1:1 by an OS thread, and a continuation's goroutine would run that agent's guest code on another thread.
  - Every continuation's goroutine is a new `go` site, and `TestNoEngineGoroutineLandsWithoutAPrincipalsRuling` (`internal/interp`) and `TestEveryEngineGoroutineIsAtASiteADecisionAuthorises` (`internal/testenv`) refuse one that has no ruling of its own.
- **B. Unwind and replay**, as Asyncify does: a suspend unwinds the chain to its handler and saves each frame, and a resume re-enters each frame and fast-forwards it. *Costs:* O(depth) per switch, which fails S-2. And a stop that is not a switch would have to unwind every chain before it could walk any, so S-3 holds only at the price of an unwind per stop.
- **C. The explicit frame stack.** Each frame's position is a record on its stack, and one frame loop runs every frame on it. *Costs:* the largest change on offer, in the dispatch core. The frame loop wraps the hottest loop in the engine, so the per-instruction cost has to be forecast and measured, not argued. The tail-call trampoline is retired.
- **D. C for continuations only.** The agent's root stack keeps today's recursion, and only a continuation's frames run in a record loop. *Costs:* two copies of the dispatch source, which need a generator and a control that keeps them equal. And ADR 0026's property 3, one loop for every frame entry, splits in two. Kept as the pre-registered fallback, below.

## Choice

**C.** A and B fail S-2 and S-3. D is held as the fallback, and is taken if C's measured cost breaks its forecast.

### The record

```go
// callRec is one wasm frame's position on its stack: what runFrame held in Go locals before this record.
type callRec struct {
	owner      *Instance   // the receiver: a call or a tail call may cross instances
	fn         *binary.Func
	ends       endTable    // fn's end table (frameEnds)
	locals     *frame      // from the stack's frame pool (takeFrame)
	ctrl       []label     // the frame's label view, as of its last call
	base       frameBase   // both operand heights and the label top, at entry
	pc         int         // where the frame resumes: its last call's pc+1
	results    int         // the original frame's declared arities (ADR 0026, property 4)
	refResults int
	depth      int         // what callBudget bounds
	mark       int         // the locals region's mark, given back when the frame ends
	kind       recKind     // frame, root or barrier
}
```

The spelling is the slices'. What is decided is the content, and three rules:

- **`st.recs []callRec` lives on the stack, beside ADR 0143's stores.** A run's record array grows by doubling and is held for the stack's life, as those stores are.
- **A record is reached by its index, never by a pointer held across a push.** A push can grow `st.recs` into a new array, and a held `*callRec` would then be the stale view of a shared store that ADR 0143's [option 5](0143-a-frames-control-labels-and-numeric-locals-live-on-its-stack-beside-its-operands-and-the-frame-owner-gives-them-back-when-the-frame-ends.md#options) was rejected for. The case is concrete: a call arm that calls a host function is a Go call in the middle of the instruction loop, and a realloc under it pushes records.
- **A driver's floor record says why the driver exists.** `root` is a stack's first driver: the boundary, a spawned agent's entry, the start function, a constant expression. `barrier` is a driver nested on a stack that already has frames: the realloc. Every record above a floor is a `frame`.

### The loop

**A frame loop wraps today's instruction loop in `runFrame`.** At the head of each turn, the loop reads the top record into Go locals: `in`, `fn`, `body`, `ends`, `locals`, `base`, `results`, `refResults`, `depth`, `pc` and `ctrl`. The instruction loop then runs as it does today. **Of the frame's state, only `pc` and `ctrl` are assigned inside the instruction loop, as today**, and nothing it reads per instruction is reached through `st` or the record. That is ADR 0143's constraint. The record is written at a call, a return, a tail call and a catch, and never per instruction.

**The driver is `execute`, renamed from `enterFrame`.** It runs `runFrame` from a floor and owns what happens when `runFrame` returns an error (*Unwinding*, below). `run` (the boundary, and `runConst`) and `invoke`'s Go-level callers (`runEntry`, the start function's `call`, and `CanonCaller.Realloc`) enter guest code through it.

### Calls, returns and tail calls

- **A call arm** keeps its budget check where it is today, and its resolver. A host callee is called inline, as today. For a wasm callee, the arm publishes `pc+1` and `ctrl` into the top record (by index), sets `st.ctrlTop` (today's line, ADR 0143), runs `pushCall`, and continues the frame loop. **`pushCall` is `invoke`'s frame building, kept in one place** (ADR 0026, property 2): `frameFits`, `takeFrame`, `takeLocals`, `initFrame`, `popArgs` and `roomForLabels`. The callee's base is captured after its arguments are popped, which is `runFrame`'s capture today.
- **A return** runs `returnFrom` as today, and then `popCall`. So does the END of a function body. **`popCall` is the frame's end, and the one place every frame ends**, which is ADR 0143's frame owner moved: it puts `st.ctrlTop` back to the frame's `base.ctrl`, truncates the locals region to `mark`, gives back the frame struct, pops the record, and runs `invoke`'s arity check against the popped record's base and results. If the popped record was the driver's floor, the driver returns. Otherwise the frame loop continues, and the caller's record is read back.
- **A tail call rebuilds its own record in place.** Resolution is unchanged (ADR 0026, property 1). The arm checks `frameFits`, releases the dying frame's locals window, takes the callee's at the same mark, re-initializes the same frame struct, pops the arguments, checks the base and truncates to it: 0026's build, check and truncate, in that order. It then sets the record's owner, `fn`, `ends`, `pc` and an empty `ctrl` at `base.ctrl`, and keeps `base`, `results`, `refResults`, `depth`, `mark` and `kind` (0026's property 4). The window can be released first because the arguments are on the operand stack and not in the window, and because the release and the take are now both the tail arm's. ADR 0143 recorded that a tail callee *"cannot take the dying frame's place without moving it"*, and that was because `invoke`, two Go frames up, owned the release. So **the `*tailCall` sentinel, `tailFrom`, `buildFrame`'s heap frame and the trampoline go away**, and a tail call allocates what an ordinary warm call does: nothing, unless the callee declares a reference or v128 local, whose side arrays are still made per frame (ADR 0143). The dying frame's labels are discarded by the empty view, so an exception the callee throws still reaches the caller's handlers (`try_table.wast`'s `return-call-in-try-catch`). A `return_call` to a host function is a host call followed by a return, as today. `return_call_indirect` and `return_call_ref` to a host function stay refused.
- **`call_indirect` and `call_ref` keep their resolvers and their check order**, so trap precedence is unchanged. `call` checks the budget before it resolves. `call_indirect` and `call_ref` resolve first, so a bounds, null or type trap outranks exhaustion, and they answer a host callee, which costs no depth, before the check. `CanonCaller.Realloc` checks before it resolves.

### Unwinding

**An error leaves the instruction loop and `runFrame` returns it to the driver**, which pops records down to its floor:

- for each record it pops, it gives back what `popCall` gives back, without the arity check;
- for an `*Uncaught`, found by `errors.As`, it runs `catchThrown` against each next record's saved `ctrl` before popping that record. On a match it sets that record's `pc` and `ctrl` from `caught`, or for `IsReturn` runs `returnFrom` and `popCall` on it, and re-enters `runFrame`. ADR 0022's commitment holds: each frame is matched against exactly its own labels, outward, first match.
- At the floor, unmatched, the driver returns the error.

**`errors.As` stays, not a type assertion**, because a realloc's throw can arrive wrapped: `callAdapter` wraps its canon function's error as `ErrHostTrap: <error>` with both verbs `%w`. No witness in this tree drives that path today (none was found by searching the interp and component tests). A throw inside its own frame's `try_table` is still caught inline by `opThrow`'s and `opThrowRef`'s `raiseOrCatch`. **A host-callee arm keeps its inline `raiseOrCatch`**, since the host call is still a Go call and its error arrives in the arm.

### Host calls stay Go calls

`callHost` and `callAdapter` are called from the arm as today. **`CanonCaller.Realloc` runs a nested driver whose floor is a `barrier` record on the same stack**: it pushes the realloc's record at the adapter's depth and runs `execute` from it. The realloc's records, labels and windows sit above the adapter's caller's, so `TestReentryOnOneStackKeepsEveryFramesLabels` stays true, and ADR 0144's per-depth canon callers keep their depths. **A later suspend whose handler search reaches a `barrier` traps, with a message that names the barrier**, rather than capturing a chain with a host function's Go frames inside it. *(Superseded on 2026-12-09 by Scott's ruling (a) on #1562: the search stops at the barrier, and the outcome is an unhandled suspension. See [the postscript](#postscript-2026-12-08-a-search-that-reaches-a-barrier-is-a-suspension-not-a-trap).)* An embedder's `Invoke` from a host function gets a new stack, as today, so a search there ends at that stack's root. What a search does at a root is the proposal's own answer, and it is wired by the continuation rows (E1–E3, [#1526](https://github.com/scttfrdmn/burroughs/issues/1526)–[#1528](https://github.com/scttfrdmn/burroughs/issues/1528)).

### The poll

**The call-site poll moves to the frame loop's head.** Every frame entry, every return to a caller, every tail call's rebuild, every catch's resume, and, once the continuation rows land, every switch passes through that head. It is ADR 0059's *one site*, moved, and amendment 3's property holds: a tail-recursive guest assigns `pc` nowhere, and its tail calls turn the frame loop. `jumpTo`'s back-edge sites are unchanged. **What it adds is a poll on every return**, one atomic load per call more than today. That is priced inside F3's callbench ceiling, and it only shortens the poll-free stretch that `straightline_test.go` computes (a return now ends one too).

**A back-edge poll does not publish `pc`**, so at a stop the running frame's record names the `pc` of its last call or its entry. Every frame below it is exact. Publishing at a poll would be a store on the back-edge path. If §10.5's walk needs it, it is priced in W1 ([#14](https://github.com/scttfrdmn/burroughs/issues/14)), not here.

### `callBudget`

**It stays 10000**, with the reasons its doc gives besides the Go stack: the spec does not bound recursion at the reference's 256, a Go guest's call depth routinely exceeds that, and a counter's verdict does not depend on the host. **What it bounds changes**: the memory the active chain holds (records, locals windows, labels and operands, all on the heap), not the Go stack. Go cannot recover from heap exhaustion either, so the counter is still the only way exhaustion becomes a verdict. A tail call still consumes none, because its record keeps its depth.

### What does not change

- Where operands, labels and numeric locals are stored (ADR 0143), and that a warm call allocates none of them.
- Resolution (`resolveCall`, `resolveCallIndirect`, `resolveCallRef`), every trap text, and the exhaustion trap.
- The panic paths, which are [ADR 0071](0071-t-5-is-live-only-membership-a-bounded-status-record-a-fault-in-two-channels-and-a-sentinel-panic-for-the-terminal-unwind.md)'s terminal unwind and [ADR 0070](0070-an-embedder-panic-is-repaired-inside-the-defers-that-already-exist.md)'s re-thrown embedder panic. They unwind the driver and any nested driver to the same `recover`s. ADR 0143's premise, that a stack unwound by a panic is never run again, now covers its records too.

### Why this direction

**Contract §7 S-1 is the clause, and the contract names it as the thesis's own.** Its note reads: *"A stack-switching implementation with fixed-size continuations forces a goroutine model into overallocate-or-die. This clause is the single largest Go-partisan divergence from current prototypes."* A Go guest whose goroutines are continuations is the consumer. In this shape a continuation's frames are records in arrays its stack owns:

- they grow by doubling, which is S-1's *morestack* analog;
- a switch changes which record stack the loop runs, with no scheduler and no host round trip (S-2);
- at a stop they are enumerable, because they are data (S-3).

And it is the conversion ADR 0026 shaped for: *"a change of what the loop iterates over rather than a rewrite of the dispatch core"*. §1 disclaims peak-throughput parity, and this record does not lean on that. The per-instruction cost is forecast to be null.

## What this retires, and what it does not reverse

- **ADR 0026 (stamped, PR #252) is retired in part**: the trampoline and the `*tailCall` sentinel, from F3. With the sentinel goes the fourth member of the control-transfer taxonomy that Scott's stamp cited as a ground (*"error, trap, `*thrown`, `*tailCall`"*), which is part of why this stamp is his. **What survives:**
  - property 1, shared resolution;
  - property 2, the frame built by the one place `invoke`'s building lives (now `pushCall`, and the tail arm's rebuild through the same helpers), then a truncation to the base;
  - property 4, that the results and the depth stay the original frame's;
  - the budget finding;
  - the discarded handlers.

  Property 3's one loop for both entry points becomes one frame loop for every driver. 0026 gained a pointer under its `Status:` on the stamp, landed with this record: *superseded in part by ADR 0162, from F3*. Its text is left as written.
- **ADR 0022 (stamped, PR #202).** Its [decision 2](0022-an-exception-is-a-tag-plus-a-payload-thrown-values-propagate-as-a-third-error-kind-and-tags-index-like-mems-tables-globals.md#2-a-thrown-exception-is-a-third-control-transfer-value-propagated-as-a-go-error-type-checked-at-every-runframecallcallindirect-return-matched-against-ctrl-at-each-level) is propagation as a Go error *"checked at every `runFrame`/`call`/`callIndirect` return"*. That crossing becomes the driver's pop. What it committed to is unchanged: the error kind, and per-level matching against that level's own labels. Its option A was rejected because *"nothing about 'scan `ctrl` immediately' reaches across a Go call boundary that has already returned control to the caller"*, and that premise stops describing the code at F3. The postscript lands with F2 and F3. This record's stamp covers the change, so no separate stamp was asked for it.
- **[ADR 0050](0050-the-per-thread-context-is-its-own-object-reached-by-one-pointer-on-stack-because-3-and-5-need-more-per-thread-state-than-a-slot.md) (stamped by relay)** said *"`stack` is per-invocation"* and that §7 makes state on `stack` per-continuation. F4 is that split, and 0050 gets a postscript in F4.
- **ADR 0059 (proposed).** Its *"One site, not two"* names `enterFrame`, and its amendment 3 names `enterFrame`'s trampoline as the back-edge. Both are true until F3, which gives 0059 a postscript: the site is the frame loop's head, and it also polls at a return.
- **ADR 0143 (accepted in its slice).** Its frame owner becomes `popCall`. Its list of the ways a frame ends loses the sentinel. Its *"What still builds a heap frame"* loses the tail callee. It gets a postscript in F3.
- **ADRs [0067](0067-a-caller-count-joins-the-blocked-mark-because-sp-2s-predicate-is-about-callers-and-a-thread-is-not-one.md), 0068, 0070, 0071 and 0074** name `enterFrame` as the code was when each was written, and are records left as written. One of them is in an instrument's domain: ADR 0071 cites `enterFrame` path-qualified to `tailcall.go`, so the slice that renames or moves it fails `TestSymbolCitationsResolveToADeclaration` (`internal/testenv`) until that citation gets a dated re-point. A citation re-point needs no stamp.

By the [amendment law](../laws/decisions-and-thesis.md#an-amendment-that-changes-what-a-stamped-decision-commits-to-carries-its-own-dated-stamp), each postscript is a pointer and a record of a changed mechanism. The one commitment that changes, 0026's, is the subject of this record's stamp.

## Consequences

- **The Go stack stops growing with wasm call depth** after F3, on every stack. It grows only by a host call's own frames, and by a realloc's nested driver under one.
- **A goroutine dump and a CPU profile no longer show the wasm call chain** as Go frames. The records are where it lives, and F1's walk reads them.
- **Records are heap memory**, held at the stack's high-water mark for its life, beside ADR 0143's stores.
- **No gate.** For ADR 0143's reason, from [ADR 0002](0002-interpreter-strategy.md)'s Option C, a representation change in the core is not a proposal. Every lane runs it, and every lane's board unchanged is its acceptance, read from the instrument.
- **No contract text and no public surface.** S-1 to S-4 are read as written.

### The landing sequence, and each slice's witness

1. **F1 (#1521): every frame is a record while calls still recurse.** `enterFrame` pushes and pops a record, and every call arm, host-callee arms included, publishes `pc+1` and `ctrl` before the call. *Witness:* `TestEveryFrameIsARecordAtAStop`. A Stop is held three frames deep, and a walk of the records names each frame's function and `pc`. *Neuter:* a call arm that does not publish, and the witness fails by name.
2. **F2 (#1522): a catch across frames reads the caller's record**, not the frame's Go-local `ctrl`. *Witness:* the EH lane and the all-gates lane unchanged. *Neuter:* blanking the record's `ctrl`, and the EH vectors fail; the slice counts them.
3. **F3 (#1523): calls stop recursing.** This is everything under *Choice*. *Witnesses:* `TestGoStackIsFlatInWasmDepth`, where the Go stack's bytes at wasm depth 9000 read about the same as at depth 10, and every existing call, tail-call, stop and framealloc witness. *Neuter:* `opCall` routed back through `invoke`. Before its A/B, F3 reads the amd64 code of its dispatch head, label push and `br_if` arm against main's, as ADR 0143's [repair](0143-a-frames-control-labels-and-numeric-locals-live-on-its-stack-beside-its-operands-and-the-frame-owner-gives-them-back-when-the-frame-ends.md#what-changed) did.
4. **F4 (#1524): the per-fiber fields of `stack` swap through one helper**, though there is still one fiber per stack. The fiber holds what a frame stores: operands, the push-sequence tracking, labels, locals, the frame pool and the records. The agent's state stays on the stack: `t`, `ctxSlots`, `cmThreadIdx` and `mayNotLeave`. Where ADR 0144's `canonCallers` and `argRegion` go is F4's call, made with its reason. *Witnesses:* a swap round-trip test, and a sibling control beside `TestEveryStackCreationSiteCrossesTheBoundary` and `TestEveryStackCreationSiteCarriesAThread` over `fiber{` and `contObj{` literals, watched failing on an injected literal.

### The hazards: controls each slice keeps green

All in `internal/interp` unless named:

- `call_test.go`: `TestCallStackExhaustionIsReportedNotCrashed`.
- `tailcall_test.go`:
  - `TestTailCallConsumesNoBudgetButNestingStillDoes`, `TestTailCallCrossesTheInstanceBoundary`, `TestTailCalleeExceptionEscapesTheTryTableItSatInside` and `TestTailCallDiscardsTheDyingFramesOperands`;
  - `TestTailCallInTheOutermostFrameIsTrampolinedAtTheBoundary`, whose subject becomes the root record's rebuild;
  - `TestTailCallSentinelRendersAsAnEngineBug`, which retires with the sentinel in F3. The retirement is said in F3's report.
- `framealloc_test.go`: `TestAWarmCallAllocatesNoLabelsOrLocals`, `TestReentryOnOneStackKeepsEveryFramesLabels`, `TestATailChainHoldsOneFramesLabels` and `TestACallerAndItsCalleeInOneLabelArrayKeepTheirOwnLabels`.
- `safepoint_test.go`: `TestEveryPCAssignmentInRunFrameGoesThroughJumpTo`, `TestNothingTakesTheAddressOfRunFramesPC`, `TestStopBringsATailCallLoopToASafepoint` and `TestStopBringsAGuestLoopToASafepointAndResumeLetsItFinish`.
  - **`runFrame` stays in `exec.go`**: the first control fails if it moves, and ADRs 0035 and 0063 cite it path-qualified there.
  - That control exempts a `for` statement's Init and Post by their position in the syntax tree, so the frame loop's reload of `pc` is spelled as the instruction loop's Init. A reload written as a plain assignment would be a raw `pc` write to that control. The control's stated reason for the exemption, that the Init and Post are `pc := 0` and `pc++` and so never a back-edge, becomes false for an Init that resumes from a record. Its doc is amended to name the frame loop's head poll as what covers that Init.
  - A catch's resume writes a record's `pc` in the driver, outside that control's domain, and is covered by the same head poll, said in the same amendment.
  - The census of 14 moves only if a catch site moves out of `runFrame`. The host-callee arms keep theirs.
- `straightline_test.go`: `TestPollFreeStretchReadsKnownShapes`.
- `boundary_test.go`: `TestEveryStackCreationSiteCrossesTheBoundary`. `thread_test.go`: `TestEveryStackCreationSiteCarriesAThread`. `hostnoreenter_test.go`: `TestAHostFunctionHasNoPathBackIntoTheGuest`.
- `canoncaller_test.go`: `TestAReentryThroughReallocKeepsTheAdaptersCallerAndArguments`. `canon_adapter_test.go`: `TestStopParksTheAgentInsideTheAdaptersRealloc` and `TestCloseTerminatesTheAgentInsideTheAdaptersRealloc`. `mayleave_test.go`: `TestMayLeaveIsFalseExactlyInsideARealloc`. `internal/component`: `TestReallocRunsWithItsOwnContext` and `TestP3SysMatchesWasmtime`.
- `tag_test.go`: `TestThrowCaughtAcrossACallBoundary`. `mixedcaller_test.go`: `TestAThreadIsAtASafepointOnlyWhenEveryCallerOnItIsSuspended`.
- `atomic_test.go`: `TestNoEngineGoroutineLandsWithoutAPrincipalsRuling`, and in `internal/testenv` `TestEveryEngineGoroutineIsAtASiteADecisionAuthorises`. No slice adds a `go` statement.
- `internal/testenv`: `TestSymbolCitationsResolveToADeclaration`, for ADR 0071's citation above.
- Every lane's board: the default, all gates, EH, tail calls (the million-deep `return_call*` rows) and threads.

### The hazards: testimony whose stated reason becomes false

Noted here for the slices that change the code. None is edited by this record.

- **`call`'s doc in `call.go`**, *"Why this recurses rather than pushing onto an explicit frame stack"*: rewritten in F3. Its *"v1's stack switching (contract §7)"* is stale now and reads v2.
- **`callBudget`'s doc**: *"10000 is chosen so it fires before the Go stack it runs on does"*, and "10000 frames of `callFrame` is the bound that matters, and it is the *host* stack that sets it".
- **`TestCallStackExhaustionIsReportedNotCrashed`'s doc**: "a missing check overflows the *Go* goroutine stack, and that is a `fatal error` no `recover` catches", and its margin paragraph. After F3 the neuter it records, a deleted check, grows the heap instead. F3 re-runs that neuter and records what it does.
- **`tailcall.go`** (`tailCall`, `tailFrom`, `enterFrame`), `invoke`'s and `buildFrame`'s docs, `newFrame`'s *"a tail callee's (`buildFrame`)"*, `run`'s doc, and the three `return_call*` arms' comments. Those include *"stays deferred to v2's continuations (contract §7, 0026 option C)"* and *"a million tail calls occupy one Go frame"*.
- **`stack.ctrl`'s doc**, *"put back by `enterFrame` after every `runFrame` return"*, and, for F4, `stack.t`'s *"§7's growable continuations (v2) will make them differ"* and `ctxSlots`'s *"revisited when §7 growable continuations split them"*.
- **`spawn`'s comment** in `thread.go`, *"the goroutine reaches `enterFrame`, polls, and parks"*. **`TestStopBringsATailCallLoopToASafepoint`'s doc**, whose neuter deletes the poll from `enterFrame`: re-pointed to the frame loop's head. **`TestATailChainHoldsOneFramesLabels`'s doc.** **`invokebench`'s package doc**, which lists `enterFrame` among what `Empty` times.

## Forecast, written before the numbers exist

**Protocol.** Every A/B is taken on janus.local in pueue's `measured` group, on the toolchain `go.mod` pins, with ten interleaved rounds and a null arm, read with benchstat. Each report records the host, the group, the task id and the tasks running at submit. Each slice is measured against the commit it lands on. callbench's rows are #1519's, each read in the unit callbench reports for it through `b.ReportMetric`, and never in `sec/op`, which is per `Invoke`: Leaf, Nested, Fib, Indirect, Ref and TailChain in `ns/call`, LeafNull in `ns/trip`, ThrowAcross8 in `ns/throw`, and TailChain's allocations in `allocs/call`. If F0 lands with rows or units other than these, the mapping is recorded on #1520 before F1's first figure, and never after one. **Each A/B passes one callbench row at a time with `--bench`** (`'Call/Leaf$'`, for instance), **or quotes only benchstat's table.** `scripts/ab.sh`'s per-round table takes the r-th `Benchmark` line of each arm's log as round r's, which is right only when one row runs per round, so over several rows its columns are other rows' values with round numbers on them. **arm64 is unmeasured unless orion is in the run.** If it is not, every slice's report says *arm64 is unmeasured* in those words, and a local darwin/arm64 reading is not a result.

**What breaks a line.** A ceiling breaks when a row rises by more than its ceiling at p < 0.05. A null breaks when a row moves by 1% or more at p < 0.05. LeafNull makes no call, so a slice that moves it moved every instruction's cost, and the report says so.

**F1** (records written while calls recurse):

1. No callbench row rises by more than **3%**.
2. invokebench `Empty` rises by no more than **2%**. `EmptyNull` is that row's floor, and if the floor is not narrower than 2% the line does not adjudicate (invokebench's own rule).
3. loopbench `Tight` and `Wide`, every membench row and every stackbench pad: **|Δ| < 1%**.

**F2** (catch reads the record):

1. callbench `ThrowAcross8` rises by no more than **2%**.
2. Every other callbench row and F1's line 3: null.

**F3** (calls stop recursing):

1. No callbench row, and no `ServeHelloRequest` or `ServeBigBody` row, on either fixture, rises by more than **2%**.
2. **TailChain's `allocs/call` (callbench's metric) falls to 0.** Before F3 a tail call allocates four times, by the compiler's escape analysis on this record's base: the heap frame's struct and its numeric locals (`newFrame`), the `*tailCall` sentinel (`tailFrom`), and the `errors.As` target `enterFrame` declares to receive it, which is moved to the heap. F0 reads the metric at 4.000 (#1523's edit note). *This line was narrowed before any F3 figure existed.* The plan's row read *"TailChain allocs/op falls to 0"*, and `allocs/op` counts what every `Invoke` allocates once, whatever its calls do, so no row's can read 0. callbench's `allocs/call` removes that part: it runs the chain at 100000 tail calls and at none, and divides the difference by the count. The narrowing names the metric the line was about. No threshold moved.
3. loopbench `Tight` and `Wide`, every membench row and every stackbench pad: **|Δ| < 1%**. This is the per-instruction null, the line ADR 0143's constraint is about.

No row is forecast to fall, and a row that falls is reported with its attribution.

**F4** (fiber factoring): loopbench, membench and invokebench `Empty` are null.

A forecast stands as registered: amending one is a decision recorded with the measured cost named, never a quiet re-read. A forecast beaten by more than its margin is still a finding about the attribution, and is said so. Allocations are reported for every row and forecast only where stated. An allocation a row gains is named in its slice's report with its site.

## The pre-registered fallback

**If F3's measured build breaks a line of its forecast, option D is taken.** The agent's root stack keeps today's recursion, and only continuations run the record loop.

- **One dispatch source is emitted twice by an `internal/gen` generator**, once recursing and once as the record loop. A control asserts that the two copies differ only in their call, return and tail arms.
- **F1's records and F2's catch stay**, so the root's frames are still records and a walk at a stop still enumerates them. What the root cannot be is captured, and nothing in §7 asks it to be: a continuation's frames are the ones a suspend captures.
- **`callBudget`'s Go-stack reason stays true on the root**, and its doc says which stack each reason is about.
- **A rebuilt F3, measured again, is reported beside the first A/B, never instead of it**, as ADR 0143's two A/Bs were.

**Rollback of F3 is reverting it**, which returns the tree to F2's: recursion, with records and a catch that reads them. Rollback of the whole record is reverting F1 to F4. Nothing outside `internal/interp` reads a record.

## Amendment: F1 to F3 are judged as one unit

**Scott's ruling, in session on 2026-12-06:** *"Judge F1–F3 together"*, the first of three options posed on [#1521](https://github.com/scttfrdmn/burroughs/issues/1521#issuecomment-7467600062). It is recorded [on the issue](https://github.com/scttfrdmn/burroughs/issues/1521#issuecomment-7472633062) by the actor it was given to, so it has no independent provenance. It amends the protocol's *"each slice is measured against the commit it lands on"* for F1, F2 and F3. It changes no line's threshold, and it was registered before any F2 or F3 figure existed.

**Why.** F1's forecast broke on both of its builds, each measured on janus.local and recorded on #1521:
- the first build is 5e88658e;
- the repair, 8ad99687, puts every Go frame on the call path back at base's size and pushes each record once.

Against b9324383, the repair reads:
- callbench Leaf +3.90%, Nested +3.91%, Ref +3.17% and Fib +6.87% ns/call;
- invokebench `Empty` +4.35%;
- membench broken on three rows, to +3.64%, and stackbench on four pads, to +1.35%.

What is left per call is the record's own stores. What moves per instruction is placement in `runFrame`, since the repair's frame layout is identical to base's. The records have no reader before F2, and only F3, which removes the recursion they sit beside, can pay for them. So F1 on its own is a transitional double cost.

**What it registers:**

- **The unit.** F1, F2 and F3 are commits on one PR's branch ([#1544](https://github.com/scttfrdmn/burroughs/pull/1544)), which merges only after the combined build is judged. F1's two measured commits stay in its history.
- **The judged A/B** is taken at F3's head, against b9324383, the main F1 was measured against, under this record's protocol.
- **The lines are F1's and F3's above, unchanged, each read against b9324383:**
  - no callbench row above +2% (F3's line 1, which subsumes F1's +3% and F2's ThrowAcross8 +2%);
  - invokebench `Empty` at most +2%, under invokebench's floor rule;
  - `ServeHelloRequest` and `ServeBigBody`, on either fixture, at most +2%;
  - TailChain `allocs/call` at 0;
  - the per-instruction null.
  Both F1 builds broke the null by placement alone, and a combined build that does the same has broken it as written.
- **An interim A/B,** at F2's head for instance, may be taken and reported, and adjudicates nothing.
- **If the combined build breaks a line, option D is taken** as the fallback above registers it. Under D the root keeps F1's records, which is what #1521's two A/Bs measured, so whether the root keeps records under D is re-opened then, with those figures.

## Amendment: the judged unit lands with Empty at its measured cost

**Scott's two rulings, in session on 2026-12-07.** Each is recorded on #1521 by the actor it was given to, so neither has independent provenance:
- [the first](https://github.com/scttfrdmn/burroughs/issues/1521#issuecomment-7489086289) on the first judged run;
- [the second](https://github.com/scttfrdmn/burroughs/issues/1521#issuecomment-7493198923) on the second.

They amend the amendment above in two places, and no other line's threshold.

**The first judged run** was at aeb59613, declared before its run, on tasks 325–330 ([the figures](https://github.com/scttfrdmn/burroughs/issues/1521#issuecomment-7479993601)).
- callbench, TailChain's `allocs/call` and both Serve rows held.
- invokebench `Empty` broke, at **+10.73%**.
- loopbench, membench and stackbench broke the null, all on the fast side.
- Option D as registered keeps F1's records on a recursing root, which is the state #1521's two A/Bs measured as breaking `Empty` and callbench. So the registered consequence would not have answered the break.

**The first ruling:**
- **The fallback was not taken.** Option C was kept, its per-`Invoke` cost repaired, and the unit judged again at a head declared before its run, reported beside the first.
- **A null broken on the fast side is reported and does not trigger D.** A slow-side break still does.

**The repair.** Two diagnostic runs located the cost, each adjudicating nothing: b9324383's `stack` padded with pointer words to F3's 584 B read `Empty` +10.59% (task 331), and padded to 512 B read +7.38% (task 332). The cost was the bytes an `Invoke` allocates. e24abaf5 puts the root's record and frame struct into its first label array's allocation (`rootBlock`), and an `Invoke` allocates what b9324383's did.

**The second judged run** was at e24abaf5, declared before its run ([the declaration](https://github.com/scttfrdmn/burroughs/issues/1521#issuecomment-7490657166)), on tasks 333–338 ([the figures](https://github.com/scttfrdmn/burroughs/issues/1521#issuecomment-7491930285)).
- **Lines that held:**
  - every callbench row (worst Fib +0.27% ns/call);
  - ThrowAcross8 −38.52%;
  - TailChain `allocs/call` 0;
  - every Serve row (−5.24% to −13.46%).
- **The per-instruction rows** moved on the fast side only.
- **`Empty` read +2.37%** (p=0.043). `EmptyNull`, the same source, read +1.94%.

The remaining ~12 ns per `Invoke` is the frame loop's own root entry and exit, read statically: the root record's write, the driver, the head's loads and `popCall`. Only option D removes it.

**The second ruling: the `Empty` line is amended to the measured +2.37%**, about 12 ns per `Invoke` on janus.local, and **the unit lands at e24abaf5**. Option D was not taken, and neither was a third repair round.

## What this does not decide

- **The continuations themselves**: `cont.new`, `resume`, `suspend`, `switch`, their handler search and their records. Those are E1 to E3's, with their own decision record.
- **Decode, validation and text behind `Features.StackSwitching`**: D1's ([#1525](https://github.com/scttfrdmn/burroughs/issues/1525)), with its own decision record.
- **§10.5's walk interface**: W1's (#14), decided with S2's figures ([#1530](https://github.com/scttfrdmn/burroughs/issues/1530)). This record makes frames enumerable, and does not decide what a walk exposes, to whom, or whether a back-edge poll publishes `pc`.
- **S-1's growth hook and a continuation's initial size**: S1's ([#1529](https://github.com/scttfrdmn/burroughs/issues/1529)). **S-4's resume crossing**: S4's ([#1531](https://github.com/scttfrdmn/burroughs/issues/1531)).
- **What depth a continuation's frames count from** against `callBudget`: the continuation rows'.
- **Public reach.** `gate:stack-switching` stays internal by Scott's ruling 2 on #1517, and this record adds no reach.
- **A suspend across a host call.** It traps at the barrier, by name. *Trigger:* a consumer that needs a realloc, or a host function, to suspend. *(Superseded on 2026-12-09 by Scott's ruling (a) on #1562: it is an unhandled suspension. See [the postscript](#postscript-2026-12-08-a-search-that-reaches-a-barrier-is-a-suspension-not-a-trap).)*
- **The spellings** `callRec`, `pushCall`, `popCall`, `execute` and `recKind`. They are signatures, and the slices' to settle.

## Postscript (2026-12-08): a search that reaches a barrier is a suspension, not a trap

This record says twice that a suspend whose handler search reaches a `barrier` traps by name: in [Host calls stay Go calls](#host-calls-stay-go-calls), and as the last-but-one entry of [What this does not decide](#what-this-does-not-decide). E1 ([#1526](https://github.com/scttfrdmn/burroughs/issues/1526), PR [#1550](https://github.com/scttfrdmn/burroughs/pull/1550), on main since `c1b34855`) does not trap there. Under [ADR 0164 (f)](0164-a-continuation-is-a-fiber-on-the-heap-that-one-swap-installs-and-one-shot-is-a-generation-compare-and-swap.md#f-host-frames-a-barrier-ends-the-search), the search stops at a continuation that a realloc is running on, and the suspend is the unhandled-suspension outcome (`*Suspension`). That is the reference's outcome for the same program, because its host `invoke` starts a configuration with no `Prompt`. `TestASuspendUnderAReallocIsUnhandled` is the witness. The barrier record itself, and the nested driver it floors, are as this record decided.

The two sentences are left as written. Departing from them reverses a stamped record's text, which is one of the three subjects that reach Scott. So the departure is reported for his ruling on the PR that adds this postscript, not taken here. If he rules for the trap, the repair is one arm in `suspend`'s search, plus the witness's expected outcome.

**Scott's ruling, in session on 2026-12-09: option (a), the suspension stands.** He said *"a"*, answering the recommendation he asked for on [#1562](https://github.com/scttfrdmn/burroughs/issues/1562), where it is recorded ([comment 7570646105](https://github.com/scttfrdmn/burroughs/issues/1562#issuecomment-7570646105)) by the actor it was given to, so it has no independent provenance. It was carried from PR #1551 through the v0.19.0 cut, whose Known limits cite #1562.
- A suspend whose handler search reaches a `barrier` is the unhandled-suspension outcome, `*Suspension`, as on main. Since E3 ([#1528](https://github.com/scttfrdmn/burroughs/issues/1528)) the same holds for a `switch`, whose search shares `handlerFor` and its barrier stop.
- The two stamped sentences above, in [Host calls stay Go calls](#host-calls-stay-go-calls) and [What this does not decide](#what-this-does-not-decide), are superseded by this ruling. They are left as written and carry a pointer here, because a stamped record's text is amended by a dated ruling, not rewritten.
- No code changes. The trap's repair named above is not taken.
- ADR 0164 (f) leaves one question open on this path, an async lower's later realloc running on its caller's stack, and names the gate's public reach as what reopens it. This ruling does not close that question.
