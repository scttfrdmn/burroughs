//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package compile

import (
	"runtime"
	"testing"
	"time"
	"weak"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/text"
	"github.com/scttfrdmn/burroughs/internal/validate"
)

// ADR 0208, Amendment 1, item 6: CompileShared's entry for a module lives only while the module does, so a process
// that decodes many modules, as the spec lane does, holds none of them past its last instance. The compiled module
// names nothing of the decoded one, so the module can be collected while the entry holds its compile.
//
// NEUTER, run (2026-12-31, darwin/arm64): CompileShared's cleanup not added: "the entry outlived its module".
func TestASharedCompileIsDroppedWithItsModule(t *testing.T) {
	k := compileSharedWat(t, `(module (func (export "f") (result i32) i32.const 7))`)
	if _, ok := shared.Load(k); !ok {
		t.Fatal("CompileShared kept no entry for the module it compiled")
	}
	for deadline := time.Now().Add(10 * time.Second); ; {
		runtime.GC()
		if _, ok := shared.Load(k); !ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the entry outlived its module: collected %v, entry still held after 10 s of collections", k.Value() == nil)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// compileSharedWat decodes src and compiles it through CompileShared, and returns only a weak pointer to the module,
// so nothing the caller holds keeps it alive.
func compileSharedWat(t *testing.T, src string) weak.Pointer[binary.Module] {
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
	if _, d := CompileShared(m); d != nil {
		t.Fatalf("declined: %v", d)
	}
	return weak.Make(m)
}
