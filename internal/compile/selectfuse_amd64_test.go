//go:build burroughs_compiler && linux

package compile

import (
	"context"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/compile/backend"
	"github.com/scttfrdmn/burroughs/internal/compile/frontend"
	"github.com/scttfrdmn/burroughs/internal/compile/ssa"
	"github.com/scttfrdmn/burroughs/internal/compile/wazevoapi"
	"github.com/scttfrdmn/burroughs/internal/text"
	"github.com/scttfrdmn/burroughs/internal/validate"
)

// selectSrc's only integer compare feeds a select, so amd64's lowerSelect fuses it into the select's
// flags and the compare has no other reader.
const selectSrc = `(module
  (func $f (param i32 i32 i32 i32) (result i32)
    (select (local.get 0) (local.get 1) (i32.lt_s (local.get 2) (local.get 3)))))`

// A compare that amd64's lowerSelect fuses into its flags is lowered once (#1928). wazero v1.12.0 called
// the instruction's Lowered getter where MarkLowered was meant, so the block's lowering loop reached the
// compare again and materialised it as a cmp and a setcc that nothing reads. Answers were unaffected,
// so only the emitted code shows it.
//
// Its neuter is the getter restored in lowerSelect. Neuter, run (2026-12-30, linux/amd64 on janus): one
// setcc in the function's code.
func TestASelectsFusedCompareIsLoweredOnce(t *testing.T) {
	img, err := text.EncodeModule([]byte(selectSrc))
	if err != nil {
		t.Fatal(err)
	}
	bm, err := binary.DecodeModule(img)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := validate.Module(bm); err != nil {
		t.Fatal(err)
	}
	m, d := adapt(bm)
	if d != nil {
		t.Fatalf("declined: %v", d)
	}
	ctx := context.Background()
	b := ssa.NewBuilder()
	be := backend.NewCompiler(ctx, newMachine(), b)
	offsets := wazevoapi.NewModuleContextOffsetData(m, false)
	fe := frontend.NewFrontendCompiler(m, b, &offsets, false, false, false)
	code := &m.CodeSection[0]
	typ := m.FunctionSection[0]
	fe.Init(0, typ, &m.TypeSection[typ], code.LocalTypes, code.Body, false, code.BodyOffsetInCodeSection)
	be.Init()
	fe.LowerToSSA()
	b.RunPasses()
	if _, _, err := be.Compile(ctx); err != nil {
		t.Fatal(err)
	}

	var setcc, cmov int
	asm := be.Format()
	for _, line := range strings.Split(asm, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "set"):
			setcc++
		case strings.HasPrefix(line, "cmov"):
			cmov++
		}
	}
	// The select is the function's one cmov, so a cmov count of 0 means the shape this asks about was not
	// compiled, and the setcc count would read 0 for that reason.
	if cmov != 1 {
		t.Fatalf("found %d cmov in the function's code; want 1, the select's:\n%s", cmov, asm)
	}
	if setcc != 0 {
		t.Errorf("found %d setcc in the function's code; want 0, since the select's compare is fused into its flags and has no other reader:\n%s", setcc, asm)
	}
}
