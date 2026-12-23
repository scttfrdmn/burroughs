// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"fmt"

	bin "github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// Guest-defined resources (#1251, ADR 0188).
//
// A component that defines `(type $R (resource (rep i32) (dtor $f)))` mints a resource type each time it is
// instantiated (def:ResourceType: an object compared by identity, with the instance that implements it and its
// destructor). Its handles live in the same per-instance table as a host type's (ADR 0117), as an `rt` minted for
// the type and the guest's own rep, with no Go object beside them.
//
//   - `canon resource.new $R` adds an own over the guest's rep (def:canon_resource_new), after the may_leave check.
//   - `canon resource.rep $R` reads the rep of a handle of $R (def:canon_resource_rep), with no may_leave check.
//   - `canon resource.drop $R` removes the handle with the reference's traps, and for an own runs $R's destructor
//     as a sync lift into the instance that defined $R, lowered into the dropping instance (def:canon_resource_drop).
//   - An own of $R crosses a sync cross-component call as a host type's does (`hostResources.give`): its rep moves
//     from one table to the other (def:lift_own, def:add_own).
//   - A borrow of $R crossing a sync cross-component call is lent for it (`crossLends`): the caller's handle is lent
//     until the callee returns, and the callee receives the rep when it defined $R, or a borrow handle counted in the
//     call's scope, which must be empty when the callee returns (def:lift_borrow, def:lower_flat_borrow).
//   - An own or borrow parameter of $R crosses an async cross-component call on the callee's entry, its borrows are
//     checked at `task.return` and `task.cancel`, and its lends end where the resolution is delivered (ADR 0198).
//   - A canon lift of one of the three built-ins is a component func like any other (#1763): it invokes the built-in
//     through a one-function forwarding instance (`forwardResourceBuiltin`).
//
// What this does not do yet, kept as named refusals (#1869): a handle of $R in an async call's result, in a spilled
// parameter list, or as a parameter of an async-typed sync lift, and an own of $R handed to the embedder. This said
// *"a guest type's own or borrow crossing an async call"* until ADR 0198 built the parameters.

// guestResource is what a guest-defined resource type carries beyond its number: its destructor, a sync lift of the
// defining instance's core function, or nil when the type declares none; and the defining instance's table, which a
// borrow lowered into that instance passes the rep to rather than a handle (def:pass_rep_not_handle).
type guestResource struct {
	dtor *compFunc
	impl *hostResources
}

// guestResourceName is the name a guest-defined type's traps and refusals use: the reference compares the type by
// identity and gives it no name.
const guestResourceName = "guest-defined resource"

// defineGuestResource mints the resource type one definition introduces in this instance (def:ResourceType). Its
// destructor is the core function the definition names, resolved now because the walk defines index spaces in
// order; the validator has judged its type `(i32) -> ()` (validator_res.go). It runs as a sync lift of the defining
// instance (def:canon_resource_drop:"callee = inst.store.lift(dtor, ft, opts, rt.impl_inst)"), so it carries this
// instance's tables and run slot as a canon lift's compFunc does.
func (w *walker) defineGuestResource(td TypeDef) *hostResource {
	g := &guestResource{impl: w.hostRes}
	if td.HasDtor && int(td.Dtor) < len(w.coreSpace[SpaceCoreFunc]) {
		g.dtor = &compFunc{
			core: w.coreSpace[SpaceCoreFunc][td.Dtor], sig: &FuncType{},
			threads: w.threads, h: w.async, res: w.hostRes, resAt: w.hostResourceAt,
		}
	}
	return &hostResource{rt: int(hostResourceNext.Add(1)), name: guestResourceName, guest: g}
}

// resourceBuiltinName names resource.new or resource.rep for a refusal.
func resourceBuiltinName(isNew bool) string {
	if isNew {
		return "resource.new"
	}
	return "resource.rep"
}

// guestHandleLocked is the rep and ownership of the handle at idx when it is live and of type t: def:Table.get's trap
// for an index the table does not hold, then the built-in's `trap_if(h.rt is not rt)`. r.mu must be held.
func (r *hostResources) guestHandleLocked(op string, t *hostResource, idx uint32) (rep uint32, own bool, err error) {
	h, gerr := r.table.Get(int(idx))
	if gerr != nil {
		return 0, false, &interp.Trap{Reason: fmt.Sprintf("%s: unknown handle index %d: this instance's table holds "+
			"no handle there (def:Table.get)", op, idx)}
	}
	if h.RT() != t.rt {
		return 0, false, &interp.Trap{Reason: fmt.Sprintf("%s: handle index %d used with the wrong type: it holds "+
			"another resource type than the %s its operand names", op, idx, t.name)}
	}
	return h.Rep(), h.Own(), nil
}

