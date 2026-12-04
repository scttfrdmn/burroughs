// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package wasi

import (
	"bytes"
	"context"
	"io"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
)

// errIntr is preview 1's `intr`, an interrupted call: what a call that waits outside the engine answers when its
// context ends ([ADR 0157], choice α; [ADR 0158]). It is never pushed to the guest. A context ends only in `Close` or
// in a guest-requested teardown, and each marks every live thread terminal before it cancels, so `callHost`'s poll on
// the way back ends the agent as `interp.ErrTerminated` and the value is discarded. A nil error is what keeps it out of
// the fault slot: returned as the host function's error it would be a host trap, for the reason the spawn door's
// `ErrClosed` branch gives.
//
// [ADR 0157]: ../../docs/decisions/0157-a-preview-1-fd-read-on-stdin-waits-on-its-context-while-a-goroutine-reads-only-what-it-asked-for-so-close-ends-a-thread-parked-there-and-a-cancelled-read-keeps-its-bytes.md
// [ADR 0158]: ../../docs/decisions/0158-every-preview-1-host-call-that-can-wait-outside-the-engine-waits-on-its-context-while-a-goroutine-makes-the-call-and-a-census-keyed-by-host-function-says-how-shutdown-reaches-each.md
const errIntr uint16 = 27

// readStream is a source `fd_read` reads so that `Close` can end a call parked on it (contract §5 H-3): fd 0's, the
// embedder's reader ([ADR 0157], grave [#1492]), and since [ADR 0158] an opened file's that is neither regular nor a
// directory, a FIFO or a device (grave [#1499]). It was `stdinStream` until it served more than stdin.
//
// # The defect it repairs
//
// `fdRead` read stdin with `readSome` on the calling agent's goroutine and watched no context. So a `Close` while an
// agent was parked on a stdin that never delivers cancelled a context nobody read, waited out the engine's bound and
// returned `ErrCloseIncomplete`, and the agent stayed parked. A FIFO with no data was the same case one fd over.
//
// # How a read goes now
//
//   - **One call at a time.** `fdRead` holds the turn for its whole call, so one call's bytes are one run of the
//     stream, and the fields below the turn are the holder's alone. The wait for it selects on the context.
//   - **Never ahead of the guest.** A read of the source starts only when a call has nothing kept and nothing in
//     flight, and asks for one iovec's length.
//   - **On the agent's goroutine, when the source cannot block** (`inline`). Otherwise on a goroutine of its own
//     (`startRead`), and the call waits on its result and on its context.
//   - **Nothing a cancelled call left in flight is lost.** The next call waits for that read rather than starting
//     another, and what does not fit its iovec is kept for the call after.
//
// **The table entry pointing at this is immutable, and this is not**, which is the fd table's note beside `host.mu`
// with its obligation met the other way: an `fdEntry` field is still set once, and the stream it points at
// synchronises itself, through its turn, as an `*os.File` does through its own.
//
// [ADR 0157]: ../../docs/decisions/0157-a-preview-1-fd-read-on-stdin-waits-on-its-context-while-a-goroutine-reads-only-what-it-asked-for-so-close-ends-a-thread-parked-there-and-a-cancelled-read-keeps-its-bytes.md
// [ADR 0158]: ../../docs/decisions/0158-every-preview-1-host-call-that-can-wait-outside-the-engine-waits-on-its-context-while-a-goroutine-makes-the-call-and-a-census-keyed-by-host-function-says-how-shutdown-reaches-each.md
// [#1492]: https://github.com/scttfrdmn/burroughs/issues/1492
// [#1499]: https://github.com/scttfrdmn/burroughs/issues/1499
type readStream struct {
	r io.Reader

	// inline is set at construction when r cannot block indefinitely (`readerCannotBlock`), and then r is read on the
	// agent's goroutine through `readSome`, exactly as before: no goroutine, and no hop.
	inline bool

	// turn has one slot, and the call holding it is the only one reading the stream.
	turn chan struct{}

	// result is the one slot a read on its own goroutine delivers to. One for the stream's life, because at most one
	// read is ever in flight.
	result chan readOutcome

	// The turn holder's alone. reading is set while a started read has not yet been received from result, and kept is
	// what a received read returned that no call has taken.
	reading bool
	kept    readOutcome
	hasKept bool
}

// readOutcome is one read's outcome, as `readSome` reports it, or the panic its `Read` raised.
type readOutcome struct {
	data     []byte
	eof      bool
	errno    uint16
	panicked any
}

