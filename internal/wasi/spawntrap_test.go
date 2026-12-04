// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package wasi

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/interp"
	"github.com/scttfrdmn/burroughs/internal/text"
)

// spawnTrapGuard bounds every wait in this file. Each wait is on a place, a line the guest writes or a method's own
// return, so the bound only turns a wedge into a FAIL that names the step it never reached. A run that ends does so
// within milliseconds of its thread's trap, which puts the bound orders of magnitude from what it guards.
const spawnTrapGuard = 30 * time.Second

// spawnTrapGuest assembles one of ADR 0156's fixtures, `testdata/spawntrap/<name>.wat`, with the engine's own
// assembler.
func spawnTrapGuest(t *testing.T, name string) []byte {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("testdata", "spawntrap", name+".wat"))
	if err != nil {
		t.Fatalf("the fixture is unreadable, so this row's subject was never reached: %v", err)
	}
	wasm, err := text.EncodeModule(src)
	if err != nil {
		t.Fatalf("assembling %s.wat failed, so this row's subject was never reached: %v", name, err)
	}
	return wasm
}

// lineSignal closes its channel at the first write that contains its line: a place the guest has reached.
type lineSignal struct {
	line string
	seen chan struct{}
	once atomic.Bool
}

func newLineSignal(line string) *lineSignal {
	return &lineSignal{line: line, seen: make(chan struct{})}
}

func (s *lineSignal) Write(p []byte) (int, error) {
	if strings.Contains(string(p), s.line) && s.once.CompareAndSwap(false, true) {
		close(s.seen)
	}
	return len(p), nil
}

