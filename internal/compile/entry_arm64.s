// Copyright 2020-2023 wazero authors. Licensed under the Apache License, Version 2.0.
// Modified for Burroughs from wazero v1.12.0, internal/engine/wazevo/backend/isa/arm64/abi_entry_arm64.s:
// moved into package compile, so the execution context's offsets come from go_asm.h, and changed so
// compiled code runs with FPCR.DN set, as the comment below says.

//go:build burroughs_compiler && arm64 && (linux || darwin)

#include "go_asm.h"
#include "textflag.h"

// Changed for Burroughs: compiled code runs with the FPCR's default-NaN bit (DN, bit 25) set, so
// every NaN an arithmetic instruction produces is the default NaN, 0x7fc00000 or 0x7ff8000000000000.
// That is the interpreter's canonical NaN (`canon32` and `canon64`, internal/interp/exec.go), so the
// two tiers give the same bits where the spec leaves a NaN's payload open, at no cost per
// instruction. Bit moves (neg, abs, copysign, reinterpret, loads and stores) are not arithmetic and
// keep their payloads on both tiers.
//
// The FPCR is per thread and Go never saves it across a goroutine switch, so the bit is set at both
// entries into compiled code and the caller's FPCR restored on every return to Go. A goroutine can
// move to another thread at any exit, so each entry saves the FPCR it found, on the thread it is on.
// Neither function is ever preempted: the runtime does not preempt assembly, nor code outside Go's.

// func entrypoint(preambleExecutable, functionExecutable *byte, executionContextPtr uintptr,
// moduleContextPtr *byte, paramResultStackPtr *uint64, goAllocatedStackSlicePtr uintptr)
//
// Changed for Burroughs: wazevo's jumps to the preamble, which returns straight to entrypoint's
// caller. This one calls it, so the preamble saves the instruction after the call as the Go return
// address, and every exit, the preamble's own return or an exit sequence, comes back here to restore
// the FPCR.
TEXT ·entrypoint(SB), NOSPLIT, $16-48
	MOVD executionContextPtr+16(FP), R0
	MRS  FPCR, R2
	MOVD R2, executionContext_savedFPCR(R0)
	ORR  $(1<<25), R2, R2
	MSR  R2, FPCR
	MOVD preambleExecutable+0(FP), R27
	MOVD functionExecutable+8(FP), R24
	MOVD moduleContextPtr+24(FP), R1
	MOVD paramResultStackPtr+32(FP), R19
	MOVD goAllocatedStackSlicePtr+40(FP), R26
	CALL (R27)
	MOVD executionContextPtr+16(FP), R0
	MOVD executionContext_savedFPCR(R0), R2
	MSR  R2, FPCR
	RET

// func afterGoFunctionCallEntrypoint(executable *byte, executionContextPtr, stackPointer, framePointer uintptr)
//
// Changed for Burroughs: the re-entry after an exit to Go. resume<> records this frame as the one an
// exit returns to, as wazevo's records its caller's, and the exit comes back here to restore the FPCR.
TEXT ·afterGoFunctionCallEntrypoint(SB), NOSPLIT, $16-32
	MOVD executionContextPtr+8(FP), R0
	MRS  FPCR, R2
	MOVD R2, executionContext_savedFPCR(R0)
	ORR  $(1<<25), R2, R2
	MSR  R2, FPCR
	MOVD executable+0(FP), R20
	MOVD stackPointer+16(FP), R19
	CALL resume<>(SB)
	MOVD executionContextPtr+8(FP), R0
	MOVD executionContext_savedFPCR(R0), R2
	MSR  R2, FPCR
	RET

// Changed for Burroughs: resume<> is wazevo's afterGoFunctionCallEntrypoint's body. Its LR is the
// instruction after the call above, which is where an exit sequence returns.
TEXT resume<>(SB), NOSPLIT|NOFRAME, $0-0
	MOVD R29, executionContext_originalFramePointer(R0)
	MOVD RSP, R27
	MOVD R27, executionContext_originalStackPointer(R0)
	MOVD R30, executionContext_goReturnAddress(R0)
	MOVD R19, RSP
	JMP  (R20)
