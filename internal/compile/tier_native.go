//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package compile

import (
	"context"
	"fmt"
	"slices"
	"unsafe"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/compile/backend"
	"github.com/scttfrdmn/burroughs/internal/compile/frontend"
	"github.com/scttfrdmn/burroughs/internal/compile/ssa"
	"github.com/scttfrdmn/burroughs/internal/compile/wasm"
	"github.com/scttfrdmn/burroughs/internal/compile/wazevoapi"
)

// entrypoint and afterGoFunctionCallEntrypoint are compiled code's Go assembly entry and re-entry, one
// file per ISA. entry_arm64.s is wazevo's, changed to run compiled code with the FPCR's default-NaN bit
// set, and entry_amd64.s is wazevo's, moved into this package (ADR 0205).
func entrypoint(preambleExecutable, functionExecutable *byte, executionContextPtr uintptr, moduleContextPtr *byte, paramResultStackPtr *uint64, goAllocatedStackSlicePtr uintptr)

func afterGoFunctionCallEntrypoint(executable *byte, executionContextPtr, stackPointer, framePointer uintptr)

// Module is a compiled module: its functions' machine code, one entry preamble per type, and the
// trampolines every module shares, all in read-execute memory that is never written again.
type Module struct {
	types     []wasm.FunctionType
	funcTypes []wasm.Index
	offsets   wazevoapi.ModuleContextOffsetData
	globals   int
	memory    bool // the module has an unshared memory, whose image Call binds (ADR 0204)
	// sharedMemory is whether the module has a shared memory, whose one binding NewInstance names in
	// the module context (ADR 0207).
	sharedMemory bool
	code         []byte
	funcOffsets  []int
	preambles    []byte
	preamblePtr  []*byte
	shared       *sharedFunctions
	// imports is each imported function's type index, and importPtr its trampoline in importCode,
	// which exits to Go with the import's index (ADR 0204).
	imports    []wasm.Index
	importCode []byte
	importPtr  []*byte
	// tables is how many tables the module defines, and typeIDs each type's ID, by type index, which
	// a call_indirect compares (ADR 0204, the tables slice). typeIDs is nil without a table.
	tables  int
	typeIDs []uint32
}

// sharedFunctions are the trampolines compiled code calls through the execution context: the
// stack-grow sequence, the poll's way back to Go, memory.grow's, a long bulk memory instruction's,
// and the two waits' and notify's (ADR 0207).
type sharedFunctions struct {
	code         []byte
	stackGrow    *byte
	poll         *byte
	memoryGrow   *byte
	bulkMemory   *byte
	memoryWait32 *byte
	memoryWait64 *byte
	memoryNotify *byte
}

// compileArch compiles m whole on this platform's backend, or declines it.
func compileArch(m *binary.Module) (*Module, *Decline) {
	wm, d := adapt(m)
	if d != nil {
		return nil, d
	}
	// The subset is checked first, so a module outside it is counted by its own reason, as on a platform
	// with no backend (tier_other.go).
	if f := cpuMissing(usesAtomicRMW(m)); f != "" {
		return nil, decline("cpu", "this CPU lacks %s, which the backend emits with no fallback (ADRs 0205 and 0207)", f)
	}
	cm, err := compileModule(wm)
	if err != nil {
		return nil, decline("compile error", "%v", err)
	}
	if cm.tables = len(wm.TableSection); cm.tables > 0 {
		cm.typeIDs = typeIDs(m)
	}
	return cm, nil
}

// ablateNaN, ablatePoll and ablateDepth are ADR 0209's measurement-only arms. Each is set by its own build
// tag's file (ablate_nan.go, ablate_poll.go and ablate_depth.go), and is false in every other build.
var ablateNaN, ablatePoll, ablateDepth bool

// newFrontend is the frontend compileModule lowers every function with. A test's listing of one function
// (ablate_native_test.go) therefore shows the code that the build under test runs.
func newFrontend(m *wasm.Module, b ssa.Builder, offsets *wazevoapi.ModuleContextOffsetData) *frontend.Compiler {
	fe := frontend.NewFrontendCompiler(m, b, offsets, false, false, false)
	if canonicaliseNaN && !ablateNaN {
		fe.CanonicaliseNaN()
	}
	if ablatePoll {
		fe.AblatePoll()
	}
	if ablateDepth {
		fe.AblateDepth()
	}
	return fe
}

