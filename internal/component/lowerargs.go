// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"fmt"

	bin "github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// Lowering an argument that does not fit in flat words (#902, ADR 0098).
//
// # Where the lowering happens, and why it is not where the flat args are built
//
// The model lowers a lift's parameters **inside the callee's task**: `canon_lift`'s thread body runs
// `enter_implicit_thread()`, then `task.start()`, then `lower_flat_values(...)`, and only then calls the
// core function (definitions.py:canon_lift.thread_func). The lowering is therefore inside the callee's exclusive
// context, not before it.
//
// Burroughs' analogue of that context is the instance's **entry slot** (`asyncHandles.entrySem`), and the
// consequence is the shape of this file: a `string` argument cannot be lowered in `CallValuesCtx`, where
// the other arguments are flattened, because nothing holds the entry there. A sibling call could enter
// the instance between the allocation and the call that uses it — and the guest is entitled to reuse or
// free anything it likes on an entry it owns.
//
// So the flat argument list is built with **placeholders** for the words a pending lowering will fill,
// and the lowering itself runs inside `runLiftTask`, on the same entry as the first callee call.
//
// # Ownership: the callee owns it, and the host never frees
//
// The model allocates a lowered argument through the callee's own realloc and never releases it: a
// lowered value belongs to the callee once the call is made, and the callee's `post-return` (sync) or its
// own bookkeeping (async) is what reclaims it. `lower_flat_values` has no matching free, and there is no
// "unlower" anywhere in the model.
//
// So this engine allocates and writes, and then **does not touch the allocation again** — no free, no
// re-read, no retained pointer. Stated because the opposite instinct is strong: a host that allocated
// something usually cleans it up, and doing so here would free memory the guest still owns.

// argHeap is a [canon.Heap] over a lift's own `(realloc)` and `(memory)` canonopts, so an argument is
// lowered **by the codec** rather than by a hand path here.
//
// # Why this exists rather than serialising bytes locally
//
// A `string` argument could be lowered by hand — its bytes are its bytes. A `list<u32>` could too, by
// packing little-endian words. A `list<string>` could not, and a `list<record>` certainly not: each needs
// the element framing the codec already owns and the differential already verifies. Writing the easy
// cases by hand is how the engine would end up with two list lowerings, which is the thing
// `StoreList`'s injected element store exists to prevent.
//
// So the argument path builds this and calls `canon.StoreStringIntoRange` /
// `canon.StoreListIntoRange` — the model's `*_into_range` forms, which return the `(ptr, len)` pair for
// the flat slots instead of writing it at a pointer.
//
// **Every method runs inside the callee's entry**, because `argHeap` is only ever used from
// `lowerPending`, which `enterInvokeLowering` calls while holding the entry slot. `Realloc` enters guest
// code (an ordinary `Invoke` of `cabi_realloc`); the writes do not.
type argHeap struct {
	f     *compFunc
	param string
	// kind is the ARGUMENT's kind, not the allocation's — a `list<string>`'s element allocations come
	// through here too. It selects which byte-length cap applies, which is a property of the argument
	// being lowered rather than of each realloc it makes: a string's cap is the load side's 2²⁸−1 (ADR
	// 0098's recorded divergence), and anything else is bounded only by `REALLOC_I32_MAX`.
	kind canon.Kind
	// caller is the sync cross-component caller whose agent waits on this lowering, or nil (`lowerPending`).
	// Each write polls it, as `adapterHeap`'s do.
	caller *interp.CanonCaller
}

// allocRequest is one `cabi_realloc` call's worth of intent.
//
// **Split out of `pendingLower` on the #924 review**, which caught that one struct was doing two jobs —
// a pending argument and an allocation request — with a comment conceding the two "share the parameter
// name". A struct whose fields mean different things depending on the caller is how a field ends up set
// for one use and read in the other, and the two uses here had already diverged: a pending argument
// carries a value and flat slots, a request carries a size and an alignment, and neither needs the
// other's fields.
type allocRequest struct {
	param   string     // the argument's name, so a refusal says which one failed
	kind    canon.Kind // the argument's kind, for the cap
	align   int
	byteLen int
	// origPtr and origSize are a reallocation's (def:LiftLowerContext.reallocate): a transcoding store grows or
	// shrinks the allocation it made (#1663). Both zero for an allocation, which every other store makes.
	origPtr, origSize int
}

