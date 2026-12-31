//go:build burroughs_compiler

// Package compile is the compiler tier behind gate:compiler (ADRs 0202 and 0203): wazevo's SSA
// pipeline, ported under this directory, on a runtime half written here. A module is compiled whole
// at instantiation or declined whole, with a reason, and a declined module runs on the interpreter.
package compile

import (
	"bytes"
	"fmt"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/compile/frontend"
	"github.com/scttfrdmn/burroughs/internal/compile/leb128"
	"github.com/scttfrdmn/burroughs/internal/compile/wasm"
)

// Decline is why the tier did not compile a module. Its Reason is a short fixed phrase, so the
// lane can count declines by name.
type Decline struct {
	Reason string
	Detail string
}

func (d *Decline) Error() string {
	if d.Detail == "" {
		return "compile: declined: " + d.Reason
	}
	return "compile: declined: " + d.Reason + ": " + d.Detail
}

func decline(reason, format string, args ...any) *Decline {
	return &Decline{Reason: reason, Detail: fmt.Sprintf(format, args...)}
}

// maxLocals bounds a body's flattened locals. The frontend takes them as one entry per local, and a
// legal module can declare 2^32-1 of them in a few bytes (grave #138), so a body past this is
// declined before anything is flattened. It is the interpreter's frame ceiling's order of magnitude
// below, chosen as a bound on the tier's work rather than a limit the spec imposes.
const maxLocals = 1 << 16

