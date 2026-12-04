// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package burroughs_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs"
	"github.com/scttfrdmn/burroughs/internal/text"
)

// The WASI preview-1 process handle, ADR 0152 (#657 option A): `WASIP1Config.Start` and its `*WASIP1Process`.
//
// Every wait here is on a place: a line the guest writes, a read the guest begins, or a method's own return. Each
// is bounded by `lifecycleGuard`, a hang guard that names the step it never reached.

// handleWAT is the handle witness's guest. `_start` spawns three threads through the door and says so, then parks
// for ever: `mstart(1)` returns, `mstart(2)` traps, and `mstart(3)` is an echo loop that copies stdin to stdout
// until stdin ends, says `eof`, and parks for ever too. So `Close` is what ends `_start` and the echo loop.
const handleWAT = `(module
	(import "wasi_snapshot_preview1" "fd_read" (func $read (param i32 i32 i32 i32) (result i32)))
	(import "wasi_snapshot_preview1" "fd_write" (func $write (param i32 i32 i32 i32) (result i32)))
	(import "burroughs" "spawn" (func $spawn (param i32)))
	(memory (export "memory") 1 1 shared)
	(data (i32.const 256) "spawned\n")
	(data (i32.const 300) "eof\n")
	(func $say (param $ptr i32) (param $len i32) (param $iov i32)
		(i32.store (local.get $iov) (local.get $ptr))
		(i32.store offset=4 (local.get $iov) (local.get $len))
		(drop (call $write (i32.const 1) (local.get $iov) (i32.const 1) (i32.add (local.get $iov) (i32.const 8)))))
	(func $park (param $addr i32)
		(drop (memory.atomic.wait32 (local.get $addr) (i32.const 0) (i64.const -1))))
	(func $echo
		(loop $l
			(i32.store (i32.const 600) (i32.const 1024))
			(i32.store (i32.const 604) (i32.const 64))
			(drop (call $read (i32.const 0) (i32.const 600) (i32.const 1) (i32.const 608)))
			(if (i32.eqz (i32.load (i32.const 608)))
				(then
					(call $say (i32.const 300) (i32.const 4) (i32.const 640))
					(call $park (i32.const 4))
					(return)))
			(call $say (i32.const 1024) (i32.load (i32.const 608)) (i32.const 616))
			(br $l)))
	(func (export "mstart") (param $arg i32)
		(if (i32.eq (local.get $arg) (i32.const 2)) (then unreachable))
		(if (i32.eq (local.get $arg) (i32.const 3)) (then (call $echo))))
	(func (export "_start")
		(call $spawn (i32.const 1))
		(call $spawn (i32.const 2))
		(call $spawn (i32.const 3))
		(call $say (i32.const 256) (i32.const 8) (i32.const 512))
		(call $park (i32.const 0))))`

// lineWriter hands each write the guest makes to the test, as one string. Every write this guest makes is one
// line, so a received string is a place the guest has reached.
type lineWriter chan string

func (w lineWriter) Write(p []byte) (int, error) {
	w <- string(p)
	return len(p), nil
}

// timeout is one hang guard's bound, started when the step it guards begins.
func timeout() <-chan time.Time { return time.After(lifecycleGuard) }

// readSignal says the guest has entered a read of its stdin, so that the reader is inside its host call, blocked,
// before the test acts on it.
type readSignal struct {
	r     io.Reader
	reads chan struct{}
}

func (s readSignal) Read(p []byte) (int, error) {
	s.reads <- struct{}{}
	return s.r.Read(p)
}

