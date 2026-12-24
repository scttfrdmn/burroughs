// Copyright 2020-2023 wazero authors. Licensed under the Apache License, Version 2.0.
// Modified for Burroughs from wazero v1.12.0, internal/wasm/module.go, internal/wasm/memory.go,
// internal/wasm/store.go and internal/wasm/func_validation.go: reduced to the declarations the
// ported frontend reads, with the build constraint added. DecodeBlockType takes no feature set,
// because Burroughs's validator has already checked the module against its own (ADR 0203).

//go:build burroughs_compiler

// Package wasm is the module description the ported wazevo frontend reads. It is not a decoder:
// a module reaches it already decoded and validated by Burroughs, and internal/compile converts
// it from binary.Module.
package wasm

import (
	"bytes"
	"fmt"

	"github.com/scttfrdmn/burroughs/internal/compile/leb128"
)

// Index is an index into one of a module's index spaces.
type Index = uint32

// FunctionTypeID is a function type's process-wide identity, compared by call_indirect.
type FunctionTypeID uint32

// MemoryPageSizeInBits satisfies the relation: "1 << MemoryPageSizeInBits == MemoryPageSize".
const MemoryPageSizeInBits = 16

// FunctionType is a possibly empty function signature.
type FunctionType struct {
	// Params are the possibly empty sequence of value types accepted by a function with this signature.
	Params []ValueType
	// Results are the possibly empty sequence of value types returned by a function with this signature.
	Results []ValueType
	// ParamNumInUint64 is the number of uint64 values required to represent the params.
	ParamNumInUint64 int
	// ResultNumInUint64 is the number of uint64 values required to represent the results.
	ResultNumInUint64 int
}

// CacheNumInUint64 fills ParamNumInUint64 and ResultNumInUint64.
func (f *FunctionType) CacheNumInUint64() {
	if f.ParamNumInUint64 == 0 {
		for _, tp := range f.Params {
			f.ParamNumInUint64++
			if tp == ValueTypeV128 {
				f.ParamNumInUint64++
			}
		}
	}
	if f.ResultNumInUint64 == 0 {
		for _, tp := range f.Results {
			f.ResultNumInUint64++
			if tp == ValueTypeV128 {
				f.ResultNumInUint64++
			}
		}
	}
}

// ExternType classifies an import or export.
type ExternType = byte

// The four kinds of import and export, plus tags.
const (
	ExternTypeFunc   ExternType = 0x00
	ExternTypeTable  ExternType = 0x01
	ExternTypeMemory ExternType = 0x02
	ExternTypeGlobal ExternType = 0x03
	ExternTypeTag    ExternType = 0x04
)

// Import is an import's description.
type Import struct {
	Type ExternType
	// DescFunc is the index in Module.TypeSection when Type equals ExternTypeFunc.
	DescFunc Index
	// DescMem is the memory when Type equals ExternTypeMemory.
	DescMem *Memory
	// DescGlobal is the global's type when Type equals ExternTypeGlobal.
	DescGlobal GlobalType
	// DescTag is the type index when Type equals ExternTypeTag.
	DescTag Index
	// IndexPerType has the index of this import per ExternType.
	IndexPerType Index
}

// Memory describes the limits of pages (64KB) in a memory.
type Memory struct {
	Min, Cap, Max uint32
	IsMaxEncoded  bool
	IsShared      bool
}

// Table is a module-defined table, of reference type Type.
type Table struct {
	Type ValueType
}

// Tag is an exception tag; Type is an index into the TypeSection.
type Tag struct {
	Type Index
}

// GlobalType is a global's value type and mutability.
type GlobalType struct {
	ValType ValueType
	Mutable bool
}

// Global is a module-defined global. Its initializer is the runtime half's to evaluate.
type Global struct {
	Type GlobalType
}

// Code is a function body: its declared locals and its instruction bytes, ending in OpcodeEnd.
type Code struct {
	LocalTypes              []ValueType
	Body                    []byte
	BodyOffsetInCodeSection uint64
}