// adapt checks that m is inside the tier's subset (ADRs 0203 and 0204) and converts it to the module
// description the ported frontend reads. Its checks are of shape, not validity: m is validated.
func adapt(m *binary.Module) (*wasm.Module, *Decline) {
	switch mems := m.ImportedMems() + len(m.Memories); {
	case mems > 1:
		return nil, decline("multi-memory", "%d memories", mems)
	case len(m.Tags) > 0:
		return nil, decline("tag", "%d tags", len(m.Tags))
	case len(m.Funcs) == 0:
		return nil, decline("no function", "")
	}

	out := &wasm.Module{}
	// A table is static (ADR 0204): a funcref table the module defines, neither exported nor written
	// by any instruction once instantiation has filled it, since table.set, table.grow, table.fill,
	// table.copy, table.init and elem.drop are all outside the subset. So its contents are the ones
	// the interpreter's element segments left, and the instance reads them once into a shadow. Its
	// segments are the interpreter's to run, like the data segments.
	if len(m.Tables) > 0 {
		if len(m.Tables) > frontend.MaxIndirectTables || len(m.Types) > frontend.MaxIndirectTypes {
			return nil, decline("table", "%d tables over %d types", len(m.Tables), len(m.Types))
		}
		for i := range m.Tables {
			switch t := &m.Tables[i]; {
			case t.ElemType.WithNull(true) != binary.FuncRef:
				return nil, decline("table", "table %d holds %s", i, t.ElemType)
			case t.Limits.Addr64:
				return nil, decline("table64", "table %d", i)
			}
			out.TableSection = append(out.TableSection, wasm.Table{Type: wasm.ValueTypeFuncref})
		}
		for _, e := range m.Exports {
			if e.Kind == binary.ExternTable {
				return nil, decline("exported table", "table %d", e.Index)
			}
		}
	}
	var memLim *binary.Limits
	if len(m.Memories) == 1 {
		memLim = &m.Memories[0].Limits
	}
	// The imports the tier binds (ADR 0204): a function, which is called through the interpreter's
	// call path; a memory, which is bound as a defined one is, because the interpreter's instance
	// holds the exporter's own memory at its index 0; and an immutable global, which is copied by
	// value at instantiation as a defined one is. An imported global is not an import to the frontend,
	// and keeps its place at the front of the global index space. A memory is one only when it is
	// shared, and then whether the module defines it or imports it (below), so the adapted module's
	// import section holds functions and at most that one memory.
	var importedGlobals []wasm.Global
	for i := range m.Imports {
		im := &m.Imports[i]
		switch im.Kind {
		case binary.ExternFunc:
			// The spawn door is how a guest starts a thread, and it stays declined until each spawned
			// agent has its own module context (ADR 0207, H3).
			if im.Module == "burroughs" && im.Name == "spawn" {
				return nil, decline("spawn", "import %d", i)
			}
			out.ImportSection = append(out.ImportSection, wasm.Import{
				Type: wasm.ExternTypeFunc, DescFunc: im.Index, IndexPerType: out.ImportFunctionCount,
			})
			out.ImportFunctionCount++
		case binary.ExternMemory:
			memLim = &im.Memory.Limits
		case binary.ExternGlobal:
			if im.GlobalMutable {
				return nil, decline("imported mutable global", "import %d", i)
			}
			vt, ok := numType(im.GlobalType)
			if !ok {
				return nil, decline("value type", "import %d is %s", i, im.GlobalType)
			}
			importedGlobals = append(importedGlobals, wasm.Global{Type: wasm.GlobalType{ValType: vt}})
		case binary.ExternTable:
			return nil, decline("imported table", "import %d", i)
		case binary.ExternTag:
			return nil, decline("imported tag", "import %d", i)
		default:
			return nil, decline("import", "import %d is a %s", i, im.Kind)
		}
	}
	// One memory, 32-bit (ADR 0204). Its data segments are the interpreter's to run at instantiation,
	// before the tier sees the instance, so they need nothing here; memory.init and data.drop, the two
	// instructions that would read them later, are outside the subset.
	//
	// A shared memory, defined or imported, is presented to the frontend as an imported one (ADR 0207):
	// every agent's module context then names the memory's one binding, which the memory itself keeps
	// current, and compiled code reads its length with an atomic load before each access and never
	// caches it. An unshared memory is bound as a defined one, in each instance's own slots.
	if memLim != nil {
		if memLim.Addr64 {
			return nil, decline("memory64", "")
		}
		mem := &wasm.Memory{Min: uint32(memLim.Min), Max: uint32(memLim.Max), IsMaxEncoded: memLim.HasMax, IsShared: memLim.Shared}
		if memLim.Shared {
			out.ImportSection = append(out.ImportSection, wasm.Import{Type: wasm.ExternTypeMemory, DescMem: mem})
			out.ImportMemoryCount = 1
		} else {
			out.MemorySection = mem
		}
	}
	out.GlobalSection = importedGlobals
	for i := range m.Types {
		t := &m.Types[i]
		if t.Kind != binary.CompFunc || len(t.Supertypes) > 0 {
			return nil, decline("type", "type %d is %s or has a supertype", i, t.Kind)
		}
		// call_indirect compares the type IDs the instance holds, which are structural (typeIDs). For
		// a final type alone in its recursion group, with numeric values only, that is the
		// interpreter's own relation, match_deftype for a wasm callee and equality for a host one; a
		// grouped or open type is a different type from its structural twin, so a module with a table
		// keeps only the first kind.
		if len(m.Tables) > 0 && (t.RecLen != 1 || !t.Final) {
			return nil, decline("table type", "type %d is in a group of %d or is not final", i, t.RecLen)
		}
		ft := wasm.FunctionType{}
		for _, p := range t.Func.Params {
			vt, ok := numType(p)
			if !ok {
				return nil, decline("value type", "type %d takes %s", i, p)
			}
			ft.Params = append(ft.Params, vt)
		}
		for _, r := range t.Func.Results {
			vt, ok := numType(r)
			if !ok {
				return nil, decline("value type", "type %d returns %s", i, r)
			}
			ft.Results = append(ft.Results, vt)
		}
		ft.CacheNumInUint64()
		out.TypeSection = append(out.TypeSection, ft)
	}

	// A defined mutable global is the tier's own (ADR 0204): its value is copied into the module context
	// at instantiation, after the start function has run, and from then on only compiled code reads or
	// writes it, because every call into a compiled instance runs on its tier and nothing outside the
	// instance can name a global it does not export. So an exported one is declined, as is an imported
	// one above, since its storage is shared with another instance.
	exported := map[uint32]bool{}
	for _, e := range m.Exports {
		if e.Kind == binary.ExternGlobal {
			exported[e.Index] = true
		}
	}
	//
	// A spawned agent has its own copy of each of them (T-6, ADR 0089), and an instance can be spawned
	// on exactly when its memory is shared. Until each spawned agent has its own module context (ADR
	// 0207, H3), such an instance's mutable global is declined, since every agent would read one copy.
	shared := memLim != nil && memLim.Shared
	for i := range m.Globals {
		g := &m.Globals[i]
		idx := uint32(m.ImportedGlobals() + i)
		switch {
		case g.Mutable && exported[idx]:
			return nil, decline("exported mutable global", "global %d", idx)
		case g.Mutable && shared:
			return nil, decline("per-agent global", "global %d beside a shared memory", idx)
		}
		vt, ok := numType(g.Type)
		if !ok {
			return nil, decline("value type", "global %d is %s", i, g.Type)
		}
		out.GlobalSection = append(out.GlobalSection, wasm.Global{Type: wasm.GlobalType{ValType: vt, Mutable: g.Mutable}})
	}

	for i := range m.Funcs {
		f := &m.Funcs[i]
		for _, in := range f.Body {
			if !inSubset(in) {
				return nil, decline("instruction", "function %d uses opcode %#x (prefix %#x)", i, in.Op, in.Prefix)
			}
			// A tail call to an import would replace a compiled frame with the interpreter's, which
			// no slice has a witness for yet (ADR 0204).
			if in.Prefix == 0 && in.Op == 0x12 && in.Imm0 < uint64(out.ImportFunctionCount) {
				return nil, decline("return_call to an import", "function %d", i)
			}
		}
		out.FunctionSection = append(out.FunctionSection, f.TypeIndex)
	}

	code, d := codeBodies(m, len(m.Funcs))
	if d != nil {
		return nil, d
	}
	out.CodeSection = code
	return out, nil
}

