#!/usr/bin/env python3
# Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
#
# Offline fixture generator for the Canonical ABI differential (ADR 0084, slice 2 / PR A).
#
# It drives the pinned component-model reference model (`definitions.py` @ fcdecfa3, vendored beside this
# script under gen/vendor/, gitignored) over every in-scope value type and case, and emits committed
# fixtures: for each case, the linear-memory byte image and realloc trace of a `store`, and the flat
# core-value sequence of a `lower_flat`. The fixtures are the oracle's reading; the Go codec's
# differential test compares to them with no Python in the loop (the wabt precedent — a live oracle as a
# licensed skip would be a CI dependency in disguise under BURROUGHS_NO_SKIP=1).
#
# Run offline, never in CI:  make canon-fixtures  (or: python3 gen.py > ../testdata/fixtures.json)
#
# uv is the fleet's only Python; run under it, on the interpreter the pin needs (it uses deferred annotations,
# so >= 3.14), stated exactly:  uv run --no-project --managed-python --python 3.14.8 python3 gen.py

import json
import os
import struct
import sys

PIN = "fcdecfa312c904f46546ab9bc68a686a5c4157f9"
sys.path.insert(0, os.path.join(os.path.dirname(__file__), "vendor"))

import definitions  # noqa: E402
from definitions import (  # noqa: E402
    BoolType, U8Type, U16Type, U32Type, U64Type, S8Type, S16Type, S32Type, S64Type,
    F32Type, F64Type, CharType, StringType, ListType, VariantType, ResultType,
    OwnType, BorrowType, TupleType, CaseType, RecordType, FieldType,
    FlagsType, EnumType, OptionType,
    MemInst, CanonicalOptions, ComponentInstance,
    LiftLowerContext, Store, store, load, lower_flat_values, flatten_types, align_to,
    alignment, elem_size, ResourceType, ResourceHandle, StringHint,
)

definitions.DETERMINISTIC_PROFILE = True

# A bump-allocating heap identical to run_tests.py's Heap, but logging every realloc call so the fixture
# records the allocations a type requires (Scott's PR-A spec). The Go codec's test harness uses the same
# bump semantics from the same initial state, so a recorded ptr is reproducible on the other side.
class TracingHeap:
    def __init__(self, size):
        self.memory = bytearray(size)
        self.last_alloc = 0
        self.calls = []

    def realloc(self, args):
        original_ptr, original_size, alignment, new_size = args
        if original_ptr != 0 and new_size < original_size:
            ret = align_to(original_ptr, alignment)
            self.calls.append({"args": args, "ret": ret})
            return [ret]
        ret = align_to(self.last_alloc, alignment)
        self.last_alloc = ret + new_size
        if self.last_alloc > len(self.memory):
            raise RuntimeError("heap exhausted")
        self.memory[ret:ret + original_size] = self.memory[original_ptr:original_ptr + original_size]
        self.calls.append({"args": list(args), "ret": ret})
        return [ret]


# Every fixture's context lowers: a `store` and a `lower_flat` write a value into the heap, which is the
# model's 'lower' direction (a context carries one since fcdecfa3, and `flatten_functype` reverses it for
# parameters). The direction is read only by `pass_rep_not_handle`, so it moves no non-borrow answer.
def mk_cx(heap, encoding="utf8"):
    opts = CanonicalOptions()
    opts.memory = MemInst(heap.memory, "i32")
    opts.string_encoding = encoding
    opts.realloc = heap.realloc
    opts.post_return = None
    opts.sync_task_return = False
    opts.async_ = False
    opts.callback = None
    return LiftLowerContext("lower", opts, ComponentInstance(Store()))


def trapping(f):
    """Run f inside a host Thread and return ("ok", f's value) or ("trap", None).

    The pin's `trap()` calls `current_instance().store.lock_down()` (upstream a25fc0b37), which needs a
    current Thread, so a model function that traps must be driven from inside one, as upstream's own
    `mk_host_func` drives host-side work. The host Thread's instance is a fresh one."""
    inst = ComponentInstance(Store())
    task = definitions.Task(definitions.FuncType([], []), CanonicalOptions(), inst, lambda: [], lambda _: None)
    res = {}

    def body():
        try:
            res["v"] = ("ok", f())
        except definitions.Trap:
            res["v"] = ("trap", None)
        return None  # the pin reads a Thread function's result as the Thread to switch to

    definitions.Thread(task, body).resume()
    return res["v"]


# The in-scope WIT-type mini-language, shared byte-for-byte with the Go side's fixture reader. A type
# outside this set has no builder here and none in the codec — the guest-driven scope, refused by name
# on both sides.
def build_type(spec):
    k = spec["kind"]
    match k:
        case "bool": return BoolType()
        case "u8": return U8Type()
        case "u16": return U16Type()
        case "u32": return U32Type()
        case "u64": return U64Type()
        case "s8": return S8Type()
        case "s16": return S16Type()
        case "s32": return S32Type()
        case "s64": return S64Type()
        case "f32": return F32Type()
        case "f64": return F64Type()
        case "char": return CharType()
        case "string": return StringType()
        case "list": return ListType(build_type(spec["elem"]))
        case "tuple": return TupleType([build_type(f) for f in spec["fields"]])
        # `record` is the BASE form and `tuple` despecializes to it (definitions.py:despecialize:"case TupleType(ts) : return RecordType([ FieldType(str(i)," maps
        # TupleType(ts) -> RecordType([FieldType(str(i), t) ...])), so a tuple case and a record case with
        # fields named "0", "1", ... must produce byte-identical readings. That equality is the point of
        # generating both rather than only the one the codec implements first.
        #
        # A field's key is "name" here and `label` in the model. Deliberately not renamed: `cases.json`
        # spells a field the way WIT does, and the mapping to the model's vocabulary belongs in this
        # function — which is the one place that already translates between the two.
        case "record":
            return RecordType([FieldType(f["name"], build_type(f["type"])) for f in spec["fields"]])
        case "variant":
            return VariantType([CaseType(c["name"], build_type(c["type"]) if c.get("type") else None)
                                for c in spec["cases"]])
        case "result":
            ok = build_type(spec["ok"]) if spec.get("ok") else None
            err = build_type(spec["err"]) if spec.get("err") else None
            return ResultType(ok, err)
        case "own": return OwnType(spec.get("rt", 0))
        case "borrow": return BorrowType(spec.get("rt", 0))
        # ADR 0116. `flags` is NOT despecialized by the model and has its own layout; `enum` and `option`
        # are, to variants (definitions.py:despecialize). Built as themselves so the model despecializes
        # them, rather than this script doing it and the reading describing a variant.
        case "flags": return FlagsType(list(spec["labels"]))
        case "enum": return EnumType(list(spec["labels"]))
        case "option": return OptionType(build_type(spec["elem"]))
    raise ValueError(f"unknown type kind {k!r}")


# A JSON value -> the reference model's Python value. Strings become the model's String tuple; variants
# and results become single-key dicts; own/borrow are the i32 handle (the codec differential is over the
# ABI representation, not resource-table semantics — those are PR B/C).
def build_value(spec, value):
    k = spec["kind"]
    if k in ("f32", "f64"):
        # A float case gives its IEEE bit pattern as a hex string, so a non-canonical NaN payload and a
        # negative zero survive to the model exactly. The model canonicalizes NaN on lower/lift.
        bits = int(value, 16)
        if k == "f32":
            return struct.unpack("<f", struct.pack("<I", bits))[0]
        return struct.unpack("<d", struct.pack("<Q", bits))[0]
    if k == "string":
        # The model's String is (str, hint, code units) since fcdecfa3, where it was (str, encoding,
        # tagged code units); a UTF-8 source's code units are its bytes either way.
        return (value, StringHint.UTF8, len(value.encode("utf-8")))
    if k == "list":
        return [build_value(spec["elem"], e) for e in value]
    if k in ("record", "tuple"):
        # The model's record value is a plain dict keyed by field LABEL — `store_record` reads
        # `v[f.label]` (definitions.py:store_record:"v[f.label]"). A tuple's labels are its indices as strings, which is what
        # despecialize produces, so the two share this arm and a tuple's JSON value stays a list.
        #
        # **Built by iterating the TYPE's fields, not the value's keys**, so field order comes from the
        # descriptor in exactly the way it will at the boundary. A JSON object preserves insertion order
        # in Python, but relying on that would make the fixture's layout depend on how someone typed the
        # case rather than on the declared type.
        if k == "tuple":
            return {str(i): build_value(f, value[i]) for i, f in enumerate(spec["fields"])}
        missing = [f["name"] for f in spec["fields"] if f["name"] not in value]
        if missing:
            raise ValueError(f"record case is missing field(s) {missing}")
        extra = [key for key in value if key not in {f["name"] for f in spec["fields"]}]
        if extra:
            # Loud rather than ignored: a typo'd field name would otherwise silently fall back to the
            # declared field being absent, and `store_record` would KeyError somewhere less legible.
            raise ValueError(f"record case has field(s) not in its type: {extra}")
        return {f["name"]: build_value(f["type"], value[f["name"]]) for f in spec["fields"]}
    if k == "variant":
        (name, payload), = value.items()
        c = next(c for c in spec["cases"] if c["name"] == name)
        return {name: build_value(c["type"], payload) if c.get("type") else None}
    if k == "result":
        (arm, payload), = value.items()
        sub = spec.get("ok") if arm == "ok" else spec.get("err")
        return {arm: build_value(sub, payload) if sub else None}
    if k == "flags":
        # The case lists the labels SET; the model's flags value is {label: bool} over every label
        # (definitions.py:pack_flags_into_int reads `v[l]` for each). A label not in the type is loud.
        unknown = [l for l in value if l not in spec["labels"]]
        if unknown:
            raise ValueError(f"flags case sets label(s) not in its type: {unknown}")
        return {l: (l in value) for l in spec["labels"]}
    if k == "enum":
        # An enum value is its despecialized variant's: {label: None}.
        if value not in spec["labels"]:
            raise ValueError(f"enum case label {value!r} is not in its type")
        return {value: None}
    if k == "option":
        # {"none": null} or {"some": v}, the despecialized variant's spelling.
        (arm, payload), = value.items()
        if arm == "none":
            return {"none": None}
        if arm != "some":
            raise ValueError(f"option case arm {arm!r} is neither none nor some")
        return {"some": build_value(spec["elem"], payload)}
    return value  # primitives, char (a 1-char str), own/borrow (an int)


