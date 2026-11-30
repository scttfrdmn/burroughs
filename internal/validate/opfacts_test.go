// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package validate

import (
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// TestTheSignatureTableAgreesWithTheDerivationItReplaced is ADR 0142's equivalence proof: `opTable`
// answers what main's per-instruction derivation answered, for every opcode, under every module
// shape and memarg that changes the answer.
//
// # The oracle is main's code, not the builder's
//
// The functions named `old…` below are main's at 02ac9e35, copied verbatim with their comments
// removed and their names prefixed: `signature`, `checkMemop`, `checkAlignment`, `naturalWidth`,
// `atomicAccess`, `numericTypeBits`, `addrTypeAt` (with its walk of Imports, not the module's counts),
// `memoryIndexOp`, `opMnemonic`, `numType`, `conversionSource` and the three operator classes. The
// builder calls the live copies of the parsers, so a test comparing the table with *them* would pass
// a defect introduced in both at once. The oracle is frozen, so a later change to the derivation fails
// here until that change updates the oracle or retires it (ADR 0142's named limit).
//
// Only the rendering helpers are shared with the code under test: `mnemonic`, `errNoSignature` and
// the sentinels. They are unchanged by ADR 0142, and the error text both sides produce must match.
//
// # The domain
//
//   - **Every prefix byte, and every opcode from 0 to 0x1ff**, past the widest region's end (0xfd's
//     0x113). A pair neither table names is checked once, against the first module and the first
//     immediates, since neither changes a decline.
//   - **Every named row or memarg row** under six module shapes: no memory, a 32-bit memory, a
//     64-bit one, an imported 64-bit memory before a defined 32-bit one (decoded, so its count comes
//     from the cache), the same as a struct literal (so it comes from the walk), and a shared memory.
//   - **Each of those under 54 immediates:** Imm0 of 0, 1 and 2^32 (an offset for a memarg row, a
//     memory index for `memory.size` and `memory.grow`), memory index 0, 1 and 2, and alignment
//     exponents 0 to 5, which under-align, align and over-align every natural width from 1 to 16
//     bytes.
//   - **checkMemop is compared under both spellings main passed it**, the dotted one `signature`
//     used and the table's one `vecSignature` and `atomicSignature` used, since main's answer could
//     have depended on which.
//
// NEUTER, run: see `deriveForm`'s eqz arm (sig.go) for a corrupted entry, and what failed with it.
func TestTheSignatureTableAgreesWithTheDerivationItReplaced(t *testing.T) {
	mem64 := func(f *binary.Features) { f.Memory64 = true }
	mods := []struct {
		name string
		m    *binary.Module
	}{
		{"no memory", decodedModule(t, `(module)`, nil)},
		{"memory32", decodedModule(t, `(module (memory 1))`, nil)},
		{"memory64", decodedModule(t, `(module (memory i64 1))`, mem64)},
		{"imported memory64 then memory32", decodedModule(t,
			`(module (import "m" "f" (func)) (import "m" "mem" (memory i64 1)) (memory 1))`, mem64)},
		{"the same, as a literal", &binary.Module{
			Imports: []binary.Import{
				{Kind: binary.ExternFunc},
				{Kind: binary.ExternMemory, Memory: binary.Memory{Limits: binary.Limits{Addr64: true}}},
			},
			Memories: []binary.Memory{{}},
		}},
		{"shared memory", decodedModule(t, `(module (memory 1 1 shared))`, nil)},
	}
	if got := mods[3].m.ImportedMems(); got != 1 {
		t.Fatalf("the imported-memory shape counts %d memory imports, want 1", got)
	}

	type imms struct{ imm0, imm1 uint64 }
	var grid []imms
	for _, imm0 := range []uint64{0, 1, 1 << 32} {
		for memIdx := range uint64(3) {
			for alignExp := range uint32(6) {
				grid = append(grid, imms{imm0, binary.StageMemarg(memIdx, alignExp)})
			}
		}
	}

	var (
		compared, rows, declines, memargRows int
		forms                                = map[sigForm]int{}
		regions                              = map[byte]bool{}
	)
	for p := range 256 {
		prefix := byte(p)
		for op := range uint32(0x200) {
			base := binary.Instr{Prefix: prefix, Op: op}
			name, named := oldOpMnemonic(base)
			memarg := binary.HasMemarg(prefix, op)
			f := factsOf(base)

			// The row's facts directly, before any module is asked.
			if f.memarg != memarg {
				t.Errorf("%#02x %#02x: the table's memarg is %v, binary.HasMemarg %v", prefix, op, f.memarg, memarg)
			}
			if memarg {
				memargRows++
				natural, ok := oldNaturalWidth(name)
				if f.natural != natural || f.widthOK != ok {
					t.Errorf("%s: the table's natural width is %d, %v, main's %d, %v", name, f.natural, f.widthOK, natural, ok)
				}
				if atomic := oldAtomicAccess(name); f.atomic != atomic {
					t.Errorf("%s: the table's atomic mode is %v, main's %v", name, f.atomic, atomic)
				}
			}

			shapes, immediates := mods, grid
			if !named && !memarg {
				shapes, immediates = mods[:1], grid[:1]
				declines++
			} else {
				rows++
				regions[prefix] = true
				forms[f.form]++
			}
			for _, mod := range shapes {
				for _, g := range immediates {
					in := base
					in.Imm0, in.Imm1 = g.imm0, g.imm1

					gotSig, gotErr := signature(mod.m, in)
					wantSig, wantErr := oldSignature(mod.m, in)
					compared++
					if !reflect.DeepEqual(gotSig, wantSig) || !sameError(gotErr, wantErr) {
						t.Errorf("%s on %s (%#02x %#02x, imm0 %#x, imm1 %#x): signature = %+v, %v; main's = %+v, %v",
							mnemonic(in), mod.name, prefix, op, in.Imm0, in.Imm1, gotSig, gotErr, wantSig, wantErr)
					}
					if !memarg {
						continue
					}
					gotAddr, gotErr := checkMemop(mod.m, in)
					for _, spelling := range []string{name, strings.ReplaceAll(name, "_", ".")} {
						wantAddr, wantErr := oldCheckMemop(mod.m, in, spelling)
						if gotAddr != wantAddr || !sameError(gotErr, wantErr) {
							t.Errorf("%s on %s (imm0 %#x, imm1 %#x): checkMemop = %v, %v; main's, given %q, = %v, %v",
								name, mod.name, in.Imm0, in.Imm1, gotAddr, gotErr, spelling, wantAddr, wantErr)
						}
					}
				}
			}
			if t.Failed() && compared > 1000 {
				t.FailNow()
			}
		}
	}

	// Vacuity. The comparison is universally quantified, so an empty or collapsed domain passes it
	// while asserting nothing. These are floors on figures fixed by the committed opcode tables.
	for _, p := range []byte{0x00, 0xfb, 0xfc, 0xfd, 0xfe} {
		if !regions[p] {
			t.Errorf("no named row under prefix %#02x was compared", p)
		}
	}
	if forms[formFixed] < 120 || forms[formMemarg] < 20 || forms[formMemorySize] != 1 || forms[formMemoryGrow] != 1 {
		t.Errorf("the table's forms over the named rows are %v: fewer fixed or memarg rows than the "+
			"single-byte numeric space holds, or not exactly one memory.size and one memory.grow", forms)
	}
	if memargRows < 100 {
		t.Errorf("%d memarg rows compared, want at least the 111 binary.HasMemarg counted when this was written", memargRows)
	}
	t.Logf("%d comparisons over %d named or memarg rows (forms %v; %d memarg rows) and %d undefined pairs",
		compared, rows, forms, memargRows, declines)
}

// sameError is equality of what a caller can observe: both nil, or the same text and the same
// answer to errors.Is for every sentinel these paths wrap.
func sameError(a, b error) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if a.Error() != b.Error() {
		return false
	}
	for _, s := range []error{
		ErrUnsupported, ErrUnknownMemory, ErrAlignmentTooLarge, ErrAtomicAlignment,
		ErrOffsetOutOfRange, errNoNaturalWidth,
	} {
		if errors.Is(a, s) != errors.Is(b, s) {
			return false
		}
	}
	return true
}

