// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// gate:async slice-1 increment 2a-i-A/B: the async `canon lower`'s execution.
//
// An async-lowered import's flat ABI is the sync lower's flat args (params + a retptr) plus a PACKED i32
// return (definitions.py `canon_lower`, def:canon_lower): `[RETURNED]` (= 2) when the callee resolves inline
// (2a-i-A, the sync-resolving arm), or `[state | (subtaski<<4)]` when it blocks (2a-i-B, the blocking arm —
// the callee starts but defers resolution, so the subtask is registered and its index returned). The
// waitable-set loop that observes a blocked subtask's resolution is 2a-i-B-2, refused by name until then.
// The oracle for these bytes is `canon/testdata/fixtures.json` (`async_lowers` for the inline arm,
// `async_lower_blocking` for the blocking return), pinned model-faithfully — a sync outer export lifted
// through the model's own `Store.lift`/`invoke` establishes the Task/Thread context, never a stub (#728).

// asyncLowerImpl performs an async-lowered import call, mirroring the reference model's callee shape
// `callee(on_start, on_resolve) -> on_cancel` (definitions.py FuncInst, def:OnStart). It lifts the flat
// params by calling onStart (which returns the lifted param Values), then RESOLVES by calling onResolve
// with the result value — synchronously for the sync-resolving arm, or later (from its own async progress)
// for the blocking arm, in which case it returns without having called onResolve. onCancel is invoked if
// the subtask is cancelled before it resolves (unused until a later increment).
//
// This REPLACES the provisional one-shot `func(c, params) (canon.Value, bool, error)` of 2a-i-A: a
// would-block-then-refuse signal is a single exchange, but the blocking arm needs an impl that stays
// resolvable and a guest that can observe the resolution — a different interface, not an extension (#739).
type asyncLowerImpl func(c *interp.CanonCaller, onStart func() []interp.Value, onResolve func(v canon.Value)) (onCancel func(), err error)

// asyncLowerFunc adapts an async-lower impl to the async-lower flat ABI. Flat args are the params followed
// by the retptr (when the func returns a result); the returned core value is the packed status. The order
// is load-bearing (Scott's caution, carried from 2a-i-A): onResolve is the only writer of the retptr, and
// the impl calls it only on resolution — so a blocked callee (which never calls onResolve) leaves the
// retptr untouched, a registered subtask rather than a half-lowered result.
func asyncLowerFunc(impl asyncLowerImpl, hasResult bool, h *asyncHandles) interp.CanonFunc {
	return asyncLowerFuncFor(func(*subtask) asyncLowerImpl { return impl }, hasResult, h)
}

// maxFlatAsyncParams is def:MAX_FLAT_ASYNC_PARAMS: past it, an async lower's parameters cross as one pointer
// to their tuple in the caller's memory (def:flatten_functype).
const maxFlatAsyncParams = 4

// paramSpillTuple is the parameter tuple's type when a lower's parameters flatten past limit, and nil otherwise
// (ADR 0123). limit is maxFlatAsyncParams for an async lower and maxFlatParams for the blocking sync lower of an
// async import (ADR 0126), def:canon_lower's two thresholds. A signature whose width cannot be counted keeps the
// passthrough it had, paramSpill's rule; one that spills and whose tuple the codec cannot type is an error.
func (w *walker) paramSpillTuple(sig *FuncType, limit int) (*canon.Type, error) {
	if sig == nil {
		return nil, nil
	}
	total := 0
	for _, p := range sig.Params {
		n, ok := flatWords(p.Type)
		if !ok {
			return nil, nil
		}
		total += n
	}
	if total <= limit {
		return nil, nil
	}
	elems := make([]canon.Type, len(sig.Params))
	for i, p := range sig.Params {
		t, err := canonTypeIn(p.Type, w.hostRT)
		if err != nil {
			return nil, fmt.Errorf("%w: a lower's parameter %q, past its %d flat parameters: %w", ErrUnsupportedForm, p.Name, limit, err)
		}
		elems[i] = t
	}
	tt := canon.TupleType(elems...)
	return &tt, nil
}

// asyncLowerFuncSpilled is asyncLowerFunc for a lower whose parameters may have spilled: with spill set, the
// one parameter word is a pointer to a tuple of that type, loaded flat before the impl starts (ADR 0123).
func asyncLowerFuncSpilled(impl asyncLowerImpl, hasResult bool, spill *canon.Type, h *asyncHandles) interp.CanonFunc {
	return asyncLowerFuncWith(func(*subtask) asyncLowerImpl { return impl }, hasResult, spill, h)
}

