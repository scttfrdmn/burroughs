// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package wasi

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// c2StatsRE finds go-notebook's stats line, which a headless run prints on stderr under NOTEBOOK_STATS=1.
var c2StatsRE = regexp.MustCompile(`\{"event":"stats"[^}\n]*\}`)

// c2Stats is the stats line's fields this witness reads.
type c2Stats struct {
	GOMAXPROCS   int  `json:"gomaxprocs"`
	PeakInFlight int  `json:"peakInFlight"`
	Serial       bool `json:"serial"`
}

// TestGoNotebooksEnsembleRunsItsSiblingCellsOnAsManyAgentsAsGOMAXPROCSGivesIt is ADR 0201's in-tree witness (C2 of
// #1845, #1854). `testdata/c2ensemble/ensemble.wasm` is go-notebook's ensemble notebook, its generated main compiled
// by the Phase 4 fork (see its PROVENANCE). It runs at n=10 through `Run`, with the environment giving GOMAXPROCS, in
// three configurations, on one artifact. Each run must:
//   - **compute the native answer:** its stdout is byte for byte `expected-n10.json`, the notebook's own native build
//     on stock go1.27.3;
//   - **at width 1, have one cell in flight at a time:** the stats line's `peakInFlight` is 1. That is a premise
//     about this fork, not about Go: natively, async preemption interleaves the cells and the mark reads 8 at width
//     1. On the fork a cell, once running, ran to completion on the population in ADR 0201's Context;
//   - **at width 4, have cells in flight at once:** `peakInFlight` is at least 2;
//   - **under `--serial` at width 4, have one cell in flight at a time:** go-notebook's own neuter, with the agents
//     available and the scheduler declining them. The stdout is unchanged.
//
// **This witness is of concurrency, and it does not fail on an engine that serialises its agents.** That neuter was
// run (never committed, darwin/arm64, 2026-12-23): C1's one-slot semaphore at the five places `world.executing`
// moves. Every row passed and every stdout was native's. The width-4 row read a `peakInFlight` of 3 and took 3.06 s,
// against procs1's 3.11 s. A cell allocates, so a collection's stop-the-world parks the M running it mid-cell, and the
// slot passes to an M that starts another. So cells were in flight at once, and no two ran at once. Parallelism is
// the measured run's claim, read from the speedup with one host core (pin8) as its neuter (ADR 0199). In-tree, it is
// C1's witness that fails under this neuter, because its chunks do not allocate.
//
// **The engine's `PeakExecutingAgents` is logged, not asserted.** It read 2 at width 1, because the scheduler's own
// Ms execute guest code too (threads012's neuter read the same), so a floor of 2 at width 4 would pass on the neuter
// row. Under the serialising neuter it read 4, because the slot is taken after the transition that mark counts.
//
// **Under `-race` only the width-4 row runs**, as clause 3's guest-logic arms do not (`clause3_test.go`). The two
// neuters' subject is the guest: the fork's scheduling premise at width 1, and the notebook's own scheduler under
// `--serial`. Both run more than one agent, but over the engine paths the width-4 row already exercises with four.
// Measured through a race-built CLI (darwin/arm64, 2026-12-23, load average about 13): at n=10, width 1 took 51 s and
// width 4 took 27 s, of which about 15 s to 20 s is fixed (n=1). CI's `race` job runs `internal/wasi` beside the tree's
// other packages, and the clause notes record a factor of about 5 from a laptop to CI's x86-64 runner.
func TestGoNotebooksEnsembleRunsItsSiblingCellsOnAsManyAgentsAsGOMAXPROCSGivesIt(t *testing.T) {
	dir := filepath.Join("testdata", "c2ensemble")
	wasm, err := os.ReadFile(filepath.Join(dir, "ensemble.wasm"))
	if err != nil {
		t.Fatalf("the committed fork-built module is missing, so this witness has no subject: %v", err)
	}
	want, err := os.ReadFile(filepath.Join(dir, "expected-n10.json"))
	if err != nil {
		t.Fatalf("the committed native output is missing, so this witness has no oracle: %v", err)
	}
	var peakExec int
	afterStartForTest = func(in *interp.Instance) { peakExec = in.PeakExecutingAgents() }
	t.Cleanup(func() { afterStartForTest = nil })

	for _, row := range []struct {
		name   string
		width  int
		serial bool
		// guestOnly marks a neuter whose subject is the guest, which runs un-raced only. See the note above.
		guestOnly bool
	}{
		{"procs1", 1, false, true},
		{"procs4", 4, false, false},
		{"serial-procs4", 4, true, true},
	} {
		if row.guestOnly && raceSlowdown > 1 {
			t.Logf("%s: not run under -race, because its subject is the guest (see the test's note)", row.name)
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			args := []string{"ensemble", "--headless", "--json", "--set", "n=10"}
			if row.serial {
				args = append(args, "--serial")
			}
			var out, errOut strings.Builder
			code, err := Run(Config{
				Wasm:   wasm,
				Args:   args,
				Env:    []string{"GOMAXPROCS=" + strconv.Itoa(row.width), "NOTEBOOK_STATS=1"},
				Stdout: &out,
				Stderr: &errOut,
			})
			if err != nil || code != 0 {
				t.Fatalf("Run: exit %d, %v (stderr: %s)", code, err, errOut.String())
			}
			if got := out.String(); !bytes.Equal([]byte(got), want) {
				t.Errorf("stdout is not the native build's: %d bytes, want %d; got %q", len(got), len(want), got)
			}
			line := c2StatsRE.FindString(errOut.String())
			if line == "" {
				t.Fatalf("no stats line on stderr: %q", errOut.String())
			}
			var st c2Stats
			if err := json.Unmarshal([]byte(line), &st); err != nil {
				t.Fatalf("stats line %s: %v", line, err)
			}
			if st.GOMAXPROCS != row.width || st.Serial != row.serial {
				t.Fatalf("the notebook ran at GOMAXPROCS %d with serial %v, not the %d and %v its run gave it",
					st.GOMAXPROCS, st.Serial, row.width, row.serial)
			}
			t.Logf("peakInFlight %d; the engine's peak of agents executing guest code at once %d", st.PeakInFlight,
				peakExec)
			switch {
			case row.serial && st.PeakInFlight != 1:
				t.Errorf("under --serial peakInFlight is %d: the notebook's own neuter ran cells at once", st.PeakInFlight)
			case row.width == 1 && st.PeakInFlight != 1:
				t.Errorf("at GOMAXPROCS 1 peakInFlight is %d: a cell was started while another was in flight, so a "+
					"running cell gave up the only P, which is the premise the width-1 baseline rests on", st.PeakInFlight)
			case !row.serial && row.width > 1 && st.PeakInFlight < 2:
				t.Errorf("at GOMAXPROCS %d peakInFlight is %d: no two cells were ever in flight at once", row.width,
					st.PeakInFlight)
			}
		})
	}
}