// newReadStream builds a read stream over r. A nil r builds none, so fd 0 answers `EBADF`, as a nil reader did.
func newReadStream(r io.Reader) *readStream {
	if r == nil {
		return nil
	}
	return &readStream{
		r:      r,
		inline: readerCannotBlock(r),
		turn:   make(chan struct{}, 1),
		result: make(chan readOutcome, 1),
	}
}

// readerCannotBlock reports whether a read of r returns without waiting for anything but memory or a disk ([ADR
// 0157], option ii): the in-memory readers, and a regular file, whose read is a disk read. A closed list, so an
// unknown type takes the goroutine: a misclassification can cost a hop, never interruptibility.
//
// NEUTER, run (2026-12-04, darwin/arm64): return false for every source, and
// TestOnlyAStdinThatCannotBlockIsReadOnTheAgentsGoroutine fails in its four inline rows, "a *strings.Reader is read
// through a goroutine of its own, and it cannot block: the hop is paid for nothing" and likewise for *bytes.Reader,
// *bytes.Buffer and a regular file.
//
// [ADR 0157]: ../../docs/decisions/0157-a-preview-1-fd-read-on-stdin-waits-on-its-context-while-a-goroutine-reads-only-what-it-asked-for-so-close-ends-a-thread-parked-there-and-a-cancelled-read-keeps-its-bytes.md
func readerCannotBlock(r io.Reader) bool {
	switch s := r.(type) {
	case *bytes.Reader, *bytes.Buffer, *strings.Reader:
		return true
	case *os.File:
		return isRegularFile(s)
	}
	return false
}

// isRegularFile reports whether f stats as a regular file, the one kind of `*os.File` whose read or write is a disk's.
func isRegularFile(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode().IsRegular()
}

