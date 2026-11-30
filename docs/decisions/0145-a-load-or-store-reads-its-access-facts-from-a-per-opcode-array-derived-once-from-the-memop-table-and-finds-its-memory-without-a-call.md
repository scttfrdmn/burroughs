# 0145 — A load or store reads its access facts from a per-opcode array derived once from the memop table, and finds its memory without a call

Date: 2026-11-29 · Status: **accepted**, 2026-11-29, in the slice. Everything here is an engine mechanism inside `internal/interp`: no contract text changes, no public surface is added, and no stamped ADR is reversed (argued under *What this does not reverse*), so by the #647 review (*"Report decisions taken, not rulings requested. Escalate only for: contract (§) text, public API surface, reversing a stamped ADR"*) it is decided here and reported as a decision taken. The record is the actor's, so commits resting on it are `Ratio-Class: carried`. Filed against [#1436](https://github.com/scttfrdmn/burroughs/issues/1436), E5 of the v0.17.0 plan ([#1422](https://github.com/scttfrdmn/burroughs/issues/1422)), scoped by R1's ranking on [#1423](https://github.com/scttfrdmn/burroughs/issues/1423).

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

R1's profiles on janus put **50.4% of C4's request sum in guest computation**, and 95–99% of `/big`'s and `/proxy`'s samples in the interpreter. Inside the loop, the first cost R1 names is that **`memAccess` looks its opcode up in a map on every load and store** (`internal/interp/memory.go`, `memAccess`: `memops[ins.Op]`), at 3–7% of samples, and in `/proxy` it is 69% of `mapaccess2_fast32`.

**What the lookup answers never changes.** `memops` (`internal/interp/memop.go`) is 23 rows, one per opcode of the 0x28–0x3e family, each a width, a signedness and a slot type. They are facts about the opcode. No module, instance or memory changes them, and the map is filled before `main` runs.

**The second per-access lookup is a call.** `memAccess` resolves the instruction's memory through `Instance.memoryFor`, which `go build -gcflags=-m=2` reports as not inlinable (cost 346 against a budget of 80, from its two `fmt.Errorf` arms). So every load and store calls it, and on amd64, whose Go ABI has no callee-saved registers, a call in the dispatch loop also spills and reloads what the loop holds. The answer is a slot of `in.mems`, which is filled at instantiation (`Instance.build`, and `InstantiateLinked` through `link`) and not written afterwards.

**How many accesses there are.** A throwaway counter on the dispatch loop, in a scratch copy of the tree that was never committed, counted each request's instructions by opcode (darwin/arm64; a count, not a timing, so the platform does not enter it):

| row | instructions per request | loads and stores | share |
|---|---|---|---|
| `ServeP3svcRoute/route=proxy` | 28.4 M | about 2.0 M | about 7% |
| `ServeBigBody/fixture=p3svc` | 82.1 M | about 3.1 M | about 3.8% |
| `ServeBigBody/fixture=p3serve` | 113.5 M | 4.2 M | 3.7% |

`/proxy` is mostly 64-bit loads (`i64.load`, `i64.load32_u`). `p3svc`'s `/big` is `i64.load8_u` and `i64.store8`, and `p3serve`'s is `i32.store8`.

## Options

### Where the access facts come from

1. **A per-opcode array, derived once at package init from `memops`.** `memAccess` indexes it by `ins.Op - 0x28`, one subtraction, one compare and one load from a 23-entry table that stays in cache. *For:* no hashing, no probe and no call; the table holds the same facts as the map, read from it rather than transcribed; it is correct for every `binary.Instr` however it was built, because it is keyed by the opcode the instruction already carries; nothing is written after init. *Costs:* a second copy of 23 rows, whose agreement with the first is a claim that needs a witness.
2. **The facts in the internal form, filled at decode.** `binary.Instr` has three bytes of padding after `Prefix`, so a byte naming the memop row fits without growing the instruction (ADR 0002's fixed width). *Costs:* the decoder would carry the interpreter's memop rows, which are `internal/interp`'s representation; every producer of an `Instr` would have to fill it, and one that did not (a test's hand-built body, a fuzz mutation of a decoded one) would read the zero row, so `memAccess` would still need option 1's table as its fallback; and decoded-form golden tests would change. The facts are a function of the opcode alone, so storing them per instruction buys nothing over option 1. The decoded module is also shared by every instance (ADR 0141), which this option would respect, but option 1 never touches the module at all.
3. **One switch arm per opcode**, each calling an access whose width and signedness are constants. *Costs:* memop.go's own header rules it out, *"a table rather than 23 switch arms, because the facts are exactly what a hand-written switch gets wrong silently"*: an accept-direction defect the suite scores green (contract §9 G-3).
4. **Keep the map.** The cost R1 measured.