// addGuestOwnLocked adds an own of guest type t over rep (def:Table.add), trapping when the table is full. It does
// not record the type in `types`, which closeAll reads for a host type's destructor. r.mu must be held.
func (r *hostResources) addGuestOwnLocked(op string, t *hostResource, rep uint32) (int32, error) {
	if r.table.Full() {
		return 0, &interp.Trap{Reason: op + ": this instance's handle table is full (def:Table.add)"}
	}
	return int32(r.table.Add(t.rt, rep, true)), nil //nolint:gosec // an index is below the table's maximum, 2^28-1
}

// guestNewFunc is `canon resource.new` of guest type t (def:canon_resource_new): an own over the guest's rep, at the
// index the table's free list gives. The may_leave check is the binding's (mayLeaveGuard).
func (r *hostResources) guestNewFunc(t *hostResource) interp.CanonFunc {
	return func(_ *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("component: resource.new: got %d core args, want 1 (rep)", len(args))
		}
		r.mu.Lock()
		idx, err := r.addGuestOwnLocked("resource.new", t, uint32(args[0].Int32()))
		r.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return []interp.Value{interp.I32(idx)}, nil
	}
}

// guestRepFunc is `canon resource.rep` of guest type t (def:canon_resource_rep): the rep of a live handle of t.
func (r *hostResources) guestRepFunc(t *hostResource) interp.CanonFunc {
	return func(_ *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("component: resource.rep: got %d core args, want 1 (handle)", len(args))
		}
		r.mu.Lock()
		rep, _, err := r.guestHandleLocked("resource.rep", t, uint32(args[0].Int32()))
		r.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return []interp.Value{interp.I32(int32(rep))}, nil //nolint:gosec // the rep is the guest's i32, carried as its bits
	}
}

// guestDropFunc is `canon resource.drop` of guest type t (def:canon_resource_drop), bound in this walker's instance.
// The handle leaves the table with the reference's traps, an unknown index, the wrong type, and a lend outstanding;
// then an own's destructor runs, outside the table's lock, as a sync call into the instance that defined t. The call
// carries the dropping Thread's run chain, as a sync cross-component lower does (`callerChainContext`), so a
// destructor in the dropping instance re-enters the slot its caller holds rather than waiting on it.
//
// NEUTER, run: return before the destructor, and the component-model lane's linking/unit:727 reads 0 where the suite
// asserts 10, with 18 more rows of linking/unit and async/reentrance:198. And call the destructor under
// context.Background() rather than callerChainContext, and TestADropRunsItsDestructorInTheDefiningInstance's
// self-drop() does not return within 10s.
func (w *walker) guestDropFunc(t *hostResource) interp.CanonFunc {
	r := w.hostRes
	return func(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("component: resource.drop: got %d core args, want 1 (handle)", len(args))
		}
		idx := uint32(args[0].Int32())
		r.mu.Lock()
		rep, own, err := r.guestHandleLocked("resource.drop", t, idx)
		if err == nil {
			h, derr := r.table.Drop(int(idx), t.rt)
			if derr != nil {
				err = &interp.Trap{Reason: fmt.Sprintf("resource.drop: handle index %d is lent to a call in progress "+
					"(def:canon_resource_drop:\"trap_if(h.num_lends != 0)\"): %v", idx, derr)}
			} else {
				// A borrow handle's drop lowers its task's count (def:canon_resource_drop:"h.borrow_scope.num_borrows -= 1").
				h.EndBorrow()
			}
		}
		r.mu.Unlock()
		if err != nil {
			return nil, err
		}
		if !own || t.guest.dtor == nil {
			return nil, nil
		}
		_, err = t.guest.dtor.invokeWithCaller(w.callerChainContext(c), []interp.Value{interp.I32(int32(rep))}, c) //nolint:gosec // the rep's bits
		return nil, err
	}
}

// resourceBuiltinExtern binds one of the three resource built-ins, typed ft, for a core module's import or for a
// lift of the built-in (forwardResourceBuiltin).
//
// A canon resource.drop of a host resource type is real (ADR 0117): it removes the handle from this instance's
// table, traps on an outstanding lend, and runs the type's destructor for an own. It was `dropNoop` for every type,
// so a dropped handle stayed in the host's maps for the life of the Host.
//
// **A type the host does not implement traps on an index the table does not hold** (#1639), as the model's drop
// does, and leaves a live one alone: see dropUnnamedFunc. It was a no-op, which returned for every index. A type a
// guest defines has a real drop since ADR 0188 (guestDropFunc).
//
// resource.new and resource.rep of a type a guest defines (ADR 0188). new checks may_leave, as
// def:canon_resource_new does, and rep does not, as def:canon_resource_rep does not.
func (w *walker) resourceBuiltinExtern(d coreDef, ft bin.FuncType) interp.Extern {
	if d.resourceDrop {
		drop := w.hostRes.dropUnnamedFunc()
		// NEUTER THIS arm (bind dropUnnamedFunc for every type), and TestHostResourceDropRunsTheDestructorOnce
		// counts no destructor run.
		switch {
		case d.resType != nil && d.resType.guest != nil:
			drop = w.guestDropFunc(d.resType)
		case d.resType != nil:
			drop = w.hostRes.dropFunc(d.resType)
		}
		return w.lowerExtern(ft, mayLeaveGuard("resource.drop", drop), interp.CanonOptions{})
	}
	if d.resType == nil || d.resType.guest == nil {
		return w.lowerExtern(ft, func(_ *interp.CanonCaller, _ []interp.Value) ([]interp.Value, error) {
			return nil, fmt.Errorf("%w: %s names a resource type this component does not define",
				ErrUnsupportedForm, resourceBuiltinName(d.resourceNew))
		}, interp.CanonOptions{})
	}
	if d.resourceNew {
		return w.lowerExtern(ft, mayLeaveGuard("resource.new", w.hostRes.guestNewFunc(d.resType)), interp.CanonOptions{})
	}
	return w.lowerExtern(ft, w.hostRes.guestRepFunc(d.resType), interp.CanonOptions{})
}

