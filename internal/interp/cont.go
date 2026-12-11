// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"errors"
	"fmt"
	"math"
	"sync/atomic"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// The stack-switching proposal's seven single-byte opcodes (the third pin's decode.ml, 0xe0-0xe6),
// which decode and validate behind Features.StackSwitching since D1 (#1525). This package executes
// all seven: `cont.new`, `resume` and `suspend` since E1 (#1526, ADR 0164), `cont.bind`, `resume_throw`
// and `resume_throw_ref` since E2 (#1527), and `switch` since E3 (#1528).
//
// **Nothing declines one any more** (ADR 0164 (o)). Until E3 a dispatch arm returned
// `ErrContinuationUnimplemented`, wrapping `binary.ErrUnimplementedProposal` and `ErrUnsupported`, for
// each instruction not yet run, refused by name on #1120's precedent rather than as "no arm". E3 deleted
// it with its last member, and the board's `CapContinuations` with it.
const (
	opContNew        = 0xe0
	opContBind       = 0xe1
	opSuspend        = 0xe2
	opResume         = 0xe3
	opResumeThrow    = 0xe4
	opResumeThrowRef = 0xe5
	opSwitch         = 0xe6
)

// A continuation's phase, the low two bits of contObj.state (ADR 0164 (g)). The bits above are its generation.
const (
	// contFresh is a continuation `cont.new` made and nothing has resumed.
	contFresh = 0
	// contSuspended is a continuation a suspend captured, heading the chain it holds.
	contSuspended = 1
	// contRunning is a continuation a resume installed: running, or an inner member of a running chain.
	contRunning = 2
	// contDone is a continuation whose function returned, which an error unwound, or which a wrap retired.
	contDone = 3

	contPhaseMask = 3
)

// The reference's trap texts for a continuation operand (the stack-switching pin's `eval.ml`, `Resume`'s arms).
// A null funcref at `cont.new` is `trapNullFuncRef`, the reference's "null function reference".
var (
	trapNullCont     = &Trap{Reason: "null continuation reference"}
	trapContConsumed = &Trap{Reason: "continuation already consumed"}
)

// contObj is a continuation: a fiber on the heap that one swap installs (ADR 0164 (a), (b)). A reference to it is
// `ref{Obj: &c.hdr, Addr: gen}`.
//
// **Whose fiber `fib` is changes with the phase**, and `fiber.cont`'s doc states the invariant: while the
// continuation runs, `fib` holds its parent's fiber; while it is suspended, the innermost fiber of the chain it
// heads; while it is fresh, its own empty one. So the chain is carried by the fibers' `cont` fields, and the
// object needs no parent, child or handler pointers.
type contObj struct {
	// hdr is what a reference names, with `hdr.cont` pointing back here. `mod` and `typeIdx` are `cont.new`'s
	// type, kept for diagnostics: the dynamic type is the abstract `cont` (`typeOfRef`).
	hdr gcObj

	// state is `gen<<2 | phase`. A resume compares-and-swaps it from fresh or suspended to running at the
	// reference's generation, and a suspend stores the next generation suspended, so a superseded reference
	// fails the compare. The store is the release and the compare-and-swap the acquire of S-4's edge (ADR 0164
	// (i)), so a resume on a second agent sees every write the suspending agent made before the store.
	state atomic.Uint64

	fib fiber

	// target is a fresh continuation's function, and zero once its first resume has pushed it.
	target funcTarget

	// ft is that function's type. Its results are the continuation's, which its completion moves to the
	// resumer (`contReturned`).
	ft *binary.FuncType

	// args is what the next resume pushes: the function's parameters while fresh, then each suspend's tag
	// results, which become that `suspend`'s results. A bind takes its first ones, whose values it leaves on the
	// continuation's own fiber (`contBind`).
	args []binary.ValType

	// barriers counts nested drivers running on this continuation's own fiber (`CanonCaller.Realloc`). A suspend's handler
	// search stops at a continuation with one, so no suspension captures a host frame (ADR 0164 (f)).
	barriers int32

	// enlisted says the object is in a world's registry of suspended continuations (`stack.enlist`, ADR 0165 (b),
	// (h)). The agent that stores the object suspended sets it before that store, so S-4's edge orders it for the
	// agent that resumes next. In the padding after `barriers`, so the object keeps its size.
	enlisted bool

	// by is the tag of the agent whose suspension made this object a chain's head, while a test counts cross-agent
	// switches, and 0 otherwise (`CountCrossAgentSwitches`). It is written before the suspended store, so it rides
	// the same edge as `enlisted`. In the padding after `enlisted`, so the object keeps its size
	// (`TestTheCrossAgentTagTakesNoBytes`).
	by uint16
}

