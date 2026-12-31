//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package compile

import (
	"encoding/binary"
	"fmt"
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/scttfrdmn/burroughs/internal/compile/frontend"
	"github.com/scttfrdmn/burroughs/internal/compile/wasm"
	"github.com/scttfrdmn/burroughs/internal/compile/wazevoapi"
)

// executionContext is the block compiled code reads and writes through its first argument. Its layout
// is wazevo's (wazevoapi's ExecutionContextOffset constants) up to callerModuleContextPtr's last
// sibling, then six fields of Burroughs's own. Every field is a number, never a Go pointer:
// compiled code writes them with no write barrier, so the collector must have nothing to find here.
// What they point at is kept alive by the call that owns the context.
type executionContext struct {
	exitCode                                wazevoapi.ExitCode
	callerModuleContextPtr                  uintptr
	originalFramePointer                    uintptr
	originalStackPointer                    uintptr
	goReturnAddress                         uintptr
	stackBottomPtr                          uintptr
	goCallReturnAddress                     uintptr
	stackPointerBeforeGoCall                uintptr
	stackGrowRequiredSize                   uintptr
	memoryGrowTrampolineAddress             uintptr
	stackGrowCallTrampolineAddress          uintptr
	checkModuleExitCodeTrampolineAddress    uintptr
	savedRegisters                          [64][2]uint64
	goFunctionCallCalleeModuleContextOpaque uintptr
	tableGrowTrampolineAddress              uintptr
	refFuncTrampolineAddress                uintptr
	memmoveAddress                          uintptr
	framePointerBeforeGoCall                uintptr
	memoryWait32TrampolineAddress           uintptr
	memoryWait64TrampolineAddress           uintptr
	memoryNotifyTrampolineAddress           uintptr
	throwAllocTrampolineAddress             uintptr
	throwTrampolineAddress                  uintptr
	tryTableEnterTrampolineAddress          uintptr
	tryTableLeaveTrampolineAddress          uintptr
	exceptionPtr                            uintptr
	exceptionParamsPtr                      uintptr
	caughtExceptionClauseIdx                int64
	pollCountdown                           int64
	stopRequestPtr                          uintptr
	callDepth                               uint64
	bulkMemoryTrampolineAddress             uintptr
	indirectOperand                         uint64
	// savedFPCR is the FPCR an entry found, which it restores on the return to Go (entry_arm64.s).
	// Only the assembly reads it; compiled code never does.
	savedFPCR uint64
}

// pollYield is how the poll's slow path gives way when its countdown has run out (#1965). It is a
// function of its own, never inlined, because its prologue is what honours a preemption request that is
// already pending.
//
// Go cannot preempt compiled code, so a collection's request waits for this goroutine to reach Go code
// that checks it. A request sets the goroutine's stack guard, and a call to a function with a stack
// check then enters the runtime's newstack. There a stack scan's request parks the goroutine where the
// scan finds it, and a stop-the-world's request yields. Called directly, runtime.Gosched is inlined
// into Call's loop, and nothing between it and the re-entry into compiled code checks the guard: the
// entry is assembly with no stack check. So a stack scan had to sample the goroutine inside the
// microseconds Gosched left it runnable, and under CPU contention it missed for up to seconds.
//
//go:noinline
func pollYield() { runtime.Gosched() }

// PollInterval is how many Wasm instructions compiled code runs between returns to Go when no stop is
// requested, as its polls weigh them (insertPoll, frontend/burroughs.go). It is a bound on a stop-the-
// world's wait for a goroutine in compiled code, whatever the shape of the loop it is in.
//
// It counted polls until #1963, at 1<<20, which the first slice's poll-cost measurement chose (ADR 0203,
// Amendment 1, item 4). It is that interval times the 9 instructions of the loop that measurement read
// its latency on, rounded down to a power of two, so a loop of that shape returns to Go about as often
// as it did (ADR 0206, Amendment 2).
const PollInterval = 1 << 23

// initialStack is the first size of a call's Go-allocated stack, in bytes; it grows on demand.
const initialStack = 10240