// Module is what the frontend reads of a module.
type Module struct {
	TypeSection     []FunctionType
	ImportSection   []Import
	FunctionSection []Index
	TableSection    []Table
	MemorySection   *Memory
	GlobalSection   []Global
	TagSection      []Tag
	CodeSection     []Code

	ImportFunctionCount Index
	ImportGlobalCount   Index
	ImportMemoryCount   Index
	ImportTableCount    Index
	ImportTagCount      Index
}

// ValueType represents a WebAssembly value type as a uint64.
//
// Layout:
//
//	bits  0-7:  kind byte
//	bits  8-15: flags (nullability, concrete ref)
//	bits 32-63: type index (for concrete refs like (ref $3))
type ValueType uint64

const (
	flagNonNullable ValueType = 1 << 8
	flagConcreteRef ValueType = 1 << 9
)

// The value types' kind bytes.
const (
	ValueTypeI32       ValueType = 0x7f
	ValueTypeI64       ValueType = 0x7e
	ValueTypeF32       ValueType = 0x7d
	ValueTypeF64       ValueType = 0x7c
	ValueTypeV128      ValueType = 0x7b
	ValueTypeFuncref   ValueType = 0x70
	ValueTypeExternref ValueType = 0x6f
	ValueTypeExnref    ValueType = 0x69
)

// Kind returns the base type byte (bits 0-7).
func (v ValueType) Kind() byte { return byte(v) }

// IsRef returns true if this is a reference type (including non-nullable variants).
func (v ValueType) IsRef() bool {
	k := v.Kind()
	return k == ValueTypeFuncref.Kind() || k == ValueTypeExternref.Kind() || k == ValueTypeExnref.Kind() ||
		v&flagConcreteRef != 0
}

// IsNullable returns true if this reference type is nullable. Must only be called on ref types.
func (v ValueType) IsNullable() bool { return v.IsRef() && v&flagNonNullable == 0 }

// IsConcreteRef returns true if this is a concrete reference type with a type index.
func (v ValueType) IsConcreteRef() bool { return v&flagConcreteRef != 0 }

// TypeIndex returns the concrete type index (bits 32-63).
func (v ValueType) TypeIndex() uint32 { return uint32(v >> 32) }

// AsNonNullable returns a copy with the non-nullable flag set.
func (v ValueType) AsNonNullable() ValueType { return v | flagNonNullable }

// AsNullable returns a copy with the non-nullable flag cleared.
func (v ValueType) AsNullable() ValueType { return v &^ flagNonNullable }

// ValueTypeConcreteRef creates a concrete reference type with the given type index and nullability.
func ValueTypeConcreteRef(typeIndex uint32, nullable bool) ValueType {
	v := ValueTypeFuncref | flagConcreteRef | ValueType(typeIndex)<<32
	if !nullable {
		v |= flagNonNullable
	}
	return v
}

// The abstract heap types, as their signed LEB128 encodings decode.
const (
	HeapTypeFunc   int64 = -16
	HeapTypeExtern int64 = -17
	HeapTypeExn    int64 = -23
)

// ValueTypeName returns the name of a ValueType.
func ValueTypeName(t ValueType) string {
	if t.IsConcreteRef() {
		if t.IsNullable() {
			return fmt.Sprintf("(ref null %d)", t.TypeIndex())
		}
		return fmt.Sprintf("(ref %d)", t.TypeIndex())
	}
	switch t.AsNullable() {
	case ValueTypeI32:
		return "i32"
	case ValueTypeI64:
		return "i64"
	case ValueTypeF32:
		return "f32"
	case ValueTypeF64:
		return "f64"
	case ValueTypeV128:
		return "v128"
	case ValueTypeFuncref:
		if !t.IsNullable() {
			return "(ref func)"
		}
		return "funcref"
	case ValueTypeExternref:
		if !t.IsNullable() {
			return "(ref extern)"
		}
		return "externref"
	case ValueTypeExnref:
		if !t.IsNullable() {
			return "(ref exn)"
		}
		return "exnref"
	}
	return "unknown"
}

