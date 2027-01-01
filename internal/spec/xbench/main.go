// Command xbench is ADR 0196's cross-engine harness: it builds Set P's modules, checks every arm's output
// against an oracle before anything is timed, and then times whole processes in interleaved, rotated
// rounds, writing one benchstat file per arm.
//
// It lives under internal/spec because ratio.sh's comparator, fixed by ruling (#113), counts that
// directory as instrument: a harness under any other non-test path would be counted as engine.
//
// Usage (scripts/xbench.sh drives it; `make xbench` and `make lab-xbench` drive that):
//
//	xbench build -game DIR -out DIR [-go GO] -notebook DIR -notebook-tool PATH -notebook-go TOOLCHAIN
//	xbench check -game DIR -out DIR -arm NAME=KIND:PATH...
//	xbench run   -game DIR -out DIR -arm NAME=KIND:PATH... [-rounds N] [-prov FILE]
//	xbench threads check|run ...   ADR 0199's thread-scaling run (threads.go; scripts/xthreads.sh drives it)
//	xbench setr check|run ...      Set R's census members (setr.go; scripts/xbench.sh --setr drives it)
//
// KIND is burroughs, wazero or wasmtime. Every arm is one process per measurement, with no warm cache:
// wazero is run without -cachedir and wasmtime with its cache off.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "build":
		err = cmdBuild(os.Args[2:])
	case "check":
		err = cmdCheck(os.Args[2:])
	case "run":
		err = cmdRun(os.Args[2:])
	case "threads":
		err = cmdThreads(os.Args[2:])
	case "setr":
		err = cmdSetR(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "xbench:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: xbench build|check|run -game DIR -out DIR [-arm NAME=KIND:PATH]... [-rounds N] [-go GO]\n"+
		"       xbench threads check|run -module PATH -engine PATH -native PATH -game DIR -out DIR [-pin] [-rounds N] [-prov FILE]\n"+
		"       xbench setr check|run -interp PATH -tier PATH -forkp3 DIR -stdin FILE -out DIR [-go GO] [-v] [-rounds N] [-prov FILE]")
	os.Exit(2)
}

// armFlags collects repeated -arm values.
type armFlags []arm

func (a *armFlags) String() string { return fmt.Sprint(*a) }

func (a *armFlags) Set(v string) error {
	x, err := parseArm(v)
	if err != nil {
		return err
	}
	*a = append(*a, x)
	return nil
}

type common struct {
	game, out, gobin string
	prov             string
	arms             armFlags
	rounds           int
	verbose          bool
	only             string
	// The notebook's build (ADR 0196's amendment 2): go-notebook's source, prepared by scripts/xbench.sh, its
	// `notebook` tool built from that source, and the Go toolchain the tool's builds name in GOTOOLCHAIN.
	notebook, notebookTool, notebookGo string
}

// selected is Set P, narrowed by -only to one program for sizing. A narrowed set is never a run's
// reference set: cmdRun refuses -only.
func (c common) selected() []program {
	if c.only == "" {
		return setP()
	}
	var ps []program
	for _, p := range setP() {
		if p.name == c.only {
			ps = append(ps, p)
		}
	}
	return ps
}

