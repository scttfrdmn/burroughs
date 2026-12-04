// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package burroughs_test

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs"
	"github.com/scttfrdmn/burroughs/internal/text"
)

// A preview-1 write of stdout is one `Close` can end: ADR 0158, grave #1499.

// stdoutParkWAT's `_start` writes six bytes to stdout once, which is where it parks: its stdout never accepts.
const stdoutParkWAT = `(module
	(import "wasi_snapshot_preview1" "fd_write" (func $write (param i32 i32 i32 i32) (result i32)))
	(memory (export "memory") 1)
	(data (i32.const 1024) "parked")
	(func (export "_start")
		(i32.store (i32.const 600) (i32.const 1024))
		(i32.store (i32.const 604) (i32.const 6))
		(drop (call $write (i32.const 1) (i32.const 600) (i32.const 1) (i32.const 608)))))`

// heldStdout is a stdout that never accepts while the test runs: its Write says it has begun, then waits for a
// release that only the test's cleanup gives.
type heldStdout struct {
	begun   chan string
	release chan struct{}
}

func (s heldStdout) Write(p []byte) (int, error) {
	s.begun <- string(p)
	<-s.release
	return len(p), nil
}

// TestCloseEndsAThreadParkedWritingAStdoutThatNeverAccepts is contract §5 H-3's MUST through the public handle, for
// the first of #1499's cases: `_start`, parked in `fd_write` on an embedder's stdout whose Write never returns, is ended
// by `WASIP1Process.Close`. Close returns nil, inside its bound; `Wait` answers `_start`'s end as `ErrTerminated`,
// since Close ended it; and `Fault` stays nil, because `fd_write` answering with an error would have made it a host
// trap.
//
// NEUTER, run (2026-12-04, darwin/arm64): the write's wait ignores its context; the message is at the neutered arm, in
// `internal/wasi`'s `writeStream.write`.
func TestCloseEndsAThreadParkedWritingAStdoutThatNeverAccepts(t *testing.T) {
	wasm, err := text.EncodeModule([]byte(stdoutParkWAT))
	if err != nil {
		t.Fatalf("assembling the fixture failed, so this test's subject was never reached: %v", err)
	}
	out := heldStdout{begun: make(chan string, 1), release: make(chan struct{})}
	p, err := burroughs.WASIP1Config{Stdin: strings.NewReader(""), Stdout: out, Stderr: io.Discard}.Start(wasm)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		close(out.release) // the writer's Write returns, so its goroutine ends
		_ = p.Close()      // the passing path asserts its own Close; a second one is nil
	})

	select {
	case got := <-out.begun:
		if got != "parked" {
			t.Fatalf("the writer was given %q, want %q: the guest's one iovec, whole", got, "parked")
		}
	case <-timeout():
		t.Fatalf("_start never began its write of stdout within %s", lifecycleGuard)
	}

	closed := make(chan error, 1)
	go func() { closed <- p.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close = %v, want nil: _start is parked in fd_write on a stdout that never accepts, and contract "+
				"§5 H-3 says Close MUST interrupt it", err)
		}
	case <-timeout():
		t.Fatalf("Close had not returned within %s", lifecycleGuard)
	}
	if code, err := p.Wait(); code != 0 || !errors.Is(err, burroughs.ErrTerminated) {
		t.Errorf("Wait = (%d, %v), want _start's end as ErrTerminated: Close ended it", code, err)
	}
	if err := p.Fault(); err != nil {
		t.Errorf("Fault = %v, want nil: a thread Close ended is terminated, and fd_write answering with an error "+
			"would have made it a host trap", err)
	}
}