// Suspension is a `suspend` or a `switch` that found no handler: the stack-switching pin's `Suspension.error …
// "unhandled tag"`, raised by its top-level `eval` (ADR 0164 (d), (n)). **Its own outcome, not a trap**: the
// harness's `assert_suspension` reads it, and `assert_trap` does not. It unwinds like a trap, through every
// continuation it is inside, and no `try_table` catches it, since it is not an exception.
//
// Exported for `*Trap`'s and `*Uncaught`'s reason: the harness's `isSuspension` needs an `errors.As` target at
// the package boundary.
type Suspension struct {
	tag *tagInst
	// switched is a `switch`'s, whose tag carries no values: the switch's own operands go to its target.
	switched bool
}

// Error begins with the reference's text, which `assert_suspension` matches as a prefix (ADR 0045).
func (s *Suspension) Error() string {
	if s.switched {
		return "unhandled tag (a switch reached no resume with an (on $tag switch) clause for its tag)"
	}
	n, r := countByArray(s.tag.typ.Params)
	return fmt.Sprintf("unhandled tag (a suspend with %d numeric and %d reference values reached no handler)", n, r)
}

// contNew is `cont.new $ct`: `[(ref null $ft)] -> [(ref $ct)]`, the pin's `ContNew` arms. A null traps "null
// function reference" through resolveCallRef, which `call_ref` shares. It allocates the object alone: every fiber
// array grows on the continuation's first use (S-1's subject).
func (in *Instance) contNew(st *stack, typeIdx uint32) error {
	t, ft, err := resolveCallRef(st)
	if err != nil {
		return err
	}
	c := &contObj{hdr: gcObj{mod: in.mod, typeIdx: typeIdx}, target: t, ft: ft, args: ft.Params}
	c.hdr.cont = c
	c.fib.cont = c
	st.pushRef(ref{Obj: &c.hdr})
	return nil
}

// resume is `resume $ct hdl*`, the pin's `Resume` arms (ADR 0164 (c)). It returns with the frame loop's next turn
// set up: on the continuation's fiber, at its function's first instruction or after its `suspend`; or, for a fresh
// continuation over a host function, on the resumer's, after the `resume`. Either way the caller continues the frame
// loop. The handlers are the instruction's own `Func.HandlerVector`, read from the resumer's record when a suspend
// asks (`handlerFor`), so nothing is installed here.
func (s *stack) resume(pc int, ctrl []label) error {
	if s.lacksRef(1) {
		return s.refUnderflow(1)
	}
	r := s.popRef()
	if r.Null {
		return trapNullCont
	}
	c := r.Obj.cont
	if c == nil {
		return fmt.Errorf("%w: resume on a reference that names no continuation", ErrEngineInvariant)
	}
	s0 := c.state.Load()
	phase := s0 & contPhaseMask
	if s0>>2 != uint64(r.Addr) || phase > contSuspended || !c.state.CompareAndSwap(s0, s0&^contPhaseMask|contRunning) {
		return trapContConsumed
	}
	depth := s.callFrom(pc, ctrl)
	if phase == contFresh {
		t := c.target
		c.target = funcTarget{}
		if depth >= callBudget {
			c.state.Store(s0&^contPhaseMask | contDone)
			return trapExhaustion
		}
		if t.host != nil {
			// A host function runs atomically and cannot suspend (the pin's `HostFunc` arm), so it runs here on the
			// resumer's fiber, its arguments in place, and the continuation is done.
			c.state.Store(s0&^contPhaseMask | contDone)
			if len(c.args) < len(c.ft.Params) {
				// A bind left the first parameters on the continuation's fiber (ADR 0164 (k)): the rest join them
				// there, and all of them come back, in order, to the resumer's.
				s.swapFiber(&c.fib)
				err := s.moveIn(c, c.args)
				s.swapFiber(&c.fib)
				if err == nil {
					err = s.moveIn(c, c.ft.Params)
				}
				if err != nil {
					return err
				}
			}
			return t.runHost(s, depth)
		}
		s.swapFiber(&c.fib)
		if err := s.moveIn(c, c.args); err != nil {
			s.leaveCont()
			return err
		}
		if err := s.pushCall(t.inst, t.fn, c.ft, depth+1, recCont); err != nil {
			s.leaveCont()
			return err
		}
		return nil
	}
	s.swapFiber(&c.fib)
	if err := s.moveIn(c, c.args); err != nil {
		s.leaveCont()
		return err
	}
	return nil
}

