// Copyright 2020-2023 wazero authors. Licensed under the Apache License, Version 2.0.
// Modified for Burroughs from wazero v1.12.0, internal/engine/wazevo/backend/vdef.go: the build constraint and
// the import paths are changed, and it is formatted by gofumpt. Further changes, where there are
// any, are marked in place.

//go:build burroughs_compiler

package backend

import (
	"github.com/scttfrdmn/burroughs/internal/compile/ssa"
)

// SSAValueDefinition represents a definition of an SSA value.
type SSAValueDefinition struct {
	V ssa.Value
	// Instr is not nil if this is a definition from an instruction.
	Instr *ssa.Instruction
	// RefCount is the number of references to the result.
	RefCount uint32
}

// IsFromInstr returns true if this definition is from an instruction.
func (d *SSAValueDefinition) IsFromInstr() bool {
	return d.Instr != nil
}
