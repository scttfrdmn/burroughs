// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"os"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
)

// TestACancelsHandBackRunsNoOtherCallee is subtaskCancel's fence hold (ADR 0187), over handback-hold.wasm, against
// the pin's reading: an async cancel resumes its callee inside the canceller's call, so a second callee of the
// canceller whose event was ready before the cancel does not run until the canceller blocks. The seam
// beforeHandBackRetake holds the window between the hand-back and the canceller's re-take open for 300 ms, in which an
// admitted callee would run and resolve. Unheld, the window is the hand-back's own length, and the lane's
// async/cancel-targeted-resume.wast:607 read the other order in 4 of 6 runs before the hold. Three runs each way, each
// on a fresh instance.
func TestACancelsHandBackRunsNoOtherCallee(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	b, err := os.ReadFile("testdata/handback-hold.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	_, want := typedStreamRows(t, "handback-hold")
	run := func(label string) {
		t.Helper()
		in, err := Instantiate(b)
		if err != nil {
			t.Fatalf("instantiate: %v", err)
		}
		t.Cleanup(in.Close)
		type out struct {
			res []canon.Value
			err error
		}
		ch := make(chan out, 1)
		go func() { r, e := in.CallValues("run"); ch <- out{r, e} }()
		var o out
		select {
		case o = <-ch:
		case <-time.After(10 * time.Second): // a harness hang guard, not a measurement
			t.Fatalf("%s: run() did not return within 10s; the pin reads %s", label, want["run"])
		}
		if got := readingOf(o.res, o.err); got != want["run"] {
			t.Errorf("%s: run() = %s; the pin reads %s (100*cancel + 10*poll-after-cancel + worker's 43)", label, got,
				want["run"])
		}
	}
	for range 3 {
		run("unheld")
	}
	window := func() { time.Sleep(300 * time.Millisecond) }
	beforeHandBackRetake.Store(&window)
	t.Cleanup(func() { beforeHandBackRetake.Store(nil) })
	for range 3 {
		run("held")
	}
}