// takeTurn takes a stream's one-slot turn, and reports false, having taken nothing, if ctx ended first. A call waiting
// behind one parked on the stream is a call `Close` must end too. The first, non-blocking attempt is the uncontended
// case, every call of a run with one agent on the stream, and it costs no `select` on the context.
func takeTurn(ctx context.Context, turn chan struct{}) bool {
	select {
	case turn <- struct{}{}:
		return true
	default:
	}
	select {
	case turn <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// acquire takes the read stream's turn (`takeTurn`).
func (s *readStream) acquire(ctx context.Context) bool { return takeTurn(ctx, s.turn) }

// release gives the turn back.
func (s *readStream) release() { <-s.turn }

// read reads up to n bytes for the call holding the turn, answering as `readSome` does, or `errIntr`, having read
// nothing new, if ctx ends first. The order is [ADR 0157]'s Choice 3: what is kept, then the read in flight, then a
// context that has ended, then a new read.
//
// [ADR 0157]: ../../docs/decisions/0157-a-preview-1-fd-read-on-stdin-waits-on-its-context-while-a-goroutine-reads-only-what-it-asked-for-so-close-ends-a-thread-parked-there-and-a-cancelled-read-keeps-its-bytes.md
func (s *readStream) read(ctx context.Context, n uint32) (data []byte, eof bool, errno uint16) {
	if !s.hasKept {
		if !s.reading {
			// A new read would take bytes from the source, and a call whose context has ended has no agent left to
			// give them to (constraint 1).
			if ctx.Err() != nil {
				return nil, false, errIntr
			}
			if s.inline {
				return readSome(s.r, n)
			}
			s.startRead(n)
		}
		offAgentWaits("fd_read")
		select {
		case got := <-s.result:
			s.reading = false
			s.kept, s.hasKept = got, true
		case <-ctx.Done():
			// The read stays in flight, and the next call takes its result rather than asking the source again.
			//
			// NEUTER, run (2026-12-04, darwin/arm64): this arm on a channel that never fires, and the root package's
			// TestCloseEndsAThreadParkedReadingAStdinThatNeverDelivers fails after 10s with "Close = burroughs: Close
			// tore down with calls still cancelling: … 2 thread(s) still live: thread 1 (no caller in it); thread 2
			// (1 caller(s): 1 suspended in a host call or a wait); 1 host call(s) in flight. … want nil: the reading
			// thread is parked in fd_read on a stdin that never delivers, and contract §5 H-3 says Close MUST
			// interrupt it". Rerun under ADR 0158 (2026-12-04, darwin/arm64), and TestCloseEndsAThreadParkedOnAFIFO
			// fails in its read row after 10s with "Close = burroughs: Close tore down with calls still cancelling: …
			// want nil: _start is parked in fd_read of a FIFO, and contract §5 H-3 says Close MUST interrupt it".
			//
			// NEUTER, run (2026-12-04, darwin/arm64): `s.reading, s.result = false, make(chan stdinRead, 1)` here,
			// abandoning the read and its slot, and TestACancelledStdinReadsBytesAreKeptForTheNextRead fails with "the
			// next read asked the source again, for 2 bytes: the cancelled read's bytes were dropped (constraint 2)".
			// `s.reading = false` alone, keeping the slot, loses no bytes but starts a second read beside the first,
			// and the same witness caught it in 47 of 50 runs: the second Read's ask races the check that looks for it.
			return nil, false, errIntr
		}
	}
	return s.deliver(n)
}

// deliver hands the call up to n bytes of what was kept, and the read's end with the last of them.
func (s *readStream) deliver(n uint32) (data []byte, eof bool, errno uint16) {
	k := s.kept
	if uint32(len(k.data)) > n {
		s.kept.data = k.data[n:]
		return k.data[:n], false, errSuccess
	}
	s.kept, s.hasKept = readOutcome{}, false
	if k.panicked != nil {
		// The embedder's panic, re-raised where its `Read` would have raised it before (ADR 0070).
		panic(k.panicked)
	}
	return k.data, k.eof, k.errno
}

// startRead starts one read of n bytes on a goroutine of its own. The caller holds the turn, and no read is in flight.
//
// # The goroutine
//
// It is authorised by ADR 0157 in `internal/testenv`'s census (`TestEveryEngineGoroutineIsAtASiteADecisionAuthorises`),
// and ADR 0158 extends it to an opened file that can block. It runs `readSome`, the read the agent ran before, into a
// buffer of its own, and sends the outcome on the stream's one-slot channel, which never blocks: at most one read is
// in flight. **It runs no guest code and touches no guest memory**: it holds the reader, n and the channel, and no
// reference to the stream, the host, the instance or a `Caller`. The call that takes its result writes the bytes, on
// its own agent and through its own `Caller`.
//
// It ends when its `Read` returns, which a reader that never delivers never does. `Close` does not wait for it: the
// call's wait selects on its context, so the agent ends without it, and what it reads after that goes to a channel only
// the closed run's host references.
//
// NEUTER, run (2026-12-04, darwin/arm64): `readSome(r, 64<<10)` here, a read ahead of what the call asked for, and the
// root package's TestAGuestReadingStdinLeavesWhatItDidNotAskForInTheSource fails in its pipe and reader rows with "the
// source holds \"\" after the run, want \"efgh\": the run read ahead of its guest". Its file row passes, being read
// inline.
func (s *readStream) startRead(n uint32) {
	s.reading = true
	r, out := s.r, s.result
	go func() {
		var got readOutcome
		defer func() {
			if p := recover(); p != nil {
				got = readOutcome{panicked: p}
			}
			out <- got
		}()
		got.data, got.eof, got.errno = readSome(r, n)
	}()
}

// writeStream is a sink `fd_write` writes so that `Close` can end a call parked on it (contract §5 H-3; [ADR 0158],
// grave [#1499]): fd 1's and fd 2's, the embedder's writers, and a file opened for writing under a scratch grant.
//
// # The defect it repairs
//
// `fdWrite` called the writer through `sink` on the agent's goroutine and watched no context, so a `Close` while an
// agent was parked writing a stdout that never accepts waited out the engine's bound and returned `ErrCloseIncomplete`.
//
// # How a write goes now
//
//   - **One call at a time**, through the turn, as `readStream` does.
//   - **On the agent's goroutine, when the writer cannot block** (`inline`, `writerCannotBlock`). Otherwise the copy
//     the call took of guest memory is written on a goroutine of its own (`startWrite`), and the call waits on its
//     outcome and on its context.
//   - **A write is never split, and the next one is ordered after it.** A call the context ends leaves its write in
//     flight. The next call waits for that write's outcome and drops it before it writes, so the writer receives a
//     stream's bytes in the guest's order and never two `Write`s at once.
//
// [ADR 0158]: ../../docs/decisions/0158-every-preview-1-host-call-that-can-wait-outside-the-engine-waits-on-its-context-while-a-goroutine-makes-the-call-and-a-census-keyed-by-host-function-says-how-shutdown-reaches-each.md
// [#1499]: https://github.com/scttfrdmn/burroughs/issues/1499
type writeStream struct {
	w io.Writer

	// inline is set at construction when w cannot block (`writerCannotBlock`), and then w is written on the agent's
	// goroutine through `sink`, exactly as before.
	inline bool

	// turn has one slot, and the call holding it is the only one writing the stream.
	turn chan struct{}

	// result is the one slot a write on its own goroutine delivers to; at most one write is ever in flight.
	result chan writeOutcome

	// writing is the turn holder's: set while a started write has not yet been received from result.
	writing bool
}

// writeOutcome is one write's outcome, as `sink` reports it, or the panic its `Write` raised.
type writeOutcome struct {
	n        int
	errno    uint16
	panicked any
}

// newWriteStream builds a write stream over w. A nil w builds none, so its fd answers `EBADF`, as a nil writer did.
func newWriteStream(w io.Writer) *writeStream {
	if w == nil {
		return nil
	}
	return &writeStream{
		w:      w,
		inline: writerCannotBlock(w),
		turn:   make(chan struct{}, 1),
		result: make(chan writeOutcome, 1),
	}
}

// writerCannotBlock reports whether a write to w returns without waiting for anything but memory or a disk ([ADR
// 0158], option i): the in-memory writers, `io.Discard`, and a regular file. A closed list, so an unknown type takes
// the goroutine, the safe direction. A pipe and a terminal can block: a full pipe waits for its reader, and a terminal
// for its flow control.
//
// NEUTER, run (2026-12-04, darwin/arm64): return false for every writer, and
// TestOnlyAWriterThatCannotBlockIsWrittenOnTheAgentsGoroutine fails in its four inline rows, "a *bytes.Buffer is written
// through a goroutine of its own, and it cannot block: the hop is paid for nothing" and likewise for a *strings.Builder,
// io.Discard and a regular file, and TestOnlyATargetThatCannotBlockIsOpenedOnTheAgentsGoroutine with "a regular file
// opened writable's write stream writes inline = false, want true". Return true for every writer, the defect, and the
// first fails in its pipe and embedder rows, "a pipe is written on the agent's goroutine, and it can block: Close could
// not end a write of it (contract §5 H-3)", and the root package's TestCloseEndsAThreadParkedWritingAStdoutThatNeverAccepts
// fails after 10s at its Close.
//
// [ADR 0158]: ../../docs/decisions/0158-every-preview-1-host-call-that-can-wait-outside-the-engine-waits-on-its-context-while-a-goroutine-makes-the-call-and-a-census-keyed-by-host-function-says-how-shutdown-reaches-each.md
func writerCannotBlock(w io.Writer) bool {
	switch s := w.(type) {
	case *bytes.Buffer, *strings.Builder:
		return true
	case *os.File:
		return isRegularFile(s)
	}
	return w == io.Discard
}

// sameWriter reports whether a and b are one writer, so that `Stdout` and `Stderr` naming one value are one stream.
// An interface comparison of a type that is not comparable panics, so the type is asked first.
func sameWriter(a, b io.Writer) bool {
	if a == nil || b == nil {
		return false
	}
	ta := reflect.TypeOf(a)
	return ta == reflect.TypeOf(b) && ta.Comparable() && a == b
}

// acquire takes the write stream's turn (`takeTurn`).
func (s *writeStream) acquire(ctx context.Context) bool { return takeTurn(ctx, s.turn) }

// release gives the turn back.
func (s *writeStream) release() { <-s.turn }

// write writes data for the call holding the turn, answering as `sink` does, or `errIntr`, having written nothing,
// if ctx ends first. The order is [ADR 0158]'s Choice 3: a write in flight, then a context that has ended, then the
// write.
//
// [ADR 0158]: ../../docs/decisions/0158-every-preview-1-host-call-that-can-wait-outside-the-engine-waits-on-its-context-while-a-goroutine-makes-the-call-and-a-census-keyed-by-host-function-says-how-shutdown-reaches-each.md
func (s *writeStream) write(ctx context.Context, data []byte) (n int, errno uint16) {
	if s.writing {
		// A cancelled call's write is still in flight. This one is ordered after it (constraint 2), and its outcome,
		// a panic included, belonged to a call that has ended.
		//
		// NEUTER, run (2026-12-04, darwin/arm64): skip this block, and TestACancelledWriteFinishesBeforeTheNextWriteStarts
		// fails in 5 of 5 runs with "the next call began waiting as \"fd_write\", want \"fd_write, behind a write in
		// flight\": it started a write of its own while the cancelled one's was still in flight, two Writes of one
		// stream at once (constraint 2)". Before the seam named this wait apart, the same neuter passed that step and
		// was caught only by the writer's own overlap check, "two of the writer's Writes were in flight at once".
		offAgentWaits(writeBehind)
		select {
		case <-s.result:
			s.writing = false
		case <-ctx.Done():
			return 0, errIntr
		}
	}
	if ctx.Err() != nil {
		return 0, errIntr
	}
	if s.inline {
		return sink(s.w, data)
	}
	s.startWrite(data)
	offAgentWaits("fd_write")
	select {
	case got := <-s.result:
		s.writing = false
		if got.panicked != nil {
			// The embedder's panic, re-raised where its `Write` would have raised it before (ADR 0070).
			panic(got.panicked)
		}
		return got.n, got.errno
	case <-ctx.Done():
		// The write stays in flight, and the next call waits for it before it writes.
		//
		// NEUTER, run (2026-12-04, darwin/arm64): this arm on a channel that never fires, and the root package's
		// TestCloseEndsAThreadParkedWritingAStdoutThatNeverAccepts fails after 10s with "Close = burroughs: Close tore
		// down with calls still cancelling: … 1 thread(s) still live: thread 1 (1 caller(s): 1 suspended in a host call
		// or a wait); 1 host call(s) in flight. … want nil: _start is parked in fd_write on a stdout that never
		// accepts, and contract §5 H-3 says Close MUST interrupt it".
		return 0, errIntr
	}
}

// startWrite starts one write of data on a goroutine of its own. The caller holds the turn, and no write is in flight.
//
// # The goroutine
//
// It is authorised by ADR 0158 in `internal/testenv`'s census (`TestEveryEngineGoroutineIsAtASiteADecisionAuthorises`).
// It runs `sink`, the write the agent ran before, and sends the outcome on the stream's one-slot channel, which never
// blocks: at most one write is in flight. **It runs no guest code and touches no guest memory**: data is the copy
// `Caller.Read` returned, and it holds the writer, that copy and the channel, and no reference to the stream, the host,
// the instance or a `Caller`.
//
// It ends when its `Write` returns, which a writer that never accepts never does. `Close` does not wait for it.
func (s *writeStream) startWrite(data []byte) {
	s.writing = true
	w, out := s.w, s.result
	go func() {
		var got writeOutcome
		defer func() {
			if p := recover(); p != nil {
				got = writeOutcome{panicked: p}
			}
			out <- got
		}()
		got.n, got.errno = sink(w, data)
	}()
}

// offAgentWaitsForTest, when set, is called on the agent's goroutine as a call begins to wait for a goroutine of its
// own (a read, a write or an open, [ADR 0158]), with the preview-1 function's name, or `writeBehind` for a write
// waiting on another call's write still in flight. It is the place a root-package witness waits on for a FIFO, which
// has no embedder method to signal from. Nil in every non-test run, and an atomic
// pointer for `interp`'s `spawnWaitsForTest`'s reason: an agent another test left running could reach the read.
//
// [ADR 0158]: ../../docs/decisions/0158-every-preview-1-host-call-that-can-wait-outside-the-engine-waits-on-its-context-while-a-goroutine-makes-the-call-and-a-census-keyed-by-host-function-says-how-shutdown-reaches-each.md
var offAgentWaitsForTest atomic.Pointer[func(fn string)]

// writeBehind is what `offAgentWaitsForTest` is called with when a write waits for a cancelled call's write.
const writeBehind = "fd_write, behind a write in flight"

// SetOffAgentWaitsForTest installs f as the `offAgentWaitsForTest` seam, for a witness outside this package (the root
// package's H-3 witnesses, ADR 0158), and returns the function that removes it. `interp.SetJoinWaitsForTest`'s shape.
func SetOffAgentWaitsForTest(f func(fn string)) (restore func()) {
	offAgentWaitsForTest.Store(&f)
	return func() { offAgentWaitsForTest.Store(nil) }
}

// offAgentWaits calls the seam, if one is installed.
func offAgentWaits(fn string) {
	if f := offAgentWaitsForTest.Load(); f != nil {
		(*f)(fn)
	}
}
