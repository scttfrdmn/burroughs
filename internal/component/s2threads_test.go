// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// TestThreadedProfileReachesSection2 is the witness for contract §2's threaded requirements, T-1, T-2, T-3, T-4,
// T-5.4 and T-6, on the threaded `wasip3` profile (W2 of the v0.24.0 plan, #1813; ADR 0191). T-5.3 is
// TestThreadedProfileReachesT53's, since it needs a guest whose spawned M traps, which p3multim is not.
//
// It runs p3multim.wasm, the fork's burroughsspawnp3 build, with `gate:cm-shared-memory` opted in, through
// runC3InProcess. That is InstantiateWithHost and CallRun, the two calls `Component.Run` makes, so the test can hold
// the core instance. The output's oracle is stock Go's: runC3InProcess requires the stdout after READY to equal
// p3multim.reading, which arm N took from stock Go natively, and every /work answer to equal the chain recomputed here.
// cmd/burroughs' TestC3BurroughsRunMatchesTheHostReading runs the same build through `burroughs run`. The gate-off
// refusal is TestM1GrowsInPlaceOnBothWasip3Profiles' arm.
//
// **Each clause's place-read is an engine count, read once after the work:**
//   - **T-1:** `PeakExecutingAgents` at least 4, the exact high-water mark of agents inside guest code at once, and
//     the guest's own "rendezvous 4 of 4". Each agent is a goroutine locked to its OS thread (spawnAgent's
//     `runtime.LockOSThread`), so four executing at once are four OS threads, through the `burroughs:threads/spawn`
//     door.
//   - **T-6, with T-4:** the same four agents run Go code that keeps SP, g and the rest of its register bank in wasm
//     globals, and the output is stock Go's. That holds only if each agent has its own copies (ADR 0089). T-4's g is
//     one of them. The count is T-1's. What makes it T-6's is the neuter below.
//   - **T-2:** `MemoryWaits.WokenOnTheHostAgent` at least 1. The instance's host agent, the first thread, which runs
//     `run`, blocked in `memory.atomic.wait` and a notify woke it. There is no main-thread carve-out to keep it awake.
//   - **T-3:** `MemoryWaits.Woken` at least 1: a wait and the notify that ended it, the futex pair. Latency is the
//     clause's subject and is not asserted. That is this witness's stated limit.
//   - **T-5.4:** `EndedByShutdown` at least 1, read after the instance closed. `run` returned while spawned agents
//     were parked in a wait, and `Close` ended them and waited for them.
//
// The unneutered reading (2026-12-21, darwin/arm64): PeakExecutingAgents 5, 175 waits woken of which 46 on the host
// agent, and 3 threads ended by shutdown. Each count varies by run, and the test asserts only the bounds above.
//
// NEUTER, run (2026-12-21, darwin/arm64), T-6 and T-4: `threadGlobals` (global.go) copies no defined global, so
// every agent shares the host's register bank. The run ends before READY with stderr empty.
// NEUTER, run, T-2: `memory.wait` answers *not-equal* at once to the host agent, a main-thread carve-out. **The output
// is still stock Go's**, since Go's lock loop treats the answer as a spurious wake and spins. The test fails on T-2
// alone: "the host agent was never woken from a memory.atomic.wait (167 woken in all)". Re-run on 2026-12-28 after
// #1908's attempts, darwin/arm64: each of the three runs reads 127 to 133 woken, none on the host agent, and the test
// fails on T-2 alone: "the host agent was never woken from a memory.atomic.wait in 3 runs".
// NEUTER, run, T-3: `memory.notify` wakes no waiter. The run parks at READY, PeakLiveAgents 3, ExecutingAgents 0,
// three goroutines in memory.atomic.wait32.
// NEUTER, run, T-1: spawnAgent's run-slot arm set for a free instance too (ADR 0130's rollback), so agents take turns.
// The run parks at READY, PeakLiveAgents 3, two spawned agents waiting in acquireRun at their entry.
// NEUTER, run, T-5.4: `memory.wait`'s context arm on a channel that never fires, so no shutdown can end a parked
// waiter. The test fails at "run did not return within 2m0s after /quit", with every request answered, PeakLiveAgents
// 5 and four goroutines in memory.atomic.wait32. Unneutered, run returns with four spawned threads live and none yet
// ended, and the count above comes from the test's own Close, which runC3InProcess bounds by c3Guard. Why run does not
// return under this neuter is not read here. internal/interp's TestCloseTrapsAWaiterOutOfItsWait is the mechanism's
// own witness.
//
// **T-2 is read across up to s2T2Attempts runs (#1908).** Nothing in p3multim makes the host agent wait. Go parks an
// M in a futex wait only when it finds nothing to run, and on a loaded CI runner the host agent once stayed busy for a
// whole run: main's CI at a0e0e074 read 125 waits woken, none on the host agent. The clause says the host agent can
// block and be woken. One run where that happens witnesses it, and a run where it does not says nothing against it.
// So the test runs the guest again, up to the bound, until a run shows it. Every run's output is checked against
// stock Go's, and T-1, T-3 and T-5.4 are asserted on every run. The T-2 neuter above answers every one of the host
// agent's waits at once, so it fails all the attempts.
func TestThreadedProfileReachesSection2(t *testing.T) {
	t.Setenv(cmSharedMemoryGateEnv, "1")
	t.Setenv(asyncGateEnv, "1")
	var woken uint64
	for attempt := 1; attempt <= s2T2Attempts && woken == 0; attempt++ {
		r := runC3InProcess(t, "p3multim")
		executing := r.core.PeakExecutingAgents()
		waits, ok := r.core.MemoryWaits(0)
		if !ok {
			t.Fatal("the core instance has no memory 0")
		}
		ended := r.core.EndedByShutdown()
		t.Logf("run %d: PeakExecutingAgents %d; memory 0 waits %+v; ended by shutdown %d", attempt, executing, waits, ended)
		if executing < 4 {
			t.Errorf("T-1: PeakExecutingAgents = %d, want at least 4: four agents never executed guest code at once",
				executing)
		}
		if !regexp.MustCompile(`(?m)^rendezvous 4 of 4$`).MatchString(r.stderr) {
			t.Errorf("T-1: the guest's stderr does not place its rendezvous at 4 of 4: %q", r.stderr)
		}
		if waits.Woken == 0 {
			t.Error("T-3: no memory.atomic.wait was ended by a notify")
		}
		if ended == 0 {
			t.Error("T-5.4: Close ended no spawned thread: none was left for shutdown to end")
		}
		woken = waits.WokenOnTheHostAgent
	}
	if woken == 0 {
		t.Errorf("T-2: the host agent was never woken from a memory.atomic.wait in %d runs", s2T2Attempts)
	}
}