def flat_to_bits(ty, val):
    if ty == "f32":
        return definitions.core_i32_reinterpret_f32(val)
    if ty == "f64":
        return definitions.core_i64_reinterpret_f64(val)
    return val


def emit(case):
    t = build_type(case["type"])
    v = build_value(case["type"], case["value"])

    store_heap = TracingHeap(case.get("heap_size", 64))
    scx = mk_cx(store_heap)
    # Reserve the value's own region first — as lower_flat_values' spill and a list element store do —
    # so a string/list's data reallocs land after the header rather than colliding with it at ptr 0.
    ptr = store_heap.realloc([0, 0, alignment(scx, t), elem_size(scx, t)])[0]
    store(scx, v, t, ptr)

    flat_heap = TracingHeap(case.get("heap_size", 64))
    fcx = mk_cx(flat_heap)
    flat_types = flatten_types(fcx, [t])
    flat_vals = lower_flat_values(fcx, 16, [v], [t])
    # Record a float flat slot as its IEEE bits, not the Python float: Go's == makes every NaN unequal
    # to itself, so the differential compares bit patterns (Scott's PR-A refinement 1).
    flat_vals = [flat_to_bits(ty, x) for ty, x in zip(flat_types, flat_vals)]

    return {
        "name": case["name"],
        "type": case["type"],
        "value": case["value"],
        "heap_size": case.get("heap_size", 64),
        "store": {
            "ptr": ptr,
            "memory_hex": store_heap.memory.hex(),
            "realloc": store_heap.calls,
            # The post-store handle table (empty for non-own types). The differential seeds the load
            # heap's table from this so lift_own can consume the handle a store put here — #728.
            "table": serialize_table(scx.inst.handles),
        },
        "flat": {
            "types": flat_types,
            "values": flat_vals,
            "memory_hex": flat_heap.memory.hex(),
            "realloc": flat_heap.calls,
            # The flat lowering's own handle table (empty for non-own), so lift-flat can consume it (#728).
            "table": serialize_table(fcx.inst.handles),
        },
    }


# Own-handle round-trip cases. A handle's value is a resource representation (an int); add_own adds an
# owned entry to the instance table and stores its index, lift_own consumes it. The borrow value path is
# PR B's (its lend accounting lives at the call scope), so no borrow round-trip here.
OWN_CASES = [
    {"name": "own-rep-42", "rt": 0, "rep": 42},
    {"name": "own-rep-zero", "rt": 0, "rep": 0},
    {"name": "own-rep-max", "rt": 0, "rep": 4294967295},
]


def serialize_table(tbl):
    out = []
    for i, h in enumerate(tbl.array):
        if h is not None and isinstance(h, ResourceHandle):
            out.append({"index": i, "rt": h.rt, "rep": h.rep_val, "own": h.own, "num_lends": h.num_lends})
    return out


def emit_own(c):
    heap = TracingHeap(64)
    cx = mk_cx(heap)
    # An int rt, as build_type uses for the result cases and as the Go codec uses (OwnType(int),
    # lift_own's int rt check) — so serialize_table's rt is a plain int the fixture can carry (#728).
    t = OwnType(c.get("rt", 0))
    ptr = heap.realloc([0, 0, alignment(cx, t), elem_size(cx, t)])[0]
    store(cx, c["rep"], t, ptr)  # store_own: add_own adds the owned handle, store its index
    idx = int.from_bytes(heap.memory[ptr:ptr + 4], "little")
    lower_table = serialize_table(cx.inst.handles)
    lifted = load(cx, ptr, t)  # lift_own: consume the handle, return the rep
    return {
        "name": c["name"], "rt": c.get("rt", 0), "rep": c["rep"],
        "lower": {"memory_hex": heap.memory.hex(), "index": idx, "table": lower_table, "realloc": heap.calls},
        "lift": {"rep": lifted, "table": serialize_table(cx.inst.handles)},
    }


def emit_shapes():
    heap = TracingHeap(64)
    cx = mk_cx(heap)
    rt = ResourceType(cx.inst, "i32")
    shapes = []
    for kind, t in (("own", OwnType(rt)), ("borrow", BorrowType(rt))):
        shapes.append({
            "kind": kind,
            "size": elem_size(cx, t),
            "align": alignment(cx, t),
            "flat": flatten_types(cx, [t]),
        })
    return shapes


# Async-lower cases (gate:async slice-1 2a-i-A): the async `canon lower`'s SYNC-RESOLVING arm. The oracle
# for the async-lower ABI — flat signature (params + a retptr), the packed return `[RETURNED]` when the
# callee resolves inline, and the result lowered to the retptr. Driven **model-faithfully**: the ambient
# `current_thread`/`current_instance` `canon_lower` requires (definitions.py:canon_lower:"thread = current_thread()") is established by the
# model's OWN construction — a sync outer export lifted through `Store.lift`/`invoke` (which builds the
# Task+Thread and resumes it), whose body drives the lower — never a stub that satisfies the lookup
# (#728's model-produced-state-only rule, first biting in the async tier). Bounded: one thread, no `tick`
# loop, since the outer lift is sync and the inner lower resolves inline.
ASYNC_LOWER_CASES = [
    {"name": "async-lower-u32-resolves-inline", "params": [{"kind": "u32"}], "result": {"kind": "u32"}, "args": [7], "ret_value": 107},
    {"name": "async-lower-empty-resolves-inline", "params": [], "result": None, "args": [], "ret_value": None},
    {"name": "async-lower-u64-resolves-inline", "params": [{"kind": "u64"}], "result": {"kind": "u64"}, "args": [42], "ret_value": 1000042},
]


def emit_async_lower(case):
    from definitions import FuncType, canon_lower, flatten_functype  # noqa: E402
    heap = TracingHeap(case.get("heap_size", 64))
    inst = ComponentInstance(Store())

    def mk_opts(async_):
        o = CanonicalOptions()
        o.memory = MemInst(heap.memory, "i32")
        o.string_encoding = "utf8"
        o.realloc = heap.realloc
        o.post_return = None
        o.sync_task_return = False
        o.async_ = async_
        o.callback = None
        return o

    ptypes = [(f"p{i}", build_type(p)) for i, p in enumerate(case["params"])]
    rtype = [build_type(case["result"])] if case["result"] is not None else []
    ft_inner = FuncType(ptypes, rtype, async_=True)
    opts_async = mk_opts(True)
    # The context `canon_lower` builds for itself (def:canon_lower:"cx = LiftLowerContext('lower', opts, thread.task.inst, subtask)").
    lcx = LiftLowerContext("lower", opts_async, inst)
    flat_ft = flatten_functype(lcx, ft_inner)

    rv = case["ret_value"]

    def callee_inner(on_start, on_resolve):
        on_start()                                   # lift the lower's params (model-produced)
        on_resolve([rv] if rv is not None else [])   # resolve INLINE
        return lambda: None                          # on_cancel

    captured = {}

    def outer_core(flat_args):
        core_lower = inst.store.lower(callee_inner, ft_inner, opts_async, inst)
        args = list(case["args"])
        retptr = None
        if rtype:  # async results land at a retptr appended to the flat params
            retptr = heap.realloc([0, 0, alignment(lcx, rtype[0]), elem_size(lcx, rtype[0])])[0]
            args = args + [retptr]
        ret = core_lower(args)
        captured["ret"] = [int(x) for x in ret]
        captured["retptr"] = retptr
        return []

    outer_ft = FuncType([], [], async_=False)
    inst.store.invoke(inst.store.lift(outer_core, outer_ft, mk_opts(False), inst),
                      lambda: [], lambda r: None)

    return {
        "name": case["name"],
        "flat_params": list(flat_ft.params),
        "flat_results": list(flat_ft.results),
        "args": list(case["args"]),                    # the lower's flat params (before the retptr)
        "result_kind": case["result"]["kind"] if case["result"] is not None else None,
        "ret_value": rv,                               # the value the callee resolved with, lowered at retptr
        "ret": captured["ret"],                        # the packed core return ([RETURNED]=2 inline)
        "retptr": captured["retptr"],
        "memory_hex": heap.memory.hex(),               # result lowered at retptr
        "realloc": heap.calls,
    }


