// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// TestAThreadCloseKillsInTheRetryWindowIsNotRun is grave #1781's witness: Close's sweep, which runs from another
// goroutine, kills the fenced Thread `drive` has just requeued for #1106's retry.
//
// # The panic
//
// `drive` pops a fenced task's Thread and finds its caller instance executing, so the reader is refused and the
// Thread goes back to the head of the ready queue (`requeueFront`). The reader is then tried again. It used to pop
// the head on success and panic unless it was the same Thread, which assumed nothing else touched the queue while the
// scheduler held the slot. `closeParked` does: it kills every parked Thread, ready ones included, and removes them
// from the queue under the table's lock alone. The v0.23.0 cut's re-check on its merge commit panicked so, once.
//
// # Forcing it
//
// #1106's `cancel-suspended` fixture reaches the retry, and `fenceSkipWindow` holds the window before the requeue open
// for 50ms, so the caller's writer has left and the retry's reader is admitted. `afterFenceRequeue` then runs Close's
// sweep in the window after the requeue, on the table the scheduler is driving.
//
// NEUTER, run: pop the head and compare, as before, and every run that reaches the window panics with "the ready
// queue's head changed while the scheduler held the slot (#1106's retry)".
func TestAThreadCloseKillsInTheRetryWindowIsNotRun(t *testing.T) {
	// Reaching the retry is itself a race, as in #1106's witness: T must be popped while the parent still holds its
	// fence. So this iterates until the sweep has run in the window `wantSweeps` times, within a time budget, and too
	// few fail it rather than pass.
	const wantSweeps = 3
	budget := time.Now().Add(60 * time.Second)
	windows, sweeps, killed := 0, 0, 0
	fenceSkipWindow = func() { windows++; time.Sleep(50 * time.Millisecond) }
	defer func() { fenceSkipWindow = nil }()
	sweep := func(tt *threadTable) {
		sweeps++
		killed += len(tt.closeParked())
	}
	afterFenceRequeue.Store(&sweep)
	defer afterFenceRequeue.Store(nil)

	iters := 0
	for ; time.Now().Before(budget) && sweeps < wantSweeps; iters++ {
		before := sweeps
		t.Run("iteration", func(t *testing.T) {
			_, res, err := callBounded(t, "cancel-suspended", "run")
			if sweeps == before {
				wantU32(t, "cancel-suspended", res, err, 4) // the window was not reached: the run is #1106's
				return
			}
			// A run its Close's sweep reached ends as a call Close ends at a parked wait does (#1508's named limit): the
			// killed Thread's error locks the store, and the call reports it.
			if err == nil || !errors.Is(err, ErrInstanceLocked) || !strings.Contains(err.Error(), errThreadKilled.Error()) {
				t.Fatalf("a run swept in the retry window returned %v, %v; want ErrInstanceLocked over %q", res, err,
					errThreadKilled)
			}
		})
		if t.Failed() {
			return
		}
	}
	if sweeps < wantSweeps {
		t.Fatalf("Close's sweep ran in the retry window %d times in %d iterations within the budget, want %d", sweeps,
			iters, wantSweeps)
	}
	if killed == 0 {
		t.Fatalf("the sweep ran in the window %d times and killed no Thread, so the requeued Thread was not parked "+
			"there and nothing was witnessed", sweeps)
	}
	t.Logf("the window was held open %d times and swept %d times over %d iterations, killing %d Threads", windows,
		sweeps, iters, killed)
}
