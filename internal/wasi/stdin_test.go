// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package wasi

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stdinGuard bounds each wait below. It is a hang guard, and its failure names the step it never reached.
const stdinGuard = 30 * time.Second

// askedSource is a stdin the test feeds by hand: each Read reports the length it asked for, then waits for the bytes
// the test hands it. A closed feed is the end of input.
type askedSource struct {
	asked chan int
	feed  chan []byte
}

func newAskedSource() *askedSource {
	return &askedSource{asked: make(chan int, 4), feed: make(chan []byte)}
}

func (s *askedSource) Read(p []byte) (int, error) {
	s.asked <- len(p)
	b, ok := <-s.feed
	if !ok {
		return 0, io.EOF
	}
	return copy(p, b), nil
}

// stdinResult is one `readStream.read`'s answer.
type stdinResult struct {
	data  string
	eof   bool
	errno uint16
}

// readHolding is one call's read as `fdRead` makes it: the turn, then one iovec's read, then the turn given back.
func readHolding(ctx context.Context, s *readStream, n uint32) stdinResult {
	if !s.acquire(ctx) {
		return stdinResult{errno: errIntr}
	}
	defer s.release()
	data, eof, err := s.read(ctx, n)
	return stdinResult{string(data), eof, streamErrno(err)}
}

// TestACancelledStdinReadsBytesAreKeptForTheNextRead is ADR 0157's second constraint, at the package-internal door:
// a read the context ends answers `errIntr` while the source's Read is still blocked, and what that Read returns
// afterwards goes to the next calls, in order, without the source being asked again.
//
// **This door rather than a public one**, because no public door reaches the next call: a context ends only in
// `Close` or a guest-requested teardown, and each ends every thread of the instance (ADR 0157, Consequences).
//
// NEUTER, run (2026-12-04, darwin/arm64): the cancelled wait abandons its read; the message is at the neutered arm, in
// `readStream.read` (then `stdinStream.read`, renamed by ADR 0158).
func TestACancelledStdinReadsBytesAreKeptForTheNextRead(t *testing.T) {
	src := newAskedSource()
	t.Cleanup(func() { close(src.feed) }) // a read the neuter strands returns, so its goroutine ends
	s := newReadStream(src)
	if s.inline {
		t.Fatalf("an embedder's reader was classed inline, so no read of it is ever in flight and this asks nothing")
	}

	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan stdinResult, 1)
	go func() { first <- readHolding(ctx, s, 8) }()
	select {
	case n := <-src.asked:
		if n != 8 {
			t.Fatalf("the read asked the source for %d bytes, want 8: one iovec's length and no more", n)
		}
	case <-time.After(stdinGuard):
		t.Fatalf("the first read never asked the source within %s", stdinGuard)
	}
	cancel()
	select {
	case got := <-first:
		if got != (stdinResult{errno: errIntr}) {
			t.Fatalf("the cancelled read answered %+v, want errIntr and no bytes", got)
		}
	case <-time.After(stdinGuard):
		t.Fatalf("the read whose context ended had not answered within %s", stdinGuard)
	}

	// The source's Read, still in flight, now returns five bytes.
	select {
	case src.feed <- []byte("hello"):
	case <-time.After(stdinGuard):
		t.Fatalf("the cancelled read's Read was no longer waiting for its bytes within %s", stdinGuard)
	}

	live := context.Background()
	for _, want := range []stdinResult{{data: "he"}, {data: "llo"}} {
		next := make(chan stdinResult, 1)
		n := uint32(len(want.data))
		if want.data == "llo" {
			n = 8 // more than is kept: the call takes what is there, and the source is not asked for the rest
		}
		go func() { next <- readHolding(live, s, n) }()
		select {
		case got := <-next:
			if got != want {
				t.Fatalf("a read of %d after the cancelled one answered %+v, want %+v", n, got, want)
			}
		case m := <-src.asked:
			t.Fatalf("the next read asked the source again, for %d bytes: the cancelled read's bytes were dropped "+
				"(constraint 2)", m)
		case <-time.After(stdinGuard):
			t.Fatalf("a read of %d after the cancelled one had not answered within %s", n, stdinGuard)
		}
	}
	select {
	case m := <-src.asked:
		t.Fatalf("the source was asked again, for %d bytes, after the kept bytes were delivered", m)
	default:
	}
}

// TestOnlyAStdinThatCannotBlockIsReadOnTheAgentsGoroutine is ADR 0157's option (ii), row by row: the sources a read of
// which returns without waiting on anything but memory or a disk are read inline, with no goroutine and no hop, and
// every other source takes the goroutine, so `Close` can end a read of it.
//
// NEUTER, run (2026-12-04, darwin/arm64): `cannotBlock` answering false for every source; the message is at
// `readerCannotBlock`, its name since ADR 0158.
func TestOnlyAStdinThatCannotBlockIsReadOnTheAgentsGoroutine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stdin")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatalf("writing the file: %v", err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("opening the file: %v", err)
	}
	t.Cleanup(func() { _ = file.Close() })
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	t.Cleanup(func() { _, _ = pr.Close(), pw.Close() })

	for _, row := range []struct {
		name   string
		r      io.Reader
		inline bool
	}{
		{"*strings.Reader", strings.NewReader("x"), true},
		{"*bytes.Reader", bytes.NewReader([]byte("x")), true},
		{"*bytes.Buffer", bytes.NewBufferString("x"), true},
		{"regular file", file, true},
		{"pipe", pr, false},
		{"embedder's reader", newAskedSource(), false},
	} {
		got := newReadStream(row.r).inline
		switch {
		case row.inline && !got:
			t.Errorf("a %s is read through a goroutine of its own, and it cannot block: the hop is paid for nothing", row.name)
		case !row.inline && got:
			t.Errorf("a %s is read on the agent's goroutine, and it can block: Close could not end a read of it "+
				"(contract §5 H-3)", row.name)
		}
	}
	if s := newReadStream(nil); s != nil {
		t.Errorf("a nil stdin built a stream (%p), want none: fd 0 answers EBADF, as it did", s)
	}
}
