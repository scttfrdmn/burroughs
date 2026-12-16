// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// TestACancelTakesACompletedCopysEvent is #1282's item 2: a stream.cancel-write or stream.cancel-read on a copy that
// completed before its event was taken. Every row of stream-cancel-pending.reading is wasmtime 49.0.3's (10 of 10),
// and the pin's End state machine reads the same on each. The end is COPYING until its event is taken, so the cancel
// does not trap (def:cancel_copy:"trap_if(end.state != End.State.COPYING)"); it takes the pending event, as CANCELLED
// with the copy's progress (34), or DROPPED (33) when the other end has gone. A poll of the cancelled end afterwards
// sees no second event, and its control without the cancel sees the first. Both gate states.
//
// **Neuters, run** (each named at its site):
//   - streamCancelWrite trapping on `e.resolved` again: cancel-write-after-copy, cancel-write-after-copy-reader-dropped,
//     poll-after-cancel-write and write-after-cancel-write trap "no write in flight";
//   - takeCancelledCopyLocked leaving the result COMPLETED: cancel-write-after-copy and cancel-read-after-copy read 32
//     where the oracle reads 34, and the two dropped rows still pass.
func TestACancelTakesACompletedCopysEvent(t *testing.T) {
	runKindRows(t, "stream-cancel-pending", 12, map[string]string{"cancel-write-idle": "no write in flight"})
}

// TestAPartlyCopiedStreamBufferStaysAttached is #1702's partial-stream-copies:366 at the built-ins, and its mirror: a
// write of 3 that a read of 1 drained part of stays attached, so a second read takes the rest, and the writer's one
// event carries the total; a read of 3 that a write of 1 filled part of takes a second write the same way. Taking the
// event detaches the buffer, as draining it does, so a copy after either parks, and a cancel takes the total as
// CANCELLED. Every row of stream-partial-copy.reading is wasmtime 49.0.3's (10 of 10), and the pin's End.copy at
// fcdecfa3 reads the same on each. Both gate states.
//
// **Neuters, run** (each named at its site): writableStreamEnd.bufferAttachedLocked reading a resolved write as
// detached, readableStreamEnd.bufferAttachedLocked a resolved read, and driveStreamCopyLocked copying from offset 0.
func TestAPartlyCopiedStreamBufferStaysAttached(t *testing.T) {
	runKindRows(t, "stream-partial-copy", 12, nil)
}

// TestAnAsyncCancelResumesAnArmedCallee is ADR 0181's witness (#1702's cancel-subtask:205 and reentrance:521, at a
// fixture): a subtask.cancel of a cross-component callee parked at its WAIT arm resumes it, in either form, so its
// TASK_CANCELLED callback runs before the built-in returns. The async form then answers what that callback made of
// the subtask: CANCELLED_BEFORE_RETURNED (cancel-cancel), RETURNED with the result stored (cancel-return), or BLOCKED
// for a callback that YIELDs (cancel-yield). A callee blocked in a sync wait inside its entry is not at an arm, so it
// is not cancellable, and the async form answers BLOCKED (cancel-blocked). A callee at its arm while a sibling task
// holds its instance's entry is not ready, so it answers BLOCKED too (cancel-held). The sync form's two rows are its
// control. Every row of cancel-resume.reading is wasmtime 49.0.3's (10 of 10), and the pin's request_cancellation at
// fcdecfa3 reads the same. Both gate states.
//
// **Neuters, run** (each named at its site): subtaskCancel releasing the hand-back at once for the async form, and
// the arming's `resumes` ignoring the entry's holder.
func TestAnAsyncCancelResumesAnArmedCallee(t *testing.T) {
	runKindRows(t, "cancel-resume", 7, nil)
}

// TestACalleeThatWaitsToEnterStartsWhenItEnters is ADR 0182's witness (#1702's reentrance:346, at a fixture): a
// cross-component call into an async-typed callback lift whose instance's entry a sibling task holds waits to enter
// before it starts, so the async lower answers STARTING (starting). Its start once it enters is a STARTED event
// (progress), and a cancel while it waits ends the wait: the callee never runs, and either form of subtask.cancel
// answers CANCELLED_BEFORE_STARTED inline (cancel-starting, sync-cancel-starting). Every row of start-deferred.reading
// is wasmtime 49.0.3's (10 of 10), and the pin's enter_implicit_thread, on_start and request_cancellation at fcdecfa3
// read the same. Both gate states.
func TestACalleeThatWaitsToEnterStartsWhenItEnters(t *testing.T) {
	runKindRows(t, "start-deferred", 4, nil)
}

