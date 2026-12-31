package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestRotationHoldsEachSlotEqually is the interleaving's claim: over a multiple of k rounds, every arm runs
// in every slot equally often, and each round runs every arm exactly once. Run order is otherwise a
// confounder perfectly correlated with the arm (grave #612). An identity rotation fails the first half.
func TestRotationHoldsEachSlotEqually(t *testing.T) {
	for k := 1; k <= 5; k++ {
		rounds := 3 * k
		count := make([][]int, k)
		for i := range count {
			count[i] = make([]int, k)
		}
		for r := range rounds {
			order := rotation(k, r)
			seen := slices.Clone(order)
			slices.Sort(seen)
			for i, v := range seen {
				if v != i {
					t.Fatalf("k=%d round %d: order %v is not a permutation of the arms", k, r, order)
				}
			}
			for slot, armIdx := range order {
				count[armIdx][slot]++
			}
		}
		for a := range k {
			for s := range k {
				if count[a][s] != rounds/k {
					t.Errorf("k=%d: arm %d held slot %d %d times over %d rounds, want %d", k, a, s, count[a][s], rounds, rounds/k)
				}
			}
		}
	}
}

// TestBenchLineIsOneSampleWithNoArm: benchstat reads one sample per line, and pairs rows across files by
// name, so the name must not carry the arm.
func TestBenchLineIsOneSampleWithNoArm(t *testing.T) {
	got := benchLine("fasta", 1500*time.Millisecond)
	if want := "BenchmarkSetP/fasta 1 1500000000 ns/op"; got != want {
		t.Errorf("benchLine = %q, want %q", got, want)
	}
}

