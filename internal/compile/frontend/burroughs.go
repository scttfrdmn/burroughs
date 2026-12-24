//go:build burroughs_compiler

package frontend

import (
	"github.com/scttfrdmn/burroughs/internal/compile/ssa"
	"github.com/scttfrdmn/burroughs/internal/compile/wazevoapi"
)

// The runtime half's two additions to the lowered code (ADRs 0202 and 0203). This file is Burroughs's
// own, not a ported one, and lower.go calls it at three sites marked "Changed for Burroughs".

// CallBudget is the interpreter's call depth bound (`callBudget`, internal/interp/call.go). A frame at
// depth CallBudget, counting the entered function as depth 0, cannot call, so the tier exhausts the
// call stack where the interpreter does. A tail call consumes no depth, as in the interpreter.
const CallBudget = 10000

// enterCallDepth counts a direct call against CallBudget, leaving with ExitCodeCallStackExhausted
// when the calling frame is already at the bound. It returns the depth before the call, which
// leaveCallDepth stores back once the callee returns.
func (c *Compiler) enterCallDepth() ssa.Value {
	b := c.ssaBuilder
	off := wazevoapi.ExecutionContextOffsetCallDepth.U32()
	depth := b.AllocateInstruction().AsLoad(c.execCtxPtrValue, off, ssa.TypeI64).Insert(b).Return()
	limit := b.AllocateInstruction().AsIconst64(CallBudget).Insert(b).Return()
	atBound := b.AllocateInstruction().
		AsIcmp(depth, limit, ssa.IntegerCmpCondUnsignedGreaterThanOrEqual).Insert(b).Return()
	b.AllocateInstruction().
		AsExitIfTrueWithCode(c.execCtxPtrValue, atBound, wazevoapi.ExitCodeCallStackExhausted).Insert(b)
	one := b.AllocateInstruction().AsIconst64(1).Insert(b).Return()
	next := b.AllocateInstruction().AsIadd(depth, one).Insert(b).Return()
	b.AllocateInstruction().AsStore(ssa.OpcodeStore, next, c.execCtxPtrValue, off).Insert(b)
	return depth
}

// leaveCallDepth restores the depth enterCallDepth read. A callee that returns has restored every
// count it took, so the value before the call is the value after it.
func (c *Compiler) leaveCallDepth(depth ssa.Value) {
	b := c.ssaBuilder
	b.AllocateInstruction().
		AsStore(ssa.OpcodeStore, depth, c.execCtxPtrValue, wazevoapi.ExecutionContextOffsetCallDepth.U32()).Insert(b)
}

// insertPoll is the yield ADR 0202 names: at a function's entry and at every loop header, a countdown
// and the calling thread's stop request are read inline, and compiled code leaves to Go only when the
// countdown has gone below zero or a stop is requested.
//
// Go cannot preempt code it did not compile, so without this a call-free loop would hold every
// collection in the process and never reach §3's stop. The slow path is the check-module-exit-code
// trampoline, which saves the frame and returns to Go resumably; Go resets the countdown, yields,
// parks the thread if a stop is requested, and re-enters at the trampoline's return.
func (c *Compiler) insertPoll() {
	b := c.ssaBuilder
	countOff := wazevoapi.ExecutionContextOffsetPollCountdown.U32()
	count := b.AllocateInstruction().AsLoad(c.execCtxPtrValue, countOff, ssa.TypeI64).Insert(b).Return()
	one := b.AllocateInstruction().AsIconst64(1).Insert(b).Return()
	next := b.AllocateInstruction().AsIsub(count, one).Insert(b).Return()
	b.AllocateInstruction().AsStore(ssa.OpcodeStore, next, c.execCtxPtrValue, countOff).Insert(b)

	stopPtr := b.AllocateInstruction().
		AsLoad(c.execCtxPtrValue, wazevoapi.ExecutionContextOffsetStopRequestPtr.U32(), ssa.TypeI64).Insert(b).Return()
	stop := b.AllocateInstruction().AsLoad(stopPtr, 0, ssa.TypeI32).Insert(b).Return()

	zero64 := b.AllocateInstruction().AsIconst64(0).Insert(b).Return()
	expired := b.AllocateInstruction().AsIcmp(next, zero64, ssa.IntegerCmpCondSignedLessThan).Insert(b).Return()
	zero32 := b.AllocateInstruction().AsIconst32(0).Insert(b).Return()
	stopped := b.AllocateInstruction().AsIcmp(stop, zero32, ssa.IntegerCmpCondNotEqual).Insert(b).Return()
	either := b.AllocateInstruction()
	either.AsBor(expired, stopped)
	b.InsertInstruction(either)

	slow, cont := b.AllocateBasicBlock(), b.AllocateBasicBlock()
	b.AllocateInstruction().AsBrnz(either.Return(), ssa.ValuesNil, slow).Insert(b)
	b.AllocateInstruction().AsJump(ssa.ValuesNil, cont).Insert(b)

	b.SetCurrentBlock(slow)
	b.Seal(slow)
	trampoline := b.AllocateInstruction().
		AsLoad(c.execCtxPtrValue, wazevoapi.ExecutionContextOffsetCheckModuleExitCodeTrampolineAddress.U32(), ssa.TypeI64).
		Insert(b).Return()
	args := c.allocateVarLengthValues(1, c.execCtxPtrValue)
	b.AllocateInstruction().AsCallIndirect(trampoline, &c.checkModuleExitCodeSig, args).Insert(b)
	b.AllocateInstruction().AsJump(ssa.ValuesNil, cont).Insert(b)

	b.SetCurrentBlock(cont)
	b.Seal(cont)
}
