// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

//go:build unix

package burroughs

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/wasi"
)

// TestCloseEndsAComponentParkedOpeningAFIFO is contract §5 H-3 for WASI 0.3's `descriptor.open-at` (ADR 0159, grave
// #1502's gap 3). fs-run's first open-at opens hello.txt for reading, and here hello.txt is a FIFO no writer opens, so
// the open waits for a writer, as wasmtime 49.0.3's open-at does (ADR 0159's reading), and Component.Close ends it.
//
// The place is the `offAgentWaits` seam called with `open-at`: the open has begun on a goroutine of its own and the
// agent is waiting on it, and a FIFO has no embedder method to signal from. NEUTER, run (2026-12-04, darwin/arm64):
// the seam's call removed from `openOffAgent`, and this fails at its place, "the guest never began its open-at off the
// agent within 30s", which is `openFile`'s inline neuter's text too: the place is the seam's, so the two cannot be told
// apart here, and the inline neuter is the one that asks about the repair.
//
// Failed at the base (3d02529e, 2026-12-04, darwin/arm64), placed by a stack scan for the open: "Close took 10.203s,
// more than 5.2s: it outwaited the parked call rather than ending it (contract §5 H-3)" and "the parked call had not
// returned 30s after Close: the teardown did not end it (contract §5 H-3)".
func TestCloseEndsAComponentParkedOpeningAFIFO(t *testing.T) {
	t.Setenv("BURROUGHS_ASYNC", "1")
	dir := t.TempDir()
	fifo := filepath.Join(dir, "hello.txt")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "w.txt"), []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// The open the guest abandoned is still waiting for a writer, on preview 1's goroutine: a writer opened
		// without waiting completes it, and the goroutine closes what it opened, because no call is left to take it.
		if w, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = w.Close()
		}
	})
	waiting := make(chan struct{}, 1)
	t.Cleanup(wasi.SetOffAgentWaitsForTest(func(fn string) {
		if fn == "open-at" {
			select {
			case waiting <- struct{}{}:
			default:
			}
		}
	}))
	closeEndsParkedCall(t, ComponentConfig{Preopens: []Preopen{{Host: dir, Guest: "/"}}},
		"internal/component/testdata/fs-run.wasm", "wasi:cli/run@0.3.0#run", func(t *testing.T) {
			t.Helper()
			select {
			case <-waiting:
			case <-time.After(hostWaitGuard):
				t.Fatalf("the guest never began its open-at off the agent within %s", hostWaitGuard)
			}
		})
}
