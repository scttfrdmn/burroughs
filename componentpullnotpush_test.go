// Copyright 2026 Scott Friedman.
// SPDX-License-Identifier: Apache-2.0

package burroughs

import (
	"context"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/text"
)

// pullNotPushComponent's `run` is an async (callback) lift whose guest records every entry into its code and checks
// each callback entry against its own last return. `$pending` is set just before the guest returns WAIT or YIELD,
// and cleared by the next entry. A callback entered while it is clear is an entry the guest did not ask for: the
// push R-2 forbids. It is counted in `$violations`, not trapped on, so a forged entry is read as a number.
//
// `$trace` is the entries in order, one hex digit each: f for the export call, else the callback's event code. The
// run is:
//   - the call: arm a one-byte stream read (BLOCKED), join its end to a set, write the byte, and return WAIT on the
//     set;
//   - the callback with STREAM_READ (2): return YIELD;
//   - the callback with NONE (0): task.return 42, and return EXIT.
//
// So the trace is 0xf20, with three entries and no violation.
const pullNotPushComponent = `(component
  (type $S (stream u8))
  (core module $mm (memory (export "m") 1))
  (core instance $mi (instantiate $mm))
  (alias core export $mi "m" (core memory $m))
  (canon waitable-set.new (core func $ws.new))
  (canon waitable.join (core func $join))
  (canon stream.new $S (core func $s.new))
  (canon stream.read $S async (memory $m) (core func $s.read))
  (canon stream.write $S async (memory $m) (core func $s.write))
  (canon task.return (result u32) (core func $task.return))
  (core module $M
    (import "" "m" (memory 1))
    (import "" "ws.new" (func $ws.new (result i32)))
    (import "" "join" (func $join (param i32 i32)))
    (import "" "s.new" (func $s.new (result i64)))
    (import "" "s.read" (func $s.read (param i32 i32 i32) (result i32)))
    (import "" "s.write" (func $s.write (param i32 i32 i32) (result i32)))
    (import "" "task.return" (func $task.return (param i32)))
    (global $pending (mut i32) (i32.const 0))
    (global $entries (mut i32) (i32.const 0))
    (global $violations (mut i32) (i32.const 0))
    (global $trace (mut i32) (i32.const 0))
    (global $step (mut i32) (i32.const 0))
    (global $r (mut i32) (i32.const 0))
    (func $enter (param $digit i32)
      (global.set $entries (i32.add (global.get $entries) (i32.const 1)))
      (global.set $trace (i32.or (i32.shl (global.get $trace) (i32.const 4)) (local.get $digit))))
    (func (export "run") (result i32)
      (local $set i32) (local $s i64) (local $w i32)
      (call $enter (i32.const 0xf))
      (global.set $pending (i32.const 0))
      (local.set $set (call $ws.new))
      (local.set $s (call $s.new))
      (global.set $r (i32.wrap_i64 (local.get $s)))
      (local.set $w (i32.wrap_i64 (i64.shr_u (local.get $s) (i64.const 32))))
      ;; BLOCKED is -1: nothing is written yet.
      (if (i32.ne (call $s.read (global.get $r) (i32.const 16) (i32.const 1)) (i32.const -1)) (then unreachable))
      (call $join (global.get $r) (local.get $set))
      (i32.store8 (i32.const 8) (i32.const 0x5a))
      (drop (call $s.write (local.get $w) (i32.const 8) (i32.const 1)))
      (global.set $pending (i32.const 1))
      (i32.or (i32.shl (local.get $set) (i32.const 4)) (i32.const 2)))
    (func (export "cb") (param $code i32) (param i32 i32) (result i32)
      (call $enter (local.get $code))
      (if (i32.eqz (global.get $pending))
        (then (global.set $violations (i32.add (global.get $violations) (i32.const 1)))))
      (global.set $pending (i32.const 0))
      (global.set $step (i32.add (global.get $step) (i32.const 1)))
      (if (i32.eq (global.get $step) (i32.const 1))
        (then
          (call $join (global.get $r) (i32.const 0))
          (global.set $pending (i32.const 1))
          (return (i32.const 1))))
      (if (i32.eq (global.get $step) (i32.const 2))
        (then (call $task.return (i32.const 42))))
      (i32.const 0))
    (func (export "entries") (result i32) (global.get $entries))
    (func (export "violations") (result i32) (global.get $violations))
    (func (export "trace") (result i32) (global.get $trace))
  )
  (core instance $c (instantiate $M (with "" (instance
    (export "m" (memory $m))
    (export "ws.new" (func $ws.new))
    (export "join" (func $join))
    (export "s.new" (func $s.new))
    (export "s.read" (func $s.read))
    (export "s.write" (func $s.write))
    (export "task.return" (func $task.return))
  ))))
  (func (export "run") async (result u32) (canon lift (core func $c "run") async (callback (core func $c "cb"))))
  (func (export "entries") (result u32) (canon lift (core func $c "entries")))
  (func (export "violations") (result u32) (canon lift (core func $c "violations")))
  (func (export "trace") (result u32) (canon lift (core func $c "trace")))
)`

// TestComponentEveryEntryIsACallOrACallbackAfterWaitOrYield is contract §6 R-2, pull never push, on the public path
// (X1b, #1612), as R-5's appended reading interprets it: *"A stackless (callback) async lift's callback is invoked
// only after the guest's previous call returned WAIT naming a waitable set, or YIELD."* The guest records every entry
// into its code and counts any callback it did not ask for. The test reads the record through the guest's own
// exports: three entries, in the order f (the call), 2 (STREAM_READ, after WAIT), 0 (NONE, after YIELD), and no
// violation.
//
// **What is not an entry this asks about.** A host also enters guest code for the call's own protocol: a start
// function, `cabi_realloc`, `post-return`, a resource destructor. None delivers readiness, so none is a push, and
// this component has none.
//
// NEUTER THIS by forging one push in the callback loop's EXIT arm (internal/component's runLiftTask): enter
// the callback once more with NONE before the task finishes. Run: the guest counted one violation, with four
// entries and trace 0xf200.
func TestComponentEveryEntryIsACallOrACallbackAfterWaitOrYield(t *testing.T) {
	wasm, err := text.EncodeComponent([]byte(pullNotPushComponent))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	comp, err := LoadComponent(wasm)
	if err != nil {
		t.Fatalf("LoadComponent: %v", err)
	}
	defer func() { _ = comp.Close() }()
	call := func(name string) uint32 {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		res, err := comp.Call(ctx, name)
		v, ok := firstU32(res)
		if err != nil || !ok {
			t.Fatalf("%s: %v, %v; want one u32", name, res, err)
		}
		return v
	}
	if got := call("run"); got != 42 {
		t.Fatalf("run = %d, want 42", got)
	}
	entries, violations, trace := call("entries"), call("violations"), call("trace")
	if violations != 0 {
		t.Errorf("the guest counted %d callback entr(ies) it did not ask for (trace %#x): readiness was pushed into "+
			"guest code (R-2)", violations, trace)
	}
	if entries != 3 || trace != 0xf20 {
		t.Errorf("entries %d, trace %#x; want 3 and 0xf20: the call, the callback with STREAM_READ after WAIT, and "+
			"the callback with NONE after YIELD", entries, trace)
	}
}