func (a argHeap) Realloc(origPtr, origSize, align, newSize int) (int, error) {
	return a.f.guestAlloc(allocRequest{
		param: a.param, kind: a.kind, align: align, byteLen: newSize,
		origPtr: origPtr, origSize: origSize,
	})
}

// StringEncoding is the lift's `string-encoding` (#1663): an argument's strings are written in it.
func (a argHeap) StringEncoding() canon.StringEncoding { return a.f.enc }

func (a argHeap) WriteBytes(ptr int, data []byte) error {
	pollCaller(a.caller)
	return interp.WriteBoundaryMemory(a.f.mem, uint64(ptr), data)
}

func (a argHeap) StoreInt(v uint64, ptr, nbytes int) error {
	pollCaller(a.caller)
	buf := make([]byte, nbytes)
	for i := range nbytes {
		buf[i] = byte(v >> (8 * i))
	}
	return interp.WriteBoundaryMemory(a.f.mem, uint64(ptr), buf)
}

// liftHeap is the read side of a lift's own memory, for a sync callee's spilled result (ADR 0103). The
// callee has returned by the time its result is lifted, so there is no `CanonCaller` to read through.
// The boundary accessors take ADR 0073's growth lock and copy, as `argHeap`'s writes do. Each read polls
// `caller`, the sync cross-component caller whose agent waits on the lift, when there is one.
type liftHeap struct {
	f      *compFunc
	caller *interp.CanonCaller
}

func (l liftHeap) ReadBytes(ptr, n int) ([]byte, error) {
	if ptr < 0 || n < 0 {
		return nil, fmt.Errorf("component: lift read of %d byte(s) at %d: a negative offset is not an address", n, ptr)
	}
	pollCaller(l.caller)
	return interp.ReadBoundaryMemory(l.f.mem, uint64(uint32(ptr)), uint64(uint32(n)))
}

// StringEncoding is the lift's `string-encoding` (#1663): a spilled result's strings are read in it.
func (l liftHeap) StringEncoding() canon.StringEncoding { return l.f.enc }

func (l liftHeap) CheckRange(ptr, n int) error {
	if ptr < 0 || n < 0 {
		return fmt.Errorf("component: lift range of %d byte(s) at %d: a negative offset is not an address", n, ptr)
	}
	return interp.CheckBoundaryRange(l.f.mem, uint64(uint32(ptr)), uint64(uint32(n)))
}

// adapterHeap is the caller's side of ADR 0103's sync adapter: `guestHeap`, with every read and write polling
// the calling agent's safepoint first (contract §3 SP-1, ADR 0104). The adapter's four copies run in host
// code on the caller's agent. Two go through this heap, and the callee's two through `argHeap` and `liftHeap`
// with their `caller` set. So a copy is never more than one heap call from a poll: the codec bounds a call's
// size (`canon.StringChunk`), and a list moves element by element.
//
// **`Realloc` does not poll here**, because the realloc it reaches is a guest frame and polls at its entry.
// **One pointer, so that it converts to an interface without an allocation.** The cost A/B on #515 read the
// first draft, a heap plus a poll closure, at +8.5% on ADR 0103's string round trip, with eight more
// allocations per call.
//
// **Only the sync adapter polls**, and not every user of `guestHeap`. An async lower's result store can run on
// the goroutine of whichever agent holds the run slot (`apply`, async_lower.go). A poll there would park the
// CALLER's thread from another agent's goroutine, possibly while that caller holds a blocked mark, and that
// counts one caller twice in `atSafepointLocked`.
//
// NEUTER `pollCaller` (make it return at once) and `TestAStopLandsInsideAnAdapterCopy` finds no stop inside a
// copy (run: 0 of 200 in every run).
type adapterHeap struct{ c *interp.CanonCaller }

