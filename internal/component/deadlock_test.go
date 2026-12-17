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

	"github.com/scttfrdmn/burroughs/internal/text"
)

// callExclusiveWithin instantiates a component from its text with the lane's host and makes one exclusive call of
// its export f (WithExclusiveCall), under a hang guard, since a store the judgement cannot see as deadlocked hangs.
func callExclusiveWithin(t *testing.T, name, wat string) error {
	t.Helper()
	b, err := text.EncodeComponent([]byte(wat))
	if err != nil {
		t.Fatalf("%s: encode: %v", name, err)
	}
	in, err := InstantiateWithHost(b, NewHost(io.Discard, io.Discard, strings.NewReader("")))
	if err != nil {
		t.Fatalf("%s: instantiate: %v", name, err)
	}
	t.Cleanup(func() { in.Close() })
	done := make(chan error, 1)
	go func() {
		_, err := in.CallValuesCtx(WithExclusiveCall(context.Background()), "f")
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(20 * time.Second):
		t.Fatalf("%s: the exclusive call did not end within 20s", name)
		return nil
	}
}

// stackfulWaitWAT is #1303's unwakeable-wait (ADR 0128) exported as f: an async-typed, plainly lifted function
// waits in the stackful `waitable-set.wait` on a set that is empty, or that holds an async-lowered wait-for(10ms),
// which a host timer resolves (unwakeable-wait-woken's control).
const stackfulWaitWAT = `(component
  (import "wasi:clocks/monotonic-clock@0.3.0" (instance $mc
    (export "wait-for" (func async (param "how-long" u64)))))
  (alias export $mc "wait-for" (func $wf))
  (core module $memmod (memory (export "m") 1 1))
  (core instance $memi (instantiate $memmod))
  (alias core export $memi "m" (core memory $cm))
  (core func $wfl (canon lower (func $wf) async))
  (core func $wsnew (canon waitable-set.new))
  (core func $wsjoin (canon waitable.join))
  (core func $wswait (canon waitable-set.wait (memory $cm)))
  (core module $runmod
    (import "" "wf" (func $wf (param i64) (result i32)))
    (import "" "wsnew" (func $wsnew (result i32)))
    (import "" "wsjoin" (func $wsjoin (param i32 i32)))
    (import "" "wswait" (func $wswait (param i32 i32) (result i32)))
    (func (export "f") (local $set i32)
      (local.set $set (call $wsnew))
      %s
      (drop (call $wswait (local.get $set) (i32.const 8)))))
  (core instance $runi (instantiate $runmod
    (with "" (instance (export "wf" (func $wfl)) (export "wsnew" (func $wsnew)) (export "wsjoin" (func $wsjoin))
                       (export "wswait" (func $wswait))))))
  (func (export "f") async (canon lift (core func $runi "f"))))`

// joinTimer is stackfulWaitWAT's body for the control: wait-for(10ms) cannot resolve inline, so the lower returns
// STARTED with the subtask's index above the low four bits, and the subtask joins the set.
const joinTimer = `(call $wsjoin (i32.shr_u (call $wf (i64.const 10000000)) (i32.const 4)) (local.get $set))`

// TestAnExclusiveCallThatCannotProgressTrapsDeadlock is ADR 0178's verdict at its two ends: a call whose only wait
// nothing in the store or the host can wake traps with wasmtime's text, and the same wait holding a pending host
// timer is not judged and ends when the timer fires. wasmtime 49.0.3's `wast` traps the first (its `Func::call_async`
// traps on idle) and returns from the second.
//
// NEUTER, run: drop the held path's ask in `suspending`, and the empty arm misses its bound. Drop both
// hostWaitPendingLocked's test from atRest and hostPeerLocked's subtask arm (G3), and the timer arm traps "deadlock
// detected". Either alone is silent: each sees the pending timer.
func TestAnExclusiveCallThatCannotProgressTrapsDeadlock(t *testing.T) {
	err := callExclusiveWithin(t, "empty set", fmt.Sprintf(stackfulWaitWAT, ""))
	if err == nil || !strings.Contains(err.Error(), errDeadlock) {
		t.Errorf("empty set: got %v, want the %q trap", err, errDeadlock)
	}
	if err := callExclusiveWithin(t, "pending timer", fmt.Sprintf(stackfulWaitWAT, joinTimer)); err != nil {
		t.Errorf("pending timer: got %v, want the call to return once its timer fires", err)
	}
}

