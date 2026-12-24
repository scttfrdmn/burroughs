//go:build burroughs_compiler

package interp

import (
	"fmt"
	"os"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/compile"
)

// tierState holds a compiled module's instance under gate:compiler (ADR 0203). A nil ci is a module
// the tier declined, or a tagged build with BURROUGHS_COMPILER=0, and it runs on the interpreter.
type tierState struct {
	ci *compile.Instance
}

// tierInit compiles the module whole or leaves it to the interpreter. It runs once, after build, so
// each global already holds the value the interpreter evaluated for it. The environment variable is
// read here, at each instantiation, so one tagged binary can run a module on both tiers.
func (in *Instance) tierInit() {
	if os.Getenv("BURROUGHS_COMPILER") == "0" {
		return
	}
	cm, d := compile.Compile(in.mod)
	if d != nil {
		return
	}
	vals := make([]uint64, len(in.globals))
	for i, g := range in.globals {
		vals[i] = g.num.Load()
	}
	ci, err := cm.NewInstance(vals)
	if err != nil {
		compile.RecordInstanceDecline(err)
		return
	}
	in.tier.ci = ci
}

// tierCall runs defined function idx on the tier when the module is compiled, and reports false when
// it is not. args are already checked against ft by invokeIndex.
func (in *Instance) tierCall(idx uint32, ft *binary.FuncType, args []Value) ([]Value, bool, error) {
	ci := in.tier.ci
	if ci == nil {
		return nil, false, nil
	}
	def := int(idx) - in.mod.ImportedFuncs()
	// The bits travel in arrays on this frame when they fit, so a call with few values allocates only
	// its results; Call copies both and keeps neither.
	var pa, ra [8]uint64
	params, bits := pa[:0], ra[:0]
	if len(args) > len(pa) {
		params = make([]uint64, 0, len(args))
	}
	if len(ft.Results) > len(ra) {
		bits = make([]uint64, 0, len(ft.Results))
	}
	for i := range args {
		params = append(params, args[i].Bits)
	}
	bits = bits[:len(ft.Results)]
	trap, err := ci.Call(def, params, bits, &in.host.stopReq, in.host.poll)
	if err != nil {
		return nil, true, fmt.Errorf("%w: %w", ErrEngineInvariant, err)
	}
	if t := trapFor(trap); t != nil {
		return nil, true, t
	}
	out := make([]Value, len(ft.Results))
	for i, t := range ft.Results {
		b := bits[i]
		if t == binary.I32 || t == binary.F32 {
			b = uint64(uint32(b)) // a 32-bit result's slot carries no meaning above its low half
		}
		out[i] = Value{Type: t, Bits: b}
	}
	return out, true, nil
}

// trapFor is the interpreter's own *Trap for each kind the tier reports, so a trap reads the same on
// both tiers.
func trapFor(t compile.Trap) *Trap {
	switch t {
	case compile.TrapUnreachable:
		return trapUnreachable
	case compile.TrapIntegerDivideByZero:
		return trapDivByZero
	case compile.TrapIntegerOverflow:
		return trapIntOverflow
	case compile.TrapInvalidConversion:
		return trapBadConvert
	case compile.TrapCallStackExhausted:
		return trapExhaustion
	case compile.TrapNone:
		return nil
	}
	return nil
}
