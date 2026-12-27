# The Burroughs Contract

**Host contract for Burroughs — the Wasm engine for Go.**
v0.1 (working draft) · burroughs.run · July 2026

> The B5000 favored ALGOL. Burroughs favors Go.

This document is written before the engine, on purpose. Every clause below is
a promise the engine must keep, and most clauses descend from a specific,
named failure discovered while porting a real Go runtime onto hosts that made
no such promises. Provenance notes cite those graves. The key words MUST,
MUST NOT, SHOULD, and MAY are used as in RFC 2119.

---

## §0. Thesis

Burroughs is a **language-directed engine**: a WebAssembly runtime whose host
contract, fast paths, and API surface are designed to the specification of
the Go runtime. This is the design philosophy of the Burroughs Large Systems
(B5000, 1961) — hardware built so that one language wins — applied to a stack
machine sixty-five years later, for a different language, in the other
direction of abstraction.

**Correctness-neutral, performance-partisan.** Any spec-conforming guest runs
correctly on Burroughs (§9 makes this enforceable). But where a design
tradeoff exists, Go wins. Other guests have alternatives; that is what
wasmtime is for.

## §1. Non-goals

1. Peak throughput parity with Cranelift/V8 optimizing tiers. Correctness,
   contract fidelity, and spec-edge agility are the product.
2. Browser embedding. Burroughs is a native host; the browser constraint set
   (single-threaded event loop, no blocking on the main agent, Worker=thread
   cosplay) is precisely the pathology this engine exists to not have.
3. Guest-language ergonomics for non-Go guests beyond spec conformance.
4. (v0 posture) Production hardening, sandboxing guarantees for hostile
   modules, fuzzing depth. Research engine first; harden when the contract
   is stable.

## §2. Threads

- **T-1.** The engine MUST provide a thread-spawn host primitive of the shape
  `spawn(entry_func, arg, stack_hint) → tid`, creating a wasm thread backed
  1:1 by an OS thread, sharing the module's shared linear memory.
  *This is `newosproc`, not a Worker with a message port.*
  T-1's primitive is reachable from a guest. A module that imports
  `"burroughs" "spawn"` with type `(i32) -> ()` or `(i32) -> (i32)`, and
  exports a function `mstart` of type `(i32) -> ()`, may call the import to
  start a new agent running `mstart(arg)`, backed 1:1 by an OS thread and
  sharing the module's shared memory. The result, if declared, is the new
  agent's `tid`. The engine supplies the import on every public path that runs
  WASI preview-1 modules. A module that imports it without exporting `mstart`
  is refused at link.
  *Appended on Scott's answer, in session, 2026-10-28: "no objection to all
  five, go ahead on the repo" (relayed in the chair's addendum of 2026-10-28;
  #1122, v0.12.0). It names the guest-facing door to the primitive above and
  changes nothing T-1 already required, so it is an append rather than an
  amendment.*
  In a component, T-1's primitive is the import
  `burroughs:threads/spawn@0.1.0#spawn: func(arg: u32)`, whose entry is the
  core export `mstart` of type `(i32) -> ()`, resolved by the engine. The new
  agent shares the component's shared canonical memory and is a thread of the
  task that called the import. No second engine supplies the import, so a
  component importing it is Burroughs-only by construction. A component that
  imports it without exporting `mstart` is refused at link. A shared canonical
  memory is itself a Burroughs extension: the Canonical ABI requires the
  canonical memory to be unshared (canonopt validation), and Burroughs admits a
  shared one only behind its gate (ADR 0129), so a component using either is
  valid to no other engine.
  *Appended by Scott's stamp on #1334, dated 2026-11-22 (the v0.15.0 plan,
  #1332, ruling 2). It names the component's door to the primitive above, as
  the preview-1 paragraph names the module's, so it is an append rather than an
  amendment.*
- **T-2.** There is **no main-thread special case**. Every thread, including
  the first, MUST be permitted to block in `memory.atomic.wait` and in
  blocking host calls. No agent is forbidden from sleeping.
  *Provenance: the single-M assumption confessed nine-plus faces during the
  wasip1 port — async-m0 notes, m0-heartbeat, bell keep-alive, checkdead
  redrive — all scar tissue from a host where the primary agent could not
  block. Burroughs deletes the entire class.*
- **T-3.** `memory.atomic.wait` / `notify` MUST be futex-backed with
  OS-native wake latency, not event-loop-turn latency.
