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
	ci, err := cm.NewInstance(vals, (*tierHost)(in))
	if err != nil {
		compile.RecordInstanceDecline(err)
		return
	}
	in.tier.ci = ci
}

// tierHost is an instance seen as its compiled instance's compile.Host (ADR 0204): the same struct
// under a second name, so the Host's methods are not the Instance's. It is bound once, at tierInit,
// and each method is an exit a compiled call made, with the call's agent, which is the stack the call
// would have run on in the interpreter: the instance's poll, and its memory's image, grow and long
// bulk instructions, each on that stack's thread, which is the thread the interpreter's own
// instructions pass.
type tierHost Instance

func (h *tierHost) Poll(any) { h.host.poll() }

func (h *tierHost) Memory() []byte { return h.mems[0].view() }

func (h *tierHost) GrowMemory(agent any, delta uint64) int64 {
	return h.mems[0].grow(delta, stackOf(agent).t)
}

// stackOf is a compiled call's agent, which tierCall makes the call's stack. Anything else is the
// engine's own wiring broken, and it is reported as that rather than read as a stack.
func stackOf(agent any) *stack {
	st, ok := agent.(*stack)
	if !ok {
		panic(fmt.Sprintf("interp: a compiled call's agent is %T, not its stack", agent))
	}
	return st
}

// MemoryCopy and MemoryFill run the interpreter's own instructions, so a long bulk instruction on
// the tier polls between the interpreter's chunks and writes the interpreter's atomic edges (ADR 0204,
// Amendment 1). Their operands are pushed on the agent's stack, which the instruction pops; the zero
// Instr names memory 0 on both sides.
func (h *tierHost) MemoryCopy(agent any, dst, src, n uint64) error {
	st := stackOf(agent)
	st.pushNum(dst)
	st.pushNum(src)
	st.pushNum(n)
	return (*Instance)(h).execMemoryCopy(binary.Instr{}, st)
}

func (h *tierHost) MemoryFill(agent any, dst uint64, val byte, n uint64) error {
	st := stackOf(agent)
	st.pushNum(dst)
	st.pushNum(uint64(val))
	st.pushNum(n)
	return (*Instance)(h).execMemoryFill(binary.Instr{}, st)
}

// tierCall runs defined function idx on the tier when the module is compiled, and reports false when
// it is not. args are already checked against ft by invokeIndex, and st is the stack the call would
// have run on in the interpreter.
func (in *Instance) tierCall(idx uint32, ft *binary.FuncType, args []Value, st *stack) ([]Value, bool, error) {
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
	trap, err := ci.Call(def, params, bits, &in.host.stopReq, st)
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
	case compile.TrapMemoryOutOfBounds:
		return trapOOB
	case compile.TrapNone:
		return nil
	}
	return nil
}
