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

// TestALockEndedThreadsExitLeavesCloseFree is grave #1772's witness. A created Thread T parks in a wait nothing wakes,
// and the call that created it then traps, which locks the store (ADR 0105) and so ends T's wait. T unwinds holding no
// run slot, and its exit reported a `back` handoff, which carries one: the scheduler served it, and its `free` waited
// for ever on a slot nobody held, and Close with it. The lane reached it in async/trap-if-sync-and-waitable-set.wast,
// and it was reachable at 946a8807 with no sync stream copy at all.
//
// Each row's call must read the trap wasmtime 49.0.3 reads (lock-ended-thread.reading), and Close must then return.
// T's wait is a waitable-set.wait (wait-ended-by-lock) or a sync future.read (sync-read-ended-by-lock). gate:async and
// gate:cm-threads on.
//
// **Neuter, run:** named at cmThread.run's site.
func TestALockEndedThreadsExitLeavesCloseFree(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	t.Setenv(cmThreadsGateEnv, "1")
	order, want := typedStreamRows(t, "cmthreads/lock-ended-thread")
	if len(order) != 2 {
		t.Fatalf("lock-ended-thread.reading has %d rows, want 2", len(order))
	}
	b, err := os.ReadFile("testdata/cmthreads/lock-ended-thread.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	for _, export := range order {
		t.Run(export, func(t *testing.T) {
			if !strings.Contains(want[export], "unreachable") {
				t.Fatalf("%s: reading %q is not the unreachable trap this witness asks for", export, want[export])
			}
			in, err := Instantiate(b)
			if err != nil {
				t.Fatalf("instantiate: %v", err)
			}
			before := threadRuns(goroutineStacks())
			called := make(chan error, 1)
			go func() { _, e := in.CallValues(export); called <- e }()
			select {
			case err := <-called:
				var trap *interp.Trap
				if !errors.As(err, &trap) || !strings.Contains(err.Error(), "unreachable") {
					in.Close()
					t.Fatalf("%s() err = %v; the oracle reads %s", export, err, want[export])
				}
			case <-time.After(closeEndsBound):
				in.Close()
				t.Fatalf("%s() did not return within %v: %s", export, closeEndsBound, agentsPlace(goroutineStacks()))
			}
			// **The seam: Close waits until T has ended.** T's exit and Close's stop race, and the defect is the exit
			// reaching the scheduler first, so the window is held open: T's goroutine is gone, and any report it made has
			// been received, before Close is called. Without it the neuter failed 12 of 40 rows.
			deadline := time.Now().Add(closeEndsBound)
			for threadRuns(goroutineStacks()) > before {
				if time.Now().After(deadline) {
					in.Close()
					t.Fatalf("T did not end within %v of the trap: %s", closeEndsBound, agentsPlace(goroutineStacks()))
				}
				time.Sleep(200 * time.Microsecond)
			}
			closed := make(chan struct{})
			go func() { in.Close(); close(closed) }()
			select {
			case <-closed:
			case <-time.After(closeEndsBound):
				t.Fatalf("Close did not return within %v after T's wait was ended by the lock: %s", closeEndsBound,
					agentsPlace(goroutineStacks()))
			}
		})
	}
}

// threadRuns counts the goroutines running a created Thread (cmThread.run), named bare, as parkFrames' are.
func threadRuns(stacks string) int {
	n := 0
	for _, g := range strings.Split(stacks, "\n\n") {
		if strings.Contains(g, "(*cmThread).run(") {
			n++
		}
	}
	return n
}