// TestASignatureIsStoredOnceAndNotAllocatedPerInstruction is the table's cost claim, asked of the
// allocator: a fixed-form signature and a load's signature allocate nothing, where main's derivation
// allocated both slices for every instruction it typed.
func TestASignatureIsStoredOnceAndNotAllocatedPerInstruction(t *testing.T) {
	m := &binary.Module{Memories: []binary.Memory{{}}}
	add := binary.Instr{Op: 0x6a}                                  // i32.add
	load := binary.Instr{Op: 0x28, Imm1: binary.StageMemarg(0, 2)} // i32.load align=4
	for _, in := range []binary.Instr{add, load} {
		if name, _ := binary.OpMnemonic(in.Op); name != map[uint32]string{0x6a: "i32_add", 0x28: "i32_load"}[in.Op] {
			t.Fatalf("opcode %#02x is %q in the authority's table, not the row this test names", in.Op, name)
		}
		if n := testing.AllocsPerRun(100, func() {
			if _, err := signature(m, in); err != nil {
				t.Fatal(err)
			}
		}); n != 0 {
			t.Errorf("%s: signature allocates %.0f times per call, want 0", mnemonic(in), n)
		}
	}
}

// The oracle: main's derivation at 02ac9e35, verbatim, comments removed and names prefixed.

