// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"bytes"
	"io"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// stdioGuard bounds every wait these tests make on the stream: a write that never returns, or one that is never
// made, fails here rather than hanging the run.
const stdioGuard = 30 * time.Second

// gatedWriter is a stdout whose every Write reports its bytes, then waits for one release, then keeps them.
type gatedWriter struct {
	began   chan string
	release chan struct{}
	mu      sync.Mutex
	got     []string
}

func newGatedWriter(t *testing.T) *gatedWriter {
	t.Helper()
	w := &gatedWriter{began: make(chan string, 4), release: make(chan struct{})}
	t.Cleanup(func() { close(w.release) })
	return w
}

func (w *gatedWriter) Write(p []byte) (int, error) {
	w.began <- string(p)
	<-w.release
	w.mu.Lock()
	w.got = append(w.got, string(p))
	w.mu.Unlock()
	return len(p), nil
}

func (w *gatedWriter) written() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.got)
}

// awaitWithin receives from ch within stdioGuard, or fails with why.
func awaitWithin[T any](t *testing.T, ch <-chan T, why string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(stdioGuard):
		t.Fatalf("after %s, %s", stdioGuard, why)
	}
	panic("unreachable")
}

// copyCall is one stream built-in's return.
type copyCall struct {
	vals []interp.Value
	err  error
}

// stdioFixture is a guest's stream to a write-via-stream over a writer that can block, short of a guest. The guest's
// one memory holds "one\n" at stdioFirst and "two\n" at stdioSecond: the copy reads a write's bytes through the
// reader's caller, since both buffers are in it (`driveStreamCopyLocked`), so the two writes, standing for two agents
// of the guest, are made through one caller.
type stdioFixture struct {
	h  *asyncHandles
	w  *gatedWriter
	wi int32
	fe *readableFutureEnd
	c  *interp.CanonCaller
}

const (
	stdioFirst  = 128
	stdioSecond = 132
)

func newStdioFixture(t *testing.T) stdioFixture {
	t.Helper()
	var f stdioFixture
	var err error
	if f.c, err = interp.NewCanonCallerForTest(1); err != nil {
		t.Fatalf("harness caller: %v", err)
	}
	if werr := f.c.Write(stdioFirst, []byte("one\ntwo\n")); werr != nil {
		t.Fatalf("seeding src: %v", werr)
	}
	f.h = newAsyncHandles()
	ret, err := streamNew(f.h, byteElem)(f.c, nil)
	if err != nil {
		t.Fatalf("stream.new: %v", err)
	}
	packed := uint64(ret[0].Int64())
	ri := int32(packed & 0xffffffff)
	f.wi = int32(packed >> 32)
	f.w = newGatedWriter(t)
	out := newStdioOut(f.w)
	if out.stream == nil {
		t.Fatal("a writer of an unknown type was classed as one that cannot block, so nothing here is written off " +
			"the agent")
	}
	ret, err = writeViaStream(out)(f.h)(f.c, []interp.Value{interp.I32(ri)})
	if err != nil {
		t.Fatalf("write-via-stream: %v", err)
	}
	f.fe, _ = handleAt[*readableFutureEnd](f.h, uint32(ret[0].Int32()))
	if f.fe == nil {
		t.Fatal("write-via-stream minted no future")
	}
	return f
}

// goCanon runs a stream built-in on its own goroutine, as an agent would, and hands back its return.
func goCanon(fn interp.CanonFunc, c *interp.CanonCaller, args ...interp.Value) <-chan copyCall {
	done := make(chan copyCall, 1)
	go func() {
		vals, err := fn(c, args)
		done <- copyCall{vals, err}
	}()
	return done
}

// write is stream.write of the 4 bytes at src.
func (f stdioFixture) write(src int32) <-chan copyCall {
	return goCanon(streamWrite(f.h, byteElem), f.c, interp.I32(f.wi), interp.I32(src), interp.I32(4))
}

// futureResolved reads the future's state under the lock.
func (f stdioFixture) futureResolved() bool {
	f.h.mu.Lock()
	defer f.h.mu.Unlock()
	return f.fe.resolved
}

// completedWith asserts a stream.write's inline return is COMPLETED with progress 4.
func completedWith(t *testing.T, r copyCall, which string) {
	t.Helper()
	if r.err != nil {
		t.Fatalf("%s: %v", which, r.err)
	}
	if got := uint32(r.vals[0].Int32()); got != 4<<4 {
		t.Fatalf("%s = %#x, want COMPLETED with progress 4 (%#x)", which, got, 4<<4)
	}
}

