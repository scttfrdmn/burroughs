package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// forkP3 is internal/component's committed fork builds and their sources, which Set R's members are.
var forkP3 = filepath.Join("..", "..", "component", "testdata", "forkp3")

// TestSetRIsAmendment3s: ADR 0196 Amendment 3's item 1, member by member, with each member's profile, shape and
// oracle, and every member's module committed.
func TestSetRIsAmendment3s(t *testing.T) {
	want := []member{
		{name: "p3exit0", native: "p3exit0", empty: true},
		{name: "p3multim-1m", server: true},
		{name: "p3stdin", stdin: true, native: "p3stdin"},
		{name: "p3sleep", native: "p3sleep"},
		{name: "p3multim", threaded: true, server: true},
		{name: "p3trap", threaded: true, trap: true, native: "p3trap"},
		{name: "p3stdin-spawn", threaded: true, stdin: true, native: "p3stdin"},
		{name: "p3sleep-spawn", threaded: true, native: "p3sleep"},
	}
	if got := setR(); !slices.Equal(got, want) {
		t.Errorf("Set R's members = %+v\nwant %+v", got, want)
	}
	for _, m := range setR() {
		if _, err := os.Stat(filepath.Join(forkP3, m.name+".wasm")); err != nil {
			t.Errorf("%s: %v", m.name, err)
		}
		if m.native != "" {
			if _, err := os.Stat(filepath.Join(forkP3, m.native+".go.txt")); err != nil {
				t.Errorf("%s's oracle: %v", m.name, err)
			}
		}
	}
}

// TestMultimWantIsTheReadingsWork: the /work bodies the driver requires are the chain the witness computes, which
// p3multim.reading's stock Go run committed.
//
// NEUTER, run (2027-01-01, darwin/arm64): the chain with 255 rounds fails each of the reading's eight keep-alive /work
// rows.
func TestMultimWantIsTheReadingsWork(t *testing.T) {
	reading, err := os.ReadFile(filepath.Join(forkP3, "p3multim.reading"))
	if err != nil {
		t.Fatal(err)
	}
	want := multimWant()
	if len(want) != 64+8+1 {
		t.Fatalf("the driver requires %d bodies, want 64 /work, 8 /hold and /quit", len(want))
	}
	n := 0
	for line := range strings.Lines(string(reading)) {
		rest, ok := strings.CutPrefix(line, "keep-alive GET /work?id=")
		if !ok {
			continue
		}
		id, capture, _ := strings.Cut(strings.TrimSuffix(rest, "\n"), ": ")
		body := want["/work?id="+id]
		if body == "" {
			continue
		}
		n++
		resp, uerr := strconv.Unquote(capture)
		if uerr != nil || !strings.HasPrefix(resp, "HTTP/1.1 200 OK\r\n") || !strings.HasSuffix(resp, "\r\n\r\n"+body) {
			t.Errorf("/work?id=%s: the reading's response %s (%v) is not a 200 whose body is the driver's %q", id, capture,
				uerr, body)
		}
	}
	if n == 0 {
		t.Fatal("the reading holds no keep-alive /work response the driver also sends, so nothing was compared")
	}
	if out, rerr := readingStdout(reading); rerr != nil || !strings.HasPrefix(out, "cpu: 64 jobs") {
		t.Errorf("the reading's stdout after READY = %q, %v", out, rerr)
	}
}