func oldSignature(m *binary.Module, in binary.Instr) (sig, error) {
	name, ok := oldOpMnemonic(in)
	if !ok {
		return sig{}, errNoSignature(in)
	}

	name = strings.ReplaceAll(name, "_", ".")

	prefix, rest, found := strings.Cut(name, ".")
	if !found {
		return sig{}, errNoSignature(in)
	}

	if prefix == "memory" && (rest == "size" || rest == "grow") {
		return oldMemoryIndexOp(m, in, rest == "grow")
	}

	t, ok := oldNumType(prefix)
	if !ok {
		return sig{}, errNoSignature(in)
	}

	switch {
	case rest == "const":
		return sig{results: []binary.ValType{t}}, nil

	case rest == "eqz":
		return sig{params: []binary.ValType{t}, results: []binary.ValType{binary.I32}}, nil

	case oldUnaryOps[rest]:
		return sig{params: []binary.ValType{t}, results: []binary.ValType{t}}, nil

	case oldBinaryOps[rest]:
		return sig{params: []binary.ValType{t, t}, results: []binary.ValType{t}}, nil

	case oldCompareOps[rest]:
		return sig{params: []binary.ValType{t, t}, results: []binary.ValType{binary.I32}}, nil

	case strings.HasPrefix(rest, "load"):
		addr, err := oldCheckMemop(m, in, name)
		if err != nil {
			return sig{}, err
		}
		return sig{params: []binary.ValType{addr}, results: []binary.ValType{t}}, nil

	case strings.HasPrefix(rest, "store"):
		addr, err := oldCheckMemop(m, in, name)
		if err != nil {
			return sig{}, err
		}
		return sig{params: []binary.ValType{addr, t}}, nil
	}

	if src, ok := oldConversionSource(rest); ok {
		return sig{params: []binary.ValType{src}, results: []binary.ValType{t}}, nil
	}

	return sig{}, errNoSignature(in)
}

