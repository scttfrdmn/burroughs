//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package compile

import (
	"fmt"
	"strings"
	"testing"
)

// nanOps are the thirteen float instructions whose NaN results the interpreter makes canonical
// (internal/interp's canon32 and canon64), each with operands that make a NaN the hardware would not
// give canonically. On amd64, SSE quiets a signalling operand and keeps its payload, and an invalid
// operation gives the negative default NaN; arm64's default-NaN mode gives the canonical one for both.
var nanOps = []struct {
	op       string
	unary    bool
	a32, b32 uint32 // f32 operands, as bits
	a64, b64 uint64 // f64 operands, as bits
}{
	{op: "add", a32: payload32, b32: one32, a64: payload64, b64: one64},
	{op: "sub", a32: inf32, b32: inf32, a64: inf64, b64: inf64},
	{op: "mul", a32: 0, b32: inf32, a64: 0, b64: inf64},
	{op: "div", a32: 0, b32: 0, a64: 0, b64: 0},
	{op: "min", a32: payload32, b32: one32, a64: payload64, b64: one64},
	{op: "max", a32: one32, b32: payload32, a64: one64, b64: payload64},
	{op: "sqrt", unary: true, a32: negOne32, a64: negOne64},
	{op: "ceil", unary: true, a32: payload32, a64: payload64},
	{op: "floor", unary: true, a32: payload32, a64: payload64},
	{op: "trunc", unary: true, a32: payload32, a64: payload64},
	{op: "nearest", unary: true, a32: payload32, a64: payload64},
}

const (
	payload32 = uint32(0x7fa00000) // a signalling NaN with a payload
	one32     = uint32(0x3f800000)
	negOne32  = uint32(0xbf800000)
	inf32     = uint32(0x7f800000)
	canon32   = uint32(0x7fc00000)
	payload64 = uint64(0x7ff4000000000000)
	one64     = uint64(0x3ff0000000000000)
	negOne64  = uint64(0xbff0000000000000)
	inf64     = uint64(0x7ff0000000000000)
	canon64   = uint64(0x7ff8000000000000)
)

// nanSrc defines, for each of nanOps, its f32 function and then its f64 function, then
// f32.demote_f64 and f64.promote_f32.
func nanSrc() string {
	var b strings.Builder
	b.WriteString("(module\n")
	for _, o := range nanOps {
		for _, ty := range []string{"f32", "f64"} {
			if o.unary {
				fmt.Fprintf(&b, "  (func (param %[1]s) (result %[1]s) local.get 0 %[1]s.%[2]s)\n", ty, o.op)
			} else {
				fmt.Fprintf(&b, "  (func (param %[1]s %[1]s) (result %[1]s) local.get 0 local.get 1 %[1]s.%[2]s)\n", ty, o.op)
			}
		}
	}
	b.WriteString("  (func (param f64) (result f32) local.get 0 f32.demote_f64)\n")
	b.WriteString("  (func (param f32) (result f64) local.get 0 f64.promote_f32))")
	return b.String()
}

// Every NaN an arithmetic float instruction gives in compiled code is the interpreter's canonical NaN,
// on both ISAs: on arm64 by the FPCR's default-NaN mode (TestEveryReturnToGoRestoresTheCallersFPCR),
// on amd64 by the select the frontend puts after each of the thirteen (frontend canonNaN, ADR 0205).
//
// Neuter, run (2026-12-28, linux/amd64 on janus): with isa_amd64.go's canonicaliseNaN false, every row
// fails, the quieting rows with their payload kept and the invalid-operation rows with the sign bit
// set. On arm64 the FPCR test's neuter is this one's.
func TestEveryCompiledNaNIsTheInterpretersCanonicalNaN(t *testing.T) {
	ci, err := compileWat(t, nanSrc()).NewInstance(Binding{}, &testHost{})
	if err != nil {
		t.Fatal(err)
	}
	for i, o := range nanOps {
		args32, args64 := []uint64{uint64(o.a32)}, []uint64{o.a64}
		if !o.unary {
			args32, args64 = append(args32, uint64(o.b32)), append(args64, o.b64)
		}
		if r, tr := run(t, ci, 2*i, args32...); tr != TrapNone || uint32(r[0]) != canon32 {
			t.Errorf("f32.%s%#x = %#x (%v), want %#x", o.op, args32, uint32(r[0]), tr, canon32)
		}
		if r, tr := run(t, ci, 2*i+1, args64...); tr != TrapNone || r[0] != canon64 {
			t.Errorf("f64.%s%#x = %#x (%v), want %#x", o.op, args64, r[0], tr, canon64)
		}
	}
	n := 2 * len(nanOps)
	if r, tr := run(t, ci, n, payload64); tr != TrapNone || uint32(r[0]) != canon32 {
		t.Errorf("f32.demote_f64(%#x) = %#x (%v), want %#x", payload64, uint32(r[0]), tr, canon32)
	}
	if r, tr := run(t, ci, n+1, uint64(payload32)); tr != TrapNone || r[0] != canon64 {
		t.Errorf("f64.promote_f32(%#x) = %#x (%v), want %#x", payload32, r[0], tr, canon64)
	}
}
