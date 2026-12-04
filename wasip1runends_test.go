// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package burroughs_test

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs"
	"github.com/scttfrdmn/burroughs/internal/text"
)

// TestWASIP1ConfigRunReportsAThreadsTrapAndAHostTrap is ADR 0156's witness at the public boundary, for the two
// classes `WASIP1Config.Run` gained:
//
//   - **a guest-started thread's trap** ends the run, and Run returns [burroughs.ErrThreadFault] wrapping the thread's
//     [*burroughs.Trap]. The fixture is `internal/wasi`'s parked row: `_start` joins the thread over a futex, and the
//     thread traps. The trap is the thread's, so the error says so, and errors.As still reaches the *Trap;
//   - **a host trap in `_start`** is a *Trap whose Reason is the engine's host-trap text, as on the handle
//     (`TestTheHandleReportsAHostTrapAsATrap`), and is not ErrThreadFault, because the trap is `_start`'s own.
//
// The engine half, and the running row, are `internal/wasi`'s `TestRunEndsWhenAGuestStartedThreadTraps`. Every wait
// here is a hang guard on Run's own return, which names it.
//
// NEUTERS, each run (2026-12-04, darwin/arm64):
//   - Run classifying through `publicWASIError` alone, as before ADR 0156: the host-trap row fails with "Run's error
//     is not a *Trap: (0, wasi: _start: host function trapped: burroughs: spawn needs a shared memory: …)", and the
//     thread row passes;
//   - `publicError`'s ErrThreadFault arm skipped (A1's own neuter, re-run here): the thread row fails with "Run's
//     error trap: unreachable is not ErrThreadFault: the trap was a guest-started thread's, and a bare *Trap reads as
//     `_start`'s own", and the host-trap row passes.
func TestWASIP1ConfigRunReportsAThreadsTrapAndAHostTrap(t *testing.T) {
	parked, err := os.ReadFile("internal/wasi/testdata/spawntrap/parked.wat")
	if err != nil {
		t.Fatalf("the fixture is unreadable, so this test's subject was never reached: %v", err)
	}
	for _, row := range []struct {
		name        string
		src         string
		reason      []string // what the *Trap's Reason must contain
		threadFault bool
	}{
		{"a guest-started thread's trap", string(parked), []string{"unreachable"}, true},
		{
			"a host trap in _start", `(module
			(import "burroughs" "spawn" (func $spawn (param i32)))
			(import "wasi_snapshot_preview1" "proc_exit" (func (param i32)))
			(memory (export "memory") 1)
			(func (export "mstart") (param i32))
			(func (export "_start") (call $spawn (i32.const 1))))`,
			[]string{"host function trapped", "shared"},
			false,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			wasm, err := text.EncodeModule([]byte(row.src))
			if err != nil {
				t.Fatalf("assembling the fixture failed, so this row's subject was never reached: %v", err)
			}
			type result struct {
				code int
				err  error
			}
			ran := make(chan result, 1)
			go func() {
				code, err := burroughs.WASIP1Config{
					Stdin: strings.NewReader(""), Stdout: io.Discard,
					Stderr: io.Discard,
				}.Run(wasm)
				ran <- result{code, err}
			}()
			var r result
			select {
			case r = <-ran:
			case <-timeout():
				t.Fatalf("Run did not return within %s: the trap did not end the run (ADR 0156)", lifecycleGuard)
			}
			t.Logf("Run = (%d, %v)", r.code, r.err)

			var tr *burroughs.Trap
			if r.code != 0 || !errors.As(r.err, &tr) {
				t.Fatalf("Run's error is not a *Trap: (%d, %v)", r.code, r.err)
			}
			for _, want := range row.reason {
				if !strings.Contains(tr.Reason, want) {
					t.Errorf("the *Trap's Reason is %q, want it to contain %q", tr.Reason, want)
				}
			}
			switch got := errors.Is(r.err, burroughs.ErrThreadFault); {
			case row.threadFault && !got:
				t.Errorf("Run's error %v is not ErrThreadFault: the trap was a guest-started thread's, and a bare *Trap "+
					"reads as `_start`'s own", r.err)
			case !row.threadFault && got:
				t.Errorf("Run's error %v is ErrThreadFault, but the trap is `_start`'s own", r.err)
			}
		})
	}
}
