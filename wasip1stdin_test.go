// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package burroughs_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs"
	"github.com/scttfrdmn/burroughs/internal/interp"
	"github.com/scttfrdmn/burroughs/internal/text"
)

// A preview-1 read of stdin is one `Close` can end, and it never reads ahead of its guest: ADR 0157, grave #1492.
//
// Every wait here is on a place: a read the source begins, a join the engine says is waiting, or a method's own
// return. Each is bounded by `lifecycleGuard`, a hang guard that names the step it never reached.

// stdinParkWAT's `_start` starts one thread through the door and parks for ever in a futex wait. The thread reads
// stdin once, which is where it parks: its stdin never delivers.
const stdinParkWAT = `(module
	(import "wasi_snapshot_preview1" "fd_read" (func $read (param i32 i32 i32 i32) (result i32)))
	(import "burroughs" "spawn" (func $spawn (param i32)))
	(memory (export "memory") 1 1 shared)
	(func (export "mstart") (param $arg i32)
		(i32.store (i32.const 600) (i32.const 1024))
		(i32.store (i32.const 604) (i32.const 64))
		(drop (call $read (i32.const 0) (i32.const 600) (i32.const 1) (i32.const 608))))
	(func (export "_start")
		(call $spawn (i32.const 1))
		(drop (memory.atomic.wait32 (i32.const 0) (i32.const 0) (i64.const -1)))))`

// heldStdin is a stdin that never delivers while the test runs: its Read says it has begun, then waits for a release
// that only the test's cleanup gives.
type heldStdin struct {
	begun   chan struct{}
	release chan struct{}
}

func (s heldStdin) Read([]byte) (int, error) {
	s.begun <- struct{}{}
	<-s.release
	return 0, io.EOF
}

// TestCloseEndsAThreadParkedReadingAStdinThatNeverDelivers is contract §5 H-3's MUST through the public handle: a
// thread the guest started, parked in `fd_read` on a stdin that never delivers, is ended by `WASIP1Process.Close`.
// Close returns nil, inside its bound, and a join that was waiting for the thread answers `ErrTerminated`: Close ended
// it, and it did not trap. `Fault` stays nil for the same reason, and `Wait` answers `_start`'s end, which Close
// trapped out of its futex wait.
//
// The join is known to be waiting before Close runs (`interp.SetJoinWaitsForTest`), because a join that arrives after
// Close's drop answers `ErrUnknownThread` whatever ended the thread (ADR 0152's after-Close table).
//
// NEUTER, run (2026-12-04, darwin/arm64): the read's wait ignores its context, and this fails at its Close step; the
// message is at the neutered arm, in `internal/wasi`'s `readStream.read` (`stdinStream.read` until ADR 0158).
func TestCloseEndsAThreadParkedReadingAStdinThatNeverDelivers(t *testing.T) {
	wasm, err := text.EncodeModule([]byte(stdinParkWAT))
	if err != nil {
		t.Fatalf("assembling the fixture failed, so this test's subject was never reached: %v", err)
	}
	in := heldStdin{begun: make(chan struct{}, 1), release: make(chan struct{})}
	p, err := burroughs.WASIP1Config{Stdin: in, Stdout: io.Discard, Stderr: io.Discard}.Start(wasm)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		close(in.release) // the source's Read returns, so its goroutine ends
		_ = p.Close()     // the passing path asserts its own Close; a second one is nil
	})

	select {
	case <-in.begun:
	case <-timeout():
		t.Fatalf("the guest's thread never began its read of stdin within %s", lifecycleGuard)
	}
	ids := p.Threads()
	if len(ids) != 1 {
		t.Fatalf("Threads = %v once the read began, want the one thread the guest started", ids)
	}
	reader := ids[0]

	waiting := make(chan struct{}, 1)
	t.Cleanup(interp.SetJoinWaitsForTest(func(woken bool) {
		if !woken {
			select {
			case waiting <- struct{}{}:
			default:
			}
		}
	}))
	joined := make(chan error, 1)
	go func() { joined <- p.Join(context.Background(), reader) }()
	select {
	case <-waiting:
	case <-timeout():
		t.Fatalf("the Join on the reading thread never reached its wait within %s", lifecycleGuard)
	}

	closed := make(chan error, 1)
	go func() { closed <- p.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close = %v, want nil: the reading thread is parked in fd_read on a stdin that never delivers, "+
				"and contract §5 H-3 says Close MUST interrupt it", err)
		}
	case <-timeout():
		t.Fatalf("Close had not returned within %s", lifecycleGuard)
	}
	select {
	case err := <-joined:
		if !errors.Is(err, burroughs.ErrTerminated) {
			t.Errorf("the Join waiting on the reading thread answered %v, want ErrTerminated: Close ended it", err)
		}
	case <-timeout():
		t.Fatalf("the Join waiting on the reading thread had not answered %s after Close returned", lifecycleGuard)
	}
	if err := p.Fault(); err != nil {
		t.Errorf("Fault = %v, want nil: a thread Close ended is terminated, and fd_read answering with an error "+
			"would have made it a host trap", err)
	}
	if code, err := p.Wait(); code != 0 || !errors.Is(err, burroughs.ErrTerminated) {
		t.Errorf("Wait = (%d, %v), want _start's end as ErrTerminated", code, err)
	}
}