// typeIDs gives each of m's types the ID a call_indirect compares: two types share one exactly when
// their parameter and result types are equal. adapt keeps a module with a table only when each of its
// types is final, alone in its recursion group and numeric, and for those that equality is the
// interpreter's own check (ADR 0204, the tables slice).
func typeIDs(m *binary.Module) []uint32 {
	ids := make([]uint32, len(m.Types))
	seen := make(map[string]uint32, len(m.Types))
	for i := range m.Types {
		f := &m.Types[i].Func
		key := fmt.Sprint(f.Params, f.Results)
		id, ok := seen[key]
		if !ok {
			id = uint32(len(seen))
			seen[key] = id
		}
		ids[i] = id
	}
	return ids
}

// numType maps a numeric value type; the first slice compiles no reference or vector.
func numType(t binary.ValType) (wasm.ValueType, bool) {
	switch t {
	case binary.I32:
		return wasm.ValueTypeI32, true
	case binary.I64:
		return wasm.ValueTypeI64, true
	case binary.F32:
		return wasm.ValueTypeF32, true
	case binary.F64:
		return wasm.ValueTypeF64, true
	}
	return 0, false
}

// inSubset is the tier's instruction set: the first slice's (ADR 0203), which is numeric
// instructions with their traps, locals, structured control, direct calls including return_call,
// drop and select, and global.get; the memory slice's (ADR 0204), which is every load and store,
// memory.size, memory.grow, memory.copy and memory.fill; the tables slice's, which is call_indirect;
// and the globals slice's, which is global.set; and the threads slice's, which is the whole 0xFE set
// (ADR 0207). memory.init, data.drop, the table instructions, return_call_indirect, reference calls,
// references, exceptions, SIMD, GC and stack switching are all outside it, and a module that uses one
// is declined whole. A memory instruction is validated against the module's one memory, so its index
// is 0.
func inSubset(in binary.Instr) bool {
	switch in.Prefix {
	case 0:
	case 0xFC:
		// the saturating truncations, then memory.copy and memory.fill
		return in.Op <= 0x07 || in.Op == 0x0A || in.Op == 0x0B
	case 0xFE:
		// notify, the two waits and the fence, then every atomic load, store, read-modify-write and
		// compare-exchange, which validation has already matched to an opcode the proposal defines
		return true
	default:
		return false
	}
	op := in.Op
	switch {
	case op <= 0x05: // unreachable, nop, block, loop, if, else
		return true
	case op >= 0x0B && op <= 0x11: // end, br, br_if, br_table, return, call, call_indirect
		return true
	case op == 0x12: // return_call
		return true
	case op >= 0x1A && op <= 0x1C: // drop, select, select t
		return true
	case op >= 0x20 && op <= 0x24: // local.get, local.set, local.tee, global.get, global.set
		return true
	case op >= 0x28 && op <= 0x40: // every load and store, memory.size, memory.grow
		return true
	case op >= 0x41 && op <= 0xC4: // the four consts, the MVP numeric set, and sign extension
		return true
	}
	return false
}

