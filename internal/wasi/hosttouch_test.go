// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package wasi

import (
	"encoding/binary"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/interp"
	"github.com/scttfrdmn/burroughs/internal/text"
)

// These are ADR 0155's preview-1 witnesses (grave #1488): a host function's write that its wait made late lands
// after `Resume`, never during the stop it waited through.

// touchBound is the hang guard on every wait below. Each wait is on a place, and the bound only turns a wedge into a
// FAIL.
const touchBound = 30 * time.Second

// touchRun is a preview-1 run in the background, with the instance it built and the places the witnesses wait on.
type touchRun struct {
	in       atomic.Pointer[interp.Instance]
	touching chan struct{}
	ran      chan touchResult
}

type touchResult struct {
	code int
	err  error
}

// startTouchRun runs src with stdin, after installing the touch seam, and registers a `Close` that ends a run a
// failing assertion left parked.
func startTouchRun(t *testing.T, src string, stdin io.Reader) *touchRun {
	t.Helper()
	wasm, err := text.EncodeModule([]byte(src))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	r := &touchRun{touching: make(chan struct{}, 1), ran: make(chan touchResult, 1)}
	beforeStartForTest = func(in *interp.Instance) { r.in.Store(in) }
	restore := interp.SetHostTouchWaitsForTest(func() {
		select {
		case r.touching <- struct{}{}:
		default:
		}
	})
	t.Cleanup(func() {
		restore()
		beforeStartForTest, pollWaitsForTest = nil, nil
	})
	// Registered after the seams' removal, so it runs first. Idempotent on the passing path.
	t.Cleanup(func() {
		if in := r.in.Load(); in != nil {
			_ = in.Close() // the passing path has asserted what it needed
		}
	})
	go func() {
		code, err := Run(Config{Wasm: wasm, Stdin: stdin, Stdout: io.Discard, Stderr: io.Discard})
		r.ran <- touchResult{code, err}
	}()
	return r
}

// awaitTouch waits until the run's held access is waiting out the stop, or fails naming what the guest word at addr
// read instead.
func (r *touchRun) awaitTouch(t *testing.T, addr uint64, what string) {
	t.Helper()
	select {
	case <-r.touching:
	case res := <-r.ran:
		t.Fatalf("Run returned (%d, %v) while the stop was held, before the %s's write waited", res.code, res.err, what)
	case <-time.After(touchBound):
		t.Fatalf("the %s's write did not wait out the held stop within %s, and the %s reads %#x while the "+
			"stop is held", what, touchBound, what, guestWord(t, r.in.Load(), addr))
	}
}

// result waits for the run to return.
func (r *touchRun) result(t *testing.T) touchResult {
	t.Helper()
	select {
	case res := <-r.ran:
		return res
	case <-time.After(touchBound):
		t.Fatalf("Run did not return within %s", touchBound)
	}
	return touchResult{}
}

// guestWord reads the little-endian word at addr through the exported memory, a path that waits on no stop.
func guestWord(t *testing.T, in *interp.Instance, addr uint64) uint32 {
	t.Helper()
	ex, ok := in.Export("memory")
	if !ok {
		t.Fatal("the guest exports no memory")
	}
	b, err := interp.ReadBoundaryMemory(&ex, addr, 4)
	if err != nil {
		t.Fatalf("read the guest's memory at %d: %v", addr, err)
	}
	return binary.LittleEndian.Uint32(b)
}

// sentinel is what each guest word the witnesses watch holds before any write lands on it.
const sentinel = 0xa5a5a5a5