func oldOpMnemonic(in binary.Instr) (string, bool) {
	if in.Prefix != 0 {
		name, _, ok := binary.PrefixedOp(in.Prefix, in.Op)
		return name, ok && name != ""
	}
	return binary.OpMnemonic(in.Op)
}

func oldNumType(s string) (binary.ValType, bool) {
	switch s {
	case "i32":
		return binary.I32, true
	case "i64":
		return binary.I64, true
	case "f32":
		return binary.F32, true
	case "f64":
		return binary.F64, true
	}
	return binary.ValType{}, false
}

func oldConversionSource(rest string) (binary.ValType, bool) {
	parts := strings.Split(rest, ".")
	if len(parts) < 2 {
		return binary.ValType{}, false
	}
	if last := parts[len(parts)-1]; last == "s" || last == "u" {
		parts = parts[:len(parts)-1]
	}
	if len(parts) < 2 {
		return binary.ValType{}, false
	}
	return oldNumType(parts[len(parts)-1])
}

func oldAddrTypeAt(m *binary.Module, idx uint32) (binary.ValType, error) {
	imported := 0
	for _, im := range m.Imports {
		if im.Kind == binary.ExternMemory {
			imported++
		}
	}
	if int(idx) < imported {
		n := 0
		for i := range m.Imports {
			if m.Imports[i].Kind != binary.ExternMemory {
				continue
			}
			if n == int(idx) {
				return oldAddrTypeOf(m.Imports[i].Memory), nil
			}
			n++
		}
	}
	if defined := int(idx) - imported; defined >= 0 && defined < len(m.Memories) {
		return oldAddrTypeOf(m.Memories[defined]), nil
	}
	if total := imported + len(m.Memories); total > 0 {
		return binary.ValType{}, fmt.Errorf("%w %d (module declares %d)", ErrUnknownMemory, idx, total)
	}
	return binary.ValType{}, fmt.Errorf("%w %d (module declares no memory)", ErrUnknownMemory, idx)
}

func oldAddrTypeOf(mem binary.Memory) binary.ValType {
	if mem.Limits.Addr64 {
		return binary.I64
	}
	return binary.I32
}

var (
	oldUnaryOps = map[string]bool{
		"clz": true, "ctz": true, "popcnt": true,
		"extend8.s": true, "extend16.s": true, "extend32.s": true,
		"abs": true, "neg": true, "sqrt": true, "ceil": true, "floor": true,
		"trunc": true, "nearest": true,
	}

	oldBinaryOps = map[string]bool{
		"add": true, "sub": true, "mul": true,
		"div.s": true, "div.u": true, "rem.s": true, "rem.u": true,
		"and": true, "or": true, "xor": true,
		"shl": true, "shr.s": true, "shr.u": true, "rotl": true, "rotr": true,
		"div": true, "min": true, "max": true, "copysign": true,
	}

	oldCompareOps = map[string]bool{
		"eq": true, "ne": true,
		"lt.s": true, "lt.u": true, "gt.s": true, "gt.u": true,
		"le.s": true, "le.u": true, "ge.s": true, "ge.u": true,
		"lt": true, "gt": true, "le": true, "ge": true,
	}
)

func oldMemoryIndexOp(m *binary.Module, in binary.Instr, grow bool) (sig, error) {
	at, err := oldAddrTypeAt(m, uint32(in.Imm0))
	if err != nil {
		return sig{}, err
	}
	if grow {
		return sig{params: []binary.ValType{at}, results: []binary.ValType{at}}, nil
	}
	return sig{results: []binary.ValType{at}}, nil
}

func oldCheckMemop(m *binary.Module, in binary.Instr, name string) (binary.ValType, error) {
	var offset uint64
	var memIdx uint32
	if binary.HasMemarg(in.Prefix, in.Op) {
		offset, memIdx, _ = binary.Memarg(in.Imm0, in.Imm1)
	}
	addr, err := oldAddrTypeAt(m, memIdx)
	if err != nil {
		return binary.ValType{}, err
	}
	if err := oldCheckAlignment(in, name); err != nil {
		return binary.ValType{}, err
	}
	if err := oldCheckOffset(in, addr, offset); err != nil {
		return binary.ValType{}, err
	}
	return addr, nil
}

