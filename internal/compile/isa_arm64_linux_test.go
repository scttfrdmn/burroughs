//go:build burroughs_compiler && arm64 && linux

package compile

import (
	"encoding/binary"
	"testing"
)

// hwcapAtomics reads the auxiliary vector's AT_HWCAP for the LSE bit, and only it (ADR 0207). The live
// read is held by the threads lane's reach floor on linux/arm64, whose read-modify-write modules a
// false "no" would decline as `cpu`; this test holds the parse.
func TestTheAuxiliaryVectorsAtomicsBitIsRead(t *testing.T) {
	vec := func(words ...uint64) []byte {
		b := make([]byte, 8*len(words))
		for i, w := range words {
			binary.LittleEndian.PutUint64(b[8*i:], w)
		}
		return b
	}
	for _, c := range []struct {
		name string
		auxv []byte
		want bool
	}{
		{"set beside other bits", vec(6, 4096, atHWCAP, hwcapAtomicsBit|1<<1, 0, 0), true},
		{"clear", vec(atHWCAP, 1<<1, 0, 0), false},
		{"absent", vec(6, 4096, 0, 0), false},
		{"past the end", vec(0, 0, atHWCAP, hwcapAtomicsBit), false},
		{"truncated", vec(atHWCAP, hwcapAtomicsBit)[:12], false},
		{"AT_HWCAP2 is not AT_HWCAP", vec(26, hwcapAtomicsBit, 0, 0), false},
	} {
		if got := hwcapAtomics(c.auxv); got != c.want {
			t.Errorf("%s: hwcapAtomics = %v, want %v", c.name, got, c.want)
		}
	}
	t.Logf("this host's FEAT_LSE, read from /proc/self/auxv: %v", hasLSE())
}
