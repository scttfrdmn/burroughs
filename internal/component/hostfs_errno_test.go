// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"os"
	"syscall"
	"testing"
)

// TestRenameOfTheRootAnswersBusyInvalidOrAccess is wasi-testsuite filesystem-rename's `mv . q.txt` (#1631), at
// renameIn: the answer is `busy`, `invalid` or `access`, the three the test accepts and wasmtime 49.0.3 gives one of on
// every platform. On Windows it answered `other`, a Win32 code no table named. The raw error is logged, so each
// platform's run reads which code its kernel gives. The neuter is recorded at fsPlatformLabels.
func TestRenameOfTheRootAnswersBusyInvalidOrAccess(t *testing.T) {
	r, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	rerr := r.Rename(".", "q.txt")
	var errno syscall.Errno
	if errors.As(rerr, &errno) {
		t.Logf("os.Root.Rename(%q, %q) = %v (errno %d)", ".", "q.txt", rerr, uint32(errno))
	} else {
		t.Logf("os.Root.Rename(%q, %q) = %v (%T, no errno)", ".", "q.txt", rerr, rerr)
	}
	switch got := renameIn(r, ".", "q.txt"); got {
	case "busy", "invalid", "access":
	default:
		t.Errorf("renameIn(., q.txt) = %q, want busy, invalid or access", got)
	}
}