// errContOp is the frame loop's answer for the seven stack-switching instructions (ADR 0164): the arm has published
// its pc and view into the top record, and the driver runs the instruction (`execute`, whose doc says why the loop
// returns rather than calls). It never leaves the driver, so no caller of `Invoke` sees it.
var errContOp = errors.New("interp: a continuation instruction for the driver")

// contTurn is the frame loop's arm for the seven: it publishes the instruction's pc and view and answers
// `errContOp`.
//
// **Not inlined, and the directive is the repair** for E1's A/B on #1526, whose broken forecast `execute`'s doc
// records. Inlined, the two stores make the register allocator rename registers through the loop.
//
// NEUTER, run (2026-12-08, amd64, go1.26.11, `go tool objdump` against base 23c68f6a): the directive removed, and
// `runFrame` differs from base in 1150 lines with displacements and immediates normalised, where it differs in 172
// with it.
//
//go:noinline
func (s *stack) contTurn(pc int, ctrl []label) error {
	s.publishCall(pc, ctrl)
	return errContOp
}

// contOp runs the instruction at the top record's published pc after the frame loop returned `errContOp`, one of
// the seven. It answers the driver as `returnCall` answers the loop: again when the loop goes on from the top
// record, and otherwise the error that ends the driver, nil when a floor returned. Each instruction leaves the top
// record set up for the next turn: `cont.new` and `cont.bind` on their own frame after themselves, a resume on the
// continuation's fiber, a suspend on the handler's, and a switch on its target's.
func (s *stack) contOp() (again bool, err error) {
	r := &s.recs[len(s.recs)-1]
	in, pc, ctrl := r.owner, r.pc-1, r.ctrl
	ins := r.fn.Body[pc]
	op, imm := ins.Op, uint32(ins.Imm0)
	switch op {
	case opContNew:
		if err := in.contNew(s, imm); err != nil {
			return false, err
		}
		return true, nil
	case opContBind:
		if err := s.contBind(in, uint32(ins.Imm1)); err != nil {
			return false, err
		}
		return true, nil
	case opResume:
		if err := s.resume(pc, ctrl); err != nil {
			return s.raiseAtTop(err)
		}
		return true, nil
	case opResumeThrow, opResumeThrowRef:
		u, err := s.resumeThrow(in, op, uint32(ins.Imm1), pc, ctrl)
		if err != nil {
			return false, err
		}
		return s.raiseAtTop(u)
	case opSuspend:
		ret, err := in.suspend(s, imm, pc, ctrl)
		if err != nil {
			return false, err
		}
		if ret {
			return s.returnCall()
		}
		return true, nil
	case opSwitch:
		if err := in.switchTo(s, imm, uint32(ins.Imm1), pc, ctrl); err != nil {
			return s.raiseAtTop(err)
		}
		return true, nil
	}
	return false, fmt.Errorf("%w: contOp reached with opcode %#02x, which is not one of the seven",
		ErrEngineInvariant, op)
}

