//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package compile

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/compile/backend"
	"github.com/scttfrdmn/burroughs/internal/compile/ssa"
	"github.com/scttfrdmn/burroughs/internal/compile/wasm"
	"github.com/scttfrdmn/burroughs/internal/compile/wazevoapi"
	"github.com/scttfrdmn/burroughs/internal/text"
	"github.com/scttfrdmn/burroughs/internal/validate"
)

// elideChain is three arithmetic results in a row, sub, add and mul, over the parameters a and b. ssa's
// passNaNCanonElisionOpt elides the canonicalisations of sub and add, which only canonicalised arithmetic reads,
// and keeps mul's for whatever reads the chain.
const elideChain = `(f64.mul (f64.add (f64.sub (local.get 0) (local.get 1)) (f64.const 1)) (f64.const 2))`

// elideRows are the chain read once by each kind of use ADR 0205's Amendment 2 names, with the interpreter's
// answer. It is the canonical NaN, as the shape of the use leaves it. The observing rows come first; the last
// three read the chain only through payload-insensitive uses.
var elideRows = []struct {
	name    string
	result  string // the function's result type
	body    string
	want    uint64
	trap    Trap
	observe bool
}{
	{name: "return", result: "f64", body: elideChain, want: canon64, observe: true},
	{name: "store", result: "f64", body: "(f64.store (i32.const 0) " + elideChain + ") (f64.load (i32.const 0))", want: canon64, observe: true},
	{name: "global", result: "f64", body: "(global.set $g " + elideChain + ") (global.get $g)", want: canon64, observe: true},
	{name: "call argument", result: "f64", body: "(call $id " + elideChain + ")", want: canon64, observe: true},
	{name: "block argument", result: "f64", body: "(if (result f64) (f64.eq (local.get 1) (local.get 1)) (then " + elideChain + ") (else (f64.const 0)))", want: canon64, observe: true},
	{name: "loop-carried local", result: "f64", body: `(local.set 2 (f64.sub (local.get 0) (local.get 1)))
      (local.set 3 (i32.const 2))
      (loop $l
        (local.set 2 (f64.mul (f64.add (local.get 2) (f64.const 1)) (f64.const 2)))
        (br_if $l (local.tee 3 (i32.sub (local.get 3) (i32.const 1)))))
      (local.get 2)`, want: canon64, observe: true},
	{name: "select", result: "f64", body: "(select " + elideChain + " (f64.const 0) (i32.const 1))", want: canon64, observe: true},
	{name: "reinterpretation", result: "i64", body: "(i64.reinterpret_f64 " + elideChain + ")", want: canon64, observe: true},
	{name: "abs", result: "f64", body: "(f64.abs " + elideChain + ")", want: canon64, observe: true},
	{name: "neg", result: "f64", body: "(f64.neg " + elideChain + ")", want: canon64 | 1<<63, observe: true},
	{name: "copysign's magnitude", result: "f64", body: "(f64.copysign " + elideChain + " (f64.const 1))", want: canon64, observe: true},
	{name: "copysign's sign", result: "f64", body: "(f64.copysign (f64.const 1) " + elideChain + ")", want: one64, observe: true},
	{
		name: "demote in the chain", result: "f32",
		body: "(f32.mul (f32.demote_f64 (f64.add (f64.sub (local.get 0) (local.get 1)) (f64.const 1))) (f32.const 2))",
		want: uint64(canon32), observe: true,
	},
	{
		name: "promote in the chain", result: "f64",
		body: "(f64.mul (f64.promote_f32 (f32.add (f32.demote_f64 (f64.sub (local.get 0) (local.get 1))) (f32.const 1))) (f64.const 2))",
		want: canon64, observe: true,
	},
	{name: "compare", result: "i32", body: "(f64.ne " + elideChain + " " + elideChain + ")", want: 1},
	{name: "saturating conversion", result: "i64", body: "(i64.trunc_sat_f64_s " + elideChain + ")", want: 0},
	{name: "trapping conversion", result: "i64", body: "(i64.trunc_f64_s " + elideChain + ")", trap: TrapInvalidConversion},
}

// elideSrc defines elideRows' functions in order, each with parameters a and b and two scratch locals, then
// $id, which returns its argument.
func elideSrc() string {
	var b strings.Builder
	b.WriteString("(module\n  (memory 1)\n  (global $g (mut f64) (f64.const 0))\n")
	for _, r := range elideRows {
		fmt.Fprintf(&b, "  (func (param f64 f64) (result %s) (local f64 i32)\n    %s)\n", r.result, r.body)
	}
	b.WriteString("  (func $id (param f64) (result f64) (local.get 0)))")
	return b.String()
}