// asyncLowerFuncFor is asyncLowerFunc with the impl made per call, from the call's subtask, so that the
// cross-component adapter can attach its cancellation hand-back (`subtask.cancelTransfer`, #726).
func asyncLowerFuncFor(implFor func(*subtask) asyncLowerImpl, hasResult bool, h *asyncHandles) interp.CanonFunc {
	return asyncLowerFuncWith(implFor, hasResult, nil, h)
}

// loadSpilledParams is def:lift_flat_values' spilled arm for a host callee that reads flat words (ADR 0123):
// the one parameter word is a pointer to the tuple, which must be aligned and lie in memory, and the tuple is
// loaded as the flat words it would have crossed as unspilled (canon.LoadFlat). A refusal is the guest's trap.
func loadSpilledParams(c *interp.CanonCaller, spill canon.Type, params []interp.Value) ([]interp.Value, error) {
	return loadSpilledFlat(guestHeap{c}, "async lower", "parameters", spill, params)
}

// loadSpilledFlat is def:lift_flat_values' spilled arm over any heap: `words` is the one pointer to a value of
// type t, which must be aligned and lie in memory, and the value comes back as the flat words it would have
// crossed as unspilled (canon.LoadFlat), for the caller to lift as it lifts unspilled words. label names the
// built-in or call and what the value is, for the trap. Three callers since #1701: an async lower's spilled
// parameters (ADR 0123), `task.return`'s spilled result, and a sync cross-component call's spilled parameters.
func loadSpilledFlat(h canon.ReadHeap, label, what string, t canon.Type, words []interp.Value) ([]interp.Value, error) {
	if len(words) != 1 {
		return nil, fmt.Errorf("component: %s: spilled %s cross as 1 pointer, got %d core args", label, what, len(words))
	}
	bits, types, err := canon.LoadFlat(h, t, int(uint32(words[0].Bits)))
	if err != nil {
		return nil, &interp.Trap{Reason: fmt.Sprintf("%s: loading its spilled %s: %v", label, what, err)}
	}
	return flatValues(bits, types), nil
}

// flatValues is canon.LoadFlat's words as core values, each of the flat type LoadFlat names.
func flatValues(bits []uint64, types []string) []interp.Value {
	out := make([]interp.Value, len(bits))
	for i, b := range bits {
		switch types[i] {
		case "i64":
			out[i] = interp.I64(int64(b))
		case "f32":
			out[i] = interp.F32(math.Float32frombits(uint32(b)))
		case "f64":
			out[i] = interp.F64(math.Float64frombits(b))
		default:
			out[i] = interp.I32(int32(uint32(b)))
		}
	}
	return out
}

