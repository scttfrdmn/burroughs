#!/usr/bin/env python3
# Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
#
# REFERENCE READINGS for the 🧵 fixtures: each scenario mirrors a committed cmthreads fixture, written in Python
# against the pinned component-model reference, `definitions.py` @ CANON_PIN. The scenarios are oracles for the
# cases wasmtime 49.0.2 cannot read (ADR 0101's Option A amendment; ADR 0102: the pin defines the semantics).
# Their output is labelled REFERENCE READING so it is never mistaken for a wasmtime reading.
#
# Run offline, never in CI (the vendored file is fetched by `make canon-fixtures` into a gitignored dir):
#
#   uv run --no-project --managed-python --python 3.14.8 python3 \
#     internal/component/testdata/cmthreads/reference/refread.py > \
#     internal/component/testdata/cmthreads/reference/refread.reading
#
# The interpreter is named exactly (the Makefile's CANON_PYTHON): the pin needs >= 3.14, and an unpinned
# `python3` once resolved to a Homebrew 3.15.0 and once to a uv-managed 3.12.2.
#
# # Calibration before reliance (the chair's ruling)
#
# `wait-runs-ready` is a fixture wasmtime DOES read (5). Its scenario runs first, and the method is trusted
# only if it gives the same value. A scenario that has not been calibrated is not an oracle.
#
# # How a trap is observed, because the pin does not propagate one across Threads
#
# `trap()` raises `Trap(BaseException)`. A Thread's continuation runs on its own Python thread
# (`cont_new`'s `thread_base`), which has no handler, so a Trap there ends that Python thread and leaves its
# resumer blocked on `handler.lock` forever. The computation is over, which is ADR 0100's reading, but nothing
# returns. So each scenario runs on a watched thread, and `threading.excepthook` records a Trap from ANY
# thread: the outcome is the first Trap's site, or the call's result, or HANG after the bound.
#
# # Each outcome is a set, not one run
#
# The reference schedules with `random.choice` and, unless DETERMINISTIC_PROFILE, returns early from
# `wait_until` at random. Every scenario runs under both profile settings and several seeds, and the reading
# is the set of outcomes it produced. A reading with more than one element is reported as such.

import os
import random
import sys
import threading
import time

PIN = "fcdecfa312c904f46546ab9bc68a686a5c4157f9"  # the Makefile's CANON_PIN (from 2e7895c, 2026-12-14, #1689)
VENDOR = os.path.join(os.path.dirname(__file__), "..", "..", "..", "canon", "gen", "vendor")
# REFREAD_DEFINITIONS reads a definitions.py other than the vendored pin, to compare a candidate pin against
# the current one row by row. Unset, the vendored pin is read.
DEFINITIONS = os.environ.get("REFREAD_DEFINITIONS") or os.path.join(VENDOR, "definitions.py")
if os.environ.get("REFREAD_DEFINITIONS"):
    import importlib.util

    _spec = importlib.util.spec_from_file_location("definitions", DEFINITIONS)
    d = importlib.util.module_from_spec(_spec)
    sys.modules["definitions"] = d
    _spec.loader.exec_module(d)
else:
    sys.path.insert(0, VENDOR)
    import definitions as d  # noqa: E402

# Since fcdecfa3 (upstream 38db7ee), `thread.new-indirect` fails with -1 at random outside the deterministic
# profile (def:canon_thread_new_indirect:"return [-1]"). No fixture's guest checks for -1, and Burroughs always
# creates the Thread, so the readings are of the runs in which creation succeeds: the scenarios call the model's
# function with the profile held deterministic for that one call. REFREAD_NEW_MAY_FAIL=1 takes the arm. Read with
# the arm at #1689, 21 rows of scenarios that create a Thread gained an outcome from the -1 index's use (mostly
# `trap ?`); read without it, only task-return-early's no-return row moved from 2e7895c's reading, by 9ff90fd.
if not os.environ.get("REFREAD_NEW_MAY_FAIL") and hasattr(d, "canon_thread_new_indirect"):
    _new_indirect = d.canon_thread_new_indirect

    def _new_indirect_succeeds(*args):
        det = d.DETERMINISTIC_PROFILE
        d.DETERMINISTIC_PROFILE = True
        try:
            return _new_indirect(*args)
        finally:
            d.DETERMINISTIC_PROFILE = det

    d.canon_thread_new_indirect = _new_indirect_succeeds

SEEDS = range(8)
BOUND_S = 5.0


class Outcome:
    def __init__(self):
        self.done = threading.Event()
        self.value = None


def watch(body):
    """Run body(out, site) on a watched thread; return 'value N', 'trap SITE', or 'HANG'."""
    out = Outcome()
    site = {"name": "?"}

    def hook(args):
        if issubclass(args.exc_type, d.Trap):
            if out.value is None:
                out.value = "trap " + site["name"]
            out.done.set()
        else:  # an engine or harness error, not a trap: report it loudly
            out.value = "ERROR %s: %s" % (args.exc_type.__name__, args.exc_value)
            out.done.set()

    threading.excepthook = hook
    t = threading.Thread(target=lambda: body(out, site), daemon=True)
    t.start()
    if not out.done.wait(BOUND_S):
        return "HANG"
    return out.value


# REFREAD_ONLY reads only the lines whose name starts with it, to take one fixture's rows while writing them. The
# committed reading is always the whole battery, regenerated with it unset.
ONLY = os.environ.get("REFREAD_ONLY")


def read(name, body):
    if ONLY and not name.startswith(ONLY):
        return
    seen = set()
    for det in (False, True):
        d.DETERMINISTIC_PROFILE = det
        for seed in SEEDS:
            random.seed(seed)
            seen.add(watch(body))
    print("%s: %s" % (name, " | ".join(sorted(seen))))


def u32(mem, p):
    return int.from_bytes(mem.bytes[p:p + 4], "little")


def host_invoke(store, fi, on_resolve, args=()):
    """Invoke fi from inside a HOST Thread, as upstream's own `mk_host_func` drives host-side work. `args` are the
    component values the call passes, which `on_start` hands the callee's lift (task-return-early's row).

    The embedder's Python thread has no current Thread. The pin never asked for one, but head's `trap()`
    does (`current_instance().store.lock_down()`, upstream a25fc0b37), so a sync-tail trap raised there was
    an AttributeError from inside `trap()` rather than a trap. Inside a host Thread, `current_instance()`
    is the host's, the store locks down, and the Trap propagates out to the watch as one. The pin reads
    identically either way: the calibration line and every committed reading were re-taken through this."""
    host = d.ComponentInstance(store)
    task = d.Task(d.FuncType([], []), d.CanonicalOptions(), host, lambda: [], lambda _: None)

    def body():
        store.invoke(fi, lambda: list(args), on_resolve)
        return None  # head reads a Thread function's result as the Thread to switch to; there is none

    d.Thread(task, body).resume()


def run_to_resolution(store, fi, out, args=()):
    """The embedder: invoke fi with args (from a host Thread, see host_invoke) and tick the store until it resolves.

    **The ticking stops a second after the watch's bound** (#1367). A scenario that never resolves is HANG once the
    watch's BOUND_S has passed, so ticking after that observes nothing, and a ticking thread holds the GIL against every
    later scenario: with #1352's two future-sync HANG rows, 32 such threads spun for the rest of the battery, and later
    rows that resolve in milliseconds alone read `HANG | value N` in a whole run (sync-future-own-thread's
    sync-read-own-thread, and host-stream-arg-kind's wvs-readable-end). Stopping changes no reading: the watch has
    already reported."""
    got = []
    host_invoke(store, fi, lambda r: got.append(r), args)
    deadline = time.monotonic() + BOUND_S + 1
    while not got:
        if time.monotonic() > deadline:
            return
        store.tick()
    out.value = "value %d" % got[0][0]
    out.done.set()


def child_g_and_release(store):
    """The nested child both fixtures use: async `g` YIELDs until a flag that its sync `release` sets."""
    inst = d.ComponentInstance(store)
    flag = {"set": False}
    gft = d.FuncType([], [d.U32Type()], async_=True)

    def g(args):
        return [1]  # YIELD

    def g_cb(args):
        if flag["set"]:
            d.canon_task_return([d.U32Type()], d.LiftOptions(), [5])
            return [0]  # EXIT
        return [1]

    def release(args):
        flag["set"] = True
        return []

    relft = d.FuncType([], [])
    g_fi = store.lift(g, gft, d.CanonicalOptions(async_=True, callback=g_cb), inst)
    rel_fi = store.lift(release, relft, d.CanonicalOptions(), inst)
    return g_fi, gft, rel_fi, relft


BODYT = d.CoreFuncType(["i32"], [])


def wait_runs_ready(out, site):
    """cmthreads/wait-runs-ready.wat. wasmtime 49.0.2: 5. CALIBRATION: the reference must agree."""
    store = d.Store()
    g_fi, gft, rel_fi, relft = child_g_and_release(store)
    inst = d.ComponentInstance(store)
    mem = d.MemInst(bytearray(65536), "i32")
    glow = store.lower(g_fi, gft, d.CanonicalOptions(async_=True, memory=mem), inst)
    rellow = store.lower(rel_fi, relft, d.CanonicalOptions(), inst)
    tbl = d.Table()
    fi = tbl.add(d.CoreFuncRef(BODYT, lambda args: (rellow([]), [])[1]))  # T: let g finish

    def run(args):
        [t] = d.canon_thread_new_indirect(BODYT, tbl, fi, 0)
        d.canon_thread_resume_later(t)
        [p] = glow([32])
        [s] = d.canon_waitable_set_new()
        d.canon_waitable_join(p >> 4, s)
        return [2 | (s << 4)]  # WAIT on s

    def cb(args):
        d.canon_task_return([d.U32Type()], d.LiftOptions(), [u32(mem, 32)])
        return [0]

    rft = d.FuncType([], [d.U32Type()], async_=True)
    run_fi = store.lift(run, rft, d.CanonicalOptions(async_=True, callback=cb), inst)
    run_to_resolution(store, run_fi, out)


def wait_runs_ready_control(out, site):
    """The same with T never readied: `run` cannot finish."""
    store = d.Store()
    g_fi, gft, rel_fi, relft = child_g_and_release(store)
    inst = d.ComponentInstance(store)
    mem = d.MemInst(bytearray(65536), "i32")
    glow = store.lower(g_fi, gft, d.CanonicalOptions(async_=True, memory=mem), inst)
    rellow = store.lower(rel_fi, relft, d.CanonicalOptions(), inst)
    tbl = d.Table()
    fi = tbl.add(d.CoreFuncRef(BODYT, lambda args: (rellow([]), [])[1]))

    def run(args):
        d.canon_thread_new_indirect(BODYT, tbl, fi, 0)  # created, never readied
        [p] = glow([32])
        [s] = d.canon_waitable_set_new()
        d.canon_waitable_join(p >> 4, s)
        return [2 | (s << 4)]

    def cb(args):
        d.canon_task_return([d.U32Type()], d.LiftOptions(), [u32(mem, 32)])
        return [0]

    rft = d.FuncType([], [d.U32Type()], async_=True)
    run_fi = store.lift(run, rft, d.CanonicalOptions(async_=True, callback=cb), inst)
    run_to_resolution(store, run_fi, out)


def trap_while_waiting(t2_traps):
    """cmthreads/trap-while-waiting.wat (t2_traps) and its completing control (`unreachable` -> `nop`)."""

    def body(out, site):
        store = d.Store()
        g_fi, gft, rel_fi, relft = child_g_and_release(store)
        inst = d.ComponentInstance(store)
        mem = d.MemInst(bytearray(65536), "i32")
        glow = store.lower(g_fi, gft, d.CanonicalOptions(async_=True, memory=mem), inst)
        rellow = store.lower(rel_fi, relft, d.CanonicalOptions(), inst)
        wswait = lambda s, ptr: d.canon_waitable_set_wait(mem, s, ptr)  # noqa: E731
        marked = {"t1": False}

        def t1(args):
            [p] = glow([32])
            if p & 0xF != 2:
                [s] = d.canon_waitable_set_new()
                d.canon_waitable_join(p >> 4, s)
                wswait(s, 72)
            marked["t1"] = True
            return []

        def t2(args):
            if t2_traps:
                site["name"] = "t2"
                d.trap()  # the fixture's `unreachable`
            rellow([])
            return []

        tbl = d.Table()
        f1 = tbl.add(d.CoreFuncRef(BODYT, t1))
        f2 = tbl.add(d.CoreFuncRef(BODYT, t2))

        def run(args):
            [a] = d.canon_thread_new_indirect(BODYT, tbl, f1, 0)
            [b] = d.canon_thread_new_indirect(BODYT, tbl, f2, 0)
            d.canon_thread_resume_later(a)
            d.canon_thread_resume_later(b)
            return [1]  # YIELD

        def cb(args):
            if marked["t1"]:
                d.canon_task_return([d.U32Type()], d.LiftOptions(), [1])
                return [0]
            return [1]

        rft = d.FuncType([], [d.U32Type()], async_=True)
        run_fi = store.lift(run, rft, d.CanonicalOptions(async_=True, callback=cb), inst)
        run_to_resolution(store, run_fi, out)

    return body


