# 0141 — A component is decoded and validated once, and every instance a `Component` makes is walked from that one loaded form, which nothing writes after load

Date: 2026-11-29 · Status: **accepted**, 2026-11-29, in the slice. Everything here is an engine mechanism inside `internal/component` and the root package's unexported `spawn`: no contract text changes, no public surface is added (no exported symbol of the root package, no configuration field, no CLI flag), and no stamped ADR is reversed. [ADR 0137](0137-a-request-is-a-host-call-of-handle-on-an-instance-that-serves-one-task-at-a-time-reused-only-after-its-task-exits-and-a-failure-before-the-answer-is-a-fixed-500.md)'s named limit, *"Instances are made by parsing the component's bytes again; a loaded component shared by its instances would parse once"*, is the subject, and it is discharged rather than reversed. So by the #647 review (*"Report decisions taken, not rulings requested. Escalate only for: contract (§) text, public API surface, reversing a stamped ADR"*) it is decided here and reported as a decision taken. The row is E1 of the v0.17.0 plan ([#1422](https://github.com/scttfrdmn/burroughs/issues/1422)), approved by Scott in plan mode on 2026-11-29, and the cost it removes is R1's measurement ([#1423](https://github.com/scttfrdmn/burroughs/issues/1423)). The record is the actor's, so commits resting on it are `Ratio-Class: carried`. Filed against [#1425](https://github.com/scttfrdmn/burroughs/issues/1425).

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

`burroughs serve`'s pool (ADR 0137) makes one instance per concurrent request, and each one is made by the `Component`'s `spawn`. Both doors build it the same way (`ComponentConfig.LoadComponent` and `LoadComponent`, root `component.go`): a closure over a clone of the bytes that calls `component.InstantiateWithHostFeatures`, which calls `LoadWithFeatures` and then walks the result (`Component.walkComponent`). So **every pool instance decodes every core module into ADR 0002's internal form and validates it again** (`LoadWithFeatures`'s `bin.Decoder.DecodeModule` and `validate.Module`, #1162), and the walk then loads every nested component again besides (`walker.componentStep` calls `Load` on its stored bytes).

