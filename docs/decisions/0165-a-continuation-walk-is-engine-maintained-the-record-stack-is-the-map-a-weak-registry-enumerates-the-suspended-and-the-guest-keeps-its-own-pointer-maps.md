# 0165 — A continuation walk is engine-maintained: the record stack is the map, a weak registry enumerates the suspended, and the guest keeps its own pointer maps

Date: 2026-12-09 · Status: **accepted** on Scott's stamp of the §7 S-3 and §10.5 wording as written, option (a), given in session on 2026-12-09 and recorded on [#14](https://github.com/scttfrdmn/burroughs/issues/14#issuecomment-7540732316). This is row W1 of the v0.19.0 plan ([#1517](https://github.com/scttfrdmn/burroughs/issues/1517)), approved by Scott in session on 2026-12-05, which scheduled this record with S2's figures in hand and sent its contract wording to #14 for his stamp. The record was proposed until then, because the decision is contract §10.5's. **The stamp schedules W2, the walk, on milestone 18**, and the contract text lands in its own PR. Both approvals were given in session and are recorded by the actor they were given to, so they have no independent provenance. The plan's approval was given in session and is recorded by the actor it was given to, so it has no independent provenance, and every commit resting on this record is `Ratio-Class: carried`. **No public surface is added**: the gate stays internal (Scott's ruling 2 on #1517). **No stamped ADR is reversed.** **Amended 2026-12-09, before W2's code, with its mechanism (f)–(j)**, which are decisions taken under the plan and not a ruling ([the W2 amendment](#amendment-2026-12-09-14-w2s-mechanism-how-a-walk-reaches-the-running-stacks-and-where-its-stop-ends)), **and after its registered run broke forecast 2, with the defect it named and the re-run's forecast (k)–(l)** ([the W2 diagnosis](#amendment-2026-12-09-14-forecast-2-broke-on-one-row-a-layout-matched-arm-did-not-attribute-it-and-the-defect-it-named)), **and after the re-run broke (l)'s band, with the pacer reading that places the break in the collector (m), and Scott's ruling to land it over the hold (n)** ([the pacer amendment](#amendment-2026-12-09-14-the-re-run-broke-the-band-again-and-the-break-is-the-collectors-pacing-not-w2s-code)).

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

## Amendment (2026-12-09, #14): W2's mechanism, how a walk reaches the running stacks, and where its stop ends

Drafted before W2's code, and committed before it. It adds mechanism to (a) and (b), states the walk's precondition, and moves the forecast's reading to an A/B. It reverses nothing (a)–(e) decided, and it changes no contract text.

**Three of its points were added while the code was being written**, and each one names what found it:
- (h)'s correction to (b)'s pruning came from the registry's own logic;
- (g)'s rule of reading each fiber through its holder came from `TestEveryFiberIsMadeInsideItsOwner`, which failed the first draft;
- the fourth neuter in (j) came from the witness gaining a nested chain.

**(j)'s A/B forecasts were posted on [#14](https://github.com/scttfrdmn/burroughs/issues/14#issuecomment-7541432268) before any W2 figure existed.** The witness's neuters were run before that comment, and the comment says so.

### (f) A thread lists the stacks it has callers in

(a) said a walk presents *"every agent's running stack, which is its fiber's records, as today"*. **"As today" named the records, not a way to reach them.** A `thread` has no link to the stacks running on it, and `TestEveryFrameIsARecordAtAStop` reaches its stack through a host function that the guest calls.

So W2 adds the link where the callers are already counted:
- `thread.enterCall` and `thread.leaveCall` take the stack, and keep `thread.stacks`, the stacks with a caller in them, under `world.mu`, which both of them already take.
- It is a list because a thread can have more than one caller: concurrent embedder `Invoke`s share the host thread (ADR 0067).
- **It is the population `Stop` already waits on.** Its predicate counts these callers, so at a stop, each stack in a thread's list is parked at a safepoint or blocked in a host call.