def nested_sync_unwind(t_traps):
    """c': a nested child C's SYNC lift `h` starts a grandchild's async `g`, readies its Thread T, and waits
    on g's subtask; T would `release` g but traps first (t_traps). The parent's async `run` calls `h`
    synchronously. ADR 0101 point 7's prose expected T's trap; the reference decides."""

    def body(out, site):
        store = d.Store()
        g_fi, gft, rel_fi, relft = child_g_and_release(store)
        c = d.ComponentInstance(store)
        cmem = d.MemInst(bytearray(65536), "i32")
        glow = store.lower(g_fi, gft, d.CanonicalOptions(async_=True, memory=cmem), c)
        rellow = store.lower(rel_fi, relft, d.CanonicalOptions(), c)

        def t(args):
            if t_traps:
                site["name"] = "T"
                d.trap()
            rellow([])
            return []

        tbl = d.Table()
        ft_ = tbl.add(d.CoreFuncRef(BODYT, t))

        def h(args):
            [p] = glow([32])
            [s] = d.canon_waitable_set_new()
            d.canon_waitable_join(p >> 4, s)
            [ti] = d.canon_thread_new_indirect(BODYT, tbl, ft_, 0)
            d.canon_thread_resume_later(ti)
            site["name"] = "h's wait (the sync tail)"  # a trap with no other site set is the sync tail's
            d.canon_waitable_set_wait(cmem, s, 72)
            return [u32(cmem, 32)]

        hft = d.FuncType([], [d.U32Type()])
        h_fi = store.lift(h, hft, d.CanonicalOptions(), c)

        p = d.ComponentInstance(store)
        hlow = store.lower(h_fi, hft, d.CanonicalOptions(), p)

        def run(args):
            [v] = hlow([])
            d.canon_task_return([d.U32Type()], d.LiftOptions(), [v])
            return [0]

        def cb(args):
            return [0]

        rft = d.FuncType([], [d.U32Type()], async_=True)
        run_fi = store.lift(run, rft, d.CanonicalOptions(async_=True, callback=cb), p)
        run_to_resolution(store, run_fi, out)

    return body


def residual(t2_sets_flag):
    """d, cmthreads/residual.wat (#977's residual): T1 waits on a child's `g`, `g` WAITs on the parent's own
    async `h2`, and `h2` YIELDs until a flag only T2 sets. wasmtime 49.0.2 hits its "delivering non-present
    event" bug on this shape, so this reading is the oracle. Control (not t2_sets_flag): T2 does nothing."""

    def body(out, site):
        store = d.Store()
        p = d.ComponentInstance(store)
        pmem = d.MemInst(bytearray(65536), "i32")
        flag = {"set": False, "t1": False}
        hft = d.FuncType([], [d.U32Type()], async_=True)

        def h2(args):
            return [1]  # YIELD

        def h2_cb(args):
            if flag["set"]:
                d.canon_task_return([d.U32Type()], d.LiftOptions(), [7])
                return [0]
            return [1]

        h2_fi = store.lift(h2, hft, d.CanonicalOptions(async_=True, callback=h2_cb), p)

        c = d.ComponentInstance(store)
        cmem = d.MemInst(bytearray(65536), "i32")
        hlow = store.lower(h2_fi, hft, d.CanonicalOptions(async_=True, memory=cmem), c)

        def g(args):
            [q] = hlow([16])
            if q & 0xF == 2:
                d.canon_task_return([d.U32Type()], d.LiftOptions(), [u32(cmem, 16) + 1])
                return [0]
            [s] = d.canon_waitable_set_new()
            d.canon_waitable_join(q >> 4, s)
            return [2 | (s << 4)]  # WAIT

        def g_cb(args):
            d.canon_task_return([d.U32Type()], d.LiftOptions(), [u32(cmem, 16) + 1])
            return [0]

        g_fi = store.lift(g, hft, d.CanonicalOptions(async_=True, callback=g_cb), c)
        glow = store.lower(g_fi, hft, d.CanonicalOptions(async_=True, memory=pmem), p)

        def t1(args):
            [q] = glow([24])
            if q & 0xF != 2:
                [s] = d.canon_waitable_set_new()
                d.canon_waitable_join(q >> 4, s)
                d.canon_waitable_set_wait(pmem, s, 32)
            flag["t1"] = True
            return []

        def t2(args):
            if t2_sets_flag:
                flag["set"] = True
            return []

        tbl = d.Table()
        f1 = tbl.add(d.CoreFuncRef(BODYT, t1))
        f2 = tbl.add(d.CoreFuncRef(BODYT, t2))

        def run(args):
            [a] = d.canon_thread_new_indirect(BODYT, tbl, f1, 0)
            [b] = d.canon_thread_new_indirect(BODYT, tbl, f2, 0)
            d.canon_thread_resume_later(a)
            d.canon_thread_resume_later(b)
            return [1]

        def cb(args):
            if flag["t1"]:
                d.canon_task_return([d.U32Type()], d.LiftOptions(), [u32(pmem, 24)])
                return [0]
            return [1]

        run_fi = store.lift(run, hft, d.CanonicalOptions(async_=True, callback=cb), p)
        run_to_resolution(store, run_fi, out)

    return body


def sync_wait_own_thread(t_writes):
    """#1005's admitted case, cmthreads/sync-wait-own-thread.wat: a sync lift `h` waits on a future that a
    Thread of its OWN instance writes, so the sync tail has a candidate and the wait completes. Control (not
    t_writes): T does not write, so no candidate remains and the tail traps."""

    def body(out, site):
        store = d.Store()
        inst = d.ComponentInstance(store)
        mem = d.MemInst(bytearray(65536), "i32")
        fut = d.FutureType(d.U8Type())
        aopts = d.CanonicalOptions(async_=True, memory=mem)

        def t(args):
            if t_writes:
                mem.bytes[80] = 7
                d.canon_future_write(fut, aopts, u32(mem, 20), 80)
            return []

        tbl = d.Table()
        fi = tbl.add(d.CoreFuncRef(BODYT, t))

        def h(args):
            [packed] = d.canon_future_new(fut)
            mem.bytes[16:20] = (packed & 0xFFFFFFFF).to_bytes(4, "little")
            mem.bytes[20:24] = (packed >> 32).to_bytes(4, "little")
            [r] = d.canon_future_read(fut, aopts, u32(mem, 16), 64)
            if r == d.BLOCKED:
                [s] = d.canon_waitable_set_new()
                d.canon_waitable_join(u32(mem, 16), s)
                [ti] = d.canon_thread_new_indirect(BODYT, tbl, fi, 0)
                d.canon_thread_resume_later(ti)
                site["name"] = "h's wait (the sync tail)"
                d.canon_waitable_set_wait(mem, s, 72)
            return [mem.bytes[64]]

        hft = d.FuncType([], [d.U32Type()])
        h_fi = store.lift(h, hft, d.CanonicalOptions(), inst)
        got = []
        host_invoke(store, h_fi, lambda r: got.append(r))
        out.value = "value %d" % got[0][0]
        out.done.set()

    return body


def sync_wait_host_import(eager):
    """ADR 0102's sync-wait row with gate:cm-threads off: `async-waitset-synth`, `run-slot` and
    `result-store-heap` share this prefix. A SYNC lift `run` async-lowers an imported `op(7)` into retptr 0,
    returns mem[0] at once if it RETURNED, else joins the subtask to a set and waits. `op` is a provider
    instance's callback lift that YIELDs once and then returns x (eager: returns x on entry, so the wait is
    never reached). A run that reaches the wait and is admitted reads 1000 + mem[0], so it cannot pass for
    the early return's 7."""

    def body(out, site):
        store = d.Store()
        prov = d.ComponentInstance(store)
        opft = d.FuncType([d.U32Type()], [d.U32Type()], async_=True)
        held = {}

        def op(args):
            if eager:
                d.canon_task_return([d.U32Type()], d.LiftOptions(), [args[0]])
                return [0]  # EXIT
            held["x"] = args[0]
            return [1]  # YIELD

        def op_cb(args):
            d.canon_task_return([d.U32Type()], d.LiftOptions(), [held["x"]])
            return [0]

        op_fi = store.lift(op, opft, d.CanonicalOptions(async_=True, callback=op_cb), prov)

        f = d.ComponentInstance(store)
        cmem = d.MemInst(bytearray(65536), "i32")
        oplow = store.lower(op_fi, opft, d.CanonicalOptions(async_=True, memory=cmem), f)

        def run(args):
            [p] = oplow([7, 0])
            if p == 2:  # RETURNED
                return [u32(cmem, 0)]
            [s] = d.canon_waitable_set_new()
            d.canon_waitable_join(p >> 4, s)
            site["name"] = "run's wait (the sync tail)"
            d.canon_waitable_set_wait(cmem, s, 8)
            return [1000 + u32(cmem, 0)]

        rft = d.FuncType([], [d.U32Type()])
        run_fi = store.lift(run, rft, d.CanonicalOptions(), f)
        run_to_resolution(store, run_fi, out)

    return body


def cancel_other_instance(canceller_async, late=False):
    """`asynclift/cancel-wat`'s shape, where the pin and wasmtime split: a parent's `go` async-lowers a child's
    callback-lifted `run`, which WAITs (the receipt child WAITs on a host `tick`), then calls `subtask.cancel`
    SYNCHRONOUSLY. The child answers TASK_CANCELLED with `task.cancel` and EXIT, or (late) with YIELD,
    resolving only on its next event. canceller_async=False: `go` is a sync lift, as in the fixture. True: an
    async callback lift, the control. The value is lower-state * 16 + cancel-status."""

    def body(out, site):
        store = d.Store()
        c = d.ComponentInstance(store)
        rft = d.FuncType([d.U32Type()], [d.U32Type()], async_=True)

        def run(args):
            [s] = d.canon_waitable_set_new()
            return [2 | (s << 4)]  # WAIT on s

        def run_cb(args):
            if args[0] == 6 and late:  # TASK_CANCELLED, left unresolved for one more event
                return [1]  # YIELD
            if args[0] == 6 or (late and args[0] == 0):  # TASK_CANCELLED, or late's next (NONE) event
                site["name"] = "child's task.cancel"
                d.canon_task_cancel()
                return [0]  # EXIT
            site["name"] = "child got event %d" % args[0]
            d.trap()

        run_fi = store.lift(run, rft, d.CanonicalOptions(async_=True, callback=run_cb), c)

        p = d.ComponentInstance(store)
        pmem = d.MemInst(bytearray(65536), "i32")
        runlow = store.lower(run_fi, rft, d.CanonicalOptions(async_=True, memory=pmem), p)

        def go_core():
            [packed] = runlow([1, 0])
            site["name"] = "go's sync subtask.cancel (the sync tail)"
            [status] = d.canon_subtask_cancel(False, packed >> 4)
            return (packed & 0xf) * 16 + status

        if canceller_async:
            def go(args):
                d.canon_task_return([d.U32Type()], d.LiftOptions(), [go_core()])
                return [0]

            gft = d.FuncType([], [d.U32Type()], async_=True)
            go_fi = store.lift(go, gft, d.CanonicalOptions(async_=True, callback=lambda a: [0]), p)
        else:
            def go(args):
                return [go_core()]

            gft = d.FuncType([], [d.U32Type()])
            go_fi = store.lift(go, gft, d.CanonicalOptions(), p)
        run_to_resolution(store, go_fi, out)

    return body


