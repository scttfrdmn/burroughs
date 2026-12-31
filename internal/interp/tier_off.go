//go:build !burroughs_compiler

package interp

import "github.com/scttfrdmn/burroughs/internal/binary"

// tierState is zero-width in a default build: gate:compiler's tier is not compiled in (ADR 0203).
type tierState struct{}

// compiled reports false: a default build compiles nothing.
func (tierState) compiled() bool { return false }

// tierInit does nothing in a default build.
func (*Instance) tierInit() {}

// tierCall reports false in a default build, so every call runs on the interpreter. It inlines to a
// constant, and invokeIndex's tier arm compiles away.
func (in *Instance) tierCall(uint32, *binary.FuncType, []Value, *stack) ([]Value, bool, error) {
	return nil, in.tier.compiled(), nil
}

// tierRun reports false in a default build, so a call into another instance runs on the interpreter.
// It inlines to a constant, and every crossing's tier arm compiles away.
func (funcTarget) tierRun(*stack, int) (bool, error) {
	return false, nil
}

// tierAgent is zero-width in a default build, where no thread has a compiled context (ADR 0207).
type tierAgent struct{}

// tierAgentFor makes nothing in a default build, and inlines away from spawn.
func (*Instance) tierAgentFor([]*global) (tierAgent, error) { return tierAgent{}, nil }

// memBinding is zero-width in a default build, where no compiled instance reads a memory's binding
// (ADR 0207), and its publish is a no-op that inlines away from `grow`.
type memBinding struct{}

func (*memBinding) publish(uint64) {}

// tailTier reports false in a default build, so a tail call into another instance rebuilds its frame
// on the interpreter. It inlines to a constant, and the tail-call arms' tier branch compiles away.
func (*stack) tailTier(funcTarget, int, []label) (done, again bool, err error) {
	return false, false, nil
}