// usesAtomicRMW reports whether m uses an atomic read-modify-write or compare-exchange, the 0xFE
// opcodes 0x1E through 0x4E. arm64's backend emits each as a FEAT_LSE instruction with no fallback,
// so only such a module needs the feature (ADR 0207).
func usesAtomicRMW(m *binary.Module) bool {
	for i := range m.Funcs {
		for _, in := range m.Funcs[i].Body {
			if in.Prefix == 0xFE && in.Op >= 0x1E && in.Op <= 0x4E {
				return true
			}
		}
	}
	return false
}

// codeBodies reads the code section's raw payload, which the decoder keeps, into the frontend's
// per-function form: the locals flattened, and the body's bytes from its first instruction through
// its final end.
func codeBodies(m *binary.Module, n int) ([]wasm.Code, *Decline) {
	var payload []byte
	found := false
	for _, s := range m.Sections {
		if s.ID == binary.SectionCode {
			payload, found = s.Payload, true
		}
	}
	if !found {
		return nil, decline("code section", "absent")
	}
	r := bytes.NewReader(payload)
	count, _, err := leb128.DecodeUint32(r)
	if err != nil || int(count) != n {
		return nil, decline("code section", "count %d, want %d (%v)", count, n, err)
	}
	out := make([]wasm.Code, 0, n)
	for i := range n {
		size, _, err := leb128.DecodeUint32(r)
		if err != nil || int(size) > r.Len() {
			return nil, decline("code section", "body %d size: %v", i, err)
		}
		start := len(payload) - r.Len()
		body := payload[start : start+int(size)]
		if _, err = r.Seek(int64(size), 1); err != nil {
			return nil, decline("code section", "body %d: %v", i, err)
		}
		br := bytes.NewReader(body)
		groups, _, err := leb128.DecodeUint32(br)
		if err != nil {
			return nil, decline("code section", "body %d locals: %v", i, err)
		}
		var locals []wasm.ValueType
		total := 0
		for range groups {
			c, _, err := leb128.DecodeUint32(br)
			if err != nil {
				return nil, decline("code section", "body %d locals: %v", i, err)
			}
			if total += int(c); total > maxLocals {
				return nil, decline("locals", "body %d declares more than %d", i, maxLocals)
			}
			tb, err := br.ReadByte()
			if err != nil {
				return nil, decline("code section", "body %d locals: %v", i, err)
			}
			vt := wasm.ValueType(tb)
			switch vt {
			case wasm.ValueTypeI32, wasm.ValueTypeI64, wasm.ValueTypeF32, wasm.ValueTypeF64:
			default:
				return nil, decline("value type", "body %d declares a local of type %#x", i, tb)
			}
			for range c {
				locals = append(locals, vt)
			}
		}
		off := len(body) - br.Len()
		out = append(out, wasm.Code{
			LocalTypes:              locals,
			Body:                    body[off:],
			BodyOffsetInCodeSection: uint64(start + off),
		})
	}
	return out, nil
}
