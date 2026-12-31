package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

type source int

const (
	srcGame source = iota
	srcStdlib
	srcNotebook
	srcEmpty
)

// program is one member of ADR 0196's Set P.
type program struct {
	name   string
	source source
	pkg    string // srcStdlib: the import path `go test -c` builds; srcNotebook: the notebook's directory in go-notebook

	// testArgs run at the Game's own test size, judged against its expected-output file (expect), or, for a
	// test binary, against its PASS. timedArgs run at the size that is timed.
	testArgs, timedArgs []string
	expect              string

	// stdinFasta, when non-zero, feeds the program the fasta program's output at that size on stdin
	// (k-nucleotide's input). At test size the Game's own input file is fed instead.
	stdinFasta int

	// comparable is whether the timed output is deterministic, so every arm's must equal the first's.
	// A test binary's benchmark output carries timings, so it is judged by its PASS instead.
	comparable bool
}

// The timed sizes are ADR 0196's *sizing*: each is chosen so that wazero's compiler takes at least 1 s,
// so a run is not startup-dominated (the anti-pass list's third item). They were sized in B2 (#1849) on
// darwin/arm64 with `xbench check -v`, before any measured run.
//   - The target was about 0.8 s of compute on wazero, on top of its startup, which is about 0.4 s for a
//     Game module there (the `empty` row) and more for a test binary. That puts every total at or above
//     1 s, and B3 confirms the floor on janus before its rounds.
//   - Not more, because the interpreter runs the same compute about 140 times slower there (spectral-norm
//     at 1500: 32.6 s against wazero's 0.23 s), and B3's rounds hold janus's one measurement slot.
//   - fannkuch-redux grows factorially and has no size between 10 (0.86 s on wazero there) and 11 (about
//     ten times that), so it keeps 10. If janus reads it under the floor, B3 reports it beside that
//     disqualifier, as ADR 0196's anti-pass list provides.
//
// They are fixed with Set P: moving one is a change to the reference set.
//
// Each test binary times one named benchmark (ADR 0196's amendment 1): its whole `-test.bench=.` ran for
// minutes on wazero (sort's for 359 s at 20 iterations), which the interpreter would multiply into hours.
func setP() []program {
	return []program{
		{name: "binarytrees", source: srcGame, testArgs: []string{"10"}, timedArgs: []string{"15"}, expect: "binarytrees-output.txt", comparable: true},
		{name: "fannkuchredux", source: srcGame, testArgs: []string{"7"}, timedArgs: []string{"10"}, expect: "fannkuchredux-output.txt", comparable: true},
		{name: "fasta", source: srcGame, testArgs: []string{"1000"}, timedArgs: []string{"1600000"}, expect: "fasta-output.txt", comparable: true},
		{name: "knucleotide", source: srcGame, stdinFasta: 160000, expect: "knucleotide-output.txt", comparable: true},
		{name: "mandelbrot", source: srcGame, testArgs: []string{"200"}, timedArgs: []string{"3400"}, expect: "mandelbrot-output.txt", comparable: true},
		{name: "nbody", source: srcGame, testArgs: []string{"1000"}, timedArgs: []string{"6500000"}, expect: "nbody-output.txt", comparable: true},
		{name: "spectralnorm", source: srcGame, testArgs: []string{"100"}, timedArgs: []string{"2800"}, expect: "spectralnorm-output.txt", comparable: true},
		{name: "sha256", source: srcStdlib, pkg: "crypto/sha256", testArgs: testShort, timedArgs: benchArgs("^BenchmarkHash8K$/^Sum256$", 14000)},
		{name: "flate", source: srcStdlib, pkg: "compress/flate", testArgs: testShort, timedArgs: benchArgs("^BenchmarkEncode$/^Newton$/^Default$/^1e6$", 32)},
		{name: "sort", source: srcStdlib, pkg: "sort", testArgs: testShort, timedArgs: benchArgs("^BenchmarkSortInt64K$", 140)},
		{name: "regexp", source: srcStdlib, pkg: "regexp", testArgs: testShort, timedArgs: benchArgs("^BenchmarkMatchClass$", 120000)},
		// ADR 0196's item 3, joined before B3 by amendment 2: go-notebook's turing, a Gray-Scott stencil in one
		// cell, at its own defaults when timed (n=6000 steps on a 96×96 grid) and at n=500 when checked.
		{name: "turing", source: srcNotebook, pkg: "examples/turing", testArgs: notebookArgs("--set", "n=500"), timedArgs: notebookArgs(), comparable: true},
		{name: "empty", source: srcEmpty, comparable: true},
	}
}

