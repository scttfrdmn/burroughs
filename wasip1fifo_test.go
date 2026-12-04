// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

//go:build unix

package burroughs_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/scttfrdmn/burroughs"
	"github.com/scttfrdmn/burroughs/internal/text"
	"github.com/scttfrdmn/burroughs/internal/wasi"
)

// A preview-1 open or read of a FIFO in a granted directory is one `Close` can end: ADR 0158, grave #1499. Unix-only
// because the subject is: Windows has no FIFO a path names in a directory.

// fifoParkWAT's `_start` opens "fifo" in its one preopen, read-only, and then reads it once. With no writer it parks
// in the open; with a writer that sends nothing it parks in the read.
const fifoParkWAT = `(module
	(import "wasi_snapshot_preview1" "path_open"
		(func $open (param i32 i32 i32 i32 i32 i64 i64 i32 i32) (result i32)))
	(import "wasi_snapshot_preview1" "fd_read" (func $read (param i32 i32 i32 i32) (result i32)))
	(memory (export "memory") 1)
	(data (i32.const 0) "fifo")
	(func (export "_start")
		(if (i32.ne (call $open (i32.const 3) (i32.const 0) (i32.const 0) (i32.const 4)
				(i32.const 0) (i64.const 2) (i64.const 0) (i32.const 0) (i32.const 324)) (i32.const 0))
			(then (unreachable)))
		(i32.store (i32.const 300) (i32.const 1024))
		(i32.store (i32.const 304) (i32.const 16))
		(drop (call $read (i32.load (i32.const 324)) (i32.const 300) (i32.const 1) (i32.const 320)))))`

// TestCloseEndsAThreadParkedOnAFIFO is contract §5 H-3's MUST through the public handle, for the second of #1499's
// cases: `_start`, parked in `path_open` of a FIFO no writer opens, or in `fd_read` of one whose writer sends nothing,
// is ended by `WASIP1Process.Close`. Close returns nil, inside its bound; `Wait` answers `ErrTerminated`; and `Fault`
// stays nil.
//
// The place each row waits on is `wasi.SetOffAgentWaitsForTest`, called as the call begins to wait for the goroutine
// making its open or its read: a FIFO has no embedder method to signal from.
//
// NEUTERS, run (2026-12-04, darwin/arm64), each message at its site in `internal/wasi`: the open's wait ignoring its
// context fails the open row at its Close (`openOffAgent`), and the read's fails the read row at its Close
// (`readStream.read`). Opening every target inline (`targetCannotBlock`), or giving an opened FIFO no read stream
// (`attachStreams`), fails the row at its first wait: the call parks where nothing marks the place.
func TestCloseEndsAThreadParkedOnAFIFO(t *testing.T) {
	wasm, err := text.EncodeModule([]byte(fifoParkWAT))
	if err != nil {
		t.Fatalf("assembling the fixture failed, so this test's subject was never reached: %v", err)
	}
	for _, row := range []struct {
		name string
		at   string // the preview-1 function the guest parks in
	}{
		{"open", "path_open"},
		{"read", "fd_read"},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := t.TempDir()
			fifo := filepath.Join(dir, "fifo")
			if err := syscall.Mkfifo(fifo, 0o600); err != nil {
				t.Fatalf("mkfifo: %v", err)
			}
			parked := make(chan struct{}, 1)
			t.Cleanup(wasi.SetOffAgentWaitsForTest(func(fn string) {
				if fn == row.at {
					select {
					case parked <- struct{}{}:
					default:
					}
				}
			}))

			// The read row's writer opens the FIFO, which waits for the guest's open, and then sends nothing.
			writer := make(chan *os.File, 1)
			if row.at == "fd_read" {
				go func() {
					w, err := os.OpenFile(fifo, os.O_WRONLY, 0)
					if err != nil {
						t.Errorf("opening the FIFO's writer: %v", err)
					}
					writer <- w
				}()
			}
			p, err := burroughs.WASIP1Config{
				Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard,
				Preopens: []burroughs.Preopen{{Host: dir, Guest: "/d"}},
			}.Start(wasm)
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			t.Cleanup(func() {
				// Whatever is still waiting on the FIFO ends. A reader opened without waiting completes the test's
				// writer's open, if the guest never opened; a writer opened against it completes a guest's open
				// waiting for one; and a read waiting for bytes reads the end of the stream once every writer closes.
				r, rerr := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0)
				if w, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
					_ = w.Close()
				}
				if row.at == "fd_read" {
					if w := <-writer; w != nil {
						_ = w.Close()
					}
				}
				if rerr == nil {
					_ = r.Close()
				}
				_ = p.Close() // the passing path asserts its own Close; a second one is nil
			})

			select {
			case <-parked:
			case <-timeout():
				t.Fatalf("_start never began waiting in %s within %s", row.at, lifecycleGuard)
			}
			closed := make(chan error, 1)
			go func() { closed <- p.Close() }()
			select {
			case err := <-closed:
				if err != nil {
					t.Fatalf("Close = %v, want nil: _start is parked in %s of a FIFO, and contract §5 H-3 says Close "+
						"MUST interrupt it", err, row.at)
				}
			case <-timeout():
				t.Fatalf("Close had not returned within %s", lifecycleGuard)
			}
			if code, err := p.Wait(); code != 0 || !errors.Is(err, burroughs.ErrTerminated) {
				t.Errorf("Wait = (%d, %v), want _start's end as ErrTerminated: Close ended it", code, err)
			}
			if err := p.Fault(); err != nil {
				t.Errorf("Fault = %v, want nil: a thread Close ended is terminated, and %s answering with an error "+
					"would have made it a host trap", err, row.at)
			}
		})
	}
}
