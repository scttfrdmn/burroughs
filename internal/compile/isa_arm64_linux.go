//go:build burroughs_compiler && arm64 && linux

package compile

import (
	"encoding/binary"
	"os"
	"sync"
)

// hasLSE reads FEAT_LSE from the kernel's auxiliary vector, AT_HWCAP's HWCAP_ATOMICS bit (ADR 0207).
// A vector that cannot be read reads as no LSE, so a module that needs the feature is declined
// rather than run on a guess.
var hasLSE = sync.OnceValue(func() bool {
	auxv, err := os.ReadFile("/proc/self/auxv")
	return err == nil && hwcapAtomics(auxv)
})

// The auxiliary vector's AT_HWCAP key, and its bit for the LSE atomics (the kernel's
// arch/arm64/include/uapi/asm/hwcap.h).
const (
	atHWCAP         = 16
	hwcapAtomicsBit = 1 << 8
)

// hwcapAtomics reports whether auxv, an auxiliary vector of (key, value) pairs of 64-bit words, each
// little-endian as linux/arm64 is, ended by a zero key, carries AT_HWCAP with HWCAP_ATOMICS set.
func hwcapAtomics(auxv []byte) bool {
	for i := 0; i+16 <= len(auxv); i += 16 {
		key, val := binary.LittleEndian.Uint64(auxv[i:]), binary.LittleEndian.Uint64(auxv[i+8:])
		switch key {
		case 0:
			return false
		case atHWCAP:
			return val&hwcapAtomicsBit != 0
		}
	}
	return false
}
