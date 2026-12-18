// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"testing"
	"time"
)

// TestAHeldWaitsLaterSegmentHoldsItsCallersFence is #1767's witness, over held-later.wasm, against wasmtime 49.0.3's
// committed reading. A cross-component callee's first segment runs on its caller's chain holding its own instance's
// run slot, and ends at a wait. What follows is a later segment (F1), which holds a reader of its caller's fence, so it
// cannot run while its caller executes. Unfenced, it re-took its slot as soon as the caller's write made it ready, and
// completed the caller's parked write before the caller's poll.
//
// The lane's async/cancel-targeted-resume:460 read the same defect 1 in 1000 runs, and main went red on it at a20ef669.
// There the effect was a resolution, whose result store waits for the caller's slot: in a probe of that row under
// -race, the poll after the caller's `subtask.cancel` found the subtask resolved, and the poll before it never did. This
// fixture's effect is a copy's completion, which takes no slot (ADR 0187), so it needs no cancel.
//
// The seam afterInlineFutureWrite holds the caller's execution open for 300 ms after its write completes the callee's
// read, so an unfenced later segment completes the copy inside it. Unheld, the window is the write's distance from the
// poll. Three runs each way, with both gates on.
func TestAHeldWaitsLaterSegmentHoldsItsCallersFence(t *testing.T) {
	run := func() {
		t.Helper()
		t.Run("run", func(t *testing.T) {
			t.Setenv(asyncGateEnv, "1")
			t.Setenv(cmThreadsGateEnv, "1")
			_, want := typedStreamRows(t, "held-later")
			b := readFixture(t, "held-later.wasm")
			res, err := runTypedStreamRow(t, b, "run")
			if got := readingOf(res, err); got != want["run"] {
				t.Errorf("run() = %s; wasmtime 49.0.3 reads %s (the poll's code: 0 unless the callee ran before it)",
					got, want["run"])
			}
		})
	}
	for range 3 {
		run()
	}
	window := func() { time.Sleep(300 * time.Millisecond) }
	afterInlineFutureWrite.Store(&window)
	t.Cleanup(func() { afterInlineFutureWrite.Store(nil) })
	for range 3 {
		run()
	}
}
