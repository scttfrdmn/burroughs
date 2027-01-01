package main

// ADR 0196, Amendment 3 (R1 of #1933, #1941): Set R's census members, each run as a `burroughs run` process by two
// arms, the interpreter (a default build) and the tier (a build with -tags burroughs_compiler). Every member is judged
// on both arms by its witness's oracle before any round, and every tier run's reach report must show the program
// compiled, with only wit-component's shim and fixup declined (ADR 0208). A run checks first and refuses to time on
// any disagreement, and each round judges the server members again, because their driver reads every response.
//
//	xbench setr check -interp PATH -tier PATH -forkp3 DIR -stdin FILE -out DIR [-go GO] [-v]
//	xbench setr run   -interp PATH -tier PATH -forkp3 DIR -stdin FILE -out DIR [-go GO] [-rounds N] [-prov FILE]

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// member is one of Set R's census members (ADR 0196, Amendment 3, item 1).
type member struct {
	name string
	// threaded is the burroughsspawnp3 profile, which runs with gate:cm-shared-memory on.
	threaded bool
	// server is p3multim's shape: run with --inherit-network, and driven over HTTP by the witness's requests.
	server bool
	// stdin is whether the member reads p3cat.stdin.
	stdin bool
	// native is the .go.txt whose stock Go build is the oracle, and empty for a server member.
	native string
	// trap is p3trap's judge: stock Go's stdout, its panic line, and an exit that is not 0.
	trap bool
	// empty is the empty member, reported beside the others for the startup rule (item 4).
	empty bool
}

// setR is ADR 0196 Amendment 3's item 1: the programs the census's seven requirement witnesses run, by program and
// profile, and the empty member. Each member's witnesses are named beside it.
func setR() []member {
	return []member{
		{name: "p3exit0", native: "p3exit0", empty: true},
		{name: "p3multim-1m", server: true},                            // M-1, §6
		{name: "p3stdin", stdin: true, native: "p3stdin"},              // §4, §5
		{name: "p3sleep", native: "p3sleep"},                           // SP-3
		{name: "p3multim", threaded: true, server: true},               // M-1, §2, §5, §6
		{name: "p3trap", threaded: true, trap: true, native: "p3trap"}, // T-5.3
		{name: "p3stdin-spawn", threaded: true, stdin: true, native: "p3stdin"},
		{name: "p3sleep-spawn", threaded: true, native: "p3sleep"},
	}
}

// setrShimReasons are the only declines a tier run may report: wit-component's shim exports its table, and its
// fixup defines no function (ADR 0208, Amendment 1, item 1).
var setrShimReasons = map[string]bool{"exported table": true, "no function": true}

// setrGuard bounds one process, so a member that hangs fails the command rather than the slot.
const setrGuard = 10 * time.Minute

// multimHolds is the witness's number of /hold requests, and of the goroutines its /work requests run on
// (internal/component's c3Holds).
const multimHolds = 8

type setrConfig struct {
	interp, tier, forkp3, stdin, out, gobin, prov string
	rounds                                        int
	verbose                                       bool
	// natives holds each oracle's output, by .go.txt name, once check has built and run it.
	natives map[string]nativeRun
	// multimOut is p3multim.reading's stdout after READY.
	multimOut string
}

type nativeRun struct {
	stdout, stderr string
	exitOK         bool
}

