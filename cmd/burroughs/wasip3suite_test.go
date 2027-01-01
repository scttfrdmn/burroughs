package main

// The wasi-testsuite wasip3 lane, ADR 0169: upstream's WASI 0.3 tests, run against the
// `burroughs` CLI exactly as upstream's runner runs them against a runtime, and judged by
// upstream's own expectations.
//
// The runner here is a transcription of upstream's per-test runner class in
// `test-runner/wasi_test_runner/test_suite_runner.py` at the pin, one Go method per Python
// one, each named by symbol. The runtime adapter is `burroughsArgv`, the transcription of
// `adapters/wasmtime.py`'s `compute_argv`. The process under test is this test binary,
// re-executed as the CLI (TestMain), so -race and coverage reach it and nothing is built outside
// `go test`.
//
// What the lane judges is upstream's verdict: a test passes when every operation's expectation
// holds. Which tests are expected to fail, and why, is testdata/wasip3-expectations.tsv: a
// refusal the CLI names, a filed defect, or a failure upstream's own expectations record for
// wasmtime. An unmapped failure fails the lane, and so does a mapped test that passes
// (upstream's `Outcome.evaluate`): a map that cannot go stale is a list.

import (
	"bufio"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/gen"
	"github.com/scttfrdmn/burroughs/internal/testenv"
)

// cliSelfExecEnv makes this test binary run as the `burroughs` CLI rather than as tests. Set only
// on the subprocesses the lane starts.
const cliSelfExecEnv = "BURROUGHS_TEST_RUN_AS_CLI"

func TestMain(m *testing.M) {
	if os.Getenv(cliSelfExecEnv) == "1" {
		os.Exit(dispatch(os.Stdout, os.Stderr, os.Args[1:]))
	}
	os.Exit(m.Run())
}

// The bounds, and each is a deviation from upstream's harness that the lane states rather than
// hides. Upstream waits 5 s for a process (`_get_timeout_seconds`' default) and 5 s for a
// response (`do_request`'s `timeout=5`), budgets sized for wasmtime's compiler. This engine is an
// interpreter, and CI runs this package under -race, so the bounds are generous. A run that
// reaches one fails naming the operation that was waiting, with the process's output: a place,
// not a timing.
const (
	wasip3WaitBound    = 4 * time.Minute
	wasip3RequestBound = 2 * time.Minute
	wasip3CleanupBound = 5 * time.Second // do_cleanup's own `timeout=5`
)

// killSignals are the names `Kill.from_config` accepts that this platform can name.
var killSignals = map[string]syscall.Signal{
	"SIGTERM": syscall.SIGTERM,
	"SIGINT":  syscall.SIGINT,
	"SIGKILL": syscall.SIGKILL,
	"SIGHUP":  syscall.SIGHUP,
	"SIGQUIT": syscall.SIGQUIT,
}

// burroughsArgv is the runtime adapter: `adapters/wasmtime.py`'s `compute_argv` and
// `_add_wasi_version_options` for wasm32-wasip3, mapped flag for flag onto the CLI (ADR 0169's
// table). root is the per-test copy of the spec's root, or "".
func burroughsArgv(spec wSpec, run wOp, env []kv, root, wasm string) []string {
	has := func(p string) bool {
		for _, q := range spec.proposals {
			if q == p {
				return true
			}
		}
		return false
	}
	var argv []string
	if spec.world == worldService {
		// `serve -Scli --addr=127.0.0.1:0`. burroughs serve always grants wasi:http/client, which
		// is what `-Sp3,http` adds under wasmtime serve, so the http proposal adds no flag here.
		argv = []string{"serve", "--addr", "127.0.0.1:0"}
	} else {
		argv = []string{"run"}
		if has("http") {
			argv = append(argv, "--allow-http") // -Sp3,http
		}
	}
	if has("sockets") {
		argv = append(argv, "--inherit-network") // -Sp3,inherit-network
	}
	for _, e := range env {
		argv = append(argv, "--env", e.k+"="+e.v)
	}
	if root != "" {
		// `--dir ROOT::/` is read-write under wasmtime; --dir is read-only here (ADR 0083), and
		// --scratch is the read-write grant (ADR 0091, ADR 0133).
		argv = append(argv, "--scratch", root+":/")
	}
	argv = append(argv, wasm)
	if len(run.args) > 0 {
		argv = append(argv, "--")
		argv = append(argv, run.args...)
	}
	return argv
}

