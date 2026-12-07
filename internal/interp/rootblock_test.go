// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"testing"
	"unsafe"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// TestAnInvokeAllocatesInBasesSizeClasses is the root block's witness (`rootBlock`, #1521): an `Invoke` allocates
// the objects b9324383's did, in the size classes they took, though its root now has a record and a frame struct on
// the heap.
//
// **The subject is bytes, because that is what an `Invoke`'s cost was measured to be.** On janus.local, b9324383's
// `stack` padded with pointer words to F3's first-build 584 B read `invokebench` `Empty` +10.59% (task 331), against
// F3's +10.73%. Padded to 512 B it read +7.38% (task 332). So a size class an `Invoke` moves into is a cost every
// boundary call pays, and the bounds below are the classes base's two objects took: the stack's 320 B and the label
// array's 1280 B, which the block now fills. They are Go's size classes on amd64 and arm64, and a toolchain that
// changed its classes would change what the bounds have to be, not what this test is about.
//
// The count is the other half. Folding the record and the frame struct into the label array's allocation is the
// repair, so a build that took them as an allocation of their own would keep the bytes and add a malloc.
// `AllocsPerRun` divides by its runs as an integer, so a stray runtime allocation in the window rounds away.
//
// Neuters, run (2026-12-07, darwin/arm64), each failing only this test in the package:
//   - a 16-byte field added to `callRec`: the block is 1288 B, past its bound;
//   - `recRoot [1]callRec` put back in `stack`: the stack is 464 B, past its bound;
//   - `invokeIndex`'s `takeRoot` replaced by an uninstalled `new(rootBlock)`: the Invoke makes 5 allocations, since
//     the root's labels and record take arrays of their own.
func TestAnInvokeAllocatesInBasesSizeClasses(t *testing.T) {
	const stackClass, labelClass = 320, 1280
	if got := unsafe.Sizeof(stack{}); got > stackClass {
		t.Errorf("unsafe.Sizeof(stack{}) = %d B, over the %d B size class b9324383's stack took; every Invoke "+
			"allocates a stack, and a larger class is a cost every boundary call pays (#1521)", got, stackClass)
	}
	if got := unsafe.Sizeof(rootBlock{}); got > labelClass {
		t.Errorf("unsafe.Sizeof(rootBlock{}) = %d B, over the %d B size class b9324383's first label array took; "+
			"the root's record and frame struct ride in that class's slack, and past it every Invoke pays for "+
			"the next one (#1521)", got, labelClass)
	}

	in := hostLink(t, `(module (func (export "nop")))`, binary.Features{}, nil)
	allocs := testing.AllocsPerRun(100, func() {
		if _, err := in.Invoke("nop"); err != nil {
			t.Fatalf("nop: %v", err)
		}
	})
	// The stack, its operand array and the root block, which b9324383 counted as the stack, its operand array and
	// the label array.
	const want = 3
	if allocs > want {
		t.Errorf("an Invoke of an empty function made %v allocations, want %d: the stack, its operand array and "+
			"its root block (`rootBlock`)", allocs, want)
	}
}
