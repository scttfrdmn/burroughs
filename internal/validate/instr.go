// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package validate

import (
	"errors"
	"fmt"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// The single-byte opcodes slice 1 dispatches structurally. Everything else is either derived
// from its mnemonic (see sig.go) or declined.
//
// Named constants rather than bare hex in the switch, because a `case 0x0d:` in a 40-arm switch
// is a claim nobody checks — and `TestStructuralOpcodesMatchTheTable` asserts each of these
// against `binary.OpMnemonic`, so the names here cannot drift from the authority's table.
const (
	opUnreachable  = 0x00
	opNop          = 0x01
	opBlock        = 0x02
	opLoop         = 0x03
	opIf           = 0x04
	opElse         = 0x05
	opEnd          = 0x0B
	opBr           = 0x0C
	opBrIf         = 0x0D
	opBrTable      = 0x0E
	opReturn       = 0x0F
	opCall         = 0x10
	opCallIndirect = 0x11
	opDrop         = 0x1A
	opSelect       = 0x1B
	opSelectT      = 0x1C
	opLocalGet     = 0x20
	opLocalSet     = 0x21
	opLocalTee     = 0x22
	opGlobalGet    = 0x23
	opGlobalSet    = 0x24
)

// instrs walks one instruction sequence.
//
// The sequence is flat: `block`/`loop`/`if` open frames and `end` closes them, exactly as the
// wire has it, because 0002's internal form keeps the linear body rather than building a tree.
// So the control stack here is not an artifact of validation — it is the structure the format
// leaves implicit, and computing it is half of what FuncInfo hands forward.
func (v *validator) instrs(body []binary.Instr) error {
	for i, in := range body {
		if err := v.instr(i, in); err != nil {
			// **The location context renders after the phrase** (ADR 0045). `assert_invalid`
			// matches its expected text by prefix (`runner.ml:498-501`), so `instr 5 (local.get): `
			// in front of `uninitialized local` was the largest single divergence in the corpus —
			// 2108 default-lane rows, composed with `func %d: ` from validate.go. Suffixes
			// accumulate outward-last, so a reader gets the phrase, then the instruction, then the
			// function: `uninitialized local: local 2 (instr 5: local.get) (func 3)`.
			return fmt.Errorf("%w (instr %d: %s)", err, i, mnemonic(in))
		}
	}
	return nil
}

func (v *validator) instr(i int, in binary.Instr) error {
	if len(v.frames) == 0 {
		// Everything below reaches for the current frame, so the empty control stack is answered
		// once, here, rather than defended at each of the dozen sites that would otherwise index
		// v.frames[-1]. Reached only by an instruction *after* the body's terminating `end`.
		return fmt.Errorf("%w: instruction after the end of the function body", ErrTypeMismatch)
	}
	if in.Prefix != 0 {
		// The prefixed regions are 0xFB (GC), 0xFC (bulk memory/table), 0xFD (SIMD), 0xFE
		// (threads), and **every one of them now has an arm**. Slice 2 (#305) types 0xFD, slice 5
		// types 0xFC, slice 7 types 0xFB, and #524's validation half types 0xFE.
		//
		// Two retired boundaries are quoted rather than absorbed, because a retired boundary is
		// recorded (ADR 0032, on 0025's and 0031's reasoning). The text read "0xFB and 0xFE stay
		// declined" until slice 7 took the GC half, and then **"0xFE alone stays declined — which is
		// what keeps an unchecked module from being reported valid, and keeps the decline census a
		// work plan for the slice that owns it rather than a silence."** That sentence was true of
		// the census and is now spent: the 51 declines it described are `atomic.wast`'s, and they
		// were this slice's pre-registered criterion the way 0xFB's 81 were the ADR's.
		//
		// **The fall-through below is now unreachable for any region, and it stays.** It is not dead
		// code in the sense `deadcode` means — `binary`'s dispatch decides which prefixes exist, and
		// a fifth region added there arrives here as an opcode with no arm. A refusal is the honest
		// answer to that; deleting it would make the next proposal's first instruction fall out of
		// the `if` and be typed as a plain opcode by the switch below, which is an accept-direction
		// hole in exchange for four lines.
		//
		// That was an argument until this slice and is now a **checked claim**. `unclaimedPrefix`
		// derives a prefix `binary` has no table for, three controls drive this line with it, and
		// deleting the return was run: the two decline rows report an accept and the partition reports
		// its every-row-claimed vacuity. The reachable path is a prefix outside the grammar rather than
		// a region inside it, which is why the sentence above says *the next proposal's* instruction —
		// the witness is what that proposal's byte looks like today.
		//
		// A region dispatch rather than one arm per region: the regions that decline decline
		// *identically*, and a copy of that refusal per region is a place to forget when the next
		// slice claims one of them. That prediction was paid out four times and has now run out of
		// regions to be paid out by.
		switch in.Prefix {
		case prefixSIMD:
			return v.vecInstr(in)
		case prefixBulk:
			return v.bulkInstr(in)
		case prefixGC:
			return v.gcInstr(i, in)
		case prefixAtomic:
			return v.atomicInstr(in)
		}
		return fmt.Errorf("%w: prefixed opcode %#02x %#02x", ErrUnsupported, in.Prefix, in.Op)
	}

	switch in.Op {
	case opUnreachable:
		v.setUnreachable()
		return nil

	case opNop:
		return nil

	case opBlock, opLoop, opIf:
		return v.openBlock(i, in)

	case opElse:
		return v.elseArm()

	case opEnd:
		return v.endBlock()

	case opBr:
		f, err := v.label(uint32(in.Imm0))
		if err != nil {
			return err
		}
		if err := v.popExpectAll(f.labelTypes); err != nil {
			return err
		}
		v.setUnreachable()
		return nil

	case opBrIf:
		f, err := v.label(uint32(in.Imm0))
		if err != nil {
			return err
		}
		// The condition is on top, above the branch's own operands.
		if err := v.popExpect(binary.I32); err != nil {
			return err
		}
		if err := v.popExpectAll(f.labelTypes); err != nil {
			return err
		}
		// Not taken: the operands are still there for whatever follows.
		v.pushAll(f.labelTypes)
		return nil

	case opBrTable:
		return v.brTable(i, in)

	case opReturn:
		// The function's results are the outermost frame's label types, which is what makes
		// `return` and a `br` to the body frame the same check rather than two.
		if err := v.popExpectAll(v.frames[0].labelTypes); err != nil {
			return err
		}
		v.setUnreachable()
		return nil

	case opCall:
		ft, err := v.funcTypeAt(uint32(in.Imm0))
		if err != nil {
			return err
		}
		if err := v.popExpectAll(ft.Params); err != nil {
			return err
		}
		v.pushAll(ft.Results)
		return nil

	case opCallIndirect:
		return v.callIndirect(in)

	case opDrop:
		if _, ok := v.pop(); !ok {
			return fmt.Errorf("%w: drop on an empty stack", ErrTypeMismatch)
		}
		return nil

	case opSelect:
		return v.selectUnannotated()

	case opSelectT:
		return v.selectAnnotated(i)

	case opLocalGet, opLocalSet, opLocalTee:
		return v.localOp(in)

	case opGlobalGet, opGlobalSet:
		return v.globalOp(in)

	// The reference-type slice (#359). Its constants and its five rules are in ref.go; the arms
	// are here because this switch is the one dispatch table, and a second one per slice is the
	// shape the prefixed-region arm above already refused.
	case opTableGet, opTableSet:
		return v.tableOp(in)

	case opRefNull:
		return v.refNull(i)

	case opRefIsNull:
		return v.refIsNull()

	case opRefFunc:
		return v.refFunc(in)

	// Slice 8 (#9, ADR 0034): the rest of the register's reference-instruction entry. Grouped by
	// slice rather than by family — `opCallRef` next to `opCallIndirect` would read better and would
	// put one slice's six arms in two places, which is the arrangement the #359 block above already
	// declined for the same reason.
	case opRefEq:
		return v.refEq()

	case opRefAsNonNull:
		return v.refAsNonNull()

	case opBrOnNull:
		return v.brOnNull(uint32(in.Imm0))

	case opBrOnNonNull:
		return v.brOnNonNull(uint32(in.Imm0))

	case opCallRef:
		return v.callRef(uint32(in.Imm0))

	case opReturnCallRef:
		return v.returnCallRef(uint32(in.Imm0))

	// Slice 9 (#389, ADR 0035): the tail-call proposal's two opcodes, in `tailcall.go` beside the
	// require they share with the arm above them.
	case opReturnCall:
		return v.returnCall(uint32(in.Imm0))

	case opReturnCallIndirect:
		return v.returnCallIndirect(in)

	// Slice 10 (#393, ADR 0036): the exception-handling family, in `exception.go`. **With these three
	// arms this switch and the numeric fallthrough below cover the single-byte space**, so the
	// prefixed-region dispatch above is the only place a decline can still come from — which is what
	// `ref_test.go`'s emptiness control asserts, and the reason it could stop being renamed once per
	// slice.
	case opThrow:
		return v.throwInstr(uint32(in.Imm0))

	case opThrowRef:
		return v.throwRef()

	case opTryTable:
		return v.tryTable(i, in)

	// D1 (#1525, ADR 0163 (g)): the stack-switching proposal's seven, in `cont.go`. They widen the
	// single-byte space this switch covers from 192 named rows to 199, and the switch still covers
	// all of it — `ref_test.go`'s emptiness control is the claim, re-based rather than renamed.
	case opContNew, opContBind, opSuspend, opResume, opResumeThrow, opResumeThrowRef, opSwitch:
		return v.contInstr(i, in)
	}

	// Not structural: the numeric, comparison, conversion and memory-access families, whose
	// signatures come from the mnemonic rather than from a hand-written row here.
	s, err := signature(v.mod, in)
	if err != nil {
		return err
	}
	if err := v.popExpectAll(s.params); err != nil {
		return err
	}
	v.pushAll(s.results)
	return nil
}

// openBlock handles `block`, `loop` and `if`.
func (v *validator) openBlock(i int, in binary.Instr) error {
	params, results, err := v.blockType(in)
	if err != nil {
		return err
	}

	if in.Op == opIf {
		// The condition sits above the block's parameters.
		if err := v.popExpect(binary.I32); err != nil {
			return err
		}
	}
	return v.enterBlock(i, in.Op, params, results)
}

// enterBlock is the frame push every structural opener shares: consume the parameters, open the
// frame, put the parameters back inside it, and file the arity.
//
// **Split out of openBlock for `try_table`** (slice 10), whose only difference from `block` is that
// its handler clauses are checked in the enclosing context first — so it cannot call openBlock, and
// duplicating the push would put the loop-label rule below in two places. `kind` rather than the
// whole instruction, because that is all any of this reads.
func (v *validator) enterBlock(i int, kind uint32, params, results []binary.ValType) error {
	// The parameters move from the enclosing stack into the new frame.
	if err := v.popExpectAll(params); err != nil {
		return err
	}

	labelTypes := results
	if kind == opLoop {
		// A branch to a loop re-enters it, so it carries the loop's *parameters*. Getting this
		// wrong is invisible on every block-shaped vector and on every loop whose params and
		// results coincide, which is most of them.
		labelTypes = params
	}

	v.pushFrame(kind, labelTypes, results)
	v.top().params = params
	v.pushAll(params)

	v.blocks[i] = Arity{Label: len(labelTypes), End: len(results)}
	return nil
}

// blockType resolves an opener's block type to its parameters and results.
func (v *validator) blockType(in binary.Instr) (params, results []binary.ValType, err error) {
	idx, vt, empty := binary.BlockType(in.Imm0, in.Imm1)
	switch {
	case empty:
		return nil, nil, nil
	case idx == 0 && vt != binary.ValType{}:
		// `check_blocktype`'s valtype arm (`valid.ml:420`: `ValBlockType (Some t) -> check_valtype
		// c t at`). Without this the annotation is returned unchecked, so `(block (result (ref 1)))`
		// types successfully against a module declaring no type 1 — an accept-direction gap, which
		// is why no default-lane vector could see it (#311).
		//
		// The indexed arm below needs no such call: `funcType` resolves the index and reports
		// `unknown type N` itself.
		// Named `vterr` rather than `err`: this function has a named `err` return, so `err :=`
		// trips govet's shadow and `err =` trips gocritic's sloppyReassign — the two linters want
		// opposite things here, and a distinct name satisfies both without a suppression.
		if vterr := v.checkValType(vt); vterr != nil {
			return nil, nil, vterr
		}
		return nil, []binary.ValType{vt}, nil
	}
	// The indexed form: a full function type, parameters included.
	ft, err := funcType(v.mod, idx)
	if err != nil {
		return nil, nil, err
	}
	return ft.Params, ft.Results, nil
}

// elseArm closes an `if`'s then-arm and opens its else-arm.
func (v *validator) elseArm() error {
	f := v.top()
	if f.kind != opIf {
		return fmt.Errorf("%w: else outside an if", ErrTypeMismatch)
	}
	if f.elseSeen {
		return fmt.Errorf("%w: a second else in one if", ErrTypeMismatch)
	}
	// The then-arm must have produced the block's results, and nothing more.
	if err := v.popExpectAll(f.endTypes); err != nil {
		return err
	}
	if err := v.expectEmptyFrame(); err != nil {
		return err
	}
	// Reset to the arm's entry state: the else-arm starts where the then-arm did, reachable
	// again even if the then-arm ended in `br`, and with the then-arm's local initializations
	// discarded — the else-arm is its own `check_block`, so it starts from the context the `if` was
	// entered with (`local_init.wast:39` is the vector, and see frame.initedHere).
	f.elseSeen = true
	f.unreachable = false
	v.undoFrameInits(f)
	v.stack = v.stack[:f.height]
	v.pushAll(f.params)
	return nil
}

// endBlock closes a frame, the function-body frame included.
//
// No special case for the body: it is a frame with the function's results as both its label types
// and its end types, so `end` checks it exactly as it checks a `block`. The previous shape — leave
// the body frame standing and let funcBody check it again — is the double-count grave funcBody's
// comment records.
func (v *validator) endBlock() error {
	if len(v.frames) == 0 {
		// Unreachable through the decoder, which stops at the body's matching `end`, and returned
		// rather than left to panic because "unreachable through the decoder" is a claim about
		// another package. The alternative is an index-out-of-range in the pass whose job is to
		// decide whether a module is safe to run.
		return fmt.Errorf("%w: end with no block open", ErrTypeMismatch)
	}
	f := v.top()

	// An `if` with no `else` has an implicit empty else-arm, which type-checks only when the
	// block's parameters already are its results.
	if f.kind == opIf && !f.elseSeen && !sameTypes(f.params, f.endTypes) {
		return fmt.Errorf("%w: if without else must have matching parameters and results", ErrTypeMismatch)
	}

	if err := v.popExpectAll(f.endTypes); err != nil {
		return err
	}
	if err := v.expectEmptyFrame(); err != nil {
		return err
	}

	// Nothing this frame initialized escapes it — `check_block` discards the body's list
	// (`valid.ml:966-968`). Before the pop, because the undo list lives on the frame.
	v.undoFrameInits(f)

	end := f.endTypes
	v.frames = v.frames[:len(v.frames)-1]
	if len(v.frames) == 0 {
		// That was the body frame. Its results are the function's return values, which belong to
		// the caller and not to an enclosing frame, so there is nothing to push them onto.
		return nil
	}
	v.pushAll(end)
	return nil
}

// brTable checks a `br_table`: every arm, and the default, against the operand types on the stack.
//
// # Against the stack, and not against each other — which is the whole rule
//
// The obvious reading is that the arms must agree with the default, and it is wrong. The reference's
// `BrTable` arm (`valid/valid.ml:470-475`) peeks the operand types *first* and matches everything
// against them:
//
//	let n = List.length (label c x) in
//	let ts = List.init n (fun i -> peek (n - i) s) in
//	match_stack c ts (label c x) x.at;
//	List.iter (fun x' -> match_stack c ts (label c x') x'.at) xs;
//
// The difference shows up on exactly one vector, and it is a *valid* module:
// `unreached-valid.wast`'s `meet-bottom` branches to an `(result f32)` block and an `(result f64)`
// block from the same table, after `unreachable`. Arm-versus-default rejects it — f32 is not f64 —
// but the operands are bottom, and bottom matches both, so the module is valid and this package
// refused it. That is the one false reject the accept-direction sweep found, and it is the reason
// the sweep exists: the arm-versus-default rule passes all 133 `br_table` reject vectors and would
// never have been questioned by the pass column.
//
// Arity is still enforced, because the match is length-checked: `ts` has the default's arity, so an
// arm of a different arity fails however bottom the stack is.
func (v *validator) brTable(i int, in binary.Instr) error {
	// The index operand, above the branch's own values.
	if err := v.popExpect(binary.I32); err != nil {
		return err
	}

	// **The default is in `Imm0`, and the vector is beside the body.** Not `Imm1`: `immVecIdx`
	// stages no word, so `immIdx` is this opcode's *first* staged immediate. The decoder's own
	// comment records that reasoning from the table row's field order gives the wrong answer and
	// that the right one was obtained by printing the fields — so this reads Imm0 on that
	// authority rather than on the row's shape.
	def, err := v.label(uint32(in.Imm0))
	if err != nil {
		return err
	}

	// The operand types the branch will carry, peeked rather than popped: the default's arity
	// decides how many, and slots below the frame's entry height read as bottom. Enforcing that
	// they are really *there* is popExpectAll's job below, which is where a short reachable stack
	// is caught — the same division the reference makes between `peek` (pads with BotT) and `pop`
	// (pads only for a polymorphic stack, and fails on length otherwise).
	ts := v.peekN(len(def.labelTypes))

	if err := v.matchLabel(ts, def.labelTypes, "default", uint32(in.Imm0)); err != nil {
		return err
	}
	labels, _ := v.curFunc.LabelVector(i)
	for _, l := range labels {
		f, err := v.label(l)
		if err != nil {
			return err
		}
		if err := v.matchLabel(ts, f.labelTypes, "arm", l); err != nil {
			return err
		}
	}

	if err := v.popExpectAll(ts); err != nil {
		return err
	}
	v.setUnreachable()
	return nil
}

// matchLabel requires the peeked operand types to satisfy one br_table target's label types.
//
// **The message names the types, because the version that named the counts was a false witness.**
// It read "arm 0 expects 1 values, default expects 1" — printing the one quantity that agreed,
// about a comparison over types, on the single vector the rule got wrong. The error was right that
// something disagreed and gave evidence that nothing did.
func (v *validator) matchLabel(ts, want []binary.ValType, role string, idx uint32) error {
	if len(ts) != len(want) {
		return fmt.Errorf("%w: br_table %s %d takes %s, stack has %s",
			ErrTypeMismatch, role, idx, typeList(want), typeList(ts))
	}
	for j := range want {
		if !v.matches(ts[j], want[j]) {
			return fmt.Errorf("%w: br_table %s %d takes %s, stack has %s",
				ErrTypeMismatch, role, idx, typeList(want), typeList(ts))
		}
	}
	return nil
}

// callIndirect checks a call through a table.
//
// **The index operand's type comes from the table, not from a constant** (`valid.ml:537,542`):
// `let TableT (at, _lim, t) = table c x` then `ts1 @ [NumT (numtype_of_addrtype at)]`, so a
// table64 is indexed by an i64. Hardcoding i32 here refused four valid modules
// (`call_indirect64.wast:3`, `table_init64.wast:385,444,503`) — over-rejections that produced no
// error anyone could bucket until #341 gave the accept direction a witness, and #343's cause 2.
//
// `tableAddrType` already existed for the bulk operands, which is the part worth noticing: the
// shape was diagnosed and paid for next door in `bulk.go`, and this call site re-earned the same
// grave by reading a different field. *Lessons are indexed by shape, not by file.*
//
// **And it re-earned a second one at the same site, in the other direction** (#390). This arm read the
// table for its address type and never asked what the table *held*, so `valid.ml:563`'s
// `match_reftype t (Null, FuncHT)` was missing and `(table 10 externref)` with a `call_indirect`
// through it was accepted — `call_indirect.wast:994`, an admission from the day the arm landed until
// slice 9 wrote the require in `indirectTarget` for both call sites. So the fix for one field arrived
// while another was still absent: *a call site corrected on one axis is not thereby correct on the
// others*, and the reason it stayed hidden is that this direction over-accepts, which only #341's arm
// scores.
func (v *validator) callIndirect(in binary.Instr) error {
	// Immediates in written order: type index, then table index.
	ft, tab, err := v.indirectTarget(uint32(in.Imm0), uint32(in.Imm1))
	if err != nil {
		return err
	}
	// The table index operand sits above the callee's arguments, at the table's address type.
	if err := v.popExpect(tableAddrType(tab)); err != nil {
		return err
	}
	if err := v.popExpectAll(ft.Params); err != nil {
		return err
	}
	v.pushAll(ft.Results)
	return nil
}

// selectUnannotated is `select` without a result-type vector.
//
// Its rule is narrower than it looks: the two operands must be *numeric or vector* types, never
// references. `valid.ml`'s bare `select` requires a `numtype`/`vectype`, and the annotated form
// exists precisely because reference operands need one. Accepting a reference here would be an
// accept-direction defect that the annotated form's whole existence argues against.
func (v *validator) selectUnannotated() error {
	if err := v.popExpect(binary.I32); err != nil {
		return err
	}
	t2, ok := v.pop()
	if !ok {
		return fmt.Errorf("%w: select on an empty stack", ErrTypeMismatch)
	}
	t1, ok := v.pop()
	if !ok {
		return fmt.Errorf("%w: select with one operand", ErrTypeMismatch)
	}
	if !v.matches(t1, t2) {
		return fmt.Errorf("%w: select operands are %s and %s", ErrTypeMismatch, t1, t2)
	}
	// The result is whichever operand is concrete; both may be bottom in an unreachable frame.
	res := t1
	if res == unknown {
		res = t2
	}
	if res != unknown && res.IsRef() {
		return fmt.Errorf("%w: select on %s needs a result-type annotation", ErrTypeMismatch, res)
	}
	v.push(res)
	return nil
}

// selectAnnotated is the `Select (Some ts)` arm (`valid.ml:442-446`) — `select` with a result-type
// annotation, the last instruction in the single-byte opcode space slice 1 declined (#294).
//
//	| Select (Some ts) ->
//	  require (List.length ts = 1) e.at
//	    "invalid result arity other than 1 is not (yet) allowed";
//	  check_resulttype c ts e.at;
//	  (ts @ ts @ [NumT I32T]) --> ts, []
//
// **The annotation is the type, and the stack is checked against it — never the reverse.** That
// asymmetry is the whole reason this arm waited for #294's retention rather than being approximated
// from the operands: `select (result i32)` on two `f32`s is invalid, and a validator inferring the
// type from the stack would accept it and hand the interpreter a module whose dispatch bit disagrees
// with its values. Accept-direction, §9 G-3, and no `assert_invalid` vector can score it.
//
// **Order matters and it is the reference's.** Arity is checked before the types are resolved and
// before any operand is popped, so `(select (result i32 i32) …)` on an empty stack reports the arity
// and not a stack shortage. `select.wast:373`'s module is exactly that case — its function declares
// `(result i32 i32)` and its operands are four `i32.const`s, so a validator popping first has three
// other complaints available and the corpus expects this one.
func (v *validator) selectAnnotated(i int) error {
	ts, ok := v.curFunc.SelectTypes(i)
	if !ok {
		return fmt.Errorf("%w: instruction %d", errNoSelectAnnotation, i)
	}
	if len(ts) != 1 {
		// The reference's text verbatim per 0003, with the count after it — the corpus expects
		// the prefix `invalid result arity`, and both vectors that reach here are about the
		// count, so naming it is what tells arity 0 from arity 2 in a bucket key.
		return fmt.Errorf("%w (%d annotated)", ErrInvalidResultArity, len(ts))
	}
	// `check_resulttype c ts` — over the whole vector, which is how the reference writes it.
	//
	// **Written as a loop rather than as `ts[0]`, so that the arity require above is the rule and
	// not also this line's bounds guard.** It was `ts[0]` first, and the falsification run that
	// disabled the require to watch the arity rows die found the arity-0 row dying by *panic*
	// instead: with the require gone, indexing an empty annotation is an index-out-of-range in the
	// package whose job is to decide whether a module is safe to run. The row still went red, so
	// the control was never in question — but a rule that is silently load-bearing for memory
	// safety is one lifted restriction away from a crash, and the reference will lift this one
	// ("not (yet) allowed"). Everything below is index-free for the same reason: the arity is the
	// only thing that has to change when it does.
	for _, t := range ts {
		if err := v.checkValType(t); err != nil {
			return err
		}
	}
	// `ts @ ts @ [i32] --> ts` popped from the top down: the condition, then both operands, each
	// against the annotation rather than against each other. `matches` is not consulted here for the
	// same reason — `popExpect` already admits `unknown` in an unreachable frame, and two operands
	// agreeing with a type they were both checked against agree with each other by construction.
	if err := v.popExpect(binary.I32); err != nil {
		return err
	}
	if err := v.popExpectAll(ts); err != nil {
		return err
	}
	if err := v.popExpectAll(ts); err != nil {
		return err
	}
	v.pushAll(ts)
	return nil
}

// checkValType is `check_valtype` (`valid.ml:131-136`), which is a no-op for every form except one:
// a reference type naming a *concrete* type index has to name one that exists.
//
// The numeric and vector cases are `()` in the reference (`check_numtype`, `check_vectype`), and the
// abstract heaptypes are `()` in `check_heaptype`. What is left is `UseHT (Idx x)` reaching
// `check_typeuse`'s `type_ c x` — the same `lookup "type"` every other index-space check in this
// package goes through, so the message is `unknown type N` and not a paraphrase.
//
// **Two callers, and the second one was a gap this comment used to describe as open.** It read
// "`blockType`'s valtype form does not call this and the reference's `check_blocktype` does"
// (`:420`: `ValBlockType (Some t) -> check_valtype c t at`), so `(block (result (ref 99)))` was
// accepted with no such type in the module — an accept-direction gap of exactly the shape #294
// closed for `select`, found while reading the function that closed it. **#311 closed it**, and
// `blockType` now calls this; the sentence is kept in the past tense rather than deleted because the
// reason it was *not* fixed in #294 is the durable part: a different opcode family with its own
// corpus vectors and its own board delta, and folding it in would have put a second reward under the
// first one's forecast.
func (v *validator) checkValType(t binary.ValType) error {
	return checkValTypeScoped(len(v.mod.Types), t)
}

// checkValTypeScoped is `check_valtype` against a stated size of `c.types` rather than against the
// whole module's.
//
// **The scope is a parameter because `check_rectype` moves it** (valid.ml:178-189): the context is
// built one rec group at a time, `c' = {c with types = c.types @ dts}`, so a type reference inside
// group *k* resolves against groups `0..k` and not against the flat type space. Every site that runs
// *after* the type section — a local, an element segment's reftype, a block's result type — sees the
// whole space and passes `len(m.Types)`, which is what `checkValType` above does; only `checkTypes`
// passes a prefix. One function rather than two so that the message is the same `unknown type N`
// wherever the rule fires, which is the reason `checkValType` had for going through the same lookup
// every other index-space check uses.
func checkValTypeScoped(scope int, t binary.ValType) error {
	if !t.IsIndexed() {
		return nil
	}
	if idx := t.Index(); uint64(idx) >= uint64(scope) {
		return fmt.Errorf("%w %d (%d in scope)", ErrUnknownType, idx, scope)
	}
	return nil
}

// errNoSelectAnnotation is opcode `0x1C` reaching the validator with no retained annotation.
//
// **Undeclared and unreachable by construction**, on `errNoNaturalWidth`'s posture and for its
// reason: this is not a decline (the instruction is plainly in this slice's vocabulary now) and not
// a verdict about the module (nothing in it is wrong) — it is the decoder and this arm disagreeing
// about what `0x1C` files, which is an engine bug and belongs in a channel nobody expects to see.
//
// The decoder files a vector for every `0x1C`, empty annotation included, which is what makes this
// unreachable; `binary.TestSelectRetainsTheAnnotationIncludingItsIllegalArities` is the control that
// says so rather than this comment claiming it.
var errNoSelectAnnotation = errors.New("internal: select 0x1C with no retained result-type annotation")

// localOp handles the three local instructions.
func (v *validator) localOp(in binary.Instr) error {
	idx := in.Imm0
	if idx >= uint64(len(v.locals)) {
		return fmt.Errorf("%w %d (%d in scope)", ErrUnknownLocal, idx, len(v.locals))
	}
	t := v.locals[idx]
	switch in.Op {
	case opLocalGet:
		// `let LocalT (init, t) = local c x in require (init = Set) …` (`valid.ml:589-590`) — before
		// the push, because a local that may not be read has no type to contribute and the
		// alternative is one error reported as another downstream.
		if !v.localInit[idx] {
			return fmt.Errorf("%w: local %d", ErrUninitializedLocal, idx)
		}
		v.push(t)
	case opLocalSet:
		if err := v.popExpect(t); err != nil {
			return err
		}
		v.initLocal(idx)
	case opLocalTee:
		if err := v.popExpect(t); err != nil {
			return err
		}
		// `LocalTee` returns `[x]` exactly as `LocalSet` does (`valid.ml:593-599`), so the push below
		// is reading a local this instruction has just initialized and needs no `Set` check of its
		// own. `local_init.wast`'s `get-after-tee` and `tee-init` are the two vectors that fail if
		// this arm is written as a set followed by the get arm above.
		v.initLocal(idx)
		v.push(t)
	}
	return nil
}

// globalOp handles `global.get` and `global.set`.
func (v *validator) globalOp(in binary.Instr) error {
	t, mutable, err := v.globalAt(uint32(in.Imm0))
	if err != nil {
		return err
	}
	if in.Op == opGlobalGet {
		v.push(t)
		return nil
	}
	if !mutable {
		return fmt.Errorf("%w (global %d)", ErrGlobalImmutable, in.Imm0)
	}
	return v.popExpect(t)
}

// funcTypeAt resolves a *function index* — imports first, then defined — to its type.
//
// A delegation to funcTypeIndexAt since #359, which needed the index rather than the resolved
// type: `ref.func`'s result is `(ref $t)` and names the type index. The walk stays in one place on
// #241's rule, and the split is the one `tableTypeAt`'s comment describes from the other side — a
// lookup that discards part of its answer is the special case, so the *full* answer is what the
// shared function returns and each caller keeps what it needs. `funcTypeAt` keeping the resolution
// here rather than at its callers is what makes `funcType`'s kind check (a struct type where a
// functype is wanted) common to both.
func (v *validator) funcTypeAt(idx uint32) (binary.FuncType, error) {
	ti, err := v.funcTypeIndexAt(idx)
	if err != nil {
		return binary.FuncType{}, err
	}
	return funcType(v.mod, ti)
}

// funcTypeIndexAt resolves a *function index* to the *type index* it declares.
//
// A delegation since #413's start-section slice, which is `globalAt`→`globalTypeAt`'s arrangement
// for the same reason: `check_start` asks this question at *module* level (valid.ml:1112, outside
// any body), so there was no validator to hang it off, and writing the walk a second time is the
// shape #241 argued against — two functions answering one index-space question agree until one of
// them learns something. Unlike `globalAt` there is no narrowing parameter, because a function's
// index space does not grow while the module is being checked.
func (v *validator) funcTypeIndexAt(idx uint32) (uint32, error) {
	return funcTypeIndexIn(v.mod, idx)
}

// funcTypeIndexIn is funcTypeIndexAt's body, over a module rather than a validator.
//
// The interleaving is the module's, not a convention: an imported function occupies function
// index 0 before any defined function does. `internal/interp` resolves it the same way
// (`call.go:186`, `resolveCall`'s `idx < uint32(in.mod.ImportedFuncs())` — the symbol is named
// because this citation was valid and #440 broke it by adding lines above it, which is #456),
// and getting it backwards would type-check every call in a module without
// imports and misresolve every call in a module with them.
func funcTypeIndexIn(m *binary.Module, idx uint32) (uint32, error) {
	imported := uint32(m.ImportedFuncs())
	if idx < imported {
		n := 0
		for i := range m.Imports {
			if m.Imports[i].Kind != binary.ExternFunc {
				continue
			}
			if uint32(n) == idx {
				return m.Imports[i].Index, nil
			}
			n++
		}
		return 0, fmt.Errorf("%w %d (import scan found no match)", ErrUnknownFunc, idx)
	}
	def := idx - imported
	if def >= uint32(len(m.Funcs)) {
		return 0, fmt.Errorf("%w %d (%d in scope)",
			ErrUnknownFunc, idx, imported+uint32(len(m.Funcs)))
	}
	return m.Funcs[def].TypeIndex, nil
}

// globalAt resolves a global index across the same import-then-defined split.
//
// A delegation since the check_global slice, which needed the same walk under a *narrower* scope
// than a function body has — the reference grows the global context one global at a time while it
// checks their initializers (valid.ml:1059), so the question "which globals are in scope" has two
// answers and only one walk. It is the delegating shape #241 argued for — two functions answering
// one index-space question agree until one of them learns something. The specimen that comment used
// to name was `requireTable`→`tableTypeAt`, and **that specimen is now a grave rather than a
// precedent**: `requireTable` discarded the table it resolved, its own doc comment described the
// discard as the design ("a lookup whose result is discarded"), and the discarded value was exactly
// the address type `call_indirect` needed (#343 cause 2). Delegation was never the problem;
// delegating and then throwing the answer away was. Deleted with that fix, so this comment cites the
// reason and not the corpse.
// **The scope comes off the validator rather than off the module, and that is the sentence this
// comment used to get wrong.** It read "full scope is the right argument here because every caller
// of this method validates a function body" — true while the only walk was a body's, and false the
// moment `checkConst` began typing a global's initializer with the same walk. Passing
// `len(v.mod.Globals)` there makes `(module (global i32 (global.get 0)))` resolve to the global whose
// initializer is being checked, which is `unknown global 0` in the reference: a rule that reads its
// own subject as being in scope. `globalScope` is the field, and funcBody is the caller that sets it
// to the full count for the reason the old sentence gave.
func (v *validator) globalAt(idx uint32) (binary.ValType, bool, error) {
	return globalTypeAt(v.mod, idx, v.globalScope)
}

// sameTypes compares two type sequences by identity.
func sameTypes(a, b []binary.ValType) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// mnemonic renders an instruction for an error message, on the authority's own table.
//
// **`ok` from that table means "there is a row", not "there is a name"**, and the difference is
// load-bearing for exactly the opcodes this package dispatches most: `end` (0x0B) and `else`
// (0x05) have rows with an *empty* mnemonic, because `decode.ml` treats them as terminators of an
// instruction sequence rather than as named instructions. So the first version of this printed
// `instr 1 ()` for every error at a block's `end` — a witness that names nothing, in the one
// message a reader uses to find the instruction. The empty name is checked as well as the
// boolean, and the fallback is the byte, which at least resolves.
func mnemonic(in binary.Instr) string {
	if in.Prefix != 0 {
		if name, _, ok := binary.PrefixedOp(in.Prefix, in.Op); ok && name != "" {
			return name
		}
		return fmt.Sprintf("%#02x %#02x", in.Prefix, in.Op)
	}
	if name, ok := binary.OpMnemonic(in.Op); ok && name != "" {
		return name
	}
	// The four slice 1 dispatches whose rows carry no name. Spelled here rather than left as hex
	// because an error at `end` is the most common one this package produces.
	switch in.Op {
	case opEnd:
		return "end"
	case opElse:
		return "else"
	}
	return fmt.Sprintf("%#02x", in.Op)
}
