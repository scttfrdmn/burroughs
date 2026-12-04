# 0157 — A preview-1 `fd_read` on stdin waits on its context while a goroutine reads only what it asked for, so `Close` ends a thread parked there and a cancelled read keeps its bytes

Date: 2026-12-04 · Status: **accepted**, 2026-12-04, on the approved v0.18.0 plan ([#1480](https://github.com/scttfrdmn/burroughs/issues/1480)). The plan was approved by Scott in plan mode on 2026-12-03, and one of its conditions for closing v1 is *"milestone 3 is empty"*. [#1492](https://github.com/scttfrdmn/burroughs/issues/1492) is on milestone 3 (`v1 threads + safepoints`), so its repair is a v1 condition, and its body says why: R2 ([#13](https://github.com/scttfrdmn/burroughs/issues/13)) resolves §10.4 by stating that §5 H-3's MUST is met, and that statement is false while #1492 holds. The plan names no route for it, so the route below is the actor's. **No public surface is added**: the mechanism is inside `internal/wasi`, and the root package changes only in what `WASIP1Process.Close`'s doc says it cannot end. **No contract text changes**: H-3 is read as written. **No stamped ADR is reversed**: [ADR 0152](0152-a-wasi-preview-1-run-returns-a-handle-that-joins-faults-stops-and-closes-the-threads-its-guest-starts-a-thread-is-named-by-its-tid-a-fault-is-a-method-and-a-join-that-close-wakes-answers-its-threads-own-status.md) named this case in its Consequences and left *"a `fd_read` that watches its context"* in Not decided here, with two costs this record answers, and it gains a pointer postscript. The record is the actor's, so the commits resting on it are `Ratio-Class: carried`. It is committed before its implementation, which follows in the same slice. Filed against #1492.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

**The defect.** Contract §5 H-3: *"a thread parked in a blocking host call MUST be interruptible by engine shutdown"*. `internal/wasi`'s `fdRead` reads stdin through `readSome`, which calls the embedder's `io.Reader` on the calling agent's goroutine. Nothing in it watches the call's context (`interp.Caller.Context`), whose doc says a host function that intends to block MUST select on it. So a `Close` while an agent is parked in `fd_read` on a stdin that never delivers cancels a context nobody is reading. It waits out the engine's bound (`closeQuiesceInterval`) and returns `ErrCloseIncomplete`, naming the thread, and the thread stays parked. It is `interp.Instance.Close`'s case 1, *"a host function that ignores its cancelled context"*.

**Who reaches it.** The handle's `Close` (ADR 0152), which is where #1492 found it. And `Run`, which the issue's account says never does. That is true of `_start`'s own read, because `Run` closes only after `_start` returns. It is not true of a thread the guest started that is still reading stdin when `_start` returns: `runModule`'s deferred `Close` waits out the bound for it, and `Run`, which does not report that `Close`'s error, returns after it. This is read from the code, not run.

**What the obvious repair costs, as ADR 0152 recorded it**: *"It would need a goroutine per read and would lose the bytes a cancelled read had taken."* The first is a cost to price. The second is a defect of one shape of the repair, a goroutine whose result the cancelled call abandons, and not of the repair. #1492 sketched the other shape, one reader goroutine per instance's stdin feeding a buffer.

**What a repair must keep.**

1. **No read ahead of the guest.** A byte the host reads and the guest never asks for is taken from the embedder's source, and that is observable: `{ burroughs run a.wasm; cat; } < file` would lose it to `cat`. So a read happens only when a parked `fd_read` asks, and asks for at most what that call's iovecs can hold.
2. **A cancelled read loses no bytes the guest could still receive.** A read outstanding when the context ends may return later, and what it returns belongs to the next `fd_read`.
3. **A source that delivers at once pays no goroutine hop**, where the design can avoid it.
4. **The reading goroutine touches no guest memory.** Only `fd_read`, on its own agent and through its own `Caller`, writes the bytes. That is what keeps row G2's gate on `Caller.Read` and `Caller.Write` (grave [#1488](https://github.com/scttfrdmn/burroughs/issues/1488)) true for these writes: an access made inside the host call that owns the `Caller`.
5. **The goroutine is authorised** in the module's goroutine census (`internal/testenv`'s `TestEveryEngineGoroutineIsAtASiteADecisionAuthorises`).
6. **A cancelled `fd_read` ends its agent as `ErrTerminated`, not as a host trap.**
7. **Only stdin.** A file the guest opens under a preopen is read on the agent's goroutine, as before. A regular file's read is a disk read, which does not block indefinitely. A FIFO or a device node inside a granted directory can, and that is named in Not decided here rather than changed.

## Options

### Where the read runs

**(a) One long-lived reader per run's stdin, fed requests and feeding a buffer** (#1492's sketch). *Cost*: an idle reader has no end of its own. It waits for a request that, after `Close`, never comes, so something has to tell it the run is over, and that is a step in `Run`'s close path and in the handle's (`runModule`, `Process.Close`), which rows A2 and B are both changing. Each read is two handoffs, the request and the reply. A reader that fills its buffer while it waits is the read-ahead constraint 1 forbids, so the buffer can only ever hold one asked-for read, which is (b) with a goroutine that does not end.