// A NaN that reaches each observing use through a chain whose inner canonicalisations ssa's
// passNaNCanonElisionOpt elides has the interpreter's bits there (ADR 0205, Amendment 2). Each row runs on two
// NaNs that amd64 does not give canonically:
//   - a signalling NaN with a payload, which SSE quiets and keeps the payload of;
//   - inf − inf, an invalid operation, which gives SSE's negative default NaN.
//
// On arm64 the default-NaN mode makes every row pass whatever the pass does.
//
// Neuter, to run on linux/amd64: the pass reads every use as payload-insensitive, which elides the chain's last
// canonicalisation too. Every observing row must then fail on at least one of the two NaNs: abs and copysign's
// magnitude on the payload, and copysign's sign on inf − inf. The insensitive rows pass either way.
func TestANaNThroughAnElidedChainHasTheInterpretersBitsAtEveryObservation(t *testing.T) {
	h := &testHost{mem: make([]byte, page), max: 1}
	ci, err := compileWat(t, elideSrc()).NewInstance(Binding{Globals: []uint64{0}}, h)
	if err != nil {
		t.Fatal(err)
	}
	inputs := []struct {
		name string
		a, b uint64
	}{
		{"a signalling NaN with a payload", payload64, one64},
		{"inf − inf", inf64, inf64},
	}
	for i, r := range elideRows {
		for _, in := range inputs {
			got, tr := run(t, ci, i, in.a, in.b)
			if r.trap != TrapNone {
				if tr != r.trap {
					t.Errorf("%s, from %s: trap %v, want %v", r.name, in.name, tr, r.trap)
				}
				continue
			}
			v := got[0]
			if r.result == "f32" || r.result == "i32" {
				v = uint64(uint32(v))
			}
			if tr != TrapNone || v != r.want {
				t.Errorf("%s, from %s: %#x (%v), want %#x", r.name, in.name, v, tr, r.want)
			}
		}
	}
}

// canonicalisations counts the NaN canonicalisations left in local function fn of src after the SSA passes,
// with canonicalisation on whatever this ISA's backend says, as amd64 has it: each select(fcmp ne r r, k, r).
func canonicalisations(t *testing.T, src string, fn int) int {
	t.Helper()
	img, err := text.EncodeModule([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	bm, err := binary.DecodeModule(img)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := validate.Module(bm); err != nil {
		t.Fatal(err)
	}
	m, d := adapt(bm)
	if d != nil {
		t.Fatalf("declined: %v", d)
	}
	b := ssa.NewBuilder()
	be := backend.NewCompiler(context.Background(), newMachine(), b)
	offsets := wazevoapi.NewModuleContextOffsetData(m, false)
	fe := newFrontend(m, b, &offsets)
	fe.CanonicaliseNaN()
	code := &m.CodeSection[fn]
	typ := m.FunctionSection[fn]
	fe.Init(wasm.Index(fn), typ, &m.TypeSection[typ], code.LocalTypes, code.Body, false, code.BodyOffsetInCodeSection)
	be.Init()
	fe.LowerToSSA()
	b.RunPasses()
	n := 0
	for blk := b.BlockIteratorBegin(); blk != nil; blk = b.BlockIteratorNext() {
		for cur := blk.Root(); cur != nil; cur = cur.Next() {
			if cur.Opcode() != ssa.OpcodeSelect {
				continue
			}
			c, _, r := cur.SelectData()
			cmp := b.InstructionOfValue(c)
			if cmp == nil || cmp.Opcode() != ssa.OpcodeFcmp {
				continue
			}
			if x, y, cond := cmp.FcmpData(); cond == ssa.FloatCmpCondNotEqual && x == r && y == r {
				n++
			}
		}
	}
	return n
}

// yieldSrc's functions are a chain of four arithmetic results that a return reads, a chain of two that only a
// compare reads, and a loop that carries a chain's result in a local.
const yieldSrc = `(module
  (func (param f64) (result f64)
    (f64.sub (f64.mul (f64.add (f64.div (local.get 0) (f64.const 3)) (f64.const 1)) (f64.const 2)) (f64.const 0.5)))
  (func (param f64) (result i32)
    (f64.lt (f64.mul (f64.add (local.get 0) (f64.const 1)) (f64.const 2)) (f64.const 0)))
  (func (param f64 i32) (result f64)
    (loop $l
      (local.set 0 (f64.mul (f64.add (local.get 0) (f64.const 1)) (f64.const 2)))
      (br_if $l (local.tee 1 (i32.sub (local.get 1) (i32.const 1)))))
    (local.get 0)))`

// ssa's passNaNCanonElisionOpt leaves the canonicalisations ADR 0205's Amendment 2 says it does, read from the
// SSA on both ISAs with canonicalisation forced on:
//   - a return keeps its chain's last, and none of the three before it;
//   - a compare keeps none;
//   - a loop-carried local keeps the canonicalisation of the value the back edge passes, once per iteration,
//     which is the local rule's cost.
//
// Neuter, run: with the pass not run, every row keeps every canonicalisation, which is 4, 2 and 2.
func TestTheNaNElisionKeepsOnlyTheCanonicalisationsAnObservationReads(t *testing.T) {
	for _, c := range []struct {
		name string
		fn   int
		want int
	}{
		{"a chain a return reads", 0, 1},
		{"a chain only a compare reads", 1, 0},
		{"a chain a loop carries", 2, 1},
	} {
		if got := canonicalisations(t, yieldSrc, c.fn); got != c.want {
			t.Errorf("%s: %d canonicalisations kept, want %d", c.name, got, c.want)
		}
	}
}
