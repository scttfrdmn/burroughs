// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

//go:build !(unix || windows) || burroughs_noreserve

package burroughs_test

// fallbackBuild reports the Go-allocator fallback, the build `internal/interp/reserve_other.go` selects, whose
// constraint this file repeats. C8's release witness reads it to leave its cross-agent row out there, for the reason its
// doc comment states (#1494, #1579). Only Windows' race job builds it in CI.
const fallbackBuild = true