func cmdSetR(args []string) error {
	if len(args) < 1 || (args[0] != "check" && args[0] != "run") {
		return errors.New("usage: xbench setr check|run -interp PATH -tier PATH -forkp3 DIR -stdin FILE -out DIR [-go GO] [-v] [-rounds N] [-prov FILE]")
	}
	mode := args[0]
	var c setrConfig
	fs := flag.NewFlagSet("setr", flag.ContinueOnError)
	fs.StringVar(&c.interp, "interp", "", "the interpreter arm: a default build of the burroughs CLI")
	fs.StringVar(&c.tier, "tier", "", "the tier arm: the burroughs CLI built with -tags burroughs_compiler")
	fs.StringVar(&c.forkp3, "forkp3", "", "internal/component/testdata/forkp3: the members and their sources")
	fs.StringVar(&c.stdin, "stdin", "", "internal/component/testdata/p3cat.stdin")
	fs.StringVar(&c.out, "out", "", "the results directory")
	fs.StringVar(&c.gobin, "go", "go", "the stock Go that builds the oracles")
	fs.StringVar(&c.prov, "prov", "", "run: a provenance block for the bench files' header")
	fs.IntVar(&c.rounds, "rounds", 12, "run: interleaved rounds, a multiple of the two arms")
	fs.BoolVar(&c.verbose, "v", false, "check: print each run's wall time, for sizing (not a figure)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if c.interp == "" || c.tier == "" || c.forkp3 == "" || c.stdin == "" || c.out == "" {
		return errors.New("setr: -interp, -tier, -forkp3, -stdin and -out are required")
	}
	if mode == "run" && (c.verbose || c.rounds < 2 || c.rounds%2 != 0) {
		return fmt.Errorf("setr run: -rounds %d must be a positive multiple of the two arms, and -v is check's", c.rounds)
	}
	if err := os.MkdirAll(c.out, 0o755); err != nil {
		return err
	}
	if err := c.setrCheck(); err != nil {
		return err
	}
	if mode == "check" {
		return nil
	}
	return c.setrRun()
}

// setrArms is the two arms, interpreter first: index 0 is the interpreter and 1 the tier.
func (c *setrConfig) setrArms() [2]arm {
	return [2]arm{{name: "interp", kind: "burroughs", path: c.interp}, {name: "tier", kind: "tier", path: c.tier}}
}