func (a adapterHeap) Realloc(origPtr, origSize, align, newSize int) (int, error) {
	return guestHeap(a).Realloc(origPtr, origSize, align, newSize)
}

func (a adapterHeap) WriteBytes(ptr int, data []byte) error {
	pollCaller(a.c)
	return guestHeap(a).WriteBytes(ptr, data)
}

func (a adapterHeap) StoreInt(v uint64, ptr, nbytes int) error {
	pollCaller(a.c)
	return guestHeap(a).StoreInt(v, ptr, nbytes)
}

func (a adapterHeap) ReadBytes(ptr, n int) ([]byte, error) {
	pollCaller(a.c)
	return guestHeap(a).ReadBytes(ptr, n)
}

func (a adapterHeap) CheckRange(ptr, n int) error { return guestHeap(a).CheckRange(ptr, n) }

// StringEncoding is the caller's lower's `string-encoding` (#1663), as `guestHeap`'s is.
func (a adapterHeap) StringEncoding() canon.StringEncoding { return guestHeap(a).StringEncoding() }

// underCallerMark runs a sync callee's own code (its core invocation, or its `post-return`) with the waiting
// caller's agent marked blocked, through `CanonCaller.Blocking`, and runs it plainly when there is no caller
// (ADR 0104's amendment of 2026-10-18). The callee is another instance, so the span writes nothing of the
// caller's. `Blocking` ends in `leaveBlocked`, which polls, so the caller parks there if it was stopped
// meanwhile, before the adapter's result copy touches its memory.
func underCallerMark(caller *interp.CanonCaller, run func() ([]interp.Value, error)) ([]interp.Value, error) {
	if caller == nil {
		return run()
	}
	var out []interp.Value
	err := caller.Blocking(func() error {
		var rerr error
		out, rerr = run()
		return rerr
	})
	return out, err
}

// pollCaller is the adapter's safepoint poll on the caller's agent, and nothing when there is no caller.
func pollCaller(c *interp.CanonCaller) {
	if c != nil {
		c.Poll()
	}
}

// pendingLower is one argument whose payload must be placed in guest memory before the callee runs.
//
// It carries the **value** and the flat slots to patch, rather than pre-serialised bytes: the codec is
// what knows how a value becomes bytes, and a `list<string>` has no single byte string to hand over.
// It carries **only** what a pending argument needs. The allocation request it eventually makes is
// [allocRequest], a separate type — see that type for why they were one and are not.
type pendingLower struct {
	param   string // the parameter's name, for a refusal that says which argument failed
	val     canon.Value
	ptrSlot int
	lenSlot int
	// own, when set, makes this the lowering of a top-level `own<R>` of that host resource (ADR 0136): the
	// handle at val's index in held leaves it and is minted into the callee's table (def:lift_own from the
	// host's table, def:add_own into the callee's), and the callee's index lands at ptrSlot. lenSlot is unused.
	own  *hostResource
	held *hostResources
	// spill, when set, makes val the whole parameter list as a tuple, past MAX_FLAT_PARAMS flat values (#1701): it
	// is stored at one allocation through the callee's realloc, whose pointer lands at ptrSlot, the one flat word
	// the callee takes (def:lower_flat_values' spilled arm). lenSlot is unused.
	spill bool
	// end, when set, makes this the move of a top-level stream or future end an async cross-component lower passes
	// (ADR 0187): handle endIdx of `from`, the caller's async table, leaves it and joins the callee's
	// (def:lift_async_value, def:lower_async_value), and the callee's index lands at ptrSlot. val and lenSlot are
	// unused.
	end    *crossEnd
	endIdx int32
	from   *asyncHandles
	// cross, when set, makes this the move of a top-level own or borrow parameter an async cross-component call
	// passes (ADR 0198): handle handleIdx of the caller's table, `cross.from`, of type `handle`, as moveParams moves
	// one on a sync call. An own leaves it for the callee's (`give`), and a borrow is lent to the call
	// (`crossLends.lend`). The callee's index, or the definer's rep, lands at ptrSlot. val and lenSlot are unused.
	cross     *crossLends
	handle    *hostResource
	handleIdx int32
	borrow    bool
}