- **T-4.** The engine MUST provide a per-thread slot readable at
  register-like cost (the `g` register analog), stable across host calls and
  stack switches.
  *(Amended 2026-09-19, #806.) T-4 is correct about cost and undersized about
  extent. It reserved a per-thread slot as "the `g` register analog," naming
  one register because the wasip1 port's scar tissue was about `g`; a guest
  whose backend keeps its register bank in mutable globals needs the whole
  set, not one slot. T-6 owns the extent; T-4 keeps register-cost and
  stability. Occasioned by Phase 4 slice 2: Go's wasm backend maps SP, CTXT,
  g, RET0–3 and PAUSE to wasm globals, and a second agent sharing them shares
  its stack pointer.*
- **T-5.** A thread **exits** when its entry function returns or traps, and
  exit is the only termination directed at an individual thread: there is no
  cancel and no kill aimed at one thread. Exit, join, and detach semantics
  are T-5.1–T-5.5 below rather than inherited implicitly from the host OS.
- **T-5.1 (detached by default).** A thread carries no join obligation.
  Nothing in the guest and nothing in the host is required to observe an
  exit, and an unobserved exit MUST leak neither a wasm thread nor an OS
  thread.
- **T-5.2 (join is a host API, over a bounded record).** The engine MUST
  provide a host-side join taking a `tid` and answering that thread's
  terminal status — a clean exit, or the trap that ended it — and join MUST
  remain answerable for a thread that has already exited. A returned *value*
  is not part of that status: T-1's entry shape has no results, so a clause
  promising one would promise a surface `spawn` cannot produce. The
  record that makes it answerable MUST be bounded: **consumed by a join, or
  dropped at shutdown.** There is **no guest-visible join primitive**; a
  guest that needs one builds it over T-3's futex.
- **T-5.3 (a trap does not stay silent, in two channels).** A trap that ends
  a thread MUST be retained and reported to the host without a join, through
  **both** the next host entry into the instance **and** a retrieval that
  requires no host entry at all.
  *Because a guest-side join built over a futex is never notified by a
  thread that trapped, and because a guest whose only live thread is parked
  in `memory.atomic.wait` never makes a next host entry.*
- **T-5.4 (shutdown ends every thread, and waits).** Engine shutdown MUST
  end every thread of the instance: one executing guest code at its next
  safepoint (§3 SP-1's interval), one suspended in `memory.atomic.wait` by
  trapping it out of the wait rather than by returning one of that
  instruction's defined results, one parked in a blocking host call by §5
  H-3's cancellation. Shutdown MUST wait for the resulting unwinds, so that
  no guest instruction of the instance executes after shutdown returns. A
  case that provably cannot be ended MUST be named in the engine's
  documentation and reported as shutdown's error rather than returned over
  silently.
- **T-5.5 (no reuse).** A `tid` is never reused within an instance.
  *T-5.1–T-5.5 stamped by Scott on #12 (ADR 0071), resolving §10.3, which
  the clause previously deferred its whole subject to. Three of the five
  carry a correction the stamp made to what was recommended, recorded
  because each names a hole the recommendation had. T-5.3's second channel:
  "reported at the next host entry" leaves exactly the silence it repairs
  for a guest whose last live thread is parked in a futex. T-5.2's bound: a
  status record nobody joins is otherwise retained forever, which is the
  measured `world.members` growth wearing a smaller struct. T-5.4's wait:
  trapping a waiter out is itself what converts the unbounded case into a
  bounded one — after it every thread is on a terminating path — so
  declining to wait bought nothing and left a shutdown that returns while
  guest code runs. What the amendment does not do is invent guest grammar:
  no join instruction, so §9's gate accounting and the `gate:threads` board
  are untouched by it.*
- **T-6.** A guest's non-shared global storage is per-agent. Each agent
  created under T-1 has its own storage for every global the module *defines*;
  an imported global names a cell the exporting instance owns, and its storage
  is not duplicated. The engine initializes a spawned agent's defined globals
  from the module's initializers, as at instantiation. The agent the host
  observes through the public boundary is the instance's initial agent, whose
  storage is the instance's.
  *T-6 stamped by Scott on #806 (ADR 0089), 2026-09-19, with the T-4 append
  above. Occasioned by building the fork rather than by re-reading §2: a Go
  guest could not run two Ms at all, because Go's wasm backend keeps its
  entire register bank in mutable globals and every agent shared the
  instance's. Four facts were witnessed before this clause was drafted
  (#805), including the spawned agent's write reaching its spawner and the
  emitted spawn trampoline's own `global.set 2` / `global.set 0`.*

## §3. Safepoints and preemption

- **SP-1.** Preemption is **engine-native**. The engine MUST implement
  epoch/safepoint checks (loop back-edges and call sites) such that a host
  request `stop(deadline)` brings every guest thread to a safepoint within a
  bounded, configurable interval. The guest runtime MUST NOT need to
  self-instrument its own code generation to be stoppable.
- **SP-2.** A thread blocked in a host call or in `memory.atomic.wait`
  counts as **at a safepoint** for stop-the-world purposes, and the engine
  MUST guarantee it cannot touch guest memory until it re-enters through a
  boundary that observes the stop (this is `entersyscall`/`exitsyscall` as
  an engine guarantee rather than a runtime convention).
- **SP-3.** The engine MUST expose a deadline/timer wake facility as a
  first-class API whose delivery channel is **disjoint from guest-visible
  synchronization state**. Engine timer machinery MUST NOT write to memory
  locations that guest scheduler notes alias.
  *Provenance: the bell. Stage-3 taught bell ≠ event queue; the D20 hunt's
  candidate-(ii) round taught that even suspecting bell-writes-alias-notes
  costs a full investigation. Burroughs makes the aliasing impossible by
  construction rather than absent by luck.*
- **SP-4.** `stop()` MUST compose with §2: stopping the world with N threads
  parked in host calls completes without waking them.
- **SP-5.** An agent suspended in a blocking excursion — whether in a host call
  under §5 or in a guest-called built-in under H-4 — is not executing guest code
  and is at a safepoint for the purposes of SP-1. `Stop`'s deadline is therefore
  satisfiable while agents are suspended; a suspended agent does not require
  resumption to reach a safepoint, and SP-1's and SP-2's predicates are
  unaffected.
  *Added by Scott's stamp on #737, dated 2026-09-12 (`gate:async`, ADR 0086,
  first guest recon #734). States the consequence of §5 H-4 for stop-the-world;
  a consequence of text already stamped, so an append rather than an amendment.*
- **SP-6.** Writes performed while every agent is stopped — by the stopping
  agent or by the host between `Stop` completing and `Resume` being called — are
  visible to every resumed agent without further synchronization, across the
  whole of the shared address space, and are ordered before any memory operation
  the resumed agent performs after `Resume` returns. `Resume` is an acquire edge
  for every agent it resumes, as `Stop` is a release edge for every agent it
  stops (SP-2's inverse). A resumed agent requires no fence, no atomic access,
  and no re-read to observe them.
  *Added by Scott's stamp on #743, dated 2026-09-12. The consumer is Phase 4's
  threaded tier — Go's garbage collector stopping the world through host
  safepoints, mutating the heap, and resuming mutators that read it through
  ordinary loads. Found by the §4 battery recon (#742, finding F2) before any
  case was written. The "across the whole of the shared address space" clause is
  load-bearing: a GC moves and rewrites objects the resumed mutator touches
  through ordinary loads, so an edge scoped to a narrower set of locations would
  not carry the guarantee. This is a new normative guarantee (B-MM-1's
  enumeration was silent on the `Resume`-after-`Stop` crossing), so an amendment,
  not merely a consequence.*

## §4. The boundary memory model

*The heart of the contract. Every clause here descends from the host-wake
visibility gap (D20): on the browser host, `Atomics.notify` establishes
happens-before for the notified word only; a sibling field's store
propagates separately and can lag the woken agent's resume even when the
read occurs under a freshly acquired lock. Native futex wake has no such
gap. The downstream fix in the guest was a bounded spin; Burroughs exists so
that spin is unnecessary.*

- **B-MM-1.** Every host→guest transition — host-call return, trap resume,
  async wake, stack-switch resume — MUST constitute an **acquire edge over
  the entire shared address space** for the resuming agent. Every
  guest→host transition MUST constitute the corresponding release edge.
  Equivalently: a sequentially-consistent fence at the boundary, both
  directions.
  *Appended by Scott's stamp on #743, dated 2026-09-12. The crossings B-MM-1
  enumerates are not exhaustive as written. `Resume` following a `Stop` is a
  further crossing at which the boundary memory model applies; its guarantee is
  stated at §3 SP-6 and is not restated here (one authority per fact).*
- **B-MM-2.** A wake delivered to a waiting agent MUST synchronize **all**
  writes that happened-before the wake on the waking agent — not only the
  futex word. "The notified word only" is expressly non-conforming.
- **B-MM-3.** The engine MUST NOT hold engine-internal locks across a guest
  resume, and MUST NOT resume a guest agent in a state where a previously
  acquired guest lock is held without the acquire edge of B-MM-1 having
  been established. A lock held across an async boundary without a
  synchronization edge is the hazard class; the contract closes it for
  every field, not per-field.
- **B-MM-4.** Each host call's memory-publication semantics MUST be
  documented in its signature. The default, absent annotation, is
  sequentially consistent.
- **B-MM-5.** These guarantees are **testable**: the conformance suite (§9)
  MUST include a litmus battery for boundary edges — including the
  sibling-field-after-wake case — run on both a TSO and a weakly-ordered
  platform.
  *Provenance: mac/ARM exhibited what janus/x86-TSO structurally could not;
  a contract clause without a weak-memory witness is a wish.*
  *Note, non-normative: the weak-memory witness is `scripts/hwlitmus.sh`
  (#1126). It discriminates on Apple arm64 for SB and MP: with ADR 0054's
  atomics removed, the forbidden outcome appears there, and with them in place
  it does not. On Graviton3 and x86-64 the interpreter's store-to-load latency
  hides the reorderings, so its zeros there are not evidence. "Weakly-ordered
  platform" is therefore not one thing, and a reader of this clause should know
  which platform its evidence rests on. The note changes no MUST; it goes stale
  if a compiler tier changes that latency, and is re-read then. Added on Scott's
  answer, in session, 2026-10-28: "no objection to all five, go ahead on the
  repo" (relayed in the chair's addendum of 2026-10-28; #1126, option B).*

## §5. Blocking host calls

- **H-1.** A blocking host call blocks **its thread only**. No global loop,
  no starvation of sibling agents, no requirement that the guest reach an
  event-loop turn for siblings to make progress.
- **H-2.** Host calls MUST NOT re-enter the guest on the caller's stack
  (no surprise reentrancy). Callbacks, if ever offered, are delivered via
  §6 readiness, never by nested guest entry.
  *Amended by Scott's stamp on #694, dated 2026-09-10. H-2 governs host
  functions registered by the embedder. The engine's canonical-ABI adapter
  may invoke, on the calling agent's stack, exactly the `realloc` and
  `post-return` functions named in the canon lower's options, and no other
  guest function; these run as ordinary guest execution of that agent —
  safepoints honored, faults attributed to the guest — not as host code.
  Provenance: the Component Model's own lowering calls the callee's `realloc`
  during a lower, on the current stack, even for a zero-length list
  (`definitions.py` `store_list_into_range` → `cx.opts.realloc`), and runs
  `post-return` after; the first `wasi:cli/run` component built by
  cargo-component reaches both through a `$imports` funcref trampoline. The
  embedder boundary is untouched: a `HostExtern` still has no guest entry
  point, which stays H-2's enforcement for the case H-2 is about.*
- **H-3.** Cancellation: a thread parked in a blocking host call MUST be
  interruptible by engine shutdown and MAY be interruptible by a
  guest-visible cancel primitive.
  *§10.4 resolved by Scott's stamp on #13 (ADR 0160), dated 2026-12-04. The MUST
  is met by `WASIP1Process.Close` (and the teardown `WASIP1Config.Run`
  shares with it) and by `Component.Close`: every host call that can wait
  outside the engine waits on its call's context, and a census keyed by host
  function fails on one that does not (ADRs 0157–0159). The core `Instance`
  links no host function, so the clause is vacuous there. One case is named
  under T-5.4 rather than ended: a target swapped for a FIFO between an
  open's `Stat` and the open itself is opened on the agent's thread, and
  `Close` reports it as `ErrCloseIncomplete`. The MAY is v3's: on the
  component path the guest-visible cancel is the Component Model's own
  `subtask.cancel`, and this contract defines no primitive beside it, so that
  one cancellation design is aligned with WASI 0.3 rather than two.*
- **H-4.** The canonical built-ins `waitable-set.wait`, `waitable-set.poll`,
  `stream.read`, `stream.write`, `future.read`, `future.write`, and
  `subtask.cancel` may suspend the calling agent. These are guest-called
  suspensions, not host-registered imports, and §5's existing clauses are not
  extended to them by this clause; H-1's guarantee governs them by the
  reference made here. A suspension arising from any of these built-ins
  suspends the calling agent only: sibling agents in the same instance remain
  runnable, and the runtime introduces no sibling starvation. Such a suspension
  is resolved by another agent of the same instance executing guest code, by
  `Close`, or by a fault. The runtime does not detect, arbitrate, or report the
  case in which every agent of an instance is suspended on waitable sets that no
  runnable agent can satisfy; that condition is a property of the guest program,
  and `Close` and the fault path remain its only exits.
  *Added by Scott's stamp on #737, dated 2026-09-12. Occasioned by the
  `gate:async` tier (ADR 0086) and its first guest (recon #734): guest-called
  suspending built-ins are a category §5's host-call clauses do not name. The
  load-bearing sentence is the reference to H-1 without widening §5's scope, so
  the stamped H-2 carve-out keeps its original subject; the last sentence settles
  guest-caused deadlock as a guest property, not an engine fault — placed here
  rather than in a later amendment because slice 1's first hang is exactly the
  moment not to be arguing it.*

## §6. The event loop and readiness (wasip3)

*WASI 0.3 (ratified June 2026) moves async into the component model:
`future<T>`, `stream<T>`, and a host-owned event loop shared by all
components. A host-owned loop is a netpoller-shaped object; Burroughs
commits to that reading.*

- **R-1.** The engine MUST expose batch readiness:
  `poll_ready(buf, max, deadline_ns) → n`, returning all currently ready
  futures/streams up to `max`; `deadline_ns = 0` is non-blocking; a blocked
  `poll_ready` MUST be wakeable by `spawn`, by wake primitives, and by
  engine shutdown (the netpoller-break analog).
  *Amended by Scott's stamp on #1334, dated 2026-11-22. A WASI 0.3 guest
  reaches readiness only through the Canonical ABI surface R-5 names, so R-1's
  `poll_ready` is discharged by that surface rather than by a separate engine
  API. "Batch" is satisfied when a guest can drain every currently ready event
  without blocking: repeated `waitable-set.poll` until it reports none, at O(1)
  per event. **The wake requirement stands, restated in that vocabulary:** a
  `waitable-set.wait` blocked on one agent MUST return when another agent of
  the same instance makes an event ready on a waitable joined to that set (a
  stream or future write, a subtask resolution, a join). It MUST also return
  when the instance or engine is shut down, as §2 T-5 shuts down any blocked
  agent. The guest's netpoller-break is a waitable the breaking agent writes;
  the engine supplies no separate wake primitive. The text above stays as the
  record of what was required before WASI 0.3 fixed the guest's surface.*
- **R-2.** Readiness is **pulled by the guest scheduler**, never pushed by
  callback into guest code. The integration point is `findRunnable`, not an
  event handler.
- **R-3.** Ordering: readiness delivery observes B-MM-1 — a future reported
  ready MUST have its payload's writes visible to the polling agent without
  further synchronization.
- **R-4.** The loop MUST be shareable across component instances per the
  0.3 model, with per-instance isolation of handle tables.
  *Appended by Scott's stamp on #1334, dated 2026-11-22. Where an instance's
  agents run in parallel (§2 T-1 inside a component), its handle table is
  shared by those agents, not per agent. Handle operations are linearizable
  with respect to each other, and an event delivered to one agent observes
  B-MM-1 (R-3) for the payload another agent wrote. Isolation between
  instances is unchanged, so this is an append rather than an amendment.*
- **R-5.** `waitable-set.wait` and `waitable-set.poll` are the guest-facing
  surface of the R-1 readiness substrate: a return from either is the guest
  pulling readiness, not the host pushing an event. The async tier introduces no
  push path. R-2's `findRunnable` discipline is unchanged by the presence of
  guest-called waiters. A `WaitableSet` is a per-instance object and is subject
  to R-4's handle-table isolation.
  *Added by Scott's stamp on #737, dated 2026-09-12 (`gate:async`, ADR 0086,
  first guest recon #734). A consequence of R-1/R-2/R-4 already stamped — the
  pull-not-push sentence is what a future async design is checked against — so
  an append rather than an amendment.*
  **This paragraph interprets R-2**, and is not a consequence of it. A
  stackless (callback) async lift's callback is invoked only after the guest's
  previous call returned `WAIT` naming a waitable set, or `YIELD`. It delivers
  the event of the set the guest named, at the point the guest chose, and is
  the callback form of `waitable-set.wait`: a pull, not a push. R-2's "never
  pushed by callback into guest code" forbids host-initiated entry into guest
  code to deliver readiness, and the Canonical ABI's callback lift is not that.
  R-2's `findRunnable` integration point governs guests with their own
  scheduler; a stackless lift delegates scheduling to the Canonical ABI's
  callback loop, which runs only at the guest's returns.
  *Appended on Scott's answer, in session, 2026-10-28: "no objection to all
  five, go ahead on the repo" (relayed in the chair's addendum of 2026-10-28;
  #1135, the chair's amended text). It reads R-2's words where R-5 had only
  followed from them, which is why it says so: an interpretation of normative
  text is the owner's stamp, not the actor's inference.*
  *Appended by Scott's stamp on #1382, dated 2026-11-24 (the v0.16.0 plan,
  #1370; ruling 4 on #1375). A host-initiated call of a component export, such
  as `wasi:http/handler#handle` once per request or `wasi:cli/run#run`, is a
  call, not a delivery of readiness, so R-2's "never pushed by callback into
  guest code" does not reach it. A guest that runs its own scheduler inside a
  stackless (callback) lift, as a Go program does when the lift's callback
  drives the Go scheduler, is a stackless lift, whose `findRunnable` consumes
  only the events the callback loop delivers at the guest's returns (`WAIT`
  naming a waitable set, or `YIELD`). That is the pull R-5 already names. R-2's
  text is unchanged, so this is an append rather than an amendment. It reads
  R-2's words where the reading above read them, which is why it is the
  owner's stamp, not the actor's inference.*

## §7. Stacks

- **S-1.** The engine implements the stack-switching proposal
  (phase-tracking; §9 gates) with **growable continuation stacks**: a
  continuation is created with an initial size and grows via an engine
  hook — the `morestack` analog — rather than failing or pre-committing
  worst case.
  *A stack-switching implementation with fixed-size continuations forces a
  goroutine model into overallocate-or-die. This clause is the single
  largest Go-partisan divergence from current prototypes.*
  *Added by Scott's stamp on #737, dated 2026-09-12 (`gate:async`, ADR 0086,
  first guest recon #734). Negative note: Burroughs' async tier as first
  implemented does not consume S-1. Each task runs on its own agent and the
  agent's goroutine is the continuation; the first async guest sync-lifts its
  export, so no continuation is captured or grown. This remains true **until a
  guest async-lifts an export**, at which point S-1's applicability is reopened —
  the expiry condition, stated so the note does not read as a settled fact later.*
  *Amended by Scott's stamp on #784, dated 2026-09-18. The expiry above fires on the
  wrong event and is corrected here, the original left visible: it was drafted on the
  inference that an async lift implies a continuation, and the mechanism falsified it.
  **S-1 remains unconsumed until a guest async-lifts an export stackfully.** A
  stackless (callback) async lift captures no continuation and does not reach this
  expiry; the second async guest (#785) async-lifts **stackless** — byte-verified as
  `(canon lift … async (callback …))`, the variant the Rust p3 toolchain emits — and
  leaves S-1 unconsumed. Provenance: found by building that guest, not by re-reading
  the note.*
- **S-2.** Switch cost SHOULD be O(register save/restore) with no host-call
  round trip on the switch path (the WasmFX libcall→native transition
  measured ~6× on microbenchmarks; Burroughs starts native).
- **S-3.** All continuation stacks MUST be enumerable and walkable at a
  §3 stop, so the guest GC can scan them. The walk interface is part of
  this contract (open: §10.5).
  *Resolved by Scott's stamp on #14 (ADR 0165): **the maps are
  engine-maintained, and the record stack is the map.** At a §3 stop, the
  engine presents every agent's running stack and every live suspended
  continuation's stack, oldest frame first. Each frame names its function,
  its instruction position, and its local and operand values, with Wasm
  references apart from numbers. Building the map costs a switch nothing.
  Which numeric values are pointers is the guest's own metadata, keyed by
  function and instruction position, and the engine maintains no pointer
  map.*
- **S-4.** Stack switches are boundary transitions for §4 purposes
  (B-MM-1 applies).

## §8. Memory

- **M-1.** `memory.grow` MUST be amortized O(pages touched): address space
  reserved up front, commit on grow, no full-copy growth path. Go will
  call it; it is not an exceptional event.
- **M-2.** The engine MUST provide a decommit hook —
  `memory.decommit(offset, len)` or equivalent host call — mapping to
  `madvise(DONTNEED)`-class behavior, so the guest scavenger can return
  memory to the OS and the RSS high-water mark is not a ratchet.
  *Amended by Scott's stamp on #1809, dated 2026-12-21. The MUST above reads
  as SHOULD: the engine SHOULD provide the hook. No Go program on wasm
  returns memory today. Stock Go's `sysUnusedOS` is empty on wasm, and so is
  the fork's `wasip3` runtime's, so a hook now would be a door no program
  uses. The only standards-track door is memory control's `memory.discard`,
  which is at Phase 1. **The SHOULD reads as MUST again when either trigger
  fires:** memory control reaches Phase 3, or a Go port's runtime calls a
  decommit. The text above stays as the record of what was required before
  §10.6's census read §8.*
- **M-3.** memory64 and multiple memories are supported (§9 gates).
- **M-4.** WasmGC is implemented for conformance (§9) and deliberately
  unoptimized. Go brings its own collector; that is the point.

## §9. Gates, conformance, and the edge

- **G-1.** Every proposal lives behind a gate. A gate's acceptance is its
  upstream spec test suite green, on both a TSO and a weakly-ordered
  platform, before default-on — modulo vectors whose sole attributed
  blocker is **#9's own deferred validator** (`ErrNotValidated`),
  attribution by the engine's own error taxonomy rather than by assertion,
  and only when the gate's own suite carries zero required-engine-execution
  defects (no missing arms, no value mismatches, no anything-else) once
  that population is set aside.
  *Experiment-gated, decision-doc-then-land — the discipline that carried
  the Go-side work is the engine's release discipline too.*
  *Amended by Scott's stamp on #230 (ADR 0025). A literal "green, full
  stop" reading is unsatisfiable by any gate for the whole of v0: #9's
  absence blocks every proposal's suite identically, since any suite
  containing a vector whose module reaches the interpreter unvalidated
  trips the same wall, and that contradicts the phase ladder the same
  contract establishes. The carve-out is named to #9 specifically, not to
  a category of validator gaps. **It retires when `ErrNotValidated` has no
  reachable call site in the engine** — a state of the code, checkable by
  grep, by `deadcode`, and by the compiler once the sentinel's declaration
  goes. No second amendment repeals it: at that state the carve-out has
  nothing left to except. It does not excuse missing arms or wrong
  answers: it excuses only the one named, structurally deferred question
  #9 has not yet been asked. Precedent: G-2's own #109 amendment, which
  named the true criterion rather than leaving a silent or ad hoc reading.*
  *Retirement condition amended by Scott's stamp on the #482 review (ADR
  0043, deliberation #483). It previously read "retires itself when #9
  lands", which is a tracker event: closing the validator umbrella is a
  state transition a person performs, and it is the correct bookkeeping
  once that issue's residue is re-pointed at the slices still holding
  work, while `ErrNotValidated`'s call sites survive it untouched. So the
  clause was satisfiable by an act that changed no code. Two corollaries,
  stated because a later reader would otherwise re-supply them wrongly:
  the carve-out's subject going empty in a gate's suite makes it **inert
  in that suite** and not retired — that zero has a second cause, a
  harness that has lost the ability to attribute — and #9's issue state is
  evidence about the condition at best, never the condition. What this
  amendment leaves untouched is the excepted population: same vectors,
  same attribution rule, same zero-defect requirement on the residue.*
- **G-2.** Tracked set at v0.1: **all of Wasm 3.0 core**; threads;
  stack switching (pre-phase-4, tracked); component model + WASI 0.3.
  Wasm 3.0 core is the ten features the spec's own release appendix lists
  (`document/core/appendix/changes.rst`, "Release 3.0"): extended
  constant expressions, tail calls, exception handling, multiple memories,
  64-bit address space, typeful references, garbage collection, relaxed
  vector instructions, profiles, custom annotations.
  *Amended by Scott's stamp on #109. The clause previously named six of
  the ten in a parenthetical, and the enumeration was load-bearing:
  extended-const was absent, so a decoder that rejected nine valid suite
  modules read as tracking the set correctly. An enumeration is a sample
  and a sample has a blind spot by construction, so the normative fact is
  now "all of 3.0 core" and the list is a derivation from the appendix,
  auditable rather than illustrative. Two of the ten are not gates and
  say so where gates are declared: profiles is an execution mode, and
  custom annotations is a text-format rule the lexer already implements.*
- **G-3.** **The neutrality guarantee is G-1.** Partisanship lives only in
  §§2–8's API surface and in optimization priorities — never in
  conformance. No guest may be broken to make Go faster.
  **The guarantee has a ceiling, and it is part of the guarantee.** The
  upstream suites are a corpus of *rejections*: a vector asserts that a
  named module is refused, and is satisfied by a refusal for any reason.
  So no vector can witness a defect in the **accept direction** — a rule
  that admits an invalid module, or refuses a valid one, or answers
  correctly for a wrong reason, scores green by construction. A green
  bounds what has been refuted; it does not certify what is correct.
  Accept-direction correctness is therefore established by controls
  against the reference, never by the board, and a claim resting on a
  green states which direction it is in.
  *Ratified, not introduced, by Scott's stamp on the #486 review (ADR
  0046, deliberation #442), dated 2026-08-22. This is a property of a
  negative-vector corpus, so it held from genesis and every verdict this
  project has ever recorded was already bounded by it; the clause is
  written down because 243 sites in the tree cited **G-3** for it while
  §9 stated it nowhere, and a citation whose referent does not exist
  leaves a reader unable to tell whether the code or the contract moved.
  It lands on G-3 rather than as a new clause because G-3 is what names
  the neutrality guarantee, and this is that guarantee's limit — the
  same subject from the other side. Zero of those 243 sites cited G-3
  for its first two sentences, so the reading being ratified is the only
  reading the tree has ever used. The existing sentences are untouched
  and remain normative.*
- **G-4.** The Burroughs conformance battery = upstream suites + the §4
  litmus battery + a Go-runtime torture set (STW under load, checkdead
  soundness both directions, sleeper-deadlock inverse control) promoted
  from the wasip1 port's batteries into permanent CI.
  *The judge needs a judge: positive controls for the classifiers ship in
  the same battery.*
- **G-5.** A feature **ahead of the spec** lives behind a **speculative**
  gate, which is a distinct class from G-1's. A standard gate becomes
  default-on when its proposal's upstream suite is green (G-1). A
  speculative gate has no such suite to be green against, so it is
  **never default-on while it is ahead of the spec**: it becomes merely
  *eligible* for a G-1 flip when the spec catches up and an upstream suite
  exists to judge it. Each speculative feature carries its own decision
  doc stating the goal it serves, the draft or rationale it follows at a
  pinned revision, and **what retires it** — refactored to match the
  shipped spec, proposed upstream, or deprecated if the spec goes another
  way. Speculative behaviour is **kept off the conformance board**: it
  carries its own witnesses, and a check keeps it from counting toward the
  spec numbers. A guest artifact that depends on a speculative gate is
  **labelled as such**, so a Burroughs-only artifact cannot be mistaken
  for a portable one.
  *The board's number has to keep meaning "conforms to the spec", and a
  gate with no suite cannot be judged by G-1's criterion — so the honest
  move is a second class rather than a weaker reading of the first.
  G-1's acceptance test is not merely unmet for a speculative feature; it
  is unaskable, and a criterion that cannot be asked is not a bar that has
  been lowered.*
  *Two kinds sit in this class and their costs differ, which the decision
  doc must name. **Implementing an unfinished proposal early** is a bet on
  a document that will change: the cost is tracking its revisions, and the
  pinned revision is what makes drift visible. **A Burroughs extension**
  the spec has not contemplated is a bet on a future the spec has not
  written: the cost is reconciling with it later, and contributing the
  idea upstream is what converts that liability into the first kind.
  Neither cost is paid by the conformance board, which is the point of
  keeping them off it.*
  *The boundary, stated because the nearest case sits just outside it:
  going beyond the spec's **guarantees** while staying inside what the
  spec **permits** is not speculative. G-5 applies only to behaviour the
  spec does not yet define or permit at all.*
  *The boundary case is ADR 0028. Relaxed SIMD is a standard proposal and
  flipped through an ordinary G-1 — its own suite green, 77 pass / 0 fail
  / 0 unsupported / 0 gated across the seven `*relaxed*.wast` files,
  identical on both architectures, satisfying G-1's literal reading. What
  exceeds the spec there is the **lowering choice**: the proposal permits a
  set of results per instruction and Burroughs picks one deterministically
  and uniformly, which is a guarantee stricter than the spec requires.
  That is the "Burroughs extension" kind in miniature — a property chosen
  for this project's goals that the spec does not promise — and it needed
  no speculative gate and stays on the board, because the choice is one
  the spec itself permits. It also already practises G-5's own-witness
  rule: the uniformity guarantee is held by
  `TestRelaxedLoweringChoicesArePinned`, because no spec vector can
  measure it.*
  *See ADR 0093 for the deliberation and the retirement conditions this
  clause requires of each speculative feature.*

## §10. Open questions

1. Value representation & dispatch — **resolved** by Scott's sign-off on
   #1851 (ADRs 0002 and 0202): the interpreter is an internal-form rewrite
   dispatched by a `switch`, over bare `uint64` slots with a parallel
   reference array (0002). The compiler tier, behind `gate:compiler`,
   generates machine code for amd64 and arm64 from an SSA pipeline ported
   from wazero's, entered through Go assembly (0202). The interpreter runs
   every module the tier declines and every platform it does not target,
   and it is the tier's oracle on all of them. Kept in place for item 3's
   reason.
2. Component model scope — **resolved** by Scott's stamp on #11 (ADR
   0173): the engine owns the canonical ABI's lifting and lowering and the
   async/task machinery, in pure Go, judged by the pinned reference model
   and the upstream component-model suite. wasm-tools is a toolchain and a
   committed cross-check, never a runtime dependency. Kept in place for
   item 3's reason.
3. Thread exit/join/detach semantics (T-5) — **resolved** by Scott's stamp
   on #12 (ADR 0071); the answer is T-5.1–T-5.5. Kept in place rather than
   struck, because deleting an item renumbers every item below it and every
   citation to §10.4 (H-3) with them.
4. Cancellation of blocked host calls (H-3) — **resolved** by Scott's stamp
   on #13 (ADR 0160): the MUST is engine shutdown, and the MAY is the
   Component Model's `subtask.cancel`, a v3 matter. Kept in place for item
   3's reason.
5. The continuation walk interface for GC scanning (S-3) — **resolved** by
   Scott's stamp on #14 (ADR 0165): engine-maintained maps, where the
   engine's record stack is the map and the guest keeps its pointer maps.
   Kept in place for item 3's reason.
6. **GOOS=wasip3 ABI negotiation**: which of §§2–8 become the reference
   host requirements in an eventual Go port proposal, and which stay
   Burroughs extensions — **resolved** by Scott's stamp on #15 (ADR 0191):
   each clause is classed for a single-agent and a threaded `wasip3` port in
   [§10.6's answer](#106s-answer-the-census-of-28-for-gooswasip3), below.
   Kept in place for item 3's reason.
7. Contract versioning — **resolved** by decision 0004 (Scott, 2026-07-30):
   the contract versions independently of the engine, and every release
   states which contract version it implements. Kept in place for item 3's
   reason.

### §10.6's answer: the census of §§2–8 for `GOOS=wasip3`

Each clause of §§2–8 is classed for two `wasip3` ports (ADR 0191). The
**single** port is the stock-shaped one an upstream proposal would start
from: a component the fork builds without `burroughsspawnp3`, run on the
default path. The **threaded** port is the fork's `burroughsspawnp3` build,
run through the same entry points with `gate:cm-shared-memory` opted in.

A clause is a **requirement** when three things hold (ADR 0190):

- a Go program the fork builds exercises it on a public path, judged by
  stock Go's output;
- its witness shows the clause was reached;
- every other mechanism a Go port could use instead is ruled out.

Otherwise it is an **extension**, and its reason names the fork's choice
where the fork exercises the clause. A requirement can need a clause's
mechanism and not its door, and its reason then says the door is an
extension.

The table is the registry `internal/testenv/testdata/host-clause-census.tsv`,
row for row. The registry also names each requirement's witness and cites
each row's reading on #1807. `TestEveryHostClauseIsCensused` fails when the
two differ.

| Clause | Profile | Class | Reason |
|---|---|---|---|
| T-1 | single | extension | the profile starts no thread: GOMAXPROCS is 1 and newosproc is never reached |
| T-1 | threaded | requirement | the mechanism, an agent per M on its own OS thread over the shared memory, is required: four execute guest code at once; the door, burroughs:threads/spawn, is an extension |
| T-2 | single | extension | the fork's choice: a sync lift of the async-typed run that blocks in waitable-set.wait; a callback lift, the fork's own serve shape, blocks nothing |
| T-2 | threaded | requirement | every M, the first included, sleeps in memory.atomic.wait32, and js's m0 carve-out is ruled out; the host agent's waits are woken by notify |
| T-3 | single | extension | the memory is unshared and the lock layer never waits on a futex |
| T-3 | threaded | requirement | the lock layer's futexsleep and futexwakeup are wait32 and notify, and waits are ended by notifies; latency is not asserted |
| T-4 | single | extension | with one agent the slot is the module's g global, which core wasm provides |
| T-4 | threaded | requirement | g is a global that T-6 makes per-agent, read at a global's cost; witnessed with T-6 |
| T-5 | single | extension | the profile has no second thread |
| T-5 | threaded | extension | the fork's choice: stock wasm's gdestroy carve-out reuses a locked goroutine's M, so no Go M returns before shutdown; one that traps ends the run, which is T-5.3's row |
| T-5.1 | single | extension | the profile has no second thread |
| T-5.1 | threaded | extension | no Go M returns before shutdown, and one that traps is reported by T-5.3's channels, so no exit goes unobserved |
| T-5.2 | single | extension | an embedder's API: no Go program calls a host-side join |
| T-5.2 | threaded | extension | an embedder's API: no Go program calls a host-side join, and Go never joins an M |
| T-5.3 | single | extension | a trap there is the task's own, reported as the call's |
| T-5.3 | threaded | requirement | a spawned M's trap must reach the host or the run hangs with the first M parked in a wait |
| T-5.4 | single | extension | the profile has no thread to end |
| T-5.4 | threaded | requirement | every threaded run ends with spawned Ms parked in a wait, which shutdown ends |
| T-5.5 | single | extension | the component door returns no tid, so no Go program sees one |
| T-5.5 | threaded | extension | the component door returns no tid, so no Go program sees one |
| T-6 | single | extension | the profile has one agent |
| T-6 | threaded | requirement | Go keeps its register bank in mutable globals, so two Ms sharing them share a stack pointer |
| SP-1 | single | extension | no wasip3 Go program asks the engine to stop or preempt it, and no public path stops a component; the hang this leaves is #1814 |
| SP-1 | threaded | extension | no wasip3 Go program asks the engine to stop or preempt it, and no public path stops a component; the hang this leaves is #1814 |
| SP-2 | single | extension | the guarantee is the engine half of an engine stop, which no wasip3 Go program has |
| SP-2 | threaded | extension | the guarantee is the engine half of an engine stop, which no wasip3 Go program has; Go counts an M in a system call as stopped itself |
| SP-3 | single | requirement | every Go timer is a wait-for, and spinning or a sync wait-for alone is ruled out; the witness counts timer events delivered by waitable-set.wait, since a sync-shaped wait gives this program the same output |
| SP-3 | threaded | requirement | the same timer on every M, and a futex timeout cannot also wait on the netpoller's I/O; the witness counts timer events delivered by waitable-set.wait on p3sleep's burroughsspawnp3 build |
| SP-4 | single | extension | no wasip3 Go program has a stop to compose |
| SP-4 | threaded | extension | no wasip3 Go program has a stop to compose |
| SP-5 | single | extension | no wasip3 Go program has a stop |
| SP-5 | threaded | extension | no wasip3 Go program has a stop |
| SP-6 | single | extension | no wasip3 Go program has a stop |
| SP-6 | threaded | extension | no wasip3 Go program has a stop; Go's own restart after a collection is a futex wake, read under B-MM-2 |
| B-MM-1 | single | requirement | the host copies stdin into the guest's buffer off the agent's goroutine and the guest reads it after its wait; a guest fence cannot reach the host's write; the witness counts those bytes, and a late write changes the output |
| B-MM-1 | threaded | requirement | the same on p3stdin's burroughsspawnp3 build over its shared memory, where a free instance's delivery takes no run slot |
| B-MM-2 | single | extension | there is no second agent, and a host's wake is B-MM-1's |
| B-MM-2 | threaded | extension | Go synchronizes through the futex word's own atomics, an Xchg before the wake and a Load after it, so no Go program relies on the wake publishing more than the word |
| B-MM-3 | single | requirement | every Go guest resumes after every waitable-set.wait, and a port cannot avoid being resumed; the witness counts the resumes, and the table's lock held across one hangs the run; the source control covers every other engine lock |
| B-MM-3 | threaded | requirement | the same on every agent of p3stdin's burroughsspawnp3 build |
| B-MM-4 | single | extension | every host call a Go program makes is a WASI import, which carries no annotation and takes the SC default; the rule binds embedder host functions, which #804 declined |
| B-MM-4 | threaded | extension | every host call a Go program makes is a WASI import, which carries no annotation and takes the SC default; the rule binds embedder host functions, which #804 declined |
| B-MM-5 | single | extension | a property of Burroughs's own conformance suite, not of the host a Go port runs on |
| B-MM-5 | threaded | extension | a property of Burroughs's own conformance suite, not of the host a Go port runs on |
| H-1 | single | extension | the profile has one agent, so no sibling agent exists for a blocking call to starve |
| H-1 | threaded | requirement | reached through H-4's reference: an M suspended in waitable-set.wait leaves its siblings running; the runtime's one blocking import, usleep's sync wait-for, is not called in the run |
| H-2 | single | requirement | the start's get-arguments and get-environment lower lists through cabi_realloc, the run's only entry made inside a host call; a re-entrant callback design has no push path to use |
| H-2 | threaded | requirement | as single, and each spawned M starts on its own stack, not a caller's; a re-entrant callback design has no push path to use |
| H-3 | single | extension | a run ends with no agent parked, and a served instance's shutdown is the embedder's own lifecycle |
| H-3 | threaded | extension | the fork's choice: its Ms park in futex waits (T-5.4) and waitable-set suspensions (H-4's, which Close ends), and its one blocking import, usleep's sync wait-for, is bounded by its duration |
| H-4 | single | extension | the fork's choice: the run guest suspends its one agent in waitable-set.wait, where a callback lift, its serve shape, suspends nothing |
| H-4 | threaded | requirement | a spawned M has no callback of its own, so its readiness waits suspend: under load, one M suspends in the shared netpoller's set while siblings run; spinning on poll is ruled out |
| R-1 | single | requirement | the waitable set is the component model's only readiness substrate: the netpoller drains several ready events by consecutive polls, and sync-lowering every call is ruled out by a program that waits on a timer and I/O at once |
| R-1 | threaded | requirement | as single, and netpollBreak's write from one M ends another M's parked wait on the one shared set; a bounded wait with no break is the fork's fallback, not a replacement |
| R-2 | single | requirement | the run's scheduler pulls from findRunnable, and the run makes no entry but its call and reallocs inside host calls; the component model has no push path, and a host that pushed would re-enter the guest (H-2) |
| R-2 | threaded | requirement | as single, and each spawned M's start is its only other entry |
| R-3 | single | requirement | B-MM-1's reason: a stdin payload the host copied off the agent is read after the event reports it ready, and a payload landing after its event changes the output |
| R-3 | threaded | requirement | as single, on the threaded build of the same guest |
| R-4 | single | extension | a Go program is one component instance, and no Go program composes with a second |
| R-4 | threaded | requirement | every M uses the one shared waitable set, so an M takes events of copies other Ms started; per-agent tables would confine the netpoller to one M, a scheduler redesign and not a port binding |
| R-5 | single | requirement | R-1's surface: the netpoller takes events by both waitable-set.wait and waitable-set.poll |
| R-5 | threaded | requirement | as single, with every M's events taken through the one shared set |
| S-1 | single | extension | the component path refuses stack switching (#1592), and Go's own stacks in linear memory grow by its morestack |
| S-1 | threaded | extension | the component path refuses stack switching (#1592), and Go's own stacks in linear memory grow by its morestack |
| S-2 | single | extension | no wasip3 Go program reaches a continuation |
| S-2 | threaded | extension | no wasip3 Go program reaches a continuation |
| S-3 | single | extension | no continuation exists and no public path stops a component |
| S-3 | threaded | extension | no continuation exists and no public path stops a component |
| S-4 | single | extension | no wasip3 Go program reaches a continuation |
| S-4 | threaded | extension | no wasip3 Go program reaches a continuation |
| M-1 | single | requirement | Go's allocator calls memory.grow and every alternative is ruled out; the witness reads a mapped reservation grown in place, never relocated, since a relocating grow gives this program the same output |
| M-1 | threaded | requirement | a shared memory cannot relocate under a live sibling, so the output depends on it; the witness reads grows in place made while a sibling agent could hold the image, and none relocated |
| M-2 | single | extension | no Go program on wasm decommits: stock Go's and the fork's sysUnusedOS are empty, and memory control's memory.discard is Phase 1; by Scott's stamp on #1809 the MUST reads SHOULD until memory control reaches Phase 3 or a Go port's runtime calls a decommit |
| M-2 | threaded | extension | no Go program on wasm decommits: stock Go's and the fork's sysUnusedOS are empty, and memory control's memory.discard is Phase 1; by Scott's stamp on #1809 the MUST reads SHOULD until memory control reaches Phase 3 or a Go port's runtime calls a decommit |
| M-3 | single | extension | GOARCH=wasm emits one i32 memory, so no Go program reaches memory64 or a second memory; Burroughs supports both for Wasm 3.0's conformance |
| M-3 | threaded | extension | GOARCH=wasm emits one i32 memory, so no Go program reaches memory64 or a second memory; Burroughs supports both for Wasm 3.0's conformance |
| M-4 | single | extension | Go brings its own collector in linear memory and declares no GC type; Burroughs implements WasmGC for conformance |
| M-4 | threaded | extension | Go brings its own collector in linear memory and declares no GC type; Burroughs implements WasmGC for conformance |

---

*v0.1 — drafted before the first line of engine code, as required.*
