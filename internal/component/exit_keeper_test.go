// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"testing"
	"time"
)

// TestAnExitBeforeResolvingFencesTheTasksThreads is #1757, over exit-keeper.wasm, against wasmtime 49.0.3's committed
// reading. A cross-component callee readies an explicit Thread and returns EXIT before its task resolves. The entry's
// release kicks the callee's scheduler, so the segment's end must come first. That end fences the Thread on its
// caller. Ended later, the Thread resolved the task while its caller executed: the caller's lower read RETURNED where
// it asserts STARTED, or its cancel read RETURNED where it asserts BLOCKED. On main that was about 1 run in 300 under
// -race.
//
// The seam afterExitUnresolved holds open, for 300 ms, the window between the EXIT and the deferred end. Three runs
// each way, with both gates on, since the fixture creates a Thread.
func TestAnExitBeforeResolvingFencesTheTasksThreads(t *testing.T) {
	runReadingRows(t, "exit-keeper", 1, 3, nil)
	window := func() { time.Sleep(300 * time.Millisecond) }
	afterExitUnresolved.Store(&window)
	t.Cleanup(func() { afterExitUnresolved.Store(nil) })
	runReadingRows(t, "exit-keeper", 1, 3, nil)
}