// wrongKindNeedles names, for each row of wrong-kind-traps.reading, the phrase Burroughs' trap carries: the built-in
// and the kind it takes, so each row is held to its own site rather than to any trap.
var wrongKindNeedles = map[string]string{
	"stream-read-writable":          "stream.read: handle 2 is not a readable stream end",
	"stream-write-readable":         "stream.write: handle 1 is not a writable stream end",
	"stream-cancel-read-writable":   "stream.cancel-read: handle 2 is not a readable stream end",
	"stream-cancel-write-readable":  "stream.cancel-write: handle 1 is not a writable stream end",
	"stream-drop-readable-writable": "stream.drop-readable: handle 2 is not a readable stream end",
	"stream-drop-writable-readable": "stream.drop-writable: handle 1 is not a writable stream end",
	"stream-write-no-handle":        "stream.write: handle 99 is not a writable stream end",
	"future-read-writable":          "future.read: handle 2 is not a readable future end",
	"future-read-stream":            "future.read: handle 1 is not a readable future end",
	"future-write-readable":         "future.write: handle 1 is not a writable future end",
	"future-cancel-write-readable":  "future.cancel-write: handle 1 is not a writable future end",
	"future-drop-readable-writable": "future.drop-readable: handle 2 is not a readable future end",
	"future-cancel-read-writable":   "future.cancel-read: handle 2 is not a readable future end",
	"future-drop-writable-readable": "future.drop-writable: handle 1 is not a writable future end",
	"join-set-as-waitable":          "waitable.join: handle 1 is not a waitable",
	"join-end-as-set":               "waitable.join: handle 2 is not a waitable set",
	"wait-end":                      "waitable-set.wait: handle 1 is not a waitable set",
	"poll-end":                      "waitable-set.poll: handle 1 is not a waitable set",
	"set-drop-end":                  "waitable-set.drop: handle 1 is not a waitable set",
	"subtask-cancel-end":            "subtask.cancel: handle 1 is not a subtask",
	"subtask-drop-end":              "subtask.drop: handle 1 is not a subtask",
}

// TestAWrongKindHandleTraps is #1282's item 3: every stream, future, waitable-set, waitable and subtask built-in
// Burroughs builds, given a handle of another kind, traps, as the pin's `trap_if(not isinstance(...))` does at each
// (def:copy, def:cancel_copy, def:drop, def:canon_waitable_join, def:canon_waitable_set_wait,
// def:canon_waitable_set_poll, def:canon_waitable_set_drop, def:canon_subtask_cancel, def:canon_subtask_drop), and an
// index with no entry traps as def:Table.get does. Every row of wrong-kind-traps.reading is wasmtime 49.0.3's, 10 of
// 10, a trap. They were Go errors. Both gate states. future.cancel-read and future.drop-writable joined the registry
// when #1362 bound them, so it covers def:cancel_copy and def:drop on both future ends.
//
// **Neuters, run:** any one site's wrongKindTrap replaced by the Go error it was, and that site's rows fail on the
// error not being an *interp.Trap, while the others pass. Each site names its rows.
func TestAWrongKindHandleTraps(t *testing.T) {
	runKindRows(t, "wrong-kind-traps", 21, wrongKindNeedles)
}

// runKindRows runs every row of testdata/<fixture>.reading in both gate states: a trap row must trap with its needle,
// and a u32 row must return it.
func runKindRows(t *testing.T, fixture string, wantRows int, needles map[string]string) {
	t.Helper()
	runKindRowsWith(t, fixture, wantRows, needles, nil)
}

// runKindRowsWith is runKindRows with each row instantiated over newHost's host, or the stub host when newHost is nil.
func runKindRowsWith(t *testing.T, fixture string, wantRows int, needles map[string]string, newHost func() *Host) {
	t.Helper()
	b, err := os.ReadFile("testdata/" + fixture + ".wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	order, want := typedStreamRows(t, fixture)
	if len(order) != wantRows {
		t.Fatalf("%s.reading has %d rows, want %d", fixture, len(order), wantRows)
	}
	for _, gate := range []string{"0", "1"} {
		for _, export := range order {
			reading := want[export]
			t.Run(export+"/gate="+gate, func(t *testing.T) {
				t.Setenv(asyncGateEnv, "1")
				t.Setenv(cmThreadsGateEnv, gate)
				var h *Host
				if newHost != nil {
					h = newHost()
				}
				res, err := runTypedStreamRowWith(t, b, export, h)
				if strings.HasPrefix(reading, "trap") {
					needle, ok := needles[export]
					if !ok {
						t.Fatalf("%s is a trap row with no needle", export)
					}
					var trap *interp.Trap
					if !errors.As(err, &trap) || !strings.Contains(err.Error(), needle) {
						t.Fatalf("%s() = %v, %v; want a trap containing %q (the oracle: %s)", export, res, err, needle,
							reading)
					}
					return
				}
				wantV, perr := strconv.ParseUint(reading, 10, 32)
				if perr != nil {
					t.Fatalf("%s: reading %q is neither a trap nor a u32", export, reading)
				}
				if err != nil {
					t.Fatalf("%s(): %v; the oracle reads %d", export, err, wantV)
				}
				if v, ok := res[0].U32(); !ok || uint64(v) != wantV {
					t.Fatalf("%s() = %v; the oracle reads %d", export, res, wantV)
				}
			})
		}
	}
}
