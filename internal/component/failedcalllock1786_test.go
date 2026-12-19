// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// TestAFailedCallsTrapLocksTheStoreBeforeAThreadItReadiedRuns is grave #1786's witness: an embedder's sync call that
// fails with a trap locks the store with that trap before its lift releases the run slot, so a Thread the call made
// ready cannot run in between and lock the store with a trap of its own.
//
// # The defect
//
// `failed-call-orphan`'s `run` readies a created Thread with `thread.resume-later`, then traps on `unreachable`. The
// reference locks the store inside the trap (def:trap, `store.lock_down()`), so the readied Thread never runs, and
// the call reports its own trap (wasmtime 49.0.3 reads `unreachable`, `failed-call-orphan.reading`). Burroughs set the
// lock in `storeLock.finish`, after the lift's deferred release had given the run slot up. In that gap the scheduler
// ran the readied Thread, now an orphan, and its divide-by-zero trap took the lock first. `finish` then reported the
// call as refused by a lock over the other Thread's trap. The lane's async/during-sync-call-blocking-ops:239 to :247
// read so once on CI, under -race, with a decline where this fixture has a trap.
//
// # Forcing it
//
// The seam `afterFailedCallReturns` runs in that gap and waits for the store to lock. The repair has already locked it
// with the call's own trap. Without the repair the wait lasts until the orphan has trapped.
//
// NEUTER, run: drop `lockOnEmbedderTrap`'s `set`, and the first iteration reads the call as `ErrInstanceLocked` over
// "integer divide by zero" in 5 of 5 runs, plain and under -race: the store locked in the window with the orphan's
// trap.
func TestAFailedCallsTrapLocksTheStoreBeforeAThreadItReadiedRuns(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	t.Setenv(cmThreadsGateEnv, "1")
	b, err := os.ReadFile("testdata/failed-call-orphan.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	t.Cleanup(func() { afterFailedCallReturns.Store(nil) })
	const iterations = 5
	for i := range iterations {
		in, err := Instantiate(b)
		if err != nil {
			t.Fatalf("instantiate: %v", err)
		}
		var inWindow error // the lock's cause when the window closed
		windowRan := false
		hook := func() {
			windowRan = true
			deadline := time.Now().Add(2 * time.Second)
			for inWindow = in.w.lock.trap(); inWindow == nil && time.Now().Before(deadline); inWindow = in.w.lock.trap() {
				time.Sleep(time.Millisecond)
			}
		}
		afterFailedCallReturns.Store(&hook)
		_, err = in.CallValues("run")
		afterFailedCallReturns.Store(nil)
		in.Close()
		if !windowRan {
			t.Fatalf("iteration %d: the call returned %v and the seam did not run, so no window was held", i, err)
		}
		if inWindow == nil {
			t.Fatalf("iteration %d: the store was not locked within the window's bound, so neither the call's trap "+
				"nor the readied Thread's locked it", i)
		}
		var tr *interp.Trap
		if errors.Is(err, ErrInstanceLocked) || !errors.As(err, &tr) || !strings.Contains(tr.Reason, "unreachable") {
			t.Fatalf("iteration %d: run returned %v, the lock in the window being %v; want its own `unreachable` trap, "+
				"as wasmtime 49.0.3 reads", i, err, inWindow)
		}
		if !errors.Is(err, inWindow) {
			t.Fatalf("iteration %d: the lock in the window was %v, not run's own trap %v", i, inWindow, err)
		}
	}
}