// TestAStdioWriteThatCanBlockIsMadeWithTheLockReleased is ADR 0159's mechanism for WASI 0.3's write-via-stream over a
// writer that can block (grave #1502's gap 2), at the seam, short of a guest. A copy into the host's stdout keeps its
// bytes, and the stream.write that drove it writes them once it has released the instance's lock: Close's first step
// takes that lock (CancelAll), so a Write made under it that never returned hung Close before it could cancel anything.
//
// While the bytes are being written:
//
//   - **the lock is free**, which is the repair itself;
//   - **a second stream.write parks**, BLOCKED, because the host's read is not re-armed until the bytes are written,
//     and the first write's flush drives it and writes its bytes next, in order;
//   - **a writer's drop is held**, and the future resolves only once the bytes are written, so a guest that awaits it
//     and then returns has had its output reach the stdout.
func TestAStdioWriteThatCanBlockIsMadeWithTheLockReleased(t *testing.T) {
	t.Run("a write arriving meanwhile parks and is written next", func(t *testing.T) {
		f := newStdioFixture(t)
		first := f.write(stdioFirst)
		if got := awaitWithin(t, f.w.began, "the first stream.write's bytes had not reached the stdout"); got != "one\n" {
			t.Fatalf("the stdout's first Write got %q, want %q", got, "one\n")
		}
		if !f.h.mu.TryLock() {
			t.Fatal("the instance's lock is held while the stdout's Write is in flight, so Close's CancelAll would wait " +
				"for the Write (grave #1502's gap 2)")
		}
		f.h.mu.Unlock()

		second := awaitWithin(t, f.write(stdioSecond), "the second stream.write, arriving while the first's bytes were "+
			"being written, had not returned: it completed against a read that should not have been pending, and its "+
			"flush waits for the first's turn")
		if second.err != nil {
			t.Fatalf("the second stream.write: %v", second.err)
		}
		if got := uint32(second.vals[0].Int32()); got != asyncBlocked {
			t.Fatalf("the second stream.write = %#x, want BLOCKED (%#x): the host's read must not be pending while "+
				"the first's bytes are unwritten", got, uint32(asyncBlocked))
		}

		f.w.release <- struct{}{}
		if got := awaitWithin(t, f.w.began, "the write that parked while the first was being written had not been "+
			"written: the flush that owed it settled without driving it"); got != "two\n" {
			t.Fatalf("the stdout's second Write got %q, want %q", got, "two\n")
		}
		f.w.release <- struct{}{}
		completedWith(t, awaitWithin(t, first, "the first stream.write had not returned"), "the first stream.write")
		if got, want := f.w.written(), []string{"one\n", "two\n"}; !slices.Equal(got, want) {
			t.Errorf("the stdout got %q, want %q", got, want)
		}
		f.h.mu.Lock()
		e, _ := handleAt[*writableStreamEnd](f.h, uint32(f.wi))
		parked := e != nil && e.resolved && e.result == copyCompleted && e.progress == 4
		f.h.mu.Unlock()
		if !parked {
			t.Error("the parked stream.write has no COMPLETED event with progress 4 for its waitable-set.wait")
		}
		if f.futureResolved() {
			t.Error("write-via-stream's future resolved with the writer still open")
		}
	})

	t.Run("a writer's drop meanwhile resolves the future once the bytes are written", func(t *testing.T) {
		f := newStdioFixture(t)
		first := f.write(stdioFirst)
		awaitWithin(t, f.w.began, "the first stream.write's bytes had not reached the stdout")
		dropped := awaitWithin(t, goCanon(streamDropWritable(f.h, byteElem), f.c, interp.I32(f.wi)),
			"stream.drop-writable had not returned while the stdout's Write was in flight")
		if dropped.err != nil {
			t.Fatalf("stream.drop-writable: %v", dropped.err)
		}
		if f.futureResolved() {
			t.Fatal("write-via-stream's future resolved at the writer's drop with the bytes still unwritten: a guest " +
				"that awaits it and returns can end before its output reaches the stdout")
		}
		f.w.release <- struct{}{}
		completedWith(t, awaitWithin(t, first, "the first stream.write had not returned"), "the first stream.write")
		if !f.futureResolved() {
			t.Error("the writer's drop was held for the flush, and the flush did not resolve the future")
		}
		if got, want := f.w.written(), []string{"one\n"}; !slices.Equal(got, want) {
			t.Errorf("the stdout got %q, want %q", got, want)
		}
	})
}

// TestOnlyAPairThatCannotBlockIsWrittenOnTheAgentsGoroutine is ADR 0159's classification of a loaded Component's
// stdout and stderr, which share one lock (ADR 0137, `SerialWriters`). A write of either waits for the lock while its
// sibling's write holds it, so a writer that cannot block, paired with one that can, is written off the agent too:
// classed alone, its inline write would wait for the lock behind a sibling's write that never returned, on the agent's
// goroutine, where no shutdown reaches it.
func TestOnlyAPairThatCannotBlockIsWrittenOnTheAgentsGoroutine(t *testing.T) {
	inline := func(w io.Writer) bool { return newStdioOut(w).stream == nil }
	for _, c := range []struct {
		name           string
		stdout, stderr io.Writer
		want           bool
	}{
		{"two writers that cannot block", io.Discard, &bytes.Buffer{}, true},
		{"one that cannot block beside one that can", io.Discard, newGatedWriter(t), false},
		{"two that can block", newGatedWriter(t), newGatedWriter(t), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			sout, serr := SerialWriters(c.stdout, c.stderr)
			if got := inline(sout); got != c.want {
				t.Errorf("the stdout is written on the agent's goroutine: %v, want %v", got, c.want)
			}
			if got := inline(serr); got != c.want {
				t.Errorf("the stderr is written on the agent's goroutine: %v, want %v", got, c.want)
			}
		})
	}
	if !inline(io.Discard) || inline(newGatedWriter(t)) {
		t.Error("a writer outside a pair is not classed as preview 1 classes it (wasi.WriterCannotBlock)")
	}
}
