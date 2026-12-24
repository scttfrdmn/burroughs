//go:build burroughs_compiler && arm64 && (linux || darwin)

package compile

import (
	"math"
	"sync/atomic"
	"testing"
	"unsafe"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/compile/wazevoapi"
	"github.com/scttfrdmn/burroughs/internal/text"
	"github.com/scttfrdmn/burroughs/internal/validate"
)

func compileWat(t *testing.T, src string) *Module {
	t.Helper()
	img, err := text.EncodeModule([]byte(src))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	m, err := binary.DecodeModule(img)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, err := validate.Module(m); err != nil {
		t.Fatalf("validate: %v", err)
	}
	cm, d := Compile(m)
	if d != nil {
		t.Fatalf("declined: %v", d)
	}
	return cm
}

func run(t *testing.T, ci *Instance, fn int, params ...uint64) ([]uint64, Trap) {
	t.Helper()
	var stop atomic.Bool
	res := make([]uint64, len(ci.cm.types[ci.cm.funcTypes[fn]].Results))
	trap, err := ci.Call(fn, params, res, &stop, func() {})
	if err != nil {
		t.Fatalf("call %d: %v", fn, err)
	}
	return res, trap
}

// The execution context's layout is wazevo's up to its last field, then Burroughs's three, and the
// compiled code addresses it by the wazevoapi constants. A field out of place would be read as
// another, so each offset is asserted rather than trusted to the declaration order.
func TestExecutionContextLayoutMatchesTheOffsetsCompiledCodeUses(t *testing.T) {
	var ec executionContext
	for _, c := range []struct {
		name string
		got  uintptr
		want wazevoapi.Offset
	}{
		{"exitCode", unsafe.Offsetof(ec.exitCode), wazevoapi.ExecutionContextOffsetExitCodeOffset},
		{"originalFramePointer", unsafe.Offsetof(ec.originalFramePointer), wazevoapi.ExecutionContextOffsetOriginalFramePointer},
		{"goReturnAddress", unsafe.Offsetof(ec.goReturnAddress), wazevoapi.ExecutionContextOffsetGoReturnAddress},
		{"stackBottomPtr", unsafe.Offsetof(ec.stackBottomPtr), wazevoapi.ExecutionContextOffsetStackBottomPtr},
		{"stackPointerBeforeGoCall", unsafe.Offsetof(ec.stackPointerBeforeGoCall), wazevoapi.ExecutionContextOffsetStackPointerBeforeGoCall},
		{"stackGrowCallTrampolineAddress", unsafe.Offsetof(ec.stackGrowCallTrampolineAddress), wazevoapi.ExecutionContextOffsetStackGrowCallTrampolineAddress},
		{"checkModuleExitCodeTrampolineAddress", unsafe.Offsetof(ec.checkModuleExitCodeTrampolineAddress), wazevoapi.ExecutionContextOffsetCheckModuleExitCodeTrampolineAddress},
		{"savedRegisters", unsafe.Offsetof(ec.savedRegisters), wazevoapi.ExecutionContextOffsetSavedRegistersBegin},
		{"framePointerBeforeGoCall", unsafe.Offsetof(ec.framePointerBeforeGoCall), wazevoapi.ExecutionContextOffsetFramePointerBeforeGoCall},
		{"caughtExceptionClauseIdx", unsafe.Offsetof(ec.caughtExceptionClauseIdx), wazevoapi.ExecutionContextOffsetCaughtExceptionClauseIdx},
		{"pollCountdown", unsafe.Offsetof(ec.pollCountdown), wazevoapi.ExecutionContextOffsetPollCountdown},
		{"stopRequestPtr", unsafe.Offsetof(ec.stopRequestPtr), wazevoapi.ExecutionContextOffsetStopRequestPtr},
		{"callDepth", unsafe.Offsetof(ec.callDepth), wazevoapi.ExecutionContextOffsetCallDepth},
	} {
		if c.got != uintptr(c.want) {
			t.Errorf("%s is at %d, and compiled code reads it at %d", c.name, c.got, c.want)
		}
	}
}

// Compiled code reads the stop request as the uint32 at an atomic.Bool's address. That is the
// standard library's layout, not a promise, so it is witnessed here.
func TestTheStopRequestIsAUint32AtTheBoolsAddress(t *testing.T) {
	var b atomic.Bool
	if unsafe.Sizeof(b) != 4 {
		t.Fatalf("atomic.Bool is %d bytes", unsafe.Sizeof(b))
	}
	w := (*uint32)(unsafe.Pointer(&b))
	if *w != 0 {
		t.Fatalf("a zero Bool reads %d", *w)
	}
	b.Store(true)
	if *w == 0 {
		t.Fatal("a stored true reads 0")
	}
}

func TestACompiledModuleComputesWhatItsSourceSays(t *testing.T) {
	cm := compileWat(t, `(module
	  (global $k i64 (i64.const 1000))
	  (func $add (param i32 i32) (result i32) local.get 0 local.get 1 i32.add)
	  (func $fac (param i64) (result i64)
	    local.get 0 i64.eqz
	    if (result i64) i64.const 1
	    else local.get 0 local.get 0 i64.const 1 i64.sub call $fac i64.mul end)
	  (func $sum (param i32) (result i64) (local i64)
	    block loop
	      local.get 0 i32.eqz br_if 1
	      local.get 1 local.get 0 i64.extend_i32_u i64.add local.set 1
	      local.get 0 i32.const 1 i32.sub local.set 0
	      br 0 end end
	    local.get 1 global.get $k i64.add)
	  (func $sqrt (param f64) (result f64) local.get 0 f64.sqrt)
	  (func $div (param i32 i32) (result i32) local.get 0 local.get 1 i32.div_s))`)
	ci, err := cm.NewInstance([]uint64{1000})
	if err != nil {
		t.Fatal(err)
	}
	if r, tr := run(t, ci, 0, 40, 2); tr != TrapNone || uint32(r[0]) != 42 {
		t.Errorf("add(40, 2) = %v, %v", r, tr)
	}
	if r, tr := run(t, ci, 1, 20); tr != TrapNone || r[0] != 2432902008176640000 {
		t.Errorf("fac(20) = %v, %v", r, tr)
	}
	if r, tr := run(t, ci, 2, 100000); tr != TrapNone || r[0] != 5000050000+1000 {
		t.Errorf("sum(100000) = %v, %v", r, tr)
	}
	if r, tr := run(t, ci, 3, math.Float64bits(2)); tr != TrapNone || math.Float64frombits(r[0]) != math.Sqrt2 {
		t.Errorf("sqrt(2) = %v, %v", r, tr)
	}
	if _, tr := run(t, ci, 4, 1, 0); tr != TrapIntegerDivideByZero {
		t.Errorf("div(1, 0) trapped %v, want divide by zero", tr)
	}
	if _, tr := run(t, ci, 4, 1<<31, 0xffffffff); tr != TrapIntegerOverflow {
		t.Errorf("div(min, -1) trapped %v, want overflow", tr)
	}
	// After a trap, the instance runs again.
	if r, tr := run(t, ci, 0, 1, 2); tr != TrapNone || uint32(r[0]) != 3 {
		t.Errorf("add(1, 2) after a trap = %v, %v", r, tr)
	}
}