def future_self_copy():
    """#1006 on the default path, `future-self-copy.wat`: one async callback task creates a future, reads it
    (BLOCKED), writes 7 into it itself, and WAITs on the readable end. The callback returns
    byte + (write status << 8) + (event code << 16). No Threads."""

    def body(out, site):
        store = d.Store()
        inst = d.ComponentInstance(store)
        mem = d.MemInst(bytearray(65536), "i32")
        opts = d.CanonicalOptions(async_=True, memory=mem)
        ft = d.FutureType(d.U8Type())
        st = {}

        def run(args):
            [p] = d.canon_future_new(ft)
            r, w = p & 0xffffffff, p >> 32
            [rd] = d.canon_future_read(ft, opts, r, 64)
            if rd != d.BLOCKED:
                site["name"] = "the read did not block"
                d.trap()
            mem.bytes[80] = 7
            [st["wr"]] = d.canon_future_write(ft, opts, w, 80)
            [s] = d.canon_waitable_set_new()
            d.canon_waitable_join(r, s)
            return [2 | (s << 4)]  # WAIT

        def cb(args):
            d.canon_task_return([d.U32Type()], d.LiftOptions(), [mem.bytes[64] + (st["wr"] << 8) + (args[0] << 16)])
            return [0]

        rft = d.FuncType([], [d.U32Type()], async_=True)
        run_fi = store.lift(run, rft, d.CanonicalOptions(async_=True, callback=cb), inst)
        run_to_resolution(store, run_fi, out)

    return body


def poll_before_suspend(polls):
    """#1020's class, a shape OUTSIDE it (`poll-before-suspend.wat`): a parent's async callback `run`
    async-lowers a provider's `op` (YIELD once, then return x), joins the subtask to a set, and polls it `polls`
    times without suspending. The value is seen * 100 + lower-state; 9000 + state if the lower did not START."""

    def body(out, site):
        store = d.Store()
        prov = d.ComponentInstance(store)
        opft = d.FuncType([d.U32Type()], [d.U32Type()], async_=True)
        held = {}

        def op(args):
            held["x"] = args[0]
            return [1]  # YIELD

        def op_cb(args):
            d.canon_task_return([d.U32Type()], d.LiftOptions(), [held["x"]])
            return [0]

        op_fi = store.lift(op, opft, d.CanonicalOptions(async_=True, callback=op_cb), prov)
        inst = d.ComponentInstance(store)
        mem = d.MemInst(bytearray(65536), "i32")
        oplow = store.lower(op_fi, opft, d.CanonicalOptions(async_=True, memory=mem), inst)

        def run(args):
            [p] = oplow([7, 0])
            if p & 0xf != 1:
                d.canon_task_return([d.U32Type()], d.LiftOptions(), [9000 + (p & 0xf)])
                return [0]
            [s] = d.canon_waitable_set_new()
            d.canon_waitable_join(p >> 4, s)
            seen = 0
            for _ in range(polls):
                [code] = d.canon_waitable_set_poll(mem, s, 8)
                if code != 0:
                    seen = 1
                    break
            d.canon_task_return([d.U32Type()], d.LiftOptions(), [seen * 100 + (p & 0xf)])
            return [0]

        rft = d.FuncType([], [d.U32Type()], async_=True)
        run_fi = store.lift(run, rft, d.CanonicalOptions(async_=True, callback=lambda a: [0]), inst)
        run_to_resolution(store, run_fi, out)

    return body


def later_host_tick(store, flag):
    """A HOST async import whose event arrives later: a host Thread, as head's own `mk_host_func` builds one,
    waiting on a flag the embedder sets once it starts ticking. It resolves with 49."""
    tft = d.FuncType([], [d.U32Type()], async_=True)

    def tick_inst(on_start, on_resolve):
        hinst = d.ComponentInstance(store)
        task = d.Task(tft, d.CanonicalOptions(), hinst, on_start, on_resolve)

        def thread_func():
            on_start()
            h.wait_until(lambda: flag["go"])
            on_resolve([49])
            return None

        h = d.Thread(task, thread_func)
        h.resume()
        return lambda: None

    return tick_inst, tft


def host_event_later(cancel):
    """#1020's class on the default path, no Threads. A parent async-lowers a child's callback-lifted `run`,
    which async-lowers a HOST `tick` whose event arrives later (`later_host_tick`) and WAITs for it.
      - cancel=False, mechanism (a): an async parent returns its lower's state (1 STARTED, 2 RETURNED).
      - cancel=True, mechanism (b): `cancel-wat`'s shape. A SYNC `go` cancels at once, the child answers
        TASK_CANCELLED with `task.cancel`, and the value is lower-state * 16 + cancel status."""

    def body(out, site):
        store = d.Store()
        flag = {"go": False}
        tick_inst, tft = later_host_tick(store, flag)
        child = d.ComponentInstance(store)
        cmem = d.MemInst(bytearray(65536), "i32")
        ticklow = store.lower(tick_inst, tft, d.CanonicalOptions(async_=True, memory=cmem), child)

        def crun(args):
            [p] = ticklow([0])
            if p & 0xf == 2:
                d.canon_task_return([d.U32Type()], d.LiftOptions(), [u32(cmem, 0)])
                return [0]
            [s] = d.canon_waitable_set_new()
            d.canon_waitable_join(p >> 4, s)
            return [2 | (s << 4)]  # WAIT

        def ccb(args):
            if args[0] == 6:  # TASK_CANCELLED
                d.canon_task_cancel()
                return [0]
            d.canon_task_return([d.U32Type()], d.LiftOptions(), [u32(cmem, 0)])
            return [0]

        cft = d.FuncType([d.U32Type()], [d.U32Type()], async_=True)
        crun_fi = store.lift(crun, cft, d.CanonicalOptions(async_=True, callback=ccb), child)
        parent = d.ComponentInstance(store)
        pmem = d.MemInst(bytearray(65536), "i32")
        clow = store.lower(crun_fi, cft, d.CanonicalOptions(async_=True, memory=pmem), parent)

        if cancel:
            def go(args):
                [p] = clow([1, 0])
                site["name"] = "go's sync subtask.cancel (the sync tail)"
                [status] = d.canon_subtask_cancel(False, p >> 4)
                return [(p & 0xf) * 16 + status]

            go_fi = store.lift(go, d.FuncType([], [d.U32Type()]), d.CanonicalOptions(), parent)
        else:
            def prun(args):
                [p] = clow([7, 0])
                d.canon_task_return([d.U32Type()], d.LiftOptions(), [p & 0xf])
                return [0]

            go_fi = store.lift(prun, d.FuncType([], [d.U32Type()], async_=True),
                               d.CanonicalOptions(async_=True, callback=lambda a: [0]), parent)
        got = []
        host_invoke(store, go_fi, lambda res: got.append(res))
        flag["go"] = True  # the host's event arrives only now, after the parent's call gave control back
        while not got:
            store.tick()
        out.value = "value %d" % got[0][0]
        out.done.set()

    return body


def promote_implicit(promote_run):
    """Step 4, cmthreads/promote-implicit.wat: T yield-then-promotes its task's implicit Thread, which waits
    at its YIELD arm (promote_run), or a Thread U that was never readied (the control). The value is 16 + the
    flag run's callback saw for "T resumed" on its first entry after T started."""

    def body(out, site):
        store = d.Store()
        inst = d.ComponentInstance(store)
        m = {"started": 0, "resumed": 0, "target": 0, "seen": -1}

        def t(args):
            m["started"] = 1
            d.canon_thread_yield_then_promote(m["target"])
            m["resumed"] = 1
            return []

        tbl = d.Table()
        fi = tbl.add(d.CoreFuncRef(BODYT, t))

        def run(args):
            if promote_run:
                [m["target"]] = d.canon_thread_index()
            else:
                [m["target"]] = d.canon_thread_new_indirect(BODYT, tbl, fi, 1)  # U: never readied
            [ti] = d.canon_thread_new_indirect(BODYT, tbl, fi, 0)
            d.canon_thread_resume_later(ti)
            return [1]  # YIELD

        def cb(args):
            if m["started"] and m["seen"] == -1:
                m["seen"] = m["resumed"]
            if m["resumed"] and m["seen"] != -1:
                d.canon_task_return([d.U32Type()], d.LiftOptions(), [16 + m["seen"]])
                return [0]
            return [1]

        rft = d.FuncType([], [d.U32Type()], async_=True)
        run_fi = store.lift(run, rft, d.CanonicalOptions(async_=True, callback=cb), inst)
        run_to_resolution(store, run_fi, out)

    return body


def host_event_inline():
    """`host_event_later`'s shape with the host `tick` resolving INLINE (`crossCallHost`'s deferTick=false). The
    child sees `tick` RETURNED, calls task.return, and EXITs inside its first segment, so the parent's lower
    returns RETURNED (2): `call-wat-parent`'s inline arm, mechanism (c)."""
    tft = d.FuncType([], [d.U32Type()], async_=True)

    def tick_inst(on_start, on_resolve):
        on_start()
        on_resolve([49])
        return lambda: None

    def body(out, site):
        store = d.Store()
        child = d.ComponentInstance(store)
        cmem = d.MemInst(bytearray(65536), "i32")
        ticklow = store.lower(tick_inst, tft, d.CanonicalOptions(async_=True, memory=cmem), child)

        def crun(args):
            [p] = ticklow([0])
            if p & 0xf == 2:
                d.canon_task_return([d.U32Type()], d.LiftOptions(), [u32(cmem, 0)])
                return [0]
            [s] = d.canon_waitable_set_new()
            d.canon_waitable_join(p >> 4, s)
            return [2 | (s << 4)]  # WAIT

        def ccb(args):
            d.canon_task_return([d.U32Type()], d.LiftOptions(), [u32(cmem, 0)])
            return [0]

        cft = d.FuncType([d.U32Type()], [d.U32Type()], async_=True)
        crun_fi = store.lift(crun, cft, d.CanonicalOptions(async_=True, callback=ccb), child)
        parent = d.ComponentInstance(store)
        pmem = d.MemInst(bytearray(65536), "i32")
        clow = store.lower(crun_fi, cft, d.CanonicalOptions(async_=True, memory=pmem), parent)

        def prun(args):
            [p] = clow([7, 0])
            d.canon_task_return([d.U32Type()], d.LiftOptions(), [p & 0xf])
            return [0]

        go_fi = store.lift(prun, d.FuncType([], [d.U32Type()], async_=True),
                           d.CanonicalOptions(async_=True, callback=lambda a: [0]), parent)
        got = []
        host_invoke(store, go_fi, lambda res: got.append(res))
        while not got:
            store.tick()
        out.value = "value %d" % got[0][0]
        out.done.set()

    return body


def first_segment_return():
    """#1020's class, mechanism (c): `first-segment-return.wat`. A child's callback lift calls task.return and
    EXITs inside its first core call, so it resolves before its first suspension. canon_lift's
    `thread.resume()` runs that segment inside the parent's lower, which therefore returns RETURNED (2)."""

    def body(out, site):
        store = d.Store()
        child = d.ComponentInstance(store)

        def crun(args):
            d.canon_task_return([d.U32Type()], d.LiftOptions(), [7])
            return [0]  # EXIT

        cft = d.FuncType([d.U32Type()], [d.U32Type()], async_=True)
        crun_fi = store.lift(crun, cft, d.CanonicalOptions(async_=True, callback=lambda a: [0]), child)
        parent = d.ComponentInstance(store)
        pmem = d.MemInst(bytearray(65536), "i32")
        clow = store.lower(crun_fi, cft, d.CanonicalOptions(async_=True, memory=pmem), parent)

        def prun(args):
            [p] = clow([1, 0])
            d.canon_task_return([d.U32Type()], d.LiftOptions(), [p & 0xf])
            return [0]

        go_fi = store.lift(prun, d.FuncType([], [d.U32Type()], async_=True),
                           d.CanonicalOptions(async_=True, callback=lambda a: [0]), parent)
        got = []
        host_invoke(store, go_fi, lambda res: got.append(res))
        while not got:
            store.tick()
        out.value = "value %d" % got[0][0]
        out.done.set()

    return body