# Async-lower BLOCKING-arm cases (gate:async slice-1 2a-i-B): the async `canon lower`'s arm taken when the
# callee does NOT resolve inline. Same driver as the sync-resolving arm (a sync outer lifted through
# `Store.lift`/`invoke`, whose own `canon_lift` resume loop self-drives — no concurrent task, confirming
# the slice-1 scope ruling from the model's side, #739), but the callee STARTS then DEFERS resolve, so at
# lower time `subtask.resolved()` is False and the blocking arm is taken: the subtask is registered
# (`subtaski`) and the packed return is `[state | (subtaski<<4)]` (not `[RETURNED]`). The guest then joins
# the subtask to a waitable set, the callee's progress is armed (the captured `on_resolve` — through the
# model's own `resolve`→`on_progress`→`set_pending_event`), and `waitable-set.wait` delivers the
# `(SUBTASK, subtaski, state)` event as two u32 at a ptr.
#
# DELIBERATE OMISSION, load-bearing — do NOT add an "unsatisfiable wait" / deadlock case here. Every case
# below pins the resolve-and-wake path, and the guest-caused-deadlock outcome is intentionally absent. The
# model's sync-lift driver answers that condition with `trap_if(not candidates)` (definitions.py:canon_lift:"trap_if(not candidates)")
# because an executable driver must terminate; contract H-4 deliberately DECLINES to arbitrate the same
# condition, making it a guest property with `Close`/fault as the only exits (Burroughs parks-and-hangs,
# does not trap — the "first hang" H-4 names; #739). The two answer different questions and neither is
# wrong. A future reader "completing" the battery with the missing trap case would be adding a defect: it
# would pin the model's trap as the expected outcome and make Burroughs' *compliant* hang read as a failure
# against its own oracle. The omission is the correct differential, not a gap.
ASYNC_LOWER_BLOCKING_CASES = [
    {"name": "async-lower-u32-blocks-then-resolves", "params": [{"kind": "u32"}], "result": {"kind": "u32"}, "args": [7], "ret_value": 107},
    {"name": "async-lower-empty-blocks-then-resolves", "params": [], "result": None, "args": [], "ret_value": None},
    {"name": "async-lower-u64-blocks-then-resolves", "params": [{"kind": "u64"}], "result": {"kind": "u64"}, "args": [42], "ret_value": 1000042},
]


def emit_async_lower_blocking(case):
    from definitions import (  # noqa: E402
        FuncType, flatten_functype,
        canon_waitable_set_new, canon_waitable_join, canon_waitable_set_wait,
    )
    heap = TracingHeap(case.get("heap_size", 64))
    inst = ComponentInstance(Store())

    def mk_opts(async_):
        o = CanonicalOptions()
        o.memory = MemInst(heap.memory, "i32")
        o.string_encoding = "utf8"
        o.realloc = heap.realloc
        o.post_return = None
        o.sync_task_return = False
        o.async_ = async_
        o.callback = None
        return o

    ptypes = [(f"p{i}", build_type(p)) for i, p in enumerate(case["params"])]
    rtype = [build_type(case["result"])] if case["result"] is not None else []
    ft_inner = FuncType(ptypes, rtype, async_=True)
    opts_async = mk_opts(True)
    lcx = LiftLowerContext("lower", opts_async, inst)  # as canon_lower builds it; see emit_async_lower
    flat_ft = flatten_functype(lcx, ft_inner)

    rv = case["ret_value"]
    cap = {}

    def callee_inner(on_start, on_resolve):
        on_start()                 # lift the lower's params -> STARTED (model-produced)
        cap["on_resolve"] = on_resolve  # DEFER: the blocking arm — do NOT resolve inline
        return lambda: None             # on_cancel

    def outer_core(flat_args):
        core_lower = inst.store.lower(callee_inner, ft_inner, opts_async, inst)
        args = list(case["args"])
        retptr = None
        if rtype:  # async results land at a retptr appended to the flat params
            retptr = heap.realloc([0, 0, alignment(lcx, rtype[0]), elem_size(lcx, rtype[0])])[0]
            args = args + [retptr]
        packed = core_lower(args)
        cap["packed"] = [int(x) for x in packed]
        cap["retptr"] = retptr
        subtaski = cap["packed"][0] >> 4
        cap["subtaski"] = subtaski
        cap["state_at_lower"] = cap["packed"][0] & 0xf   # STARTING=0 or STARTED=1
        # Join the parked subtask to a waitable set, arm its resolution (the callee's progress), then wait.
        wset_i = canon_waitable_set_new()[0]
        canon_waitable_join(subtaski, wset_i)
        cap["on_resolve"]([rv] if rv is not None else [])
        eventptr = heap.realloc([0, 0, 4, 8])[0]      # two u32: (p1=subtaski, p2=state)
        code = canon_waitable_set_wait(opts_async.memory, wset_i, eventptr)[0]
        cap["event_code"] = int(code)
        cap["eventptr"] = eventptr
        cap["event_p1"] = int.from_bytes(heap.memory[eventptr:eventptr + 4], "little")
        cap["event_p2"] = int.from_bytes(heap.memory[eventptr + 4:eventptr + 8], "little")
        return []

    outer_ft = FuncType([], [], async_=False)
    inst.store.invoke(inst.store.lift(outer_core, outer_ft, mk_opts(False), inst),
                      lambda: [], lambda r: None)

    return {
        "name": case["name"],
        "flat_params": list(flat_ft.params),
        "flat_results": list(flat_ft.results),
        "args": list(case["args"]),
        "result_kind": case["result"]["kind"] if case["result"] is not None else None,
        "ret_value": rv,
        "packed": cap["packed"],                # the blocking packed return [state | (subtaski<<4)]
        "subtaski": cap["subtaski"],
        "state_at_lower": cap["state_at_lower"],
        "retptr": cap["retptr"],
        "event_code": cap["event_code"],        # EventCode.SUBTASK = 1
        "event_ptr": cap["eventptr"],
        "event_p1": cap["event_p1"],            # subtaski
        "event_p2": cap["event_p2"],            # resolved state (RETURNED = 2)
        "memory_hex": heap.memory.hex(),        # result lowered at retptr + event stored at event_ptr
        "realloc": heap.calls,
    }


# Future.read cases (gate:async slice-1 increment 3, first slice — `future<T>` is the degenerate `stream<T>`
# in the CABI, so the shared copy substrate lands here on the single-value case). The oracle for the async
# `future.read` path: the read returns BLOCKED, the outcome is delivered as a `(FUTURE_READ, i, payload)`
# where the payload is the `CopyResult` the guest branches on (definitions.py:CopyResult COMPLETED=0/DROPPED=1/
# CANCELLED=2), and the readable end's STATE after differs by outcome. Driven model-faithfully with the same
# sync outer + waitable-set loop as the blocking-arm oracle: read async -> BLOCKED (pending), then the
# producer/cancel fires on the same task, then the event is retrieved.
#
# TWO read outcomes are pinned, and the OUTCOME SET IS PER-DIRECTION (found by running the model, not from
# the WIT surface): a pending future READ is only ever COMPLETED or CANCELLED. DROPPED is a future.*write*
# outcome — `shared.drop` notifies a pending write (a ReadableBuffer), and `WritableFutureEnd.drop` traps
# unless the writable end is already DONE, so a read can never be dropped. DROPPED is pinned when future.write
# lands, not here.
#
# CANCELLED is a DELIBERATE INCLUSION beyond the first slice's guest scope (contrast the deliberate OMISSION
# of the deadlock case in the async-lower blocking oracle): the #734 stdio guest binds `future.read`/`drop`
# but NOT `future.cancel-read`, so COMPLETED is its only reachable outcome. CANCELLED is pinned anyway to
# FORCE the codec's CopyResult encoding to DISTINGUISH the outcomes (payload 2, end state IDLE) rather than
# hardcode success (payload 0, end state DONE) — a success-only fixture is green against a codec that cannot
# tell a cancelled read from a completed one, and the end-state half of that (IDLE vs DONE) mis-routes the
# NEXT operation's trap-legality far from the cause. Do not prune it as unused; the inclusion is the guard.
FUTURE_READ_CASES = [
    {"name": "future-read-u32-completed", "value_type": {"kind": "u32"}, "outcome": "completed", "value": 107},
    {"name": "future-read-u32-cancelled", "value_type": {"kind": "u32"}, "outcome": "cancelled"},
]


# Context.get/set (gate:async increment 4, the first op the real guest hits — #739). Per-thread (per-agent)
# i32 storage of a fixed number of slots (definitions.py: thread.storage = [0,0], canon_context_get/set at
# def:canon_context_get and def:canon_context_set), get returning 0 for an unset slot and the stored value after a set, bounds i < len. No
# byte encoding — it is slot storage — so the pin is behavioral (roundtrip, unset-zero, slot count); it is
# pinned anyway, per the discipline that a fast iterate-to-green loop does not skip an op's model pin.
def emit_context_ops():
    from definitions import (  # noqa: E402
        FuncType, canon_context_get, canon_context_set,
    )
    heap = TracingHeap(64)
    inst = ComponentInstance(Store())

    def mk_opts(async_):
        o = CanonicalOptions()
        o.memory = MemInst(heap.memory, "i32")
        o.string_encoding = "utf8"
        o.realloc = heap.realloc
        o.post_return = None
        o.sync_task_return = False
        o.async_ = async_
        o.callback = None
        return o

    cap = {}

    def outer_core(_flat):
        from definitions import current_thread
        cap["slots"] = len(current_thread().storage)          # the fixed slot count (thread.storage init)
        cap["get0_unset"] = int(canon_context_get("i32", 0)[0])  # unset -> 0
        canon_context_set("i32", 0, 107)
        cap["get0_after_set"] = int(canon_context_get("i32", 0)[0])  # -> 107
        cap["get1_unset"] = int(canon_context_get("i32", 1)[0])  # a distinct slot stays 0
        return []

    inst.store.invoke(inst.store.lift(outer_core, FuncType([], [], async_=False), mk_opts(False), inst),
                      lambda: [], lambda r: None)
    return {
        "slots": cap["slots"],                 # number of per-agent context slots (bounds: i < slots)
        "get0_unset": cap["get0_unset"],        # get before any set -> 0
        "set_value": 107,
        "get0_after_set": cap["get0_after_set"],  # get slot 0 after set(0, 107) -> 107
        "get1_unset": cap["get1_unset"],        # slot 1 unaffected by writing slot 0 -> 0
    }


