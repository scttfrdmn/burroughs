// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

//go:build burroughs_compiler

package arm64

import (
	"github.com/scttfrdmn/burroughs/internal/compile/backend"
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

// pollSaveVRegs is every register the allocator can assign but x0, which the call site saves itself
// because it carries the execution context into the trampoline. It includes lr, which holds the
// trampoline's return address while Go runs.
var pollSaveVRegs = func() []regalloc.VReg {
	var regs []regalloc.VReg
	for _, typ := range []regalloc.RegType{regalloc.RegTypeInt, regalloc.RegTypeFloat} {
		for _, r := range regInfo.AllocatableRegisters[typ] {
			if r != x0 {
				regs = append(regs, regInfo.RealRegToVReg[r])
			}
		}
	}
	return regs
}()

// pollCallSize is pollCall's encoded size: stp, two movs, blr, ldp.
const pollCallSize = 5 * 4

// pollCallFrame is the stack a pollCall takes below its function's frame: the 16 bytes it saves x0 and
// lr in, and the 16 a call's return-address frame is counted at. The trampoline takes none.
const pollCallFrame = 16 + 16

// lowerPollCall lowers si to pollCall when its signature preserves registers, and reports whether it did.
func (m *machine) lowerPollCall(si *ssa.Instruction) bool {
	ptr, sigID, args, _ := si.CallIndirectData()
	if !m.compiler.SSABuilder().ResolveSignature(sigID).PreservesRegisters {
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
	instr.rn = operandNR(m.compiler.VRegOf(args[0]))
	instr.rm = operandNR(m.compiler.VRegOf(ptr))
	m.insert(instr)
	return true
}

// encodePollCall encodes pollCall, whose execution context is in ctx and the trampoline's address in addr:
//
//	stp x0, lr, [sp, #-16]!
//	mov tmp, addr
//	mov x0, ctx
//	blr tmp
//	ldp x0, lr, [sp], #16
//
// The address moves to tmp first, because it may be in x0. tmp is not allocatable, so nothing the
// allocator placed is in it, and the trampoline uses it as freely.
func encodePollCall(c backend.Compiler, ctx, addr regalloc.RealReg) {
	spN, x0N, lrN, tmpN := regNumberInEncoding[sp], regNumberInEncoding[x0], regNumberInEncoding[lr], regNumberInEncoding[tmp]
	c.Emit4Bytes(encodePreOrPostIndexLoadStorePair64(true, false, spN, x0N, lrN, -16))
	c.Emit4Bytes(encodeMov64(tmpN, regNumberInEncoding[addr], false, false))
	c.Emit4Bytes(encodeMov64(x0N, regNumberInEncoding[ctx], false, false))
	c.Emit4Bytes(encodeUnconditionalBranchReg(tmpN, true))
	c.Emit4Bytes(encodePreOrPostIndexLoadStorePair64(false, true, spN, x0N, lrN, 16))
}

// CompilePollTrampoline implements backend.Machine. It is CompileStackGrowCallSequence's shape with
// pollSaveVRegs and ExitCodeCheckModuleExitCode: no frame, no Go-call slice, and no stack bounds check,
// because its caller's budget counts pollCallFrame and it takes no stack of its own.
func (m *machine) CompilePollTrampoline() []byte {
	if len(pollSaveVRegs) > savedRegisterSlots {
		panic("BUG: the poll trampoline saves more registers than the execution context holds")
	}
	cur := m.allocateInstr()
	cur.asNop0()
	m.rootInstr = cur

	// Save every register first: setExitCode below uses x17, which the allocator can assign.
	cur = m.saveRegistersInExecutionContext(cur, pollSaveVRegs)
	cur = m.saveCurrentStackPointer(cur, x0VReg)
	cur = m.setExitCode(cur, x0VReg, wazevoapi.ExitCodeCheckModuleExitCode)
	cur = m.storeReturnAddressAndExit(cur)
	// Go re-enters here with x0 the execution context.
	cur = m.restoreRegistersInExecutionContext(cur, pollSaveVRegs)

	ret := m.allocateInstr()
	ret.asRet()
	linkInstr(cur, ret)

	m.encode(m.rootInstr)
	return m.compiler.Buf()
}

// savedRegisterSlots is the length of the execution context's savedRegisters (internal/compile).
const savedRegisterSlots = 64
