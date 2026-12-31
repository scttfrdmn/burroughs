//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package compile

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/compile/backend"
	"github.com/scttfrdmn/burroughs/internal/compile/ssa"
	"github.com/scttfrdmn/burroughs/internal/compile/wasm"
	"github.com/scttfrdmn/burroughs/internal/compile/wazevoapi"
	"github.com/scttfrdmn/burroughs/internal/text"
	"github.com/scttfrdmn/burroughs/internal/validate"
)

// ablateSrc's $f holds one of each shape ADR 0209's three ablations remove code from: a function entry and a
// loop header, which the poll guards; a direct call, which the depth count brackets; and an f64.add, whose
// result amd64 canonicalises.
const ablateSrc = `(module
  (func $leaf (param f64) (result f64) (local.get 0))
  (func $f (param i32 f64) (result f64)
    (loop $l
      (local.set 1 (f64.add (call $leaf (local.get 1)) (local.get 1)))
      (br_if $l (local.tee 0 (i32.sub (local.get 0) (i32.const 1)))))
    (local.get 1)))`

// listing is the backend's listing of local function fn of src, lowered by newFrontend, the frontend
// compileModule lowers every function with. So it is the code the build under test runs.
func listing(t *testing.T, src string, fn int) string {
	t.Helper()
	img, err := text.EncodeModule([]byte(src))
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
	fe := newFrontend(m, b, &offsets)
	code := &m.CodeSection[fn]
	typ := m.FunctionSection[fn]
	fe.Init(wasm.Index(fn), typ, &m.TypeSection[typ], code.LocalTypes, code.Body, false, code.BodyOffsetInCodeSection)
	be.Init()
	fe.LowerToSSA()
	b.RunPasses()
	if _, _, err := be.Compile(ctx); err != nil {
		t.Fatal(err)
	}
	return be.Format()
}

// Each seam's mark in $f's listing, read from the listing on both ISAs:
//   - the poll is the only code that touches the execution context's countdown, and the depth count the only
//     code that touches its call depth, so each mark is its field's access, as this ISA writes it. The poll's
//     slow path is no mark: arm64 lists it as poll_call, but amd64's listing is taken after the call is
//     expanded, and shows only a callq through the stack (read on janus, 2026-12-31);
//   - a canonicalised result's NaN test is $f's only float compare: ucomisd on amd64. arm64's fcmp is the
//     same test, which it never emits for this, since it canonicalises nothing.
var (
	pollMark  = field(wazevoapi.ExecutionContextOffsetPollCountdown)
	depthMark = field(wazevoapi.ExecutionContextOffsetCallDepth)
	nanMark   = map[string]string{"amd64": "ucomis", "arm64": "fcmp"}[runtime.GOARCH]
)

// field is how this ISA's listing writes an access at offset off from a base register: on amd64 the decimal
// offset before the parenthesised register, 1240(%rax), and on arm64 the hexadecimal immediate inside the
// brackets, as this format's string spells it.
func field(off wazevoapi.Offset) string {
	if runtime.GOARCH == "amd64" {
		return fmt.Sprintf("%d(%%", off)
	}
	return fmt.Sprintf("#%#x]", off)
}

// Each of ADR 0209's ablation tags removes its seam from the compiled code, and nothing else does: the
// backend's listing of one function shows the seam gone in the tag's build and present in the build without
// it. So an ablation arm cannot silently measure nothing.
//
// This runs in the compiler lane, where it is the neuter of each tag's run: no tag is set, and every seam is
// present, except amd64's NaN canonicalisation on arm64, which has none (ADR 0203). Under each tag it runs in
// TestEveryAblationArmBuildsAndRemovesItsSeam, which no lane reaches otherwise.
func TestEachAblationRemovesItsSeamFromTheListing(t *testing.T) {
	asm := listing(t, ablateSrc, 1)
	for _, s := range []struct {
		seam, tag, mark string
		ablated, want   bool
	}{
		{"the poll", "burroughs_ablate_poll", pollMark, ablatePoll, !ablatePoll},
		{"the call-depth count", "burroughs_ablate_depth", depthMark, ablateDepth, !ablateDepth},
		{"NaN canonicalisation", "burroughs_ablate_nan", nanMark, ablateNaN, canonicaliseNaN && !ablateNaN},
	} {
		if got := strings.Contains(asm, s.mark); got != s.want {
			t.Errorf("%s: %q in the listing is %v; want %v in this build (%s set: %v):\n%s",
				s.seam, s.mark, got, s.want, s.tag, s.ablated, asm)
		}
	}
}

// ablationArms are ADR 0209's measurement-only builds, each its tags past burroughs_compiler. tier-exits is the
// unmeasured exit-count build the reading prices the runtime half by.
var ablationArms = []struct{ name, tags, witness string }{
	{"tier-nonan", "burroughs_ablate_nan", "TestEachAblationRemovesItsSeamFromTheListing"},
	{"tier-nopoll", "burroughs_ablate_poll", "TestEachAblationRemovesItsSeamFromTheListing"},
	{"tier-nodepth", "burroughs_ablate_depth", "TestEachAblationRemovesItsSeamFromTheListing"},
	{
		"tier-none", "burroughs_ablate_nan,burroughs_ablate_poll,burroughs_ablate_depth",
		"TestEachAblationRemovesItsSeamFromTheListing",
	},
	{"tier-exits", "burroughs_exitcount", "TestEveryReturnToGoIsCounted"},
}

// Every arm ADR 0209 builds compiles, and its witness passes under its own tags: cmd/burroughs is built with
// them, and the package's witness for them is run with them. No lane runs under these tags, so this is what
// keeps them from rotting (ADR 0209, Consequences). The go command is the one this test was built by, since
// go test puts its GOROOT's bin first on the test's PATH, and GOTOOLCHAIN is make's.
//
// NEUTER, run (2026-12-31, darwin/arm64, and linux/amd64 on janus): newFrontend does not apply the tags. Each
// ablation arm then fails on its seam's mark, except tier-nonan on arm64, which has no seam to remove.
func TestEveryAblationArmBuildsAndRemovesItsSeam(t *testing.T) {
	if ablateNaN || ablatePoll || ablateDepth || ExitCounts() != nil {
		t.Fatal("this is an arm's own build, which runs only its witness; the arms are built from the build without their tags")
	}
	dir := t.TempDir()
	for _, a := range ablationArms {
		t.Run(a.name, func(t *testing.T) {
			tags := "burroughs_compiler," + a.tags
			if out, err := exec.Command("go", "build", "-tags", tags, "-o", filepath.Join(dir, a.name),
				"github.com/scttfrdmn/burroughs/cmd/burroughs").CombinedOutput(); err != nil {
				t.Fatalf("go build -tags %s ./cmd/burroughs: %v\n%s", tags, err, out)
			}
			out, err := exec.Command("go", "test", "-v", "-tags", tags, "-run", "^"+a.witness+"$",
				"github.com/scttfrdmn/burroughs/internal/compile").CombinedOutput()
			if err != nil {
				t.Fatalf("go test -tags %s -run %s ./internal/compile: %v\n%s", tags, a.witness, err, out)
			}
			// A filter that matches nothing passes, so the witness's own PASS line is what is read.
			if !strings.Contains(string(out), "--- PASS: "+a.witness+" ") {
				t.Fatalf("go test -tags %s ran no %s:\n%s", tags, a.witness, out)
			}
		})
	}
}
