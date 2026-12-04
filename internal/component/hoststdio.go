// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"fmt"
	"io"
	"reflect"
	"sync"

	"github.com/scttfrdmn/burroughs/internal/interp"
	"github.com/scttfrdmn/burroughs/internal/wasi"
)

// A component's stdio waits are ones `Close` can end: contract §5 H-3 on the component path ([ADR 0159], grave
// [#1502]). A write to a stdout or stderr that can block, and a 0.2 read of a stdin that can, is made through preview
// 1's own streams (`wasi.WriteStream`, `wasi.ReadStream`), inside a blocking excursion that waits on the agent's
// context, which a teardown cancels. A writer that cannot block is written on the agent's goroutine as before.
//
// [ADR 0159]: ../../docs/decisions/0159-a-components-stdio-writes-stdin-read-and-fifo-open-wait-on-the-agents-context-through-preview-1s-streams-and-a-sync-subtask-cancel-waits-on-it-too-so-close-ends-every-component-host-wait.md
// [#1502]: https://github.com/scttfrdmn/burroughs/issues/1502

// stdioWait is the name a stdio write waiting off the agent reports to `wasi`'s `offAgentWaits` seam, and
// blockingReadWait a 0.2 stdin read's.
const (
	stdioWait        = "stdio write"
	blockingReadWait = "blocking-read"
)

// stdioOut is one of a host's output writers, its Stdout or its Stderr, as WASI 0.2's output-stream and WASI 0.3's
// write-via-stream write it. A Host keeps one per writer (`(*Host).stdioOutFor`), so a stdout and a stderr that are
// one writer are one stream, and no two of its writes are in flight at once.
type stdioOut struct {
	w io.Writer
	// stream is set when w can block (`writerCannotBlock`), and then w is written only through it, off the agent's
	// goroutine and inside a blocking excursion (`writeOffAgent`). Nil when w cannot block, and then w is written on
	// the agent's goroutine (`writeInline`), exactly as before ADR 0159.
	stream *wasi.WriteStream
}

// newStdioOut builds w's output, classifying it once.
func newStdioOut(w io.Writer) *stdioOut {
	o := &stdioOut{w: w}
	if w != nil && !writerCannotBlock(w) {
		o.stream = wasi.NewWriteStream(w, stdioWait)
	}
	return o
}

// writeInline writes b on the agent's goroutine. It is reached only for an output with no stream, whose writer
// cannot block.
//
// NEUTER, run (2026-12-04, darwin/arm64): `writerCannotBlock` answering true for every non-nil writer, so every
// output writes here, and the root package's TestCloseEndsAComponentParkedWritingAStdoutThatNeverAccepts fails in both
// rows. The wasi-0.2 row with "Close took 10.201s, more than 5.2s: it outwaited the parked call rather than ending it
// (contract §5 H-3)" and "the parked call had not returned 30s after Close: the teardown did not end it (contract §5
// H-3)"; the wasi-0.3 row with "Close had not returned within 30s, with wasi:cli/run@0.3.0#run parked in its wait:
// contract §5 H-3 says Close MUST interrupt it", since the sink writes under asyncHandles.mu and Close's CancelAll
// waits for it. The base failed both rows the same way.
func (o *stdioOut) writeInline(b []byte) error {
	_, err := o.w.Write(b)
	return err
}

// writeOffAgent writes b through the output's stream, inside a blocking excursion that waits on the agent's context:
// a teardown cancels it, and the excursion's poll ends the agent as terminated. The writer's own error is returned.
// A panic of the writer's `Write` is re-raised once the excursion has closed, so the agent's blocked mark does not
// outlive it (ADR 0070's shape): `Blocking` has no unwind of its own.
func (o *stdioOut) writeOffAgent(c *interp.CanonCaller, b []byte) error {
	var raised any
	err := c.Blocking(func() error {
		defer func() { raised = recover() }()
		_, werr := o.stream.Write(c.Context(), b)
		return werr
	})
	if raised != nil {
		panic(raised)
	}
	return err
}

// write writes b by the output's class.
func (o *stdioOut) write(c *interp.CanonCaller, b []byte) error {
	if o.stream == nil {
		return o.writeInline(b)
	}
	return o.writeOffAgent(c, b)
}

// stdioOutFor is the Host's output for w, built the first time w is written and shared by every later call: one per
// writer, so a Stdout and a Stderr that are one writer (`wasi.SameWriter`) share one stream and its turn.
func (h *Host) stdioOutFor(w io.Writer) *stdioOut {
	h.stdio.Lock()
	defer h.stdio.Unlock()
	for _, o := range h.outs {
		if (o.w == nil && w == nil) || wasi.SameWriter(o.w, w) {
			return o
		}
	}
	o := newStdioOut(w)
	h.outs = append(h.outs, o)
	return o
}

