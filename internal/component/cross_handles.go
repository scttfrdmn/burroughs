// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"fmt"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// A cross-component call's handles (#1281).
//
// # A handle is an index into its holder's table, so it cannot cross as a word
//
// `own`, `borrow`, `stream`, `future` and `error-context` flatten to one i32, and the sync arm of
// `bindCrossComponent` passed it through with the scalars. But each nested instance has its own tables
// (`walkComponent` builds `hostRes` and `async` per instance), so the caller's index named whatever sat at
// that index in the callee's. Measured on `xc-own-param.wasm`: the parent passes its stdout handle, index 1,
// and the child's index 1 is its own stderr handle. wasmtime 49.0.3 prints the child's line on stdout and
// hands the child index 2; Burroughs printed it on stderr, handed the child 1, and the child's drop of the
// handle it was given destroyed its own stderr handle.
//
// The pin never passes the index. It **moves the handle**: the caller's lift takes it out of the caller's
// table (def:lift_own:"h = cx.inst.handles.remove(i)") and the callee's lower adds it to the callee's
// (def:add_own:"return cx.inst.handles.add(h)"), and a result moves back the same way.
//
// # What moves, and what is refused by name
//
//   - **A top-level `own<R>` of a host resource, as a parameter or as the result of a sync call, moves.** The
//     object leaves the caller's table and is minted into the callee's (`hostResources.give`), which is the
//     whole of def:lift_own and def:add_own for a resource whose implementation is the host. An own of a
//     guest-defined resource moves the same way, carrying the guest's rep (ADR 0188).
//   - **A `borrow` is refused.** The pin lends it for the subtask (def:lift_borrow:"cx.borrow_scope.add_lender(h)"),
//     releases the lend at def:Subtask.deliver_resolve, and counts it against the callee's task, which traps
//     if a borrow outlives it (def:Task.return_:"trap_if(self.num_borrows > 0)"). This engine models no borrow
//     scope, so moving the handle without that accounting would admit what the pin traps.
//   - **A top-level `stream` or `future` of a number element moves** (ADR 0187): the end leaves the caller's
//     async table and enters the callee's, and its copy state stays under the store's one lock. This bullet read
//     *"A `stream` or `future` is refused"* from #1281 until ADR 0188's slice, a release after ADR 0187 built it.
//   - **An `error-context`, an `own` of a resource this engine resolved to no type, and any handle inside a
//     record, tuple, option, result, variant or list are refused**, as is a handle in a signature that crosses
//     through the adapter or through an async lower: none of those paths moves one.
//
// A signature with no handle in it is untouched, so every cross-component call that worked still does.

// crossOwn is one top-level `own<R>` parameter: the flat word it occupies and its host resource type.
type crossOwn struct {
	word int
	t    *hostResource
}

// crossEnd is one top-level stream or future end a cross-component call moves (ADR 0187): the flat word it occupies,
// its kind, and the element its type names, which the end must carry (def:lift_async_value:"trap_if(end.t != t)").
type crossEnd struct {
	word int
	kind ValKind
	elem *elemType
}

// crossHandles is what a cross-component signature's handles need at the boundary: the `own<R>` parameters
// to move from the caller's table into the callee's, and the `own<R>` result to move back, and the stream and
// future ends that move the same way (ADR 0187). The zero value moves nothing.
type crossHandles struct {
	params    []crossOwn
	result    *hostResource
	ends      []crossEnd
	resultEnd *crossEnd
}

// moves reports whether the signature carries an own that moves.
func (p crossHandles) moves() bool { return len(p.params) > 0 || p.result != nil }

// movesEnds reports whether the signature carries a stream or future end that moves.
func (p crossHandles) movesEnds() bool { return len(p.ends) > 0 || p.resultEnd != nil }

