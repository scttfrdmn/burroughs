# 0143 — A frame's control labels and numeric locals live on its stack beside its operands, and the frame owner gives them back when the frame ends

Date: 2026-11-29 · Status: **accepted**, 2026-11-29, in the slice. Everything here is an engine mechanism inside `internal/interp`: no contract text changes, no public surface is added, and no stamped ADR is reversed (the last is argued under *What this does not reverse*), so by the #647 review (*"Report decisions taken, not rulings requested. Escalate only for: contract (§) text, public API surface, reversing a stamped ADR"*) it is decided here and reported as a decision taken. The record is the actor's, so commits resting on it are `Ratio-Class: carried`. Filed against [#1426](https://github.com/scttfrdmn/burroughs/issues/1426), E2a of the v0.17.0 plan ([#1422](https://github.com/scttfrdmn/burroughs/issues/1422)), scoped by R1's ranking on [#1423](https://github.com/scttfrdmn/burroughs/issues/1423).

**Every citation into this tree names a symbol rather than a line** (ADR 0047).

## Context

R1 profiled a warm Go request (`BenchmarkServeHelloRequest/fixture=p3svc`) and put **92% of its bytes** on one statement: `ctrl = append(ctrl, l)` in `runFrame`. The control-label stack is a local of `runFrame`, nil at entry, so every call grows it from nothing by append, and a Go function's entry is a nest of blocks (the Go wasm backend's resume-point dispatch). The same profile had 15.8% of the request's samples in `growslice` and most of its 16.4% in GC. `newFrame` was the next 4–16%.

**What a call allocates on main, measured.** A guest whose `run(n)` makes `n` calls to a function with one parameter, one local, four nested blocks and a loop, invoked through `Instance.Invoke` under `testing.AllocsPerRun` (darwin/arm64, go1.26.11, unmeasured): **19 allocations at n=1, 100 at n=10, 9010 at n=1000**, so **9 per call**. They are, by a `-memprofilerate=1` profile of that run read with `pprof -list`, and by `go build -gcflags=-m` on `internal/interp` for why:

- four in `newFrame`: the `&frame{…}` itself, its `num` slice, the census counters `refTotal` and `v128Total` (one object, *moved to heap* because the census is a closure passed to `Func.EachLocal` through a function value), and the census closure;
- four in `runFrame`: the label slice's growth to five labels by append (capacities 1, 2, 4 and 8);
- one in `enterFrame`: `var t *tailCall`, *moved to heap* because `errors.As(err, &t)` takes `&t` as an `any`. It is paid on every frame entry, tail call or not.