// TestSetrReachAcceptsOnlyTheShimsDeclines: the tier arm's report must show a compile, with no decline but the
// shim's and the fixup's. The interpreter arm must print none. Accepting any reason admits a member that ran on the
// interpreter under the tier's name.
//
// NEUTER, run (2027-01-01, darwin/arm64): any reason accepted, and the `spawn` and `canon import` rows are admitted.
func TestSetrReachAcceptsOnlyTheShimsDeclines(t *testing.T) {
	interp, tier := arm{name: "interp", kind: "burroughs"}, arm{name: "tier", kind: "tier"}
	for _, row := range []struct {
		a      arm
		stderr string
		ok     bool
	}{
		{interp, "", true},
		{interp, "panic: x\n", true},
		{interp, tierReportPrefix + "1 compiled, 0 declined\n", false},
		{tier, "", false},
		{tier, tierReportPrefix + "1 compiled, 0 declined\n", true},
		{tier, "panic: p3trap\n" + tierReportPrefix + "1 compiled, 2 declined (exported table=1, no function=1)\n", true},
		{tier, tierReportPrefix + "0 compiled, 0 declined\n", false},
		{tier, tierReportPrefix + "1 compiled, 1 declined (spawn=1)\n", false},
		{tier, tierReportPrefix + "1 compiled, 3 declined (exported table=1, no function=1, canon import=1)\n", false},
		{tier, tierReportPrefix + "1 compiled, 3 declined (exported table=1, no function=1)\n", false},
		{tier, tierReportPrefix + "1 compiled, 2 declined\n", false},
	} {
		if err := setrReach(row.a, row.stderr); (err == nil) != row.ok {
			t.Errorf("%s arm, stderr %q: error %v, want accepted %v", row.a.name, row.stderr, err, row.ok)
		}
	}
}

// TestSetrEnvSetsEachMembersGates: every member runs with gate:async, a threaded one with gate:cm-shared-memory too,
// and no inherited tier or gate setting reaches either arm.
func TestSetrEnvSetsEachMembersGates(t *testing.T) {
	inherited := []string{"HOME=/h", "BURROUGHS_COMPILER=0", "BURROUGHS_COMPILER_REPORT=1", "BURROUGHS_ASYNC=0", "BURROUGHS_CM_SHARED_MEMORY=0"}
	for _, row := range []struct {
		m            member
		tier, report bool
		want         []string
	}{
		{member{name: "single"}, true, false, []string{"HOME=/h", "BURROUGHS_ASYNC=1"}},
		{member{name: "single"}, true, true, []string{"HOME=/h", "BURROUGHS_ASYNC=1", "BURROUGHS_COMPILER_REPORT=1"}},
		{member{name: "threaded", threaded: true}, true, false, []string{"HOME=/h", "BURROUGHS_ASYNC=1", "BURROUGHS_CM_SHARED_MEMORY=1"}},
		{member{name: "interp"}, false, false, []string{"HOME=/h", "BURROUGHS_ASYNC=1", "BURROUGHS_COMPILER_REPORT=1"}},
	} {
		if got := setrEnv(inherited, row.m, row.tier, row.report); !slices.Equal(got, row.want) {
			t.Errorf("%s, tier %v, report %v: %q, want %q", row.m.name, row.tier, row.report, got, row.want)
		}
	}
}

// TestSetrJudgeRefusesWhatItsWitnessRefuses: each shape's judge, on a run its witness would fail.
func TestSetrJudgeRefusesWhatItsWitnessRefuses(t *testing.T) {
	c := &setrConfig{multimOut: "done\n", natives: map[string]nativeRun{
		"p3sleep": {stdout: "slept\n", exitOK: true},
		"p3trap":  {stdout: "before\n", stderr: "panic: p3trap: a spawned M panics\n\ngoroutine 1\n"},
	}}
	sleep, trap, server := member{name: "p3sleep", native: "p3sleep"}, member{name: "p3trap", trap: true, native: "p3trap"}, member{name: "p3multim", server: true}
	good := multimWant()
	bad := multimWant()
	bad["/work?id=3"] = "wrong\n"
	for _, row := range []struct {
		name string
		m    member
		r    memberRun
		ok   bool
	}{
		{"sleep as stock Go", sleep, memberRun{stdout: "slept\n", exitOK: true}, true},
		{"sleep with its report", sleep, memberRun{stdout: "slept\n", stderr: tierReportPrefix + "1 compiled, 0 declined\n", exitOK: true}, true},
		{"sleep, other stdout", sleep, memberRun{stdout: "slept?\n", exitOK: true}, false},
		{"sleep, stderr", sleep, memberRun{stdout: "slept\n", stderr: "warning\n", exitOK: true}, false},
		{"sleep, exit 1", sleep, memberRun{stdout: "slept\n"}, false},
		{"trap as stock Go", trap, memberRun{stdout: "before\n", stderr: "panic: p3trap: a spawned M panics\nburroughs: trap: unreachable\n"}, true},
		{"trap, exit 0", trap, memberRun{stdout: "before\n", stderr: "panic: p3trap: a spawned M panics\n", exitOK: true}, false},
		{"trap, no panic line", trap, memberRun{stdout: "before\n", stderr: "burroughs: trap: unreachable\n"}, false},
		{"server as its witness", server, memberRun{stdout: "done\n", exitOK: true, bodies: good}, true},
		{"server, one body wrong", server, memberRun{stdout: "done\n", exitOK: true, bodies: bad}, false},
		{"server, other stdout", server, memberRun{stdout: "done?\n", exitOK: true, bodies: good}, false},
		{"server, exit 1", server, memberRun{stdout: "done\n", bodies: good}, false},
	} {
		if err := c.judge(row.m, row.r); (err == nil) != row.ok {
			t.Errorf("%s: error %v, want accepted %v", row.name, err, row.ok)
		}
	}
}