// lowerPending performs the pending lowerings and patches `flat` in place.
//
// It must be called **holding the instance's exclusive region** and before the callee is invoked. There
// are two callers, each holding it:
//   - `runLiftTask` for an async lift, holding its entry;
//   - `invokeSync` for a sync lift, holding the run slot (ADR 0103).
//
// This function does not acquire the region, because acquiring it here would mean releasing it between the
// allocation and the call, the thing the region exists to prevent.
//
// `caller` is the sync cross-component caller whose agent waits on this lowering, and nil when none does:
// `invokeSync` passes the sync adapter's (ADR 0104), and an async lift's entry passes nil.
func (f *compFunc) lowerPending(pend []pendingLower, flat []interp.Value, caller *interp.CanonCaller) error {
	for i := range pend {
		p := &pend[i]
		// **An end moves on this entry too, so one whose callee never enters stays the caller's** (ADR 0187). The model
		// lifts it from the caller's table in the lower's on_start, which the callee's canon_lift calls as its task
		// starts (def:canon_lower.on_start, def:lift_async_value), so a call cancelled before it starts leaves the end
		// where it was. The caller's words are read in the lower (liftAsAsyncImpl), and this is where its start is.
		if p.end != nil {
			if p.ptrSlot >= len(flat) {
				return fmt.Errorf("%w: the %s argument %q names flat slot %d of %d", ErrUnsupportedForm,
					valKindName(p.end.kind), p.param, p.ptrSlot, len(flat))
			}
			idx, err := moveEnd("a cross-component call's parameter", *p.end, p.from, f.h, p.endIdx)
			if err != nil {
				return err
			}
			flat[p.ptrSlot] = interp.I32(idx)
			continue
		}
		// **So does a guest caller's own or borrow** (ADR 0198), where the model's on_start lifts it
		// (def:canon_lower.on_start, def:lift_own, def:lift_borrow), so a call cancelled before it starts leaves the
		// caller's table as it was. A failure is the caller's guest's handle, so it is the trap the move gives.
		//
		// NEUTER, run (2026-12-23, darwin/arm64): patch the caller's index into the slot without moving it, and the
		// component-model lane's async/drop-cross-task-borrow.wast:305 and :307 trap at the callee's borrow of it,
		// "borrow: unknown handle index 1: this instance's table holds no handle there".
		if p.cross != nil {
			if p.ptrSlot >= len(flat) {
				return fmt.Errorf("%w: the %s argument %q names flat slot %d of %d", ErrUnsupportedForm,
					p.param, p.param, p.ptrSlot, len(flat))
			}
			var v interp.Value
			if p.borrow {
				var err error
				if v, err = p.cross.lend(p.handle, uint32(p.handleIdx)); err != nil { //nolint:gosec // the guest's i32 bits
					return err
				}
			} else {
				moved, err := p.cross.from.give(p.handle, p.handleIdx, p.cross.to)
				if err != nil {
					return err
				}
				v = interp.I32(moved)
			}
			flat[p.ptrSlot] = v
			continue
		}
		// **An own moves on this entry, inside the callee's task**, where the model's def:canon_lift lowers its
		// parameters (`lower_flat_values` after `task.start()`): def:add_own adds the handle to the callee's
		// table there, so no sibling entry can observe the index before the callee runs (ADR 0136). It needs no
		// memory and no realloc, and a call that ends before its entry leaves the handle in the host's table.
		//
		// NEUTER, run: patch the host's index into the slot without moving it, and
		// TestAHostCallIsAnsweredAtTaskReturnWhileTheTaskRuns' guest borrows an index its table does not hold.
		if p.own != nil {
			idx, ok := p.val.OwnHandle()
			if !ok || p.ptrSlot >= len(flat) {
				return fmt.Errorf("%w: own argument %q does not read as a handle at slot %d of %d",
					ErrUnsupportedForm, p.param, p.ptrSlot, len(flat))
			}
			moved, err := p.held.give(p.own, int32(idx), f.res)
			if err != nil {
				// The host's own handle, so a caller's mistake (#1129), and its text rather than the error:
				// give's refusal is the trap a guest's would be, and a host's bad handle must not lock the store
				// as a guest's trap does (isTrap would find a wrapped one).
				return fmt.Errorf("component: own argument %q: %s", p.param, err.Error())
			}
			flat[p.ptrSlot] = interp.I32(moved)
			continue
		}
		// The heap carries the ARGUMENT's kind, so every allocation the codec makes while lowering it —
		// including a `list<string>`'s per-element string allocations — is capped by the rule that
		// belongs to the argument rather than by one guessed per realloc.
		h := argHeap{f: f, param: p.param, kind: p.val.Type.Kind, caller: caller}

		// **A spilled parameter list is one allocation and one store** (#1701), def:lower_flat_values' spilled arm
		// with no out-param: `cx.allocate(alignment, elem_size)` of the tuple, whose two traps guestAlloc makes,
		// then `store` of the tuple there, each string or list inside it allocated through the same realloc.
		//
		// NEUTER, run: skip this arm, so nothing is allocated or stored and the callee reads its list at 0, and
		// values/alignment.wast:82 returns where the callee's realloc hands back a misaligned pointer,
		// async/cross-abi-calls.wast:489, :493 and :495's callees trap `unreachable`, and five rows of
		// TestACrossComponentCallPastSixteenFlatParametersLowersThemIntoTheCallee read 0, a zeroed list.
		if p.spill {
			if p.ptrSlot >= len(flat) {
				return fmt.Errorf("%w: the spilled parameter list names flat slot %d of %d",
					ErrUnsupportedForm, p.ptrSlot, len(flat))
			}
			ptr, err := h.Realloc(0, 0, canon.Alignment(p.val.Type), canon.ElemSize(p.val.Type))
			if err == nil {
				err = canon.StoreVia(h, p.val, ptr)
			}
			if err != nil {
				return argLowerErr(p.param, err)
			}
			flat[p.ptrSlot] = interp.I32(int32(uint32(ptr)))
			continue
		}

		// **The codec does the lowering.** Both arms are the model's `*_into_range` forms: they allocate
		// through the guest's realloc, write through the boundary accessor (which takes ADR 0073's growth
		// lock and resolves the image *inside* it — load-bearing, because the realloc may have grown the
		// memory to satisfy this very allocation), and hand back the pair for the flat slots.
		var (
			ptr, length int
			err         error
		)
		switch p.val.Type.Kind {
		case canon.KindString:
			if _, ok := p.val.Str(); !ok {
				return fmt.Errorf("%w: argument %q is tagged string but does not read as one",
					ErrUnsupportedForm, p.param)
			}
			// The value, not its Go string, so a lifted string keeps its source encoding and code-unit count
			// (def:store_string's `src_encoding`, #1663): a utf16 caller's string is sized by its units.
			ptr, length, err = canon.StoreStringValueIntoRange(h, p.val)
		case canon.KindList:
			// The element store is **injected**, and it is `StoreVia` — the same composable store the
			// host's WASI lowerings use and the differential verifies. So `list<u32>` today and
			// `list<string>` when a guest wants one go through one framing rather than two loops.
			ptr, length, err = canon.StoreListIntoRange(h, p.val, func(e canon.Value, at int) error {
				return canon.StoreVia(h, e, at)
			})
		default:
			return fmt.Errorf("%w: argument %q is a %s, which does not need guest memory and should not "+
				"have been deferred to the entry", ErrUnsupportedForm, p.param, p.val.Type.Kind)
		}
		if err != nil {
			return argLowerErr(p.param, err)
		}

		if p.ptrSlot >= len(flat) || p.lenSlot >= len(flat) {
			return fmt.Errorf("%w: argument %q names flat slots %d/%d of %d",
				ErrUnsupportedForm, p.param, p.ptrSlot, p.lenSlot, len(flat))
		}
		flat[p.ptrSlot] = patchWord(flat[p.ptrSlot], uint32(ptr))
		flat[p.lenSlot] = patchWord(flat[p.lenSlot], uint32(length))
	}
	return nil
}

