// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

// spawnWaitBound is the hang guard on every wait in this file. It is not a measurement: each wait is on a place (the
// wait seam, the host call's return, the spawned thread's retirement), and the bound only turns a wedge into a FAIL
// with a goroutine dump rather than the package's own timeout.
const spawnWaitBound = 30 * time.Second

// TestASpawnInsideAHostCallWaitsOutAStop is ADR 0151's first witness (#1476): a spawn made from inside a host call,
// during a stop round, waits for the round to end and is then admitted, rather than being refused into a host trap.
//
// The host function is the door's shape: it is inside `callHost`'s blocked mark, and it spawns through
// `SpawnFromHost` with its own `Caller`. It starts the round itself, from inside the mark, which is the window the
// hazard needs and the one place a test can put a `Stop` deterministically. Four claims, in order:
//
//  1. **`Stop` returns nil from inside the host call.** The caller is blocked, so it is at a safepoint (§3 SP-2),
//     and it is the instance's only caller. That is the premise: the round is in progress and has not waited for
//     the spawner.
//  2. **The spawn waits.** The wait seam fires, and while it waits the world still has one member. A member admitted
//     mid-round would be one the round's broadcast never reached (`ErrStopInProgress`).
//  3. **`Resume` admits it**, and `Invoke` returns nil: the host function returned no error, so the guest did not
//     trap.
//  4. **The spawned thread ran its entry**, read back through `Join` and through the word it stores.
//
// NEUTER, run (2026-12-03, darwin/arm64): `world.admitWaiting` refusing with `ErrStopInProgress` where it waits, as
// `admit` does, and this fails at claim 2, before the seam fires: `Invoke` returned *"host function trapped:
// burroughs: a stop round is in progress: …"*, matching both `ErrHostTrap` and `ErrStopInProgress`. That is the
// trap ADR 0151 removes. The same neuter leaves `internal/wasi`'s witness at its premise: A's spawn traps and never
// waits, and the run is still held by `_start`'s wait, so it fails at its bound.
func TestASpawnInsideAHostCallWaitsOutAStop(t *testing.T) {
	waiting := make(chan struct{}, 1)
	t.Cleanup(SetSpawnWaitsForTest(func() {
		select {
		case waiting <- struct{}{}:
		default:
		}
	}))

	var (
		self    atomic.Pointer[Instance]
		entry   atomic.Uint32
		spawned atomic.Uint64
		stopped = make(chan error, 1)
	)
	in := hostLink(t, `(module
		(import "h" "spawn" (func $spawn))
		(memory 1 1 shared)
		(func (export "entry") (param $base i32)
			(i32.atomic.store (local.get $base) (i32.const 24301)))
		(func (export "run") (call $spawn))
		(func (export "read") (param $addr i32) (result i32)
			(i32.atomic.load (local.get $addr))))`,
		threadsGate, hostImports(map[string]Extern{
			"spawn": HostExtern(ft(nil, nil), func(c *Caller, _ []Value) ([]Value, error) {
				in := self.Load()
				err := in.Stop(spawnWaitBound)
				stopped <- err
				if err != nil {
					return nil, fmt.Errorf("the premise failed: Stop from inside the host call: %w", err)
				}
				tid, err := in.SpawnFromHost(c, entry.Load(), spawnBase, AgentHooks{})
				spawned.Store(uint64(tid))
				return nil, err
			}),
		}))
	self.Store(in)
	entry.Store(exportedFuncIndex(t, in, "entry"))
	// A failing run can leave the round in progress, and the spawner waiting in it.
	t.Cleanup(in.Resume)

	invoked := make(chan error, 1)
	go func() {
		_, err := in.Invoke("run")
		invoked <- err
	}()

	// Claim 2's first half: the wait seam fires, on the spawner's goroutine, before it receives on the round.
	select {
	case <-waiting:
	case err := <-invoked:
		t.Fatalf("Invoke returned %v before the spawn waited (matches ErrHostTrap: %t, ErrStopInProgress: %t).\n"+
			"The host call was inside its blocked mark when the round began, so the spawn met the round in "+
			"progress. Refusing it there is the trap ADR 0151 removes: the guest is told its spawn trapped, for a "+
			"stop it had no part in.", err, errors.Is(err, ErrHostTrap), errors.Is(err, ErrStopInProgress))
	case <-time.After(spawnWaitBound):
		dumpGoroutinesAtTheBound(t)
		t.Fatalf("neither the wait seam nor the host call's return came within %s", spawnWaitBound)
	}

	// Claim 1, read now: the host function sent Stop's result before it spawned, so it is here.
	if err := <-stopped; err != nil {
		t.Fatalf("Stop from inside the host call returned %v, want nil: its caller is blocked, so it is at a "+
			"safepoint (§3 SP-2), and it is the only caller", err)
	}

	// Claim 2's second half: the spawn is waiting and has not joined the world.
	in.world.mu.Lock()
	live, roundOpen := len(in.world.live), in.world.resume != nil
	in.world.mu.Unlock()
	if !roundOpen {
		t.Fatal("the spawn is waiting with no round in progress, so it is waiting on nothing")
	}
	if live != 1 {
		t.Errorf("the world has %d members while the spawn waits, want 1: a member admitted mid-round is one the "+
			"round's broadcast never reached", live)
	}

	in.Resume()

	// Claim 3.
	select {
	case err := <-invoked:
		if err != nil {
			t.Fatalf("after Resume, Invoke returned %v, want nil: the spawn waited and was then admitted, so the "+
				"host function returned no error", err)
		}
	case <-time.After(spawnWaitBound):
		dumpGoroutinesAtTheBound(t)
		t.Fatalf("Invoke did not return within %s of Resume: the spawn's wait was not released by it",
			spawnWaitBound)
	}

	// Claim 4.
	tid := ThreadID(spawned.Load())
	if tid == 0 {
		t.Fatal("SpawnFromHost returned tid 0 with no error, and 0 names no thread")
	}
	joined := make(chan error, 1)
	go func() { joined <- in.Join(tid) }()
	select {
	case err := <-joined:
		if err != nil {
			t.Errorf("Join(%d) = %v, want nil: the spawned thread's entry stores a word and returns", tid, err)
		}
	case <-time.After(spawnWaitBound):
		dumpGoroutinesAtTheBound(t)
		t.Fatalf("the spawned thread %d did not retire within %s", tid, spawnWaitBound)
	}
	if got := call(t, in, "read", I32(spawnBase)); got != spawnMark {
		t.Errorf("the word at %d is %d, want %d: the spawned thread did not run its entry with the argument the "+
			"host function passed", spawnBase, got, spawnMark)
	}
}
