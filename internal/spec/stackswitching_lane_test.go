package spec

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/gen"
	"github.com/scttfrdmn/burroughs/internal/testenv"
)

// stackSwitchingProposal is the directory name the stack-switching vectors are copied under.
const stackSwitchingProposal = "stack-switching"

// stackSwitchingLaneFiles is the proposal's population at its pin, f0b43ef: the four files under
// `test/core/stack-switching/`, reconciled exactly, for the reason testenv.RequireProposal gives
// a four-file directory an extent rather than a floor.
const stackSwitchingLaneFiles = 4

// stackSwitchingLaneCommands is the lane's total top-level command count at that pin. Pinned as
// well as the per-file rows, for threadsLaneCommands' reason: the per-file table can be edited
// into agreement with a shrunken corpus, and one number over the whole lane is the arm that makes
// that edit visible.
const stackSwitchingLaneCommands = 162

// stackSwitchingLaneRow is one file's pinned figures: the corpus half (`Heads`, what the parser
// found) and the engine half (the six verdict columns, what the lane scored). Two tables in one
// row, as threadsLaneRow keeps them, because a pin bump moves the first and a slice of work moves
// the second.
//
// **Fewer columns than threadsLaneRow, on purpose.** That row's decline, validator-arrival and
// gate-sensitivity columns each answer a question the threads lane was asked by a stamped
// criterion or a flipped gate. Neither exists here yet: there is no `gate:stack-switching` field
// to turn off (D1, #1525, wires it), so a sensitivity bit would compare a board against itself.
// The columns arrive with the work that gives them a subject.
type stackSwitchingLaneRow struct {
	Heads                                                map[string]int
	Pass, Fail, Unsupported, Gated, Unimplemented, Bound int
}

// stackSwitchingLane is the pinned board for testdata/spec/proposals/stack-switching at the
// stack-switching pin f0b43ef, under DefaultFeatures plus GC and exception handling.
//
// **A reading, not a forecast, and pasted from the literal the test prints.** It is the lane's
// first board, taken before any of the proposal's mechanism exists (#1518): no decoder arm for
// 0xe0-0xe6, no `cont` type, no text form for any of the seven instructions. So it records where
// the proposal's own suite stands against an engine that has none of it, and every movement after
// this is D1's and E1-E3's reward figure with a subject. Re-pin from the printed literal and say
// which way each column went.
//
// What the first reading says, decomposed by the buckets and the stratum census the run prints
// rather than read off the zero: **no vector passes**, and every failure is charged to the wat
// front end — the reader or the encoder — and none to the validator, the decoder or the
// interpreter. The reader refuses `cont` and the seven mnemonics (`unknown operator cont`), so the
// modules fail at must-read and every assertion over their instances fails with them; the
// `assert_invalid` vectors fail because their modules never reach the validator that is to refuse
// them. The unsupported rows are `assert_suspension`, a command kind the harness has no reader
// for. The figures are in the run's census line and not here, for the reason threads_lane_test.go
// gives at the end of TestThreadsProposalLane's doc: a transcribed aggregate has no instrument.
var stackSwitchingLane = map[string]stackSwitchingLaneRow{
	"cont.wast": {
		Heads: map[string]int{"assert_exception": 3, "assert_invalid": 15, "assert_return": 21, "assert_suspension": 5, "assert_trap": 7, "module": 24, "register": 3},
		Pass:  0, Fail: 73, Unsupported: 5, Gated: 0, Unimplemented: 0, Bound: 0,
	},
	"resume_throw.wast": {
		Heads: map[string]int{"assert_exception": 2, "assert_invalid": 5, "assert_return": 5, "assert_trap": 4, "module": 11},
		Pass:  0, Fail: 27, Unsupported: 0, Gated: 0, Unimplemented: 0, Bound: 0,
	},
	"validation.wast": {
		Heads: map[string]int{"assert_invalid": 40, "module": 5},
		Pass:  0, Fail: 45, Unsupported: 0, Gated: 0, Unimplemented: 0, Bound: 0,
	},
	"validation_gc.wast": {
		Heads: map[string]int{"assert_invalid": 5, "module": 7},
		Pass:  0, Fail: 12, Unsupported: 0, Gated: 0, Unimplemented: 0, Bound: 0,
	},
}