// s2T2Attempts bounds the runs TestThreadedProfileReachesSection2 takes to see the host agent woken (#1908).
const s2T2Attempts = 3

// t53PanicLine is the first line p3trap's panic prints, on both arms.
const t53PanicLine = "panic: p3trap: a spawned M panics"

// t53PanicM is the panicking goroutine's header, which names the M it ran on.
var t53PanicM = regexp.MustCompile(`(?m)^goroutine \d+ gp=0x[0-9a-f]+ m=(\d+) `)

// TestThreadedProfileReachesT53 is the witness for contract §2 T-5.3 on the threaded `wasip3` profile (W2 of the
// v0.24.0 plan, #1813; ADR 0191). T-5.3 asks that a trap ending a thread be retained and reported to the host without a
// join, through the next host entry and through a retrieval that needs no host entry at all. Its reason is the case
// this guest builds: the only other thread is parked in `memory.atomic.wait`, so nothing else would ever enter.
//
// p3trap.wasm is the fork's burroughsspawnp3 build of p3trap.go.txt. Its main locks itself to the first M and parks in
// an empty select, so the goroutine it starts runs on another M, a spawned agent. That goroutine panics under
// GOTRACEBACK=crash. On wasm the runtime's crash is abort, an unreachable, so the spawned agent traps. It runs with
// `gate:cm-shared-memory` opted in, through InstantiateWithHost and CallRun, the two calls `Component.Run` makes.
//
// **The oracle is stock Go's, built here.** Arm N builds p3trap.go.txt natively with the host toolchain and runs it, as
// TestGoRuntimeTortureExpectationsAreStockGos does for torture406. The Burroughs arm's stdout must equal arm N's, and
// both stderrs must open with the same panic line. Arm N must die abnormally, by SIGABRT on unix, which is the same
// crash the trap is.
//
// **The place-read, both of T-5.3's channels and where the trap was:**
//   - **the host entry:** CallRun, the entry in flight, returns with a trap naming `unreachable`;
//   - **the retrieval:** `interp.Instance.Fault` on the guest's core instance matches `interp.ErrThreadFault`, which
//     only a spawned thread's trap records (`world.retire`), and names `unreachable`;
//   - **the place:** the panicking goroutine's header names an M other than m=0, the guest's own report that the
//     panic ran on a spawned M.
//
// The unneutered reading (2026-12-21, darwin/arm64): run returns "burroughs: a thread of this instance ended in a
// trap: thread 3: unreachable (trap)", and Fault holds the same error.
//
// NEUTER, run (2026-12-21, darwin/arm64), the host entry: agents.go's agentEnded returns the agent's trap without
// routing it and without ending the instance, so the trap stays on the thread. run never returns: "run did not return
// within 2m0s", with PeakLiveAgents 3 and two goroutines in memory.atomic.wait32. That is T-5.3's own reason, a guest
// whose other threads are parked in a wait.
// NEUTER, run, the retrieval: `world.retire` records no fault. run still returns the trap, through the component's
// lock, and the test fails on "Fault() = <nil>".
func TestThreadedProfileReachesT53(t *testing.T) {
	t.Setenv(cmSharedMemoryGateEnv, "1")
	t.Setenv(asyncGateEnv, "1")
	nOut, nErr, nRunErr := runNativeGoTxt(t, "p3trap")
	if nRunErr == nil {
		t.Fatalf("arm N: stock Go's p3trap exited 0, so its panic did not crash it (stderr %q)", nErr)
	}
	if first, _, _ := strings.Cut(nErr, "\n"); first != t53PanicLine {
		t.Fatalf("arm N: stderr opens %q, want %q", first, t53PanicLine)
	}

	var out, errb lockedBuffer
	h := NewHost(&out, &errb, nil)
	h.Args = []string{"p3trap.wasm"}
	in, err := InstantiateWithHost(readForkP3(t, "p3trap"), h)
	if err != nil {
		t.Fatalf("p3trap did not instantiate: %v", err)
	}
	defer in.Close()
	core := coreInstanceWithExport(in, "mstart")
	if core == nil {
		t.Fatal("no core instance of p3trap exports mstart")
	}
	type result struct {
		code int
		err  error
	}
	done := make(chan result, 1)
	go func() {
		code, err := in.CallRun()
		done <- result{code, err}
	}()
	var r result
	select {
	case r = <-done:
	case <-time.After(c3Guard):
		t.Fatalf("T-5.3: run did not return within %v (stderr %q); %s", c3Guard, errb.String(), c3Place(core))
	}
	stderr := errb.String()
	t.Logf("run: exit %d, %v; Fault: %v", r.code, r.err, core.Fault())
	if out.String() != nOut {
		t.Errorf("stdout = %q, want arm N's %q", out.String(), nOut)
	}
	if first, _, _ := strings.Cut(stderr, "\n"); first != t53PanicLine {
		t.Errorf("stderr opens %q, want arm N's %q", first, t53PanicLine)
	}
	if m := t53PanicM.FindStringSubmatch(stderr); m == nil || m[1] == "0" {
		t.Errorf("T-5.3: the panicking goroutine's header %q does not name a spawned M (stderr %q)", m, stderr)
	}
	if r.err == nil || !isTrap(r.err) || !strings.Contains(r.err.Error(), "unreachable") {
		t.Errorf("T-5.3: run returned exit %d, %v, want the spawned agent's unreachable trap at the host entry", r.code,
			r.err)
	}
	if f := core.Fault(); !errors.Is(f, interp.ErrThreadFault) || !strings.Contains(f.Error(), "unreachable") {
		t.Errorf("T-5.3: Fault() = %v, want a spawned thread's unreachable trap (interp.ErrThreadFault)", f)
	}
}