// argLowerErr is a pending lowering's failure as the call's answer.
//
// **A trap is the answer, and passes through as itself** (#1660): the realloc's own, the
// def:LiftLowerContext.reallocate checks `guestAlloc` makes, and a write past the end of memory. Wrapped in
// `ErrUnsupportedForm`, as every error here was, the engine declined by name a call the reference traps.
//
// NEUTER THIS (wrap a trap like any other error), and values/realloc.wast's five rows read `unsupported` on the
// component-model lane again.
func argLowerErr(param string, err error) error {
	var tr *interp.Trap
	if errors.As(err, &tr) {
		return fmt.Errorf("lowering argument %q: %w", param, err)
	}
	return fmt.Errorf("%w: lowering argument %q: %w", ErrUnsupportedForm, param, err)
}

// patchWord is a deferred pointer or length written into its placeholder slot **in the slot's own core type**
// (ADR 0174). A top-level one's slot is an `i32`. A variant payload's may be an `i64`, where the variant's joined
// slot is (def:flatten_variant), and the model's `('i32', 'i64')` widening keeps the bits, so the word is the same
// 32-bit value in a wider type.
//
// NEUTER, run: write `interp.I32` whatever the slot, and TestAHostCallLowersAVariantsStringPayloadIntoAnI64Slot's
// case `s` fails with *"interp: "f" parameter 1 is i64, got i32"*. Its case `n` passes, since nothing is deferred.
func patchWord(slot interp.Value, w uint32) interp.Value {
	if slot.Type == bin.I64 {
		return interp.Value{Type: bin.I64, Bits: uint64(w)}
	}
	return interp.I32(int32(w))
}