// TestStackSwitchingProposalLane is the stack-switching suite lane: the four files the v0.19.0
// plan's exit is stated over (#1517), kept off the 256-file board.
//
// # Why it is a separate population
//
// For the threads lane's reasons (see testenv.ProposalPaths): folding these files into
// `suitePaths` would move the suite fetch's exact reconciliation, `MinSuiteFiles`, the
// `unsupported` ceiling and the published `256 files`, and would put a proposal's failures into
// TestAllGatesOnLeavesNothingGated, whose guarantee is that nothing hides.
//
// # Why it cannot pass by asking nothing
//
// The inputs are asserted present and reconciled to an exact extent by
// testenv.RequireFetchedProposal — not RequireProposal, whose same-checkout premise this corpus
// breaks, since `make stack-switching-ref` copies it in from the proposal's repository rather than
// the suite shipping it. The directive counts are pinned from the parser, the verdict columns are
// pinned exactly in both directions, the columns must partition each file's commands, and the lane's
// total command count is pinned on its own.
//
// # What the gates are
//
// `DefaultFeatures` plus `GC` and `ExceptionHandling`: the proposal is layered on both (`cont`
// types are GC-style defined types, and `resume_throw`/`resume_throw_ref` raise exceptions), so a
// lane without them would score the proposal's dependencies rather than the proposal. Through
// `gateLane`, the threads lane's arrangement, so all three decoding entry points carry the gates.
func TestStackSwitchingProposalLane(t *testing.T) {
	paths := testenv.RequireFetchedProposal(t, suiteDir, stackSwitchingProposal,
		testenv.StackSwitchingRefDecodeML, stackSwitchingLaneFiles)

	f := binary.DefaultFeatures()
	f.GC = true
	f.ExceptionHandling = true
	_, engineFor := gateLane(f)

	rows := map[string]stackSwitchingLaneRow{}
	tot := stackSwitchingLaneRow{Heads: map[string]int{}}
	// strata is the lane's failures by the component they are charged to: the one figure that says
	// *where* a zero-pass board stops, which no verdict column can.
	strata := map[string]int{}
	for _, p := range paths {
		name := filepath.Base(p)
		s, err := ParseFile(p)
		if err != nil {
			t.Errorf("%s: parse: %v", name, err)
			continue
		}
		heads := map[string]int{}
		for _, c := range s.Commands {
			heads[c.Head]++
			tot.Heads[c.Head]++
		}
		r := s.RunGated(engineFor())
		t.Log("\n" + r.Board())

		// The six-term partition, `Bound` included, for the reason scoreThreadsLane records paying
		// for: Result.Total() is a ratio denominator, not a partition.
		if got := r.Pass + r.Fail + r.Unsupported + r.Gated + r.Unimplemented + r.Bound; got != len(s.Commands) {
			t.Errorf("%s: verdicts sum to %d but the script has %d commands; %d vectors are unaccounted for",
				name, got, len(s.Commands), len(s.Commands)-got)
		}
		for _, fs := range r.Buckets {
			for _, fl := range fs {
				strata[fl.Stratum.String()]++
			}
		}
		rows[name] = stackSwitchingLaneRow{
			Heads: heads, Pass: r.Pass, Fail: r.Fail, Unsupported: r.Unsupported,
			Gated: r.Gated, Unimplemented: r.Unimplemented, Bound: r.Bound,
		}
		tot.Pass += r.Pass
		tot.Fail += r.Fail
		tot.Unsupported += r.Unsupported
		tot.Gated += r.Gated
		tot.Unimplemented += r.Unimplemented
		tot.Bound += r.Bound
	}

	for name, got := range rows {
		want, ok := stackSwitchingLane[name]
		if !ok {
			t.Errorf("%s has no row in stackSwitchingLane: a vector file in the lane's population "+
				"and in no pinned table is scored by nothing", name)
			continue
		}
		checkStackSwitchingRow(t, name, want, got)
	}
	for name := range stackSwitchingLane {
		if !containsBase(paths, name) {
			t.Errorf("stackSwitchingLane pins %q, which is not in %s: the row outlived its file",
				name, testenv.ProposalDir(suiteDir, stackSwitchingProposal))
		}
	}
	if n := totalHeads(tot.Heads); n != stackSwitchingLaneCommands {
		t.Errorf("the lane walked %d commands, pinned %d: the per-file rows can be edited into "+
			"agreement with a corpus that lost vectors, and this is the arm that cannot",
			n, stackSwitchingLaneCommands)
	}

	t.Logf("corpus: stack-switching pin %s (%s)", stackSwitchingPin(t),
		testenv.ProposalDir(suiteDir, stackSwitchingProposal))
	t.Logf("stack-switching lane over %d files: %d pass, %d fail, %d unsupported, %d gated, %d unimplemented, %d bound",
		len(paths), tot.Pass, tot.Fail, tot.Unsupported, tot.Gated, tot.Unimplemented, tot.Bound)
	t.Logf("directives by head: %s", headsLine(tot.Heads))
	t.Logf("failures by stratum: %s", headsLine(strata))
	t.Logf("re-pin (paste over stackSwitchingLane when a figure moves, and say which way in the PR):\n%s",
		stackSwitchingLaneLiteral(rows))
}

