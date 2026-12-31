// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package component

import (
	"slices"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/compile"
)

// shimReasons are the two reasons a fork-built component's core instances other than its program decline for (ADR
// 0208, "What stays declined"). wit-component's shim exports its `$imports` table. Its fixup imports that table and
// defines no function, and adapt asks for a function before it asks about tables, so the fixup's reason is `no
// function`. Neither can be a Go program's: every one defines functions, and none exports a table.
var shimReasons = []string{"exported table", "no function"}

// onTierRow is a test of this package run whole on the tier, and the fewest core instances it must compile: one for
// each program it instantiates.
type onTierRow struct {
	name     string
	programs int
	run      func(*testing.T)
}

// runOnTier runs each row as a subtest and reads the tier's counts around it. The count is held at or above the
// row's programs, and no core instance may decline for any reason but the shim's and the fixup's. So a program
// declined anywhere in the row fails it by its reason, whatever else compiled.
//
// compile.Counts is the process's, so a row's own instances are counted only because no other test of this package
// runs beside a test that does not call t.Parallel.
func runOnTier(t *testing.T, rows []onTierRow) {
	t.Helper()
	t.Setenv("BURROUGHS_COMPILER", "1")
	for _, w := range rows {
		t.Run(w.name, func(t *testing.T) {
			compiledBefore, declinedBefore := compile.Counts()
			w.run(t)
			compiledAfter, declinedAfter := compile.Counts()
			compiled := compiledAfter - compiledBefore
			declined := map[string]int{}
			for r, n := range declinedAfter {
				if d := n - declinedBefore[r]; d > 0 && !slices.Contains(shimReasons, r) {
					declined[r] = d
				}
			}
			t.Logf("%s: the tier compiled %d instances; declined beyond the shim's and fixup's: %v", w.name, compiled,
				declined)
			if len(declined) != 0 {
				t.Errorf("%s: declined %v, so a program ran on the interpreter", w.name, declined)
			}
			if compiled < w.programs {
				t.Errorf("%s: the tier compiled %d instances, want at least the %d programs it runs", w.name, compiled,
					w.programs)
			}
		})
	}
}

// TestEveryCensusWitnessRunsItsProgramOnTheTier is ADR 0208's reach witness (C2 of #1933, #1940): each of the
// census's seven requirement witnesses (internal/testenv/testdata/host-clause-census.tsv) runs with the tier
// compiling every core instance of its components but the shim's and the fixup's, on each profile it runs. A
// witness the tier declined would pass on the interpreter, so a green witness says nothing about the tier unless
// this holds beside it. Each witness instantiates at least one fork-built program per profile.
//
// NEUTER, run (2026-12-31, darwin/arm64): tierInit's decline of a core instance with a canon import restored. Every
// row fails twice: "declined map[canon import:N], so a program ran on the interpreter", and a compiled count of 0.
// Unneutered, each row's count equals the number of programs it runs: 2 for M-1, section 4, section 6 and SP-3, 1
// for section 2 and T-5.3, and 3 for section 5.
func TestEveryCensusWitnessRunsItsProgramOnTheTier(t *testing.T) {
	runOnTier(t, []onTierRow{
		{"M-1", 2, TestM1GrowsInPlaceOnBothWasip3Profiles},
		{"section 2", 1, TestThreadedProfileReachesSection2},
		{"T-5.3", 1, TestThreadedProfileReachesT53},
		{"section 4", 2, TestSection4BoundaryOnBothWasip3Profiles},
		{"section 5", 2, TestSection5OnBothWasip3Profiles},
		{"section 6", 2, TestSection6OnBothWasip3Profiles},
		{"SP-3", 2, TestSP3TimerWakesArriveAsSetEventsOnBothWasip3Profiles},
	})
}

// TestAnAsyncLiftsCallbackRunsOnTheTier is ADR 0208's callback witness. The fork's Go programs lift `run` without
// `async`, so the census witnesses run no callback loop. Each row here is an async callback lift whose core instance
// the tier compiles, judged by its own test's oracle:
//   - exit: the callee's task.return resolves the call with 42, wasmtime's reading;
//   - yield: a YIELD re-enters the callback, which traps unless its event is all zero;
//   - string: task.return's string is lifted before the guest overwrites its buffer;
//   - realloc: a realloc under an async lift runs with its own context.
//
// NEUTER, run (2026-12-31, darwin/arm64): TestEveryCensusWitnessRunsItsProgramOnTheTier's. Every row fails twice, as
// there.
func TestAnAsyncLiftsCallbackRunsOnTheTier(t *testing.T) {
	runOnTier(t, []onTierRow{
		{"exit", 1, TestAsyncLiftExitOnlyResolvesViaTaskReturn},
		{"yield", 1, TestYieldReentersTheCallbackWithNoEvent},
		{"string", 1, TestTaskReturnLiftsItsStringResultBeforeTheGuestReusesTheBuffer},
		{"realloc", 1, TestReallocRunsWithItsOwnContextUnderAnAsyncLift},
	})
}