// guestAlloc calls the lift's `cabi_realloc` to obtain `len(p.bytes)` bytes in guest memory.
//
// # An ordinary guest call, deliberately
//
// Through `inst.Invoke`, which is the same path an embedder's call takes: it creates the thread and
// stack, runs the safepoint poll, and is visible to a stop-the-world. `CanonCaller.Realloc` is the other
// way to reach a guest realloc and is **not** usable here — it works off a live call's stack and thread
// (`c.st`, `c.t`), which exist only inside a guest call, and argument lowering happens before one.
//
// Synthesizing a caller to borrow that path was the alternative and is refused: it would be a second
// route into guest code that the safepoint and lock controls have never been checked against.
//
// The four arguments are the canonical ABI's `cabi_realloc(orig_ptr, orig_size, align, new_size)`, with
// the first two zero because this is a fresh allocation rather than a resize.
// checkLowerSize refuses a payload too large to be worth asking the guest for, **before** the realloc.
//
// # This is stricter than the model, and the reason is worth stating
//
// On the **store** side the model only asserts `dst_byte_length <= REALLOC_I32_MAX` (2³²−1,
// definitions.py:store_string_copy:"dst_byte_length <= REALLOC_I32_MAX") — an `assert`, not a `trap_if`. The 2²⁸−1 cap is the **load** side's trap
// (def:load_string_from_range:"trap_if(byte_length > MAX_STRING_BYTE_LENGTH)", `MAX_STRING_BYTE_LENGTH`), and it is the one this engine already applies in
// `canon.LoadStringFromRange`.
//
// So refusing at the load cap here declines a string the model would store. That is deliberate: a string
// past that cap **can never be read back as one** — any `load_string` of it traps — so it is unusable in
// both directions, and the model's own module-level
// def:"assert(REALLOC_I32_MAX > 2 * MAX_STRING_BYTE_LENGTH)" is the statement that the two bounds are meant to sit in that relation. Asking a guest for a
// quarter-gigabyte allocation it is going to refuse is worse than declining before the call.
//
// **Factored so it can be called on its own**, which is what makes it testable without allocating a
// 256 MiB string: the check is about the length, so the test supplies a length.
//
// A `checkLowerCount` companion — `canon.ListByteLength` followed by this, so a `list<T>` and a `string`
// are bounded by one rule at one point — belongs beside it and is **deliberately not written yet**: the
// list *argument* lowering that would call it does not exist, and `deadcode` said so when it was written
// speculatively. The overflow guard itself is live, consumed by `canon.LoadList` on the lifting side of
// the same bound. *Decline speculative API with a consumer trigger*; the trigger is the list argument
// path.
// **The cap depends on the kind, which it did not until the #924 review.** A single string-shaped cap
// applied to every allocation, so a `list<u32>` of 100 million elements — 400 MB, which the model allows
// and which nothing stops a guest reading back — was refused with a message about strings.
//
//   - A **string** keeps the load-side 2²⁸−1 cap and ADR 0098's recorded divergence: a longer one could
//     be stored and never read back, because `load_string` traps past it.
//   - **Everything else** is bounded only by `REALLOC_I32_MAX`, which is the model's own bound on a
//     store (definitions.py:store_list_into_range:"assert(byte_length <= REALLOC_I32_MAX)") and is already enforced inside `canon.ListByteLength`. So a list needs
//     no second cap here, and imposing one would be this engine inventing a limit the ABI does not have.
func checkLowerSize(param string, kind canon.Kind, n int) error {
	if n < 0 {
		return fmt.Errorf("%w: argument %q has a negative byte length %d", ErrUnsupportedForm, param, n)
	}
	if kind == canon.KindString && n > canon.MaxStringByteLength {
		return fmt.Errorf("%w: argument %q is a %d-byte string, past the %d-byte cap a component string "+
			"can carry; a longer one could be stored but never read back, because a load of it traps "+
			"(definitions.py:load_string_from_range), so it is refused here rather than allocated for",
			ErrUnsupportedForm, param, n, canon.MaxStringByteLength)
	}
	if uint64(n) > canon.ReallocI32Max {
		return fmt.Errorf("%w: argument %q needs %d bytes, past the %d the Canonical ABI's 32-bit pointer "+
			"space can address", ErrUnsupportedForm, param, n, canon.ReallocI32Max)
	}
	return nil
}

