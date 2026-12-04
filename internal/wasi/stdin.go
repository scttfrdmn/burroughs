// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package wasi

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
)

// errIntr is preview 1's `intr`, an interrupted call: what `fd_read` on stdin answers when its context ends ([ADR
// 0157], choice α). It is never pushed to the guest. A context ends only in `Close` or in a guest-requested teardown,
// and each marks every live thread terminal before it cancels, so `callHost`'s poll on the way back ends the agent as
// `interp.ErrTerminated` and the value is discarded. A nil error is what keeps it out of the fault slot: returned as
// the host function's error it would be a host trap, for the reason the spawn door's `ErrClosed` branch gives.
//
// [ADR 0157]: ../../docs/decisions/0157-a-preview-1-fd-read-on-stdin-waits-on-its-context-while-a-goroutine-reads-only-what-it-asked-for-so-close-ends-a-thread-parked-there-and-a-cancelled-read-keeps-its-bytes.md
const errIntr uint16 = 27

// stdinStream is fd 0's source for one run: the embedder's reader, read so that `Close` can end an `fd_read` parked on
// it (contract §5 H-3; [ADR 0157], grave [#1492]).
//
// # The defect it repairs
//
// `fdRead` read stdin with `readSome` on the calling agent's goroutine and watched no context. So a `Close` while an
// agent was parked on a stdin that never delivers cancelled a context nobody read, waited out the engine's bound and
// returned `ErrCloseIncomplete`, and the agent stayed parked.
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
// [#1492]: https://github.com/scttfrdmn/burroughs/issues/1492
type stdinStream struct {
	r io.Reader

	// inline is set at construction when r cannot block indefinitely (`cannotBlock`), and then r is read on the
	// agent's goroutine through `readSome`, exactly as before: no goroutine, and no hop.
	inline bool

	// turn has one slot, and the call holding it is the only one reading the stream.
	turn chan struct{}

	// result is the one slot a read on its own goroutine delivers to. One for the stream's life, because at most one
	// read is ever in flight.
	result chan stdinRead

	// The turn holder's alone. reading is set while a started read has not yet been received from result, and kept is
	// what a received read returned that no call has taken.
	reading bool
	kept    stdinRead
	hasKept bool
}

// stdinRead is one read's outcome, as `readSome` reports it, or the panic its `Read` raised.
type stdinRead struct {
	data     []byte
	eof      bool
	errno    uint16
	panicked any
}

// newStdinStream builds fd 0's stream over r. A nil r builds none, so fd 0 answers `EBADF`, as a nil reader did.
func newStdinStream(r io.Reader) *stdinStream {
	if r == nil {
		return nil
	}
	return &stdinStream{
		r:      r,
		inline: cannotBlock(r),
		turn:   make(chan struct{}, 1),
		result: make(chan stdinRead, 1),
	}
}

// cannotBlock reports whether a read of r returns without waiting for anything but memory or a disk ([ADR 0157],
// option ii): the in-memory readers, and a regular file, whose read is a disk read. A closed list, so an unknown type
// takes the goroutine: a misclassification can cost a hop, never interruptibility.
//
// NEUTER, run (2026-12-04, darwin/arm64): return false for every source, and
// TestOnlyAStdinThatCannotBlockIsReadOnTheAgentsGoroutine fails in its four inline rows, "a *strings.Reader is read
// through a goroutine of its own, and it cannot block: the hop is paid for nothing" and likewise for *bytes.Reader,
// *bytes.Buffer and a regular file.
//
// [ADR 0157]: ../../docs/decisions/0157-a-preview-1-fd-read-on-stdin-waits-on-its-context-while-a-goroutine-reads-only-what-it-asked-for-so-close-ends-a-thread-parked-there-and-a-cancelled-read-keeps-its-bytes.md
func cannotBlock(r io.Reader) bool {
	switch s := r.(type) {
	case *bytes.Reader, *bytes.Buffer, *strings.Reader:
		return true
	case *os.File:
		fi, err := s.Stat()
		return err == nil && fi.Mode().IsRegular()
	}
	return false
}

// acquire takes the turn, and reports false, having taken nothing, if ctx ended first. A call waiting behind one parked
// on the source is a call `Close` must end too.
func (s *stdinStream) acquire(ctx context.Context) bool {
	select {
	case s.turn <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// release gives the turn back.
func (s *stdinStream) release() { <-s.turn }

// read reads up to n bytes for the call holding the turn, answering as `readSome` does, or `errIntr`, having read
// nothing new, if ctx ends first. The order is [ADR 0157]'s Choice 3: what is kept, then the read in flight, then a
// context that has ended, then a new read.
//
// [ADR 0157]: ../../docs/decisions/0157-a-preview-1-fd-read-on-stdin-waits-on-its-context-while-a-goroutine-reads-only-what-it-asked-for-so-close-ends-a-thread-parked-there-and-a-cancelled-read-keeps-its-bytes.md
func (s *stdinStream) read(ctx context.Context, n uint32) (data []byte, eof bool, errno uint16) {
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
			// interrupt it".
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
func (s *stdinStream) deliver(n uint32) (data []byte, eof bool, errno uint16) {
	k := s.kept
	if uint32(len(k.data)) > n {
		s.kept.data = k.data[n:]
		return k.data[:n], false, errSuccess
	}
	s.kept, s.hasKept = stdinRead{}, false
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
// It is authorised by ADR 0157 in `internal/testenv`'s census (`TestEveryEngineGoroutineIsAtASiteADecisionAuthorises`).
// It runs `readSome`, the read the agent ran before, into a buffer of its own, and sends the outcome on the stream's
// one-slot channel, which never blocks: at most one read is in flight. **It runs no guest code and touches no guest
// memory**: it holds the reader, n and the channel, and no reference to the stream, the host, the instance or a
// `Caller`. The call that takes its result writes the bytes, on its own agent and through its own `Caller`.
//
// It ends when its `Read` returns, which a reader that never delivers never does. `Close` does not wait for it: the
// call's wait selects on its context, so the agent ends without it, and what it reads after that goes to a channel only
// the closed run's host references.
//
// NEUTER, run (2026-12-04, darwin/arm64): `readSome(r, 64<<10)` here, a read ahead of what the call asked for, and the
// root package's TestAGuestReadingStdinLeavesWhatItDidNotAskForInTheSource fails in its pipe and reader rows with "the
// source holds \"\" after the run, want \"efgh\": the run read ahead of its guest". Its file row passes, being read
// inline.
func (s *stdinStream) startRead(n uint32) {
	s.reading = true
	r, out := s.r, s.result
	go func() {
		var got stdinRead
		defer func() {
			if p := recover(); p != nil {
				got = stdinRead{panicked: p}
			}
			out <- got
		}()
		got.data, got.eof, got.errno = readSome(r, n)
	}()
}
