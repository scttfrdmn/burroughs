//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package compile

import (
	"errors"
	"fmt"
	"syscall"
)

// mapCode returns read-execute memory holding a copy of code (ADR 0202, seam 7).
//
// The mapping is anonymous and private, written while read-write and then made read-execute,
// so no page is ever writable and executable at once. It is never unmapped in this slice: a
// compiled module's code lives as long as the process, which the first slice's lane, a test
// binary, does not notice. Unmapping at a module's release is the slice that adds release.
//
// This is wazero's own sequence (its internal/platform maps read-write and then mprotects to
// read-execute), with no explicit instruction-cache maintenance. The pages are fresh from the
// kernel and are never rewritten, which is what that rests on.
func mapCode(code []byte) ([]byte, error) {
	if len(code) == 0 {
		return nil, nil
	}
	size := (len(code) + syscall.Getpagesize() - 1) &^ (syscall.Getpagesize() - 1)
	mem, err := syscall.Mmap(-1, 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		return nil, fmt.Errorf("compile: map %d bytes for code: %w", size, err)
	}
	copy(mem, code)
	if err := syscall.Mprotect(mem, syscall.PROT_READ|syscall.PROT_EXEC); err != nil {
		return nil, errors.Join(fmt.Errorf("compile: make %d bytes of code executable: %w", size, err), syscall.Munmap(mem))
	}
	return mem[:len(code)], nil
}