// TestRunHeaderIsTheSameForEveryArm: benchstat splits its table on any configuration value that differs
// between files and drops the p-value, so the header written into every arm's file names no arm.
func TestRunHeaderIsTheSameForEveryArm(t *testing.T) {
	prov := filepath.Join(t.TempDir(), "prov.txt")
	if err := os.WriteFile(prov, []byte("lab-host: janus\nlab-group: measured"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := common{prov: prov}
	for _, v := range []string{"wazero=wazero:/bin/wz", "burroughs=burroughs:/bin/b", "pad=burroughs:/bin/bp"} {
		if err := c.arms.Set(v); err != nil {
			t.Fatal(err)
		}
	}
	h, err := runHeader(c)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(h, "lab-group: measured\n") || !strings.Contains(h, "lab-host: janus\n") {
		t.Errorf("header does not carry the provenance block, newline-terminated:\n%s", h)
	}
	for _, a := range c.arms {
		for _, s := range []string{a.name, a.path} {
			if strings.Contains(h, s) {
				t.Errorf("header names arm %s (%q), which would split benchstat's table:\n%s", a.name, s, h)
			}
		}
	}
}

func TestRunRefusesUnbalancedRounds(t *testing.T) {
	dir := t.TempDir()
	err := cmdRun([]string{"-game", dir, "-out", dir, "-arm", "a=wazero:/x", "-arm", "b=wasmtime:/y", "-arm", "c=burroughs:/z", "-rounds", "10"})
	if err == nil || !strings.Contains(err.Error(), "not a multiple of the 3 arms") {
		t.Errorf("cmdRun with 10 rounds over 3 arms: err = %v, want the balance refusal", err)
	}
	err = cmdRun([]string{"-game", dir, "-out", dir, "-arm", "a=wazero:/x", "-only", "fasta"})
	if err == nil || !strings.Contains(err.Error(), "sizing aids") {
		t.Errorf("cmdRun with -only: err = %v, want the refusal", err)
	}
}

func TestParseArmRefuses(t *testing.T) {
	for _, v := range []string{"", "wazero", "w=wazero", "w=:/p", "=wazero:/p", "w=wazero:", "w=v8:/p"} {
		if _, err := parseArm(v); err == nil {
			t.Errorf("parseArm(%q) accepted it", v)
		}
	}
	a, err := parseArm("pad=burroughs:/a/b:c")
	if err != nil || a != (arm{name: "pad", kind: "burroughs", path: "/a/b:c"}) {
		t.Errorf("parseArm(pad=burroughs:/a/b:c) = %+v, %v", a, err)
	}
	if a, err := parseArm("tier=tier:/b"); err != nil || a != (arm{name: "tier", kind: "tier", path: "/b"}) {
		t.Errorf("parseArm(tier=tier:/b) = %+v, %v", a, err)
	}
}

// TestTierReachAcceptsOnlyAWholeCompile is T6's reach witness read from outside the process (ADR 0204): a
// tier arm's run counts only when its report says every module compiled and none declined. Each refused
// report is a way a program could have passed its output check on the interpreter under the tier's name.
func TestTierReachAcceptsOnlyAWholeCompile(t *testing.T) {
	ok := "hello\nburroughs: compiler tier: 1 compiled, 0 declined\n"
	if line, err := tierReach([]byte(ok)); err != nil || line != "1 compiled, 0 declined" {
		t.Errorf("tierReach(%q) = %q, %v, want the report and nil", ok, line, err)
	}
	for _, c := range []struct{ stderr, want string }{
		{"hello\n", "printed no compiler tier report"},
		{"burroughs: compiler tier: 0 compiled, 1 declined (table=1)\n", "compiled 0 modules and declined 1"},
		{"burroughs: compiler tier: 0 compiled, 0 declined\n", "compiled 0 modules and declined 0"},
		{"burroughs: compiler tier: 2 compiled, 1 declined (canon import=1)\n", "compiled 2 modules and declined 1"},
		{"burroughs: compiler tier: off\n", "does not parse"},
	} {
		if _, err := tierReach([]byte(c.stderr)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("tierReach(%q) = %v, want an error naming %q", c.stderr, err, c.want)
		}
	}
	// The last report is the one that counts, since it is the CLI's final line.
	late := "burroughs: compiler tier: 1 compiled, 0 declined\nburroughs: compiler tier: 1 compiled, 1 declined\n"
	if _, err := tierReach([]byte(late)); err == nil {
		t.Errorf("tierReach read an earlier report than the last")
	}
}

// The exit-count build's line (ADR 0209) is read by its own prefix, and it is not mistaken for the reach
// report that follows it, which still decides the arm's reach.
func TestTheExitCountLineIsReadApartFromTheReachReport(t *testing.T) {
	both := "hello\nburroughs: compiler tier exits: call_go_module_function=3, ok=1\n" +
		"burroughs: compiler tier: 1 compiled, 0 declined\n"
	if exits, ok := tierExits([]byte(both)); !ok || exits != "call_go_module_function=3, ok=1" {
		t.Errorf("tierExits(%q) = %q, %v; want the counts", both, exits, ok)
	}
	if line, err := tierReach([]byte(both)); err != nil || line != "1 compiled, 0 declined" {
		t.Errorf("tierReach(%q) = %q, %v; want the report after the counts", both, line, err)
	}
	if _, ok := tierExits([]byte("burroughs: compiler tier: 1 compiled, 0 declined\n")); ok {
		t.Error("tierExits read a reach report as the exit counts")
	}
}

// TestTierEnvForcesTheTierOn: an inherited BURROUGHS_COMPILER=0 would time the interpreter under the tier's
// name, so a tier arm's environment drops it, and asks for the report only on an untimed run.
func TestTierEnvForcesTheTierOn(t *testing.T) {
	in := []string{"PATH=/bin", "BURROUGHS_COMPILER=0", "BURROUGHS_COMPILER_REPORT=1"}
	if got, want := tierEnv(in, false), []string{"PATH=/bin"}; !slices.Equal(got, want) {
		t.Errorf("tierEnv(timed) = %q, want %q", got, want)
	}
	if got, want := tierEnv(in, true), []string{"PATH=/bin", "BURROUGHS_COMPILER_REPORT=1"}; !slices.Equal(got, want) {
		t.Errorf("tierEnv(untimed) = %q, want %q", got, want)
	}
}

// TestArmCommandSpelling pins how each engine is told the same three things — a read-only directory, an
// environment, and the guest's arguments — and that neither compiler arm keeps a cache between runs.
func TestArmCommandSpelling(t *testing.T) {
	env := []string{"GOMAXPROCS=1", "PWD=/src/sort"}
	args := []string{"-test.run=^$"}
	for _, tc := range []struct {
		kind string
		want []string
	}{
		{"burroughs", []string{"E", "run", "--dir", "/g/src:/src", "--env", "GOMAXPROCS=1", "--env", "PWD=/src/sort", "m.wasm", "--", "-test.run=^$"}},
		{"wazero", []string{"E", "run", "-mount=/g/src:/src:ro", "-env=GOMAXPROCS=1", "-env=PWD=/src/sort", "m.wasm", "-test.run=^$"}},
		{"wasmtime", []string{"E", "run", "-C", "cache=n", "--dir", "/g/src::/src", "--env", "GOMAXPROCS=1", "--env", "PWD=/src/sort", "m.wasm", "-test.run=^$"}},
	} {
		got := arm{name: "x", kind: tc.kind, path: "E"}.command("m.wasm", args, "/g/src", "/src", env)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s:\n got %q\nwant %q", tc.kind, got, tc.want)
		}
		if tc.kind == "wazero" && slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "-cachedir") }) {
			t.Errorf("wazero runs with a compilation cache: %q", got)
		}
	}
}

