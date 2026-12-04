# 0154 — SP-3 is discharged by the existing timer waits, behind a census of every engine timer site and a held-stop snapshot, which pass once a host call's own write waits out the stop

Date: 2026-12-03 · Status: **accepted**, 2026-12-03. This is a reading of contract §3 SP-3, on the ruling of Scott, in session, 2026-12-03, recorded on [#1047](https://github.com/scttfrdmn/burroughs/issues/1047#issuecomment-7396785784): *"Read SP-3 as discharged by the existing timer waits, behind the battery's pre-registered control."* The ruling's fallback, *"If either control fails, SP-3 falls back to a named gap"*, was the reading this record first took, because the held-stop control failed on preview-1's `poll_oneoff`. The chair then ruled, in session on the same day, that the failing write is a §3 SP-2 violation rather than SP-3's. It is filed as grave [#1488](https://github.com/scttfrdmn/burroughs/issues/1488), and the chair ordered it repaired before this record was rewritten. [ADR 0155](0155-a-host-functions-guest-memory-access-waits-out-a-stop-round-while-its-host-call-is-open-because-a-plain-host-call-holds-its-blocked-mark-across-the-access.md) is that repair. With it, both controls pass, so the ruling's main arm holds.

An in-session ruling has no citation beyond its record, so the commits resting on it are `Ratio-Class: carried`. **No contract text changes, no engine code changes, and no public API changes**, and no stamped ADR is reversed. This record is filed against #1047, row S3 of the v0.18.0 plan ([#1480](https://github.com/scttfrdmn/burroughs/issues/1480)).

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

### The clause

§3 SP-3 reads: *"The engine MUST expose a deadline/timer wake facility as a first-class API whose delivery channel is **disjoint from guest-visible synchronization state**. Engine timer machinery MUST NOT write to memory locations that guest scheduler notes alias."* The battery registers it as `structural`, and names its discharge as a control over the timer path's write set: *"every address the timer machinery writes must lie outside every linear memory"* ([the pre-registration](../litmus-battery-preregistration.md)).

### The facility, by the ruling

The facility is four existing waits, and each one's wake is a Go runtime timer:

| part | site | timer | delivery |
| --- | --- | --- | --- |
| preview-1 `poll_oneoff` clock subscriptions | `internal/wasi`'s `pollOneoff` | `time.After`, in a `select` | on the calling agent, inside its plain host call |
| WASI 0.3 `wait-for` and `wait-until` ([ADR 0121](0121-wait-for-and-wait-until-are-async-host-imports-on-the-hosts-monotonic-clock-cancelled-inline-and-stopped-by-close-and-a-sync-lifted-function-blocks-or-traps-by-its-type.md)) | `internal/component`'s `startHostWait` | `time.AfterFunc`, running `hostWait.fire` | on the runtime's timer goroutine: the claim, then `onResolve` with no value |
| `memory.atomic.wait32` and `wait64`'s timeout | `internal/interp`'s `memory.wait` | `time.NewTimer`, in a `select` | on the waiting agent, through `resolveExpiry` |
| the host wakes ([ADR 0128](0128-a-guest-wait-holds-a-timer-that-never-fires-so-gos-deadlock-detector-cannot-end-the-host-and-a-wait-nothing-can-wake-blocks-for-ever.md)) | `internal/interp`'s `holdHostAwake` | `time.AfterFunc(math.MaxInt64, func() {})` | none, because it never fires |

### What the controls first read: the gap, and how it closed

This record was first accepted as a named gap. **`pollOneoff` writes its events before its wait, and writes the event count, `nevents`, after its wait**, through `mWriteU32` on the call's `Caller`. A plain host call holds its thread's blocked mark for its whole body ([ADR 0069](0069-a-host-function-is-a-caller-and-a-value-slice-a-host-call-marks-its-thread-blocked-and-shutdown-is-its-own-terminal-method.md)), so `Stop` counted the agent as at a safepoint while the count was written.

A probe ran (2026-12-03, darwin/arm64, go1.26.11). It used a 20 ms relative clock subscription, with `nevents` at 128 seeded `ee ee ee ee`. **In 5 of 5 runs, and in 3 of 3 under `-race`, bytes 128 to 131 read `01 00 00 00` while the stop was held.** The census's rule, read by hand, refused the same site. The same probe over `memory.wait`'s timeout read no change.

That first draft recorded four repairs and took none:

1. Write the count before the wait.
2. Add a gate method that a host function calls after its wake.
3. Gate `Caller.Write` itself.
4. Narrow SP-3 to aliasing.

The chair's ruling moved the defect to SP-2. SP-2's *"cannot touch guest memory until it re-enters through a boundary that observes the stop"* reaches a plain host function's own accesses, and §3 SP-6's permitted host writes are a host's, not a stopped agent's. ADR 0155 took the third repair's shape, for reads as well as writes, with `Stop` draining each access already past its gate.

## The controls, as built

Both controls read the battery's sentence. **A timer's delivery is the code its wake runs, up to the first boundary that observes a stop**, and that code writes no linear memory.

### 1. Syntactic: `TestEveryEngineTimerDeliversOutsideLinearMemory`, in `internal/testenv`

- **Domain:** engine code as `scripts/ratio.sh` draws it. That is non-test `.go` files, minus `internal/gen`, `internal/spec`, `internal/testenv` and `internal/interp/dispatchbench`, inside the testenv walk boundary (`skipWalkDir`). The domain has a vacuity floor on the file count.
- **Trigger:** every call of `time.AfterFunc`, `NewTimer`, `After`, `NewTicker`, `Tick` and `Sleep`, resolved through the file's own import name for `time`. Each site is keyed by path, enclosing declaration and constructor, with an exact count. An unlisted site fails. So does a row that matches nothing.
- **Delivery:** for an `AfterFunc`, the function it is given. For a channel timer or `Sleep`, the delivery is the innermost function literal containing the call, or else the whole enclosing declaration. A canon function's wait is a literal inside `CanonCaller.Blocking`, whose exit polls.
- **Write check:**
  - **Resolution.** Calls are followed through the delivery's own package. A method is narrowed to the receiver's type where a parameter, a local's composite literal or a struct field types it, and a local bound to a literal is that literal.
  - **The writes checked for.** `Write` on an `*interp.Caller` or an `*interp.CanonCaller`, `interp.WriteBoundaryMemory`, and `canon.Store*`. Inside `internal/interp`, the declarations under these are checked as well.
  - **Function values.** Each one called is listed, and its row must name it.
- **The one write allowed:** a `Caller` write from a channel timer's delivery, on a row marked `gated`. That delivery runs on an agent inside its own plain host call, and since ADR 0155 the write waits out the round. It is the host call's boundary write, and it lands after `Resume`. `poll_oneoff` is the only such row. An `AfterFunc` can never be gated, because it runs in no host call.
- **Read:** 13 sites in 12 declarations, the set the first draft found by search, and every one passes. Its rows
  are the census's table, so this record does not copy them.
- **Limits, stated in the test:**
  - a function value's target;
  - an effect another goroutine carries;
  - the standard library's own timers (`context.WithTimeout`, `context.WithDeadline`, `net.Conn` deadlines);
  - calls into another package, other than the named writes;
  - what a declaration's caller does with its return. The snapshots cover this last one, per timer kind.
- **Neuters, each run** (2026-12-03, darwin/arm64):
  1. A scratch `internal/wasi` file whose `AfterFunc` reaches `c.Write`. It fails, naming the site and *"Its delivery reaches caller (timerNeuterWrite → c.Write)"*.
  2. That site listed and marked `gated`. It fails with *"its delivery writes linear memory: caller (timerNeuterWrite → c.Write)"*.
  3. `pollOneoff`'s row with `gated` false. It fails with *"caller (writeEvent → mWrite → c.Write)"*.

### 2. Dynamic: a held-stop snapshot per timer kind that wakes an agent

**What each arm does:**

1. It takes a stop while the timer is armed and not yet fired. A floor confirms this, and a run that fails the floor is a FAIL or is discarded, never a pass.
2. It snapshots every byte of the memory.
3. It waits on the place where the delivery has run to its end, and fails at the first byte that changes on the way.
4. It compares the snapshots, resumes, and reads the guest's result.

No arm waits on a sleep.

- **`poll_oneoff`: `TestNoTimerDeliveryWritesLinearMemoryWhileAStopIsHeld`, in `internal/wasi`.**
  - **The place:** the count's write waiting at ADR 0155's seam.
  - **The pre-registered neuter:** the count's write made to bypass the stop check, with `Caller.Write` losing its `beginTouch`. It fails with *"bytes [200, 204) read 01000000, were a5a5a5a5"*, which is the first draft's probe reading, now committed as a red control.
- **`memory.wait`: `TestAFutexTimeoutWritesNoLinearMemoryWhileAStopIsHeld`, in `internal/interp`.**
  - **The place:** the waiter has left the queue, and the agent is parked at its exit's poll.
  - **Neuter:** the exit's `leaveBlocked` made `unmarkBlocked`. It fails with *"bytes [64, 68) read 66000000, were 00000000"*.
- **`wait-for`: `TestAWaitForTimerWritesNoLinearMemoryWhileAStopIsHeld`, in `internal/component`, over the committed `p3sleep` Rust guest.**
  - **The place:** the fire has claimed its wait, and no fire is still resolving.
  - **How the stop is taken:** at a stop taken while the run slot is free, with the agent a waiter on its set. A stop taken earlier parks the agent holding the slot, and the fire's store then waits for the slot until `Resume`. The first draft of the arm found that in 1 run of 28. The stop is observed there, but the run covers no delivery.
  - **Every core instance is stopped.** A thread belongs to the world of the instance whose export started it ([ADR 0068](0068-spawn-drops-0056s-walk-and-refuses-the-two-cases-a-per-instance-world-cannot-express-because-a-thread-belongs-to-exactly-one-stop.md)), and stopping only the memory's owner holds no agent.
  - **Neuter:** stop only the owner. It fails with waitable-set.wait's event, *"bytes [1048436, 1048440) read 01000000, were 00000000"*. The arm passed 100 of 100 runs.

The host wakes never fire, so they have no arm.

## The reading

**SP-3 is discharged.** Its facility is the four existing waits. No timer's delivery writes linear memory before it reaches a boundary that observes a stop, and the census holds that over every timer site in engine code. Each kind of wake that reaches an agent has a held-stop snapshot that watched its neuter die. The one write a delivery reaches is `poll_oneoff`'s count. It is a plain host call's own write, which is SP-2's subject. Since grave #1488's repair it waits out the round, and the census names it on a `gated` row rather than exempting it.

### Two sites named as questionable

- **`(*Host).httpSend`'s first-byte-timeout.** Its `AfterFunc` calls `httpSend.cancel`, which cancels the send's context (`cancelCause`, a `context.CancelCauseFunc`) and aborts the request body, a broadcast under the instance's lock. It writes no guest memory itself. It is questionable because the cancel ends the round trip, and the round trip's own goroutine then resolves the subtask with an `error-code` through `onResolve`. That store writes guest memory off any agent, under [ADR 0101](0101-a-component-instance-executes-one-task-at-a-time-through-a-run-slot-released-only-where-the-reference-suspends.md)'s run-slot discipline rather than a stop's.
- **`(*httpRespBody).Read`'s between-bytes-timeout.** Its `AfterFunc` calls `cancelCause` and nothing else. It is questionable for the same reason: the body's reader fails, and what the stream's consumer stores is not the timer's.

Neither is SP-3's subject by the census's rule: the timer cancels, and the I/O completion writes, as it would on a reply. Whether that completion may land during a held stop is ADR 0155's named open question.

## Not decided here

- **A host goroutine's store into guest memory during a held stop.** This is an async lower's `onResolve` on another goroutine, or a host function writing through a stored `CanonCaller`. §3 SP-6 permits a host's writes during a stop. ADR 0155 named the question and left it open, and so does this record.
- **A component's stop scope.** A core instance's `Stop` holds the agents of its own world. A component's agents can execute in a core instance whose world does not hold them. The snapshot stops every core instance for that reason. A public component stop is row A2's subject ([#657](https://github.com/scttfrdmn/burroughs/issues/657)).

## Consequences

- **The battery's SP-3 entry** reads *"Blocked by: nothing"*, cites this record, and keeps its *"Why no litmus case"*. Its controls are named there.
- **#1047's subject is discharged.** Once this lands, #1047 is shut with this record as its tombstone, and the release's Known limits do not cite it.
- **Witnesses:** `TestEveryEngineTimerDeliversOutsideLinearMemory`, `TestNoTimerDeliveryWritesLinearMemoryWhileAStopIsHeld`, `TestAFutexTimeoutWritesNoLinearMemoryWhileAStopIsHeld` and `TestAWaitForTimerWritesNoLinearMemoryWhileAStopIsHeld`, each with its neuter recorded at its site.
- **A new timer in engine code needs a census row.** The row says why its delivery writes no linear memory while a stop is held, which makes SP-3 a standing check rather than a one-time reading.