// runNativeGoTxt builds testdata/forkp3/<name>.go.txt natively with the host's go, as main.go of a module named name,
// and runs it once, bounded by c3Guard. It returns the run's stdout, its stderr, and its exit error, which is nil only
// for a clean exit.
func runNativeGoTxt(t *testing.T, name string) (stdout, stderr string, runErr error) {
	t.Helper()
	return runNativeGoTxtOn(t, name, nil)
}

// runNativeGoTxtOn is runNativeGoTxt with stdin as the run's standard input, or none when it is nil.
func runNativeGoTxtOn(t *testing.T, name string, stdin []byte) (stdout, stderr string, runErr error) {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("no go toolchain on PATH, so stock Go cannot compute arm N: %v", err)
	}
	dir := t.TempDir()
	src, err := os.ReadFile(filepath.Join(forkP3Dir, name+".go.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "main.go"), src, 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module "+name+"\n\ngo 1.26\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "native")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command(goBin, "build", "-o", bin, ".")
	build.Dir = dir
	build.Env = append(os.Environ(), "GOOS=", "GOARCH=", "GOFLAGS=")
	if b, berr := build.CombinedOutput(); berr != nil {
		t.Fatalf("building %s natively: %v\n%s", name, berr, b)
	}
	var o, e bytes.Buffer
	run := exec.Command(bin)
	run.Stdout, run.Stderr = &o, &e
	if stdin != nil {
		run.Stdin = bytes.NewReader(stdin)
	}
	if err = run.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- run.Wait() }()
	select {
	case runErr = <-waited:
	case <-time.After(c3Guard):
		_ = run.Process.Kill()
		t.Fatalf("arm N: stock Go's %s did not end within %v", name, c3Guard)
	}
	return o.String(), e.String(), runErr
}
