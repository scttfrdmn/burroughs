// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// The engine half of ADR 0152 (#657): `JoinContext`, `Threads`, the Join/Close race and the id written under the
// lock its readers take. Every wait here is on a place, a guest word or a seam, and the bound on each is a hang
// guard that names the step it never reached.

// joinGuard bounds each wait in these witnesses: a hang guard, not a measurement.
const joinGuard = 30 * time.Second

// heldThread spawns `spawnModule`'s gated entry and waits until it is inside its loop. Its cleanup closes the
// instance, which ends the loop at its next back-edge (T-5.4), so a failing arm leaves no thread spinning into the
// next test.
func heldThread(t *testing.T) (*Instance, ThreadID) {
	t.Helper()
	in := spawnModule(t)
	tid, err := in.Spawn(exportedFuncIndex(t, in, "entry"), spawnBase, 0)
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	t.Cleanup(func() { _ = in.Close() }) // the arms that close assert their own Close; a second one is nil
	awaitGuestWord(t, in, spawnArrived, 1)
	return in, tid
}

// joiningCount reads `world.joining`'s size under the lock that owns it.
func joiningCount(in *Instance) int {
	in.world.mu.Lock()
	defer in.world.mu.Unlock()
	return len(in.world.joining)
}

// TestAJoinWaitingWhenCloseEndsItsThreadAnswersThatThreadsStatus is ADR 0152's repair of the Join/Close race.
//
// **The defect.** `retire` writes a thread's record and releases `Close`'s quiescence wait before the thread's
// `done` closes, so `Close` could drop every record before a joiner woken by `done` read its own. The joiner then
// answered `ErrUnknownThread`, *"taken by a concurrent join"*, about a join that never happened.
//
// **The places.** `joinWaitsForTest` fires once the join has registered and is about to wait, which is where the
// test calls `Close`, and again once `done` has closed, where the test holds the joiner until `Close` has returned.
// So the joiner's read comes after `Close`'s drop on every run: the ordering that lost the record is the one
// arranged, not the one hoped for.
//
// NEUTER, run (2026-12-03, darwin/arm64): `world.dropRecordsLocked` sets `w.exited = nil` regardless of `joining`,
// and this fails with "Join returned burroughs: no terminal status for this thread: thread 2 terminated, and its
// status was taken by a concurrent join".
func TestAJoinWaitingWhenCloseEndsItsThreadAnswersThatThreadsStatus(t *testing.T) {
	in, tid := heldThread(t)

	waiting := make(chan struct{}, 1)
	release := make(chan struct{})
	seam := func(woken bool) {
		if !woken {
			select {
			case waiting <- struct{}{}:
			default:
			}
			return
		}
		<-release
	}
	joinWaitsForTest.Store(&seam)
	t.Cleanup(func() { joinWaitsForTest.Store(nil) })

	joined := make(chan error, 1)
	go func() { joined <- in.Join(tid) }()
	select {
	case <-waiting:
	case err := <-joined:
		t.Fatalf("Join(%d) returned %v before it waited: the thread is held in its gated loop", tid, err)
	case <-time.After(joinGuard):
		t.Fatalf("Join(%d) never reached its wait within %s", tid, joinGuard)
	}

	if err := in.Close(); err != nil {
		t.Fatalf("Close = %v, want nil: the held thread polls at every back-edge", err)
	}
	close(release)

	var err error
	select {
	case err = <-joined:
	case <-time.After(joinGuard):
		t.Fatalf("Join(%d) had not returned %s after Close returned and its seam was released", tid, joinGuard)
	}
	if !errors.Is(err, ErrTerminated) {
		t.Errorf("Join returned %v, want ErrTerminated: the join was waiting when Close ended its thread, so it is "+
			"owed that thread's own status (ADR 0152)", err)
	}
	if _, exited := liveAndExited(in); exited != 0 {
		t.Errorf("%d record(s) remain after the waiting join consumed its own, want 0 (contract §2 T-5.2)", exited)
	}
	if n := joiningCount(in); n != 0 {
		t.Errorf("world.joining holds %d tid(s) after the only join returned, want 0", n)
	}
	if err := in.Join(tid); !errors.Is(err, ErrUnknownThread) {
		t.Errorf("a Join after Close returned %v, want ErrUnknownThread: the record was consumed", err)
	}
}