// notebookArgs runs a notebook headless, printing its values as JSON, with its cells evaluated one at a time
// (ADR 0196's item 3: `--serial`).
func notebookArgs(extra ...string) []string {
	return append([]string{"--headless", "--json", "--serial"}, extra...)
}

// notebookTolerance is how far a float in a notebook's Wasm output may be from its native build's at the test
// size. The native build is the oracle, and it differs from Wasm in the last bits where the native compiler
// fuses a multiply-add (go-notebook's report on #1854): turing at n=500 read at most 1.6e-15 apart on
// darwin/arm64. The arms are judged against each other exactly, at the timed size, as every program is.
const notebookTolerance = 1e-9

// testShort runs a test binary's Test functions only. Its examples write their stdout to a temp file, and
// no arm is granted a writable directory: Set P reads, and nothing it does writes the host's filesystem.
var testShort = []string{"-test.short", "-test.run=^Test"}

func benchArgs(bench string, n int) []string {
	return []string{"-test.run=^$", "-test.bench=" + bench, fmt.Sprintf("-test.benchtime=%dx", n)}
}

// judge reads a test-size output against its oracle: the Game's expected file, a test binary's PASS, or a
// notebook's native build's output, which `build` wrote beside its module.
func (p program) judge(c common, got []byte) error {
	game := c.game
	switch {
	case p.source == srcStdlib:
		if !passed(got) {
			return errors.New("no PASS")
		}
		return nil
	case p.source == srcNotebook:
		want, err := os.ReadFile(filepath.Join(c.out, "wasm", p.name+"-native.json"))
		if err != nil {
			return err
		}
		return sameNotebookValues(want, got, notebookTolerance)
	case p.expect == "":
		return nil
	}
	want, err := os.ReadFile(filepath.Join(game, p.expect))
	if err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("output differs from the Game's %s (%d bytes, want %d)", p.expect, len(got), len(want))
	}
	return nil
}

// sameNotebookValues compares two `--json` outputs of one notebook: the same source hash, and the same values,
// with every number within tol of its counterpart. It names the first value that differs.
func sameNotebookValues(want, got []byte, tol float64) error {
	type out struct {
		Provenance struct {
			SourceHash string `json:"sourceHash"`
		} `json:"provenance"`
		Values map[string]any `json:"values"`
	}
	var w, g out
	if err := json.Unmarshal(want, &w); err != nil {
		return fmt.Errorf("the native oracle is not a notebook's JSON: %w", err)
	}
	if err := json.Unmarshal(got, &g); err != nil {
		return fmt.Errorf("the output is not a notebook's JSON: %w", err)
	}
	if w.Provenance.SourceHash == "" || w.Provenance.SourceHash != g.Provenance.SourceHash {
		return fmt.Errorf("source hash %q, want the native build's %q", g.Provenance.SourceHash, w.Provenance.SourceHash)
	}
	if len(w.Values) == 0 {
		return errors.New("the native oracle has no values")
	}
	return sameJSON("values", w.Values, g.Values, tol)
}

func sameJSON(path string, want, got any, tol float64) error {
	switch w := want.(type) {
	case float64:
		g, ok := got.(float64)
		if !ok || math.Abs(w-g) > tol {
			return fmt.Errorf("%s = %v, want %v (within %g)", path, got, w, tol)
		}
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			return fmt.Errorf("%s is not a list of %d", path, len(w))
		}
		for i := range w {
			if err := sameJSON(fmt.Sprintf("%s[%d]", path, i), w[i], g[i], tol); err != nil {
				return err
			}
		}
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok || len(g) != len(w) {
			return fmt.Errorf("%s is not an object of %d keys", path, len(w))
		}
		for k, v := range w {
			if err := sameJSON(path+"."+k, v, g[k], tol); err != nil {
				return err
			}
		}
	default:
		if want != got {
			return fmt.Errorf("%s = %v, want %v", path, got, want)
		}
	}
	return nil
}

