// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"errors"
	"fmt"
	"slices"
	"weak"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// ADR 0165, contract §7 S-3: every continuation stack is enumerable and walkable at a §3 stop. The record stack is
// the map, so a walk reads records and builds nothing at a switch. Internal only, under `gate:stack-switching`
// (Scott's ruling 2 on #1517): nothing outside the package calls it, and a public walk waits for its consumer.
//
// **A walk reads each fiber through its owner** (`st.recs`, `c.fib.recs`), as `handlerFor` does, and holds no fiber
// of its own: `TestEveryFiberIsMadeInsideItsOwner` keeps a fiber where it is made, and a walk has no reason to move one.

// walkedFrame is one frame a walk presents (ADR 0165 (a)). Its slices are copies, so a walker can keep them past the
// stop.
type walkedFrame struct {
	// owner is the instance whose module fn belongs to, and fn its index in that instance's function index space.
	owner *Instance
	fn    uint32
	// pc is where the frame resumes, an instruction index into fn's body: its last call's pc+1, or 0 at its entry.
	// A back-edge poll does not publish it (ADR 0162), so the running frame of a parked agent names its last call.
	pc   int
	kind recKind
	// locals is the frame's local storage. Local i is `localRefs[i]` when `isRef[i]`, and `localNums[i]` otherwise,
	// with a v128's high half in `localHi[i]`. A function with no reference local has no `localRefs` or `isRef`.
	localNums, localHi []uint64
	localRefs          []ref
	isRef              []bool
	// nums and refs are the frame's operand slots, oldest first, numeric and reference apart. A v128 operand takes
	// two numeric slots.
	nums []uint64
	refs []ref
}

// walkedStack is one stack a walk presents, oldest frame first.
type walkedStack struct {
	// thread is the agent whose running stack this is, and nil for a suspended continuation.
	thread *thread
	// cont is the head of the suspended continuation this is, and nil for an agent's running stack.
	cont   *contObj
	frames []walkedFrame
}

// errWalkNotStopped is a walk asked for outside a stop that holds: S-3 asks for one at a §3 stop, and only then is
// no agent pushing a record or changing a continuation's state (ADR 0165 (c)).
var errWalkNotStopped = errors.New("interp: a continuation walk needs a §3 stop that holds (contract §7 S-3)")

// walk presents every stack of in's world at a stop (ADR 0165 (a)): each agent's running stacks, then each live
// suspended continuation's, oldest frame first. It takes the stop's own lock and no other (ADR 0165 (c)), and prunes
// the registry as it reads it.
//
// **Its precondition is that one world reaches its continuations** (ADR 0165 (i)). A stop is per instance, so an
// agent of another instance's world, holding a reference that crossed through an imported table, a global or a host
// function, could resume a continuation this walk is reading. Nothing checks it, because every check is on `resume`'s
// path, and the walk's one consumer runs one instance per world (G1).
func (in *Instance) walk() ([]walkedStack, error) {
	w := &in.world
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.resume == nil || !w.atSafepointLocked() {
		return nil, errWalkNotStopped
	}
	idx := funcIndexes{}
	var out []walkedStack
	for _, t := range w.live {
		for _, st := range t.stacks {
			frames, err := idx.running(st)
			if err != nil {
				return nil, err
			}
			out = append(out, walkedStack{thread: t, frames: frames})
		}
	}
	w.pruneContsLocked()
	for _, wp := range w.conts {
		c := wp.Value()
		if c == nil || c.state.Load()&contPhaseMask != contSuspended {
			continue
		}
		frames, err := idx.suspended(c)
		if err != nil {
			return nil, err
		}
		out = append(out, walkedStack{cont: c, frames: frames})
	}
	return out, nil
}

// funcIndexes answers a function's index in its owner's index space, built once per owner a walk meets: a record
// names its function by pointer, and the index is what a guest's pointer map is keyed by (ADR 0165 (d)).
type funcIndexes map[*Instance]map[*binary.Func]uint32

// running presents an agent's stack, the root's frames first (ADR 0165 (g)). While a continuation runs, the stack
// holds its fiber and the continuation's `fib` its parent's, so each fiber below the running one is held by the
// continuation one above it: the chain of holders is read from `st.cont` through each `fib.cont` to the one holding
// the root's fiber, whose `cont` is nil, and presented from there back up to the stack's own.
func (x funcIndexes) running(st *stack) ([]walkedFrame, error) {
	var holders []*contObj
	for c := st.cont; c != nil; c = c.fib.cont {
		if len(holders) > callBudget {
			return nil, fmt.Errorf("%w: a running stack's chain does not end at its root", ErrEngineInvariant)
		}
		holders = append(holders, c)
	}
	var out []walkedFrame
	var err error
	for _, c := range slices.Backward(holders) {
		if out, err = x.appendFrames(out, c.fib.recs, c.fib.num, c.fib.refs); err != nil {
			return nil, err
		}
	}
	return x.appendFrames(out, st.recs, st.num, st.refs)
}