### How the memory is found

- **(a) An inlinable slot read at the access, falling back to `memoryFor` when the slot is out of range or empty.** *For:* one bounds check and one load where there was a call. `memoryFor` stays the only place that turns a bad index into an error, and the fallback reaches it exactly when it would have returned one.
- **(b) Make `memoryFor` itself inlinable** by moving its two error arms out. *Costs:* it takes the `what` string that names the error's subject, and with the fallback call its cost is 93 (measured with `-m=2`), still over the budget.
- **(c) Resolve the memory at decode.** *Costs:* the memory is an instance's, so the decoded form, which ADR 0141 shares across instances, cannot hold it.

## Choice

**Option 1 and (a).**

- **The table is derived, not transcribed.** `memopByOp` is filled at package init by ranging over `memops`, so `memops` stays the single authority whose rows `TestMemopTableAgreesWithMnemonics` checks against the generated opcode table's mnemonics. A row absent from the map is the zero row, whose width is 0, and `memAccess` answers it as it answered a missing key: `unsupported(ins)`. A load or store family opcode is never 0 bytes wide, so the zero width is unambiguous.
- **`memAt`** is the slot read: `in.mems[idx]` when `idx` is in range, nil otherwise. `memAccess` calls `memoryFor` only on nil, so a filled slot is returned without a call, and an empty or out-of-range one gets `memoryFor`'s error unchanged.
- **No other site changes.** The bulk, SIMD and atomic families keep `memoryFor`; R1's profile names `memAccess` only, and they are not in these rows.

### Why this direction

**Contract §0's partisanship, on §1's workload.** A Go guest serving a request runs its own code in the interpreter, and its loads and stores are the 4–7% of instructions above, each paying a hash probe and a call for facts fixed before the program started. The direction is ADR 0002's: work that does not depend on the instruction's occurrence moves off the per-occurrence path. Here it moves to package init, which is earlier than decode and costs a 23-row loop once per process.

## What this does not reverse

- **ADR 0053's table** stays the authority, unchanged in content; the array is read from it.
- **ADR 0054** is untouched: the aligned accesses are still atomic, on the address already resolved. This record changes how the width is found, not what is done with it.
- **ADR 0141**'s *"nothing writes after load"* holds: the array is written once, at package init, before any module exists.

## Consequences

- **A load or store costs no map lookup and no `memoryFor` call** when its memory slot is filled, which is every access of a validated, instantiated module.
- **Two witnesses, each with its neuter run:**
  - an equivalence test of the array against the map it was derived from, over every opcode from 0 to 0x1ff and the extremes of `uint32`, comparing presence and every field;
  - an equivalence test of `memAt` against `memoryFor` on an instance with a filled memory, an unsupplied import slot and indices past the end.
- **Named limit:** the array and the map can only disagree if the derivation is wrong, and the first witness is what says it is not.

## Forecast, written before the numbers exist

The measured A/B is taken on janus outside this slice, on R1's rows in pueue's `measured` group, against main at 09170b69. The slice's own benchmark is local and unmeasured and decides nothing here. Registered here, for this ADR's implementation alone:

1. **`ServeP3svcRoute/route=proxy`'s sec/op falls by at least 2%**, by benchstat at p < 0.05. The expectation is 3–8%: R1's 3–7% for the lookup, plus the call.
2. **`ServeBigBody`'s sec/op falls by at least 1% on both fixtures**, p < 0.05, expected 2–5%.
3. **`/proxy` falls by more than either BigBody row**, because its share of instructions that are loads or stores is about twice theirs. If it does not, the attribution above is wrong, and the report says so.
4. **No Serve row's sec/op rises by more than 2%**, p < 0.05.
5. **B/op and allocs/op do not move:** the map lookup allocated nothing.

A forecast beaten by more than its margin is still a finding about the attribution, and is said so.

## Rollback

Revert the implementation commit: `memAccess` returns to `memops[ins.Op]` and `memoryFor`. Nothing outside `internal/interp` reads the array or `memAt`.