# Stream.new (gate:async increment 4). The first op that creates BOTH ends of a stream inside the guest —
# inverting every prior slice's host-provided end. definitions.py:canon_stream_new: it adds a ReadableStreamEnd and a
# WritableStreamEnd over one SharedStreamImpl and returns `ri | (wi<<32)`, both ends IDLE. In the real guest
# (p3async-hello) the guest keeps the writable end (stream.write) and hands the READABLE end to the host via
# a lowered write-via-stream(ri): the host reads ri, which — whichever side arrives second in the shared
# impl drives on_copy_done (def:End.copy) — drives the guest's write completion. So this is the first guest->host
# copy flow, and the write's on_copy_done is driven by the host's READ, not a direct completion (#739 note).
def emit_stream_new():
    from definitions import (  # noqa: E402
        U8Type, StreamType, FuncType, canon_stream_new,
    )
    heap = TracingHeap(64)
    inst = ComponentInstance(Store())

    def mk_opts(async_):
        o = CanonicalOptions()
        o.memory = MemInst(heap.memory, "i32")
        o.string_encoding = "utf8"
        o.realloc = heap.realloc
        o.post_return = None
        o.sync_task_return = False
        o.async_ = async_
        o.callback = None
        return o

    cap = {}

    def outer_core(_flat):
        packed = canon_stream_new(StreamType(U8Type()))[0]
        ri, wi = packed & 0xffffffff, packed >> 32
        cap["packed"] = packed
        cap["ri"] = ri
        cap["wi"] = wi
        cap["ri_state"] = inst.handles.get(ri).state.name
        cap["wi_state"] = inst.handles.get(wi).state.name
        return []

    inst.store.invoke(inst.store.lift(outer_core, FuncType([], [], async_=False), mk_opts(False), inst),
                      lambda: [], lambda r: None)
    return {
        "packed": cap["packed"],       # ri | (wi<<32) — the i64 the guest destructures
        "ri": cap["ri"],               # readable end (handed to the host in the guest->host flow)
        "wi": cap["wi"],               # writable end (the guest writes to it)
        "ri_state": cap["ri_state"],   # IDLE at creation
        "wi_state": cap["wi_state"],   # IDLE at creation
    }


def emit_future_read(case):
    from definitions import (  # noqa: E402
        FuncType, FutureType,
        canon_future_new, canon_future_read, canon_future_write, canon_future_cancel_read,
        canon_waitable_set_new, canon_waitable_join, canon_waitable_set_wait,
    )
    heap = TracingHeap(case.get("heap_size", 256))
    inst = ComponentInstance(Store())

    def mk_opts(async_):
        o = CanonicalOptions()
        o.memory = MemInst(heap.memory, "i32")
        o.string_encoding = "utf8"
        o.realloc = heap.realloc
        o.post_return = None
        o.sync_task_return = False
        o.async_ = async_
        o.callback = None
        return o

    t = build_type(case["value_type"])
    future_t = FutureType(t)
    cap = {}

    def outer_core(_flat):
        packed = canon_future_new(future_t)[0]
        ri, wi = packed & 0xffffffff, packed >> 32
        tcx = mk_cx(heap)
        dstptr = heap.realloc([0, 0, alignment(tcx, t), elem_size(tcx, t)])[0]
        cap["read_ret"] = [int(x) for x in canon_future_read(future_t, mk_opts(True), ri, dstptr)]
        if case["outcome"] == "completed":
            wset = canon_waitable_set_new()[0]
            canon_waitable_join(ri, wset)
            srcptr = heap.realloc([0, 0, alignment(tcx, t), elem_size(tcx, t)])[0]
            store(mk_cx(heap), case["value"], t, srcptr)
            canon_future_write(future_t, mk_opts(True), wi, srcptr)
            evptr = heap.realloc([0, 0, 4, 8])[0]
            cap["event_code"] = int(canon_waitable_set_wait(mk_opts(True).memory, wset, evptr)[0])
            cap["event_p1"] = int.from_bytes(heap.memory[evptr:evptr + 4], "little")
            cap["payload"] = int.from_bytes(heap.memory[evptr + 4:evptr + 8], "little")
            cap["dst_val"] = int.from_bytes(heap.memory[dstptr:dstptr + int(elem_size(tcx, t))], "little")
        else:  # cancelled: cancel-read returns the CANCELLED payload directly (it consumes the event)
            cap["payload"] = int(canon_future_cancel_read(future_t, False, ri)[0])
        cap["ri"] = ri
        cap["ri_state"] = inst.handles.get(ri).state.name
        return []

    inst.store.invoke(inst.store.lift(outer_core, FuncType([], [], async_=False), mk_opts(False), inst),
                      lambda: [], lambda r: None)

    return {
        "name": case["name"],
        "value_type": case["value_type"]["kind"],
        "outcome": case["outcome"],
        "read_ret": cap["read_ret"],                 # [BLOCKED] = [0xffffffff] — the async read parks
        "subtaski": cap["ri"],                        # the readable end's handle index
        "event_code": cap.get("event_code"),         # EventCode.FUTURE_READ = 4 (completed path only)
        "event_p1": cap.get("event_p1"),              # the end index in the delivered event
        "payload": cap["payload"],                    # CopyResult: COMPLETED=0 / CANCELLED=2
        "ri_state": cap["ri_state"],                  # DONE (completed) vs IDLE (cancelled) — the second guard
        "value": case.get("value"),
        "dst_val": cap.get("dst_val"),                # the copied value at the read ptr (completed only)
        "memory_hex": heap.memory.hex(),
        "realloc": heap.calls,
    }


# Stream.write cases (gate:async increment 3, stream write-side slice). `stream_copy` is `future_copy`
# generalized to n elements with PROGRESS: the write event packs `result | (progress<<4)` (def:StreamEnd.notify.stream_event:"packed_result = result | (progress << 4)"), not a
# bare CopyResult. That is the hazard stream adds — a guest reading only the low bits is right on a full copy
# and WRONG on a partial one — so a partial case (a consumer taking fewer elements than offered) is pinned
# beside the full one, the same class as the empty-list realloc and the variant discriminant. DROPPED lands
# here (the write side's outcome future.read could not reach) with its end state, as COMPLETED/CANCELLED did
# for the read. Unlike future, a COMPLETED stream write leaves the end IDLE (open for more); only DROPPED is
# DONE. Driven model-faithfully: an async write of n elements parks (BLOCKED); a reader consumes n (full) or
# m<n (partial), or the readable end drops (DROPPED); waitable-set.wait delivers the STREAM_WRITE event. The
# reader is the model's own stream.read producing the state — NOT a claim the engine binds stream.read (the
# guest binds only the write side; stream.read is refused by name in the Go slice).
STREAM_WRITE_CASES = [
    {"name": "stream-write-u8-full-completed", "outcome": "full", "n": 4},
    {"name": "stream-write-u8-partial-progress", "outcome": "partial", "n": 4, "m": 2},
    {"name": "stream-write-u8-dropped", "outcome": "dropped", "n": 4},
]

# The host-arrives-first orderings — the real p3async-hello flow, where the host's read
# on the readable end (via a lowered write-via-stream) pends BEFORE the guest issues its
# stream.write on the writable end. Here the guest's write is the SECOND arriver: it drives
# the copy and completes INLINE (returns the packed payload directly, not BLOCKED, and arms
# no waitable event) — the mirror-image of STREAM_WRITE_CASES, which drive guest-first.
# read_n / write_n differ deliberately: progress is min(read_n, write_n) in every row, so
# the under-read (2/4) and over-read (4/2) rows together prove it is the minimum and not
# "the pending side's remaining" (the question the guest-first cases cannot answer).
STREAM_HOSTFIRST_CASES = [
    {"name": "stream-hostfirst-u8-full", "read_n": 4, "write_n": 4},
    {"name": "stream-hostfirst-u8-under-read", "read_n": 2, "write_n": 4},
    {"name": "stream-hostfirst-u8-over-read", "read_n": 4, "write_n": 2},
]