**Why they are per call.** A wasm call is a Go call (`call.go`'s `call`, *"a wasm frame is a Go frame"*), and the value stack is already shared: *"the stack is shared across frames, so a call allocates the locals and nothing else"*. The labels and the frame are the two pieces of a frame that were never moved onto it.

**What owns a frame's storage, and what must not.** Five things are candidates, and three are ruled out by what they are shared by:

- `binary.Func` and the module: immutable after load, and E1 ([#1425](https://github.com/scttfrdmn/burroughs/issues/1425)) shares a decoded module across instances, so nothing written per call may live there.
- `Instance`: every agent of a shared-memory instance runs on it at once.
- `thread`: **not per agent**. `in.host` is the thread of every concurrent `Invoke` on an instance (`stack.ctxSlots`'s comment: *"Burroughs' thread object is shared by concurrent callers (two agents, one `in.host`)"*), so a per-thread store would be shared by concurrent callers.
- `stack`: one per `Invoke`, per spawned agent (`runEntry`) and per const-expression run, never shared by two goroutines, and the one object every frame of a run already reaches (ADR 0050's survey: `st *stack` is a parameter of `run`, `runFrame`, `enterFrame` and `invoke`).
- the Go stack of the call itself: free when escape analysis keeps the object there, and it does for a `*frame` (`enterFrame` and `runFrame` leak the frame's *content*, not the pointer).

### Every way a frame ends, which is the list the storage has to survive

1. **Its END, a `return`, or a branch to the function body** (`returnFrom`): `runFrame` returns nil.
2. **A trap or a layering-debt error**: `runFrame` returns the error, and every enclosing frame returns it in turn unless a host function stops it.
3. **An uncaught exception** (ADR 0022): `runFrame` returns `*Uncaught`, and the caller's `raiseOrCatch` scans the *caller's* labels for a handler.
4. **A tail call** (ADR 0026): `tailFrom` returns the `*tailCall` sentinel, and the frame owner `enterFrame` runs the callee in the same place.
5. **A panic through it**: `threadTerminated` from a terminal safepoint after `Close` (ADR 0071), or an embedder's panic re-thrown out of a host call (ADR 0070). Every `recover` on a non-test path ends the run whose stack it unwound: `invokeIndex`'s and `runEntry`'s return an error or re-panic, and the stack is dropped either way, and `memory.wait`'s re-panics.
6. **Not ending: a park.** A `Stop` (SP-1, ADR 0074) parks an agent at a poll, and a blocking host call or a canon `Blocking` marks it blocked. Its frames stay live and the goroutine resumes them; nothing unwinds.

And every way guest code runs again on a stack that already has live frames, which is the list a shared store has to be re-entrant for:

- **A nested call**: `call`, `call_indirect` and `call_ref` → `invoke` → `enterFrame` → `runFrame`, on the caller's stack.
- **`CanonCaller.Realloc`**: contract §5 H-2's carve-out, the one path by which host code re-enters the guest **on the caller's stack** (`TestAHostFunctionHasNoPathBackIntoTheGuest`). A realloc may call an import that is itself a canon lower, so host → guest → host → guest nests on one stack, and a realloc that traps returns its error to an adapter that may survive it. The component package's adapters do neither (its may_leave check traps a lowered import a realloc calls, #990, and a realloc's trap traps the call), but `CanonFunc` is an `internal/interp` API that permits both, so the store must be right for both.
- **Not on the same stack**: an embedder's host function that calls `Instance.Invoke` (a new stack), a component-model callback re-entry (a new `Invoke`), a cm-threads Thread (`InvokeCMThread`, a new stack), a spawned agent (`runEntry`'s own stack), and another agent of the same instance (its own stack).

## Options

1. **The labels and the numeric locals live on the frame's `stack`, shared by every frame on it, as its operands already do. The frame owner gives a frame's share back when the frame ends.** *For:* no per-call allocation once the run's first descent has grown the stores; no synchronisation, since a stack is one goroutine's; re-entrancy is the value stack's, which already survives every case above. *Costs:* a control instruction reads the label stack through the stack pointer instead of a local; and the give-back must happen on every ending, so it has to sit at the one place every frame ends.
2. **Size the label slice from the function's maximum block depth, computed at decode as part of ADR 0002's internal form.** *For:* a body's appends never regrow. *Costs:* still **one allocation per call**: a `make` of non-constant size escapes. It adds a field to `binary.Func`, whose one interior hole `EndsOff` already spends (ADR 0048: the field costs 8 B per function appended), and work for every decoded function whether or not it is ever entered, on the load path E1 is shrinking. ADR 0002's amendment measured a decode-time fact filed per function, the end table, at +11.82% of decode; a depth is cheaper to keep than a table, but it is the same kind of cost, paid by functions that are never entered. The decoded form being immutable is not a cost: the depth is a fact of the body. What it buys over option 1, appends that never grow, option 1 buys after a run's first descent.
3. **Pool the slices** (`sync.Pool`). *Costs:* a synchronised get and put per call, which a per-goroutine stack does not need; a put on every ending, which is either a `defer` in `runFrame` (too many returns to be open-coded, ADR 0067's 25–29 ns cliff) or the same frame-owner give-back option 1 has anyway; and a pool is emptied at each GC, so a steady state still allocates.
4. **A store on `thread`.** Ruled out above: `in.host` is shared by concurrent `Invoke`s, so it is a data race or a lock per call.
5. **Keep `ctrl` a local of `runFrame`, backed by the stack's store and published around each call.** *Costs:* a callee's append that regrows the store leaves the caller's local pointing at the old array, so every call site must re-derive it, and a missed one is a wrong branch target with no error. Ruled out on the shape: a stale view of a shared store is the class this ADR's reentrancy witness exists to see, and option 1 has no view to go stale.

## Choice

**Option 1.**

### The labels

- `stack.ctrl` is the label stack of every frame on the stack, in call order. A frame's own labels are `st.ctrl[base.ctrl:]`, and **`base.ctrl` joins `frameBase`**, captured at `runFrame`'s entry beside the two value-stack heights, for `frameBase`'s own reason: the entry height already *is* the base, so nothing is passed and nothing can be passed wrongly. Label depth `len(ctrl)` becomes `len(st.ctrl) - base.ctrl`, and a branch's truncation to level `l` becomes `st.ctrl[:base.ctrl+l]`. `branch`, `raiseOrCatch` and `catchThrown` are unchanged: they are handed the frame's own labels.
- **The frame owner gives them back.** `enterFrame` reads `len(st.ctrl)` before it runs a frame and truncates back to it after **every** `runFrame` return, whatever the return carries: endings 1–4. That is the one place every frame ends, since `runFrame` has no other caller, so a trap, an exception and a tail call need no line of their own. A tail call's callee therefore enters at the dying frame's height, and a tail chain of any length holds one frame's labels.
- **A control instruction pays one indirection; no other instruction changes.** Straight-line instructions do not touch the labels.

### The numeric locals

- `stack.locals` is a region of `uint64` words shared by every frame on the stack. `invoke`, which builds every non-tail callee's frame, takes the callee's window `[mark, mark+total)` from the region's top, clears it (the zero default `make` gave), pops the arguments into it, and **truncates the region back to `mark` when `enterFrame` returns**, whatever it returned.
- **The window is a three-index slice**, so it cannot reach the next frame's words, and **growing the region allocates a new array without copying.** Every live frame holds its own window, into whichever array was current when it was entered, and live windows occupy disjoint positions in every array because they are taken in stack order. So the new array's lower part is never read, and an old array lives exactly as long as a window into it.
- **The `frame` struct is a local of `invoke`**, on the Go stack, since neither `enterFrame` nor `runFrame` leaks the pointer.
- **A reference or v128 local still allocates its side arrays per call** (`refs`/`isRef`, `numHi`/`isV128`), exactly when the function declares one, as today. A `ref` holds Go pointers, so a shared region of them would keep dead references alive until overwritten, and R1's profile names neither. Named, not changed.
- **The census reads `Func.Locals`'s run-length groups directly** instead of through `EachLocal`'s closure, so the frames still built on the heap (below) lose the census's two allocations.

### The frame owner's sentinel check

- **`enterFrame` looks for the tail-call sentinel only on a non-nil return.** `var t *tailCall` and its `errors.As` move after an `err == nil` test, so the heap allocation escape analysis gives `t` is made only on a trap, an exception or a tail call, each of which already allocates. A type assertion would not allocate either, and is rejected: `errorlint` refuses a type assertion on an error, and it is right to, since the assertion would stop matching the day a path wrapped the sentinel. It is in this record because it is the ninth allocation of the same call, at the same frame entry.

### What still builds a heap frame

- **The boundary frame** in `invokeIndex`: one per `Invoke`, built before its stack exists. Per-`Invoke` costs (the stack itself, its operand array, the result slice) are not this ADR's subject.
- **A tail call's callee frame** (`tailFrom`'s `buildFrame`): it is built while the dying frame's window is still the region's top, so it cannot take the dying frame's place without moving it, and the sentinel already allocates. Go's compiler emits no tail calls.

### How each case is held

| case | how |
|---|---|
| END, return, branch to the body | `enterFrame` truncates the labels; `invoke` releases the window |
| trap or error | the same two lines, which do not read the error |
| uncaught exception | the callee's labels are gone before the caller's `raiseOrCatch` scans `st.ctrl[base.ctrl:]`, so ADR 0022's *each `runFrame` owns exactly the labels lexically inside its own body* holds |
| tail call | `enterFrame` truncates before it re-enters, so ADR 0026's *the dying frame's `ctrl` is gone by the time the callee can throw* holds, and `try_table.wast`'s `return-call-in-try-catch` with it |
| panic (`Close`'s terminal safepoint, an embedder's panic) | the give-back is skipped, and the stack is never run again: every `recover` ends its run |
| `Stop`, a blocking host call, canon `Blocking`, a component-model suspension | the frame is parked, not ended: its labels and window are untouched while its goroutine waits |
| nested call | the callee's labels and window sit above the caller's, and are given back before the caller resumes |
| `CanonCaller.Realloc` (host → guest on the caller's stack) | the same: the realloc's frames push above the adapter's caller and are given back on their return, a trap included, so an adapter that survives a realloc's trap returns to intact labels |
| `Instance.Invoke` from a host function, a callback re-entry | a new stack, with stores of its own |
| threads, agents, cm-threads Threads | each runs on its own stack (`runEntry`, `invokeIndex`); nothing is shared |

**The premise the panic row rests on is stated so it can be checked:** no `recover` on a non-test path resumes guest code on the stack it unwound. A future one that did, or a pool that reused stacks, must restore both heights first (to zero, for a reused stack).

### Why this direction

**Contract §0's partisanship, on §1's workload.** A Go guest's request is many short calls into functions whose entry is a nest of blocks, so the per-call allocation is paid in exactly the code shape Go's compiler emits, and R1 measured it as the largest host-side cost of a warm Go request. Option 2 serves no Go-shaped need option 1 does not, and charges the cost to load, the other half of the same workload.

**And it is the shape v2 wants.** Labels and locals are per-continuation state: they belong to the frames of one stack. ADR 0050's objection to keeping per-thread state on `stack` was that §7's continuations make `stack` per continuation. For a frame's own storage that is the right owner.

## What this does not reverse

**ADR 0022** chose propagation as a Go error checked at every frame boundary, *"matched against the local `ctrl` at each level"*. The match is still against the frame's own labels at each level; what changes is where they are stored. **ADR 0026** chose the sentinel and the frame owner's trampoline, and its discarded-handlers paragraph says the dying frame's `ctrl` is gone before the callee can throw. It still is, by the owner's truncation rather than by a local going out of scope. By the [amendment law](../laws/decisions-and-thesis.md#an-amendment-that-changes-what-a-stamped-decision-commits-to-carries-its-own-dated-stamp)'s two-part test, an actor acting on either decision now writes a label through `st.ctrl` rather than a local, and that is a mechanism, not a commitment a principal made, so neither needs a stamp. Each gets a dated postscript pointing here in the implementation commit, so its prose does not tell the next reader that `ctrl` is a local.

**ADR 0026's cost paragraph was false as built, and the nil test makes it true.** It priced the sentinel check as *"one failed type assertion … on the error return only, never on an ordinary instruction"*. `errors.As` with `&t` declared before any test allocated on every frame entry. That is a falsified cost claim, which the amendment law classes as needing no stamp, and 0026's postscript records it.

## Consequences

- **A warm call allocates nothing for its labels, its numeric locals or its frame**, after the run's first descent to its deepest frame. A run's stores grow by doubling and live as long as the stack.
- **The stores' high-water mark is held for the stack's life.** A run whose deepest descent was deep keeps that region until its `Invoke` or agent ends. Stale labels above the top hold their `catches` slices, which point into the module, alive for as long as the stack.
- **No gate.** This is a representation change inside the core, not a proposal, so contract §9's gates do not apply (ADR 0002's Option C: *"§9 gates are for proposals, not for a fork of the core"*). The board, every gate lane and the interp, component, root and cmd suites, plain and `-race`, with `gate:cm-threads` off and on, are its acceptance.
- **Three witnesses, each with its neuter run:** an allocation witness (`testing.AllocsPerRun` on the guest above: the allocations of an `Invoke` must not grow with its call count), a reentrancy witness (host → guest → host → guest through `CanonCaller.Realloc`, with a trapping realloc survived at every depth, and every frame's labels read back by its branches), and a tail-chain witness (a long chain leaves one frame's labels' capacity, which no vector can see).

## Forecast, written before the numbers exist

The measured A/B is taken on janus outside this slice, on R1's rows in pueue's `measured` group. This slice's own benchmark is local and unmeasured, and decides nothing here. Registered here:

1. **`ServeHelloRequest/fixture=p3svc`'s B/op falls by at least 80%** against main, and its allocs/op falls. R1 attributed 92% of its bytes to the append and up to 16% more to `newFrame`, so less than 80% would mean an allocation R1's profile did not name, and the report says which.
2. **Its sec/op falls**, by benchstat at p < 0.05: the growth and the GC it fed were about a third of its samples.
3. **No Serve row's sec/op rises by more than 2%** at p < 0.05. The guest-heavy rows (`BigBody`, `proxy`) run the most control instructions, and they are where the indirection would show.

A forecast beaten by more than its margin is still a finding about the attribution, and is said so.

## Rollback

Revert the implementation commit: `runFrame`'s `ctrl` returns to a local, `invoke` to `buildFrame`, and `enterFrame`'s `errors.As` ahead of its nil test. Nothing outside `internal/interp` reads either store.