// stackCeiling bounds a call's stack in bytes. The frame count is what exhausts first in every
// module whose frames are small; this bound is what stops one whose frames are not.
const stackCeiling = 64 << 20

// Instance is a compiled module's per-instance state: its module context, which holds the globals'
// values and the memory's base and length where compiled code reads them, and the Host its exits run.
type Instance struct {
	cm        *Module
	moduleCtx []uint64
	host      Host
	calls     sync.Pool
	// shadow is the tables' shadow, which the module context names by address (bindTables): every
	// function's instance record, each table's elements, and each table's header. It is pointer-free,
	// so compiled code reads it with no barrier, and ci keeps it alive.
	shadow struct {
		funcs, headers []uint64
		elems          [][]uint64
	}
	// binding is the shared memory's binding, which the module context names by address (ADR 0207),
	// held here so it lives as long as compiled code can read it. nil for an unshared memory or none.
	binding *MemoryBinding
	// tables and hostImports are the binding's, kept so that Agent can build another context's shadow
	// from them. The tier admits no instruction that writes a table, so they stay what tierInit read.
	tables      [][]int32
	hostImports []bool
}

// NewInstance makes cm's instance from b, the interpreter's state for it, with host the interpreter's
// instance it belongs to.
func (cm *Module) NewInstance(b Binding, host Host) (*Instance, error) {
	if len(b.Globals) != cm.globals {
		return nil, fmt.Errorf("compile: %d global values for %d globals", len(b.Globals), cm.globals)
	}
	ci := &Instance{cm: cm, moduleCtx: make([]uint64, (cm.offsets.TotalSize+7)/8), host: host}
	for i, v := range b.Globals {
		ci.moduleCtx[(int(cm.offsets.GlobalInstanceOffset(uint32(i))))/8] = v
	}
	// Each import's slot names its trampoline as the code to call, and this instance's own module
	// context as the callee's: the trampoline exits with the import's index, and Go runs the callee
	// (ADR 0204). Both are numbers; the code is outside the collector's heap, and ci holds its context.
	self := uint64(uintptr(unsafe.Pointer(&ci.moduleCtx[0])))
	for i, p := range cm.importPtr {
		exe, ctx, _ := cm.offsets.ImportedFunctionOffset(uint32(i))
		ci.moduleCtx[exe/8] = uint64(uintptr(unsafe.Pointer(p)))
		ci.moduleCtx[ctx/8] = self
	}
	if err := ci.bindTables(b.Tables, b.HostImports, self); err != nil {
		return nil, err
	}
	// A shared memory is an imported one to compiled code (adapt): its slot names the memory's one
	// binding, whose base and length the memory keeps, so nothing rebinds it at any entry or exit.
	// The slot beside it, the owner's module context in wazevo's layout, is read by nothing here.
	switch {
	case cm.sharedMemory && b.SharedMemory == nil:
		return nil, fmt.Errorf("compile: a module with a shared memory was given no binding for it")
	case !cm.sharedMemory && b.SharedMemory != nil:
		return nil, fmt.Errorf("compile: a module with no shared memory was given a binding")
	case cm.sharedMemory:
		ci.binding = b.SharedMemory
		ci.moduleCtx[cm.offsets.ImportedMemoryBegin/8] = uint64(uintptr(unsafe.Pointer(b.SharedMemory)))
	}
	ci.tables, ci.hostImports = b.Tables, b.HostImports
	ci.calls.New = func() any { return newCall() }
	return ci, nil
}

// Module is the compiled module ci is an instance of.
func (ci *Instance) Module() *Module { return ci.cm }

// Agent is the context of one agent spawned on ci (ADR 0207, choice 4), whose globals are globals,
// the values the interpreter's threadGlobals gave the agent. It is a compiled instance of ci's module
// with ci's code, host, tables and memory binding, and a module context of its own. That context holds
// the agent's globals, and its import slots and its table shadow's function records name it, so a
// call that enters it stays in it until the call leaves the instance. No codegen changes: compiled
// code reads its globals from whichever context it was entered with.
func (ci *Instance) Agent(globals []uint64) (*Instance, error) {
	return ci.cm.NewInstance(Binding{
		Globals: globals, Tables: ci.tables, HostImports: ci.hostImports, SharedMemory: ci.binding,
	}, ci.host)
}

