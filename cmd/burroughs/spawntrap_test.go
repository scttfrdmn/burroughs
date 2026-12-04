// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestRunExitsFourWhenAGuestStartedThreadTraps is `burroughs run`'s arm of ADR 0156 (#1474): a wasip1 command whose
// guest-started thread traps, while `_start` waits for it, exits with the CLI's trap code, and stderr names the
// thread's trap as a thread's. The fixtures are `internal/wasi`'s `testdata/spawntrap/{parked,running}.wat`: `_start`
// joins the thread over a futex, or by spinning on a word.
//
// Each row waits for the thread's `trapping` line, then for the exit. A run that does not end is a verdict at the
// second guard, which names the step it never reached. Before ADR 0156 neither row ended, and a failing row leaves
// its run behind, because the CLI has no handle to close it by: parked, or spinning, until the test binary exits.
//
// NEUTER, run (2026-12-04, darwin/arm64): `internal/wasi`'s `endRunOnFault` returning its argument, and both rows fail
// at the second guard: "burroughs run did not exit within 30s of the thread's trap: `_start` is still waiting for
// the thread that trapped (ADR 0090's hang, #1474)".
func TestRunExitsFourWhenAGuestStartedThreadTraps(t *testing.T) {
	const guard = 30 * time.Second
	for _, fixture := range []string{"parked", "running"} {
		t.Run(fixture, func(t *testing.T) {
			src, err := os.ReadFile("../../internal/wasi/testdata/spawntrap/" + fixture + ".wat")
			if err != nil {
				t.Fatalf("the fixture is unreadable, so this row's subject was never reached: %v", err)
			}
			path := writeModule(t, fixture+".wasm", string(src))

			out := &trapLine{seen: make(chan struct{})}
			var errOut syncBuffer // serve_test.go's: read here while a run that failed its guard may still write
			done := make(chan int, 1)
			go func() { done <- dispatch(out, &errOut, []string{"run", path}) }()

			select {
			case <-out.seen:
			case code := <-done:
				t.Fatalf("burroughs run exited %d before the thread wrote its trapping line, so the row's subject was "+
					"never reached (stderr: %q)", code, errOut.String())
			case <-time.After(guard):
				t.Fatalf("the thread did not write its trapping line within %s, so the row's subject was never reached",
					guard)
			}

			var code int
			select {
			case code = <-done:
			case <-time.After(guard):
				t.Fatalf("burroughs run did not exit within %s of the thread's trap: `_start` is still waiting for the "+
					"thread that trapped (ADR 0090's hang, #1474)", guard)
			}
			if code != exitTrap {
				t.Fatalf("burroughs run exited %d, want %d, the trap code (stderr: %q)", code, exitTrap, errOut.String())
			}
			for _, want := range []string{"a thread of this instance ended in a trap", "unreachable"} {
				if !strings.Contains(errOut.String(), want) {
					t.Errorf("stderr = %q, want it to name %q", errOut.String(), want)
				}
			}
		})
	}
}

// trapLine is the guest's stdout: it closes seen at the first write that says `trapping`, a place the guest's thread
// has reached just before its trap.
type trapLine struct {
	seen chan struct{}
	once sync.Once
}

func (w *trapLine) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("trapping")) {
		w.once.Do(func() { close(w.seen) })
	}
	return len(p), nil
}