// checkReallocated is def:LiftLowerContext.reallocate's two traps on the pointer a realloc returned, **whichever
// side's realloc it was**: the callee's, for an argument (`guestAlloc`, #1660), and the caller's, for a result or a
// host-produced value lowered into it (`guestHeap.Realloc`, #1662). The reference has one allocation path and checks
// it there, so this is one check with two callers rather than two copies. what names the lowering, for the message;
// inBounds is the memory's own range check, which takes the growth lock, so a realloc that grew the memory to answer
// is judged against the grown one.
//
// **The two traps, in the reference's order** (#1660): alignment, then bounds, so -1 for a `list<u32>` is the
// misalignment trap and not the bounds one (values/realloc.wast:124). Both were refused by name before #1660, and the
// bounds check was not made at all: a write past the end failed later, and a zero-byte request asked nothing, so an
// empty list lowered at any pointer. The caller's side made neither until #1662.
func checkReallocated(what string, ptr uint32, align, n int, inBounds func(off, n uint64) error) error {
	// **The misalignment trap** (definitions.py:LiftLowerContext.reallocate:"trap_if(ptr != align_to(ptr, alignment))";
	// at the previous pin, 2bed77e, the same check sat at each call site as `align_to(ptr, dst_alignment)`).
	// **Vacuous for a `string`**, whose alignment is 1, and stated unconditionally because the model states it so.
	//
	// NEUTER THIS check, run: values/realloc.wast:94 and values/alignment.wast:82 return on the component-model lane,
	// and TestACallerSideReallocsPointerIsCheckedAsTheCalleesIs' `misaligned` reads 82 where wasmtime traps, and
	// `misaligned-past-end` traps at the bounds rule below rather than at this one.
	if align > 0 && ptr%uint32(align) != 0 {
		return &interp.Trap{Reason: fmt.Sprintf("unaligned pointer: %s: the guest's realloc returned %#x, which is "+
			"not aligned to %d (def:LiftLowerContext.reallocate)", what, ptr, align)}
	}
	// **The bounds trap** (definitions.py:LiftLowerContext.reallocate:"trap_if(ptr + new_byte_length > len(self.opts.memory))"),
	// made for a zero-byte request too, as the model makes it.
	//
	// NEUTER THIS check, run: values/realloc.wast:67 and :111, each an empty list, return on the lane, and
	// TestACallerSideReallocsPointerIsCheckedAsTheCalleesIs' `empty-past-end` reads 65540 where wasmtime traps, and
	// `past-end` traps at the write rather than at this rule.
	if err := inBounds(uint64(ptr), uint64(n)); err != nil {
		var tr *interp.Trap
		if !errors.As(err, &tr) {
			return err
		}
		return &interp.Trap{Reason: fmt.Sprintf("out of bounds memory access: %s: the guest's realloc returned %#x "+
			"for %d byte(s), past the end of memory (def:LiftLowerContext.reallocate)", what, ptr, n)}
	}
	return nil
}

