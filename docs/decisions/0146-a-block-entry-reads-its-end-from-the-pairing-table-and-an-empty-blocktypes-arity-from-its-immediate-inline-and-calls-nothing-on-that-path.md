# 0146 — A block entry reads its end from the pairing table and an empty blocktype's arity from its immediate, inline, and calls nothing on that path

Date: 2026-11-29 · Status: **accepted**, 2026-11-29, in the slice. Everything here is an engine mechanism inside `internal/interp`, plus one predicate exported from `internal/binary`, which no embedder can import. No contract text changes, no public surface is added, and no stamped ADR is reversed (argued under *What this does not reverse*), so by the #647 review (*"Report decisions taken, not rulings requested. Escalate only for: contract (§) text, public API surface, reversing a stamped ADR"*) it is decided here and reported as a decision taken. The record is the actor's, so commits resting on it are `Ratio-Class: carried`. Filed against [#1436](https://github.com/scttfrdmn/burroughs/issues/1436), E5 of the v0.17.0 plan ([#1422](https://github.com/scttfrdmn/burroughs/issues/1422)), scoped by R1's ranking on [#1423](https://github.com/scttfrdmn/burroughs/issues/1423). It follows [ADR 0145](0145-a-load-or-store-reads-its-access-facts-from-a-per-opcode-array-derived-once-from-the-memop-table-and-finds-its-memory-without-a-call.md), the slice's first mechanism.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