// raiseAtTop raises err in the frame of the top record, against the view the record saved, as a call arm's inline
// match does for a host callee (`raiseOrCatch`), and answers the driver as contOp does. An error it does not catch
// goes back to the driver, whose `unwind` matches it against every record below (ADR 0164 (l)).
//
// Its callers put a different frame on top:
//   - a failed `resume`, the resumer's: a host function a fresh continuation ran in place may throw, and the
//     resumer's own handlers see that exception as they would a host callee's. Every other error a resume returns
//     is a trap, and the match lets it go. The resume published its pc and view before it could fail, and a failure
//     after its swap went back (`leaveCont`), so the resumer's record is on top either way;
//   - `resume_throw` and `resume_throw_ref` (`resumeThrow`), the resumer's for a fresh continuation and the
//     suspender's for a suspended one;
//   - a failed `switch` (`switchTo`), the switcher's for a failure before its capture, which is a trap or an
//     unhandled switch, and the handling resume's frame for a fresh host target's throw, as a resume's host branch.
func (s *stack) raiseAtTop(err error) (again bool, _ error) {
	r := &s.recs[len(s.recs)-1]
	c, cerr := r.owner.raiseOrCatch(s, r.ctrl, err)
	if cerr != nil {
		return false, cerr
	}
	if !c.Matched {
		return false, err
	}
	if c.IsReturn {
		return s.returnCall()
	}
	r = &s.recs[len(s.recs)-1]
	r.pc, r.ctrl = c.PC, r.ctrl[:c.Level]
	return true, nil
}

// contBind is `cont.bind $ct1 $ct2`: `[t1* (ref null $ct1)] -> [(ref $ct2)]`, the pin's `ContBind` arms (ADR 0164
// (k)). It binds the first parameters the continuation's next resume would push, which are the binder's values
// below the reference, and answers a reference to the same continuation at its next generation, so the old one
// fails the compare-and-swap as a consumed reference does. A bind that would wrap the generation moves the
// continuation to a new object (`retireHead`), as a suspend's would.
//
// **The bound values go onto the continuation's own fiber, under the ones its resume will move**, through a
// resume's swap and `moveIn`, and a second swap goes back. A fresh continuation's function then pops all of its
// parameters from its fiber (`pushCall`), and a suspended one's `suspend` finds its results there in order.
func (s *stack) contBind(in *Instance, ct2 uint32) error {
	if s.lacksRef(1) {
		return s.refUnderflow(1)
	}
	r := s.popRef()
	if r.Null {
		return trapNullCont
	}
	c := r.Obj.cont
	if c == nil {
		return fmt.Errorf("%w: cont.bind on a reference that names no continuation", ErrEngineInvariant)
	}
	s0 := c.state.Load()
	phase := s0 & contPhaseMask
	if s0>>2 != uint64(r.Addr) || phase > contSuspended || !c.state.CompareAndSwap(s0, s0&^contPhaseMask|contRunning) {
		return trapContConsumed
	}
	k := len(c.args) - len(in.mod.Types[in.mod.Types[ct2].Cont].Func.Params)
	if k < 0 {
		return fmt.Errorf("%w: cont.bind to a type with more parameters than the continuation's %d",
			ErrEngineInvariant, len(c.args))
	}
	bound, rest := c.args[:k], c.args[k:]
	s.swapFiber(&c.fib)
	if err := s.moveIn(c, bound); err != nil {
		s.swapFiber(&c.fib)
		return err
	}
	gen := uint32(s0>>2) + 1
	head := c
	if gen == 0 {
		head = s.retireHead(c)
		head.target, c.target = c.target, funcTarget{}
		head.by = c.by
	}
	s.swapFiber(&c.fib)
	if gen == 0 {
		c.state.Store(uint64(math.MaxUint32)<<2 | contDone)
	}
	head.args = rest
	// A wrap's new object is suspended without a suspend when the bound continuation was (ADR 0165 (h)).
	if phase == contSuspended && !head.enlisted {
		s.enlist(head)
	}
	head.state.Store(uint64(gen)<<2 | phase)
	s.pushRef(ref{Obj: &head.hdr, Addr: gen})
	return nil
}

