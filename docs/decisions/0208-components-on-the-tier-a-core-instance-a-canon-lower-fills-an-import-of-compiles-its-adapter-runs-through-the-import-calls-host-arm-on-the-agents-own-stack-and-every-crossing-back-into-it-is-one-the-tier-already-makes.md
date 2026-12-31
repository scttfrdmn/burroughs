# 0208 — components on the tier: a core instance a canon lower fills an import of compiles, its adapter runs through the import call's host arm on the agent's own stack, and every crossing back into it is one the tier already makes

Date: 2026-12-30 · Status: **accepted**, as C1 of the v0.27.0 plan
([#1933](https://github.com/scttfrdmn/burroughs/issues/1933), row
[#1939](https://github.com/scttfrdmn/burroughs/issues/1939)). Scott approved that plan in plan mode on 2026-12-30,
with two answers: *"All four tracks"* and *"Issues under #1931"*. The plan's C1 reads: *"the `canon import` becomes
an import exit into `callAdapter`, on the agent's interpreter stack"*.
- **Provenance:** the approval was given in plan mode and has no comment to cite, so commits resting on it are
  `Ratio-Class: carried`.
- **What it does not touch:** no contract text, no public symbol, no default, and no gate's default. The tier stays
  behind the `burroughs_compiler` build tag, off (ADR 0203). No stamped ADR is reversed. The rules of ADR 0204 and
  ADR 0207 hold.

## Context

**Every census requirement witness runs a component** (H0, #1935). Each component has three core modules:
- **m0, the Go program.** It runs through canon imports: wasip3's functions, and on the threaded profile
  `burroughs:threads/spawn@0.1.0`.
- **m1, wit-component's shim,** which exports its `$imports` table.
- **m2, its fixup,** which imports that table and fills it.

**`tierInit` declines m0 before anything is compiled** (`canon import`, 0204, Amendment 1, item 7). The shim and the
fixup decline on their own, as `exported table` and `imported table`.

0204 declined components as scope: *"components, whose canonical ABI calls the interpreter's core instances"*, and
*"the next plan's"*. What the mechanism already has:
- **A compiled call's import call** (`tierHost.CallImport`) pushes the arguments on the agent's stack, then runs a host
  callee through `funcTarget.runHost`. For a canon lower, `runHost` is `callAdapter`. So the adapter would run on the
  stack, and with the depth, it runs on in the interpreter.
- **`callAdapter`** pops its arguments from that stack, lends a scoped binding's window from it (ADR 0144), and builds
  its `CanonCaller` from the agent's thread.
- **Its realloc** is one of the seven crossings into a compiled instance (0204, Amendment 1, item 4), and counts
  itself a nested driver (item 5).
- **A lifted export's call,** including an async lift's callback loop, enters the instance through `invoke` or
  `invokeIndex`, which run a compiled instance's function on its tier.
- **A canon built-in that blocks** (`waitable-set.wait`) blocks inside `CanonCaller.Blocking`, which marks the thread
  blocked (§5 H-1). The compiled frames below it are on the call's own stack, a Go heap slice, so a blocked Go frame
  over them is an ordinary blocked goroutine.

## Options

1. **Keep the decline.** Declined: X cannot be read without it.
2. **A tier-side adapter:** lower the canonical ABI into compiled code. Declined. It would be a second canonical ABI,
   and the interpreter's would stop being its oracle.
3. **Chosen: lift the decline, and run the adapter through the import call's host arm,** as it is. The adapter runs on
   the agent's stack, with the depth compiled code counted.
   - Its errors come back through `CallImport` unchanged: a trap as `ErrHostTrap`, a canon refusal as itself.
   - The unshared memory is rebound after the call, as after every import call. A shared memory's binding is live
     (ADR 0207).

## What stays declined
- **The shim and the fixup,** by their own reasons. They are tiny and run on the interpreter, and m0's calls into them
  are import calls into another instance.
- **The stackful arm** of an async lift, which the interpreter declines too.
- **A suspend over a compiled frame** stays refused as unhandled (0204, Amendment 1, item 5).

## Witnesses, each failing under its neuter

| Witness | Neuter |
|---|---|
| each of the census's 7 requirement witnesses runs with a compiled-instance count above 0 for its m0, on both `wasip3` profiles | the decline restored: the count reads 0 |
| a canon lower's realloc re-enters the compiled instance that called it, and the lowered value reads back | `CallImport` runs the adapter on a fresh stack, so its scoped window is not the arguments |
| an async lift's callback runs on the tier, and its `task.return` reaches the caller | (output compared) |
| the component-model and WASI 0.3 lanes under the tag read what they read untagged | (the lanes' own seeded neuters) |

## Consequences
- **C2 (#1940)** lifts the decline after H3 (#1938), because the threaded profile spawns through the component door,
  and every m0 uses atomics (H0).
- **`reachFloor`** is re-based exactly, per ISA.
- **The owned pipeline's contract family (#1948)** moves H-4 and R-1 to R-5 from *none* to a witness on the tier
  once C2 lands.

## Amendment 1: what C2 found

Recorded with C2's implementation (#1940). No choice above changes.

1. **The fixup declines as `no function`, not `imported table`.** adapt asks whether a module defines a function
   before it asks about tables, and the fixup defines none. The Context's *"as `exported table` and `imported
   table`"* names the second reason wrongly. The reach witness accepts exactly `exported table` and `no function`.
2. **The census witnesses run no callback loop.** The fork's Go programs lift `run` without `async`, so the table's
   third witness could not be met by them. It is met by four async callback lifts in the component package, run on
   the tier under the same reach check: `TestAnAsyncLiftsCallbackRunsOnTheTier`.
3. **The realloc witness's neuter, as run:** a fresh stack for the host arm leaves the adapter no arguments to read,
   and the call fails as an engine invariant. The table's *"so its scoped window is not the arguments"* describes a
   scoped binding. The witness's lower is not scoped, and the neuter fails it before any window is lent.
4. **`reachFloor` does not move.** No core-board module has an import a canon lower fills, so the consequence above
   names a re-base that has no subject.
5. **Five witnesses are pinned to the interpreter in a tagged build,** each for a premise the tier's speed or frame
   shape breaks, as #1923 pinned the tear controls:
   - the two run-slot result-store witnesses, whose guest's loop finished 1.3 ms after its resolve on the tier,
     against 48.7 ms on the interpreter, before the waits that sample it;
   - the two frame-record witnesses (ADR 0162): a compiled frame is not a record, which is S-3's *cannot* on #1948;
   - clause 3's (#1969), whose not-stopped arm verified 3 of 9 runs on the tier, two of them without this change.
6. **A decoded module compiles once, and every instance of it after the first shares that compile.** This was added
   because CI went red without it.
   - **The problem:** a serve pool makes each instance from one decoded component, and `tierInit` compiled its core
     modules again for each instance. Under the tag, `internal/component` grew from 231–264 s to 554–600 s across
     CI's three legs, and was killed at 600 s on macOS. `cmd/burroughs` grew from 124–155 s to 489–594 s.
   - **Where the cost was:** locally, three serve-pool witnesses carried 99 s of the package's 132 s of extra time.
     Each compile also mapped fresh code, and that mapping is never unmapped, so a pool that churns instances grew
     without bound.
   - **The change:** `compile.CompileShared` keeps each module's compile, keyed by a weak pointer to the module, and a
     cleanup on the module drops the entry. `Instance.Agent` already shared a compiled module between contexts.
   - **What stays the same:**
     - every call still counts its outcome, so `Counts` stays a count of instantiations and no floor moves;
     - `Compile` is not memoised, because a CPU feature's decline test compiles one module twice under different
       features.
   - **The local reading after the change:** 182.5 s tagged, against 156.4 s with the tier pinned off. This was taken
     on darwin/arm64 beside another project's test run, so it is not a measurement.
   - **Witnesses,** each failing under its neuter:
     - `TestAModuleInstantiatedTwiceCompilesOnce`: two instances share one compiled module and keep their own globals
       and memory;
     - `TestASharedCompileIsDroppedWithItsModule`: the entry goes with its module.
