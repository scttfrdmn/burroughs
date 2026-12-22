// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/text"
)

// instantiateWithin instantiates a component from its text under a hang guard, since the defect a start
// function's wait had was a wait that never ended.
func instantiateWithin(t *testing.T, name, wat string) error {
	t.Helper()
	b, err := text.EncodeComponent([]byte(wat))
	if err != nil {
		t.Fatalf("%s: encode: %v", name, err)
	}
	done := make(chan error, 1)
	go func() {
		in, err := Instantiate(b)
		if in != nil {
			in.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(20 * time.Second):
		t.Fatalf("%s: instantiation did not end within 20s", name)
		return nil
	}
}

// startWaitWAT is dont-block-start.wast:3's component with its wait's set chosen: a core start function waits on
// a waitable set, the empty one the suite's row uses, or one holding a stream's writable end whose write the
// start has already seen dropped, so the wait has an event to take.
const startWaitWAT = `(component
  (type $s (stream u8))
  (core module $Memory (memory (export "mem") 1))
  (core instance $memory (instantiate $Memory))
  (core module $M
    (import "" "mem" (memory 1))
    (import "" "waitable-set.new" (func $waitable-set.new (result i32)))
    (import "" "waitable-set.wait" (func $waitable-set.wait (param i32 i32) (result i32)))
    (import "" "waitable.join" (func $waitable.join (param i32 i32)))
    (import "" "stream.new" (func $stream.new (result i64)))
    (import "" "stream.write" (func $stream.write (param i32 i32 i32) (result i32)))
    (import "" "stream.drop-readable" (func $stream.drop-readable (param i32)))
    (func $start
      (local $set i32) (local $ends i64) (local $w i32)
      (local.set $set (call $waitable-set.new))
      %s
      (drop (call $waitable-set.wait (local.get $set) (i32.const 16))))
    (start $start))
  (canon waitable-set.new (core func $waitable-set.new))
  (canon waitable-set.wait (memory $memory "mem") (core func $waitable-set.wait))
  (canon waitable.join (core func $waitable.join))
  (canon stream.new $s (core func $stream.new))
  (canon stream.write $s async (memory $memory "mem") (core func $stream.write))
  (canon stream.drop-readable $s (core func $stream.drop-readable))
  (core instance $m (instantiate $M (with "" (instance
    (export "mem" (memory $memory "mem"))
    (export "waitable-set.new" (func $waitable-set.new))
    (export "waitable-set.wait" (func $waitable-set.wait))
    (export "waitable.join" (func $waitable.join))
    (export "stream.new" (func $stream.new))
    (export "stream.write" (func $stream.write))
    (export "stream.drop-readable" (func $stream.drop-readable)))))))`

// readyMember is the start's body for the control: a stream whose readable end is dropped while an async write
// is pending, so the writable end, joined to the set, has the write's DROPPED event ready before the wait.
const readyMember = `(local.set $ends (call $stream.new))
      (local.set $w (i32.wrap_i64 (i64.shr_u (local.get $ends) (i64.const 32))))
      (drop (call $stream.write (local.get $w) (i32.const 0) (i32.const 1)))
      (call $stream.drop-readable (i32.wrap_i64 (local.get $ends)))
      (call $waitable.join (local.get $w) (local.get $set))`

// TestAStartFunctionsWaitOnAnEmptySetTraps is A3's witness for dont-block-start.wast:3 (#1637): a core start
// function's wait is judged as a sync-typed task's (startWaitTrap). On the empty set it traps with the reference's
// sync-tail text, as wasmtime 49.0.3 does, where it used to wait forever. The control waits on a set whose member
// already has an event, which both oracles' sync tail admits, and must instantiate.
func TestAStartFunctionsWaitOnAnEmptySetTraps(t *testing.T) {
	err := instantiateWithin(t, "the empty set", strings.Replace(startWaitWAT, "%s", "", 1))
	if err == nil || !strings.Contains(err.Error(), "cannot block a synchronous task before returning") {
		t.Errorf("the empty set: %v; want the sync tail's trap", err)
	}
	if err := instantiateWithin(t, "a ready member", strings.Replace(startWaitWAT, "%s", readyMember, 1)); err != nil {
		t.Errorf("a ready member: %v; want the wait to take its event and the component to instantiate", err)
	}
}

// TestAStartFunctionsRefusalFailsInstantiation is A3's witness (#1637): a core start function's call of a lowered
// import that the bind refuses by name fails the instantiation by name. The refusal used to be dropped on the core
// instance's Deferred, which nothing read, and the component instantiated as though its start had run. The refused
// call was a sync lower of an async lift, dont-block-start.wast:24's, until ADR 0192 ran that form, so it is now
// one whose result is a stream, which no cross-component lower of an async lift carries (#1746).
func TestAStartFunctionsRefusalFailsInstantiation(t *testing.T) {
	const wat = `(component
  (component $C
    (type $s (stream u8))
    (core module $M
      (func (export "f") (result i32) unreachable)
      (func (export "f_cb") (param i32 i32 i32) (result i32) unreachable))
    (core instance $i (instantiate $M))
    (func (export "f") async (result $s) (canon lift (core func $i "f") async (callback (core func $i "f_cb")))))
  (component $D
    (type $s (stream u8))
    (import "f" (func $f async (result $s)))
    (core module $M
      (import "" "f" (func $f (result i32)))
      (func $start (drop (call $f)))
      (start $start))
    (canon lower (func $f) (core func $f'))
    (core instance $m (instantiate $M (with "" (instance (export "f" (func $f')))))))
  (instance $c (instantiate $C))
  (instance $d (instantiate $D (with "f" (func $c "f")))))`
	err := instantiateWithin(t, "a refused start", wat)
	if !errors.Is(err, ErrUnsupportedForm) || !strings.Contains(err.Error(), "#1746") {
		t.Errorf("%v; want the sync lower's refusal to fail instantiation", err)
	}
}

// TestAStartFunctionsSyncCallOfABlockingAsyncLiftTraps is dont-block-start.wast:24's witness since ADR 0192. A core
// start function sync-lowers a sibling's async lift, whose first segment waits on an empty waitable set. The start
// waits for the callee's resolution as a sync-typed task's code does, so its sync tail judges the wait, finds no
// candidate, and traps with the reference's text, as wasmtime 49.0.3 does. The control's callee returns in its
// first segment, so the start never waits and the component instantiates.
func TestAStartFunctionsSyncCallOfABlockingAsyncLiftTraps(t *testing.T) {
	const wat = `(component
  (component $C
    (core module $Memory (memory (export "mem") 1))
    (core instance $memory (instantiate $Memory))
    (core module $M
      (import "" "waitable-set.new" (func $waitable-set.new (result i32)))
      (import "" "waitable-set.wait" (func $waitable-set.wait (param i32 i32) (result i32)))
      (import "" "task.return" (func $task.return))
      (func (export "f") (result i32)
        %s)
      (func (export "f_cb") (param i32 i32 i32) (result i32) unreachable))
    (canon waitable-set.new (core func $waitable-set.new))
    (canon waitable-set.wait (memory (core memory $memory "mem")) (core func $waitable-set.wait))
    (canon task.return (core func $task.return))
    (core instance $i (instantiate $M (with "" (instance
      (export "waitable-set.new" (func $waitable-set.new))
      (export "waitable-set.wait" (func $waitable-set.wait))
      (export "task.return" (func $task.return))))))
    (func (export "f") async (canon lift (core func $i "f") async (callback (core func $i "f_cb")))))
  (component $D
    (import "f" (func $f async))
    (core module $M
      (import "" "f" (func $f))
      (func $start (call $f))
      (start $start))
    (canon lower (func $f) (core func $f'))
    (core instance $m (instantiate $M (with "" (instance (export "f" (func $f')))))))
  (instance $c (instantiate $C))
  (instance $d (instantiate $D (with "f" (func $c "f")))))`
	const waits = `(drop (call $waitable-set.wait (call $waitable-set.new) (i32.const 0)))
        unreachable`
	const returns = `(call $task.return)
        (i32.const 0)`
	err := instantiateWithin(t, "a start that waits", strings.Replace(wat, "%s", waits, 1))
	if err == nil || !strings.Contains(err.Error(), "cannot block a synchronous task before returning") {
		t.Errorf("a start that waits: %v; want the sync tail's trap", err)
	}
	if err := instantiateWithin(t, "a callee that returns", strings.Replace(wat, "%s", returns, 1)); err != nil {
		t.Errorf("a callee that returns: %v; want the start to run and the component to instantiate", err)
	}
}
