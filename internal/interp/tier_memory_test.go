//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package interp

import (
	"testing"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/compile/frontend"
	"github.com/scttfrdmn/burroughs/internal/text"
	"github.com/scttfrdmn/burroughs/internal/validate"
)

// tierModule encodes, decodes and validates src, which the tier requires of a module it compiles.
func tierModule(t *testing.T, src string) *binary.Module {
	t.Helper()
	img, err := text.EncodeModule([]byte(src))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	m, err := binary.DecodeModule(img)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, err := validate.Module(m); err != nil {
		t.Fatalf("validate: %v", err)
	}
	return m
}

func call1(t *testing.T, in *Instance, name string, args ...Value) int32 {
	t.Helper()
	out, err := in.Invoke(name, args...)
	if err != nil {
		t.Fatalf("%s%v: %v", name, args, err)
	}
	if len(out) != 1 {
		return 0
	}
	return int32(uint32(out[0].Bits))
}

// The memory slice's witness at the interpreter's seam (ADR 0204). A compiled module and an
// interpreted one share a memory, the first defining and exporting it and the second importing it,
// instantiated with the tier off. A grow on the tier is the interpreter's own: the
// importer's memory.size agrees with it and loads what the tier stored past the old end. A grow on the
// interpreter, which may move the image, is seen by the tier's next entry.
//
// NEUTER, run (2026-12-28, darwin/arm64): Call's grow exit without its bindMemory. The compiled
// growStore traps "out of bounds memory access" at its store past the old end, and this test fails at
// its first growStore.
//
// NEUTER, run (2026-12-28, darwin/arm64): Call's entry without its bindMemory, the grow exit's kept.
// The tier's load past the end the interpreter grew from traps "out of bounds memory access", because
// the length it reads is the one its own last grow wrote.
func TestTheTierAndTheInterpreterShareOneMemory(t *testing.T) {
	t.Setenv("BURROUGHS_COMPILER", "1")
	ex, trap, err := InstantiateLinked(tierModule(t, `(module
	  (memory (export "mem") 1 4)
	  (func (export "growStore") (param i32 i32) (result i32) (local i32)
	    local.get 0 memory.grow local.set 2
	    local.get 1 i32.const 7 i32.store
	    local.get 2)
	  (func (export "load") (param i32) (result i32) local.get 0 i32.load))`), nil)
	if err != nil || trap != nil {
		t.Fatalf("exporter: %v, %v", trap, err)
	}
	if ex.tier.ci == nil {
		t.Fatal("the exporter was not compiled, so this test would judge only the interpreter")
	}
	t.Setenv("BURROUGHS_COMPILER", "0") // read at each instantiation, so the importer is the interpreter's
	im, trap, err := InstantiateLinked(tierModule(t, `(module
	  (import "x" "mem" (memory 1))
	  (func (export "size") (result i32) memory.size)
	  (func (export "load") (param i32) (result i32) local.get 0 i32.load)
	  (func (export "grow") (param i32) (result i32) local.get 0 memory.grow)
	  (func (export "store") (param i32 i32) local.get 0 local.get 1 i32.store))`),
		func(_, name string) (Extern, bool) { return ex.Export(name) })
	if err != nil || trap != nil {
		t.Fatalf("importer: %v, %v", trap, err)
	}
	if im.tier.ci != nil {
		t.Fatal("the importer was compiled, so the memory.size it reports is not the interpreter's")
	}

	if got := call1(t, ex, "growStore", I32(1), I32(page1+16)); got != 1 {
		t.Fatalf("the tier's grow returned %d, want the old size 1", got)
	}
	if got := call1(t, im, "size"); got != 2 {
		t.Errorf("the interpreter's memory.size is %d after the tier grew the memory to 2", got)
	}
	if got := call1(t, im, "load", I32(page1+16)); got != 7 {
		t.Errorf("the interpreter loads %d past the old end, where the tier stored 7", got)
	}

	if got := call1(t, im, "grow", I32(1)); got != 2 {
		t.Fatalf("the interpreter's grow returned %d, want the old size 2", got)
	}
	call1(t, im, "store", I32(2*page1+4), I32(9))
	if got := call1(t, ex, "load", I32(2*page1+4)); got != 9 {
		t.Errorf("the tier loads %d past the end the interpreter grew from, where it stored 9", got)
	}
	if got := call1(t, ex, "growStore", I32(1), I32(3*page1+8)); got != 3 {
		t.Errorf("the tier's second grow returned %d, want the old size 3", got)
	}
	if got := call1(t, ex, "growStore", I32(1), I32(0)); got != -1 {
		t.Errorf("a grow past the maximum of 4 returned %d, want -1", got)
	}
}

// page1 is one Wasm page in bytes, as an int32 address.
const page1 = 65536

// The tier runs a bulk instruction inline only up to the interpreter's chunk, so the two constants
// are one fact in two packages (ADR 0204, Amendment 1). TestAStopLandsInsideABulkCopy and its fill
// twin are what witness the long arm under the tag: they compile, and a stop lands inside the copy.
func TestTheTiersBulkThresholdIsTheInterpretersChunk(t *testing.T) {
	if frontend.BulkChunk != bulkChunk {
		t.Errorf("the tier runs up to %d bytes inline and the interpreter polls every %d", frontend.BulkChunk, bulkChunk)
	}
}