// TestSetPIsADR0196s holds the reference set to the ADR: seven Game programs, four standard-library test
// binaries each timing one named benchmark (amendment 1), go-notebook's turing (amendment 2), and the empty
// main, in that order.
func TestSetPIsADR0196s(t *testing.T) {
	want := []string{"binarytrees", "fannkuchredux", "fasta", "knucleotide", "mandelbrot", "nbody", "spectralnorm", "sha256", "flate", "sort", "regexp", "turing", "empty"}
	pkgs := map[string]string{"sha256": "crypto/sha256", "flate": "compress/flate", "sort": "sort", "regexp": "regexp"}
	var names []string
	for _, p := range setP() {
		names = append(names, p.name)
		switch p.source {
		case srcGame:
			if p.expect != p.name+"-output.txt" || !p.comparable {
				t.Errorf("%s: a Game program is judged by its own output file and compared across arms", p.name)
			}
			if p.stdinFasta == 0 && (len(p.testArgs) != 1 || len(p.timedArgs) != 1) {
				t.Errorf("%s: a Game program takes one size argument at each size", p.name)
			}
		case srcStdlib:
			if pkgs[p.name] != p.pkg {
				t.Errorf("%s: package %q, want %q", p.name, p.pkg, pkgs[p.name])
			}
			var bench string
			for _, a := range p.timedArgs {
				if v, ok := strings.CutPrefix(a, "-test.bench="); ok {
					bench = v
				}
			}
			if !strings.HasPrefix(bench, "^Benchmark") || !strings.HasSuffix(bench, "$") || strings.Contains(bench, "|") {
				t.Errorf("%s: -test.bench=%q does not name exactly one benchmark", p.name, bench)
			}
			if !slices.Contains(p.timedArgs, "-test.run=^$") || !slices.ContainsFunc(p.timedArgs, func(s string) bool { return strings.HasPrefix(s, "-test.benchtime=") && strings.HasSuffix(s, "x") }) {
				t.Errorf("%s: a timed test binary runs no tests and a fixed iteration count: %q", p.name, p.timedArgs)
			}
		case srcNotebook:
			head := []string{"--headless", "--json", "--serial"}
			if p.pkg != "examples/"+p.name || !p.comparable || !slices.Equal(p.timedArgs, head) ||
				!slices.Equal(p.testArgs, append(head, "--set", "n=500")) {
				t.Errorf("%s: a notebook runs headless and serial at its own defaults when timed, and at n=500 when "+
					"checked, from examples/%s: pkg %q, test %q, timed %q", p.name, p.name, p.pkg, p.testArgs, p.timedArgs)
			}
		case srcEmpty:
			if len(p.testArgs)+len(p.timedArgs) != 0 {
				t.Errorf("empty takes no arguments")
			}
		}
	}
	if !slices.Equal(names, want) {
		t.Errorf("Set P = %v, want %v", names, want)
	}
	if !slices.Equal(guestEnv, []string{"GOMAXPROCS=1"}) {
		t.Errorf("guestEnv = %v: ADR 0196 runs every guest at GOMAXPROCS=1", guestEnv)
	}
}