// bindTables builds the tables' shadow ADR 0204 names and writes its addresses into the module
// context, where a call_indirect reads them in wazevo's layout: the type IDs' first element, and for
// each table a header of its elements' base and its length, whose elements are the addresses of
// function instance records, or zero for null. A record holds the code to call, the callee's module
// context, which is this instance's for every function the tier compiles, its type's ID and, past
// it, the depth a call_indirect to it may not start from: the interpreter's bound for a wasm callee,
// and one out of reach for a host one, which the interpreter's call_indirect does not bound.
func (ci *Instance) bindTables(tables [][]int32, hostImports []bool, self uint64) error {
	cm := ci.cm
	if len(tables) != cm.tables {
		return fmt.Errorf("compile: %d tables' contents for %d tables", len(tables), cm.tables)
	}
	if cm.tables == 0 {
		return nil
	}
	nImp := len(cm.importPtr)
	if len(hostImports) != nImp {
		return fmt.Errorf("compile: %d host import flags for %d imports", len(hostImports), nImp)
	}
	nf := nImp + len(cm.funcOffsets)
	funcs := make([]uint64, 3*nf)
	for i := range nf {
		var exe uintptr
		var typ wasm.Index
		bound := uint64(frontend.CallBudget)
		if i < nImp {
			exe, typ = uintptr(unsafe.Pointer(cm.importPtr[i])), cm.imports[i]
			if hostImports[i] {
				bound = math.MaxUint32
			}
		} else {
			exe, typ = uintptr(unsafe.Pointer(cm.funcPtr(i-nImp))), cm.funcTypes[i-nImp]
		}
		funcs[3*i], funcs[3*i+1], funcs[3*i+2] = uint64(exe), self, uint64(cm.typeIDs[typ])|bound<<32
	}
	headers := make([]uint64, 2*cm.tables)
	elems := make([][]uint64, cm.tables)
	for t, slots := range tables {
		if uint64(len(slots)) > 1<<32-1 {
			return fmt.Errorf("compile: table %d has %d elements", t, len(slots))
		}
		e := make([]uint64, len(slots))
		for j, f := range slots {
			switch {
			case f == -1:
			case f >= 0 && int(f) < nf:
				e[j] = uint64(uintptr(unsafe.Pointer(&funcs[3*f])))
			default:
				return fmt.Errorf("compile: table %d element %d names function %d of %d", t, j, f, nf)
			}
		}
		elems[t] = e
		if len(e) > 0 {
			headers[2*t] = uint64(uintptr(unsafe.Pointer(&e[0])))
		}
		headers[2*t+1] = uint64(len(e))
		ci.moduleCtx[cm.offsets.TableOffset(t)/8] = uint64(uintptr(unsafe.Pointer(&headers[2*t])))
	}
	if len(cm.typeIDs) > 0 {
		ci.moduleCtx[cm.offsets.TypeIDs1stElement/8] = uint64(uintptr(unsafe.Pointer(&cm.typeIDs[0])))
	}
	ci.shadow.funcs, ci.shadow.headers, ci.shadow.elems = funcs, headers, elems
	return nil
}

// call is one invocation's machine state: its execution context and its Go-allocated stack. A call
// to an import that re-enters the same instance takes another call from the pool, so nothing here is
// shared between a call and the calls nested in it.
type call struct {
	execCtx executionContext
	stack   []byte
	top     uintptr
	buf     []uint64
	vals    []uint64 // an import call's arguments and results, reused across its exits
}

func newCall() *call {
	c := &call{}
	c.setStack(make([]byte, initialStack))
	return c
}

func (c *call) setStack(s []byte) {
	c.stack = s
	addr := uintptr(unsafe.Pointer(&s[len(s)-1]))
	c.top = addr &^ 15
	c.execCtx.stackBottomPtr = uintptr(unsafe.Pointer(&s[0]))
}