def reenter_after_suspend():
    """`reenter-after-suspend.wat`: a callee past its first suspension re-enters its caller's instance. The
    parent's async `go` lowers the child's async `g`; `g` YIELDs, then from its callback calls the parent's SYNC
    `f` (7) and returns f() + 1. The fence's re-entry case (ADR 0095's amendment)."""

    def body(out, site):
        store = d.Store()
        parent = d.ComponentInstance(store)
        fft = d.FuncType([], [d.U32Type()])
        f_fi = store.lift(lambda args: [7], fft, d.CanonicalOptions(), parent)
        child = d.ComponentInstance(store)
        flow = store.lower(f_fi, fft, d.CanonicalOptions(), child)

        def gcb(args):
            [v] = flow([])
            d.canon_task_return([d.U32Type()], d.LiftOptions(), [v + 1])
            return [0]  # EXIT

        gft = d.FuncType([], [d.U32Type()], async_=True)
        g_fi = store.lift(lambda args: [1], gft, d.CanonicalOptions(async_=True, callback=gcb), child)  # YIELD
        pmem = d.MemInst(bytearray(65536), "i32")
        glow = store.lower(g_fi, gft, d.CanonicalOptions(async_=True, memory=pmem), parent)

        def prun(args):
            [p] = glow([0])
            if p & 0xf == 2:
                d.canon_task_return([d.U32Type()], d.LiftOptions(), [u32(pmem, 0)])
                return [0]
            [s] = d.canon_waitable_set_new()
            d.canon_waitable_join(p >> 4, s)
            return [2 | (s << 4)]  # WAIT

        def pcb(args):
            d.canon_task_return([d.U32Type()], d.LiftOptions(), [u32(pmem, 0)])
            return [0]

        go_fi = store.lift(prun, d.FuncType([], [d.U32Type()], async_=True),
                           d.CanonicalOptions(async_=True, callback=pcb), parent)
        got = []
        host_invoke(store, go_fi, lambda res: got.append(res))
        while not got:
            store.tick()
        out.value = "value %d" % got[0][0]
        out.done.set()

    return body


def trap_then_call(t_traps):
    """`trap-then-call.wat` (#1040): the sync `run` creates Thread T and yield-then-resumes it; T traps
    (t_traps) or returns. Then the embedder makes a SECOND call, to the sync `ok` (7), on the same store.

    The first call's trap ends on T's Python thread, so this body takes its own excepthook for the first
    call and restores the watch's before it reports. The second call is made directly through
    `Store.invoke`, because that is the embedding API whose first line is the refusal under test
    (def:Store.invoke:"assert(not self.lockdown)"), and an AssertionError there is the reference refusing
    the call. The lock is set by the trap itself (def:trap:"current_instance().store.lock_down()"), and the
    embedder reads it through def:Store.is_locked_down:"return self.lockdown"."""

    def body(out, site):
        store = d.Store()
        inst = d.ComponentInstance(store)
        first = {"trap": None, "value": None}
        ev = threading.Event()

        def t(args):
            if t_traps:
                first["trap"] = "T"
                d.trap()
            return []

        tbl = d.Table()
        fi = tbl.add(d.CoreFuncRef(BODYT, t))

        def run(args):
            [ti] = d.canon_thread_new_indirect(BODYT, tbl, fi, 0)
            d.canon_thread_yield_then_resume(ti)
            return [1]

        ft = d.FuncType([], [d.U32Type()])
        run_fi = store.lift(run, ft, d.CanonicalOptions(), inst)
        ok_fi = store.lift(lambda args: [7], ft, d.CanonicalOptions(), inst)

        watch_hook = threading.excepthook

        def hook(args):
            if issubclass(args.exc_type, d.Trap):
                if first["trap"] is None:
                    first["trap"] = "elsewhere (not T)"
                ev.set()
            else:
                first["trap"] = "ERROR %s: %s" % (args.exc_type.__name__, args.exc_value)
                ev.set()

        threading.excepthook = hook

        def call1():
            got = []
            host_invoke(store, run_fi, lambda r: got.append(r))
            while not got:
                store.tick()
            first["value"] = got[0][0]
            ev.set()

        threading.Thread(target=call1, daemon=True).start()
        ev.wait(BOUND_S)
        threading.excepthook = watch_hook
        if first["value"] is not None:
            c1 = "call 1 value %d" % first["value"]
        elif first["trap"] is not None and ev.is_set():
            c1 = "call 1 trap %s" % first["trap"]
        else:
            c1 = "call 1 HANG"
        locked = store.is_locked_down()
        got2 = []
        try:
            if locked:
                store.invoke(ok_fi, lambda: [], lambda r: got2.append(r))
            else:
                host_invoke(store, ok_fi, lambda r: got2.append(r))
                while not got2:
                    store.tick()
            c2 = "call 2 value %d" % got2[0][0]
        except AssertionError:
            c2 = "call 2 refused (Store.invoke: assert not lockdown)"
        out.value = "%s; is_locked_down %s; %s" % (c1, locked, c2)
        out.done.set()

    return body


def parked_threads_and_a_runner(n, k, release=True):
    """#771's sp5/h4 shape (the plan on #771, accepted by the chair on 2026-10-26): ONE async-callback task whose
    N created Threads each park in `waitable-set.wait` (`def:Thread.wait_until`), while a further created Thread,
    the runner, executes. Not N tasks: `def:WaitableSet.wait` keeps `exclusive_thread`, so a second callback task
    could not enter while the first is parked in a sync wait.

    It mirrors cmthreads/parked-runner.wat. Each parked Thread reads its own future, finds it BLOCKED, and waits
    on a set joined to it. `run` creates the runner without readying it, and the N-th parked Thread readies it
    just before its own wait. One Thread runs at a time (`def:Store.tick`), so the runner starts only after all N
    have parked. That ordering needs no `thread.yield`, which Burroughs refuses (#952). The runner counts to k,
    then writes the N futures to release them. `run`'s callback returns the count once all N have woken. So
    "value k" means the runner ran to completion with N Threads parked in a guest-called built-in, which is the
    state h4 asserts. A HANG or a trap would mean the pin does not admit the shape."""

    def body(out, site):
        store = d.Store()
        inst = d.ComponentInstance(store)
        mem = d.MemInst(bytearray(65536), "i32")
        fut = d.FutureType(d.U8Type())
        aopts = d.CanonicalOptions(async_=True, memory=mem)
        state = {"parked": 0, "woke": 0, "count": 0, "runner": None}
        ends = []  # (readable, writable) per parked Thread

        def parked(args):
            i = args[0]
            readable = ends[i][0]
            [r] = d.canon_future_read(fut, aopts, readable, 1024 + i)
            if r == d.BLOCKED:
                [s] = d.canon_waitable_set_new()
                d.canon_waitable_join(readable, s)
                state["parked"] += 1
                if state["parked"] == n:
                    d.canon_thread_resume_later(state["runner"])
                site["name"] = "parked Thread %d's wait" % i
                d.canon_waitable_set_wait(mem, s, 2048 + 8 * i)
            state["woke"] += 1
            return []

        def runner(args):
            for _ in range(k):
                state["count"] += 1
            if release:  # the control never releases: the parked Threads must then stay parked, and run HANG
                for i in range(n):
                    mem.bytes[900] = 1
                    d.canon_future_write(fut, aopts, ends[i][1], 900)
            return []

        tbl = d.Table()
        pfi = tbl.add(d.CoreFuncRef(BODYT, parked))
        rfi = tbl.add(d.CoreFuncRef(BODYT, runner))

        def run(args):
            [state["runner"]] = d.canon_thread_new_indirect(BODYT, tbl, rfi, 0)  # created, readied by the last parked
            for _ in range(n):
                [packed] = d.canon_future_new(fut)
                ends.append((packed & 0xFFFFFFFF, packed >> 32))
            for i in range(n):
                [t] = d.canon_thread_new_indirect(BODYT, tbl, pfi, i)
                d.canon_thread_resume_later(t)
            return [1]  # YIELD

        def cb(args):
            if state["woke"] == n:
                d.canon_task_return([d.U32Type()], d.LiftOptions(), [state["count"]])
                return [0]  # EXIT
            return [1]

        rft = d.FuncType([], [d.U32Type()], async_=True)
        run_fi = store.lift(run, rft, d.CanonicalOptions(async_=True, callback=cb), inst)
        run_to_resolution(store, run_fi, out)

    return body


def future_rendezvous(write_first, sync_write=False, cancel=False, elem="u8"):
    """#1325's fixtures, `future-{write-then-read,read-then-write}*.wat`: one async callback task meets itself at a
    future, in either order. Mirrors the WAT step for step, including its 0xdead arm (the second operation did not
    complete inline) and, with `cancel`, the cancel-write after the read and 0xcafe. The u8 rows read the tuple
    (write status, read status, byte read, event code, event index, event payload, wi, the second poll's code); the
    bool row reads (write status, read status). `sync_write` drops the write's `async`, the shape whose wasmtime
    49.0.3 reading is a hang. The trap site names the built-in that was running."""

    def body(out, site):
        store = d.Store()
        inst = d.ComponentInstance(store)
        mem = d.MemInst(bytearray(65536), "i32")
        opts = d.CanonicalOptions(async_=True, memory=mem)
        wopts = d.CanonicalOptions(async_=not sync_write, memory=mem)
        ft = d.FutureType(d.BoolType() if elem == "bool" else d.U8Type())
        tup = d.TupleType([d.U32Type()] * (2 if elem == "bool" else 8))
        st = {}

        def ret(vals):
            d.canon_task_return([tup], d.LiftOptions(memory=mem), [v & 0xffffffff for v in vals])

        def finish(ev, p1, p2):
            pc = d.canon_waitable_set_poll(mem, st["s"], 96)[0]
            ret([st["wr"], st["rd"], mem.bytes[64], ev, p1, p2, st["w"], pc])

        def write():
            site["name"] = "future.write"
            mem.bytes[80] = 1 if elem == "bool" else 7
            [st["wr"]] = d.canon_future_write(ft, wopts, st["w"], 80)

        def read():
            site["name"] = "future.read"
            [st["rd"]] = d.canon_future_read(ft, opts, st["r"], 64)

        def run(args):
            [p] = d.canon_future_new(ft)
            st["r"], st["w"] = p & 0xffffffff, p >> 32
            (write, read)[0 if write_first else 1]()
            (write, read)[1 if write_first else 0]()
            site["name"] = "after both"
            if elem == "bool":
                ret([st["wr"], 0xdead if st["rd"] == d.BLOCKED else st["rd"]])
                return [0]
            if cancel:
                [st["cw"]] = d.canon_future_cancel_write(ft, False, st["w"])
            [s] = d.canon_waitable_set_new()
            st["s"] = s
            d.canon_waitable_join(st["w"], s)
            d.canon_waitable_join(st["r"], s)
            second = st["rd"] if write_first else st["wr"]
            if second == d.BLOCKED or (not write_first and st["rd"] != d.BLOCKED):
                finish(0xdead, st.get("cw", 0), 0)
                return [0]
            if cancel:
                finish(0xcafe, st["cw"], 0)
                return [0]
            return [2 | (s << 4)]  # WAIT

        def cb(args):
            finish(args[0], args[1], args[2])
            return [0]

        rft = d.FuncType([], [tup], async_=True)
        run_fi = store.lift(run, rft, d.CanonicalOptions(async_=True, callback=cb, memory=mem), inst)
        got = []
        host_invoke(store, run_fi, lambda r: got.append(r))
        # Bounded as run_to_resolution's loop is (#1367): the sync-write row is HANG, and its 16 tickers spun for
        # the rest of the battery, which put HANG into task-return-early's early and later lines (#1384) where
        # they read none alone. Stopping changes no reading: the watch has already reported.
        deadline = time.monotonic() + BOUND_S + 1
        while not got:
            if time.monotonic() > deadline:
                return
            store.tick()
        v = got[0][0]
        out.value = "value (%s)" % ", ".join(str(v[k]) for k in sorted(v, key=int))
        out.done.set()

    return body


