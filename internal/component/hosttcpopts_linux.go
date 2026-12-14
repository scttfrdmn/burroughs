// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import "syscall"

// tcpKeepSockopt is keep-alive's idle time, interval and count on Linux (ADR 0176).
func tcpKeepSockopt(o tcpOpt) (level, name int, ok bool) {
	switch o {
	case tcpOptKeepIdle:
		return syscall.IPPROTO_TCP, syscall.TCP_KEEPIDLE, true
	case tcpOptKeepInterval:
		return syscall.IPPROTO_TCP, syscall.TCP_KEEPINTVL, true
	case tcpOptKeepCount:
		return syscall.IPPROTO_TCP, syscall.TCP_KEEPCNT, true
	default:
		return 0, 0, false // not a keep-alive timing option: tcpSockopt maps the rest
	}
}
