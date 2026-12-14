// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

//go:build !windows

package component

import "syscall"

// fsPlatformLabels is empty off Windows: a POSIX kernel's errnos are fsErrnoLabels' (hostfs_errno_windows.go, #1631).
var fsPlatformLabels = map[syscall.Errno]string{}
