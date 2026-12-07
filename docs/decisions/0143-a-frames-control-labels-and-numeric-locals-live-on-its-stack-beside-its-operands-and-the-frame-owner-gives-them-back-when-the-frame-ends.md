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

*Two mechanisms below were replaced after the first measured A/B broke forecast 3: the labels are a local view into a label array at a top the caller sets, and the frame struct comes from a per-stack pool. The text below is the first build's and is left as written; [The build, as measured](#the-build-as-measured) says what changed and why.*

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

## The build, as measured

### The first A/B: forecast 3 broken by one row

janus.local, pueue `measured` group, task 283, 0 tasks running at submit, 10 rounds at `-benchtime 3s` with a null arm; base 02ac9e35, head a6c3624f, the first build. The null arm read `~` on every time row, so what moved is the change's.

| row | base | head | |
|---|---|---|---|
| ServeHelloRequest p3svc, sec/op | 10.140 ms | 8.722 ms | −13.99%, p=0.000 |
| ServeHelloRequest p3svc, B/op | 7282.1 Ki | 384.3 Ki | −94.72%, p=0.000 |
| ServeHelloRequest p3svc, allocs/op | 17.070 k | 1.897 k | −88.89%, p=0.000 |
| ServeHelloRequest p3serve, sec/op | 1078.8 µs | 921.0 µs | −14.62%, p=0.000 |
| ServeBigBody p3svc, sec/op | 769.5 ms | 777.9 ms | +1.09%, p=0.035 |
| **ServeBigBody p3serve, sec/op** | **969.5 ms** | **1031.4 ms** | **+6.39%, p=0.000** |
| ServeBigBody p3serve, B/s | 4.129 Mi | 3.881 Mi | −6.00%, p=0.000 |

**Forecasts 1 and 2 held. Forecast 3 is broken by ServeBigBody p3serve**, the Rust row whose time is the guest's own code. The forecast stands as registered: amending it is a decision recorded by the coordinator with the measured cost named, not by this record.

### What costs the guest's loop, and what was found by measuring rather than reading

- **The row's hot code is one loop.** p3serve's `/big` builds each 64 KiB chunk with `pattern` (`lib.rs`), `b'a' + i % 26` a byte, so the time is a tight loop inside a called frame: `local.get`s, a store, a `br_if` back-edge and the loop's label pushed again on every turn.
- **On amd64 the first build put work in that loop.** Its label push and its branch reload `st` from its spill slot and load and store the label array's header through it (`st.ctrl = append(st.ctrl, l)`, `st.frameLabels(base)`, `st.cutLabels`). Main's do the same on `ctrl`'s own spill slots. That is in `go build -gcflags=-S` output for `GOOS=linux GOARCH=amd64`, compared arm by arm.
- **darwin/arm64 does not reproduce it, so it could not be profiled here.** On a local replica of the loop (a store8 of `97 + i % 26` in 64 KiB chunks inside a called frame), interleaved ten rounds and read with benchstat, the first build read **−1.13%** against main (p=0.007). No lab host was used.
- **A first darwin CPU profile pointed at the frame struct, and it did not survive.** It put `getLocal` at 0.95 s against main's 0.58 s, on the loads through the frame pointer, which now pointed into `invoke`'s Go stack. Under a controlled A/B on the replica, a frame on `invoke`'s stack and a frame from a heap pool read the same. A second set of serve profiles on the same machine put main's `getLocal` highest of the three builds profiled, and the machine's load average was 5 to 15 throughout, from Spotlight indexing. So no figure from those profiles is used here.

### What changed

- **The labels are a local again.** `runFrame`'s `ctrl` is a local slice that starts empty in the stack's label array at `st.ctrlTop`. Each call arm that can run guest code sets `st.ctrlTop` to the frame's top first, which is one store. `enterFrame` puts the top back after every `runFrame` return, and gives a frame entered with fewer than 16 labels of room above its top a new, larger array. **Nothing is copied and nothing is read back**: a frame's labels are only ever read through its own view, so a view that fills moves to an array of its own by `append`'s growth. It is the locals region's design with a top for a length.
- **On amd64, this build's label push, its `br_if` arm and the dispatch head are main's code**, instruction for instruction apart from spill offsets and jump targets. `runFrame`'s frame is 0x950 bytes against main's 0x948 and the first build's 0x8d8.
- **The frame struct comes from a per-stack pool on the heap** (`takeFrame`), one per call depth, instead of `invoke`'s Go stack. The reason is an expectation, not a measurement: `invoke`'s amd64 frame is 0x108 with the pool, 0x170 in the first build and 0xd0 on main, so each wasm call moves the frames above it by less, and #1036 found janus's hot loop priced by where its frames land.
- **Two forms between were measured and rejected** on the replica (darwin/arm64, unmeasured, against main, pattern and loop-in-callee rows):
  - a view kept on the array by a capacity test on every push: +6.0% to +6.9% and +7.9% to +8.5%, two runs;
  - a copy back and a re-take around every call: +3.65% and +4.55%, one run.
- **This form reads +2.6% to +3.3% on the pattern row and +3.4% to +4.6% on loop-in-callee, across six interleaved runs.** Removing every call arm's store, as a probe and not a candidate, left loop-in-callee at +4.22%, so on arm64 the residual is the local view itself. The darwin loop head spills the view's header where main zeroes registers. The amd64 code does not have that difference, and this record does not claim more about arm64 than the replica's figure.
- **The witnesses changed with the design.**
  - A fourth row, `TestACallerAndItsCalleeInOneLabelArrayKeepTheirOwnLabels`, was added because, in this design, capturing every frame's base as zero passes the board and the three earlier rows. A callee overwrites its caller only when both views are in one array.
  - The tail-chain row compares its label array with a one-call chain's.
  - A row written for the copy-back form was dropped: no neuter of this design fails it.