def future_drop_cancel(row):
    """#1362's fixtures, `future-drop-cancel.wat` and `future-cancel-read-async.wat`: future.drop-writable and
    future.cancel-read on one future<u8> minted by future.new, in each state the pin distinguishes. `row` is the WAT
    export's name, and the body mirrors that export step for step, including its packing: a poll reads the event code
    | (payload << 8) | (index << 16) | (the read buffer's byte << 24). Each export is async-typed and lifted sync, as
    the WAT's are. The trap site names the built-in that was running."""

    def body(out, site):
        store = d.Store()
        inst = d.ComponentInstance(store)
        mem = d.MemInst(bytearray(65536), "i32")
        opts = d.CanonicalOptions(async_=True, memory=mem)
        ft = d.FutureType(d.U8Type())
        st = {}

        def call(name, f, *args):
            site["name"] = name
            return f(*args)

        def split():
            [p] = call("future.new", d.canon_future_new, ft)
            st["r"], st["w"] = p & 0xffffffff, p >> 32
            mem.bytes[64] = 7
            mem.bytes[128] = 0

        def read():
            return call("future.read", d.canon_future_read, ft, opts, st["r"], 128)[0]

        def write():
            return call("future.write", d.canon_future_write, ft, opts, st["w"], 64)[0]

        def cr(async_=False):
            return call("future.cancel-read", d.canon_future_cancel_read, ft, async_, st["r"])[0]

        def dropw():
            call("future.drop-writable", d.canon_future_drop_writable, ft, st["w"])

        def dropr():
            call("future.drop-readable", d.canon_future_drop_readable, ft, st["r"])

        def joinnew(h):
            [s] = call("waitable-set.new", d.canon_waitable_set_new)
            call("waitable.join", d.canon_waitable_join, h, s)
            return s

        def pollset(s):
            [code] = call("waitable-set.poll", d.canon_waitable_set_poll, mem, s, 256)
            return code | (u32(mem, 260) << 8) | (u32(mem, 256) << 16) | (mem.bytes[128] << 24)

        def pollone(h):
            return pollset(joinnew(h))

        def rfirst():
            split()
            read()
            return write()

        def wfirst():
            split()
            write()
            return read()

        def run_row():
            if row == "drop-writable-after-write":
                rfirst()
                dropw()
                return pollone(st["r"])
            if row == "drop-writable-after-write-event-taken":
                wfirst()
                p = pollone(st["w"])
                dropw()
                return p
            if row == "drop-writable-event-untaken":
                wfirst()
                dropw()
                return 7
            if row == "drop-writable-write-pending":
                split()
                write()
                dropw()
                return 7
            if row == "drop-writable-idle":
                split()
                dropw()
                return 7
            if row == "drop-writable-idle-reader-parked":
                split()
                read()
                dropw()
                return 7
            if row == "cancel-read-parked":
                split()
                read()
                return cr()
            if row == "poll-after-cancel-read":
                split()
                read()
                cr()
                return pollone(st["r"])
            if row == "write-after-cancel-read":
                split()
                read()
                cr()
                return write()
            if row == "read-after-cancel-read":
                split()
                read()
                cr()
                write()
                return read() | (mem.bytes[128] << 8)
            if row == "cancel-read-after-copy":
                rfirst()
                return cr() | (mem.bytes[128] << 8)
            if row == "poll-after-cancel-read-after-copy":
                rfirst()
                cr()
                return pollone(st["r"])
            if row == "cancel-read-idle":
                split()
                return cr()
            if row == "cancel-read-after-event-taken":
                rfirst()
                pollone(st["r"])
                return cr()
            if row == "cancel-read-sync-joined":
                split()
                joinnew(st["r"])
                read()
                return cr()
            if row == "drop-writable-after-reader-dropped":
                split()
                dropr()
                wr = write()
                dropw()
                return wr
            if row == "cancel-read-async-parked":
                split()
                read()
                return cr(async_=True)
            if row == "cancel-read-async-joined":
                split()
                s = joinnew(st["r"])
                read()
                c = cr(async_=True)
                [code] = call("waitable-set.poll", d.canon_waitable_set_poll, mem, s, 256)
                return c | (code << 8)
            raise AssertionError("no such row: " + row)

        def run(args):
            v = run_row()
            site["name"] = "after the row"
            return [v & 0xffffffff]

        rft = d.FuncType([], [d.U32Type()], async_=True)
        run_fi = store.lift(run, rft, d.CanonicalOptions(), inst)
        run_to_resolution(store, run_fi, out)

    return body


# Each row with wasmtime 49.0.3's reading of the same export (future-drop-cancel.reading), so a line reads both.
FUTURE_DROP_CANCEL_ROWS = [
    ("drop-writable-after-write", "117506052"),
    ("drop-writable-after-write-event-taken", "117571589"),
    ("drop-writable-event-untaken", "trap, busy"),
    ("drop-writable-write-pending", "trap, busy"),
    ("drop-writable-idle", "trap, without first writing a value"),
    ("drop-writable-idle-reader-parked", "trap, without first writing a value"),
    ("cancel-read-parked", "2"),
    ("poll-after-cancel-read", "0"),
    ("write-after-cancel-read", "4294967295"),
    ("read-after-cancel-read", "1792"),
    ("cancel-read-after-copy", "1792"),
    ("poll-after-cancel-read-after-copy", "117440512"),
    ("cancel-read-idle", "trap, no read is pending"),
    ("cancel-read-after-event-taken", "trap, no read is pending"),
    ("cancel-read-sync-joined", "trap, synchronously while added to a waitable set"),
    ("drop-writable-after-reader-dropped", "1"),
    ("cancel-read-async-parked", "2"),
    ("cancel-read-async-joined", "2"),
]


class Ends:
    """The built-ins a D1 fixture's row calls (#1373), over one future or stream minted per row, a 64 KiB memory and
    the WAT's buffers: 64 the write buffer (7), 128 the read buffer, 256 a poll's (index, payload). Each call names its
    built-in in `site` first, so a trap reads as the built-in that raised it. `fu8` is the fixtures' future<u8>, `fu32`
    a future of another element, and `su8` their stream<u8>."""

    def __init__(self, site, mem):
        self.site, self.mem = site, mem
        self.fu8 = d.FutureType(d.U8Type())
        self.fu32 = d.FutureType(d.U32Type())
        self.su8 = d.StreamType(d.U8Type())
        self.r = self.w = None

    def opts(self, async_):
        return d.CanonicalOptions(async_=async_, memory=self.mem)

    def call(self, name, f, *args):
        self.site["name"] = name
        return f(*args)

    def split(self, t=None):
        [p] = self.call("future.new", d.canon_future_new, t or self.fu8)
        self.r, self.w = p & 0xffffffff, p >> 32
        self.mem.bytes[64] = 7
        self.mem.bytes[128] = 0

    def ssplit(self):
        [p] = self.call("stream.new", d.canon_stream_new, self.su8)
        self.r, self.w = p & 0xffffffff, p >> 32

    def read(self, t=None, async_=True):
        return self.call("future.read", d.canon_future_read, t or self.fu8, self.opts(async_), self.r, 128)[0]

    def write(self, t=None, async_=True):
        return self.call("future.write", d.canon_future_write, t or self.fu8, self.opts(async_), self.w, 64)[0]

    def cancel_read(self, t=None, async_=False):
        return self.call("future.cancel-read", d.canon_future_cancel_read, t or self.fu8, async_, self.r)[0]

    def cancel_write(self, t=None, async_=False):
        return self.call("future.cancel-write", d.canon_future_cancel_write, t or self.fu8, async_, self.w)[0]

    def drop_readable(self, t=None):
        self.call("future.drop-readable", d.canon_future_drop_readable, t or self.fu8, self.r)

    def drop_writable(self, t=None):
        self.call("future.drop-writable", d.canon_future_drop_writable, t or self.fu8, self.w)

    def stream_cancel_read(self):
        return self.call("stream.cancel-read", d.canon_stream_cancel_read, self.su8, False, self.r)[0]

    def stream_cancel_write(self):
        return self.call("stream.cancel-write", d.canon_stream_cancel_write, self.su8, False, self.w)[0]

    def joinnew(self, h):
        [s] = self.call("waitable-set.new", d.canon_waitable_set_new)
        self.call("waitable.join", d.canon_waitable_join, h, s)
        return s

    def pollone(self, h):
        s = self.joinnew(h)
        [code] = self.call("waitable-set.poll", d.canon_waitable_set_poll, self.mem, s, 256)
        return code | (u32(self.mem, 260) << 8) | (u32(self.mem, 256) << 16) | (self.mem.bytes[128] << 24)


def ends_row(steps, sync_typed=False):
    """A D1 fixture's row (#1373): `steps(x)`, over an Ends, is the WAT export's body step for step, and returns its
    u32. The export is async-typed and lifted sync, as the WATs' are, or sync-typed with `sync_typed`. The trap site
    names the built-in that was running."""

    def body(out, site):
        store = d.Store()
        inst = d.ComponentInstance(store)
        x = Ends(site, d.MemInst(bytearray(65536), "i32"))

        def run(args):
            v = steps(x)
            site["name"] = "after the row"
            return [v & 0xffffffff]

        rft = d.FuncType([], [d.U32Type()], async_=not sync_typed)
        run_fi = store.lift(run, rft, d.CanonicalOptions(), inst)
        run_to_resolution(store, run_fi, out)

    return body


def _then(*fs):
    """Each f in turn over the same Ends; the row's result is the last one's."""

    def steps(x):
        v = None
        for f in fs:
            v = f(x)
        return v

    return steps


def _wcancel(x):
    x.split()
    x.write()
    return x.cancel_write()


# #1353, future-write-after-cancel.wat: a future.write after a cancelled one. Each row with wasmtime 49.0.3's reading.
FUTURE_WRITE_AFTER_CANCEL_ROWS = [
    ("cancel-write-parked", "2", _wcancel),
    ("write-after-cancel-write", "4294967295", _then(_wcancel, lambda x: x.write())),
    ("read-after-write-after-cancel-write", "1792",
     _then(_wcancel, lambda x: x.write(), lambda x: x.read() | (x.mem.bytes[128] << 8))),
    ("poll-after-write-after-cancel-write", "117571589",
     _then(_wcancel, lambda x: x.write(), lambda x: x.read(), lambda x: x.pollone(x.w))),
    ("write-to-parked-read-after-cancel-write", "0", _then(_wcancel, lambda x: x.read(), lambda x: x.write())),
    ("drop-writable-after-cancel-write", "trap, without first writing a value",
     _then(_wcancel, lambda x: x.drop_writable(), lambda x: 7)),
]


def _rfirst(x):
    x.split()
    x.read()
    return x.write()


def _poll_code(x, s):
    return x.call("waitable-set.poll", d.canon_waitable_set_poll, x.mem, s, 256)[0]


def _drop_readable_after_event_taken(x):
    _rfirst(x)
    p = x.pollone(x.r)
    x.drop_readable()
    return p


def _cancel_write_async_joined(x):
    x.split()
    s = x.joinnew(x.w)
    x.write()
    c = x.cancel_write(async_=True)
    return c | (_poll_code(x, s) << 8)


# #1364, future-stream-checks.wat (items 1, 2, 3 and 5) and future-cancel-write-async.wat (item 2's async control).
# Each row with wasmtime 49.0.3's reading.
FUTURE_STREAM_CHECKS_ROWS = [
    ("drop-readable-read-pending", "trap, busy",
     _then(lambda x: x.split(), lambda x: x.read(), lambda x: x.drop_readable(), lambda x: 7)),
    ("drop-readable-event-untaken", "trap, busy", _then(_rfirst, lambda x: x.drop_readable(), lambda x: 7)),
    ("drop-readable-after-event-taken", "117506052", _drop_readable_after_event_taken),
    ("drop-readable-idle", "7", _then(lambda x: x.split(), lambda x: x.drop_readable(), lambda x: 7)),
    ("cancel-write-sync-joined", "trap, synchronously while added to a waitable set",
     _then(lambda x: x.split(), lambda x: x.joinnew(x.w), lambda x: x.write(), lambda x: x.cancel_write())),
    ("cancel-write-idle-joined", "trap, no write is pending",
     _then(lambda x: x.split(), lambda x: x.joinnew(x.w), lambda x: x.cancel_write())),
    ("stream-cancel-read-idle-joined", "trap, no read is pending",
     _then(lambda x: x.ssplit(), lambda x: x.joinnew(x.r), lambda x: x.stream_cancel_read())),
    ("stream-cancel-write-idle-joined", "trap, no write is pending",
     _then(lambda x: x.ssplit(), lambda x: x.joinnew(x.w), lambda x: x.stream_cancel_write())),
    ("read-after-read-pending", "trap, concurrent operations",
     _then(lambda x: x.split(), lambda x: x.read(), lambda x: x.read())),
    ("read-after-read-event-untaken", "trap, concurrent operations", _then(_rfirst, lambda x: x.read())),
    ("read-after-read-done", "trap, after previous read succeeded",
     _then(_rfirst, lambda x: x.pollone(x.r), lambda x: x.read())),
    ("cancel-write-async-parked", "2",
     _then(lambda x: x.split(), lambda x: x.write(), lambda x: x.cancel_write(async_=True))),
    ("cancel-write-async-joined", "2", _cancel_write_async_joined),
]


