//go:build burroughs_compiler

package interp

import (
	"errors"
	"fmt"
	"math"
	"os"
	"unsafe"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/compile"
)

// tierState holds a compiled module's instance under gate:compiler (ADR 0203). A nil ci is a module
// the tier declined, or a tagged build with BURROUGHS_COMPILER=0, and it runs on the interpreter.
type tierState struct {
	ci *compile.Instance
	// imports is each imported function's declared type, by import index, which an import call's
	// values are read and written by.
	imports []*binary.FuncType
}

// tierInit compiles the module whole or leaves it to the interpreter. It runs once, after build, so
// each global already holds the value the interpreter evaluated for it, and the start function's
// writes. From then on a compiled module's private mutable global lives in its module context alone,
// and the interpreter's copy of it is stale and read by nothing: every call into the instance runs on
// its tier, and nothing outside the instance can name a global it does not export (ADR 0204). The
// environment variable is read here, at each instantiation, so one tagged binary can run a module on
// both tiers.
func (in *Instance) tierInit() {
	if os.Getenv("BURROUGHS_COMPILER") == "0" {
		return
	}
	// A component's core instance reaches its canonical ABI through adapters in its import slots. Each
	// is a host function, so a compiled call to one runs it through CallImport's host arm, on the
	// agent's own stack, and every crossing back into the instance is one the tier already makes (ADR
	// 0208). Such an instance compiles like any other.
	//
	// A module is compiled once, and every instance of it after the first shares that compile, so a
	// serve pool's next instance does not pay the pipeline again (ADR 0208, Amendment 1, item 6).
	n := in.mod.ImportedFuncs()
	cm, d := compile.CompileShared(in.mod)
	if d != nil {
		return
	}
	vals := make([]uint64, len(in.globals))
	for i, g := range in.globals {
		vals[i] = g.num.Load()
	}
	tables, err := in.tierTables()
	if err != nil {
		compile.RecordInstanceDecline(err)
		return
	}
	hostImports := make([]bool, n)
	for i := range hostImports {
		c, rerr := in.resolveCall(uint32(i))
		if rerr != nil {
			compile.RecordInstanceDecline(rerr)
			return
		}
		hostImports[i] = c.host != nil
	}
	var shared *compile.MemoryBinding
	if len(in.mems) == 1 && in.mems[0].limits.Shared {
		if shared, err = in.mems[0].tierBinding(); err != nil {
			compile.RecordInstanceDecline(err)
			return
		}
	}
	ci, err := cm.NewInstance(compile.Binding{Globals: vals, Tables: tables, HostImports: hostImports, SharedMemory: shared}, (*tierHost)(in))
	if err != nil {
		compile.RecordInstanceDecline(err)
		return
	}
	imports := make([]*binary.FuncType, 0, n)
	for i := range in.mod.Imports {
		if im := &in.mod.Imports[i]; im.Kind == binary.ExternFunc {
			imports = append(imports, &in.mod.Types[im.Index].Func)
		}
	}
	in.tier.ci, in.tier.imports = ci, imports
}

// tierTables is each table's contents as the tier's shadow takes them (ADR 0204): a slot as the
// function index it names in this instance's index space, or -1 for null. The tier compiles a module
// only when its tables are its own and no instruction writes them (compile's adapt), so the contents
// are what instantiation's element segments and start function left, and they are read once, here. A
// slot naming another instance's function, which no such module can hold, is refused rather than
// shadowed as this instance's.
func (in *Instance) tierTables() ([][]int32, error) {
	if len(in.tables) == 0 {
		return nil, nil
	}
	out := make([][]int32, len(in.tables))
	for t, tab := range in.tables {
		slots := tab.img.Load().slots
		s := make([]int32, len(slots))
		for j, r := range slots {
			switch {
			case r.Null:
				s[j] = -1
			case r.Inst == in && r.Addr <= math.MaxInt32:
				s[j] = int32(r.Addr)
			default:
				return nil, fmt.Errorf("table %d element %d is not one of this instance's functions", t, j)
			}
		}
		out[t] = s
	}
	return out, nil
}

// tierAgent is a spawned thread's own module context on the compiled instance it was spawned on (ADR
// 0207, choice 4), or nil where that instance is not compiled.
type tierAgent struct{ ci *compile.Instance }