func parse(args []string, needArms bool) (common, error) {
	var c common
	fs := flag.NewFlagSet("xbench", flag.ContinueOnError)
	fs.StringVar(&c.game, "game", "", "the Game install from scripts/game-fetch.sh")
	fs.StringVar(&c.out, "out", "", "the build and results directory")
	fs.StringVar(&c.gobin, "go", "go", "the stock Go that builds Set P")
	fs.Var(&c.arms, "arm", "an arm, NAME=KIND:PATH (repeatable)")
	fs.IntVar(&c.rounds, "rounds", 12, "timed rounds per arm, a multiple of the arm count")
	fs.StringVar(&c.prov, "prov", "", "run: a provenance block (scripts/labprov's) written into every arm's file")
	fs.BoolVar(&c.verbose, "v", false, "check: print each run's wall time, for sizing (not a figure)")
	fs.StringVar(&c.only, "only", "", "check: one program only, for sizing")
	fs.StringVar(&c.notebook, "notebook", "", "build: go-notebook's source, as scripts/xbench.sh prepares it")
	fs.StringVar(&c.notebookTool, "notebook-tool", "", "build: the notebook tool built from that source")
	fs.StringVar(&c.notebookGo, "notebook-go", "", "build: the Go toolchain the notebook tool's builds use (GOTOOLCHAIN)")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	if c.game == "" || c.out == "" {
		return c, errors.New("-game and -out are required")
	}
	// Absolute, because a module build runs with its own working directory.
	var err error
	if c.game, err = filepath.Abs(c.game); err != nil {
		return c, err
	}
	if c.out, err = filepath.Abs(c.out); err != nil {
		return c, err
	}
	if c.notebook != "" {
		if c.notebook, err = filepath.Abs(c.notebook); err != nil {
			return c, err
		}
	}
	if needArms && len(c.arms) == 0 {
		return c, errors.New("at least one -arm is required")
	}
	if c.rounds < 1 {
		return c, errors.New("-rounds must be at least 1")
	}
	return c, nil
}

// cmdBuild builds every module twice and refuses a pair that differs, which is ab.sh's reproducibility
// rule carried to modules (ADR 0196, the protocol). The manifest records each module's digest and the Go
// that built it.
func cmdBuild(args []string) error {
	c, err := parse(args, false)
	if err != nil {
		return err
	}
	err = os.MkdirAll(filepath.Join(c.out, "wasm"), 0o755)
	if err != nil {
		return err
	}
	ver, err := output(exec.Command(c.gobin, "version"))
	if err != nil {
		return fmt.Errorf("go version: %w", err)
	}
	goroot, err := output(exec.Command(c.gobin, "env", "GOROOT"))
	if err != nil {
		return fmt.Errorf("go env GOROOT: %w", err)
	}
	emptyDir := filepath.Join(c.out, "empty")
	if werr := writeEmpty(emptyDir); werr != nil {
		return werr
	}
	var manifest strings.Builder
	fmt.Fprintf(&manifest, "# go\t%s\n# goroot\t%s\n", strings.TrimSpace(ver), strings.TrimSpace(goroot))
	if c.notebook == "" || c.notebookTool == "" || c.notebookGo == "" {
		return errors.New("Set P's notebook needs -notebook, -notebook-tool and -notebook-go, which scripts/xbench.sh prepares")
	}
	// The install's PIN, not `notebook version`, which reads "dev" for a tool built from source.
	pin, err := os.ReadFile(filepath.Join(filepath.Dir(c.notebook), "PIN"))
	if err != nil {
		return fmt.Errorf("the go-notebook install's PIN: %w", err)
	}
	for line := range strings.Lines(string(pin)) {
		k, v, _ := strings.Cut(strings.TrimSpace(line), " ")
		fmt.Fprintf(&manifest, "# notebook-%s\t%s\n", k, v)
	}
	for _, p := range setP() {
		dst := filepath.Join(c.out, "wasm", p.name+".wasm")
		var digests [2]string
		for i := range digests {
			tmp := fmt.Sprintf("%s.%d", dst, i)
			if err := buildModule(c, emptyDir, p, tmp); err != nil {
				return fmt.Errorf("%s: %w", p.name, err)
			}
			d, err := fileDigest(tmp)
			if err != nil {
				return err
			}
			digests[i] = d
		}
		if digests[0] != digests[1] {
			return fmt.Errorf("%s: two builds differ (%s, %s), so the module is not reproducible", p.name, digests[0], digests[1])
		}
		if err := os.Rename(dst+".0", dst); err != nil {
			return err
		}
		_ = os.Remove(dst + ".1")
		fmt.Fprintf(&manifest, "%s\t%s\n", p.name, digests[0])
		if p.source == srcNotebook {
			if err := notebookOracle(c, p); err != nil {
				return fmt.Errorf("%s: its native oracle: %w", p.name, err)
			}
		}
	}
	// ADR 0196: the licence text is kept beside the built modules, with the commit they were built from.
	for _, f := range []string{"LICENSE", "PIN"} {
		b, rerr := os.ReadFile(filepath.Join(c.game, f))
		if rerr != nil {
			return rerr
		}
		if werr := os.WriteFile(filepath.Join(c.out, "wasm", "benchmarksgame-"+f), b, 0o644); werr != nil {
			return werr
		}
	}
	if err := os.WriteFile(filepath.Join(c.out, "manifest.tsv"), []byte(manifest.String()), 0o644); err != nil {
		return err
	}
	fmt.Printf("xbench: built %d modules with %s", len(setP()), ver)
	return nil
}

