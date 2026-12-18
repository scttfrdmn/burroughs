# 0186 — A cross-component callee's failure that is not a lawful end locks the store as a trap does, and the lock's text names a trap or a decline

Date: 2026-12-18 · Status: **accepted**, as D4 of the v0.23.0 plan ([#1731](https://github.com/scttfrdmn/burroughs/issues/1731), [#1750](https://github.com/scttfrdmn/burroughs/issues/1750)), repairing [#1717](https://github.com/scttfrdmn/burroughs/issues/1717). Scott approved that plan in plan mode on 2026-12-17. It requires an ADR before the code of each row that chooses a design. He answered D4's public-text question in the same session: *"Lock, widen the text"*. The plan names `cmd/burroughs`'s exit mapping as re-read for the new cause.

No contract text changes, no public symbol is added, and this record reverses no stamped ADR:
- `ErrInstanceLocked` keeps its identity, so `errors.Is` is unchanged. Its message and doc widen.
- [ADR 0136](0136-a-callee-resolves-its-caller-at-task-return-and-runs-on-to-its-exit-and-a-host-call-of-an-export-carries-an-own-each-way-through-a-table-of-its-own.md) was accepted in its own slice, with no stamp of Scott's. This record changes one consequence it states: *"A child that failed with no trap of its own (a park's bound, a refusal) still resolves the parent with no value, for which there is no ABI status."*
- [ADR 0105](0105-a-trap-locks-the-component-instance-and-every-later-call-is-refused-with-the-trap-because-the-pin-locks-the-store.md)'s lock stands, and gains a second kind of cause.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

A cross-component async call's adapter resolves the caller's subtask when the callee ends (`crossComponentResolve`). Two of its arms resolved it with `NoResolution`, RETURNED with nothing stored, which the reference has no ABI status for:
- **the callee's call failed, with no trap of its own** (`callErr`);
- **the callee's result did not lift** (`crossComponentValue`'s error).

#1717 found the first arm reached by an engine error. A5's arity defect made a callee fail with *"takes 5 arguments, got 1"*. Its caller asserted only RETURNED, and `async/cross-abi-calls:487` passed. A5 repaired that defect, so the hazard was latent.

**The census, re-run on D3's branch** over the component-model lane and the `internal/component`, `cmd/burroughs` and root packages (recorded on #1717, 2026-12-18), counted each arm's firings. The first arm had three classes, and the second had none:

| Class | Lane | Packages |
|---|---|---|
| `ErrCancelled` | 3 | 169 |
| `interp.ErrTerminated`: a Close at a safepoint (contract §2 T-5.4) | 2 | 17 |
| `interp.ErrClosed`: a callback not called (contract §5 H-3) | 4 | 5 |

**The second arm reaches a wrong answer.** It read every error as a refusal, and one of them is a trap. A `char` result outside the Unicode scalar values traps (def:convert_i32_to_char), in the sync path's flat lift. `cross-no-value.wasm`'s async-typed sync lift returns `0xd800`, and its caller read 21, RETURNED with nothing stored. wasmtime 49.0.3 traps *"invalid `char` bit pattern"*, 10 of 10.

## Options

- (a) **Lock the store with the failure, as a trap locks it** (ADR 0105). The caller's call ends with the lock's error, which wraps the failure, and a decline then reads `unsupported` by name. The cost is the lock's text, which says *"an earlier trap"*.
- (b) **Fail the caller's call directly with the callee's error,** with no lock. The subtask still needs a terminal state, and the ABI has none for this. The caller's guest code could also run on past it.
- (c) **Keep the arm, and hold it to the census.** A decline or engine error reaching it would fail a control rather than resolve. But a control sees only what the census runs, and the `char` row shows the arm is reachable outside it.

## Choice

**(a).**

### 1. A lawful end resolves with no value, and any other failure locks the store

`endsWithNoValue` names the lawful ends:
- a cancellation (`ErrCancelled`);
- a Close that ended the callee at a safepoint (`interp.ErrTerminated`);
- an instance closed before a callback was called (`interp.ErrClosed`);
- a parked Thread the wake ended (`errThreadKilled`);
- a store already locked (`ErrInstanceLocked`), whose first cause stands.

The first three are every class the census found. The other two are ends the store has already given its reason for.

`crossComponentResolve` resolves a lawful end with `NoResolution`, as before. Any other failure locks the store with that failure as its cause, and resolves nothing. That covers a decline by name and an engine error. The caller's lower, its waits and its built-ins then end with the lock's error (lockdown.go), as after a trap, so a caller is never handed a return with no value.