func compileModule(m *wasm.Module) (*Module, error) {
	ctx := context.Background()
	machine := newMachine()
	ssaBuilder := ssa.NewBuilder()
	be := backend.NewCompiler(ctx, machine, ssaBuilder)

	cm := &Module{
		types:     m.TypeSection,
		funcTypes: m.FunctionSection,
		offsets:   wazevoapi.NewModuleContextOffsetData(m, false),
		globals:   len(m.GlobalSection),
		memory:    m.MemorySection != nil,
		// adapt presents a shared memory, and only a shared one, as an imported memory (ADR 0207).
		sharedMemory: m.ImportMemoryCount > 0,
	}

	shared, err := compileShared(machine, be)
	if err != nil {
		return nil, err
	}
	cm.shared = shared

	if perr := cm.compileEntryPreambles(machine, be); perr != nil {
		return nil, perr
	}
	if ierr := cm.compileImports(machine, be, m); ierr != nil {
		return nil, ierr
	}

	localFns := len(m.CodeSection)
	interval, islandSize, err := machine.CallTrampolineIslandInfo(localFns)
	if err != nil {
		return nil, err
	}
	// A direct call names its callee by the module's function index, imports first, so the table a
	// relocation is resolved by is indexed by it too, as wazevo's is (ADR 0204's imports slice found
	// this: with no imports the two indices agree).
	importedFns := int(m.ImportFunctionCount)
	refToBinaryOffset := make([]int, importedFns+localFns)
	cm.funcOffsets = make([]int, localFns)
	var (
		bodies        [][]byte
		rels          []backend.RelocationInfo
		islandOffsets []int
		total         int
	)
	fe := newFrontend(m, ssaBuilder, &cm.offsets)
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
		refToBinaryOffset[frontend.FunctionIndexToFuncRef(wasm.Index(i+importedFns))] = total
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
		machine.ResolveRelocations(refToBinaryOffset, importedFns, image, rels, islandOffsets)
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

// compileImports compiles one trampoline per imported function, as wazevo compiles one per Go host
// function: it takes the import's own signature, which the frontend's call passes the execution and
// module contexts ahead of, saves the arguments in its slots, and exits with the import's index. The
// adapted module's import section holds functions and at most one shared memory (adapt), which an
// imported function's index skips.
func (cm *Module) compileImports(machine backend.Machine, be backend.Compiler, m *wasm.Module) error {
	if m.ImportFunctionCount == 0 {
		return nil
	}
	var buf []byte
	offs := make([]int, m.ImportFunctionCount)
	cm.imports = make([]wasm.Index, m.ImportFunctionCount)
	for j := range m.ImportSection {
		if m.ImportSection[j].Type != wasm.ExternTypeFunc {
			continue
		}
		i, t := int(m.ImportSection[j].IndexPerType), m.ImportSection[j].DescFunc
		cm.imports[i] = t
		sig := frontend.SignatureForWasmFunctionType(&m.TypeSection[t])
		be.Init()
		offs[i] = len(buf)
		buf = append(buf, machine.CompileGoFunctionTrampoline(
			wazevoapi.ExitCodeCallGoModuleFunctionWithIndex(i, false), &sig, true)...)
		buf = append(buf, make([]byte, 15&-len(buf))...)
	}
	exe, err := mapCode(buf)
	if err != nil {
		return err
	}
	cm.importCode = exe
	cm.importPtr = make([]*byte, len(offs))
	for i, o := range offs {
		cm.importPtr[i] = &exe[o]
	}
	return nil
}

// compileShared compiles the trampolines compiled code reaches through the execution context.
func compileShared(machine backend.Machine, be backend.Compiler) (*sharedFunctions, error) {
	var buf []byte
	var offs [7]int
	add := func(i int, code []byte) {
		offs[i] = len(buf)
		buf = append(buf, code...)
		buf = append(buf, make([]byte, 15&-len(buf))...)
	}
	be.Init()
	add(0, machine.CompileStackGrowCallSequence())
	be.Init()
	// The poll's slow path saves every register the allocator can assign, because its call site is
	// not a call to the allocator (ADR 0206).
	add(1, machine.CompilePollTrampoline())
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
	// The waits' and notify's carry their raw operands and the memarg's offset, and Go runs the
	// interpreter's own instruction on them (frontend's waitNotify, ADR 0207).
	for i, w := range [...]struct {
		code wazevoapi.ExitCode
		sig  ssa.Signature
	}{
		{wazevoapi.ExitCodeMemoryWait32, frontend.MemoryWaitSignature(4)},
		{wazevoapi.ExitCodeMemoryWait64, frontend.MemoryWaitSignature(8)},
		{wazevoapi.ExitCodeMemoryNotify, frontend.MemoryNotifySignature()},
	} {
		be.Init()
		add(4+i, machine.CompileGoFunctionTrampoline(w.code, &w.sig, false))
	}
	exe, err := mapCode(buf)
	if err != nil {
		return nil, err
	}
	return &sharedFunctions{
		code: exe, stackGrow: &exe[offs[0]], poll: &exe[offs[1]],
		memoryGrow: &exe[offs[2]], bulkMemory: &exe[offs[3]],
		memoryWait32: &exe[offs[4]], memoryWait64: &exe[offs[5]], memoryNotify: &exe[offs[6]],
	}, nil
}

// funcPtr is the address of local function i's machine code.
func (cm *Module) funcPtr(i int) *byte {
	return (*byte)(unsafe.Add(unsafe.Pointer(&cm.code[0]), cm.funcOffsets[i]))
}