// parksLastWAT is deadlock.wast:73's pair with the callee's park moved after the caller's wait: $C's f YIELDs
// first, so $D's stackful wait on the subtask comes to rest while $C's task is still runnable, and $C's callback
// then WAITs on an empty set. The store's last actor to come to rest is the callback's park.
const parksLastWAT = `(component
  (component $C
    (core module $Memory (memory (export "mem") 1))
    (core instance $memory (instantiate $Memory))
    (core module $CM
      (import "" "mem" (memory 1))
      (import "" "waitable-set.new" (func $waitable-set.new (result i32)))
      (func (export "f") (result i32) (i32.const 1 (; YIELD ;)))
      (func (export "cb") (param i32 i32 i32) (result i32)
        (i32.or (i32.const 2 (; WAIT ;)) (i32.shl (call $waitable-set.new) (i32.const 4)))))
    (canon waitable-set.new (core func $waitable-set.new))
    (core instance $cm (instantiate $CM (with "" (instance
      (export "mem" (memory $memory "mem"))
      (export "waitable-set.new" (func $waitable-set.new))))))
    (func (export "f") async (result u32) (canon lift
      (core func $cm "f") async (memory (core memory $memory "mem")) (callback (core func $cm "cb")))))
  (component $D
    (import "f" (func $f async (result u32)))
    (core module $Memory (memory (export "mem") 1))
    (core instance $memory (instantiate $Memory))
    (core module $DM
      (import "" "mem" (memory 1))
      (import "" "waitable.join" (func $waitable.join (param i32 i32)))
      (import "" "waitable-set.new" (func $waitable-set.new (result i32)))
      (import "" "waitable-set.wait" (func $waitable-set.wait (param i32 i32) (result i32)))
      (import "" "f" (func $f (param i32) (result i32)))
      (func (export "g") (result i32)
        (local $ws i32)
        (local.set $ws (call $waitable-set.new))
        (call $waitable.join (i32.shr_u (call $f (i32.const 0)) (i32.const 4)) (local.get $ws))
        (drop (call $waitable-set.wait (local.get $ws) (i32.const 0)))
        unreachable))
    (canon waitable.join (core func $waitable.join))
    (canon waitable-set.new (core func $waitable-set.new))
    (canon waitable-set.wait (memory (core memory $memory "mem")) (core func $waitable-set.wait))
    (canon lower (func $f) async (memory (core memory $memory "mem")) (core func $f'))
    (core instance $dm (instantiate $DM (with "" (instance
      (export "mem" (memory $memory "mem"))
      (export "waitable.join" (func $waitable.join))
      (export "waitable-set.new" (func $waitable-set.new))
      (export "waitable-set.wait" (func $waitable-set.wait))
      (export "f" (func $f'))))))
    (func (export "f") async (result u32) (canon lift (core func $dm "g"))))
  (instance $c (instantiate $C))
  (instance $d (instantiate $D (with "f" (func $c "f"))))
  (func (export "f") (alias export $d "f")))`

// TestADeadlockWhoseLastRestIsACallbackParkTraps is the judgement asked from the callback park, where the store's
// last actor to come to rest is a callback task's WAIT rather than a stackful wait.
func TestADeadlockWhoseLastRestIsACallbackParkTraps(t *testing.T) {
	err := callExclusiveWithin(t, "parks last", parksLastWAT)
	if err == nil || !strings.Contains(err.Error(), errDeadlock) {
		t.Errorf("got %v, want the %q trap", err, errDeadlock)
	}
}

