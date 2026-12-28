//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package compile

import (
	"testing"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/compile/frontend"
	"github.com/scttfrdmn/burroughs/internal/compile/ssa"
	"github.com/scttfrdmn/burroughs/internal/compile/wazevoapi"
	"github.com/scttfrdmn/burroughs/internal/text"
	"github.com/scttfrdmn/burroughs/internal/validate"
)

// fuseSrc's loop branches back on a compare, to a header with two predecessors, so the back edge is
// critical and the layout pass splits it. Its header also polls, and the poll's countdown branch is
// critical too: the poll's slow block has two predecessors (ADR 0206).
const fuseSrc = `(module
  (func $f (param $n i32) (result i32)
    (loop $l
      (local.set $n (i32.sub (local.get $n) (i32.const 1)))
      (br_if $l (i32.gt_s (local.get $n) (i32.const 0))))
    (local.get $n)))`

// A conditional branch on a split critical edge stays in its compare's instruction group, so the backend
// can fuse the compare into it (ADR 0206, Amendment 1). The layout pass replaces such a branch with a new
// instruction, and the backend fuses an icmp into a branch only within one group. Allocated with group 0,
// the new branch made every compare on a split edge materialise its result and test it.
//
// Its neuter is splitCriticalEdge not copying the group. Neuter, run (2026-12-28, darwin/arm64): all
// three branches on an icmp were in group 0, against their compares' 1, 9 and 16.
func TestASplitEdgesBranchKeepsItsComparesGroup(t *testing.T) {
	img, err := text.EncodeModule([]byte(fuseSrc))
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
	b := ssa.NewBuilder()
	offsets := wazevoapi.NewModuleContextOffsetData(m, false)
	fe := frontend.NewFrontendCompiler(m, b, &offsets, false, false, false)
	code := &m.CodeSection[0]
	typ := m.FunctionSection[0]
	fe.Init(0, typ, &m.TypeSection[typ], code.LocalTypes, code.Body, false, code.BodyOffsetInCodeSection)
	fe.LowerToSSA()
	b.RunPasses()

	var pairs int
	for blk := b.BlockIteratorReversePostOrderBegin(); blk != nil; blk = b.BlockIteratorReversePostOrderNext() {
		for i := blk.Root(); i != nil; i = i.Next() {
			if op := i.Opcode(); op != ssa.OpcodeBrz && op != ssa.OpcodeBrnz {
				continue
			}
			cond, _, _ := i.BranchData()
			def := b.InstructionOfValue(cond)
			if def == nil || def.Opcode() != ssa.OpcodeIcmp {
				continue
			}
			pairs++
			if def.GroupID() != i.GroupID() {
				t.Errorf("a %s on an icmp is in group %d, and its icmp in group %d: the backend cannot fuse them", i.Opcode(), i.GroupID(), def.GroupID())
			}
		}
	}
	// The countdown branches of the entry's poll and the header's, and the loop's back edge.
	if pairs != 3 {
		t.Errorf("found %d conditional branches on an icmp; want 3, two polls' and the loop's", pairs)
	}
}
