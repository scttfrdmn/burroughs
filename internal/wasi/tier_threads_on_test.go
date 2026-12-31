//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package wasi

import (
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
