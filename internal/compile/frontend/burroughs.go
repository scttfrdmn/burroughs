//go:build burroughs_compiler

package frontend

import (
	"fmt"

	"github.com/scttfrdmn/burroughs/internal/compile/leb128"
	"github.com/scttfrdmn/burroughs/internal/compile/ssa"
	"github.com/scttfrdmn/burroughs/internal/compile/wazevoapi"
)

// The runtime half's additions to the lowered code (ADRs 0202, 0203 and 0204). This file is
// Burroughs's own, not a ported one, and lower.go calls it at the sites marked "Changed for
// Burroughs".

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

// BulkChunk is the most a bulk memory instruction does between two safepoint polls in the interpreter
// (`bulkChunk`, internal/interp/bulk.go; contract §3 SP-1, ADR 0104). A memory.copy or memory.fill
// of at most this many bytes runs inline, as one memmove or wazevo's doubling fill, because the
// interpreter does not poll inside one chunk either. A longer one leaves to Go and runs as the
// interpreter's own chunked operation, with its polls, so a stop lands inside it where it lands on
// the interpreter (ADR 0204, Amendment 1).
const BulkChunk = 64 << 10

// The bulk-memory trampoline's first argument, after the execution context.
const (
	BulkMemoryCopy = 0
	BulkMemoryFill = 1
)

// BulkMemorySignature is the bulk-memory trampoline's: the execution context, the kind, then a
// memory.copy's destination, source and length, or a memory.fill's destination, value and length,
// each zero-extended to 64 bits.
func BulkMemorySignature() ssa.Signature {
	return ssa.Signature{Params: []ssa.Type{ssa.TypeI64, ssa.TypeI32, ssa.TypeI64, ssa.TypeI64, ssa.TypeI64}}
}

// bulkLong branches on whether a bulk instruction's length n is longer than BulkChunk. Its long arm
// leaves to Go through the bulk-memory trampoline with kind, a, x and n, and jumps to done. It returns
// with the short arm current: the caller lowers the inline operation there, jumps to done, and makes
// done current with endBulk. The bounds are checked before the branch, so both arms run in bounds.
//
// NEUTER, run (2026-12-28, darwin/arm64): the threshold 1<<40, so no length takes the long arm. Under
// the tag, TestAStopLandsInsideABulkFill finds 0 of 40 stops inside a fill and TestAStopLandsInsideABulkCopy
// 0 of 80 inside a copy, and TestALongBulkInstructionLeavesToTheHost fails its three long rows.
func (c *Compiler) bulkLong(kind uint32, a, x, n ssa.Value) (done ssa.BasicBlock) {
	b := c.ssaBuilder
	chunk := b.AllocateInstruction().AsIconst64(BulkChunk).Insert(b).Return()
	long := b.AllocateInstruction().AsIcmp(n, chunk, ssa.IntegerCmpCondUnsignedGreaterThan).Insert(b).Return()
	longBlk, shortBlk := b.AllocateBasicBlock(), b.AllocateBasicBlock()
	done = b.AllocateBasicBlock()
	b.AllocateInstruction().AsBrnz(long, ssa.ValuesNil, longBlk).Insert(b)
	b.AllocateInstruction().AsJump(ssa.ValuesNil, shortBlk).Insert(b)

	b.SetCurrentBlock(longBlk)
	b.Seal(longBlk)
	trampoline := b.AllocateInstruction().
		AsLoad(c.execCtxPtrValue, wazevoapi.ExecutionContextOffsetBulkMemoryTrampolineAddress.U32(), ssa.TypeI64).
		Insert(b).Return()
	k := b.AllocateInstruction().AsIconst32(kind).Insert(b).Return()
	args := c.allocateVarLengthValues(5, c.execCtxPtrValue, k, a, x, n)
	b.AllocateInstruction().AsCallIndirect(trampoline, &c.bulkMemorySig, args).Insert(b)
	b.AllocateInstruction().AsJump(ssa.ValuesNil, done).Insert(b)

	b.SetCurrentBlock(shortBlk)
	b.Seal(shortBlk)
	return done
}

// endBulk ends bulkLong's short arm at done and makes done current.
func (c *Compiler) endBulk(done ssa.BasicBlock) {
	b := c.ssaBuilder
	b.AllocateInstruction().AsJump(ssa.ValuesNil, done).Insert(b)
	b.SetCurrentBlock(done)
	b.Seal(done)
}

// skipMemIndex advances past a memory instruction's memory index, which the multi-memory encoding
// reads as a LEB128 u32 rather than as one zero byte (ADR 0204). The tier compiles a module with one
// memory, so the index is 0 by validation, but its encoding may still be longer than one byte, and
// wazevo's lowering, which stepped one byte, would read the rest as the next instruction.
func (c *Compiler) skipMemIndex() {
	state := c.state()
	_, n, err := leb128.LoadUint32(c.wasmFunctionBody[state.pc+1:])
	if err != nil {
		panic(fmt.Errorf("read memory index: %w", err))
	}
	state.pc += int(n)
}
