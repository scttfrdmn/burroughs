// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package validate

import "github.com/scttfrdmn/burroughs/internal/binary"

// The per-opcode table, ADR 0142.
//
// Everything `signature` and `checkMemop` derive from an instruction's mnemonic is a fact about the
// opcode, and the same for every occurrence of it in every module. Until ADR 0142 both derived it per
// instruction: a map lookup for the name, `strings.ReplaceAll`, `strings.Cut`, string-keyed operator
// classes, `strings.FieldsFunc` for the atomic mode and two `binary.HasMemarg` lookups, plus a fresh
// `sig` allocated each time. R1 measured `signature` at 40.4% of a `p3svc` pool instance's samples on
// janus (#1423).
//
// So the derivation runs once per row, at package init, and its answers are stored here. **The
// derivation is the one that was there.** `deriveForm` is `signature`'s parse with the module taken
// out, and `naturalWidth` and `atomicAccess` are `checkAlignment`'s. The table is therefore derived
// rather than transcribed, for `sig.go`'s reason: a transcribed row can be wrong in the direction the
// board scores green (contract §9 G-3). A package-init table also needs no synchronisation on a path
// that runs on whichever goroutine loads a module (ADR 0142's Option 4).
//
// `TestTheSignatureTableAgreesWithTheDerivationItReplaced` keeps main's per-instruction derivation as
// its oracle and compares the two, error text included, over every prefix byte and every opcode up
// to 0x1ff.

// sigForm is the shape of an opcode's signature rule: what `signature` still has to ask the module.
type sigForm uint8

const (
	// formDecline is no rule: the zero value, and `signature`'s ErrUnsupported decline.
	formDecline sigForm = iota
	// formFixed is a signature no module fact changes.
	formFixed
	// formMemarg is a load or a store: `checkMemop`, then the stored signature at the address type it
	// returns.
	formMemarg
	// formMemorySize and formMemoryGrow are `memory.size` and `memory.grow`, typed by the memory they
	// name (`memoryIndexOp`).
	formMemorySize
	formMemoryGrow
)

// opFacts is what this package knows about one opcode before it meets a module.
type opFacts struct {
	// sigs is the opcode's signature at each address type, indexed by addrSlot. The two are the same
	// signature for formFixed. Nil for every other form except formMemarg.
	sigs *[2]sig

	// natural is the row's natural width in bytes, `naturalWidth`'s answer, meaningful when widthOK.
	natural uint64

	form sigForm

	// memarg is `binary.HasMemarg` for the row: whether its immediates carry a memarg, and so
	// whether `checkAlignment` applies.
	memarg bool

	// widthOK is false for a memarg row `naturalWidth` cannot read. `TestEveryMemargRowHasANaturalWidth`
	// holds that no such row exists, and `checkAlignment` reports `errNoNaturalWidth` for one.
	widthOK bool

	// atomic is `atomicAccess` for a memarg row: alignment is checked in the threads pin's Atomic
	// mode, equal to natural rather than at most natural.
	atomic bool
}

// opTable is opFacts for every row the authority's tables define, indexed by prefix byte and then
// by opcode. Prefix 0 is the single-byte table.
var opTable = buildOpTable()

// noFacts is the answer for an opcode past the end of its region, or under a prefix that is no
// region: no signature and no memarg, which is the derivation's answer for a row with no name.
var noFacts opFacts

// factsOf is the row for one instruction. The pointer is into the table, which nothing writes after
// init.
func factsOf(in binary.Instr) *opFacts {
	region := opTable[in.Prefix]
	if uint64(in.Op) < uint64(len(region)) {
		return &region[in.Op]
	}
	return &noFacts
}

// buildOpTable runs the derivation once per row.
//
// **The domain is the authority's, read rather than listed.** The single-byte region is every byte
// `opMnemonic` is asked about, as `signature` asked it. The prefixed regions are every prefix byte
// for which `binary.PrefixedRegionOpcodes` answers, not today's four. That is `binary.HasMemarg`'s
// lesson: its region list was a four-arm switch when the 0xfe region landed, and it answered false for
// all 66 atomic accesses. A hole in a region stays the zero entry, which declines, as a row with no
// name did.
func buildOpTable() *[256][]opFacts {
	var t [256][]opFacts
	plain := make([]opFacts, 0x100)
	for op := range uint32(0x100) {
		plain[op] = deriveFacts(binary.Instr{Op: op})
	}
	t[0] = plain
	for p := range t {
		prefix := byte(p)
		ops := binary.PrefixedRegionOpcodes(prefix)
		if prefix == 0 || len(ops) == 0 {
			continue
		}
		region := make([]opFacts, ops[len(ops)-1]+1)
		for _, op := range ops {
			region[op] = deriveFacts(binary.Instr{Prefix: prefix, Op: op})
		}
		t[p] = region
	}
	return &t
}

// deriveFacts is one row's derivation: `signature`'s first step (`opMnemonic`) and its parse
// (`deriveForm`), and `checkAlignment`'s two parses (`naturalWidth`, `atomicAccess`) over the
// `binary.HasMemarg` domain it applied them to.
func deriveFacts(in binary.Instr) opFacts {
	f := opFacts{memarg: binary.HasMemarg(in.Prefix, in.Op)}
	name, named := opMnemonic(in)
	if named {
		f.form, f.sigs = deriveForm(name)
	}
	if f.memarg {
		f.natural, f.widthOK = naturalWidth(name)
		f.atomic = atomicAccess(name)
	}
	return f
}