// stackSwitchingPin is the revision the lane's corpus was copied from, read out of the owning
// pin's fetch script through the registry rather than spelled here, so the line cannot name a
// script the corpus did not come from.
func stackSwitchingPin(t *testing.T) string {
	t.Helper()
	pin, _, ok := testenv.PinFor(testenv.StackSwitchingRefDecodeML)
	if !ok {
		t.Fatalf("no pin licenses %s", testenv.StackSwitchingRefDecodeML)
	}
	script, err := gen.FromRoot(pin.Script)
	if err != nil {
		t.Fatalf("resolving %s: %v", pin.Script, err)
	}
	rev, err := gen.PinnedRev(script)
	if err != nil {
		t.Fatalf("reading the stack-switching pin: %v\n\tThe lane cannot name the corpus it "+
			"measured, which makes every count below unattributable.", err)
	}
	return rev
}

// checkStackSwitchingRow compares one file's measurement against its pin, one column at a time,
// and the corpus half in both directions — checkThreadsRow's shape, over this row's columns.
func checkStackSwitchingRow(t *testing.T, name string, want, got stackSwitchingLaneRow) {
	t.Helper()
	for _, col := range []struct {
		what      string
		want, got int
	}{
		{"pass", want.Pass, got.Pass},
		{"fail", want.Fail, got.Fail},
		{"unsupported", want.Unsupported, got.Unsupported},
		{"gated", want.Gated, got.Gated},
		{"unimplemented", want.Unimplemented, got.Unimplemented},
		{"bound", want.Bound, got.Bound},
	} {
		if col.want != col.got {
			t.Errorf("%s: %s = %d, pinned %d.\n\tPinned exactly in both directions: a movement is "+
				"either the work this PR is for — re-pin from the printed literal and state the "+
				"direction — or a regression in a population nothing else walks.",
				name, col.what, col.got, col.want)
		}
	}
	for h, n := range got.Heads {
		if want.Heads[h] != n {
			t.Errorf("%s: %d %s directives, pinned %d — the *corpus* moved, which a pin bump does "+
				"and a slice of work does not", name, n, h, want.Heads[h])
		}
	}
	for h, n := range want.Heads {
		if _, ok := got.Heads[h]; !ok {
			t.Errorf("%s: pinned %d %s directives and the file holds none: the row is stale", name, n, h)
		}
	}
}

// stackSwitchingLaneLiteral renders a measured table as the Go literal that pins it, so a re-pin
// is a paste and not a retyped measurement.
func stackSwitchingLaneLiteral(m map[string]stackSwitchingLaneRow) string {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	sort.Strings(names)

	var b strings.Builder
	b.WriteString("var stackSwitchingLane = map[string]stackSwitchingLaneRow{\n")
	for _, n := range names {
		r := m[n]
		fmt.Fprintf(&b, "\t%q: {\n\t\tHeads: map[string]int{", n)
		heads := make([]string, 0, len(r.Heads))
		for h := range r.Heads {
			heads = append(heads, h)
		}
		sort.Strings(heads)
		for i, h := range heads {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "%q: %d", h, r.Heads[h])
		}
		fmt.Fprintf(&b, "},\n\t\tPass: %d, Fail: %d, Unsupported: %d, Gated: %d, Unimplemented: %d, Bound: %d,\n\t},\n",
			r.Pass, r.Fail, r.Unsupported, r.Gated, r.Unimplemented, r.Bound)
	}
	b.WriteString("}\n")
	return b.String()
}