// setrCheck builds and runs every oracle, then runs every member on both arms and judges it: ADR 0196's output
// first. The interpreter arm must print no tier report, since a tagged binary there would time the tier under the
// interpreter's name, and the tier arm must report the program compiled.
func (c *setrConfig) setrCheck() error {
	reading, err := os.ReadFile(filepath.Join(c.forkp3, "p3multim.reading"))
	if err != nil {
		return fmt.Errorf("setr: the committed reading: %w", err)
	}
	if c.multimOut, err = readingStdout(reading); err != nil {
		return err
	}
	c.natives = map[string]nativeRun{}
	for _, m := range setR() {
		if m.native == "" || c.natives[m.native] != (nativeRun{}) {
			continue
		}
		n, nerr := c.runNative(m)
		if nerr != nil {
			return fmt.Errorf("setr: stock Go's %s: %w", m.native, nerr)
		}
		c.natives[m.native] = n
	}
	var bad []string
	for _, m := range setR() {
		for _, a := range c.setrArms() {
			start := time.Now()
			res, rerr := c.runMember(a, m, true)
			if c.verbose {
				fmt.Fprintf(os.Stderr, "xbench: setr %-14s %-7s %8.3fs\n", m.name, a.name, time.Since(start).Seconds())
			}
			if rerr == nil {
				rerr = c.judge(m, res)
			}
			if rerr == nil {
				rerr = setrReach(a, res.stderr)
			}
			if rerr != nil {
				bad = append(bad, fmt.Sprintf("%s on %s: %v", m.name, a.name, rerr))
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("setr: %d disagreement(s), so nothing is timed:\n  %s", len(bad), strings.Join(bad, "\n  "))
	}
	fmt.Printf("xbench: setr: %d members agree with their oracles on both arms, and the tier compiled each\n", len(setR()))
	return nil
}

// setrRun times every member on both arms, round by round, in the rotated order cmdRun uses, and writes
// interp.bench and tier.bench. A server member's responses are judged in every round, since its driver reads them.
func (c *setrConfig) setrRun() error {
	header, err := benchHeader("wasip3", c.prov)
	if err != nil {
		return err
	}
	arms := c.setrArms()
	var files [2]*os.File
	defer func() {
		for _, f := range files {
			if f != nil {
				_ = f.Close()
			}
		}
	}()
	for i, a := range arms {
		if files[i], err = os.Create(filepath.Join(c.out, a.name+".bench")); err != nil {
			return err
		}
		if _, err = files[i].WriteString(header); err != nil {
			return err
		}
	}
	if werr := writeArms(common{out: c.out, arms: armFlags{arms[0], arms[1]}}); werr != nil {
		return werr
	}
	for r := range c.rounds {
		for _, m := range setR() {
			for _, i := range rotation(2, r) {
				start := time.Now()
				res, rerr := c.runMember(arms[i], m, false)
				d := time.Since(start)
				if rerr == nil && m.server {
					rerr = c.judge(m, res)
				}
				if rerr != nil {
					return fmt.Errorf("setr: round %d, %s on %s: %w", r, m.name, arms[i].name, rerr)
				}
				if _, err = fmt.Fprintln(files[i], setrBenchLine(m.name, d)); err != nil {
					return err
				}
			}
		}
		fmt.Fprintf(os.Stderr, "xbench: setr round %d of %d done\n", r+1, c.rounds)
	}
	for i, f := range files {
		files[i] = nil
		if cerr := f.Close(); cerr != nil {
			return cerr
		}
	}
	return nil
}

// setrBenchLine is one measurement as benchstat reads it, named by member and not by arm.
func setrBenchLine(name string, d time.Duration) string {
	return fmt.Sprintf("BenchmarkSetR/%s 1 %d ns/op", name, d.Nanoseconds())
}

// memberRun is one process's outcome. For a server member, bodies is each response's body by request path.
type memberRun struct {
	stdout, stderr string
	exitOK         bool
	bodies         map[string]string
}

// setrEnv is a member's process environment: the caller's, without any tier or gate setting it carries, then
// gate:async on, and gate:cm-shared-memory on for a threaded member. The tier arm's reach report is asked for when
// report is set. The guest itself is given no environment, as the witnesses give it none.
func setrEnv(environ []string, m member, tierArm, report bool) []string {
	env := make([]string, 0, len(environ)+3)
	for _, e := range environ {
		if !strings.HasPrefix(e, "BURROUGHS_COMPILER") && !strings.HasPrefix(e, "BURROUGHS_ASYNC=") &&
			!strings.HasPrefix(e, "BURROUGHS_CM_SHARED_MEMORY=") {
			env = append(env, e)
		}
	}
	env = append(env, "BURROUGHS_ASYNC=1")
	if m.threaded {
		env = append(env, "BURROUGHS_CM_SHARED_MEMORY=1")
	}
	if report || !tierArm {
		// The interpreter arm is asked too, so a tagged binary there shows itself (setrReach).
		env = append(env, "BURROUGHS_COMPILER_REPORT=1")
	}
	return env
}

// runMember runs m once on a. report asks for the reach report. Output is captured on every run, timed ones too:
// Set R's members write at most a few hundred bytes, where Set P's fasta writes megabytes, which is why cmdRun
// discards Set P's.
func (c *setrConfig) runMember(a arm, m member, report bool) (memberRun, error) {
	args := []string{"run"}
	if m.server {
		args = append(args, "--inherit-network")
	}
	args = append(args, filepath.Join(c.forkp3, m.name+".wasm"))
	ctx, cancel := context.WithTimeout(context.Background(), setrGuard)
	defer cancel()
	cmd := bounded(ctx, a.path, args...)
	cmd.Env = setrEnv(os.Environ(), m, a.kind == "tier", report)
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if m.stdin {
		f, err := os.Open(c.stdin)
		if err != nil {
			return memberRun{}, err
		}
		defer f.Close()
		cmd.Stdin = f
	}
	if m.server {
		return c.runServer(ctx, cancel, cmd, &errb)
	}
	var outb bytes.Buffer
	cmd.Stdout = &outb
	exitOK, err := exited(ctx, cmd.Run())
	if err != nil {
		return memberRun{}, err
	}
	return memberRun{stdout: outb.String(), stderr: errb.String(), exitOK: exitOK}, nil
}

// bounded is a command that ctx ends: setrGuard's deadline kills it, so a member that hangs fails the command rather
// than the slot, and its output is waited for a second past the kill at most.
func bounded(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second
	return cmd
}

// exited reads a bounded command's Run or Wait: whether the process exited 0, and an error only when it did not end
// within setrGuard, or could not be started or waited on.
func exited(ctx context.Context, err error) (bool, error) {
	if err == nil {
		return true, nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return false, fmt.Errorf("did not end within %v: %w", setrGuard, err)
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return false, err
	}
	return false, nil
}

// stop ends a bounded command the driver has given up on, and waits for it. The wait's error is the kill's, which
// is expected, so only a wait that fails some other way is returned.
func stop(cancel context.CancelFunc, cmd *exec.Cmd) error {
	cancel()
	err := cmd.Wait()
	var ee *exec.ExitError
	if err == nil || errors.As(err, &ee) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return nil
	}
	return fmt.Errorf("ending it: %w", err)
}

// runServer is the p3multim witness's driver (internal/component's runC3InProcess), against a process: it reads the
// READY line for the port, issues the witness's requests (driveMultim), reads the rest of the process's stdout, and
// waits for it to end. ctx is cmd's, and cancel ends it. It starts no goroutine: every read it makes ends by ctx's
// deadline at the latest, since the deadline kills the process and so closes the pipe.
func (c *setrConfig) runServer(ctx context.Context, cancel context.CancelFunc, cmd *exec.Cmd, errb *bytes.Buffer) (memberRun, error) {
	pr, err := cmd.StdoutPipe()
	if err != nil {
		return memberRun{}, err
	}
	if serr := cmd.Start(); serr != nil {
		return memberRun{}, serr
	}
	br := bufio.NewReader(pr)
	line, rerr := br.ReadString('\n')
	p, ok := strings.CutPrefix(line, "READY ")
	if !ok {
		return memberRun{}, errors.Join(fmt.Errorf("printed %q where its READY line belongs (stderr %q)", line, errb.String()),
			rerr, stop(cancel, cmd))
	}
	bodies, derr := driveMultim(strings.TrimSuffix(p, "\n"))
	if derr != nil {
		// No /quit reached the server, so it is ended rather than waited for.
		return memberRun{}, errors.Join(fmt.Errorf("%w (stderr %q)", derr, errb.String()), stop(cancel, cmd))
	}
	// The pipe is read to its end before Wait, which closes it (os/exec's StdoutPipe). What the server printed while
	// it was driven waited in the pipe: p3multim.reading's is a few hundred bytes, far under a pipe's buffer.
	out, oerr := io.ReadAll(br)
	exitOK, werr := exited(ctx, cmd.Wait())
	if jerr := errors.Join(werr, oerr); jerr != nil {
		return memberRun{}, jerr
	}
	return memberRun{stdout: string(out), stderr: errb.String(), exitOK: exitOK, bodies: bodies}, nil
}

// driveMultim issues the witness's requests over multimHolds keep-alive connections and returns every response body
// by path: 64 /work requests, then the eight /hold requests at once, then /quit. A request that fails, or whose status
// is not 200, is an error.
//
// It starts no goroutine. Where the witness runs one per connection, this writes a request on every connection before
// it reads any response, so the server has eight in flight at once, and connection i carries /work ids i, i+8, …
// in order, as the witness's goroutine i does. The difference is a barrier between rounds, which both arms share.
func driveMultim(port string) (bodies map[string]string, err error) {
	addr := "127.0.0.1:" + port
	conns := make([]net.Conn, multimHolds)
	readers := make([]*bufio.Reader, multimHolds)
	defer func() {
		for _, cn := range conns {
			if cn != nil {
				err = errors.Join(err, cn.Close())
			}
		}
		if err != nil {
			bodies = nil
		}
	}()
	for i := range conns {
		cn, derr := net.DialTimeout("tcp", addr, setrGuard)
		if derr != nil {
			return nil, fmt.Errorf("dialling %s: %w", addr, derr)
		}
		conns[i], readers[i] = cn, bufio.NewReader(cn)
		if serr := cn.SetDeadline(time.Now().Add(setrGuard)); serr != nil {
			return nil, serr
		}
	}
	bodies = map[string]string{}
	// round issues paths[i] on connection i, every request written before any response is read.
	round := func(paths []string) error {
		reqs := make([]*http.Request, len(paths))
		for i, path := range paths {
			req, nerr := http.NewRequest(http.MethodGet, "http://"+addr+path, http.NoBody)
			if nerr != nil {
				return nerr
			}
			if werr := req.Write(conns[i]); werr != nil {
				return fmt.Errorf("GET %s: %w", path, werr)
			}
			reqs[i] = req
		}
		for i, path := range paths {
			resp, rerr := http.ReadResponse(readers[i], reqs[i])
			if rerr != nil {
				return fmt.Errorf("GET %s: %w", path, rerr)
			}
			b, berr := io.ReadAll(resp.Body)
			if jerr := errors.Join(berr, resp.Body.Close()); jerr != nil {
				return fmt.Errorf("GET %s: reading the body: %w", path, jerr)
			}
			if resp.StatusCode != http.StatusOK {
				return fmt.Errorf("GET %s: %s %q", path, resp.Status, b)
			}
			bodies[path] = string(b)
		}
		return nil
	}
	for j := range multimHolds {
		paths := make([]string, multimHolds)
		for i := range paths {
			paths[i] = "/work?id=" + strconv.Itoa(i+multimHolds*j)
		}
		if werr := round(paths); werr != nil {
			return nil, werr
		}
	}
	holds := make([]string, multimHolds)
	for i := range holds {
		holds[i] = "/hold?id=" + strconv.Itoa(i)
	}
	if herr := round(holds); herr != nil {
		return nil, herr
	}
	return bodies, round([]string{"/quit"})
}

// multimWant is the body the witness requires of each of its requests (internal/component's c3WorkChain and its
// fixed /hold and /quit bodies).
func multimWant() map[string]string {
	want := map[string]string{"/quit": "bye\n"}
	for id := range multimHolds * multimHolds {
		h := sha256.Sum256([]byte("c3/work/" + strconv.Itoa(id)))
		for range 256 {
			h = sha256.Sum256(h[:])
		}
		want["/work?id="+strconv.Itoa(id)] = hex.EncodeToString(h[:]) + "\n"
	}
	for i := range multimHolds {
		want["/hold?id="+strconv.Itoa(i)] = fmt.Sprintf("hold %d: in flight through the forced GC\n", i)
	}
	return want
}

// judge is ADR 0196 Amendment 3's item 2: each member as its witness judges it. A reach report the harness asked for
// is not the guest's output, so it is removed from stderr first.
func (c *setrConfig) judge(m member, r memberRun) error {
	stderr := withoutReport(r.stderr)
	switch {
	case m.server:
		if !r.exitOK {
			return fmt.Errorf("exited with an error (stderr %q)", stderr)
		}
		want := multimWant()
		if len(r.bodies) != len(want) {
			return fmt.Errorf("%d responses, want %d", len(r.bodies), len(want))
		}
		for path, w := range want {
			if got := r.bodies[path]; got != w {
				return fmt.Errorf("GET %s read %q, want %q", path, got, w)
			}
		}
		if r.stdout != c.multimOut {
			return fmt.Errorf("stdout after READY = %q, want p3multim.reading's %q", r.stdout, c.multimOut)
		}
	case m.trap:
		n := c.natives[m.native]
		first, _, _ := strings.Cut(stderr, "\n")
		nfirst, _, _ := strings.Cut(n.stderr, "\n")
		if r.exitOK || n.exitOK || r.stdout != n.stdout || first != nfirst || !strings.HasPrefix(nfirst, "panic: ") {
			return fmt.Errorf("exit 0 %v, stdout %q, stderr opens %q; want stock Go's stdout %q, its panic line %q, and an "+
				"exit that is not 0 (stock Go's exit 0: %v)", r.exitOK, r.stdout, first, n.stdout, nfirst, n.exitOK)
		}
	default:
		n := c.natives[m.native]
		if !r.exitOK || r.stdout != n.stdout || stderr != "" || !n.exitOK || n.stderr != "" {
			return fmt.Errorf("exit 0 %v, stdout %q, stderr %q; want stock Go's stdout %q, no stderr and exit 0", r.exitOK,
				r.stdout, stderr, n.stdout)
		}
	}
	return nil
}

// withoutReport removes the reach report's line from stderr.
func withoutReport(stderr string) string {
	var b strings.Builder
	for line := range strings.Lines(stderr) {
		if !strings.HasPrefix(line, tierReportPrefix) {
			b.WriteString(line)
		}
	}
	return b.String()
}

// setrReach is tierReach for a component. The interpreter arm must print no report. The tier arm must report at
// least one module compiled, and no decline but the shim's and the fixup's.
func setrReach(a arm, stderr string) error {
	i := strings.LastIndex(stderr, tierReportPrefix)
	if a.kind != "tier" {
		if i >= 0 {
			return errors.New("the interpreter arm printed a compiler tier report, so it was built with -tags burroughs_compiler")
		}
		return nil
	}
	if i < 0 {
		return errors.New("the tier arm printed no compiler tier report, so it was not built with -tags burroughs_compiler")
	}
	line, _, _ := strings.Cut(stderr[i+len(tierReportPrefix):], "\n")
	var compiled, declined int
	if _, err := fmt.Sscanf(line, "%d compiled, %d declined", &compiled, &declined); err != nil {
		return fmt.Errorf("the tier arm's report %q does not parse: %w", line, err)
	}
	if compiled == 0 {
		return fmt.Errorf("the tier compiled nothing: %s", line)
	}
	if declined == 0 {
		return nil
	}
	_, reasons, ok := strings.Cut(line, " (")
	if !ok || !strings.HasSuffix(reasons, ")") {
		return fmt.Errorf("the tier arm's report %q names no reason for its declines", line)
	}
	n := 0
	for r := range strings.SplitSeq(strings.TrimSuffix(reasons, ")"), ", ") {
		name, count, _ := strings.Cut(r, "=")
		k, err := strconv.Atoi(count)
		if err != nil || !setrShimReasons[name] {
			return fmt.Errorf("the tier declined a module by %q, which is neither the shim's nor the fixup's: %s", r, line)
		}
		n += k
	}
	if n != declined {
		return fmt.Errorf("the tier arm's report %q counts %d declines and names %d", line, declined, n)
	}
	return nil
}

// readingStdout is p3multim.reading's "stdout after READY" line, unquoted.
func readingStdout(reading []byte) (string, error) {
	for line := range strings.Lines(string(reading)) {
		if q, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "stdout after READY: "); ok {
			return strconv.Unquote(q)
		}
	}
	return "", errors.New("setr: p3multim.reading has no stdout line")
}