// stdinStream is the Host's read stream over r, its Stdin, built the first time it is read and shared by every
// later input-stream over it, so two handles of one stdin are read one call at a time and a cancelled read's bytes
// go to the next. Nil for a nil r.
func (h *Host) stdinStream(r io.Reader) *wasi.ReadStream {
	if r == nil {
		return nil
	}
	h.stdio.Lock()
	defer h.stdio.Unlock()
	for _, in := range h.ins {
		if sameReader(in.r, r) {
			return in.s
		}
	}
	s := wasi.NewReadStream(r, blockingReadWait)
	h.ins = append(h.ins, hostInput{r, s})
	return s
}

// hostInput is one reader the Host has built a read stream over.
type hostInput struct {
	r io.Reader
	s *wasi.ReadStream
}

// sameReader is `wasi.SameWriter`'s question of two readers: one value, asked without panicking on an uncomparable
// type.
func sameReader(a, b io.Reader) bool {
	ta := reflect.TypeOf(a)
	return ta == reflect.TypeOf(b) && ta.Comparable() && a == b
}

// writerCannotBlock is preview 1's classification (`wasi.WriterCannotBlock`), with a SerialWriter read as its pair:
// the lock it shares with its sibling makes a write of it wait for the sibling's, so it cannot block only if neither
// can.
func writerCannotBlock(w io.Writer) bool {
	if s, ok := w.(*SerialWriter); ok {
		return s.cannotBlock
	}
	return wasi.WriterCannotBlock(w)
}

// SerialWriter is one of a loaded Component's two writers, behind the one lock every instance of it shares (ADR 0137),
// so an embedder's writer is never written by two calls at once. It was the root package's `lockedWriter` until ADR
// 0159 moved it here, where the host can classify it: a writer of an unknown type takes the hop off the agent, and
// every writer `LoadComponent` hands the host is one of these.
type SerialWriter struct {
	mu *sync.Mutex
	w  io.Writer
	// cannotBlock is the pair's classification, set by SerialWriters: true only if neither writer can block. An inline
	// write that waited for the lock while the sibling's write held it, blocked, would be a wait Close does not reach.
	cannotBlock bool
}

// SerialWriters wraps a Component's stdout and stderr behind one lock, classified as a pair.
//
// NEUTER, run (2026-12-04, darwin/arm64): class each writer alone (`wasi.WriterCannotBlock` of its own), and
// TestOnlyAPairThatCannotBlockIsWrittenOnTheAgentsGoroutine's mixed row fails with "the stdout is written on the
// agent's goroutine: true, want false". No end-to-end witness parks a stdout write behind a stderr write that never
// returns: the case is this classification's, and it is asked here.
func SerialWriters(stdout, stderr io.Writer) (serialStdout, serialStderr *SerialWriter) {
	var mu sync.Mutex
	inline := wasi.WriterCannotBlock(stdout) && wasi.WriterCannotBlock(stderr)
	return &SerialWriter{mu: &mu, w: stdout, cannotBlock: inline}, &SerialWriter{mu: &mu, w: stderr, cannotBlock: inline}
}

