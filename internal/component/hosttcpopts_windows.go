// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import "syscall"

// Windows' TCP_KEEPIDLE, TCP_KEEPCNT and TCP_KEEPINTVL (ws2ipdef.h, Windows 10 1709 and later), which the syscall
// package does not define. Go's own net sets them so, through internal/syscall/windows.
const (
	windowsTCPKeepIdle  = 3
	windowsTCPKeepCnt   = 16
	windowsTCPKeepIntvl = 17
)

// tcpKeepSockopt is keep-alive's idle time, interval and count on Windows (ADR 0176).
func tcpKeepSockopt(o tcpOpt) (level, name int, ok bool) {
	switch o {
	case tcpOptKeepIdle:
		return syscall.IPPROTO_TCP, windowsTCPKeepIdle, true
	case tcpOptKeepInterval:
		return syscall.IPPROTO_TCP, windowsTCPKeepIntvl, true
	case tcpOptKeepCount:
		return syscall.IPPROTO_TCP, windowsTCPKeepCnt, true
	default:
		return 0, 0, false // not a keep-alive timing option: tcpSockopt maps the rest
	}
}