// runNative builds m's .go.txt with stock Go, natively, as main.go of a module named after it, and runs it once on
// m's stdin, as internal/component's runNativeGoTxtOn does.
func (c *setrConfig) runNative(m member) (nativeRun, error) {
	dir := filepath.Join(c.out, "native", m.native)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nativeRun{}, err
	}
	src, err := os.ReadFile(filepath.Join(c.forkp3, m.native+".go.txt"))
	if err != nil {
		return nativeRun{}, err
	}
	if werr := os.WriteFile(filepath.Join(dir, "main.go"), src, 0o644); werr != nil {
		return nativeRun{}, werr
	}
	if werr := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module "+m.native+"\n\ngo 1.26\n"), 0o644); werr != nil {
		return nativeRun{}, werr
	}
	bin := filepath.Join(dir, "native")
	build := exec.Command(c.gobin, "build", "-o", bin, ".")
	build.Dir = dir
	build.Env = append(os.Environ(), "GOOS=", "GOARCH=", "GOFLAGS=")
	if b, berr := build.CombinedOutput(); berr != nil {
		return nativeRun{}, fmt.Errorf("build: %w\n%s", berr, b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), setrGuard)
	defer cancel()
	cmd := bounded(ctx, bin)
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	if m.stdin {
		f, ferr := os.Open(c.stdin)
		if ferr != nil {
			return nativeRun{}, ferr
		}
		defer f.Close()
		cmd.Stdin = f
	}
	exitOK, err := exited(ctx, cmd.Run())
	if err != nil {
		return nativeRun{}, err
	}
	return nativeRun{stdout: o.String(), stderr: e.String(), exitOK: exitOK}, nil
}
