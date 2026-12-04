// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

//go:build !burroughs_noreserve

package interp

import (
	"syscall"
	"unsafe"
)

// # [Decision 0153][0153]: the reservation on windows, and the commit it needs
//
// `VirtualAlloc` with `MEM_RESERVE` takes address space and nothing else. A reserved page is not accessible
// until a `MEM_COMMIT` names it, and touching it is an access violation (`0xC0000005`) that the Go runtime does
// not turn into a panic: it prints *"unexpected fault address"* and ends the process. So on this port *"commit on
// grow"* (contract §8 M-1) is a call the engine makes, through `commitReservation`, before an image naming the
// range is published. On unix the kernel makes it, at the first touch.
//
// **Stdlib only.** `syscall.VirtualAlloc` does not exist on any GOOS, and decision 0005 keeps `golang.org/x/sys`
// out of the engine's `go.mod`, so the two procedures are reached through `syscall.NewLazyDLL` and the constants
// below are written out from `winnt.h`. `kernel32.dll` is a name the stdlib registers as a system DLL (`syscall`'s
// own `modkernel32`), so `syscall.LoadDLL` loads it from System32 and the search-path caveat on `NewLazyDLL`'s
// documentation does not apply to it.
//
// [0153]: ../../docs/decisions/0153-a-windows-memory-reserves-address-space-through-virtualalloc-and-commits-each-range-before-the-image-naming-it-is-published-because-a-reserved-page-faults-until-a-commit-names-it.md
const (
	memCommit     = 0x00001000 // MEM_COMMIT
	memReserve    = 0x00002000 // MEM_RESERVE
	memRelease    = 0x00008000 // MEM_RELEASE
	pageNoAccess  = 0x01       // PAGE_NOACCESS
	pageReadWrite = 0x04       // PAGE_READWRITE
)

var (
	kernel32     = syscall.NewLazyDLL("kernel32.dll")
	virtualAlloc = kernel32.NewProc("VirtualAlloc")
	virtualFree  = kernel32.NewProc("VirtualFree")
)

// mapReservation reserves `n` bytes of address space with `PAGE_NOACCESS` and reports whether it got them. Nothing
// is committed here: `internal/interp/memory.go:allocate` commits the minimum before it returns the slice.
//
// The zero-size guard is `reserve_unix.go`'s, for the same reason: a memory with nothing to reserve takes the
// allocator's path rather than counting as a refusal. A 32-bit port compiles this and is bounded by the caller's
// `math.MaxInt` check, as on unix.
func mapReservation(n int) ([]byte, bool) {
	if n <= 0 {
		return nil, false
	}
	addr, err := callVirtualAlloc(0, uintptr(n), memReserve, pageNoAccess)
	if err != nil {
		return nil, false
	}
	// Read through a pointer to the address, the form `go vet` accepts for memory the kernel returned and the
	// runtime never moves (`reserve_place.go`'s `mapPlaced` does the same). It is not a Go object.
	p := *(*unsafe.Pointer)(unsafe.Pointer(&addr))
	return unsafe.Slice((*byte)(p), n), true
}

// unmapReservation releases a reservation, committed pages included. `MEM_RELEASE` takes the base `VirtualAlloc`
// returned and a size of zero, and frees the whole region, so `bs` must start at that base:
// `internal/interp/reserve.go:releaseMapping` passes the full extent for exactly that reason.
func unmapReservation(bs []byte) error {
	if r, _, err := virtualFree.Call(uintptr(unsafe.Pointer(unsafe.SliceData(bs))), 0, memRelease); r == 0 {
		return err
	}
	return nil
}

// commitReservation commits bytes `[from, to)` of the reservation whose base is `bs`'s, read-write, and reports
// whether the host agreed. `bs` may be any slice over the reservation that starts at its base: `allocate` passes
// the reservation at full length and `grow` the current image, whose capacity is the reservation.
//
// **A variable on this port, where it is a constant `true` on every other**, for `reserveMapping`'s reason: the
// refusal arms and the ordering against publication are reachable by a witness only if a test can stand in for
// the primitive (`reserve_windows_test.go`). The indirect call is nothing beside the system call behind it.
//
// An empty range commits nothing and succeeds: `(memory 0)` is legal wasm, and so is a zero-page grow.
// Committing a page twice is not an error to `VirtualAlloc`, which is not relied on.
var commitReservation = virtualCommit

// virtualCommit is `commitReservation`'s value: one `VirtualAlloc` with `MEM_COMMIT` over the range.
func virtualCommit(bs []byte, from, to uint64) bool {
	if to <= from {
		return true
	}
	base := unsafe.Add(unsafe.Pointer(unsafe.SliceData(bs)), from)
	_, err := callVirtualAlloc(uintptr(base), uintptr(to-from), memCommit, pageReadWrite)
	return err == nil
}

// callVirtualAlloc calls `VirtualAlloc` and reports its failure as an error. The function returns 0 on failure
// and leaves the reason in the thread's last error, which `Call` reads back as its third result whether or not
// the call failed, so the result is the only reliable signal and the last error is its reason.
//
// The addresses passed here are never Go heap: a reservation's base and offsets into it, which the collector
// neither moves nor frees, so passing one as a `uintptr` through this frame is safe.
func callVirtualAlloc(addr, size, kind, protect uintptr) (uintptr, error) {
	r, _, lastErr := virtualAlloc.Call(addr, size, kind, protect)
	if r == 0 {
		return 0, lastErr
	}
	return r, nil
}