// TestTheHandleJoinsFaultsStopsAndCloses is ADR 0152's witness for the handle, through the public API alone: every
// method on a guest that starts a thread that returns, one that traps, and one that reads stdin, and then the
// after-Close answer of each, row by row against the type's method set.
//
// The stop is taken while the echo loop is blocked in its read, so a line written to stdin during it is read but
// not echoed until `Resume`: the loop's return from the host call waits out the stop (SP-4). Stdin is closed before
// `Close`, so that the loop's last read is its end of input and its `eof` line a place. This said the close was
// because a read of a stdin that never delivers is the one thing `Close` cannot end; ADR 0157 ended it, and
// `TestCloseEndsAThreadParkedReadingAStdinThatNeverDelivers` is its witness.
//
// NEUTERS, each run (2026-12-03, darwin/arm64), one per method, and each fails here; the message is at each method.
func TestTheHandleJoinsFaultsStopsAndCloses(t *testing.T) {
	wasm, err := text.EncodeModule([]byte(handleWAT))
	if err != nil {
		t.Fatalf("assembling the fixture failed, so this test's subject was never reached: %v", err)
	}
	pr, pw := io.Pipe()
	reads := make(chan struct{}, 16)
	out := make(lineWriter, 16)
	p, err := burroughs.WASIP1Config{
		Stdin:  readSignal{r: pr, reads: reads},
		Stdout: out,
		Stderr: io.Discard,
	}.Start(wasm)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		_ = pw.Close()
		_ = p.Close() // the passing path asserts its own Close; a second one is nil
	})

	type waitResult struct {
		code int
		err  error
	}
	waited := make(chan waitResult, 1)
	go func() {
		code, werr := p.Wait()
		waited <- waitResult{code, werr}
	}()

	expect := func(want, step string) {
		t.Helper()
		select {
		case got := <-out:
			if got != want {
				t.Fatalf("%s: the guest wrote %q, want %q", step, got, want)
			}
		case <-timeout():
			t.Fatalf("%s within %s", step, lifecycleGuard)
		}
	}
	readBegun := func(step string) {
		t.Helper()
		select {
		case <-reads:
		case <-timeout():
			t.Fatalf("%s within %s", step, lifecycleGuard)
		}
	}
	ctx := context.Background()

	expect("spawned\n", "the guest never wrote its spawned line")
	ids := p.Threads()
	if len(ids) != 3 {
		t.Fatalf("Threads named %v after the guest's three spawns, want three threads", ids)
	}
	clean, trapping, echo := ids[0], ids[1], ids[2]

	if err := p.Join(ctx, clean); err != nil {
		t.Errorf("Join on the thread that returned = %v, want nil", err)
	}
	trapped := p.Join(ctx, trapping)
	var tr *burroughs.Trap
	if !errors.Is(trapped, burroughs.ErrThreadFault) || !errors.As(trapped, &tr) || !strings.Contains(tr.Reason, "unreachable") {
		t.Fatalf("Join on the trapping thread returned %v, want ErrThreadFault wrapping its unreachable trap", trapped)
	}
	if err := p.Join(ctx, clean); !errors.Is(err, burroughs.ErrUnknownThread) {
		t.Errorf("a second Join on the thread that returned = %v, want ErrUnknownThread: the first took its status", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := p.Join(cancelled, echo); !errors.Is(err, context.Canceled) {
		t.Errorf("Join with a cancelled context on the running echo loop = %v, want context.Canceled", err)
	}
	if err := p.Join(ctx, 0); !errors.Is(err, burroughs.ErrUnknownThread) {
		t.Errorf("Join(0) = %v, want ErrUnknownThread: the zero ThreadID names no thread", err)
	}

	fault := p.Fault()
	tr = nil
	if !errors.Is(fault, burroughs.ErrThreadFault) || !errors.As(fault, &tr) || !strings.Contains(tr.Reason, "unreachable") {
		t.Fatalf("Fault returned %v, want ErrThreadFault wrapping the trapping thread's unreachable trap", fault)
	}
	if got := p.Threads(); !slices.Equal(got, []burroughs.ThreadID{echo}) {
		t.Errorf("Threads after joining two = %v, want the echo loop alone: [%d]", got, echo)
	}

	readBegun("the echo loop never began its first read")
	if _, err := pw.Write([]byte("one\n")); err != nil {
		t.Fatalf("writing the echo loop's stdin: %v", err)
	}
	expect("one\n", "the echo loop never echoed its first line")
	readBegun("the echo loop never began its second read")

	if err := p.Stop(lifecycleGuard); err != nil {
		t.Fatalf("Stop = %v, want nil: `_start` is in a futex wait and the echo loop in a read, so both are stopped", err)
	}
	if err := p.Stop(lifecycleGuard); !errors.Is(err, burroughs.ErrStopInProgress) {
		t.Fatalf("a second Stop returned %v, want ErrStopInProgress", err)
	}
	if _, err := pw.Write([]byte("two\n")); err != nil {
		t.Fatalf("writing the echo loop's stdin during the stop: %v", err)
	}
	select {
	case got := <-out:
		t.Fatalf("the guest wrote %q during the stop: its read returned into guest code, and a stopped thread must "+
			"not run (SP-4)", got)
	default:
	}
	p.Resume()
	expect("two\n", "Resume did not release the echo loop")

	if err := pw.Close(); err != nil {
		t.Fatalf("closing the echo loop's stdin: %v", err)
	}
	expect("eof\n", "the echo loop never saw its stdin end")

	if err := p.Close(); err != nil {
		t.Fatalf("Close = %v, want nil: `_start` and the echo loop are both parked in futex waits", err)
	}
	if got := p.Threads(); len(got) != 0 {
		t.Fatalf("after Close, Threads still names %v: Close did not end the echo loop", got)
	}
	select {
	case r := <-waited:
		if r.code != 0 || !errors.Is(r.err, burroughs.ErrTerminated) {
			t.Errorf("Wait, called before Close, returned (%d, %v), want _start's end as ErrTerminated", r.code, r.err)
		}
	case <-timeout():
		t.Fatalf("Wait, called before Close, had not returned %s after Close returned", lifecycleGuard)
	}

	// The after-Close table (ADR 0152, §2 of its choice), checked against the method set so that a method added
	// later without a row fails rather than going unasked.
	rows := map[string]func() string{
		"Wait": func() string {
			if code, err := p.Wait(); code != 0 || !errors.Is(err, burroughs.ErrTerminated) {
				return fmt.Sprintf("Wait returned (%d, %v), want (0, ErrTerminated) as before", code, err)
			}
			return ""
		},
		"Threads": func() string {
			if got := p.Threads(); len(got) != 0 {
				return fmt.Sprintf("Threads named %v, want none", got)
			}
			return ""
		},
		"Join": func() string {
			if err := p.Join(ctx, echo); !errors.Is(err, burroughs.ErrUnknownThread) {
				return fmt.Sprintf("Join on the echo loop returned %v, want ErrUnknownThread: its status was dropped", err)
			}
			return ""
		},
		"Fault": func() string {
			if err := p.Fault(); !errors.Is(err, burroughs.ErrThreadFault) {
				return fmt.Sprintf("Fault returned %v, want the same ErrThreadFault as before Close", err)
			}
			return ""
		},
		"Stop": func() string {
			if err := p.Stop(lifecycleGuard); !errors.Is(err, burroughs.ErrClosed) {
				return fmt.Sprintf("Stop returned %v, want ErrClosed", err)
			}
			return ""
		},
		"Resume": func() string {
			p.Resume()
			if err := p.Stop(lifecycleGuard); !errors.Is(err, burroughs.ErrClosed) {
				return fmt.Sprintf("a Stop after Resume returned %v, want ErrClosed", err)
			}
			return ""
		},
		"Close": func() string {
			if err := p.Close(); err != nil {
				return fmt.Sprintf("a second Close returned %v, want nil", err)
			}
			return ""
		},
	}
	typ := reflect.TypeFor[*burroughs.WASIP1Process]()
	if typ.NumMethod() < len(rows) {
		t.Fatalf("*WASIP1Process has %d exported methods, fewer than its %d rows", typ.NumMethod(), len(rows))
	}
	for i := range typ.NumMethod() {
		name := typ.Method(i).Name
		check, ok := rows[name]
		if !ok {
			t.Errorf("*WASIP1Process.%s has no row, so what it does after Close is unasked (ADR 0152)", name)
			continue
		}
		if problem := check(); problem != "" {
			t.Errorf("after Close, %s", problem)
		}
		delete(rows, name)
	}
	for name := range rows {
		t.Errorf("a row names %s, which *WASIP1Process does not have", name)
	}
}

// TestTheHandleReportsAHostTrapAsATrap is ADR 0152's classification of a host trap: a spawn through the door over
// an unshared memory is refused at run time, the guest sees it as a trap, and `Wait` answers a `*Trap` whose reason
// names the refusal. It is `_start`'s own, so it is not a thread's fault.
//
// NEUTER, run (2026-12-03, darwin/arm64): `publicProcessError` returning `publicWASIError(err)` alone, and this
// fails with "Wait's error is not a *Trap".
func TestTheHandleReportsAHostTrapAsATrap(t *testing.T) {
	wasm, err := text.EncodeModule([]byte(`(module
		(import "burroughs" "spawn" (func $spawn (param i32)))
		(import "wasi_snapshot_preview1" "fd_write" (func $write (param i32 i32 i32 i32) (result i32)))
		(memory (export "memory") 1)
		(func (export "mstart") (param i32))
		(func (export "_start") (call $spawn (i32.const 1))))`))
	if err != nil {
		t.Fatalf("assembling the fixture failed, so this test's subject was never reached: %v", err)
	}
	p, err := burroughs.WASIP1Config{Stdout: io.Discard, Stderr: io.Discard}.Start(wasm)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })

	code, err := p.Wait()
	t.Logf("Wait = (%d, %v)", code, err)
	var tr *burroughs.Trap
	if !errors.As(err, &tr) {
		t.Fatalf("Wait's error is not a *Trap: (%d, %v)", code, err)
	}
	if !strings.Contains(tr.Reason, "host function trapped") || !strings.Contains(tr.Reason, "shared") {
		t.Errorf("the *Trap's reason is %q, want the engine's host-trap text naming the unshared memory", tr.Reason)
	}
	if errors.Is(err, burroughs.ErrThreadFault) {
		t.Errorf("Wait's error %v is ErrThreadFault, but the trap is `_start`'s own", err)
	}
	if err := p.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