// arm is one engine under measurement. A "tier" arm is a Burroughs CLI built with -tags burroughs_compiler,
// whose compiler tier is on (ADR 0204, T6): it is invoked as a "burroughs" arm is, and its untimed runs
// also prove that the program ran on the tier (tierReach).
type arm struct{ name, kind, path string }

func parseArm(v string) (arm, error) {
	name, rest, ok := strings.Cut(v, "=")
	kind, path, ok2 := strings.Cut(rest, ":")
	if !ok || !ok2 || name == "" || path == "" {
		return arm{}, fmt.Errorf("-arm %q: want NAME=KIND:PATH", v)
	}
	switch kind {
	case "burroughs", "tier", "wazero", "wasmtime":
	default:
		return arm{}, fmt.Errorf("-arm %q: kind %q is not burroughs, tier, wazero or wasmtime", v, kind)
	}
	return arm{name: name, kind: kind, path: path}, nil
}

// tierReportPrefix starts the line a tagged CLI prints last under BURROUGHS_COMPILER_REPORT
// (cmd/burroughs's tierReport).
const tierReportPrefix = "burroughs: compiler tier: "

// tierExitsPrefix starts the line the exit-count build prints with each exit code's count (burroughs_exitcount,
// ADR 0209; cmd/burroughs's exitsLine). tierReportPrefix is not a prefix of it, so tierReach never reads it.
const tierExitsPrefix = "burroughs: compiler tier exits: "

// tierEnv is a tier arm's process environment: the caller's, with the tier forced on, since an inherited
// BURROUGHS_COMPILER=0 would time the interpreter under the tier's name, and with the reach report asked
// for when report is set.
func tierEnv(environ []string, report bool) []string {
	env := make([]string, 0, len(environ)+1)
	for _, e := range environ {
		if !strings.HasPrefix(e, "BURROUGHS_COMPILER=") && !strings.HasPrefix(e, "BURROUGHS_COMPILER_REPORT=") {
			env = append(env, e)
		}
	}
	if report {
		env = append(env, "BURROUGHS_COMPILER_REPORT=1")
	}
	return env
}

// tierReach reads a tier arm's stderr for its reach report and accepts it only when the tier compiled every
// module the program instantiated and declined none: the T6 witness that Set P runs on the tier, rather than
// on the interpreter the tier falls back to. A missing report is a binary built without the tag. It returns the
// report, which the check prints, so a passing check records each program's reach and not only its absence of a
// refusal.
func tierReach(stderr []byte) (string, error) {
	i := bytes.LastIndex(stderr, []byte(tierReportPrefix))
	if i < 0 {
		return "", errors.New("the tier arm printed no compiler tier report, so it was not built with -tags burroughs_compiler")
	}
	line, _, _ := strings.Cut(string(stderr[i+len(tierReportPrefix):]), "\n")
	var compiled, declined int
	if _, err := fmt.Sscanf(line, "%d compiled, %d declined", &compiled, &declined); err != nil {
		return "", fmt.Errorf("the tier arm's report %q does not parse: %w", line, err)
	}
	if compiled == 0 || declined != 0 {
		return "", fmt.Errorf("the tier compiled %d modules and declined %d, so the program did not run whole on it: %s",
			compiled, declined, line)
	}
	return line, nil
}

// tierExits reads an arm's stderr for the exit-count build's line, and reports whether there was one. Only
// that build prints it, so for every other arm the check prints nothing more.
func tierExits(stderr []byte) (string, bool) {
	i := bytes.LastIndex(stderr, []byte(tierExitsPrefix))
	if i < 0 {
		return "", false
	}
	line, _, _ := strings.Cut(string(stderr[i+len(tierExitsPrefix):]), "\n")
	return line, true
}

