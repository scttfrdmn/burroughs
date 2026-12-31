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
