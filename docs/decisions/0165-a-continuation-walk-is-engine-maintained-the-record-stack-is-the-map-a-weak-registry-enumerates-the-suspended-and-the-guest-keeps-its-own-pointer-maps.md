# 0165 — A continuation walk is engine-maintained: the record stack is the map, a weak registry enumerates the suspended, and the guest keeps its own pointer maps

Date: 2026-12-09 · Status: **accepted** on Scott's stamp of the §7 S-3 and §10.5 wording as written, option (a), given in session on 2026-12-09 and recorded on [#14](https://github.com/scttfrdmn/burroughs/issues/14#issuecomment-7540732316). This is row W1 of the v0.19.0 plan ([#1517](https://github.com/scttfrdmn/burroughs/issues/1517)), approved by Scott in session on 2026-12-05, which scheduled this record with S2's figures in hand and sent its contract wording to #14 for his stamp. The record was proposed until then, because the decision is contract §10.5's. **The stamp schedules W2, the walk, on milestone 18**, and the contract text lands in its own PR. Both approvals were given in session and are recorded by the actor they were given to, so they have no independent provenance. The plan's approval was given in session and is recorded by the actor it was given to, so it has no independent provenance, and every commit resting on this record is `Ratio-Class: carried`. **No public surface is added**: the gate stays internal (Scott's ruling 2 on #1517). **No stamped ADR is reversed.**

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

Contract §7 S-3: *"All continuation stacks MUST be enumerable and walkable at a §3 stop, so the guest GC can scan them. The walk interface is part of this contract (open: §10.5)."* §10.5 names the question: *"cooperative metadata vs engine-maintained maps."*

Scott's lean, recorded on #14 on 2026-08-03: **engine-maintained maps, priced at switch time**, decided at v2 *"with stack-switching measurements in hand"*. *"Priced at switch time"* is the lean's own falsifier.

What is in hand now:

- **The record stack** ([ADR 0162](0162-a-wasm-frame-is-a-record-on-its-stack-rather-than-a-go-frame-so-a-call-a-return-and-a-tail-call-are-turns-of-one-frame-loop-and-adr-0026s-option-c-is-taken-on-the-trigger-it-named.md)). Every Wasm frame is a `callRec` on its fiber's `recs`. It holds its owner, its function, its locals, its label view, its base and its `pc`. `TestEveryFrameIsARecordAtAStop` walks a parked agent's records and names each function and pc. Numeric and reference slots are separate stacks (`fiber.num`, `fiber.refs`), so the engine knows by construction which operand slots are Wasm references.
- **The continuation** ([ADR 0164](0164-a-continuation-is-a-fiber-on-the-heap-that-one-swap-installs-and-one-shot-is-a-generation-compare-and-swap.md)). A suspended continuation's frames are the records of the fiber its head holds (0164 (b)). A switch is two swaps, whatever the depth.
- **S2's figures** ([#1530](https://github.com/scttfrdmn/burroughs/issues/1530), 0164's amendments (q)–(u), janus `measured` tasks 351–353):
  - a switch's slope is flat in depth: 157.7 → 161.3 ns/switch, +2.28%;
  - so is a suspend/resume round trip: 211.2 → 212.3 ns/trip, +0.57%;
  - what is not flat is a fresh continuation under Go's collector, +14.94%, because each collection marks the whole live frame stack. That is recorded as S-2's departure for this record.