What each `Invoke` and spawned entry pays is an append and a removal, under a lock it already takes, with no allocation after the list first grows. The slice header makes `thread` 24 bytes larger, which `Instance` carries once for its host thread. `stack` and `contObj` keep their sizes: the registry's flag fits in `contObj`'s padding. The removal searches from the end, because a caller that leaves is almost always the last one in. `invokeIndex` and `runEntry` keep their one open-coded `defer` (ADR 0067's cliff): its flag, a bool, becomes the stack pointer the uncount needs.

### (g) A running stack is a chain of fibers, and so is a suspended one

ADR 0164 (b)'s invariant makes both chains readable without a pointer of their own. **A walk reads each fiber through the object that holds it**, as `handlerFor` does, and never holds a fiber itself, because `TestEveryFiberIsMadeInsideItsOwner` keeps every fiber inside its owner:
- **An agent.** While continuation `c` runs, the stack holds `c`'s fiber, and `c.fib` holds its parent's. So every fiber below the running one is held by the continuation one above it. The walk follows the holders from `st.cont` through each one's `fib.cont`, to the holder of the root's fiber, whose `fib.cont` is nil. It presents their fibers from that one back up, and the stack's own last, so the root's frames come first.
- **A suspended head `h`.** `h` holds the innermost fiber of the chain it heads. Each holder's `fib.cont` holds the next fiber out, until the holder whose `fib.cont` is `h`. That holder's fiber is the outermost, and it is presented first.

**A frame's operand slots** are its fiber's values from its record's base up to the next record's base, or up to the top for the fiber's last record. Each array (`num`, `refs`) is cut at its own base. **A frame's locals** are its `frame` struct's `num` and `refs`, where `isRef` says which slot is which.

### (h) Registration is at every suspended store of an object not yet registered

(b) named two joining points: a continuation's first suspend, and a wrapped head's suspend. **A third stores the suspended phase without any suspend:** `cont.bind` on a suspended continuation whose generation wraps, which moves it to a new object (0164 (k)).

So the rule W2 implements is: at every store of the suspended phase, an object not yet registered joins the registry of its agent's world. That covers `suspend`, `switch`, and the bind wrap.

The rule's mechanics:
- **The flag** is a field on `contObj`. The suspending agent writes it before its state store, so S-4's edge orders it for whichever agent resumes next.
- **The registry** is a slice on `world`, taken under `world.mu`. That makes a first suspend take the world lock once per object, and B-MM-3 allows it, because no guest runs while the lock is held.
- **A stack with no thread or no world registers nothing**, on `poll`'s ground: no `Stop` could walk it.

**(b)'s pruning is corrected in one word, and extended:**
- (b) said a walk *"skips an entry whose pointer is nil, or whose phase is done or running, and prunes it"*. **A running entry is skipped and kept.** A running continuation suspends again without joining again, so pruning it would lose it from every later walk.
- **Entries also leave when the slice would grow.** If only walks pruned, a guest that never stops would keep an entry for every continuation it ever suspended. So an enlist that finds the slice full prunes it first, and doubles it when the prune frees less than half. Each enlist then pays a constant share of the prunes, and the registry's length follows the live suspended population.

**A fresh continuation's bound values are not presented.** A fresh continuation that `cont.bind` has filled holds values on its own fiber, but it has no frame, and (b) keeps every fresh continuation out of the registry. The stamped wording presents *"every live suspended continuation's stack"*, and a fresh one is not suspended. So a guest whose GC needs those values is W2's first gap. Its trigger is G1's consumer binding a pointer into a continuation it has not started.

### (i) The walk's precondition: one world reaches its continuations

(c) argued that *"no continuation's state can change, because changing one needs a running agent"*. **That holds inside one world, and a §3 stop is per instance** (ADR 0068). A continuation reference can cross into another instance's world through an imported table, a global, or a host function. An agent of that world can then resume the continuation while this world is stopped, and a walk reading its fiber would race with it.

**W2 states the precondition and does not repair it.** Every repair puts a cost on `resume`: a check of the world on every resume, or a walker's claim that a concurrent resume would have to wait out. That is the switch path S-2 prices, and no consumer needs the repair: the fork runs one instance per world (G1). The walk's doc comment names the case, and it is filed as [#1559](https://github.com/scttfrdmn/burroughs/issues/1559) with that trigger and three options. v0.19.0's Known limits will name it too.

### (j) The forecast's reading is an A/B

Forecasts 1 and 2 above said *"within ±2% of task 353's"*. **A comparison with another day's medians is confounded by more than the band it judges.** `scripts/ab.sh`'s header records the thermal envelope on this hardware moving 4.1–9.1% on unchanged code fifteen minutes apart.

So the reading is an `ab.sh` A/B on janus `measured`:
- the base arm is `origin/main` at W2's branch point;
- the rows are `switchbench`'s SuspendResume, Switch and NewToCompletion at both depths, read on `slope-ns/<unit>` and `ns/<unit>`, plus `invokebench`'s Empty;
- task 353's medians are quoted beside the result.

A fourth forecast is (f)'s, which the record did not have:

4. **`invokebench`'s Empty moves by less than +2%.** Its two new terms are an append and a removal under the lock `enterCall` and `leaveCall` already take.

A broken forecast holds W2's merge, under (r)'s rule in ADR 0164.

The witness forecast (3) gains three neuters, one for each new mechanism. Each fails by the stack it removes, named:
- **`thread.stacks` is never appended:** no agent's running stack is presented.
- **The agent's chain stops at its running fiber:** its root's frames are missing below a running continuation's.
- **A suspended chain stops at its head's fiber:** a continuation suspended through a nested resume is presented without its outer frames.

## Amendment (2026-12-09, #14): forecast 2 broke on one row, a layout-matched arm did not attribute it, and the defect it named

Written after (j)'s registered run and its layout arm, and before the re-run.

### (k) What broke, and what it was

**The registered A/B broke forecast 2 on one row of six, in the faster direction.** The run was janus `measured`, pueue task 355: base `fcb0c493` against head `ef0b2211`, 10 rounds, 0 tasks concurrent at submit, go1.26.11 on both arms.
- NewToCompletion at depth 1000 read −3.59% (p=0.000), and its slope −3.42%. Its collections per op fell 2.46%.
- Every other row held its forecast:
  - SuspendResume: −0.94% and −0.63%;
  - Switch: +1.46% and +1.30%, with slopes +1.46% and +1.65%;
  - NewToCompletion at depth 1: −1.55%.
- invokebench's Empty read −1.96% (task 356), and forecast 4 holds.

**Layout was the first suspect, and the arm ruled it out.** None of the row's functions changed size. What did change is where the code sits: importing `weak` links 2,144 bytes of runtime code ahead of the interpreter, which is 32 mod 64 and flips the 64-byte phase of most of the binary.

So a local, never-pushed arm `L` was declared on [#14](https://github.com/scttfrdmn/burroughs/issues/14#issuecomment-7542022131) before it ran:
- **What `L` is:** base, plus the runtime code linked through an inert `weak.Make`, plus three 1-byte pads at W2's three size changes that are 32 mod 64.
- **How well it matches head:** it disagrees with head's phase on 4 of 1,491 runtime functions and 5 of 404 interp functions, and on none of the row's path.
- **What it read** (task 357): head against `L` was still **−3.18%** (p=0.000), with 3.14% fewer collections. **Layout does not account for it.**

**A faster row with fewer collections, the same allocation, and no change on its own path is a heap-goal reading.** It pointed at something W2 keeps alive, and the code had it:
- `leaveCall` removed the departed stack with `append(t.stacks[:i], t.stacks[i+1:]...)`, which leaves the stack in the backing array past the list's end.
- So the last `Invoke`'s stack, with its depth-1000 fiber, stayed reachable from the thread until the next caller overwrote the slot.
- A larger live heap raises Go's goal, so the row collected less often and ran faster. The memory it held was the cost.

**The re-run falsified the last step, and (m) says why.** The row's heap goal sits at Go's 4 MB floor, which a larger live heap does not raise. At the floor, more live heap means less room per cycle and *more* collections. The defect was real and its repair stands, but it was not this break's cause.

**The repair is `slices.Delete`, which clears the slot it vacates.** `TestALeftCallLeavesNoStackOnItsThread` is its witness. Its neuter, the `append` form, fails it: *"slot 0 of the thread's list still holds a stack"*. That is a defect the forecast caught before it landed, so it is recorded here and at the fix site rather than as a grave.

### (l) The re-run's forecast

The re-run uses the same host, group, toolchain, rounds and base, with the repaired head:
1. Forecasts 1, 2 and 4 are judged as registered.
2. **NewToCompletion at depth 1000 is within ±2% of base**, and its collections per op do not differ from base's at p<0.05. If it still reads outside the band, the break stays unattributed, and W2 stays held for Scott's ruling.

## Amendment (2026-12-09, #14): the re-run broke the band again, and the break is the collector's pacing, not W2's code

Written after (l)'s re-run and a diagnosis run, for Scott's ruling under (l).

### (m) What the re-run read, and what the pacer shows

**The re-run broke (l)'s band.** It ran on janus `measured` as pueue task 358: base `fcb0c493` against head `ce10b29b`, 10 rounds, 0 tasks concurrent at submit, go1.26.11 on both arms ([#14](https://github.com/scttfrdmn/burroughs/issues/14#issuecomment-7542316925)).
- NewToCompletion at depth 1000 read −2.52% per continuation (p=0.000), with collections per op −3.50% (p=0.000).
- Every other forecast held. invokebench's Empty read ~ (task 359).
- So under (l), W2 was held for Scott's ruling, which (n) records.

**The diagnosis is not a registered reading.** It ran on janus `measured` as task 360, with 0 tasks concurrent at submit:
- linux/amd64 test binaries of both arms, built at the pin;
- `GODEBUG=gctrace=1,gcpacertrace=1`;
- the row alone, 3 alternating rounds per arm.

It reproduced the effect in every round: head was 2–4% faster with 1.7–3.0% fewer collections. Over each process's steady state, the pacer's own byte counts read:

| | base | head |
|---|---|---|
| heap scan work per cycle | 1,487,552 B | 1,486,856 B |
| stack and globals scan work | 22,760 and 186,058 B | 22,768 and 186,058 B |
| heap at trigger | 3,926,256 B | 3,980,576 B |
| cons/mark, per process | 0.050–0.057 | 0.039–0.045 |
| mark wall time, per process | 135–139 ms | 119–123 ms |
| assist CPU, per process | 23–24 ms | 36–38 ms |
| wall time outside STW and mark | ~406 ms | ~405 ms |

**What it says:**
- **The live heap is the same** to 0.05%, so the break is not retention.
- **The mutator's time outside the collector is the same**, so it is not W2's code on the row's path.
- **The difference is the mark phase.** Head's pacer settles at a trigger about 54 KB later, under a goal pinned at the 4 MB floor.
  - With less runway, its mutator assists more, so each mark ends sooner.
  - A shorter mark sees less allocation, so cons/mark reads lower.
  - A lower cons/mark keeps the trigger late.
- That is a second equilibrium of the pacer's feedback at a floor-sized heap. Head's heap shape lands in it and base's does not. `L`, which matched head's code layout and not its heap shape, read like base.

**What it does not say:** which of head's heap-shape differences selects the equilibrium. They are `thread` growing from 152 to 176 bytes and the one `stacks` backing array. Attributing that would take a heap-shape arm, base plus those two. Nothing in W2 would change on its reading, so the arm is offered to the ruling rather than run.

### (n) The ruling: land it, record it

**Scott ruled option (a), in session on 2026-12-09: *"proceed as recommended"*.** He was answering the ruling request on [#14](https://github.com/scttfrdmn/burroughs/issues/14#issuecomment-7542515878), whose recommended option was to land W2 and record the break, on E1's precedent. So W2 lands over (l)'s hold:
- NewToCompletion's figure at depth 1000 is recorded as the collector's, per (m), and not as W2's cost.
- W2's cost is the re-run's other rows: Switch +1.0% to +1.6%, SuspendResume −0.9% to −1.0%, invokebench null, and +2 and +4 allocs/op at depth 1.
- The heap-shape arm is not run.

The ruling was given in session and is recorded by the actor it was given to, so it has no independent provenance, and the commit resting on it is `Ratio-Class: carried`.