// threads012Chain is internal/wasi's recomputation of the fork-built guest's `chain`, repeated because the two test
// packages cannot share a function, and recomputed here so that the expected output does not come from the guest.
func threads012Chain(seed uint64) uint64 {
	x := seed*0x9E3779B97F4A7C15 + 1
	for i := range 200000 {
		x ^= x >> 33
		x *= 0xFF51AFD7ED558CCD
		x ^= x >> 29
		x += uint64(i)
	}
	return x
}

// threads012Rendezvous is the guest's first line when its rendezvous is met: its quorum (3) and its workers (4) are
// constants of its source. internal/wasi's `threads012Quorum` documents the spin bound the quorum is set against.
const threads012Rendezvous = "rendezvous met: 3 of 4 workers spinning at once"

// syncBuffer is a stdout that more than one guest thread may write to.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestAForkBuiltGoProgramRunsWithRealThreadsThroughTheHandle is ADR 0152's end-to-end witness: `threads012`, the
// Phase 4 fork's committed Go guest, through `Start`, `Wait` and `Close`, read as internal/wasi's `Run` witness reads
// it. Its first line says its rendezvous was met, so three of its workers were spinning at once on threads of their
// own; it exits 0; and its whole stdout equals a digest recomputed here in stock Go.
//
// NEUTER, run (2026-12-03, darwin/arm64): `instantiateGuest` given a nil door, and this fails with "Start: burroughs:
// module has unsupplied imports: wasi: link: unknown import: "burroughs" "spawn"".
func TestAForkBuiltGoProgramRunsWithRealThreadsThroughTheHandle(t *testing.T) {
	wasm, err := os.ReadFile(filepath.Join("internal", "wasi", "testdata", "threads012", "threads012.wasm"))
	if err != nil {
		t.Fatalf("the committed fork-built guest is missing, so this witness has no subject: %v", err)
	}
	var digest uint64
	for w := range 4 {
		digest = digest*1099511628211 ^ threads012Chain(uint64(w)+1) ^ uint64(w)
	}
	want := fmt.Sprintf("%s\ndigest %016x\nworkers 4\ngc VERIFIED nodes 50 finalized 0 collections 8\n",
		threads012Rendezvous, digest)

	var out, errOut syncBuffer
	p, err := burroughs.WASIP1Config{
		Args: []string{"threads012"}, Stdin: strings.NewReader(""), Stdout: &out,
		Stderr: &errOut,
	}.Start(wasm)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	code, err := p.Wait()
	if err != nil {
		t.Fatalf("Wait: %v (stderr: %s)", err, errOut.String())
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if first, _, _ := strings.Cut(out.String(), "\n"); first != threads012Rendezvous {
		t.Fatalf("the guest's rendezvous was not met: its first line is %q, want %q (exit %d)", first,
			threads012Rendezvous, code)
	}
	if code != 0 {
		t.Fatalf("exit %d, want 0 (stdout %q, stderr: %s)", code, out.String(), errOut.String())
	}
	if out.String() != want {
		t.Fatalf("stdout\n%s\nwant\n%s", out.String(), want)
	}
}
