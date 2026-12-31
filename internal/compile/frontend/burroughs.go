//go:build burroughs_compiler

package frontend

import (
	"fmt"
	"math"

	"github.com/scttfrdmn/burroughs/internal/compile/leb128"
	"github.com/scttfrdmn/burroughs/internal/compile/ssa"
	"github.com/scttfrdmn/burroughs/internal/compile/wasm"
	"github.com/scttfrdmn/burroughs/internal/compile/wazevoapi"
)

// The runtime half's additions to the lowered code (ADRs 0202, 0203 and 0204). This file is
// Burroughs's own, not a ported one, and lower.go calls it at the sites marked "Changed for
// Burroughs".

// The interpreter's canonical NaNs (`canonicalNaN32` and `canonicalNaN64`, internal/interp), which are
// also arm64's default NaNs.
const (
	canonicalNaN32 = 0x7fc00000
	canonicalNaN64 = 0x7ff8000000000000
)

// CanonicaliseNaN makes every arithmetic float result this compiler lowers the interpreter's canonical
// NaN when it is any NaN. A backend whose ISA has no default-NaN mode needs it, which is amd64's (ADR
// 0205). arm64's entry sets the FPCR's DN bit instead, at no cost per instruction (ADR 0203).
func (c *Compiler) CanonicaliseNaN() { c.canonicaliseNaN = true }

// AblatePoll leaves the poll out of everything this compiler lowers. It is for ADR 0209's measurement-only
// arms, which price each seam by removing it, and is set only by its build's tag (internal/compile's
// ablate_poll.go). No lane runs under it: without the poll, a §3 stop cannot reach a call-free loop.
func (c *Compiler) AblatePoll() { c.ablatePoll = true }

// AblateDepth leaves the call-depth count out, as AblatePoll leaves the poll (ablate_depth.go). No lane runs
// under it: without the count, only the stack's ceiling bounds a compiled recursion.
func (c *Compiler) AblateDepth() { c.ablateDepth = true }

// canonNaN is CanonicaliseNaN's repair at one result: v becomes select(v != v, canonical, v). It covers the
// instructions whose results the interpreter canonicalises (`canon32` and `canon64`, internal/interp):
// add, sub, mul, div, min, max, sqrt, ceil, floor, trunc and nearest at both widths, f32.demote_f64 and
// f64.promote_f32. abs, neg, copysign, the reinterpretations, loads and stores move bits, and keep a
// NaN's payload on both tiers.
func (c *Compiler) canonNaN(v ssa.Value) ssa.Value {
	if !c.canonicaliseNaN {
		return v
	}
	b := c.ssaBuilder
	var canon ssa.Value
	if v.Type() == ssa.TypeF32 {
		canon = b.AllocateInstruction().AsF32const(math.Float32frombits(canonicalNaN32)).Insert(b).Return()
	} else {
		canon = b.AllocateInstruction().AsF64const(math.Float64frombits(canonicalNaN64)).Insert(b).Return()
	}
	ne := b.AllocateInstruction()
	ne.AsFcmp(v, v, ssa.FloatCmpCondNotEqual)
	b.InsertInstruction(ne)
	return b.AllocateInstruction().AsSelect(ne.Return(), canon, v).Insert(b).Return()
}

// CallBudget is the interpreter's call depth bound (`callBudget`, internal/interp/call.go). A frame at
// depth CallBudget, counting the entered function as depth 0, cannot call, so the tier exhausts the
// call stack where the interpreter does. A tail call consumes no depth, as in the interpreter.
const CallBudget = 10000