// asyncLowerFuncWith is the async lower itself, with an optional spilled parameter tuple.
func asyncLowerFuncWith(implFor func(*subtask) asyncLowerImpl, hasResult bool, spill *canon.Type, h *asyncHandles) interp.CanonFunc {
	return func(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		// A result-returning async lower's flat args end in a retptr; an empty-result one has none (the
		// fixture's empty case: flat_params []). `hasResult` gates the split.
		params := args
		var retptr uint64
		if hasResult {
			if len(args) < 1 {
				return nil, fmt.Errorf("component: async lower: got %d core args, want params + retptr", len(args))
			}
			params = args[:len(args)-1]
			retptr = uint64(uint32(args[len(args)-1].Bits))
		}
		// **Spilled parameters are loaded before the impl starts** (ADR 0123). The pin loads them in on_start
		// (def:lift_flat_values); a host callee calls onStart first, so loading here traps where a guest could
		// see it, and onStart stays the error-free call every impl makes.
		//
		// NEUTER: skip the load, and TestAnAsyncLowerLoadsItsSpilledParameters' impl is handed the pointer.
		if spill != nil {
			loaded, lerr := loadSpilledParams(c, *spill, params)
			if lerr != nil {
				return nil, lerr
			}
			params = loaded
		}

		st := &subtask{state: subtaskStarting, words: params}
		onStart := func() []interp.Value {
			h.mu.Lock()
			st.startLocked() // lift the params (model-produced STARTING -> STARTED)
			h.mu.Unlock()
			return params
		}
		var resolveErr error
		// lowered is set, under `h.mu`, once this lower has read `resolveErr` and is returning to its guest. A
		// store failing after that has nobody reading `resolveErr`, so it is routed as a trap instead (#994).
		lowered := false
		// owner is the task this lower belongs to: the calling Thread's owner (ADR 0101's Option A). A result
		// store is work owned by the caller's task, the one holding the subtask, so a late store's failure is
		// that task's trap (the chair's ruling of 2026-10-18 on #994). Nil only for a handle table built
		// without a Thread table, which the walker never does.
		var owner *cmThread
		// agent is the free agent this lower runs on, nil for a slot holder (#1336, ADR 0130): a store addressed
		// to this lower is queued in that agent's own in-host window, never in the slot holder's.
		var agent *cmThread
		if h.threads != nil {
			if rec := h.threads.current(c); rec != nil {
				owner = rec.owner
				agent = h.freeAgent(rec)
			}
		}
		// apply is the store itself — lower the result, then resolve — run under the run slot, or on the slot
		// holder's goroutine as it leaves host code (see `onResolve` below). It takes `h.mu` only for its
		// bookkeeping, and **never across the guest-memory work**.
		//
		// **Why not one `h.mu` hold, as this was.** Lowering a string or list result calls `Heap.Realloc`
		// (`canon.StoreString`, `canon.StoreList`), which `guestHeap` routes to `CanonCaller.Realloc`: the
		// caller's `cabi_realloc`, which is guest code. Inside one `h.mu` hold that is guest execution under
		// an engine lock, the shape the §4 B-MM rules exist to prevent: a guest that stops at a safepoint there
		// holds `h.mu` across the stop. `TestAResultStoresReallocRunsWithNoEngineLockHeld` measured the lock
		// held for the whole realloc. So the store is three steps, and only the middle one touches guest
		// memory, with no engine lock held:
		//
		//  1. under `h.mu`: the cancellation check, and minting a future or stream handle (`addLocked`);
		//  2. no lock: the retptr write or the codec's store, realloc included;
		//  3. under `h.mu`: record an error, or mark RETURNED and wake any set the subtask has joined.
		//
		// **The B-MM-1 edge is unchanged.** The retptr write in step 2 precedes step 3's acquisition, and
		// `resolved` is published inside it, so a waiter that observes the resolution under `h.mu` sees the
		// lowered result. The mutex is one of the TWO edges carrying §4 B-MM-1's acquire guarantee to a parked
		// waiter; the other is signalLocked's wake-channel close→receive (see async_waitset.go's header,
		// corrected after the litmus witness). A blocked callee that never calls onResolve leaves the retptr
		// untouched.
		//
		// NEUTER THIS by holding `h.mu` across step 2 again, and the realloc witness sees the lock held for the
		// realloc's duration.
		//
		// `heap` is the lowering agent's guest heap: `guestHeap` on its own goroutine, or `offAgentHeap` for a store
		// a free instance applies off it, which refuses a realloc by name (#1336, ADR 0130).
		apply := func(v canon.Value, heap canon.Heap) {
			h.mu.Lock()
			// **The cancel arm is chosen by the resolution, not by the request** (#1009). The reference's
			// `on_resolve` branches on `result is None`, and `cancellation_requested` chooses nothing on the
			// value arm, so a callee that ignores a delivered cancellation and returns a value is RETURNED.
			// This branched on `st.cancellationRequested` alone until #1009, which resolved such a callee
			// CANCELLED with its value dropped.
			if st.cancellationRequested && v.IsNoResolution() {
				// A cancel resolution (the model's on_resolve(None), def:canon_lower.on_resolve:"if result is None:"): no result is lowered,
				// and the terminal state is chosen by whether the subtask had started — STARTING ->
				// CANCELLED_BEFORE_STARTED, STARTED -> CANCELLED_BEFORE_RETURNED. This is the cancel-resolution
				// path the re-check found missing: before increment 4 onResolve only ever produced RETURNED,
				// so a cancelled subtask would have resolved with the wrong terminal state (#739).
				if st.state == subtaskStarting {
					st.resolveLocked(subtaskCancelledBeforeStarted)
				} else {
					st.resolveLocked(subtaskCancelledBeforeReturned)
				}
				h.mu.Unlock()
				return
			}
			// A future<T> or stream<T> result: mint its end in the async handle table now, under the lock, and
			// write the handle (an i32) in step 2. The codec cannot lower these — their handles live in the
			// component-layer table, not the codec's — so the wrapper writes them (gate:async increment 3:
			// a readable end for a future, a writable end, which the guest writes to, for a stream).
			var handle int
			var kind canon.Kind
			// A NoResolution with no cancel request (a child that failed while nobody asked to cancel it)
			// resolves RETURNED with nothing lowered, as before #1009: there is no value to store.
			store := hasResult && !v.IsNoResolution()
			if store {
				kind = v.Type.Kind
				switch kind {
				case canon.KindFuture:
					fe := &readableFutureEnd{value: v.FutureValue(), elem: u32Elem} // canon.Future's u32 (#1282 item 1)
					fe.index = h.addLocked(fe)
					handle = fe.index
				case canon.KindStream:
					// byteElem (ADR 0124): no host import returns a stream through an async lower, and the
					// synthetic one that does (async_stream_synth_test.go) returns a stream<u8>.
					se := &writableStreamEnd{elem: byteElem}
					se.index = h.addLocked(se)
					handle = se.index
				default:
					// Every other kind mints nothing: the codec lowers it in step 2.
				}
			}
			h.mu.Unlock()

			var err error
			if store {
				switch kind {
				case canon.KindFuture, canon.KindStream:
					var buf [4]byte
					binary.LittleEndian.PutUint32(buf[:], uint32(handle))
					if werr := c.Write(uint64(uint32(retptr)), buf[:]); werr != nil {
						err = fmt.Errorf("component: async lower: writing %s handle to retptr: %w", kind, werr)
					}
				default:
					if serr := canon.StoreVia(heap, v, int(uint32(retptr))); serr != nil {
						err = fmt.Errorf("component: async lower: lowering result to retptr: %w", serr)
					}
				}
			}

			h.mu.Lock()
			if err == nil {
				st.resolveLocked(subtaskReturned)
				h.mu.Unlock()
				return
			}
			if !lowered {
				// The lower has not read `resolveErr` yet, so it returns this as its own trap.
				resolveErr = err
				h.mu.Unlock()
				return
			}
			h.mu.Unlock()
			// **A store that fails after the lower returned is the caller's task's trap** (#994). It used to
			// set `resolveErr` here, which nothing reads once the lower has returned, so the error was lost
			// and the subtask never resolved. A parent WAITing on it waited out the park's bound and was
			// told the set "produced nothing". The reference traps the whole store (#1040 records the
			// difference). Owner routing ends the task that owns the failing work, which is ADR 0101's
			// point 7: `routeFault` aborts that task's wait, or its callback loop finds the trap at its next
			// pass. Called after `h.mu` is released, because `routeFault` takes the Thread table's lock.
			//
			// NEUTER THIS by restoring `resolveErr = err` here, and `TestALateResultStoreThatFailsTrapsItsCaller`
			// waits out the park's bound again.
			if h.threads != nil {
				h.threads.routeFault(owner, err)
			}
		}

		// onResolve is the resolution the impl is handed. It applies the store under the right ordering.
		//
		// **Under the caller instance's run slot** (ADR 0101's result-store amendment, #983). Lowering a
		// result writes guest memory and may call the caller's `realloc`, which is guest code. Without the
		// slot, a host resolver or a child component's goroutine (`crossComponentResolve`) wrote the result
		// while another task of the instance executed: the Windows race job's report on `9f11079`, rebuilt
		// heap-backed on darwin.
		//
		// **Or, while the slot's holder is in HOST code (`asyncHandles.inHost`), queued for the holder to
		// apply as it leaves host code** (`asyncHandles.leaveHost`), on its own goroutine, before its guest
		// resumes. Waiting for the slot there can deadlock, because the holder may be the one resolving. And
		// writing at once was #983's first fix, which `TestAResultStoreDoesNotLandWhileTheHolderIsInHostCode`
		// showed wrong: the holder's host code reaches guest memory through `Caller`, ADR 0064's plain
		// region, and a store from another goroutine landed underneath it with nothing ordering the two. The
		// reference orders them: the resolver's work is another thread's execution, which cannot run during
		// this thread's host call, but does run before this thread executes guest code again. The queue is
		// that ordering. It is not deferral to the waiter, which the chair ruled out on #983: the store
		// still lands before any guest code of the instance runs.
		//
		// NEUTER THIS (either arm) to bring a race back. Skipping the acquisition fails
		// `TestAResultStoreWaitsForTheExecutingTask`. Applying at once instead of queueing fails
		// `TestAResultStoreDoesNotLandWhileTheHolderIsInHostCode`.
		onResolve := func(v canon.Value) {
			h.mu.Lock()
			if win := h.windowLocked(agent); win.inHost > 0 {
				win.hostStores = append(win.hostStores, func() { apply(v, guestHeap{c}) })
				h.mu.Unlock()
				return
			}
			h.mu.Unlock()
			// **In a free instance a store takes no slot** (#1336, ADR 0130's §3). Its agents never hold the slot,
			// so the slot orders the store against nothing they do, and the run task's own agent holds it across a
			// futex wait, which is not a suspension point: a store waiting for it there waits for an agent that may
			// be waiting for this store's event on another agent. The write lands in a buffer the guest handed over,
			// and the event that publishes it is taken under `h.mu`. Off its agent's goroutine, a realloc is
			// refused (`offAgentHeap`).
			//
			// NEUTER: drop this arm, and TestAgentsOfASharedMemoryInstanceExecuteAtOnce's wait-for stores park in
			// acquireRun behind run's agent, which waits in memory.atomic.wait for agents waiting on those stores.
			if h.agentsRunFree {
				apply(v, offAgentHeap{guestHeap{c}})
				return
			}
			// A cross-component callee's store runs on its last segment's chain, so the fence that segment
			// holds admits it (ADR 0095's amendment, F1); every other store starts a chain of its own.
			ch := st.storeChain
			if ch == nil {
				ch = &runChain{}
			}
			// **Close's stop does not end this wait** (ADR 0139, #1398). A store is what wakes a stackless park
			// (`awaitEvent`), which Close does not end directly: a callee that Close ended resolves its caller's subtask
			// here, and its caller, parked in its WAIT arm, wakes and ends. Every holder this wait can wait on unwinds at Close
			// instead (acquireRunFor), so the store lands.
			//
			// NEUTER, run (the build's first form, discarding the store at the stop): the control of
			// TestACancelRequestedWhileSuspendedIsDeliveredAtTheLoop hung past Close in 1 of 4 runs, its call parked in
			// awaitEvent on a subtask whose resolution was discarded, where main passed 40 of 40.
			h.acquireRun(ch, nil, nil)
			defer h.releaseRunFor(ch)
			apply(v, guestHeap{c}) // takes h.mu for its bookkeeping only, never across its guest-memory work
		}

		// The impl is host code on this agent's goroutine, under the run slot it holds: while it runs, a
		// resolution of ANY subtask writes without waiting for the slot (`hostWindow`). Lowered under `h.mu`
		// before the guest resumes (see `onResolve`). A free agent opens its own window (#1336, ADR 0130).
		//
		// NEUTER (#1336): open the instance's window, nil, from a free agent too, and
		// TestAStoreForOneAgentIsNotHeldBehindAnothersHostCode's run waits for agent 4's impl to return.
		h.enterHost(agent)
		onCancel, err := implFor(st)(c, onStart, onResolve)
		h.leaveHost(agent)
		if err != nil {
			return nil, err
		}
		// Store the impl's request_cancellation so subtask.cancel (0x06) can invoke it. Carried inert since
		// 2a-i-B-1; wired in increment 4. Guarded by the table mutex like the rest of the subtask's fields.
		h.mu.Lock()
		st.onCancel = onCancel
		h.mu.Unlock()

		h.mu.Lock()
		rerr := resolveErr
		lowered = true // a store failing from here on is routed as a trap (see `apply`)
		// A callee that had to wait to enter is never answered inline, even if it resolved before this read: the
		// model's lower returns at that wait, so it answers STARTING and the guest learns the rest through events
		// (ADR 0182). No witness holds that window open: it is answerStateLocked's case, at the inline arm.
		resolved := st.resolved && !st.lateStart
		var packed int32
		if !resolved {
			// Blocking arm (2a-i-B): the callee started but did not resolve inline. Register the subtask
			// (assigning its index) and return [state | (subtaski<<4)]; the guest observes the resolution
			// via the waitable-set loop. Captured under the lock so a resolution racing on another
			// goroutine cannot interleave with the index assignment.
			st.index = h.addLocked(st)
			packed = packSubtaskWait(st.answerStateLocked(), st.index)
		} else {
			// The inline RETURNED answer delivers the resolution (def:canon_lower:"subtask.deliver_resolve()"), so a
			// cross-component call's lends end here (ADR 0198).
			st.deliverLocked()
		}
		h.mu.Unlock()

		if rerr != nil {
			return nil, rerr
		}
		if resolved {
			// Sync-resolving arm (2a-i-A), or an async callee that resolved before we checked: the result
			// is already at the retptr; return [RETURNED].
			return []interp.Value{interp.I32(int32(subtaskReturned))}, nil
		}
		return []interp.Value{interp.I32(packed)}, nil
	}
}