// tierAgentFor makes a thread's context from globals, the storage threadGlobals made for it, when the
// instance is compiled. A defined global's value is its fresh initialisation, as the interpreter's copy
// holds it, and an imported one's is the exporter's, which the tier admits only immutable.
func (in *Instance) tierAgentFor(globals []*global) (tierAgent, error) {
	if in.tier.ci == nil {
		return tierAgent{}, nil
	}
	vals := make([]uint64, len(globals))
	for i, g := range globals {
		vals[i] = g.num.Load()
	}
	ci, err := in.tier.ci.Agent(vals)
	if err != nil {
		return tierAgent{}, fmt.Errorf("%w: a spawned thread's compiled context: %w", ErrEngineInvariant, err)
	}
	return tierAgent{ci: ci}, nil
}

// memBinding is a shared memory's binding for the tier (ADR 0207): nil until the first compiled
// instance that reaches the memory makes it, and from then on the one every such instance's module
// context names.
type memBinding struct{ p *compile.MemoryBinding }

// publish stores a grown length in the binding, where one exists. `grow` calls it under `growMu`,
// after the image of n bytes is published, so compiled code that loads the length can index every byte
// of an image already visible to any agent.
func (b *memBinding) publish(n uint64) {
	if b.p != nil {
		b.p[1].Store(n)
	}
}

// tierBinding is m's binding, made on first use under `growMu`: a concurrent grow either runs first,
// and the binding starts at the grown length, or after, and stores the grown length into it. Only a
// memory that never moves has one, since compiled code holds the base as a number for as long as it
// runs. A shared memory always carries the mark (decisions 0056 and 0076), so a refusal here is an
// engine invariant broken, which declines the instance.
func (m *memory) tierBinding() (*compile.MemoryBinding, error) {
	m.growMu.Lock()
	defer m.growMu.Unlock()
	if m.bind.p == nil {
		if !m.noMove {
			return nil, fmt.Errorf("%w: a shared memory lacks the no-move mark its binding needs", ErrEngineInvariant)
		}
		cur := m.view()
		b := new(compile.MemoryBinding)
		b[0].Store(uint64(uintptr(unsafe.Pointer(unsafe.SliceData(cur)))))
		b[1].Store(uint64(len(cur)))
		m.bind.p = b
	}
	return m.bind.p, nil
}

// tierHost is an instance seen as its compiled instance's compile.Host (ADR 0204): the same struct
// under a second name, so the Host's methods are not the Instance's. It is bound once, at tierInit,
// and each method is an exit a compiled call made, with the call's agent, which is the stack the call
// would have run on in the interpreter: its poll, the instance's memory's image, grow and long bulk
// instructions, and its import calls, each on that stack's thread, which is the thread the
// interpreter's own instructions pass. That thread is the instance's own for a call from the
// embedder, and the caller's for a call another instance made.
type tierHost Instance

func (h *tierHost) Poll(agent any) { stackOf(agent).t.poll() }

func (h *tierHost) Memory() []byte { return h.mems[0].view() }

func (h *tierHost) GrowMemory(agent any, delta uint64) int64 {
	return h.mems[0].grow(delta, stackOf(agent).t)
}

// stackOf is a compiled call's agent, which runTier makes the call's stack. Anything else is the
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

// AtomicWait and AtomicNotify run the interpreter's own wait or notify on the operands compiled code
// popped (ADR 0207). They are pushed on the agent's stack, where execFE pops them, and the memarg's
// offset is the instruction's immediate, so the alignment, shared and bounds checks in the reference's
// order, the compare under the queue's lock, the blocked mark a stop waits on and the timeout are all
// the interpreter's. The operands are popped before any check, so a trap leaves nothing on the stack.
func (h *tierHost) AtomicWait(agent any, width int, addr, expected uint64, timeout int64, offset uint64) (uint32, error) {
	st := stackOf(agent)
	op, align := uint32(0x01), uint32(2) // memory.atomic.wait32
	if width == 8 {
		op, align = 0x02, 3 // memory.atomic.wait64
	}
	st.pushNum(addr)
	st.pushNum(expected)
	st.pushNum(uint64(timeout))
	return h.execAtomic(st, op, align, offset)
}

func (h *tierHost) AtomicNotify(agent any, addr uint64, count uint32, offset uint64) (uint32, error) {
	st := stackOf(agent)
	st.pushNum(addr)
	st.pushNum(uint64(count))
	return h.execAtomic(st, 0x00, 2, offset) // memory.atomic.notify
}