func oldCheckOffset(in binary.Instr, addr binary.ValType, offset uint64) error {
	if addr != binary.I32 {
		return nil
	}
	if offset >= 1<<32 {
		return fmt.Errorf("%w: %s offset %d does not fit a 32-bit address space",
			ErrOffsetOutOfRange, mnemonic(in), offset)
	}
	return nil
}

func oldCheckAlignment(in binary.Instr, name string) error {
	if !binary.HasMemarg(in.Prefix, in.Op) {
		return nil
	}
	natural, ok := oldNaturalWidth(name)
	if !ok {
		return fmt.Errorf("%w: %s (%#02x %#02x)", errNoNaturalWidth, name, in.Prefix, in.Op)
	}
	_, _, alignExp := binary.Memarg(in.Imm0, in.Imm1)
	if oldAtomicAccess(name) {
		if uint64(1)<<alignExp != natural {
			return fmt.Errorf("%w: %s aligns to %d bytes, natural is %d",
				ErrAtomicAlignment, mnemonic(in), uint64(1)<<alignExp, natural)
		}
		return nil
	}
	if uint64(1)<<alignExp > natural {
		return fmt.Errorf("%w: %s aligns to %d bytes, natural is %d",
			ErrAlignmentTooLarge, mnemonic(in), uint64(1)<<alignExp, natural)
	}
	return nil
}

func oldAtomicAccess(name string) bool {
	for _, part := range strings.FieldsFunc(name, func(r rune) bool { return r == '_' || r == '.' }) {
		if part == "atomic" {
			return true
		}
	}
	return false
}

func oldNaturalWidth(name string) (uint64, bool) {
	name = strings.ReplaceAll(name, "_", ".")
	prefix, rest, found := strings.Cut(name, ".")
	if !found {
		return 0, false
	}

	rest = strings.TrimSuffix(strings.TrimSuffix(rest, ".s"), ".u")
	for _, suffix := range []string{".zero", ".splat", ".lane"} {
		rest = strings.TrimSuffix(rest, suffix)
	}

	rest = strings.TrimPrefix(rest, "atomic.")

	var op string
	switch {
	case strings.HasPrefix(rest, "load"):
		op = strings.TrimPrefix(rest, "load")
	case strings.HasPrefix(rest, "store"):
		op = strings.TrimPrefix(rest, "store")
	case strings.HasPrefix(rest, "rmw"):
		op = strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(rest, "rmw"), ".cmpxchg"), ".u")
	case prefix == "memory" && rest == "notify":
		return 4, true
	case prefix == "memory" && strings.HasPrefix(rest, "wait"):
		bits, ok := oldNumericTypeBits("i" + strings.TrimPrefix(rest, "wait"))
		return bits / 8, ok
	default:
		return 0, false
	}

	if op == "" {
		if prefix == "v128" {
			return 16, true
		}
		bits, ok := oldNumericTypeBits(prefix)
		return bits / 8, ok
	}

	lo, hi, isProduct := strings.Cut(op, "x")
	n, err := strconv.ParseUint(lo, 10, 32)
	if err != nil || n == 0 {
		return 0, false
	}
	bits := n
	if isProduct {
		m, err := strconv.ParseUint(hi, 10, 32)
		if err != nil || m == 0 {
			return 0, false
		}
		bits = n * m
	}
	if bits%8 != 0 {
		return 0, false
	}
	return bits / 8, true
}

func oldNumericTypeBits(prefix string) (uint64, bool) {
	switch prefix {
	case "i32", "f32":
		return 32, true
	case "i64", "f64":
		return 64, true
	}
	return 0, false
}
