//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package compile

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/compile/frontend"
)

const page = 65536

// memSrc's functions are the memory slice's shapes (ADR 0204): a load and a store at any address, a
// grow that stores past the end it grew from, and memory.fill and memory.copy.
const memSrc = `(module
  (memory 1 3)
  (data (i32.const 8) "\2a\00\00\00")
  (func $load (param i32) (result i32) local.get 0 i32.load)
  (func $store (param i32 i32) local.get 0 local.get 1 i32.store)
  (func $growStore (param i32 i32) (result i32) (local i32)
    local.get 0 memory.grow local.set 2
    local.get 1 i32.const 7 i32.store
    local.get 2)
  (func $size (result i32) memory.size)
  (func $fill (param i32 i32 i32) local.get 0 local.get 1 local.get 2 memory.fill)
  (func $copy (param i32 i32 i32) local.get 0 local.get 1 local.get 2 memory.copy))`

const (
	fnLoad = iota
	fnStore
	fnGrowStore
	fnSize
	fnFill
	fnCopy
)

func memInstance(t *testing.T) (*Instance, *testHost) {
	t.Helper()
	h := &testHost{mem: make([]byte, page), max: 3}
	ci, err := compileWat(t, memSrc).NewInstance(Binding{}, h)
	if err != nil {
		t.Fatal(err)
	}
	// The data segment is the interpreter's to run at instantiation; the host's image stands in for
	// the memory it initialised.
	binary.LittleEndian.PutUint32(h.mem[8:], 42)
	return ci, h
}

// Compiled code works on the host's own image: what it stores, the host reads, and what the host
// writes, it loads. The last in-bounds address loads and the first past it traps, as the interpreter's
// bound does.
func TestCompiledCodeLoadsAndStoresTheHostsImage(t *testing.T) {
	ci, h := memInstance(t)
	if r, tr := run(t, ci, fnLoad, 8); tr != TrapNone || uint32(r[0]) != 42 {
		t.Errorf("load(8) = %v, %v; want the 42 the image holds", r, tr)
	}
	if _, tr := run(t, ci, fnStore, 100, 0xdeadbeef); tr != TrapNone {
		t.Fatalf("store(100) trapped %v", tr)
	}
	if got := binary.LittleEndian.Uint32(h.mem[100:]); got != 0xdeadbeef {
		t.Errorf("the image holds %#x at 100 after a compiled store of 0xdeadbeef", got)
	}
	binary.LittleEndian.PutUint32(h.mem[page-4:], 99)
	if r, tr := run(t, ci, fnLoad, page-4); tr != TrapNone || uint32(r[0]) != 99 {
		t.Errorf("load(%d) = %v, %v; want the 99 the host wrote", page-4, r, tr)
	}
	for _, a := range []uint64{page - 3, page, 0xffffffff} {
		if _, tr := run(t, ci, fnLoad, a); tr != TrapMemoryOutOfBounds {
			t.Errorf("load(%#x) on a one-page memory trapped %v, want out of bounds", a, tr)
		}
	}
}

// The memory slice's witness (ADR 0204): a grow on the tier runs the host's grow, and the store after
// it, past the end the memory grew from, reaches the new image. A grow past the maximum returns -1 and
// changes nothing.
//
// NEUTER, run (2026-12-28, darwin/arm64): Call's grow exit without its bindMemory. The store past the
// old end traps out of bounds, because compiled code reloads the length the exit left unchanged, and
// this test fails on its first assertion.
func TestAGrowOnTheTierIsSeenByTheAccessAfterIt(t *testing.T) {
	ci, h := memInstance(t)
	old := h.mem
	if r, tr := run(t, ci, fnGrowStore, 1, page+16); tr != TrapNone || uint32(r[0]) != 1 {
		t.Fatalf("growStore(1, %d) = %v, %v; want the old size 1", page+16, r, tr)
	}
	if len(h.mem) != 2*page || &h.mem[0] == &old[0] {
		t.Fatalf("the host's memory is %d bytes after the grow, and was moved: %v", len(h.mem), &h.mem[0] != &old[0])
	}
	if got := binary.LittleEndian.Uint32(h.mem[page+16:]); got != 7 {
		t.Errorf("the grown image holds %d at %d, want the 7 compiled code stored", got, page+16)
	}
	if got := binary.LittleEndian.Uint32(h.mem[8:]); got != 42 {
		t.Errorf("the grow lost the data segment's 42: %d", got)
	}
	if r, tr := run(t, ci, fnSize); tr != TrapNone || uint32(r[0]) != 2 {
		t.Errorf("size() = %v, %v after the grow, want 2", r, tr)
	}
	if r, tr := run(t, ci, fnGrowStore, 2, 0); tr != TrapNone || int32(r[0]) != -1 {
		t.Errorf("growStore(2, 0) past the maximum of 3 = %v, %v; want -1", r, tr)
	}
	if len(h.mem) != 2*page {
		t.Errorf("a failed grow left the memory at %d bytes", len(h.mem))
	}
}

