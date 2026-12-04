// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

// Package writebench measures a preview-1 `fd_write`'s cost per call, from `_start` and from a thread the guest
// started through the spawn door, to a writer that cannot block and to one that can. It exists because ADR 0158
// moves a write that can block onto a goroutine of its own, and pre-registers that cost row by row. It also names
// the row that could matter: a write from a spawned thread pays an OS thread's wake, because a spawned agent's
// goroutine is locked to its thread (ADR 0068). No earlier benchmark wrote through `fd_write`, so nothing could
// have priced it (grave #1499).
//
// # The rows
//
// Each op is one `wasi.Run` of a guest that makes `writes` `fd_write`s of one 32-byte iovec to fd 1, and each row
// also reports `ns/write`, the op's time divided by `writes`. A run's own fixed cost (decode, validate,
// instantiate, and the spawn and join on the spawned rows) is in `ns/write` too. It is the same on both arms, and
// `writes` is large enough that it is a small share of the row.
//
//   - `StartDiscard`: from `_start`, to `io.Discard`, which ADR 0158 classes inline. This is its first row,
//     forecast +20 to +60 ns per write.
//   - `StartPipe`: from `_start`, to an `os.Pipe` drained by a goroutine, which ADR 0158 writes through a
//     goroutine of its own. Its second row, forecast +0.5 to +2 µs.
//   - `SpawnedDiscard`: from a spawned thread, to `io.Discard`. Its first row again, on a locked goroutine.
//   - `SpawnedPipe`: from a spawned thread, to the drained pipe. Its third row, forecast +5 to +30 µs, and the
//     row the ADR named as the one an A/B must measure.
//
// The arms differ only in `internal/wasi`. Run with `--graft`, because this package was written alongside the
// change it prices.
package writebench

import (
	"io"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/text"
	"github.com/scttfrdmn/burroughs/internal/wasi"
)

// writes is the number of `fd_write`s one run makes, and it must match the guests' loop bound below.
const writes = 1000

// guestHead is both guests' shared prefix: the imports, a shared memory, a 32-byte line, and `$writes`, which makes
// `writes` `fd_write`s of it to fd 1, its iovec at 512 and its count at 520.
const guestHead = `(module
	(import "wasi_snapshot_preview1" "fd_write" (func $write (param i32 i32 i32 i32) (result i32)))
	(import "burroughs" "spawn" (func $spawn (param i32)))
	(memory (export "memory") 1 1 shared)
	(data (i32.const 256) "0123456789abcdef0123456789abcde\n")
	(func $writes (local $i i32)
		(i32.store (i32.const 512) (i32.const 256))
		(i32.store (i32.const 516) (i32.const 32))
		(loop $l
			(drop (call $write (i32.const 1) (i32.const 512) (i32.const 1) (i32.const 520)))
			(local.set $i (i32.add (local.get $i) (i32.const 1)))
			(br_if $l (i32.lt_u (local.get $i) (i32.const 1000)))))
	(func (export "mstart") (param i32)
		(call $writes)
		(i32.atomic.store (i32.const 0) (i32.const 1))
		(drop (memory.atomic.notify (i32.const 0) (i32.const 1))))
`

// startWAT writes from `_start`. It imports the spawn door too, so both guests link the same host.
const startWAT = guestHead + `	(func (export "_start") (call $writes)))`

// spawnedWAT starts one thread through the door, which makes the writes, and `_start` waits for its flag at 0.
const spawnedWAT = guestHead + `	(func (export "_start")
		(call $spawn (i32.const 0))
		(loop $w
			(if (i32.eqz (i32.atomic.load (i32.const 0)))
				(then
					(drop (memory.atomic.wait32 (i32.const 0) (i32.const 0) (i64.const -1)))
					(br $w))))))`

func assemble(b *testing.B, src string) []byte {
	b.Helper()
	wasm, err := text.EncodeModule([]byte(src))
	if err != nil {
		b.Fatalf("assembling the guest failed, so no row was measured: %v", err)
	}
	return wasm
}

// drainedPipe is an `os.Pipe` whose read end a goroutine drains, so a write to it waits only on the kernel's
// buffer, never on a reader that stopped. It returns the write end and a function that closes it and waits for the
// drain, which counts the bytes it read so a run that wrote nothing is caught.
func drainedPipe(b *testing.B) (*os.File, func() int64) {
	b.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		b.Fatalf("os.Pipe: %v", err)
	}
	var (
		n  int64
		wg sync.WaitGroup
	)
	wg.Go(func() {
		n, _ = io.Copy(io.Discard, r)
		_ = r.Close()
	})
	return w, func() int64 {
		_ = w.Close()
		wg.Wait()
		return n
	}
}

// runOnce is one op: one run of the guest to stdout, which must exit 0.
func runOnce(b *testing.B, wasm []byte, stdout io.Writer) {
	b.Helper()
	code, err := wasi.Run(wasi.Config{
		Wasm: wasm, Args: []string{"writebench"}, Stdin: strings.NewReader(""), Stdout: stdout, Stderr: io.Discard,
	})
	if err != nil || code != 0 {
		b.Fatalf("the guest's run returned (%d, %v), want (0, nil)", code, err)
	}
}

// bench is every row's body: src's guest, run once per op, to io.Discard or to a drained pipe.
func bench(b *testing.B, src string, pipe bool) {
	b.Helper()
	wasm := assemble(b, src)
	stdout := io.Discard // an io.Writer, so the pipe's *os.File can replace it
	var done func() int64
	if pipe {
		stdout, done = drainedPipe(b)
	} else {
		// io.Discard cannot say what reached it, so a Discard row checks its guest on one untimed run into a
		// *strings.Builder first. That writer is inline on both arms, as io.Discard is.
		var sb strings.Builder
		runOnce(b, wasm, &sb)
		if got, want := sb.Len(), writes*32; got != want {
			b.Fatalf("an untimed run wrote %d bytes to stdout, want %d: the guest did not make its writes", got, want)
		}
	}
	for b.Loop() {
		runOnce(b, wasm, stdout)
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*writes), "ns/write")
	if done != nil {
		if got, want := done(), int64(b.N*writes*32); got != want {
			b.Fatalf("the pipe's reader drained %d bytes, want %d: the guest did not make its writes", got, want)
		}
	}
}

func BenchmarkStartDiscard(b *testing.B)   { bench(b, startWAT, false) }
func BenchmarkStartPipe(b *testing.B)      { bench(b, startWAT, true) }
func BenchmarkSpawnedDiscard(b *testing.B) { bench(b, spawnedWAT, false) }
func BenchmarkSpawnedPipe(b *testing.B)    { bench(b, spawnedWAT, true) }
