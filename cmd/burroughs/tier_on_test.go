//go:build burroughs_compiler

package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

// The reach report is one line, in the form xbench's tier arm parses (internal/spec/xbench's tierReach),
// written only when it is asked for, and it leaves the command's exit code as it was.
func TestTheTierReportIsOneParsableLineWhenAskedFor(t *testing.T) {
	var w bytes.Buffer
	t.Setenv("BURROUGHS_COMPILER_REPORT", "")
	if code := tierReport(&w, 3); code != 3 || w.Len() != 0 {
		t.Fatalf("unasked, tierReport wrote %q and returned %d", w.String(), code)
	}
	t.Setenv("BURROUGHS_COMPILER_REPORT", "1")
	if code := tierReport(&w, 3); code != 3 {
		t.Fatalf("tierReport returned %d, want the command's 3", code)
	}
	line := w.String()
	if strings.Count(line, "\n") != 1 || !strings.HasPrefix(line, prefix+"compiler tier: ") {
		t.Fatalf("the report is %q, want one line after %q", line, prefix+"compiler tier: ")
	}
	var compiled, declined int
	if _, err := fmt.Sscanf(strings.TrimPrefix(line, prefix+"compiler tier: "), "%d compiled, %d declined",
		&compiled, &declined); err != nil {
		t.Errorf("the report %q does not parse as xbench reads it: %v", line, err)
	}
}
