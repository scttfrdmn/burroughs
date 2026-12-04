# 0158 — Every preview-1 host call that can wait outside the engine waits on its context while a goroutine makes the call, and a census keyed by host function says how shutdown reaches each

Date: 2026-12-04 · Status: **accepted**, 2026-12-04, on the approved v0.18.0 plan ([#1480](https://github.com/scttfrdmn/burroughs/issues/1480)), as [ADR 0157](0157-a-preview-1-fd-read-on-stdin-waits-on-its-context-while-a-goroutine-reads-only-what-it-asked-for-so-close-ends-a-thread-parked-there-and-a-cancelled-read-keeps-its-bytes.md) was. Scott approved the plan in plan mode on 2026-12-03, and one of its conditions for closing v1 is *"milestone 3 is empty"*. Grave [#1499](https://github.com/scttfrdmn/burroughs/issues/1499) is on milestone 3, so its repair is a v1 condition. It blocks R2 ([#13](https://github.com/scttfrdmn/burroughs/issues/13)): Scott's ruling on #13, given in session on 2026-12-03 and recorded there, resolves contract §10.4 on the premise that §5 H-3's MUST is met by engine shutdown. This record is what makes that premise true for preview 1, and the plan names no route for it, so the route below is the actor's. **No public surface is added**: the mechanism is inside `internal/wasi`, and the root package changes only in what `WASIP1Process.Close`'s doc says. **No contract text changes**: H-3 is read as written. **No stamped ADR is reversed**: [ADR 0157](0157-a-preview-1-fd-read-on-stdin-waits-on-its-context-while-a-goroutine-reads-only-what-it-asked-for-so-close-ends-a-thread-parked-there-and-a-cancelled-read-keeps-its-bytes.md) named both cases below in Not decided here, and this record generalises its stream and renames it, so 0157 gains a pointer postscript. The record is the actor's, so the commits resting on it are `Ratio-Class: carried`. It is committed before its implementation, which follows in the same slice.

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

A wait site is a call that can wait on something outside the engine: `Read`, `Write`, `ReadAt` or `WriteAt` on anything but guest memory (an `*interp.Caller` or `*interp.CanonCaller`: an embedder's stream, an `*os.File`, `crypto/rand`), an open (`os.Open`, `os.OpenFile`, `os.OpenRoot`, `os.ReadDir`, and `Open`, `OpenFile` or `OpenRoot` on an `*os.Root`), and a network call (`Accept`, `Dial`, `DialContext`, `RoundTrip`). A reached site no row lists fails, a listed site no longer reached fails, a function with no row fails, and a row whose function is gone fails. A `ctx` row must reach a `select` with a case on a context's `Done`, and an `inline` row must reach none and start no goroutine. *Cost*: a call-graph walk over one package, narrowed by receiver type where the syntax says it, and conservative where it does not.

**(B) A list of the functions that wait, written by hand.** *Cost*: it cannot fail on a site nobody listed, which is the defect #1499 exists for: two of the three preview-1 counterexamples were found by reading code, not by any instrument.

### The component path

#1499 asks that the component path's waits be in the census too: ADR 0122's `wasi:cli` stdin, ADR 0101's HTTP, and the canon built-ins'.

**(I) Rows for every wait inside a canon function**, the domain `TestEveryCanonFunctionsWaitIsInsideABlockingExcursion` derives (H-1's): each `select` lexically inside a closure whose first parameter is a `*interp.CanonCaller`, keyed by path and enclosing declaration, with how shutdown reaches it. **The host-side goroutines are not waits a thread parks in.** A component guest parked on stdin's bytes or an HTTP response is parked in a canon wait (`waitable-set.wait`, or a stream or future operation's own wait), and that wait is the row. The goroutine that reads stdin (`(*streamProducer).startReadLocked`, ADR 0122) or sends the request (`(*Host).httpSend`, ADR 0135, over ADR 0101's discipline) is the goroutine census's row, and each of those rows already names how `Close` ends it and the witness that shows it. *Cost*, found by running it: H-1's domain is lexical and looks only for channel waits, so it holds four `select`s and misses the waits of a method a canon function calls with its caller (`awaitFutureCopy`, `awaitSyncLower`, the scheduler's `giveBack`), and every I/O call, among them WASI 0.2's `blockingRead`, a direct `Read` inside an excursion.

**(I′) Keyed by file and declaration, over every non-test file of `internal/component`, two kinds of site.** **Every wait inside a blocking excursion**, a `CanonCaller.Blocking` call's arguments: each `select`, each bare channel operation, and each wait site of (A). That is what *"parked in a blocking host call"* means on the canon adapter, H-1's mark, so it holds the canon built-ins' waits wherever they are written. **And every wait site of (A) outside an excursion**, other than inside a `go` statement's literal, whose goroutine is the goroutine census's row. Two classes are added to #1499's three, because two kinds of row are neither: **`host`**, a site in a declaration only a host goroutine runs, so no thread parks in it, and the goroutine census names how `Close` ends the goroutine; and **`none`**, a wait shutdown does not reach, whose row must say its gap. A `ctx` row's every `select` must have a case on a context's `Done`, on the Thread's `abort` (closed by `Close`'s `killParked`), or on a channel the row names that `Close` closes. A declaration with a site and no row fails, a row with no site fails, and a site count that differs fails. *Cost*: the classification of a `host` row is the row's argument, not a derivation, and a helper an excursion calls is its own declaration's row, by its own kind.

**(II) State that an existing census covers them.** *Cost*: none does. H-1's census proves a canon wait is inside `CanonCaller.Blocking`, which is about stops, not shutdown, and the goroutine census proves a host goroutine is authorised and ended, which is about the goroutine, not the agent waiting for it.

## Choice

**(b), (i), (α), files (i), census (A) and component (I′).** (a) and (c) and (d) as for stdin. (β) changes the accept direction and is visible to a FIFO's peer, and (γ) refuses what the reference accepts. A second file mechanism repeats the stream. (I) was the choice as first written, and running it chose (I′): its domain missed four of the five gaps below.

1. **`writeStream`**, in `internal/wasi/stream.go`, is one stream's writer for one run: the embedder's writer or an opened file, whether it is written inline (i), a one-slot turn, and a write in flight. `newHost` builds fd 1's and fd 2's (`newWriteStream`), **one stream when `Stdout` and `Stderr` are the same writer**, so two agents writing to it through the two descriptors are one ordered stream rather than two concurrent `Write`s of one value. `fdEntry.writer` becomes `fdEntry.out`.
2. **One `fd_write` per stream at a time, for its whole call.** `fdWrite` takes the stream's turn before its first iovec and gives it back when it returns, so one call's iovecs are one run of the stream. The wait for the turn selects on the context.
3. **Each iovec's write** (`writeStream.write`): if a write a cancelled call left is in flight, wait for it and drop its outcome; then, if the context has ended, answer `errIntr` and write nothing; then an inline writer is written on the agent's goroutine through `sink`, exactly as before; otherwise the copy is written on a goroutine of its own (`writeStream.startWrite`), and the call waits on its outcome and on its context. A call the context ends leaves the write in flight. The goroutine holds the writer, the copy and the channel, nothing of the host, the instance, a `Caller` or guest memory, and an embedder's panic in `Write` is re-raised on the agent's goroutine when the outcome is taken (ADR 0070).
4. **`readStream`** is ADR 0157's `stdinStream`, renamed, with its `cannotBlock` renamed `readerCannotBlock`. Nothing in its behaviour changes. `fdEntry.stdin` becomes `fdEntry.in`.
5. **`path_open` classifies its target** (`targetCannotBlock`): a target that `Stat`s as a regular file or a directory, or does not exist (a scratch grant's create), or whose `Stat` fails, is opened on the agent's goroutine as before. Anything else is opened by `openOffAgent`, on a goroutine of its own, and the call waits on the outcome and on its context. A cancelled open answers `errIntr`, and whatever the open later returns is closed by its goroutine: one compare-and-swap each, the goroutine's when the open returns and the call's when its context ends, decides which of the two owns the file, so exactly one closes it.
6. **An opened file that `Stat`s as neither regular nor a directory** gets `in`, a read stream over its `*os.File`, and, if writable, `out`, a write stream over it. `readerFor` answers `in` before `file`. Both streams classify the `*os.File` as able to block, so a FIFO's reads and writes go through their goroutines. A regular file and a directory are read as before, and a writable regular file gets an inline `out`.
7. **`fd_pread` and `fd_pwrite` are unchanged**: a positional read or write of a pipe, a FIFO, a socket or a terminal answers `ESPIPE` at once.
8. **A test seam, `wasi.SetOffAgentWaitsForTest`**, is called on the agent's goroutine when a call is about to wait for its goroutine's outcome, with the function's name, or with `writeBehind` for a write waiting on a cancelled call's write. It is the place a root-package witness waits on for a FIFO, which has no embedder method to signal from.
9. **The census is `internal/testenv`'s `TestEveryBlockingHostCallIsInterruptibleByShutdown`**, two families in one test: preview 1, keyed by function (A), and the component path, keyed by file and declaration (I′). Its neuters are executable, in `TestTheHostWaitCensusFailsOnAnUnlistedSite`.

## Consequences

- **`Close` ends a thread parked in `fd_write` on a stdout or stderr that never accepts.** The call wakes on its context, answers `errIntr`, and the agent ends as `ErrTerminated`. The embedder's `Write` is left running until it returns, and its copy reaches the writer then: at most one iovec's bytes per stream, which the guest was told were not written. After `Close` there is no next write to order after it.
- **`Close` ends a thread parked in `path_open` of a FIFO with no writer, or in `fd_read` or `fd_write` of an opened FIFO or device.** The open's goroutine stays in the open system call until a writer appears, and then closes what it opened. A FIFO no writer ever opens keeps it, and an OS thread with it, for the process's life.
- **Two agents writing one stream are serialised.** Before, they were two concurrent `Write`s of one `io.Writer`, a data race for every in-memory type in (i), and `Stdout` and `Stderr` naming one buffer were two such streams.
- **A stop is unchanged.** The waiting agent holds its blocked mark across the wait, so `Stop` counts it stopped, and neither goroutine touches guest memory.
- **No timer.** Every wait is a `select` on channels, so the timer census gains no row.
- **The census gains two families a future slice must keep.** A new preview-1 function, a new wait site in an existing one, a new wait in a component excursion, or a new I/O call in the component package fails until its row says how shutdown reaches it. As run on darwin/arm64: 47 preview-1 rows (4 `ctx`: `fd_read`, `fd_write`, `path_open`, `poll_oneoff`; 43 `inline`) and 28 component rows (6 `ctx`, 9 `inline`, 9 `host`, 4 `none`), five of them carrying a gap.
- **Five component rows are recorded as gaps**, read from the code and not run. **The component path has #1499's two cases unrepaired**, which no census showed before this one:
  - WASI 0.2's `output-stream` write (`(*Host).streamWrite`) and WASI 0.3's `write-via-stream` host sink (`writeViaStreamTo`, called from a guest's `stream.write` under the instance's lock) call the host's `Stdout` or `Stderr` on the agent's goroutine, outside any excursion. A writer that never returns holds `Close`;
  - WASI 0.2's `blocking-read` (`(*Host).blockingRead`) reads the host's stdin directly inside its excursion, which `CanonCaller.Blocking`'s doc already names: `Close` is reached at the poll after the `Read` returns;
  - WASI 0.3's `open-at` (`(*fsDescriptor).openAt`) opens a FIFO in a grant inline, ADR 0133's named limit;
  - `subtask.cancel`'s two waits select on the waiting Thread's `abort`, which `Close` closes (`killParked`), and on `subtaskCancelBound`, 30 s, which is longer than `Close`'s 10 s. `suspending` hands a waiter no `abort` when it holds no slot, which is a core-level `Invoke` that bypasses the component (ADR 0073's population), so such a waiter is reached only by the bound.

  The rows carry the gap in their own field, and the test prints it, so R2 can see it. Preview 1's own window, a target swapped between `path_open`'s `Stat` and its open, is printed the same way.

### The cost, pre-registered

**No benchmark row writes through preview-1 `fd_write`.** `bench/` does not exist, and the benchmarks under `cmd/` and the root serve components, which write through WASI 0.3. So nothing here is measured, and the forecast is pre-registered for whichever benchmark is written first, per `fd_write` of one iovec:

| writer | what it pays now | forecast |
|---|---|---|
| inline: `*bytes.Buffer`, `*strings.Builder`, `io.Discard`, a regular file | the turn (an uncontended send and receive on a one-slot channel) and one context check | **+20 to +60 ns**; under 1% of a Go guest's `fmt.Println`, which interprets the formatting first |
| a pipe, a terminal or an embedder's writer, from `_start` or `Run`'s caller (an unlocked goroutine) | the turn, a goroutine start, a channel handoff and a wake of the agent | **+0.5 to +2 µs**, beside a `write` system call of 1 to 5 µs |
| the same, from a spawned thread (an OS-thread-locked goroutine, ADR 0068) | as above, and the wake of a locked goroutine, which is an OS thread's wake | **+5 to +30 µs** |

The third row is the one that could matter: a threaded Go guest printing through a pipe from a spawned M pays an OS thread's wake per line. It is pre-registered as the case an A/B must measure, and **the falsifier is a benchmark of N `fd_write`s from `_start` and from a spawned thread, to `io.Discard` and to a drained pipe**, which this slice does not write.

**Measured, and the forecast held in every row.** The benchmark was written after the forecast, in the same slice (`internal/wasi/writebench`, four rows of 1000 `fd_write`s of one 32-byte iovec per op). It ran on janus.local's `measured` group, pueue task 308: `scripts/ab.sh` with `--graft --null`, 10 rounds, base 1c198bea (main) against head 7dc929b4. Every arm was built by go1.26.11, the pin, and the null arm read +0.43% (no row significant).

| row | base | head | per write | forecast |
|---|---|---|---|---|
| `StartDiscard` | 624 ns | 671 ns | **+47 ns** (+7.5%, p=0.000) | +20 to +60 ns |
| `StartPipe` | 1.67 µs | 2.77 µs | **+1.10 µs** (+66%, p=0.000) | +0.5 to +2 µs |
| `SpawnedDiscard` | 823 ns | 875 ns | **+52 ns** (+6.3%, p=0.000) | +20 to +60 ns |
| `SpawnedPipe` | 1.98 µs | 8.74 µs | **+6.76 µs** (×4.4, p=0.000) | +5 to +30 µs |

**Read as costed, not as cheap.** A threaded Go guest printing to a pipe or terminal from a spawned M pays about 6.8 µs per line on janus, against a write of about 2 µs. That is the price of making H-3 true, and the choice above was made knowing it. Waiting for the write on another goroutine is what costs: a locked agent's park and wake are an OS thread's.
- **The one design here that removes it** is a write-behind queue, which the agent appends to without waiting. That moves a write's error to a later call. Its semantics are not this record's to change in a correctness repair, so it is filed as its own slice, [#1503](https://github.com/scttfrdmn/burroughs/issues/1503).
- **A spin before the park** was tried as a local prototype (darwin/arm64, never committed) and made it worse: `StartPipe` read 8.6 µs a write. The write's goroutine is queued on the spinning agent's own P and runs only once another P steals it.

### Witnesses, with their neuters pre-registered

- **`TestCloseEndsAThreadParkedWritingAStdoutThatNeverAccepts`** (root package, `WASIP1Process.Close`): `_start` writes to a stdout whose `Write` blocks until the test releases it. `Close` returns nil and `Wait` answers `ErrTerminated`. The place is the `Write` beginning. *Neuter*: the write's wait ignores its context, and `Close` returns `ErrCloseIncomplete` at its bound.
- **`TestCloseEndsAThreadParkedOnAFIFO`** (root package, unix only): two rows over a FIFO in a granted directory, `path_open` with no writer, and `fd_read` with a writer that never writes. `Close` returns nil and `Wait` answers `ErrTerminated`. The place is `SetOffAgentWaitsForTest` naming the function. *Neuters*: the open's wait ignores its context, and the open row's `Close` returns `ErrCloseIncomplete`; the same of the read stream's wait, and the read row's; an opened FIFO gets no read stream, and the read row never reaches a wait `Close` can end.
- **`TestACancelledWriteFinishesBeforeTheNextWriteStarts`** (`internal/wasi`, the stream's own `write`): a write the context ends answers `errIntr` while the writer's `Write` is still blocked; the next call waits behind it (the seam's `writeBehind`) and does not begin its `Write` until the first returns, and the writer receives the two in order, never two at once. *Neuter*: the wait for a write in flight skipped, and the next call starts a write of its own.
- **`TestOnlyAWriterThatCannotBlockIsWrittenOnTheAgentsGoroutine`** (`internal/wasi`): (i), row by row, over the four inline kinds, a pipe and an embedder's writer, and `Stdout` and `Stderr` sharing one stream when they name one writer, a writer of an uncomparable type included. *Neuters*: no writer classed inline, and the four inline rows fail; every writer classed inline, and the pipe and embedder rows fail; stderr's stream built whatever it names, and the shared row fails.
- **`TestOnlyATargetThatCannotBlockIsOpenedOnTheAgentsGoroutine`** (`internal/wasi`, unix only, since its subject is a FIFO): a regular file, a directory and a missing path are inline, and a FIFO and a character device are not; an opened FIFO gets streams that take the goroutine, and a regular file none but a writable one's inline write stream. *Neuters*: no target classed inline, and the three inline rows fail; every target classed inline, and the FIFO and device rows fail; no read stream for any file, and the FIFO rows fail.
- **The census** is watched failing executably (`TestTheHostWaitCensusFailsOnAnUnlistedSite`): a wait site added to an inline function of a synthetic package, a host function with no row, a row whose function is gone, a reached site dropped from its row, a `ctx` function classed inline and an inline one classed `ctx`, a component declaration with no row, an excursion `select` no shutdown channel reaches, and a `none` row with no gap. And by hand: a scratch `Read` on an `*os.File` added to the real `fdFilestatGet` fails its row.
- **Must not move:** ADR 0157's four witnesses, `TestTheHandleJoinsFaultsStopsAndCloses`, `TestFDTableIsSafeUnderConcurrentHostCalls`, `internal/wasi`'s runner, deferred and threads witnesses, and the goroutine census, whose three entries here must each match one statement.

## Not decided here

- **The two divergences from the reference's FIFO answers**: Burroughs opens a FIFO read-only whatever the rights, so its open waits for a writer where the reference's read-write open does not, and its `fd_read` reads where the reference answers `spipe`. Both predate this record, and neither is H-3's subject.
- **A target swapped between `path_open`'s `Stat` and its open** (option α). Closing that window needs `O_NONBLOCK` on the open, whose costs are (β)'s.
- **`fd_pread` or `fd_pwrite` on a character device that implements positional I/O and waits**, such as Linux's `/dev/kmsg`. A pipe, a FIFO, a socket and a terminal answer `ESPIPE` at once, and this census reads the two functions as inline on that ground.
- **`fd_close` of a terminal**, whose close may wait for its output to drain.
- **The component path's gaps** in Consequences. They are recorded, not repaired: the component path is not #1499's code, and no witness has been run against them. The stdio writes and the FIFO open are this record's two cases again, and this record's shape is the obvious repair for each. They are filed as grave [#1502](https://github.com/scttfrdmn/burroughs/issues/1502), on milestone 3, which R2 waits on too.
- **A component wait outside an excursion and a stop.** ADR 0133 names a filesystem call stalling a stop-the-world as a limit, and the census now lists every component wait site outside an excursion; whether each is outside a safepoint is H-1's question, not asked here.
- **Whether to buy the third row's cost back with a write-behind queue**, which changes when a write's error reaches the guest. It is [#1503](https://github.com/scttfrdmn/burroughs/issues/1503), with the measurement above as its baseline.
- **H-3's MAY**, a guest-visible cancel, a v3 matter by the ruling on #13.

## Postscript, 2026-12-04 — the component path's five gaps are repaired, and this is a pointer

[ADR 0159](0159-a-components-stdio-writes-stdin-read-and-fifo-open-wait-on-the-agents-context-through-preview-1s-streams-and-a-sync-subtask-cancel-waits-on-it-too-so-close-ends-every-component-host-wait.md) repairs the five component rows Consequences records as gaps, the item in Not decided here that names them ([#1502](https://github.com/scttfrdmn/burroughs/issues/1502)), with this record's mechanisms. A stdio write whose writer can block, in WASI 0.2 and in WASI 0.3, is made through this record's write stream (`wasi.WriteStream`), WASI 0.3's with the instance's lock released; WASI 0.2's `blockingRead` reads through ADR 0157's read stream (`wasi.ReadStream`); an `open-at` of a target that can block opens through this record's `openOffAgent` (`wasi.OpenOffAgent`); and a sync `subtask.cancel` waits on the agent's context as well as its `abort`. Each has a witness that parks the call and watches `Close` end it. The census has no `none` row now, and a `ctx` row whose excursion has no `select` of its own names the preview-1 declaration it waits through (`via`), which the census checks with this record's preview-1 walk. The counts above are those of their day, and the text above is unchanged, as the record.
