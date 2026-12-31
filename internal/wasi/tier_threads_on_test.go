//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package wasi

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/compile"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// Two threaded wasip1 Go programs, each built by the Phase 4 fork, compile whole on the tier and give the
// same output with the tier on and off (ADR 0207, H3 of #1933): threads012, v0.12.0's end-to-end witness,
// and go-notebook's ensemble notebook. Each imports "burroughs" "spawn" and keeps its stack pointer in a
// mutable global, so each needs spawn's door and a context per spawned agent. Each run asserts what the
// tier compiled, since a declined module runs on the interpreter and passes, and each asserts that more
// than one agent ran guest code at once, so the output is not a serialised run's.
//
// NEUTER, run (2026-12-31, darwin/arm64): adapt's decline of "burroughs" "spawn" restored, and both
// programs' tier-on rows fail with `the tier compiled 0 instances and declined 1 [spawn], want 1 compiled
// and none declined`. Their tier-off rows pass, as they must.
func TestThreadedGoProgramsCompileWholeAndAnswerAsOnTheInterpreter(t *testing.T) {
	ensembleWant, err := os.ReadFile(filepath.Join("testdata", "c2ensemble", "expected-n10.json"))
	if err != nil {
		t.Fatal(err)
	}
	var peakExec int
	afterStartForTest = func(in *interp.Instance) { peakExec = in.PeakExecutingAgents() }
	t.Cleanup(func() { afterStartForTest = nil })

	for _, p := range []struct {
		name, wasm string
		args, env  []string
		want       string
	}{
		{"threads012", "threads012/threads012.wasm", []string{"threads012"}, nil, threads012Expected()},
		{
			"ensemble", "c2ensemble/ensemble.wasm",
			[]string{"ensemble", "--headless", "--json", "--set", "n=10"},
			[]string{"GOMAXPROCS=4"},
			string(ensembleWant),
		},
	} {
		wasm, err := os.ReadFile(filepath.Join("testdata", p.wasm))
		if err != nil {
			t.Fatalf("%s: the committed fork-built guest is missing: %v", p.name, err)
		}
		for _, tier := range []string{"1", "0"} {
			t.Run(p.name+"/tier="+tier, func(t *testing.T) {
				t.Setenv("BURROUGHS_COMPILER", tier)
				compiledBefore, declinedBefore := compile.Counts()
				var out, errOut strings.Builder
				code, err := Run(Config{Wasm: wasm, Args: p.args, Env: p.env, Stdout: &out, Stderr: &errOut})
				if err != nil {
					t.Fatalf("Run: %v (stderr: %s)", err, errOut.String())
				}
				compiledAfter, declinedAfter := compile.Counts()
				compiled := compiledAfter - compiledBefore
				declined, reasons := 0, []string{}
				for r, n := range declinedAfter {
					if d := n - declinedBefore[r]; d > 0 {
						declined += d
						reasons = append(reasons, r)
					}
				}
				wantCompiled := 0
				if tier == "1" {
					wantCompiled = 1
				}
				if compiled != wantCompiled || declined != 0 {
					t.Fatalf("the tier compiled %d instances and declined %d %v, want %d compiled and none declined",
						compiled, declined, reasons, wantCompiled)
				}
				if code != 0 {
					t.Fatalf("exit %d, want 0 (stderr: %s)", code, errOut.String())
				}
				if out.String() != p.want {
					t.Fatalf("stdout\n%s\nwant\n%s", out.String(), p.want)
				}
				if peakExec < 2 {
					t.Errorf("at most %d agent ran guest code at once, so the run was serialised", peakExec)
				}
			})
		}
	}
}

