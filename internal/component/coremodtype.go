// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"fmt"

	bin "github.com/scttfrdmn/burroughs/internal/binary"
)

// A `core:moduletype` (0x50), decoded as far as ADR 0177's V2 rules need and validated as it is read
// (core-modules.wast: *"module types are internally validated: index bounds, duplicate export names and core
// limits"*, and *"duplicate two-level core import names are forbidden (in both concrete modules and module
// types)"*).
//
// # The same conservatism as coretype.go
//
// Binary.md's grammar is `0x50 md*:vec(<core:moduledecl>)`, with a declaration being an import (0x00), a core type
// (0x01), an outer alias (0x02) or an export (0x03). What is decoded is every declaration whose parts are the simple
// forms: a plain function type of single-byte value types, a single-byte reference or value type, and the limits of
// MVP, memory64 and threads. **The first part that is anything else stops the decode**, and the module type, with
// every later entry of its section, is opaque, as coretype.go's entries are: counted, never judged. So a rule here
// rejects only what it read, and an unmodeled form loads as it did before.

// errOpaque is a module type's decode meeting a form it does not decode, or bytes it cannot read: the module type
// and the rest of its section are opaque, and nothing is rejected. It never leaves this file's callers.
var errOpaque = errors.New("component: a core module type this decoder does not read")

// CoreModuleType is a decoded module type's imports and exports, in declaration order: what an instantiation
// argument's core module is judged against (ADR 0177's V3, matchCoreModule).
type CoreModuleType struct {
	Imports []CoreModuleImport
	Exports []CoreModuleExport
}

// CoreModuleImport is one import of a module type, or of a core module read as one (coreModuleTypeOf).
type CoreModuleImport struct {
	Module, Name string
	Desc         CoreExtern
}

// CoreModuleExport is one export of a module type, or of a core module read as one.
type CoreModuleExport struct {
	Name string
	Desc CoreExtern
}

// CoreExtern is a core extern type, as far as V3's subtyping reads it. A part that was not read is its zero: a
// function or tag type reached through an outer alias has no Sig, and a value or reference type the decoder does not
// hold as one byte is 0. matchCoreExtern judges only the parts both sides hold (ADR 0177 rule 6).
type CoreExtern struct {
	Kind bin.ExternKind
	Sig  *CoreFuncSig // func, tag
	Elem byte         // table: its reference type
	Lim  coreLim      // table, memory
	Val  byte         // global: its value type
	Mut  bool         // global
}

// coreLim is a table's or memory's limits.
type coreLim struct {
	Min, Max             uint64
	HasMax, Shared, Is64 bool
}

// coreModuleType reads a module type after its 0x50 and validates it. errOpaque leaves the reader mid-entry, so the
// caller stops decoding the section, and returns no type. Any other error is a validation rejection of what was read.
func (r *reader) coreModuleType() (*CoreModuleType, error) {
	n, err := r.u32()
	if err != nil {
		return nil, errOpaque
	}
	var types []*CoreFuncSig // the module type's own type space; nil for an entry an outer alias introduces
	imports := map[[2]string]bool{}
	exports := map[string]bool{}
	mt := &CoreModuleType{}
	for range n {
		disc, err := r.byte()
		if err != nil {
			return nil, errOpaque
		}
		switch disc {
		case 0x00: // core:import
			mod, err1 := r.coreName()
			name, err2 := r.coreName()
			if err1 != nil || err2 != nil {
				return nil, errOpaque
			}
			desc, err := r.coreExternDesc(types)
			if err != nil {
				return nil, err
			}
			// NEUTER, run: skip this check, and the lane's core-modules rows 102 and 110 fail.
			k := [2]string{mod, name}
			if imports[k] {
				return nil, invalidf("duplicate import name `%s:%s`", mod, name)
			}
			imports[k] = true
			mt.Imports = append(mt.Imports, CoreModuleImport{Module: mod, Name: name, Desc: desc})
		case 0x01: // core:type
			sig, ok, err := r.coreFuncSig()
			if !ok || err != nil {
				return nil, errOpaque
			}
			types = append(types, sig)
		case 0x02: // core:alias, an outer alias of a type
			sort, err1 := r.byte()
			target, err2 := r.byte()
			_, err3 := r.u32()
			_, err4 := r.u32()
			if err1 != nil || err2 != nil || err3 != nil || err4 != nil || CoreSort(sort) != CoreSortType || target != 0x01 {
				return nil, errOpaque
			}
			types = append(types, nil)
		case 0x03: // core:exportdecl
			name, err := r.coreName()
			if err != nil {
				return nil, errOpaque
			}
			desc, err := r.coreExternDesc(types)
			if err != nil {
				return nil, err
			}
			// NEUTER, run: skip this check, and the lane's core-modules row 43 fails.
			if exports[name] {
				return nil, invalidf("export name `%s` already defined", name)
			}
			exports[name] = true
			mt.Exports = append(mt.Exports, CoreModuleExport{Name: name, Desc: desc})
		default:
			return nil, errOpaque
		}
	}
	return mt, nil
}