// TestAPollOneoffEventCountWaitsOutAHeldStop is ADR 0155's first witness and grave #1488's specimen. A guest calls
// `poll_oneoff` with one relative clock subscription of 1ms. Inside the call, after the events are written and before
// the wait, the test takes a stop (`pollWaitsForTest`), and the timer expires while the stop is held. The count's
// write must wait (the touch seam fires), the count must still read its sentinel, and after `Resume` the guest must
// exit with the count it reads back, 1.
//
// NEUTER, run (2026-12-03, darwin/arm64): `Caller.beginTouch` admitting every access, and this fails after its bound
// with "the event count's write did not wait out the held stop within 30s, and the event count reads 0x1 while the
// stop is held".
func TestAPollOneoffEventCountWaitsOutAHeldStop(t *testing.T) {
	// The subscription is at 0: userdata, tag 0 (a clock) at 8, clock id 1 (monotonic) at 16, a relative timeout
	// of 1_000_000ns at 24, flags 0 at 40. The event is written at 100, and the count at 200.
	inWait, proceed := make(chan struct{}), make(chan struct{})
	pollWaitsForTest = func() {
		inWait <- struct{}{}
		<-proceed
	}
	r := startTouchRun(t, `(module
		(import "wasi_snapshot_preview1" "poll_oneoff" (func $poll (param i32 i32 i32 i32) (result i32)))
		(import "wasi_snapshot_preview1" "proc_exit" (func $exit (param i32)))
		(memory (export "memory") 1)
		(data (i32.const 16) "\01\00\00\00")
		(data (i32.const 24) "\40\42\0f\00\00\00\00\00")
		(data (i32.const 200) "\a5\a5\a5\a5")
		(func (export "_start")
			(drop (call $poll (i32.const 0) (i32.const 100) (i32.const 1) (i32.const 200)))
			(call $exit (i32.load (i32.const 200)))))`, nil)

	select {
	case <-inWait:
	case res := <-r.ran:
		t.Fatalf("Run returned (%d, %v) before poll_oneoff reached its wait", res.code, res.err)
	case <-time.After(touchBound):
		t.Fatalf("poll_oneoff did not reach its wait within %s", touchBound)
	}
	in := r.in.Load()
	if err := in.Stop(touchBound); err != nil {
		t.Fatalf("Stop with the guest inside poll_oneoff returned %v, want nil: a host call is at a safepoint", err)
	}
	close(proceed)

	r.awaitTouch(t, 200, "event count")
	if got := guestWord(t, in, 200); got != sentinel {
		t.Errorf("the event count reads %#x while the stop is held, want its sentinel %#x: the timer expired during "+
			"the stop, and poll_oneoff's write of the count is a touch §3 SP-2 forbids until the stop ends", got, sentinel)
	}

	in.Resume()
	if res := r.result(t); res.code != 1 || res.err != nil {
		t.Errorf("Run returned (%d, %v), want (1, nil): the guest exits with the event count it reads after "+
			"Resume, and one clock subscription expired", res.code, res.err)
	}
}

// heldStdin is a stdin whose Read reports that it has been entered and then blocks until the test delivers a byte.
type heldStdin struct {
	reading chan struct{}
	deliver chan byte
}

func newHeldStdin() *heldStdin {
	return &heldStdin{reading: make(chan struct{}, 1), deliver: make(chan byte)}
}

func (s *heldStdin) Read(p []byte) (int, error) {
	s.reading <- struct{}{}
	b := <-s.deliver
	if len(p) == 0 {
		return 0, nil
	}
	p[0] = b
	return 1, nil
}

// fdReadGuest reads one byte of stdin into the buffer at 64 and exits with it. The iovec is at 0 and names 64 and a
// length of 1, and the count goes to 8.
const fdReadGuest = `(module
	(import "wasi_snapshot_preview1" "fd_read" (func $read (param i32 i32 i32 i32) (result i32)))
	(import "wasi_snapshot_preview1" "proc_exit" (func $exit (param i32)))
	(memory (export "memory") 1)
	(data (i32.const 0) "\40\00\00\00\01\00\00\00")
	(data (i32.const 64) "\a5\a5\a5\a5")
	(func (export "_start")
		(drop (call $read (i32.const 0) (i32.const 0) (i32.const 1) (i32.const 8)))
		(call $exit (i32.load8_u (i32.const 64)))))`