// numberElemOf is the descriptor of stream or future type vt's element when the element is none or a number, the
// elements whose copy between two instances' ends is the byte copy one instance's makes (ADR 0187); false for any
// other, whose copy between two instances is a lift and a lower through the reader's options, which no copy here makes.
func numberElemOf(vt ValType) (*elemType, bool) {
	if vt.Elem == nil {
		return &elemType{known: true, modeled: true, align: 1, numeric: true}, true
	}
	e := &elemType{known: true, modeled: true, numeric: true}
	switch vt.Elem.Kind {
	case VS8, VU8, VS16, VU16, VS32, VU32, VS64, VU64:
	case VF32:
		e.float = 32
	case VF64:
		e.float = 64
	default:
		return nil, false
	}
	ct, err := canonTypeOf(*vt.Elem)
	if err != nil {
		return nil, false
	}
	e.t, e.size, e.align = &ct, canon.ElemSize(ct), canon.Alignment(ct)
	return e, true
}

// crossEndOf plans a top-level stream or future at `where`, or refuses it by name when its element is not one a copy
// between two instances' ends carries.
func crossEndOf(where string, vt ValType, word int) (crossEnd, error) {
	el, ok := numberElemOf(vt)
	if !ok {
		return crossEnd{}, crossHandleRefusal(where, vt.Kind, "its element is not a number, and a copy between two "+
			"instances' ends of one is a lift from the writer's memory and a lower through the reader's options "+
			"(def:ReadableGuestBuffer.read, def:WritableGuestBuffer.write), which this engine's copy does not make (#1747)")
	}
	return crossEnd{word: word, kind: vt.Kind, elem: el}, nil
}

// crossHandlesOf plans a cross-component call's handles, or refuses its signature by name when it carries a
// handle this boundary does not move (see the file comment). The signature is the callee's lift's, so an own's
// resource is resolved by the callee's walk (`compFunc.resAt`). Every instance in a composition shares the
// host's resource types, so the type it resolves to is the caller's too.
func crossHandlesOf(callee *compFunc) (crossHandles, error) {
	var plan crossHandles
	sig := callee.sig
	if sig == nil {
		return plan, nil
	}
	word, counted := 0, true
	for _, p := range sig.Params {
		where := fmt.Sprintf("parameter %q", p.Name)
		if p.Type.Kind == VOwn {
			t, err := callee.crossOwnType(where, p.Type)
			if err != nil {
				return crossHandles{}, err
			}
			if !counted {
				return crossHandles{}, crossHandleRefusal(where, VOwn, "the parameters before it cannot be "+
					"counted in flat words, so the word to move cannot be found")
			}
			plan.params = append(plan.params, crossOwn{word: word, t: t})
		} else if p.Type.Kind == VStream || p.Type.Kind == VFuture {
			if !counted {
				return crossHandles{}, crossHandleRefusal(where, p.Type.Kind, "the parameters before it cannot be "+
					"counted in flat words, so the word to move cannot be found")
			}
			e, err := crossEndOf(where, p.Type, word)
			if err != nil {
				return crossHandles{}, err
			}
			plan.ends = append(plan.ends, e)
		} else if k, ok := handleIn(p.Type, 0); ok {
			return crossHandles{}, crossHandleRefusal(where, k, whyNotMoved(k, p.Type.Kind))
		}
		if n, ok := flatWords(p.Type); ok {
			word += n
		} else {
			counted = false
		}
	}
	if sig.Result != nil {
		if sig.Result.Kind == VOwn {
			t, err := callee.crossOwnType("result", *sig.Result)
			if err != nil {
				return crossHandles{}, err
			}
			plan.result = t
		} else if sig.Result.Kind == VStream || sig.Result.Kind == VFuture {
			e, err := crossEndOf("result", *sig.Result, 0)
			if err != nil {
				return crossHandles{}, err
			}
			plan.resultEnd = &e
		} else if k, ok := handleIn(*sig.Result, 0); ok {
			return crossHandles{}, crossHandleRefusal("result", k, whyNotMoved(k, sig.Result.Kind))
		}
	}
	return plan, nil
}

