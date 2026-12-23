package main

import (
	"bytes"
	"errors"
	"fmt"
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
	srcEmpty
)

// program is one member of ADR 0196's Set P.
type program struct {
	name   string
	source source
	pkg    string // srcStdlib: the import path `go test -c` builds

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
		{name: "empty", source: srcEmpty, comparable: true},
	}
}

// testShort runs a test binary's Test functions only. Its examples write their stdout to a temp file, and
// no arm is granted a writable directory: Set P reads, and nothing it does writes the host's filesystem.
var testShort = []string{"-test.short", "-test.run=^Test"}

func benchArgs(bench string, n int) []string {
	return []string{"-test.run=^$", "-test.bench=" + bench, fmt.Sprintf("-test.benchtime=%dx", n)}
}

// judge reads a test-size output against its oracle.
func (p program) judge(game string, got []byte) error {
	switch {
	case p.source == srcStdlib:
		if !passed(got) {
			return errors.New("no PASS")
		}
		return nil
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

// arm is one engine under measurement.
type arm struct{ name, kind, path string }

func parseArm(v string) (arm, error) {
	name, rest, ok := strings.Cut(v, "=")
	kind, path, ok2 := strings.Cut(rest, ":")
	if !ok || !ok2 || name == "" || path == "" {
		return arm{}, fmt.Errorf("-arm %q: want NAME=KIND:PATH", v)
	}
	switch kind {
	case "burroughs", "wazero", "wasmtime":
	default:
		return arm{}, fmt.Errorf("-arm %q: kind %q is not burroughs, wazero or wasmtime", v, kind)
	}
	return arm{name: name, kind: kind, path: path}, nil
}

// command is the arm's CLI invocation of module with args, a read-only view of hostDir at guestDir (if
// hostDir is set), and env. Each engine spells the same three things its own way.
func (a arm) command(module string, args []string, hostDir, guestDir string, env []string) []string {
	var cmd []string
	switch a.kind {
	case "burroughs":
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
	if err := cmd.Run(); err != nil {
		tail := stderr.String()
		if len(tail) > 400 {
			tail = tail[len(tail)-400:]
		}
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(tail))
	}
	return stdout.Bytes(), nil
}