// caseRunner is upstream's per-test runner class, the one whose methods `do_run` … `do_cleanup` follow.
type caseRunner struct {
	spec  wSpec
	wasm  string
	tmp   string
	argv  []string
	fails []string

	proc     *exec.Cmd
	stdin    io.WriteCloser
	pipes    map[string]*bufio.Reader // "stdout", "stderr"
	sockets  map[string]net.Conn
	servers  []*endpointServer
	addrs    []kv // HTTP_SERVER_<NAME> -> host:port, in spec order
	started  bool
	httpAddr string
	// held is each closed address's listener, still bound until releaseClosed (#1921).
	held []net.Listener

	windowsTerminatedByRunner bool
}

func (r *caseRunner) fail(format string, a ...any) {
	r.fails = append(r.fails, fmt.Sprintf(format, a...))
}

// run is the runner base class's `run` (`test_case.py`): the operations in order, stopping at the first failure, then
// cleanup.
func (r *caseRunner) run() []string {
	for _, op := range r.spec.ops {
		if len(r.fails) > 0 {
			break
		}
		switch op.kind {
		case "run":
			r.doRun(op)
		case "write":
			r.doWrite(op)
		case "read":
			r.doRead(op)
		case "wait":
			r.doWait(op)
		case "connect":
			r.doConnect(op)
		case "send":
			r.doSend(op)
		case "recv":
			r.doRecv(op)
		case "request":
			r.doRequest(op)
		case "kill":
			r.doKill(op)
		}
	}
	r.doCleanup()
	return r.fails
}

// startServers is `_start_servers`.
func (r *caseRunner) startServers() {
	if r.started {
		return
	}
	r.started = true
	for _, sv := range r.spec.servers {
		env := "HTTP_SERVER_" + strings.ToUpper(sv.name)
		if sv.closed {
			ln, err := reserveClosedAddr()
			if err != nil {
				r.fail("reserving a closed address for %s: %v", sv.name, err)
				return
			}
			r.held = append(r.held, ln)
			r.addrs = append(r.addrs, kv{env, ln.Addr().String()})
			continue
		}
		s, err := startEndpointServer(sv)
		if err != nil {
			r.fail("starting server %s: %v", sv.name, err)
			return
		}
		r.servers = append(r.servers, s)
		r.addrs = append(r.addrs, kv{env, s.addr()})
	}
	if r.spec.world != worldService {
		// A command's guest runs at spawn, so its closed addresses close before it.
		r.releaseClosed()
	}
}

// releaseClosed closes every closed address's listener, so a connection to one is refused. A service case calls it
// once its `burroughs serve` child has announced its own address (httpServer): serve binds `127.0.0.1:0`, and while
// the closed address is still bound the kernel cannot hand it to serve. The guest reaches a closed address only from a
// handler, which runs on the driver's first request, after the announcement. Before #1921 the address was released at
// once, and `http-client-send-errors`'s own serve child drew it, so its guest's request to the dead address reached its
// own server and the driver timed out.
func (r *caseRunner) releaseClosed() {
	for _, ln := range r.held {
		if err := ln.Close(); err != nil {
			r.fail("closing the closed address %s: %v", ln.Addr(), err)
		}
	}
	r.held = nil
}

// doRun is `do_run`. The root is copied into the test's own directory, so the fetched corpus is
// never written and no two tests share a root (ADR 0169); upstream writes it in place and removes
// `*.cleanup` afterwards.
func (r *caseRunner) doRun(op wOp) {
	root := ""
	if op.root != "" {
		root = filepath.Join(r.tmp, filepath.Base(op.root))
		if err := copyTree(op.root, root); err != nil {
			r.fail("copying root %s: %v", op.root, err)
			return
		}
	}
	r.startServers()
	if len(r.fails) > 0 {
		return
	}
	env := append([]kv(nil), op.env...)
	for _, a := range r.addrs { // wasi_env.update(self._server_addrs)
		env = setKV(env, a.k, a.v)
	}
	self, err := os.Executable()
	if err != nil {
		r.fail("Failed to start process: %v", err)
		return
	}
	r.argv = burroughsArgv(r.spec, op, env, root, r.wasm)
	cmd := exec.Command(self, r.argv...)
	cmd.Env = append(os.Environ(), cliSelfExecEnv+"=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		r.fail("Failed to start process: %v", err)
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		r.fail("Failed to start process: %v", err)
		return
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		r.fail("Failed to start process: %v", err)
		return
	}
	if err := cmd.Start(); err != nil {
		r.fail("Failed to start process: %v", err)
		return
	}
	r.proc, r.stdin = cmd, stdin
	r.pipes = map[string]*bufio.Reader{"stdout": bufio.NewReader(stdout), "stderr": bufio.NewReader(stderr)}
}