// coreExternDesc reads a module type's import or export descriptor (a `core:externtype`) and validates it against
// the module type's type space: a function's or tag's type index in bounds, and a memory's or table's limits within
// the core spec's.
func (r *reader) coreExternDesc(types []*CoreFuncSig) (CoreExtern, error) {
	kind, err := r.byte()
	if err != nil {
		return CoreExtern{}, errOpaque
	}
	d := CoreExtern{Kind: bin.ExternKind(kind)}
	switch kind {
	case 0x00: // func typeidx
		idx, ierr := r.u32()
		if ierr != nil {
			return CoreExtern{}, errOpaque
		}
		// NEUTER, run: skip this check, and the lane's core-modules row 36 fails.
		if idx >= uint32(len(types)) {
			return CoreExtern{}, invalidf("type index out of bounds: %d, in a module type of %d types", idx, len(types))
		}
		d.Sig = types[idx]
	case 0x01: // table: reftype, limits
		rt, rerr := r.byte()
		if rerr != nil || rt != 0x70 && rt != 0x6F {
			return CoreExtern{}, errOpaque
		}
		d.Elem = rt
		d.Lim, err = r.coreLimits(false)
		return d, err
	case 0x02: // memory: limits
		d.Lim, err = r.coreLimits(true)
		return d, err
	case 0x03: // global: valtype, mut
		vt, err1 := r.byte()
		mut, err2 := r.byte()
		if err1 != nil || err2 != nil || !singleByteValType(vt) || mut > 1 {
			return CoreExtern{}, errOpaque
		}
		d.Val, d.Mut = vt, mut == 1
	case 0x04: // tag: 0x00 typeidx
		attr, err1 := r.byte()
		idx, err2 := r.u32()
		if err1 != nil || err2 != nil || attr != 0x00 {
			return CoreExtern{}, errOpaque
		}
		// NEUTER, run: skip this check, and TestAModuleTypesRulesAreJudgedOnlyWhereItWasRead's tag case fails. No
		// lane row reaches it.
		if idx >= uint32(len(types)) {
			return CoreExtern{}, invalidf("type index out of bounds: %d, in a module type of %d types", idx, len(types))
		}
		d.Sig = types[idx]
	default:
		return CoreExtern{}, errOpaque
	}
	return d, nil
}

// maxPages32 and maxPages64 are the core spec's memory size bounds in 64 KiB pages: 4 GiB for a 32-bit memory and
// 2^48 pages for a 64-bit one (memory64).
const (
	maxPages32 = 1 << 16
	maxPages64 = 1 << 48
)

// coreLimits reads a table's or memory's limits (flags 0x00 to 0x07: a maximum, shared, and the 64-bit index) and
// validates them: the minimum no greater than the maximum, and a memory's within its page bound. A shared memory's
// rules are the threads proposal's, and are not judged here.
func (r *reader) coreLimits(memory bool) (coreLim, error) {
	flags, err := r.byte()
	if err != nil || flags > 0x07 {
		return coreLim{}, errOpaque
	}
	lim := coreLim{HasMax: flags&0x01 != 0, Shared: flags&0x02 != 0, Is64: flags&0x04 != 0}
	read := func() (uint64, error) {
		if lim.Is64 {
			return r.u64()
		}
		v, rerr := r.u32()
		return uint64(v), rerr
	}
	if lim.Min, err = read(); err != nil {
		return coreLim{}, errOpaque
	}
	lim.Max = lim.Min
	if lim.HasMax {
		if lim.Max, err = read(); err != nil {
			return coreLim{}, errOpaque
		}
	}
	if memory {
		bound, words := uint64(maxPages32), "65536 pages (4GiB)"
		if lim.Is64 {
			bound, words = maxPages64, "2**48 pages"
		}
		// NEUTER, run: skip this check, and the lane's core-modules row 51 fails.
		if lim.Min > bound || lim.Max > bound {
			return coreLim{}, invalidf("memory size must be at most %s", words)
		}
	}
	// NEUTER, run: skip this check, and TestAModuleTypesRulesAreJudgedOnlyWhereItWasRead's memory and table cases
	// fail. No lane row reaches it.
	if lim.HasMax && lim.Min > lim.Max {
		return coreLim{}, invalidf("size minimum must not be greater than maximum")
	}
	if !lim.HasMax {
		lim.Max = 0
	}
	return lim, nil
}

// u64 reads an unsigned LEB128 in at most ten bytes, a memory64 limit's encoding.
func (r *reader) u64() (uint64, error) {
	var result uint64
	var shift uint
	for i := range 10 {
		b, err := r.byte()
		if err != nil {
			return 0, err
		}
		if i == 9 && b&0xfe != 0 {
			return 0, fmt.Errorf("u64 LEB128 overflows 64 bits")
		}
		result |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			return result, nil
		}
		shift += 7
	}
	return 0, fmt.Errorf("u64 LEB128 unterminated")
}
