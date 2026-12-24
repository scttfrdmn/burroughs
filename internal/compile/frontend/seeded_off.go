//go:build burroughs_compiler && !burroughs_compiler_seeded

package frontend

import (
	"github.com/scttfrdmn/burroughs/internal/compile/ssa"
	"github.com/scttfrdmn/burroughs/internal/compile/wasm"
)

// seedWrongAnswer is the identity outside the lane's neuter build (seeded_on.go, ADR 0203).
func (c *Compiler) seedWrongAnswer(_ wasm.Opcode, v ssa.Value) ssa.Value { return v }