### 2. A result that does not lift locks the store

`crossComponentValue`'s error locks the store too, whether it is a trap the model makes there or a shape this engine declines by name (`ErrCrossComponentResult`). So the `char` row's caller ends with the lock over the lift's trap, as wasmtime's traps.

### 3. The lock's text names a trap or a decline, and a decline's lock is unsupported at the boundary

- **The engine's `ErrInstanceLocked`** reads *"component instance is locked: an earlier trap or decline ended it, and every later call is refused"*. The words *"and the reference refuses every later call"* go, since the reference has no declines.
- **The public `ErrInstanceLocked`** reads *"burroughs: the component instance is locked by an earlier trap or decline"*. Its doc says a decline locks it too.
- **A lockdown whose cause is no engine trap is mapped in one place** (`publicLocked`), from both `Component.Call` and a one-shot run (`publicRunTrap`). It wraps the public sentinel and the cause. A decline's cause wraps `ErrUnsupported` as well.
  - **The run path is newly mapped.** Before, a run's lockdown with no trap in it reached the host as the engine's own sentinel, which no code outside the module can name.
- **The CLI codes a lockdown by its cause.** Its lockdown arm already says *"the lockdown's cause is what a script acts on"*. A decline's lock exits `exitUnsupported`, because the `ErrUnsupported` arm precedes the lockdown's. A trap's lock still exits `exitTrap`.
  - Any lock whose error wraps `ErrUnsupported` moves with it, whatever set it. No CLI witness reads a lock set by a host function's decline, so that case is stated here rather than measured.

## Not taken

- **A seam that makes a real callee decline.** No fixture reaches the first arm with a decline or an engine error, and the census found none. So the rule is witnessed at its one site, with the failure handed in, and end to end only by the plan's neuter (below). A seam that forged a callee's failure would witness the seam.
- **Re-reading the lane's 33 locked rows.** Their cause is a host function's decline inside a guest's call, which already locked the store before this record, and their lane class is unchanged.

## Consequences

- **The witnesses:**
  - `TestACrossComponentResultThatDoesNotLiftLocksTheStore` runs `cross-no-value.wasm` against wasmtime's committed reading, 3 runs on fresh instances.
  - `TestACrossComponentCalleesDeclineLocksTheStore` hands `crossComponentResolve` each lawful end, which resolves with no value and leaves the store unlocked. It then hands a decline and an engine error, each of which locks the store and resolves nothing.
  - `TestADeclineLockIsUnsupportedAtTheBoundary` reads the public mapping, through `publicLocked` and `publicRunTrap`.
  - `TestALockADeclineSetExitsUnsupported` reads the CLI's codes.
- **`TestACrossComponentCallPastSixteenFlatParametersLowersThemIntoTheCallee`'s doc** says what its first neuter now reads.
- **A caller of a callee that declines** used to read RETURNED and run on. Now it ends with the lock, and so does every later call into the store. That is the cost, and the reason: the engine does not know what the callee would have answered.

## The build, as measured

On darwin/arm64 at go1.26.12:
- **The lanes:** the component-model lane is unchanged, at 1112 pass, 0 fail, 384 unsupported, 384 blocked and 1 nyi-fail. Its 33 locked rows keep their class, an unsupported form, under the new text. The WASI 0.3 lane is unchanged, at 53 pass and 2 mapped.
- **The packages:** `internal/component`, `cmd/burroughs` and the root package pass.
- **The plan's witness:** with A5's caller-side load neutered (bindCrossComponent's "no load" NEUTER), `async/cross-abi-calls:487` fails on the lane, reading the lock over its callee's arity error. Before this record, that neuter left it passing. The neutered lane read 1108 pass and 4 fail, the file's rows at lines 485, 487, 493 and 495. `cross-spill.wasm`'s `call-async5-a` ends with the lock, where it read 0.
- **Neuters, each named at its site:**
  - point 1, every failure resolved as a lawful end: the decline and engine-error rows resolve with no value and leave the store unlocked;
  - point 2, the value arm resolving with `NoResolution`: `bad-char` reads 21 again;
  - point 3, `publicLocked` wrapping `ErrInstanceLocked` alone: the two decline rows find no `ErrUnsupported`.

## Rollback

Revert the slice. The two arms resolve with `NoResolution` again, `bad-char` reads 21, and the lock's text names a trap alone.