**(b) One goroutine per read, at most one in flight per stdin, its result delivered to a one-slot channel that the next `fd_read` takes from.** It is [ADR 0122](0122-the-host-produces-a-stream-by-reading-on-demand-on-a-goroutine-that-delivers-under-the-run-slot-stream-read-is-bound-and-a-writers-drop-unlinks-its-reader.md)'s shape for WASI 0.3's stdin, one interface over: a read *"starts only when a guest read is pending and the producer's buffer is empty"*, *"at most one is in flight per stream"*, and *"nothing read is lost"* (`internal/component`'s `streamProducer.startReadLocked`). *Cost*: a goroutine start per read that reaches it, and one handoff. The goroutine ends by itself when its read returns, so no close path changes.

**(c) A deadline on the source**, `os.File.SetReadDeadline`. *Cost*: only a pollable file has one, `os.Stdin` is opened blocking in the usual case and answers `os.ErrNoDeadline`, and an embedder's `io.Reader` has none.

**(d) Close the source at `Close`**, if it is an `io.Closer`. *Cost*: the source is the embedder's, and `os.Stdin` is the process's. Closing it ends it for everything after the run, which is constraint 1's loss made total.

**(e) Leave it named.** *Cost*: H-3's MUST stays false, and so does R2's statement.

### Which sources skip the goroutine

**(i) None.** *Cost*: a hop on every stdin read, including the readers that cannot block: every test's in-memory stdin, and `burroughs run` with stdin redirected from a file.

**(ii) A closed list of sources that cannot block indefinitely, read on the agent's goroutine as today**: `*bytes.Reader`, `*bytes.Buffer`, `*strings.Reader`, and an `*os.File` whose `Stat` says it is a regular file, which is the class of a regular file opened under a preopen (constraint 7). *Cost*: a type switch, and one `Stat` when the run's host is built. An unknown type pays the hop, which is the safe direction: a misclassification can only cost time, never interruptibility.

### What a cancelled `fd_read` answers

**(α) `EINTR`, with a nil error.** No value is ever pushed. A context ends only in `Close` or in a guest-requested teardown ([ADR 0090](0090-proc-exit-is-instance-scoped-and-its-teardown-is-a-request-routed-into-the-shutdown-mechanism-that-already-exists.md)), and each sets every live thread's `exitReq` before it cancels. So `callHost`'s poll on the way back ends the agent as `ErrTerminated`, which `world.retire` keeps out of the fault slot. It is the shape the spawn door's `ErrClosed` branch takes ([ADR 0151](0151-a-spawn-made-from-inside-a-host-call-waits-out-a-stop-round-rather-than-refusing-because-its-spawner-is-already-at-a-safepoint-and-the-refusal-reached-the-guest-as-a-trap.md), Choice 4) and that `pollOneoff`'s cancelled wait already takes. `intr` is POSIX `read`'s answer to a blocking read interrupted before it moved a byte.

**(β) An error.** *Cost*: `callHost` takes its trap branch, the agent retires with a host trap, and `Fault` tells an embedder that called `Close` that its guest trapped, which is ADR 0151's argument against the same choice.

**(γ) Success with zero bytes.** *Cost*: if it were ever pushed it would read as end of input, a false statement about a stream that has not ended.

## Choice

**(b), (ii) and (α).** (a) is (b) with a goroutine that needs a stop it would not otherwise need, and two close paths changed to stop it. (c) and (d) do not exist for the sources that block. (e) is the defect. (i) charges the hop to the sources that cannot block, which constraint 3 asks the design to avoid.

1. **`stdinStream`**, in `internal/wasi/stdin.go`, is fd 0's source for one run: the embedder's reader, whether it is read inline (ii), a one-slot turn, and the state of the read in flight. `newHost` builds it (`newStdinStream`), and fd 0's table entry points at it (`fdEntry.stdin`, which replaces `fdEntry.reader`). A nil reader builds no stream, so fd 0 answers `EBADF` as it did.
2. **One `fd_read` on stdin at a time, for its whole call.** `fdRead` takes the turn before its first iovec and gives it back when it returns, so one call's bytes are one run of the stream. The turn is a one-slot channel, and the wait for it selects on the context, so a call waiting behind a parked one is ended by `Close` too. The stream's state is the turn holder's alone.
3. **Each iovec's read** (`stdinStream.read`):
   - what an earlier read returned and no call has taken is delivered first, and no read starts;
   - otherwise, if a read is in flight, the call waits for it;
   - otherwise, if the context has already ended, it answers `EINTR` and reads nothing;
   - otherwise an inline source is read on the agent's goroutine through `readSome`, exactly as before;
   - otherwise a read starts on a goroutine of its own, asking for the iovec's length and no more, and the call waits for it.

   The wait selects on the one-slot channel and on the context. A call the context ends leaves the read in flight, and the next call waits for that read rather than starting another, so the bytes it returns are delivered then. Bytes beyond what the next iovec holds stay kept for the call after.
4. **The goroutine** (`stdinStream.startRead`) runs the same `readSome` the agent ran before, into a buffer of its own, and sends its result on the one-slot channel. It holds the reader, the iovec's length and the channel, and no reference to the stream, the host, the instance, a `Caller` or guest memory. A `Read` that panics is recovered there and re-raised on the agent's goroutine when the call takes the result, so an embedder's panic still reaches the embedder's frame through `Invoke`, as [ADR 0070](0070-an-embedder-panic-is-repaired-inside-the-defers-that-already-exist.md) leaves it. The census gains one entry for it.
5. **A cancelled call answers `EINTR` with a nil error (α), whether or not an earlier iovec of the same call moved bytes.** POSIX would answer a partial count there, and nothing could observe it: the agent ends at `callHost`'s poll, and writing the count would be a write to guest memory for a reader that never runs.
6. **Files are unchanged** (constraint 7): `fdRead` reads an opened file through `readSome` on the agent's goroutine, as before.
7. **A test seam, `interp.SetJoinWaitsForTest`**, installs the engine's existing `joinWaitsForTest` for a witness outside `internal/interp`, as `SetSpawnWaitsForTest` does for ADR 0151's. A join waiting when `Close` runs is the only join that answers after it (ADR 0152), and the seam is the place that says one is waiting.

## Consequences

- **`Close` ends a thread parked in `fd_read` on a stdin that never delivers.** The call wakes on its context, answers `EINTR`, and the agent ends as `ErrTerminated` at `callHost`'s poll, so `Close` returns nil and a waiting `Join` answers `ErrTerminated`. `WASIP1Process.Close`'s doc loses the case, and so does `Run` when `_start` returns with such a thread still reading.
- **How long the goroutine outlives `Close`**: until its `Read` returns. A reader that never returns keeps it for the process's life, holding the reader, its own buffer and the channel, and nothing else of the instance's. `Close` does not wait for it, because it is not a host call. The engine stopped waiting for this `Read` when the agent's wait selected on its context. If the `Read` does return, its bytes go to the channel, which the closed run's host alone references, and are garbage with it.
- **After `Close` there is no next read**, so the bytes of a read in flight at `Close` reach neither the guest, which has ended, nor whatever reads the source after the run. That one read, at most one iovec long, is the most a run can take from its source that its guest never received.
- **A cancelled read's bytes are kept for the next `fd_read`, and no public door reaches that next call.** A context ends only in `Close` or ADR 0090's teardown, and each ends every thread of the instance. So the property is witnessed through the package-internal door, the stream's own `read`.
- **No read ahead.** The goroutine asks for one iovec's length, as `readSome` did, and a read starts only when a call has nothing kept and nothing in flight.
- **Two agents reading stdin are serialised.** Before, they were two concurrent `Read`s of one `io.Reader`. The fd table's lock covers the map, not the reader, so that was a data race for any reader not safe for concurrent use, which includes every in-memory type in (ii).
- **A stop is unchanged.** The reading agent holds its blocked mark across the wait, so `Stop` counts it stopped (§3 SP-2). The goroutine touches no guest memory, and the call writes the bytes through its own `Caller` after the wait, inside its own host call, which is where G2's gate (grave #1488) applies.
- **No timer.** The wait is a `select` on two channels, so SP-3's timer census, on the S3 branch, gains no row. The wait holds no `holdHostAwake` timer either ([ADR 0128](0128-a-guest-wait-holds-a-timer-that-never-fires-so-gos-deadlock-detector-cannot-end-the-host-and-a-wait-nothing-can-wake-blocks-for-ever.md)), and the `Read` it replaces held none: a source blocked on a Go channel with nothing else running meets Go's deadlock detector exactly as before, on the goroutine instead of the agent.
- **The cost is argued, not measured.** No stdin benchmark exists, and this slice adds none. An inline source, a stdin in memory or redirected from a file, pays the turn, one uncontended send and receive on a one-slot channel, and one context check per call. It pays no goroutine. A source that takes the goroutine, a pipe, a terminal or an embedder's own reader, pays one goroutine start and one channel handoff per read, beside a `Read` that is already a system call or a wake from another goroutine. No benchmark row reads stdin, so none can move.
- **A `Read` that panics after its call was cancelled** has its panic kept with its result, and it is never re-raised, because no call takes the result.

### Witnesses, with their neuters pre-registered

- **`TestCloseEndsAThreadParkedReadingAStdinThatNeverDelivers`** (root package, public API, and `interp`'s join seam for one place): a guest-started thread parks in `fd_read` on a stdin whose `Read` blocks until the test releases it, and a `Join` on it is waiting (`interp.SetJoinWaitsForTest` names the place). `Close` returns nil, the `Join` answers `ErrTerminated`, `Fault` is nil, and `Wait` answers `ErrTerminated`. Every wait is on a place: the `Read` beginning, the join waiting, and each method's return. *Neuter*: the call's wait ignores its context, and `Close` returns `ErrCloseIncomplete` at its bound.
- **`TestAGuestReadingStdinLeavesWhatItDidNotAskForInTheSource`** (root package, `WASIP1Config.Run`): a guest reads four bytes of an eight-byte stdin and echoes them, and after the run the source still holds the other four. Three rows: a pipe and an embedder's reader take the goroutine, and a regular file is read inline. *Neuter*: the goroutine reads 64 KiB whatever the iovec holds, and the pipe and reader rows fail with the source empty. The file row passes under it, which is the classification at work.
- **`TestACancelledStdinReadsBytesAreKeptForTheNextRead`** (`internal/wasi`, the stream's own `read`): a read the context ends answers `EINTR` while the source's `Read` is still blocked; the source then delivers five bytes; the next two reads, of two bytes and then of eight, receive them in order, and the source is asked once. *Neuter*: a cancelled wait abandons its read, and the next read asks the source again.
- **`TestOnlyAStdinThatCannotBlockIsReadOnTheAgentsGoroutine`** (`internal/wasi`): the classification of (ii), row by row, over the four inline types, a pipe, and an embedder's reader. *Neuter*: no source is classed inline, and the four inline rows fail.
- **Must not move:** `TestTheHandleJoinsFaultsStopsAndCloses`, whose echo loop reads a pipe through the goroutine; `internal/wasi`'s runner, deferred and threads witnesses; `TestFDTableIsSafeUnderConcurrentHostCalls`; and the census, whose new entry must match exactly one statement.

## Not decided here

- **`fd_write` to a stdout or stderr that never accepts.** It is the same case on the other stream: `fdWrite` calls the embedder's `io.Writer` on the agent's goroutine, and a writer that blocks for ever holds `Close` to its bound. #1492's subject is stdin, and this record leaves the write named rather than repaired. Its repair is not this one: a write cannot be split into an asked-for part and a kept part.
- **A FIFO or a device node inside a granted directory.** `pathOpen` opens a file with `os.Open`, which for a FIFO waits for a writer, and `fdRead` reads an opened file on the agent's goroutine, so a guest can park in either where `Close` cannot reach it. This is read from the code, not run. A grant names a directory the embedder chose, and #1492's subject is stdin.
- **A cap on one read's length.** ADR 0122 caps its reads at 64 KiB. Here a read asks for the iovec's length, as `readSome` did. `readSome` also allocates that length before guest memory has checked that the iovec fits, which is the order `interp.Caller.Read`'s doc calls load-bearing the other way round, and it is unchanged here.
- **H-3's MAY**, a guest-visible cancel. It is a v3 matter, by the plan's fifth ruling.
- **`poll_oneoff` on stdin.** A non-clock subscription is still `ENOSYS`.

## Postscript, 2026-12-04 — the write and the FIFO are ended, the stream is renamed, and this is a pointer

[ADR 0158](0158-every-preview-1-host-call-that-can-wait-outside-the-engine-waits-on-its-context-while-a-goroutine-makes-the-call-and-a-census-keyed-by-host-function-says-how-shutdown-reaches-each.md) repairs the first two cases this record left in Not decided here ([#1499](https://github.com/scttfrdmn/burroughs/issues/1499)): a write stream of the same shape for `fd_write`, which is never split and orders the next write after one a cancelled call left in flight, and an open of a FIFO or a device on a goroutine of its own. It renames this record's stream for what it then serves: `stdinStream` is `readStream`, `cannotBlock` is `readerCannotBlock`, `fdEntry.stdin` is `fdEntry.in`, and `internal/wasi/stdin.go` is `stream.go`. The stream's behaviour is unchanged, and an opened FIFO or device is read through it too. The text above is unchanged, as the record, so its names are the names of its day.