// crossOwnType resolves a top-level own's resource to the host type, or the guest-defined one (ADR 0188), whose
// table entries it moves, through the callee's type index space. `vt.Resource` is not asked: in a nested component
// it is the identity spelled by the nested component's own import name (`streams::output-stream`), which names no
// host type.
func (f *compFunc) crossOwnType(where string, vt ValType) (*hostResource, error) {
	if f.resAt != nil {
		if t := f.resAt(vt.Ref); t != nil {
			return t, nil
		}
	}
	return nil, crossHandleRefusal(where, VOwn, fmt.Sprintf("its resource %q is neither one the host implements "+
		"nor one a guest defines, as this engine resolved the callee's types", vt.Resource))
}

// handleIn reports the first handle kind anywhere in vt, itself included.
func handleIn(vt ValType, depth int) (ValKind, bool) {
	if depth > 32 {
		return 0, false // unmodeledValKind's bound, for a hand-built cyclic type
	}
	sub := func(p *ValType) (ValKind, bool) {
		if p == nil {
			return 0, false
		}
		return handleIn(*p, depth+1)
	}
	switch vt.Kind {
	case VOwn, VBorrow, VStream, VFuture, VErrorContext:
		return vt.Kind, true
	case VList, VOption:
		return sub(vt.Elem)
	case VResult:
		if k, ok := sub(vt.Ok); ok {
			return k, true
		}
		return sub(vt.Err)
	case VVariant:
		for _, c := range vt.Cases {
			if k, ok := sub(c.Type); ok {
				return k, true
			}
		}
	case VRecord:
		for _, f := range vt.Fields {
			if k, ok := handleIn(f.Type, depth+1); ok {
				return k, true
			}
		}
	case VTuple:
		for _, e := range vt.Elems {
			if k, ok := handleIn(e, depth+1); ok {
				return k, true
			}
		}
	default:
	}
	return 0, false
}

// whyNotMoved is the refusal's reason for a handle kind found where the boundary does not move it. `outer` is
// the kind of the value it was found in, which differs from k when the handle is nested.
func whyNotMoved(k, outer ValKind) string {
	switch k {
	case VBorrow:
		return "the pin lends a borrow for the subtask and counts it against the callee's task " +
			"(def:lift_borrow, def:add_borrow), and this engine models no borrow scope"
	case VStream, VFuture:
		return "moving an end between two instances' tables (def:lift_async_value, def:lower_async_value) " +
			"would leave its two ends' copy state under two tables' locks"
	case VErrorContext:
		return "an error-context is an index into the caller's table, and no table here moves one"
	default:
		return fmt.Sprintf("an own inside a %s is not at a position this boundary moves", valKindName(outer))
	}
}

// crossHandleRefusal is the by-name refusal of a cross-component signature carrying a handle this boundary
// does not move. It is bound at bind and fires at call, the shape every refusal in bindCrossComponent has,
// because the resolver has no error channel.
func crossHandleRefusal(where string, k ValKind, why string) error {
	return fmt.Errorf("%w: a cross-component call whose %s carries %s is not carried yet: %s, so the "+
		"caller's index would name whatever the callee's table holds there (#1281)",
		ErrUnsupportedForm, where, valKindName(k), why)
}