// TestANotebookIsJudgedAgainstItsNativeBuildWithinItsTolerance: a Wasm build's value may sit within
// notebookTolerance of the native build's, as a fused multiply-add's last bits do, and no further. The source
// hash must match, and every value must be there.
//
// NEUTER, run: compare a float with `w != g` in sameJSON, and the within-tolerance row is refused.
func TestANotebookIsJudgedAgainstItsNativeBuildWithinItsTolerance(t *testing.T) {
	native := `{"provenance":{"sourceHash":"aa","builtAt":"1970-01-01T00:00:00Z"},"values":{"n":500,"grid":{"V":[0.25,1]},"md":"x"}}`
	for _, tc := range []struct {
		name, got string
		ok        bool
	}{
		{"identical", native, true},
		{"within tolerance", `{"provenance":{"sourceHash":"aa"},"values":{"n":500,"grid":{"V":[0.2500000000000016,1]},"md":"x"}}`, true},
		{"past tolerance", `{"provenance":{"sourceHash":"aa"},"values":{"n":500,"grid":{"V":[0.250000002,1]},"md":"x"}}`, false},
		{"another source", `{"provenance":{"sourceHash":"bb"},"values":{"n":500,"grid":{"V":[0.25,1]},"md":"x"}}`, false},
		{"a value missing", `{"provenance":{"sourceHash":"aa"},"values":{"n":500,"grid":{"V":[0.25,1]}}}`, false},
		{"a list shorter", `{"provenance":{"sourceHash":"aa"},"values":{"n":500,"grid":{"V":[0.25]},"md":"x"}}`, false},
		{"a string differs", `{"provenance":{"sourceHash":"aa"},"values":{"n":500,"grid":{"V":[0.25,1]},"md":"y"}}`, false},
	} {
		err := sameNotebookValues([]byte(native), []byte(tc.got), notebookTolerance)
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok=%v", tc.name, err, tc.ok)
		}
	}
}

// TestThreadsProgramsDefaultToC1sThree is ADR 0201's promise that adding the notebook left C1's invocation
// unchanged: the default list is C1's three, a named list keeps the table's order, and a name the table does not
// hold, or no name, is refused rather than dropped.
func TestThreadsProgramsDefaultToC1sThree(t *testing.T) {
	names := func(bs []c1Bench) []string {
		var out []string
		for _, b := range bs {
			out = append(out, b.name)
		}
		return out
	}
	for _, tc := range []struct {
		list string
		want []string
	}{
		{defaultPrograms, []string{"mandelbrot", "spectralnorm", "fannkuchredux"}},
		{"ensemble", []string{"ensemble"}},
		{"ensemble, mandelbrot", []string{"mandelbrot", "ensemble"}},
		{"ensemble,nbody", nil},
		{" , ", nil},
	} {
		got, err := selectPrograms(tc.list)
		if tc.want == nil {
			if err == nil {
				t.Errorf("selectPrograms(%q) = %v, want a refusal", tc.list, names(got))
			}
			continue
		}
		if err != nil || !slices.Equal(names(got), tc.want) {
			t.Errorf("selectPrograms(%q) = %v, %v; want %v", tc.list, names(got), err, tc.want)
		}
	}
	err := cmdThreads([]string{"check", "-module", "m", "-engine", "e", "-native", "n", "-game", "g", "-out", "o", "-programs", "ensemble"})
	if err == nil || !strings.Contains(err.Error(), "needs -notebook") {
		t.Errorf("the notebook with no -notebook: err = %v, want the refusal", err)
	}
}
