// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/text"
)

// ADR 0180's witnesses. Each fixture is adapted from one of the suite's during-sync-call files: a callback task that
// resolves and then parks at its YIELD arm, and a sync-typed call made after it.

// yieldWakeWAT is during-sync-call-exclusive-resume.wast's first component. `arm` resolves with 1 and YIELDs until
// `sync-block` has published its Thread index; `ping-cb` then readies that Thread and EXITs, and `sync-block` returns 42.
const yieldWakeWAT = `(component
  (core module $Core
    (import "" "task.return" (func $task.return (param i32)))
    (import "" "thread.index" (func $thread.index (result i32)))
    (import "" "thread.suspend" (func $thread.suspend (result i32)))
    (import "" "thread.resume-later" (func $thread.resume-later (param i32)))
    (global $sync (mut i32) (i32.const 0xdead))
    (global $pinged (mut i32) (i32.const 0))
    (func (export "arm") (result i32)
      (call $task.return (i32.const 1))
      (i32.const 1 (; YIELD ;)))
    (func (export "ping-cb") (param i32 i32 i32) (result i32)
      (if (i32.eq (global.get $sync) (i32.const 0xdead))
        (then (return (i32.const 1 (; YIELD ;)))))
      (global.set $pinged (i32.const 1))
      (call $thread.resume-later (global.get $sync))
      (i32.const 0 (; EXIT ;)))
    (func (export "sync-block") (result i32)
      (global.set $sync (call $thread.index))
      (drop (call $thread.suspend))
      (if (i32.eqz (global.get $pinged)) (then unreachable))
      (i32.const 42)))
  (canon task.return (result u32) (core func $task.return))
  (canon thread.index (core func $thread.index))
  (canon thread.suspend (core func $thread.suspend))
  (canon thread.resume-later (core func $thread.resume-later))
  (core instance $core (instantiate $Core (with "" (instance
    (export "task.return" (func $task.return))
    (export "thread.index" (func $thread.index))
    (export "thread.suspend" (func $thread.suspend))
    (export "thread.resume-later" (func $thread.resume-later))))))
  (func (export "arm") async (result u32)
    (canon lift (core func $core "arm") async (callback (core func $core "ping-cb"))))
  (func (export "sync-block") (result u32)
    (canon lift (core func $core "sync-block"))))`

// yieldExitWAT is the same file's second component: `exit-cb` EXITs, waking no one, once `sync-block` is in progress,
// so the sync task's last candidate leaves and it traps.
const yieldExitWAT = `(component
  (core module $Core
    (import "" "task.return" (func $task.return (param i32)))
    (import "" "thread.suspend" (func $thread.suspend (result i32)))
    (global $in-sync (mut i32) (i32.const 0))
    (func (export "arm") (result i32)
      (call $task.return (i32.const 1))
      (i32.const 1 (; YIELD ;)))
    (func (export "exit-cb") (param i32 i32 i32) (result i32)
      (if (i32.eqz (global.get $in-sync)) (then (return (i32.const 1 (; YIELD ;)))))
      (i32.const 0 (; EXIT ;)))
    (func (export "sync-block")
      (global.set $in-sync (i32.const 1))
      (drop (call $thread.suspend))
      unreachable))
  (canon task.return (result u32) (core func $task.return))
  (canon thread.suspend (core func $thread.suspend))
  (core instance $core (instantiate $Core (with "" (instance
    (export "task.return" (func $task.return))
    (export "thread.suspend" (func $thread.suspend))))))
  (func (export "arm") async (result u32)
    (canon lift (core func $core "arm") async (callback (core func $core "exit-cb"))))
  (func (export "sync-block")
    (canon lift (core func $core "sync-block"))))`

