//go:build burroughs_compiler && arm64 && (linux || darwin)

package compile

import (
	"github.com/scttfrdmn/burroughs/internal/compile/backend"
	"github.com/scttfrdmn/burroughs/internal/compile/backend/isa/arm64"
)

// What differs between the tier's ISAs, arm64's half (ADR 0205). The runtime half is shared, and
// isa_amd64.go is the other half.

// newMachine is arm64's backend.
func newMachine() backend.Machine { return arm64.NewBackend() }

// goCallArgsOffset is where an exit's argument and result slots start above the stack pointer the
// Go-function trampoline records: arm64's records the frame size and the slots' count below them
// (arm64.GoCallStackView).
const goCallArgsOffset = 16

// adjustClonedStack is a no-op on arm64: its frames hold no absolute address into the stack, so a copy
// needs no fix-up, as wazevo's isa_arm64.go says.
func adjustClonedStack(_, _, _, _, _ uintptr) {}

// canonicaliseNaN is false on arm64: the entry sets the FPCR's default-NaN bit, so every NaN an
// arithmetic instruction makes is already the interpreter's (entry_arm64.s, ADR 0203).
const canonicaliseNaN = false

// cpuMissing names FEAT_LSE when the module uses an atomic read-modify-write or compare-exchange and
// this CPU lacks it, since the backend emits those as LSE's instructions with no fallback (ADR 0207).
// Such a module is declined `cpu` and runs on the interpreter. Every other module needs nothing
// beyond the base ISA. hasLSE is read per OS (isa_arm64_linux.go, isa_arm64_darwin.go).
func cpuMissing(rmw bool) string {
	if rmw && !hasLSE() {
		return "FEAT_LSE"
	}
	return ""
}