R1 measured what that costs ([#1423](https://github.com/scttfrdmn/burroughs/issues/1423), janus.local, group `measured`, pueue task 279, 0 concurrent tasks, commit 3f2b1c19, go1.27.0, `-benchtime 3s -count 10`): **a `p3svc` pool instance is 754.2 ms ± 1%, 467.6 MiB and 6.838M allocations**, and its CPU profile on janus puts **31.6% in decode, 40.4% in `validate.signature` and 16.5% in the rest of validation**: about 88% of an instance is work whose result is the same for every instance. Link and instantiate are 2.1%.

**The thesis workload is the one this defeats.** [ADR 0002](0002-interpreter-strategy.md) chose the internal-form rewrite because *"Go guests are megabytes that load once and run for hours"*, so the rewrite's build cost amortizes to nothing. The pool turned that into one build per instance: an 11 MB Go guest is rebuilt for every concurrent request a server admits. Contract §0's performance-partisan clause, read through 0002's premise, is what this ADR advances: the Go guest's dominant fixed cost is paid once per `Component`, as 0002 assumed it would be.

### What a loaded component holds, and what a walk creates

`internal/component.Component`, as `LoadWithFeatures` returns it, is:

- **the component's structure**: the section spine, `Imports`, `Exports`, `CoreInstances`, `CoreTypes`, `Aliases`, `Canons`, `Instances` and the definition stream `Defs` the walk steps through;
- **its type information**: `Types`, each instance type's exports resolved against its local space at parse (`reader.instanceType`), which the walk reads through `sectionTypeAt` and `typeOrdinal`;
- **its core modules** (`CoreModules`): each a `*binary.Module` decoded with the configuration's feature set (ADR 0088) into ADR 0002's internal form, `Func.Body []Instr` with immediates pre-decoded, and under `burroughs_endtable` the decoder's pairing arena (ADR 0048), each validated by `validate.Module`;
- **its nested components' bytes** (`NestedComponents`), copied out of the image;
- **the image** the core modules alias: a data segment's `Init` and a section's `Payload` are slices of the bytes the load was given (the decoder's in-place posture, ADR 0002's consequence 1).

A walk (`Component.walkComponentIn`) creates, per instance:

- the `walker`: its core index spaces, core instances, component funcs and instances, the component index space (`nestedDef`, each a loaded component and the walker that defines it), and `typeIdents`;
- **an `interp.Instance` per core instance** (`interp.InstantiateLinked`), which holds its memories, tables, globals, element and data instances, tags, its world of agents, and in the default lane its pairing tables (`lazyEnds`);
- `hostRes`, the host-resource handle table (ADR 0117); `async`, the `asyncHandles` (subtasks, waitable sets, streams, futures, and ADR 0101's run slot); `threads`, the component-model Thread table (ADR 0100); the store lock (#1040); the spawn doors (ADR 0131);
- each lift's `compFunc` and each lower's binding, with the signatures the walk resolves from the shared type information (`liftSignature`, `lowerSignatureOf`) and the stream and future element types (`elemOf`);
- and through the `Host` it is given, which a spawn makes afresh (`host(nil)`, ADR 0137's pool), the argv, grants, preopens, an empty stdin, and everything the host's impls make while the instance runs (producers, sockets, files, the HTTP registry).

## Options

1. **Keep loading per instance.** No new invariant to hold, and 754 ms, 467.6 MiB and 6.84M allocations per pool instance of `p3svc`.
2. **Load once per `Component`, and walk every instance from the one loaded form.** The structure, the type information, the core modules and their internal form, and the nested components' loaded forms are shared; everything the walk creates is the instance's. The cost is an invariant: **nothing may write the loaded form after load**, which has to be shown at every write site rather than assumed, and kept.
3. **A process-wide cache of loaded forms, keyed by the bytes.** It would share across `Component`s too, which no consumer asks for. It needs a key (hashing 11 MB per load), an eviction rule and a lifetime that outlives the `Component` that made it, and it is shared state whose owner is no one. Generality without a Go-shaped consumer.
4. **Snapshot an instantiated instance and copy it**: memories, tables and globals after instantiation, Wizer's and wasmtime's pre-initialization shape. It would also take the Go guest's first entry off each instance, but a copy of an instance is not an instantiation. Its state would include what start functions and data segments did, and a snapshot taken after any guest code changes what a fresh request can observe. That is a different decision from this one, and it is not E1's.

## Choice

**Option 2.**

### What is loaded once and shared

- **The decoded and validated core modules, and the internal form inside them.** Each pool instance's core instances run the very `*binary.Module` the `Component`'s own instance runs. ADR 0002's form is the body slices inside those modules, so it is shared with them.
- **The component's structure and type information**, the whole `internal/component.Component`.
- **The nested components' loaded forms.** `LoadWithFeatures` now loads each nested component once, at load, after the outer component is accepted, and keeps its result (`Component.nestedForms`). `walker.componentStep` takes the kept result in place of calling `Load`. **A nested component's load error is kept and reported where it was before**, at that component's step in the walk, wrapped as it was (*"component: nested component N: …"*). An earlier step that fails still fails first, and a component whose walk never reaches a nested one reports nothing about it. Loading nested components eagerly rather than at the first walk is what lets the loaded form be immutable after load with no exception, where a load at the first walk would be a write after load, published once. Its one cost is reach: a walk loaded the nested components of each component it walked, and the eager load also reaches those of a nested component no walk instantiates. That work is bounded by their bytes, and their errors are kept and never reported, as before.
- **The image.** The `Component` owns a clone of the caller's bytes and loads from it, so the slices its modules alias are its own. The `Component`'s own instance used to decode from the caller's slice itself, which an embedder writing to it afterwards could reach through a data segment. Now no instance can.
- **Canonical-ABI types are not a table in the loaded form**, and nothing is moved for them. They are derived values: a lift's and lower's signatures and a stream's element type are resolved from the shared type information once per walk (`liftSignature`, `lowerSignatureOf`, `elemOf`), and a value's canonical type is built at each call that moves one (`canonTypeOf`). None of them is ever stored into the loaded form. Building them per walk is in the 2.1% R1 attributes to link and instantiate. Building them per call is E2's subject (#1426, R1's ranked cost 6).

### What stays per instance

Everything the walk creates, listed above: memories, tables, globals, element and data instances, tags, the pairing tables of the default lane, agents and their stacks and per-agent globals (contract §2 T-6, ADR 0089), the host-resource handle table, `asyncHandles` with its run slot, the Thread table and its scheduler, the store lock, the spawn doors, the host and its state, and the instance's resources. Nothing here changes what is created per instance or how. The walk is the same function over the same loaded form, called once per instance where it was called once per load.

### The proof that the loaded form is immutable after load

Four parts, because each covers a population the others cannot see.

1. **The write sites, by search.** After `LoadWithFeatures` returns:
   - **`internal/component.Component`**: its fields and their elements are assigned only by `LoadWithFeatures` and the parse and check helpers it calls (`parseImports`, `parseExports`, `parseCoreInstances`, `parseCoreTypes`, `parseAliases`, `parseCanons`, `parseInstances`, `parseTypes`, `def`, `checkForwardRefs`, `checkCanonOpts`), each reached only from it. The walk names the loaded form as `w.c`, and there is no assignment through `w.c`, to any element of its slices, or through a pointer taken into them: the walk takes `&w.c.Imports[i]` in two functions (`walker.lowerSignature`, `walker.importedFuncSignature`) and reads through it. The type resolution the walk runs is copy-on-write: `resolveVal`, `resolveFunc`, `rebindFunc` and `qualifier.fn` take values and build new slices and nodes, and grave #1256's sharing shares an already-resolved subtree by reading it.
   - **`*binary.Module`**: `interp` keeps it as `Instance.mod` and reads it. There is no assignment to a field or element of a `Module`, `Func`, `Instr`, `Global`, `Table`, `ElemSegment`, `DataSegment`, `Import`, `Export` or `CompType` in `internal/interp` or `internal/component`. A data segment's bytes reach the instance as a `dataInstance` that aliases `DataSegment.Init`, and `memory.init` reads out of it and never into it (the type's own documentation). A drop replaces the instance's image and not the segment. An element segment is evaluated into the instance's `elemInstance`. A spawned agent's globals are initialized from the module's initializers by reading them (contract §2 T-6).
   - **The pairing tables, in every lane**: lane C, the default (`ends_lazy.go`), builds them on first entry into the *instance's* `lazyEnds`, keyed by a function's position in `mod.Funcs`. Its documentation already records that two instances of one module share each `*binary.Func`. Lane B's arena is the decoder's and is only read; lane D's memo is the instance's; lane A scans.
   - **Process-wide state**: no map, cache or registry is keyed by a module, a function, a body or a component.
2. **The precedent.** The walk already shares a loaded form *within* one instance. `fanout.wat` instantiates its nested `$child` four times in one walk, so one nested `Component` is walked four times and its core module instantiated four times, and the four run as concurrent subtasks (`TestFanOutReturnsEveryCalleesResult`). This ADR widens the same sharing from inside one instance to across a `Component`'s instances.
3. **Agents, under `gate:cm-threads` and `gate:cm-shared-memory`.** A component-model Thread (ADR 0100) and a spawned agent of a free instance (ADR 0130, ADR 0131) run inside their instance's `interp.Instance`, on stacks, per-agent globals and Thread records of their own. The code that makes and runs them (`cmthreads.go`, `cmsched.go`, `agents.go`, `spawndoor.go`) never names the loaded component or a module, and the interpreter they execute in writes neither (part 1). So no agent writes the loaded form, and an agent of one instance shares nothing writable with an agent of another.
4. **The dynamic witnesses**, below: the loaded form compared after use against a fresh load of the same bytes, across fixtures that write memory, tables and globals, nest components, spawn Threads and run agents in a free instance, and `-race` over concurrent spawns and requests on one `Component`.

### The one thing that is read at a different time

**The decode feature set is fixed at load.** It already was for `ComponentConfig.LoadComponent`, whose `spawn` closed over the set `resolveFeatures` returned at load. The bare `LoadComponent`'s `spawn` called `InstantiateWithHost`, which read `bin.DefaultFeatures()`, and so the environment's proposal-gate rollbacks (`BURROUGHS_THREADS=0` and the rest), again at each spawn. Its instances are now decoded once, under the set its load read, which is the set its own instance was decoded under. A nested component is loaded with the default set, as before, now at load rather than at each walk. **The walk-time gates are still read at every walk**: `gate:async`, `gate:cm-threads` (`gateAsync`, `gateCMThreads`) and `gate:cm-shared-memory` (`walker.refuseSharedCanonMemory`), as they were.

### The API

**Internal only.** `internal/component` gains `(*Component).Instantiate(h *Host)`, the walk of an already-loaded component against a host: `InstantiateWithHostFeatures` is now `LoadWithFeatures` followed by it, with its behaviour unchanged. It also gains `(*Instantiated).Loaded()`, the loaded form an instance was walked from, which only the witnesses read. The root package's two load doors load once from their clone, make the `Component`'s own instance from the loaded form, and give `spawn` a closure over that loaded form. **No exported symbol of the root package changes, and `Run` is not touched**: it makes one instance and has nothing to share it with. `LoadComponent`'s and `ComponentConfig.LoadComponent`'s refusals are classified exactly as before, whether they come from the load or the walk.

## Consequences

- **A pool instance costs a walk, not a load.** The A/B that measures it is the instance-creation row R1 built (`BenchmarkServeInstanceCreate`, `BenchmarkServeFirstRequest`), on janus and orion in the `measured` group, once R1's benchmarks are on main.
- **A `Component` holds one copy of its image and one decoded form**, where it held the caller's slice (aliased by its own instance), a clone (held by `spawn`), and one decoded form per live instance.
- **What is left, named:**
  - **The first load still decodes and validates**, once per `Component`: `burroughs serve` pays it at start-up, before it listens.
  - **The Go guest's first entry, about 174 ms per pool instance** (R1's arithmetic on medians, FirstRequest − InstanceCreate − HelloRequest, ±28 ms), is guest execution: the Go runtime's initialisation in the guest, R1's ranked cost 3. Only option 4 would take it off, and it is not this decision.
  - **The validator's signature parsing** (`validate.signature`, 40.4% of a load) is E4 ([#1435](https://github.com/scttfrdmn/burroughs/issues/1435)). It is now paid once per load.
  - **The default lane's pairing tables are still built per instance**, on each body's first entry. Moving them into the loaded form would be a write after load, which lane C's own publication argument and its own witness would have to carry, so it is not done here.
  - **A nested component's core modules decode with the default feature set, not the configuration's**: `walker.componentStep` called `Load` and the eager load does the same. This was so before E1, and is named rather than changed.

## Witnesses

Each is run plain and under `-race`, with `gate:cm-threads` off and on:

- **Every existing test unchanged**: all of `internal/component`, the root package and `cmd/burroughs`, including C2, C3 and C4, the serve tests and the fork witnesses.
- **Sharing and distinctness, through the root package's own `spawn`**: two pool instances and the `Component`'s own instance share one loaded form, by pointer, while a write to one instance's memory, table or global is not visible in another's, read by guest code. An instance made after the caller's slice is cleared reads the image's data, so the image is the `Component`'s own.
- **Sharing and distinctness, inside `internal/component`**: two instances of one loaded form run the same `*binary.Module` in every core instance and walk the same nested `Component`, while every per-instance part listed above is distinct.
- **The loaded form is unchanged by its instances**: after instances of it are made, driven and closed, it is deep-equal to a fresh load of the same bytes, over fixtures that write memory, tables and globals, nest a component, spawn Threads under `gate:cm-threads`, and run agents in a free instance under `gate:cm-shared-memory`.
- **`-race` over concurrent spawns and requests on one `Component`.**
- **Neuters**: `spawn` loading again makes the root identity probe fail, the walk loading a nested component again makes the internal one fail, a load from the caller's slice makes the image probe fail, and a core instance kept in the loaded form and reused by the next walk makes both distinctness probes fail. Each is recorded at its site as a `NEUTER, run:` comment.

## The build, as measured

On darwin/arm64, go1.26.11, in the worktree of #1425's branch. No figure here is a timing: the machine was shared with other jobs throughout, and nothing below asserts a duration.

- **Every existing test, unchanged**: `go test ./internal/component/ . ./cmd/burroughs/ ./internal/testenv/` is green with `gate:cm-threads` at its default, on, and `-race` over `internal/component` and the root package is green. C2, C3 and C4 (`TestC4HostServerMatchesItsReading`, `TestC4BurroughsServeMatchesTheHostReading`, `TestC4BurroughsServeWithNoDirAnswersNotExist`), the serve tests and the fork witnesses (`forkp3_test.go`) are among them, and none of them skips. `internal/component` and the root package are green under `burroughs_endtable` too, the lane whose pairing arena lives on the shared module.
- **With `BURROUGHS_CM_THREADS=0` over the whole run**, plain and `-race`, the same six tests fail as fail on main at fee9f2b5 with the same setting, and no others: four in `agents_test.go` and two in the root package (`TestAMistypedComponentCallArgumentIsTheCallersError`, `TestAComponentModelThreadRunsThroughThePublicPath`). Each uses a 🧵 built-in without setting the gate, so each is refused by name at load. Every witness above passes in that run, and the rows that need `gate:cm-threads` set it themselves.

- **The fixture** (`testdata/instance-state.wat`, assembled by wasm-tools 1.258.0) reads `mem-word()` 42, `global()` 7, `table-slot()` 1 and `answer()` 41 on wasmtime 49.0.3, each by `run --invoke` on a fresh instance. Those are the values every fresh instance is asserted to read.
- **`TestInstancesOfOneLoadedFormShareItAndOwnTheirState`** (`internal/component`): both instances are walked from the loaded form, walk its one nested `Component`, and run, in each of their two core instances, the loaded `*binary.Module` itself. Their walkers, nested walkers, core instances, memories, host-resource tables, `asyncHandles`, Thread tables and store locks are distinct. After the first instance's `set(9)` it reads 9, 9 and 2, and the second, and a third made afterwards, read 42, 7 and 1.
- **`TestAComponentsInstancesShareItsLoadedFormAndNotItsState`** (root package, both load doors): two `spawn`ed instances and the `Component`'s own share one loaded form. A `set` in the own instance and one in a pool instance are each read back by that instance alone, and an instance spawned after the caller's slice is cleared reads 42, 7 and 1.
- **`TestTheLoadedFormIsUnchangedByItsInstances`** (`internal/component`): four rows, instance-state, `fanout.wasm`, `cmthreads/spawn.wasm` under `gate:cm-threads` and `spawn-door.wasm` under `gate:cm-shared-memory`, each with two instances made, driven to their recorded results and closed. Every row's loaded form is deep-equal to a fresh load afterwards, in every field, the nested forms included. The comparison refuses a field of `Component` it does not know. Its calibration sees a flipped immediate in a function body and a flipped byte of the image a data segment aliases.
- **`TestConcurrentSpawnsAndRequestsOnOneComponentRaceOnNothing`** (root package): eight GETs of p3serve's `/hello` through `Handler()`, eight p3serve spawns, and eight instance-state spawns, each writing and reading back its own value, all at once. Afterwards both loaded forms are deep-equal to a fresh load in every exported field.
- **The neuters**, each run and reverted, and recorded at its site:
  - **a load per spawn**, both doors' `spawn` back to `InstantiateWithHostFeatures`/`InstantiateWithHost` over the clone: both rows of the root probe fail at the shared loaded form;
  - **a load from the caller's slice**: the instance made after the slice is cleared reads its memory word as 0;
  - **a load per walk of a nested component** (`walker.componentStep` calling `Load` again): the internal probe fails at the nested form's identity, and at the nested core instance's module in both instances;
  - **a core instance kept on the loaded form** and handed to the next walk (`walker.coreInstanceStep`): the internal probe fails at both core instances', and the memory's, distinctness, then at the second and a third instance reading the first one's write as 9, 9 and 2. The root probe's readings fail after the first write in both rows. The race witness's comparison, then over every field, found both loaded forms different from a fresh load;
  - **`TestAComponentIsNamedByItsIndexSpace`'s neuter**, re-run with the new call (`w.c.nestedComponent` for every entry but an export): both rows panic with an index out of range, as recorded.

## Rollback

Give `spawn` back its `InstantiateWithHostFeatures` over the clone and its load per instance. Nothing else reads the loaded form across instances: `Component.Instantiate` and the nested forms are correct for a single walk, which is all `Run` and the package's own `Instantiate` doors make.
