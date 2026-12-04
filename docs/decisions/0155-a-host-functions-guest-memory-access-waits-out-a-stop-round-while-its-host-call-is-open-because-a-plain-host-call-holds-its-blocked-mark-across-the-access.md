# 0155 — A host function's guest-memory access waits out a stop round while its host call is open, because a plain host call holds its blocked mark across the access

Date: 2026-12-03 · Status: **accepted**, 2026-12-03, on the approved v0.18.0 plan ([#1480](https://github.com/scttfrdmn/burroughs/issues/1480)) and grave [#1488](https://github.com/scttfrdmn/burroughs/issues/1488): this is the repair of a MUST violation, and that repair is the actor's to make. The mechanism is inside `internal/interp` (the `Caller` accessors, `callHost`, `Stop`) and `internal/wasi` (a test seam in `pollOneoff`, and the comments at the memory helpers). **No public surface is added**: both packages are internal, and nothing in the root package changes. **No contract text changes**: §3 SP-2 is read as written. **No stamped ADR is reversed**: [ADR 0069](0069-a-host-function-is-a-caller-and-a-value-slice-a-host-call-marks-its-thread-blocked-and-shutdown-is-its-own-terminal-method.md)'s blocked mark across the whole host call stands, and what changes is what an access made inside that mark does. So by the #647 review (*"Report decisions taken, not rulings requested. Escalate only for: contract (§) text, public API surface, reversing a stamped ADR"*) it is decided here and reported as a decision taken. The record is the actor's, so the commits resting on it are `Ratio-Class: carried`. It is committed before its implementation, which follows in the same slice.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

### The violation

§3 SP-2: *"A thread blocked in a host call or in `memory.atomic.wait` counts as at a safepoint for stop-the-world purposes, and the engine MUST guarantee it cannot touch guest memory until it re-enters through a boundary that observes the stop."*

`callHost` (`internal/interp`) marks its thread blocked before it calls the host function and clears the mark after the function returns ([ADR 0069](0069-a-host-function-is-a-caller-and-a-value-slice-a-host-call-marks-its-thread-blocked-and-shutdown-is-its-own-terminal-method.md)). For the whole body of the function, `Stop` counts the thread as stopped without waiting for it, which is SP-2's first half and SP-4's requirement. The second half has a gate only at the end: `leaveBlocked`'s poll, which parks the thread before it pushes results. **Anything the host function touches through its `Caller` before it returns is outside that gate.** Its `Read`, `Write` and `CheckRange` reach the memory directly, so a stop that is held while the function runs does not hold its accesses.

Row S3 of the v0.18.0 plan found it, building SP-3's held-stop snapshot ([#1047](https://github.com/scttfrdmn/burroughs/issues/1047)). `internal/wasi`'s `pollOneoff` waits on its clock, then writes its event count with `mWriteU32`. A stop taken during the wait and held across the timer's expiry sees the count change while the stop is held. Every preview-1 function that waits and then writes has the same shape. `fd_read` is the other one a guest reaches routinely: stdin's data arrives during a stop, and `fdRead` writes it into the guest's buffer during the stop. The chair ruled that the write is an SP-2 violation and not an SP-3 one. The timer only decides when the write happens. The write is the host call's own, and SP-2 forbids it. The ruling filed it as grave #1488.

### Why the SP-2 case passed

`TestSP2AParkedAgentTouchesNoGuestMemoryDuringTheStop` parks its agents in a canon lower's `CanonCaller.Blocking` and writes on the return path **after** `Blocking` returns. That write follows `leaveBlocked`'s poll, so the gate holds it. The case covers the canonical-ABI shape. A plain `HostExtern` function writing **inside** its mark had no case, and the battery's SP-2 entry did not name it.

### What a touch is

SP-2 says *touch*, not *write*. A stopper may move bytes while the world is stopped (SP-6 makes them visible after `Resume`), so a read made during the stop can see the old and new bytes mixed. Reads are therefore gated too.

### The paths by which a plain host function reaches guest memory

The census is `Caller`'s three accessors. No other path exists:

- `internal/wasi` reaches memory only through `mRead` and `mWrite` and their typed wrappers, and each of those calls `Caller.Read` or `Caller.Write`. No preview-1 function calls an accessor directly.
- The spawn door and `internal/component`'s `HostExtern` stubs (`walk.go`, `hosttrack.go`) touch no memory.
- `WriteBoundaryMemory`, `ReadBoundaryMemory` and `CheckBoundaryRange` take a memory extern, not a `Caller`. Their only callers are `internal/component`'s `lowerargs.go` heaps, which lower and lift an export's arguments outside any guest call of that memory's instance. Their callers are executing, so a stop waits for them.
- The canon path's accessors are the same three methods, reached through the `Caller` embedded in a `CanonCaller`. That case is decided in Choice 6.

## Options

1. **Unmark, poll and re-mark around each access.** Each access would be two critical sections on `world.mu`. A host function that uses its `Caller` from a second goroutine would move one thread's marks from two goroutines at once. The poll could also end the thread from inside an accessor, with the termination sentinel unwinding through embedder code. Rejected.
2. **Load `stopReq` before each access, with no barrier.** An access that loads the flag clear just before `Stop` broadcasts it is still running when `Stop` returns, and it lands during the stop. The window is narrow, and the violation is the same one. Rejected.
3. **Buffer the host function's writes and flush them after `leaveBlocked`'s poll.** A read cannot be buffered, because the function needs its value now, and an out-of-bounds write could not be reported to the function that made it. Rejected.
4. **Gate the accessors on the stop, with a barrier `Stop` drains.** Chosen.

## Choice

1. **A `Caller` knows the host call it belongs to.** It gains two fields. `agent` is the thread whose host call built it: `callHost` sets it, and a `CanonCaller`'s embedded `Caller` and the test constructor leave it nil. `ended` is set when that host call clears its blocked mark, and `world.mu` of the agent's world guards it. `callHost` sets it inside the critical section that already clears the mark, on all three exits (the normal return, the trap branch and the panic `defer`), so the hot path gains a plain store under a lock it already holds.
2. **An access through an open `Caller` is admitted by the agent's touch lock.** Each thread gains `touch`, a `sync.RWMutex`. `Read`, `Write` and `CheckRange` call `beginTouch` before the access. It takes `touch` read-shared and loads `stopReq`. If the flag is clear, the access runs under the read lock, which is released when the access returns. If it is set, the lock is released and `awaitTouch` decides. **The lock order is the touch lock, then the growth lock.** `awaitTouch` holds no touch lock when it takes `world.mu`. A grower holds `growMu` and may take `world.mu`, and `Stop`'s drain holds neither, so no cycle forms.
3. **`awaitTouch` waits out the round outside every lock**, in [ADR 0151](0151-a-spawn-made-from-inside-a-host-call-waits-out-a-stop-round-rather-than-refusing-because-its-spawner-is-already-at-a-safepoint-and-the-refusal-reached-the-guest-as-a-trap.md)'s `admitWaiting` shape. Under `world.mu`, it answers in this order:
   - **the `Caller`'s call has ended**: the access runs ungated (Choice 7);
   - **the world is closed**: it refuses with an error wrapping `ErrClosed`;
   - **the thread's `exitReq` is set** (a guest-requested teardown): it refuses with an error wrapping `ErrTerminated`;
   - **no round is in progress**: `Resume` has cleared the flag under this lock, so it retries;
   - **otherwise** it takes the round's `world.resume` and the world's `hostCallEnded` channel, creating that channel if no waiter has. It releases the lock, calls the test seam `hostTouchWaitsForTest`, and receives on whichever closes first.

   **A loop, for `admitWaiting`'s reason.** A new round can begin between one round's end and the next acquisition, and a `Caller` the waiter shares can end while it waits.
4. **`Stop` drains every member's touch lock before it returns.** It snapshots the members it broadcast to, under the lock that installs the round. After releasing that lock, on every return path, it takes and releases each member's `touch` exclusively. An access that read the flag clear holds the read lock until it completes, so `Stop` cannot return while it runs. An access that begins after the drain reads the flag set, because the store precedes the drain's lock and the access's read lock follows its unlock. The drain blocks no back-edge and no host call that touches nothing.
5. **A `Close` during the wait ends the agent as terminated, not as a trap.** `Close` closes the round's channel, so the waiter wakes, finds the world closed and refuses. `internal/wasi`'s `mRead` and `mWrite` answer any accessor error with `EFAULT` and a **nil Go error**, so `callHost` takes its normal path. Its poll reaches `parkAtSafepoint`, which reads `exitReq` and terminates the thread, and the agent retires with `ErrTerminated`. The value is never pushed. This is ADR 0151's Choice 4 for the spawn door, one host function over, and its premise holds the same way: the agent is live because it is inside a host call, so `Close` has set its terminal marks. **An embedder `HostFunc` that returns the accessor's error as its own error takes the trap branch**, as the door's error would have. The way to avoid that is to return a value, and `Caller.Context`'s documentation says what a host function owes a cancelled call.
6. **The canon path holds already, so it gains no gate and there is no double wait.** A `CanonCaller`'s embedded `Caller` has a nil `agent`, so its accesses are ungated. `callAdapter` takes no blocked mark outside `CanonCaller.Blocking`. Every access the adapter makes outside `Blocking` therefore runs while its agent is executing, and a stop waits for it. Inside `Blocking`, none of the closures touches the calling agent's memory: the suspending ones wait, `host.go`'s reads its source into a Go buffer, and `lowerargs.go`'s runs another instance's callee (ADR 0104's amendment of 2026-10-18).
7. **A retained `Caller` whose call has ended is ungated**, so an embedder goroutine in no world can read through one during its own stop without waiting for itself. `callHost`'s critical section that sets `ended` also closes `hostCallEnded` if a waiter created it, so an access that began waiting while the call was open proceeds when the call ends, during the stop, rather than at `Resume`.
8. **No stopper is exempt.** Go has no goroutine identity, so the engine cannot tell an access made by the agent from one made by its stopper. Two shapes wait for a `Resume` only some other goroutine can give, and both are named rather than guarded:
   - a stopper that touches memory through another agent's **open** `Caller` (one whose host call has not returned);
   - a host function that stops its own world and then touches memory through its own `Caller`.

   No site in this tree does either. A stopper that must write during its stop has `WriteBoundaryMemory`, which is ungated. **The trigger** for revisiting this is SP-6's Phase 4 collector, if it runs inside a host call. It would want a stop taken *by* a `Caller`, in ADR 0151's shape, so the engine knows which agent is the stopper.
9. **The boundary functions stay ungated.** Their callers are executing, so a stop waits for them (the census above).
10. **The fix site cites #1488**, in `callHost`'s comment and at `beginTouch`.

## Not decided here

- **A host goroutine writing guest memory through a stored `CanonCaller` during a stop**, as an async completion or a host stream copy does. That goroutine is not an agent in a host call. Its writes are host writes, which SP-6 makes visible after `Resume`, and whether SP-2 or SP-3 has anything to say about them is S3's census to name, not this repair's.
- **A `Caller` whose memory belongs to a different world than its agent's**, through a cross-instance call. The gate keys on the agent's world, which is the world whose stop the agent obeys. A stop of the memory's own world does not gate an agent of another world, and that is ADR 0068's per-instance world question, not this one.

## Consequences

- **After `Close`, an open host call's accesses refuse.** Before this decision, a host function still running after `Close` could finish its reads and writes. It now gets an error, and a preview-1 function returns `EFAULT` to a guest that never resumes to read it. A retained `Caller` whose call has ended still reads and writes after `Close`, as `Caller`'s documentation says.
- **A guest-requested teardown ends an open host call's accesses the same way**, which is consistent with what the teardown does to every other agent.
- **The `Caller` grows from 48 to 64 bytes**, which is one size class. `callHost` already allocates one per call. A `CanonCaller` is built once per stack depth and kept (ADR 0144), so its growth costs nothing per call.
- **`TestACanonCallersKeyIsEveryInputItsConstructorTakes`'s field census moves.** The two new fields are not inputs to `newCanonCaller`. A canon caller's are always nil and false, so they join the census and stay out of the key.

## Witnesses

Each is run with its neuter, and the neuter's failure is recorded at the site.

- `TestAPollOneoffEventCountWaitsOutAHeldStop` (`internal/wasi`). A preview-1 guest calls `poll_oneoff` on a short clock. A seam in `pollOneoff`'s wait lets the test take a stop there, and the timer then expires while the stop is held. The count's write waits (the touch seam fires), the count still reads its sentinel, and after `Resume` the guest exits with the count it reads, 1. **Neuter: `beginTouch` admits every access**, and the count reads 1 during the held stop.
- `TestAnFdReadDeliveredDuringAHeldStopLandsAfterResume` (`internal/wasi`). Stdin blocks inside `Read` until the test, holding a stop, delivers. The buffer's write waits, the buffer still reads its sentinel, and after `Resume` the guest exits with the byte it read. **Neuter: the same**, and the buffer holds the delivered byte during the stop.
- `TestACloseDuringAWaitingAccessEndsTheAgentAsTerminated` (`internal/wasi`). The `fd_read` write waits, and the test calls `Close` instead of `Resume`. `Run` returns `ErrTerminated`, not a host trap, and the buffer never changes. **Neuters:** if `awaitTouch` admits the access on a closed world, the buffer changes after `Close`; if `fdRead` returns the failed write as its Go error, `Run` returns a host trap.
- `TestStopWaitsForAHostAccessAlreadyInFlight` (`internal/interp`). A host function's write has passed its gate and is held inside the growth lock. The test then calls `Stop` and sees it reach the drain, and only then releases the write. The written bytes are in memory when `Stop` returns. **Neuter: no drain**, and `Stop` returns while the write is still in flight.
- `TestARetainedCallerDoesNotWaitOnAStop` (`internal/interp`), two arms:
  - a `Caller` whose call ended reads during a stop without waiting;
  - a read through a `Caller` whose call is still open waits, and proceeds when the call returns, while the stop is still held.

  **Neuters:** if `ended` is never set, the first arm waits; if `hostCallEnded` is never closed, the second waits until `Resume`.
- **Must not move:** `TestSP2AParkedAgentTouchesNoGuestMemoryDuringTheStop`; `TestARetainedCallersWritesSurviveARelocatingGrow`; ADR 0151's two witnesses; and every test in `internal/interp`, `internal/wasi`, `internal/component` and the root package.

## The pre-registration

**What changes on a hot path:**

- **A host call** builds a `Caller` that is 16 bytes larger, with one more field set. The critical section that clears its mark gains a plain store and a nil test.
- **An access through an open `Caller`** gains a read lock and its release, which are two uncontended atomic read-modify-writes on the agent's own lock, and an atomic load.
- **A `Stop`** gains one exclusive lock and unlock per member, and a copy of the member list.
- **A back-edge, a guest call and a canon call** are unchanged.

**Forecast: no Serve, call or HostCall row rises by more than 2%.** That covers invokebench's `Empty`, `EmptyNull`, `HostCall` and `HostCallNull`; the root package's `ServeInstanceCreate`, `ServeFirstRequest`, `ServeHelloRequest`, `ServeBigBody` and `ServeP3svcRoute`; and `cmd/burroughs`'s `ServeConcurrent`. **No WASI host-call benchmark that touches memory exists**, so the per-access cost has no row to price it. It is named here rather than measured. The trigger for a row is a WASI workload whose host calls are a measured share of its time. The falsifying observation is any named row rising by more than 2% in the janus A/B, which the chair takes.