- **G1's reading** for the fork, the walk's one named consumer ([#1533](https://github.com/scttfrdmn/burroughs/issues/1533), on #14 on 2026-12-06):
  - Go's wasm backend clobbers every wasm local at every call, so nothing live sits in a suspended frame at a park point. Go's collector scans linear memory with its own stack maps.
  - The walk becomes necessary when the backend stops treating calls as clobbering locals.
  - At that point it needs **per-frame pointer maps over wasm locals**, not only an enumeration.

## Options

- **A. Cooperative metadata.** The guest keeps its own shadow of every continuation's live pointers, in linear memory, and the engine enumerates nothing. This is the shape Go's backend has today, by spilling. It costs the guest a write per live pointer per call, it costs the engine nothing, and it does not meet S-3's MUST, which asks the engine to make the stacks enumerable and walkable.
- **B. Engine-maintained maps, built at switch time.** At each suspend or switch the engine records a summary of the frames it leaves behind. That puts a cost on the switch path proportional to depth, which is the term S2 found absent and S-2 asks to keep absent.
- **C. Engine-maintained maps where the map is the record stack.** The frames *are* the map, because ADR 0162 already keeps every frame as a record with its function, pc and slots. The walk reads them at a §3 Stop. Enumeration needs one more thing: the suspended continuations, which nothing else names. **The guest keeps its pointer maps**, keyed by function and pc, because which numeric slot is a pointer into linear memory is a fact about the guest's compiler that no engine can know.

## Decision

**C.** It is Scott's lean, and S2 confirms its price: the map costs nothing at a switch, because nothing is built there.

### (a) What a walk presents

At a §3 Stop, for every stack in the world, oldest frame first:

- **every agent's running stack**, which is its fiber's records, as today;
- **every live suspended continuation's stack**, which is the records of the fiber its head holds.

Each frame names:
- its function, as an index into its owner instance's function index space;
- its `pc`, an instruction index into that function's body;
- its locals' values;
- its operand slots' values, numeric and reference apart.

A frame that is a barrier or a root record is presented as such, so a walker can tell a host frame's boundary from a Wasm frame.

### (b) Enumeration is a per-world weak registry

**A continuation joins its world's registry at its first suspend**, and a head that a generation wrap creates (0164 (g)) joins at its retirement's suspend. The registry holds `weak.Pointer[contObj]`, so it does not keep a continuation alive that the guest has dropped. A walk skips an entry whose pointer is nil, or whose phase is done or running, and prunes it. A running continuation's frames are on the fiber its agent runs, so the agent's own walk presents them.

**A fresh continuation that never suspends never registers**, which is NewToCompletion's whole shape, so S2's departure is not made worse by enumeration.

### (c) The walk is read only at a §3 Stop

Every agent is then parked at a safepoint (SP-1) or blocked in a host call (SP-2). No record is being pushed, and no continuation's state can change, because changing one needs a running agent. **So the walk takes no lock beyond the stop's own**, and reads records as the F1 witness does.

### (d) Pointer maps are the guest's, and that is the cooperative half

The engine presents values. It does not say which numeric value is a pointer. A guest whose compiler keeps live pointers in wasm locals across calls emits a map keyed by function and pc, and reads the walk through it. That is what G1 says the fork will need, and it is the guest's to emit, because the engine has no source of the fact.

Wasm references in operand and local slots are presented apart from numeric ones. Go's own collector already scans them, because a `ref` is a Go value.

### (e) Reach

**Internal only, under `gate:stack-switching`,** by Scott's ruling 2 on #1517. A public walk is public API surface and waits for its consumer: G1's trigger, a Go backend that keeps pointers in locals across a park point. The contract wording below states the interface's semantics, not a Go signature, so it does not decide the surface.

## The contract wording, stamped by Scott on #14 as written

The wording was proposed as below and stamped without edits. For §7 S-3, its two sentences stay as written, with the resolution appended in the form S-1's stamped amendment takes, so the original stays visible:

> - **S-3.** All continuation stacks MUST be enumerable and walkable at a §3 stop, so the guest GC can scan them. The walk interface is part of this contract. *Resolved by Scott's stamp on #14 (ADR 0165): **the maps are engine-maintained, and the record stack is the map.** At a §3 stop, the engine presents every agent's running stack and every live suspended continuation's stack, oldest frame first. Each frame names its function, its instruction position, and its local and operand values, with Wasm references apart from numbers. Building the map costs a switch nothing. Which numeric values are pointers is the guest's own metadata, keyed by function and instruction position, and the engine maintains no pointer map.*

And §10.5:

> 5. The continuation walk interface for GC scanning (S-3) — **resolved** by Scott's stamp on #14 (ADR 0165): engine-maintained maps, where the engine's record stack is the map and the guest keeps its pointer maps. Kept in place for item 3's reason.

## Forecast for W2, written before the walk exists

The stamp landed within milestone 18, so W2 implements (a)–(c), with a witness that walks every continuation at a §3 Stop. This section read *"if the stamp lands"* until the stamp. Its three forecasts are unchanged:

1. **The switch path does not move.** On janus `measured`, `switchbench`'s SuspendResume and Switch slopes stay within ±2% of task 353's, at both depths. The registry write happens once per continuation object, at its first suspend, and no row's continuation suspends for the first time inside the timed loop more than once per `Invoke`.
2. **NewToCompletion does not move**, within ±2%, because its continuations never suspend.
3. **The witness's neuter** is a registry that never registers. It fails by a suspended continuation missing from the walk.

## Consequences

- S-3's open question closes on the lean, with its falsifier read: *"priced at switch time"* is zero at the switch, because the map is built at call push, which ADR 0162 already pays for its own reasons.
- A walk's own cost is proportional to the live frames it reads, as S2 found Go's collector's is. That is the cost a guest GC pays per collection, and it is the guest's to schedule.
- The guest's pointer maps are not specified by the contract. The fork's first form needs none (G1). When it does, its maps are keyed by what (a) presents.
- The stamp landed within milestone 18, so W2 is on it, and the fallback this line stated is not taken: W2 carried on milestone 4, with S-3 open and this record proposed.

## Rollback

The contract text is Scott's stamp, so reversing it is his to rule, and that would supersede this record. W2's registry and walk are internal, so removing them touches no embedder. This section read *"before the stamp, there is nothing to roll back"* until the stamp.