// moveParams moves each own parameter from the caller's table into the callee's (def:lift_own, then def:add_own),
// and each stream or future end from the caller's async table into the callee's (def:lift_async_value, then
// def:lower_async_value, ADR 0187), in the order of their words, returning the callee's flat words. The words are
// copied, so the caller's slice is untouched.
func (p crossHandles) moveParams(from, to *hostResources, fromA, toA *asyncHandles, args []interp.Value) ([]interp.Value, error) {
	if len(p.params) == 0 && len(p.ends) == 0 {
		return args, nil
	}
	out := append([]interp.Value(nil), args...)
	oi, ei := 0, 0
	for oi < len(p.params) || ei < len(p.ends) {
		if ei == len(p.ends) || (oi < len(p.params) && p.params[oi].word < p.ends[ei].word) {
			o := p.params[oi]
			oi++
			if o.word >= len(out) {
				return nil, &interp.Trap{Reason: fmt.Sprintf("a cross-component call's own parameter is flat "+
					"word %d of %d", o.word, len(out))}
			}
			idx, err := from.give(o.t, out[o.word].Int32(), to)
			if err != nil {
				return nil, err
			}
			out[o.word] = interp.I32(idx)
			continue
		}
		e := p.ends[ei]
		ei++
		if e.word >= len(out) {
			return nil, &interp.Trap{Reason: fmt.Sprintf("a cross-component call's %s parameter is flat word %d of %d",
				valKindName(e.kind), e.word, len(out))}
		}
		idx, err := moveEnd("a cross-component call's parameter", e, fromA, toA, out[e.word].Int32())
		if err != nil {
			return nil, err
		}
		out[e.word] = interp.I32(idx)
	}
	return out, nil
}

// moveResult moves an own result from the callee's table into the caller's, or a stream or future end from the
// callee's async table into the caller's (ADR 0187), returning the caller's flat words. A signature whose result is
// neither returns them unchanged.
func (p crossHandles) moveResult(from, to *hostResources, fromA, toA *asyncHandles, flat []interp.Value) ([]interp.Value, error) {
	if p.result == nil && p.resultEnd == nil {
		return flat, nil
	}
	if len(flat) != 1 {
		return nil, &interp.Trap{Reason: fmt.Sprintf("a cross-component call's handle result arrived as %d flat "+
			"value(s), want 1", len(flat))}
	}
	if p.resultEnd != nil {
		idx, err := moveEnd("a cross-component call's result", *p.resultEnd, fromA, toA, flat[0].Int32())
		if err != nil {
			return nil, err
		}
		return []interp.Value{interp.I32(idx)}, nil
	}
	idx, err := from.give(p.result, flat[0].Int32(), to)
	if err != nil {
		return nil, err
	}
	return []interp.Value{interp.I32(idx)}, nil
}

// moveEnd moves end i of a stream or future from table `from` into `to`: def:lift_async_value takes it out of `from`,
// with its four traps, and def:lower_async_value adds it to `to`, where it takes an index (ADR 0187). Its copy state is
// the end's and moves with it, and its other end stays where it was minted: both tables are under one lock, the store's,
// so every copy between the two ends is guarded wherever their indices live. `op` names the crossing for a trap.
func moveEnd(op string, e crossEnd, from, to *asyncHandles, i int32) (int32, error) {
	if from == nil || to == nil || from.mu != to.mu {
		return 0, fmt.Errorf("%w: %s carries a %s end between two tables that are not one store's, so its copy "+
			"state would be under two locks (ADR 0187)", ErrUnsupportedForm, op, valKindName(e.kind))
	}
	from.mu.Lock()
	defer from.mu.Unlock()
	end, err := from.takeEndLocked(op, e, uint32(i))
	if err != nil {
		return 0, err
	}
	return int32(to.giveEndLocked(end)), nil
}