// DecodeBlockType decodes a block type: an empty or single-result shorthand, or a type index.
//
// Changed for Burroughs: there is no feature parameter. The module is validated before it reaches
// the frontend, so a type index here is already known to be permitted and in range.
func DecodeBlockType(types []FunctionType, r *bytes.Reader) (*FunctionType, uint64, error) {
	raw, num, err := leb128.DecodeInt33AsInt64(r)
	if err != nil {
		return nil, 0, fmt.Errorf("decode int33: %w", err)
	}

	var ret *FunctionType
	switch raw {
	case -64: // 0x40 in original byte = nil
		ret = blockTypeVV
	case -1: // 0x7f in original byte = i32
		ret = blockTypeVI32
	case -2: // 0x7e in original byte = i64
		ret = blockTypeVI64
	case -3: // 0x7d in original byte = f32
		ret = blockTypeVF32
	case -4: // 0x7c in original byte = f64
		ret = blockTypeVF64
	case -5: // 0x7b in original byte = v128
		ret = blockTypeVV128
	case -16: // 0x70 in original byte = funcref
		ret = blockTypeVFuncref
	case -17: // 0x6f in original byte = externref
		ret = blockTypeVExternref
	case -23: // 0x69 in original byte = exnref
		ret = blockTypeVExnref
	case -29, -28: // 0x63 = ref null (nullable), 0x64 = ref (non-nullable)
		nullable := raw == -29
		ht, htNum, err := leb128.DecodeInt33AsInt64(r)
		if err != nil {
			return nil, 0, fmt.Errorf("read ref heap type in block: %w", err)
		}
		num += htNum
		var vt ValueType
		switch ht {
		case HeapTypeExn:
			vt = ValueTypeExnref
		case HeapTypeFunc:
			vt = ValueTypeFuncref
		case HeapTypeExtern:
			vt = ValueTypeExternref
		default:
			if ht < 0 || int64(len(types)) <= ht {
				return nil, 0, fmt.Errorf("unknown heap type in block: %d", ht)
			}
			vt = ValueTypeConcreteRef(uint32(ht), true)
		}
		if !nullable {
			vt = vt.AsNonNullable()
		}
		ret = &FunctionType{Results: []ValueType{vt}, ResultNumInUint64: 1}
	default:
		if raw < 0 || (raw >= int64(len(types))) {
			return nil, 0, fmt.Errorf("type index out of range: %d", raw)
		}
		ret = &types[raw]
	}
	return ret, num, nil
}

// These block types are globals in order to avoid allocations in DecodeBlockType.
var (
	blockTypeVV         = &FunctionType{}
	blockTypeVI32       = &FunctionType{Results: []ValueType{ValueTypeI32}, ResultNumInUint64: 1}
	blockTypeVI64       = &FunctionType{Results: []ValueType{ValueTypeI64}, ResultNumInUint64: 1}
	blockTypeVF32       = &FunctionType{Results: []ValueType{ValueTypeF32}, ResultNumInUint64: 1}
	blockTypeVF64       = &FunctionType{Results: []ValueType{ValueTypeF64}, ResultNumInUint64: 1}
	blockTypeVV128      = &FunctionType{Results: []ValueType{ValueTypeV128}, ResultNumInUint64: 2}
	blockTypeVFuncref   = &FunctionType{Results: []ValueType{ValueTypeFuncref}, ResultNumInUint64: 1}
	blockTypeVExternref = &FunctionType{Results: []ValueType{ValueTypeExternref}, ResultNumInUint64: 1}
	blockTypeVExnref    = &FunctionType{Results: []ValueType{ValueTypeExnref}, ResultNumInUint64: 1}
)