// resumeThrow is `resume_throw $ct $tag hdl*` and `resume_throw_ref $ct hdl*`, the pin's `ResumeThrow` and
// `ResumeThrowRef` arms (ADR 0164 (l)). It consumes the continuation as a resume does and answers the exception, with
// the frame it is raised in on top for `raiseAtTop`:
//   - fresh, the resumer's: the function has not started, and the pin's `Throwing` comes before its `Invoke`, inside
//     a prompt that passes an exception. So the continuation is done without a swap;
//   - suspended, the suspender's: one swap, as a resume makes, and the exception is raised at its `suspend`.
//
// `resume_throw_ref` traps in the pin's order: a null exception reference before either continuation trap.
func (s *stack) resumeThrow(in *Instance, op, tagIdx uint32, pc int, ctrl []label) (*Uncaught, error) {
	var exc *excObj
	var r ref
	if op == opResumeThrowRef {
		if s.lacksRef(2) {
			return nil, s.refUnderflow(2)
		}
		r = s.popRef()
		e := s.popRef()
		if e.Null {
			return nil, trapNullExceptionRef
		}
		exc = e.Exc
	} else {
		if s.lacksRef(1) {
			return nil, s.refUnderflow(1)
		}
		r = s.popRef()
	}
	if r.Null {
		return nil, trapNullCont
	}
	c := r.Obj.cont
	if c == nil {
		return nil, fmt.Errorf("%w: resume_throw on a reference that names no continuation", ErrEngineInvariant)
	}
	s0 := c.state.Load()
	phase := s0 & contPhaseMask
	if s0>>2 != uint64(r.Addr) || phase > contSuspended || !c.state.CompareAndSwap(s0, s0&^contPhaseMask|contRunning) {
		return nil, trapContConsumed
	}
	if exc == nil {
		tg, err := in.tagFor(tagIdx)
		if err != nil {
			return nil, err
		}
		if exc, err = s.popPayload(tg); err != nil {
			return nil, err
		}
	}
	s.callFrom(pc, ctrl)
	if phase == contFresh {
		c.target = funcTarget{}
		c.state.Store(s0&^contPhaseMask | contDone)
	} else {
		s.swapFiber(&c.fib)
	}
	return &Uncaught{exc: exc}, nil
}

// popPayload pops the values tg's parameters type into a new exception, `throw`'s reading of the pin's `split n
// vs`: the last parameter is popped first and belongs at the end. `opThrow`'s arm keeps its own copy inline, since a
// call there is a call in the frame loop (`execute`'s doc).
func (s *stack) popPayload(tg *tagInst) (*excObj, error) {
	numN, refN := countByArray(tg.typ.Params)
	if s.lacksNum(numN) {
		return nil, s.numUnderflow(numN)
	}
	if s.lacksRef(refN) {
		return nil, s.refUnderflow(refN)
	}
	exc := &excObj{tag: tg, num: make([]uint64, numN), refs: make([]ref, refN)}
	for i := refN - 1; i >= 0; i-- {
		exc.refs[i] = s.popRef()
	}
	for i := numN - 1; i >= 0; i-- {
		exc.num[i] = s.popNum()
	}
	return exc, nil
}

