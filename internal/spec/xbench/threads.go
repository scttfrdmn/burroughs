package main

// ADR 0199's thread-scaling run (C1 of #1845, #1853): one fork-built module, written here, run by one engine binary
// at GOMAXPROCS 1, 2, 4 and 8, and at 8 on one host core. Every arm's output is checked against stock Go's native
// build of the same source before anything is timed, and every timed run's reached-witness (the most chunks in
// flight at once, from the module's stderr) is recorded beside its time.
//
// ADR 0201 (C2 of #1845, #1854) adds a fourth program, `ensemble`: go-notebook's ensemble notebook, one committed
// fork-built module of its own. Its oracle is the notebook's native build's output, committed beside the module, and
// its reached-witness is the notebook's `peakInFlight`, the most cells in flight at once, from its stats line. Its
// check also runs it under `--serial`, the notebook's own neuter. `-programs` chooses which programs run, C1's three
// by default.
//
//	xbench threads check -module PATH -engine PATH -native PATH -game DIR -out DIR [-pin] [-programs LIST] [-notebook DIR]
//	xbench threads run   -module PATH -engine PATH -native PATH -game DIR -out DIR [-pin] [-programs LIST] [-notebook DIR] [-rounds N] [-prov FILE]

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// c1Bench is one program the run times, at its checked size and at its timed size. For C1's three the checked size
// is the Game's test size. notebook marks ADR 0201's ensemble, whose size is its step count.
type c1Bench struct {
	name        string
	test, timed int
	notebook    bool
}

// c1Benches are ADR 0199's three and ADR 0201's notebook. C1's timed sizes were sized on darwin/arm64 before any
// measured run (#1853): each takes about 2.4 s or less at width 8 there, and 5 s to 13 s at width 1, so procs8 clears
// ADR 0196's 1 s floor and a round of the five arms stays near four minutes. The run's check confirms the floor on
// janus. The notebook's 300 steps took 72.8 s at width 1 and 12.4 s at width 8 in #1854's exploratory run.
func c1Benches() []c1Bench {
	return []c1Bench{
		{name: "mandelbrot", test: 200, timed: 1000},
		{name: "spectralnorm", test: 100, timed: 700},
		{name: "fannkuchredux", test: 7, timed: 9},
		{name: "ensemble", test: 10, timed: 300, notebook: true},
	}
}

// defaultPrograms is C1's three, so that C1's invocation is unchanged.
const defaultPrograms = "mandelbrot,spectralnorm,fannkuchredux"

// selectPrograms keeps c1Benches' order and refuses a name it does not hold.
func selectPrograms(list string) ([]c1Bench, error) {
	want := map[string]bool{}
	for _, n := range strings.Split(list, ",") {
		if n = strings.TrimSpace(n); n != "" {
			want[n] = true
		}
	}
	var out []c1Bench
	for _, b := range c1Benches() {
		if want[b.name] {
			out = append(out, b)
			delete(want, b.name)
		}
	}
	if len(want) > 0 || len(out) == 0 {
		return nil, fmt.Errorf("threads: -programs %q names no program or one this run does not hold", list)
	}
	return out, nil
}

// threadArm is one width: the module under GOMAXPROCS=width, and, when pinned, the engine confined to one host
// core by taskset. serial is the notebook's `--serial`, which only the check runs.
type threadArm struct {
	name   string
	width  int
	pin    bool
	serial bool
}

func threadArms(pin bool) []threadArm {
	arms := []threadArm{{name: "procs1", width: 1}, {name: "procs2", width: 2}, {name: "procs4", width: 4}, {name: "procs8", width: 8}}
	if pin {
		arms = append(arms, threadArm{name: "pin8", width: 8, pin: true})
	}
	return arms
}

type threadsConfig struct {
	module, engine, native, game, out, prov string
	notebook                                string
	programs                                []c1Bench
	pin                                     bool
	rounds                                  int
}

