// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package wasi

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// heldSink is a writer the test drives by hand: each Write reports the bytes it was given as it begins, then waits
// for the test to release it. It records whether two of its Writes were ever in flight at once.
type heldSink struct {
	begun    chan string
	release  chan struct{}
	inFlight atomic.Int32
	overlap  atomic.Bool

	mu  sync.Mutex
	got bytes.Buffer
}

func newHeldSink() *heldSink {
	return &heldSink{begun: make(chan string, 4), release: make(chan struct{})}
}

func (s *heldSink) Write(p []byte) (int, error) {
	if s.inFlight.Add(1) > 1 {
		s.overlap.Store(true)
	}
	defer s.inFlight.Add(-1)
	s.begun <- string(p)
	<-s.release
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.got.Write(p)
}

// writeResult is one `writeStream.write`'s answer.
type writeResult struct {
	n     int
	errno uint16
}

// writeHolding is one call's write as `fdWrite` makes it: the turn, then one iovec's write, then the turn given back.
func writeHolding(ctx context.Context, s *writeStream, data string) writeResult {
	if !s.acquire(ctx) {
		return writeResult{errno: errIntr}
	}
	defer s.release()
	n, err := s.write(ctx, []byte(data))
	return writeResult{n, streamErrno(err)}
}

// TestACancelledWriteFinishesBeforeTheNextWriteStarts is ADR 0158's write constraints, at the package-internal door:
// a write the context ends answers `errIntr` while the writer's Write is still blocked, it is never split or retried,
// and the next call waits for it before its own Write begins, so the writer sees the stream's bytes in order and never
// two Writes at once.
//
// **This door rather than a public one**, for ADR 0157's reason: a context ends only in `Close` or a guest-requested
// teardown, and each ends every thread of the instance, so no public door reaches the next call.
//
// The place the next call parks is `offAgentWaitsForTest`, called as a call begins to wait for a goroutine.
//
// NEUTER, run (2026-12-04, darwin/arm64): the wait for the write in flight skipped in `writeStream.write`; the message
// is at the neutered block.
func TestACancelledWriteFinishesBeforeTheNextWriteStarts(t *testing.T) {
	sink := newHeldSink()
	t.Cleanup(func() { close(sink.release) }) // a Write the test strands returns, so its goroutine ends
	s := newWriteStream(sink)
	if s.inline {
		t.Fatalf("an embedder's writer was classed inline, so no write of it is ever in flight and this asks nothing")
	}
	waits := make(chan string, 4)
	t.Cleanup(SetOffAgentWaitsForTest(func(fn string) {
		select {
		case waits <- fn:
		default: // never block a caller; this test reads each of its own as it arrives
		}
	}))

	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan writeResult, 1)
	go func() { first <- writeHolding(ctx, s, "first ") }()
	select {
	case got := <-sink.begun:
		if got != "first " {
			t.Fatalf("the writer's first Write was given %q, want %q: one iovec, whole", got, "first ")
		}
	case <-time.After(stdinGuard):
		t.Fatalf("the first write never reached the writer within %s", stdinGuard)
	}
	select {
	case <-waits: // the first call's own wait, which the cancel ends
	case <-time.After(stdinGuard):
		t.Fatalf("the first call never reached its wait for the write within %s", stdinGuard)
	}
	cancel()
	select {
	case got := <-first:
		if got != (writeResult{errno: errIntr}) {
			t.Fatalf("the cancelled write answered %+v, want errIntr and nothing written", got)
		}
	case <-time.After(stdinGuard):
		t.Fatalf("the write whose context ended had not answered within %s", stdinGuard)
	}

	next := make(chan writeResult, 1)
	go func() { next <- writeHolding(context.Background(), s, "second") }()
	select {
	case fn := <-waits:
		if fn != writeBehind {
			t.Fatalf("the next call began waiting as %q, want %q: it started a write of its own while the cancelled "+
				"one's was still in flight, two Writes of one stream at once (constraint 2)", fn, writeBehind)
		}
	case got := <-sink.begun:
		t.Fatalf("the next write began its Write (%q) while the cancelled one's was still in flight: two Writes of "+
			"one stream at once, and its bytes ahead of the earlier call's (constraint 2)", got)
	case <-time.After(stdinGuard):
		t.Fatalf("the next write neither waited for the one in flight nor began its own within %s", stdinGuard)
	}
	select {
	case got := <-sink.begun:
		t.Fatalf("the next write began its Write (%q) while the cancelled one's was still in flight", got)
	default:
	}

	sink.release <- struct{}{} // the cancelled call's Write completes
	select {
	case got := <-sink.begun:
		if got != "second" {
			t.Fatalf("the writer's second Write was given %q, want %q", got, "second")
		}
	case <-time.After(stdinGuard):
		t.Fatalf("the next write did not begin within %s of the cancelled one's completing", stdinGuard)
	}
	sink.release <- struct{}{}
	select {
	case got := <-next:
		if got != (writeResult{n: len("second")}) {
			t.Fatalf("the next write answered %+v, want all %d bytes written", got, len("second"))
		}
	case <-time.After(stdinGuard):
		t.Fatalf("the next write had not answered within %s", stdinGuard)
	}
	if sink.overlap.Load() {
		t.Errorf("two of the writer's Writes were in flight at once")
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if got := sink.got.String(); got != "first second" {
		t.Errorf("the writer received %q, want %q: each write once, whole, in the guest's order", got, "first second")
	}
}

