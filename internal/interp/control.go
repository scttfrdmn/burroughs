package interp

import (
	"errors"
	"fmt"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// The structured control flow arms: block, loop, if/else, br, br_if, br_table, return (#7).
//
// # Target resolution: what this does, and the debt it takes
//
// A branch names a *label* — a count of enclosing blocks to exit — and the engine has to turn
// that into an index in `[]Instr`. Three places can do it:
//
//   - **At branch time**, scanning for the matching delimiter on every branch.
//   - **At block entry**, scanning once when the block is pushed, so each branch out of it is
//     an assignment to `pc`. **This is what the code below does** (`matchEnd`, `elseOf`).
//   - **At build time**, one pass per body recording every pairing, so entering a block is also
//     free. This is 0002's letter — "decode once into `[]ins` with pre-decoded immediates and
//     resolved targets".
//
// **So this is not yet 0002's form, and the gap is stated rather than glossed.** Entry-time
// resolution is correct and needs no new state; what it costs is a scan per *dynamic* block
// entry, which in a loop body is paid per iteration. That is precisely the shape of cost 0002
// rejected the side table over — build cost amortizes on §1's workload, hot-loop cost does not —
// so the third option is the one this engine should end at, and it is deferred here rather than
// declined: it wants the pairing to live beside the body, which is a retention question in
// `binary` (a parallel array keyed by instruction index) that `br_table`'s label vector also
// needs and that neither has yet. **#136 is CLOSED as measured-and-declined**, and this sentence read
// "Filed as #136" — which reads as open work and is not. The table was built behind
// `-tags burroughs_endtable` (ADR 0048), measured, and the *flip* declined on Scott's #508 ruling: the
// pre-registered >=5% on `Coupled/*/arith` was not met and memory went +13.2%. So the third option is
// **decided against by default**, not pending. A workload where it is worth 31-69x — `select`-dense hot
// loops, where `matchEnd` is 95.91% of runtime — is recorded on #835, which is evidence about a
// population the decline did not measure rather than a reversal of it. Its definition of done was a *benchmark*
// rather than a vector — both readings are correct, so the suite cannot see the difference and only
// a measurement can: `internal/interp/scanbench`. This header claimed a failing test — **grave #501**.
//
// # Why the pairing is exact rather than approximate
//
// It relies on the decoder retaining both delimiters, which it does deliberately: `structural`
// emits the header *before* the nested body precisely so a target is an index into the same
// slice, and it emits `ELSE` because otherwise an `if`'s two arms are one undifferentiated run
// with no declared lengths. So the pairing is a paren-match over a sequence where every opener
// and every closer is present as an instruction — no re-decoding, no arithmetic on lengths.
//
// # What is absent, and named so the next author does not read it as done
//
// `br_table` (0x0e) **is** here now — its arm is in exec.go and its label vector is retained in
// `Func.Labels`, the side table keyed by instruction index that 0016 records. The paragraph this
// replaces said it was absent and deferred the retention, which was true for one PR; keeping the
// sentence would have made this file assert the opposite of what the engine does. What the
// retention did *not* do is settle #136: the side table holds the labels as written, and the
// block-pairing question above is still resolved at block entry.
//
// Still absent: `call`/`call_indirect` (0x10/0x11). The first needs a frame stack, the second
// needs tables and element segments that `binary.Module` does not retain at all — and that
// retention is shaped by the wire form rather than by `call_indirect`'s convenience, because
// `table.init` and active-elem instantiation are its later consumers.

// label is one entry on the control stack: an active block, loop, or if.
type label struct {
	// cont is where a branch to this label lands, and **it differs by construct**, which is
	// the whole content of structured control flow. Branching to a `block` or an `if` exits
	// it, so cont is one past its END; branching to a `loop` re-enters it, so cont is the
	// instruction after the loop header. Getting this backwards makes every loop a straight
	// line and every block an infinite one, and both still terminate on many vectors — which
	// is why it is stated here rather than inferred at the branch site.
	cont int

	// arity is how many *numeric* values the label yields — the count a branch must leave on
	// the numeric stack. For a block or if that is the blocktype's numeric result count;
	// **for a loop it is the numeric parameter count**, because re-entering a loop supplies
	// its parameters rather than its results (`eval.ml`'s `Label (n, es)` is built from
	// `blocktype`'s *input* arity for Loop). One field with two derivations, not two fields,
	// so a branch does not have to know which construct it is leaving.
	arity int

	// refArity is arity's reference-stack twin (#196/#197) — the count of ref-typed values a
	// branch must leave on `st.refs`, same block-vs-loop derivation as arity. **Two fields,
	// not one shared count**, for the reason `call.go`'s `invoke` already established for a
	// callee's result arity: the two arrays have independent depths (0002), so one counter
	// cannot answer "how many of each" and a branch that only tracked arity would either
	// leave stale reference scratch behind or truncate a numeric-only block's (harmless, since
	// refArity is 0) reference stack incorrectly the day a block mixes kinds.
	refArity int

	// height is the *numeric* value stack depth at the point the label was pushed, excluding
	// the operands the block itself consumes. A branch truncates to height+arity: the spec's
	// "pop the values, pop the frames, push the values back".
	height int

	// refHeight is height's reference-stack twin, excluding the ref-typed operands the block
	// itself consumes.
	refHeight int

	// isHandler is true exactly for a label `try_table` pushed — every other construct leaves
	// it false. The scan that looks for an enclosing handler (tryCatch, exec.go) tests this
	// rather than `len(catches) > 0`, because a zero-clause `try_table` is legal (`decode.ml`'s
	// `vec (at catch) s` accepts an empty vector) and is still a handler — one that never
	// matches, so every exception thrown inside it falls through uncaught. `len(catches)==0`
	// cannot tell that case apart from "not a try_table at all" the way an explicit bool can.
	isHandler bool

	// catches is this label's try_table handler clauses, meaningful only when isHandler is
	// true. Empty for a zero-clause try_table, per isHandler's own comment.
	catches []binary.Catch
}

// blockArity resolves a structural instruction's blocktype to its parameter and result counts,
// each split into numeric and reference — #196/#197's widening of the pre-existing
// numeric-only signature, mirroring the split `call.go`'s `invoke` already makes for a callee's
// result arity (`wantNum`/`wantRef` there).
//
// **Reads the blocktype through `binary.BlockType` rather than by unpacking Imm0 here**, so the
// packing rule lives only in the package that writes it.
//
// The type-index case is the one that can fail, and it fails as the layering debt: a blocktype
// naming a type the module does not declare, or naming a struct or array slot, is #9's verdict.
// The all-gates-on lane makes the second reachable, since `Module.Types` keeps GC slots so type
// indices do not shift.
func (in *Instance) blockArity(imm0, imm1 uint64) (params, refParams, results, refResults int, err error) {
	idx, vt, empty := binary.BlockType(imm0, imm1)
	switch {
	case empty:
		return 0, 0, 0, 0, nil
	case vt != binary.NoValType:
		// A single result, no parameters — the `valtype` form cannot express either
		// parameters or a second result. `vt != NoValType` rather than a boolean third
		// return, preserving the pre-0018 predicate exactly: every valtype the decoder can
		// resolve has a non-zero kind (0x6E-0x80), so this is never true for the empty or
		// type-index cases, both of which BlockType returns as the zero ValType.
		//
		// **One result *value*, which is not one *slot* — grave #242.** This arm used to
		// answer `1` numeric directly, and that is right for every valtype except `V128`,
		// which occupies two adjacent `st.num` slots (decision 0024). A `(result v128)`
		// block therefore got arity 1, and `branch` — faithfully implementing the spec's
		// "truncate to height+arity" — discarded the value's high half on the way out,
		// leaving the function one slot short of the two its own signature declares. The
		// type-index arm below was never wrong, because it goes through `countByArray`,
		// which has carried the slot rule since 0024; this arm re-derived the count from
		// "a valtype form yields one result" and so could not see it.
		//
		// So it delegates to the same authority rather than repeating the rule with the
		// V128 case bolted on: `countByArray` is where the slot/value distinction is
		// *defined*, and a second site that agrees with it today is a second site that can
		// disagree with it tomorrow. The array is a one-element local rather than a slice
		// literal so the delegation costs no allocation — this runs on every entry of a block
		// with one result. (It read "every block entry" until ADR 0146, since which an empty
		// blocktype's entry does not call blockArity at all.)
		vts := [1]binary.ValType{vt}
		n, r := countByArray(vts[:])
		return 0, 0, n, r, nil
	default:
		if int(idx) >= len(in.mod.Types) {
			return 0, 0, 0, 0, fmt.Errorf("%w: blocktype names type %d of %d",
				ErrEngineInvariant, idx, len(in.mod.Types))
		}
		ct := &in.mod.Types[idx]
		if ct.Kind != binary.CompFunc {
			return 0, 0, 0, 0, fmt.Errorf("%w: blocktype names type %d, which is a %s",
				ErrEngineInvariant, idx, ct.Kind)
		}
		np, nr := countByArray(ct.Func.Params)
		rp, rr := countByArray(ct.Func.Results)
		return np, nr, rp, rr, nil
	}
}

// countByArray partitions a functype's value-type slice into its numeric and reference **slot**
// counts — the same split `call.go`'s `invoke` inlines for `ft.Results` (`wantNum`/`wantRef`),
// named here because `blockArity` needs it twice (params and results) and `br_table`'s
// block-typed vectors are exactly what makes a block's *parameter* half need the split too, not
// only a callee's result half.
//
// **Slots, not values, since decision 0024.** Every caller of this function
// (`branch`/`returnFrom`'s truncation, `call.go`'s `invoke` arity check, `needNum`'s underflow
// guard) reads `numCount` as an offset into `st.num` — a count of *array positions*, not of
// *logical values*. That identity holds for every numeric `ValType` except `V128`, which occupies
// two adjacent `st.num` slots per decision 0024's `pushV128`/`popV128`. Before this correction, a
// block whose type included a v128 parameter or result would compute the wrong height/arity
// everywhere it crossed a label boundary — the arithmetic error decision 0024's own "Forced
// design question 4" found while drafting, before any 0xfd arm existed to expose it in practice.
func countByArray(ts []binary.ValType) (numCount, refCount int) {
	for _, t := range ts {
		switch {
		case t.IsRef():
			refCount++
		case t == binary.V128:
			numCount += 2
		default:
			numCount++
		}
	}
	return numCount, refCount
}

// matchEnd pairs the structural header at `pc` with its own END, returning that index.
//
// A paren match over the retained delimiters: every structural opcode opens, every `0x0b`
// closes, and `ELSE` closes nothing. Written as a scan rather than as a precomputed table
// because a table is per-body state and this is called once per *executed* block entry —
// see elseOf for the same shape and the measurement note in the file header.
//
// **The not-found case is the layering debt, not a panic.** The decoder cannot produce an
// unterminated body (`endTerminator` is the only accepting exit from a body read), so this
// returns an error rather than running off the end: a hand-built or fuzz-mutated body must
// not index past the slice.
func matchEnd(body []binary.Instr, pc int) (int, error) {
	depth := 0
	for i := pc; i < len(body); i++ {
		ins := body[i]
		if ins.Prefix != 0x00 {
			continue
		}
		switch ins.Op {
		case opBlock, opLoop, opIf, opTryTable:
			depth++
		case opEnd:
			depth--
			if depth == 0 {
				return i, nil
			}
		}
	}
	return 0, fmt.Errorf("%w: structural instruction at %d has no END", ErrEngineInvariant, pc)
}

// elseOf finds the ELSE belonging to the `if` at `pc`, or reports that there is none.
//
// Only an ELSE at **depth 1** relative to the header is this `if`'s: an ELSE nested inside the
// then-arm belongs to an inner `if`, and matching it would execute the inner else-arm as this
// one's. That is the defect this function exists to not have, and it is invisible on a board
// where most `if`s are shallow.
func elseOf(body []binary.Instr, pc, end int) (int, bool) {
	depth := 0
	for i := pc; i < end; i++ {
		ins := body[i]
		if ins.Prefix != 0x00 {
			continue
		}
		switch ins.Op {
		case opBlock, opLoop, opIf, opTryTable:
			depth++
		case opEnd:
			depth--
		case opElse:
			if depth == 1 {
				return i, true
			}
		}
	}
	return 0, false
}

// The structural and branch opcodes, named because a bare 0x02 in a switch arm is a byte and
// these are a family. Spelled here rather than in exec.go's constant blocks because every
// consumer of them is in this file.
const (
	opBlock    = 0x02
	opLoop     = 0x03
	opIf       = 0x04
	opElse     = 0x05
	opEnd      = 0x0b
	opBr       = 0x0c
	opBrIf     = 0x0d
	opBrTable  = 0x0e
	opReturn   = 0x0f
	opThrow    = 0x08
	opThrowRef = 0x0a
	opTryTable = 0x1f

	// The two null-testing branches (`gate:gc`, #172 rung 1). Here rather than in refop.go
	// because they are *branches* — same `Imm0`-is-a-label immediate as `opBr`/`opBrIf`, same
	// `branch()` call, same `depth == len(ctrl)` function-body case — and the family a constant
	// belongs to is the one whose mechanism it shares, not the proposal that introduced it. That
	// is also why the *other* two GC branches are not here despite the shared `br_on_` prefix:
	// `br_on_cast`/`br_on_cast_fail` are `0xfb 0x18`/`0xfb 0x19` with four immediates each
	// (`immByte, immIdx, immHeapType, immHeapType`), so they share a name with these and a
	// mechanism with `ref.cast`.
	//
	// Reading these two as cast-shaped is not hypothetical: `br_on_cast.wast`'s five reachable
	// fails and `br_on_cast_fail.wast`'s five are both blocked on **these** opcodes today, not on
	// their own, because a cast file's modules use `br_on_null` in passing. Rung 1 unblocks them
	// and they re-key onto the cast arm rather than passing — accounted for in the PR's
	// redistribution rather than counted as reward.
	opBrOnNull    = 0xd5
	opBrOnNonNull = 0xd6

	// The two `select` encodings. Not control flow, and here for the reason this block exists at
	// all: they are a family whose members differ only in an immediate the decoder discards, so a
	// bare `0x1b, 0x1c` in exec.go's switch would read as two unrelated bytes. `internal/text` has
	// its own pair under the same names, checked against the generated table and against the
	// decoder there; this package's copy is checked by TestSelectOpcodesAgreeWithTheDecoder.
	opSelect  = 0x1b
	opSelectT = 0x1c
)

// branch performs a branch to the label `depth` levels out, returning the pc to resume at.
//
// **The stack surgery is the spec's, in the spec's order**: keep the label's arity values from
// the top, drop everything the block pushed below them, then resume at the label's
// continuation. `eval.ml`'s Label admits `n` values and discards the rest, which for a `block`
// means its results survive and its scratch does not.
//
// Returns the *label index* it branched to as well, because `br 1` inside a block must unwind
// the control stack too — the caller pops back to that level.
func (in *Instance) branch(st *stack, ctrl []label, depth uint64) (pc, level int, err error) {
	if depth >= uint64(len(ctrl)) {
		// #9's `unknown label`, arriving as the layering debt: a branch past the outermost
		// enclosing block is a module the validator rejects. Reported here rather than as
		// the spec string, for needNum's reason — this package must not answer #9's
		// questions under #9's names.
		//
		// **`len(ctrl)+1` labels are in scope, not `len(ctrl)`**, and the message says so
		// because the extra one is legal: the implicit function-body label has no entry in
		// `ctrl` and is reached at depth `len(ctrl)` exactly, which the callers answer before
		// this function is asked (see opBr). So the first depth that arrives here is
		// `len(ctrl)+1`, and a message quoting `len(ctrl)` names a depth that *works* as the
		// bound — reporting `br 2` as out of range "with 2 labels in scope" when `br 2` is
		// precisely the return. The count is what a reader edits against, so it counts what
		// the engine will accept.
		return 0, 0, fmt.Errorf("%w: branch to label %d with %d labels in scope "+
			"(%d explicit, plus the implicit function body)",
			ErrEngineInvariant, depth, len(ctrl)+1, len(ctrl))
	}
	// **A pointer, not a copy** (#1036). `l := ctrl[i]` copied the whole label (about 80 bytes, a slice header
	// included) onto the goroutine stack on every taken branch and read its fields back. #1036's profile put the
	// hot loop's cost on this load, and on x86 it depended on where the stack landed. Nothing here writes
	// through `l`.
	l := &ctrl[len(ctrl)-1-int(depth)]
	// Keep the top `arity` values, truncate to the label's height, push them back. Done with
	// a copy inside the same slice rather than a temporary: the source range is above the
	// destination whenever anything is dropped, so a forward copy cannot overwrite an unread
	// element.
	//
	// **Both arrays, independently, exactly as `call.go`'s `invoke` checks a callee's result
	// arity per array (#196/#197).** A block whose result type mixes a numeric and a
	// reference value (`br_table.wast`'s `meet-funcref-*`, `(result (ref null func))` blocks
	// nested with `(result (ref null $t))` ones) needs its ref-typed scratch discarded and
	// its ref-typed results kept exactly as its numeric ones are — a single shared arity
	// could not express "keep 1 numeric and 1 reference" any more than a single shared
	// result count could at the callee boundary.
	if l.arity > 0 {
		src := len(st.num) - l.arity
		if src < l.height {
			// Fewer values on the stack than the label promises to yield. #9's arity
			// check again; without it the copy below would read below the block's base.
			return 0, 0, fmt.Errorf("%w: branch to a label of arity %d with %d values above its base",
				ErrEngineInvariant, l.arity, len(st.num)-l.height)
		}
		copy(st.num[l.height:], st.num[src:])
		if st.tracking {
			// **0023's own truncation, carried along by the identical copy+reslice this
			// site already performs on `st.num`** — a sequence number belongs to its slot,
			// so whatever survives the branch keeps the number it arrived with, exactly as
			// its value does. No new algorithm; the existing per-array truncation pattern
			// extended one field.
			copy(st.numSeq[l.height:], st.numSeq[src:])
		}
	}
	st.num = st.num[:l.height+l.arity]
	if st.tracking {
		st.numSeq = st.numSeq[:l.height+l.arity]
	}
	if l.refArity > 0 {
		src := len(st.refs) - l.refArity
		if src < l.refHeight {
			return 0, 0, fmt.Errorf("%w: branch to a label of reference arity %d with %d references above its base",
				ErrEngineInvariant, l.refArity, len(st.refs)-l.refHeight)
		}
		copy(st.refs[l.refHeight:], st.refs[src:])
		copy(st.refSeq[l.refHeight:], st.refSeq[src:])
	}
	st.refs = st.refs[:l.refHeight+l.refArity]
	st.refSeq = st.refSeq[:l.refHeight+l.refArity]
	return l.cont, len(ctrl) - 1 - int(depth), nil
}

// frameBase is the height of both value stacks at the moment a frame was entered — the origin every
// frame-relative piece of stack arithmetic is measured from.
//
// **A struct with named fields rather than two `int` parameters, and the reason is the defect this
// type exists to have fixed.** `returnFrom` already takes a `(results, refResults)` pair; adding a
// `(numBase, refBase)` pair would put four same-typed ints in one signature, where a transposition
// compiles, passes every numeric-only row, and is wrong exactly on the mixed-kind cases that are
// hardest to notice — the shape `popV128`'s named destinations were argued for in `invoke`. Named
// fields make the transposition unspellable.
//
// **`ctrl` joined the two value-stack heights with ADR 0143**: the stack's label top at the frame's
// entry, `st.ctrlTop`, which is where the frame's own labels start in the label array. Captured where
// the other two are and for their reason — the entry height already *is* the base — and put back by
// `enterFrame` after every `runFrame` return.
type frameBase struct {
	num  int
	ref  int
	ctrl int
}

// # A frame's labels: a local view into the stack's label region (ADR 0143)
//
// `runFrame`'s `ctrl` is a local slice, as it always was, and every block entry, branch, END and
// catch works on it exactly as it did on main: a push is a plain `append`. What changed is where its
// array starts: **`ctrl` begins empty at `st.ctrlTop` in the stack's label array, `st.ctrl`**, with
// the array's capacity above it, so a push writes into storage the stack already owns, and a warm call
// allocates nothing. It is the locals region's design (`takeLocals`) with a top instead of a length:
//
//   - **Nothing reads a frame's labels but the frame**, through its own view. So a view only has to be
//     its own: no copy is ever made back into the array, and nothing re-reads the array after a call.
//   - **Before a call that can run guest code on this stack, `st.ctrlTop` is set to the top of the
//     frame's labels.** The callee's view starts there, so the callee writes only above the caller's
//     labels, at positions the caller has not filled yet and overwrites only after the call. **This is
//     the one obligation a call site has**: missing it is a callee writing over its caller's labels.
//     `enterFrame` puts the top back after every `runFrame` return, so a tail callee starts where the
//     dying frame did.
//   - **A view's capacity is the array's, so a push past it moves the view to an array of its own**, by
//     `append`'s own growth, and a frame entered with less than minLabels of room above its top gets a
//     new, larger array (`roomForLabels`, which `enterFrame` asks before the frame runs). Neither copies
//     anything: every live frame keeps the view it has, in whichever array was current when it took
//     it, exactly as a locals window does.
//
// **It was the array itself, read and written through `st` at every label operation, in the first
// build of ADR 0143**, and the measured A/B (janus, task 283) read BigBody p3serve 6.39% slower. On
// amd64 that build's push and branch load `st` from its spill slot and load and store the array's
// header through it, where main's work on `ctrl`'s own spill slots; this form's push, `br_if` and
// dispatch head are main's code instruction for instruction, spill offsets aside. Two forms between
// them kept the view on the array (a capacity test on every push; a copy back and a re-take around
// every call) and read 6–8% and 4–5% slower than main on a local darwin/arm64 replica of that row's
// loop. This one reads 3–4% slower there, unmeasured, and the part of that left after removing every
// call arm's store is the view itself: the first build, with no local view, read main's figure on the
// same replica. ADR 0143's record of the build says what is known and what is not.

// minLabels is the room a frame is guaranteed above its top when it enters: enough for an entry nest of
// blocks without moving its view on most calls. A frame entered with less gets a new label array.
const minLabels = 16

// roomForLabels makes sure the label array has minLabels of room above top, for a frame about to enter
// there. When it has less it is replaced by a larger one, and nothing is copied: the frames below hold
// their own views of the old array.
func (s *stack) roomForLabels(top int) {
	// NEUTER, run (2026-11-29, darwin/arm64): a new array at every entry, and TestAWarmCallAllocatesNoLabelsOrLocals
	// reads 1.00 allocations a call.
	if cap(s.ctrl)-top < minLabels {
		s.ctrl = make([]label, 0, max(2*cap(s.ctrl), top+minLabels))
	}
}

// returnFrom is the stack surgery a return performs: keep the function's results, drop
// everything else *this frame* left behind.
//
// # Frame-relative, which is grave #251
//
// `eval.ml:1069` is `take n vs0 @ vs` — take the results off the dying frame's stack `vs0` and append
// them onto **the parent's** stack `vs`. Both halves are load-bearing and this function used to
// implement only the first: it truncated the shared stack to `results` absolutely, so `@ vs` became
// "discard everything below", which is correct exactly when the caller's stack happened to be empty
// and destroys the caller's pending operands otherwise. `(i32.add (i32.const 100) (call $f))` with an
// explicit `return` in `$f` refused a **valid** module, and with two operands pending the arity check
// reported `left -1 numeric` — a count outside its own domain, which is what convicted the model
// rather than the measurement.
//
// **`branch` never had this defect, and the contrast is the diagnosis.** A label carries `height`,
// captured when it was pushed, so a branch's truncation is frame-relative *by construction*; the
// implicit function-body label is the one label with no entry in `ctrl`, so it had no captured height
// and this function stood in for it with an implicit zero. The repair gives it the height the other
// labels always had.
//
// It is also #135's mirror. That grave was this arm returning **without** truncating, which broke
// `invoke`'s arity check by leaving scratch behind; this one truncates without a base, which breaks
// the same check by taking the caller's operands with it. Both are the same missing concept — a frame
// needs a base — approached from opposite sides, and one base retires the pair.
//
// # Why it truncates at all, which is grave #135
//
// `n` is the frame's arity — a return truncates, exactly as a branch to a label does, because a
// function body *is* an implicit labelled block and the implicit label's arity is the function's
// result count. The arm this replaces returned without
// touching the stack, on the stated ground that "the values below the results belong to no one
// once this function is done". That is true of the *frame*, and it is not true of `Invoke`'s
// arity check, which counts what is left: `(i32.const 1) (return (i32.const 2))` in a
// `(result i32)` function leaves two values, and the check then rejects a valid module as
// unvalidated (grave #135). The defect was stated as the rule in a comment, which is why no
// review of that arm against its claim could find it.
//
// **Two arities, not one, since #196/#197** — mirroring `branch`'s own widening just above and
// `call.go`'s `invoke`, which already makes exactly this split for a callee's result count.
//
// Reported rather than silently clamped when there are too few values: that is #9's arity
// question arriving late, the same reading `branch` gives it. **Both shortfalls are now worded
// against the frame**, which is what keeps a real underflow from being reported as an impossible
// number: a body that popped *beneath* its own base is a third condition, not a small count, and
// it gets its own sentence below rather than being folded into a subtraction whose result would be
// negative.
func returnFrom(st *stack, base frameBase, results, refResults int) error {
	// Below the frame's own base: the callee has consumed values that belong to its caller. That
	// is #9's job to prevent (`popNum` deliberately does not check depth — see its doc comment),
	// and it is unreachable from a validated module; worded separately because a validated-module
	// violation deserves to name what it is rather than surface as `left -1 numeric`, which was
	// exactly this grave's tell.
	if len(st.num) < base.num || len(st.refs) < base.ref {
		return fmt.Errorf("%w: return with the stack below the frame's own base (%d/%d numeric, %d/%d reference)",
			ErrEngineInvariant, len(st.num), base.num, len(st.refs), base.ref)
	}
	if have := len(st.num) - base.num; have < results {
		return fmt.Errorf("%w: return with %d values on this frame's stack, but the function declares %d results",
			ErrEngineInvariant, have, results)
	}
	if have := len(st.refs) - base.ref; have < refResults {
		return fmt.Errorf("%w: return with %d references on this frame's stack, but the function declares %d reference results",
			ErrEngineInvariant, have, refResults)
	}
	copy(st.num[base.num:], st.num[len(st.num)-results:])
	st.num = st.num[:base.num+results]
	if st.tracking {
		copy(st.numSeq[base.num:], st.numSeq[len(st.numSeq)-results:])
		st.numSeq = st.numSeq[:base.num+results]
	}
	copy(st.refs[base.ref:], st.refs[len(st.refs)-refResults:])
	st.refs = st.refs[:base.ref+refResults]
	copy(st.refSeq[base.ref:], st.refSeq[len(st.refSeq)-refResults:])
	st.refSeq = st.refSeq[:base.ref+refResults]
	return nil
}

// caught is catchThrown's report: whether an enclosing handler matched, and if so, whether the
// matched clause's branch is an ordinary label branch or names the implicit function-body
// label (a "return", opBr's own reading of `depth == len(ctrl)` reused here because a catch
// clause's LabelIndex is drawn from the identical space).
type caught struct {
	Matched  bool
	IsReturn bool
	PC       int
	Level    int
}

// raiseOrCatch is the inline catch: an error matched against the frame's own Go-local view, in the frame
// that holds it. `err` is whatever `opThrow`/`opThrowRef` just built, or what a host callee returned to a
// call arm (`catchAtCall`). In every other case (a plain error, a `*Trap`) `errors.As` fails once and the
// caller's own `if !c.Matched { return err }` puts the original error straight back out, so a
// non-exception failure costs exactly one failed type assertion and nothing else changes about how it
// propagates.
//
// **A wasm callee's exception is no longer matched here** ([ADR 0162]'s F2, #1522). It was, by the call
// arm that got it back from `call`, `callIndirect` or `callRef`, against the arm's local `ctrl`; it is now
// matched by the callee's driver against the view the arm saved in its record (`stack.unwind`). This
// said it was *"the one interception point every thrown-producing or thrown-propagating dispatch-loop
// site shares"*, which was true of five sites until then and is true of the two throws and a host
// callee's error since.
//
// [ADR 0162]: ../../docs/decisions/0162-a-wasm-frame-is-a-record-on-its-stack-rather-than-a-go-frame-so-a-call-a-return-and-a-tail-call-are-turns-of-one-frame-loop-and-adr-0026s-option-c-is-taken-on-the-trigger-it-named.md
func (in *Instance) raiseOrCatch(st *stack, ctrl []label, err error) (caught, error) {
	var t *Uncaught
	if !errors.As(err, &t) {
		return caught{}, nil
	}
	return in.catchThrown(st, ctrl, t)
}

// catchAtCall is a call arm's catch, for the error `call`, `callIndirect` or `callRef` returned: it answers in
// `raiseOrCatch`'s shape, so the arm's own lines are the ones it had, and only where the match was made moved.
//
//   - **A wasm callee's error was answered by the callee's driver**, against this frame's record (`stack.unwind`),
//     which left its verdict in `stack.unwound`. This reads the verdict and clears it. On `unwoundResume` the pc
//     and the label depth the arm resumes at are the record's: the driver wrote them, and the record's view is a
//     prefix of the one the arm published, so the arm's `ctrl[:c.Level]` is that view.
//   - **A host callee's error has no driver between it and the arm**, so the verdict is `unwoundNone`, and it is
//     matched here, inline, against the arm's own view, as [ADR 0162] keeps it: the host call is still a Go call,
//     and its error arrives in the arm. A realloc's exception is one of these, wrapped by `callAdapter`, which is
//     why `raiseOrCatch` finds it with `errors.As`.
//
// [ADR 0162]: ../../docs/decisions/0162-a-wasm-frame-is-a-record-on-its-stack-rather-than-a-go-frame-so-a-call-a-return-and-a-tail-call-are-turns-of-one-frame-loop-and-adr-0026s-option-c-is-taken-on-the-trigger-it-named.md
func (in *Instance) catchAtCall(st *stack, ctrl []label, err error) (caught, error) {
	v := st.unwound
	st.unwound = unwoundNone
	switch v {
	case unwoundNone:
		return in.raiseOrCatch(st, ctrl, err)
	case unwoundPast:
		return caught{}, nil
	case unwoundResume:
		r := &st.recs[len(st.recs)-1]
		return caught{Matched: true, PC: r.pc, Level: len(r.ctrl)}, nil
	case unwoundReturn:
		return caught{Matched: true, IsReturn: true}, nil
	}
	return caught{}, fmt.Errorf("%w: a frame's driver left unwind verdict %d for its caller's call arm", ErrEngineInvariant, v)
}

// catchThrown scans ctrl from the top for the nearest handler label matching t's tag, and
// performs the reference's own branch on a match — `Handler`'s reduction rules, `eval.ml:1086-
// 1112`, walked outward one label at a time exactly as `Handler (n, cs, code')`'s fallthrough
// arm re-wraps around a nested step. `caught.Matched` false means no enclosing label in *this*
// ctrl caught it, and the caller re-propagates t unchanged, which is `call`'s ordinary `return
// err` path doing the "escapes this runFrame invocation" half of 0022's design (the Go-call-
// boundary crossing 0022 §2 names as the mechanism's whole point).
//
// **`ctrl` is one frame's labels, and `in` is that frame's instance**, since a catch clause's tag
// index is relative to the module whose body wrote it. Its two callers hand it the labels of the
// frame that holds the error (`raiseOrCatch`), or the labels a wasm callee's caller saved in its
// record, with the record's instance (`stack.unwind`, since ADR 0162's F2).
//
// **This is the genuinely new machinery** (Scott's own shaping order on 2c): nothing before
// this inspects ctrl on an error path, only on a branch's normal-path lookup. Falsification
// depth concentrates here.
func (in *Instance) catchThrown(st *stack, ctrl []label, t *Uncaught) (caught, error) {
	for i := len(ctrl) - 1; i >= 0; i-- {
		l := &ctrl[i]
		if !l.isHandler {
			continue
		}
		// **Clause order is the wire order, and the reference's own reduction is
		// first-match**: `Handler (n, {it = Catch (x1,x2); _} :: cs, ...)` peels the head
		// clause, tests it, and only recurses into `cs` (the rest) on a miss — so the first
		// clause whose kind and tag agree wins, never a "most specific" or "closest tag"
		// rule. A reader trying clauses out of order, or stopping at the first *tag match
		// regardless of kind* rather than the first *clause*, would disagree with the
		// reference on a try_table carrying more than one clause for the same tag (legal —
		// nothing in the grammar forbids it).
		for _, c := range l.catches {
			var isTagMatch bool
			switch c.Kind {
			case binary.CatchTag, binary.CatchTagRef:
				tg, err := in.tagFor(c.TagIndex)
				if err != nil {
					// The layering debt, read as "this clause never matches" rather than
					// surfaced: a malformed tag index inside a catch clause is #9's
					// question, and the exception is real and in flight regardless of
					// whether this particular clause can even be evaluated.
					continue
				}
				isTagMatch = t.exc.tag == tg
			case binary.CatchAny, binary.CatchAnyRef:
				// No tag to compare — these two match unconditionally, which the second
				// switch below (checking isTagMatch only for the Tag/TagRef pair) already
				// treats correctly by never testing it for these two kinds.
			}
			switch c.Kind {
			case binary.CatchTag, binary.CatchTagRef:
				if !isTagMatch {
					continue
				}
			case binary.CatchAny, binary.CatchAnyRef:
				// Matches unconditionally.
			}
			// **Discard everything above this handler's own base before pushing the
			// payload** — `is_jumping e' -> vs, [e']` (eval.ml:1059-1060) drops the ambient
			// `vs` at every `Label` an exception unwinds past, keeping only what the
			// exception itself carries. Without this, a `try_table` body that pushed any
			// scratch before throwing (or even just consumed its own blocktype params) would
			// leave that scratch on the stack under the restored payload — invisible on a
			// throw with no ambient stack and a corruption on any other, which is exactly
			// the shape a body-with-side-effects-then-throw vector would need to catch and
			// this rung's own falsification depth is ordered to test for.
			st.num = st.num[:l.height]
			if st.tracking {
				st.numSeq = st.numSeq[:l.height]
			}
			st.refs = st.refs[:l.refHeight]
			st.refSeq = st.refSeq[:l.refHeight]
			switch c.Kind {
			case binary.CatchTag:
				pushPayload(st, t.exc)
			case binary.CatchTagRef:
				pushPayload(st, t.exc)
				st.pushRef(ref{Exc: t.exc})
			case binary.CatchAnyRef:
				st.pushRef(ref{Exc: t.exc})
			case binary.CatchAny: // no payload pushed
			}
			return in.branchTo(st, ctrl, i, c.LabelIndex)
		}
		// No clause in this handler matched — `Handler (n, [], (vs', Throwing ...))` and the
		// cs-exhausted fallthrough both re-raise past this label, which is exactly "keep
		// scanning outward" in this loop's own shape (i-- continues to the next enclosing
		// label) rather than a distinct branch.
	}
	return caught{}, nil
}

// pushPayload pushes an exception's payload values back onto the stacks in declaration order —
// `vs0 @ vs` (eval.ml:1088,1094): `vs0` is the payload, prepended ahead of whatever the handler
// already had. Both arrays, independently, `call.go`'s own reason repeated at every stack-
// surgery site in this package: the two arrays have independent depths and a payload can mix
// kinds.
func pushPayload(st *stack, exc *excObj) {
	// **Through `pushNum`/`pushRef`, not a direct append** — 0023's sequence tracking is
	// maintained entirely inside those two functions (value.go), and a payload value re-entering
	// the stack needs a sequence number exactly like any other push, or `drop`'s own invariant
	// (every live slot has one, once tracking is on) breaks for the one value most likely to sit
	// directly under a `drop`: an exnref's own payload, restored by a `catch_ref` clause.
	for _, v := range exc.num {
		st.pushNum(v)
	}
	for _, r := range exc.refs {
		st.pushRef(r)
	}
}

// branchTo performs the stack surgery a matched catch clause's branch needs, sharing `branch`'s
// own truncation logic rather than duplicating it: a catch clause's label index is a plain
// branch depth **relative to the scope outside the try_table's own label** — `valid.ml:581-584`
// checks every clause against `c`, the context *before* `{c with labels = ts2 :: c.labels}`
// pushes the try_table's own label, so `ctrl[:handlerIdx]` (excluding the handler label itself)
// is the slice a clause's LabelIndex resolves against, exactly as if the handler label were
// never pushed at all.
func (in *Instance) branchTo(st *stack, ctrl []label, handlerIdx int, labelIdx uint32) (caught, error) {
	outer := ctrl[:handlerIdx]
	if int(labelIdx) == len(outer) {
		// The catch clause's label names the function body itself — legal, same reading
		// opBr's own function-body-is-an-implicit-label case gives `br len(ctrl)`.
		return caught{Matched: true, IsReturn: true}, nil
	}
	pc, level, err := in.branch(st, outer, uint64(labelIdx))
	if err != nil {
		return caught{}, err
	}
	return caught{Matched: true, PC: pc, Level: level}, nil
}