func cmdThreads(args []string) error {
	if len(args) < 1 || (args[0] != "check" && args[0] != "run") {
		return errors.New("usage: xbench threads check|run -module PATH -engine PATH -native PATH -game DIR -out DIR [-pin] [-programs LIST] [-notebook DIR] [-rounds N] [-prov FILE]")
	}
	mode := args[0]
	fs := flag.NewFlagSet("threads", flag.ContinueOnError)
	var c threadsConfig
	fs.StringVar(&c.module, "module", "", "the fork-built module")
	fs.StringVar(&c.engine, "engine", "", "the burroughs binary")
	fs.StringVar(&c.native, "native", "", "stock Go's native build of the module's source: the oracle")
	fs.StringVar(&c.game, "game", "", "the Game install, for its expected outputs at the test sizes")
	fs.StringVar(&c.out, "out", "", "the results directory")
	fs.StringVar(&c.prov, "prov", "", "a provenance block for the bench files' header")
	fs.BoolVar(&c.pin, "pin", false, "add the pin8 arm, the engine under taskset -c 0 (Linux)")
	fs.IntVar(&c.rounds, "rounds", 10, "interleaved rounds; a multiple of the arm count")
	fs.StringVar(&c.notebook, "notebook", "", "ADR 0201's directory: ensemble.wasm and its committed native outputs")
	programs := fs.String("programs", defaultPrograms, "the programs to run, comma-separated")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if c.module == "" || c.engine == "" || c.native == "" || c.game == "" || c.out == "" {
		return errors.New("threads: -module, -engine, -native, -game and -out are all required")
	}
	var err error
	if c.programs, err = selectPrograms(*programs); err != nil {
		return err
	}
	for _, b := range c.programs {
		if b.notebook && c.notebook == "" {
			return fmt.Errorf("threads: %s needs -notebook", b.name)
		}
	}
	arms := threadArms(c.pin)
	if c.pin {
		if _, err := exec.LookPath("taskset"); err != nil {
			return errors.New("threads: -pin needs taskset, which is not on PATH")
		}
	}
	if err := threadsCheck(c, arms); err != nil {
		return err
	}
	if mode == "check" {
		return nil
	}
	return threadsRun(c, arms)
}

// markRE reads the module's reached-witness line.
var markRE = regexp.MustCompile(`at most (\d+) chunk\(s\) in flight at once, of (\d+) workers, at GOMAXPROCS (\d+)`)

// statsRE reads the notebook's stats line, which a headless run prints on stderr under NOTEBOOK_STATS=1. The two
// fields are in the order go-notebook writes them.
var statsRE = regexp.MustCompile(`\{"event":"stats","gomaxprocs":(\d+),"peakInFlight":(\d+),"serial":(true|false)`)

// c1Result is one run's stdout, its reached-witness, and its wall time.
type c1Result struct {
	stdout   []byte
	mark     int
	gomax    int
	duration time.Duration
}

