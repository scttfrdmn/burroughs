// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

//go:build burroughs_compiler

package amd64

import (
	"github.com/scttfrdmn/burroughs/internal/compile/backend/regalloc"
	"github.com/scttfrdmn/burroughs/internal/compile/ssa"
	"github.com/scttfrdmn/burroughs/internal/compile/wazevoapi"
)

// The poll's slow path, a call the register allocator does not see (ADR 0206). This file is Burroughs's
// own, not a ported one, and the ported files call it at the sites marked "Changed for Burroughs".
//
// The frontend marks the poll's call with a signature that preserves registers. lowerCall lowers such a
// call to pollCall, which uses the execution context and the trampoline's address and defines nothing,
// so the allocator releases no caller-saved register at it and keeps a loop's values where they are.
// The trampoline it calls saves every register the allocator can assign, so the values survive the
// exit to Go and back.

// pollSaveVRegs is every register the allocator can assign but rax, which the call site saves itself
// because it carries the execution context into the trampoline.
var pollSaveVRegs = func() []regalloc.VReg {
	var regs []regalloc.VReg
	for _, typ := range []regalloc.RegType{regalloc.RegTypeInt, regalloc.RegTypeFloat} {
		for _, r := range regInfo.AllocatableRegisters[typ] {
			if r != rax {
				regs = append(regs, regInfo.RealRegToVReg[r])
			}
		}
	}
	return regs
}()

// pollCallFrame is the stack a pollCall takes below its function's frame: the 16 bytes it saves rax
// and the trampoline's address in, then the trampoline's return address and its caller's RBP.
const pollCallFrame = 16 + 16

// savedRegisterSlots is the length of the execution context's savedRegisters (internal/compile).
const savedRegisterSlots = 64

// lowerPollCall lowers si to pollCall when its signature preserves registers, and reports whether it did.
func (m *machine) lowerPollCall(si *ssa.Instruction) bool {
	ptr, sigID, args, _ := si.CallIndirectData()
	if !m.c.SSABuilder().ResolveSignature(sigID).PreservesRegisters {
		return false
	}
	if len(args) != 1 {
		panic("BUG: a register-preserving call takes only the execution context")
	}
	if m.maxRequiredStackSizeForCalls < pollCallFrame {
		m.maxRequiredStackSizeForCalls = pollCallFrame
	}
	instr := m.allocateInstr()
	instr.kind = pollCall
	instr.op1 = newOperandReg(m.c.VRegOf(args[0]))
	instr.op2 = newOperandReg(m.c.VRegOf(ptr))
	m.insert(instr)
	return true
}

// lowerPollCallAfterRegAlloc expands pollCall, whose execution context is in ctx and the trampoline's
// address in addr, once their registers are known:
//
//	sub  $16, %rsp
//	mov  %rax, 8(%rsp)
//	mov  addr, (%rsp)
//	mov  ctx, %rax      ;; unless ctx is rax
//	call *(%rsp)
//	mov  8(%rsp), %rax
//	add  $16, %rsp
//
// The address is called from the stack because it may be in rax. RSP moves only inside the
// expansion, after the allocator has placed every spill slot it addresses from RSP.
func (m *machine) lowerPollCallAfterRegAlloc(i *instruction) {
	ctx, addr := i.op1.reg(), i.op2.reg()
	slot := func(off uint32) operand { return newOperandMem(m.newAmodeImmReg(off, rspVReg)) }
	m.insert(m.allocateInstr().asAluRmiR(aluRmiROpcodeSub, newOperandImm32(16), rspVReg, true))
	m.insert(m.allocateInstr().asMovRM(raxVReg, slot(8), 8))
	m.insert(m.allocateInstr().asMovRM(addr, slot(0), 8))
	if ctx.RealReg() != rax {
		m.insert(m.allocateInstr().asMovRR(ctx, raxVReg, true))
	}
	m.insert(m.allocateInstr().asCallIndirect(slot(0), nil))
	m.insert(m.allocateInstr().asMov64MR(slot(8), raxVReg))
	m.insert(m.allocateInstr().asAluRmiR(aluRmiROpcodeAdd, newOperandImm32(16), rspVReg, true))
}

// CompilePollTrampoline implements backend.Machine. It is CompileStackGrowCallSequence's shape with
// pollSaveVRegs and ExitCodeCheckModuleExitCode: no Go-call slice and no stack bounds check, because its
// caller's budget counts pollCallFrame, which is all the stack it takes.
func (m *machine) CompilePollTrampoline() []byte {
	if len(pollSaveVRegs) > savedRegisterSlots {
		panic("BUG: the poll trampoline saves more registers than the execution context holds")
	}
	cur := m.allocateNop()
	m.rootInstr = cur

	cur = m.setupRBPRSP(cur)

	// Execution context is always the first argument.
	execCtrPtr := raxVReg
	cur = m.saveRegistersInExecutionContext(cur, execCtrPtr, pollSaveVRegs)

	exitCodeReg := r12VReg // Already saved.
	cur = linkInstr(cur, m.allocateInstr().asImm(exitCodeReg, uint64(wazevoapi.ExitCodeCheckModuleExitCode), false))

	saveRsp, saveRbp, setExitCode := m.allocateExitInstructions(execCtrPtr, exitCodeReg)
	cur = linkInstr(cur, setExitCode)
	cur = linkInstr(cur, saveRsp)
	cur = linkInstr(cur, saveRbp)

	cur = m.storeReturnAddressAndExit(cur, execCtrPtr)

	// Go re-enters here with rax the execution context.
	cur = m.restoreRegistersInExecutionContext(cur, execCtrPtr, pollSaveVRegs)

	cur = m.revertRBPRSP(cur)
	linkInstr(cur, m.allocateInstr().asRet())

	m.encodeWithoutSSA(m.rootInstr)
	return m.c.Buf()
}