// Call runs local function fn with params, each a value's bits, and writes its results' bits to
// results, or reports the trap it reached. depth is the call depth fn's frame is at, which the
// interpreter's call path supplies when it enters the tier, so a recursion that crosses tiers is
// bounded where the interpreter bounds it (ADR 0204). stop is the calling thread's stop request, read
// inline by every poll, and agent is the interpreter's state for this call, which every exit hands to
// the instance's Host. No slice is retained, so a caller's may live on its own stack.
//
// An error wrapping ErrInvariant is the tier's own. Any other is the error an import call returned,
// unchanged, and the compiled frames under it are abandoned: their stack is the call's, which the
// next call through the pool starts over.
func (ci *Instance) Call(fn int, depth uint64, params, results []uint64, stop *atomic.Bool, agent any) (Trap, error) {
	cm, host := ci.cm, ci.host
	if fn < 0 || fn >= len(cm.funcOffsets) {
		return TrapNone, fmt.Errorf("%w: function %d of %d", ErrInvariant, fn, len(cm.funcOffsets))
	}
	typ := &cm.types[cm.funcTypes[fn]]
	if len(params) != len(typ.Params) || len(results) != len(typ.Results) {
		return TrapNone, fmt.Errorf("%w: function %d takes %d values and returns %d, got %d and room for %d",
			ErrInvariant, fn, len(typ.Params), len(typ.Results), len(params), len(results))
	}

	c, ok := ci.calls.Get().(*call)
	if !ok {
		return TrapNone, fmt.Errorf("%w: the call pool held something other than a call", ErrInvariant)
	}
	defer ci.calls.Put(c)
	// The buffer compiled code reads its parameters from and writes its results to is the call's, on
	// the heap, and not the caller's: the preamble holds its address across every exit to Go, and a
	// poll that parks or yields can move a goroutine's stack. Reused across calls, so a call in the
	// steady state allocates nothing.
	if n := max(typ.ParamNumInUint64, typ.ResultNumInUint64, 1); len(c.buf) < n {
		c.buf = make([]uint64, n)
	}
	buf := c.buf
	copy(buf, params)
	ec := &c.execCtx
	ec.exitCode = wazevoapi.ExitCodeOK
	ec.callDepth = depth
	ec.pollCountdown = PollInterval
	ec.stopRequestPtr = uintptr(unsafe.Pointer(stop))
	ec.stackGrowCallTrampolineAddress = uintptr(unsafe.Pointer(cm.shared.stackGrow))
	ec.checkModuleExitCodeTrampolineAddress = uintptr(unsafe.Pointer(cm.shared.poll))
	ec.memoryGrowTrampolineAddress = uintptr(unsafe.Pointer(cm.shared.memoryGrow))
	ec.bulkMemoryTrampolineAddress = uintptr(unsafe.Pointer(cm.shared.bulkMemory))
	ec.memoryWait32TrampolineAddress = uintptr(unsafe.Pointer(cm.shared.memoryWait32))
	ec.memoryWait64TrampolineAddress = uintptr(unsafe.Pointer(cm.shared.memoryWait64))
	ec.memoryNotifyTrampolineAddress = uintptr(unsafe.Pointer(cm.shared.memoryNotify))
	ec.memmoveAddress = memmoveAddress
	ecPtr := uintptr(unsafe.Pointer(ec))
	modCtx := (*byte)(unsafe.Pointer(&ci.moduleCtx[0]))
	// The tier works on the interpreter's own image (ADR 0204): its base and length are written into
	// the module context here, at entry, and again after every exit that can change them. img is held
	// for the whole call, because the module context holds the image's address only as a number.
	var img []byte
	if cm.memory {
		img = host.Memory()
		ci.bindMemory(img)
	}

	entrypoint(cm.preamblePtr[cm.funcTypes[fn]], cm.funcPtr(fn), ecPtr, modCtx, &buf[0], c.top)
	for {
		countExit(ec.exitCode) // counts only in the burroughs_exitcount build (ADR 0209)
		switch ec.exitCode & wazevoapi.ExitCodeMask {
		case wazevoapi.ExitCodeOK:
			runtime.KeepAlive(ci)
			runtime.KeepAlive(stop)
			runtime.KeepAlive(img)
			copy(results, buf[:typ.ResultNumInUint64])
			return TrapNone, nil
		case wazevoapi.ExitCodeGrowMemory:
			// memory.grow runs the interpreter's own grow, so 0076's reservation and 0073's refusal to
			// relocate hold unchanged. Compiled code reloads the base and length after the call, which
			// is why they are written before it re-enters. A shared memory's grow has already written
			// its binding (ADR 0207).
			s := c.goCallArgs()
			old := host.GrowMemory(agent, uint64(uint32(binary.LittleEndian.Uint64(c.stack[s:]))))
			binary.LittleEndian.PutUint64(c.stack[s:], uint64(uint32(old))) // -1 is the i32 0xffffffff
			if cm.memory {
				img = host.Memory()
				ci.bindMemory(img)
			}
			ec.exitCode = wazevoapi.ExitCodeOK
			afterGoFunctionCallEntrypoint(codePtr(&ec.goCallReturnAddress), ecPtr,
				ec.stackPointerBeforeGoCall, ec.framePointerBeforeGoCall)
		case wazevoapi.ExitCodeBulkMemory:
			// A memory.copy or memory.fill longer than one chunk runs as the interpreter's own, which
			// polls between chunks (§3 SP-1, ADR 0104), so a stop lands inside it where it lands on the
			// interpreter (ADR 0204, Amendment 1). Compiled code checked the bounds before it left.
			s := c.goCallArgs()
			arg := func(i int) uint64 { return binary.LittleEndian.Uint64(c.stack[s+8*i:]) }
			var err error
			// The kind is an i32 argument, and its slot's upper half carries no meaning.
			if kind := uint32(arg(0)); kind == frontend.BulkMemoryFill {
				err = host.MemoryFill(agent, arg(1), byte(arg(2)), arg(3))
			} else {
				err = host.MemoryCopy(agent, arg(1), arg(2), arg(3))
			}
			if err != nil {
				ec.exitCode = wazevoapi.ExitCodeOK
				return TrapNone, fmt.Errorf("%w: a bulk memory instruction checked in bounds failed: %w", ErrInvariant, err)
			}
			ec.exitCode = wazevoapi.ExitCodeOK
			afterGoFunctionCallEntrypoint(codePtr(&ec.goCallReturnAddress), ecPtr,
				ec.stackPointerBeforeGoCall, ec.framePointerBeforeGoCall)
		case wazevoapi.ExitCodeMemoryWait32, wazevoapi.ExitCodeMemoryWait64, wazevoapi.ExitCodeMemoryNotify:
			// A wait or a notify runs as the interpreter's own instruction on the operands compiled code
			// popped, with no check before it (ADR 0207), so its traps, their order, its futex and the
			// blocked mark a stop waits on are the interpreter's. An error is the instruction's trap. Each
			// address and 32-bit operand is an i32 argument, whose slot's upper half carries no meaning.
			s := c.goCallArgs()
			arg := func(i int) uint64 { return binary.LittleEndian.Uint64(c.stack[s+8*i:]) }
			var (
				res uint32
				err error
			)
			switch ec.exitCode & wazevoapi.ExitCodeMask {
			case wazevoapi.ExitCodeMemoryNotify:
				res, err = host.AtomicNotify(agent, uint64(uint32(arg(0))), uint32(arg(1)), arg(2))
			case wazevoapi.ExitCodeMemoryWait32:
				res, err = host.AtomicWait(agent, 4, uint64(uint32(arg(0))), uint64(uint32(arg(1))), int64(arg(2)), arg(3))
			default:
				res, err = host.AtomicWait(agent, 8, uint64(uint32(arg(0))), arg(1), int64(arg(2)), arg(3))
			}
			ec.exitCode = wazevoapi.ExitCodeOK
			if err != nil {
				return TrapNone, err
			}
			binary.LittleEndian.PutUint64(c.stack[s:], uint64(res))
			afterGoFunctionCallEntrypoint(codePtr(&ec.goCallReturnAddress), ecPtr,
				ec.stackPointerBeforeGoCall, ec.framePointerBeforeGoCall)
		case wazevoapi.ExitCodeCallGoModuleFunction:
			// A call to an import runs the interpreter's own call path (ADR 0204): a host function with
			// its caller marked blocked (0069), another instance's function on that instance's tier or
			// on the interpreter. The arguments and results share the trampoline's slots, and the
			// depth is the one compiled code counted for this call before it left.
			idx := wazevoapi.GoFunctionIndexFromExitCode(ec.exitCode)
			ft := &cm.types[cm.imports[idx]]
			s := c.goCallArgs()
			if n := max(ft.ParamNumInUint64, ft.ResultNumInUint64); len(c.vals) < n {
				c.vals = make([]uint64, n)
			}
			vals := c.vals
			for i := range ft.ParamNumInUint64 {
				vals[i] = binary.LittleEndian.Uint64(c.stack[s+8*i:])
			}
			if err := host.CallImport(agent, idx, ec.callDepth, vals); err != nil {
				ec.exitCode = wazevoapi.ExitCodeOK
				return TrapNone, err
			}
			for i := range ft.ResultNumInUint64 {
				binary.LittleEndian.PutUint64(c.stack[s+8*i:], vals[i])
			}
			// The callee may have grown the memory or written it, and compiled code reloads the base
			// and length after every call, so they are rewritten before it re-enters.
			if cm.memory {
				img = host.Memory()
				ci.bindMemory(img)
			}
			ec.exitCode = wazevoapi.ExitCodeOK
			afterGoFunctionCallEntrypoint(codePtr(&ec.goCallReturnAddress), ecPtr,
				ec.stackPointerBeforeGoCall, ec.framePointerBeforeGoCall)
		case wazevoapi.ExitCodeGrowStack:
			sp, fp, ok := c.grow()
			if !ok {
				ec.exitCode = wazevoapi.ExitCodeOK
				return TrapCallStackExhausted, nil
			}
			ec.exitCode = wazevoapi.ExitCodeOK
			afterGoFunctionCallEntrypoint(codePtr(&ec.goCallReturnAddress), ecPtr, sp, fp)
		case wazevoapi.ExitCodeCheckModuleExitCode:
			// The poll's slow path. A countdown that ran out yields, so a collection waiting on this
			// goroutine can stop it; a stop request parks the thread at this safepoint. The countdown
			// is in instructions, so the wait is bounded by PollInterval of them (#1963).
			if ec.pollCountdown < 0 {
				pollYield()
			}
			ec.pollCountdown = PollInterval
			// The memory slots are not rewritten here: compiled code does not reload them after a poll,
			// and for a single agent nothing can grow the memory while its only thread is parked. A
			// shared memory has no slots to rewrite, since its length is read afresh at every access.
			if stop.Load() {
				host.Poll(agent)
			}
			ec.exitCode = wazevoapi.ExitCodeOK
			afterGoFunctionCallEntrypoint(codePtr(&ec.goCallReturnAddress), ecPtr,
				ec.stackPointerBeforeGoCall, ec.framePointerBeforeGoCall)
		case wazevoapi.ExitCodeTableOutOfBounds, wazevoapi.ExitCodeIndirectCallNullPointer,
			wazevoapi.ExitCodeIndirectCallTypeMismatch:
			// A call_indirect's check failed, and the interpreter's own call_indirect names the trap
			// from the operands compiled code left, so its text and its order of checks are the
			// interpreter's (ADR 0204, the tables slice).
			code := ec.exitCode
			ec.exitCode = wazevoapi.ExitCodeOK
			typeIdx, tabIdx, elem := frontend.IndirectOperands(ec.indirectOperand)
			if err := host.IndirectCallTrap(agent, typeIdx, tabIdx, elem); err != nil {
				return TrapNone, err
			}
			return TrapNone, fmt.Errorf("%w: a call_indirect failed its %s check where the interpreter raises no trap",
				ErrInvariant, code&wazevoapi.ExitCodeMask)
		default:
			t := trapOf(ec.exitCode & wazevoapi.ExitCodeMask)
			code := ec.exitCode
			ec.exitCode = wazevoapi.ExitCodeOK
			if t == TrapNone {
				return TrapNone, fmt.Errorf("%w: compiled code left with exit code %s, which the tier does not handle",
					ErrInvariant, code)
			}
			return t, nil
		}
	}
}