// C1's fork-built module compiles whole on the tier and computes each of its three benchmarks' Game answers there at
// GOMAXPROCS 4. TestAForkBuiltModuleRunsItsChunksOnAsManyAgentsAsGOMAXPROCSGivesIt turns the tier off, because its
// floor on chunks in flight at once is the interpreter's (H3, #1938). This keeps the tier's answer on the same
// module asserted, without that floor.
//
// NEUTER, run (2026-12-31, darwin/arm64): with BURROUGHS_COMPILER set to 0 here, every row fails with `the tier
// compiled 0 instances and declined 0 [], want 1 compiled and none declined`.
func TestTheC1ModuleComputesTheGamesAnswerOnTheTier(t *testing.T) {
	wasm, err := os.ReadFile(filepath.Join("testdata", "c1threads", "c1threads.wasm"))
	if err != nil {
		t.Fatalf("the committed fork-built module is missing: %v", err)
	}
	t.Setenv("BURROUGHS_COMPILER", "1")
	for _, row := range c1ThreadsRows {
		t.Run(row.name, func(t *testing.T) {
			compiledBefore, declinedBefore := compile.Counts()
			var out, errOut strings.Builder
			code, err := Run(Config{
				Wasm:   wasm,
				Args:   []string{"c1threads", row.name, row.n},
				Env:    []string{"GOMAXPROCS=4"},
				Stdout: &out,
				Stderr: &errOut,
			})
			if err != nil || code != 0 {
				t.Fatalf("Run: exit %d, %v (stderr: %s)", code, err, errOut.String())
			}
			compiledAfter, declinedAfter := compile.Counts()
			declined, reasons := 0, []string{}
			for r, n := range declinedAfter {
				if d := n - declinedBefore[r]; d > 0 {
					declined += d
					reasons = append(reasons, r)
				}
			}
			if compiled := compiledAfter - compiledBefore; compiled != 1 || declined != 0 {
				t.Fatalf("the tier compiled %d instances and declined %d %v, want 1 compiled and none declined",
					compiled, declined, reasons)
			}
			sum := sha256.Sum256([]byte(out.String()))
			if got := hex.EncodeToString(sum[:]); got != row.sum {
				t.Errorf("stdout's sha256 is %s, want the Game's %s (%d bytes)", got, row.sum, out.Len())
			}
		})
	}
}

// TestTheClause2GuestCompilesOnTheTier holds the reason runClause2Arm turns the tier off: both of clause 2's
// guests are in the tier's reach since H3, so the witness runs on the interpreter by choice, for the ordering
// its registered reading rests on, and not because the tier declines it. A widening of the guest's spin
// bound, which would let the witness run on both tiers, is a fork rebuild (testdata/clause2/PROVENANCE).
//
// NEUTER, run (2026-12-31, darwin/arm64): with adapt's decline of "burroughs" "spawn" restored, both rows
// fail with `declined spawn`.
func TestTheClause2GuestCompilesOnTheTier(t *testing.T) {
	feats := GuestFeatures()
	feats.Threads = true
	for _, file := range []string{"c2_present.wasm", "c2_absent.wasm"} {
		img, err := os.ReadFile(filepath.Join("testdata", "clause2", file))
		if err != nil {
			t.Fatal(err)
		}
		m, err := decodeGuest(Config{Wasm: img, Features: &feats})
		if err != nil {
			t.Fatalf("%s: decode: %v", file, err)
		}
		if _, d := compile.Compile(m); d != nil {
			t.Errorf("%s: declined %s", file, d.Reason)
		}
	}
}

// TestTheClause3GuestsCompileOnTheTier holds the reason runClause3Arm turns the tier off: both of clause 3's guests
// are in the tier's reach since H3, so the witness runs on the interpreter because its negative arm does not
// discriminate on the tier, and not because the tier declines it (C2 of #1933).
//
// NEUTER, run (2026-12-31, darwin/arm64): with adapt's decline of "burroughs" "spawn" restored, both rows fail with
// `declined spawn`.
func TestTheClause3GuestsCompileOnTheTier(t *testing.T) {
	feats := GuestFeatures()
	feats.Threads = true
	for _, file := range []string{"c3_stopped.wasm", "c3_notstopped.wasm"} {
		img, err := os.ReadFile(filepath.Join("testdata", "clause3", file))
		if err != nil {
			t.Fatal(err)
		}
		m, err := decodeGuest(Config{Wasm: img, Features: &feats})
		if err != nil {
			t.Fatalf("%s: decode: %v", file, err)
		}
		if _, d := compile.Compile(m); d != nil {
			t.Errorf("%s: declined %s", file, d.Reason)
		}
	}
}