// TestRunEndsWhenAGuestStartedThreadTraps is ADR 0156's witness (#1474, Scott's ruling there: *"End the run"*): `Run`
// ends on the first trap of a thread its guest started, and returns that trap, however `_start` was waiting for it.
//
//   - **parked**: `_start` joins the thread over a futex, in an unbounded `memory.atomic.wait32`. A thread that
//     trapped never notifies, so the teardown must trap `_start` out of its wait (T-5.4's mechanism, ADR 0090).
//   - **running**: `_start` spins on a word the thread would set, so the teardown must end it at a back-edge's
//     safepoint.
//
// Each row waits for the thread's `trapping` line, then for Run's return. What Run returns is asserted in full: no
// exit code, the stage `_start`, the engine's `ErrThreadFault` wrapping the thread's `unreachable` trap, the very
// fault `Fault` holds, and no `exitError` and no sentence about a `Close` nobody called (ADR 0090, amendment 2).
//
// NEUTER, run (2026-12-04, darwin/arm64): `endRunOnFault` returning its argument, and both rows fail at the second
// hang guard: parked with "Run did not return within 30s of the thread's trap: `_start` is still parked in its join
// on the thread's futex, which a thread that trapped never notifies (ADR 0090's hang, #1474)", and running with
// "`_start` is still spinning in its join on the word the thread would set, which a thread that trapped never sets".
// TestRunReportsAThreadsTrapRecordedAfterStartReturned passes under it, so the two witnesses are independent.
// Re-run after grave #1512's repair, with the same result.
//
// RACE, run (2026-12-04, darwin/arm64; grave #1512): the first wait held until Run had returned, so both of its cases
// were ready. 22 of 40 rows failed with "Run returned … before the thread wrote its trapping line" before the repair,
// and 0 of 40 after.
func TestRunEndsWhenAGuestStartedThreadTraps(t *testing.T) {
	for _, row := range []struct {
		fixture, waiting string
	}{
		{"parked", "parked in its join on the thread's futex, which a thread that trapped never notifies"},
		{"running", "spinning in its join on the word the thread would set, which a thread that trapped never sets"},
	} {
		t.Run(row.fixture, func(t *testing.T) {
			wasm := spawnTrapGuest(t, row.fixture)
			trapping := newLineSignal("trapping")

			var run atomic.Pointer[interp.Instance]
			beforeStartForTest = func(in *interp.Instance) { run.Store(in) }
			t.Cleanup(func() { beforeStartForTest = nil })

			type result struct {
				code int
				err  error
			}
			ran := make(chan result, 1)
			go func() {
				code, err := Run(Config{Wasm: wasm, Stdin: strings.NewReader(""), Stdout: trapping, Stderr: io.Discard})
				ran <- result{code, err}
			}()
			// Registered after the seam's removal, so it runs first: a failing row leaves `_start` waiting for ever,
			// and Close is what ends it. On the passing path Run has already closed the instance, and this is a no-op.
			t.Cleanup(func() {
				if in := run.Load(); in != nil {
					_ = in.Close() // the row's verdict is already taken; this only ends a wedged run
				}
			})

			select {
			case <-trapping.seen:
			case r := <-ran:
				// Both cases are ready when Run returns before this select is reached, since the line is written on
				// the thread's goroutine before its trap, and select picks either at random (grave #1512). So the
				// return arriving first fails the row only if the line was never written.
				select {
				case <-trapping.seen:
					ran <- r // the second wait reads it; ran was just drained, so this cannot block
				default:
					t.Fatalf("Run returned (%d, %v) before the thread wrote its trapping line, so the row's subject "+
						"was never reached", r.code, r.err)
				}
			case <-time.After(spawnTrapGuard):
				t.Fatalf("the thread did not write its trapping line within %s, so the row's subject was never reached",
					spawnTrapGuard)
			}

			var r result
			select {
			case r = <-ran:
			case <-time.After(spawnTrapGuard):
				t.Fatalf("Run did not return within %s of the thread's trap: `_start` is still %s (ADR 0090's hang, "+
					"#1474)", spawnTrapGuard, row.waiting)
			}

			if r.code != 0 || r.err == nil {
				t.Fatalf("Run = (%d, %v), want (0, the thread's trap)", r.code, r.err)
			}
			if !errors.Is(r.err, ErrStart) {
				t.Errorf("Run's error %v is not at the stage %v: the trap ended `_start`, so `_start` is where it "+
					"is reported", r.err, ErrStart)
			}
			if !errors.Is(r.err, interp.ErrThreadFault) {
				t.Errorf("Run's error %v is not interp.ErrThreadFault: the trap was a guest-started thread's, not "+
					"`_start`'s own", r.err)
			}
			var tr *interp.Trap
			if !errors.As(r.err, &tr) || tr.Reason != "unreachable" {
				t.Errorf("Run's error %v does not carry the thread's unreachable trap", r.err)
			}
			if fault := run.Load().Fault(); fault == nil || !errors.Is(r.err, fault) {
				t.Errorf("Run's error %v is not the fault Fault holds (%v): T-5.3's channels are views of one value",
					r.err, fault)
			}
			var ee exitError
			if errors.As(r.err, &ee) {
				t.Errorf("errors.As found exitError(%d) in %v: a trap is not an exit", ee.code, r.err)
			}
			if strings.Contains(r.err.Error(), "after `Close`") {
				t.Errorf("Run reported a `Close` nobody called: %v", r.err)
			}
		})
	}
}