// A bulk instruction of at most one chunk runs inline, and a longer one leaves to the host, which on
// the interpreter is its own chunked instruction with its polls (ADR 0204, Amendment 1). Both write
// the same bytes.
func TestALongBulkInstructionLeavesToTheHost(t *testing.T) {
	h := &testHost{mem: make([]byte, 2*page), max: 3}
	ci, err := compileWat(t, memSrc).NewInstance(Binding{}, h)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		fn    int
		args  []uint64
		bulks int
	}{
		{fnFill, []uint64{0, 0x5a, frontend.BulkChunk}, 0},
		{fnFill, []uint64{0, 0x6b, frontend.BulkChunk + 1}, 1},
		{fnCopy, []uint64{page, 0, frontend.BulkChunk}, 1},
		{fnCopy, []uint64{page - 1, 0, frontend.BulkChunk + 1}, 2},
	} {
		if _, tr := run(t, ci, c.fn, c.args...); tr != TrapNone {
			t.Fatalf("function %d%v trapped %v", c.fn, c.args, tr)
		}
		if h.bulks != c.bulks {
			t.Errorf("after function %d%v the host ran %d long bulk instructions, want %d", c.fn, c.args, h.bulks, c.bulks)
		}
	}
	want := make([]byte, 2*page)
	for i := range frontend.BulkChunk + 1 {
		want[i] = 0x6b
	}
	copy(want[page:], want[:frontend.BulkChunk])
	copy(want[page-1:], want[:frontend.BulkChunk+1])
	if !bytes.Equal(h.mem, want) {
		t.Errorf("the fills and copies left the image differing from Go's own")
	}
}

// memory.fill and memory.copy run on the host's image through memmove, an overlapping copy moves the
// bytes as if through a buffer, and each traps out of bounds before it writes, even at size 0 past the
// end.
func TestCompiledFillAndCopyMoveTheHostsBytes(t *testing.T) {
	ci, h := memInstance(t)
	if _, tr := run(t, ci, fnFill, 200, 0xab, 100); tr != TrapNone {
		t.Fatalf("fill trapped %v", tr)
	}
	if !bytes.Equal(h.mem[200:300], bytes.Repeat([]byte{0xab}, 100)) || h.mem[199] != 0 || h.mem[300] != 0 {
		t.Errorf("fill(200, 0xab, 100) wrote %x", h.mem[199:301])
	}
	for i := range 16 {
		h.mem[1000+i] = byte(i)
	}
	if _, tr := run(t, ci, fnCopy, 1004, 1000, 16); tr != TrapNone {
		t.Fatalf("copy trapped %v", tr)
	}
	want := []byte{0, 1, 2, 3, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	if !bytes.Equal(h.mem[1000:1020], want) {
		t.Errorf("an overlapping copy left %v, want %v", h.mem[1000:1020], want)
	}
	before := bytes.Clone(h.mem)
	for _, c := range []struct {
		fn   int
		args []uint64
	}{
		{fnFill, []uint64{page - 10, 1, 11}},
		{fnFill, []uint64{page + 1, 1, 0}},
		{fnCopy, []uint64{page - 10, 0, 11}},
		{fnCopy, []uint64{0, page - 10, 11}},
		{fnCopy, []uint64{page + 1, 0, 0}},
	} {
		if _, tr := run(t, ci, c.fn, c.args...); tr != TrapMemoryOutOfBounds {
			t.Errorf("function %d%v trapped %v, want out of bounds", c.fn, c.args, tr)
		}
	}
	if !bytes.Equal(h.mem, before) {
		t.Errorf("a trapping fill or copy wrote to the image")
	}
}
