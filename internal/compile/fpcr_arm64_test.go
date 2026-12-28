//go:build burroughs_compiler && arm64 && (linux || darwin)

package compile

import (
	"math"
	"runtime"
	"sync/atomic"
	"testing"
)

// fpcrSrc's $add adds one to its argument, so a NaN argument's result payload is what the FPCR
// decides. $trap leaves through an exit sequence, and $spin's loop leaves to Go at every poll.
const fpcrSrc = `(module
  (func $add (param f32) (result f32) local.get 0 f32.const 1 f32.add)
  (func $trap (result i32) i32.const 1 i32.const 0 i32.div_u)
  (func $spin (param i64) (result i64)
    block loop
      local.get 0 i64.eqz br_if 1
      local.get 0 i64.const 1 i64.sub local.set 0
      br 0 end end
    local.get 0))`

// payloadNaN is a signalling NaN with a payload. An add with the FPCR's default-NaN bit clear quiets
// it and keeps the payload, giving quietedNaN; with the bit set, it gives the default NaN.
const (
	payloadNaN = uint32(0x7fa00000)
	quietedNaN = uint32(0x7fe00000)
	defaultNaN = uint32(0x7fc00000)
)

//go:noinline
func goAdd(x float32) float32 { return x + 1 }

// goKeepsPayloads reports whether Go's own arithmetic on this thread runs with the default-NaN bit
// clear, as Go's runtime leaves it.
func goKeepsPayloads() bool {
	return math.Float32bits(goAdd(math.Float32frombits(payloadNaN))) == quietedNaN
}

// Compiled code gives the interpreter's canonical NaN, and Go gets its own FPCR back on every path
// out of compiled code: a return, a trap's exit sequence, and an exit to Go at a poll, which runs Go
// code in the middle of the call (entry_arm64.s). The thread is locked, so every check reads the FPCR
// of the thread the call ran on.
//
// Neuters, run (2026-12-24, darwin/arm64): with entrypoint's ORR removed, the compiled add gives
// 0x7fe00000; with afterGoFunctionCallEntrypoint's restore removed, Go code at the poll runs with the
// bit set.
func TestEveryReturnToGoRestoresTheCallersFPCR(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if !goKeepsPayloads() {
		t.Fatalf("precondition: Go's f32 add on this thread gives %#x for %#x before any compiled call, want %#x",
			math.Float32bits(goAdd(math.Float32frombits(payloadNaN))), payloadNaN, quietedNaN)
	}
	h := &testHost{}
	ci, err := compileWat(t, fpcrSrc).NewInstance(Binding{}, h)
	if err != nil {
		t.Fatal(err)
	}

	res, trap := run(t, ci, 0, uint64(payloadNaN))
	if trap != TrapNone || uint32(res[0]) != defaultNaN {
		t.Errorf("compiled f32.add of %#x gave %#x (%v), want the default NaN %#x", payloadNaN, uint32(res[0]), trap, defaultNaN)
	}
	if !goKeepsPayloads() {
		t.Errorf("after a compiled call returned, Go's arithmetic runs with the default-NaN bit set")
	}

	if _, trap := run(t, ci, 1); trap != TrapIntegerDivideByZero {
		t.Fatalf("$trap gave %v", trap)
	}
	if !goKeepsPayloads() {
		t.Errorf("after a trap's exit, Go's arithmetic runs with the default-NaN bit set")
	}

	var stop atomic.Bool
	stop.Store(true)
	exits, kept := 0, 0
	poll := func() {
		exits++
		if goKeepsPayloads() {
			kept++
		}
	}
	h.poll = poll
	if trap, err := ci.Call(2, 0, []uint64{1000}, make([]uint64, 1), &stop, nil); err != nil || trap != TrapNone {
		t.Fatalf("$spin: %v, %v", trap, err)
	}
	if exits == 0 {
		t.Fatalf("$spin never left to Go at its poll, so the exit path was not exercised")
	}
	if kept != exits {
		t.Errorf("Go code at %d of %d polls ran with the default-NaN bit set", exits-kept, exits)
	}
	if !goKeepsPayloads() {
		t.Errorf("after a call that left to Go and resumed, Go's arithmetic runs with the default-NaN bit set")
	}
}
