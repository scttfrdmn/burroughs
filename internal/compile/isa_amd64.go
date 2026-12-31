//go:build burroughs_compiler && amd64 && linux

package compile

import (
	"github.com/scttfrdmn/burroughs/internal/compile/backend"
	"github.com/scttfrdmn/burroughs/internal/compile/backend/isa/amd64"
)

// What differs between the tier's ISAs, amd64's half (ADR 0205). The runtime half is shared, and
// isa_arm64.go is the other half.

// newMachine is amd64's backend.
func newMachine() backend.Machine { return amd64.NewBackend() }

// goCallArgsOffset is where an exit's argument and result slots start above the stack pointer the
// Go-function trampoline records: amd64's records only the frame size below them
// (amd64.GoCallStackView).
const goCallArgsOffset = 8

// adjustClonedStack rewrites the saved frame pointers in a stack grow has copied. amd64's frames chain
// absolute RBPs, so each is moved by the distance the stack moved, as wazevo's growStack does.
func adjustClonedStack(oldSP, oldTop, sp, fp, top uintptr) {
	amd64.AdjustClonedStack(oldSP, oldTop, sp, fp, top)
}

// canonicaliseNaN is true on amd64: SSE has no default-NaN mode, so the frontend makes each arithmetic
// float result the interpreter's canonical NaN when it is any NaN.
const canonicaliseNaN = true

// cpuMissing names the first feature the backend emits with no fallback that this CPU lacks: SSE4.1
// or POPCNT. The module is declined `cpu` and runs on the interpreter. An atomic read-modify-write
// needs nothing more, since a `lock`-prefixed instruction is base ISA (ADR 0207), so whether the module
// uses one is unread.
func cpuMissing(_ bool) string { return amd64.Missing(amd64.Features) }