func (f *compFunc) guestAlloc(p allocRequest) (int, error) {
	// **Before the realloc**, so the guest is never asked for an allocation this engine would refuse to
	// use. The order is the point: checking after would mean a guest had already grown its memory by a
	// quarter of a gigabyte to satisfy a request about to be rejected.
	if err := checkLowerSize(p.param, p.kind, p.byteLen); err != nil {
		return 0, err
	}
	if f.reallocCore.inst == nil {
		return 0, fmt.Errorf("%w: argument %q is a %d-byte value that must live in guest memory, but this "+
			"lift declares no (realloc) canonopt — there is nowhere to put it",
			ErrUnsupportedForm, p.param, p.byteLen)
	}
	if f.mem == nil {
		return 0, fmt.Errorf("%w: argument %q must live in guest memory, but this lift declares no "+
			"(memory) canonopt", ErrUnsupportedForm, p.param)
	}
	// Through `InvokeMayNotLeave` (#990): the reference's `reallocate` clears `may_leave` for the call, so a
	// built-in or lowered import the realloc calls traps.
	res, err := f.reallocCore.inst.InvokeMayNotLeave(f.reallocCore.name, interp.I32(int32(uint32(p.origPtr))),
		interp.I32(int32(uint32(p.origSize))), interp.I32(int32(p.align)), interp.I32(int32(p.byteLen)))
	if err != nil {
		// A realloc that traps is the guest refusing the allocation, and the reference's answer is that trap
		// (#1660): it passes through as itself, with no `ErrUnsupportedForm` beside it, so the call traps
		// where the reference's does rather than reading as the engine's decline.
		return 0, fmt.Errorf("argument %q: the guest's realloc failed for %d byte(s): %w", p.param, p.byteLen, err)
	}
	if len(res) != 1 {
		return 0, fmt.Errorf("%w: argument %q: the guest's realloc returned %d value(s), want 1",
			ErrUnsupportedForm, p.param, len(res))
	}
	// **Unsigned**, as the reference reads it: its `ptrt` is `U32Type()` for a 32-bit memory, so -4 is
	// 0xfffffffc, aligned to 4 and past the end, and not "a negative address".
	ptr := uint32(res[0].Int32())
	if err := checkReallocated(fmt.Sprintf("argument %q", p.param), ptr, p.align, p.byteLen,
		func(off, n uint64) error { return interp.CheckBoundaryRange(f.mem, off, n) }); err != nil {
		return 0, err
	}
	// **A realloc's 0 is an address like any other** (#1661), as def:LiftLowerContext.reallocate reads it: its two
	// traps above are the whole check. This refused 0 for a non-empty request by name, as the engine's own stricter
	// decline, until a suite row's realloc answered 0 for every request (async/cross-abi-calls.wast's `$Memory`,
	// *"cheat -- there's never more than 1 allocation alive"*), which wasmtime 49.0.3 runs to its asserted answers.
	//
	// NEUTER, run: refuse it again, and async/cross-abi-calls.wast:489, :493 and :495 read `unsupported`, the last with
	// the lock its callee's decline sets (ADR 0186). Before that, :495 read a pass, the decline resolving its caller with
	// no value (#1717).
	//
	// Returned as an `int` because that is the codec's offset type, converted here at the one edge where
	// the guest's i32 becomes a host offset.
	return int(ptr), nil
}
