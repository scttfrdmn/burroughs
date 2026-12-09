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
// criterion or a flipped gate. Neither exists here. The gate has existed since D1 (#1525), and
// what turning it on does to this lane is asserted by TestEachDefaultOffGateOnItsOwnLane's
// off-board row (offBoardGates) rather than by a column here, since no flip is scheduled to give a
// per-file bit a subject.
type stackSwitchingLaneRow struct {
	Heads                                                map[string]int
	Pass, Fail, Unsupported, Gated, Unimplemented, Bound int
}

// stackSwitchingLane is the pinned board for testdata/spec/proposals/stack-switching at the
// stack-switching pin f0b43ef, under DefaultFeatures plus GC, exception handling and stack
// switching.
//
// **A reading, not a forecast, and pasted from the literal the test prints.** This is E3's
// reading (#1528, ADR 0164 (n), (o)): the interpreter executes all seven instructions, and the
// proposal's own suite is green on every column, which is the gate's acceptance condition (contract
// §9) and not its flip. The lane's first board (#1518) was taken before the proposal decoded, and
// every column has moved since. Re-pin from the printed literal and say which way each column went.
//
// **What E3 moved: cont.wast's pass 71 → 75 and its unimplemented 4 → 0, and nothing else.** The 4
// were the vectors that reached `switch`, and each now passes. NEUTER, run (2026-12-08,
// darwin/arm64): `switchTo`'s install without the `moveIn` of the switch's arguments. cont.wast reads
// 74 pass and 1 fail, "engine invariant broken: stack has 0 values, an instruction wanted 1".
//
// **What E2 moved: cont.wast's pass 57 → 71 and its unimplemented 18 → 4, and resume_throw.wast's
// pass 16 → 27 and its unimplemented 11 → 0, and nothing else.** No vector fails. The 4 left reach
// `switch`, which is all of E1's count for it (4). E1 moved cont.wast's pass 39 → 57 and its
// unimplemented 36 → 18.
//
// What D1's reading said, decomposed by the run's own buckets rather than read off the totals:
// **no vector fails.** The two validation files pass whole, every module in the other two decodes,
// validates and instantiates, and every action that reaches a continuation instruction is
// `unimplemented` against CapContinuations (#1526): the engine reached what it does not have, so
// the vector's expectation was never judged. That includes the five `assert_suspension` vectors,
// which the harness now reads (ADR 0163 (h)); they were the lane's whole `unsupported` column.
// `Bound` is cont.wast's three `register` commands. The figures are in the run's census line and
// not here, for the reason threads_lane_test.go gives at the end of TestThreadsProposalLane's doc:
// a transcribed aggregate has no instrument.
var stackSwitchingLane = map[string]stackSwitchingLaneRow{
	"cont.wast": {
		Heads: map[string]int{"assert_exception": 3, "assert_invalid": 15, "assert_return": 21, "assert_suspension": 5, "assert_trap": 7, "module": 24, "register": 3},
		Pass:  75, Fail: 0, Unsupported: 0, Gated: 0, Unimplemented: 0, Bound: 3,
	},
	"resume_throw.wast": {
		Heads: map[string]int{"assert_exception": 2, "assert_invalid": 5, "assert_return": 5, "assert_trap": 4, "module": 11},
		Pass:  27, Fail: 0, Unsupported: 0, Gated: 0, Unimplemented: 0, Bound: 0,
	},
	"validation.wast": {
		Heads: map[string]int{"assert_invalid": 40, "module": 5},
		Pass:  45, Fail: 0, Unsupported: 0, Gated: 0, Unimplemented: 0, Bound: 0,
	},
	"validation_gc.wast": {
		Heads: map[string]int{"assert_invalid": 5, "module": 7},
		Pass:  12, Fail: 0, Unsupported: 0, Gated: 0, Unimplemented: 0, Bound: 0,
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
// And `StackSwitching` itself since D1 (#1525), which is what lets the lane ask the proposal's
// questions at all; with it off, every module that spells the proposal is declined.
//
// # The fourth column, after its owner retired
//
// CapContinuations was a run-time capability, so no corpus walk over `Needs` could see its use,
// and this test was its owner: every `unimplemented` vector here had to be booked against it, per
// file. It retired at E3 (#1528, ADR 0164 (o)) with the column at 0, and engineCapabilities declares
// it. The pins above read that 0, and the check below says the stronger thing a 0 total cannot:
// that nothing is booked against any capability at all, so a declared one cannot come back here
// under a new name.
func TestStackSwitchingProposalLane(t *testing.T) {
	paths := testenv.RequireFetchedProposal(t, suiteDir, stackSwitchingProposal,
		testenv.StackSwitchingRefDecodeML, stackSwitchingLaneFiles)

	f := binary.DefaultFeatures()
	f.GC = true
	f.ExceptionHandling = true
	f.StackSwitching = true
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
		for c, n := range r.UnimplementedByCapability {
			if n != 0 {
				t.Errorf("%s: %d vectors booked unimplemented against %s; the engine executes all seven "+
					"instructions since E3 (#1528), so no gap on this lane has an owner", name, n, c)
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