// uncomparableWriter is a writer whose dynamic type is not comparable, which an interface comparison panics on.
type uncomparableWriter struct {
	lines []string // a slice field: what makes the type uncomparable
}

func (w uncomparableWriter) Write(p []byte) (int, error) { return len(p), nil }

// TestOnlyAWriterThatCannotBlockIsWrittenOnTheAgentsGoroutine is ADR 0158's option (i), row by row: the writers a
// write of which returns without waiting on anything but memory or a disk are written inline, with no goroutine and no
// hop, and every other writer takes the goroutine, so `Close` can end a write of it. `Stdout` and `Stderr` naming one
// writer are one stream, so two agents writing it take one turn.
//
// NEUTERS, run (2026-12-04, darwin/arm64): `writerCannotBlock` answering each way for every writer; the messages are at
// `writerCannotBlock`.
func TestOnlyAWriterThatCannotBlockIsWrittenOnTheAgentsGoroutine(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatalf("creating the file: %v", err)
	}
	t.Cleanup(func() { _ = file.Close() })
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	t.Cleanup(func() { _, _ = pr.Close(), pw.Close() })

	for _, row := range []struct {
		name   string
		w      io.Writer
		inline bool
	}{
		{"a *bytes.Buffer", new(bytes.Buffer), true},
		{"a *strings.Builder", new(strings.Builder), true},
		{"io.Discard", io.Discard, true},
		{"a regular file", file, true},
		{"a pipe", pw, false},
		{"an embedder's writer", newHeldSink(), false},
	} {
		got := newWriteStream(row.w).inline
		switch {
		case row.inline && !got:
			t.Errorf("%s is written through a goroutine of its own, and it cannot block: the hop is paid for nothing",
				row.name)
		case !row.inline && got:
			t.Errorf("%s is written on the agent's goroutine, and it can block: Close could not end a write of it "+
				"(contract §5 H-3)", row.name)
		}
	}
	if s := newWriteStream(nil); s != nil {
		t.Errorf("a nil writer built a stream (%p), want none: its fd answers EBADF, as it did", s)
	}

	one, other := newHeldSink(), newHeldSink()
	for _, row := range []struct {
		name         string
		stdout, errw io.Writer
		shared       bool
	}{
		{"one writer as both", one, one, true},
		{"two writers", one, other, false},
		{
			"an uncomparable writer as both",
			uncomparableWriter{lines: []string{"x"}},
			uncomparableWriter{lines: []string{"x"}},
			false,
		},
		{"no stderr", one, nil, false},
	} {
		h := newHost(Config{Stdout: row.stdout, Stderr: row.errw})
		if got := h.stdout == h.stderr && h.stdout != nil; got != row.shared {
			t.Errorf("%s: stdout and stderr are one stream = %v, want %v: a writer named twice is one stream, so two "+
				"agents writing it through fd 1 and fd 2 take one turn", row.name, got, row.shared)
		}
	}
}