// suspended presents the chain a suspended head holds, the outermost fiber's frames first (ADR 0165 (g)). h's `fib`
// is the innermost fiber, whose `cont` was running at the suspend, and each holder's `fib.cont` holds the next one
// out, until the holder whose `fib.cont` is h itself. A chain that ends before it reaches h is an engine bug, and so is
// one longer than every continuation could make: the bound is what keeps a broken link from looping.
func (x funcIndexes) suspended(h *contObj) ([]walkedFrame, error) {
	holders := []*contObj{h}
	for c := h; c.fib.cont != h; c = c.fib.cont {
		if c.fib.cont == nil || len(holders) > callBudget {
			return nil, fmt.Errorf("%w: a suspended continuation's chain does not end at its head", ErrEngineInvariant)
		}
		holders = append(holders, c.fib.cont)
	}
	var out []walkedFrame
	var err error
	for _, c := range slices.Backward(holders) {
		if out, err = x.appendFrames(out, c.fib.recs, c.fib.num, c.fib.refs); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (x funcIndexes) of(owner *Instance, fn *binary.Func) (uint32, error) {
	m, ok := x[owner]
	if !ok {
		m = make(map[*binary.Func]uint32, len(owner.mod.Funcs))
		first := uint32(owner.mod.ImportedFuncs())
		for i := range owner.mod.Funcs {
			m[&owner.mod.Funcs[i]] = first + uint32(i)
		}
		x[owner] = m
	}
	idx, ok := m[fn]
	if !ok {
		return 0, fmt.Errorf("%w: a record names a function its owner does not define", ErrEngineInvariant)
	}
	return idx, nil
}

// appendFrames presents one fiber's records, given as its three arrays. A frame's operands are the fiber's slots
// from its record's base to the next record's, or to the top for the fiber's last record, cut in each array at its
// own base.
func (x funcIndexes) appendFrames(out []walkedFrame, recs []callRec, num []uint64, refs []ref) ([]walkedFrame, error) {
	for i := range recs {
		r := &recs[i]
		fn, err := x.of(r.owner, r.fn)
		if err != nil {
			return nil, err
		}
		topNum, topRef := len(num), len(refs)
		if i+1 < len(recs) {
			topNum, topRef = recs[i+1].base.num, recs[i+1].base.ref
		}
		wf := walkedFrame{
			owner: r.owner, fn: fn, pc: r.pc, kind: r.kind,
			nums: slices.Clone(num[r.base.num:topNum]),
			refs: slices.Clone(refs[r.base.ref:topRef]),
		}
		if l := r.locals; l != nil {
			wf.localNums, wf.localHi = slices.Clone(l.num), slices.Clone(l.numHi)
			wf.localRefs, wf.isRef = slices.Clone(l.refs), slices.Clone(l.isRef)
		}
		out = append(out, wf)
	}
	return out, nil
}

// enlist puts c in the registry of the world s's agent belongs to (ADR 0165 (b), (h)). Its callers call it once per
// object, before the store of its suspended phase: `suspend`, `switch`, and a bind whose wrap moves a suspended
// continuation to a new object. A stack with no thread or no world enlists nothing, on `poll`'s ground: no `Stop`
// could walk it.
//
// It takes the world's lock once per object. No guest runs while the lock is held, so B-MM-3 allows it, and a row
// that suspends one continuation many times pays it at the first suspend alone.
func (s *stack) enlist(c *contObj) {
	c.enlisted = true
	if s.t == nil || s.t.w == nil {
		return
	}
	w := s.t.w
	w.mu.Lock()
	// A prune that frees under half the slice doubles it, so the next prune is at least half a slice of enlists
	// away and each enlist pays a constant share of the prunes.
	if len(w.conts) == cap(w.conts) {
		w.pruneContsLocked()
		if len(w.conts) > cap(w.conts)/2 {
			w.conts = slices.Grow(w.conts, cap(w.conts))
		}
	}
	w.conts = append(w.conts, weak.Make(c))
	w.mu.Unlock()
}

// pruneContsLocked drops the registry's entries for continuations that are collected or done, in place. A done
// continuation never suspends again. A running one does, without enlisting again, so it stays. Called by a walk and
// when the slice would grow, so the registry follows the live suspended population rather than every continuation
// ever suspended. `mu` held.
func (w *world) pruneContsLocked() {
	w.conts = slices.DeleteFunc(w.conts, func(wp weak.Pointer[contObj]) bool {
		c := wp.Value()
		return c == nil || c.state.Load()&contPhaseMask == contDone
	})
}
