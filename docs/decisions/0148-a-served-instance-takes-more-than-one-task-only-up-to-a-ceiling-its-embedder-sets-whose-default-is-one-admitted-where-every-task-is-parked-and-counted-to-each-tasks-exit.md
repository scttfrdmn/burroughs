# 0148 — A served instance takes more than one task only up to a ceiling its embedder sets, whose default is one, admitted where every task is parked and counted to each task's exit

Date: 2026-11-30 · Status: **accepted**, 2026-11-30, on Scott's ruling in session: option (b), *"Embedder ceiling, default 1"*, recorded by the actor it was given to on [#1429](https://github.com/scttfrdmn/burroughs/issues/1429#issuecomment-7286085426). That record has no independent provenance, so the commits resting on it are `Ratio-Class: carried`. What the ruling decided is a capability and its constraint: whether a served instance may hold more than one task at once, and **who says so** (an embedder's setting, option (b), or a declaration the component carries, option (c), or both). Each is public surface, which the #647 review keeps as an escalation subject (*"Escalate only for: contract (§) text, public API surface, reversing a stamped ADR"*), and the v0.17.0 plan names this one ahead of code (#1422, row 7: *"If that needs a public knob … it escalates to Scott as public API before code"*). The mechanisms beneath the surface are the actor's, and are written here as the decisions the implementation takes now that the ruling has picked the surface. No contract text changes. ADR 0137's count to the task's exit is kept, and its one task per instance holds at the default, so no stamped ADR is reversed. **Nothing here is implemented**: this is E3's design step, ordered in session, so its commit is `Ratio-Class: carried`. Filed against [#1429](https://github.com/scttfrdmn/burroughs/issues/1429), E3 of the v0.17.0 plan ([#1422](https://github.com/scttfrdmn/burroughs/issues/1422)), after F15 ([#1428](https://github.com/scttfrdmn/burroughs/issues/1428)).

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

[ADR 0137](0137-a-request-is-a-host-call-of-handle-on-an-instance-that-serves-one-task-at-a-time-reused-only-after-its-task-exits-and-a-failure-before-the-answer-is-a-fixed-500.md)'s pool (`internal/component/hostserve.go`: `HTTPServer.take`, `HTTPServer.release`, `serveRequest.answered`, `serveRequest.finish`, `HTTPServer.instances`) gives each instance one task at a time. An instance returns to the pool only once that task has exited and its response has finished, both cleanly. At most 16 are kept idle (`serveIdleMax`), and anything unclean closes the instance. It chose that because a wit-bindgen guest panicked under wasmtime's concurrent reuse: p3serve failed 4 of 32 `/hello` and 15 of 32 `/big` in a burst. F15 has since made the fork's Go reactor serve N tasks on one instance (#1428). On wasmtime 49.0.3 `serve -S cli` at default reuse, all eight of F15's sequential `/hold`s sit in one instance, with markers `[1 2 3 4 5 6 7 8]`, where Burroughs reads `[1 1 1 1 1 1 1 1]`. E3 decides how a served instance comes to take a second task without breaking the guests ADR 0137 protects.

