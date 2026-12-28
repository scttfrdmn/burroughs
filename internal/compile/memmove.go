//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package compile

import (
	"reflect"
	"unsafe"
)

// memmove is the Go runtime's, which compiled code calls for memory.copy and memory.fill through the
// execution context's memmoveAddress, as wazevo does (ADR 0204). The runtime admits this linkname by
// name, and lists wazero among its users (runtime/stubs.go).
//
//go:linkname memmove runtime.memmove
func memmove(to, from unsafe.Pointer, n uintptr)

// memmoveAddress is memmove's code address, the number compiled code calls.
var memmoveAddress = reflect.ValueOf(memmove).Pointer()