// takenParkWAT is reentrance.wast:346's last step at its smallest: $D's callback task f calls $C's c, which YIELDs
// first, so the lower answers STARTED, and f WAITs on the subtask. c's callback then returns, which wakes f's park,
// and its teardown's resolveEnd asks the judgement while f's park is delivering.
const takenParkWAT = `(component
  (component $C
    (canon task.return (core func $task.return))
    (core module $CM
      (import "" "task.return" (func $task.return))
      (func (export "c") (result i32) (i32.const 1 (; YIELD ;)))
      (func (export "cb") (param i32 i32 i32) (result i32)
        (call $task.return)
        (i32.const 0 (; EXIT ;))))
    (core instance $cm (instantiate $CM (with "" (instance (export "task.return" (func $task.return))))))
    (func (export "c") async (canon lift (core func $cm "c") async (callback (core func $cm "cb")))))
  (component $D
    (import "c" (func $c async))
    (canon lower (func $c) async (core func $c'))
    (canon task.return (core func $task.return))
    (canon waitable-set.new (core func $wsnew))
    (canon waitable.join (core func $wsjoin))
    (canon subtask.drop (core func $sdrop))
    (core module $DM
      (import "" "c" (func $c (result i32)))
      (import "" "task.return" (func $task.return))
      (import "" "wsnew" (func $wsnew (result i32)))
      (import "" "wsjoin" (func $wsjoin (param i32 i32)))
      (import "" "sdrop" (func $sdrop (param i32)))
      (func (export "f") (result i32) (local $r i32) (local $ws i32)
        (local.set $r (call $c))
        (if (i32.ne (i32.and (local.get $r) (i32.const 0xf)) (i32.const 1 (; STARTED ;))) (then unreachable))
        (local.set $ws (call $wsnew))
        (call $wsjoin (i32.shr_u (local.get $r) (i32.const 4)) (local.get $ws))
        (i32.or (i32.const 2 (; WAIT ;)) (i32.shl (local.get $ws) (i32.const 4))))
      (func (export "cb") (param $code i32) (param $i i32) (param $p i32) (result i32)
        (if (i32.ne (local.get $code) (i32.const 1 (; SUBTASK ;))) (then unreachable))
        (if (i32.ne (local.get $p) (i32.const 2 (; RETURNED ;))) (then unreachable))
        (call $sdrop (local.get $i))
        (call $task.return)
        (i32.const 0 (; EXIT ;))))
    (core instance $dm (instantiate $DM (with "" (instance
      (export "c" (func $c')) (export "task.return" (func $task.return))
      (export "wsnew" (func $wsnew)) (export "wsjoin" (func $wsjoin)) (export "sdrop" (func $sdrop))))))
    (func (export "f") async (canon lift (core func $dm "f") async (callback (core func $dm "cb")))))
  (instance $c (instantiate $C))
  (instance $d (instantiate $D (with "c" (func $c "c"))))
  (func (export "f") (alias export $d "f")))`

// TestATakenParkIsNotAtRest is #1702's A6c repair of ADR 0178's park mark: a callback park that has taken its event
// is about to run, so a judgement asked before its deferred cleanup must not read it as at rest. The seam
// afterParkTake holds that window open, and beforeResolveEnd delays c's ask into it: unheld, the ask comes first,
// while the event is still pending. The call returns.
func TestATakenParkIsNotAtRest(t *testing.T) {
	window := func() { time.Sleep(300 * time.Millisecond) }
	ask := func() { time.Sleep(100 * time.Millisecond) }
	afterParkTake.Store(&window)
	beforeResolveEnd.Store(&ask)
	t.Cleanup(func() {
		afterParkTake.Store(nil)
		beforeResolveEnd.Store(nil)
	})
	for i := range 5 {
		if err := callExclusiveWithin(t, "taken park", takenParkWAT); err != nil {
			t.Errorf("run %d: got %v, want the call to return", i, err)
		}
	}
}

// TestAJudgementWhoseLastCallEndsInsideItIsWithheld is grave #1728: a call that ends inside a judgement leaves a store
// with no call in flight, which the judgement must not lock. The seam afterDeadlockGate ends an exclusive call there,
// once the gate has passed it. The store has no instance, so both scans find it at rest, and only the generation and
// the count can withhold the verdict.
//
// What #1727's Windows job reached was a non-exclusive call ending between the gate's two reads of the count, a
// window no seam can hold open. The gate now reads the count once, and after the generation, which closes both.
func TestAJudgementWhoseLastCallEndsInsideItIsWithheld(t *testing.T) {
	l := newStoreLock()
	_, end := l.beginCall(WithExclusiveCall(context.Background()))
	var once sync.Once
	hook := func() { once.Do(end) }
	afterDeadlockGate.Store(&hook)
	t.Cleanup(func() { afterDeadlockGate.Store(nil) })
	l.judgeDeadlock()
	if err := l.locked(); err != nil {
		t.Fatalf("the store was locked with no call in flight: %v", err)
	}
	if n := l.calls.Load(); n != 0 {
		t.Fatalf("the seam did not end the call: %d in flight", n)
	}
}
