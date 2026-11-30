# 0147 — An instruction's operand-count guard is inlined and its error is built out of line, and plain stores to an unshared memory are not taken

Date: 2026-11-30 · Status: **accepted**, 2026-11-30, in the slice. The mechanism is inside `internal/interp`: no contract text changes, no public surface is added, and no stamped ADR is reversed. The second half records a mechanism **declined** because taking it would reverse a stamped ADR (0054), which is not this slice's to do. So by the #647 review (*"Report decisions taken, not rulings requested. Escalate only for: contract (§) text, public API surface, reversing a stamped ADR"*) the first half is decided here and reported as a decision taken, and the second is reported as a mechanism not taken, with its reason. The record is the actor's, so commits resting on it are `Ratio-Class: carried`. Filed against [#1436](https://github.com/scttfrdmn/burroughs/issues/1436), E5 of the v0.17.0 plan ([#1422](https://github.com/scttfrdmn/burroughs/issues/1422)), scoped by R1's ranking on [#1423](https://github.com/scttfrdmn/burroughs/issues/1423). It follows [ADR 0145](0145-a-load-or-store-reads-its-access-facts-from-a-per-opcode-array-derived-once-from-the-memop-table-and-finds-its-memory-without-a-call.md) and [ADR 0146](0146-a-block-entry-reads-its-end-from-the-pairing-table-and-an-empty-blocktypes-arity-from-its-immediate-inline-and-calls-nothing-on-that-path.md).

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

E5 lists four costs inside the loop. ADRs 0145 and 0146 took the first two. The other two are:

- **stores to an unshared memory use CAS** (`casWord`, 2.7% of samples), and the plan's suggested repair is plain stores when the memory is unshared;
- **every value push and pop pays a bounds check**, to be taken only if it falls out cheaply.

### What a pop pays, read from the amd64 code

**Every instruction that pops calls `stack.needNum` first**, and `go build -gcflags=-m=2` reports it **not inlinable: cost 101 against a budget of 80**, all of it in the `fmt.Errorf` of an underflow a validated module cannot reach (`internal/interp/exec.go`, `needNum`: *"with the validator in place this check is provably dead"*). So the guard is a call. On amd64 (`GOOS=linux GOARCH=amd64 go build -gcflags=-S`, main at 09170b69), the call's fast path is 13 instructions in the callee, a stack-bound check, a frame of 0x58 bytes, one compare and an epilogue, plus the caller's argument setup and its test of the result. And because Go's ABI has no callee-saved registers, `runFrame` reloads what it needs after each one. `needRef` has the same shape (cost 101). The slice bounds checks in `popNum` and `pushNum` are what the guard leaves after it, and each is one compare.

**How often it is paid.** A throwaway counter on `needNum`, in a scratch copy that was never committed (darwin/arm64; a count, so the platform does not enter it):

| row | instructions | `needNum` calls | share |
|---|---|---|---|
| `ServeBigBody/fixture=p3serve` | 113.5 M | 54.6 M | 48% |
| `ServeP3svcRoute/route=proxy` | 28.4 M | 15.3 M | 54% |
| `ServeBigBody/fixture=p3svc` | 80.5 M | 27.7 M | 34% |
| `ServeHelloRequest/fixture=p3svc` | 474 k | 154 k | 32% |

`needRef` is called 5–11 thousand times per request on these rows, where references are rare.

### Whether an unshared memory's stores can be plain

Not, by ADR 0054, which Scott stamped on the #568 review: **every aligned guest access is atomic, because a scoped gate is unavailable rather than unwritten.** The plan asked for plain stores *only if correctness holds*, which needs an unshared memory to be touched by one agent at a time. The tree has four ways for a second agent to reach one:

1. **Two `Invoke`s on one instance.** `Invoke` is an exported method that two goroutines may call at once (`global.go`'s `num` field: *"Nothing gates that … the two threads reaching one `*global` need no threads proposal and no `Spawn` to exist"*), and [ADR 0073](0073-grow-refuses-to-relocate-when-a-sibling-agent-could-hold-the-old-image-and-the-boundary-accessors-take-the-growth-lock.md)'s central population is exactly two callers on `in.host`, counted by `world.soleAgentLocked`.
2. **A spawned thread.** `Instance.spawn` refuses an instance that reaches no shared memory and then runs the entry in the *same* instance, so an instance with a shared and an unshared memory (multi-memory is default-on, ADR 0109) has two agents on the unshared one. `allocate`'s comment records this as the falsification of *"an unshared memory has no second observer by construction"*.
3. **A memory exported and imported.** A second instance importing the memory runs on its own goroutine and stores through the same image.
4. **The embedder's accessors**, which take the growth lock (ADR 0073) and run while guest code does.

And under `gate:cm-threads` and `gate:cm-shared-memory`, a component instance's agents add more (ADR 0130). **A plain store racing any of those is a Go data race**, which is the host's race and not the guest's: the engine law [*the guest's data races must not be the host's*](../laws/engine.md#the-guests-data-races-must-not-be-the-hosts-except-where-the-model-permits-the-tear-and-the-region-is-enumerable) admits a plain region only where the guest model permits the tear *and* the region is enumerable with a control. An unshared memory's typed stores are neither: they are every store in every module. ADR 0054 already weighed the remaining shape, a per-memory flag read at each access, and rejected it on Scott's *"the clincher"*: the flag would itself be read racily, inside the mechanism whose purpose is to settle memory ordering. It names the one change that would reopen the question, **a spawn capability declared at instantiation**, which is public API and closed on his stamp.

## Options

### The guard

1. **Inline the guard and build its error out of line.** `needNum` keeps its signature and its message; the compare stays in it, and the `fmt.Errorf` moves to a method of its own. Measured with `-m=2`, the split guard costs 69 and inlines. *For:* each guarded instruction keeps its check and its error, unchanged, and pays a compare and a branch where it paid a call. *Costs:* every one of the guard's 55 call sites in `exec.go`, and those in the other files, grows by its inlined body, and an edit that pushed the guard back over the budget would bring the call back with every test green.
2. **Delete the guard and let the slice bounds check fail.** *Costs:* `needNum`'s own comment rules it out: a `recover` would turn an engine bug into a module verdict, and no `recover` exists to do even that.
3. **Remove the pops' own bounds checks** with unchecked access. *Costs:* `unsafe` on every pop, against one compare each, with the guard's call still in front of them. This is the bounds check R1 named, and it does not fall out cheaply.

### Plain stores to an unshared memory

- **(a) Plain when `limits.Shared` is false.** Unsound by the four paths above, and ADR 0054's first rejected gate.
- **(b) A per-memory reachability flag read at each store.** ADR 0054's rejected runtime check.
- **(c) Not taken.**

## Choice

**Option 1, and (c).**

*The guard's shape below was changed after the first measured A/B broke forecast 4 on one row: in `runFrame` and the locals accessors, each site now tests a predicate and returns the error itself, so "no call site changes" is the first build's. The text below is that build's and is left as written; [The build, as measured](#the-build-as-measured) says what changed and why.*

- **`needNum` and `needRef` are the compare and a call to `numUnderflow` or `refUnderflow`**, which build the message they built, byte for byte. No call site changes.
- **Plain stores are not taken.** The CAS that R1 saw at 2.7% is `atomicCell.update`'s loop for a 1- or 2-byte aligned store, the path ADR 0054 routes narrow widths through. A cheaper atomic narrow store, one that builds its cell from the bytes `writeNum` already resolved instead of calling `memory.cell` again, and loops without a closure, keeps 0054's property and is a separate mechanism; it is named here and not taken in this slice.

### Why this direction

**Contract §0's partisanship, on §1's workload.** The guard exists for unvalidated modules, and a Go guest's request runs a validated module through it 15–55 million times. The check is kept, as the layering rule requires, and its cost is moved to where it is paid: the underflow that never happens.

## What this does not reverse

- **`needNum`'s layering decision** (the interpreter guards against an unvalidated module and reports `ErrEngineInvariant`) is unchanged, with its message.
- **ADR 0054** is the reason the second half is declined, and is untouched.

## Consequences

- **A guarded instruction pays a compare and a branch for its operand count**, not a call.
- **Witness, with its neuter run:** for every guard and for an operand count below, at and above what it asks, `needNum` and `needRef` answer as they did: nil at and above, and below it `ErrEngineInvariant` with the message main built, compared as text. The same underflow is driven through `runFrame` on a hand-built, unvalidated body, so the inlined guard in the dispatch loop is the one asked.
- **Named limits:** nothing asserts the guard stays inlinable; the pops' own bounds checks remain; and `frame.getLocal`, `setLocal` and `teeLocal` (costs 177, 395 and 290) and `binI32`/`binI64` (190) are still calls on every `local.get`, `local.set`, `local.tee` and integer arithmetic instruction. They are the next candidates of this shape and are not taken here.

## Forecast, written before the numbers exist

The measured A/B is taken on janus outside this slice, on R1's rows in pueue's `measured` group. Registered here, for this ADR's implementation against the commit before it (ADR 0146's implementation):

1. **`ServeBigBody/fixture=p3serve`'s sec/op falls by at least 4%**, p < 0.05, expected 6–15%: 54.6 M calls at the 2–3 ns a call of this shape costs.
2. **`ServeP3svcRoute/route=proxy`'s falls by at least 4%**, p < 0.05, expected 6–15%.
3. **`ServeBigBody/fixture=p3svc`'s falls by at least 2%**, p < 0.05, expected 4–10%, and **by less than either of the two above**, its guarded share being 34% against their 48% and 54%. If the order is otherwise, the attribution is wrong, and the report says so.
4. **No Serve row's sec/op rises by more than 2%**, p < 0.05, and **B/op and allocs/op do not move**.

**For the slice as a whole** (main at 09170b69 against this ADR's implementation), the three forecasts compound: `/big` p3svc falls by at least 8%, `/proxy` by at least 6%, `/big` p3serve by at least 5%, and no Serve row rises by more than 2%.

A forecast beaten by more than its margin is still a finding about the attribution, and is said so.

## The build, as measured

On darwin/arm64, go1.26.11, in #1436's worktree, on ADR 0146's implementation. Every figure here is local; the benchmark readings are unmeasured, since they ran in no pueue `measured` group, and they are not results.

- **`-gcflags=-m=2`:** `needNum` and `needRef` inline at cost 69, at 134 sites; `numUnderflow` and `refUnderflow` do not (93), and are not meant to.
- **The amd64 code.** Each of `runFrame`'s 55 calls to `needNum` is now an inlined compare, and its 55 calls are to `numUnderflow` instead, on the branch an underflow takes. In the i32 arithmetic arm, main moved `st` and the count into registers, called `needNum` (13 instructions on its fast path: a stack-bound check, a 0x58-byte frame, one compare, an epilogue), and tested the result. Now the arm compares `len(st.num)` against 2, and on the not-taken side clears the error and joins the path the slow call returns to, where the loop's registers are restored as they were after main's call. `runFrame` grows from 51759 bytes to 58267, and its frame from 0x960 to 0x998. Where a frame lands is what #1036 found janus's hot loop priced by, so the frame's growth is named here rather than argued harmless.
- **The witness:** `TestTheOperandGuardsAnswerAsTheyDidBeforeTheyInlined` asks the guards 32 times and drives two underflows through `runFrame`, and it passes on the code before the split as well, so its expected text is main's.
- **The neuters**, each run and reverted, and recorded at the site: `<=` for `<` fails the witness on its four equal-depth rows, and the board reads 8503 pass and 55268 fail; the message's two counts swapped fails the witness on its six underflow rows and its `runFrame` row, while the board stays green.
- **The board and every gate lane are identical to main's**, the whole `internal/spec` output compared line for line apart from timings and order.
- **Every suite passes,** on this commit, in `internal/interp`, `internal/component`, the root package, `cmd/...` and `internal/spec`, plain and under `-race` with no race report, with `gate:cm-threads` on. With `BURROUGHS_CM_THREADS=0` the only failures, plain and `-race`, are #1441's six.
- **The local benchmark, unmeasured,** in ADR 0145's protocol (four prebuilt binaries interleaved, three rounds forward and three reversed, `-benchtime 3s`, benchstat at n=6). This implementation against ADR 0146's:
  - `ServeBigBody/fixture=p3serve` 533.5 → 477.8 ms, **−10.43%** (p=0.002);
  - `ServeP3svcRoute/route=proxy` −7.02%, and `ServeBigBody/fixture=p3svc` −9.48% (both p=0.002);
  - the other `p3svc` rows −4.8% to −6.6%, and `ServeHelloRequest/fixture=p3serve` `~`.

  And the slice, main against this implementation: `/big` p3svc 417.2 → 317.5 ms, **−23.89%**; `/proxy` 166.6 → 142.9 ms, **−14.23%**; `/big` p3serve 546.6 → 477.8 ms, **−12.58%**; every other `p3svc` row −21.7% to −23.4%; `ServeHelloRequest/fixture=p3serve` −2.53%; all at p=0.002, and no row rises. B/op and allocs/op stay inside their run-to-run spread on every row.

  Read against the forecast, on arm64: forecasts 1, 2 and 4 hold, and so do the slice's three. **Forecast 3 holds in part:** `p3svc`'s `/big` falls by at least 2% and by less than `p3serve`'s, but by more than `/proxy`'s (−9.48% against −7.02%), so the order by guarded share is not what this machine shows. The share counts calls and not what each costs, which is one reading, and it is not checked. The measured A/B on janus decides it.

### The first A/B, on janus: forecast 4 broken by one row

janus.local, pueue `measured` group, **task 288**, 0 tasks running at submit, 4598f7a8 (ADR 0146's implementation) → 5c435c7f (this one's first build), `--bench Serve[HBP] --benchtime 3s --rounds 10 --null`. The null arm read `~` on every row. Taken by the coordinator; as relayed, sec/op at p=0.000 and n=10 unless noted:

| row | |
|---|---|
| **`ServeHelloRequest/fixture=p3serve`** | **757.4 µs → 777.6 µs, +2.67%** |
| `ServeBigBody/fixture=p3serve` | −5.11% |
| `ServeP3svcRoute/route=proxy` | −6.60% |
| `ServeBigBody/fixture=p3svc` | −4.15% |
| `ServeHelloRequest/fixture=p3svc` | −3.33% |
| `ServeP3svcRoute/route=config` | −0.92% |

allocs/op on `ServeBigBody/fixture=p3svc` read +1.38% (p=0.041) on a spread of ±3%.

**Forecasts 1, 2 and 3 hold on janus**, 3 in its registered order, which the local reading did not show: `p3svc`'s `/big` fell by less than either of the other two. **Forecast 4 is broken by `ServeHelloRequest/fixture=p3serve`.** The forecast stands as registered.

**And the slice**, task 289, 09170b69 → 5c435c7f, same protocol: `/big` p3svc −18.29%, `/proxy` −21.24%, `/big` p3serve −15.07%, `ServeHelloRequest` p3serve −3.69% and p3svc −15.83%, geomean −15.76%, no row up. The slice's three compound forecasts hold.

### What costs the hello row, and what was found by measuring rather than reading

- **The row is cold interpretation.** A throwaway counter on the dispatch loop, in a scratch copy (a count, so the platform does not enter it): `p3serve`'s hello request runs 21,825 wasm instructions over 63 distinct opcodes, 10,017 of them guarded, in 511 calls to a depth of 20, between the host's own work (net/http, canon, GC). A hot loop warms the branch predictor and the instruction cache on its first turns; this request never does.
- **The first hypothesis was the request goroutine's stack, and a measurement refuted it.** Each served request runs on a goroutine of its own (`HTTPServer.ServeHTTP`'s, ADR 0137), so its stack grows from its starting size on every request, and on amd64 this build's `runFrame` frame was 0x998 against 0x960. At a depth of 20 a frame 56 bytes larger is about 1.2 KiB more, and a static sum of the chain's amd64 frames put both builds within a kilobyte of 64 KiB, on either side of it, which would have been one more doubling and one more `copystack` per request. Measured instead: both builds' `linux/amd64` test binaries, run under Docker's amd64 emulation with `debug.SetMaxStack` set before the timed loop, **overflow at 64 KiB and pass at 128 KiB**, and the overflowing goroutine is the request's. So both grow to the same stack, and the frame's growth does not explain the row. (The static sum was wrong by more than its margin, which is why it was not trusted.) On darwin/arm64 both builds' request stacks fit in 64 KiB, and this build's arm64 frame is unchanged at 0x808.
- **What the amd64 code shows is the guard's shape.** Inlined, `needNum` returns an error, so at each `if err := st.needNum(n); err != nil` the fast path's nil and the slow path's error meet before the test. In the i32 arithmetic arm the fast path became `CMPQ 8(R8), $2; JLT slow; XORL AX, AX; XORL CX, CX; JMP join; … join: TESTQ AX, AX; JNE ret`: a taken jump over the slow block on every guarded instruction, and the slow block itself, the call and eight loads that restore the loop's registers, placed inside the hot code. `runFrame` grew from 51759 bytes to 58267. On a hot loop that costs nearly nothing and the call it replaced cost more, which is the three rows that fell. On cold code the bytes and the taken jumps are paid as instruction-cache and branch-target misses, which is the reading this record takes for the hello row. **It is a reading:** no amd64 host was used, and janus's re-measure is what tests it.

### What changed

- **In `runFrame` and the locals accessors, every guard is a predicate and a return:** `if st.lacksNum(n) { return st.numUnderflow(n) }`, and `lacksRef`/`refUnderflow` for references. The predicates are `needNum`'s and `needRef`'s own comparisons, which those two now read, so the rule is written once. The slow path returns and joins nothing. 65 sites in `exec.go` and 6 in `value.go`'s `setLocal` and `teeLocal` changed. The other families (`execFC`, `execFD`, `execFE`, the GC and reference operators, the call paths) keep `needNum` and `needRef`: they are not in the rows this record measures, and several of their sites return two values.
- **On amd64 the fast path is a compare and a branch not taken:** `MOVQ 8(R8), DX; CMPQ DX, $2; JLT slow`. The compiler lays the 55 slow blocks at the function's end, the first at byte 0x9d53 of 52470. Because the compare reads the length the pop then uses, the next pop's bounds check is proved and dropped: `runFrame`'s bounds-check panic sites fall from 378 to 262. **`runFrame` is 52470 bytes and its frame 0x960**, against ADR 0146's build's 51759 bytes and 0x960, and the first build's 58267 and 0x998. It has 219 `JMP`s against 235 and 283. `setLocal` is 677 bytes and `teeLocal` 505, against 773 and 615 in ADR 0146's build.
- **The witness changed with the design.** `TestTheOperandGuardsAnswerAsTheyDidBeforeTheyInlined` gained `local.set` and `local.tee` rows on an empty stack, since those sites no longer call the guards it asks directly. Two neuters, recorded at the test: the i32 arithmetic arm returning `numUnderflow(1)` where it tests for 2 fails its row alone and leaves the board green; `lacksNum` as `<=` fails the four equal-depth rows, and the board reads 8503 pass and 55268 fail.
- **The re-measure is the coordinator's**, on janus: ADR 0146's implementation against this build, for forecast 4's row, and main against it, for the slice.

### The re-measure, on janus: every forecast line holds

janus.local, pueue `measured` group, **task 290**, 0 tasks running at submit, 4598f7a8 (ADR 0146's implementation) → 24dbaa63 (this build, repaired), `--bench Serve[HBP] --benchtime 3s --rounds 10 --null`. The null arm reads `~` on every row. sec/op, n=10, p=0.000:

| row | 4598f7a8 | 24dbaa63 | delta |
|---|---|---|---|
| ServeHelloRequest p3serve | 758.5µ | 742.9µ | **−2.06%** |
| ServeHelloRequest p3svc | 7.258m | 6.911m | −4.79% |
| ServeBigBody p3svc | 645.2m | 610.4m | −5.39% |
| ServeBigBody p3serve | 833.2m | 716.4m | −14.02% |
| ServeP3svcRoute proxy | 243.5m | 224.9m | −7.66% |
| ServeP3svcRoute proxy-post | 26.79m | 25.62m | −4.35% |
| geomean | 25.20m | 23.85m | −5.36% |

1. `/big` p3serve falls by at least 4%: **−14.02%**, held, at the high end of the expected 6–15%.
2. `/proxy` falls by at least 4%: **−7.66%**, held.
3. `/big` p3svc falls by at least 2%: **−5.39%**, held, and by less than either of the two above, so the order holds.
4. No Serve row rises by more than 2%: **held.** Every row falls, and the hello row that broke the first build now falls 2.06%. B/op and allocs/op move by at most 0.05% where benchstat flags them.

The repair did more than recover the row: `/big` p3serve's fall went from 5.11% on the first build to 14.02%. That fits the cause read above, since the slow blocks left the hot code and the next pop's bounds check went with them, but the cause is still read from the code, not measured.

**The slice as merged**, task 291, 09170b69 → 24dbaa63, same protocol: `/big` p3svc **−19.12%**, `/proxy` **−21.81%**, `/big` p3serve **−23.11%**, `ServeHelloRequest` p3serve −7.89% and p3svc −16.83%, geomean **−17.68%**, no row up. The compound forecast (at least 8%, 6% and 5%, and no row above +2%) holds. arm64 is unmeasured, because orion does not resolve.

## Rollback

Revert the implementation commit: the error is built inside `needNum` and `needRef` again. The declined half has nothing to roll back.