def _split32(x):
    x.split(x.fu32)


# #1282 item 1 and #1364 item 4, future-typed-traps.wat: a future end's element type against its built-in's. `fu32`
# is the mismatched type, and a fresh FutureType(U8Type()) is the second type index naming future<u8>, which the pin's
# dataclass equality compares by structure. Each row with wasmtime 49.0.3's reading.
FUTURE_TYPED_TRAPS_ROWS = [
    ("mismatch-read", "trap, of a different type", _then(lambda x: x.split(), lambda x: x.read(x.fu32))),
    ("mismatch-write", "trap, of a different type", _then(lambda x: x.split(), lambda x: x.write(x.fu32))),
    ("mismatch-cancel-read", "trap, of a different type",
     _then(lambda x: x.split(), lambda x: x.read(), lambda x: x.cancel_read(x.fu32))),
    ("mismatch-cancel-write", "trap, of a different type",
     _then(lambda x: x.split(), lambda x: x.write(), lambda x: x.cancel_write(x.fu32))),
    ("mismatch-drop-readable", "trap, of a different type",
     _then(lambda x: x.split(), lambda x: x.drop_readable(x.fu32), lambda x: 7)),
    ("mismatch-drop-writable", "trap, of a different type",
     _then(_rfirst, lambda x: x.drop_writable(x.fu32), lambda x: 7)),
    ("same-structure-read", "4294967295",
     _then(lambda x: x.split(), lambda x: x.read(d.FutureType(d.U8Type())))),
    ("same-structure-write", "1792",
     _then(lambda x: x.split(), lambda x: x.read(d.FutureType(d.U8Type())),
           lambda x: x.write(d.FutureType(d.U8Type())) | (x.mem.bytes[128] << 8))),
    ("mismatch-new32-read8", "trap, of a different type", _then(_split32, lambda x: x.read())),
    ("nested-same-structure-read", "4294967295",
     _then(lambda x: x.split(d.FutureType(x.fu8)), lambda x: x.read(d.FutureType(d.FutureType(d.U8Type()))))),
    ("nested-mismatch-read", "trap, of a different type",
     _then(lambda x: x.split(d.FutureType(x.fu8)), lambda x: x.read(d.FutureType(x.fu32)))),
]


def _join(x, h):
    x.joinnew(h)


# #1352, future-sync.wat: future.read and future.write in their SYNC form. Each row with wasmtime 49.0.3's reading,
# and whether its export is sync-typed.
FUTURE_SYNC_ROWS = [
    ("sync-write-to-parked-read", "0", False,
     _then(lambda x: x.split(), lambda x: x.read(), lambda x: x.write(async_=False))),
    ("sync-read-of-parked-write", "1792", False,
     _then(lambda x: x.split(), lambda x: x.write(), lambda x: x.read(async_=False) | (x.mem.bytes[128] << 8))),
    ("sync-write-after-reader-dropped", "1", False,
     _then(lambda x: x.split(), lambda x: x.drop_readable(), lambda x: x.write(async_=False))),
    ("sync-write-joined", "trap, synchronously while added to a waitable set", False,
     _then(lambda x: x.split(), lambda x: _join(x, x.w), lambda x: x.write(async_=False))),
    ("sync-read-joined", "trap, synchronously while added to a waitable set", False,
     _then(lambda x: x.split(), lambda x: _join(x, x.r), lambda x: x.read(async_=False))),
    ("sync-write-no-reader", "hang", False, _then(lambda x: x.split(), lambda x: x.write(async_=False))),
    ("sync-read-no-writer", "hang", False, _then(lambda x: x.split(), lambda x: x.read(async_=False))),
    ("sync-write-no-reader-sync-typed", "trap, cannot block a synchronous task", True,
     _then(lambda x: x.split(), lambda x: x.write(async_=False))),
]


def sync_future_own_thread(slot):
    """#1352's cmthreads/sync-future-own-thread.wat: a sync-typed, sync-lifted `run` creates a future<u8>, readies a
    Thread T, and makes a SYNC copy, which waits. `slot` is T's body as the WAT's table has it: 0 writes 7 (so run's
    sync read waits for it), 1 reads (so run's sync write of 7 waits for it), 2 does nothing (the control, which the
    sync tail traps), 3 cancels run's waiting read and 4 joins its reader to a set (each traps in T, the reader having
    a sync waiter). The result is the sync copy's | (the read buffer's byte << 8)."""

    def body(out, site):
        store = d.Store()
        inst = d.ComponentInstance(store)
        mem = d.MemInst(bytearray(65536), "i32")
        fut = d.FutureType(d.U8Type())
        aopts = d.CanonicalOptions(async_=True, memory=mem)
        sopts = d.CanonicalOptions(async_=False, memory=mem)

        def t(args):
            if slot == 0:
                mem.bytes[64] = 7
                site["name"] = "T's future.write"
                d.canon_future_write(fut, aopts, u32(mem, 20), 64)
            elif slot == 1:
                site["name"] = "T's future.read"
                d.canon_future_read(fut, aopts, u32(mem, 16), 128)
            elif slot == 3:
                site["name"] = "T's future.cancel-read"
                d.canon_future_cancel_read(fut, False, u32(mem, 16))
            elif slot == 4:
                [s] = d.canon_waitable_set_new()
                site["name"] = "T's waitable.join"
                d.canon_waitable_join(u32(mem, 16), s)
            return []

        tbl = d.Table()
        fi = tbl.add(d.CoreFuncRef(BODYT, t))

        def run(args):
            [packed] = d.canon_future_new(fut)
            mem.bytes[16:20] = (packed & 0xFFFFFFFF).to_bytes(4, "little")
            mem.bytes[20:24] = (packed >> 32).to_bytes(4, "little")
            mem.bytes[128] = 0
            [ti] = d.canon_thread_new_indirect(BODYT, tbl, fi, 0)
            d.canon_thread_resume_later(ti)
            if slot == 1:
                mem.bytes[64] = 7
                site["name"] = "run's sync future.write"
                [r] = d.canon_future_write(fut, sopts, u32(mem, 20), 64)
            else:
                site["name"] = "run's sync future.read"
                [r] = d.canon_future_read(fut, sopts, u32(mem, 16), 128)
            site["name"] = "after the copy"
            return [r | (mem.bytes[128] << 8)]

        rft = d.FuncType([], [d.U32Type()])
        run_fi = store.lift(run, rft, d.CanonicalOptions(), inst)
        got = []
        host_invoke(store, run_fi, lambda r: got.append(r))
        out.value = "value %d" % got[0][0]
        out.done.set()

    return body


SYNC_FUTURE_OWN_THREAD_ROWS = [
    ("sync-read-own-thread", "1792", 0),
    ("sync-write-own-thread", "1792", 1),
    ("sync-read-own-thread-control", "trap, cannot block a synchronous task", 2),
    ("sync-read-cancelled-by-thread", "trap, synchronously while added to a waitable set", 3),
    ("sync-read-joined-by-thread", "trap, synchronously while added to a waitable set", 4),
]


def host_stream_arg(row):
    """#1367's host-stream-arg-kind.wat: wasi:cli/stdout's write-via-stream, a host import `func(data: stream<u8>) ->
    future<result<_, error-code>>` lowered sync, called with the handle each row names. The host here is the pin's own
    shape of one: its on_start lifts the arguments (def:canon_lower's on_start, def:lift_async_value), and it resolves
    with a host-owned future. Each export is sync-typed and lifted sync, and returns 7 after the call."""

    def body(out, site):
        store = d.Store()
        inst = d.ComponentInstance(store)
        mem = d.MemInst(bytearray(65536), "i32")
        su8, su32 = d.StreamType(d.U8Type()), d.StreamType(d.U32Type())
        res_t = d.ResultType(None, d.EnumType(["io", "illegal-byte-sequence", "pipe"]))
        ft = d.FuncType([("data", su8)], [d.FutureType(res_t)])

        def wvs(on_start, on_resolve):
            on_start()
            (r, _w) = d.new_future(res_t, None)
            on_resolve([r])
            return lambda: None

        def call(name, f, *args):
            site["name"] = name
            return f(*args)

        def ends(t):
            [p] = call("stream.new", d.canon_stream_new, t)
            return p & 0xffffffff, p >> 32

        def handle():
            if row == "wvs-readable-end":
                return ends(su8)[0]
            if row == "wvs-writable-end":
                return ends(su8)[1]
            if row == "wvs-future-end":
                [p] = call("future.new", d.canon_future_new, d.FutureType(d.U8Type()))
                return p & 0xffffffff
            if row == "wvs-no-handle":
                return 99
            if row == "wvs-u32-stream":
                return ends(su32)[0]
            if row == "wvs-joined-end":
                r = ends(su8)[0]
                [s] = call("waitable-set.new", d.canon_waitable_set_new)
                call("waitable.join", d.canon_waitable_join, r, s)
                return r
            if row == "wvs-reading-end":
                r = ends(su8)[0]
                call("stream.read", d.canon_stream_read, su8, d.CanonicalOptions(async_=True, memory=mem), r, 128, 4)
                return r
            raise AssertionError("no such row: " + row)

        def run(args):
            h = handle()
            call("write-via-stream's lift", d.canon_lower, wvs, ft, d.CanonicalOptions(memory=mem), [h])
            site["name"] = "after the call"
            return [7]

        rft = d.FuncType([], [d.U32Type()])
        run_fi = store.lift(run, rft, d.CanonicalOptions(), inst)
        run_to_resolution(store, run_fi, out)

    return body


HOST_STREAM_ARG_ROWS = [
    ("wvs-readable-end", "7"),
    ("wvs-writable-end", "trap, not a readable end of a stream"),
    ("wvs-future-end", "trap, not a stream"),
    ("wvs-no-handle", "trap, unknown handle index 99"),
    ("wvs-u32-stream", "trap, a stream of a different type"),
    ("wvs-joined-end", "trap, in a waitable set"),
    ("wvs-reading-end", "trap, busy stream"),
]


# #1374 E1b, fs-readdir.wat: descriptor.read-directory's stream<directory-entry>, a host-produced stream whose element
# is a record carrying a string, read by the guest's async stream.read and lowered through its realloc (ADR 0134). The
# pin is the oracle for the stream's CM layer only: the copy, the event and its packing, the record's layout in the
# reader's buffer, and the realloc's calls. Which entries the host offers, in what batches and when it drops its
# writer, is the host's, so the host here is Burroughs' producer as ADR 0134 states it, and the pin is asked whether
# that host's interleaving reads as wasmtime 49.0.3 does.
FS_DT = d.VariantType([d.CaseType(l, None) for l in ("block-device", "character-device", "directory", "fifo",
                                                     "symbolic-link", "regular-file", "socket")]
                      + [d.CaseType("other", d.OptionType(d.StringType()))])
FS_DE = d.RecordType([d.FieldType("type", FS_DT), d.FieldType("name", d.StringType())])
FS_EC_LABELS = [
    "access", "already", "bad-descriptor", "busy", "deadlock", "quota", "exist", "file-too-large",
    "illegal-byte-sequence", "in-progress", "interrupted", "invalid", "io", "is-directory", "loop", "too-many-links",
    "message-size", "name-too-long", "no-device", "no-entry", "no-lock", "insufficient-memory", "insufficient-space",
    "not-directory", "not-empty", "not-recoverable", "unsupported", "no-tty", "no-such-device", "overflow",
    "not-permitted", "pipe", "read-only", "invalid-seek", "text-file-busy", "cross-device",
]
FS_EC = d.VariantType([d.CaseType(l, None) for l in FS_EC_LABELS] + [d.CaseType("other", d.OptionType(d.StringType()))])
FS_RES = d.ResultType(None, FS_EC)
# The fixture's tree, each directory's entries in the order this host offers them. No row's reading depends on it.
FS_TREE = {
    "empty": [],
    "one": [("regular-file", "a.txt")],
    "many": [("regular-file", n) for n in ("a", "bb", "ccc", "dddd", "eeeee")],
    "three": [("regular-file", n) for n in ("p", "q", "r")],
    "kinds": [("regular-file", "f"), ("directory", "d"), ("symbolic-link", "l")],
    "names": [("regular-file", n) for n in ("x", "é.txt", "n" * 40, "L" * 100)],
}