func buildModule(c common, emptyDir string, p program, dst string) error {
	var cmd *exec.Cmd
	env := []string{"GOOS=wasip1", "GOARCH=wasm", "GOFLAGS="}
	switch p.source {
	case srcGame:
		cmd = exec.Command(c.gobin, "build", "-trimpath", "-o", dst, "./"+p.name)
		cmd.Dir = filepath.Join(c.game, "src")
	case srcStdlib:
		cmd = exec.Command(c.gobin, "test", "-c", "-trimpath", "-o", dst, p.pkg)
	case srcNotebook:
		cmd = notebookBuild(c, p, dst)
		env = append([]string{"GOOS=wasip1", "GOARCH=wasm"}, notebookEnv(c)...)
	case srcEmpty:
		cmd = exec.Command(c.gobin, "build", "-trimpath", "-o", dst, ".")
		cmd.Dir = emptyDir
	}
	cmd.Env = append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %w\n%s", cmd.Args, err, out)
	}
	return nil
}

// notebookBuild is go-notebook's own build of the notebook at p.pkg: it generates the notebook's program and
// compiles it with the Go that GOTOOLCHAIN names (notebookEnv).
func notebookBuild(c common, p program, dst string) *exec.Cmd {
	cmd := exec.Command(c.notebookTool, "build", "-o", dst, "./"+p.pkg)
	cmd.Dir = c.notebook
	return cmd
}

// notebookEnv is a notebook build's environment, past its GOOS and GOARCH.
//   - `-trimpath` reaches the compile through GOFLAGS, because the generated program lives in a temporary directory
//     whose name would otherwise be in the module.
//   - `-mod=vendor` builds from the install's vendored dependencies (scripts/notebook-fetch.sh), so a host with no
//     network builds it.
//   - GIT_CEILING_DIRECTORIES stops git's search at the install. go-notebook writes the commit and dirty state of
//     the repository enclosing the notebook into the module (`gitState`, `git -C dir rev-parse`), and the install
//     sits in this repository's tree. Without it the module carried this repository's commit, and its digest moved
//     with every commit here and with every uncommitted edit.
//
// NEUTER, run: drop GIT_CEILING_DIRECTORIES, and turing's native output reads `"commit":"<this tree's short SHA>"`
// where it reads none.
func notebookEnv(c common) []string {
	return []string{
		"GOFLAGS=-mod=vendor -trimpath -buildvcs=false", "GOWORK=off", "GOTOOLCHAIN=" + c.notebookGo,
		"GIT_CEILING_DIRECTORIES=" + filepath.Dir(c.notebook),
	}
}

// notebookOracle builds the notebook natively, runs it at its test size, and writes its output beside the
// module as `<name>-native.json`, which `check` judges every arm's test-size output against (ADR 0196's
// item 3). The native binary is the same source through the same tool, for the host.
func notebookOracle(c common, p program) error {
	bin := filepath.Join(c.out, "notebook", p.name+"-native")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		return err
	}
	cmd := notebookBuild(c, p, bin)
	cmd.Env = append(append(os.Environ(), "GOOS=", "GOARCH="), notebookEnv(c)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %w\n%s", cmd.Args, err, out)
	}
	run := exec.Command(bin, p.testArgs...)
	run.Env = append(os.Environ(), guestEnv...)
	var stderr bytes.Buffer
	run.Stderr = &stderr
	out, err := run.Output()
	if err != nil {
		return fmt.Errorf("%v: %w: %s", run.Args, err, strings.TrimSpace(stderr.String()))
	}
	return os.WriteFile(filepath.Join(c.out, "wasm", p.name+"-native.json"), out, 0o644)
}