def emit_stream_write(case):
    from definitions import (  # noqa: E402
        U8Type, StreamType, FuncType,
        canon_stream_new, canon_stream_write, canon_stream_read, canon_stream_drop_readable,
        canon_waitable_set_new, canon_waitable_join, canon_waitable_set_wait,
    )
    heap = TracingHeap(case.get("heap_size", 256))
    inst = ComponentInstance(Store())

    def mk_opts(async_):
        o = CanonicalOptions()
        o.memory = MemInst(heap.memory, "i32")
        o.string_encoding = "utf8"
        o.realloc = heap.realloc
        o.post_return = None
        o.sync_task_return = False
        o.async_ = async_
        o.callback = None
        return o

    st = StreamType(U8Type())
    n = case["n"]
    cap = {}

    def outer_core(_flat):
        packed = canon_stream_new(st)[0]
        ri, wi = packed & 0xffffffff, packed >> 32
        srcptr = heap.realloc([0, 0, 1, n])[0]
        for k in range(n):
            heap.memory[srcptr + k] = 65 + k  # "ABCD…" — the bytes the guest writes
        cap["write_ret"] = [int(x) for x in canon_stream_write(st, mk_opts(True), wi, srcptr, n)]
        wset = canon_waitable_set_new()[0]
        canon_waitable_join(wi, wset)
        if case["outcome"] == "full":
            dst = heap.realloc([0, 0, 1, n])[0]
            canon_stream_read(st, mk_opts(True), ri, dst, n)
        elif case["outcome"] == "partial":
            dst = heap.realloc([0, 0, 1, case["m"]])[0]
            canon_stream_read(st, mk_opts(True), ri, dst, case["m"])
        elif case["outcome"] == "dropped":
            canon_stream_drop_readable(st, ri)
        evptr = heap.realloc([0, 0, 4, 8])[0]
        cap["event_code"] = int(canon_waitable_set_wait(mk_opts(True).memory, wset, evptr)[0])
        cap["event_p1"] = int.from_bytes(heap.memory[evptr:evptr + 4], "little")
        cap["packed"] = int.from_bytes(heap.memory[evptr + 4:evptr + 8], "little")
        cap["wi"] = wi
        cap["wi_state"] = inst.handles.get(wi).state.name
        return []

    inst.store.invoke(inst.store.lift(outer_core, FuncType([], [], async_=False), mk_opts(False), inst),
                      lambda: [], lambda r: None)

    packed = cap["packed"]
    return {
        "name": case["name"],
        "outcome": case["outcome"],
        "n": n,
        "m": case.get("m"),
        "write_ret": cap["write_ret"],            # [BLOCKED] — the async write parks
        "wi": cap["wi"],                           # the writable end's handle index
        "event_code": cap["event_code"],           # EventCode.STREAM_WRITE = 3
        "event_p1": cap["event_p1"],               # the end index in the delivered event
        "packed": packed,                          # result | (progress<<4)
        "result": packed & 0xf,                    # CopyResult: COMPLETED=0 / DROPPED=1
        "progress": packed >> 4,                   # elements copied — the low-bits-only hazard
        "wi_state": cap["wi_state"],               # IDLE (completed, open) vs DONE (dropped) — the 2nd guard
        "memory_hex": heap.memory.hex(),
        "realloc": heap.calls,
    }


def emit_stream_hostfirst(case):
    from definitions import (  # noqa: E402
        U8Type, StreamType, FuncType,
        canon_stream_new, canon_stream_write, canon_stream_read,
    )
    heap = TracingHeap(case.get("heap_size", 256))
    inst = ComponentInstance(Store())

    def mk_opts(async_):
        o = CanonicalOptions()
        o.memory = MemInst(heap.memory, "i32")
        o.string_encoding = "utf8"
        o.realloc = heap.realloc
        o.post_return = None
        o.sync_task_return = False
        o.async_ = async_
        o.callback = None
        return o

    st = StreamType(U8Type())
    read_n, write_n = case["read_n"], case["write_n"]
    cap = {}

    def outer_core(_flat):
        packed = canon_stream_new(st)[0]
        ri, wi = packed & 0xffffffff, packed >> 32
        # The host reads FIRST — it pends (no writer yet), returning BLOCKED.
        dst = heap.realloc([0, 0, 1, read_n])[0]
        cap["read_ret"] = [int(x) for x in canon_stream_read(st, mk_opts(True), ri, dst, read_n)]
        # The guest writes SECOND — it drives the copy against the pending read and completes
        # inline, returning the packed payload directly (no BLOCKED, no waitable event).
        src = heap.realloc([0, 0, 1, write_n])[0]
        for k in range(write_n):
            heap.memory[src + k] = 65 + k  # "AB…" — the bytes the guest writes
        cap["write_ret"] = [int(x) for x in canon_stream_write(st, mk_opts(True), wi, src, write_n)]
        cap["wi_state"] = inst.handles.get(wi).state.name
        cap["ri_state"] = inst.handles.get(ri).state.name
        cap["read_got"] = list(heap.memory[dst:dst + read_n])
        return []

    inst.store.invoke(inst.store.lift(outer_core, FuncType([], [], async_=False), mk_opts(False), inst),
                      lambda: [], lambda r: None)

    packed = cap["write_ret"][0]
    return {
        "name": case["name"],
        "read_n": read_n,
        "write_n": write_n,
        "read_ret": cap["read_ret"],       # [BLOCKED] — the host read parks (no writer yet)
        "write_ret": cap["write_ret"],     # [result | progress<<4] INLINE — no event, no BLOCKED
        "packed": packed,
        "result": packed & 0xf,            # CopyResult: COMPLETED=0
        "progress": packed >> 4,           # min(read_n, write_n) — the smaller side bounds it
        "wi_state": cap["wi_state"],       # IDLE — the write completed (open, reusable)
        "ri_state": cap["ri_state"],       # COPYING — the read is still open (under-read leaves it so)
        "read_got": cap["read_got"],       # the bytes that landed in the host's buffer
        "memory_hex": heap.memory.hex(),
        "realloc": heap.calls,
    }


def emit_waitable_set_poll():
    from definitions import (  # noqa: E402
        FuncType, MemInst, canon_waitable_set_new, canon_waitable_set_poll,
    )
    heap = TracingHeap(64)
    inst = ComponentInstance(Store())

    def mk_opts(async_):
        o = CanonicalOptions()
        o.memory = MemInst(heap.memory, "i32")
        o.string_encoding = "utf8"
        o.realloc = heap.realloc
        o.post_return = None
        o.sync_task_return = False
        o.async_ = async_
        o.callback = None
        return o

    cap = {}

    def outer_core(_flat):
        # poll is wait minus the park (WaitableSet.poll, def:WaitableSet.poll): an empty set returns (NONE, 0, 0)
        # WITHOUT blocking, through the SAME has_pending_event/get_pending_event path wait uses (no second
        # readiness notion). The ready case — poll delivering the same event a wait would — is covered by the
        # mixed-kind witness across all four kinds (Go), whose resolved waitables genuinely arm the event; a
        # bare Subtask here has the right state but no armed pending event, so it is not pinned from this path.
        wset = canon_waitable_set_new()[0]
        empty_ptr = heap.realloc([0, 0, 4, 8])[0]
        cap["empty_code"] = int(canon_waitable_set_poll(mk_opts(True).memory, wset, empty_ptr)[0])
        cap["empty_p1"] = int.from_bytes(heap.memory[empty_ptr:empty_ptr + 4], "little")
        cap["empty_p2"] = int.from_bytes(heap.memory[empty_ptr + 4:empty_ptr + 8], "little")
        return []

    inst.store.invoke(inst.store.lift(outer_core, FuncType([], [], async_=False), mk_opts(False), inst),
                      lambda: [], lambda r: None)
    return {
        "empty_code": cap["empty_code"],   # EventCode.NONE = 0 — nothing ready, no park
        "empty_p1": cap["empty_p1"],       # 0
        "empty_p2": cap["empty_p2"],       # 0
    }


def emit_callback_result():
    from definitions import CallbackCode, unpack_callback_result, Trap  # noqa: E402
    # The stackless async-lift callback ABI (canon_lift def:canon_lift.thread_func:"[packed] = call_and_trap_on_throw(callee, flat_args)"): after the initial callee call and on
    # every re-entry, the callback returns a PACKED i32 the scheduler dispatches on — code = packed & 0xf,
    # waitable_set_index = packed >> 4 (unpack_callback_result def:unpack_callback_result), and code > MAX traps. EVERY code
    # is pinned, not just the happy-path EXIT, because the code is exactly what distinguishes "done" from
    # "waiting on set si" from "yield": a success-only pin is green against a scheduler that cannot tell them
    # apart, which is the mis-route shape this tier has caught three times. The trap on an out-of-range code is
    # pinned too — it is the guard a dispatch that masks instead of range-checks would skip.
    def unpack(packed):
        kind, v = trapping(lambda: unpack_callback_result(packed))
        if kind == "trap":
            return {"packed": packed, "traps": True}
        code, si = v
        return {"packed": packed, "code": int(code), "si": si}

    return {
        "codes": {
            "EXIT": int(CallbackCode.EXIT),    # 0 — task resolved (the guest's run happy path)
            "YIELD": int(CallbackCode.YIELD),  # 1 — cooperative yield, no set
            "WAIT": int(CallbackCode.WAIT),    # 2 — waiting on waitable set `si`
            "MAX": int(CallbackCode.MAX),      # 2 — codes above this trap
        },
        "unpacks": [
            unpack(0),               # EXIT, si 0 — done
            unpack(1),               # YIELD, si 0
            unpack(2),               # WAIT, si 0
            unpack(2 | (1 << 4)),    # WAIT, si 1 — code and set index must not swap (packed 0x12)
            unpack(1 | (2 << 4)),    # YIELD, si 2 (packed 0x21)
            unpack(0 | (5 << 4)),    # EXIT, si 5 — decode is uniform; si is present though EXIT ignores it
            unpack(3),               # code 3 > MAX -> trap
            unpack(0xf),             # code 15 > MAX -> trap
        ],
    }