// TestSetrBenchLineNamesTheMemberAndNoArm, as benchLine does for Set P, under a header that names Set R's guests as
// wasip3 where Set P's names wasip1.
func TestSetrBenchLineNamesTheMemberAndNoArm(t *testing.T) {
	if got := setrBenchLine("p3multim", 1500); got != "BenchmarkSetR/p3multim 1 1500 ns/op" {
		t.Errorf("setrBenchLine = %q", got)
	}
	for goos, want := range map[string]string{"wasip3": "goos: wasip3\n", "wasip1": "goos: wasip1\n"} {
		if h, err := benchHeader(goos, ""); err != nil || !strings.HasPrefix(h, want) {
			t.Errorf("benchHeader(%q) = %q, %v; want it to open %q", goos, h, err, want)
		}
	}
	if p, err := runHeader(common{}); err != nil || !strings.HasPrefix(p, "goos: wasip1\n") {
		t.Errorf("Set P's header = %q, %v; want it to open goos: wasip1", p, err)
	}
}

// TestABoundedMemberThatHangsIsAnError: a member's exit status is a verdict the judge reads, and only a process that
// does not end by its deadline, or cannot start, is the run's error, so a hang fails the command and a nonzero exit
// does not. The processes are this test's own binary, re-run as a child that exits 0, exits 3, or hangs, so the test
// asks its question on every host.
func TestABoundedMemberThatHangsIsAnError(t *testing.T) {
	switch os.Getenv("XBENCH_SETR_CHILD") {
	case "":
	case "exit0":
		os.Exit(0)
	case "exit3":
		os.Exit(3)
	case "hang":
		time.Sleep(time.Hour)
		os.Exit(0)
	default:
		os.Exit(2)
	}
	run := func(d time.Duration, child string) (bool, error) {
		ctx, cancel := context.WithTimeout(context.Background(), d)
		defer cancel()
		cmd := bounded(ctx, os.Args[0], "-test.run=^TestABoundedMemberThatHangsIsAnError$")
		cmd.Env = append(os.Environ(), "XBENCH_SETR_CHILD="+child)
		return exited(ctx, cmd.Run())
	}
	if ok, err := run(time.Minute, "exit0"); !ok || err != nil {
		t.Errorf("an exit of 0: %v, %v; want it read as 0 with no error", ok, err)
	}
	if ok, err := run(time.Minute, "exit3"); ok || err != nil {
		t.Errorf("an exit of 3: %v, %v; want it read as nonzero with no error", ok, err)
	}
	start := time.Now()
	if ok, err := run(500*time.Millisecond, "hang"); ok || err == nil || !strings.Contains(err.Error(), "did not end within") {
		t.Errorf("a hang: %v, %v; want it reported as not ending", ok, err)
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("a hang took %v to be ended", d)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := exited(ctx, bounded(ctx, filepath.Join(t.TempDir(), "absent")).Run()); err == nil {
		t.Error("a member that cannot start gave no error")
	}
}
