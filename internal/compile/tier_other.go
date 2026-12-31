//go:build burroughs_compiler && !((arm64 && (linux || darwin)) || (amd64 && linux))

package compile

import (
	"fmt"
	"sync/atomic"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// Module is a compiled module. On a platform the tier has no backend for, none exists: every module is
// declined. The tier runs on arm64 on linux and darwin, and on amd64 on linux (ADR 0205). darwin/amd64 has
// no host to witness it, and Windows has no compiler lane. This comment named amd64 as the next slice until
// ADR 0205's.
type Module struct{}

// Instance is a compiled module's instance. None exists on this platform.
type Instance struct{}

// compileArch declines every module on this platform. The subset check runs first, so a module
// outside the subset is counted by the reason it would decline for where the tier runs as well, and
// "isa" counts only the modules the tier would have compiled there.
func compileArch(m *binary.Module) (*Module, *Decline) {
	if _, d := adapt(m); d != nil {
		return nil, d
	}
	return nil, decline("isa", "no backend for this platform")
}

var errNoBackend = fmt.Errorf("%w: no backend for this platform", ErrInvariant)

// NewInstance is never reached, because compileArch never returns a module.
func (cm *Module) NewInstance(b Binding, host Host) (*Instance, error) {
	return nil, errNoBackend
}

// Agent is never reached, because NewInstance never returns an instance.
func (ci *Instance) Agent(globals []uint64) (*Instance, error) {
	return nil, errNoBackend
}

// Call is never reached, because NewInstance never returns an instance.
func (ci *Instance) Call(fn int, depth uint64, params, results []uint64, stop *atomic.Bool, agent any) (Trap, error) {
	return TrapNone, errNoBackend
}