def emit_async_lift_loop():
    # Re-entry-state pin for the stackless async-lift callback loop (canon_lift def:canon_lift). Drives the REAL
    # model loop through TWO WAIT cycles (WAIT -> event -> WAIT -> event -> EXIT), not a single
    # park-and-finish, so it catches a loop that loses state between re-entries and recovers to the right final
    # answer (Scott's caution). The pinned invariants are SCHEDULE-INDEPENDENT: event ORDER over a two-member
    # set is non-deterministic in both the model's random.shuffle and the engine's goroutine scheduler, so an
    # order pin would over-constrain the engine. Pinned: both armed events delivered (multiset), the task's
    # context surviving re-entry (set in cycle 1, read in cycle 2), the SAME set used across cycles, the cycle
    # count, and the resolved result. random is seeded only to make the model run reproducible.
    #
    # DELIBERATE OMISSION (do not "tighten"): the event ORDER is not pinned, and adding an order assertion
    # here would be adding a defect, not tightening the test. `random.shuffle` over a set's members (def:WaitableSet.get_pending_event:"random.shuffle(self.elems)")
    # means order is a property of the model's RNG, not of either implementation, so an order pin would encode
    # that RNG as a requirement and fail a goroutine-scheduled engine that delivers the same events in a
    # different order. The non-vacuity guard (TestAsyncLiftLoopPinExercisesReentryState) is what keeps
    # "multiset" from becoming "anything". (Same shape as the blocking oracle's deliberate-omission note.)
    import random as _random  # noqa: E402
    from definitions import (  # noqa: E402
        FuncType, MemInst, Waitable, EventCode, current_thread,
        canon_waitable_set_new, canon_context_set, canon_context_get, canon_task_return,
    )
    _random.seed(0)
    heap = TracingHeap(64)
    inst = ComponentInstance(Store())

    def mk_opts(async_, callback=None):
        o = CanonicalOptions()
        o.memory = MemInst(heap.memory, "i32")
        o.string_encoding = "utf8"
        o.realloc = heap.realloc
        o.post_return = None
        o.sync_task_return = False
        o.async_ = async_
        o.callback = callback
        return o

    WAIT, EXIT, RESULT = 2, 0, 0xABC
    u32t = build_type({"kind": "u32"})
    cap = {"events": [], "si_each": [], "ctx_readback": None, "cycles": 0, "si": None, "resolved": None}
    hold = {}

    def callee_core(_flat_args):
        cap["si_each"].append(cap["si"])
        return [WAIT | (cap["si"] << 4)]  # initial park -> first WAIT

    def callback_core(args):  # args = [event_code, p1, p2]
        cap["events"].append([int(args[0]), int(args[1]), int(args[2])])
        n = cap["cycles"]
        cap["cycles"] += 1
        cap["si_each"].append(cap["si"])
        if n == 0:
            canon_context_set("i32", 0, 0x5151)   # set context in cycle 1
            return [WAIT | (cap["si"] << 4)]       # park again -> second WAIT
        cap["ctx_readback"] = int(canon_context_get("i32", 0)[0])  # read in cycle 2 what cycle 1 set
        canon_task_return([u32t], hold["opts"], [RESULT])
        return [EXIT]

    def outer_core(_flat):
        si = canon_waitable_set_new()[0]
        cap["si"] = si
        wset = inst.handles.get(si)
        for (p1, p2) in [(11, 22), (33, 44)]:       # arm two events on the set
            w = Waitable()
            w.set_pending_event((lambda a=p1, b=p2: (EventCode.SUBTASK, a, b)))
            w.join(wset)
        eopts = mk_opts(True, callback=callback_core)
        hold["opts"] = eopts
        export = inst.store.lift(callee_core, FuncType([], [u32t], async_=True), eopts, inst)
        done = {}
        inst.store.invoke(export, lambda: [], lambda r: done.setdefault("r", r))
        current_thread().wait_until(lambda: "r" in done)  # park; the pump drives the export's WAIT cycles
        cap["resolved"] = done["r"]
        return []

    inst.store.invoke(inst.store.lift(outer_core, FuncType([], [], async_=False), mk_opts(False), inst),
                      lambda: [], lambda r: None)

    events_sorted = sorted(cap["events"], key=lambda e: (e[1], e[2]))
    return {
        "cycles": cap["cycles"],                         # 2 — two WAIT re-entries before EXIT
        "events_multiset": events_sorted,                # both armed events, order-independent
        "ctx_readback": cap["ctx_readback"],             # 0x5151 — context set in cycle 1 survived to cycle 2
        "ctx_written": 0x5151,
        "same_set_each_cycle": len(set(cap["si_each"])) == 1,  # the set survived every re-entry
        "resolved": [int(v.v) if hasattr(v, "v") else int(v) for v in (cap["resolved"] or [])],
        "result_expected": RESULT,
    }


def emit_subtask_drop():
    from definitions import Subtask, Trap  # noqa: E402
    S = Subtask.State

    # Subtask.drop traps unless the subtask is resolve-delivered (def:Subtask.drop). Driven by calling the model's
    # drop() directly across (state, delivered) — resolve_delivered() == (lenders is None), which
    # deliver_resolve sets. The two CANCELLED terminal states (new since subtask.cancel landed) are included
    # as inputs to confirm they behave exactly as RETURNED: drop OK once delivered, trap while undelivered.
    # (delivered=True with an unresolved state is impossible — the model's own invariant — so it is omitted.)
    def drop_result(state, delivered):
        s = Subtask()
        s.state = state
        s.lenders = None if delivered else []
        return trapping(s.drop)[0]

    resolved_states = {
        "returned": S.RETURNED,
        "cancelled_before_started": S.CANCELLED_BEFORE_STARTED,
        "cancelled_before_returned": S.CANCELLED_BEFORE_RETURNED,
    }
    matrix = {name: {"delivered": drop_result(st, True), "undelivered": drop_result(st, False)}
              for name, st in resolved_states.items()}
    # Unresolved subtasks can never be delivered, so they only have an undelivered (trap) row.
    matrix["starting_undelivered"] = drop_result(S.STARTING, False)
    matrix["started_undelivered"] = drop_result(S.STARTED, False)
    return matrix


def emit_subtask_cancel():
    from definitions import (  # noqa: E402
        FuncType, MemInst, canon_subtask_cancel,
    )

    # `cancel_async` is `canon_subtask_cancel`'s FIRST argument, and it was hard-coded True until grave
    # #892. That mattered because the model branches on it (def:canon_subtask_cancel): the sync form WAITS for the
    # cancellation to resolve and only the async form yields and may return BLOCKED. So every row this
    # generator produced was the async arm, and **the oracle had the same blind spot as the engine** --
    # which is why no fixture comparison could ever have caught the conflation. Parameterised here so
    # the sync arm has a reference reading at all.
    def drive(call_on_start, inline_resolve, cancel_async=True):
        heap = TracingHeap(64)
        inst = ComponentInstance(Store())
        cap = {}

        def mk_opts(async_):
            o = CanonicalOptions()
            o.memory = MemInst(heap.memory, "i32")
            o.string_encoding = "utf8"
            o.realloc = heap.realloc
            o.post_return = None
            o.sync_task_return = False
            o.async_ = async_
            o.callback = None
            return o

        ft = FuncType([], [], async_=True)
        oa = mk_opts(True)

        def callee(on_start, on_resolve):
            if call_on_start:
                on_start()  # STARTING -> STARTED

            def on_cancel():
                if inline_resolve:
                    on_resolve(None)  # the callee observes cancellation and resolves as CANCELLED

            return on_cancel

        def outer_core(_flat):
            core_lower = inst.store.lower(callee, ft, oa, inst)
            packed = [int(x) for x in core_lower([])]
            subtaski = packed[0] >> 4
            cap["state_at_lower"] = packed[0] & 0xf
            cap["cancel_ret"] = [int(x) for x in canon_subtask_cancel(cancel_async, subtaski)]
            return []

        inst.store.invoke(inst.store.lift(outer_core, FuncType([], [], async_=False), mk_opts(False), inst),
                          lambda: [], lambda r: None)
        return cap

    started = drive(True, True)    # STARTED, callee resolves on cancel -> CANCELLED_BEFORE_RETURNED
    starting = drive(False, True)  # STARTING, callee resolves on cancel -> CANCELLED_BEFORE_STARTED
    async_ = drive(True, False)    # ASYNC, callee does NOT resolve -> yield -> BLOCKED

    # The SYNC arm, which had no row at all until grave #892. A callee that resolves during the cancel
    # gives the same answer either way -- which is exactly why the conflation was invisible: every row
    # that existed was one the two forms agree on, plus one the sync form cannot produce.
    sync_started = drive(True, True, cancel_async=False)
    sync_starting = drive(False, True, cancel_async=False)

    # **There is deliberately no sync + non-resolving row, and its absence is a reference fact rather
    # than a gap.** With `async_=False` and a callee that never resolves, the model reaches
    # `thread.wait_until(subtask.resolved)` with nothing able to resolve it, so the driving loop's
    # `trap_if(not candidates)` fires: the model's answer is a TRAP, not a status. It is not recorded as
    # a fixture row because a trap is not a return value, and asserting "it raised" against a generator
    # that raises for several reasons would be a row with no subject.
    return {
        # subtask.cancel returns the terminal state (Subtask.State), chosen by whether the subtask had
        # STARTED. BLOCKED is the ASYNC form's answer when the callee did not resolve during the cancel;
        # the sync form waits instead (def:canon_subtask_cancel), which is the distinction grave #892 is about.
        #
        # The `async_cancel_ret` name predates that finding and is kept: it was accurate about which arm
        # it recorded, and renaming a committed fixture key would break the comparison it exists for.
        "started_cancel_ret": started["cancel_ret"],     # [4] CANCELLED_BEFORE_RETURNED
        "started_state_at_lower": started["state_at_lower"],   # 1 (STARTED)
        "starting_cancel_ret": starting["cancel_ret"],   # [3] CANCELLED_BEFORE_STARTED
        "starting_state_at_lower": starting["state_at_lower"],  # 0 (STARTING)
        "async_cancel_ret": async_["cancel_ret"],        # [BLOCKED] — ASYNC form, callee did not resolve
        # The sync form's rows (grave #892). Expected equal to the two above — recorded anyway, because
        # "the two forms agree here" is a fact the fixture should assert rather than one a reader assumes.
        "sync_started_cancel_ret": sync_started["cancel_ret"],
        "sync_starting_cancel_ret": sync_starting["cancel_ret"],
    }


