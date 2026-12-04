// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package wasi

import (
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/interp"
	"github.com/scttfrdmn/burroughs/internal/text"
)

// TestACloseDuringAWaitingSpawnEndsTheSpawnerAsTerminated is ADR 0151's second witness (#1476): a `Close` that ends a
// spawn waiting out a stop round ends its spawner as **terminated**, which `Fault` does not report, and not as a
// trap, which it does.
//
// The spawner is itself a spawned agent, because `Fault` is the channel for a spawned thread's end: `_start` spawns
// agent A, and A spawns again through the door. The door's seam starts a stop round from inside A's door call, the
// spawn waits it out, and the test calls `Close` where it would call `Resume`. `_start` waits forever on a futex, so
// `Close` is what ends it too.
//
// What is asserted, in order: the spawn waited (the wait seam fired); the round was in progress (`Stop` returned
// nil from inside the door); `Close` completed; `Run` returned `_start`'s end as `ErrTerminated`; and **`Fault` is
// nil**. A fault would say the guest trapped, to an embedder that shut it down.
//
// NEUTER, run (2026-12-03, darwin/arm64): the door returning `ErrClosed` as its error, and this fails at its last
// assertion: `Fault()` = *"burroughs: a thread of this instance ended in a trap: thread 2: host function trapped:
// instance is closed: this instance is closed, so a new thread would outlive the teardown (contract §5 H-3)"*.
func TestACloseDuringAWaitingSpawnEndsTheSpawnerAsTerminated(t *testing.T) {
	// The hang guard on every wait below. Each is on a place, and the bound only turns a wedge into a FAIL.
	const bound = 30 * time.Second

	wasm, err := text.EncodeModule([]byte(`(module
		(import "burroughs" "spawn" (func $spawn (param i32)))
		(memory 1 1 shared)
		(func (export "mstart") (param $arg i32)
			(if (i32.eq (local.get $arg) (i32.const 1))
				(then (call $spawn (i32.const 2)))))
		(func (export "_start")
			(call $spawn (i32.const 1))
			(drop (memory.atomic.wait32 (i32.const 0) (i32.const 0) (i64.const -1)))))`))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	feats := GuestFeatures()
	feats.Threads = true

	var run atomic.Pointer[interp.Instance]
	stopped := make(chan error, 1)
	waiting := make(chan struct{}, 1)
	beforeStartForTest = func(in *interp.Instance) { run.Store(in) }
	// Only A's spawn (argument 2) starts the round: `_start`'s spawn of A must be admitted for A to exist.
	doorSpawnsForTest = func(in *interp.Instance, arg int32) {
		if arg == 2 {
			stopped <- in.Stop(bound)
		}
	}
	restore := interp.SetSpawnWaitsForTest(func() {
		select {
		case waiting <- struct{}{}:
		default:
		}
	})
	t.Cleanup(func() {
		restore()
		beforeStartForTest, doorSpawnsForTest = nil, nil
	})
	// Registered after the seams' removal, so it runs first: a failing run can leave the round held, the spawn
	// waiting in it and `_start` in its wait, and `Close` ends all three. It is idempotent on the passing path.
	t.Cleanup(func() {
		if in := run.Load(); in != nil {
			_ = in.Close() // the passing path has already asserted its own Close
		}
	})

	type result struct {
		code int
		err  error
	}
	ran := make(chan result, 1)
	go func() {
		code, err := Run(Config{Wasm: wasm, Features: &feats, Stdout: io.Discard, Stderr: io.Discard})
		ran <- result{code, err}
	}()

	select {
	case <-waiting:
	case r := <-ran:
		t.Fatalf("Run returned (%d, %v) before A's spawn waited, so the window this witness needs was not reached",
			r.code, r.err)
	case <-time.After(bound):
		t.Fatalf("A's spawn did not reach its wait within %s", bound)
	}
	if err := <-stopped; err != nil {
		t.Fatalf("Stop from inside A's door call returned %v, want nil: A is blocked in the door and `_start` "+
			"reaches a futex wait, so both are at a safepoint", err)
	}

	in := run.Load()
	if err := in.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	var r result
	select {
	case r = <-ran:
	case <-time.After(bound):
		t.Fatalf("Run did not return within %s of Close", bound)
	}
	if !errors.Is(r.err, interp.ErrTerminated) {
		t.Errorf("Run returned (%d, %v), want `_start`'s end as ErrTerminated: it was parked in an infinite wait, "+
			"and Close is what ended it", r.code, r.err)
	}
	if ferr := in.Fault(); ferr != nil {
		t.Errorf("Fault() = %v, want nil.\nA's spawn was waiting out a stop round when Close ended it. The door must "+
			"answer that ErrClosed with a nil error, so that callHost's poll ends A as ErrTerminated, a shutdown "+
			"status. As the door's error it is a host trap, which Fault reports as the guest's own fault (ADR 0151, "+
			"choice 4).", ferr)
	}
}
