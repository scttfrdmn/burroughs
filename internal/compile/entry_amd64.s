// Copyright 2020-2023 wazero authors. Licensed under the Apache License, Version 2.0.
// Modified for Burroughs from wazero v1.12.0, internal/engine/wazevo/backend/isa/amd64/abi_entry_amd64.s:
// moved into package compile, so the execution context's offsets come from go_asm.h, and its frame
// offsets named as tier_native.go declares them (ADR 0205).

//go:build burroughs_compiler && amd64 && linux

#include "go_asm.h"
#include "textflag.h"

// amd64 has no FPCR to set and restore, so unlike entry_arm64.s this entry is wazevo's: it jumps to the
// preamble, which saves the stack and frame pointers it was entered with, and the preamble's own return
// and every exit sequence return to entrypoint's caller. Compiled code does not change MXCSR.

// func entrypoint(preambleExecutable, functionExecutable *byte, executionContextPtr uintptr,
// moduleContextPtr *byte, paramResultStackPtr *uint64, goAllocatedStackSlicePtr uintptr)
TEXT ·entrypoint(SB), NOSPLIT|NOFRAME, $0-48
	MOVQ preambleExecutable+0(FP), R11
	MOVQ functionExecutable+8(FP), R14
	MOVQ executionContextPtr+16(FP), AX // First argument is passed in AX.
	MOVQ moduleContextPtr+24(FP), BX    // Second argument is passed in BX.
	MOVQ paramResultStackPtr+32(FP), R12
	MOVQ goAllocatedStackSlicePtr+40(FP), R13
	JMP  R11

// func afterGoFunctionCallEntrypoint(executable *byte, executionContextPtr, stackPointer, framePointer uintptr)
//
// The re-entry after an exit to Go. It records its own caller's stack and frame pointers as the ones an
// exit returns to, so the next exit returns from this call.
TEXT ·afterGoFunctionCallEntrypoint(SB), NOSPLIT|NOFRAME, $0-32
	MOVQ executable+0(FP), CX
	MOVQ executionContextPtr+8(FP), AX // First argument is passed in AX.

	// Save the stack pointer and frame pointer.
	MOVQ BP, executionContext_originalFramePointer(AX)
	MOVQ SP, executionContext_originalStackPointer(AX)

	// Then set the stack pointer and frame pointer to the values we got from the Go runtime.
	MOVQ framePointer+24(FP), BP

	// WARNING: do not update SP before BP, because the Go translates (FP) as (SP) + 8.
	MOVQ stackPointer+16(FP), SP

	JMP CX
