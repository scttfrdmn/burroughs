//go:build burroughs_compiler && arm64 && darwin

package compile

import (
	"sync"
	"syscall"
)

// hasLSE reads FEAT_LSE from darwin's hw.optional.arm.FEAT_LSE sysctl (ADR 0207). A sysctl that
// cannot be read reads as no LSE, so a module that needs the feature is declined rather than run on
// a guess.
var hasLSE = sync.OnceValue(func() bool {
	v, err := syscall.SysctlUint32("hw.optional.arm.FEAT_LSE")
	return err == nil && v != 0
})