R1's second named cost inside the dispatch loop is that **every block entry pays `blockArity` and `endOf`, about 7% of `/big`'s samples on janus** ([#1423](https://github.com/scttfrdmn/burroughs/issues/1423)).

**A Go guest enters blocks more than it does anything else.** Go's wasm backend compiles a function as an outer `loop` around a nest of `block`s with a `br_table` at its centre, which dispatches on the function's resume point, so every jump in the Go program is a `br` to the outer loop, which re-enters the loop and every block of the nest. The throwaway counter of [ADR 0145](0145-a-load-or-store-reads-its-access-facts-from-a-per-opcode-array-derived-once-from-the-memop-table-and-finds-its-memory-without-a-call.md)'s context counted this per request (darwin/arm64; a count, so the platform does not enter it):

| row | instructions | `block` | `loop` | `if` | structural share | empty blocktype |
|---|---|---|---|---|---|---|
| `ServeBigBody/fixture=p3svc` | 82.1 M | 24.9 M | 2.08 M | 3.12 M | **36.6%** | all but 1 |
| `ServeP3svcRoute/route=proxy` | 28.4 M | 2.81 M | 0.20 M | 0.24 M | 11.4% | all but 1 |
| `ServeBigBody/fixture=p3serve` | 113.5 M | 0 | 4.20 M | 0 | 3.7% | all |

The last column is the point the design turns on: **every one of those entries but two has an empty blocktype.** The Go backend keeps its values in locals and declares no block results, and `p3serve`'s Rust loop declares none either. `p3serve`'s loop is re-entered on every iteration, since a branch to a loop lands on its header (`label.cont` is the header's own `pc`).

**What an entry pays, read from the amd64 code** (`GOOS=linux GOARCH=amd64 go build -gcflags=-S`, `runFrame`'s `opBlock, opLoop` arm on main at 09170b69):

- **a call to `endOf`.** The default lane's `endOf` (`internal/interp/ends_lazy.go`) is an index into the body's pairing table, and is not inlinable (cost 91, over the budget of 80, for its fallback call to `matchEnd`);
- **a call to `blockArity`** (`internal/interp/control.go`), which is not inlinable (cost 533), whose frame is 0xa0 bytes for its error arms, and whose empty-blocktype answer is one comparison;
- **around each call, the spills and reloads** a call costs in Go's ABI, which has no callee-saved registers: the arm reloads `body`, `ends` and `pc` from their slots to pass them and stores `end` back;
- and then the label's construction and push, which is the work the entry exists to do.

So **the resolution is already done before the entry runs**: the end is in the lane's table, built once per body ([ADR 0048](0048-the-pairing-table-lives-in-a-per-module-arena-reached-by-one-int32-on-func-because-the-per-function-field-dominates-a-measured-bill.md)'s 2026-09-30 flip), and an empty blocktype's arity is its immediate, which the decoder wrote. What the entry pays is two calls to read them.

## Options

### Where the end comes from

1. **The default lane's table, read inline at the arm.** Each lane supplies an inlinable `endAt(ends, pc)` that answers from its table or declines, and `endOf` is called only when it declines. In the table lanes (C, the default, and B) it is `endOf`'s own index; in the scan lane (A) and the memo lane (D) it always declines, so those lanes run exactly what they ran. *For:* one bounds check and one load where there was a call; `exec.go` stays byte-identical across the four lanes; no lane's table, publication or memory changes. *Costs:* the index rule is written twice per table lane (`endAt`, and `endOf`'s fallback), unless `endOf` reads it through `endAt`, which is the choice below.
2. **The end in the internal form, at decode.** *Costs:* this replaces the default pairing mechanism, which Scott stamped as a per-body table built on first entry (ADR 0048, 2026-09-30, after #136's decode-time table was declined on its +11.82% decode and +13.2% memory). Replacing it is a flip, and a flip is its own stamp-tier event (behaviour 4), not this slice's mechanism. And the internal form has no free word for it: `binary.Instr`'s three bytes of padding cannot hold an index, and a structural instruction's `Imm1` is its blocktype's second word, which `TestBlockTypeImm1IsFreeForStructuralOpcodes` asserts nothing else is staged into, so a third tenant there would be a new packing for every reader of the decoded form to agree on.
3. **Make `endOf` inlinable.** *Costs:* it cannot be, while it contains its fallback call; that call alone is 57 of the budget's 80.

### Where the arity comes from

- **(a) The empty blocktype answered from the immediate, inline, and every other form through `blockArity` as now.** A predicate in `internal/binary`, `IsEmptyBlockType(imm0)`, says whether `Imm0` is the empty form, so the packing rule stays in the package that writes it, as `blockArity`'s own comment requires. *For:* every structural entry in the three rows takes the inline path; the other forms are unchanged.
- **(b) Every form inline.** *Costs:* measured with `-gcflags=-m=2`, a fast path covering the empty, single-value and v128 forms through `binary.BlockType` costs 142, and one covering only the empty and four numeric forms costs 108; neither inlines, so either would be the call it replaces.
- **(c) Arity precomputed at decode into the internal form,** or per type at instantiation. *Costs:* the slot counts are the interpreter's representation (a v128 is two `st.num` slots, decision 0024), so the decoder would carry interp's rule; a per-instance table rebuilds a module fact per instance. Both buy the typed forms, which the rows above do not execute, so both are cost with no row to show for it.

### The label

- **Built once.** The arm builds a `label` for a block and, for a loop, builds a second one over it, which on amd64 zeroes the 72-byte label twice before the push copies it. Choosing the loop's three differing fields first and building one label is the same push.

## Choice

**Option 1, arity (a), and the label built once.**

- **`endAt`** is in each lane's file beside `endOf`. In lanes B and C, `endOf` answers from `endAt` and falls back to `matchEnd`, so the index rule is written once per lane. The arm calls `endOf` only when `endAt` declines, which in lanes B and C means a hand-built body or a header with no END, the two populations `endOf`'s comment already names, and in lanes A and D means always.
- **`binary.IsEmptyBlockType`** is `imm0 == blockTypeEmpty`. The `block`, `loop`, `if` and `try_table` arms leave all four counts zero when it holds and ask `blockArity` otherwise.
- **The `block`/`loop` label** takes its continuation and arities from the construct first and is pushed as one composite. `try_table` and `if` already build one.
- **Not changed:** the `if` arm's `elseOf`, which scans a false `if`'s then-arm to find its ELSE (about 3 instructions per false `if` in `p3svc`'s `/big`, so about 6.4 M scanned per request). It is not R1's named cost, and the table it would need is a change to the lanes' content.

### Why this direction

**Contract §0's partisanship, on §1's workload, and the shape is Go's own.** Go's backend re-enters a loop and a nest of untyped blocks on every jump, so a Go guest's block entry is its most frequent instruction, and its blocktype is the empty one. The direction is the one ADR 0002 set: what was resolved before the program ran is read, not derived again, on the per-occurrence path.

## What this does not reverse

- **ADR 0048's 2026-09-30 flip** chose the default lane's mechanism, a per-body table built on first entry, published once. Its table, its publication, its retention and its fallback are unchanged; what changes is that `runFrame` reads the table without a call. Lanes A, B and D keep their mechanisms, and lane B's `TestDecodedPairingTableAgreesWithTheScan` still checks the table `endAt` reads.
- **ADR 0002's amendment** declined the decode-time table; nothing here builds one.
- **Decision 0024's slot rule** stays in `countByArray`, reached through `blockArity` for every form that has a result.

## Consequences

- **An entry of an empty-typed block, loop, `if` or `try_table` calls nothing** to find its end or its arity, in the default lane. A typed blocktype calls `blockArity` as before.
- **Two witnesses, each with its neuter run:**
  - over every function of every module the spec corpus decodes, in the default lane: `endAt` on the table `frameEnds` builds answers exactly at the structural headers, and there with `matchEnd`'s END;
  - over every structural instruction of the same corpus, and over a synthetic row of every blocktype form: `IsEmptyBlockType` holds exactly where `binary.BlockType` reports the empty form, and there `blockArity` answers four zeros.
- **Named limits:** typed blocktypes still pay the call; a false `if` still scans its then-arm; and no control asserts that `endAt` stays inlinable, so a future edit that grows it past the budget would bring the call back with every test green. The amd64 assembly is where that is read.

## Forecast, written before the numbers exist

The measured A/B is taken on janus outside this slice, on R1's rows in pueue's `measured` group. Registered here, for this ADR's implementation against the commit before it (ADR 0145's implementation):

1. **`ServeBigBody/fixture=p3svc`'s sec/op falls by at least 5%**, p < 0.05. The expectation is 7–15%: R1's 7% is the two callees' own samples, and the calls' spills in `runFrame` are on top of it.
2. **`ServeP3svcRoute/route=proxy`'s falls by at least 1%**, p < 0.05, expected 2–5%, a third of `/big`'s structural share.
3. **`ServeBigBody/fixture=p3serve`'s falls by at least 0.5%**, p < 0.05, expected 1–3%, from its loop header alone.
4. **`/big` p3svc falls by more than either of the other two**, in the order of their structural shares. If it does not, the attribution above is wrong, and the report says so.
5. **No Serve row's sec/op rises by more than 2%**, p < 0.05, and **B/op and allocs/op do not move**.

A forecast beaten by more than its margin is still a finding about the attribution, and is said so.

## The build, as measured

On darwin/arm64, go1.26.11, in #1436's worktree, on ADR 0145's implementation. Every figure here is local; the benchmark readings are unmeasured, since they ran in no pueue `measured` group, and they are not results.

- **The amd64 code** of `runFrame`'s `opBlock, opLoop` arm, against main:
  - main set up seven argument registers, four of them from stack slots (`body`, `ends`, `pc`), to call `endOf`, stored `end` back, loaded three more words to call `blockArity`, and tested each call's error. `endOf`'s fast path was 19 instructions behind its call, with a stack-bound check and a frame, and `blockArity`'s empty answer about 25, in a 0x98-byte frame;
  - now the arm loads `ends.len` and `pc`, compares, loads the slot and tests its sign, then compares `Imm0` against 1<<33 and clears three registers. Both calls are on branches the empty, tabled case does not take;
  - the loop's label was zeroed and filled once, and zeroed and filled again for a loop. It is zeroed once, and the loop's three fields are chosen by `CMOVQEQ`;
  - `runFrame` is 51759 bytes against main's 52013, and its frame 0x960 against 0x950.
- **`-gcflags=-m=2`:** `endAt` inlines at cost 25 and `binary.IsEmptyBlockType` trivially, at all three arms.
- **The witnesses:** `TestEveryHeaderTheTableAnswersIsPairedWithItsEND` read 4798 modules and 10648 functions, 1342 with a table, and paired 2203 headers as `matchEnd` does while declining 53488 blank slots. `TestAnEmptyBlocktypeIsExactlyTheZeroArityBlockArityAnswers` agreed on the corpus's 966 empty and 1237 typed blocktypes, and on the every-form module's 4 and 11.
- **The neuters**, each run and reverted, and recorded at their sites:
  - `endAt` answering one past the END: the first witness fails on `align.wast`'s first header, and the board reads 62557 pass and 1212 fail;
  - `IsEmptyBlockType` true for the single-value form: the second witness fails on 1112 blocktypes, and the board reads 63498 pass and 271 fail, while `internal/binary`'s own tests stay green.
- **Every lane's tests pass:** `internal/interp` under each of `burroughs_scanlane`, `burroughs_endtable` and `burroughs_sitememo`, and `internal/binary` and `internal/spec` under `burroughs_endtable`.
- **The board and every gate lane are identical to main's**, the whole `internal/spec` output compared line for line apart from timings and order.
- **The local benchmark, unmeasured,** in ADR 0145's protocol (four prebuilt binaries interleaved, three rounds forward and three reversed, `-benchtime 3s`, benchstat at n=6), this implementation against ADR 0145's:
  - `ServeBigBody/fixture=p3svc` 404.0 → 350.8 ms, **−13.17%** (p=0.002);
  - `ServeP3svcRoute/route=proxy` −2.39% (p=0.015);
  - `ServeBigBody/fixture=p3serve` **`~`** (530.3 → 533.5 ms, p=0.240);
  - every other `p3svc` row −14.1% to −15.0% (p=0.002), the hello row −14.28%, and `ServeHelloRequest/fixture=p3serve` `~`;
  - B/op and allocs/op inside their run-to-run spread.

  Read against the forecast, on arm64: forecast 1 holds near the top of its expected 7–15%, 2 holds, 4 holds in order, and 5 holds. **Forecast 3 does not hold here:** `p3serve`'s `/big` reads `~`, not a fall of at least 0.5%. Its structural share is its loop header alone, 3.7% of its instructions, so the expected 1–3% was within this machine's noise; whether it is within janus's is the measured A/B's to say. **The other `p3svc` rows fell as much as `/big` did, which no forecast named.** Each is a Go request whose guest time is mostly Go's own code, whose every jump re-enters a nest of untyped blocks; that is the context's reading, and nothing here counted their structural share.

### The measured A/B, on janus

janus.local, pueue `measured` group, **task 287**, 0 tasks running at submit, 0daaf394 (ADR 0145's implementation) → 4598f7a8 (this one), `--bench Serve[HBP] --benchtime 3s --rounds 10 --null`. The null arm read `~` on every row. Taken by the coordinator; the figures are as relayed, sec/op at p=0.000 and n=10:

- `ServeBigBody/fixture=p3svc` **−12.66%**;
- `ServeP3svcRoute/route=proxy` **−8.45%**;
- `ServeBigBody/fixture=p3serve` **−7.42%**;
- B/op and allocs/op moved by at most 0.5%.

**Against the forecast:** 1 holds (at least 5%, inside the expected 7–15%); 2 holds and is beaten (expected 2–5%); 3 holds and is beaten (expected 1–3%), where locally it had read `~`; 4 holds, in order; 5 holds. The local reading of forecast 3 was the machine's, not the mechanism's.

**What the two beats say about the attribution.** The forecast priced every entry at the same thing, two calls and their spills, and scaled each row by its share of structural entries. Janus says the saving per entry was not uniform. Dividing each row's fall by its entries, on approximate bases (R1's and E2a's janus medians carried through the earlier tasks' percentages, so arithmetic and not a measurement), gives:

| row | structural entries per request | saved per entry |
|---|---|---|
| `/big` p3serve, all of them loop headers | 4.20 M | about 16 ns |
| `/proxy` | 3.25 M | about 7 ns |
| `/big` p3svc, 7% of them loops | 30.1 M | about 3 ns |

So an entry did not cost two calls on janus; a loop header in `p3serve`'s tight loop cost several times what a block in Go's dispatch nest did. The arm's other changes are the candidates for the difference: on main a loop's label was built twice, the block's literal and then the loop's over it, and the label was assembled in a stack temporary that the push then copies; and without the two calls the loop's code around the arm is allocated differently. **None of these is measured here**, and the record does not choose among them. What it does establish is that a structural share is not a cost model for a block entry, which is a lesson for the next forecast of this shape: price the entry by its kind, loop or block, and by the code around it.

## Rollback

Revert the implementation commit: the arms call `endOf` and `blockArity` as before. `IsEmptyBlockType` and the lanes' `endAt` have no other caller.