// doRead is `do_read`: read as many characters as the payload has, and compare.
func (r *caseRunner) doRead(op wOp) {
	p, ok := r.pipes[op.id]
	if !ok {
		r.fail("read: no such stream: %s", op.id)
		return
	}
	got := make([]byte, len(op.payload))
	n, _ := io.ReadFull(p, got)
	if string(got[:n]) != op.payload {
		r.fail("read %s failed: expected %q, got %q", op.id, op.payload, got[:n])
	}
}

// doWrite is `do_write`.
func (r *caseRunner) doWrite(op wOp) {
	if op.id != "stdin" || r.stdin == nil {
		r.fail("write: no such stream: %s", op.id)
		return
	}
	if _, err := io.WriteString(r.stdin, op.payload); err != nil {
		r.fail("write %s: %v", op.id, err)
	}
}

// wait is `_wait`, which is Popen.communicate: close stdin, read the rest of stdout and stderr,
// and reap, within the bound.
func (r *caseRunner) wait(bound time.Duration) (code int, out, errOut string, timedOut bool) {
	if r.stdin != nil {
		_ = r.stdin.Close()
	}
	var wg sync.WaitGroup
	var ob, eb []byte
	wg.Add(2)
	go func() { defer wg.Done(); ob, _ = io.ReadAll(r.pipes["stdout"]) }()
	go func() { defer wg.Done(); eb, _ = io.ReadAll(r.pipes["stderr"]) }()
	done := make(chan error, 1)
	go func() { wg.Wait(); done <- r.proc.Wait() }()
	select {
	case <-done:
	case <-time.After(bound):
		return 0, "", "", true
	}
	code = r.proc.ProcessState.ExitCode()
	if ws, ok := r.proc.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		code = -int(ws.Signal()) // Popen.returncode: -N for a process killed by signal N
	}
	r.proc = nil
	return code, string(ob), string(eb), false
}

// doWait is `do_wait`.
func (r *caseRunner) doWait(op wOp) {
	if r.proc == nil {
		r.fail("wait: no process running")
		return
	}
	code, out, errOut, timedOut := r.wait(wasip3WaitBound)
	if timedOut {
		r.fail("wait failed: timeout expired (the lane's bound, %v)", wasip3WaitBound)
		return
	}
	if runtime.GOOS == "windows" && r.windowsTerminatedByRunner && op.exitCode == 0 && code == 1 {
		return
	}
	// NEUTER: skip this comparison, and the 7 mapped tests judged by exit code (cli-env, the four
	// sockets defects, filesystem-flags-and-type, http-request) pass, so their rows go stale and the
	// lane is red, naming each: the verdict channel reads the exit code.
	if code != op.exitCode {
		r.fail("wait failed: expected %d, got %d%s", op.exitCode, code, withOutput(out, errOut))
	}
}

// withOutput is `_append_stdout_and_stderr`.
func withOutput(out, errOut string) string {
	var b strings.Builder
	if out != "" {
		b.WriteString("\n\n==STDOUT==\n" + out)
	}
	if errOut != "" {
		b.WriteString("\n\n==STDERR==\n" + errOut)
	}
	return b.String()
}

// doConnect is `do_connect`: the guest prints `host:port` on its first line of stdout.
func (r *caseRunner) doConnect(op wOp) {
	if op.proto != "tcp" {
		r.fail("connect: %s not supported", op.proto)
		return
	}
	line, _ := r.pipes["stdout"].ReadString('\n')
	line = strings.TrimSpace(line)
	host, port, ok := strings.Cut(line, ":")
	if _, err := strconv.Atoi(port); !ok || strings.Contains(port, ":") || err != nil || port == "" {
		r.fail("connect: Expected address information to be available as <host>: <port>, found %s", line)
		return
	}
	c, err := net.DialTimeout("tcp", net.JoinHostPort(host, port), wasip3RequestBound)
	if err != nil {
		r.fail("connect: Could not connect to %s:%s: %v", host, port, err)
		return
	}
	if r.sockets == nil {
		r.sockets = map[string]net.Conn{}
	}
	r.sockets[op.id] = c
}

