// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"testing"
	"time"
)

// TestALateEntryRunsOnAFreshChain is a cross-component callee's entry after a wait to enter (#1720), over
// early-wake.wasm, against wasmtime 49.0.3's committed reading. The wait ended the first segment, so the entry after it
// is a later segment, and its caller resumes only between the callee's segments. `drain` reads a future whose write its
// caller made, which completes that write in the middle of `drain`'s segment, and its caller cancels `drain` once the
// write's event arrives: the cancel finds it RETURNED. Both entry paths are read: a callback lift's (`enterTask`) and an
// async-typed sync lift's (`enterExclusive`, ADR 0184).
//
// The seam afterInlineFutureRead holds `drain`'s segment open for 300 ms after its read, in which a caller the fence
// admitted would run its cancel. Three rows each way per gate state.
func TestALateEntryRunsOnAFreshChain(t *testing.T) {
	for range 3 {
		runKindRows(t, "early-wake", 2, nil)
	}
	window := func() { time.Sleep(300 * time.Millisecond) }
	afterInlineFutureRead.Store(&window)
	t.Cleanup(func() { afterInlineFutureRead.Store(nil) })
	for range 3 {
		runKindRows(t, "early-wake", 2, nil)
	}
}
