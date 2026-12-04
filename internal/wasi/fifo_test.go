// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

//go:build unix

package wasi

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestOnlyATargetThatCannotBlockIsOpenedOnTheAgentsGoroutine is ADR 0158's option (α), row by row: `path_open` opens
// a regular file, a directory, or a path `Stat` cannot read on the agent's goroutine, and anything else, a FIFO or a
// device, through `openOffAgent`, so `Close` can end an open that waits. An opened file of the second kind gets a read
// stream, and a write stream if writable, each taking the goroutine; a regular file gets no read stream, and a write
// stream that writes inline.
//
// Unix-only because the subject is: a FIFO is made with mkfifo, and Windows has no FIFO a path names in a directory.
//
// NEUTERS, run (2026-12-04, darwin/arm64): `targetCannotBlock` answering each way for every target, and
// `attachStreams` giving no file a read stream; the messages are at the two functions.
func TestOnlyATargetThatCannotBlockIsOpenedOnTheAgentsGoroutine(t *testing.T) {
	dir := t.TempDir()
	regular := filepath.Join(dir, "regular")
	if err := os.WriteFile(regular, []byte("x"), 0o600); err != nil {
		t.Fatalf("writing the file: %v", err)
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	for _, row := range []struct {
		name   string
		path   string
		inline bool
	}{
		{"a regular file", regular, true},
		{"a directory", dir, true},
		{"a missing path", filepath.Join(dir, "missing"), true},
		{"a FIFO", fifo, false},
		{"a character device", os.DevNull, false},
	} {
		fi, err := os.Stat(row.path)
		got := targetCannotBlock(fi, err)
		switch {
		case row.inline && !got:
			t.Errorf("%s is opened on a goroutine of its own, and its open cannot wait: the hop is paid for nothing",
				row.name)
		case !row.inline && got:
			t.Errorf("%s is opened on the agent's goroutine, and its open can wait: Close could not end it (contract "+
				"§5 H-3)", row.name)
		}
	}

	// An O_RDWR open of a FIFO does not wait for a peer, on Linux and on darwin, so the test can hold one.
	open := func(path string, flag int) *os.File {
		t.Helper()
		f, err := os.OpenFile(path, flag, 0)
		if err != nil {
			t.Fatalf("opening %s: %v", path, err)
		}
		t.Cleanup(func() { _ = f.Close() })
		return f
	}
	for _, row := range []struct {
		name            string
		path            string
		writable        bool
		wantIn, wantOut bool
		outInlineOK     bool
	}{
		{name: "a FIFO opened read-only", path: fifo, wantIn: true},
		{name: "a FIFO opened writable", path: fifo, writable: true, wantIn: true, wantOut: true},
		{name: "a regular file opened read-only", path: regular},
		{name: "a regular file opened writable", path: regular, writable: true, wantOut: true, outInlineOK: true},
		{name: "a directory", path: dir},
	} {
		flag := os.O_RDONLY
		if row.path == fifo || row.writable {
			flag = os.O_RDWR
		}
		f := open(row.path, flag)
		fi, err := f.Stat()
		e := &fdEntry{file: f, writable: row.writable}
		attachStreams(e, fi, err)
		switch {
		case (e.in != nil) != row.wantIn:
			t.Errorf("%s has a read stream = %v, want %v: a read of a file that can block is one Close must end, and "+
				"a regular file's or a directory's is a disk's", row.name, e.in != nil, row.wantIn)
		case e.in != nil && e.in.inline:
			t.Errorf("%s's read stream reads inline, and its read can block", row.name)
		}
		switch {
		case (e.out != nil) != row.wantOut:
			t.Errorf("%s has a write stream = %v, want %v: every writable file has one, and only a writable one",
				row.name, e.out != nil, row.wantOut)
		case e.out != nil && e.out.inline != row.outInlineOK:
			t.Errorf("%s's write stream writes inline = %v, want %v", row.name, e.out.inline, row.outInlineOK)
		}
	}
}
