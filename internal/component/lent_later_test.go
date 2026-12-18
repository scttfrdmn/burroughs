// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"testing"
	"time"
)

// TestALentWaitsLaterSegmentHoldsItsCallersFence is #1725's witness, over lent-later.wasm, against wasmtime 49.0.3's
// committed reading. A first segment that waits over its lender's hold of the instance's run slot (ADR 0183's point 3)
// is followed by a later segment (F1), which holds a reader of its caller's fence, so a Thread of the caller instance
// never sees the callee's effects between two of its own steps. The seam afterInlineFutureRead holds each inline read
// open for 300 ms: once in the callee's later segment before it completes the caller's parked write, and twice in the
// caller's Thread `t` between its two polls, so an unfenced later segment completes the write between them whichever
// Thread starts first. Unheld, the window is the polls' own distance. Three rows each way, with the 🧵 gate on, as `t`
// needs it.
//
// A resolution would not do as the effect: its store into the caller waits for the caller's run slot, which `t` holds,
// so the unrepaired build read 1 there in 6 of 6. A copy's completion notifies the caller's end under the store's one
// lock (ADR 0187), with no slot.
func TestALentWaitsLaterSegmentHoldsItsCallersFence(t *testing.T) {
	run := func() {
		t.Helper()
		t.Run("run", func(t *testing.T) {
			t.Setenv(asyncGateEnv, "1")
			t.Setenv(cmThreadsGateEnv, "1")
			_, want := typedStreamRows(t, "lent-later")
			b := readFixture(t, "lent-later.wasm")
			res, err := runTypedStreamRow(t, b, "run")
			if got := readingOf(res, err); got != want["run"] {
				t.Errorf("run() = %s; wasmtime 49.0.3 reads %s (t's verdict: 1 unless the callee resolved between its polls)",
					got, want["run"])
			}
		})
	}
	for range 3 {
		run()
	}
	window := func() { time.Sleep(300 * time.Millisecond) }
	afterInlineFutureRead.Store(&window)
	t.Cleanup(func() { afterInlineFutureRead.Store(nil) })
	for range 3 {
		run()
	}
}