// handlerFor is the handler search a suspend and a switch share (ADR 0164 (d), (n)): the continuation whose resume
// holds the first clause of kind for tag, innermost resume first, and that clause's label. Each continuation's
// resumer is the top record of its `fib`, its clauses are that frame's instruction's vector, and a tag index
// resolves in the resumer's instance and matches by identity, the pin's `handle_table` with `List.mem_assq` for a
// suspend's `(on $t $l)` and `List.memq` for a switch's `(on $t switch)`. A clause of the other kind is passed, as
// the pin's prompt passes a suspension its own list does not hold. The search stops at a continuation a nested
// driver runs on (`barriers`), and at the agent's root fiber.
func (s *stack) handlerFor(tag *tagInst, kind binary.HandlerKind) (h *contObj, label uint32, ok bool) {
	for c := s.cont; c != nil && c.barriers == 0; c = c.fib.cont {
		r := &c.fib.recs[len(c.fib.recs)-1]
		hs, _ := r.fn.HandlerVector(r.pc - 1)
		for _, hd := range hs {
			if hd.Kind != kind {
				continue
			}
			tg, err := r.owner.tagFor(hd.TagIndex)
			if err != nil {
				// catchThrown's reading of the same failure: a tag no import supplied names nothing to match.
				continue
			}
			if tg == tag {
				return c, hd.LabelIndex, true
			}
		}
	}
	return nil, 0, false
}

// suspend is `suspend $t`, the pin's `Suspend` arm and the `Prompt` arm that handles it (ADR 0164 (d)). It
// answers ret when the handler's label is its function's outermost, so the caller returns from the handler's
// frame (`returnCall`); otherwise the handler's record is set to the label's target and the caller continues the
// frame loop.
//
// **The order is the edge's** (ADR 0164 (i)): every write to the head, the move's truncation of its fiber
// included, comes before the state store, since from that store on another agent may resume it.
func (in *Instance) suspend(st *stack, tagIdx uint32, pc int, ctrl []label) (ret bool, err error) {
	tag, err := in.tagFor(tagIdx)
	if err != nil {
		return false, err
	}
	h, label, ok := st.handlerFor(tag, binary.OnLabel)
	if !ok {
		return false, &Suspension{tag: tag}
	}
	head, gen := st.capture(h, pc, ctrl, tag.typ.Results)
	if merr := st.moveIn(head, tag.typ.Params); merr != nil {
		return false, merr
	}
	if !head.enlisted {
		st.enlist(head)
	}
	head.state.Store(uint64(gen)<<2 | contSuspended)
	st.pushRef(ref{Obj: &head.hdr, Addr: gen})
	r := &st.recs[len(st.recs)-1]
	c, err := r.owner.branchTo(st, r.ctrl, len(r.ctrl), label)
	if err != nil {
		return false, err
	}
	if c.IsReturn {
		return true, nil
	}
	r.pc, r.ctrl = c.PC, r.ctrl[:c.Level]
	return false, nil
}

// capture is the half of a suspension that `suspend` and `switch` share (ADR 0164 (d), (n)): the suspending frame's
// record saves its pc and view, h, the continuation whose resumer handles it, takes its next generation (or
// `retireHead`'s new object when that wraps), and one swap leaves the agent on h's resumer's fiber with h holding the
// suspending one. args is what h's next resume pushes. The caller moves values off h's fiber and then stores the
// head suspended at gen, in that order, for the edge's reason (`suspend`'s doc).
func (s *stack) capture(h *contObj, pc int, ctrl []label, args []binary.ValType) (head *contObj, gen uint32) {
	s.callFrom(pc, ctrl)
	gen = uint32(h.state.Load()>>2) + 1
	head = h
	if gen == 0 {
		head = s.retireHead(h)
		s.swapFiber(&h.fib)
		h.state.Store(uint64(math.MaxUint32)<<2 | contDone)
	} else {
		s.swapFiber(&h.fib)
	}
	head.args = args
	head.by = 0
	if xagent.on.Load() {
		head.by = s.xagentTag()
	}
	return head, gen
}

