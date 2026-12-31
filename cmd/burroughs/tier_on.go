//go:build burroughs_compiler

package main

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/scttfrdmn/burroughs/internal/compile"
)

// tierReport prints the compiler tier's reach in this process to w, when BURROUGHS_COMPILER_REPORT is set,
// and returns code. It is how a harness outside the process learns that a program ran on the tier, rather
// than on the interpreter the tier falls back to for a module it declines (ADR 0204, T6). It is one line,
// written after everything else the command wrote, with each decline's reason and count.
func tierReport(w io.Writer, code int) int {
	if exits := compile.ExitCounts(); exits != nil {
		fmt.Fprintln(w, exitsLine(exits))
	}
	if os.Getenv("BURROUGHS_COMPILER_REPORT") == "" {
		return code
	}
	compiled, declined := compile.Counts()
	total := 0
	reasons := make([]string, 0, len(declined))
	for r, n := range declined {
		total += n
		reasons = append(reasons, fmt.Sprintf("%s=%d", r, n))
	}
	slices.Sort(reasons)
	line := fmt.Sprintf("%scompiler tier: %d compiled, %d declined", prefix, compiled, total)
	if len(reasons) > 0 {
		line += " (" + strings.Join(reasons, ", ") + ")"
	}
	fmt.Fprintln(w, line)
	return code
}

// exitsLine is the exit-count build's line (burroughs_exitcount, ADR 0209). It is printed whether or not the
// reach report is asked for, and before it. It gives each exit code that compiled code left to Go with in
// this process, with its count, sorted by name. No other build counts exits, so no other build prints it.
func exitsLine(exits map[string]uint64) string {
	parts := make([]string, 0, len(exits))
	for name, n := range exits {
		parts = append(parts, fmt.Sprintf("%s=%d", name, n))
	}
	slices.Sort(parts)
	return prefix + "compiler tier exits: " + strings.Join(parts, ", ")
}
