// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"fmt"
	"unicode/utf8"
)

// errShort is returned when a read runs past the end of its buffer.
var errShort = errors.New("unexpected end of section")

// reader is a forward byte cursor over a section (or the whole file). It carries no feature state.
//
// **`outer` is the one piece of type state it carries: the enclosing type scopes, innermost last** (#756).
// An `alias outer ct idx` inside an instance type names type `idx` of the scope `ct` levels out, so
// resolving one needs those scopes while the instance type is being read. `parseTypes` seeds it with the
// component's own type space, and `typeDecls` pushes its local space while it reads a nested type. A
// reader with no scopes resolves no outer alias, which is the placeholder behaviour from before #756.
//
// `outerCore` is the same stack for the core type spaces, which an `alias outer ct idx (core type)` names
// (#1667), and `outerComp` marks each scope that is a component type's. All three are pushed and popped
// together, so they always name the same scopes. `escapes` collects the outer type aliases that reach past
// the component's own scope, which only the validator, holding the enclosing components, can judge.
type reader struct {
	b         []byte
	pos       int
	outer     []typeAt
	outerCore []coreTypeLookup
	outerComp []bool
	escapes   []outerEscape
}

// outerEscape is an outer type alias inside a type definition that names a type of an enclosing component (#1667):
// count is the number of component boundaries it crosses, 1 being the parent, and index the type it names there.
type outerEscape struct{ count, index uint32 }

// coreTypeLookup resolves a core type index to its definition in one scope, reporting whether the index names a
// definition this engine read. An opaque entry reads as a zero CoreTypeDef, which no rule judges.
type coreTypeLookup func(uint32) (CoreTypeDef, bool)

func (r *reader) byte() (byte, error) {
	if r.pos >= len(r.b) {
		return 0, errShort
	}
	v := r.b[r.pos]
	r.pos++
	return v, nil
}

// sleb reads a signed LEB128. A valtype is a signed LEB: non-negative is a type index; negative is a
// primitive/type opcode (0x7f = -1 = bool, down to 0x64 = -28 = error-context).
func (r *reader) sleb() (int64, error) {
	var result int64
	var shift uint
	for i := range 5 {
		b, err := r.byte()
		if err != nil {
			return 0, err
		}
		result |= int64(b&0x7f) << shift
		shift += 7
		if b&0x80 == 0 {
			if shift < 64 && b&0x40 != 0 {
				result |= -1 << shift
			}
			return result, nil
		}
		if i == 4 {
			return 0, fmt.Errorf("s33 LEB128 unterminated")
		}
	}
	return 0, fmt.Errorf("s33 LEB128 unterminated")
}

// u32 reads an unsigned LEB128 in at most five bytes, the core encoding the component format reuses.
func (r *reader) u32() (uint32, error) {
	var result uint32
	var shift uint
	for i := range 5 {
		b, err := r.byte()
		if err != nil {
			return 0, err
		}
		if i == 4 && b&0xf0 != 0 {
			return 0, fmt.Errorf("u32 LEB128 overflows 32 bits")
		}
		result |= uint32(b&0x7f) << shift
		if b&0x80 == 0 {
			return result, nil
		}
		shift += 7
	}
	return 0, fmt.Errorf("u32 LEB128 unterminated")
}

// take returns the next n bytes as a sub-slice and advances the cursor.
func (r *reader) take(n int) ([]byte, error) {
	if n < 0 || r.pos+n > len(r.b) {
		return nil, errShort
	}
	s := r.b[r.pos : r.pos+n]
	r.pos += n
	return s, nil
}

