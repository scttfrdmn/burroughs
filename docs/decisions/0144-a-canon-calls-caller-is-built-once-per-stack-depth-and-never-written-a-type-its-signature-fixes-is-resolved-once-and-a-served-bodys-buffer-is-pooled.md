# 0144 — A canon call's caller is built once per stack depth and never written, a type its signature fixes is resolved once, and a served body's buffer is pooled

Date: 2026-11-29 · Status: **accepted**, 2026-11-29, in the slice. Everything here is an engine mechanism inside `internal/interp` and `internal/component`: no contract text changes, no public surface is added (`interp.CanonOptions` gains a field, and `internal/` is no embedder's dependency), and no stamped ADR is reversed (the last is argued under *What this does not reverse*), so by the #647 review (*"Report decisions taken, not rulings requested. Escalate only for: contract (§) text, public API surface, reversing a stamped ADR"*) it is decided here and reported as a decision taken. The record is the actor's, so commits resting on it are `Ratio-Class: carried`. Filed against [#1426](https://github.com/scttfrdmn/burroughs/issues/1426), E2b of the v0.17.0 plan ([#1422](https://github.com/scttfrdmn/burroughs/issues/1422)), scoped by R1's ranking on [#1423](https://github.com/scttfrdmn/burroughs/issues/1423).

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

R1 put canon crossings at **19.3% of the Rust guest's hello request** (`BenchmarkServeHelloRequest/fixture=p3serve`) on janus and about 30% of its bytes, and at most 2% of a Go guest's. It named four sources: a `CanonCaller` and its `Caller` built for every host call, canon types rebuilt on every call, the `hostArgs`/`pushHostResults` slices, and `copyBody`'s 64 KiB buffer per response.

### What a request allocates on main, measured

Two probes, both darwin/arm64, go1.26.11, unmeasured, and neither committed:

- **A count of canon calls**, by a scratch hook in `callAdapter` over 20 warm requests. p3serve's hello makes **about 739 canon calls a request**: 439 `context.set`, 280 `context.get` and 20 lowered imports. They run on 4 stacks, one of which makes 469 of them, at call depths from 1 to 20. p3svc's root makes 52, almost all lowered imports.
- **An allocation profile**, `MemProfileRate` 1, diffed across exactly 100 warm requests after 60 of warm-up, so a figure divided by 100 is per request:

| site | p3serve hello, objects | p3serve hello, bytes | p3svc root, bytes |
|---|---|---|---|
| `newCanonCaller`, the `CanonCaller` and its `Caller` | 1478 | 69.3 kB | 4.9 kB |
| `copyBody`'s buffer | 1 | 64.0 kB | 62.5 kB |
| `canon.despecialize` | 534 | 25.0 kB | 26.0 kB |
| `hostArgs` | 456 | 22.2 kB | — |
| `canonTypeWalk` | 138 | 17.9 kB | 17.5 kB |
| `httpErrorCodeType` | 96 | 16.7 kB | 16.3 kB |
| `pushHostResults`'s `refs` | 286 | 13.4 kB | — |
| `context.get`'s result slice | 280 | 13.1 kB | — |

The benchmark reads 3808 allocs/op and about 372 kB/op for p3serve hello on the same machine, client and server together. So these sites are about four objects in five, and about three bytes in five, of a Rust hello request. *(Corrected in the implementation commit: the table sums to 3269 objects and 241.6 kB, which is about six in seven and two in three.)*

**Why each is per call:**

- **The caller.** `callAdapter` builds `&CanonCaller{Caller: &Caller{…}}` (`newCanonCaller`), two objects, and hands it to `h.canon`, a function value, so escape analysis sends both to the heap. Its fields are the thread's context and id, the binding's memory (`h.mem`, or else the declaring instance's memory 0) and realloc, the thread, the stack and the call depth.
- **The arguments.** `hostArgs` makes `[]Value` of the parameter count and hands it to the same function value.
- **The results.** `pushHostResults` makes `refs := make([]ref, len(want))` whether or not any result is a reference, and a canon adapter's results never are.
- **The types.** `httpErrorCodeType` builds error-code's 39 cases, records and options on every call, and `trailersPayloadType` and `transmitPayloadType` build on it. `elemOfCanon` computes a size and an alignment for each, and the codec despecializes every option and enum at each layout rule (`canon.despecialize`, as the model does), which allocates a variant each time. The profile's traces put 89% of the despecialize objects in `elemOfCanon`, called from `liftGuestBody` and `mintTransmitLocked` in `response.new`, and in `liftTrailersValue`. `canonTypeWalk` is three per-call conversions of a signature the walk resolved at bind: `canonSigUnmodeled(fn.sig)` and `canonTypeOf(*sig.Result)` (`liftFlatResult`) on every export call, and `canonTypeOf(*resultT)` on every `task.return` (`liftTaskReturnValue`).
- **The buffer.** `copyBody` makes `[]byte` of `httpBodyBufCap` for every response it copies.

### What may own a cached thing, and what must not

Six candidates, and what each may hold follows from what shares it:

- **The loaded form** (ADR 0141): shared by every instance a component makes, and written by nothing after load. Nothing here goes on it.
- **`hostFunc`, a `compFunc`, and a bound `CanonFunc`'s closure**: per instance, built by that instance's walk, and shared by every concurrent caller of the import or export. A `compFunc` once held a per-call result and two callers read each other's (#869, `compFunc`'s comment). So they may hold only values that are never written after they are first made.
- **`thread`**: shared by concurrent callers, since `in.host` is the thread of every concurrent `Invoke` (ADR 0143's survey, and `stack.ctxSlots`'s comment).
- **`stack`**: one per `Invoke`, per spawned agent and per component-model Thread, and never shared by two goroutines (ADR 0143). It is where per-call state that is written goes.
- **The package**: a value that is a function of the package's own constants alone. The HTTP host's WIT types are such values: every input is a constructor or a package-level host resource type (`httpFieldsResource`), whose RT `newHostResource` takes at init.
- **A `sync.Pool`**: per process, synchronised, and emptied at each GC (ADR 0143's option 3).

### What a call's state outlives the call through, which decides what may be reused

**A `CanonCaller` outlives its call, by design.** Seven files store one for a completion that comes later, often on another agent or a host goroutine: a future's read and write ends (`async_future.go`), a stream's ends (`async_stream.go`), a host stream copy (`host.go`, `hostfs.go`, `hostsock.go`, `hosthttpsend.go`), and a served response (`httpResponse.caller`, `hosthttpmsg.go`). They read and write guest memory through it later (`hostproducer.go`, `async_stream.go`'s copies, `hostserve.go`'s body setup). `Caller`'s own comment permits it: *"A `Caller` outliving its call is memory-safe."* So a caller that is reused by writing into it would hand a stored one the next call's stack, depth, memory and realloc, with no error. **Nothing compares two callers by identity**: the only comparisons in either package are against nil.

**A `CanonFunc`'s argument slice can outlive the call too, and that is not enumerated.** An async lower hands `onStart`'s parameters, a sub-slice of its arguments, to a goroutine: `liftAsAsyncImpl` runs `callee.runLiftTask(task, params, nil)` on one. The component package has 221 mentions of `*interp.CanonCaller` in 34 files, and no list of which impls keep their arguments.

### Every way guest code re-enters a stack that has a canon call in flight

- **`CanonCaller.Realloc`**: the one path by which host code re-enters the guest on the caller's stack (contract §5 H-2's carve-out). The realloc's frame is entered at the adapter's depth, so any canon call it makes is at a deeper one, and host → guest → host → guest nests on one stack. A realloc that traps returns its error to an adapter that may survive it.
- **Not on the same stack**: an `Invoke` from host code, a callback re-entry, a component-model Thread, a spawned agent, and a free agent of a shared-memory instance (ADR 0130) each run on a stack of their own.

## Options

### The caller

1. **One caller per stack and depth, built when a call's inputs differ from the last one built there, and never written.** A call at depth d on a stack reuses the caller that depth last built if its context, thread id, thread, memory and realloc are this call's, and otherwise builds one and puts it in the slot, leaving the old one to whoever holds it. *For:* a warm call at a depth allocates nothing; a stored caller is never written, so it keeps exactly the fields a fresh one would have had; a stack is one goroutine's, so the slots need no synchronisation; and a realloc's calls are at deeper depths, and a caller is not written in any case. *Costs:* a comparison of five fields on every call; a miss allocates; a depth whose calls alternate between two bindings misses on each change.
2. **One caller per stack and depth, rewritten in place.** Never misses. Ruled out by retention: every store above would have to copy, and one that did not would complete into the next call's stack.
3. **Pass the caller by value** (change `CanonFunc`'s signature). Safe by construction, since every call gets its own copy. Ruled out on cost: the 221 mentions in 34 files, and `TestEveryCanonFunctionsWaitIsInsideABlockingExcursion`'s parse of a `*interp.CanonCaller` parameter. A stored caller would still be moved to the heap where it is stored.
4. **A `sync.Pool`.** Retention makes it option 2 with synchronisation added.
5. **One object instead of two**: `CanonCaller` embeds `Caller` by value rather than by pointer. Independent of the others, and it halves a miss.

### The arguments

1. **Lend every adapter its arguments from a region on its stack,** taken at the call and given back when it returns, as ADR 0143 takes a frame's locals. Ruled out by retention: a lent window reused under a slice an impl kept is a wrong argument with no error, and the impls that keep one are not enumerated.
2. **Lend them only to a binding that declares its impl keeps no part of its arguments** (`CanonOptions.ScopedArgs`), and allocate for every other binding as today. `context.get` and `context.set` declare it, and their impls read one word. They are 719 of the 739 canon calls a Rust hello request makes. *For:* safe by default, since an impl that says nothing keeps its own slice. *Costs:* a wrong declaration is option 1's defect, confined to the bindings that make one; the 20 lowered imports a request makes keep allocating.
3. **Keep allocating.**

### The results

- **`refs` is made only when a result is a reference.** It carries a converted reference from the check loop to the push loop, and nothing else needs it.
- **`context.get`'s own result slice (280 objects a request) is the impl's.** Removing it needs a results-lending method on `CanonCaller`, which is another surface to argue. Named, not taken.

### The types

1. **A type a host's WIT fixes is built once a process**, through `sync.OnceValue`: error-code, header-error, request-options-error, method, scheme, the trailers and transmission payload types, the two payloads' element descriptors (as `byteElem` and `u32Elem` already are), and the trailers value's layout. *Safe because a `canon.Type` is never written after it is built*: a search of `internal/component` and its codec finds no write into a type's `Cases`, `Fields` or `Labels`, no write through its `Elem`, and no `append` to any of them. And an `elemType` is written only by the function that makes it.
2. **A type an export's signature fixes is resolved once per instance, on the export's first call**, under a `sync.Once` on its `compFunc`: whether the codec can carry the signature, and the result's codec type with its error. On first call and not at bind, because tests build a `compFunc` by literal, and a field a constructor can skip should be derived where it is read.
3. **`task.return`'s result type is resolved at bind**, by `taskReturn`, once per instance per built-in. Its error is kept and returned at each call as the trap it is today.
4. **`despecialize` itself is unchanged.** Its allocation for an option or enum is the codec's, made at each layout rule where the model calls it. Removing it means an option or enum type carries its despecialized cases from construction, which changes the representation of `canon.Type`. After 1–3, what reaches it on a hello request is the lift of `task.return`'s variant result (`liftFlatValue`). Named.

### The buffer

1. **A `sync.Pool` of 64 KiB arrays.** `copyBody` reads into the buffer through `httpReqBody.Read`, which copies, and writes from it through `ResponseWriter.Write`, which by `io.Writer`'s contract keeps nothing, so the buffer is free when `copyBody` returns. A GC between requests empties the pool, and that request allocates as today.
2. **A buffer per pool instance.** Ruled out: a body can still be copied after its task has exited (ADR 0137's `taskGone`), while the instance serves its next request.
3. **A smaller buffer.** It changes how often a body is flushed, which the p3serve rows read. Ruled out.

## Choice

**The caller: options 1 and 5.** **The arguments: option 2.** **The results: `refs` only for a reference.** **The types: options 1, 2 and 3.** **The buffer: option 1.**

### The caller

- `stack.canonCallers` holds, for each call depth, the last caller a canon call at that depth built. `callAdapter` asks the stack for one with the call's inputs (`stack.canonCaller`). A slot whose caller has those inputs answers it, and any other slot is filled with a new one.
- **The match is over every input the constructor takes but the two the slot already fixes.** The stack and the depth are the slot. The context, the thread id, the thread, the memory and the realloc are compared. A call whose memory comes with an error (`memErr`) builds a fresh caller and keeps no slot, as today, because the comparison would read an error value.
- **A caller is never written after `newCanonCaller` returns it.** That is what makes a stored one safe, and it holds by construction, since no method of `CanonCaller` or `Caller` writes a field. It must stay so: the field list is the memo's key.

### The arguments

- `CanonOptions.ScopedArgs` reaches `hostFunc.scopedArgs`. `callAdapter` takes a scoped binding's arguments from `stack.argRegion` (named `stack.hostArgs` here until the implementation commit, which is a function's name), a region of `Value`s, as a three-index window at its top, and gives the window back when the call returns, whatever it returns. A realloc's calls take windows above it. Growing the region makes a new array and copies nothing into it, for `takeLocals`'s reason: a live window is in whichever array was current when it was taken.
- **`callHost`, the embedder's path, is unchanged:** an embedder's `HostFunc` keeps a fresh `[]Value`, which ADR 0069 chose.

### Where each is, and why it is safe under E1 and under threads

| what | where | shared by | why safe |
|---|---|---|---|
| a canon caller | the stack, one per depth | one goroutine | never written; a stored one keeps its own fields |
| a scoped binding's arguments | the stack's region | one goroutine | given back at the call's end; only impls that keep nothing declare it |
| a host WIT type, its element descriptor, the trailers layout | the package, `sync.OnceValue` | every instance and agent | never written after it is built; inputs are package constants |
| an export's signature facts | its `compFunc`, `sync.Once` | that instance's callers | written once, under the `Once`, before any reader |
| `task.return`'s result type | the bound closure | that instance's callers | written at bind, before the instance is published |
| `copyBody`'s buffer | a `sync.Pool` | one request at a time | taken and given back by one `copyBody`; nothing keeps it |

Nothing goes on the loaded form, so ADR 0141's *"nothing writes after load"* holds.

### Why this direction

**Contract §0's partisanship is for Go guests, and this row is for a Rust one.** R1 measured the canon crossings at at most 2% of a Go request, so the row's subject is the wit-bindgen guest. It is taken because R1 ranked it, and because its two largest pieces are a Go request's too: `copyBody`'s 64 KiB is about a tenth of a Go hello's bytes, and so are the HTTP types. And a Go guest that uses component-model async uses `context.get` and `context.set` as a Rust one does.

## What this does not reverse

- **ADR 0069** chose a `HostFunc` that is handed a `Caller` and a fresh `[]Value`, and costed the slice: *"one `[]Value` allocation per call … buys an aliasing story closed at the boundary"*. `callHost` is unchanged. `ScopedArgs` is an option of `CanonLowerExtern`, which ADR 0084 made distinct from `HostExtern` so that the engine's own ABI machinery could be handled differently from an embedder's function, and no embedder sets it.
- **`Caller`'s comment** says *"A `Caller` outliving its call is memory-safe"*. A `CanonCaller` that outlives its call is still memory-safe, and keeps the fields it was made with, because nothing writes it.
- **ADR 0084**'s `CanonCaller` is *"everything a `Caller` is … plus the ability to invoke the lower's `realloc`"*. Embedding the `Caller` by value changes where it is stored, and nothing the type offers.
- **ADR 0137**'s body copy is unchanged: the same buffer size, so the same reads, writes and flushes.

By the [amendment law](../laws/decisions-and-thesis.md#an-amendment-that-changes-what-a-stamped-decision-commits-to-carries-its-own-dated-stamp)'s two-part test, none of these needs a stamp. Nothing a principal committed to changes.

## Consequences

- **A warm canon call allocates no caller**, once its stack has called at that depth with the same binding.
- **A scoped binding's warm call allocates no arguments**, and no adapter's call allocates `refs`.
- **A warm request builds no HTTP type, and no export signature's type, after the first.**
- **A served response allocates no body buffer** while the pool holds one.
- **A stack keeps the last caller at each depth it has called at** until the stack ends, and with it the memory and realloc externs that caller names. A stored caller keeps its stack alive, as it does today.
- **No gate.** This is an engine mechanism, not a proposal, so contract §9's gates do not apply. The board, every gate lane, and the interp, component, root and cmd suites, plain and `-race`, with `gate:cm-threads` on and off, are its acceptance.
- **Four witnesses, each with its neuter run and recorded at its site:**
  - an allocation witness: a guest's `Invoke` that makes 1000 calls to a scoped adapter allocates no more than one that makes 10, by `testing.AllocsPerRun`; and the host types, descriptors, layout and signature facts a request reads allocate nothing after their first read;
  - a reentrancy witness: an adapter that re-enters the guest through `Realloc`, nested several deep on one stack with a trapping realloc survived at each depth, finds its caller and its arguments as they were;
  - a concurrency witness: under `-race`, concurrent `Invoke`s on one instance each make many canon calls on their own stack, and each reads back only its own context and arguments;
  - a bind-time witness: `task.return` lifts by the type it was bound with.
- **`gate:cm-shared-memory`'s free agents** are read by `TestC3MultiMRunsOnAtLeastFourAgents` under `-race`, where four or more agents make canon calls on one instance at once.

## Forecast, written before the numbers exist

The measured A/B is taken on janus outside this slice, on R1's rows in pueue's `measured` group. This slice's own benchmark is local and unmeasured, and decides nothing here. Registered here:

1. **`ServeHelloRequest/fixture=p3serve`'s allocs/op falls by at least 60%, and its B/op by at least 40%.** The sites above are about 3100 of its 3808 objects and about 225 kB of its 372 kB. What this leaves of them is the caller's misses (a depth's first call on a stack, and a change of binding at a depth), the 20 lowered imports' arguments, `context.get`'s result and the `task.return` lift.
2. **Its sec/op falls**, by benchstat at p < 0.05.
3. **`ServeHelloRequest/fixture=p3svc`'s B/op falls by at least 15%.** The body buffer and the HTTP types are about 127 kB of its bytes.
4. **No Serve row's sec/op rises by more than 2%** at p < 0.05. Every canon call pays the caller comparison, and the BigBody rows make the most calls.

A forecast beaten by more than its margin is still a finding about the attribution, and is said so.

## As built

*Written in the implementation commit, after the forecast above was committed alone. The forecast is not touched.*

### The witnesses

*Consequences* names four. The slice built eight, because the caller's safety rests on three separate claims and each needs a witness that fails on its own neuter:

| witness | package | fails under |
|---|---|---|
| `TestAWarmCanonCallAllocatesNoCallerOrArguments` | interp | a caller built per call; a scoped binding's slice made; `refs` made before the loop (each 1.00 allocations a call) |
| `TestAStoredCanonCallerKeepsItsFields` | interp | a new caller written into the slot's old one |
| `TestACanonCallersKeyIsEveryInputItsConstructorTakes` | interp | the key reduced to the memory; a field added to `CanonCaller` or `Caller` |
| `TestAReentryThroughReallocKeepsTheAdaptersCallerAndArguments` | interp | windows lent from the bottom of the region; one caller per stack written in place |
| `TestConcurrentCanonCallsOnOneInstanceShareNothing`, `-race` | interp | the slots shared by every stack (races, and agents reading each other's context) |
| `TestAWarmHostCallBuildsNoCanonType` | component | error-code built per read (17 allocations); the whole host set per read (524); a `compFunc`'s facts per read (3) |
| `TestTaskReturnLiftsByTheTypeItWasBoundWith` | component | the result type resolved in the closure |
| `TestAServedBodysBufferIsNotMadePerResponse` | component | the buffer made per response (67859 bytes a response) |

The component's choice of `context.get` and `context.set` as scoped is read on the benchmark: with both unscoped, `BenchmarkServeHelloRequest/fixture=p3serve` reads 1367 allocs/op where this build reads 932. Every neuter is recorded at its site, darwin/arm64, 2026-11-30.

### The forecast's basis, read again

Forecast 1's basis reads the table as *"about 3100 of its 3808 objects and about 225 kB of its 372 kB"*. The table sums to 3269 objects and 241.6 kB. So the basis understated what the sites hold, and the forecast's margins were set against the smaller figure. The forecast stands as registered.

### Local, unmeasured

The same allocation profile as the context's, diffed across 100 warm p3serve hello requests on this build: `newCanonCaller` reads 58 objects a request, from about 739 calls, and the slots' own growth 21. The 58 are a depth's first call on each of a request's four stacks and a change of binding at a depth. So a slot holds one caller, and a second per slot was not needed. `context.get`'s result slice (280) and the `task.return` variant lift's flattening and despecializing (about 135) are now the largest canon costs left. The benchmark's allocs/op and B/op are in the CHANGELOG entry; this machine's sec/op is not a result.

### Found, and not changed here

- **`resolveCallIndirect` formats an error context on every `call_indirect`**: `funcRefTarget(r, fmt.Sprintf("table slot %d", i))`. It is about 47 objects a p3serve hello request and about 166 a p3svc one, by the same profile. It is the interpreter's call path, not a canon one, and E5 is working the dispatch loop beside it.
- **`return_call` to a canon adapter calls `callHost`**, whose `h.fn` is nil for an adapter (`exec.go`'s `opReturnCall` host arm; `return_call_indirect` and `return_call_ref` refuse a host callee by name). Nothing in the suites this slice ran reaches it, and it is in E5's file.
- **ADR 0143's per-`Invoke` label array** (`roomForLabels`) is now the largest allocation of a p3serve hello request, at about 64 kB of its 146 kB, and about 185 kB of a p3svc one. It is E2a's named per-`Invoke` cost, and not this row's.

## Rollback

Revert the implementation commits: `newCanonCaller` is called on every canon call again, `hostArgs` makes every adapter's arguments, `refs` is made for every result list, the host types are built at each call, and `copyBody` makes its buffer. `ScopedArgs` is read only by `callAdapter` and set only by the walk's binding of `context.get` and `context.set`, so the field and both setters revert together.