// instantiateCMText encodes and instantiates a component with the lane's host. It returns the close, which runs
// once however often it is called, and at the test's end if it has not run.
func instantiateCMText(t *testing.T, name, wat string) (*Instantiated, func()) {
	t.Helper()
	b, err := text.EncodeComponent([]byte(wat))
	if err != nil {
		t.Fatalf("%s: encode: %v", name, err)
	}
	in, err := InstantiateWithHost(b, NewHost(io.Discard, io.Discard, strings.NewReader("")))
	if err != nil {
		t.Fatalf("%s: instantiate: %v", name, err)
	}
	var once sync.Once
	closeIt := func() { once.Do(func() { in.Close() }) }
	t.Cleanup(closeIt)
	return in, closeIt
}

// boundedCall is one call's outcome: its results and error, and whether it ended within syncCallWithin's bound.
type boundedCall struct {
	res   []canon.Value
	err   error
	ended bool
}

// syncCallWithin makes one call of export name on ctx and reports its outcome, which has not ended if d passed first.
func syncCallWithin(ctx context.Context, in *Instantiated, name string, d time.Duration) boundedCall {
	done := make(chan boundedCall, 1)
	go func() {
		r, e := in.CallValuesCtx(ctx, name)
		done <- boundedCall{res: r, err: e, ended: true}
	}()
	select {
	case o := <-done:
		return o
	case <-time.After(d):
		return boundedCall{}
	}
}

// wantBoundedU32 checks a call's outcome against one u32 result.
func wantBoundedU32(t *testing.T, what string, o boundedCall, want uint32) {
	t.Helper()
	switch {
	case !o.ended:
		t.Fatalf("%s: the call did not end", what)
	case o.err != nil:
		t.Fatalf("%s: the call failed: %v", what, o.err)
	case len(o.res) != 1:
		t.Fatalf("%s: got %d results, want 1", what, len(o.res))
	}
	if v, ok := o.res[0].U32(); !ok || v != want {
		t.Fatalf("%s: got %v, want u32 %d", what, o.res[0], want)
	}
}

// TestAnExclusiveCallIsAnsweredAtItsTasksResolution is ADR 0180's point 1: an exclusive call of `arm` returns its
// task.return's 1 while the task runs on at its YIELD arm, as wasmtime's `Func::call_async` returns. A public call
// of the same export is still answered at the task's exit (ADR 0136), so it has not returned, and Close ends it.
//
// NEUTER, run: run every async lift through runLiftTaskToResolution, and the exclusive call does not end.
func TestAnExclusiveCallIsAnsweredAtItsTasksResolution(t *testing.T) {
	in, _ := instantiateCMText(t, "exclusive", yieldWakeWAT)
	wantBoundedU32(t, "exclusive arm", syncCallWithin(WithExclusiveCall(context.Background()), in, "arm", 20*time.Second), 1)

	pub, closePub := instantiateCMText(t, "public", yieldWakeWAT)
	done := make(chan error, 1)
	go func() {
		_, err := pub.CallValuesCtx(context.Background(), "arm")
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("public arm: the call returned (%v) while its task runs on; ADR 0136 answers it at the exit", err)
	case <-time.After(300 * time.Millisecond):
	}
	closePub()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("public arm: Close did not end the call")
	}
}

// TestASyncTaskIsWokenByACallbackTaskAtItsYieldArm is ADR 0180's point 2: `sync-block` suspends while `arm`'s task
// is at its YIELD arm, the one candidate, so it parks rather than trapping, and `ping-cb` wakes it to return 42.
// When the candidate instead EXITs waking no one, the entry that left the arm re-judges, and the sync task traps as
// the reference's sync tail does.
//
// NEUTER, run: drop liftCandidate from the sync branch, and sync-block traps "cannot block a synchronous task".
// Drop the re-judgement (judgeKick), and the exit arm's sync-block does not end.
func TestASyncTaskIsWokenByACallbackTaskAtItsYieldArm(t *testing.T) {
	ctx := WithExclusiveCall(context.Background())
	in, _ := instantiateCMText(t, "wake", yieldWakeWAT)
	wantBoundedU32(t, "wake: arm", syncCallWithin(ctx, in, "arm", 20*time.Second), 1)
	wantBoundedU32(t, "wake: sync-block", syncCallWithin(ctx, in, "sync-block", 20*time.Second), 42)

	ex, _ := instantiateCMText(t, "exit", yieldExitWAT)
	wantBoundedU32(t, "exit: arm", syncCallWithin(ctx, ex, "arm", 20*time.Second), 1)
	o := syncCallWithin(ctx, ex, "sync-block", 20*time.Second)
	if !o.ended {
		t.Fatal("exit: sync-block did not end")
	}
	if o.err == nil || !strings.Contains(o.err.Error(), "cannot block a synchronous task before returning") {
		t.Fatalf("exit: got %v, want the sync tail's trap", o.err)
	}
}