// enterCallDepth counts a direct call against CallBudget, leaving with ExitCodeCallStackExhausted
// when the calling frame is already at the bound. It returns the depth before the call, which
// leaveCallDepth stores back once the callee returns.
func (c *Compiler) enterCallDepth() ssa.Value {
	if c.ablateDepth {
		return ssa.ValueInvalid
	}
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

// enterIndirectCallDepth is enterCallDepth for a call_indirect, after its table checks, where fi is
// the callee's function instance. The bound is the callee's own, which its instance record holds:
// CallBudget for a wasm callee, and one no depth reaches for a host one, because the interpreter's
// call_indirect resolves the callee before it checks the budget, and runs a host callee with no
// check at all (`callIndirect`, internal/interp/call.go). The depth is counted for both, so an
// import call reads its caller's depth where a direct call leaves it. The bound is data rather than
// a second comparison because the backend takes an exit's condition only as one comparison.
func (c *Compiler) enterIndirectCallDepth(fi ssa.Value) ssa.Value {
	if c.ablateDepth {
		return ssa.ValueInvalid
	}
	b := c.ssaBuilder
	off := wazevoapi.ExecutionContextOffsetCallDepth.U32()
	depth := b.AllocateInstruction().AsLoad(c.execCtxPtrValue, off, ssa.TypeI64).Insert(b).Return()
	bound32 := b.AllocateInstruction().
		AsLoad(fi, wazevoapi.FunctionInstanceDepthBoundOffset, ssa.TypeI32).Insert(b).Return()
	bound := b.AllocateInstruction().AsUExtend(bound32, 32, 64).Insert(b).Return()
	atBound := b.AllocateInstruction().
		AsIcmp(depth, bound, ssa.IntegerCmpCondUnsignedGreaterThanOrEqual).Insert(b).Return()
	b.AllocateInstruction().
		AsExitIfTrueWithCode(c.execCtxPtrValue, atBound, wazevoapi.ExitCodeCallStackExhausted).Insert(b)
	one := b.AllocateInstruction().AsIconst64(1).Insert(b).Return()
	next := b.AllocateInstruction().AsIadd(depth, one).Insert(b).Return()
	b.AllocateInstruction().AsStore(ssa.OpcodeStore, next, c.execCtxPtrValue, off).Insert(b)
	return depth
}

// MaxIndirectTypes and MaxIndirectTables bound the type and table indices a call_indirect's trap
// operand carries (IndirectOperands). A module past either is declined.
const (
	MaxIndirectTypes  = 1 << 16
	MaxIndirectTables = 1 << 16
)

// IndirectOperands reads a call_indirect trap's operand, which the trap stores in the execution
// context: the element index in the low 32 bits, the instruction's type index in the next sixteen and
// its table index in the top sixteen. They are what the interpreter's own call_indirect needs to name
// the trap it would have raised (ADR 0204, the tables slice). They travel in the context rather than
// in the exit code because the backend loads an exit code as one 16-bit immediate.
func IndirectOperands(op uint64) (typeIndex, tableIndex uint32, elem uint64) {
	return uint32(op>>32) & 0xffff, uint32(op >> 48), op & 0xffffffff
}

// indirectTrapIf leaves with kind when cond holds, storing the call_indirect's operand first: elem,
// its i32 element index, with the type and table index IndirectOperands reads. The store is on the
// trap's own arm, so a call that passes its checks pays only the branch, as wazevo's
// ExitIfTrueWithCode does.
func (c *Compiler) indirectTrapIf(cond, elem ssa.Value, kind wazevoapi.ExitCode, typeIndex, tableIndex uint32) {
	b := c.ssaBuilder
	trap, cont := b.AllocateBasicBlock(), b.AllocateBasicBlock()
	b.AllocateInstruction().AsBrnz(cond, ssa.ValuesNil, trap).Insert(b)
	b.AllocateInstruction().AsJump(ssa.ValuesNil, cont).Insert(b)

	b.SetCurrentBlock(trap)
	b.Seal(trap)
	wide := b.AllocateInstruction().AsUExtend(elem, 32, 64).Insert(b).Return()
	k := b.AllocateInstruction().AsIconst64(uint64(typeIndex)<<32 | uint64(tableIndex)<<48).Insert(b).Return()
	op := b.AllocateInstruction()
	op.AsBor(wide, k)
	b.InsertInstruction(op)
	b.AllocateInstruction().
		AsStore(ssa.OpcodeStore, op.Return(), c.execCtxPtrValue, wazevoapi.ExecutionContextOffsetIndirectOperand.U32()).Insert(b)
	exit := b.AllocateInstruction()
	exit.AsExitWithCode(c.execCtxPtrValue, kind)
	b.InsertInstruction(exit)

	b.SetCurrentBlock(cont)
	b.Seal(cont)
}

// indirectTableElement is lowerAccessTableWithBoundsCheck for a call_indirect: the address of
// element elem of table tableIndex, with its bounds trap through indirectTrapIf. The table's base and
// length are a shadow the instance built at instantiation (ADR 0204), at the offsets wazevo's
// table instance has.
func (c *Compiler) indirectTableElement(typeIndex, tableIndex uint32, elem ssa.Value) ssa.Value {
	b := c.ssaBuilder
	tab := b.AllocateInstruction().
		AsLoad(c.moduleCtxPtrValue, c.offset.TableOffset(int(tableIndex)).U32(), ssa.TypeI64).Insert(b).Return()
	n := b.AllocateInstruction().AsLoad(tab, tableInstanceLenOffset, ssa.TypeI32).Insert(b).Return()
	oob := b.AllocateInstruction().AsIcmp(elem, n, ssa.IntegerCmpCondUnsignedGreaterThanOrEqual).Insert(b).Return()
	c.indirectTrapIf(oob, elem, wazevoapi.ExitCodeTableOutOfBounds, typeIndex, tableIndex)
	base := b.AllocateInstruction().AsLoad(tab, tableInstanceBaseAddressOffset, ssa.TypeI64).Insert(b).Return()
	three := b.AllocateInstruction().AsIconst64(3).Insert(b).Return()
	off := b.AllocateInstruction().AsIshl(elem, three).Insert(b).Return()
	return b.AllocateInstruction().AsIadd(base, off).Insert(b).Return()
}

// leaveCallDepth restores the depth enterCallDepth read. A callee that returns has restored every
// count it took, so the value before the call is the value after it.
func (c *Compiler) leaveCallDepth(depth ssa.Value) {
	if !depth.Valid() {
		return // AblateDepth's build counted nothing to restore
	}
	b := c.ssaBuilder
	b.AllocateInstruction().
		AsStore(ssa.OpcodeStore, depth, c.execCtxPtrValue, wazevoapi.ExecutionContextOffsetCallDepth.U32()).Insert(b)
}

// insertPoll is the yield ADR 0202 names: at a function's entry and at every loop header, a countdown
// and the calling thread's stop request are read inline, and compiled code leaves to Go only when the
// countdown has gone below zero or a stop is requested.
//
// Go cannot preempt code it did not compile, so without this a call-free loop would hold every
// collection in the process and never reach §3's stop. The slow path is the poll trampoline, which
// saves every register the allocator can assign and returns to Go resumably; Go resets the countdown,
// yields, parks the thread if a stop is requested, and re-enters at the trampoline's return. Its call
// is marked as preserving registers, so the allocator keeps a loop's values in registers across it
// (ADR 0206). The two conditions branch to it separately, so neither is materialised as a value.
//
// The countdown counts Wasm instructions, not polls: each poll subtracts its region's opcode count,
// which weighPoll sets when the loop or the function ends (ADR 0206, Amendment 2, #1963). A poll that
// subtracted one held a collection for PollInterval trips of its loop however long the loop's body
// was, and a 40000-instruction body held one for minutes. Wasm's control flow is structured, so a path
// from a poll that meets no other poll only moves forward through the code: the work a frame does
// after a poll and before its next is at most the poll's region, and a callee's work is charged to
// the callee's own polls.
func (c *Compiler) insertPoll() pollSite {
	if c.ablatePoll {
		return pollSite{}
	}
	b := c.ssaBuilder
	countOff := wazevoapi.ExecutionContextOffsetPollCountdown.U32()
	count := b.AllocateInstruction().AsLoad(c.execCtxPtrValue, countOff, ssa.TypeI64).Insert(b).Return()
	weight := b.AllocateInstruction().AsIconst64(1).Insert(b) // weighPoll sets it
	next := b.AllocateInstruction().AsIsub(count, weight.Return()).Insert(b).Return()
	b.AllocateInstruction().AsStore(ssa.OpcodeStore, next, c.execCtxPtrValue, countOff).Insert(b)

	stopPtr := b.AllocateInstruction().
		AsLoad(c.execCtxPtrValue, wazevoapi.ExecutionContextOffsetStopRequestPtr.U32(), ssa.TypeI64).Insert(b).Return()
	stop := b.AllocateInstruction().AsLoad(stopPtr, 0, ssa.TypeI32).Insert(b).Return()

	check, slow, cont := b.AllocateBasicBlock(), b.AllocateBasicBlock(), b.AllocateBasicBlock()
	zero64 := b.AllocateInstruction().AsIconst64(0).Insert(b).Return()
	expired := b.AllocateInstruction().AsIcmp(next, zero64, ssa.IntegerCmpCondSignedLessThan).Insert(b).Return()
	b.AllocateInstruction().AsBrnz(expired, ssa.ValuesNil, slow).Insert(b)
	b.AllocateInstruction().AsJump(ssa.ValuesNil, check).Insert(b)

	b.SetCurrentBlock(check)
	b.Seal(check)
	b.AllocateInstruction().AsBrnz(stop, ssa.ValuesNil, slow).Insert(b)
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
	return pollSite{weight: weight, from: c.loweringState.opcodes}
}

// pollSite is one poll's weight, a constant set once its region is lowered, and the opcode count when
// the poll was inserted. Its zero value is no poll, as AblatePoll's build inserts none.
type pollSite struct {
	weight *ssa.Instruction
	from   int
}

// weighPoll sets a poll's weight to the opcodes lowered since it, at the end of its loop or function:
// the loop's body, or the whole function's. A nested loop's opcodes are counted in its enclosing
// region as well, so the weight is a bound, not a count of one path. Nothing reads the constant until
// the function is lowered, so setting it here is the same as having known it when it was inserted.
func (c *Compiler) weighPoll(p pollSite) {
	if p.weight == nil {
		return
	}
	p.weight.AsIconst64(uint64(max(1, c.loweringState.opcodes-p.from)))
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

// MemoryWaitSignature is the trampoline's signature for a wait of width bytes, 4 or 8: the execution
// context, then the address operand, the expected value, the timeout and the memarg's offset, as the
// instruction has them. MemoryNotifySignature is notify's: the execution context, then the address
// operand, the count and the offset. Each returns the instruction's i32 result.
func MemoryWaitSignature(width int) ssa.Signature {
	exp := ssa.TypeI32
	if width == 8 {
		exp = ssa.TypeI64
	}
	return ssa.Signature{
		Params:  []ssa.Type{ssa.TypeI64, ssa.TypeI32, exp, ssa.TypeI64, ssa.TypeI64},
		Results: []ssa.Type{ssa.TypeI32},
	}
}

// MemoryNotifySignature is notify's trampoline signature (MemoryWaitSignature).
func MemoryNotifySignature() ssa.Signature {
	return ssa.Signature{
		Params:  []ssa.Type{ssa.TypeI64, ssa.TypeI32, ssa.TypeI32, ssa.TypeI64},
		Results: []ssa.Type{ssa.TypeI32},
	}
}

// waitNotify lowers memory.atomic.wait32, memory.atomic.wait64 or memory.atomic.notify, whose memarg
// has offset, as an exit to Go with the instruction's operands as it popped them, and pushes nothing:
// it returns the result, which the caller pushes. No check runs here. Go runs the interpreter's own
// instruction on the operands, so the alignment check, the shared check, the bounds check and their
// order, the compare under the queue's lock, the blocked mark a §3 stop waits on, and the timeout are
// all the interpreter's (ADR 0207). The base and length need no reload after it: a wait on an unshared
// memory traps, a notify writes nothing, and a shared memory's length is read afresh at every access.
func (c *Compiler) waitNotify(op wasm.OpcodeAtomic, offset uint64) ssa.Value {
	b, state := c.ssaBuilder, c.state()
	off := b.AllocateInstruction().AsIconst64(offset).Insert(b).Return()
	var (
		trampoline wazevoapi.Offset
		sig        *ssa.Signature
		args       ssa.Values
	)
	switch op {
	case wasm.OpcodeAtomicMemoryNotify:
		count, addr := state.pop(), state.pop()
		trampoline, sig = wazevoapi.ExecutionContextOffsetMemoryNotifyTrampolineAddress, &c.memoryNotifySig
		args = c.allocateVarLengthValues(4, c.execCtxPtrValue, addr, count, off)
	case wasm.OpcodeAtomicMemoryWait32, wasm.OpcodeAtomicMemoryWait64:
		timeout, exp, addr := state.pop(), state.pop(), state.pop()
		trampoline, sig = wazevoapi.ExecutionContextOffsetMemoryWait32TrampolineAddress, &c.memoryWait32Sig
		if op == wasm.OpcodeAtomicMemoryWait64 {
			trampoline, sig = wazevoapi.ExecutionContextOffsetMemoryWait64TrampolineAddress, &c.memoryWait64Sig
		}
		args = c.allocateVarLengthValues(5, c.execCtxPtrValue, addr, exp, timeout, off)
	default:
		panic(fmt.Sprintf("waitNotify: atomic opcode %#x is neither a wait nor a notify", op))
	}
	ptr := b.AllocateInstruction().AsLoad(c.execCtxPtrValue, trampoline.U32(), ssa.TypeI64).Insert(b).Return()
	return b.AllocateInstruction().AsCallIndirect(ptr, sig, args).Insert(b).Return()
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

// skipSelectTypes advances past `select t*`'s vector of value types, reading its length as a LEB128
// u32 and each type as its encoding's width, where wazevo stepped two bytes on the premise that
// validation fixes the length at one. Validation fixes the length's value, not its encoding: a valid
// module may spell 1 as a non-minimal LEB128, and wazevo's step then read the rest of it as the type and
// the type as an instruction, so the module failed to compile and was declined, on both ISAs. And the
// interpreter runs what it is given with the annotation discarded: its own tests give it `select
// (result)`, a zero-length vector, on a path that does not validate, and there wazevo's step read the
// function's `end` as the type, so on amd64 the compiled function ran into the bytes past it. ADR 0205's
// slice found this.
func (c *Compiler) skipSelectTypes() {
	state := c.state()
	body := c.wasmFunctionBody
	count, n, err := leb128.LoadUint32(body[state.pc+1:])
	if err != nil {
		panic(fmt.Errorf("read select's type count: %w", err))
	}
	state.pc += int(n)
	for range count {
		state.pc++
		if t := body[state.pc]; t == 0x63 || t == 0x64 { // (ref null ht) and (ref ht) carry a heap type
			_, n, err := leb128.LoadInt64(body[state.pc+1:])
			if err != nil {
				panic(fmt.Errorf("read select's heap type: %w", err))
			}
			state.pc += int(n)
		}
	}
}