// takeEndLocked is def:lift_async_value: handle i must be a readable end of e's kind and element, IDLE and joined to
// no set, each a trap in the pin's order, and it leaves this table (def:Table.remove). The caller holds mu.
//
// A writable end never crosses: a stream or future type in a signature names the readable end, and the pin's lift takes
// only a ReadableEndT.
func (h *asyncHandles) takeEndLocked(op string, e crossEnd, i uint32) (any, error) {
	switch e.kind {
	case VStream:
		// def:lift_async_value:"trap_if(not isinstance(end, ReadableEndT))", and def:Table.get's trap on an index
		// with no entry, through def:Table.remove.
		re, ok := handleAt[*readableStreamEnd](h, i)
		if !ok {
			return nil, wrongKindTrap(op, i, "a readable stream end", "def:lift_async_value")
		}
		if !re.elem.same(e.elem) {
			return nil, &interp.Trap{Reason: fmt.Sprintf("%s: end %d is a stream of a different type: its element is "+
				"%s, and the signature's is %s (def:lift_async_value: trap_if(end.t != t))", op, i, re.elem, e.elem)}
		}
		if re.state != copyStateIdle {
			return nil, &interp.Trap{Reason: fmt.Sprintf("%s: cannot lift stream end %d: it is not IDLE (state %s) "+
				"(def:lift_async_value: trap_if(end.state != End.State.IDLE))", op, i, re.state.name())}
		}
		if re.set != nil {
			return nil, &interp.Trap{Reason: fmt.Sprintf("%s: cannot lift stream end %d: it is joined to a waitable "+
				"set (def:lift_async_value: trap_if(end.in_waitable_set()))", op, i)}
		}
		h.removeLocked(i)
		return re, nil
	default:
		fe, ok := handleAt[*readableFutureEnd](h, i)
		if !ok {
			return nil, wrongKindTrap(op, i, "a readable future end", "def:lift_async_value")
		}
		if fe.hostHeld {
			return nil, &interp.Trap{Reason: fmt.Sprintf("%s: end %d was handed to the host already, so this "+
				"instance does not hold it (def:Table.get)", op, i)}
		}
		if !fe.elem.same(e.elem) {
			return nil, &interp.Trap{Reason: fmt.Sprintf("%s: end %d is a future of a different type: its payload is "+
				"%s, and the signature's is %s (def:lift_async_value: trap_if(end.t != t))", op, i, fe.elem, e.elem)}
		}
		// A reader the host completed first is IDLE in the pin's terms, as future.read reads it (hostFirst).
		hostFirst := fe.resolved && !fe.hasRead && !fe.delivered && fe.result == copyCompleted
		if !hostFirst && (fe.resolved || fe.hasRead) {
			return nil, &interp.Trap{Reason: fmt.Sprintf("%s: cannot lift future end %d: it is not IDLE, a read is "+
				"pending or its value was taken (def:lift_async_value: trap_if(end.state != End.State.IDLE))", op, i)}
		}
		if fe.set != nil {
			return nil, &interp.Trap{Reason: fmt.Sprintf("%s: cannot lift future end %d: it is joined to a waitable "+
				"set (def:lift_async_value: trap_if(end.in_waitable_set()))", op, i)}
		}
		h.removeLocked(i)
		return fe, nil
	}
}

// giveEndLocked is def:lower_async_value: end joins this table and takes its index there. The caller holds mu.
func (h *asyncHandles) giveEndLocked(end any) int {
	idx := h.addLocked(end)
	switch x := end.(type) {
	case *readableStreamEnd:
		x.index = idx
	case *readableFutureEnd:
		x.index = idx
	}
	return idx
}

// give moves an own<t> from this table into another (def:lift_own here, def:add_own there): the handle
// leaves this table, refused as the pin refuses it if it is not held, names another type, is lent or is a
// borrow, and its object is minted into `to` under a rep of `to`'s. The two locks are never held together.
//
// **A guest-defined type's own keeps its rep** (ADR 0188): the rep is the guest's number, carried from one table to
// the other as def:lift_own returns it and def:add_own adds it, with no object beside it.
//
// NEUTER, run: mint a guest type's own as a host type's, and the component-model lane's linking/unit:790 reads 2 where
// the suite asserts 9: the destructor receives the receiving table's rep rather than the guest's.
func (r *hostResources) give(t *hostResource, idx int32, to *hostResources) (int32, error) {
	r.mu.Lock()
	rep, err := r.table.LiftOwn(int(idx), t.rt)
	if err != nil {
		r.mu.Unlock()
		return 0, resourceTrap("own transfer", t, idx, err)
	}
	if t.guest != nil {
		r.mu.Unlock()
		to.mu.Lock()
		defer to.mu.Unlock()
		return to.addGuestOwnLocked("own transfer", t, rep)
	}
	obj := r.objs[rep]
	delete(r.objs, rep)
	r.mu.Unlock()
	return to.mint(t, obj), nil
}
