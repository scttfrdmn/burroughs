// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

//go:build unix && !darwin && !linux

package component

// tcpKeepSockopt is keep-alive's idle time, interval and count elsewhere (ADR 0176): none, so each method answers
// `not-supported`. No CI job runs on these systems, so the answer is unwitnessed.
func tcpKeepSockopt(tcpOpt) (level, name int, ok bool) { return 0, 0, false }