// forwardModule is a core module that imports one function, `"" "f"`, and exports a function `f` that calls it with
// its one argument, in the binary format, for each of the resource built-ins' two core types: `(i32) -> i32` for new
// and rep, `(i32) -> ()` for drop. The export is a Wasm function, not the import re-exported, because interp does not
// call a re-exported host function from outside (decision 0069), and a built-in is a host function.
var forwardModule = map[bool][]byte{
	true: { // (i32) -> i32
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
		0x01, 0x06, 0x01, 0x60, 0x01, 0x7f, 0x01, 0x7f, // type 0
		0x02, 0x06, 0x01, 0x00, 0x01, 'f', 0x00, 0x00, // import "" "f" (func (type 0))
		0x03, 0x02, 0x01, 0x00, // func 1 has type 0
		0x07, 0x05, 0x01, 0x01, 'f', 0x00, 0x01, // export "f" (func 1)
		0x0a, 0x08, 0x01, 0x06, 0x00, 0x20, 0x00, 0x10, 0x00, 0x0b, // func 1: local.get 0, call 0, end
	},
	false: { // (i32) -> ()
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
		0x01, 0x05, 0x01, 0x60, 0x01, 0x7f, 0x00,
		0x02, 0x06, 0x01, 0x00, 0x01, 'f', 0x00, 0x00,
		0x03, 0x02, 0x01, 0x00,
		0x07, 0x05, 0x01, 0x01, 'f', 0x00, 0x01,
		0x0a, 0x08, 0x01, 0x06, 0x00, 0x20, 0x00, 0x10, 0x00, 0x0b,
	},
}

// forwardResourceBuiltin is the core func a canon lift of a resource built-in invokes (#1763): a one-function core
// instance whose export `f` is the built-in. The model lifts any core function, and a built-in is one
// (def:canon_lift's `callee`). Every lift path invokes a core func by its instance and export name, so the built-in
// is given both rather than each path a second way to call. The instance is closed with the walk's.
//
// NEUTER, run: return d as it is, with no instance, and the lane's async/dtor-context-is-zero.wast:53 and :158 read
// `unsupported` again, the lower of each lift binding the stub host's refusal. async/drop-cross-task-borrow.wast:305,
// :307 and :309 lift resource.new too, and read it from the stub host then; with the lift they declined later, at the
// async lower of a guest borrow, until ADR 0198 built it.
func (w *walker) forwardResourceBuiltin(d coreDef) (coreDef, error) {
	results := []bin.ValType{bin.I32}
	if d.resourceDrop {
		results = nil
	}
	ft := bin.FuncType{Params: []bin.ValType{bin.I32}, Results: results}
	m, err := (&bin.Decoder{}).DecodeModule(forwardModule[!d.resourceDrop])
	if err != nil {
		return coreDef{}, fmt.Errorf("component: the lift of %s: its forwarding module: %w", resourceBuiltinKind(d), err)
	}
	ext := w.resourceBuiltinExtern(d, ft)
	in, trap, err := interp.InstantiateLinked(m, func(mod, name string) (interp.Extern, bool) {
		return ext, mod == "" && name == "f"
	})
	if err == nil && trap != nil {
		err = trap
	}
	if err != nil {
		return coreDef{}, fmt.Errorf("component: the lift of %s: its forwarding instance: %w", resourceBuiltinKind(d), err)
	}
	w.toClose = append(w.toClose, in)
	ex, _ := in.Export("f")
	return coreDef{extern: ex, inst: in, name: "f"}, nil
}

// resourceBuiltinKind names a resource built-in's coreDef for an error.
func resourceBuiltinKind(d coreDef) string {
	if d.resourceDrop {
		return "resource.drop"
	}
	return resourceBuiltinName(d.resourceNew)
}