// siblingWAT is during-sync-call-no-sibling-resume.wast's first composition, cut to what the rule needs. `run` is
// sync-typed: it arms 8 Threads in Sibling, each of whose bodies is `unreachable`, and then makes a sync call into
// Inner, which switches to a Thread of its own four times before returning 42. Sibling's Threads are ready
// throughout and must not run, because no tick runs while `run` is in progress.
const siblingWAT = `(component
  (component $Inner
    (core module $Table (table (export "tbl") 1 funcref))
    (core instance $table (instantiate $Table))
    (core module $Core
      (import "" "task.return" (func $task.return (param i32)))
      (import "" "thread.new-indirect" (func $thread.new-indirect (param i32 i32) (result i32)))
      (import "" "thread.suspend-then-resume" (func $thread.suspend-then-resume (param i32) (result i32)))
      (import "" "thread.resume-later" (func $thread.resume-later (param i32)))
      (import "" "thread.suspend" (func $thread.suspend (result i32)))
      (import "" "thread.index" (func $thread.index (result i32)))
      (import "" "tbl" (table $tbl 1 funcref))
      (global $x (mut i32) (i32.const 0xdead))
      (global $implicit (mut i32) (i32.const 0xdead))
      (func (export "never-cb") (param i32 i32 i32) (result i32) unreachable)
      (func $x-body (param i32)
        (local $r i32)
        (loop $rounds
          (call $thread.resume-later (global.get $implicit))
          (drop (call $thread.suspend))
          (local.set $r (i32.add (local.get $r) (i32.const 1)))
          (br_if $rounds (i32.lt_u (local.get $r) (i32.const 4))))
        unreachable)
      (elem (table $tbl) (i32.const 0) func $x-body)
      (func (export "setup") (result i32)
        (global.set $x (call $thread.new-indirect (i32.const 0) (i32.const 0)))
        (call $task.return (i32.const 1))
        (i32.const 0 (; EXIT ;)))
      (func (export "inner-block") (result i32)
        (local $r i32)
        (global.set $implicit (call $thread.index))
        (loop $rounds
          (drop (call $thread.suspend-then-resume (global.get $x)))
          (local.set $r (i32.add (local.get $r) (i32.const 1)))
          (br_if $rounds (i32.lt_u (local.get $r) (i32.const 4))))
        (i32.const 42)))
    (core type $ft (func (param i32)))
    (alias core export $table "tbl" (core table $tbl))
    (core func $thread.new-indirect (canon thread.new-indirect $ft (core table $tbl)))
    (canon task.return (result u32) (core func $task.return))
    (canon thread.suspend-then-resume (core func $thread.suspend-then-resume))
    (canon thread.resume-later (core func $thread.resume-later))
    (canon thread.suspend (core func $thread.suspend))
    (canon thread.index (core func $thread.index))
    (core instance $core (instantiate $Core (with "" (instance
      (export "task.return" (func $task.return))
      (export "thread.new-indirect" (func $thread.new-indirect))
      (export "thread.suspend-then-resume" (func $thread.suspend-then-resume))
      (export "thread.resume-later" (func $thread.resume-later))
      (export "thread.suspend" (func $thread.suspend))
      (export "thread.index" (func $thread.index))
      (export "tbl" (table $tbl))))))
    (func (export "setup") async (result u32)
      (canon lift (core func $core "setup") async (callback (core func $core "never-cb"))))
    (func (export "inner-block") (result u32)
      (canon lift (core func $core "inner-block"))))
  (component $Sibling
    (core module $Table (table (export "tbl") 1 funcref))
    (core instance $table (instantiate $Table))
    (core module $Core
      (import "" "thread.new-indirect" (func $thread.new-indirect (param i32 i32) (result i32)))
      (import "" "thread.resume-later" (func $thread.resume-later (param i32)))
      (import "" "tbl" (table $tbl 1 funcref))
      (func $body (param i32) unreachable)
      (elem (table $tbl) (i32.const 0) func $body)
      (func (export "arm") (param $n i32)
        (loop $again
          (call $thread.resume-later (call $thread.new-indirect (i32.const 0) (i32.const 0)))
          (local.set $n (i32.sub (local.get $n) (i32.const 1)))
          (br_if $again (i32.gt_u (local.get $n) (i32.const 0))))))
    (core type $ft (func (param i32)))
    (alias core export $table "tbl" (core table $tbl))
    (core func $thread.new-indirect (canon thread.new-indirect $ft (core table $tbl)))
    (canon thread.resume-later (core func $thread.resume-later))
    (core instance $core (instantiate $Core (with "" (instance
      (export "thread.new-indirect" (func $thread.new-indirect))
      (export "thread.resume-later" (func $thread.resume-later))
      (export "tbl" (table $tbl))))))
    (func (export "arm") (param "n" u32)
      (canon lift (core func $core "arm"))))
  (component $Driver
    (import "sibling" (instance $sibling (export "arm" (func (param "n" u32)))))
    (import "inner" (instance $inner (export "inner-block" (func (result u32)))))
    (core module $Core
      (import "" "arm" (func $arm (param i32)))
      (import "" "inner-block" (func $inner-block (result i32)))
      (func (export "run") (result i32)
        (call $arm (i32.const 8))
        (call $inner-block)))
    (canon lower (func $sibling "arm") (core func $arm))
    (canon lower (func $inner "inner-block") (core func $inner-block))
    (core instance $core (instantiate $Core (with "" (instance
      (export "arm" (func $arm))
      (export "inner-block" (func $inner-block))))))
    (func (export "run") (result u32)
      (canon lift (core func $core "run"))))
  (instance $inner (instantiate $Inner))
  (instance $sibling (instantiate $Sibling))
  (instance $driver (instantiate $Driver (with "sibling" (instance $sibling)) (with "inner" (instance $inner))))
  (func (export "setup") (alias export $inner "setup"))
  (func (export "run") (alias export $driver "run")))`

// TestAnExclusiveSyncCallHoldsAnotherInstancesTick is ADR 0180's point 3, #1640's rule: under an exclusive call, a
// kick of Sibling's scheduler is held while `run`'s sync-typed tasks are in progress, so none of Sibling's ready
// Threads runs before `run` returns 42. Twenty fresh stores, each of which must read 42.
//
// NEUTER, run: drop the hold from kick, and a share of the runs fail on the store's lock, an earlier trap's
// `unreachable`.
func TestAnExclusiveSyncCallHoldsAnotherInstancesTick(t *testing.T) {
	ctx := WithExclusiveCall(context.Background())
	for i := range 20 {
		in, closeIn := instantiateCMText(t, "sibling", siblingWAT)
		wantBoundedU32(t, "setup", syncCallWithin(ctx, in, "setup", 20*time.Second), 1)
		wantBoundedU32(t, fmt.Sprintf("run %d", i), syncCallWithin(ctx, in, "run", 20*time.Second), 42)
		closeIn()
	}
}