// Write writes p to the wrapped writer under the pair's lock. It runs on an agent's goroutine only when the pair cannot
// block, and otherwise on the goroutine of the write stream that wraps it.
func (s *SerialWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// stdioConsumer is one WASI 0.3 write-via-stream's host read of the guest's stream into an output whose writer can
// block ([ADR 0159]'s option iii). Every field is guarded by its instance's asyncHandles.mu.
//
// # Why the write is not made where the copy is
//
// The copy runs under asyncHandles.mu (`driveStreamCopyLocked`), from the guest's `stream.write` or from the
// write-via-stream that found a write parked. `Close`'s first step takes that lock (`CancelAll`), so a `Write` that
// never returned, made there, hung `Close` before its teardown could cancel anything (grave #1502's gap 2). So the
// sink only keeps the bytes the copy read, a copy of guest memory, and the copy's caller makes the write after it has
// released the lock (`hostOwes`, `flush`).
//
// # What the stream looks like meanwhile
//
// The copy completes exactly as it did, and the host's read is **not re-armed** while kept bytes are unwritten: a
// `stream.write` that arrives meanwhile finds no read pending and parks guest-first, a state the end already has.
// Once the bytes are written, `settle` re-arms the read and drives a write that parked, whose bytes the same flush
// writes next. A writer's drop while bytes are unwritten is held, and the future resolves once they are written.
//
// [ADR 0159]: ../../docs/decisions/0159-a-components-stdio-writes-stdin-read-and-fifo-open-wait-on-the-agents-context-through-preview-1s-streams-and-a-sync-subtask-cancel-waits-on-it-too-so-close-ends-every-component-host-wait.md
type stdioConsumer struct {
	out    *stdioOut
	async  *asyncHandles
	reader *readableStreamEnd
	future *readableFutureEnd
	// kept is what the copy handed the sink and no flush has taken. busy is set from a copy that kept bytes until
	// the flush that writes them settles, and while it is set no read is pending. dropped is the writer's drop,
	// arrived while busy.
	kept    []byte
	busy    bool
	dropped bool
}

// keep is the consumer's host sink: it keeps the bytes for the copy's caller to write.
func (s *stdioConsumer) keep(b []byte) error {
	s.kept = b
	return nil
}

// completeLocked is the consumer's host completion (`readableStreamEnd.onHostComplete`). A COMPLETED copy re-arms the
// read as write-via-stream's always has (ADR 0120), unless it kept bytes, when the read waits for the flush. A
// DROPPED resolves the future, or waits for the flush to.
//
// NEUTER, run (2026-12-04, darwin/arm64): never take the `if s.kept != nil` arm, so the read re-arms with bytes
// unwritten, and TestAStdioWriteThatCanBlockIsMadeWithTheLockReleased fails in both rows: "after 30s, the second
// stream.write, arriving while the first's bytes were being written, had not returned: it completed against a read
// that should not have been pending, and its flush waits for the first's turn", and, since busy is never set,
// "write-via-stream's future resolved at the writer's drop with the bytes still unwritten: a guest that awaits it and
// returns can end before its output reaches the stdout".
//
// NEUTER, run (2026-12-04, darwin/arm64): resolve at a DROPPED whether busy or not, and the drop row alone fails, with
// the second of those texts.
func (s *stdioConsumer) completeLocked(r copyResult) {
	re := s.reader
	if r == copyCompleted {
		re.resolved, re.delivered, re.progress = false, false, 0
		if s.kept != nil {
			re.hasRead, s.busy = false, true
		}
		return
	}
	if s.busy {
		s.dropped = true
		return
	}
	s.resolveLocked()
}

// resolveLocked resolves the future with `result::ok`, the consume having completed.
func (s *stdioConsumer) resolveLocked() {
	if cerr := s.future.completeLocked(copyCompleted); cerr != nil {
		s.future.completeErr = cerr // deferred: a completion cannot return; futureDrop surfaces it
	}
}

// owedLocked is the consumer's `hostOwes`: the write the copy's caller owes for the bytes just kept, or nil.
func (s *stdioConsumer) owedLocked() func(*interp.CanonCaller) error {
	b := s.kept
	if b == nil {
		return nil
	}
	s.kept = nil
	return func(c *interp.CanonCaller) error { return s.flush(c, b) }
}

// flush writes b, which a copy kept, with no lock held and inside a blocking excursion (`writeOffAgent`), then settles
// the stream, and writes the bytes of each write that parked meanwhile, until none has. A write's error is a trap, as
// the sink's error was when the copy made the write.
func (s *stdioConsumer) flush(c *interp.CanonCaller, b []byte) error {
	for b != nil {
		if err := s.out.writeOffAgent(c, b); err != nil {
			return fmt.Errorf("component: stream copy: host sink: %w", err)
		}
		var err error
		if b, err = s.settle(); err != nil {
			return err
		}
	}
	return nil
}

// settle ends a flush's write under the lock: it resolves the future if the writer dropped meanwhile, and otherwise
// re-arms the read and drives a write that parked, which completes as the copy takes its bytes, as the reference's copy
// and `sockSend.armLocked` complete one. It returns those bytes, for the flush to write next.
//
// NEUTER, run (2026-12-04, darwin/arm64): return before the drive, leaving a parked write parked, and
// TestAStdioWriteThatCanBlockIsMadeWithTheLockReleased's first row fails with "after 30s, the write that parked while
// the first was being written had not been written: the flush that owed it settled without driving it".
func (s *stdioConsumer) settle() ([]byte, error) {
	s.async.mu.Lock()
	defer s.async.mu.Unlock()
	s.busy = false
	if s.dropped {
		s.resolveLocked()
		return nil, nil
	}
	re := s.reader
	re.hasRead = true
	w := re.conn
	if w == nil || !w.hasWrite || w.resolved {
		return nil, nil
	}
	progress, err := driveStreamCopyLocked(re, w)
	if err != nil {
		return nil, err
	}
	w.completeWriteLocked(progress, copyCompleted)
	re.armLocked(progress, copyCompleted)
	b := s.kept
	s.kept = nil
	return b, nil
}