// execAtomic runs 0xFE instruction op, of alignment exponent align and memory 0, with offset, on st,
// and pops its i32 result.
func (h *tierHost) execAtomic(st *stack, op, align uint32, offset uint64) (uint32, error) {
	ins := binary.Instr{Prefix: 0xFE, Op: op, Imm0: offset, Imm1: binary.StageMemarg(0, align)}
	if err := (*Instance)(h).execFE(ins, st); err != nil {
		return 0, err
	}
	return uint32(st.popNum()), nil
}

// CallImport is a compiled call to import idx, run as the interpreter's call arm runs it (ADR 0204):
// resolved through the import chain, a host function through runHost, which marks the caller blocked
// (0069), and another instance's function through invoke, which runs it on that instance's tier if it
// is compiled. The arguments are pushed on the agent's stack, where the callee pops them, and the
// results are popped from where it leaves them.
func (h *tierHost) CallImport(agent any, idx int, depth uint64, vals []uint64) error {
	in := (*Instance)(h)
	st := stackOf(agent)
	ft := in.tier.imports[idx]
	c, err := in.resolveCall(uint32(idx))
	if err != nil {
		return err
	}
	for i, p := range ft.Params {
		st.pushNum(slotBits(p, vals[i]))
	}
	// Compiled code counted this call before it left, as the call arm checks the budget before it
	// resolves the callee, so the caller's own depth is one less and the callee's frame is at depth.
	caller := int(depth) - 1
	if c.host != nil {
		err = c.runHost(st, caller)
	} else {
		// The callee runs a nested driver on the agent's stack, over the compiled frames and this
		// function's Go frames. On a continuation's fiber it counts itself there while it runs, as a
		// canon lower's realloc does (ADR 0164 (f)), so a suspend's handler search stops at that
		// continuation rather than capture them, and the suspend is refused as unhandled.
		k := st.cont
		if k != nil {
			k.barriers++
		}
		err = c.inst.invoke(c.fn, c.ft, st, caller, recBarrier)
		if k != nil {
			k.barriers--
		}
	}
	if err != nil {
		return err
	}
	if len(st.num) < len(ft.Results) {
		return fmt.Errorf("%w: import %d returned %d values of %d", ErrEngineInvariant, idx, len(st.num), len(ft.Results))
	}
	for i := len(ft.Results) - 1; i >= 0; i-- {
		vals[i] = st.popNum()
	}
	return nil
}

// IndirectCallTrap is the trap this instance's own call_indirect raises for elem, where compiled code
// found it out of bounds, null or of another type: the element index is pushed on the agent's stack,
// where the instruction pops it, and the interpreter's resolution runs its checks in the reference's
// order and names the trap in its own text (ADR 0204, the tables slice). A resolution that succeeds
// is the two tiers disagreeing about a table the tier shadowed, which is an engine invariant broken.
func (h *tierHost) IndirectCallTrap(agent any, typeIdx, tableIdx uint32, elem uint64) error {
	in := (*Instance)(h)
	st := stackOf(agent)
	st.pushNum(elem)
	_, _, err := in.resolveCallIndirect(binary.Instr{Op: 0x11, Imm0: uint64(typeIdx), Imm1: uint64(tableIdx)}, st)
	if err == nil {
		return fmt.Errorf("%w: compiled code trapped a call_indirect of table %d element %d, which the interpreter resolves",
			ErrEngineInvariant, tableIdx, elem)
	}
	return err
}