// bindMemory writes img's base and length into the module context's local-memory slots, where
// compiled code reads them (wazevoapi's LocalMemoryBase and LocalMemoryLen). The base is a number,
// as everything in the module context is; the caller holds img alive.
func (ci *Instance) bindMemory(img []byte) {
	off := &ci.cm.offsets
	ci.moduleCtx[off.LocalMemoryBase()/8] = uint64(uintptr(unsafe.Pointer(unsafe.SliceData(img))))
	ci.moduleCtx[off.LocalMemoryLen()/8] = uint64(len(img))
}

// goCallArgs is the index in c.stack of an exit's argument and result slots: the trampoline leaves
// what its ISA records below them, at the stack pointer it records (goCallArgsOffset, isa_*.go).
func (c *call) goCallArgs() int {
	return int(c.execCtx.stackPointerBeforeGoCall-uintptr(unsafe.Pointer(&c.stack[0]))) + goCallArgsOffset
}

func trapOf(code wazevoapi.ExitCode) Trap {
	switch code {
	case wazevoapi.ExitCodeMemoryOutOfBounds:
		return TrapMemoryOutOfBounds
	case wazevoapi.ExitCodeUnreachable:
		return TrapUnreachable
	case wazevoapi.ExitCodeIntegerDivisionByZero:
		return TrapIntegerDivideByZero
	case wazevoapi.ExitCodeIntegerOverflow:
		return TrapIntegerOverflow
	case wazevoapi.ExitCodeInvalidConversionToInteger:
		return TrapInvalidConversion
	case wazevoapi.ExitCodeCallStackExhausted:
		return TrapCallStackExhausted
	case wazevoapi.ExitCodeUnalignedAtomic:
		return TrapUnalignedAtomic
	default:
		// Every other code is either an exit Call handles before asking, a resumable one or a
		// call_indirect's trap, or one the subset cannot reach yet (table instructions and
		// exceptions). TrapNone is how Call learns it is the last kind, and it reports that as an error
		// naming the code rather than as a trap. This comment named tables among the last kind until
		// the tables slice, and atomics until the threads slice.
		return TrapNone
	}
}