// command is the arm's CLI invocation of module with args, a read-only view of hostDir at guestDir (if
// hostDir is set), and env. Each engine spells the same three things its own way.
func (a arm) command(module string, args []string, hostDir, guestDir string, env []string) []string {
	var cmd []string
	switch a.kind {
	case "burroughs", "tier":
		cmd = []string{a.path, "run"}
		if hostDir != "" {
			cmd = append(cmd, "--dir", hostDir+":"+guestDir)
		}
		for _, e := range env {
			cmd = append(cmd, "--env", e)
		}
		cmd = append(cmd, module, "--")
	case "wazero":
		cmd = []string{a.path, "run"}
		if hostDir != "" {
			cmd = append(cmd, "-mount="+hostDir+":"+guestDir+":ro")
		}
		for _, e := range env {
			cmd = append(cmd, "-env="+e)
		}
		cmd = append(cmd, module)
	case "wasmtime":
		cmd = []string{a.path, "run", "-C", "cache=n"}
		if hostDir != "" {
			cmd = append(cmd, "--dir", hostDir+"::"+guestDir)
		}
		for _, e := range env {
			cmd = append(cmd, "--env", e)
		}
		cmd = append(cmd, module)
	}
	return append(cmd, args...)
}

// inputs holds the files fed on stdin, prepared once per command.
type inputs struct{ fastaTimed string }

// prepareInputs writes k-nucleotide's timed input: the fasta module's own output at that size, produced
// by the first arm. The check step has already compared fasta's output across every arm at its own size.
func prepareInputs(c common) (inputs, error) {
	var in inputs
	var n int
	for _, p := range setP() {
		if p.stdinFasta != 0 {
			n = p.stdinFasta
		}
	}
	if n == 0 {
		return in, nil
	}
	in.fastaTimed = filepath.Join(c.out, fmt.Sprintf("fasta-%d.txt", n))
	if _, err := os.Stat(in.fastaTimed); err == nil {
		return in, nil
	}
	a := c.arms[0]
	argv := a.command(filepath.Join(c.out, "wasm", "fasta.wasm"), []string{strconv.Itoa(n)}, "", "", guestEnv)
	cmd := exec.Command(argv[0], argv[1:]...)
	out, err := cmd.Output()
	if err != nil {
		return in, fmt.Errorf("k-nucleotide's input, fasta %d on %s: %w", n, a.name, err)
	}
	return in, os.WriteFile(in.fastaTimed, out, 0o644)
}

// guestEnv is what every guest sees. ADR 0196: the guest runs at GOMAXPROCS=1.
var guestEnv = []string{"GOMAXPROCS=1"}

// runOnce runs p on a at its test or timed size and returns its stdout. A non-zero exit is an error, with
// stderr's tail. With sink set, stdout goes there instead and nothing is returned: a timed round writes to
// the null device directly, so no arm's time includes a pipe into this process or a buffer growing in it.
func runOnce(a arm, c common, goroot string, in inputs, p program, timed bool, sink *os.File) ([]byte, error) {
	args := p.testArgs
	if timed {
		args = p.timedArgs
	}
	env := guestEnv
	var hostDir, guestDir string
	if p.source == srcStdlib {
		hostDir, guestDir = filepath.Join(goroot, "src"), "/src"
		env = append(append([]string{}, guestEnv...), "PWD=/src/"+p.pkg)
	}
	argv := a.command(filepath.Join(c.out, "wasm", p.name+".wasm"), args, hostDir, guestDir, env)
	cmd := exec.Command(argv[0], argv[1:]...)
	if p.stdinFasta != 0 {
		path := filepath.Join(c.game, "knucleotide-input.txt")
		if timed {
			path = in.fastaTimed
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		cmd.Stdin = f
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	if sink != nil {
		cmd.Stdout = sink
	}
	cmd.Stderr = &stderr
	// A tier arm's untimed run asks for the reach report, which its timed rounds do not print.
	report := a.kind == "tier" && sink == nil
	if a.kind == "tier" {
		cmd.Env = tierEnv(os.Environ(), report)
	}
	if err := cmd.Run(); err != nil {
		tail := stderr.String()
		if len(tail) > 400 {
			tail = tail[len(tail)-400:]
		}
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(tail))
	}
	if report {
		line, err := tierReach(stderr.Bytes())
		if err != nil {
			return nil, err
		}
		size := "test"
		if timed {
			size = "timed"
		}
		fmt.Fprintf(os.Stderr, "xbench: %s on %s at %s size: compiler tier %s\n", p.name, a.name, size, line)
		if exits, ok := tierExits(stderr.Bytes()); ok {
			fmt.Fprintf(os.Stderr, "xbench: %s on %s at %s size: exits %s\n", p.name, a.name, size, exits)
		}
	}
	return stdout.Bytes(), nil
}
