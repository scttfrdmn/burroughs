// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package validate

import (
	"errors"
	"fmt"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// The stack-switching proposal's seven instructions, D1 of the v0.19.0 plan (#1525, ADR 0163 (g)).
//
// # The authority, and why every citation here is a symbol
//
// The rules are the stack-switching pin's `valid.ml` (f0b43ef), which its fetch script asserts
// present but which no pin licenses for *line* citations: licensing a third `valid.ml` would route
// this package's range checks through a third vocabulary, and nothing here needs a range. So each
// rule is cited by the reference's own name — `check_instr`'s arm, `check_resume_table`,
// `cont_type`, `conttype_of_heaptype`, `check_cast` — and quoted, which is the form a symbol citation
// takes when the reader cannot follow a line number.
//
// # No gate here, by §9 G-2's division of labour
//
// Every construct below reaches the validator only through a decoder that admitted it, and the
// decoder admits it only under Features.StackSwitching. So none of these arms asks the gate, and
// the one rule that runs on every module — `check_cast`, inside `ref.test`, `ref.cast` and the two
// `br_on_cast`s — is vacuous with the gate off: no type in the gate-off universe is a subtype of
// `(ref null cont)`, which `TestTheCastRestrictionIsVacuousWithoutAContinuationType` measures over
// the whole abstract space rather than asserts.
//
// # Nothing here executes
//
// Validation is the whole of what D1 gives these instructions. The interpreter executes three since
// E1 (#1526) and three more since E2 (#1527), and declines `switch` by name until E3 (#1528). That
// decline is `interp.ErrContinuationUnimplemented`'s business, not this file's.
const (
	opContNew        = 0xe0
	opContBind       = 0xe1
	opSuspend        = 0xe2
	opResume         = 0xe3
	opResumeThrow    = 0xe4
	opResumeThrowRef = 0xe5
	opSwitch         = 0xe6
)

// The family's three sentinels, each the stack-switching pin's own string (0003). The other refusals
// the family has are `type mismatch` with the reference's tail — `in continuation types`, `in switch
// tag` — so they wrap ErrTypeMismatch rather than declaring a sentinel per sentence, which is how the
// harness's prefix match (ADR 0045) reads them and how every other `type mismatch` refusal in this
// package is built.
var (
	// ErrNonContinuationType is `cont_type`'s kind check: the index resolves and names something
	// other than a continuation type —
	//
	//	| _ -> error x.at ("non-continuation type " ^ I32.to_string_u x.it)
	//
	// and `conttype_of_heaptype`'s, which reaches the same function for an indexed heap type.
	// Formatted `%w %d` at every site, so `cont.wast`'s `non-continuation type 0` rows match and the
	// bare `non-continuation type` rows match as a prefix.
	ErrNonContinuationType = errors.New("non-continuation type")

	// ErrNonFunctionType is `func_type`'s kind check, reached from `check_comptype`'s `ContT` arm
	// (checkContType): a continuation type over something that is not a function type.
	//
	// The string `funcType` would have printed for the same check is `type mismatch`, and that
	// divergence from the reference is ADR 0032's open item, untouched here; see checkContType for
	// why this arm spells the reference's text and funcType still does not.
	ErrNonFunctionType = errors.New("non-function type")

	// ErrInvalidContCast is `check_cast`, the proposal's one rule over instructions it did not add:
	//
	//	require (not (match_reftype c.types rt (Null, ContHT))) at
	//	  "invalid cast to continuation types"
	//
	// A continuation reference cannot be the *target* of a cast, so `ref.test`, `ref.cast`,
	// `br_on_cast` and `br_on_cast_fail` refuse one. The operand can still be one; only the named type
	// is restricted.
	ErrInvalidContCast = errors.New("invalid cast to continuation types")
)

// contInstr types one of the seven instructions. `i` is the instruction index, needed by the three
// resume forms to reach their retained handler vectors (binary.Func.HandlerVector).
func (v *validator) contInstr(i int, in binary.Instr) error {
	switch in.Op {
	case opContNew:
		return v.contNew(uint32(in.Imm0))
	case opContBind:
		return v.contBind(uint32(in.Imm0), uint32(in.Imm1))
	case opSuspend:
		return v.suspend(uint32(in.Imm0))
	case opResume:
		return v.resume(i, uint32(in.Imm0))
	case opResumeThrow:
		return v.resumeThrow(i, uint32(in.Imm0), uint32(in.Imm1))
	case opResumeThrowRef:
		return v.resumeThrowRef(i, uint32(in.Imm0))
	case opSwitch:
		return v.switchInstr(uint32(in.Imm0), uint32(in.Imm1))
	}
	// Unreachable through the dispatch in instr.go, which routes exactly these seven here. Loud rather
	// than a bare nil, for checkCatch's reason: an eighth opcode arriving would otherwise read as typed.
	return fmt.Errorf("%w: opcode %#02x is not one of the stack-switching family's seven", ErrUnsupported, in.Op)
}

// contTypeAt is `cont_type c x`: resolve a type index and require a continuation type, answering
// with the function type index the continuation is over —
//
//	let cont_type (c : context) x =
//	  match expand_deftype (type_ c x) with
//	  | ContT ut -> ut
//	  | _ -> error x.at ("non-continuation type " ^ I32.to_string_u x.it)
//
// `type_ c x` is expandTypeAt, whose `unknown type N` is every slice's spelling of the lookup.
func (v *validator) contTypeAt(idx uint32) (uint32, error) {
	ct, err := v.expandTypeAt(idx)
	if err != nil {
		return 0, err
	}
	if ct.Kind != binary.CompCont {
		return 0, fmt.Errorf("%w %d (a %s)", ErrNonContinuationType, idx, ct.Kind)
	}
	return ct.Cont, nil
}

// contFuncType is `cont_type` followed by `functype_of_conttype`: the function type a continuation
// type index is over. The second lookup cannot fail on a module whose type section validated —
// checkContType required the index to name a function type — and funcType answers it anyway, since
// a type section is checked before any body and this is reached only from a body.
func (v *validator) contFuncType(idx uint32) (binary.FuncType, error) {
	fn, err := v.contTypeAt(idx)
	if err != nil {
		return binary.FuncType{}, err
	}
	return funcType(v.mod, fn)
}

// contNew is `ContNew x`:
//
//	let ut = cont_type c x in
//	[RefT (Null, UseHT ut)] --> [RefT (NoNull, UseHT (Def (type_ c x)))], []
//
// A nullable reference to the *function* type in, a non-null reference to the *continuation* type
// out. The null is a run-time trap (`null function reference`), not a typing error.
func (v *validator) contNew(x uint32) error {
	fn, err := v.contTypeAt(x)
	if err != nil {
		return err
	}
	if err := v.popExpect(binary.RefType(fn, true)); err != nil {
		return err
	}
	v.push(binary.RefType(x, false))
	return nil
}

// contBind is `ContBind (x, y)`, partial application of a continuation's leading parameters:
//
//	let ut = cont_type c x in
//	let (ts1, ts2) = functype_of_conttype c ut x.at in
//	let ut' = cont_type c y in
//	let (ts1', _) as ft' = functype_of_conttype c ut' y.at in
//	require (List.length ts1 >= List.length ts1') x.at
//	  "type mismatch in continuation arguments";
//	let ts11, ts12 = Lib.List.split (List.length ts1 - List.length ts1') ts1 in
//	require (match_functype c.types (ts12, ts2) ft') e.at
//	  "type mismatch in continuation types";
//	(ts11 @ [RefT (Null, UseHT (Def (type_ c x)))]) -->
//	  [RefT (NoNull, UseHT (Def (type_ c y)))], []
//
// `ts11` are the bound arguments, taken from the stack; what remains, `ts12 -> ts2`, must be a
// subtype of `y`'s function type — **structurally**, through match_functype, which is why
// `validation_gc.wast`'s `$subtyping0` binds `$ct1` to `$ct0_sup` with no declared relation at all.
func (v *validator) contBind(x, y uint32) error {
	ft, err := v.contFuncType(x)
	if err != nil {
		return err
	}
	ft2, err := v.contFuncType(y)
	if err != nil {
		return err
	}
	if len(ft.Params) < len(ft2.Params) {
		return fmt.Errorf("%w in continuation arguments: type %d takes %d, type %d takes %d",
			ErrTypeMismatch, x, len(ft.Params), y, len(ft2.Params))
	}
	split := len(ft.Params) - len(ft2.Params)
	bound, rest := ft.Params[:split], ft.Params[split:]
	if !v.matchesFunc(rest, ft.Results, ft2) {
		return fmt.Errorf("%w in continuation types: %s -> %s does not match type %d's function type",
			ErrTypeMismatch, typeList(rest), typeList(ft.Results), y)
	}
	operands := make([]binary.ValType, 0, len(bound)+1)
	operands = append(operands, bound...)
	operands = append(operands, binary.RefType(x, true))
	if err := v.popExpectAll(operands); err != nil {
		return err
	}
	v.push(binary.RefType(y, false))
	return nil
}

// suspend is `Suspend x`:
//
//	let tag = tag c x in
//	let (ts1, ts2) = functype_of_tagtype c tag x.at in
//	ts1 --> ts2, []
//
// The tag's parameters go to the handler and its *results* come back when the continuation is
// resumed — the first instruction to read a tag's results, which is why checkTagType admits them
// under the gate (ADR 0163 (e)).
func (v *validator) suspend(x uint32) error {
	ft, err := tagTypeAt(v.mod, x)
	if err != nil {
		return err
	}
	if err := v.popExpectAll(ft.Params); err != nil {
		return err
	}
	v.pushAll(ft.Results)
	return nil
}

// resume is `Resume (x, xys)`:
//
//	let ut = cont_type c x in
//	let (ts1, ts2) = functype_of_conttype c ut x.at in
//	check_resume_table c ts2 xys e.at;
//	(ts1 @ [RefT (Null, UseHT (Def (type_ c x)))]) --> ts2, []
func (v *validator) resume(i int, x uint32) error {
	ft, err := v.contFuncType(x)
	if err != nil {
		return err
	}
	if err := v.checkResumeTable(i, ft.Results); err != nil {
		return err
	}
	return v.popContAndPush(ft.Params, x, ft.Results)
}

// resumeThrow is `ResumeThrow (x, y, xys)`: the continuation is resumed by raising tag `y` inside
// it, so the operands are the *tag's* parameters rather than the continuation's —
//
//	let ut = cont_type c x in
//	let (_ts1, ts2) = functype_of_conttype c ut x.at in
//	let tag = tag c y in
//	let (ts0, _) = functype_of_tagtype c tag y.at in
//	check_resume_table c ts2 xys e.at;
//	(ts0 @ [RefT (Null, UseHT (Def (type_ c x)))]) --> ts2, []
func (v *validator) resumeThrow(i int, x, y uint32) error {
	ft, err := v.contFuncType(x)
	if err != nil {
		return err
	}
	tag, err := tagTypeAt(v.mod, y)
	if err != nil {
		return err
	}
	if err := v.checkResumeTable(i, ft.Results); err != nil {
		return err
	}
	return v.popContAndPush(tag.Params, x, ft.Results)
}

// resumeThrowRef is `ResumeThrowRef (x, xys)`, resume_throw with the exception already a value:
//
//	let ut = cont_type c x in
//	let (_ts1, ts2) = functype_of_conttype c ut x.at in
//	check_resume_table c ts2 xys e.at;
//	([RefT (Null, ExnHT); RefT (Null, UseHT (Def (type_ c x)))]) --> ts2, []
func (v *validator) resumeThrowRef(i int, x uint32) error {
	ft, err := v.contFuncType(x)
	if err != nil {
		return err
	}
	if err := v.checkResumeTable(i, ft.Results); err != nil {
		return err
	}
	return v.popContAndPush([]binary.ValType{exnRef}, x, ft.Results)
}

// popContAndPush is the shape the three resume forms share: `(below @ [RefT (Null, x)]) --> results`.
func (v *validator) popContAndPush(below []binary.ValType, x uint32, results []binary.ValType) error {
	operands := make([]binary.ValType, 0, len(below)+1)
	operands = append(operands, below...)
	operands = append(operands, binary.RefType(x, true))
	if err := v.popExpectAll(operands); err != nil {
		return err
	}
	v.pushAll(results)
	return nil
}

// checkResumeTable is `check_resume_table c ts2 xys`, over the handler vector the decoder retained
// for instruction i:
//
//	| OnLabel x2 ->
//	  let (ts3, ts4) = functype_of_tagtype c (tag c x1) x1.at in
//	  let ts' = label c x2 in
//	  (match Lib.List.last_opt ts' with
//	  | Some (RefT (nul', (UseHT _ as ht))) ->
//	    let ut = conttype_of_heaptype c ht x2.at in
//	    let ft' = functype_of_conttype c ut x2.at in
//	    require (match_functype c.types (ts4, ts2) ft') x2.at
//	      "type mismatch in continuation type";
//	    match_stack c (ts3 @ [RefT (nul', ht)]) ts' x2.at
//	  | _ -> error at ("type mismatch: instruction requires concrete continuation reference type" ^
//	                   " but label has " ^ string_of_resulttype ts'))
//	| OnSwitch ->
//	  let (ts3, _ts4) = functype_of_tagtype c (tag c x1) x1.at in
//	  require (match_resulttype c.types ts3 []) x1.at "type mismatch tag type"
//
// # What the label receives, and the one place subtyping is structural
//
// A `(on $t $l)` clause branches to `$l` with the tag's parameters and the suspended continuation,
// so the label's last type must be a *concrete* continuation reference (`(ref $ct)`, never `(ref
// cont)` — `cont.wast`'s two rows with the reference's full sentence), and the continuation that
// arrives there takes the tag's *results* and returns the resumed continuation's results. That last
// check is `match_functype` against the label's function type, which is structural: the label's
// continuation type need not be the one the instruction names, nor declared related to it
// (`validation_gc.wast`'s `$subtyping_resume0`). The payload, by contrast, goes through
// `match_stack`, which is ordinary — nominal — subtyping, and that file's last vector is the
// difference.
//
// # The clauses are checked in the instruction's own context
//
// Unlike try_table's, these clauses belong to an instruction that opens no frame, so "the enclosing
// context" and "the current context" are one context, and the label numbering is the current one.
func (v *validator) checkResumeTable(i int, resumed []binary.ValType) error {
	// An absent vector and an empty one check identically, for tryTable's reason; HandlerVector's
	// ability to tell them apart is the interpreter's need.
	hs, _ := v.curFunc.HandlerVector(i)
	for k := range hs {
		if err := v.checkHandler(hs[k], resumed); err != nil {
			return fmt.Errorf("%w (handler %d)", err, k)
		}
	}
	return nil
}

// checkHandler is one clause of checkResumeTable.
func (v *validator) checkHandler(h binary.Handler, resumed []binary.ValType) error {
	tag, err := tagTypeAt(v.mod, h.TagIndex)
	if err != nil {
		return err
	}
	switch h.Kind {
	case binary.OnLabel:
	case binary.OnSwitch:
		// `match_resulttype c.types ts3 []`: a switch target's tag takes no parameters, since a
		// `switch` hands the target nothing but the continuation it came from.
		if len(tag.Params) != 0 {
			return fmt.Errorf("%w tag type: a switch handler's tag %d takes %s",
				ErrTypeMismatch, h.TagIndex, typeList(tag.Params))
		}
		return nil
	default:
		// Unreachable through the decoder, which admits exactly the two wire bytes (decodeHandler,
		// binary.ErrMalformedHandler). checkCatch's reason for being loud.
		return fmt.Errorf("handler clause kind %#x is not one of check_resume_table's two arms", byte(h.Kind))
	}

	f, err := v.label(h.LabelIndex)
	if err != nil {
		return err
	}
	labelTypes := f.labelTypes
	if len(labelTypes) == 0 || !labelTypes[len(labelTypes)-1].IsIndexed() {
		return fmt.Errorf("%w: instruction requires concrete continuation reference type but label has %s",
			ErrTypeMismatch, typeList(labelTypes))
	}
	last := labelTypes[len(labelTypes)-1]
	// `conttype_of_heaptype c ht x2.at`, whose indexed arm is `cont_type c x`.
	cft, err := v.contFuncType(last.Index())
	if err != nil {
		return err
	}
	if !v.matchesFunc(tag.Results, resumed, cft) {
		return fmt.Errorf("%w in continuation type: label %d's continuation type %d takes %s and returns %s",
			ErrTypeMismatch, h.LabelIndex, last.Index(), typeList(cft.Params), typeList(cft.Results))
	}
	// `match_stack c (ts3 @ [RefT (nul', ht)]) ts'`: what the handler hands over, against what the
	// label takes, element by element. The continuation's type is the label's own last type, so
	// that position always matches; the payload is where this can refuse.
	provided := make([]binary.ValType, 0, len(tag.Params)+1)
	provided = append(provided, tag.Params...)
	provided = append(provided, last)
	if len(provided) != len(labelTypes) {
		return handlerMismatch(provided, labelTypes)
	}
	for j := range provided {
		if !v.matches(provided[j], labelTypes[j]) {
			return handlerMismatch(provided, labelTypes)
		}
	}
	return nil
}

// handlerMismatch is `match_stack`'s sentence over a handler clause: `"stack" "instruction"`, so the
// label's types are what the instruction requires and the handler's are what the stack has.
func handlerMismatch(provided, label []binary.ValType) error {
	return fmt.Errorf("%w: instruction requires %s but stack has %s",
		ErrTypeMismatch, typeList(label), typeList(provided))
}

// switchInstr is `Switch (x, y)`, a symmetric transfer to the continuation on top of the stack:
//
//	let ut1 = cont_type c x in
//	let (ts11, ts12) = functype_of_conttype c ut1 x.at in
//	let (ts21, ts22) =
//	  match Lib.List.last_opt ts11 with
//	  | Some (RefT (_nul', (UseHT _ as ht))) ->
//	    functype_of_conttype c (conttype_of_heaptype c ht x.at) x.at
//	  | _ -> error x.at ("type mismatch: instruction requires continuation reference type" ^
//	                     " but the type annotation has " ^ string_of_resulttype ts11)
//	in
//	let et = tag c y in
//	let (ts31, t) = functype_of_tagtype c et y.at in
//	require (ts31 = []) y.at "type mismatch in switch tag";
//	require (match_resulttype c.types ts12 t) y.at "type mismatch in continuation types";
//	require (match_resulttype c.types t ts22) y.at "type mismatch in continuation types";
//	let ts11' = Lib.List.lead ts11 in
//	(ts11' @ [RefT (Null, UseHT (Def (type_ c x)))]) --> ts21, []
//
// The target continuation `x` takes, as its last parameter, the continuation the switch suspends —
// so `x`'s last parameter type names the *current* continuation's type, whose function type
// `(ts21, ts22)` is what this instruction returns when the current continuation is later resumed.
func (v *validator) switchInstr(x, y uint32) error {
	ft, err := v.contFuncType(x)
	if err != nil {
		return err
	}
	if len(ft.Params) == 0 || !ft.Params[len(ft.Params)-1].IsIndexed() {
		return fmt.Errorf("%w: instruction requires continuation reference type but the type annotation has %s",
			ErrTypeMismatch, typeList(ft.Params))
	}
	cur, err := v.contFuncType(ft.Params[len(ft.Params)-1].Index())
	if err != nil {
		return err
	}
	tag, err := tagTypeAt(v.mod, y)
	if err != nil {
		return err
	}
	if len(tag.Params) != 0 {
		return fmt.Errorf("%w in switch tag: tag %d takes %s", ErrTypeMismatch, y, typeList(tag.Params))
	}
	c := tctx{gotMod: v.mod, wantMod: v.mod}
	if !matchResultType(c, ft.Results, tag.Results) || !matchResultType(c, tag.Results, cur.Results) {
		return fmt.Errorf("%w in continuation types: tag %d returns %s", ErrTypeMismatch, y, typeList(tag.Results))
	}
	lead := ft.Params[:len(ft.Params)-1]
	operands := make([]binary.ValType, 0, len(lead)+1)
	operands = append(operands, lead...)
	operands = append(operands, binary.RefType(x, true))
	if err := v.popExpectAll(operands); err != nil {
		return err
	}
	v.pushAll(cur.Params)
	return nil
}

// matchesFunc is `match_functype c.types (params, results) want` within this module (match.ml's
// `match_functype`): contravariant in the parameters, covariant in the results.
func (v *validator) matchesFunc(params, results []binary.ValType, want binary.FuncType) bool {
	c := tctx{gotMod: v.mod, wantMod: v.mod}
	return matchResultType(c.flip(), want.Params, params) && matchResultType(c, results, want.Results)
}

// checkCast is `check_cast`, run on the *target* reftype of the four cast instructions after
// check_reftype and before anything else, the reference's order (ErrInvalidContCast).
func (v *validator) checkCast(rt binary.ValType) error {
	if v.matches(rt, refAbstract(binary.HeapCont, true)) {
		return fmt.Errorf("%w: %s", ErrInvalidContCast, rt)
	}
	return nil
}
