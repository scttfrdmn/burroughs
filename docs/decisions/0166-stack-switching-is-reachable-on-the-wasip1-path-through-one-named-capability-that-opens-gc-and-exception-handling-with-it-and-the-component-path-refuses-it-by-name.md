# 0166 — Stack switching is reachable on the wasip1 path through one named capability that opens GC and exception handling with it, and the component path refuses it by name

Date: 2026-12-10 · Status: **accepted** on Scott's answer 2 of 2026-12-10, *"One Feature"*, given in session in plan mode on the v0.20.0 plan and recorded on [#1570](https://github.com/scttfrdmn/burroughs/issues/1570) by the actor it was given to, so it has no independent provenance (*a `Status:` field is a citation to an approval*, [the law](../laws/decisions-and-thesis.md#a-status-field-is-a-citation-to-an-approval-and-approvals-are-artifacts-with-provenance)). This is public API surface, so the shape is his. The spellings below are the actor's, as on #657 (#331). Row A1 ([#1571](https://github.com/scttfrdmn/burroughs/issues/1571)); implemented by A2 ([#1572](https://github.com/scttfrdmn/burroughs/issues/1572)). Extends [ADR 0088](0088-the-component-path-takes-a-caller-supplied-capability-set-the-engines-first-such-surface.md)'s capability set.

## Context

`gate:stack-switching` landed in v0.19.0 off by default and internal only. Ruling 2 on [#1517](https://github.com/scttfrdmn/burroughs/issues/1517) reads: *"public reach is decided when a consumer (the fork) needs it"* ([ADR 0163](0163-stack-switching-decodes-validates-and-reads-as-text-behind-an-internal-gate-and-the-interpreter-declines-its-seven-instructions-by-name-until-e1.md)).

**The consumer exists now.** G1 ([#1533](https://github.com/scttfrdmn/burroughs/issues/1533)) found that Go's wasm goroutine switch can park through `switch`. The v0.20.0 plan (#1570) builds that in the Phase 4 fork, whose guests are `wasip1` commands, under GOEXPERIMENT `burroughsswitch`.

**Today, no public door admits such a guest:**
- `type Feature string` has one constant, `FeatureThreads` (`component.go`).
- `resolveFeatures` refuses any other name as `ErrUnsupported`. It serves both `ComponentConfig` and `WASIP1Config`.
- So `WASIP1Config.Run` decodes a stack-switching module under `DefaultFeatures()` and refuses it as `ErrGated`. `burroughs run` exits 6 with *"proposal gate is off in this build: stack switching"*.

**A stack-switching module needs two other gates** (ADR 0163 (a)):
- **GC,** for the `(ref ht)` / `(ref null ht)` prefix: `(ref $ct)` on `cont.new`'s result, and `(ref null $ct)` on every `resume`'s operand and in the fork's contref table.
- **Exception handling,** for the tag section that `suspend`, `switch` and every handler clause name.

ADR 0163 (a) keeps the three gates independent on purpose, and `TestStackSwitchingGatesHoldEachOtherApart` witnesses it. GC is one bool, so the reference prefix cannot be opened without the rest of GC's region.

## Options and decision

Scott chose among three on 2026-12-10:
1. one `FeatureStackSwitching`, wasip1 only, opening the two gates it needs with it;
2. three Features, `FeatureGC`, `FeatureExceptions` and `FeatureStackSwitching`;
3. an operator's opt-in, `BURROUGHS_STACK_SWITCHING=1`, like `gate:cm-shared-memory`'s.

**He chose 1.** It is ADR 0088's shape: one capability for one real consumer, with the contents guest-driven.

**The decision:**
- **`FeatureStackSwitching Feature = "stack-switching"`.** On the wasip1 path, `resolveFeatures` sets `StackSwitching`, `GC` and `EH` on top of `DefaultFeatures()`. The decoder copies `StackSwitching` onto the module, which is the one gate fact the validator reads. The interpreter runs what the decoder admits.
- **The component path refuses it by name,** as `ErrUnsupported`, naming the capability and the path. `resolveFeatures` takes the caller's path for this. The reason is ADR 0164 (f)'s open question: an async lower's later realloc runs on its caller's stack after the adapter returns, and *"public reach for the gate reopens the question"*. On the wasip1 path no lower exists, so the question does not arise. On the component path it would.
- **It reaches every wasip1 surface that takes a capability set:**
  - `WASIP1Config.Run` and `WASIP1Config.Start`;
  - `WASIP1Config.IsCommand`, which decodes under the config's capabilities;
  - `burroughs run --features=stack-switching`.

  The package-level `IsWASIP1Command` keeps the default set, as it does for every capability.
- **The CLI's gated hint names both capabilities.** It read *"name the capability: --features=threads"* for every gated module, which cannot work for a stack-switching guest. It now names each capability this build recognizes. A test ties the hint to the constants, so a new capability cannot be left out of it.

**Not decided here:**
- **Any flip.** `DefaultFeatures()` does not move, and every lane's board stays as v0.19.0 left it. Each flip is its own later stamp event, and GC's and EH's come before stack switching's (ADR 0163).
- **Core `Config.Instantiate`.** It takes no capability set (`burroughs.go`), and this record adds none.
- **The component path,** until ADR 0164 (f)'s question is answered.
- **GC or exception handling as capabilities of their own.** Each is reachable only as this capability's side effect.

## Consequences

- **A wasip1 guest that supplies the capability gets all of GC's region and all of exception handling,** not only the parts a stack-switching module needs. That is the cost of GC being one bool. #1138's limit applies: `array.new*`'s backing allocation is not polled, so a `Stop` can exceed 1 ms on a large array. The release block's Known limits say both.
- **The fork's contref table is an ordinary instance table.** Every agent of a wasip1 instance reaches it, because agents share their instance (ADR 0164 (i)). No shared table is admitted, and `ErrSharedTable` is unchanged.
- **`gate:stack-switching` stays off by default.** `TestDefaultGatePolicyIsPinnedGateByGateWithItsStamp`'s off-row and `TestEachDefaultOffGateOnItsOwnLane`'s off-board row are unchanged. This is a capability an embedder supplies, not a flip (ADR 0088: *"an embedder saying what their artifact needs, not a gate flipping"*).
- **The phase paragraph's *"internal only"* becomes false in A2's PR.** That PR updates it, together with the README's reach sentence.

## Witnesses (A2)

Each is run with its neuter, and the neuter is recorded at the witness's site:
- a WAT `wasip1` command that `suspend`s and `resume`s prints its expected output through `WASIP1Config.Run` with the capability, and is `ErrGated` naming stack switching without it;
- `ComponentConfig` refuses the capability by name;
- `burroughs run --features=stack-switching` runs the same command and exits 0, and exits 6 without the flag;
- the gated hint names every capability constant.