**The direction** (contract §0, performance-partisan). A Go service's held requests (long polls, streams, a handler waiting on a peer) are parked tasks. On the thesis workload, a parked task costs a goroutine and some heap inside an instance that already exists, while a fresh instance costs a walk and the Go guest's first entry, which is the cost ADR 0141 left per instance as a named limit (R1's ranked cost 3, [#1423](https://github.com/scttfrdmn/burroughs/issues/1423)). Correctness-neutrality is not at stake in the choice of default: the pin admits a second task whenever the first is suspended (below), so admitting it and declining to are both conformant. The default is a safety posture towards guests that do not protect themselves.

### What makes the wit-bindgen guest fail, read this step: the guest, on any engine

**ADR 0137 placed the failure in wasmtime, and the guest's own code puts it in the guest.** ADR 0137 reads wit-bindgen 0.61.1's `start_task` assertion as a check of `context.get 0`, which the pin starts empty for every Thread and Burroughs keeps per task (`callerStorage`). From that it concludes *"wasmtime 49.0.3 is the one that fails it."* For p3serve's build, that reading is wrong. p3serve is built for `wasm32-wasip3` with `default-features = false`, so wit-bindgen's `task_state` module is the `target_env = "p3"`, no-`std` arm (`src/rt/async_support.rs`, `mod task_state`). That arm calls `wit_bindgen_0_61_1_get_task_context` and `_set_task_context`, from the prebuilt C shim `src/rt/wit_bindgen_cabi_wasip3.c`, which declares `static _Thread_local void *task_context`. In the prebuilt object `libwit_bindgen_cabi_wasip3.a` that variable is in `.bss.task_context`, not `.tbss`, and the object's `target_features` are `-shared-mem`. So the `_Thread_local` was compiled as an ordinary static. In p3serve's core module, `wit_bindgen_0_61_1_get_task_context` loads one fixed address (`__memory_base` + 1071116). The rest of the guest is per task: context slot 0 is its stack pointer (`__wasm_get_stack_pointer` is `context.get 0`), and wit-component's wrappers call `__wasm_task_hook` around every entry (an event code before the export and the callback, and another after), whose `__wasilibc_task_hook` allocates a block at a task's start and sets the TLS base into it. **The task word alone is one per instance.**

`start_task` asserts the word is null and stores the new task's state in it. `callback` reads the word, nulls it while it runs, and stores the state back when it returns `WAIT` or `YIELD`. So whenever one task of an instance is suspended, the word holds that task's state, and **a second task's entry panics at the assertion, on every engine that admits it**. That includes the pin, which admits it (below). It needs no burst: one suspended task is enough. It also explains the neuter ADR 0137 recorded without a cause: released at its answer, *"the held echo's instance takes the next request, which is answered with the page … though Burroughs keeps context slots per task."* That page is this panic. That Burroughs reading is the guest's code read here, and it is not driven again in this step. Witness row 2's calibration drives it.

**Read on wasmtime 49.0.3 this step**, by a scratch client (not committed), darwin/arm64, local and unmeasured, against `serve --addr 127.0.0.1:0 --no-logging-prefix p3serve.wasm`, 10 runs per cell. The client parks a first task, then sends `GET /hello` on a second connection. *Held echo*: a chunked `POST /echo` whose first chunk is sent and whose body is held open, with its response head read first, so the task has answered and is parked reading. *Sleep*: `GET /sleep` once its `sleep: the handler entered` line is read, so the task is unanswered and parked on a 100 ms timer.

| arm | held echo: `/hello` | sleep: `/hello` |
|---|---|---|
| default reuse | **500 in 10 of 10**, each with `panicked at …/wit-bindgen-0.61.1/src/rt/async_support.rs:614:9: assertion failed: task_state::get().is_null()` and *"worker trapped or panicked"* | 500 with the same panic in 7 of 10; 200 in 3 |
| `--max-instance-concurrent-reuse-count 1` | **500 with the same panic, 10 of 10** | 200 in 10 of 10 |
| `--max-instance-reuse-count 1` | 200 in 10 of 10 | 200 in 10 of 10 |

The held-echo column is the sequential shape F15's `/hold` phase uses, and it fails every time. The sleep column's 3 passes are runs where `/hello` arrived before the first task's turn had ended, so wasmtime sent it to a second instance: placement, not guest safety. The middle row is ADR 0137's reading that wasmtime's count ends at `task.return`.

### The committed Go guest cannot take a second task either

`internal/component/testdata/forkp3/p3svc.wasm` is C4's v0.16.0 service, built from F12-in's reactor, which serves one task in flight and **traps a second by name** (ADR 0137's option 2, from #1387). Read the same way, by a second scratch client: a `/proxy` task parked on a peer that has the guest's request and has not answered, then `GET /` on a second connection, under `serve -S cli --dir <cfg>::/config`. At default reuse, **6 of 6** runs closed the second connection with no response, with wasmtime logging a trap at `runtime.abort` ← `runtime.wasip3ReactorSecondTask` ← `runtime.wasip3ReactorHandle`. The held `/proxy` was answered 200 in each run. Under `--max-instance-reuse-count 1`, 6 of 6 answered both 200. So **"a Go guest" is not a property an admission rule can rest on**: two builds from one fork's toolchain, slice 1's and F15's, differ in exactly this.

### What the pin says about entry, and how a guest is meant to refuse

A new task of an async export waits only for backpressure, or for a callback-lifted task that holds the instance exclusively (def:Task.enter_implicit_thread:"if has_backpressure() or self.inst.num_waiting_to_enter > 0:", def:Task.needs_exclusive:"return not self.opts.async_ or self.opts.callback"). A callback task gives up exclusivity at every callback return (def:canon_lift:"inst.exclusive_thread = None"). So **the pin admits a second task whenever every other task is suspended**, and which instance a host calls is the embedder's choice. The spec's mechanism for a guest that cannot take one is `backpressure.inc`/`.dec` (def:canon_backpressure_inc). Neither guest above calls it, and Burroughs refuses both built-ins at load by name (`isBuiltAsyncBuiltin` does not list 0x24 or 0x25). A guest that protects itself that way is therefore refused, never mis-served.

### wasmtime's rule, read

In `wasmtime-wasi-http` 49.0.3, `handler.rs` `Worker::run_` makes an instance available for another request only when three things hold. Its CLI caps allow it (`should_accept_request`): `--max-instance-concurrent-reuse-count`, default 16 for p3, counted over requests that have not yet produced a response, and `--max-instance-reuse-count`, default 128 for p3, counted over every request. The pin's entry would not wait (`poll_ready_for_concurrent_call`, which reads backpressure and exclusivity). And either the instance has no request in flight, or `accept_concurrent` is set. That flag is cleared when a request is accepted (*"conservatively assuming that the new task will be CPU-bound"*), and is set again only once `run_concurrent` returns `Pending`, when no task can make progress without an event. This is F15's reading: sequential holds share an instance, and a burst of 8 lands on 8. Both knobs are the embedder's, as CLI flags. Nothing in the component is read for them except whether it is a p2 or a p3 component, which picks their defaults.

### What E3 must keep: F15's pin rules, each an engine obligation

1. **A same-instance `stream<u8>` write into a read in flight completes at once.** F15's per-task wake is a guest-owned stream, one task writing into another task's pending read.
2. **`TASK_CANCELLED` goes to the task its context slot names.** The engine delivers it in the cancelled task's own callback, with that task's context slots (`callerStorage`, per task). With one task per instance, which task received a cancel was never observable.
3. **Several callback tasks wait on different sets.** Each task's `WAIT` names its own set, and its event comes from that set (`awaitEvent`, one park per task).
4. **`YIELD` returns `EVENT_NONE` in any order.** No order among yielded tasks is promised, and no witness may assert one.
5. **A task may exit while reads it issued are pending, and their later lowerings name no thread.** The pin runs a lowering's realloc as a call of its own (def:LiftLowerContext.reallocate:"self.inst.store.invoke(realloc, on_start, on_resolve)"). Burroughs' realloc under `MayLeave` false takes the stack's slots (`callerStorage` returns nil), never the issuing task's record (read from the code, not driven). wasmtime 49.0.3 runs `set_thread(caller_thread)` in `futures_and_streams.rs` `lower` and fails the instance with `resource not present` (#1428). **E3 must not copy it.**

### A gap the code shows: the park bound cannot see the next request

A stackless park that reaches `liftParkBound` with no waker in its instance ends with `ErrLiftParkExpired` (`awaitEvent`). The wakers are host work (`hostWaitPendingLocked`: timers, producer reads, sockets, file writes, HTTP, sync lowers; [ADR 0121](0121-wait-for-and-wait-until-are-async-host-imports-on-the-hosts-monotonic-clock-cancelled-inline-and-stopped-by-close-and-a-sync-lifted-function-blocks-or-traps-by-its-type.md)'s rule). With one task per instance, a task parked on something only another request delivers can never be satisfied, so this is correct. With more than one, it is an ordinary shape: a Go handler blocked on a channel that a later request closes, which is a long poll, or a WAT reactor whose first task awaits a future its second writes. That park expires at the bound, though the next request would satisfy it. This is read from the code, not driven.

## Options

**(a) wasmtime's rule for every component.** Admit to an instance that is idle, or whose tasks are all parked after a turn, up to a fixed cap such as wasmtime's 16, and with no setting.

- *Safe for:* guests whose per-task state is reachable only through per-task context: F15's reactor and wasmtime's own test guests. **Unsafe for both committed guest families, deterministically:** p3serve panics 10 of 10 on the held-echo shape, and p3svc traps by name 6 of 6 (above). By the diagnosis above, not driven on Burroughs: p3serve's `concurrent` row (four held echoes) would put its second echo into the first's instance and fail `TestP3ServeMatchesWasmtime`. The suite's own oracle witness breaks.
- *Pool:* admission as (b) above one. Reuse per task. Close's cancel becomes observable per task. 16 idle, unchanged.
- *F15's reading:* `[1 … 8]` by default.
- *Pin rules:* all five become live by default.
- *Surface:* none. The pool's default changes for every embedder.
- *Escalation:* none by form, but it fails committed witnesses that rest on stamped readings (p3serve's, C4's). **It is not a candidate for the default.** It is named because its admission rule, with the count moved to the task's exit, is what (b) and (c) apply above one. "Plus the guest's own backpressure" is not a repair: neither failing guest calls it.

**(b) An embedder opt-in: a ceiling on live tasks per served instance, default one.** A `ComponentConfig` field that `Handler()` reads, and a `burroughs serve` flag.

- *Safe for:* every guest at the default, by construction, since the default is today's pool. Above one, safety is the embedder's assertion about the guest it deploys. An embedder who sets it for p3serve's family or for slice 1's reactor gets loud failures (the panic, the named trap). Nothing guarantees an unknown guest fails loudly: F15's neuter 2 read a guest-side defect that answers one hold's client with another's body (#1428).
- *Pool:* the mechanisms under **Choice** below: per-instance task counts; admission where every task is parked; a task's unclean end retires its instance rather than closing it; Close's per-task cancel; 16 idle instances, unchanged; and the park bound's new waker.
- *F15's reading:* `[1 1 1 1 1 1 1 1]` by default, and `[1 2 3 4 5 6 7 8]` with the ceiling at 8 or more, which is wasmtime's reading.
- *Pin rules:* vacuous at the default, as today, and live above one, each with a witness row below.
- *Surface:* one exported field and one CLI flag. It mirrors the oracle's own surface, which is two `serve` flags, and Scott's ruling 2 on E2 (#1375), under which concurrency is the embedder's.
- *Escalation:* **public API, to Scott.**

**(c) A component-declared capacity.** For example, a custom section, `burroughs:serve-tasks`, whose payload is one LEB128 `u32` N, read from the outer component at load. With no section, N is one.

- *Safe for:* every guest that does not declare it, whatever the embedder does: p3serve and slice 1's reactor carry no section. Above one, safety is the producer's assertion, made by the toolchain that knows whether its reactor supports N. This is the right party in principle: an embedder deploying a binary may not know which fork build made it.
- *Pool:* as (b), with N read from the loaded form (ADR 0141 loads once, so the section is read once).
- *F15's reading:* `[1 1 …]` until the fork's build emits the section, and `[1 … 8]` after.
- *Pin rules:* as (b).
- *Surface:* a Burroughs-only binary convention: the section's name, its encoding and its meaning, which producers would rely on and which would need documenting and versioning. A custom section changes no validity, so wasmtime and every validator ignore it. The precedent for a Burroughs-only extension is [ADR 0129](0129-a-shared-canonical-memory-is-admitted-behind-gate-cm-shared-memory-as-a-burroughs-only-extension-that-departs-from-the-pins-canonopt-rule-and-with-the-gate-off-the-rule-is-enforced-as-before.md), which departs from the pin behind a gate. This one departs from nothing, because it only narrows Burroughs' own placement.
- *Costs (b) does not have:* **no producer emits it today**, so it needs a fork row, emitting it from `buildp3.sh` or the linker, and the fork track runs one agent at a time. Whether `wasm-tools component new` preserves a core module's custom section, or the section must be appended to the outer component, is unverified. A stale or false declaration is the producer's defect, with nothing to catch it. And **an embedder cannot ask for isolation**, one task per instance, from a guest that declares more, unless (b) is added as a ceiling, which makes two surfaces.
- *Escalation:* **public surface (a format), to Scott**, plus the fork row's ordering.

**(d) Detection or adaptation, without a declaration.** No sound form exists. Each candidate fails for a reason the readings above already show:

- **Producer sniffing** (the producers section, wit-bindgen's version, the Go toolchain's build ID) is a list of known names. It cannot vouch for an unknown producer. And p3svc (slice 1, unsafe) and F15's build (safe) come from one fork's toolchain, differing by commit.
- **Static analysis** would have to show that no instance-wide state is per-task state. p3serve's offending word is one `.bss` static among thousands, and whether a static is task-specific is a whole-program property: undecidable in general, and unsound when approximated.
- **Admitting and watching for failure** pays for the failure first. A guest trap locks the store ([ADR 0105](0105-a-trap-locks-the-component-instance-and-every-later-call-is-refused-with-the-trap-because-the-pin-locks-the-store.md)), so every co-resident task fails, including a held one mid-body. Some failures are silent: cross-wired bodies raise nothing. And zero failures over a run of overlaps proves nothing.
- **The spec's backpressure** is not detection. It is the guest's own declaration, with the opposite default (admit unless the guest refuses), and neither failing guest makes it.

**(e) Both (b) and (c).** The component declares its capacity and the embedder sets a ceiling over it. *Costs:* both surfaces, both escalations, the fork row, and a precedence rule to state (the minimum of the two, or the embedder's ceiling overriding).

| | (a) | (b) | (c) | (d) | (e) |
|---|---|---|---|---|---|
| default safe for p3serve and slice 1's reactor | **no**, 10/10 and 6/6 | yes | yes | n/a | yes |
| F15 `[1 … 8]` reached by | default | the embedder's setting | a fork row | n/a | either |
| public surface | none (a default changes) | a field and a flag | a binary convention | none | both |
| escalation | none by form; fails stamped witnesses | Scott (API) | Scott (format), plus a fork row | n/a | Scott (both) |

## Recommendation

**(b): an embedder-set ceiling on live tasks per served instance, whose default is one.** (a) fails both committed guest families on the very shape E3 exists to enable. (d) has no sound form. (c) puts the declaration with the party best placed to make it, but today it has no producer, needs a fork row, and takes an embedder's isolation away unless (b) comes with it. (b) is the oracle's own model, matches Scott's ruling that concurrency is the embedder's, and changes nothing for any component served today. **(c) is declined, with its trigger recorded**: it is revisited when a producer other than the embedder needs to state capacity. For example, the fork's toolchain asks for zero-configuration serving, or a second embedder reports a misconfigured ceiling whose failure was silent. (b) then stays as the ceiling, which is (e).

### What Scott decided

**Ruled (b), with a default of one** (in session, 2026-11-30, recorded on #1429). (a), (c), (e) and a default of 16 were ruled against. The question as it was put:

**May Burroughs add an embedder-set ceiling on how many tasks a served instance holds at once, as a `ComponentConfig` field and a `burroughs serve` flag, with a default of one, so that every component served today is served unchanged? Above one, a request is admitted only into an instance whose every task is parked, as wasmtime admits it, and the count runs to each task's exit, as ADR 0137 counts it.** Two alternatives are on the record: the component declares its own capacity (c), or both (e). One sub-question rides with it: whether the default is one (recommended) or wasmtime's 16. Sixteen would make (b) into (a) for every embedder who does not set it.

## Choice

### The surface, and the signatures (the actor's)

- **`ComponentConfig.MaxInstanceTasks int`**: the most tasks one served instance holds at once, counted from admission to each task's exit. 0 is the default, one. A negative value is refused at load, naming the field. It is a field rather than an option on `Handler()`, because `Handler()` takes none (ADR 0137) and the grants it serves under are already fields. The bare `LoadComponent` serves with the default.
- **`burroughs serve --max-instance-tasks N`**, N ≥ 1, default 1, with N < 1 a usage error. **It does not reuse wasmtime's flag name**, `--max-instance-concurrent-reuse-count`, because the counts differ: wasmtime's ends at the response, and this one at the task's exit (ADR 0137's divergence, kept). A shared name with a different count would mislead a reader who knows wasmtime.
- Its documentation says that setting it above one asserts the guest supports concurrent tasks. It names the two families that do not: wit-bindgen 0.61.1's no-std wasip3 runtime, with its instance-wide task word, and F12-in slice 1's reactor, which traps a second task by name. And it says an unknown guest's failure may be silent.

### The pool, above one (at one, every rule below reduces to ADR 0137's)

- **Per-instance state.** Each instance the pool holds carries its live tasks, the tasks admitted that have not yet reached their first suspension point, and a *retired* mark. `HTTPServer.instances` grows a per-instance view for the witnesses.
- **Admission (`take`)** chooses in this order:
  1. an instance in service, below the ceiling and not retired, whose every task is parked, taking the one most recently given a task;
  2. otherwise the most recently returned idle instance;
  3. otherwise a new one.

  *Parked* is Burroughs' analog of `run_concurrent` returning `Pending`. No task of the instance holds or awaits its run slot ([ADR 0101](0101-a-component-instance-executes-one-task-at-a-time-through-a-run-slot-released-only-where-the-reference-suspends.md)), and every admitted task has reached a suspension point since its admission. The second half needs a first-park signal from the task's loop to the pool. **The predicate is racy by design, because it decides only where a request goes, never whether a guest is safe.** A request placed on a busy instance waits for the run slot, as the pin's entry would. The turn rule matters for the thesis workload: tasks of one instance never run in parallel, so a burst that is computing is spread across instances and keeps today's parallelism, while parked tasks are packed.
- **Count to exit, kept.** A request holds its place from admission until both of ADR 0137's parties have finished: its task has exited and its response has finished. It does not give the place up at its answer. So the ceiling counts live tasks, which is how F15 states its own limit (*"up to 128 tasks are live"*, #1428).
- **Reuse (`release`, `finish`), per task.** A task that ends uncleanly (a trap, a cancellation, a client gone mid-body, an unfinished body; ADR 0137's list) **retires** its instance: it takes no new task, and is closed when its last task ends. Closing it at once would cut every healthy task beside the one that failed. A trap also locks the store (ADR 0105), so the co-resident tasks end at their next suspension point with the trap (`awaitEvent`'s `h.lock.wait()` arm), each unanswered one with the page. **This is the cost of sharing**, and wasmtime pays it too (*"worker trapped or panicked"*). An instance whose last task ends cleanly goes idle, if fewer than 16 are idle, or is closed.
- **`serveIdleMax` is unchanged.** It counts idle instances, those with no task, which is still its subject: warm instances for the next burst, which the turn rule still spreads.
- **Close (`HTTPServer.Close`), unchanged in order and posture**, with two obligations now visible:
  1. **its cancel is per task**: each task's own loop requests its own cancellation (`awaitEvent`'s context arm, `requestCancelLocked`) and receives `TASK_CANCELLED` in its own callback (pin rule 2);
  2. an instance is closed only after its last task has ended or the bound has passed. Close already waits on requests rather than instances (`waitEnded`), so the let-go (`abortBodies`) and the bound ([ADR 0139](0139-a-wait-for-the-run-slot-that-would-run-guest-code-ends-at-the-instances-stop-and-the-engines-so-close-ends-a-cross-instance-deadlock-and-closes-let-go-waits-only-until-its-deadline.md)) apply to each request as they do now.
- **The park bound sees the next request.** An instance in service, below its ceiling and not retired counts as a waker for every park in it, through a term in `hostWaitPendingLocked` that the pool sets and clears. The consequence, named: a stuck task in an open instance does not expire until Close.
- **Untouched:** `copyBody`, whose buffer E2b is changing in parallel under an ADR of its own; the request's minting; the response's writing; the host table per request; and the goroutine census (one task driver per request).

### What it does not do

- **`backpressure.inc`/`.dec` stay refused at load.** Building them, and reading them in admission as `poll_ready_for_concurrent_call` does, is conformance work whose trigger is a guest that uses them.
- **No total-reuse cap** (wasmtime's 128). An instance in steady traffic may never go idle, as it may already under sequential reuse.
- **A burst's placement is not specified** beyond the ceiling.

## The witness, designed (not written)

**Fixtures:**

- **F15's witness service, built from the fork's `wasip3/f15`** (code `58a0b7ae53`), handed over with its `PROVENANCE` per [ADR 0114](0114-the-forks-wasi-0-3-work-targets-goos-wasip3-on-goarch-wasm-and-the-wasi-pin-is-0-3-0-semantics-admitting-0-3-x-by-semver.md), as C4's `p3svc` was. Its native and wasmtime 49.0.3 readings are committed before the engine code.
- **F15's neuter builds 1 to 6**, handed over by sha256 and not committed (each is a full Go component). Each is read by a scratch harness, 5 of 5, with the readings recorded in `PROVENANCE`, as C4's neuter readings are.
- **A hand-written WAT reactor** (F12-in slice 0's shape). Its first task awaits a future whose writable end it leaves in a global, and its second task writes it. On wasmtime 49.0.3 at default reuse both are answered. Under `--max-instance-reuse-count 1` the first is never answered.
- **p3serve and p3svc, as committed.**

Every row runs with `gate:cm-threads` off and on, plain and under `-race`. Every wait is on a place, under a hang guard, and never a sleep.

1. **Eight holds parked in one instance, as a place** (F15's service, ceiling 8). Hold k+1 is sent only once the pool reports one instance in service holding k tasks, all parked. After the eighth: one instance live, none idle, 8 tasks, all parked, and the guest's markers `[1 2 3 4 5 6 7 8]`, which is wasmtime's reading. The holds are then released by the service's own means. Each is answered, and the instance goes idle with no task.
   - At the default ceiling, the same client reads `[1 1 1 1 1 1 1 1]` on 8 instances.
   - *Neuter:* the ceiling ignored, so one task per instance. The place fails at hold 2, with two instances.
2. **p3serve stays safe at the default.** `TestP3ServeMatchesWasmtime` and `TestAServedInstanceIsReusedOnlyAfterItsTaskExits` are unchanged. The held-echo-then-`/hello` row (this step's probe shape) puts `/hello` on a second instance, which answers 200.
   - *Calibration, ceiling 2:* the row asserts the unsafe outcome, so the default arm is not vacuous. `/hello` enters the echo's instance and is answered with the page, and the guest's stderr carries `assertion failed: task_state::get().is_null()`. This is the Burroughs reading of the diagnosis above, which this step read only on wasmtime. What the held echo's own response reads under the trap is recorded.
   - *Calibration, p3svc at ceiling 2:* the second task traps in `runtime.wasip3ReactorSecondTask`, recorded.
3. **The turn rule, as a place.** An instance with one task, whose run slot a test door holds (`underRunSlot`, the shape of `TestCloseIsBoundedByItsDeadlineWhileAGuestHoldsTheSlot`), takes no new task: the next request lands on a second instance.
   - *Neuter:* the parked predicate dropped. The request is placed on the held instance, read from the per-instance view.
4. **Retire, not close.** Two tasks share one instance at ceiling 2, and the first's client goes away mid-body. The second's response arrives whole, a third request lands on a new instance, and the shared instance is closed once the second exits.
   - *Neuter:* close at the unclean finish. The second's response is cut.
5. **The park bound sees the next request** (the WAT reactor, ceiling 2, `liftParkBound` shortened). The first task outlives the bound and is answered once the second request arrives.
   - *Neuter:* the waker term dropped. The first task ends with `ErrLiftParkExpired` and is answered with the page.
6. **Close in a shared instance: neuter 5 becomes live.** Eight unanswered holds share one instance. Close ends every task within its bound, each by its own `TASK_CANCELLED`, read in the guest's per-task cancel cause where the service prints one (F14 gave each cancel a named cause, #1427), and leaves no serving goroutine.
   - *Engine neuter:* cancel only an instance's first task. Close reaches its bound with seven parked, and reports `ErrCloseIncomplete`.
   - *F15's neuter 5:* read on Burroughs and recorded, whatever it reads.
7. **F15's neuters 1–4 and 6 become Burroughs readings** (ceiling 8), each at its named place:
   - **1, context slot from a global** (wasmtime hangs at `/stream`'s chunk 2): the client holds chunk 1, and the pool shows the task parked when the guard fires.
   - **2, `task.return` off the pause point** (wasmtime traps *"task.return called more than once"*): the pin's trap for a second `task.return`, in Burroughs' message, and the first hold's client reading the gone hold's body.
   - **3, poller handoff** (wasmtime: the six later holds never answer): six tasks parked and none answered when the guard fires.
   - **4, per-task wake** (wasmtime: `/holdstatus` never answers): its task parked. Pin rule 1 is what the un-neutered build exercises here.
   - **6, own-entry rule** (wasmtime fails the instance with `resource not present` in 4 of 5): **Burroughs is expected to read the un-neutered output**, because the pin's lowering of a pending copy names no thread (pin rule 5). This is a conformance reading, not a discrimination. A failure is a Burroughs defect, to be repaired in the slice.
   - Each un-neutered rebuild `cmp`-matches the committed fixture.
8. **Every existing serve, fork and component witness is unchanged**, C4 at its default among them.
9. **A burst of 8 at ceiling 8:** every hold is answered and no instance exceeds its ceiling. Placement is not asserted: wasmtime lands a burst on 8, and the turn rule's placement depends on timing.

No row asserts an order among yielded tasks (pin rule 4). Pin rule 3 is row 1's place itself: eight tasks parked on eight private sets.

## Consequences

- **A Go service can hold many requests per instance**, once its embedder asserts that the guest supports it.
- **The default changes nothing**: every component served today is served by the same rules, and E3's mechanisms are inert at ceiling one.
- **Named limits:**
  - safety above one is the embedder's assertion, and an unknown guest's failure may be silent;
  - one trap fails every co-resident task;
  - tasks of one instance never run in parallel;
  - a park in an open instance does not expire before Close;
  - backpressure is refused at load;
  - there is no total-reuse cap;
  - a burst's placement is unspecified.
- **ADR 0137's premise is corrected, not its choice.** Its reading that wasmtime is the engine that fails wit-bindgen's assertion is falsified above: the guest fails it on any engine that admits a second task. Its choice, one task per instance counted to exit, is what keeps that guest safe, and it stands as the default. A pointer postscript on ADR 0137 is owed. It is a premise correction, which carries no stamp, and it lands with E3's implementation, so this commit carries this record alone.

## Forecast, written before the numbers exist

The measured A/B is taken on janus outside this slice, on R1's rows (`componentservebench_test.go`) in pueue's `measured` group, against the commit before E3's code. Every R1 row serves at the default ceiling, so the A/B reads what E3 costs a component served today. This slice's own runs are local and unmeasured, and decide nothing here. Registered here, in this commit alone, before any engine code:

1. **No Serve row's sec/op rises by more than 2%**, by benchstat at p < 0.05. At ceiling one the admission's search of instances in service is not made, so a request takes an idle instance or a new one as it does now. What every request pays instead is bookkeeping: its instance's task count at admission and at its second finish, and a signal from its task's loop at the start and the end of each WAIT park, which is an atomic add each. The BigBody rows park the most per request, and they are where it would show.
2. **allocs/op is unchanged on every warm row** (HelloRequest, BigBody and P3svcRoute, every fixture and route), and **B/op is unchanged** there, benchstat's `~`. No per-request allocation is added: the signal's receiver is the request's own record, held in an interface, which allocates nothing, and the request's record and its task's record are to keep their size classes (they are 136 and 432 bytes on 384f3d75, in classes of 144 and 448). A rise of 16 or 32 bytes a request on these rows means a record crossed a class, and is reported as that.
3. **FirstRequest's allocs/op rises by at most 2 and its B/op by at most 1 KiB**: each instance the pool makes gains a record of its own (its task count, its count of tasks not parked, its retired mark), made once per instance, and the pool's map of live instances holds a pointer where it held nothing. **InstanceCreate is unchanged**, since it times the Component's spawn and not the pool.

A forecast beaten by more than its margin is still a finding about the attribution, and is said so.

## Rollback

Remove the field and the flag. At ceiling one the pool is ADR 0137's, so the per-instance counts, the turn predicate, the retire mark and the waker term have no effect and can be deleted with no other change.

## Postscript, 2026-11-30 — as built, and the rows whose wording changed, and this is a postscript rather than an edit

**What landed.** The Choice is implemented as written, on the surface Scott ruled: `ComponentConfig.MaxInstanceTasks` (0 the default of one, a negative value refused at load by `LoadComponent` and by `Run` alike, naming the field) and `burroughs serve --max-instance-tasks N` (default 1, N < 1 a usage error). No other exported identifier was added. The pool (`internal/component/hostserve.go`) keeps a record per instance (`servedInstance`: its tasks, counted to each one's exit, its count of tasks out of a park, its retired mark), admits in the Choice's order (`HTTPServer.take`), retires an instance at a task's unclean finish (`HTTPServer.retire`) and closes it when its last task ends (`HTTPServer.release`), keeps `serveIdleMax`, and sets the park bound's waker term (`asyncHandles.serveOpen`, read by `hostWaitPendingLocked`), which Close clears. At ceiling one the search of rule 1 is not made, the waker term is never set, and an unclean finish retires an instance no task could join, so every rule is ADR 0137's. The forecast above is not touched.

**What the code does differently from the Choice's wording, and why.** Each was found by a witness row, not reasoned:

- **The parked predicate reads three things, not two** (`servedInstance.parked`). The Choice names the run slot and the first-park signal. The code also requires the instance's **entry slot** (`exclusive_thread`) free, which is wasmtime's third condition as this ADR reads it (`poll_ready_for_concurrent_call` reads exclusivity), and Scott's ruling adopts wasmtime's admission. p3svc's Go reactor waits for an outgoing request's answer in a blocking `waitable-set.wait` inside its callback, which holds the entry slot across the wait while giving the run slot up. Admitted there, row 2's second request waited at its entry behind the peer. Placing a request into an instance that cannot run it until an unrelated wait ends is the placement the turn rule exists to avoid.
- **The first-park signal is a park signal.** The task's loop reports the start and the end of every WAIT park (`taskWatch.parking`, from `awaitEvent`: the start where the set counts the task a waiter, and the end in the critical section that takes the event or the cancellation ending the park), so the instance's count of tasks out of a park covers both halves for tasks: a task between its admission and its first park, and a task between a park's end and the next, which holds or awaits the run slot. The run slot's own state adds the holders that are not tasks (a host delivery, a witness's door). A YIELD is not a park: the task stays ready. A blocking wait inside a callback is not reported, since the entry slot already excludes it. A stackful (non-callback) task's blocking wait is not reported either, which is conservative, and no fixture serves one.
- **The engine side of Close's per-task cancel** is a second `taskWatch` method, `cancelDelivered`, told in `deliverPendingCancelLocked`, so row 6 reads each task's own TASK_CANCELLED without a guest that names one (F15's service prints none: `PROVENANCE`).
- **The park bound's place is the bound itself**: `liftParkBoundReached`, a `var` nil in the engine, as `liftParkBound` is a `var`, so row 5 waits for its park to reach the bound twice rather than for a duration.

**The rows, as built** (`internal/component/hostserve_ceiling_test.go`, `f15client_test.go`; `cmd/burroughs/e3hold_test.go`; `componentceiling_test.go`). Every row runs with `gate:cm-threads` off and on, and waits on places under `p3serveGuard`. Each neuter's run and failure is recorded at its site.

1. **Row 1** is two witnesses. `TestEightHoldsParkInOneInstance` sends hold k+1 at the pool's place, k holds parked with k body Reads in flight, since the guest records before it parks; at ceiling 8 the markers read `[1 2 3 4 5 6 7 8]`, a ninth hold lands on a second instance (the ceiling's own place, which the row as designed did not have), every hold is released cleanly and the instances go idle. At the default, `[1 1 1 1 1 1 1 1]` on eight instances. `TestF15ClientReadsTheCommittedReadings` runs F15's client in-test with its markers waiting on the same place, at ceiling 8 and at the default. Its stdout is `p3hold.reading`'s byte for byte except **lines 161, 183, 194, 196 and 197** (F14's rows: `/trailers-out` without TE, `/continue`'s informational `[100]`, and the three lines of `/remote`), which are `p3hold-wasmtime.reading`'s, and at the default line 8. **Not through `burroughs serve`**: through serve, waiting on the hold's stderr line, the same client read `[1 1 2 2 3 3 4 4]` at `--max-instance-tasks 8` in one local run, because the line comes before the park and the turn rule placed the next hold elsewhere. F15's own client polls its records every 20 ms, and wasmtime's `[1 … 8]` 10 of 10 rests on that interval. The public door is read by `TestServeSharesAnInstanceUpToItsCeiling`, at the default through serve with the WAT reactor and at 2 in the configuration serve loads, and the configuration's reach to the pool by `TestAHandlerAtTwoPairsTwoTasksInOneInstance`, at `Handler` (the runners' round, below).
2. **Row 2.** p3serve at the default: the hello beside a held echo lands on a second instance and is answered 200. **Its calibration at ceiling 2 reads on Burroughs what this ADR read on wasmtime**: the hello enters the echo's instance, the guest's stderr carries `assertion failed: task_state::get().is_null()`, and the hello is answered with the page. The held echo then reads 0 bytes, ended cleanly (a trap after its answer), its task ending with the store lock (ADR 0105). **p3svc's calibration does not reach a second task in this ADR's probe shape on Burroughs**: a `/proxy` waiting on its peer holds the entry slot, so `GET /` lands on a second instance and is answered 200, where wasmtime put it into the same instance 6 of 6. Its place is instead a `/proxy-post` whose client holds its body open, which parks in its callback's WAIT. There `GET /` enters the instance and traps. **The trap reads as `unreachable`, not by its function**, because a Burroughs trap carries no frames and the guest writes nothing to stderr first; the default arm is what places it. `/proxy-post` then reads the page, its task ending with the store lock: one trap fails every co-resident task, this ADR's named limit, observed. wasmtime answered its held `/proxy` 200.
3. **Row 3** holds each slot with a test door over a parked task, in two arms (the run slot, and the entry slot as a callback's blocking wait holds it). The first-park half has no served place: no fixture can hold an admitted, unparked task with both slots free, and under its neuter every served row passes, since a Go reactor's first entry holds both. `TestTheParkedPredicateReadsAllThree` reads it directly, over all eight combinations of the predicate's inputs.
4. **Row 4** shares one instance between two answered, mid-body `/stream`s of p3hold. Under its neuter the second response is cut silently: the rest of its body reads empty and ends cleanly.
5. **Row 5's fixture**, `testdata/servepark` (`PROVENANCE`), wakes its first task through a `stream<u8>` and not a future, so the second task's write is pin rule 1 itself. wasmtime 49.0.3 answered both requests 10 of 10 at its default reuse, and neither 10 of 10 at `--max-instance-reuse-count 1`.
6. **Row 6** reads each task's TASK_CANCELLED on the engine's side, and logs the guest's lines (each hold says it went "after 0 writes"). **Its predicted neuter outcome was wrong**: with only an instance's first task cancelled, Close still ended within its bound, because its let-go ends each hold's body anyway. The row fails at "Close told 1 of the 8 tasks", which is why it reads each task's cancellation and not Close's verdict. F15's neuter 5 was not read: no neuter build exists (row 7).
7. **Row 7 is deferred**, with F15's neuter builds, by Scott's ruling in session on 2026-11-30, recorded as [#1453](https://github.com/scttfrdmn/burroughs/issues/1453).
8. **Row 8**: every existing serve, fork and component witness is unchanged. p3serve's witnesses make each instance from the bytes, as they did; the new fixtures' are walked from one loaded form (`servedFixture.loadOnce`).
9. **Row 9** runs at ceiling 8, where eight requests cannot exceed it, and at ceiling 2, where they could. In every local run each burst landed on eight instances.

**Two places were not quiet enough, and the first `-race` run found both.** Under `-race`, row 2's hello took a second instance, 3 of 3 runs, and row 3's fourth request became a first of instance 2. In each case the pool placed the request correctly; the test's place was loose.

- **Row 2.** A probe at `take` read the echo's instance, at the hello's admission, with its one task out of its park and both slots held. p3serve's `respond` drops its trailers writer unused, so wit-bindgen writes the default `Ok(None)`. That write completes only at ServeHTTP's setup delivery, after the echo has parked, and its event wakes the echo once more. So an answered task's instance reads parked while that delivery waits for its run slot, and again while the event it completed waits for its task. Rows 2 and 4 now wait as well for the deliveries to be done (the instance's `httpPending` down to the body copies' own counts) and for no event to be waiting in a set a task is parked on.
- **Row 3.** An answered task holds its place until it exits, so row 3 now waits for instance 2 to go idle before its fourth request, which rule 1 would otherwise send there.
- **The signal's start moved, which is engine code.** With the quiet place, row 2 still failed under `-race`, 1 of 6 runs and then 12 of 20 once the park's end had been moved under the lock. A trace read the quiet place 3 µs before the echo took its trailers write's event. The WAIT arm had told the park's start before `awaitEvent` counted the task a waiter on its set, so in that gap the task read parked while its set's event went uncounted. **Both ends of a park are now told in the critical section that makes them true** (`awaitEvent`): the start where the task becomes a waiter, and the end where it takes what ends the park.
- **The last window was the place's own reading, and it is closed** ([#1455](https://github.com/scttfrdmn/burroughs/issues/1455)). After that move, row 2 still failed about 1 run in 20 under `-race`. Printing each turn hid the failure (0 of 40 with the prints in), and the slice's first version absorbed it with a retry. A recorder read it instead: raw records into a preallocated ring, with no formatting or I/O on the recording path, at a park's start and end, an event's take, the pool's decline and the test's place. The echo parked, took its trailers write's event 4 µs later, and the place reported quiet 12 µs after that, which cannot be true at one instant. The place read its event count under the table's lock before the park, while the set had no waiter and the pending event went uncounted. It then read the pool's predicate after the park, before the take. **The place now reads the predicate, the HTTP count and the waiting sets' events in one critical section of that lock** (the test's `quietState`). Since both ends of a park are told under that lock, no snapshot can see the task parked beside an event it did not count. The retry is gone.
- **p3svc's calibration had a second cause, in its request** (the 1 failure in 40 that `make ci` found). Its client sent a body chunk beside the head, so the body Read in flight at the place could be the one returning that chunk. The recorder read the place, then 4 µs later a STREAM_READ of the chunk's 5 bytes, then `GET /`'s admission finding the task running. **The client now sends the head alone**, so every Read is one blocked on the client, and the place reads the same snapshot.
- **The engine and the predicate were right in both**: at each decline the pool read the task out of its park, holding both slots, which it was.
- **Every place a request is sent at now reads the same snapshot**: rows 1, 4 and 6 (`waitHeld`), F15's client and row 9's burst (`inServiceQuiet`). None had failed, but each read the predicate apart from the table's lock, which is the shape both causes had.

**The rates, before and after**, on 1bcb74fc's engine, darwin/arm64, local and unmeasured. Each "before" is the same tree with that row's old place: p3svc's chunk sent beside the head and its predicate read apart, p3serve's inputs read in two sections. Neither had its retry. Each cell is failures in 200 subtest runs, both `gate:cm-threads` states, or 204 at `-cpu 1,2,8`:

| condition | p3svc before | p3svc after | p3serve before | p3serve after |
|---|---|---|---|---|
| alone, `GOMAXPROCS` 12, plain | 0 | 0 | 0 | 0 |
| alone, `-race` | 0 | 0 | **10** | 0 |
| `-cpu 1,2,8`, plain | **1** | 0 | 0 | 0 |
| `-cpu 1,2,8`, `-race` | 0 | 0 | **3** | 0 |
| beside `go test ./internal/interp/`, plain | 0 | 0 | 0 | 0 |
| beside it, `-race` | 0 | 0 | **6** | 0 |

The interp load's test binary was confirmed running before and after each of those batches. An earlier run beside it, whose load was not confirmed, read p3svc 1 and p3serve 13 before, and 0 and 0 after. p3svc's old place failed more often in `make ci`'s whole-tree load, 2 of 2 lanes, than in any of these conditions.

**What closes each window, beyond zero in these runs.** For p3serve, every input the place reads is read in one critical section of the lock under which both ends of a park are told. So no reading can be true at no instant. From a true quiet reading, the task can wake only by a new event. None can come: the echo's client sends nothing, its deliveries are done, and its default trailers write has completed and been taken. For p3svc, the client sends no body byte, so the only host work in flight is a Read blocked on that client, and the same snapshot holds.

**The predicate itself is unchanged**: a task whose event has arrived reads parked until its park ends. That is the "racy by design" the Choice names, and a request placed then waits for the run slot. Reading pending events in `take` would mean taking the instance's lock under `HTTPServer.mu`, which is a leaf.

**The runners' round: four failures on CI, two of them engine defects** (run 46560552625, and Windows run 46560552648). Each cause was read from a record, not inferred.

- **The waker term missed a task admitted at the ceiling and not yet run** (Windows, `-race`, row 5's first task expired at its 20 ms bound). This was an engine defect. A ring recorder, under a door that held the second task before its first entry (the instance's Thread table's lock, which the predicate does not read), read the second request admitted with the instance at its ceiling, so `serveOpen` was false, and then the first's bound fired with no waker counted and expired. The pool's count of tasks out of a park is now the instance's own `asyncHandles.serveAwake`, and `hostWaitPendingLocked` counts it as a waker: such a task can still write what a park waits for. A parked task is not in the count, so a lone task's park reads zero, and at the default ceiling the term is never above zero at a bound. `TestTheParkBoundSeesAnAdmittedTaskThatHasNotRun` holds the window open, and fails at its first decision without the term. That widens the waker term the Choice names by one input beneath the ruled surface.
- **A departure's abort could land after the body's end** (macOS, row 4: "the shared instance retired: not reached within 1m0s; the place is instance 1: 1 task(s), all parked"). This was an engine defect, in ADR 0137's `copyBody` and reached through this ADR's retire. CI's goroutine dump showed the first `/stream`'s task and response both gone, and the instance not retired, so both of its finishes were clean. A recorder read it locally, 1 run in 115 under `-race` beside a load: the client closed, the abort entered 34 ms later, and the body's last Read and its end came 8 ms after that, with the request's context done. The Read had not yet seen the abort's stop, so the body read whole. `copyBody` now reads the departure from the abort's stop, as its own comment always said: a stop that finds the abort started cuts the body at the guest's end. `TestADepartureTheAbortHasNotReachedCutsTheBody` holds the abort at its start through a test door (`servedBodyDeparted`), and fails 6 of 6 without the check.
- **serve's door has no place for a park** (ubuntu-24.04-arm, `TestServeSharesAnInstanceUpToItsCeiling`'s arm at 2: "8 requests sent, 4 parked as firsts, and the first never answered", in 10 ms). This was the witness's defect, a timed sample. What a guest says comes before its park, and nothing public follows it, so a request sent after servepark's line can rightly be placed elsewhere. A run of those cannot be told from a ceiling that never reached the pool, so no count of them is a verdict. The arm now reads the flag in the configuration serve loads (`serveLoad`). The configuration's reach to the pool is read at `Handler` by `TestAHandlerAtTwoPairsTwoTasksInOneInstance`, with a door at the root package's spawn that refuses every instance after the first. A request admitted before the first's park then costs nothing and is asked again, under the hang guard alone. Once the first has parked, the next request admitted joins it, since the instance is parked, below its ceiling and the only one.
- **C4's closed port was taken** (ubuntu-24.04, `TestC4BurroughsServeMatchesTheHostReading/run=1`: `/peer-down` answered 200). This was harness. #1410's rule is now applied to `cmd/burroughs`' closed-port tricks, which discharges [#1432](https://github.com/scttfrdmn/burroughs/issues/1432)'s `cmd/burroughs` item and no other. `TestATakenC4ClosedPortIsAskedAgain`'s taken port reads CI's stdout byte for byte (2620 bytes, `d2280b13…`).

**The rates, before and after**, darwin/arm64, local and unmeasured, every run at `GOMAXPROCS=2` and `-cpu 1,2` beside busy loops, 12 of them unless noted. Each "before" of an engine row is the same tree with its fix neutered. Each "before" of a harness row is the parent commit's test. Each cell is failures in subtest runs, both `gate:cm-threads` states where the row has them:

| row | build | before | after |
|---|---|---|---|
| row 5, as CI ran it | `-race` | 0 of 400; 0 of 600 beside 36 loops | 0 of 400 |
| row 5 at the ceiling (`TestTheParkBoundSeesAnAdmittedTaskThatHasNotRun`) | `-race` | **400 of 400** | 0 of 400 |
| row 4, as CI ran it | `-race` | **1 of 115** (the recorder's run, stopped at the failure); **1 of 200** with the check neutered, macOS's reading word for word | 0 of 258 |
| row 4 with its abort held (`TestADepartureTheAbortHasNotReachedCutsTheBody`) | `-race` | **200 of 200** | 0 of 258 |
| serve's arm at 2 | plain, `burroughs_endtable` | 0 of 200, and in 95 of them the second request was placed on another instance | 0 of 200 |
| `TestAHandlerAtTwoPairsTwoTasksInOneInstance` | `-race` | (new) | 0 of 200, none refused at the door |
| C4's `burroughs serve` runs | plain, `burroughs_endtable` | 0 of 204 | 0 of 204, none asked again |
| `TestATakenC4ClosedPortIsAskedAgain` | plain, `burroughs_endtable` | (new; its re-ask neutered, 1 of 1) | 0 of 200 |

The batches after the first two rows ran together, so each was beside the others too, with 6 loops. Row 5's natural window did not open locally in 1,000 runs, so that "before" is no evidence of a closed window: the Windows record and the held window are. Serve's old arm did not fail locally either, and the 95 runs that needed a third request are the timed sample's own margin.

**Found, and not fixed here:**

- **A Burroughs trap carries no frames**, so a guest's named abort (`runtime.wasip3ReactorSecondTask`) reads as `unreachable`. wasmtime's log names the function.
- **What a guest prints comes before its park**, so no client of the public door can know that a task is parked. A witness through serve or `Handler` can wait only on the guest's line, which a second request may outrun. The per-instance view is a witness's, inside the package, and at `Handler` the spawn door makes the outrun request cost nothing (the runners' round, above).
- **Placement differs from wasmtime's for a callback that waits inside itself**, the entry slot above. It is the conservative direction. A guest that parks only at its callback's return is placed as on wasmtime.

This postscript changes no commitment of the Choice: the surface, the admission order, the count to exit, retirement, the idle rule, Close and the waker term are as written, the waker term with one more input. The refinements are mechanisms beneath the ruled surface, which this ADR's Status calls the actor's, so it carries no stamp.
