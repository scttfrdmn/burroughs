//go:build burroughs_compiler && burroughs_compiler_seeded

package frontend

import (
	"github.com/scttfrdmn/burroughs/internal/compile/ssa"
	"github.com/scttfrdmn/burroughs/internal/compile/wasm"
)

// seedWrongAnswer makes i32.mul give its product plus one. It is the compiler lane's neuter (ADR 0203):
// built with burroughs_compiler_seeded, the lane must fail on the rows that reach a compiled i32.mul,
// and name them. A lane that stays green under it is not judging the tier.
//
// i32.mul and not i32.add, which the ADR first named: float_exprs.wast's tau counts its loop down by
// an i32.add of -1, and with the sum plus one the counter never moves. The board hung there rather
// than failing a row, and a hang names no row (ADR 0203, Amendment 1, item 1).
func (c *Compiler) seedWrongAnswer(op wasm.Opcode, v ssa.Value) ssa.Value {
	if op != wasm.OpcodeI32Mul {
		return v
	}
	builder := c.ssaBuilder
	one := builder.AllocateInstruction().AsIconst32(1).Insert(builder).Return()
	plus := builder.AllocateInstruction()
	plus.AsIadd(v, one)
	builder.InsertInstruction(plus)
	return plus.Return()
}
