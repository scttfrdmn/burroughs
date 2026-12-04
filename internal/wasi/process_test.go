// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package wasi

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/interp"
	"github.com/scttfrdmn/burroughs/internal/text"
)

// TestAStopThroughTheHandleHoldsASpawnAndResumeAdmitsIt is ADR 0152's witness that a stop taken through the
// handle holds a guest's spawn rather than trapping its spawner, and that the run goes on after `Resume`.
//
// `_start` spawns agent A and returns. A spawns agent B through the door, and the door's seam stops the run from
// inside that call, through the instance the handle serves. The spawn waits the round out (`spawnWaitsForTest`
// names the place), a join on A waits with it, and the test resumes. Then B runs, A's join is nil, B's is nil,
// `Fault` is nil, and `Wait` is `_start`'s own return.
//
// NEUTER, run (2026-12-03, darwin/arm64): the door spawning through `Spawn` rather than `SpawnFromHost`, and this
// fails with "A's join returned host function trapped: burroughs: a stop round is in progress: spawn refused: …
// before A's spawn waited".
func TestAStopThroughTheHandleHoldsASpawnAndResumeAdmitsIt(t *testing.T) {
	// The hang guard on every wait below. Each is on a place, and the bound only turns a wedge into a FAIL.
	const bound = 30 * time.Second

	wasm, err := text.EncodeModule([]byte(`(module
		(import "burroughs" "spawn" (func $spawn (param i32)))
		(memory 1 1 shared)
		(func (export "mstart") (param $arg i32)
			(if (i32.eq (local.get $arg) (i32.const 1))
				(then (call $spawn (i32.const 2)))))
		(func (export "_start")
			(call $spawn (i32.const 1))))`))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	feats := GuestFeatures()
	feats.Threads = true

	stopped := make(chan error, 1)
	waiting := make(chan struct{}, 1)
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
		doorSpawnsForTest = nil
	})

	p, err := Start(Config{Wasm: wasm, Features: &feats, Stdout: io.Discard, Stderr: io.Discard})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	// A failing run can leave the round held, and `Close` absorbs it. Idempotent on the passing path.
	t.Cleanup(func() { _ = p.Close() })
	in := p.Instance()

	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("Stop from inside A's door call returned %v, want nil: A is blocked in the door, and `_start` "+
				"returns", err)
		}
	case <-time.After(bound):
		t.Fatalf("A never reached its door call to spawn B within %s", bound)
	}
	ids := in.Threads()
	if len(ids) != 1 {
		t.Fatalf("Threads during the stop = %v, want A alone: B's spawn is held, so B has no tid yet", ids)
	}
	a := ids[0]

	joinedA := make(chan error, 1)
	go func() { joinedA <- in.JoinContext(context.Background(), a) }()
	select {
	case <-waiting:
	case err := <-joinedA:
		t.Fatalf("A's join returned %v before A's spawn waited: the door must hold a spawn during a stop, not "+
			"refuse it (ADR 0151)", err)
	case <-time.After(bound):
		t.Fatalf("A's spawn of B did not reach its wait within %s", bound)
	}
	select {
	case err := <-joinedA:
		t.Fatalf("A's join returned %v while A's spawn was held by the stop", err)
	default:
	}

	in.Resume()
	select {
	case err := <-joinedA:
		if err != nil {
			t.Fatalf("A's join after Resume = %v, want nil: its spawn was admitted and its entry returned", err)
		}
	case <-time.After(bound):
		t.Fatalf("A's join had not returned %s after Resume", bound)
	}
	ids = in.Threads()
	if len(ids) != 1 || ids[0] == a || slices.Contains(ids, 0) {
		t.Fatalf("Threads after A's join = %v, want B alone", ids)
	}
	if err := in.JoinContext(context.Background(), ids[0]); err != nil {
		t.Errorf("B's join = %v, want nil: Resume admitted it and its entry returned", err)
	}
	if err := in.Fault(); err != nil {
		t.Errorf("Fault() = %v, want nil: no thread trapped", err)
	}
	if code, err := p.Wait(); code != 0 || err != nil {
		t.Errorf("Wait = (%d, %v), want (0, nil): `_start` returned", code, err)
	}
	if err := p.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	if got := in.Threads(); len(got) != 0 {
		t.Errorf("Threads after Close = %v, want none", got)
	}
	if err := in.JoinContext(context.Background(), a); !errors.Is(err, interp.ErrUnknownThread) {
		t.Errorf("a second join on A = %v, want ErrUnknownThread: its status was taken", err)
	}
}