// doSend is `do_send`.
func (r *caseRunner) doSend(op wOp) {
	c, ok := r.sockets[op.id]
	if !ok {
		r.fail("send: no such socket: %s", op.id)
		return
	}
	if _, err := io.WriteString(c, op.payload); err != nil {
		r.fail("send: Failed to send data: %v", err)
	}
}

// doRecv is `do_recv`: one recv of up to the payload's length, as `sock.recv(len)` is.
func (r *caseRunner) doRecv(op wOp) {
	c, ok := r.sockets[op.id]
	if !ok {
		r.fail("recv: no such socket: %s", op.id)
		return
	}
	_ = c.SetReadDeadline(time.Now().Add(wasip3RequestBound))
	buf := make([]byte, len(op.payload))
	n, err := c.Read(buf)
	if err != nil && n == 0 && len(op.payload) > 0 {
		r.fail("recv: Failed to receive data: %v", err)
		return
	}
	if string(buf[:n]) != op.payload {
		r.fail("recv: Expected %s, got %s", op.payload, buf[:n])
	}
}

// httpServer is `get_http_server`: the first line of stderr, from `http://` to whitespace.
func (r *caseRunner) httpServer() (string, bool) {
	if r.httpAddr != "" {
		return r.httpAddr, true
	}
	line, _ := r.pipes["stderr"].ReadString('\n')
	// serve has bound its own port by the announcement, or has failed to, so the closed addresses close now.
	r.releaseClosed()
	line = strings.TrimSpace(line)
	i := strings.Index(line, "http://")
	if i < 0 {
		r.fail("Expected 'http://' in first line, got %s", line)
		return "", false
	}
	r.httpAddr = strings.Fields(line[i:])[0]
	return r.httpAddr, true
}

// doRequest is `do_request`.
func (r *caseRunner) doRequest(op wOp) {
	base, ok := r.httpServer()
	if !ok {
		return
	}
	url := strings.TrimRight(base, "/") + "/" + strings.TrimPrefix(op.path, "/") // join_http_url
	var body io.Reader
	if op.body != "" {
		body = strings.NewReader(op.body)
	}
	req, err := http.NewRequest(op.method, url, body)
	if err != nil {
		r.fail("request: Failed to make request: %v", err)
		return
	}
	for _, h := range op.headers {
		req.Header.Set(h.k, h.v)
	}
	resp, err := (&http.Client{Timeout: wasip3RequestBound}).Do(req)
	if err != nil {
		r.fail("request %s %s: Failed to make request: %v", op.method, op.path, err)
		return
	}
	got, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		r.fail("request %s %s: reading the response: %v", op.method, op.path, err)
		return
	}
	if resp.StatusCode != op.resp.status {
		r.fail("request %s %s: Expected status %d, got %d", op.method, op.path, op.resp.status, resp.StatusCode)
		return
	}
	for _, h := range op.resp.headers {
		vs, ok := resp.Header[http.CanonicalHeaderKey(h.k)]
		if !ok {
			r.fail("request %s %s: Response missing header %s", op.method, op.path, h.k)
			return
		}
		// requests' CaseInsensitiveDict joins a repeated header with ", ".
		if actual := strings.Join(vs, ", "); actual != h.v {
			r.fail("request %s %s: Expected response header %s=%s, got %s", op.method, op.path, h.k, h.v, actual)
			return
		}
	}
	if string(got) != op.resp.body {
		r.fail("request %s %s: Expected response body '%s', got '%s'", op.method, op.path, op.resp.body, got)
	}
}

// doKill is `do_kill`.
func (r *caseRunner) doKill(op wOp) {
	if r.proc == nil {
		r.fail("kill: no process running")
		return
	}
	var err error
	if runtime.GOOS == "windows" {
		r.windowsTerminatedByRunner = true
		err = r.proc.Process.Kill() // Popen.terminate
	} else {
		err = r.proc.Process.Signal(killSignals[op.signal])
	}
	if err != nil {
		r.fail("kill: Failed to send %s: %v", op.signal, err)
	}
}

// doCleanup is `do_cleanup`: a process no operation waited on is killed and reported. Upstream reports it whether
// or not it had already exited, so the message says it was not waited on, not that it was running: a serve that
// refused its argv exits at once and is still reported here.
func (r *caseRunner) doCleanup() {
	if r.proc != nil {
		_ = r.proc.Process.Kill()
		_, out, errOut, timedOut := r.wait(wasip3CleanupBound)
		if timedOut {
			r.fail("Timeout expired after killing proc")
		} else {
			r.fail("no operation waited on the process, so cleanup killed it%s", withOutput(out, errOut))
		}
	}
	r.releaseClosed()
	for _, s := range r.servers {
		s.close()
	}
	for _, c := range r.sockets {
		_ = c.Close()
	}
}

