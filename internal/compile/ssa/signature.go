// Copyright 2020-2023 wazero authors. Licensed under the Apache License, Version 2.0.
// Modified for Burroughs from wazero v1.12.0, internal/engine/wazevo/ssa/signature.go: the build constraint and
// the import paths are changed, and it is formatted by gofumpt. Further changes, where there are
// any, are marked in place.

//go:build burroughs_compiler

package ssa

import (
	"fmt"
	"strings"
)

// Signature is a function prototype.
type Signature struct {
	// ID is a unique identifier for this signature used to lookup.
	ID SignatureID
	// Params and Results are the types of the parameters and results of the function.
	Params, Results []Type

	// PreservesRegisters marks a call whose callee saves and restores every register the allocator can
	// assign, so the backend lowers it to an instruction the allocator does not treat as a call. Changed
	// for Burroughs: only the poll's slow path sets it (ADR 0206).
	PreservesRegisters bool

	// used is true if this is used by the currently-compiled function.
	// Debugging only.
	used bool
}

// String implements fmt.Stringer.
func (s *Signature) String() string {
	str := strings.Builder{}
	str.WriteString(s.ID.String())
	str.WriteString(": ")
	if len(s.Params) > 0 {
		for _, typ := range s.Params {
			str.WriteString(typ.String())
		}
	} else {
		str.WriteByte('v')
	}
	str.WriteByte('_')
	if len(s.Results) > 0 {
		for _, typ := range s.Results {
			str.WriteString(typ.String())
		}
	} else {
		str.WriteByte('v')
	}
	return str.String()
}

// SignatureID is an unique identifier used to lookup.
type SignatureID int

// String implements fmt.Stringer.
func (s SignatureID) String() string {
	return fmt.Sprintf("sig%d", s)
}