// switchTo is `switch $ct1 $tag`: `[t1* (ref null $ct1)] -> [t2*]`, the pin's `Switch` arm and the `Prompt` arm
// that handles it (ADR 0164 (n)). It suspends the running computation up to the first resume whose clauses hold
// `(on $tag switch)`, and runs the target in that resume's place, with the switch's arguments and a reference to
// the suspended computation last. No handler code runs: the frame loop's next turn is the target's.
//
// **The target is checked first and claimed last.** A null or consumed one traps at the instruction, before any
// search, as the pin's instruction-time arms do. An unhandled switch leaves it unclaimed, because the pin consumes
// it only in the prompt that handles the switch. The claim is the resume's compare-and-swap, and only a second agent
// can make it fail after the check.
func (in *Instance) switchTo(st *stack, ct1, tagIdx uint32, pc int, ctrl []label) error {
	if st.lacksRef(1) {
		return st.refUnderflow(1)
	}
	r := st.popRef()
	if r.Null {
		return trapNullCont
	}
	t := r.Obj.cont
	if t == nil {
		return fmt.Errorf("%w: switch to a reference that names no continuation", ErrEngineInvariant)
	}
	s0 := t.state.Load()
	phase := s0 & contPhaseMask
	if s0>>2 != uint64(r.Addr) || phase > contSuspended {
		return trapContConsumed
	}
	tag, err := in.tagFor(tagIdx)
	if err != nil {
		return err
	}
	h, _, ok := st.handlerFor(tag, binary.OnSwitch)
	if !ok {
		return &Suspension{tag: tag, switched: true}
	}
	if !t.state.CompareAndSwap(s0, s0&^contPhaseMask|contRunning) {
		return trapContConsumed
	}
	// After the claim, which is the acquire of the edge `t.by` was written before.
	if xagent.on.Load() && t.by != 0 {
		st.xagentSwitch(t.by)
	}
	// The target's last parameter is the continuation type the switching computation becomes, and that type's
	// parameters are the switch's results: what the suspended computation's next resume pushes.
	ft1 := &in.mod.Types[in.mod.Types[ct1].Cont].Func
	ft2 := &in.mod.Types[in.mod.Types[ft1.Params[len(ft1.Params)-1].Index()].Cont].Func
	resumer := &h.fib.recs[len(h.fib.recs)-1]
	depth := resumer.depth
	target := t.target
	if phase == contFresh {
		t.target = funcTarget{}
		if depth >= callBudget {
			t.state.Store(s0&^contPhaseMask | contDone)
			return trapExhaustion
		}
	}
	head, gen := st.capture(h, pc, ctrl, ft2.Params)
	self := ref{Obj: &head.hdr, Addr: gen}
	moved := t.args[:len(t.args)-1]
	if phase == contFresh && target.host != nil {
		// A host function runs atomically on the resumer's fiber (resume's host branch, ADR 0164 (c)), and its
		// results are the resumer's. Its parameters are the switch's arguments and `self`, under any a bind left
		// on the target's own fiber (ADR 0164 (k)).
		t.state.Store(s0&^contPhaseMask | contDone)
		var merr error
		if len(t.args) < len(t.ft.Params) {
			st.swapFiber(&t.fib)
			merr = st.moveIn(head, moved)
			st.pushRef(self)
			st.swapFiber(&t.fib)
			if merr == nil {
				merr = st.moveIn(t, t.ft.Params)
			}
		} else {
			merr = st.moveIn(head, moved)
			st.pushRef(self)
		}
		if !head.enlisted {
			st.enlist(head)
		}
		head.state.Store(uint64(gen)<<2 | contSuspended)
		if merr != nil {
			return merr
		}
		return target.runHost(st, depth)
	}
	st.swapFiber(&t.fib)
	merr := st.moveIn(head, moved)
	st.pushRef(self)
	if !head.enlisted {
		st.enlist(head)
	}
	head.state.Store(uint64(gen)<<2 | contSuspended)
	if merr != nil {
		st.leaveCont()
		return merr
	}
	if phase == contFresh {
		if err := st.pushCall(target.inst, target.fn, t.ft, depth+1, recCont); err != nil {
			st.leaveCont()
			return err
		}
	}
	return nil
}