// grow doubles the call's stack, as wazevo's growStack does, copying the live part and returning the
// stack and frame pointers' new places. It reports false past stackCeiling. On amd64 the copy's saved
// frame pointers are then moved by the distance the stack moved (adjustClonedStack, ADR 0205).
func (c *call) grow() (sp, fp uintptr, ok bool) {
	cur := uintptr(len(c.stack))
	if cur > stackCeiling {
		return 0, 0, false
	}
	relSP := c.top - c.execCtx.stackPointerBeforeGoCall
	relFP := c.top - c.execCtx.framePointerBeforeGoCall
	old, oldBase, oldTop := c.stack, uintptr(unsafe.Pointer(&c.stack[0])), c.top
	c.setStack(make([]byte, 2*cur+c.execCtx.stackGrowRequiredSize+16))
	newBase := uintptr(unsafe.Pointer(&c.stack[0]))
	sp, fp = c.top-relSP, c.top-relFP
	// The live part is [sp, top) on both stacks, addressed here by index so no address is turned
	// back into a pointer.
	copy(c.stack[sp-newBase:c.top-newBase], old[oldTop-relSP-oldBase:oldTop-oldBase])
	adjustClonedStack(oldTop-relSP, oldTop, sp, fp, c.top)
	runtime.KeepAlive(old)
	return sp, fp, true
}

// codePtr reads a code address the execution context holds as a number. Code lives in memory the
// collector does not manage, so the address is never a Go pointer; reading the field's storage as
// a *byte is how it becomes an argument without converting a uintptr to a pointer.
func codePtr(field *uintptr) *byte {
	return *(**byte)(unsafe.Pointer(field))
}
