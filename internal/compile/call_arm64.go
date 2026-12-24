//go:build burroughs_compiler && arm64 && (linux || darwin)

package compile

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/scttfrdmn/burroughs/internal/compile/wazevoapi"
)

// executionContext is the block compiled code reads and writes through its first argument. Its layout
// is wazevo's (wazevoapi's ExecutionContextOffset constants) up to callerModuleContextPtr's last
// sibling, then four fields of Burroughs's own. Every field is a number, never a Go pointer:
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
	// savedFPCR is the FPCR an entry found, which it restores on the return to Go (entry_arm64.s).
	// Only the assembly reads it; compiled code never does.
	savedFPCR uint64
}

// PollInterval is how many polls compiled code runs between returns to Go when no stop is requested.
// It is set from the first slice's poll-cost measurement and recorded in its PR (ADR 0203).
const PollInterval = 1 << 20

// initialStack is the first size of a call's Go-allocated stack, in bytes; it grows on demand.
const initialStack = 10240

// stackCeiling bounds a call's stack in bytes. The frame count is what exhausts first in every
// module whose frames are small; this bound is what stops one whose frames are not.
const stackCeiling = 64 << 20

// Instance is a compiled module's per-instance state: its module context, which holds the globals'
// values where compiled code reads them.
type Instance struct {
	cm        *Module
	moduleCtx []uint64
	calls     sync.Pool
}

// NewInstance makes cm's instance, with globals holding each global's value as the interpreter
// evaluated it (lo and hi halves; hi is zero for every type the first slice compiles).
func (cm *Module) NewInstance(globals []uint64) (*Instance, error) {
	if len(globals) != cm.globals {
		return nil, fmt.Errorf("compile: %d global values for %d globals", len(globals), cm.globals)
	}
	ci := &Instance{cm: cm, moduleCtx: make([]uint64, (cm.offsets.TotalSize+7)/8)}
	for i, v := range globals {
		ci.moduleCtx[(int(cm.offsets.GlobalInstanceOffset(uint32(i))))/8] = v
	}
	ci.calls.New = func() any { return newCall() }
	return ci, nil
}

// call is one invocation's machine state: its execution context and its Go-allocated stack.
type call struct {
	execCtx executionContext
	stack   []byte
	top     uintptr
	buf     []uint64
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
// results, or reports the trap it reached. stop is the calling thread's stop request, read inline by
// every poll, and poll is called when a poll leaves to Go: it parks the thread while a stop is
// requested. Neither slice is retained, so a caller's may live on its own stack.
func (ci *Instance) Call(fn int, params, results []uint64, stop *atomic.Bool, poll func()) (Trap, error) {
	cm := ci.cm
	if fn < 0 || fn >= len(cm.funcOffsets) {
		return TrapNone, fmt.Errorf("compile: function %d of %d", fn, len(cm.funcOffsets))
	}
	typ := &cm.types[cm.funcTypes[fn]]
	if len(params) != len(typ.Params) || len(results) != len(typ.Results) {
		return TrapNone, fmt.Errorf("compile: function %d takes %d values and returns %d, got %d and room for %d",
			fn, len(typ.Params), len(typ.Results), len(params), len(results))
	}

	c, ok := ci.calls.Get().(*call)
	if !ok {
		return TrapNone, fmt.Errorf("compile: the call pool held something other than a call")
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
	ec.callDepth = 0
	ec.pollCountdown = PollInterval
	ec.stopRequestPtr = uintptr(unsafe.Pointer(stop))
	ec.stackGrowCallTrampolineAddress = uintptr(unsafe.Pointer(cm.shared.stackGrow))
	ec.checkModuleExitCodeTrampolineAddress = uintptr(unsafe.Pointer(cm.shared.poll))
	ecPtr := uintptr(unsafe.Pointer(ec))
	modCtx := (*byte)(unsafe.Pointer(&ci.moduleCtx[0]))

	entrypoint(cm.preamblePtr[cm.funcTypes[fn]], cm.funcPtr(fn), ecPtr, modCtx, &buf[0], c.top)
	for {
		switch ec.exitCode & wazevoapi.ExitCodeMask {
		case wazevoapi.ExitCodeOK:
			runtime.KeepAlive(ci)
			runtime.KeepAlive(stop)
			copy(results, buf[:typ.ResultNumInUint64])
			return TrapNone, nil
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
			// goroutine can stop it; a stop request parks the thread at this safepoint.
			if ec.pollCountdown < 0 {
				runtime.Gosched()
			}
			ec.pollCountdown = PollInterval
			if stop.Load() {
				poll()
			}
			ec.exitCode = wazevoapi.ExitCodeOK
			afterGoFunctionCallEntrypoint(codePtr(&ec.goCallReturnAddress), ecPtr,
				ec.stackPointerBeforeGoCall, ec.framePointerBeforeGoCall)
		default:
			t := trapOf(ec.exitCode & wazevoapi.ExitCodeMask)
			code := ec.exitCode
			ec.exitCode = wazevoapi.ExitCodeOK
			if t == TrapNone {
				return TrapNone, fmt.Errorf("compile: compiled code left with exit code %s, which the first slice does not handle", code)
			}
			return t, nil
		}
	}
}

func trapOf(code wazevoapi.ExitCode) Trap {
	switch code {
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
	default:
		// Every other code is either a resumable exit, which Call handles before asking, or one the first
		// slice's subset cannot reach (memory, tables, exceptions). TrapNone is how Call learns it is the
		// second kind, and it reports that as an error naming the code rather than as a trap.
		return TrapNone
	}
}

// grow doubles the call's stack, as wazevo's growStack does, copying the live part and returning the
// stack and frame pointers' new places. It reports false past stackCeiling.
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
	return sp, fp, true
}

// codePtr reads a code address the execution context holds as a number. Code lives in memory the
// collector does not manage, so the address is never a Go pointer; reading the field's storage as
// a *byte is how it becomes an argument without converting a uintptr to a pointer.
func codePtr(field *uintptr) *byte {
	return *(**byte)(unsafe.Pointer(field))
}
