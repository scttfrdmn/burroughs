//go:build burroughs_compiler && arm64 && (linux || darwin)

package compile

import (
	"context"
	"fmt"
	"slices"
	"unsafe"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/compile/backend"
	"github.com/scttfrdmn/burroughs/internal/compile/backend/isa/arm64"
	"github.com/scttfrdmn/burroughs/internal/compile/frontend"
	"github.com/scttfrdmn/burroughs/internal/compile/ssa"
	"github.com/scttfrdmn/burroughs/internal/compile/wasm"
	"github.com/scttfrdmn/burroughs/internal/compile/wazevoapi"
)

// entrypoint and afterGoFunctionCallEntrypoint are compiled code's Go assembly entry and re-entry
// (entry_arm64.s): wazevo's, changed to run compiled code with the FPCR's default-NaN bit set.
func entrypoint(preambleExecutable, functionExecutable *byte, executionContextPtr uintptr, moduleContextPtr *byte, paramResultStackPtr *uint64, goAllocatedStackSlicePtr uintptr)

func afterGoFunctionCallEntrypoint(executable *byte, executionContextPtr, stackPointer, framePointer uintptr)

// Module is a compiled module: its functions' machine code, one entry preamble per type, and the
// trampolines every module shares, all in read-execute memory that is never written again.
type Module struct {
	types       []wasm.FunctionType
	funcTypes   []wasm.Index
	offsets     wazevoapi.ModuleContextOffsetData
	globals     int
	memory      bool // the module defines a memory, whose image Call binds (ADR 0204)
	code        []byte
	funcOffsets []int
	preambles   []byte
	preamblePtr []*byte
	shared      *sharedFunctions
}

// sharedFunctions are the trampolines compiled code calls through the execution context: the
// stack-grow sequence, the poll's way back to Go, memory.grow's, and a long bulk memory
// instruction's.
type sharedFunctions struct {
	code       []byte
	stackGrow  *byte
	poll       *byte
	memoryGrow *byte
	bulkMemory *byte
}

// compileArch compiles m whole on this platform's backend, or declines it.
func compileArch(m *binary.Module) (*Module, *Decline) {
	wm, d := adapt(m)
	if d != nil {
		return nil, d
	}
	cm, err := compileModule(wm)
	if err != nil {
		return nil, decline("compile error", "%v", err)
	}
	return cm, nil
}

func compileModule(m *wasm.Module) (*Module, error) {
	ctx := context.Background()
	machine := arm64.NewBackend()
	ssaBuilder := ssa.NewBuilder()
	be := backend.NewCompiler(ctx, machine, ssaBuilder)

	cm := &Module{
		types:     m.TypeSection,
		funcTypes: m.FunctionSection,
		offsets:   wazevoapi.NewModuleContextOffsetData(m, false),
		globals:   len(m.GlobalSection),
		memory:    m.MemorySection != nil,
	}

	shared, err := compileShared(machine, be)
	if err != nil {
		return nil, err
	}
	cm.shared = shared

	if perr := cm.compileEntryPreambles(machine, be); perr != nil {
		return nil, perr
	}

	localFns := len(m.CodeSection)
	interval, islandSize, err := machine.CallTrampolineIslandInfo(localFns)
	if err != nil {
		return nil, err
	}
	refToBinaryOffset := make([]int, localFns)
	cm.funcOffsets = make([]int, localFns)
	var (
		bodies        [][]byte
		rels          []backend.RelocationInfo
		islandOffsets []int
		total         int
	)
	fe := frontend.NewFrontendCompiler(m, ssaBuilder, &cm.offsets, false, false, false)
	for i := range m.CodeSection {
		typIndex := m.FunctionSection[i]
		code := &m.CodeSection[i]
		fe.Init(wasm.Index(i), typIndex, &m.TypeSection[typIndex], code.LocalTypes, code.Body, false, code.BodyOffsetInCodeSection)
		be.Init()
		fe.LowerToSSA()
		ssaBuilder.RunPasses()
		body, relsPerFunc, cerr := be.Compile(ctx)
		if cerr != nil {
			return nil, fmt.Errorf("function %d: ssa to machine code: %w", i, cerr)
		}

		total = (total + 15) &^ 15
		cm.funcOffsets[i] = total
		refToBinaryOffset[frontend.FunctionIndexToFuncRef(wasm.Index(i))] = total
		for _, rel := range relsPerFunc {
			rel.Offset += int64(total)
			rels = append(rels, rel)
		}
		total += len(body)
		bodies = append(bodies, slices.Clone(body))
		if islandSize > 0 && total/interval > len(islandOffsets) {
			islandOffsets = append(islandOffsets, total)
			total += islandSize
		}
	}

	image := make([]byte, total)
	for i, b := range bodies {
		copy(image[cm.funcOffsets[i]:], b)
	}
	if len(rels) > 0 {
		machine.ResolveRelocations(refToBinaryOffset, 0, image, rels, islandOffsets)
	}
	exe, err := mapCode(image)
	if err != nil {
		return nil, err
	}
	cm.code = exe
	return cm, nil
}