class HostValues(d.ReadableBuffer):
    """A host writer's buffer of values. The pin has no host buffer of its own; this is ReadableGuestBuffer's shape over
    a list."""

    def __init__(self, t, vs):
        self.t, self.vs, self.progress = t, list(vs), 0

    def remain(self):
        return len(self.vs) - self.progress

    def read(self, n):
        out = self.vs[self.progress:self.progress + n]
        self.progress += n
        return out


class HostDir:
    """One read-directory's host side, Burroughs' producer (ADR 0134): the guest's readable end and future are lowered
    into its instance, and the writable ends stay the host's (owner None). At a read of n > 0, a listing with nothing
    left has its stream ended first, so the read takes DROPPED inline. Otherwise the read parks, and the host writes the
    next min(n, left) entries into it; a short batch is the end of the listing, so the host then ends the stream: its
    future is written and its writer dropped, and the read's event is taken as DROPPED with the batch's progress. A read
    of 0 meets a write the host has offered and withdraws after it, so it completes inline with progress 0, and the
    listing is not read. A reader that drops before the end has the future written ok."""

    def __init__(self, inst, mem, entries, final=None):
        self.entries, self.pos, self.final, self.ended = entries, 0, final, False
        self.offered = False
        reader, self.writer = d.new_stream(FS_DE, None)
        fr, self.fw = d.new_future(FS_RES, None)
        cx = d.LiftLowerContext("lower", d.CanonicalOptions(memory=mem), inst)  # lowering ends into inst
        self.ri = d.lower_async_value(d.ReadableStreamEnd, cx, reader, FS_DE)
        self.fi = d.lower_async_value(d.ReadableFutureEnd, cx, fr, FS_RES)

    def end(self, drop=True):
        self.ended = True
        self.fw.copy(HostValues(FS_RES, [self.final or {"ok": None}]))
        if drop:
            self.writer.drop()

    def before_read(self, n):
        if self.ended:
            return
        if n == 0:
            self.writer.copy(HostValues(FS_DE, [{"type": {"regular-file": None}, "name": ("-", d.StringHint.UTF8, 1)}]))
            self.offered = True
        elif self.pos == len(self.entries) or self.final is not None:
            self.end()

    def after_inline(self):
        if self.offered:
            self.writer.cancel()
            self.writer.get_pending_event()
            self.offered = False

    def reader_dropped(self):
        if not self.ended:
            self.end(drop=False)  # the guest's drop has unlinked the writer, and the future resolves ok

    def after_blocked(self, n):
        k = min(n, len(self.entries) - self.pos)
        vs = [{"type": {kind: None}, "name": (name, d.StringHint.UTF8, len(name.encode("utf-8")))}
              for kind, name in self.entries[self.pos:self.pos + k]]
        self.writer.copy(HostValues(FS_DE, vs))
        self.writer.get_pending_event()  # the host takes its write's completion, so its writer is IDLE to drop
        self.pos += k
        if k < n:
            self.end()


class FsGuest:
    """fs-readdir.wat's guest, function for function: a 64 KiB memory, a read's entries at 1024, the realloc's log at
    2048 and its heap from 8192, a waitable set's event at 192 and a future's result at 208."""

    def __init__(self, site, inst):
        self.site, self.inst = site, inst
        self.mem = d.MemInst(bytearray(65536), "i32")
        self.heap = 8192
        self.opts = d.CanonicalOptions(async_=True, memory=self.mem, realloc=self.realloc)
        self.st, self.ft = d.StreamType(FS_DE), d.FutureType(FS_RES)
        self.set, self.imm = None, 0
        self.count = self.sumlen = self.sumbytes = 0
        self.inheap = 1
        self.kf = self.kd = self.kl = 0xff

    def realloc(self, args):
        op, os_, align, size = args
        n = u32(self.mem, 2048)
        if n < 64:
            at = 2052 + 16 * n
            for i, v in enumerate((op, os_, align, size)):
                self.mem.bytes[at + 4 * i:at + 4 * i + 4] = v.to_bytes(4, "little")
        self.mem.bytes[2048:2052] = (n + 1).to_bytes(4, "little")
        p = (self.heap + align - 1) & -align
        self.heap = p + size
        return [p]

    def call(self, name, f, *args):
        self.site["name"] = name
        return f(*args)

    def readdir(self, entries, final=None):
        self.mem.bytes[2048:2052] = bytes(4)
        return HostDir(self.inst, self.mem, entries, final)

    def await_(self, w, r):
        if r != d.BLOCKED:
            return r
        if self.set is None:
            [self.set] = self.call("waitable-set.new", d.canon_waitable_set_new)
        self.call("waitable.join", d.canon_waitable_join, w, self.set)
        self.call("waitable-set.wait", d.canon_waitable_set_wait, self.mem, self.set, 192)
        self.call("waitable.join", d.canon_waitable_join, w, 0)
        return u32(self.mem, 196)

    def read(self, hd, n):
        hd.before_read(n)
        [r] = self.call("stream.read", d.canon_stream_read, self.st, self.opts, hd.ri, 1024, n)
        self.imm = r & 0xff
        self.site["name"] = "the host's write"
        if r == d.BLOCKED:
            hd.after_blocked(n)
        else:
            hd.after_inline()
        return self.await_(hd.ri, r)

    def fold(self, k):
        b = self.mem.bytes
        for i in range(k):
            e = 1024 + 24 * i
            p, n = u32(self.mem, e + 16), u32(self.mem, e + 20)
            self.count += 1
            self.sumlen += n
            if p < 8192:
                self.inheap = 0
            self.sumbytes += sum(b[p:p + n])
            if n == 1:
                c = b[p]
                if c == 0x66:
                    self.kf = b[e]
                if c == 0x64:
                    self.kd = b[e]
                if c == 0x6c:
                    self.kl = b[e]

    def drain(self, hd, n, first=None):
        r = self.read(hd, n) if first is None else first
        reads = 0
        while True:
            reads += 1
            self.fold(r >> 4)
            if r & 0xf or reads >= 64:
                return reads
            r = self.read(hd, n)

    def res4(self, ret):
        return 0 if self.mem.bytes[ret] == 0 else 0x80 | self.mem.bytes[ret + 4]

    def close(self, hd):
        self.call("stream.drop-readable", d.canon_stream_drop_readable, self.st, hd.ri)
        hd.reader_dropped()
        [r] = self.call("future.read", d.canon_future_read, self.ft, self.opts, hd.fi, 208)
        self.await_(hd.fi, r)
        self.call("future.drop-readable", d.canon_future_drop_readable, self.ft, hd.fi)
        return self.res4(208)

    def log(self):
        n = min(u32(self.mem, 2048), 64)
        calls = [[u32(self.mem, 2052 + 16 * i + 4 * j) for j in range(4)] for i in range(n)]
        align = size = orig = 0
        for op, os_, al, sz in calls:
            align |= al
            size += sz
            orig |= op | os_
        return u32(self.mem, 2048), align, size, orig


def pack(b0, b1, b2, b3):
    return (b0 & 0xff) | (b1 & 0xff) << 8 | (b2 & 0xff) << 16 | b3 << 24


def fs_readdir_steps(row, g):
    """fs-readdir.wat's `run(row)`, step for step. The open-at bytes (empty's and file-fd's first) are the host's, not
    the CM layer's, so they are 0 here, wasmtime's ok."""
    t = FS_TREE
    if row == "empty":
        hd = g.readdir(t["empty"])
        b = g.read(hd, 8)
        c = g.imm
        g.drain(hd, 8, b)
        return pack(0, c, b, g.close(hd))
    if row == "one":
        hd = g.readdir(t["one"])
        b = g.read(hd, 8)
        a = pack(g.imm, b, g.mem.bytes[1024], u32(g.mem, 1044))
        if b & 0xf == 0:
            g.drain(hd, 8)
        g.close(hd)
        return a
    if row == "one-name":
        hd = g.readdir(t["one"])
        b = g.read(hd, 8)
        a = u32(g.mem, u32(g.mem, 1040))
        if b & 0xf == 0:
            g.drain(hd, 8)
        g.close(hd)
        return a
    if row == "one-drain":
        hd = g.readdir(t["one"])
        reads = g.drain(hd, 8)
        f = g.close(hd)
        return pack(g.count, reads, f, u32(g.mem, 2048))
    if row in ("many", "many-bytes"):
        hd = g.readdir(t["many"])
        reads = g.drain(hd, 8)
        f = g.close(hd)
        return pack(g.count, g.sumlen, reads, f) if row == "many" else g.sumbytes
    if row == "kinds":
        hd = g.readdir(t["kinds"])
        g.drain(hd, 8)
        g.close(hd)
        return pack(g.kf, g.kd, g.kl, g.count)
    if row == "names-realloc":
        hd = g.readdir(t["names"])
        g.drain(hd, 8)
        a, b, c, e = g.log()
        g.close(hd)
        return pack(a, b, c, e)
    if row == "names-content":
        hd = g.readdir(t["names"])
        g.drain(hd, 8)
        g.close(hd)
        return pack(g.sumlen, g.sumbytes, g.sumbytes >> 8, g.inheap)
    if row in ("one-at-a-time", "one-at-a-time-imm"):
        hd = g.readdir(t["three"])
        e = i = 0
        while True:
            b = g.read(hd, 1)
            c = b if row == "one-at-a-time" else g.imm
            e |= (c & 0xff) << (8 * i)
            i += 1
            if b & 0xf or i >= 4:
                break
        if b & 0xf == 0:
            g.drain(hd, 1)
        g.close(hd)
        return e
    if row == "batch":
        hd = g.readdir(t["three"])
        a = g.read(hd, 8)
        b = g.imm
        c = e = 0
        if a & 0xf == 0:
            c = g.read(hd, 8)
            e = g.imm
            if c & 0xf == 0:
                g.drain(hd, 8)
        g.close(hd)
        return pack(b, a, e, c)
    if row in ("file-fd", "no-read-flag"):
        # The flags are the host's: a directory opened with none is listed as `one` is.
        hd = g.readdir([], {"error": {"not-directory": None}}) if row == "file-fd" else g.readdir(t["one"])
        b = g.read(hd, 8)
        c = g.imm
        if b & 0xf == 0:
            g.drain(hd, 8)
        return pack(0, c, b, g.close(hd))
    if row == "read-zero":
        hd = g.readdir(t["three"])
        a = g.read(hd, 0)
        b = g.imm
        c = g.read(hd, 0)
        e = g.imm
        g.drain(hd, 8)
        g.close(hd)
        return pack(b, a, e, c)
    if row == "early-drop":
        hd = g.readdir(t["three"])
        b = g.read(hd, 1)
        c = g.imm
        return pack(c, b, g.close(hd), 0)
    if row == "writer-first":
        # Not a fixture row: the host offers its one entry before the guest reads, so the read is the second arriver
        # and copies inline. The pin's copy takes the event in the same step, with the writer still there, so an inline
        # return is COMPLETED with its progress, and the end is a second read's DROPPED. That is why DROPPED with
        # progress comes only to a read that parked (ADR 0134).
        hd = g.readdir(t["one"])
        hd.writer.copy(HostValues(FS_DE, [{"type": {"regular-file": None}, "name": ("a.txt", d.StringHint.UTF8, 5)}]))
        hd.pos = 1
        [a] = g.call("stream.read", d.canon_stream_read, g.st, g.opts, hd.ri, 1024, 8)
        hd.writer.get_pending_event()
        hd.end()
        [c] = g.call("stream.read", d.canon_stream_read, g.st, g.opts, hd.ri, 1024, 8)
        g.close(hd)
        return pack(a & 0xff, a, c & 0xff, c)
    raise AssertionError("no such row: " + row)


def fs_readdir(row):
    """A fs-readdir.wat row over FsGuest, its export async-typed and lifted sync as the WAT's is."""

    def body(out, site):
        store = d.Store()
        inst = d.ComponentInstance(store)
        g = FsGuest(site, inst)

        def run(args):
            v = fs_readdir_steps(row, g)
            site["name"] = "after the row"
            return [v & 0xffffffff]

        rft = d.FuncType([], [d.U32Type()], async_=True)
        run_fi = store.lift(run, rft, d.CanonicalOptions(), inst)
        run_to_resolution(store, run_fi, out)

    return body