// retireHead replaces h, a chain's head whose next suspend or bind would wrap its 32-bit generation, with a new
// object that takes the fiber the agent is on, so no reference to h can ever match again (ADR 0164 (g), (k)). It
// re-points the one link that names h, which is the `cont` of h's own fiber: the agent's, when h is the innermost,
// and otherwise the one h's child in the chain holds. Then one swap leaves that fiber in the new object and the
// agent on the new object's empty one. The caller's swap with h's fiber puts the agent on the handler's, or for a
// bind back on the binder's, and the caller copies what else the new head needs (a fresh one's target).
func (s *stack) retireHead(h *contObj) *contObj {
	n := &contObj{hdr: h.hdr, ft: h.ft}
	n.hdr.cont = n
	if s.cont == h {
		s.cont = n
	} else {
		d := s.cont
		for d.fib.cont != h {
			d = d.fib.cont
		}
		d.fib.cont = n
	}
	s.swapFiber(&n.fib)
	return n
}

// contReturned is a continuation's return, popCall's arm for its bottom record (ADR 0164 (d)): the pin's
// `Prompt (hso, (vs', [])) -> vs'`. It gives back the frame, checks the arity as a frame's return does, goes back
// to the resumer's fiber, and moves the results there. The frame loop goes on in the resumer, after its `resume`.
//
// **It re-derives the record popCall has just popped, one past the records' end**, rather than take it as an
// argument: a pointer argument made popCall compute the record's address before its kind test, which is on every
// frame's return (E1's static diff on #1526).
func (s *stack) contReturned() (again bool, err error) {
	r := &s.recs[:len(s.recs)+1][len(s.recs)]
	s.giveFrame(r.locals)
	if gotNum, gotRef := len(s.num)-r.base.num, len(s.refs)-r.base.ref; gotNum != r.results || gotRef != r.refResults {
		return false, fmt.Errorf("%w: a continuation's function declares %d numeric and %d reference results "+
			"and left %d numeric, %d reference values on its stack",
			ErrEngineInvariant, r.results, r.refResults, gotNum, gotRef)
	}
	c := s.cont
	s.swapFiber(&c.fib)
	if err := s.moveIn(c, c.ft.Results); err != nil {
		return false, err
	}
	c.state.Store(c.state.Load()&^contPhaseMask | contDone)
	return true, nil
}

// leaveCont goes back from the running continuation's fiber to its resumer's and marks it done, moving no values:
// an unwind leaving it (`stack.unwind`), or a resume that failed after its swap.
func (s *stack) leaveCont() {
	c := s.cont
	s.swapFiber(&c.fib)
	c.state.Store(c.state.Load()&^contPhaseMask | contDone)
}

// moveIn moves the values ts types from the top of c's fiber onto the agent's, in ts's order (ADR 0164 (e)). They
// are read in place at two cursors, one per operand array, and pushed through the typed pushes, which rebuild the
// destination's push-sequence tracking (ADRs 0023 and 0024): a slice copy would carry the source's sequence numbers
// into a fiber whose counter never issued them. Then the source and its sequence arrays are truncated.
func (s *stack) moveIn(c *contObj, ts []binary.ValType) error {
	nNum, nRef := countByArray(ts)
	if len(c.fib.num) < nNum || len(c.fib.refs) < nRef {
		return fmt.Errorf("%w: a switch moves %d numeric and %d reference values from a fiber holding %d and %d",
			ErrEngineInvariant, nNum, nRef, len(c.fib.num), len(c.fib.refs))
	}
	i, j := len(c.fib.num)-nNum, len(c.fib.refs)-nRef
	for _, t := range ts {
		switch {
		case t.IsRef():
			s.pushRef(c.fib.refs[j])
			j++
		case t == binary.V128:
			s.pushV128(c.fib.num[i], c.fib.num[i+1])
			i += 2
		default:
			s.pushNum(c.fib.num[i])
			i++
		}
	}
	c.fib.num = c.fib.num[:len(c.fib.num)-nNum]
	if c.fib.tracking {
		c.fib.numSeq = c.fib.numSeq[:len(c.fib.num)]
	}
	c.fib.refs = c.fib.refs[:len(c.fib.refs)-nRef]
	c.fib.refSeq = c.fib.refSeq[:len(c.fib.refs)]
	return nil
}
