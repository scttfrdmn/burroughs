// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"fmt"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// gate:async increment 4: context.get/set — the first op the real guest (p3async-hello) hits. Async
// component-model context is per-agent (i32) storage of a fixed number of slots. The model stores it
// per-thread; in Burroughs the per-agent unit is the caller's stack (two concurrent agents are two stacks
// but one shared thread object), so the storage lives there (interp.CanonCaller.ContextGet/Set), keyed by
// nothing — per-agent by construction. An unset slot reads 0 (the stack's zero value, matching the model's
// [0,0]); a slot index past the fixed count traps. The slot index is a STATIC operand of the built-in,
// captured at decode; these wrappers close over it. (Decision 0050: per-invocation and per-thread coincide
// under v1 and split at §7 growable continuations — the placement's live expiry, #739.)

// DATED DISPOSITION (2026-09-17, #785 step 1 — the async-lift context correction): the placement above is
// corrected for ONE case. When an async (callback) lift is in flight (h.lift != nil), context lives on the
// durable lift TASK, not the caller's stack — because that loop spans multiple stack-creating calls (the
// callee, then each callback re-entry) and the model runs the whole loop on one thread with one storage, so
// per-call stack storage would lose context between re-entries and fail #788's context-survival invariant.
// The SYNC path is unchanged: a sync caller IS a stack, so its context stays on the stack (h.lift == nil).
// This is the case ADR 0050 / #739 named as the placement's expiry — not §7 growable continuations as first
// guessed, but the callback lift, which captures no continuation stack yet carries state that outlives any
// single call. Recorded as a dated disposition (the asyncLowerImpl / stream.write-consumer form on #739),
// not an unremarked change. The storage split lives in async_lift.go's liftTask.

// callerStorage is the calling Thread's context storage, the reference's `current_thread().storage` (#1013):
//   - a created Thread's own, and a spawned agent's own (#1336, ADR 0130's §2: it is a Thread of its task, and
//     the reference keeps storage per Thread), touched only by that agent;
//   - an implicit Thread's task's, under an async lift;
//   - nil for a sync lift, whose context is the stack's.
//
// **It is the CALLER's, found through the Thread record its stack carries**, not `asyncHandles.lift`. That
// field is the instance's "current task", and it was not the caller's on the default path. A sync entry made
// while an async task waited read the waiting task's context (`context-clobber.wasm`: 5 where both oracles
// read 0). Only a caller with no Thread record (a core-level call bypassing the component) falls back to
// `h.lift`, which is all it ever had.
//
// **A caller inside a `cabi_realloc` has storage of its own, whatever lift it is nested in** (grave #1400; #1385, ADR
// 0137): nil,
// so the stack's slots, which `CanonCaller.Realloc` zeroes and restores around the call (ADR 0119, grave #1260) and
// a lift's realloc gets fresh on a stack of its own. The pin invokes a realloc as a call of its own, on a new Thread
// whose storage starts [0, 0] (def:LiftLowerContext.reallocate:"self.inst.store.invoke(realloc, on_start,
// on_resolve)"). ADR 0119's repair reached only a sync lift's context, which is the stack's: the realloc's stack still
// carried its caller's Thread index, so under an async lift this returned the caller's task's storage, and a
// wasm32-wasip3 std guest's realloc, whose task hooks leave context slot 0, its shadow stack pointer, at 0, left its
// handler's stack pointer there (realloc-context-async.wasm, and every p3serve row).
//
// NEUTER, run: drop this arm, and TestReallocRunsWithItsOwnContextUnderAnAsyncLift reads 0xdead << 16 | 12345 in
// both gate states, where wasmtime 49.0.3 reads 12345 << 16 | 0, and every TestP3ServeMatchesWasmtime request traps
// out of bounds: the drive fails at forever, the first row that waits on the guest's stderr, every row before it the
// trap's page. TestReallocRunsWithItsOwnContext, the sync arm, passes under it.
func callerStorage(h *asyncHandles, c *interp.CanonCaller) *[2]uint32 {
	if !c.MayLeave() {
		return nil
	}
	if h.threads != nil {
		if rec := h.threads.current(c); rec != nil {
			switch {
			case !rec.implicit:
				return &rec.storage
			case rec.task != nil:
				return &rec.task.storage
			default:
				return nil // a sync lift: the stack's
			}
		}
	}
	h.mu.Lock()
	lift := h.lift
	h.mu.Unlock()
	if lift != nil {
		return &lift.storage
	}
	return nil
}

// contextGet implements `canon context.get` (0xa, definitions.py:canon_context_get) for a static slot: read the calling
// Thread's context slot, returning it as an i32 (slice-1 scope is i32 context). See callerStorage for whose
// storage that is.
func contextGet(h *asyncHandles, slot uint32) interp.CanonFunc {
	return func(c *interp.CanonCaller, _ []interp.Value) ([]interp.Value, error) {
		if st := callerStorage(h, c); st != nil {
			if int(slot) >= len(st) {
				return nil, &interp.Trap{Reason: fmt.Sprintf("context.get: slot %d out of range (%d task slots)", slot, len(st))}
			}
			return []interp.Value{interp.I32(int32(st[slot]))}, nil
		}
		v, err := c.ContextGet(slot)
		if err != nil {
			return nil, err
		}
		return []interp.Value{interp.I32(int32(v))}, nil
	}
}

// asyncBuiltinArgsScoped reports whether an async built-in's impl keeps no part of its argument slice past its return,
// which the walk tells the engine through `interp.CanonOptions.ScopedArgs` so that the slice is lent from the calling
// stack rather than made for each call (ADR 0144). It is `context.get`, which reads no argument, and `context.set`,
// which reads one word: 719 of the 739 canon calls a wit-bindgen guest's hello request made on main, where every one
// made its own slice.
//
// **An opcode joins only with an impl that cannot keep its arguments**: no sub-slice stored, handed to a goroutine,
// or captured by a closure that outlives the call. A lent slice the impl kept would be the next scoped call's
// arguments, with no error.
//
// NEUTER, run (2026-11-30, darwin/arm64): answer false for both, and BenchmarkServeHelloRequest/fixture=p3serve reads
// 1367 allocs/op where it reads 932: context.set's argument slice, about 435 a request. The lending itself is witnessed
// in internal/interp (TestAWarmCanonCallAllocatesNoCallerOrArguments, and the reentrancy and concurrency rows beside it).
func asyncBuiltinArgsScoped(op byte) bool { return op == 0x0a || op == 0x0b }

// contextSet implements `canon context.set` (0xb, definitions.py:canon_context_set) for a static slot: write the value
// (a runtime i32 arg) into the calling agent's context slot — the lift task's under an async lift, else the
// caller's stack's. Its argument slice is lent (asyncBuiltinArgsScoped), and it reads the one word and keeps nothing.
func contextSet(h *asyncHandles, slot uint32) interp.CanonFunc {
	return func(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) < 1 {
			return nil, fmt.Errorf("component: context.set: got %d args, want (v)", len(args))
		}
		if st := callerStorage(h, c); st != nil {
			if int(slot) >= len(st) {
				return nil, &interp.Trap{Reason: fmt.Sprintf("context.set: slot %d out of range (%d task slots)", slot, len(st))}
			}
			st[slot] = uint32(args[0].Bits)
			return nil, nil
		}
		if err := c.ContextSet(slot, uint32(args[0].Bits)); err != nil {
			return nil, err
		}
		return nil, nil
	}
}