// compileEntryPreambles compiles one Go-to-Wasm entry preamble per type, as wazevo does: the
// preamble moves arguments from the parameter slice into the ABI's registers and stack, and results
// back.
func (cm *Module) compileEntryPreambles(machine backend.Machine, be backend.Compiler) error {
	var buf []byte
	sizes := make([]int, len(cm.types))
	for i := range cm.types {
		sig := frontend.SignatureForWasmFunctionType(&cm.types[i])
		be.Init()
		p := machine.CompileEntryPreamble(&sig)
		buf = append(buf, p...)
		align := 15 & -len(buf)
		buf = append(buf, make([]byte, align)...)
		sizes[i] = len(p) + align
	}
	exe, err := mapCode(buf)
	if err != nil {
		return err
	}
	cm.preambles = exe
	cm.preamblePtr = make([]*byte, len(sizes))
	off := 0
	for i, s := range sizes {
		cm.preamblePtr[i] = &exe[off]
		off += s
	}
	return nil
}

// compileShared compiles the trampolines compiled code reaches through the execution context.
func compileShared(machine backend.Machine, be backend.Compiler) (*sharedFunctions, error) {
	var buf []byte
	var offs [4]int
	add := func(i int, code []byte) {
		offs[i] = len(buf)
		buf = append(buf, code...)
		buf = append(buf, make([]byte, 15&-len(buf))...)
	}
	be.Init()
	add(0, machine.CompileStackGrowCallSequence())
	be.Init()
	// The poll's slow path takes the execution context and returns nothing, matching the
	// frontend's checkModuleExitCodeSig that insertPoll calls it with.
	add(1, machine.CompileGoFunctionTrampoline(wazevoapi.ExitCodeCheckModuleExitCode, &ssa.Signature{
		Params: []ssa.Type{ssa.TypeI64},
	}, false))
	be.Init()
	// memory.grow's takes the execution context and the delta in pages, and returns the old size,
	// matching the frontend's memoryGrowSig.
	add(2, machine.CompileGoFunctionTrampoline(wazevoapi.ExitCodeGrowMemory, &ssa.Signature{
		Params:  []ssa.Type{ssa.TypeI64, ssa.TypeI32},
		Results: []ssa.Type{ssa.TypeI32},
	}, false))
	be.Init()
	sig := frontend.BulkMemorySignature()
	add(3, machine.CompileGoFunctionTrampoline(wazevoapi.ExitCodeBulkMemory, &sig, false))
	exe, err := mapCode(buf)
	if err != nil {
		return nil, err
	}
	return &sharedFunctions{
		code: exe, stackGrow: &exe[offs[0]], poll: &exe[offs[1]],
		memoryGrow: &exe[offs[2]], bulkMemory: &exe[offs[3]],
	}, nil
}

// funcPtr is the address of local function i's machine code.
func (cm *Module) funcPtr(i int) *byte {
	return (*byte)(unsafe.Add(unsafe.Pointer(&cm.code[0]), cm.funcOffsets[i]))
}
