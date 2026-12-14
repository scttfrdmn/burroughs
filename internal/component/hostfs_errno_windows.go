// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import "syscall"

// Windows' error codes wasmtime 49.0.3 maps onto `wasi:filesystem`'s error-code (#1631): its from_raw_os_error in
// crates/wasi/src/filesystem.rs, cfg(windows). Go's os.Root returns them as syscall.Errno, which fsErrnoLabels keys by
// the POSIX numbers and the os sentinels cover only in part, so a sharing violation answered `other`.
const (
	winErrorFileNotFound          syscall.Errno = 2
	winErrorPathNotFound          syscall.Errno = 3
	winErrorAccessDenied          syscall.Errno = 5
	winErrorInvalidHandle         syscall.Errno = 6
	winErrorNotEnoughMemory       syscall.Errno = 8
	winErrorOutOfMemory           syscall.Errno = 14
	winErrorNotReady              syscall.Errno = 21
	winErrorSharingViolation      syscall.Errno = 32
	winErrorNotSupported          syscall.Errno = 50
	winErrorFileExists            syscall.Errno = 80
	winErrorInvalidParameter      syscall.Errno = 87
	winErrorBrokenPipe            syscall.Errno = 109
	winErrorBufferOverflow        syscall.Errno = 111
	winErrorInvalidName           syscall.Errno = 123
	winErrorNegativeSeek          syscall.Errno = 131
	winErrorDirNotEmpty           syscall.Errno = 145
	winErrorBusy                  syscall.Errno = 170
	winErrorAlreadyExists         syscall.Errno = 183
	winErrorDirectory             syscall.Errno = 267
	winErrorDirectoryNotSupported syscall.Errno = 336
	winErrorStoppedOnSymlink      syscall.Errno = 681
	winErrorPrivilegeNotHeld      syscall.Errno = 1314
	winErrorNotAReparsePoint      syscall.Errno = 4390
)

// fsPlatformLabels is wasmtime's Windows table, row for row, and one row of its fallback: a code the table does not
// name is read by Rust std's error kind, and ERROR_INVALID_PARAMETER's is InvalidInput, which wasmtime answers
// `invalid`. fsErrorLabel consults it after fsErrnoLabels and before the os sentinels, so it answers the codes
// fsErrnoLabels does not name. On Windows that table names two: syscall.ENOENT is ERROR_FILE_NOT_FOUND, which both
// answer `no-entry`, and syscall.ENOTDIR is ERROR_PATH_NOT_FOUND, which fsErrnoLabels answers `not-directory` where
// wasmtime's table answers `no-entry`. That one is left as it was: no lane row reads it, and it is #1685's.
//
// The neuter is the tree before the table, as main's Windows runs read it: filesystem-rename's `mv . q.txt` answered
// `other` (#1631, windows.yml run 49081994994). The unit witness's own neuter is not run, for want of a Windows host
// here: TestRenameOfTheRootAnswersBusyInvalidOrAccess logs the raw error on every platform, so CI's Windows run reads
// which code it is.
var fsPlatformLabels = map[syscall.Errno]string{
	winErrorFileNotFound: "no-entry", winErrorPathNotFound: "no-entry", winErrorAccessDenied: "access",
	winErrorSharingViolation: "access", winErrorPrivilegeNotHeld: "not-permitted", winErrorInvalidHandle: "bad-descriptor",
	winErrorInvalidName: "no-entry", winErrorNotEnoughMemory: "insufficient-memory", winErrorOutOfMemory: "insufficient-memory",
	winErrorDirNotEmpty: "not-empty", winErrorNotReady: "busy", winErrorBusy: "busy", winErrorNotSupported: "unsupported",
	winErrorFileExists: "exist", winErrorBrokenPipe: "pipe", winErrorBufferOverflow: "name-too-long",
	winErrorNotAReparsePoint: "invalid", winErrorNegativeSeek: "invalid", winErrorDirectory: "not-directory",
	winErrorAlreadyExists: "exist", winErrorStoppedOnSymlink: "loop", winErrorDirectoryNotSupported: "is-directory",
	winErrorInvalidParameter: "invalid",
}
