// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

// Package writebench measures a component's stdout write per call, through WASI 0.2's
// output-stream.blocking-write-and-flush and WASI 0.3's write-via-stream, to a writer that cannot block and to one
// that can. It exists because ADR 0159 moves a component's write that can block onto preview 1's write goroutine,
// inside a blocking excursion, and for WASI 0.3 out from under the instance's lock, and pre-registers that cost row by
// row. No component benchmark isolated a write: the serve benchmarks' rows each make one write among a request's
// work (grave #1502). It is `internal/wasi/writebench`'s model, one level up.
//
// # The rows
//
// Each op is one `Component.Call` of a loaded Component's `write-lines` export, which makes `writes` writes of one
// 32-byte line to stdout, and each row also reports `ns/write`, the op's time divided by `writes`. The call's own
// fixed cost (its task, the stream or the handle, and the return) is in `ns/write` too. It is the same on both arms,
// and `writes` is large enough that it is a small share of the row. ADR 0159 named `wasi:cli/run` as the export,
// and `Component.Call` does not yet lift a sync lift's `result`, so each guest exports its run as a u32.
//
//   - `P2Discard` and `P3Discard`: to `io.Discard`, with stderr discarded, a pair ADR 0159 classes inline. Its first
//     row, forecast within ±2%.
//   - `P2Pipe`: through WASI 0.2, to an `os.Pipe` drained by a goroutine, which ADR 0159 writes through preview 1's
//     write goroutine inside an excursion. Its second row, forecast +1 to +3 µs per write.
//   - `P3Pipe`: the same through WASI 0.3, which also leaves and retakes the instance's lock. Its third row,
//     forecast +1.2 to +4 µs per write.
//
// The arms differ in `internal/component`, `internal/wasi` and the root package's `LoadComponent`. Run with
// `--graft`, because this package was written alongside the change it prices.
package writebench

import (
	"context"
	"io"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/scttfrdmn/burroughs"
)

// writes is the number of writes one call makes, and it must match the guests' loop bound in testdata.
const writes = 1000

// The two guests, and the export each op calls: a sync lift of a u32, since `Component.Call` does not yet lift a
// sync lift's `result`, which `wasi:cli/run`'s is.
const (
	p2Wasm = "testdata/p2-writes.wasm"
	p3Wasm = "testdata/p3-writes.wasm"
	export = "write-lines"
)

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

// load loads the guest once, with stdout as its stdout and its stderr discarded.
func load(b *testing.B, path string, stdout io.Writer) *burroughs.Component {
	b.Helper()
	wasm, err := os.ReadFile(path)
	if err != nil {
		b.Fatalf("the committed guest is missing, so no row was measured: %v", err)
	}
	comp, err := burroughs.ComponentConfig{Stdout: stdout}.LoadComponent(wasm)
	if err != nil {
		b.Fatalf("LoadComponent: %v", err)
	}
	return comp
}

// callOnce is one op: one call of the guest's `write-lines`, which must return without an error.
func callOnce(b *testing.B, comp *burroughs.Component) {
	b.Helper()
	if _, err := comp.Call(context.Background(), export); err != nil {
		b.Fatalf("the guest's %s returned %v, want no error", export, err)
	}
}

// bench is every row's body: the guest, loaded once, called once per op, to io.Discard or to a drained pipe.
func bench(b *testing.B, path string, pipe bool) {
	b.Helper()
	b.Setenv("BURROUGHS_ASYNC", "1")
	stdout := io.Discard // an io.Writer, so the pipe's *os.File can replace it
	var done func() int64
	if pipe {
		stdout, done = drainedPipe(b)
	} else {
		// io.Discard cannot say what reached it, so a Discard row checks its guest on one untimed call into a
		// *strings.Builder first. That writer is inline on both arms, as io.Discard is.
		var sb strings.Builder
		check := load(b, path, &sb)
		callOnce(b, check)
		_ = check.Close()
		if got, want := sb.Len(), writes*32; got != want {
			b.Fatalf("an untimed call wrote %d bytes to stdout, want %d: the guest did not make its writes", got, want)
		}
	}
	comp := load(b, path, stdout)
	for b.Loop() {
		callOnce(b, comp)
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*writes), "ns/write")
	if err := comp.Close(); err != nil {
		b.Fatalf("Close: %v", err)
	}
	if done != nil {
		if got, want := done(), int64(b.N*writes*32); got != want {
			b.Fatalf("the pipe's reader drained %d bytes, want %d: the guest did not make its writes", got, want)
		}
	}
}

func BenchmarkP2Discard(b *testing.B) { bench(b, p2Wasm, false) }
func BenchmarkP2Pipe(b *testing.B)    { bench(b, p2Wasm, true) }
func BenchmarkP3Discard(b *testing.B) { bench(b, p3Wasm, false) }
func BenchmarkP3Pipe(b *testing.B)    { bench(b, p3Wasm, true) }