// tierCall runs defined function idx on the tier when the module is compiled, and reports false when
// it is not. args are already checked against ft by invokeIndex, and st is the stack the call would
// have run on in the interpreter, whose root frame is at depth 0.
func (in *Instance) tierCall(idx uint32, ft *binary.FuncType, args []Value, st *stack) ([]Value, bool, error) {
	if in.tier.ci == nil {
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
	if err := in.runTier(def, 0, params, bits, st); err != nil {
		return nil, true, err
	}
	out := make([]Value, len(ft.Results))
	for i, t := range ft.Results {
		out[i] = Value{Type: t, Bits: slotBits(t, bits[i])}
	}
	return out, true, nil
}

// tierRun is the one-instance-one-tier rule's crossing from the interpreter (ADR 0204): where the
// interpreter would run t, a wasm function of another instance, inline, it runs t on that instance's
// tier instead when the instance is compiled, and reports false when it is not. t's arguments are on
// st, where the interpreter's call would have popped them, and its results are pushed where the
// interpreter's return would have left them. depth is the depth t's frame would have had.
func (t funcTarget) tierRun(st *stack, depth int) (bool, error) {
	if !t.onTier() {
		return false, nil
	}
	return true, t.inst.tierEnter(t.fn, t.ft, st, depth)
}

// onTier reports whether t is a wasm function of a compiled instance.
func (t funcTarget) onTier() bool { return t.fn != nil && t.inst.tier.ci != nil }

// tailTier is a tail call's crossing into a compiled instance, and done is false where t is not one.
// t runs on its tier at this frame's depth, which a tail call keeps, and this frame then returns t's
// results, as `return_call`'s host arm returns a host function's. An error is the frame loop's to
// raise, and its unwind pops this frame before it looks for a handler, so an exception from under t
// escapes any `try_table` the tail call sat inside, as it does on the interpreter.
func (s *stack) tailTier(t funcTarget, pc int, ctrl []label) (done, again bool, err error) {
	if !t.onTier() {
		return false, false, nil
	}
	s.publishCall(pc, ctrl)
	if _, terr := t.tierRun(s, s.recs[len(s.recs)-1].depth); terr != nil {
		return true, false, terr
	}
	again, err = s.returnCall()
	return true, again, err
}

func (in *Instance) tierEnter(fn *binary.Func, ft *binary.FuncType, st *stack, depth int) error {
	def, err := defIndex(in.mod, fn)
	if err != nil {
		return err
	}
	n := len(ft.Params)
	if len(st.num) < n {
		return fmt.Errorf("%w: a call into a compiled instance takes %d values and has %d", ErrEngineInvariant, n, len(st.num))
	}
	var pa, ra [8]uint64
	params, bits := pa[:0], ra[:0]
	if n > len(pa) {
		params = make([]uint64, 0, n)
	}
	if len(ft.Results) > len(ra) {
		bits = make([]uint64, 0, len(ft.Results))
	}
	params = params[:n]
	for i := n - 1; i >= 0; i-- {
		params[i] = st.popNum()
	}
	bits = bits[:len(ft.Results)]
	if err := in.runTier(def, depth, params, bits, st); err != nil {
		return err
	}
	for i, t := range ft.Results {
		st.pushNum(slotBits(t, bits[i]))
	}
	return nil
}

// runTier runs defined function def on the instance's tier with its frame at depth, on st's thread:
// its stop request is the one every poll reads, and st is the agent every exit is handed. The call
// runs in the thread's own context where the thread was spawned on this instance, and in the
// instance's otherwise (ADR 0207, choice 4). An error the tier reports as its own is an engine
// invariant broken; any other is an import call's, and is returned unchanged.
func (in *Instance) runTier(def, depth int, params, bits []uint64, st *stack) error {
	ci := in.tier.ci
	if st.t.globalsOf == in && st.t.tier.ci != nil {
		ci = st.t.tier.ci
	}
	trap, err := ci.Call(def, uint64(depth), params, bits, &st.t.stopReq, st)
	if err != nil {
		if errors.Is(err, compile.ErrInvariant) {
			return fmt.Errorf("%w: %w", ErrEngineInvariant, err)
		}
		return err
	}
	if t := trapFor(trap); t != nil {
		return t
	}
	return nil
}

// defIndex is fn's index among mod's defined functions. resolveCall names a defined function by its
// element of mod.Funcs, so the index is its offset from the first, checked rather than trusted.
func defIndex(mod *binary.Module, fn *binary.Func) (int, error) {
	if len(mod.Funcs) > 0 {
		off := uintptr(unsafe.Pointer(fn)) - uintptr(unsafe.Pointer(&mod.Funcs[0]))
		if i := int(off / unsafe.Sizeof(binary.Func{})); i >= 0 && i < len(mod.Funcs) && &mod.Funcs[i] == fn {
			return i, nil
		}
	}
	return 0, fmt.Errorf("%w: a compiled instance's callee is not one of its module's functions", ErrEngineInvariant)
}

// slotBits is a value's bits as the interpreter's operand stack holds them: a 32-bit value's slot on
// the tier carries no meaning above its low half.
func slotBits(t binary.ValType, b uint64) uint64 {
	if t == binary.I32 || t == binary.F32 {
		return uint64(uint32(b))
	}
	return b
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
	case compile.TrapUnalignedAtomic:
		return trapUnalignedAtomic
	case compile.TrapNone:
		return nil
	}
	return nil
}