def emit_stream_cancel_read():
    from definitions import (  # noqa: E402
        U8Type, StreamType, FuncType,
        canon_stream_new, canon_stream_read, canon_stream_cancel_read,
    )
    heap = TracingHeap(128)
    inst = ComponentInstance(Store())

    def mk_opts(async_):
        o = CanonicalOptions()
        o.memory = MemInst(heap.memory, "i32")
        o.string_encoding = "utf8"
        o.realloc = heap.realloc
        o.post_return = None
        o.sync_task_return = False
        o.async_ = async_
        o.callback = None
        return o

    st = StreamType(U8Type())
    cap = {}

    def outer_core(_flat):
        packed = canon_stream_new(st)[0]
        ri = packed & 0xffffffff
        dst = heap.realloc([0, 0, 1, 4])[0]
        cap["read_ret"] = [int(x) for x in canon_stream_read(st, mk_opts(True), ri, dst, 4)]  # pends -> COPYING
        cap["cancel_ret"] = [int(x) for x in canon_stream_cancel_read(st, True, ri)]           # cancel -> CANCELLED inline
        cap["ri_state_after"] = inst.handles.get(ri).state.name
        return []

    inst.store.invoke(inst.store.lift(outer_core, FuncType([], [], async_=False), mk_opts(False), inst),
                      lambda: [], lambda r: None)
    payload = cap["cancel_ret"][0]
    return {
        "read_ret": cap["read_ret"],       # [BLOCKED] — the read parked (no writer)
        "cancel_ret": cap["cancel_ret"],   # [CANCELLED | progress<<4] delivered INLINE, not BLOCKED
        "result": payload & 0xf,           # CopyResult.CANCELLED = 2 — the first RUNNING production of it
        "progress": payload >> 4,          # 0 — nothing was copied before the cancel
        "ri_state_after": cap["ri_state_after"],  # IDLE — CANCELLED leaves the end open (only DROPPED is DONE)
    }


def emit_stream_cancel_write():
    from definitions import (  # noqa: E402
        U8Type, StreamType, FuncType,
        canon_stream_new, canon_stream_write, canon_stream_cancel_write,
    )
    heap = TracingHeap(128)
    inst = ComponentInstance(Store())

    def mk_opts(async_):
        o = CanonicalOptions()
        o.memory = MemInst(heap.memory, "i32")
        o.string_encoding = "utf8"
        o.realloc = heap.realloc
        o.post_return = None
        o.sync_task_return = False
        o.async_ = async_
        o.callback = None
        return o

    st = StreamType(U8Type())
    cap = {}

    def outer_core(_flat):
        packed = canon_stream_new(st)[0]
        wi = packed >> 32
        src = heap.realloc([0, 0, 1, 4])[0]
        for k in range(4):
            heap.memory[src + k] = 65 + k
        cap["write_ret"] = [int(x) for x in canon_stream_write(st, mk_opts(True), wi, src, 4)]  # pends -> COPYING
        cap["cancel_ret"] = [int(x) for x in canon_stream_cancel_write(st, True, wi)]            # cancel -> CANCELLED inline
        cap["wi_state_after"] = inst.handles.get(wi).state.name
        return []

    inst.store.invoke(inst.store.lift(outer_core, FuncType([], [], async_=False), mk_opts(False), inst),
                      lambda: [], lambda r: None)
    payload = cap["cancel_ret"][0]
    return {
        "write_ret": cap["write_ret"],     # [BLOCKED] — the write parked (no reader)
        "cancel_ret": cap["cancel_ret"],   # [CANCELLED | progress<<4] delivered INLINE — the write side's twin
        "result": payload & 0xf,           # CopyResult.CANCELLED = 2 (STREAM_WRITE-coded event)
        "progress": payload >> 4,          # 0 — nothing was copied before the cancel
        "wi_state_after": cap["wi_state_after"],  # IDLE — CANCELLED leaves the end open (only DROPPED is DONE)
    }


def emit_future_cancel_write():
    # The FUTURE write arm's running CANCELLED (2nd async guest, #785 — the cancellation witness). This is the
    # future analog of emit_stream_cancel_write, through the SAME cancel_copy substrate (definitions.py
    # canon_future_cancel_write def:canon_future_cancel_write -> cancel_copy). ARM PRECISION (Scott, #752/#785): this pins the
    # future *write* arm's running CANCELLED; the future *read* arm's CANCELLED stays synthetic (no running
    # producer yet), so "future CANCELLED is produced" is true only on the write side. future.write is a
    # single value (no count).
    from definitions import (  # noqa: E402
        U8Type, FutureType, FuncType,
        canon_future_new, canon_future_write, canon_future_cancel_write,
    )
    heap = TracingHeap(128)
    inst = ComponentInstance(Store())

    def mk_opts(async_):
        o = CanonicalOptions()
        o.memory = MemInst(heap.memory, "i32")
        o.string_encoding = "utf8"
        o.realloc = heap.realloc
        o.post_return = None
        o.sync_task_return = False
        o.async_ = async_
        o.callback = None
        return o

    ft = FutureType(U8Type())
    cap = {}

    def outer_core(_flat):
        packed = canon_future_new(ft)[0]
        wi = packed >> 32
        src = heap.realloc([0, 0, 1, 1])[0]
        heap.memory[src] = 7
        cap["write_ret"] = [int(x) for x in canon_future_write(ft, mk_opts(True), wi, src)]  # pends -> COPYING
        cap["cancel_ret"] = [int(x) for x in canon_future_cancel_write(ft, True, wi)]         # cancel -> CANCELLED inline
        cap["wi_state_after"] = inst.handles.get(wi).state.name
        return []

    inst.store.invoke(inst.store.lift(outer_core, FuncType([], [], async_=False), mk_opts(False), inst),
                      lambda: [], lambda r: None)
    payload = cap["cancel_ret"][0]
    return {
        "write_ret": cap["write_ret"],     # [BLOCKED] — the write parked (no reader)
        "cancel_ret": cap["cancel_ret"],   # [CANCELLED | progress<<4] delivered INLINE
        "result": payload & 0xf,           # CopyResult.CANCELLED = 2 — the FUTURE WRITE arm's running production
        "progress": payload >> 4,          # 0 — nothing was copied before the cancel
        "wi_state_after": cap["wi_state_after"],  # IDLE — CANCELLED leaves the end open (only DROPPED is DONE)
    }


def emit_stream_drops():
    from definitions import (  # noqa: E402
        U8Type, StreamType, FutureType, FuncType, End,
        canon_stream_new, canon_stream_read, canon_stream_drop_writable, canon_stream_drop_readable,
        canon_future_new, canon_future_drop_writable,
        canon_waitable_set_new, canon_waitable_join, canon_waitable_set_wait,
    )
    t = U8Type()

    # Trap-guard matrix. At this pin the guard is in the canon-level `drop` (upstream a53b241d4, #719): it traps
    # a stream end that is COPYING or CANCELLING_COPY, and a writable FUTURE end that is not DONE. `End.drop`
    # only asserts. So each row mints a real end in a host Thread's instance, sets its state, and drops it
    # through the built-in the guest binds. A stream end (readable or writable) drops from IDLE or DONE and
    # traps mid-copy. The writable future end, pinned as a contrast, traps unless DONE. Every answer is the
    # same as at the previous pin (2bed77e), where the guard was `CopyEnd.drop`'s.
    def drop_result(new, drop, which, ty, state):
        def go():
            packed = new(ty)[0]
            i = (packed & 0xffffffff) if which == "readable" else (packed >> 32)
            definitions.current_instance().handles.get(i).state = End.State[state]
            return drop(ty, i)
        return trapping(go)[0]

    st, ft = StreamType(t), FutureType(t)
    states = ["IDLE", "COPYING", "DONE"]
    matrix = {
        "stream_readable": {s: drop_result(canon_stream_new, canon_stream_drop_readable, "readable", st, s) for s in states},
        "stream_writable": {s: drop_result(canon_stream_new, canon_stream_drop_writable, "writable", st, s) for s in states},
        "future_writable_contrast": {s: drop_result(canon_future_new, canon_future_drop_writable, "writable", ft, s) for s in ["IDLE", "DONE"]},
    }

    # Notify flow: dropping the IDLE counterpart while the other end has a pending copy notifies that end
    # with DROPPED (SharedStreamImpl.drop -> reset_and_notify_pending(DROPPED), def:End.drop). The pending
    # reader's STREAM_READ event carries result=DROPPED, progress=0, and the end goes DONE on consume — the
    # anti-hang guarantee: a dropped writer wakes a waiting reader rather than orphaning it.
    heap = TracingHeap(128)
    inst = ComponentInstance(Store())

    def mk_opts(async_):
        o = CanonicalOptions()
        o.memory = MemInst(heap.memory, "i32")
        o.string_encoding = "utf8"
        o.realloc = heap.realloc
        o.post_return = None
        o.sync_task_return = False
        o.async_ = async_
        o.callback = None
        return o

    st = StreamType(U8Type())
    cap = {}

    def outer_core(_flat):
        packed = canon_stream_new(st)[0]
        ri, wi = packed & 0xffffffff, packed >> 32
        dst = heap.realloc([0, 0, 1, 4])[0]
        wset = canon_waitable_set_new()[0]
        canon_waitable_join(ri, wset)
        cap["read_ret"] = [int(x) for x in canon_stream_read(st, mk_opts(True), ri, dst, 4)]  # pends (no writer)
        cap["drop_wi_ret"] = list(canon_stream_drop_writable(st, wi))                          # drop idle writer
        evptr = heap.realloc([0, 0, 4, 8])[0]
        cap["event_code"] = int(canon_waitable_set_wait(mk_opts(True).memory, wset, evptr)[0])
        cap["packed"] = int.from_bytes(heap.memory[evptr + 4:evptr + 8], "little")
        cap["ri_state_after_consume"] = inst.handles.get(ri).state.name
        return []

    inst.store.invoke(inst.store.lift(outer_core, FuncType([], [], async_=False), mk_opts(False), inst),
                      lambda: [], lambda r: None)

    return {
        "trap_matrix": matrix,                        # per (kind, state) drop() ok/trap — the trap guard
        "notify": {
            "read_ret": cap["read_ret"],              # [BLOCKED] — the read parked
            "drop_wi_ret": cap["drop_wi_ret"],        # [] — dropping the idle writer does not trap
            "event_code": cap["event_code"],          # EventCode.STREAM_READ = 2
            "result": cap["packed"] & 0xf,            # CopyResult.DROPPED = 1
            "progress": cap["packed"] >> 4,           # 0 — nothing copied
            "ri_state_after_consume": cap["ri_state_after_consume"],  # DONE — the dropped read is terminal
        },
    }