// stdinPrefixWAT's `_start` reads four bytes of stdin, writes what it read to stdout, and returns.
const stdinPrefixWAT = `(module
	(import "wasi_snapshot_preview1" "fd_read" (func $read (param i32 i32 i32 i32) (result i32)))
	(import "wasi_snapshot_preview1" "fd_write" (func $write (param i32 i32 i32 i32) (result i32)))
	(memory (export "memory") 1)
	(func (export "_start")
		(i32.store (i32.const 600) (i32.const 1024))
		(i32.store (i32.const 604) (i32.const 4))
		(drop (call $read (i32.const 0) (i32.const 600) (i32.const 1) (i32.const 608)))
		(i32.store (i32.const 616) (i32.const 1024))
		(i32.store (i32.const 620) (i32.load (i32.const 608)))
		(drop (call $write (i32.const 1) (i32.const 616) (i32.const 1) (i32.const 624)))))`

// embedderReader is a stdin of a type the host does not know, so its reads take the goroutine.
type embedderReader struct{ r io.Reader }

func (e embedderReader) Read(p []byte) (int, error) { return e.r.Read(p) }

// TestAGuestReadingStdinLeavesWhatItDidNotAskForInTheSource is ADR 0157's first constraint through `WASIP1Config.Run`:
// a guest that reads four bytes of an eight-byte stdin takes four from the source, and whatever reads the source after
// the run, as `cat` does in `{ burroughs run a.wasm; cat; } < file`, finds the other four. The pipe and the embedder's
// reader take the goroutine; the regular file is read on the agent's goroutine, as a source that cannot block.
//
// NEUTER, run (2026-12-04, darwin/arm64): the goroutine reads 64 KiB whatever the iovec holds, and this fails in its
// pipe and reader rows; the message is at `internal/wasi`'s `readStream.startRead` (`stdinStream.startRead` until ADR
// 0158).
func TestAGuestReadingStdinLeavesWhatItDidNotAskForInTheSource(t *testing.T) {
	wasm, err := text.EncodeModule([]byte(stdinPrefixWAT))
	if err != nil {
		t.Fatalf("assembling the fixture failed, so this test's subject was never reached: %v", err)
	}
	const stream, asked, left = "abcdefgh", "abcd", "efgh"

	rows := []struct {
		name string
		// source returns the run's stdin, and the reader that holds whatever the run left.
		source func(t *testing.T) (stdin, rest io.Reader)
	}{
		{"a pipe", func(t *testing.T) (io.Reader, io.Reader) {
			t.Helper()
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatalf("os.Pipe: %v", err)
			}
			t.Cleanup(func() { _ = r.Close() })
			if _, err := w.WriteString(stream); err != nil {
				t.Fatalf("writing the pipe: %v", err)
			}
			if err := w.Close(); err != nil {
				t.Fatalf("closing the pipe's writer: %v", err)
			}
			return r, r
		}},
		{"a regular file", func(t *testing.T) (io.Reader, io.Reader) {
			t.Helper()
			path := filepath.Join(t.TempDir(), "stdin")
			if err := os.WriteFile(path, []byte(stream), 0o600); err != nil {
				t.Fatalf("writing the file: %v", err)
			}
			f, err := os.Open(path)
			if err != nil {
				t.Fatalf("opening the file: %v", err)
			}
			t.Cleanup(func() { _ = f.Close() })
			return f, f
		}},
		{"an embedder's reader", func(*testing.T) (io.Reader, io.Reader) {
			src := strings.NewReader(stream)
			return embedderReader{src}, src
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			stdin, rest := row.source(t)
			var out bytes.Buffer
			code, err := burroughs.WASIP1Config{Stdin: stdin, Stdout: &out, Stderr: io.Discard}.Run(wasm)
			if code != 0 || err != nil {
				t.Fatalf("Run = (%d, %v), want (0, nil)", code, err)
			}
			if got := out.String(); got != asked {
				t.Fatalf("the guest read %q, want %q: its one read asked for four bytes", got, asked)
			}
			got, err := io.ReadAll(rest)
			if err != nil {
				t.Fatalf("reading what the run left in the source: %v", err)
			}
			if string(got) != left {
				t.Errorf("the source holds %q after the run, want %q: the run read ahead of its guest", got, left)
			}
		})
	}
}