// heldStdinRun starts fdReadGuest, waits until its fd_read is inside stdin's Read, takes a stop there, and then
// delivers the byte, so the write of it into the guest's buffer comes while the stop is held. It returns once that
// write is waiting.
func heldStdinRun(t *testing.T) (*touchRun, *interp.Instance) {
	t.Helper()
	stdin := newHeldStdin()
	r := startTouchRun(t, fdReadGuest, stdin)
	select {
	case <-stdin.reading:
	case res := <-r.ran:
		t.Fatalf("Run returned (%d, %v) before fd_read reached stdin", res.code, res.err)
	case <-time.After(touchBound):
		t.Fatalf("fd_read did not reach stdin within %s", touchBound)
	}
	in := r.in.Load()
	if err := in.Stop(touchBound); err != nil {
		t.Fatalf("Stop with the guest inside fd_read returned %v, want nil: a host call is at a safepoint", err)
	}
	stdin.deliver <- 0x2a
	r.awaitTouch(t, 64, "buffer")
	return r, in
}

// TestAnFdReadDeliveredDuringAHeldStopLandsAfterResume is ADR 0155's second witness: stdin's byte arrives while a
// stop is held, and `fd_read`'s write of it into the guest's buffer waits for `Resume`.
//
// NEUTER, run (2026-12-03, darwin/arm64): `Caller.beginTouch` admitting every access, and this fails after its bound
// with "the buffer's write did not wait out the held stop within 30s, and the buffer reads 0xa5a5a52a while the stop
// is held".
func TestAnFdReadDeliveredDuringAHeldStopLandsAfterResume(t *testing.T) {
	r, in := heldStdinRun(t)
	if got := guestWord(t, in, 64); got != sentinel {
		t.Errorf("the buffer reads %#x while the stop is held, want its sentinel %#x: stdin delivered during the "+
			"stop, and fd_read's write of the byte is a touch §3 SP-2 forbids until the stop ends", got, sentinel)
	}

	in.Resume()
	if res := r.result(t); res.code != 0x2a || res.err != nil {
		t.Errorf("Run returned (%d, %v), want (%d, nil): the guest exits with the byte fd_read wrote after Resume",
			res.code, res.err, 0x2a)
	}
}

// TestACloseDuringAWaitingAccessEndsTheAgentAsTerminated is ADR 0155's third witness: a `Close` that ends the round an
// access is waiting out refuses the access, and the agent ends as **terminated**, not as a trap. The buffer is never
// written.
//
// What is asserted: `Close` completes; `Run` returns `_start`'s end as `ErrTerminated` and not as `ErrHostTrap`;
// `Fault` is nil; and the buffer still reads its sentinel after `Close`.
//
// NEUTERS, each run (2026-12-03, darwin/arm64):
//   - `Caller.awaitTouch` admitting the access on a closed world: this fails with "the buffer reads 0xa5a5a52a after
//     Close";
//   - `fdRead` returning a failed write as its Go error: this fails with "Run returned (0, wasi: _start: host
//     function trapped: instance is closed: a host function's guest-memory access waited out a stop round that
//     Close ended, …), want _start's end as ErrTerminated".
func TestACloseDuringAWaitingAccessEndsTheAgentAsTerminated(t *testing.T) {
	r, in := heldStdinRun(t)
	if err := in.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	res := r.result(t)
	if !errors.Is(res.err, interp.ErrTerminated) || errors.Is(res.err, interp.ErrHostTrap) {
		t.Errorf("Run returned (%d, %v), want _start's end as ErrTerminated: Close ended the round the access was "+
			"waiting out, and fd_read answers the refusal with an errno, so callHost's poll ends the thread", res.code,
			res.err)
	}
	if ferr := in.Fault(); ferr != nil {
		t.Errorf("Fault() = %v, want nil: the guest was shut down, and did not fault", ferr)
	}
	if got := guestWord(t, in, 64); got != sentinel {
		t.Errorf("the buffer reads %#x after Close, want its sentinel %#x: the access was refused, so the write "+
			"never lands", got, sentinel)
	}
}