// TestRunReportsAThreadsTrapRecordedAfterStartReturned is the witness for ADR 0156's backstop (`faultAtStartsEnd`): a
// guest-started thread's trap that lands where the teardown cannot reach `_start`, because `_start` has already
// returned, is still Run's outcome.
//
// The interval is held open by a seam rather than raced for. `_start` starts a thread and returns; the thread
// reads stdin, and the read is released only from `afterStartForTest`, which runs after `_start`'s `Invoke` returned
// and before the backstop reads `Fault`. The seam then joins the thread, which is the place that says its trap is
// recorded. A natural trap that lands as `_start` returns is the same interval, narrower, and unreachable on demand.
//
// NEUTER, run (2026-12-04, darwin/arm64): `faultAtStartsEnd` returning `code, nil` for every fault, and this fails with
// "Run = (0, <nil>), want the thread's trap: it was recorded before Run closed the instance, and nothing reported
// it".
func TestRunReportsAThreadsTrapRecordedAfterStartReturned(t *testing.T) {
	wasm, err := text.EncodeModule([]byte(`(module
		(import "wasi_snapshot_preview1" "fd_read" (func $read (param i32 i32 i32 i32) (result i32)))
		(import "burroughs" "spawn" (func $spawn (param i32)))
		(memory 1 1 shared)
		(func (export "mstart") (param i32)
			(i32.store (i32.const 16) (i32.const 64))
			(i32.store (i32.const 20) (i32.const 1))
			(drop (call $read (i32.const 0) (i32.const 16) (i32.const 1) (i32.const 24)))
			unreachable)
		(func (export "_start") (call $spawn (i32.const 0))))`))
	if err != nil {
		t.Fatalf("assembling the fixture failed, so this test's subject was never reached: %v", err)
	}

	release := make(chan struct{})
	joined := make(chan error, 1)
	afterStartForTest = func(in *interp.Instance) {
		ids := in.Threads()
		if len(ids) != 1 {
			joined <- errors.New("the guest's thread is not listed after `_start` returned")
			return
		}
		close(release)
		joined <- in.Join(ids[0])
	}
	t.Cleanup(func() { afterStartForTest = nil })

	type result struct {
		code int
		err  error
	}
	ran := make(chan result, 1)
	go func() {
		code, err := Run(Config{Wasm: wasm, Stdin: gatedReader(release), Stdout: io.Discard, Stderr: io.Discard})
		ran <- result{code, err}
	}()

	var r result
	select {
	case r = <-ran:
	case <-time.After(spawnTrapGuard):
		t.Fatalf("Run did not return within %s: the seam's join on the released thread never answered", spawnTrapGuard)
	}
	jerr := <-joined
	var tr *interp.Trap
	if !errors.As(jerr, &tr) || tr.Reason != "unreachable" {
		t.Fatalf("the seam's join answered %v, want the thread's unreachable trap: the interval this witness needs "+
			"was not reached", jerr)
	}
	if r.err == nil {
		t.Fatalf("Run = (%d, %v), want the thread's trap: it was recorded before Run closed the instance, and nothing "+
			"reported it", r.code, r.err)
	}
	if !errors.Is(r.err, interp.ErrThreadFault) || !errors.As(r.err, &tr) || tr.Reason != "unreachable" {
		t.Errorf("Run = (%d, %v), want interp.ErrThreadFault wrapping the thread's unreachable trap", r.code, r.err)
	}
}

// TestRunStillReturnsASpawnedAgentsExitCode pins what ADR 0156 must not move: a spawned agent's `proc_exit(7)`, ADR
// 0090's first arm, still ends `Run` with exit code 7 now that Run's door wraps every fault it declares. The guest
// is ADR 0090's committed `sibling_ends.wasm`, run through `Run` and its door rather than through that witness's
// own harness: `_start` passes 0, the exit arm, and parks in an unbounded wait.
//
// NEUTER, run (2026-12-04, darwin/arm64): `threadEndsRun.Unwrap` returning nil, and this fails with "Run = (0, wasi:
// _start: burroughs: a thread of this instance ended in a trap: thread 2: host function trapped: wasi: proc_exit(7)),
// want (7, nil): a spawned agent's proc_exit is the run's exit code (ADR 0090)": errors.As no longer finds the
// exitError through the declaration.
func TestRunStillReturnsASpawnedAgentsExitCode(t *testing.T) {
	wasm, err := os.ReadFile(filepath.Join("testdata", "adr0090", "sibling_ends.wasm"))
	if err != nil {
		t.Fatalf("the guest is unreadable, so this test's subject was never reached: %v", err)
	}
	type result struct {
		code int
		err  error
	}
	ran := make(chan result, 1)
	go func() {
		code, err := Run(Config{Wasm: wasm, Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard})
		ran <- result{code, err}
	}()
	select {
	case r := <-ran:
		if r.code != 7 || r.err != nil {
			t.Errorf("Run = (%d, %v), want (7, nil): a spawned agent's proc_exit is the run's exit code (ADR 0090)",
				r.code, r.err)
		}
	case <-time.After(spawnTrapGuard):
		t.Fatalf("Run did not return within %s of a spawned agent's proc_exit(7) (ADR 0090's hang)", spawnTrapGuard)
	}
}

// gatedReader is a stdin whose first read waits for release and then reports its end.
type gatedReader chan struct{}

func (g gatedReader) Read([]byte) (int, error) {
	<-g
	return 0, io.EOF
}