// writeEmpty writes the anti-pass list's third item: an empty main, timed beside every program so a
// run's startup cost is read off the same run.
func writeEmpty(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module empty\n\ngo 1.26\n"), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644)
}

// cmdCheck is ADR 0196's *output first*: every arm runs every program at its test size against the
// Game's expected output (or the test binary's PASS), and at its timed size against the first arm, before
// anything is timed. A disagreement is a defect to file, not a figure, so it fails the command.
func cmdCheck(args []string) error {
	c, err := parse(args, true)
	if err != nil {
		return err
	}
	goroot, err := readGoroot(c.out)
	if err != nil {
		return err
	}
	inputs, err := prepareInputs(c)
	if err != nil {
		return err
	}
	var bad []string
	progs := c.selected()
	for _, p := range progs {
		var first []byte
		for i, a := range c.arms {
			start := time.Now()
			got, err := runOnce(a, c, goroot, inputs, p, false, nil)
			c.report(p, a, "test", start)
			if err != nil {
				bad = append(bad, fmt.Sprintf("%s on %s at test size: %v", p.name, a.name, err))
				continue
			}
			if err = p.judge(c, got); err != nil {
				bad = append(bad, fmt.Sprintf("%s on %s at test size: %v", p.name, a.name, err))
			}
			start = time.Now()
			timed, err := runOnce(a, c, goroot, inputs, p, true, nil)
			c.report(p, a, "timed", start)
			if err != nil {
				bad = append(bad, fmt.Sprintf("%s on %s at timed size: %v", p.name, a.name, err))
				continue
			}
			if p.comparable {
				if i == 0 {
					first = timed
				} else if !bytes.Equal(timed, first) {
					bad = append(bad, fmt.Sprintf("%s on %s at timed size: output differs from %s's", p.name, a.name, c.arms[0].name))
				}
			} else if !passed(timed) {
				bad = append(bad, fmt.Sprintf("%s on %s at timed size: no PASS", p.name, a.name))
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("%d disagreement(s), so nothing is timed:\n  %s", len(bad), strings.Join(bad, "\n  "))
	}
	fmt.Printf("xbench: %d programs agree on %d arm(s)\n", len(progs), len(c.arms))
	return nil
}

// report prints one check run's wall time under -v. It is a sizing aid read on whatever machine runs the
// check, never a figure: figures come from cmdRun's rounds on janus's measured slot.
func (c common) report(p program, a arm, size string, start time.Time) {
	if c.verbose {
		fmt.Fprintf(os.Stderr, "xbench: %-14s %-10s %-5s %8.2fs\n", p.name, a.name, size, time.Since(start).Seconds())
	}
}

// cmdRun times every program on every arm, round by round. Within a round the arms run in a rotated
// order (slot), so each arm holds each slot equally often once -rounds is a multiple of the arm count, and
// run order is not a confounder perfectly correlated with the arm (grave #612's lesson, from ab.sh).
func cmdRun(args []string) error {
	c, err := parse(args, true)
	if err != nil {
		return err
	}
	if c.only != "" || c.verbose {
		return errors.New("-only and -v are check's sizing aids; a run times the whole of Set P")
	}
	if c.rounds%len(c.arms) != 0 {
		return fmt.Errorf("-rounds %d is not a multiple of the %d arms, so the arms would not hold each slot equally often", c.rounds, len(c.arms))
	}
	goroot, err := readGoroot(c.out)
	if err != nil {
		return err
	}
	inputs, err := prepareInputs(c)
	if err != nil {
		return err
	}
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer null.Close()
	header, err := runHeader(c)
	if err != nil {
		return err
	}
	// Closed on every path, and checked on the one that returns success: a results file whose write or close
	// failed is a figure lost without a word.
	files := make([]*os.File, 0, len(c.arms))
	defer func() {
		for _, f := range files {
			_ = f.Close()
		}
	}()
	for _, a := range c.arms {
		f, ferr := os.Create(filepath.Join(c.out, a.name+".bench"))
		if ferr != nil {
			return ferr
		}
		files = append(files, f)
		if _, err = f.WriteString(header); err != nil {
			return err
		}
	}
	err = writeArms(c)
	if err != nil {
		return err
	}
	for r := range c.rounds {
		for _, p := range setP() {
			for _, i := range rotation(len(c.arms), r) {
				a := c.arms[i]
				start := time.Now()
				if _, err = runOnce(a, c, goroot, inputs, p, true, null); err != nil {
					return fmt.Errorf("round %d, %s on %s: %w", r, p.name, a.name, err)
				}
				if _, err = fmt.Fprintln(files[i], benchLine(p.name, time.Since(start))); err != nil {
					return err
				}
			}
		}
		fmt.Fprintf(os.Stderr, "xbench: round %d of %d done\n", r+1, c.rounds)
	}
	for _, f := range files {
		err = f.Close()
		if err != nil {
			return err
		}
	}
	files = nil
	return nil
}

// runHeader is the configuration block written into every arm's file. **Its bytes are the same in every
// file**, because benchstat splits its table on any `key: value` line whose value differs between files
// and drops the p-value (measured; scripts/labprov's header). So nothing that names an arm is in it: the
// file name is the arm, and arms.tsv says what each arm is. The provenance block (-prov) is
// scripts/labprov's, taken once for the run.
func runHeader(c common) (string, error) { return benchHeader("wasip1", c.prov) }

// benchHeader is runHeader for a set whose guests target goos: Set P's are wasip1, and Set R's are wasip3
// components (setr.go).
func benchHeader(goos, prov string) (string, error) {
	var b strings.Builder
	b.WriteString("goos: " + goos + "\ngoarch: wasm\npkg: xbench\n")
	if prov != "" {
		p, err := os.ReadFile(prov)
		if err != nil {
			return "", err
		}
		b.Write(p)
		if len(p) > 0 && p[len(p)-1] != '\n' {
			b.WriteByte('\n')
		}
	}
	return b.String(), nil
}

// writeArms records each arm's kind, path and engine digest beside the bench files, which cannot carry
// them (runHeader).
func writeArms(c common) error {
	var b strings.Builder
	b.WriteString("# arm\tkind\tsha256\tpath\n")
	for _, a := range c.arms {
		d, err := fileDigest(a.path)
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\n", a.name, a.kind, d, a.path)
	}
	return os.WriteFile(filepath.Join(c.out, "arms.tsv"), []byte(b.String()), 0o644)
}

// rotation is the order of arm indices in round r: the arm at index i runs in slot (i+r) mod k.
func rotation(k, r int) []int {
	order := make([]int, k)
	for i := range k {
		order[(i+r)%k] = i
	}
	return order
}

// benchLine is one measurement as benchstat reads it. The name carries no arm, so that benchstat pairs
// the files' rows by program.
func benchLine(prog string, d time.Duration) string {
	return fmt.Sprintf("BenchmarkSetP/%s 1 %d ns/op", prog, d.Nanoseconds())
}

func output(cmd *exec.Cmd) (string, error) {
	b, err := cmd.Output()
	return string(b), err
}

func fileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func readGoroot(out string) (string, error) {
	b, err := os.ReadFile(filepath.Join(out, "manifest.tsv"))
	if err != nil {
		return "", fmt.Errorf("no manifest; run xbench build first: %w", err)
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "# goroot\t"); ok {
			return v, nil
		}
	}
	return "", errors.New("the manifest names no goroot")
}

func passed(out []byte) bool {
	return bytes.Contains(out, []byte("\nPASS\n")) || bytes.HasPrefix(out, []byte("PASS\n"))
}
