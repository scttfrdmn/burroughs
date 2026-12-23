package main

// ADR 0199's thread-scaling run (C1 of #1845, #1853): one fork-built module, written here, run by one engine binary
// at GOMAXPROCS 1, 2, 4 and 8, and at 8 on one host core. Every arm's output is checked against stock Go's native
// build of the same source before anything is timed, and every timed run's reached-witness (the most chunks in
// flight at once, from the module's stderr) is recorded beside its time.
//
//	xbench threads check -module PATH -engine PATH -native PATH -game DIR -out DIR [-pin]
//	xbench threads run   -module PATH -engine PATH -native PATH -game DIR -out DIR [-pin] [-rounds N] [-prov FILE]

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

// c1Bench is one of the module's three benchmarks, at the Game's test size and at its timed size.
type c1Bench struct {
	name        string
	test, timed int
}

// c1Benches are ADR 0199's three. The timed sizes were sized on darwin/arm64 before any measured run (#1853):
// each takes about 2.4 s or less at width 8 there, and 5 s to 13 s at width 1, so procs8 clears ADR 0196's 1 s
// floor and a round of the five arms stays near four minutes. The run's check confirms the floor on janus.
func c1Benches() []c1Bench {
	return []c1Bench{
		{name: "mandelbrot", test: 200, timed: 1000},
		{name: "spectralnorm", test: 100, timed: 700},
		{name: "fannkuchredux", test: 7, timed: 9},
	}
}

// threadArm is one width: the module under GOMAXPROCS=width, and, when pinned, the engine confined to one host
// core by taskset.
type threadArm struct {
	name  string
	width int
	pin   bool
}

func threadArms(pin bool) []threadArm {
	arms := []threadArm{{"procs1", 1, false}, {"procs2", 2, false}, {"procs4", 4, false}, {"procs8", 8, false}}
	if pin {
		arms = append(arms, threadArm{"pin8", 8, true})
	}
	return arms
}

type threadsConfig struct {
	module, engine, native, game, out, prov string
	pin                                     bool
	rounds                                  int
}

func cmdThreads(args []string) error {
	if len(args) < 1 || (args[0] != "check" && args[0] != "run") {
		return errors.New("usage: xbench threads check|run -module PATH -engine PATH -native PATH -game DIR -out DIR [-pin] [-rounds N] [-prov FILE]")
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
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if c.module == "" || c.engine == "" || c.native == "" || c.game == "" || c.out == "" {
		return errors.New("threads: -module, -engine, -native, -game and -out are all required")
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
	m := markRE.FindStringSubmatch(stderr.String())
	if m == nil {
		return c1Result{}, fmt.Errorf("%s %d on %s: no reached-witness line on stderr: %q", b.name, n, a.name, stderr.String())
	}
	mark, err := strconv.Atoi(m[1])
	if err != nil {
		return c1Result{}, fmt.Errorf("%s %d on %s: the reached-witness's count: %w", b.name, n, a.name, err)
	}
	gomax, err := strconv.Atoi(m[3])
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
func threadsCheck(c threadsConfig, arms []threadArm) error {
	oracle := map[string][]byte{}
	var bad []string
	for _, b := range c1Benches() {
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
		for _, a := range arms {
			for _, n := range []int{b.test, b.timed} {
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
				case a.width == 1 && r.mark != 1:
					bad = append(bad, fmt.Sprintf("%s %d on %s: mark %d at width 1, where a chunk keeps the only P from entry to exit", b.name, n, a.name, r.mark))
				case a.width >= 2 && !a.pin && r.mark < 2:
					fmt.Fprintf(os.Stderr, "xbench: threads check: %s %d on %s read mark %d at width %d, so that run is not a figure of parallelism\n", b.name, n, a.name, r.mark, a.width)
				}
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("%d disagreement(s), so nothing is timed:\n  %s", len(bad), strings.Join(bad, "\n  "))
	}
	fmt.Printf("xbench: threads: %d benchmarks agree with stock Go on %d arm(s)\n", len(c1Benches()), len(arms))
	return nil
}

// threadsRun times every benchmark on every arm in interleaved, rotated rounds (ADR 0196's protocol), writing one
// benchstat file per arm and every run's mark to marks.tsv.
func threadsRun(c threadsConfig, arms []threadArm) error {
	if c.rounds%len(arms) != 0 {
		return fmt.Errorf("-rounds %d is not a multiple of the %d arms, so the arms would not hold each slot equally often", c.rounds, len(arms))
	}
	header := "goos: wasip1\ngoarch: wasm\npkg: xbench-c1\n"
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
		for _, b := range c1Benches() {
			for _, i := range rotation(len(arms), r) {
				a := arms[i]
				res, err := runModule(c, a, b, b.timed, false)
				if err != nil {
					return fmt.Errorf("round %d: %w", r, err)
				}
				fmt.Fprintf(files[i], "BenchmarkC1/%s 1 %d ns/op\n", b.name, res.duration.Nanoseconds())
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
