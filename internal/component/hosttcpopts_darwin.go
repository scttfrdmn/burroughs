// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import "syscall"

// darwin's TCP_KEEPINTVL and TCP_KEEPCNT, which the syscall package does not define on every darwin architecture
// (Go's own net names them so, in tcpsockopt_darwin.go).
const (
	darwinTCPKeepIntvl = 0x101
	darwinTCPKeepCnt   = 0x102
)

// tcpKeepSockopt is keep-alive's idle time, interval and count on darwin (ADR 0176): the idle time is TCP_KEEPALIVE.
func tcpKeepSockopt(o tcpOpt) (level, name int, ok bool) {
	switch o {
	case tcpOptKeepIdle:
		return syscall.IPPROTO_TCP, syscall.TCP_KEEPALIVE, true
	case tcpOptKeepInterval:
		return syscall.IPPROTO_TCP, darwinTCPKeepIntvl, true
	case tcpOptKeepCount:
		return syscall.IPPROTO_TCP, darwinTCPKeepCnt, true
	default:
		return 0, 0, false // not a keep-alive timing option: tcpSockopt maps the rest
	}
}