// copyTree copies a spec's root, files and directories, keeping modes.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(to, info.Mode().Perm()|0o700)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s: not a regular file or directory (%v)", p, info.Mode().Type())
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(to, b, info.Mode().Perm())
	})
}

// expectation is one row of testdata/wasip3-expectations.tsv. goos, when set, is the operating systems the row maps
// a failure on. Elsewhere the test is expected to pass, so a failure there is unmapped. This is how the map names a
// difference between platforms (ADR 0169).
type expectation struct {
	reason string
	line   int
	goos   []string
}

// applies reports whether the row maps a failure on this operating system.
func (e expectation) applies() bool {
	return len(e.goos) == 0 || slices.Contains(e.goos, runtime.GOOS)
}

// reReason is the three reasons a row may give, and no other (ADR 0169, decision 3).
var reReason = regexp.MustCompile(`^(refused:\S.*|#[0-9]+|upstream:https://\S+)$`)

// reGOOS is a row's optional fourth field: the operating systems it is scoped to, each one this lane runs on.
var reGOOS = regexp.MustCompile(`^os:((darwin|linux|windows)(,(darwin|linux|windows))*)$`)

const expectationsFile = "testdata/wasip3-expectations.tsv"

// closedAddrLane orders the lane's parallel cases around a closed address (#1798).
var closedAddrLane sync.RWMutex

// closedAddrSerial takes the lane's lock for one case and returns its release. It is exclusive for a case that names a
// closed address, and shared for every other case.
//
// `reserveClosedAddr` is upstream's `_reserve_closed_addr`: a port bound and released, so a connection to it is
// refused. Upstream's runner runs one case at a time. This lane runs its cases in parallel, and another case's endpoint
// server or `burroughs serve` child bound the released port once: `http-client-send-errors`'s dead address was
// `http-client-path-none`'s live one, and its guest reached a server where it expected a refusal. Run alone, such a case
// meets no listener of this lane's. Its own `burroughs serve` child is kept off the address by `releaseClosed`, which
// this said nothing of until #1921. A process outside the lane, such as another package's test binary, can still bind
// the port. That window is the one upstream's own runner has, and this lock does not close it.
//
// NEUTER: none. Without the lock the race needs a parallel case to draw the same ephemeral port, which a run cannot
// force.
func closedAddrSerial(spec wSpec) (unlock func()) {
	for _, sv := range spec.servers {
		if sv.closed {
			closedAddrLane.Lock()
			return closedAddrLane.Unlock
		}
	}
	closedAddrLane.RLock()
	return closedAddrLane.RUnlock
}

func readExpectations(t *testing.T) map[string]expectation {
	t.Helper()
	b, err := os.ReadFile(expectationsFile)
	if err != nil {
		t.Fatalf("reading %s: %v", expectationsFile, err)
	}
	out := map[string]expectation{}
	for i, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if (len(f) != 3 && len(f) != 4) || f[1] != "fail" || !reReason.MatchString(f[2]) ||
			(len(f) == 4 && !reGOOS.MatchString(f[3])) {
			t.Fatalf("%s:%d: want <test>\\tfail\\t<refused:NAME | #ISSUE | upstream:URL>[\\tos:GOOS[,GOOS]], got %q",
				expectationsFile, i+1, line)
		}
		if _, dup := out[f[0]]; dup {
			t.Fatalf("%s:%d: %s is listed twice", expectationsFile, i+1, f[0])
		}
		e := expectation{reason: f[2], line: i + 1}
		if len(f) == 4 {
			e.goos = strings.Split(reGOOS.FindStringSubmatch(f[3])[1], ",")
		}
		out[f[0]] = e
	}
	return out
}

// reFiles reads the pin's `files=`, in the shape fetch-spec-tests.sh spells it.
var reFiles = regexp.MustCompile(`(?m)^files="([0-9]+)"`)