# The flags label bound, asked of the model rather than restated (ADR 0116): every flags rule asserts
# `0 < n <= 32` (definitions.py:alignment_flags, def:elem_size_flags), so a count past it has no layout. Each
# row records the size and alignment, or that the model refused. The Go side's FlagsType must refuse exactly
# the refused rows, so the bound is the model's reading and not a constant copied from it.
FLAGS_BOUND_COUNTS = [0, 1, 8, 9, 16, 17, 32, 33, 64]


def emit_flags_bounds():
    rows = []
    cx = mk_cx(TracingHeap(64))  # flags read no context; the model's signature takes one since fcdecfa3
    for n in FLAGS_BOUND_COUNTS:
        t = FlagsType([f"f{i}" for i in range(n)])
        try:
            rows.append({"labels": n, "refused": False, "size": elem_size(cx, t), "align": alignment(cx, t)})
        except AssertionError:
            rows.append({"labels": n, "refused": True, "size": 0, "align": 0})
    return rows


# The string encodings (#1663): every destination encoding against every source hint, over strings that reach
# each arm of def:store_string_into_range (ASCII only, latin-1, the BMP past latin-1, and a surrogate pair), and
# a lift of what was stored. Then def:load_string_from_range's traps and arms over hand-made memory images. A
# DYNAMIC_LATIN1 source exists only for a string whose every code point fits latin-1.
STRING_ENCODING_VALUES = ["", "hello", "caf\u00e9", "\u00ff\u00e9x", "x\u2603", "h\u00f6\u2603\U0001F370", "\U0001F370"]
STRING_HINTS = [StringHint.UTF8, StringHint.UTF16, StringHint.DYNAMIC_LATIN1, StringHint.DYNAMIC_UTF16]


def source_units(s, hint):
    if hint == StringHint.UTF8:
        return len(s.encode("utf-8"))
    if hint == StringHint.DYNAMIC_LATIN1:
        return len(s)
    return len(s.encode("utf-16-le")) // 2


def emit_string_encodings():
    stores = []
    for enc in ("utf8", "utf16", "latin1+utf16"):
        for hint in STRING_HINTS:
            for s in STRING_ENCODING_VALUES:
                if hint == StringHint.DYNAMIC_LATIN1 and any(ord(c) >= 256 for c in s):
                    continue
                units = source_units(s, hint)
                heap = TracingHeap(256)
                cx = mk_cx(heap, enc)
                ptr = heap.realloc([0, 0, 4, 8])[0]
                definitions.store_string(cx, (s, hint, units), ptr)
                image = heap.memory.hex()
                calls = list(heap.calls)
                got, got_hint, got_units = definitions.load_string(cx, ptr)
                stores.append({
                    "encoding": enc, "hint": int(hint.value), "value": s, "units": units, "ptr": ptr,
                    "memory_hex": image, "realloc": calls,
                    "lifted": {"value": got, "hint": int(got_hint.value), "units": got_units},
                })
    tag = 1 << 31
    load_cases = [
        ("utf16-misaligned", "utf16", "6800", 1, 1),
        ("utf16-pair", "utf16", "3cd870df", 0, 2),
        ("utf16-lone-high-at-end", "utf16", "41003cd8", 0, 2),
        ("utf16-lone-high-then-letter", "utf16", "3cd84100", 0, 2),
        ("utf16-lone-low", "utf16", "70df", 0, 1),
        ("utf16-out-of-range", "utf16", "", 250, 10),
        ("utf16-too-long", "utf16", "", 0, 1 << 27),
        ("latin1-bytes", "latin1+utf16", "e9ff41", 0, 3),
        ("latin1-misaligned", "latin1+utf16", "00e9ff", 1, 2),
        ("latin1-tagged-utf16", "latin1+utf16", "03263cd870df", 0, tag | 3),
        ("latin1-tagged-misaligned", "latin1+utf16", "0003260000", 1, tag | 1),
        ("latin1-tagged-lone-low", "latin1+utf16", "70df", 0, tag | 1),
        ("latin1-empty-tagged", "latin1+utf16", "", 0, tag),
    ]
    loads = []
    for name, enc, data_hex, ptr, tagged in load_cases:
        heap = TracingHeap(256)
        data = bytes.fromhex(data_hex)
        heap.memory[0:len(data)] = data
        cx = mk_cx(heap, enc)
        status, v = trapping(lambda: definitions.load_string_from_range(cx, ptr, tagged))
        row = {"name": name, "encoding": enc, "memory_hex": heap.memory.hex(), "ptr": ptr, "tagged": tagged,
               "trap": status == "trap"}
        if status == "ok":
            row["lifted"] = {"value": v[0], "hint": int(v[1].value), "units": v[2]}
        loads.append(row)
    return {"stores": stores, "loads": loads}


def main():
    with open(os.path.join(os.path.dirname(__file__), "cases.json")) as f:
        cases = json.load(f)
    out = {
        "pin": PIN,
        "cases": [emit(c) for c in cases],
        "handles": [emit_own(c) for c in OWN_CASES],
        "async_lowers": [emit_async_lower(c) for c in ASYNC_LOWER_CASES],
        "async_lower_blocking": [emit_async_lower_blocking(c) for c in ASYNC_LOWER_BLOCKING_CASES],
        "future_reads": [emit_future_read(c) for c in FUTURE_READ_CASES],
        "stream_writes": [emit_stream_write(c) for c in STREAM_WRITE_CASES],
        "stream_hostfirst": [emit_stream_hostfirst(c) for c in STREAM_HOSTFIRST_CASES],  # gate:async inc 4: host-first inline completion
        "stream_drops": emit_stream_drops(),  # gate:async inc 4: drop-readable/drop-writable end-state audit
        "stream_cancel_read": emit_stream_cancel_read(),  # gate:async inc 4: first RUNNING production of CANCELLED
        "stream_cancel_write": emit_stream_cancel_write(),  # gate:async inc 4: cancel-read's symmetric twin (write side)
        "subtask_cancel": emit_subtask_cancel(),  # gate:async inc 4: subtask substrate — the CANCELLED-state resolution path
        "subtask_drop": emit_subtask_drop(),  # gate:async inc 4: drop traps unless resolve-delivered (incl. the CANCELLED terminals)
        "waitable_set_poll": emit_waitable_set_poll(),  # gate:async inc 4: the last op — wait minus the park, same readiness path
        "callback_result": emit_callback_result(),  # 2nd async guest: the stackless async-lift callback ABI — every dispatch code + the out-of-range trap
        "future_cancel_write": emit_future_cancel_write(),  # 2nd async guest: the FUTURE write arm's running CANCELLED (read arm stays synthetic)
        "async_lift_loop": emit_async_lift_loop(),  # 2nd async guest: the callback loop's re-entry state — multi-cycle WAIT/event/WAIT/EXIT, context + set survive re-entry
        "context_ops": emit_context_ops(),  # gate:async increment 4: context.get/set (the guest's first op)
        "stream_new": emit_stream_new(),  # gate:async increment 4: stream.new (the guest->host inversion)
        "shapes": emit_shapes(),
        "flags_bounds": emit_flags_bounds(),  # ADR 0116: the model's flags label bound, refused rows included
        "string_encodings": emit_string_encodings(),  # #1663: utf16 and latin1+utf16, every hint, and the load traps
    }
    json.dump(out, sys.stdout, indent=2)
    sys.stdout.write("\n")


if __name__ == "__main__":
    main()
