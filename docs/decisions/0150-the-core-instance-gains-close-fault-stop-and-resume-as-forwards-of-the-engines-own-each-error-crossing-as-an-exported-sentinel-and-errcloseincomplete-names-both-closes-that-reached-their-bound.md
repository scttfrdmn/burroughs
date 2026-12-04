# 0150 — The core `Instance` gains `Close`, `Fault`, `Stop` and `Resume` as forwards of the engine's own, each error crossing as an exported sentinel, and `ErrCloseIncomplete` names both closes that reached their bound

Date: 2026-12-03 · Status: **accepted**, 2026-12-03. Public API, on the ruling of Scott, in session, 2026-12-03, recorded on [#657](https://github.com/scttfrdmn/burroughs/issues/657) (option A): *"The core `Instance` gains them: it has no `Close` today."* The ruling decided that the surface exists, and it left its form to the actor: *"Signatures are the actor's"*. So the signatures, the sentinels, the after-`Close` table and the concurrency statement below are the actor's, written here before the code. An in-session ruling has no citation beyond its record, so the commits resting on it are `Ratio-Class: carried`. **No contract text changes.** No stamped ADR is reversed: the engine semantics of ADR 0069, ADR 0071 and ADR 0074 are forwarded unchanged, and the one engine behaviour that changes, `Instance.Global` refusing after `Close`, is ADR 0069's own obligation. Filed against [#1477](https://github.com/scttfrdmn/burroughs/issues/1477), row A1 of the v0.18.0 plan ([#1480](https://github.com/scttfrdmn/burroughs/issues/1480)).

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

**The public `Instance` has no lifecycle.** `burroughs.go`'s `Instance` wraps an `*interp.Instance` and forwards five methods: `Decline`, `Deferred`, `Exports`, `Call` and `Global`. The engine's `Close`, `Fault`, `Stop` and `Resume` (`internal/interp`: `Instance.Close`, `Instance.Fault`, `Instance.Stop`, `Instance.Resume`) cannot be reached from outside the module, and the engine instance behind a public one is never closed. An embedder cannot end a `Call` that runs for ever, and cannot pause one.

**What the core `Instance` has to stop and shut down.** `Config.Instantiate` links nothing ([ADR 0029](0029-the-public-boundary-run-on-a-validated-path-decline-as-a-third-outcome-and-a-value-that-converts.md), decision 3), and a module that imports anything, the spawn door included, is refused as `ErrUnlinkable` ([ADR 0082](0082-instantiate-refuses-unresolved-imports-at-link-and-surfaces-the-failure-as-a-typed-link-error-not-a-trap.md)). So no core `Instance` has a thread its guest started. Its only agent is the one every `Call` runs on, and what `Stop` and `Close` reach is a `Call` in flight. #657's other capabilities, join and a thread's identity, have no subject here; they are the WASI preview-1 handle's (row A2). Fault has a subject only in principle, and the Choice says how it is still offered.

**ADR 0069's obligation.** Its Consequences: *"A `Close`d instance is a new terminal state in a type that previously had none, and every public method that would touch guest state after it must say what it does."* Read from the code, the engine methods the public ones forward to do this after `Close`:

| engine method | after `Close` |
| --- | --- |
| `Invoke` | `ErrClosed` (`invokeIndex`'s `world.isClosed` check) |
| `Global` | **reads the value**: it has no check |
| `Stop` | `ErrClosed` |
| `Resume` | a no-op: `world.resume` is nil |
| `Fault` | answers: the fault slot is never dropped |
| `Close` | nil, once the instance is quiet |

`Global` is the one row that disagrees with `Invoke` about a closed instance.

**The errors would cross unnamed.** `publicError` re-channels an engine trap to `*Trap` and the engine's unsupported sentinels to `ErrUnsupported`, and passes everything else through. Every lifecycle error (`ErrClosed`, `ErrTerminated`, `ErrStopDeadline`, `ErrCloseDeadline`) is an `internal/interp` identity no caller can name, so `burroughs run`'s `exitCode` would answer 1 for each. `Stop`'s refusal of a second round is an unnamed `errors.New`, which nothing can match. And `publicError` `errors.As`es the trap inside an `ErrThreadFault`, dropping the sentinel whose own doc says it exists so that an embedder does not attribute a spawned thread's trap to its own call. That is grave [#1475](https://github.com/scttfrdmn/burroughs/issues/1475)'s second half, and it needs a public `ErrThreadFault` to map onto.

## Options

**(a) Forward the engine's methods with the engine's signatures, and re-channel each error onto a sentinel this package exports.** *Cost*: six new exported sentinels, and a mapping in `publicError` that has to be kept in step with the engine's set.

**(b) Take a `context.Context` (`Close(ctx)`, `Stop(ctx)`).** Go's idiom for a bounded wait. *Cost*: `Stop`'s bound is §3 SP-1's *"bounded, configurable interval"*, already a duration in the engine, and `Close`'s bound is an engine constant on its own stated argument (`closeQuiesceInterval`: *"A configurable form is a later decision if an embedder asks for one"*). A context would be a second bound beside each, with two expiries to report. `Component.Close` takes none.

**(c) Export the engine's sentinels by alias** (`var ErrClosed = interp.ErrClosed`). One identity, no mapping. *Cost*: the engine's text becomes public text. `interp.ErrClosed` reads `instance is closed` with no package prefix, and `ErrStopInProgress` reads *"spawn refused while a stop is in progress"*, which is wrong for `Stop`'s own refusal. Every engine rewording would be a public change. No other public sentinel is an alias: `ErrUnlinkable` is its own value and wraps `interp.ErrLinkFailed`.

**(d) Fault as a callback supplied at `Instantiate`** (#657's question 3). *Cost*: a second shape for one clause, on a type where the clause has no subject.

## Choice

**(a).** (b) stays addable as a `StopContext` without a break if an embedder asks. (c) would publish the engine's wording. (d) is the handle's question, and A2 answers it there.

### 1. The signatures

```go
func (in *Instance) Close() error
func (in *Instance) Fault() error
func (in *Instance) Stop(deadline time.Duration) error
func (in *Instance) Resume()
```

- **`Close`** is terminal: contract §5 H-3's shutdown and §2 T-5.4's. A `Call` in flight is ended at its next safepoint and returns `ErrTerminated`. `Close` waits for the instance to fall quiet, under the engine's bound (`closeQuiesceInterval`), and returns `ErrCloseIncomplete` if it does not, naming what is still running. A second `Close` returns nil once the instance is quiet. A stop in progress is absorbed: its parked callers are released to end.
- **`Stop`** is contract §3 SP-1's host request. It returns nil when no `Call` is executing guest code, and `ErrStopDeadline` when `deadline` expired first. **On either outcome the instance is stopped and `Resume` is owed**, as the engine's own doc says. A `Call` made while the instance is stopped parks at its first safepoint until `Resume`. A `Stop` while a round is in effect returns `ErrStopInProgress` and leaves that round alone. After `Close` it returns `ErrClosed`.
- **`Resume`** releases a stop. Without a round in effect, and after `Close`, it is a no-op. It returns nothing, as the engine's does, because after `ErrStopDeadline` the right next call is `Resume` either way.
- **`Fault`** is contract §2 T-5.3's retrieval channel: the first trap that ended a thread the guest started, as `ErrThreadFault` wrapping a `*Trap`, or nil. **It is documented as always nil on a core `Instance`, with the reason**: no core `Instance` has such a thread (ADR 0029 decision 3, ADR 0082). It forwards to the engine's `Fault` rather than returning a literal nil, so the doc and the behaviour cannot come apart if a spawning path ever reaches this type.

### 2. The sentinels

Six are exported, each its own value, wrapping the engine's error so the engine's text still says which thread or which round:

| sentinel | engine source | who produces it on a core `Instance` |
| --- | --- | --- |
| `ErrThreadFault` | `interp.ErrThreadFault` | nothing reachable (no guest-started thread); A2's handle |
| `ErrTerminated` | `interp.ErrTerminated` | a `Call` that `Close` ended |
| `ErrClosed` | `interp.ErrClosed` | `Call`, `Global` and `Stop` after `Close` |
| `ErrStopDeadline` | `interp.ErrStopDeadline` | `Stop` |
| `ErrStopInProgress` | `interp.ErrStopInProgress` | `Stop` while a round is in effect |
| `ErrUnknownThread` | `interp.ErrUnknownThread`, `interp.ErrNotSpawned` | nothing; A2's `Join` |

`ErrUnknownThread` has no producer here. It is exported now because `cmd/burroughs`'s exit-code taxonomy derives its domain from the package's declarations (`TestExitCodesCoverEveryPublicSentinel`), so its code is decided once, with the others, rather than in the handle's slice. `ErrNotSpawned` joins it: a `Join` on the instance's own thread is a request about a thread the instance cannot answer for, and an embedder has no different action to take for it.

**`ErrCloseIncomplete` is widened, not joined by a seventh.** It named a `Component.Close` that reached its bound with calls still cancelling. A core `Instance`'s `Close` reaching its bound (`interp.ErrCloseDeadline`) answers the same question, *did Close finish*, with the same answer, so it is the same sentinel. Its text is unchanged; its doc names both.

**`ErrClosed` is not `ErrComponentClosed`**, and neither is renamed. A published sentinel is not withdrawn for symmetry, and the two name different types. They share exit 8.

### 3. `publicError`'s order

1. `interp.ErrThreadFault` → `ErrThreadFault` wrapping a `*Trap` (or the engine's error, if the fault was not a trap). **Ahead of the bare trap arm**, which would otherwise absorb it: #1475's second half.
2. `*interp.Trap` → `*Trap`.
3. `interp.ErrUnsupported`, `interp.ErrUnsupportedOp` → `ErrUnsupported`.
4. `ErrClosed`, `ErrTerminated`, `ErrStopDeadline` and `ErrStopInProgress` → their public twins; `interp.ErrCloseDeadline` → `ErrCloseIncomplete`; `interp.ErrUnknownThread` and `interp.ErrNotSpawned` → `ErrUnknownThread`.
5. Anything else travels unchanged, as before.

### 4. Two engine changes, both minimal

- **`interp.Instance.Global` refuses with `ErrClosed` after `Close`**, checked before the boundary crossing, as `invokeIndex` checks. Its only non-test caller is the public `Global`.
- **`interp.Instance.Stop`'s refusal of a second round wraps `ErrStopInProgress`.** Row W0 ([#1476](https://github.com/scttfrdmn/burroughs/issues/1476)) makes the same wrap in its own slice, and widens that sentinel's doc and text from a spawn's refusal to a round in progress. The two are reconciled at rebase. This slice changes the wrap only.

### 5. After `Close`

| public method | after `Close` |
| --- | --- |
| `Call` | `ErrClosed` |
| `Global` | `ErrClosed` |
| `Stop` | `ErrClosed` |
| `Resume` | a no-op |
| `Fault` | answers as before: nil on a core `Instance` |
| `Close` | nil |
| `Exports`, `Decline`, `Deferred` | answer as before. They read the module and its load, not guest state. |

### 6. Concurrency

**`Close`, `Fault`, `Stop` and `Resume` are safe from any goroutine, concurrently with a `Call`.** That is what they are for: a `Call` that runs for ever is ended or paused from another goroutine. Each takes the engine's `world.mu` and nothing else of the caller's.

**Whether two `Call`s may run at once on one `Instance` stays undecided**, and the doc says so. The engine admits it (`global.num` is atomic because *"`Invoke` is an exported method on `*Instance` that two goroutines may call at once"*, `internal/interp`'s `global`), but the public doc has never promised it, and a promise is public API this record does not take. `internal/testenv`'s `TestEveryEngineGoroutineIsAtASiteADecisionAuthorises` paragraph that says `Instance` *"carries no concurrency contract"* is narrowed to that question.

### 7. The CLI's exit codes

| sentinel | code | why |
| --- | --- | --- |
| `ErrThreadFault` | 4 | a trap; the module executed correctly and the program went wrong |
| `ErrTerminated` | 7 | `ErrCancelled`'s: the module ran correctly and the invoker ended it |
| `ErrClosed` | 8 | `ErrComponentClosed`'s: a call on a closed instance, the invoker's mistake |
| `ErrCloseIncomplete` | 9 | unchanged, and now both closes |
| `ErrStopDeadline` | **10**, new | a stop the guest did not reach in time; neither the invoker's mistake nor a trap |
| `ErrStopInProgress`, `ErrUnknownThread` | **11**, new | a request the instance's state refused: the invoker's sequencing |

None is reachable from `burroughs run`, which neither closes early nor stops, as 7–9 are not today. They exist because the taxonomy's domain is the package's sentinels.

## Consequences

- **`Call`'s success path is unchanged**: no check is added to it. `Global` gains one `world.mu` acquisition, the check `invokeIndex` already pays per call. A janus A/B is the chair's.
- **An embedder who never calls `Close` loses nothing**, as before. `Close` is how a `Call` in flight is ended, not a release a core `Instance` needs.
- **#1475's second half lands here**, with the sentinel it needed.
- **Witnesses, with their neuters pre-registered:**
  - `TestCloseEndsACallInFlightAndRefusesTheNext`: a spinner sets `$started` and loops; once `Global("started")` reads 1, `Close` ends the `Call` with `ErrTerminated`, the next `Call` and `Global` return `ErrClosed`, and a second `Close` returns nil. *Neuter*: `Close` forwards nothing, and the hang guard fails with *"Close did not end the Call in flight (T-5.4)"*.
  - `TestStopHoldsACallAndResumeReleasesIt`: `Stop` returns nil, a second `Stop` returns `ErrStopInProgress`, the counter global reads the same twice while stopped, and after `Resume` it advances. *Neuters*: `Stop` as a no-op, and the second `Stop` returns nil; `Resume` as a no-op, and the hang guard fails waiting for the counter.
  - `TestAnInstanceAnswersEveryMethodAfterClose`: §5's table, row by row. *Neuter*: the engine `Global`'s closed check removed, and the `Global` row reads a value.
  - `TestACoreInstanceReportsASpawnedThreadsTrapAsAThreadFault` (package-internal, because no public path spawns on a core `Instance`): a thread started through the engine traps, and `Call` and `Fault` both return `ErrThreadFault` wrapping a `*Trap`. *Neuter*: `publicError`'s `ErrThreadFault` arm removed, and the `Call` reads a bare `*Trap`.
  - `TestExitCodesCoverEveryPublicSentinel` and `TestREADMEDocumentsEveryExitCode` fail when the sentinels land and before the codes do.

## Not decided here

- Two `Call`s at once on one `Instance`.
- `Join`, a thread's public identity, and whether a fault is a method or a callback: the handle's (A2, #657).
- A context-taking `Stop` or `Close`.