func TestWASIP3SuiteMatchesUpstreamExpectations(t *testing.T) {
	root := filepath.Join("..", "..")
	script := filepath.Join(root, testenv.WASITestsuitePinScript)
	rev, err := gen.PinnedRev(script)
	if err != nil {
		t.Fatalf("reading the wasi-testsuite pin: %v", err)
	}
	src, err := os.ReadFile(script)
	if err != nil {
		t.Fatalf("reading %s: %v", script, err)
	}
	m := reFiles.FindSubmatch(src)
	if m == nil {
		t.Fatalf("%s declares no files=, so the population cannot be reconciled", script)
	}
	files, _ := strconv.Atoi(string(m[1]))
	dir := filepath.Join(root, testenv.WASITestsuiteDir)
	wasms := testenv.RequireWASITestsuite(t, dir, files)

	// The pin against the checkout it claims to describe, for suitePin's reason (internal/spec).
	checkout := filepath.Join(root, "testdata", "wasi-testsuite")
	if out, err := exec.Command("git", "-C", checkout, "rev-parse", "HEAD").Output(); err != nil {
		t.Logf("note: cannot resolve %s to a revision (%v), so the pin %s is unverified", checkout, err, rev)
	} else if got := strings.TrimSpace(string(out)); got != rev {
		t.Fatalf("the pin is %s but %s is checked out at %s; run `make wasi-tests`", rev, checkout, got)
	}

	expect := readExpectations(t)
	names := map[string]bool{}
	for _, w := range wasms {
		names[strings.TrimSuffix(filepath.Base(w), ".wasm")] = true
	}
	for n, e := range expect {
		if !names[n] {
			t.Errorf("%s:%d: %s is not a test at the pin; a row for a test that does not exist is a stale map",
				expectationsFile, e.line, n)
		}
	}

	type tally struct{ pass, mapped, unmapped, stale int }
	var mu sync.Mutex
	board := map[string]*tally{}
	t.Logf("wasi-testsuite wasm32-wasip3 at %s: %d tests", rev, len(wasms))
	t.Run("tests", func(t *testing.T) {
		for _, w := range wasms {
			name := strings.TrimSuffix(filepath.Base(w), ".wasm")
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				area, _, _ := strings.Cut(name, "-")
				spec, err := readWSpec(w)
				var fails []string
				if err != nil {
					fails = []string{"the spec is unreadable to this runner: " + err.Error()}
				} else {
					unlock := closedAddrSerial(spec)
					r := &caseRunner{spec: spec, wasm: w, tmp: t.TempDir()}
					fails = r.run()
					unlock()
					t.Logf("argv: burroughs %s", strings.Join(r.argv, " "))
				}
				// NEUTER, run: the applies() test dropped, so filesystem-rename's Windows-scoped row maps it on every
				// OS, and on darwin it fails the lane as a stale map (it passes there).
				e, mapped := expect[name]
				mapped = mapped && e.applies()
				mu.Lock()
				if board[area] == nil {
					board[area] = &tally{}
				}
				tl := board[area]
				// NEUTERS, both run: a row added for `random`, which passes, fails the lane as a stale map;
				// `http-request`'s row removed fails it as an unmapped failure.
				switch {
				case len(fails) == 0 && !mapped:
					tl.pass++
				case len(fails) == 0 && mapped:
					tl.stale++
					t.Errorf("%s passes, but %s:%d maps it to fail (%s): remove the row",
						name, expectationsFile, e.line, e.reason)
				case mapped:
					tl.mapped++
					t.Logf("mapped (%s): %s", e.reason, strings.Join(fails, "; "))
				default:
					tl.unmapped++
					t.Errorf("%s fails, and no row of %s maps it:\n%s", name, expectationsFile, strings.Join(fails, "\n"))
				}
				mu.Unlock()
			})
		}
	})
	areas := make([]string, 0, len(board))
	for a := range board {
		areas = append(areas, a)
	}
	sort.Strings(areas)
	var sum tally
	for _, a := range areas {
		tl := board[a]
		t.Logf("  %-12s pass %2d  mapped-fail %2d  unmapped-fail %2d  stale-map %2d", a, tl.pass, tl.mapped, tl.unmapped, tl.stale)
		sum.pass += tl.pass
		sum.mapped += tl.mapped
		sum.unmapped += tl.unmapped
		sum.stale += tl.stale
	}
	t.Logf("  %-12s pass %2d  mapped-fail %2d  unmapped-fail %2d  stale-map %2d", "total", sum.pass, sum.mapped, sum.unmapped, sum.stale)
	if total := sum.pass + sum.mapped + sum.unmapped + sum.stale; total != len(wasms) && !t.Failed() {
		t.Errorf("the board totals %d but the population is %d", total, len(wasms))
	}
}
