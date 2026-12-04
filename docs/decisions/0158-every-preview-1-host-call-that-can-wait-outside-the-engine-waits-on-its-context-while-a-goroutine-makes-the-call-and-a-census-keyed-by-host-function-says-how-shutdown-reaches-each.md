# 0158 — Every preview-1 host call that can wait outside the engine waits on its context while a goroutine makes the call, and a census keyed by host function says how shutdown reaches each

Date: 2026-12-04 · Status: **proposed**. Filed against grave [#1499](https://github.com/scttfrdmn/burroughs/issues/1499), which blocks R2 ([#13](https://github.com/scttfrdmn/burroughs/issues/13)): Scott's ruling on #13, given in session on 2026-12-03 and recorded there, resolves contract §10.4 on the premise that §5 H-3's MUST is met by engine shutdown. This record is what makes that premise true for preview 1. It holds open until a stamp exists to point at. **No public surface is added**: the mechanism is inside `internal/wasi`, and the root package changes only in what `WASIP1Process.Close`'s doc says. **No contract text changes**: H-3 is read as written. **No stamped ADR is reversed**: [ADR 0157](0157-a-preview-1-fd-read-on-stdin-waits-on-its-context-while-a-goroutine-reads-only-what-it-asked-for-so-close-ends-a-thread-parked-there-and-a-cancelled-read-keeps-its-bytes.md) named both cases below in Not decided here, and this record generalises its stream and renames it, so 0157 gains a pointer postscript. The record is the actor's, so the commits resting on it are `Ratio-Class: carried`. It is committed before its implementation, which follows in the same slice.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

**The clause.** Contract §5 H-3: *"a thread parked in a blocking host call MUST be interruptible by engine shutdown"*. ADR 0157 repaired `fd_read` on stdin. Its slice read two more cases from the code, and #1499 asks for both, and for a census of every preview-1 host call that can wait outside the engine.

1. **`fd_write` to a stdout or stderr whose `Write` never returns.** `fdWrite` calls the embedder's `io.Writer` through `sink` on the agent's goroutine and watches no context, so `WASIP1Process.Close`, and `Run`'s own deferred `Close`, wait out the engine's bound (`closeQuiesceInterval`) and return `ErrCloseIncomplete`.
2. **A FIFO or a device node inside a granted directory.** `pathOpen` opens with `os.Open` (read-only grant) or `os.Root.OpenFile` (scratch grant), and an open of a FIFO for reading waits in the open system call for a writer. `fdRead` and `fdWrite` then use the opened `*os.File` on the agent's goroutine, and a read of a FIFO with no data waits for one.

### The reference's answer, read first

Whether a guest may open a FIFO at all is an accept-direction fact, so the pinned oracle was asked before anything was designed. A WAT guest calls `path_open` on preopen fd 3 for the path `fifo`, with `oflags` 0, then `fd_read`s 16 bytes into one iovec, and prints both errnos and the fd through `fd_write`. Two builds differ only in `fs_rights_base`: `0x1fffffff` (every right, as Go's `os.Open` asks for write rights speculatively, ADR 0083's 2026-09-09 append) and `2` (`fd_read` alone). Run on darwin/arm64, with `wasmtime 49.0.3 (f96eabaa1 2026-10-14)` from `scripts/oracle-fetch.sh`'s install:

```
W=$HOME/src/burroughs/.oracle/wasmtime-49.0.3/wasmtime
mkfifo dir/fifo
timeout 5 $W run --dir dir::/d fifo.wasm        # every right, no writer
timeout 5 $W run --dir dir::/d fifo-ro.wasm     # fd_read alone, no writer
( printf 'from-writer' > dir/fifo ) & timeout 10 $W run --dir dir::/d fifo-ro.wasm
```

| fixture | wasmtime | Burroughs before this record (`burroughs run --dir dir:/d`) |
|---|---|---|
| every right, no writer | `path_open` succeeds at once (fd 4); `fd_read` answers 70, `spipe` | parks in `path_open`; `timeout 5` kills it (124) |
| `fd_read` alone, no writer | parks in `path_open`; `timeout 5` kills it (124) | parks in `path_open`; 124 |
| `fd_read` alone, a writer | `path_open` succeeds; `fd_read` answers `spipe` | `path_open` succeeds; `fd_read` reads |
| a regular file named `fifo` (control) | reads its 14 bytes | reads its 14 bytes |

**So the reference accepts `path_open` of a FIFO in a preopen.** Its open waits for a writer when the rights are read-only, and does not when they include `fd_write`, because it then opens the FIFO read-write. Its `fd_read` never waits on a FIFO, because it reads a file positionally and a pipe answers a positional read with `ESPIPE`. A guest can therefore park in the reference's `path_open`, and never in its `fd_read`.

Burroughs accepts the open too, and opens read-only whatever the rights. **The accept direction is unchanged here**: refusing a FIFO would refuse what the reference accepts. The two divergences in the table, an open that waits under broad rights and a read that delivers where the reference answers `spipe`, predate this record and are named in Not decided here rather than changed, because neither is H-3's subject.

### What a repair must keep

1. **ADR 0157's read, unchanged** for stdin: no read ahead of the guest, and a cancelled read's bytes kept for the next read.
2. **A write is not split.** Its bytes are copied out of guest memory before the call waits, and a write that a cancelled call left in flight finishes in its own time. **The next write on the same stream is ordered after it**, so a stream's bytes reach the writer in the order the guest wrote them, and no two `Write`s of one stream are ever in flight together.
3. **A writer that cannot block pays no goroutine hop.** Every `fmt.Print` in a Go guest is an `fd_write`, so the inline class carries more weight than it did for stdin.
4. **The goroutine touches no guest memory**, constraint 4 of ADR 0157, for the same reason (grave [#1488](https://github.com/scttfrdmn/burroughs/issues/1488)'s gate on `Caller.Read` and `Caller.Write`).
5. **Every goroutine is authorised** in `internal/testenv`'s `TestEveryEngineGoroutineIsAtASiteADecisionAuthorises`.
6. **A cancelled call answers `errIntr` with a nil Go error**, ADR 0157's choice α, so the agent ends as `ErrTerminated` at `callHost`'s poll and not as a host trap.
7. **The accept direction is unchanged**, for the reason above.

## Options

### Where a write that can block runs

**(a) One long-lived writer per stream, fed by a channel.** *Cost*: ADR 0157's option (a): an idle writer has no end of its own, so `Run`'s and the handle's close paths would each gain a step to stop it. Each write is still a handoff and a wake of the waiting agent, which is the dominant cost (below), so it saves only the goroutine start.

**(b) One goroutine per write, at most one in flight per stream, its outcome on a one-slot channel.** ADR 0157's shape. A call the context ends leaves the write in flight, and the next write on the stream first waits for that outcome and drops it, which is constraint 2. *Cost*: a goroutine start and a wake per write that reaches it.

**(c) A deadline on the writer.** *Cost*: as for stdin, only a pollable file has one. `os.Stdout` to a pipe or a terminal is opened blocking in the usual case and answers `os.ErrNoDeadline`, and an embedder's writer has none. Setting the process's stdout non-blocking to get one changes it for every other holder of the descriptor.

**(d) Leave it named.** *Cost*: H-3's MUST stays false, and so does R2's statement.

### Which writers skip the goroutine

**(i) A closed list**: `*bytes.Buffer`, `*strings.Builder`, `io.Discard`, and an `*os.File` whose `Stat` says it is a regular file. ADR 0157's (ii), for writers. *Cost*: a type switch and one `Stat` per stream when the run's host is built or a file is opened. An unknown type pays the hop, the safe direction.

**(ii) None.** *Cost*: a hop on every `fd_write` of every test's in-memory stdout and every redirect to a file, which constraint 3 asks the design to avoid.

### How an open that can wait is ended

**(α) Open on a goroutine when the target is neither a regular file nor a directory, as `Stat` reports it before the open.** The call waits on the open's outcome and on its context. A call the context ends leaves the open in flight; when it returns, the goroutine closes what it opened, because no call is left to take it. *Cost*: one `Stat` per open, beside the `EvalSymlinks` the read-only grant already makes, and a goroutine start only for a FIFO, a device or a socket. **A target swapped between the `Stat` and the open** is opened as the `Stat` classed it, so a host process that replaces a regular file in a granted directory with a FIFO in that window parks the open where `Close` cannot reach it. The guest cannot make the swap: preview 1 creates only regular files and directories here, and `path_symlink` is refused.

**(β) Open every file with `O_NONBLOCK`, then `fstat`.** *Cost*: a read-only open of a FIFO then succeeds with no writer, so a guest that reads before the writer opens reads end of file. That is an accept-direction change, against constraint 7 and against the reference's read-only open, which waits. A transient non-blocking open that is closed again to reopen blocking is visible to the FIFO's peer: it releases a writer waiting in its own open, which may then write into a pipe with no reader. And `O_NONBLOCK` on a regular file is not inert everywhere: Linux's `/proc/kmsg` stats as regular and its read would answer `EAGAIN`.

**(γ) Refuse a FIFO or a device.** *Cost*: the reference accepts it.

### Reads and writes of an opened file that can block

**(i) The stdio streams, over the `*os.File`.** An opened file whose `Stat` says it is neither regular nor a directory gets ADR 0157's read stream, and a writable one gets the write stream of (b), each built over the file. A regular file or a directory is read and written as before. *Cost*: none for a regular file. ADR 0157's stream is fd 0's alone today, so it is renamed for what it becomes: `stdinStream` becomes `readStream`, and `stdin.go` becomes `stream.go`, beside `writeStream`.

**(ii) A second mechanism for files.** *Cost*: the same semantics, no read ahead and a cancelled read's bytes kept, written twice.

### The census

**(A) Keyed by host function, with the domain derived from the import table and the waits derived from the code.** Every preview-1 function `(*host).imports0` supplies, and the spawn door, has a row: its class, the wait sites its declaration reaches through the package's own calls, and why. The classes are #1499's:
- **`ctx`**: the function's wait selects on a channel engine shutdown closes, which is the call's context;
- **`inline`**: it waits on nothing outside the engine. The waits every host call shares, a guest-memory access waiting out a stop round (ADR 0155) and the spawn door's wait for one (ADR 0151), are the engine's own, and `Close` ends each through them;
- **`poll`**: a bounded wait that re-checks. No row is in it today.

A wait site is a call that can wait on something outside the engine: `Read`, `Write`, `ReadAt` or `WriteAt` on anything but an `*interp.Caller` (an embedder's stream, an `*os.File`, `crypto/rand`), and an open (`Open`, `OpenFile`, `OpenRoot`, `ReadDir`). A reached site no row lists fails, a listed site no longer reached fails, a function with no row fails, and a row whose function is gone fails. A `ctx` row must reach a `select` with a case on a context's `Done`, and an `inline` row must reach none and start no goroutine. *Cost*: a call-graph walk over one package, narrowed by receiver type where the syntax says it, and conservative where it does not.

**(B) A list of the functions that wait, written by hand.** *Cost*: it cannot fail on a site nobody listed, which is the defect #1499 exists for: two of the three preview-1 counterexamples were found by reading code, not by any instrument.

### The component path

#1499 asks that the component path's waits be in the census too: ADR 0122's `wasi:cli` stdin, ADR 0101's HTTP, and the canon built-ins'.

**(I) Rows for every wait inside a canon function**, the domain `TestEveryCanonFunctionsWaitIsInsideABlockingExcursion` derives (H-1's): each `select` lexically inside a closure whose first parameter is a `*interp.CanonCaller`, keyed by path and enclosing declaration, with how shutdown reaches it. **The host-side goroutines are not waits a thread parks in.** A component guest parked on stdin's bytes or an HTTP response is parked in a canon wait (`waitable-set.wait`, or a stream or future operation's own wait), and that wait is the row. The goroutine that reads stdin (`(*streamProducer).startReadLocked`, ADR 0122) or sends the request (`(*Host).httpSend`, ADR 0135, over ADR 0101's discipline) is the goroutine census's row, and each of those rows already names how `Close` ends it and the witness that shows it.

**(II) State that an existing census covers them.** *Cost*: none does. H-1's census proves a canon wait is inside `CanonCaller.Blocking`, which is about stops, not shutdown, and the goroutine census proves a host goroutine is authorised and ended, which is about the goroutine, not the agent waiting for it.

## Choice

**(b), (i), (α), files (i), census (A) and component (I).** (a) and (c) and (d) as for stdin. (β) changes the accept direction and is visible to a FIFO's peer, and (γ) refuses what the reference accepts. A second file mechanism repeats the stream.

1. **`writeStream`**, in `internal/wasi/stream.go`, is one stream's writer for one run: the embedder's writer or an opened file, whether it is written inline (i), a one-slot turn, and a write in flight. `newHost` builds fd 1's and fd 2's (`newWriteStream`), **one stream when `Stdout` and `Stderr` are the same writer**, so two agents writing to it through the two descriptors are one ordered stream rather than two concurrent `Write`s of one value. `fdEntry.writer` becomes `fdEntry.out`.
2. **One `fd_write` per stream at a time, for its whole call.** `fdWrite` takes the stream's turn before its first iovec and gives it back when it returns, so one call's iovecs are one run of the stream. The wait for the turn selects on the context.
3. **Each iovec's write** (`writeStream.write`): if a write a cancelled call left is in flight, wait for it and drop its outcome; then, if the context has ended, answer `errIntr` and write nothing; then an inline writer is written on the agent's goroutine through `sink`, exactly as before; otherwise the copy is written on a goroutine of its own (`writeStream.startWrite`), and the call waits on its outcome and on its context. A call the context ends leaves the write in flight. The goroutine holds the writer, the copy and the channel, nothing of the host, the instance, a `Caller` or guest memory, and an embedder's panic in `Write` is re-raised on the agent's goroutine when the outcome is taken (ADR 0070).
4. **`readStream`** is ADR 0157's `stdinStream`, renamed, with its `cannotBlock` renamed `readerCannotBlock`. Nothing in its behaviour changes. `fdEntry.stdin` becomes `fdEntry.in`.
5. **`path_open` classifies its target** (`targetCannotBlock`): a target that `Stat`s as a regular file or a directory, or does not exist (a scratch grant's create), or whose `Stat` fails, is opened on the agent's goroutine as before. Anything else is opened by `openOffAgent`, on a goroutine of its own, and the call waits on the outcome and on its context. A cancelled open answers `errIntr`, and whatever the open later returns is closed by its goroutine, under a lock the cancelled call takes to mark it abandoned, so exactly one of the two closes it.
6. **An opened file that `Stat`s as neither regular nor a directory** gets `in`, a read stream over its `*os.File`, and, if writable, `out`, a write stream over it. `readerFor` answers `in` before `file`. Both streams classify the `*os.File` as able to block, so a FIFO's reads and writes go through their goroutines. A regular file and a directory are read as before, and a writable regular file gets an inline `out`.
7. **`fd_pread` and `fd_pwrite` are unchanged**: a positional read or write of a pipe, a FIFO, a socket or a terminal answers `ESPIPE` at once.
8. **A test seam, `wasi.SetOffAgentWaitsForTest`**, is called on the agent's goroutine when a call is about to wait for its goroutine's outcome, with the function's name. It is the place a root-package witness waits on for a FIFO, which has no embedder method to signal from.
9. **The census is `internal/testenv`'s `TestEveryBlockingHostCallIsInterruptibleByShutdown`**, two families in one test: preview 1, keyed by function (A), and the canon built-ins, keyed by path and enclosing declaration (I).

## Consequences

- **`Close` ends a thread parked in `fd_write` on a stdout or stderr that never accepts.** The call wakes on its context, answers `errIntr`, and the agent ends as `ErrTerminated`. The embedder's `Write` is left running until it returns, and its copy reaches the writer then: at most one iovec's bytes per stream, which the guest was told were not written. After `Close` there is no next write to order after it.
- **`Close` ends a thread parked in `path_open` of a FIFO with no writer, or in `fd_read` or `fd_write` of an opened FIFO or device.** The open's goroutine stays in the open system call until a writer appears, and then closes what it opened. A FIFO no writer ever opens keeps it, and an OS thread with it, for the process's life.
- **Two agents writing one stream are serialised.** Before, they were two concurrent `Write`s of one `io.Writer`, a data race for every in-memory type in (i), and `Stdout` and `Stderr` naming one buffer were two such streams.
- **A stop is unchanged.** The waiting agent holds its blocked mark across the wait, so `Stop` counts it stopped, and neither goroutine touches guest memory.
- **No timer.** Every wait is a `select` on channels, so the timer census gains no row.
- **The census gains a family a future slice must keep.** A new preview-1 function, a new wait site in an existing one, or a new `select` in a canon function fails until its row says how shutdown reaches it.
- **Two component rows are recorded as gaps**, read from the code and not run. `subtask.cancel`'s two waits select on the waiting Thread's `abort`, which `Close` closes (`killAllParked`), and on `subtaskCancelBound`, 30 s, which is longer than `Close`'s 10 s. `suspending` hands a waiter no `abort` when it holds no slot, which is a core-level `Invoke` that bypasses the component (ADR 0073's population), so such a waiter is reached only by the bound. The rows carry the gap in their own field, and the test prints it, so R2 can see it.

### The cost, pre-registered

**No benchmark row writes through preview-1 `fd_write`.** `bench/` does not exist, and the benchmarks under `cmd/` and the root serve components, which write through WASI 0.3. So nothing here is measured, and the forecast is pre-registered for whichever benchmark is written first, per `fd_write` of one iovec:

| writer | what it pays now | forecast |
|---|---|---|
| inline: `*bytes.Buffer`, `*strings.Builder`, `io.Discard`, a regular file | the turn (an uncontended send and receive on a one-slot channel) and one context check | **+20 to +60 ns**; under 1% of a Go guest's `fmt.Println`, which interprets the formatting first |
| a pipe, a terminal or an embedder's writer, from `_start` or `Run`'s caller (an unlocked goroutine) | the turn, a goroutine start, a channel handoff and a wake of the agent | **+0.5 to +2 µs**, beside a `write` system call of 1 to 5 µs |
| the same, from a spawned thread (an OS-thread-locked goroutine, ADR 0068) | as above, and the wake of a locked goroutine, which is an OS thread's wake | **+5 to +30 µs** |

The third row is the one that could matter: a threaded Go guest printing through a pipe from a spawned M pays an OS thread's wake per line. It is pre-registered as the case an A/B must measure, and **the falsifier is a benchmark of N `fd_write`s from `_start` and from a spawned thread, to `io.Discard` and to a drained pipe**, which this slice does not write.

### Witnesses, with their neuters pre-registered

- **`TestCloseEndsAThreadParkedWritingAStdoutThatNeverAccepts`** (root package, `WASIP1Process.Close`): `_start` writes to a stdout whose `Write` blocks until the test releases it. `Close` returns nil and `Wait` answers `ErrTerminated`. The place is the `Write` beginning. *Neuter*: the write's wait ignores its context, and `Close` returns `ErrCloseIncomplete` at its bound.
- **`TestCloseEndsAThreadParkedOnAFIFO`** (root package, unix only): two rows over a FIFO in a granted directory, `path_open` with no writer, and `fd_read` with a writer that never writes. `Close` returns nil and `Wait` answers `ErrTerminated`. The place is `SetOffAgentWaitsForTest` naming the function. *Neuters*: the open's wait ignores its context, and the open row's `Close` returns `ErrCloseIncomplete`; an opened FIFO gets no read stream, and the read row never reaches a wait `Close` can end.
- **`TestACancelledWriteFinishesBeforeTheNextWriteStarts`** (`internal/wasi`, the stream's own `write`): a write the context ends answers `errIntr` while the writer's `Write` is still blocked; the next write does not begin its `Write` until the first returns, and the writer receives the two in order. *Neuter*: a cancelled wait abandons its write, and the next `Write` begins while the first is in flight.
- **`TestOnlyAWriterThatCannotBlockIsWrittenOnTheAgentsGoroutine`** (`internal/wasi`): (i), row by row, over the four inline kinds, a pipe and an embedder's writer. *Neuter*: no writer is classed inline, and the four inline rows fail.
- **`TestOnlyATargetThatCannotBlockIsOpenedOnTheAgentsGoroutine`** (`internal/wasi`): a regular file, a directory and a missing path are inline, and a FIFO is not (unix). *Neuter*: no target is classed inline, and the three inline rows fail.
- **The census** is watched failing on a scratch site: a scratch `Read` on an `*os.File` added to an inline function fails its row, and a scratch function in the import table fails as unlisted.
- **Must not move:** ADR 0157's four witnesses, `TestTheHandleJoinsFaultsStopsAndCloses`, `TestFDTableIsSafeUnderConcurrentHostCalls`, `internal/wasi`'s runner, deferred and threads witnesses, and the goroutine census, whose three entries here must each match one statement.

## Not decided here

- **The two divergences from the reference's FIFO answers**: Burroughs opens a FIFO read-only whatever the rights, so its open waits for a writer where the reference's read-write open does not, and its `fd_read` reads where the reference answers `spipe`. Both predate this record, and neither is H-3's subject.
- **A target swapped between `path_open`'s `Stat` and its open** (option α). Closing that window needs `O_NONBLOCK` on the open, whose costs are (β)'s.
- **`fd_pread` or `fd_pwrite` on a character device that implements positional I/O and waits**, such as Linux's `/dev/kmsg`. A pipe, a FIFO, a socket and a terminal answer `ESPIPE` at once, and this census reads the two functions as inline on that ground.
- **`fd_close` of a terminal**, whose close may wait for its output to drain.
- **The component path's gaps** in Consequences. They are recorded, not repaired: the component path is not #1499's code, and no public door has been shown to reach them.
- **The cost of the third row of the forecast**, until a benchmark measures it.
- **H-3's MAY**, a guest-visible cancel, a v3 matter by the ruling on #13.