// TestJoinContextReturnsWhenItsContextEnds is the bounded join ADR 0152 adds: a join whose context is done before
// its thread ends returns the context's error, and consumes nothing, so a later join still answers.
//
// The thread is held in its gated loop, so it cannot end while the cancelled join runs: the only way that join can
// return is through its context.
//
// NEUTER, run (2026-12-03, darwin/arm64): the wait as a bare `<-found.done`, and this fails with "JoinContext did not
// return when its context was cancelled: 30s passed with its thread held".
func TestJoinContextReturnsWhenItsContextEnds(t *testing.T) {
	in, tid := heldThread(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	joined := make(chan error, 1)
	go func() { joined <- in.JoinContext(ctx, tid) }()
	select {
	case err := <-joined:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("JoinContext with a cancelled context returned %v, want context.Canceled", err)
		}
	case <-time.After(joinGuard):
		t.Fatalf("JoinContext did not return when its context was cancelled: %s passed with its thread held", joinGuard)
	}
	if n := joiningCount(in); n != 0 {
		t.Errorf("world.joining holds %d tid(s) after the abandoned join returned, want 0", n)
	}

	callVoid(t, in, "store", I32(spawnGate), I32(1))
	if err := in.Join(tid); err != nil {
		t.Errorf("a Join after the abandoned one returned %v, want nil: an abandoned join takes nothing", err)
	}
}

// TestThreadsNamesTheGuestsThreadsAndNoIDBeingWritten is `Threads` (ADR 0152): the threads a join can still answer
// for, in spawn order, never the instance's own, and none after `Close`.
//
// **It also lists while another goroutine spawns**, because that is what an embedder does, and it is what found
// the race: `newThread` assigned `t.id` after `world.admit` had added the thread to `live` and released the lock,
// so a reader under `world.mu` read a field being written. The loop's tid-0 assertion is the plain run's only
// chance at it, and a slim one; `-race` is the witness.
//
// NEUTER, run (2026-12-03, darwin/arm64): the id assigned in `newThread` after the admission, as before. Under
// -race this fails with "race detected during execution of test", naming the previous write in `newThread` and the
// read in `Threads`. A plain run passed 20 of 20 under the same neuter.
func TestThreadsNamesTheGuestsThreadsAndNoIDBeingWritten(t *testing.T) {
	const spawns = 50

	in := t5OpenGateModule(t)
	entry := exportedFuncIndex(t, in, "entry")
	if got := in.Threads(); len(got) != 0 {
		t.Fatalf("Threads before any spawn = %v, want none: the instance's own thread is not one its guest started", got)
	}

	type result struct {
		ids []ThreadID
		err error
	}
	spawned := make(chan result, 1)
	go func() {
		var r result
		for range spawns {
			tid, err := in.Spawn(entry, spawnBase, 0)
			if err != nil {
				r.err = err
				break
			}
			r.ids = append(r.ids, tid)
		}
		spawned <- r
	}()
	var r result
	for done := false; !done; {
		for _, id := range in.Threads() {
			if id == 0 {
				t.Fatalf("Threads named tid 0, which names no thread: it read an id before the spawn wrote it")
			}
		}
		select {
		case r = <-spawned:
			done = true
		default:
		}
	}
	if r.err != nil {
		t.Fatalf("Spawn: %v", r.err)
	}

	awaitRetired(t, in, r.ids)
	if got := in.Threads(); !slices.Equal(got, r.ids) {
		t.Fatalf("Threads after %d spawns that all exited = %v, want them in spawn order: %v", spawns, got, r.ids)
	}
	if slices.Contains(r.ids, in.host.id) {
		t.Fatalf("a spawn was handed the instance's own tid %d", in.host.id)
	}
	if err := in.Join(r.ids[0]); err != nil {
		t.Fatalf("Join(%d): %v", r.ids[0], err)
	}
	if got := in.Threads(); !slices.Equal(got, r.ids[1:]) {
		t.Errorf("Threads after joining %d = %v, want the rest: %v", r.ids[0], got, r.ids[1:])
	}
	if err := in.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := in.Threads(); len(got) != 0 {
		t.Errorf("Threads after Close = %v, want none: Close drops every status no join is waiting for (T-5.2)", got)
	}
}
