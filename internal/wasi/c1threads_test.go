// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package wasi

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// c1ThreadsRows are ADR 0199's three benchmarks at the Game's test sizes, each with the sha256 of the Game's
// expected-output file at the commit scripts/game-fetch.sh pins. The files are the Game's, so they are fetched and
// never committed. PROVENANCE records that stock Go's native build of the module's source prints the same bytes.
var c1ThreadsRows = []struct {
	name, n, sum string
}{
	{"mandelbrot", "200", "97610473750700638fc63d13cfa49d339b67c18e7f26b3f9c9acb61e746472d5"},
	{"spectralnorm", "100", "a95e11fa07f7b196ef488e73f67afbbbc16cf6a2c6de5f8d54ea49821fe604e6"},
	{"fannkuchredux", "7", "2dc0a3cd4a547ba69389f97f3b447bd4d487fe6216c3cacd2f9bf8c908dc127f"},
}

// c1MarkRE reads the module's reached-witness line from its stderr.
var c1MarkRE = regexp.MustCompile(`at most (\d+) chunk\(s\) in flight at once, of 8 workers, at GOMAXPROCS (\d+)`)

// TestAForkBuiltModuleRunsItsChunksOnAsManyAgentsAsGOMAXPROCSGivesIt is ADR 0199's in-tree witness (C1 of #1845,
// #1853). `testdata/c1threads/c1threads.wasm`, built by the Phase 4 fork (see its PROVENANCE), runs each of its three
// benchmarks through `Run` at GOMAXPROCS 1 and 4, given by the environment, on one artifact. Each run must:
//   - **compute the Game's answer:** its stdout's sha256 is that of the Game's expected-output file;
//   - **at width 1, have one chunk in flight at a time:** the module's eight workers exist, and a chunk that neither
//     allocates nor yields keeps the only P from its entry to its exit, so the mark is 1;
//   - **at width 4, have chunks in flight at once:** the mark is at least 2, so two Ms were inside guest code over
//     overlapping intervals, and the engine's exact mark of agents executing guest code at once
//     (`PeakExecutingAgents`) is at least the module's.
//
// The mark says the agents ran concurrently, not that two host cores ran them: that is the speedup's claim, and the
// measured run's pin8 arm is its neuter (ADR 0199). The engine's mark is not asserted at width 1: threads012's
// GOMAXPROCS = 1 neuter read 2 there, because the scheduler's own Ms execute guest code too.
//
// **The population the floor of 2 was set against** (darwin/arm64, 2026-12-23, 50 runs per configuration, every run
// passing): plain and `-race` read 4 on every width-4 row. With the host at `-cpu 2`, spectral-norm read 3 or 4 and
// the others 4. With the host at `-cpu 1`, spectral-norm read 2 on all 50 runs and the others 4. spectral-norm's
// products at size 100 are short, so on one host P the agents' time slices overlap only a pair of chunks. Every
// width-1 row read 1. **Not measured against:** CI's runners. Each has at least two cores, which is the `-cpu 2` case
// or wider.
//
// **Neuters, run** (darwin/arm64, 2026-12-23):
//   - **Width 1** is the row's own, and runs on every pass: eight workers on one P read a mark of 1.
//   - **The engine serialising its agents** (never committed): a one-slot semaphore in interp, taken outside `mu`
//     after a transition into executing and given back after one out of it, at the five places `world.executing`
//     moves. Every width-4 row fails at the mark, "at GOMAXPROCS 4 the mark is 1", and every output still has the
//     Game's sha256. The engine's mark read 3, 4 and 3, because the slot is taken after the transition that mark
//     counts, so an agent waiting for the slot counts as executing. That is why the module's mark is the one asserted
//     at a floor.
//
// **It runs on the interpreter under the compiler tag too** (H3, #1938). The floor of 2 was set against the
// interpreter's population above. Since H3 the module compiles whole, and the tier shortens a chunk below what a
// loaded runner overlaps. On CI's ubuntu-24.04 leg of the tagged step (run 52935900756), fannkuch-redux at width 4
// read a mark of 1, while the engine's read 2. On darwin/arm64 the same row read 4 on 10 of 10 tagged runs. So the
// witness is the interpreter's by choice, and TestTheC1ModuleComputesTheGamesAnswerOnTheTier holds what the tier
// does with the module.
func TestAForkBuiltModuleRunsItsChunksOnAsManyAgentsAsGOMAXPROCSGivesIt(t *testing.T) {
	t.Setenv("BURROUGHS_COMPILER", "0")
	wasm, err := os.ReadFile(filepath.Join("testdata", "c1threads", "c1threads.wasm"))
	if err != nil {
		t.Fatalf("the committed fork-built module is missing, so this witness has no subject: %v", err)
	}
	var peakExec int
	afterStartForTest = func(in *interp.Instance) { peakExec = in.PeakExecutingAgents() }
	t.Cleanup(func() { afterStartForTest = nil })

	for _, row := range c1ThreadsRows {
		for _, width := range []int{1, 4} {
			t.Run(row.name+"/procs"+strconv.Itoa(width), func(t *testing.T) {
				var out, errOut strings.Builder
				code, err := Run(Config{
					Wasm:   wasm,
					Args:   []string{"c1threads", row.name, row.n},
					Env:    []string{"GOMAXPROCS=" + strconv.Itoa(width)},
					Stdout: &out,
					Stderr: &errOut,
				})
				if err != nil || code != 0 {
					t.Fatalf("Run: exit %d, %v (stderr: %s)", code, err, errOut.String())
				}
				sum := sha256.Sum256([]byte(out.String()))
				if got := hex.EncodeToString(sum[:]); got != row.sum {
					t.Errorf("stdout's sha256 is %s, want the Game's %s (%d bytes)", got, row.sum, out.Len())
				}
				m := c1MarkRE.FindStringSubmatch(errOut.String())
				if m == nil {
					t.Fatalf("no reached-witness line on stderr: %q", errOut.String())
				}
				mark, _ := strconv.Atoi(m[1])
				if m[2] != strconv.Itoa(width) {
					t.Fatalf("the module ran at GOMAXPROCS %s, not the %d its environment gave it", m[2], width)
				}
				t.Logf("mark %d; the engine's peak of agents executing guest code at once %d", mark, peakExec)
				switch {
				case width == 1 && mark != 1:
					t.Errorf("at GOMAXPROCS 1 the mark is %d: a chunk was entered while another was in flight, so a "+
						"chunk did not keep the only P from its entry to its exit, which is the premise the mark rests on",
						mark)
				case width > 1 && mark < 2:
					t.Errorf("at GOMAXPROCS %d the mark is %d: no two chunks were ever in flight at once, so no two Ms "+
						"were inside guest code over overlapping intervals", width, mark)
				case width > 1 && peakExec < mark:
					t.Errorf("the engine's mark of agents executing guest code at once is %d, below the module's %d "+
						"chunks in flight at once: the engine's mark missed a transition", peakExec, mark)
				}
			})
		}
	}
}
