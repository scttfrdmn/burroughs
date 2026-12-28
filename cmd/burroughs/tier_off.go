//go:build !burroughs_compiler

package main

import "io"

// tierReport returns code. A build without the compiler tier has no reach to report (ADR 0204, T6).
func tierReport(_ io.Writer, code int) int { return code }