### Local, unmeasured, before and after

darwin/arm64, three runs of each arm alternated, `-benchtime 3s`, medians, no p-value worth quoting at n=3, on a machine whose load average was 4 to 7:

| row | main | this build |
|---|---|---|
| ServeHelloRequest p3svc, sec/op | 5.881 ms | 4.991 ms (−15.1%) |
| ServeHelloRequest p3svc, B/op | 7365.3 Ki | 526.5 Ki (−92.9%) |
| ServeHelloRequest p3svc, allocs/op | 17.22 k | 1.953 k |
| ServeBigBody p3serve, sec/op | 547.8 ms | 562.2 ms (+2.6%) |
| ServeBigBody p3serve, B/op | 13.20 Mi | 10.59 Mi |

**BigBody p3serve's +2.6% here is the replica's arm64 residual**, and it is past forecast 3's margin on this machine. On amd64 this build's hot arms are main's code, so janus can read it differently, and the next measured A/B decides it there. An arm64 A/B (orion) is where this figure would be measured.

**Hello's bytes are above the first build's.** Locally the first build read 384.3 Ki/op on the same row. The difference is per `Invoke`, not per call: the frame pool allocates one struct for each depth a run reaches, and the label array starts at 16 labels.

### The second A/B: the forecast holds on every row, on x86-64

janus.local, pueue `measured` group, task 284, 0 tasks running at submit, 10 rounds at `-benchtime 3s` with a null arm. The base is task 283's, 02ac9e35; the head is a901bd60, this build before its rebase onto main. The null arm read `~` on every time row.

| row | sec/op | B/op |
|---|---|---|
| ServeHelloRequest p3serve | 1077.4µ → 932.9µ, −13.42% | −43.20% |
| ServeHelloRequest p3svc | 10.135m → 8.554m, **−15.60%** | **−92.78%** |
| ServeBigBody p3svc | 771.4m → 758.3m, −1.71% | −86.93% |
| ServeBigBody p3serve | 966.9m → 934.4m, **−3.36%** | −19.57% |

Every p-value is 0.000, at n=10.

**Forecast:**
- 1, p3svc hello B/op down at least 80%: −92.78% ✓;
- 2, its sec/op down: −15.60% ✓;
- 3, no Serve row up more than 2%: every row falls ✓.

**Task 283's failed row, +6.39%, now reads −3.36%.** The forecast stands as registered and is met on x86-64. **arm64 is unmeasured:** orion does not resolve, and the local +2.6% above is a replica's reading, not a measurement. The full output is on #1426.

## Rollback

Revert the implementation commits: `runFrame`'s `ctrl` returns to a local grown from nil, `invoke` to `buildFrame`, and `enterFrame`'s `errors.As` ahead of its nil test. Nothing outside `internal/interp` reads the label array, the locals region or the frame pool.

## Postscript, 2026-12-06 — the frame owner is where a frame's record is popped, and a tail callee takes the dying frame's place

[ADR 0162](0162-a-wasm-frame-is-a-record-on-its-stack-rather-than-a-go-frame-so-a-call-a-return-and-a-tail-call-are-turns-of-one-frame-loop-and-adr-0026s-option-c-is-taken-on-the-trigger-it-named.md)'s F3 ([#1523](https://github.com/scttfrdmn/burroughs/issues/1523)) makes each wasm frame a record on its stack, run by one frame loop (`internal/interp/exec.go:runFrame`), so a wasm call no longer nests a Go call. Where the stores live, and that a warm call allocates none of them, are unchanged. What moved:

- **The frame owner is where a frame's record is popped**: `internal/interp/value.go:stack.popCall` when a frame returns, and `internal/interp/tailcall.go:stack.unwind` when an error unwinds it. Each puts the label top back to the frame's base, truncates the locals region to its mark, and gives back its frame struct, which is what `enterFrame` and `invoke` did between them. The *Every way a frame ends* list keeps its six entries, and the *How each case is held* table its rows, with that one owner in place of the two.
- **A tail call's callee takes the dying frame's place.** *What still builds a heap frame* says the callee's frame *"cannot take the dying frame's place without moving it"*, since it was built while the dying frame's window was still the region's top. That was because `invoke`, two Go frames up, owned the window's release. The tail arm now owns both the release and the take (`internal/interp/tailcall.go:stack.tailRec`): it releases the dying frame's window, takes the callee's at the same mark and re-initializes the same frame struct, so a tail call allocates what a warm call does. `buildFrame`, the heap frame and the `*tailCall` sentinel are gone, and with the sentinel the frame owner's sentinel check and its `errors.As`.
- **The boundary frame** in `invokeIndex` is still built per `Invoke`, and is still that run's root.
- **A frame's view of its labels while its callee runs is in its record**, saved at the call (`internal/interp/value.go:stack.callFrom` for `call`, `call_indirect` and `call_ref`, and `internal/interp/value.go:stack.publishCall` for a `return_call` to a host function; re-pointed 2026-12-07, when the three call arms' save moved into `callFrom` with the label top's raise), and the frame loop reads it back when the callee returns. It is the same view, held across the call by the record rather than by a Go local of a suspended `runFrame`.

What this record decided is unchanged, and the text above is left as written.
