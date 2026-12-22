// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"strings"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/text"
)

// syncWaitCrossWAT is ADR 0192's composition. $C's `f` is an async callback lift that YIELDs twice and then returns
// 7, so it does not resolve in its first segment. Its `now` returns 5 in its first segment. $D sync-lowers both, and
// lifts the call of `f` twice, once async-typed and once sync-typed, and the call of `now` sync-typed.
const syncWaitCrossWAT = `(component
  (component $C
    (core module $CM
      (import "" "task.return" (func $task.return (param i32)))
      (global $n (mut i32) (i32.const 0))
      (func (export "f") (result i32) (i32.const 1))
      (func (export "f-cb") (param i32 i32 i32) (result i32)
        (global.set $n (i32.add (global.get $n) (i32.const 1)))
        (if (i32.lt_u (global.get $n) (i32.const 2)) (then (return (i32.const 1))))
        (call $task.return (i32.const 7))
        (i32.const 0))
      (func (export "now") (result i32)
        (call $task.return (i32.const 5))
        (i32.const 0))
      (func (export "now-cb") (param i32 i32 i32) (result i32) unreachable))
    (canon task.return (result u32) (core func $task.return))
    (core instance $cm (instantiate $CM (with "" (instance (export "task.return" (func $task.return))))))
    (func (export "f") async (result u32) (canon lift (core func $cm "f") async (callback (core func $cm "f-cb"))))
    (func (export "now") async (result u32) (canon lift (core func $cm "now") async (callback (core func $cm "now-cb")))))
  (instance $c (instantiate $C))
  (component $D
    (import "f" (func $f async (result u32)))
    (import "now" (func $now async (result u32)))
    (canon lower (func $f) (core func $f'))
    (canon lower (func $now) (core func $now'))
    (core module $DM
      (import "" "f" (func $f (result i32)))
      (import "" "now" (func $now (result i32)))
      (func (export "run") (result i32) (i32.add (call $f) (i32.const 100)))
      (func (export "run-now") (result i32) (i32.add (call $now) (i32.const 100))))
    (core instance $dm (instantiate $DM (with "" (instance (export "f" (func $f')) (export "now" (func $now'))))))
    (func (export "run-async") async (result u32) (canon lift (core func $dm "run")))
    (func (export "run-sync") (result u32) (canon lift (core func $dm "run")))
    (func (export "now-sync") (result u32) (canon lift (core func $dm "run-now"))))
  (instance $d (instantiate $D (with "f" (func $c "f")) (with "now" (func $c "now"))))
  (export "run-async" (func $d "run-async"))
  (export "run-sync" (func $d "run-sync"))
  (export "now-sync" (func $d "now-sync")))`

// TestASyncLowerOfACrossComponentAsyncLiftWaitsForItsResolution is ADR 0192's witness, for #1675. A sync `canon
// lower` whose callee is another component's async lift runs the callee as an async lower starts it, and its caller
// waits for the resolution as ADR 0126's blocking sync lower does (def:canon_lower:"thread.wait_until(subtask.resolved)").
// The bind refused the form by name until ADR 0192. Each row runs on a fresh instance, 20 times, because the callee runs
// on its own goroutine and the wait is a suspension:
//   - **run-async** is an async-typed caller. No sync tail judges its wait, so it waits out `f`'s two YIELDs and
//     returns 107;
//   - **run-sync** is a sync-typed caller. Its sync tail judges the wait over its own instance's Threads, of which none
//     is ready, so it traps with the reference's text (def:canon_lift:"trap_if(not candidates)");
//   - **now-sync** is the control: `now` resolves in its first segment, so the sync-typed caller never waits, and
//     returns 105.
//
// NEUTERS, run (2026-12-21, darwin/arm64), each failing on its first run:
//   - restore the bind's refusal for an async callee, and all three rows are declined by name;
//   - pass `judged` false to the wait (awaitSyncLower), and run-sync returns 107 where the reference traps;
//   - skip the wait, so the lower reads an unresolved subtask after the first segment, and run-async and run-sync
//     end with the wait's no-resolution answer, *"the component-model Thread was ended while parked"*. now-sync,
//     which never waits, still returns 105.
func TestASyncLowerOfACrossComponentAsyncLiftWaitsForItsResolution(t *testing.T) {
	t.Setenv(asyncGateEnv, "") // the default, which is on
	b, err := text.EncodeComponent([]byte(syncWaitCrossWAT))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	rows := []struct {
		export string
		want   uint32 // 0 for a trap
		trap   string
	}{
		{"run-async", 107, ""},
		{"run-sync", 0, "cannot block a synchronous task before returning"},
		{"now-sync", 105, ""},
	}
	for _, r := range rows {
		t.Run(r.export, func(t *testing.T) { syncWaitCrossRow(t, b, r.export, r.want, r.trap) })
	}
}

// syncWaitCrossRow runs one export of syncWaitCrossWAT 20 times, each on a fresh instance and within a bound. trap
// is the text the call must fail with, or "" for a call that must return want.
func syncWaitCrossRow(t *testing.T, b []byte, export string, want uint32, trap string) {
	t.Helper()
	type answer struct {
		v   uint32
		ok  bool
		err error
	}
	for i := range 20 {
		in, err := Instantiate(b)
		if err != nil {
			t.Fatalf("instantiate: %v", err)
		}
		done := make(chan answer, 1)
		go func() {
			res, err := in.CallValues(export)
			a := answer{err: err}
			if err == nil && len(res) == 1 {
				a.v, a.ok = res[0].U32()
			}
			done <- a
		}()
		var a answer
		select {
		case a = <-done:
		case <-time.After(20 * time.Second):
			in.Close()
			t.Fatalf("run %d: the call did not return within 20s", i)
		}
		in.Close()
		switch {
		case trap != "":
			if a.err == nil || !strings.Contains(a.err.Error(), trap) {
				t.Fatalf("run %d: %v (value %d); want the sync tail's trap %q", i, a.err, a.v, trap)
			}
		case a.err != nil || !a.ok || a.v != want:
			t.Fatalf("run %d: %d, %v; want %d", i, a.v, a.err, want)
		}
	}
}
