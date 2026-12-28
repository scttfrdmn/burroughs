//go:build burroughs_compiler && !(arm64 && (linux || darwin))

package compile

import (
	"fmt"
	"sync/atomic"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// Module is a compiled module. On a platform the first slice has no backend for, none exists: every
// module is declined (ADR 0203 orders amd64 after the subset grows on arm64).
type Module struct{}

// Instance is a compiled module's instance. None exists on this platform.
type Instance struct{}

// compileArch declines every module on this platform. The subset check runs first, so a module
// outside the subset is counted by the reason it would decline for on arm64 as well, and "isa"
// counts only the modules the arm64 tier would have compiled.
func compileArch(m *binary.Module) (*Module, *Decline) {
	if _, d := adapt(m); d != nil {
		return nil, d
	}
	return nil, decline("isa", "no backend for this platform in the first slice")
}

var errNoBackend = fmt.Errorf("%w: no backend for this platform", ErrInvariant)

// NewInstance is never reached, because compileArch never returns a module.
func (cm *Module) NewInstance(globals []uint64, host Host) (*Instance, error) {
	return nil, errNoBackend
}

// Call is never reached, because NewInstance never returns an instance.
func (ci *Instance) Call(fn int, depth uint64, params, results []uint64, stop *atomic.Bool, agent any) (Trap, error) {
	return TrapNone, errNoBackend
}