// name reads a `nameattributes` (Binary.md @ fcdecfa3): a discriminant byte, a u32 length, and the
// UTF-8 bytes. The 0x02 case carries a trailing attribute vector this slice does not model; it is
// refused, named, rather than skipped (no fixture exercises it, and a silent skip would desync the
// enclosing vec).
func (r *reader) name() (string, error) {
	disc, err := r.byte()
	if err != nil {
		return "", err
	}
	switch disc {
	case 0x00, 0x01:
		// plain name
	case 0x02:
		// A known form this reader does not model, so a decline by name rather than a malformedness (#1636).
		return "", fmt.Errorf("%w: nameattributes 0x02 (with attributes) not handled this slice", ErrUnsupportedForm)
	default:
		return "", fmt.Errorf("nameattributes discriminant %#x is not 0x00/0x01/0x02", disc)
	}
	n, err := r.u32()
	if err != nil {
		return "", err
	}
	s, err := r.take(int(n))
	if err != nil {
		return "", err
	}
	return utf8Name(s)
}

// utf8Name is a name's bytes as a string, refused as malformed when they are not UTF-8: Binary.md's `name` is
// `len:<u32> n:<core:name>`, and a core:name is UTF-8 by the core spec's grammar, so invalid bytes are a
// malformedness and not a validation rejection (binary.wast's *"malformed UTF-8 encoding"*). Until ADR 0177's
// validator no rule read a name's bytes at all; once its kebab rule did, an invalid name read as invalid, which
// answered binary.wast:1456 with the wrong classification.
//
// NEUTER, run: skip the check, and TestANameThatIsNotUTF8IsMalformedAndNotInvalid reads a validation rejection, the
// kebab rule's. The lane still passes binary row 1456, since it judges that a component is refused and not why.
func utf8Name(b []byte) (string, error) {
	if !utf8.Valid(b) {
		return "", fmt.Errorf("malformed UTF-8 encoding")
	}
	return string(b), nil
}

// externType reads an `externtype`, consuming the whole production so a caller's vec stays in sync, and
// returns its kind and, for the func/component/instance cases, the type index it names. The instance-type
// index is what lets a binding resolve an imported instance's export signatures (ADR 0084 / #720's binding
// refusal). The value case's `0x01 valtype` form (an inline value type) is not modelled this slice and is
// refused, named — no in-scope fixture imports a value.
//
// For a type, the bound is kept (ADR 0118): an `eq` bound returns its type index, and `sub resource`
// returns subResource set and index 0.
func (r *reader) externType() (kind ExternKind, idx uint32, subResource bool, err error) {
	disc, err := r.byte()
	if err != nil {
		return 0, 0, false, err
	}
	switch disc {
	case 0x00: // core:* — only `core module` (0x11) is a valid externtype
		sub, serr := r.byte()
		if serr != nil {
			return 0, 0, false, serr
		}
		if sub != 0x11 {
			return 0, 0, false, fmt.Errorf("externtype 0x00: core sort %#x is not module (0x11)", sub)
		}
		i, ierr := r.u32()
		return ExternCoreModule, i, false, ierr
	case 0x01: // func (type i)
		i, err := r.u32()
		return ExternFunc, i, false, err
	case 0x02: // value b
		return ExternValue, 0, false, r.valueBound()
	case 0x03: // type b
		eq, i, err := r.typeBound()
		return ExternType, i, !eq, err
	case 0x04: // component (type i)
		i, err := r.u32()
		return ExternComponent, i, false, err
	case 0x05: // instance (type i)
		i, err := r.u32()
		return ExternInstance, i, false, err
	default:
		return 0, 0, false, fmt.Errorf("externtype discriminant %#x is undefined", disc)
	}
}

// typeBound reads a `typebound`: 0x00 typeidx (eq) or 0x01 (sub resource, no operand). It reports which,
// and the eq form's type index.
//
// **It used to read the bound and return nothing** (#1248, ADR 0118), so every exported type was a
// resource placeholder whatever it was bound to. `wasi:cli/types`' `(export "error-code" (type (eq 0)))`
// over an enum decoded as a resource, and a guest signature that `use`d it could not name the enum.
func (r *reader) typeBound() (eq bool, idx uint32, err error) {
	disc, err := r.byte()
	if err != nil {
		return false, 0, err
	}
	switch disc {
	case 0x00:
		idx, err = r.u32()
		return true, idx, err
	case 0x01:
		return false, 0, nil
	default:
		return false, 0, fmt.Errorf("typebound discriminant %#x is not 0x00/0x01", disc)
	}
}