# Each row with wasmtime 49.0.3's reading (fs-readdir.reading), and writer-first with none.
FS_READDIR_ROWS = [
    ("empty", "65792"),
    ("one", "84218367"),
    ("one-name", "2020879969"),
    ("one-drain", "16777473"),
    ("many", "69381"),
    ("many-bytes", "1495"),
    ("kinds", "50594309"),
    ("names-realloc", "9634052"),
    ("names-content", "20075155"),
    ("one-at-a-time", "17829904"),
    ("one-at-a-time-imm", "33554431"),
    ("batch", "12799"),
    ("file-fd", "2533425408"),
    ("no-read-flag", "1179392"),
    ("read-zero", "0"),
    ("early-drop", "4351"),
    ("writer-first", "no row"),
]


def task_return_early(row):
    """`task-return-early.wat` (E2-in-a, #1384), one row: a cross-component callee resolves its caller at task.return
    and runs on to its exit after it. The child's async `g(row)` and its sync `release` and `exited` share the four
    cells the fixture's child memory holds; the parent's async `go(row)` lowers `g`, reads its result when its subtask
    is RETURNED, asks `exited`, and packs result | state << 8 | exited-at-result << 12 | exited-at-end << 16. The row
    numbers and every return code are the fixture's."""

    def body(out, site):
        store = d.Store()
        U = d.U32Type()
        child = d.ComponentInstance(store)
        cm = {"released": 0, "exited": 0, "row": 0, "first": 0}

        def ret(v):
            d.canon_task_return([U], d.LiftOptions(), [v])

        def exit_():
            cm["exited"] = 1
            return [0]  # EXIT

        def g(args):
            cm["row"] = r = args[0]
            if r in (0, 2):
                ret(7)
                return [1]  # YIELD
            if r == 3:
                ret(7)
                site["name"] = "g's second task.return"
                ret(8)
                return exit_()
            if r == 4:
                site["name"] = "g's EXIT without task.return"
                return exit_()
            return [1]  # rows 1 and 5: YIELD

        def g_cb(args):
            r = cm["row"]
            if r == 2:
                site["name"] = "g's callback (unreachable)"
                d.trap()
            if r == 5:
                ret(7)
                return exit_()
            if r == 6:
                if args[0] == d.EventCode.TASK_CANCELLED:
                    ret(7)
                    return exit_()
                return [1]
            if r == 1 and not cm["first"]:
                cm["first"] = 1
                ret(7)
                return [1]
            if cm["released"]:
                return exit_()
            return [1]

        def release(args):
            cm["released"] = 1
            return []

        gft = d.FuncType([U], [U], async_=True)
        relft = d.FuncType([], [])
        exft = d.FuncType([], [U])
        g_fi = store.lift(g, gft, d.CanonicalOptions(async_=True, callback=g_cb), child)
        rel_fi = store.lift(release, relft, d.CanonicalOptions(), child)
        ex_fi = store.lift(lambda args: [cm["exited"]], exft, d.CanonicalOptions(), child)

        parent = d.ComponentInstance(store)
        pmem = d.MemInst(bytearray(65536), "i32")
        glow = store.lower(g_fi, gft, d.CanonicalOptions(async_=True, memory=pmem), parent)
        rellow = store.lower(rel_fi, relft, d.CanonicalOptions(), parent)
        exlow = store.lower(ex_fi, exft, d.CanonicalOptions(), parent)
        p = {"row": row, "state": 0, "at_result": 0, "phase": 0}

        def result():  # g's result is in hand
            [p["at_result"]] = exlow([])
            if p["row"] == 2:
                [s] = d.canon_waitable_set_new()
                return [2 | (s << 4)]  # WAIT on an empty set
            rellow([])
            p["phase"] = 1
            return [1]  # YIELD, then poll exited

        def cancel_poll(packed):  # row 6
            [c] = d.canon_subtask_cancel(True, packed >> 4)
            # The fixture polls without bound. Bounded here, reporting 0xdead0 where the fixture would spin, so a
            # spinning row cannot hold the GIL against the rest of the battery (run_to_resolution's reason).
            for _ in range(10000):
                if exlow([])[0]:
                    break
            else:
                ret(0xDEAD0)
                return [0]
            if c == 2:
                ret(u32(pmem, 0) | 0x1200)
                return [0]
            [s] = d.canon_waitable_set_new()
            d.canon_waitable_join(packed >> 4, s)
            p["phase"] = 2
            return [2 | (s << 4)]  # WAIT on g's subtask

        def go(args):
            [packed] = glow([args[0], 0])
            p["state"] = packed & 0xF
            if args[0] == 6:
                return cancel_poll(packed)
            if packed & 0xF == 2:
                return result()
            [s] = d.canon_waitable_set_new()
            d.canon_waitable_join(packed >> 4, s)
            return [2 | (s << 4)]  # WAIT on g's subtask

        def go_cb(args):
            _, _, p2 = args
            if p["phase"] == 2:  # row 6: g's subtask event
                if p2 != 2:
                    ret(0xBAD00 | p2)
                    return [0]
                ret(u32(pmem, 0) | 0x1200)
                return [0]
            if p["phase"] == 0:
                if p2 != 2:
                    ret(0xBAD00 | p2)
                    return [0]
                return result()
            [e] = exlow([])
            if e:
                ret(u32(pmem, 0) | (p["state"] << 8) | (p["at_result"] << 12) | 0x10000)
                return [0]
            return [1]

        go_fi = store.lift(go, gft, d.CanonicalOptions(async_=True, callback=go_cb), parent)
        run_to_resolution(store, go_fi, out, [row])

    return body


# Each row with wasmtime 49.0.3's reading (task-return-early.reading).
TASK_RETURN_EARLY_ROWS = [
    (0, "early", "66055"),
    (1, "later", "65799"),
    (2, "trap-after", "trap, unreachable"),
    (3, "twice", "trap, task.return or task.cancel called more than once"),
    (4, "no-return", "trap, async-lifted export failed to produce a result"),
    (5, "at-exit", "69895"),
    (6, "cancel-poll", "hang, its canceller spinning"),
]


def battery():
    """Every committed scenario, calibration first."""
    read("wait-runs-ready (calibration; wasmtime 49.0.2: 5)", wait_runs_ready)
    read("wait-runs-ready control (T never readied)", wait_runs_ready_control)
    read("trap-while-waiting (wasmtime 49.0.2: trap in t2)", trap_while_waiting(True))
    read("trap-while-waiting control (unreachable -> nop)", trap_while_waiting(False))
    read("nested-sync-unwind (T traps)", nested_sync_unwind(True))
    read("nested-sync-unwind control (T releases)", nested_sync_unwind(False))
    read("residual (#977; wasmtime 49.0.2: BUG)", residual(True))
    read("residual control (T2 does nothing)", residual(False))
    read("sync-wait-own-thread (#1005's admitted case; wasmtime 49.0.2: 7)", sync_wait_own_thread(True))
    read("sync-wait-own-thread control (T does not write)", sync_wait_own_thread(False))
    read("promote-implicit (#1012; wasmtime 49.0.2: 16)", promote_implicit(True))
    read("promote-implicit control (a never-readied U; wasmtime 49.0.2: 16)", promote_implicit(False))
    read("sync-wait-host-import (ADR 0102's gate-off row; wasmtime 49.0.2: trap)", sync_wait_host_import(False))
    read("sync-wait-host-import, eager control (wasmtime 49.0.2: 7)", sync_wait_host_import(True))
    read("cancel-wat's shape, sync canceller (wasmtime 49.0.2 harness: returned, 1 then 4)", cancel_other_instance(False))
    read("cancel-wat's shape, async canceller (control; wasmtime 49.0.2: 20)", cancel_other_instance(True))
    read("cancel, late child, sync canceller (wasmtime 49.0.2: trap)", cancel_other_instance(False, late=True))
    read("cancel, late child, async canceller (wasmtime 49.0.2: 20)", cancel_other_instance(True, late=True))
    read("future-self-copy (#1006, default path; wasmtime 49.0.2: 262151)", future_self_copy())
    read("poll-before-suspend (#1020, outside the class; wasmtime 49.0.2: 1)", poll_before_suspend(2000))
    read("host-event-later (#1020 mechanism (a): the lower's state)", host_event_later(False))
    read("host-event-later, sync cancel (#1020 mechanism (b))", host_event_later(True))
    read("first-segment-return (#1020 mechanism (c); wasmtime 49.0.3: 2)", first_segment_return())
    read("host-event-inline (#1020 mechanism (c): call-wat-parent's inline arm)", host_event_inline())
    read("reenter-after-suspend (the fence's re-entry; wasmtime 49.0.3: 8)", reenter_after_suspend())
    read("trap-then-call (#1040; wasmtime 49.0.3: call 1 trap, call 2 'cannot enter component instance')",
         trap_then_call(True))
    read("trap-then-call control (T returns)", trap_then_call(False))
    read("parked-threads-and-a-runner, N=4 (#771's sp5 shape)", parked_threads_and_a_runner(4, 1000))
    read("parked-threads-and-a-runner, N=1 (#771's h4 shape)", parked_threads_and_a_runner(1, 1000))
    read("parked-threads-and-a-runner control (never released; must HANG)", parked_threads_and_a_runner(4, 1000, False))
    read("future-write-then-read (#1325; wasmtime 49.0.3: (4294967295, 0, 7, 5, 2, 0, 2, 0))",
         future_rendezvous(True))
    read("future-write-then-read, sync write (#1325; wasmtime 49.0.3: hang)", future_rendezvous(True, sync_write=True))
    read("future-write-then-read-cancel (#1325; wasmtime 49.0.3: (4294967295, 0, 7, 51966, 0, 0, 2, 0))",
         future_rendezvous(True, cancel=True))
    read("future-write-then-read-bool (#1325; wasmtime 49.0.3: trap, non-numeric payload)",
         future_rendezvous(True, elem="bool"))
    read("future-read-then-write (#1325's control; wasmtime 49.0.3: (0, 4294967295, 7, 4, 1, 0, 2, 0))",
         future_rendezvous(False))
    for row, wt in FUTURE_DROP_CANCEL_ROWS:
        read("future-drop-cancel %s (#1362; wasmtime 49.0.3: %s)" % (row, wt), future_drop_cancel(row))
    for row, wt, steps in FUTURE_WRITE_AFTER_CANCEL_ROWS:
        read("future-write-after-cancel %s (#1353; wasmtime 49.0.3: %s)" % (row, wt), ends_row(steps))
    for row, wt, steps in FUTURE_STREAM_CHECKS_ROWS:
        read("future-stream-checks %s (#1364; wasmtime 49.0.3: %s)" % (row, wt), ends_row(steps))
    for row, wt, steps in FUTURE_TYPED_TRAPS_ROWS:
        read("future-typed-traps %s (#1282 item 1, #1364 item 4; wasmtime 49.0.3: %s)" % (row, wt), ends_row(steps))
    for row, wt, sync_typed, steps in FUTURE_SYNC_ROWS:
        read("future-sync %s (#1352; wasmtime 49.0.3: %s)" % (row, wt), ends_row(steps, sync_typed))
    for row, wt, slot in SYNC_FUTURE_OWN_THREAD_ROWS:
        read("sync-future-own-thread %s (#1352; wasmtime 49.0.3: %s)" % (row, wt), sync_future_own_thread(slot))
    for row, wt in HOST_STREAM_ARG_ROWS:
        read("host-stream-arg-kind %s (#1367; wasmtime 49.0.3: %s)" % (row, wt), host_stream_arg(row))
    for row, wt in FS_READDIR_ROWS:
        read("fs-readdir %s (#1374 E1b, ADR 0134's host; wasmtime 49.0.3: %s)" % (row, wt), fs_readdir(row))
    for row, name, wt in TASK_RETURN_EARLY_ROWS:
        read("task-return-early %s (#1384 E2-in-a; wasmtime 49.0.3: %s)" % (name, wt), task_return_early(row))


if __name__ == "__main__":
    import hashlib
    import platform

    with open(DEFINITIONS, "rb") as fh:
        digest = hashlib.sha256(fh.read()).hexdigest()
    label = os.environ.get("REFREAD_LABEL") or PIN
    print("# REFERENCE READING — definitions.py @ %s, not a wasmtime reading." % label)
    print("# definitions.py sha256 %s; Python %s (uv-managed)." % (digest, platform.python_version()))
    print("# Each line is the set of outcomes over DETERMINISTIC_PROFILE in {False, True} x seeds %s." % list(SEEDS))
    print("# HANG means no result and no trap within %.0fs." % BOUND_S)
    battery()