// runModule runs the module once on an arm and reads its reached-witness. stdout is kept only when keep is set:
// a timed run's output was checked before the rounds, and is discarded as Set P's is.
func runModule(c threadsConfig, a threadArm, b c1Bench, n int, keep bool) (c1Result, error) {
	argv := []string{c.engine, "run", "--env", "GOMAXPROCS=" + strconv.Itoa(a.width), c.module, "--", b.name, strconv.Itoa(n)}
	if b.notebook {
		argv = []string{
			c.engine, "run", "--env", "GOMAXPROCS=" + strconv.Itoa(a.width), "--env", "NOTEBOOK_STATS=1",
			filepath.Join(c.notebook, "ensemble.wasm"), "--", "--headless", "--json", "--set", "n=" + strconv.Itoa(n),
		}
		if a.serial {
			argv = append(argv, "--serial")
		}
	}
	if a.pin {
		argv = append([]string{"taskset", "-c", "0"}, argv...)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	var stdout, stderr bytes.Buffer
	if keep {
		cmd.Stdout = &stdout
	}
	cmd.Stderr = &stderr
	start := time.Now()
	err := cmd.Run()
	d := time.Since(start)
	if err != nil {
		return c1Result{}, fmt.Errorf("%s %d on %s: %w (stderr: %s)", b.name, n, a.name, err, strings.TrimSpace(stderr.String()))
	}
	// The count and the GOMAXPROCS the module reports, at their submatch indexes in its own line.
	m, ci, gi := markRE.FindStringSubmatch(stderr.String()), 1, 3
	if b.notebook {
		m, ci, gi = statsRE.FindStringSubmatch(stderr.String()), 2, 1
		if m != nil && (m[3] == "true") != a.serial {
			return c1Result{}, fmt.Errorf("%s %d on %s: the notebook ran with serial %s, not the %v it was given", b.name, n, a.name, m[3], a.serial)
		}
	}
	if m == nil {
		return c1Result{}, fmt.Errorf("%s %d on %s: no reached-witness line on stderr: %q", b.name, n, a.name, stderr.String())
	}
	mark, err := strconv.Atoi(m[ci])
	if err != nil {
		return c1Result{}, fmt.Errorf("%s %d on %s: the reached-witness's count: %w", b.name, n, a.name, err)
	}
	gomax, err := strconv.Atoi(m[gi])
	if err != nil {
		return c1Result{}, fmt.Errorf("%s %d on %s: the reached-witness's GOMAXPROCS: %w", b.name, n, a.name, err)
	}
	if gomax != a.width {
		return c1Result{}, fmt.Errorf("%s %d on %s: the module ran at GOMAXPROCS %d, not the %d it was given", b.name, n, a.name, gomax, a.width)
	}
	return c1Result{stdout: stdout.Bytes(), mark: mark, gomax: gomax, duration: d}, nil
}

// threadsCheck is ADR 0199's *output first*: stock Go's native build runs each benchmark at the Game's test size,
// where it must equal the Game's expected output, and at the timed size, where its output becomes the oracle. Then
// every arm runs both sizes against those outputs. At width 1 the mark must be 1; at width 2 or more a mark of 1 is
// reported, since such a run is not a figure of parallelism.
//
// The notebook's oracle is its native build's output at both sizes, committed beside its module (ADR 0201), because
// the native build needs go-notebook's source and a host with a network. Its check adds `--serial` at width 8 and the
// checked size, where the mark must be 1: the notebook's own neuter.
func threadsCheck(c threadsConfig, arms []threadArm) error {
	oracle := map[string][]byte{}
	var bad []string
	for _, b := range c.programs {
		checkArms := arms
		if b.notebook {
			for _, n := range []int{b.test, b.timed} {
				out, err := os.ReadFile(filepath.Join(c.notebook, fmt.Sprintf("expected-n%d.json", n)))
				if err != nil {
					return fmt.Errorf("the notebook's committed native output: %w", err)
				}
				oracle[fmt.Sprintf("%s/%d", b.name, n)] = out
			}
			checkArms = append(append([]threadArm(nil), arms...), threadArm{name: "serial8", width: 8, serial: true})
		} else {
			want, err := os.ReadFile(filepath.Join(c.game, b.name+"-output.txt"))
			if err != nil {
				return err
			}
			for _, n := range []int{b.test, b.timed} {
				out, err := exec.Command(c.native, b.name, strconv.Itoa(n)).Output()
				if err != nil {
					return fmt.Errorf("the native oracle, %s %d: %w", b.name, n, err)
				}
				if n == b.test && !bytes.Equal(out, want) {
					bad = append(bad, fmt.Sprintf("the native oracle's %s %d is not the Game's expected output", b.name, n))
				}
				oracle[fmt.Sprintf("%s/%d", b.name, n)] = out
			}
		}
		for _, a := range checkArms {
			for _, n := range []int{b.test, b.timed} {
				if a.serial && n != b.test {
					continue
				}
				r, err := runModule(c, a, b, n, true)
				if err != nil {
					bad = append(bad, err.Error())
					continue
				}
				fmt.Fprintf(os.Stderr, "xbench: threads check %-13s %-8d %-6s %7.2fs, mark %d\n", b.name, n, a.name, r.duration.Seconds(), r.mark)
				if !bytes.Equal(r.stdout, oracle[fmt.Sprintf("%s/%d", b.name, n)]) {
					bad = append(bad, fmt.Sprintf("%s %d on %s: output differs from stock Go's", b.name, n, a.name))
				}
				switch {
				case a.serial && r.mark != 1:
					bad = append(bad, fmt.Sprintf("%s %d on %s: mark %d under --serial, the notebook's own neuter", b.name, n, a.name, r.mark))
				case a.width == 1 && r.mark != 1:
					bad = append(bad, fmt.Sprintf("%s %d on %s: mark %d at width 1, where a chunk keeps the only P from entry to exit", b.name, n, a.name, r.mark))
				case a.width >= 2 && !a.pin && !a.serial && r.mark < 2:
					fmt.Fprintf(os.Stderr, "xbench: threads check: %s %d on %s read mark %d at width %d, so that run is not a figure of parallelism\n", b.name, n, a.name, r.mark, a.width)
				}
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("%d disagreement(s), so nothing is timed:\n  %s", len(bad), strings.Join(bad, "\n  "))
	}
	fmt.Printf("xbench: threads: %d program(s) agree with stock Go on %d arm(s)\n", len(c.programs), len(arms))
	return nil
}

// benchSet names a program's record in a bench line: C1 for ADR 0199's three, C2 for ADR 0201's notebook.
func benchSet(b c1Bench) string {
	if b.notebook {
		return "C2"
	}
	return "C1"
}

// threadsRun times every benchmark on every arm in interleaved, rotated rounds (ADR 0196's protocol), writing one
// benchstat file per arm and every run's mark to marks.tsv.
func threadsRun(c threadsConfig, arms []threadArm) error {
	if c.rounds%len(arms) != 0 {
		return fmt.Errorf("-rounds %d is not a multiple of the %d arms, so the arms would not hold each slot equally often", c.rounds, len(arms))
	}
	header := "goos: wasip1\ngoarch: wasm\npkg: xbench-threads\n"
	if c.prov != "" {
		p, err := os.ReadFile(c.prov)
		if err != nil {
			return err
		}
		header += strings.TrimRight(string(p), "\n") + "\n"
	}
	var files []*bytes.Buffer
	for range arms {
		files = append(files, bytes.NewBufferString(header))
	}
	var marks strings.Builder
	marks.WriteString("# round\tbenchmark\tarm\twidth\tmark\tns\n")
	for r := range c.rounds {
		for _, b := range c.programs {
			for _, i := range rotation(len(arms), r) {
				a := arms[i]
				res, err := runModule(c, a, b, b.timed, false)
				if err != nil {
					return fmt.Errorf("round %d: %w", r, err)
				}
				fmt.Fprintf(files[i], "Benchmark%s/%s 1 %d ns/op\n", benchSet(b), b.name, res.duration.Nanoseconds())
				fmt.Fprintf(&marks, "%d\t%s\t%s\t%d\t%d\t%d\n", r, b.name, a.name, a.width, res.mark, res.duration.Nanoseconds())
			}
		}
		fmt.Fprintf(os.Stderr, "xbench: threads round %d of %d done\n", r+1, c.rounds)
	}
	for i, a := range arms {
		if err := os.WriteFile(filepath.Join(c.out, a.name+".bench"), files[i].Bytes(), 0o644); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(c.out, "marks.tsv"), []byte(marks.String()), 0o644)
}