// valueBound reads a `valuebound`: 0x00 valueidx (eq). The 0x01 (inline valtype) form is a later
// slice's — refused, named.
func (r *reader) valueBound() error {
	disc, err := r.byte()
	if err != nil {
		return err
	}
	switch disc {
	case 0x00:
		_, err = r.u32()
		return err
	case 0x01:
		return fmt.Errorf("%w: valuebound 0x01 (inline valtype) not handled this slice", ErrUnsupportedForm) // #1636
	default:
		return fmt.Errorf("valuebound discriminant %#x is not 0x00/0x01", disc)
	}
}

// sort reads a `sort` (Binary.md): a discriminant, with the core case carrying a second core:sort byte.
// The core sub-sort is returned too (meaningful only when the sort is SortCore), because an alias's or
// sortidx's target space depends on it — a core func and a core memory are different spaces.
func (r *reader) sort() (Sort, CoreSort, error) {
	disc, err := r.byte()
	if err != nil {
		return 0, 0, err
	}
	switch disc {
	case 0x00: // core cs — the core:sort sub-byte names the core space
		cs, serr := r.byte()
		if serr != nil {
			return 0, 0, serr
		}
		return SortCore, CoreSort(cs), nil
	case 0x01:
		return SortFunc, 0, nil
	case 0x02:
		return SortValue, 0, nil
	case 0x03:
		return SortType, 0, nil
	case 0x04:
		return SortComponent, 0, nil
	case 0x05:
		return SortInstance, 0, nil
	default:
		return 0, 0, fmt.Errorf("sort discriminant %#x is undefined", disc)
	}
}

// `sortIdx` stood here: it read a `sortidx` and returned the sort, **discarding the index**, and said so
// — *"the export enumeration reports the kind, not the target."* It is deleted rather than left unused
// (#903), and the reason it is worth a note is what its deletion revealed: `parseExports` was its only
// caller, so this function existed for no purpose other than to throw away the field that made
// `exportRef` resolve every export name to the last definition of its sort. `sortIdxFull` — which has
// always returned the index, for instantiation args that must resolve a space — is now the only reader.
//
// A decoder whose stated job is to discard a field is worth a second look at the consumer that wanted it
// discarded.

// sortIdxFull reads a `sortidx` and returns the sort, its core sub-sort, and the index, for
// instantiation args that must resolve the target's space.
func (r *reader) sortIdxFull() (Sort, CoreSort, uint32, error) {
	s, cs, err := r.sort()
	if err != nil {
		return 0, 0, 0, err
	}
	idx, err := r.u32()
	if err != nil {
		return 0, 0, 0, err
	}
	return s, cs, idx, nil
}

// coreName reads a `core:name`: a u32 length and that many UTF-8 bytes (no discriminant, unlike a
// component `nameattributes`).
func (r *reader) coreName() (string, error) {
	n, err := r.u32()
	if err != nil {
		return "", err
	}
	s, err := r.take(int(n))
	if err != nil {
		return "", err
	}
	return utf8Name(s)
}

// coreSortIdx reads a `core:sortidx`: a core:sort byte and a u32 index.
func (r *reader) coreSortIdx() (CoreSort, uint32, error) {
	b, err := r.byte()
	if err != nil {
		return 0, 0, err
	}
	switch CoreSort(b) {
	case CoreSortFunc, CoreSortTable, CoreSortMemory, CoreSortGlobal, CoreSortTag,
		CoreSortType, CoreSortModule, CoreSortInstance:
	default:
		return 0, 0, fmt.Errorf("core:sort byte %#x is undefined", b)
	}
	idx, err := r.u32()
	if err != nil {
		return 0, 0, err
	}
	return CoreSort(b), idx, nil
}
