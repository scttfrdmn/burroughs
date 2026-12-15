// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"fmt"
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

// coreModuleType reads a module type after its 0x50 and validates it. errOpaque leaves the reader mid-entry, so the
// caller stops decoding the section. Any other error is a validation rejection of what was read.
func (r *reader) coreModuleType() error {
	n, err := r.u32()
	if err != nil {
		return errOpaque
	}
	var types uint32 // the module type's own type space
	imports := map[[2]string]bool{}
	exports := map[string]bool{}
	for range n {
		disc, err := r.byte()
		if err != nil {
			return errOpaque
		}
		switch disc {
		case 0x00: // core:import
			mod, err1 := r.coreName()
			name, err2 := r.coreName()
			if err1 != nil || err2 != nil {
				return errOpaque
			}
			if err := r.coreExternDesc(types); err != nil {
				return err
			}
			// NEUTER, run: skip this check, and the lane's core-modules rows 102 and 110 fail.
			k := [2]string{mod, name}
			if imports[k] {
				return invalidf("duplicate import name `%s:%s`", mod, name)
			}
			imports[k] = true
		case 0x01: // core:type
			if _, ok, err := r.coreFuncSig(); !ok || err != nil {
				return errOpaque
			}
			types++
		case 0x02: // core:alias, an outer alias of a type
			sort, err1 := r.byte()
			target, err2 := r.byte()
			_, err3 := r.u32()
			_, err4 := r.u32()
			if err1 != nil || err2 != nil || err3 != nil || err4 != nil || CoreSort(sort) != CoreSortType || target != 0x01 {
				return errOpaque
			}
			types++
		case 0x03: // core:exportdecl
			name, err := r.coreName()
			if err != nil {
				return errOpaque
			}
			if err := r.coreExternDesc(types); err != nil {
				return err
			}
			// NEUTER, run: skip this check, and the lane's core-modules row 43 fails.
			if exports[name] {
				return invalidf("export name `%s` already defined", name)
			}
			exports[name] = true
		default:
			return errOpaque
		}
	}
	return nil
}

// coreExternDesc reads a module type's import or export descriptor (a `core:externtype`) and validates it against
// the module type's types-long type space: a function's or tag's type index in bounds, and a memory's or table's
// limits within the core spec's.
func (r *reader) coreExternDesc(types uint32) error {
	kind, err := r.byte()
	if err != nil {
		return errOpaque
	}
	switch kind {
	case 0x00: // func typeidx
		idx, err := r.u32()
		if err != nil {
			return errOpaque
		}
		// NEUTER, run: skip this check, and the lane's core-modules row 36 fails.
		if idx >= types {
			return invalidf("type index out of bounds: %d, in a module type of %d types", idx, types)
		}
	case 0x01: // table: reftype, limits
		if rt, err := r.byte(); err != nil || rt != 0x70 && rt != 0x6F {
			return errOpaque
		}
		return r.coreLimits(false)
	case 0x02: // memory: limits
		return r.coreLimits(true)
	case 0x03: // global: valtype, mut
		vt, err1 := r.byte()
		mut, err2 := r.byte()
		if err1 != nil || err2 != nil || !singleByteValType(vt) || mut > 1 {
			return errOpaque
		}
	case 0x04: // tag: 0x00 typeidx
		attr, err1 := r.byte()
		idx, err2 := r.u32()
		if err1 != nil || err2 != nil || attr != 0x00 {
			return errOpaque
		}
		// NEUTER, run: skip this check, and TestAModuleTypesRulesAreJudgedOnlyWhereItWasRead's tag case fails. No
		// lane row reaches it.
		if idx >= types {
			return invalidf("type index out of bounds: %d, in a module type of %d types", idx, types)
		}
	default:
		return errOpaque
	}
	return nil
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
func (r *reader) coreLimits(memory bool) error {
	flags, err := r.byte()
	if err != nil || flags > 0x07 {
		return errOpaque
	}
	is64 := flags&0x04 != 0
	read := func() (uint64, error) {
		if is64 {
			return r.u64()
		}
		v, rerr := r.u32()
		return uint64(v), rerr
	}
	lo, err := read()
	if err != nil {
		return errOpaque
	}
	hi, hasMax := lo, flags&0x01 != 0
	if hasMax {
		if hi, err = read(); err != nil {
			return errOpaque
		}
	}
	if memory {
		bound, words := uint64(maxPages32), "65536 pages (4GiB)"
		if is64 {
			bound, words = maxPages64, "2**48 pages"
		}
		// NEUTER, run: skip this check, and the lane's core-modules row 51 fails.
		if lo > bound || hi > bound {
			return invalidf("memory size must be at most %s", words)
		}
	}
	// NEUTER, run: skip this check, and TestAModuleTypesRulesAreJudgedOnlyWhereItWasRead's memory and table cases
	// fail. No lane row reaches it.
	if hasMax && lo > hi {
		return invalidf("size minimum must not be greater than maximum")
	}
	return nil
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
