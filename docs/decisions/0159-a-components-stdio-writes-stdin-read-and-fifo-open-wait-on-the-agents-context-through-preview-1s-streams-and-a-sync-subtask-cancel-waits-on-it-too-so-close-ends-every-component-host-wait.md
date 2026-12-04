# 0159 — A component's stdio writes, its stdin read and its FIFO open wait on the agent's context through preview 1's streams, and a sync subtask.cancel waits on it too, so Close ends every component host wait

Date: 2026-12-04 · Status: **accepted**, 2026-12-04, on the approved v0.18.0 plan ([#1480](https://github.com/scttfrdmn/burroughs/issues/1480)), as [ADR 0157](0157-a-preview-1-fd-read-on-stdin-waits-on-its-context-while-a-goroutine-reads-only-what-it-asked-for-so-close-ends-a-thread-parked-there-and-a-cancelled-read-keeps-its-bytes.md) and [ADR 0158](0158-every-preview-1-host-call-that-can-wait-outside-the-engine-waits-on-its-context-while-a-goroutine-makes-the-call-and-a-census-keyed-by-host-function-says-how-shutdown-reaches-each.md) were. Scott approved the plan in plan mode on 2026-12-03, and one of its conditions for closing v1 is *"milestone 3 is empty"*. This record is filed against grave [#1502](https://github.com/scttfrdmn/burroughs/issues/1502), row H5 of that plan. #1502 is on milestone 3 (`v1 threads + safepoints`), and R2 ([#13](https://github.com/scttfrdmn/burroughs/issues/13)) resolves contract §10.4 by stating that §5 H-3's MUST is met, which is false on the component path while #1502 holds.
- **No public surface is added.** The root package's API is unchanged, and its lock over a Component's writers moves into `internal/component` (`SerialWriter`), whose exports are internal.
- **No contract text changes.** H-3, H-4 and T-5.4 are read as written.
- **No stamped ADR is reversed.**
  - [ADR 0158](0158-every-preview-1-host-call-that-can-wait-outside-the-engine-waits-on-its-context-while-a-goroutine-makes-the-call-and-a-census-keyed-by-host-function-says-how-shutdown-reaches-each.md) recorded these cases in Not decided here, and its census rows are re-classed by this record.
  - [ADR 0133](0133-wasi-filesystem-0-3-serves-each-preopen-through-an-os-root-mints-a-descriptor-per-get-directories-call-and-resolves-every-async-method-inline.md) named the FIFO open as a limit.
  - [ADR 0137](0137-a-request-is-a-host-call-of-handle-on-an-instance-that-serves-one-task-at-a-time-reused-only-after-its-task-exits-and-a-failure-before-the-answer-is-a-fixed-500.md)'s one lock over a Component's writers is kept as it is, and only moves.
  - Each gains a pointer postscript, not an edit.
- **The route is the actor's.** The plan names none, and the record is the actor's, so the commits resting on it are `Ratio-Class: carried`. It is committed before its implementation, which follows in the same slice.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

**The clause.** Contract §5 H-3: *"a thread parked in a blocking host call MUST be interruptible by engine shutdown"*. ADR 0158 made it true for preview 1 and built `TestEveryBlockingHostCallIsInterruptibleByShutdown` (`internal/testenv/hostwait_test.go`). Its component family (domain I′) printed five `none` rows, read from the code and never run. #1502 asks for each of them.

### The public doors

- **A component is ended by `Component.Close`**, from `ComponentConfig.LoadComponent`. `burroughs serve` serves through it. `ComponentConfig.Run` has no door an embedder can end.
- **`Component.Close` runs in three steps**:
  1. It cancels the async-lifted tasks (`CancelAll`, which takes `asyncHandles.mu`).
  2. It waits up to `componentCloseBound` for in-flight calls.
  3. It tears the instance down (`walker.close`). That ends each core instance, whose `interp.Instance.Close` cancels every thread's context and waits up to `closeQuiesceInterval` (10 s) for the threads to leave.
- **A call parked in a host import cannot finish a cancellation**, so its `Close` answers `ErrCloseIncomplete` whatever this record does. That is [ADR 0096](0096-the-public-component-interface-lands-as-componentvalue-loadcomponent-and-call-with-a-context-stamped-on-a-six-point-summary.md)'s bound, as `TestComponentCloseEndsAgentsBlockedInAWaitAndInAFutexWait`'s in-flight row reads it.
- **What H-3 asks of the teardown** is that the parked call is ended as T-5.4's termination (`interp.ErrTerminated`), and that `Close` returns within its own bound and a margin shorter than the quiesce bound.

### The five cases, run before any repair

Each witness below parks a call in the case and calls `Close` with `componentCloseBound` set to 200 ms. All runs were on darwin/arm64 at 3d02529e, under `GOTOOLCHAIN=go1.26.11`.

| gap | the case | witness (door) | failure at the base |
|---|---|---|---|
| 1 | WASI 0.2 `output-stream.blocking-write-and-flush` to a stdout whose `Write` never returns (`p3hello.wasm`) | `TestCloseEndsAComponentParkedWritingAStdoutThatNeverAccepts/wasi-0.2` (root) | "Close took 10.203s, more than 5.2s: it outwaited the parked call rather than ending it (contract §5 H-3)", then "the parked call had not returned 30s after Close: the teardown did not end it" |
| 2 | WASI 0.3 `stream.write` into `write-via-stream`'s stream, the same writer (`p3async-hello.wasm`) | `…/wasi-0.3` (root) | "Close had not returned within 30s, with wasi:cli/run@0.3.0#run parked in its wait": a hang, not a bound |
| 3 | WASI 0.3 `descriptor.open-at` of a FIFO in a preopen that no writer opens (`fs-run.wasm`) | `TestCloseEndsAComponentParkedOpeningAFIFO` (root, unix) | "Close took 10.203s …", and the call never returned |
| 4 | WASI 0.2 `input-stream.blocking-read` of a stdin whose `Read` never returns (`p3echo.wasm`) | `TestCloseEndsAComponentParkedReadingAStdinThatNeverDelivers` (root) | "Close took 10.203s …", and the call never returned |
| 5 | a sync `subtask.cancel` of a host import whose cancel handler never resolves, from a core-level `Invoke` | `TestCloseEndsASyncSubtaskCancelWhoseHostNeverResolves/core-invoke` (`internal/component`) | "Close took 10.002s, more than 5s: it outwaited the sync subtask.cancel rather than ending it (contract §5 H-3)". The canceller returned "thread terminated by shutdown" only once `subtaskCancelBound` (30 s) expired. |

Every gap reproduces, so every row's `none` was right.

- **Gap 2 is worse than its row said.** `driveStreamCopyLocked` calls write-via-stream's host sink, and so the embedder's `Write`, with `asyncHandles.mu` held by the guest's `stream.write`. `Close`'s first step takes that lock, so it never reaches the teardown.
- **Gap 5's other row passes at the base.** That row's canceller goes through the component, holds the run slot, and is handed an `abort` that `killParked` closes.
- **No public door reaches gap 5's failing row.** A component's core instances are not exposed by the root package, so its witness is internal.

### The reference's answer for gap 3, read first

Whether a component may open a FIFO, and whether that open waits, is an accept-direction fact, so the pinned oracle was asked before anything was designed. `fs-run.wasm`'s first `open-at` opens `hello.txt` in the preopen with `flags = read`. It was run with `wasmtime 49.0.3 (f96eabaa1 2026-10-14)`, `scripts/oracle-fetch.sh`'s install, on darwin/arm64:

```
W=$HOME/src/burroughs/.oracle/wasmtime-49.0.3/wasmtime
timeout 5 $W run -W component-model-async=y -W component-model-more-async-builtins=y -S p3=y \
  --dir tree::/ internal/component/testdata/fs-run.wasm
# Burroughs at the base, for the same trees:
timeout 5 burroughs run --scratch tree:/ internal/component/testdata/fs-run.wasm
```

| `tree/hello.txt` | wasmtime 49.0.3 | Burroughs at the base |
|---|---|---|
| a regular file (control) | exit 61 | exit 61 |
| a FIFO, no writer | killed by `timeout` (124) | 124 |
| a FIFO, a writer writing `hello world` | exit 50: the open returns, and 0 bytes are read | exit 50 |
| a FIFO, a writer that writes nothing and closes | exit 50 | exit 50 |

**What the trace shows.** `WASMTIME_LOG=wasmtime_wasi=trace` shows the second row's park: `[method]descriptor.open-at … path="hello.txt" open_flags=() flags=(READ)` is called and never returns.

**What that means for the repair.** The reference accepts `open-at` of a FIFO in a preopen, and its read-only open waits for a writer. Burroughs agrees on every row, so **the accept direction is unchanged here**: the repair may change who waits for the open, and must not change whether it waits.

The writer rows were run with writers that need no timer, `printf … > tree/hello.txt` and `: > tree/hello.txt` in the background. A first form put a `sleep` before the writer's open, and the session's command guard refused it ("`sleep` is being used as the wait"). The trace above replaced what that form would have shown.

### What a repair must keep

1. **Order, and one `Write` at a time.** A stream's bytes reach the writer in the order the guest wrote them, and no writer is written by two calls at once. That is ADR 0158's constraint 2 and ADR 0137's lock.
2. **A write's error reaches the guest as it does now.** On 0.2 it is `last-operation-failed` with an `own<error>`. On 0.3 it is a trap from the copy.
3. **A call returns only once its bytes are written.** A write-behind queue would let `Run` return, and the process exit, with a guest's last line unwritten. Whether to buy a write's cost back that way is [#1503](https://github.com/scttfrdmn/burroughs/issues/1503)'s question, not a correctness repair's.
4. **A writer that cannot block pays nothing.** Every `fmt.Print` in a Go component is a stream write.
5. **`asyncHandles.mu` is never held across a wait outside the engine.** `Close`'s first step takes it, and B-MM-3 forbids it.
6. **The accept direction of gap 3 is unchanged**, by the reading above.
7. **The goroutines are preview 1's, already authorised.** No new `go` statement is added, so `TestEveryEngineGoroutineIsAtASiteADecisionAuthorises`'s three `internal/wasi` rows gain callers and no sites.

## Options

### Gaps 1 and 2: where a stdio write that can block runs

- **(a) Preview 1's write stream, reused.** `internal/wasi` exports the write stream ADR 0158 built (`WriteStream`). The component host writes through it, inside a blocking excursion (`CanonCaller.Blocking`), on the agent's context.
  - *Cost*: ADR 0158's measured hop, a goroutine and a channel handoff per write, plus the excursion's own entry and exit.
  - It satisfies the brief's reuse condition: the component host can reach `internal/wasi`, and `internal/wasi` imports nothing of `internal/component`.
- **(b) A second goroutine-and-context mechanism in `internal/component`.** *Cost*: two copies of one mechanism, each with its own witnesses, and the second is outside the preview-1 census's walk.
- **(c) A write-behind queue.** *Cost*: constraint 3. Rejected, and left to #1503.

### Gap 2: how a write made under `asyncHandles.mu` leaves the lock

- **(i) Write under the lock, inside an excursion that waits on the context.** *Cost*: `Close`'s first step waits for the lock before the teardown cancels the context, so this still hangs. Rejected.
- **(ii) Release and retake the lock inside the copy.** *Cost*: every caller of `driveStreamCopyLocked` holds the end's state across the call and defers its unlock, so each would have to re-read its state after the copy. Rejected.
- **(iii) The sink keeps the bytes, and the copy's caller writes them after releasing the lock.**
  - The copy completes under the lock, exactly as now. For a writer that can block, the sink takes the bytes the copy read, a copy of guest memory, rather than writing them.
  - The host's read is **not re-armed** while those bytes are unwritten. A `stream.write` that arrives meanwhile finds no read pending and parks guest-first, a state the end already has.
  - The copy's caller, the guest's `stream.write` or the `write-via-stream` that found a parked write, releases the lock and writes the bytes inside its excursion. It then retakes the lock to re-arm the read, and drives any write that parked meanwhile, whose bytes it writes next, until none is parked.
  - A write driven so is completed when its bytes are taken, as the reference's copy completes it and `sockSend.armLocked` does. Its bytes are written before the driving agent returns to its guest.
  - *Cost*: one more lock section per write that can block, and a write that arrives during another's write parks rather than completing inline.
  - Chosen.

### Which writers skip it

- **The classification is preview 1's.** `wasi.WriterCannotBlock` is the in-memory writers, `io.Discard` and a regular file, a closed list, so an unknown type takes the hop.
- **`LoadComponent` wraps every writer in the root's lock** (ADR 0137), which preview 1's list does not know.
  - **(α) Leave the wrapper unknown.** *Cost*: every `LoadComponent` writer hops, `io.Discard` included, on every served request that prints.
  - **(β) Move the wrapper into `internal/component` and give it its pair's classification.** The pair cannot block only if neither of its two writers can block (`SerialWriters`). *Cost*: a pair of an in-memory stdout and a piped stderr pays the hop on both. The two share one lock, and an inline write that waited for a lock held by a blocked write would be the gap again. Chosen.
  - **(γ) One lock per writer.** *Cost*: a change to ADR 0137's lock, which serialises a Component's writers as one, and not this record's.

### Gap 3: an open that can wait

- **(α) `Stat` the target, and open off the agent when it can block.** This is preview 1's shape: `wasi.TargetCannotBlock`, then `wasi.OpenOffAgent` inside an excursion. *Cost*: one `Stat` per `open-at`, and the window between the `Stat` and the open, which ADR 0158's Not decided here names for preview 1. Chosen.
- **(β) Open with `O_NONBLOCK`.** *Cost*: a FIFO's read-only open then returns without a writer, which changes the accept direction (constraint 6). Rejected.
- **(γ) Every open off the agent.** *Cost*: a goroutine per `open-at`, which is one per p3svc request. Rejected.

### Gap 4: a 0.2 stdin read

- **(a) Preview 1's read stream, reused** (`wasi.ReadStream`), inside the excursion the read already has. It never reads ahead of the guest, and a cancelled read's bytes are kept for the next read (ADR 0157). *Cost*: the hop, for a reader that can block. Chosen.
- **(b) WASI 0.3's producer shape** (ADR 0122, a goroutine that delivers under the run slot). *Cost*: a second mechanism for one source, for an API whose read is synchronous. Rejected.

### Gap 5: a sync `subtask.cancel`'s wait, and which clause it answers to

**Which clause.** `subtask.cancel` is one of H-4's built-ins, a guest-called suspension and not a host-registered import. H-4 says *"§5's existing clauses are not extended to them by this clause"*, so H-3 governs it only by the census's reading, which counts every wait inside an excursion. The clauses that govern it as written are two:
- **H-4**: *"Such a suspension is resolved by another agent of the same instance executing guest code, by `Close`, or by a fault"*.
- **T-5.4**: *"Engine shutdown MUST end every thread of the instance"*, and *"Shutdown MUST wait for the resulting unwinds, so that no guest instruction of the instance executes after shutdown returns. A case that provably cannot be ended MUST be named in the engine's documentation and reported as shutdown's error"*.

At the base the case is reported as shutdown's error, since `ErrCloseIncomplete` comes at 10 s, but it is not a case that provably cannot be ended, and `Close` did not end it. So it met T-5.4's escape clause without meeting its condition.

**What `suspending` hands the wait.** `(*asyncHandles).suspending` wraps an excursion's body:
- **A waiter whose chain holds the run slot** gives the slot up and is handed its Thread's `abort`, which `Close`'s `killParked` closes.
- **A spawned agent of a free instance** waits through `agentWait`, which `Close` also ends.
- **A waiter with no Thread record, or one that holds no slot,** is handed `nil`: `fn(nil)`. A core-level `Invoke` that bypasses the component is the first kind (the population `runslot.go` names).

`subtaskCancel`'s two selects then have the callee's hand-back, the store lock and the 30 s `subtaskCancelBound`, and no case `Close` reaches. **`waitableSetWait` and `awaitFutureCopy` have a case on `c.Context().Done()`** for exactly this, and `subtaskCancel` does not.

- **(a) A case on the context in both selects**, as those two have. *Cost*: one select case. Chosen.
- **(b) Give every waiter an `abort`**, a record for a core-level `Invoke`. *Cost*: a change to ADR 0101's Thread population, for a case the context already reaches.
- **(c) Lower `subtaskCancelBound` below the quiesce bound.** *Cost*: a bound the reference does not have, and the case is still waited out rather than ended.

**T-5.4's "MUST wait for the resulting unwinds", read against the choice.**
- **The unwind is the canceller's.** Its context is cancelled by the core instance's `Close`, the wait returns, and the excursion's poll ends the thread as `ErrTerminated`. The same `Close` then waits for that thread to leave, within its bound.
- **The callee is a host impl here, not a thread**, and has no unwind. Its pending state is the instance's, which `walker.close`'s stops end.
- **A guest callee is a thread of an instance the same `Close` closes**, so its unwind is that instance's to wait for.

So both of T-5.4's MUSTs hold for the case, and its escape clause is no longer needed for it.

## Choice

1. **`internal/wasi` exports its streams and its open** as thin wrappers over the unexported mechanism, whose census rows and witnesses are unchanged:
   - `WriteStream` (`NewWriteStream`, `Inline`, `Write(ctx, data)`) and `ReadStream` (`NewReadStream`, `Read(ctx, n)`). Each call takes the stream's turn on the context and answers the writer's or reader's own error, or `ErrInterrupted` when the context ends first.
   - `OpenOffAgent`, `TargetCannotBlock`, `WriterCannotBlock` and `SameWriter`.
   - Each stream takes the name its waits are reported under in the `offAgentWaits` seam, so a component witness can wait on its own name. Preview 1 keeps `fd_read`, `fd_write` and `path_open`.
   - The outcomes carry the Go error, and preview 1 maps it to its errno where it did before.
2. **A Host keeps one output per writer** (`stdioOut`), shared when Stdout and Stderr are one writer (`SameWriter`).
   - It carries a `WriteStream` only when the writer can block (`writerCannotBlock`, which reads a `SerialWriter`'s pair classification and otherwise asks preview 1's list).
   - **A writer that cannot block** is written exactly as before, on the agent's goroutine (`writeInline`).
   - **A writer that can block** is written inside a blocking excursion that waits on the agent's context (`writeOffAgent`). A panic of the writer is re-raised after the excursion has closed, so its blocked mark does not outlive it (ADR 0070's shape).
3. **WASI 0.2's `output-stream` write** (gap 1) writes through its stream's output.
4. **WASI 0.3's `write-via-stream`** (gap 2) takes option (iii).
   - Its consumer (`stdioConsumer`) keeps the bytes the copy hands it.
   - The `stream.write` built-in and `write-via-stream` ask the end, under the lock, for the write it owes (`readableStreamEnd.hostOwes`), and make it after releasing the lock (`(*stdioConsumer).flush`).
   - `(*stdioConsumer).settle` re-arms the read and drives a write that parked meanwhile.
   - A writer's drop while bytes are unwritten is held, and the future resolves once they are written.
   - A writer that cannot block keeps today's path: the sink writes under the lock.
5. **WASI 0.3's `open-at`** (gap 3) takes option (α). The open itself moves into two declarations: `(*fsDescriptor).openFile`, the inline open, and `(*fsDescriptor).openFileOffAgent`, the open off the agent inside an excursion.
6. **WASI 0.2's `blocking-read`** (gap 4) reads through the Host's one stdin `ReadStream`, inside its excursion. That re-raises a reader's panic after the excursion closes, as in 2.
7. **`subtask.cancel`'s two selects** (gap 5) gain a case on `c.Context().Done()`.
8. **`LoadComponent`'s lock** is `component.SerialWriters(stdout, stderr)`: ADR 0137's one lock, with the pair's classification.
9. **The census**:
   - Each repaired row moves from `none` to the class it now has, and the rows follow the code into its new declarations.
   - A `ctx` row whose wait is in `internal/wasi` names it (`via`), and the check asks preview 1's walk whether that declaration reaches a select on a context's `Done`.
   - A `ctx` row with no select of its own and no `via` fails, and so does a `via` that reaches no such select. Both are added to the executable neuters.

## Consequences

- **Every component row of the census has a class shutdown reaches**, and none is `none`. R2's statement that H-3's MUST is met is true of every population the census derives.
- **H-1 is repaired for the same writes.** At the base, gaps 1 and 2 wrote outside any excursion, so a `Stop` waited out a write that never returned, besides `Close`. A write that can block is now inside one.
- **A 0.3 write arriving while another of its stream is being written parks.** At the base it completed inline. The guest sees a BLOCKED it may wait on, which is a result the built-in already returns.
- **Only `ErrCloseIncomplete` remains of the cases' `Close`.** That is ADR 0096's in-flight bound: the parked call still cannot finish a cancellation before the teardown ends it.

### H-1's census, read as #1502 asks

`TestEveryCanonFunctionsWaitIsInsideABlockingExcursion` (`internal/testenv/canonblocking_test.go`) **checks less than its name and its first sentence say.**

- **What it is called.** Its name is *every canon function's wait*, and its doc opens *"a canon function that blocks must do it inside `c.Blocking(...)`"*.
- **Its domain.** It is every function literal whose first parameter mentions `CanonCaller`.
  - The WASI 0.2 resource methods are outside it. They are declarations bound through `method(...)`, whose first parameter is the instance's resource table, so `(*Host).streamWrite` and `(*Host).blockingRead` were never in it.
- **Its waits.** They are `select`, a send, a receive, `time.After`, `Sleep` and `Tick`, and a `Wait()` call.
  - It sees no I/O call. Gaps 1 to 4 are each an I/O call, and gaps 1 and 2 were H-1 gaps as well as H-3's.
- **Its limit section** names a wait reached through a call, `go` statements and guards, and neither of the two above.

**The repair is to the sentence and the limit, not the name.**
- The doc's first sentence now states the narrower property it checks.
- The limit section names the two missing populations.
- The test keeps its name, which other records cite. H-1's census is not rebuilt here, as #1502 asks. ADR 0158's census (I′) is the one that sees I/O calls in every declaration.

### The cost, pre-registered

The table is per write or per open, against the base.

| path | what it adds | forecast |
|---|---|---|
| a 0.2 or 0.3 write to a writer that cannot block (an in-memory writer, `io.Discard`, a regular file, or a `SerialWriter` pair of them) | nothing per write: the classification is made once per output | **within ±2%** of the base |
| a 0.2 write to a writer that can block, from an unlocked goroutine (`Call`'s caller, a served request's) | the excursion's entry and exit, and ADR 0158's hop (+1.10 µs measured on janus) | **+1 to +3 µs** |
| a 0.3 write to a writer that can block, from an unlocked goroutine | the same, and one more lock section and a closure | **+1.2 to +4 µs** |
| either, from a locked agent (a spawned thread, ADR 0068) | the wake of a locked goroutine, ADR 0158's third row (+6.76 µs on janus) | **+5 to +30 µs**. No component row writes from a spawned thread, so this is not measured here |
| a 0.2 `blocking-read` of a reader that can block | the hop | **+1 to +3 µs**. No benchmark reads 0.2 stdin |
| a 0.3 `open-at` | one `Stat` system call | **+1 to +5 µs** |
| a sync `subtask.cancel` | one select case | **nothing measurable** |

**The rows that measure it, for the A/B on janus.local's `measured` group:**

- **`cmd/burroughs`'s `BenchmarkServeConcurrent`, the `fixture=p3hold/route=hello` rows at `ceiling=default` and `ceiling=8`.**
  - Each request prints one line to stderr. The bench's stderr is an `io.Pipe` drained by a goroutine, and stdout is `io.Discard`. The pair can block, so both go through the hop.
  - **Forecast**: `req/s` within −2%, and `p50-ns` within +2% of the base.
  - **`p99-ns` is not forecast.** A local run, which is a calibration and not a result, read it at 21.7 to 26.5 ms, a spread far above the effect.
- **The same bench's `fixture=p3svc/route=root` row.** Each request makes one `open-at` of `app.conf`, through `os.ReadFile`, and prints nothing.
  - **Forecast**: `req/s` within −1.5%, and `p50-ns` within +1.5%.
- **The root package's `BenchmarkServeHelloRequest/fixture=p3svc` and `BenchmarkServeP3svcRoute`**, whose routes open `app.conf` or another file. Their writers are `io.Discard`, so only the `Stat` is new.
  - **Forecast**: `ns/op` within +2%.
- **The falsifier, since no row isolates a write's cost: `internal/component/writebench`**, written in its own commit after this record, on `internal/wasi/writebench`'s model.
  - Each op is one `Component.Call` that makes 1000 writes of one 32-byte line to stdout, on one loaded Component (`ComponentConfig.LoadComponent`). Each row reports `ns/write`.
  - **`P2Discard` and `P3Discard`**, a 0.2 `blocking-write-and-flush` and a 0.3 `stream.write` to `io.Discard`. **Forecast**: within ±2%.
  - **`P2Pipe`**, to an `os.Pipe` drained by a goroutine. **Forecast**: +1 to +3 µs per write.
  - **`P3Pipe`**, the same through 0.3. **Forecast**: +1.2 to +4 µs per write.

### Witnesses, with their neuters pre-registered

- **`TestCloseEndsAComponentParkedWritingAStdoutThatNeverAccepts`** (root package, two rows, `wasi-0.2` and `wasi-0.3`).
  - The place is the held writer's `Write` beginning.
  - *Neuter*: `writerCannotBlock` answers true for every writer. The 0.2 row's `Close` then takes the core instance's 10 s, and the 0.3 row's `Close` hangs at the witness's guard.
- **`TestCloseEndsAComponentParkedReadingAStdinThatNeverDelivers`** (root).
  - The place is the held reader's `Read` beginning.
  - *Neuter*: `blockingRead` reads its reader directly, as at the base, and `Close` takes 10 s.
- **`TestCloseEndsAComponentParkedOpeningAFIFO`** (root, unix).
  - The place is the `offAgentWaits` seam called with `open-at`.
  - *Neuters*:
    - `openFile` opens inline whatever the `Stat` says. The witness then fails at its place, since the open never waits off the agent.
    - The seam's call removed, and the witness never reaches its place either.
- **`TestCloseEndsASyncSubtaskCancelWhoseHostNeverResolves`** (`internal/component`, rows `component` and `core-invoke`).
  - The place is the host impl's cancel handler running.
  - *Neuter*: the context's case removed from either select, and the `core-invoke` row's `Close` takes 10 s.
- **`TestAStdioWriteThatCanBlockIsMadeWithTheLockReleased`** (`internal/component`), the mechanism of option (iii). It drives the built-ins directly over a writer that holds each `Write`, and checks five things:
  1. While a host-first write's bytes are being written, `asyncHandles.mu` is free.
  2. A second write arriving meanwhile returns BLOCKED.
  3. The second write is written by the first's flush once the first returns.
  4. The writer receives both in order.
  5. The writer's drop resolves the future.

  *Neuters*:
  - The sink writes under the lock for every writer, and check 1 fails.
  - The read is re-armed while bytes are unwritten, and check 2 fails.
  - `settle` drives no parked write, and check 3 fails.
- **The census**, run executably (`TestTheHostWaitCensusFailsOnAnUnlistedSite`).
  - Its existing mutations are kept. The `none`-row mutation classes a row `none` itself, since no row is `none` any more.
  - Two mutations are added: a `ctx` row whose `via` is dropped, and a `via` naming a declaration that reaches no context select.
- **Must not move**: ADR 0158's and ADR 0157's witnesses, the goroutine census, `TestNoEngineLockIsHeldAcrossAChannelOperation`, `TestEveryCanonFunctionsWaitIsInsideABlockingExcursion`, and the component package's stream, future and write-via-stream tests.

## The build, as run

On darwin/arm64, in the slice's worktree, after this record was committed. Each neuter was run and reverted, and its text is at its site as a `NEUTER, run` comment. Where a run differs from the pre-registration above, the difference is said here, and the text above is unchanged.

- **Every witness passes on the repair**: in the four root rows `Close` returned at the shortened bound (about 200 ms) with `ErrCloseIncomplete`, and each call returned T-5.4's termination; both `subtask.cancel` rows returned at once.
- **The pre-registered neuters, as run:**
  - `writerCannotBlock` true for every non-nil writer: the 0.2 row's `Close` took 10.201 s and the call never returned, and the 0.3 row's `Close` hung at the guard, as forecast.
  - `blockingRead` reading the Host's stdin directly: `Close` took 10.202 s and the call never returned, as forecast. Reading through the stream with a context no teardown cancels fails so too.
  - `openFile` opening inline, and the seam's call removed: each fails at the witness's place. The two texts are one, since the place is the seam's.
  - **The context's case removed from `subtask.cancel`'s selects: only the second is witnessed.** Removed from the wait for the callee's resolution, the `core-invoke` row's `Close` took 10 s. Removed from the wait for a guest callee's hand-back, the test passes in both rows: its callee is a host impl, which has no hand-back. That differs from the pre-registration's *"either select"*, and the first select's case has no witness.
  - The mechanism's three: the sink writing through the stream under the lock fails check 1, and the root 0.3 row hangs, so the stream alone does not repair gap 2; the read re-armed while bytes are unwritten fails check 2, and the drop row with it; `settle` returning before its drive fails check 3.
  - The census's two mutations pass, with one more than pre-registered: a `via` the excursion does not call. The mutation for a `via` that reaches no context select runs against a synthetic `wasi` package, since the real one's three vias each reach one.
- **Two neuters beyond the pre-registration:** the writer's drop resolving the future at once, which fails the drop row alone, and `SerialWriters` classing each writer alone, which fails `TestOnlyAPairThatCannotBlockIsWrittenOnTheAgentsGoroutine`'s mixed row. No end-to-end witness parks a stdout write behind a stderr write that never returns.
- **`WriteStream.Inline`, named in Choice 1, is not built.** A stdio output carries a stream only for a writer that can block, so nothing asks a stream whether it is inline, and the `deadcode` gate refuses an export with no caller.
- **The falsifier's export is not `wasi:cli/run`.** `Component.Call` does not yet lift a sync lift's `result`, which `run`'s is, so each guest of `internal/component/writebench` exports its loop as `write-lines`, a sync lift of a `u32`. The rows and their forecasts are as pre-registered. The package uses only the root package's public API, so it builds on the base too, and a one-iteration run of each row passed on both trees; no figure from either is a result.
- **The census as run:** no component row is `none`. Three repaired rows name a `via`: `(*Host).blockingRead` (`(*ReadStream).Read`), `(*stdioOut).writeOffAgent` (`(*WriteStream).Write`) and `(*fsDescriptor).openFileOffAgent` (`OpenOffAgent`). Two `inline` rows carry ADR 0158's swap windows as gaps, `(*fsDescriptor).openFile` and `(*fsDescriptor).openAt`'s `OpenRoot`.

## The cost, as measured

**Measured on janus.local's `measured` group, and the forecast held in every row but one.** Each run was `scripts/ab.sh` with `--null`, 10 rounds, base fb69cac3 (main, after ADR 0158's #1504) against head 38c8a564 (this record's slice rebased onto it). Every arm was built by go1.26.11, the pin.

**The falsifier, `internal/component/writebench`** (pueue task 310, `--graft`; the null arm read +0.71%, no row significant):

| row | base | head | per write | forecast |
|---|---|---|---|---|
| `P2Discard` | 686.4 ns | 682.3 ns | −4 ns (−0.6%, p=0.016) | within ±2% |
| `P2Pipe` | 1.787 µs | 3.206 µs | **+1.42 µs** (+79%, p=0.000) | +1 to +3 µs |
| `P3Discard` | 538.9 ns | 558.6 ns | **+20 ns (+3.7%, p=0.000)** | within ±2%: **missed** |
| `P3Pipe` | 1.609 µs | 3.126 µs | **+1.52 µs** (+94%, p=0.000) | +1.2 to +4 µs |

**`P3Discard` falsifies its row.** The first row of the cost table forecast *"nothing per write"* for a writer that cannot block, and a 0.3 `stream.write` to `io.Discard` pays about 20 ns more.
- The write itself still runs under the lock, through `out.writeInline`, as it did. So the cost is in what surrounds it on the 0.3 path, and where exactly has not been read. The candidates are the `hostOwes` check the copy's caller now makes on every write, and the `stdioOut` the sink now writes through.
- **Taken as measured, not repaired here.** 20 ns of a 560 ns write is the price of one more check on a path the repair had to restructure for writers that can block. Recovering it would mean a second shape of the copy for the inline case, with its own witnesses, for a write that costs 3.7% more. The 0.2 path's inline row did not move.

**The serve rows** (pueue tasks 311 and 312). No row moved significantly, so each forecast held:
- `cmd/burroughs`'s `BenchmarkServeConcurrent`:
  - `p3svc` at the default ceiling: req/s 982.9 → 983.9, and p50 6.367 → 6.388 ms.
  - `p3hold` `/hello` at the default ceiling: req/s 870.4 → 875.0, and p50 7.296 → 7.306 ms.
  - `p3hold` `/hello` at 8: req/s 781.7 → 779.1, and p50 8.364 → 8.382 ms.
  - p99, which was not forecast: 62.75 → 62.91, 55.63 → 55.56 and 55.80 → 55.72 ms. That tail is the guest's own GC cycle (#1466, #1505), not a write.
  - The null arm read no row significant.
- The root package's `BenchmarkServeHelloRequest` and `BenchmarkServeP3svcRoute`: every row within noise, geomean +0.26%. The null arm read one row significant, `route=proxy-post` at −1.22% (p=0.004), which is the instrument's own spread at that row.
- **Why the pipe's +1.4 µs a line does not show in `p3hold`:** a request costs about 7 ms, and it writes one line.

## Not decided here

- **A guest callee that never hands back after a sync `subtask.cancel`.** The context's case is in that wait, and no fixture runs it.

- **A target swapped between `open-at`'s `Stat` and its open.** This is ADR 0158's (α) for preview 1, with the same cost to close it.
- **The cost from a locked agent**, row four of the table. No benchmark writes from a component's spawned thread, so it is forecast and not measured.
- **One lock per writer** (option γ), which would let an in-memory stdout skip the hop beside a piped stderr. It is ADR 0137's lock to change.
- **A write-behind queue for the component path**, which is #1503's subject, now with two call sites.
- **H-1's census beyond its sentence.** Rebuilding it to see I/O calls and declarations bound through `method(...)` is not this slice's, by #1502.
- **H-3's MAY**, a guest-visible cancel, which is v3's by the ruling on #13.
