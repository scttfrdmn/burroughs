// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package wasi

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/text"
)

// readBufGuest runs one call (%s) against a one-page memory, then a valid 8-byte read of stdin, and writes a
// 16-byte record to stdout: the call's errno, the word at 260 (where the call's count goes, holding 0xa5a5a5a5
// until a count lands), and the follow-up read's 8 bytes. The call's iovecs are at 0 and 8, and a file opened
// from the preopen is fd 3's `f.txt`, its descriptor at 128.
const readBufGuest = `(module
	(import "wasi_snapshot_preview1" "fd_read" (func $read (param i32 i32 i32 i32) (result i32)))
	(import "wasi_snapshot_preview1" "fd_pread" (func $pread (param i32 i32 i32 i64 i32) (result i32)))
	(import "wasi_snapshot_preview1" "random_get" (func $rand (param i32 i32) (result i32)))
	(import "wasi_snapshot_preview1" "path_open" (func $open (param i32 i32 i32 i32 i32 i64 i64 i32 i32) (result i32)))
	(import "wasi_snapshot_preview1" "fd_write" (func $write (param i32 i32 i32 i32) (result i32)))
	(memory (export "memory") 1)
	(data (i32.const 512) "f.txt")
	(func (export "_start")
		(i32.store (i32.const 260) (i32.const 0xa5a5a5a5))
		(i32.store (i32.const 256) %s)
		(i32.store (i32.const 96) (i32.const 264))
		(i32.store (i32.const 100) (i32.const 8))
		(drop (call $read (i32.const 0) (i32.const 96) (i32.const 1) (i32.const 104)))
		(i32.store (i32.const 112) (i32.const 256))
		(i32.store (i32.const 116) (i32.const 16))
		(drop (call $write (i32.const 1) (i32.const 112) (i32.const 1) (i32.const 120)))))`

// iov stores an iovec at addr, as a sequence of guest instructions.
func iov(addr, buf, n uint32) string {
	return fmt.Sprintf("(i32.store (i32.const %d) (i32.const %d)) (i32.store (i32.const %d) (i32.const %d))", addr, buf, addr+4, int32(n))
}

// TestAReadsBuffersAreCheckedBeforeItReads is ADR 0197's witness (grave #1498).
//   - **Each refused row** names a buffer that does not fit a one-page memory, or a count word past it. It must answer
//     `EFAULT`, must not write the count, and must leave stdin unread, so the follow-up read gets stdin's first 8
//     bytes.
//   - **The host must not allocate the buffer's length.** The run's whole host allocation stays under 64 MiB. Before
//     the repair, each length sized a host buffer before its range was checked.
//   - **The lengths are 256 MiB, and 2^32-1 only for the issue's own fd_read specimen.** If the repair regressed, a
//     random_get or fd_pread row would fill or allocate what it was asked for. At 2^32-1, random_get filled 4 GiB, with
//     a 3.57 GB peak RSS read on darwin/arm64 before the repair, which could end a CI runner rather than fail the test.
//     fd_read's unread buffer stays untouched pages.
//   - **The byte total is what is bounded, not the allocation count.** A guest-sized buffer is one allocation like any
//     other, so testing.AllocsPerRun cannot see it.
//   - **The control rows** show that the guest reads, counts and follows up as the refused rows assume. So a refused
//     row's answer is not the guest failing to reach the call.
func TestAReadsBuffersAreCheckedBeforeItReads(t *testing.T) {
	const (
		big       = 256 << 20
		stdin     = "ABCDEFGHIJKLMNOP"
		allocCap  = 64 << 20
		unwritten = 0xa5a5a5a5
	)
	open := "(drop (call $open (i32.const 3) (i32.const 0) (i32.const 512) (i32.const 5) (i32.const 0) (i64.const 0x1fffffff) (i64.const 0) (i32.const 0) (i32.const 128)))"
	rows := []struct {
		name  string
		setup string // instructions run before the call
		call  string
		errno uint32
		count uint32
		next  string
	}{
		{"fd_read control", iov(0, 1024, 8), "(call $read (i32.const 0) (i32.const 0) (i32.const 1) (i32.const 260))", 0, 8, "IJKLMNOP"},
		{"fd_read one buffer past the memory", iov(0, 1024, big), "(call $read (i32.const 0) (i32.const 0) (i32.const 1) (i32.const 260))", uint32(errFault), unwritten, "ABCDEFGH"},
		{"fd_read the issue's specimen, a length of 2^32-1", iov(0, 1024, 0xffffffff), "(call $read (i32.const 0) (i32.const 0) (i32.const 1) (i32.const 260))", uint32(errFault), unwritten, "ABCDEFGH"},
		{"fd_read a valid buffer then one past the memory", iov(0, 1024, 4) + iov(8, 2048, big), "(call $read (i32.const 0) (i32.const 0) (i32.const 2) (i32.const 260))", uint32(errFault), unwritten, "ABCDEFGH"},
		{"fd_read a count past the memory", iov(0, 1024, 8), "(call $read (i32.const 0) (i32.const 0) (i32.const 1) (i32.const 65536))", uint32(errFault), unwritten, "ABCDEFGH"},
		{"fd_pread control", open + iov(0, 1024, 8), "(call $pread (i32.load (i32.const 128)) (i32.const 0) (i32.const 1) (i64.const 0) (i32.const 260))", 0, 8, "ABCDEFGH"},
		{"fd_pread one buffer past the memory", open + iov(0, 1024, big), "(call $pread (i32.load (i32.const 128)) (i32.const 0) (i32.const 1) (i64.const 0) (i32.const 260))", uint32(errFault), unwritten, "ABCDEFGH"},
		{"random_get control", "", "(call $rand (i32.const 1024) (i32.const 8))", 0, unwritten, "ABCDEFGH"},
		{"random_get past the memory", "", fmt.Sprintf("(call $rand (i32.const 1024) (i32.const %d))", big), uint32(errFault), unwritten, "ABCDEFGH"},
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("ABCDEFGHIJKLMNOP"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			wasm, err := text.EncodeModule([]byte(fmt.Sprintf(readBufGuest, r.setup+" "+r.call)))
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			var out bytes.Buffer
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			code, err := Run(Config{
				Wasm: wasm, Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: io.Discard,
				Preopens: []Preopen{{Host: dir, Guest: "/"}},
			})
			runtime.ReadMemStats(&after)
			if err != nil || code != 0 {
				t.Fatalf("Run = (%d, %v)", code, err)
			}
			rec := out.Bytes()
			if len(rec) != 16 {
				t.Fatalf("the guest wrote %d bytes, want its 16-byte record", len(rec))
			}
			errno, count, next := binary.LittleEndian.Uint32(rec), binary.LittleEndian.Uint32(rec[4:]), string(rec[8:])
			if errno != r.errno {
				t.Errorf("errno %d, want %d", errno, r.errno)
			}
			if count != r.count {
				t.Errorf("the count word reads %#x, want %#x", count, r.count)
			}
			if next != r.next {
				t.Errorf("the follow-up read got %q, want %q: stdin was consumed", next, r.next)
			}
			if n := after.TotalAlloc - before.TotalAlloc; n > allocCap {
				t.Errorf("the run allocated %d MB on the host, over the %d MB cap: a guest-sized buffer was allocated", n>>20, allocCap>>20)
			}
		})
	}
}
