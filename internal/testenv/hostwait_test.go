// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package testenv_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// hostWaitClass is how engine shutdown reaches a host call's wait (ADR 0158, grave #1499).
type hostWaitClass string

const (
	// waitCtx: the wait selects on a channel engine shutdown closes. In preview 1 that is the call's context
	// (`Caller.Context`), which `Close` cancels for every thread. In a component's blocking excursion it is the
	// context, the waiting Thread's `abort`, which `Close` closes (`killParked`), or a channel the row names in `ends`.
	waitCtx hostWaitClass = "ctx"
	// waitInline: the call waits on nothing outside the engine, or on nothing that can fail to return.
	waitInline hostWaitClass = "inline"
	// waitPoll: a bounded wait that re-checks. No row is in it today.
	waitPoll hostWaitClass = "poll"
	// waitHost: a component site that runs on a host goroutine, not on an agent's: no thread parks in it, and the
	// goroutine census (`TestEveryEngineGoroutineIsAtASiteADecisionAuthorises`) names how `Close` ends the goroutine.
	waitHost hostWaitClass = "host"
	// waitNone: shutdown does not reach the wait. The row's `gap` says which case, and the test prints it: contract §5
	// H-3 is false there, recorded rather than repaired.
	waitNone hostWaitClass = "none"
)

// hostWaitRow is what the census says about one host function, or one component declaration.
type hostWaitRow struct {
	class hostWaitClass
	// sites are the wait sites the row's code reaches, with how many calls of each there are. A preview-1 site is
	// `declaration: receiver.Method`; a component site is a `select` rendered with its cases, a bare channel
	// operation, or `receiver.Method`.
	sites map[string]int
	// ends are the channels, other than a context's `Done` and `abort`, that engine shutdown closes, for a component
	// `ctx` row.
	ends []string
	// via is the declaration of package `wasi` a component `ctx` row's excursion waits through, keyed as the preview-1
	// walk keys it (`(*ReadStream).Read`, `OpenOffAgent`). Required of a `ctx` row whose excursion has no select of its
	// own: the excursion must call it, and the preview-1 walk from it must reach a select on a context's `Done` (ADR
	// 0159).
	via string
	why string
	// witness names the test that parks the call and watches `Close` end it, for a preview-1 row that can park.
	witness string
	// gap is a case the row's mechanism does not reach. Required of a `none` row, and allowed of any.
	gap string
}

// hostWaitKey keys a component row: the file, relative to the module root, and the enclosing declaration.
type hostWaitKey struct{ path, decl string }

// The calls that can wait on something outside the engine (ADR 0158, census A): I/O on a host object, an open, and a
// network operation. A metadata call (`Stat`, `Lstat`, `Mkdir`, `Remove`) opens nothing, so it waits on no peer; a
// `ReadDir` on an opened directory is a disk's read; and a `Close` is named in the ADR's Not decided here.
var (
	hostWaitIOMethods   = map[string]bool{"Read": true, "Write": true, "ReadAt": true, "WriteAt": true}
	hostWaitOpenMethods = map[string]bool{"Open": true, "OpenFile": true, "OpenRoot": true, "ReadDir": true}
	hostWaitNetMethods  = map[string]bool{"Accept": true, "Dial": true, "DialContext": true, "RoundTrip": true}
	// hostWaitEngineTypes are receivers whose `Read` and `Write` are guest memory, the engine's own (ADR 0155).
	hostWaitEngineTypes = map[string]bool{"*interp.Caller": true, "*interp.CanonCaller": true}
)

// TestEveryBlockingHostCallIsInterruptibleByShutdown is contract §5 H-3's census (ADR 0158, grave #1499): *"a thread
// parked in a blocking host call MUST be interruptible by engine shutdown"*.
//
// # Preview 1, keyed by host function
//
// The domain is derived from the code: every name `(*host).imports0` supplies, read from its map literal, and the
// spawn door. Each has a row with its class, and the wait sites its declaration reaches through the package's own
// calls. The walk follows a call to a function or method of package `wasi`; a method call is narrowed to the
// receiver's type where a receiver, a parameter, a field, a `var`, a composite literal or a call's declared result
// types it, and an untyped receiver reaches every package method of the name, the conservative direction. A function
// literal is part of the declaration it is written in, so the closure `openTarget` is handed is walked where `pathOpen`
// writes it.
//
// **It fails on**: a function with no row, a row whose function is gone, a reached site no row lists, a listed site no
// longer reached, a `ctx` row that reaches no `select` on a context's `Done`, and an `inline` row that reaches one or
// starts a goroutine. The `why` is the row's argument that every listed site is either behind that wait or cannot
// block, and the witness is the run that shows it.
//
// # The component path, keyed by file and declaration
//
// Every non-test file of `internal/component`, two kinds of site:
//
//   - **every wait inside a blocking excursion**, a `CanonCaller.Blocking` call's arguments: each `select`, each bare
//     channel operation, and each call above. That is what *"parked in a blocking host call"* means on the canon
//     adapter (H-1's mark), so the canon built-ins' waits are here: `waitable-set.wait`, a future's or a stream's own
//     wait, `subtask.cancel`, a sync lower's. A guest parked on stdin's bytes (ADR 0122) or an HTTP response (ADR
//     0101, ADR 0135) parks in one of them;
//   - **every call above outside an excursion**, other than inside a `go` statement's literal, whose goroutine is the
//     goroutine census's row. A site in a declaration that only a host goroutine runs is classed `host`, and one an
//     agent runs outside an excursion is a wait H-1's mark does not cover either.
//
// It fails on a declaration with a site and no row, a row with no site, and a site count that differs. A `ctx` row's
// every `select` has a case on a context's `Done`, on `abort` or on a channel the row names; a `ctx` row whose excursion
// has no select names the preview-1 declaration it waits through (`via`), which the excursion calls and whose preview-1
// walk reaches a select on a context's `Done`; a `none` row says its gap.
//
// # What it cannot see, stated before it runs
//
//   - **A component wait reached through a call**, other than inside the excursion: the component family is lexical,
//     so a helper an excursion calls is its own declaration's row, by its own kind. The preview-1 family walks calls,
//     and a `via` borrows its walk for the one package it is named in.
//   - **Which of a `via`'s selects the wait is.** The walk asks that one select it reaches is on a context's `Done`, as
//     a preview-1 `ctx` row's does: a stream whose turn is taken on its context and whose outcome is waited on without
//     it would pass, and the witness is what runs the wait.
//   - **What a site's receiver is at run time.** A `Read` on an `*os.File` waits or not by the file's kind, which is
//     why the rows say which kinds reach which site.
//
// Its neuters are executable, in `TestTheHostWaitCensusFailsOnAnUnlistedSite`.
//
// NEUTER, run by hand (2026-12-04, darwin/arm64): a scratch `e.file.Read(nil)` added to `fdFilestatGet`, the census
// unchanged, and this fails with "fd_filestat_get reaches a wait site its row does not list: (*host).fdFilestatGet:
// e.file.Read (1 call(s), the row says 0)".
func TestEveryBlockingHostCallIsInterruptibleByShutdown(t *testing.T) {
	t.Run("preview1", func(t *testing.T) {
		p := parseHostPackage(t, "wasi", 100)
		census := preview1WaitCensus()
		if errs := checkPreview1Waits(p, preview1Handlers(t, p, preview1Supplied), census); len(errs) != 0 {
			t.Error(strings.Join(errs, "\n"))
		}
		classes := map[hostWaitClass]int{}
		for _, name := range slices.Sorted(maps.Keys(census)) {
			classes[census[name].class]++
			if g := census[name].gap; g != "" {
				t.Logf("H-3 window, recorded: %s: %s", name, g)
			}
		}
		t.Logf("%d preview-1 row(s): %v", len(census), classes)
	})
	t.Run("component", func(t *testing.T) {
		p := parseHostPackage(t, "component", 500)
		if errs := checkComponentWaits(t, p, parseHostPackage(t, "wasi", 100), componentWaitCensus()); len(errs) != 0 {
			t.Error(strings.Join(errs, "\n"))
		}
	})
}

// preview1WaitCensus is the preview-1 family's rows, keyed by the preview-1 name, and `burroughs.spawn` for the door.
func preview1WaitCensus() map[string]hostWaitRow {
	inline := func(why string) hostWaitRow { return hostWaitRow{class: waitInline, why: why} }
	noIO := "it reads and writes guest memory and host state, and calls nothing that waits outside the engine"
	refused := "it refuses by name (`refuseNosys`), counting the refusal under the host's lock"
	return map[string]hostWaitRow{
		"args_get":            inline(noIO),
		"args_sizes_get":      inline(noIO),
		"environ_get":         inline(noIO),
		"environ_sizes_get":   inline(noIO),
		"clock_time_get":      inline(noIO),
		"clock_res_get":       inline(noIO),
		"sched_yield":         inline(noIO),
		"proc_exit":           inline("it returns the exit error, which ends the instance (ADR 0090)"),
		"fd_fdstat_get":       inline(noIO),
		"fd_fdstat_set_flags": inline("a no-op that answers success"),
		"fd_prestat_get":      inline(noIO),
		"fd_prestat_dir_name": inline(noIO),
		"fd_close": inline("it closes the descriptor, which waits on no peer for a file, a FIFO or a directory. A " +
			"terminal's close may drain its output, which ADR 0158 names in Not decided here"),
		"fd_filestat_get":       inline("an fstat, or a stat of a preopen's root: metadata, no open"),
		"path_filestat_get":     inline("a stat of a resolved path: metadata, no open"),
		"path_create_directory": inline("a mkdirat through the grant's root: metadata, no open"),
		"path_remove_directory": inline("an lstat and an unlinkat through the grant's root: metadata, no open"),
		"path_unlink_file":      inline("an lstat and an unlinkat through the grant's root: metadata, no open"),
		"random_get": {
			class: waitInline, sites: map[string]int{"randomBytes: crand.Read": 1},
			why: "crypto/rand's getrandom, which waits only before the kernel's pool is first seeded at boot, before " +
				"any run",
		},
		"fd_readdir": {
			class: waitInline, sites: map[string]int{"(*host).fdReaddir: os.ReadDir": 1},
			why: "os.ReadDir opens with O_DIRECTORY, so a FIFO or a device at the path fails at once with ENOTDIR " +
				"rather than waiting, and reading a directory is a disk's read",
		},
		"fd_pread": {
			class: waitInline, sites: map[string]int{"(*host).fdPread: e.file.ReadAt": 1},
			why: "a positional read: a regular file's is a disk's, and a pipe, a FIFO, a socket or a terminal answers " +
				"ESPIPE at once. A character device that implements positional reads and waits is named in ADR 0158's " +
				"Not decided here",
		},
		"fd_pwrite": {
			class: waitInline, sites: map[string]int{"(*host).fdPwrite: e.file.WriteAt": 1},
			why: "a positional write, fd_pread's case",
		},
		"poll_oneoff": {
			class: waitCtx,
			why: "its clock wait selects on time.After and on Caller.Context().Done(), so Close ends it (contract §5 " +
				"H-3, ADR 0080); a non-clock subscription is ENOSYS and waits on nothing",
			witness: "TestNoTimerDeliveryWritesLinearMemoryWhileAStopIsHeld",
		},
		"fd_read": {
			class: waitCtx,
			sites: map[string]int{"readSome: r.Read": 1},
			why: "readSome's Read is reached three ways. Stdin's read stream, and an opened FIFO's or device's, reads " +
				"a source that can block on its own goroutine (startRead), and the call selects on the outcome and on " +
				"its context (readStream.read), so Close ends it (ADR 0157, ADR 0158). The same stream reads an " +
				"in-memory source or a regular file inline, and fdRead reads an opened regular file or directory " +
				"directly: each is a read of memory or a disk",
			witness: "TestCloseEndsAThreadParkedReadingAStdinThatNeverDelivers, TestCloseEndsAThreadParkedOnAFIFO",
		},
		"fd_write": {
			class: waitCtx,
			sites: map[string]int{"sink: w.Write": 1},
			why: "sink's Write is reached two ways. A write stream whose writer can block, a pipe, a terminal, an " +
				"embedder's own type or an opened FIFO or device, writes on its own goroutine (startWrite), and the " +
				"call selects on the outcome and on its context (writeStream.write), so Close ends it (ADR 0158). An " +
				"in-memory writer, io.Discard and a regular file are written inline: memory or a disk",
			witness: "TestCloseEndsAThreadParkedWritingAStdoutThatNeverAccepts",
		},
		"path_open": {
			class: waitCtx,
			sites: map[string]int{
				"(*host).pathOpen: os.Open":        1,
				"(*host).pathOpen: root.OpenFile":  1,
				"attachDirRoot: dir.root.OpenRoot": 1,
			},
			why: "each open in pathOpen is handed to openTarget, which opens a regular file, a directory or a missing " +
				"path (a create) inline, and anything else, a FIFO, a device or a socket, on its own goroutine " +
				"(openOffAgent), whose wait selects on the context, so Close ends it (ADR 0158). attachDirRoot's " +
				"OpenRoot runs only for a file fstat says is a directory",
			witness: "TestCloseEndsAThreadParkedOnAFIFO",
			gap: "a target swapped for a FIFO between the Stat and the open is opened inline, ADR 0158's named " +
				"window, and so is a directory swapped before attachDirRoot's OpenRoot, which does not pass O_DIRECTORY",
		},
		"burroughs.spawn": inline("the spawn door's only wait is the engine's own, for a stop round to end (ADR " +
			"0151), and Close ends it as ErrClosed"),

		// Refused by name: each is `refuseNosys`, which waits on nothing.
		"fd_seek":                 inline(refused),
		"fd_filestat_set_size":    inline(refused),
		"path_readlink":           inline(refused),
		"path_symlink":            inline(refused),
		"fd_sync":                 inline(refused),
		"fd_datasync":             inline(refused),
		"fd_allocate":             inline(refused),
		"fd_filestat_set_times":   inline(refused),
		"path_filestat_set_times": inline(refused),
		"path_link":               inline(refused),
		"path_rename":             inline(refused),
		"fd_renumber":             inline(refused),
		"fd_fdstat_set_rights":    inline(refused),
		"fd_advise":               inline(refused),
		"fd_tell":                 inline(refused),
		"sock_accept":             inline(refused),
		"sock_recv":               inline(refused),
		"sock_send":               inline(refused),
		"sock_shutdown":           inline(refused),
		"proc_raise":              inline(refused),
	}
}

// componentWaitCensus is the component family's rows, keyed by file and declaration.
//
// No row is `none`. The five that were, a stdio write in each WASI version, a WASI 0.2 stdin read, an open of a FIFO
// in a grant, and a sync `subtask.cancel` by a waiter with no abort, are repaired by ADR 0159 (grave #1502), each with
// a witness that parks the call and watches `Close` end it.
func componentWaitCensus() map[hostWaitKey]hostWaitRow {
	cm := func(file, decl string) hostWaitKey { return hostWaitKey{"internal/component/" + file, decl} }
	host := func(why string, sites map[string]int) hostWaitRow {
		return hostWaitRow{class: waitHost, sites: sites, why: why}
	}
	inline := func(why string, sites map[string]int) hostWaitRow {
		return hostWaitRow{class: waitInline, sites: sites, why: why}
	}
	ctxAbort := "the excursion selects on the context, which Close cancels, and on the waiting Thread's abort, which " +
		"Close closes (killParked)"
	return map[hostWaitKey]hostWaitRow{
		// Waits inside a blocking excursion: the canon built-ins'.
		cm("async_future.go", "(*asyncHandles).awaitSyncCopy"): {
			class: waitCtx, why: "a sync future's or stream's read or write (ADR 0189): " + ctxAbort,
			sites: map[string]int{"select [<-wake | <-c.Context().Done() | <-abort | <-h.lock.wait()]": 1},
		},
		cm("async_waitset.go", "waitableSetWait"): {
			class: waitCtx,
			why: "waitable-set.wait, where a guest parked on stdin's bytes (ADR 0122) or an HTTP response (ADR 0101, " +
				"ADR 0135) waits: " + ctxAbort,
			sites: map[string]int{"select [<-wake | <-c.Context().Done() | <-abort | <-h.lock.wait()]": 1},
		},
		cm("cross_component.go", "liftAsAsyncImpl"): {
			class: waitCtx, why: "a cross-component async call's first segment: the excursion selects on the context",
			sites: map[string]int{"select [<-task.firstSeg | <-c.Context().Done()]": 1},
		},
		cm("cross_component.go", "syncLiftAsAsyncImpl"): {
			class: waitCtx,
			why: "an async lower of an async-typed sync lift waits for its callee's first segment (ADR 0183): the " +
				"excursion selects on the context, as liftAsAsyncImpl's does",
			sites: map[string]int{"select [<-seg.firstSeg | <-c.Context().Done()]": 1},
		},
		cm("async_synclower.go", "(*asyncHandles).awaitSyncLower"): {
			class: waitCtx, ends: []string{"call.wake"},
			why: "a blocking sync lower: the Thread's abort, which Close closes (killParked), and call.wake, which " +
				"Close's stop closes for a waiter with no abort (stopHostWaits, ADR 0126)",
			sites: map[string]int{"select [<-call.wake | <-abort | <-h.lock.wait()]": 1},
		},
		cm("async_subtask.go", "subtaskCancel"): {
			class: waitCtx, why: "subtask.cancel's two waits for a callee's hand-back: " + ctxAbort + ", and " +
				"subtaskCancelBound. A waiter that holds no run slot, a core-level Invoke that bypasses the component " +
				"(ADR 0073's population), has no abort, and its context is what Close reaches (ADR 0159)",
			sites: map[string]int{
				"select [<-x.done | <-c.Context().Done() | <-abort | <-h.lock.wait() | <-time.After(subtaskCancelBound)]": 1,
				"select [<-wake | <-c.Context().Done() | <-abort | <-h.lock.wait() | <-time.After(subtaskCancelBound)]":   1,
			},
			witness: "TestCloseEndsASyncSubtaskCancelWhoseHostNeverResolves",
		},
		cm("cmsched.go", "(*cmScheduler).giveBack"): {
			class: waitCtx, ends: []string{"s.stop", "self.kill"},
			why: "a Thread's handoff to the scheduler and its wait to be resumed, and a suspension over a lent hold's " +
				"wait with no handoff (ADR 0183): Close kills every parked Thread (killParked closes its kill) and " +
				"then stops the scheduler (stopScheduler closes stop)",
			sites:   map[string]int{"select [s.back <- | <-s.stop]": 1, "select [<-self.resume | <-self.kill]": 2},
			witness: "TestCloseEndsASuspendedSyncCalleesGoroutine",
		},
		cm("host.go", "(*Host).blockingRead"): {
			class: waitCtx, via: "(*ReadStream).Read", sites: map[string]int{"self.in.Read": 1},
			why: "WASI 0.2's input-stream.blocking-read reads through preview 1's read stream (ADR 0157): a stdin " +
				"that can block is read on the stream's own goroutine, and the excursion waits on the outcome and on " +
				"the agent's context, which Close cancels, so the excursion's poll ends the agent (ADR 0159). An " +
				"in-memory stdin or a regular file is read inline: memory or a disk",
			witness: "TestCloseEndsAComponentParkedReadingAStdinThatNeverDelivers",
		},
		cm("hoststdio.go", "(*stdioOut).writeOffAgent"): {
			class: waitCtx, via: "(*WriteStream).Write", sites: map[string]int{"o.stream.Write": 1},
			why: "a stdio write whose writer can block, WASI 0.2's output-stream write or WASI 0.3's write-via-stream " +
				"sink, is made through preview 1's write stream (ADR 0158) inside an excursion, with the instance's " +
				"lock released: the write runs on the stream's own goroutine, and the excursion waits on the outcome " +
				"and on the agent's context, which Close cancels (ADR 0159)",
			witness: "TestCloseEndsAComponentParkedWritingAStdoutThatNeverAccepts",
		},
		cm("hostfs.go", "(*fsDescriptor).openFileOffAgent"): {
			class: waitCtx, via: "OpenOffAgent", sites: map[string]int{"d.dir.OpenFile": 1},
			why: "open-at's open of a target that can block, a FIFO, a device or a socket, runs on preview 1's open " +
				"goroutine (ADR 0158), and the excursion waits on the outcome and on the agent's context, which Close " +
				"cancels (ADR 0159)",
			witness: "TestCloseEndsAComponentParkedOpeningAFIFO",
		},

		// Inline: the write, the open or the read cannot wait on a peer.
		cm("hoststdio.go", "(*stdioOut).writeInline"): inline("a stdio writer that cannot block, io.Discard, an "+
			"in-memory buffer, a regular file, or a SerialWriters pair of two such (wasi.WriterCannotBlock, preview 1's "+
			"rule, ADR 0158), is written on the agent's goroutine: memory or a disk", map[string]int{"o.w.Write": 1}),
		cm("hoststdio.go", "(*SerialWriter).Write"): inline("the one lock a Component's stdout and stderr share (ADR "+
			"0137): an agent writes through it inline only for a pair whose two writers cannot block, and every other "+
			"pair is written on preview 1's write goroutine (ADR 0159)", map[string]int{"s.w.Write": 1}),
		cm("hostfs.go", "(*fsDescriptor).openAt"): {
			class: waitInline, sites: map[string]int{"d.dir.OpenRoot": 1},
			why: "open-at's OpenRoot of a file fstat says is a directory, opened from the descriptor's own root",
			gap: "a directory swapped for a FIFO between the probe's open and this OpenRoot, preview 1's " +
				"attachDirRoot window (ADR 0158)",
		},
		cm("hostfs.go", "(*fsDescriptor).openFile"): {
			class: waitInline, sites: map[string]int{"d.dir.OpenFile": 1},
			why: "an open of a target Stat says is a regular file, a directory or missing (wasi.TargetCannotBlock, " +
				"preview 1's rule, ADR 0158): anything else is opened off the agent (openFileOffAgent)",
			gap: "a target swapped for a FIFO between the Stat and the open is opened inline, ADR 0158's window for " +
				"preview 1's path_open",
		},
		cm("hostfs.go", "(*Host).fsReadDirectory"): inline("an open of the descriptor's own directory, \".\"",
			map[string]int{"d.dir.Open": 1}),
		cm("hostfs_rest.go", "(*fsDescriptor).sync"): inline("an open of the descriptor's own directory, \".\"",
			map[string]int{"d.dir.Open": 1}),
		cm("hostfs_mutate.go", "dirEmpty"): inline("an open of a path Lstat has just said is a directory "+
			"(renameIn), the window ADR 0158 names for preview 1's open", map[string]int{"r.Open": 1}),
		cm("hostfs.go", "(*Host).getDirectories"): inline("an OpenRoot of a preopen's host path, which the embedder "+
			"names as a directory", map[string]int{"os.OpenRoot": 1}),
		cm("hostfs_mutate.go", "(*Host).fsTwoDescriptors"): inline("an OpenRoot of a grant's host path, which the "+
			"embedder names as a directory", map[string]int{"os.OpenRoot": 1}),
		cm("hostsys.go", "(*Host).randomBytes"): inline("crypto/rand, as preview 1's random_get",
			map[string]int{"crand.Read": 1}),
		cm("hostsys.go", "(*Host).randomU64"): inline("crypto/rand, as preview 1's random_get",
			map[string]int{"crand.Read": 1}),
		cm("hostsys.go", "newInsecureSeed"): inline("crypto/rand at the host's construction, not in a call",
			map[string]int{"crand.Read": 1}),
		cm("hostudp.go", "(*udpSocket).send"): inline("a UDP datagram's write, which waits on no peer: at most for "+
			"the kernel's send buffer to drain", map[string]int{"conn.Write": 1}),

		// Host goroutines: no thread parks in these.
		cm("hostfs.go", "(*fsFile).appendAt"): host("an append-mode file write, called by (*fsSend).write",
			map[string]int{"ff.f.WriteAt": 1}),
		cm("hostfs.go", "(*fsSend).write"): host("a file write-via-stream's write, on the goroutine (*fsSend).run "+
			"runs on (ADR 0133)", map[string]int{"s.file.f.WriteAt": 1}),
		cm("hosthttpsend.go", "(*httpRespBody).Read"): host("a response body's read, by its stream producer's "+
			"goroutine", map[string]int{"b.r.Read": 2}),
		cm("hosthttpsend.go", "httpDial"): host("the transport's dial, on net/http's goroutine for the round trip "+
			"(ADR 0135)", map[string]int{"d.DialContext": 2}),
		cm("hostproducer.go", "(*streamProducer).read"): host("a stream producer's read, on its own goroutine (ADR "+
			"0122), which Close abandons", map[string]int{"p.src.Read": 1}),
		cm("hostserve.go", "(*HTTPServer).copyBody"): host("a served response's body copy, on net/http's handler "+
			"goroutine", map[string]int{"w.Write": 1}),
		cm("hostserve.go", "(*httpIncoming).Read"): host("an incoming request body's read, by its stream "+
			"producer's goroutine", map[string]int{"b.body.Read": 1}),
		cm("hostsock.go", "(*sockAccept).accept"): host("a listener's accept, called by its stream producer's "+
			"goroutine", map[string]int{"a.ln.l.Accept": 1}),
		cm("hostsock.go", "(*sockSend).run"): host("a socket send's writes, on its own goroutine (ADR 0123)",
			map[string]int{"s.conn.c.Write": 2}),
	}
}

// --- the package model ---

// hostPackage is one package's non-test declarations, parsed, with what the analysis needs to type a receiver.
type hostPackage struct {
	dir     string // relative to the module root, slash-separated
	fset    *token.FileSet
	decls   map[string]*ast.FuncDecl // by declKey
	order   []string                 // declKeys in file order
	fileOf  map[*ast.FuncDecl]*ast.File
	pathOf  map[*ast.FuncDecl]string
	methods map[string][]string          // a method name, to the declKeys of every method of the name
	fields  map[string]map[string]string // a package struct type, to its fields' types
	types   map[string]bool              // every package type name
	imports map[*ast.File]map[string]string
}

// parseHostPackage parses `internal/<name>`'s non-test files, and fails if it finds fewer than floor declarations: a
// walk that read nothing would assert every property below of nothing.
func parseHostPackage(t *testing.T, name string, floor int) *hostPackage {
	t.Helper()
	return parseHostPackageAt(t, filepath.Join(repoRoot, "internal", name), "internal/"+name, floor)
}

// parseHostPackageAt is parseHostPackage over any directory, named rel in what it reports.
func parseHostPackageAt(t *testing.T, dir, rel string, floor int) *hostPackage {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("reading %s: %v", dir, err)
	}
	p := &hostPackage{
		dir: rel, fset: token.NewFileSet(), decls: map[string]*ast.FuncDecl{},
		fileOf: map[*ast.FuncDecl]*ast.File{}, pathOf: map[*ast.FuncDecl]string{}, methods: map[string][]string{},
		fields: map[string]map[string]string{}, types: map[string]bool{}, imports: map[*ast.File]map[string]string{},
	}
	for _, e := range ents {
		fname := e.Name()
		if e.IsDir() || !strings.HasSuffix(fname, ".go") || strings.HasSuffix(fname, "_test.go") {
			continue
		}
		f, perr := parser.ParseFile(p.fset, filepath.Join(dir, fname), nil, parser.SkipObjectResolution)
		if perr != nil {
			t.Fatalf("parsing %s: %v", fname, perr)
		}
		imps := map[string]string{}
		for _, is := range f.Imports {
			path, _ := strconv.Unquote(is.Path.Value)
			local := path[strings.LastIndex(path, "/")+1:]
			if is.Name != nil {
				local = is.Name.Name
			}
			imps[local] = path
		}
		p.imports[f] = imps
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				k := declKey(d)
				p.decls[k] = d
				p.order = append(p.order, k)
				p.fileOf[d] = f
				p.pathOf[d] = p.dir + "/" + fname
				if d.Recv != nil {
					p.methods[d.Name.Name] = append(p.methods[d.Name.Name], k)
				}
			case *ast.GenDecl:
				for _, s := range d.Specs {
					if ts, ok := s.(*ast.TypeSpec); ok {
						p.types[ts.Name.Name] = true
						if st, isStruct := ts.Type.(*ast.StructType); isStruct {
							p.fields[ts.Name.Name] = structFields(st)
						}
					}
				}
			}
		}
	}
	if len(p.decls) < floor {
		t.Fatalf("parsed %d declarations from %s, want at least %d: the walk is not reading the package, so every "+
			"assertion below would be a property of nothing", len(p.decls), p.dir, floor)
	}
	return p
}

// structFields maps a struct's fields to their types, rendered.
func structFields(st *ast.StructType) map[string]string {
	out := map[string]string{}
	if st.Fields == nil {
		return out
	}
	for _, fld := range st.Fields.List {
		for _, n := range fld.Names {
			out[n.Name] = types.ExprString(fld.Type)
		}
	}
	return out
}

// scopeOf types the names a declaration binds, as far as the syntax says: its receiver, its parameters and its
// literals' parameters, `var` declarations, and assignments from a composite literal, a `&` of one, a receive, or a
// call whose declared results are known.
func (p *hostPackage) scopeOf(d *ast.FuncDecl) map[string]string {
	sc := map[string]string{}
	bindFields := func(fl *ast.FieldList) {
		if fl == nil {
			return
		}
		for _, f := range fl.List {
			for _, n := range f.Names {
				sc[n.Name] = types.ExprString(f.Type)
			}
		}
	}
	bindFields(d.Recv)
	bindFields(d.Type.Params)
	bindFields(d.Type.Results)
	if d.Body == nil {
		return sc
	}
	ast.Inspect(d.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			bindFields(n.Type.Params)
		case *ast.TypeSpec:
			p.types[n.Name.Name] = true // a local type: its fields type a receiver too
			if st, ok := n.Type.(*ast.StructType); ok {
				p.fields[n.Name.Name] = structFields(st)
			}
		case *ast.ValueSpec:
			for i, nm := range n.Names {
				switch {
				case n.Type != nil:
					sc[nm.Name] = types.ExprString(n.Type)
				case i < len(n.Values):
					sc[nm.Name] = p.typeOf(n.Values[i], sc)
				}
			}
		case *ast.AssignStmt:
			if n.Tok != token.DEFINE {
				return true
			}
			var rts []string
			if len(n.Rhs) == 1 && len(n.Lhs) > 1 {
				rts = p.resultsOf(n.Rhs[0], sc)
			}
			for i, l := range n.Lhs {
				id, ok := l.(*ast.Ident)
				if !ok || id.Name == "_" {
					continue
				}
				switch {
				case len(n.Rhs) == len(n.Lhs):
					sc[id.Name] = p.typeOf(n.Rhs[i], sc)
				case i < len(rts):
					sc[id.Name] = rts[i]
				default:
					sc[id.Name] = ""
				}
			}
		}
		return true
	})
	return sc
}

// typeOf renders an expression's type where the syntax says it, and "" where it does not.
func (p *hostPackage) typeOf(e ast.Expr, sc map[string]string) string {
	switch e := e.(type) {
	case *ast.Ident:
		return sc[e.Name]
	case *ast.ParenExpr:
		return p.typeOf(e.X, sc)
	case *ast.SelectorExpr:
		base := strings.TrimPrefix(p.typeOf(e.X, sc), "*")
		return p.fields[base][e.Sel.Name]
	case *ast.CompositeLit:
		return types.ExprString(e.Type)
	case *ast.UnaryExpr:
		switch e.Op {
		case token.AND:
			if t := p.typeOf(e.X, sc); t != "" {
				return "*" + t
			}
		case token.ARROW:
			return strings.TrimPrefix(p.typeOf(e.X, sc), "chan ")
		default: // an arithmetic or logical operator: its operand's type is not a receiver's this walk narrows on
			return ""
		}
	case *ast.CallExpr:
		if id, ok := e.Fun.(*ast.Ident); ok && id.Name == "make" && len(e.Args) > 0 {
			return types.ExprString(e.Args[0])
		}
		if rts := p.resultsOf(e, sc); len(rts) == 1 {
			return rts[0]
		}
	}
	return ""
}

// resultsOf renders a call's declared result types, for a package function, a typed method, or a function value whose
// type the scope holds.
func (p *hostPackage) resultsOf(e ast.Expr, sc map[string]string) []string {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return nil
	}
	var ft *ast.FuncType
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		if t, local := sc[fn.Name]; local {
			if x, err := parser.ParseExpr(t); err == nil {
				ft, _ = x.(*ast.FuncType)
			}
		} else if d := p.decls[fn.Name]; d != nil {
			ft = d.Type
		}
	case *ast.SelectorExpr:
		base := strings.TrimPrefix(p.typeOf(fn.X, sc), "*")
		for _, k := range []string{"(*" + base + ")." + fn.Sel.Name, "(" + base + ")." + fn.Sel.Name} {
			if d := p.decls[k]; d != nil {
				ft = d.Type
			}
		}
	}
	if ft == nil || ft.Results == nil {
		return nil
	}
	var out []string
	for _, f := range ft.Results.List {
		for range max(len(f.Names), 1) {
			out = append(out, types.ExprString(f.Type))
		}
	}
	return out
}

// waitSite answers whether a call is a site that can wait outside the engine, rendered, and if it is not, the package
// declarations it can run: the callee, a typed method, or, for an untyped receiver, every method of the name.
func (p *hostPackage) waitSite(call *ast.CallExpr, sc, imps map[string]string) (site string, callees []string) {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		if _, local := sc[fn.Name]; local {
			return "", nil // a function value: the literal it was given is walked where it is written
		}
		if _, ok := p.decls[fn.Name]; ok {
			return "", []string{fn.Name}
		}
	case *ast.SelectorExpr:
		m := fn.Sel.Name
		if id, ok := fn.X.(*ast.Ident); ok {
			if _, shadowed := sc[id.Name]; !shadowed {
				if path, isPkg := imps[id.Name]; isPkg {
					if (path == "os" && hostWaitOpenMethods[m]) || (path == "crypto/rand" && m == "Read") {
						return id.Name + "." + m, nil
					}
					return "", nil
				}
			}
		}
		recv := p.typeOf(fn.X, sc)
		base := strings.TrimPrefix(recv, "*")
		if _, isStruct := p.fields[base]; isStruct && recv != "" {
			var out []string
			for _, k := range []string{"(*" + base + ")." + m, "(" + base + ")." + m} {
				if _, ok := p.decls[k]; ok {
					out = append(out, k)
				}
			}
			return "", out
		}
		if hostWaitEngineTypes[recv] {
			return "", nil
		}
		if hostWaitIOMethods[m] || hostWaitNetMethods[m] ||
			(hostWaitOpenMethods[m] && (recv == "*os.Root" || recv == "")) {
			site = types.ExprString(fn.X) + "." + m
		}
		if recv == "" {
			return site, p.methods[m] // untyped: every method of the name, the conservative direction
		}
		return site, nil
	}
	return "", nil
}

// --- the preview-1 analysis ---

// reach is what a walk from one host function finds.
type reach struct {
	sites     map[string]map[token.Pos]bool
	ctxSelect []string // declarations with a select on a context's Done
	goStmt    []string // declarations that start a goroutine
}

// walkFrom follows package calls from the declaration named root and records the wait sites, the context selects and
// the `go` statements it reaches.
func (p *hostPackage) walkFrom(root string) reach {
	r := reach{sites: map[string]map[token.Pos]bool{}}
	seen := map[string]bool{}
	var visit func(k string)
	visit = func(k string) {
		if seen[k] {
			return
		}
		seen[k] = true
		d := p.decls[k]
		if d == nil || d.Body == nil {
			return
		}
		sc := p.scopeOf(d)
		imps := p.imports[p.fileOf[d]]
		ast.Inspect(d, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.GoStmt:
				r.goStmt = append(r.goStmt, k)
			case *ast.SelectStmt:
				if len(selectCases(n, "Done()")) != 0 {
					r.ctxSelect = append(r.ctxSelect, k)
				}
			case *ast.CallExpr:
				site, next := p.waitSite(n, sc, imps)
				if site != "" {
					s := k + ": " + site
					if r.sites[s] == nil {
						r.sites[s] = map[token.Pos]bool{}
					}
					r.sites[s][n.Pos()] = true
				}
				for _, c := range next {
					visit(c)
				}
			}
			return true
		})
	}
	visit(root)
	return r
}

// selectCases renders a select's receive cases, and with a suffix, only those whose channel ends in it.
func selectCases(s *ast.SelectStmt, suffix string) []string {
	var out []string
	for _, c := range s.Body.List {
		cc, ok := c.(*ast.CommClause)
		if !ok {
			continue
		}
		var x ast.Expr
		switch comm := cc.Comm.(type) {
		case nil:
			if suffix == "" {
				out = append(out, "default")
			}
			continue
		case *ast.SendStmt:
			if suffix == "" {
				out = append(out, types.ExprString(comm.Chan)+" <-")
			}
			continue
		case *ast.ExprStmt:
			x = comm.X
		case *ast.AssignStmt:
			x = comm.Rhs[0]
		}
		u, ok := x.(*ast.UnaryExpr)
		if !ok || u.Op != token.ARROW {
			continue
		}
		if src := types.ExprString(u.X); suffix == "" || strings.HasSuffix(src, suffix) {
			out = append(out, "<-"+src)
		}
	}
	return out
}

// preview1Handlers derives the preview-1 domain from `(*host).imports0`'s map literal: each supplied name, and the
// declaration its handler runs. The spawn door is added as `burroughs.spawn`.
func preview1Handlers(t *testing.T, p *hostPackage, floor int) map[string]string {
	t.Helper()
	d := p.decls["(*host).imports0"]
	if d == nil {
		t.Fatalf("internal/wasi declares no (*host).imports0, so the preview-1 domain cannot be derived")
	}
	out := map[string]string{}
	ast.Inspect(d, func(n ast.Node) bool {
		kv, ok := n.(*ast.KeyValueExpr)
		if !ok {
			return true
		}
		key, ok := kv.Key.(*ast.BasicLit)
		if !ok || key.Kind != token.STRING {
			return true
		}
		name, _ := strconv.Unquote(key.Value)
		lit, ok := kv.Value.(*ast.CompositeLit)
		if !ok || len(lit.Elts) != 2 {
			t.Errorf("imports0's %q is not an {ft, handler} entry, so its handler cannot be read", name)
			return false
		}
		h := lit.Elts[1]
		if call, isCall := h.(*ast.CallExpr); isCall {
			h = call.Fun
		}
		sel, ok := h.(*ast.SelectorExpr)
		if !ok {
			t.Errorf("imports0's %q handler is %s, not a method of the host", name, types.ExprString(lit.Elts[1]))
			return false
		}
		out[name] = "(*host)." + sel.Sel.Name
		return false
	})
	if _, ok := p.decls["(*spawnDoor).extern"]; !ok {
		t.Errorf("internal/wasi declares no (*spawnDoor).extern, so the spawn door's row names nothing")
	}
	out["burroughs.spawn"] = "(*spawnDoor).extern"
	if len(out) < floor {
		t.Fatalf("derived %d preview-1 handlers from imports0, want at least %d: the literal is not being read",
			len(out), floor)
	}
	return out
}

// preview1Supplied floors the derived domain below what the table held when written (47, with the door): a parse that
// stopped reading the literal finds none, and a census over none passes.
const preview1Supplied = 40

// checkPreview1Waits answers every way the census and the code disagree, so a neuter can be run against it.
func checkPreview1Waits(p *hostPackage, handlers map[string]string, census map[string]hostWaitRow) []string {
	var errs []string
	fail := func(format string, a ...any) { errs = append(errs, fmt.Sprintf(format, a...)) }
	for _, name := range slices.Sorted(maps.Keys(handlers)) {
		row, ok := census[name]
		r := p.walkFrom(handlers[name])
		got := map[string]int{}
		for s, at := range r.sites {
			got[s] = len(at)
		}
		if os.Getenv("HOSTWAIT_DUMP") != "" {
			fmt.Printf("P1\t%s\t%s\tctx=%v go=%v sites=%v\n", name, handlers[name], r.ctxSelect, r.goStmt, got)
		}
		if !ok {
			fail("the preview-1 import table supplies %q, and the census has no row for it. Its declaration, %s, "+
				"reaches the wait sites %v. A row says how engine shutdown reaches each (contract §5 H-3, ADR 0158)",
				name, handlers[name], got)
			continue
		}
		for _, s := range slices.Sorted(maps.Keys(got)) {
			if row.sites[s] != got[s] {
				fail("%s reaches a wait site its row does not list: %s (%d call(s), the row says %d). Say in the row "+
					"how engine shutdown reaches it, or that it cannot block, and why", name, s, got[s], row.sites[s])
			}
		}
		for _, s := range slices.Sorted(maps.Keys(row.sites)) {
			if _, reached := got[s]; !reached {
				fail("%s's row lists %s, which its declaration no longer reaches: the row describes code that is "+
					"not there", name, s)
			}
		}
		switch row.class {
		case waitCtx:
			if len(r.ctxSelect) == 0 {
				fail("%s is classed ctx, and nothing its declaration reaches selects on a context's Done", name)
			}
			if row.witness == "" {
				fail("%s is classed ctx and names no witness: a row that can park needs a run that parks it", name)
			}
		case waitInline:
			if len(r.ctxSelect) != 0 {
				fail("%s is classed inline, and its declaration reaches a select on a context's Done (%v): an inline "+
					"call waits on nothing", name, r.ctxSelect)
			}
			if len(r.goStmt) != 0 {
				fail("%s is classed inline, and its declaration starts a goroutine (%v)", name, r.goStmt)
			}
		case waitPoll:
		default:
			fail("%s's row has class %q, which a preview-1 row cannot have: ctx, inline or poll", name, row.class)
		}
		if row.why == "" {
			fail("%s's row says nothing about why", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(census)) {
		if _, ok := handlers[name]; !ok {
			fail("the census has a row for %q, which the preview-1 import table no longer supplies", name)
		}
	}
	return errs
}

// --- the component analysis ---

// componentFound is what the component walk finds in one declaration.
type componentFound struct {
	sites    map[string]int
	selects  [][]string      // each excursion select's receive cases
	wasi     map[string]bool // the declarations of package `wasi` an excursion calls, keyed as the preview-1 walk keys them
	inBlock  bool            // a site is inside a blocking excursion
	outBlock bool            // a site is outside one
}

// hostWaitWasiPath is the import path a component excursion's `via` is a declaration of.
const hostWaitWasiPath = "github.com/scttfrdmn/burroughs/internal/wasi"

// wasiCallee renders a call of package `wasi`'s as the preview-1 walk keys its declaration: `F` for a function, and
// `(*T).M` or `(T).M` for a method of a receiver the syntax types as one of the package's. Anything else is "".
func (p *hostPackage) wasiCallee(call *ast.CallExpr, sc, imps map[string]string) string {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	if id, isID := sel.X.(*ast.Ident); isID {
		if _, shadowed := sc[id.Name]; !shadowed && imps[id.Name] == hostWaitWasiPath {
			return sel.Sel.Name
		}
	}
	recv := p.typeOf(sel.X, sc)
	ptr := strings.HasPrefix(recv, "*")
	pkg, typ, qualified := strings.Cut(strings.TrimPrefix(recv, "*"), ".")
	if !qualified || imps[pkg] != hostWaitWasiPath {
		return ""
	}
	if ptr {
		return "(*" + typ + ")." + sel.Sel.Name
	}
	return "(" + typ + ")." + sel.Sel.Name
}

// componentWaits finds every component site: every wait inside a `Blocking` call's arguments, and every call that can
// wait outside the engine elsewhere, other than inside a `go` statement.
func componentWaits(p *hostPackage) map[hostWaitKey]*componentFound {
	out := map[hostWaitKey]*componentFound{}
	for _, k := range p.order {
		d := p.decls[k]
		if d.Body == nil {
			continue
		}
		sc := p.scopeOf(d)
		imps := p.imports[p.fileOf[d]]
		key := hostWaitKey{p.pathOf[d], k}
		calls := map[string]bool{} // the excursions' calls of package wasi, kept only for a declaration with a site
		add := func(site string, in bool) {
			f := out[key]
			if f == nil {
				f = &componentFound{sites: map[string]int{}, wasi: calls}
				out[key] = f
			}
			f.sites[site]++
			if in {
				f.inBlock = true
			} else {
				f.outBlock = true
			}
		}
		var walk func(n ast.Node, in bool)
		walk = func(root ast.Node, in bool) {
			comm := map[ast.Node]bool{}
			ast.Inspect(root, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.GoStmt:
					return false // the goroutine census's row
				case *ast.CallExpr:
					if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Blocking" && !in {
						for _, a := range n.Args {
							walk(a, true)
						}
						return false
					}
					if site, _ := p.waitSite(n, sc, imps); site != "" {
						add(site, in)
					}
					if callee := p.wasiCallee(n, sc, imps); in && callee != "" {
						calls[callee] = true
					}
				case *ast.SelectStmt:
					if !in {
						return true
					}
					for _, c := range n.Body.List {
						if cc, ok := c.(*ast.CommClause); ok && cc.Comm != nil {
							ast.Inspect(cc.Comm, func(m ast.Node) bool { comm[m] = true; return true })
						}
					}
					cases := selectCases(n, "")
					add("select ["+strings.Join(cases, " | ")+"]", true)
					f := out[key]
					f.selects = append(f.selects, cases)
				case *ast.SendStmt:
					if in && !comm[n] {
						add("send "+types.ExprString(n.Chan), true)
					}
				case *ast.UnaryExpr:
					if in && n.Op == token.ARROW && !comm[n] {
						add("recv "+types.ExprString(n.X), true)
					}
				}
				return true
			})
		}
		walk(d.Body, false)
	}
	return out
}

// checkComponentWaits answers every way the component census and the code disagree, and logs the gaps its rows carry.
// w is package `wasi`, the package a row's `via` names a declaration of.
func checkComponentWaits(t *testing.T, p, w *hostPackage, census map[hostWaitKey]hostWaitRow) []string {
	t.Helper()
	var errs []string
	fail := func(format string, a ...any) { errs = append(errs, fmt.Sprintf(format, a...)) }
	found := componentWaits(p)
	byKey := func(a, b hostWaitKey) int { return strings.Compare(a.path+" "+a.decl, b.path+" "+b.decl) }
	for _, k := range slices.SortedFunc(maps.Keys(found), byKey) {
		f := found[k]
		if os.Getenv("HOSTWAIT_DUMP") != "" {
			fmt.Printf("CM\t%s\t%s\tin=%v out=%v\t%v\n", k.path, k.decl, f.inBlock, f.outBlock, f.sites)
		}
		row, ok := census[k]
		if !ok {
			fail("%s's %s has wait sites the census has no row for: %v. A row says how engine shutdown reaches each "+
				"(contract §5 H-3, ADR 0158)", k.path, k.decl, f.sites)
			continue
		}
		if !maps.Equal(row.sites, f.sites) {
			fail("%s's %s has the sites %v, and its row says %v", k.path, k.decl, f.sites, row.sites)
		}
		switch row.class {
		case waitCtx:
			ends := append([]string{"abort", "ctxDone"}, row.ends...)
			for _, cases := range f.selects {
				reached := slices.ContainsFunc(cases, func(c string) bool {
					src := strings.TrimPrefix(c, "<-")
					return strings.HasSuffix(src, ".Done()") || slices.Contains(ends, src)
				})
				if !reached {
					fail("%s's %s is classed ctx, and its select [%s] has no case on a context's Done, on abort, or "+
						"on a channel its row says shutdown closes", k.path, k.decl, strings.Join(cases, " | "))
				}
			}
			switch {
			case row.via == "" && len(f.selects) == 0:
				fail("%s's %s is classed ctx, and its excursion has no select of its own and its row names no via: "+
					"nothing says which wait shutdown reaches", k.path, k.decl)
			case row.via == "":
			case !f.wasi[row.via]:
				fail("%s's %s waits through internal/wasi's %s, its row says, and its excursion does not call it "+
					"(it calls %v)", k.path, k.decl, row.via, slices.Sorted(maps.Keys(f.wasi)))
			case w.decls[row.via] == nil:
				fail("%s's %s waits through internal/wasi's %s, its row says, and internal/wasi declares no %s",
					k.path, k.decl, row.via, row.via)
			case len(w.walkFrom(row.via).ctxSelect) == 0:
				fail("%s's %s waits through internal/wasi's %s, and nothing that reaches selects on a context's Done",
					k.path, k.decl, row.via)
			}
			if f.outBlock {
				fail("%s's %s is classed ctx, and it has a site outside a blocking excursion, which no select of "+
					"the excursion's reaches", k.path, k.decl)
			}
		case waitInline, waitHost, waitPoll:
		case waitNone:
			if row.gap == "" {
				fail("%s's %s is classed none and says no gap: a wait shutdown does not reach is recorded by "+
					"naming the case", k.path, k.decl)
			}
		default:
			fail("%s's %s row has class %q, which is none of ctx, inline, poll, host, none", k.path, k.decl, row.class)
		}
		if row.via != "" && row.class != waitCtx {
			fail("%s's %s row is classed %s and names a via, which only a ctx row waits through", k.path, k.decl,
				row.class)
		}
		if row.why == "" {
			fail("%s's %s row says nothing about why", k.path, k.decl)
		}
	}
	for _, k := range slices.SortedFunc(maps.Keys(census), byKey) {
		if _, ok := found[k]; !ok {
			fail("the census has a component row for %s's %s, which has no wait site", k.path, k.decl)
		}
	}
	var gaps []string
	for _, k := range slices.SortedFunc(maps.Keys(census), byKey) {
		if g := census[k].gap; g != "" {
			gaps = append(gaps, k.path+" "+k.decl+": "+g)
		}
	}
	for _, g := range gaps {
		t.Logf("H-3 GAP, recorded and not repaired: %s", g)
	}
	t.Logf("%d component row(s), %d with a recorded gap", len(census), len(gaps))
	return errs
}

// hostWaitSynthetic is a preview-1 package of one host function, with the line `{{read}}` stands for.
const hostWaitSynthetic = `package wasi

import "os"

type host struct{ f *os.File }

type spawnDoor struct{}

func (*spawnDoor) extern() {}

func (h *host) imports0() map[string]any {
	return map[string]any{"fd_filestat_get": {nil, h.fdFilestatGet}}
}

func (h *host) fdFilestatGet() {
	{{read}}
}
`

// TestTheHostWaitCensusFailsOnAnUnlistedSite is the census's neuters, run executably: each mutates one input, the
// code or the census, and asserts the failure it must produce. Each also runs unmutated first, so a failure is the
// mutation's and not the input's.
func TestTheHostWaitCensusFailsOnAnUnlistedSite(t *testing.T) {
	expect := func(t *testing.T, errs []string, want string) {
		t.Helper()
		for _, e := range errs {
			if strings.Contains(e, want) {
				return
			}
		}
		t.Errorf("the mutation produced %d failure(s), none containing %q:\n%s", len(errs), want,
			strings.Join(errs, "\n"))
	}

	t.Run("a wait site added to an inline function", func(t *testing.T) {
		census := map[string]hostWaitRow{
			"fd_filestat_get": {class: waitInline, why: "metadata"},
			"burroughs.spawn": {class: waitInline, why: "the door"},
		}
		parse := func(read string) *hostPackage {
			dir := t.TempDir()
			src := strings.Replace(hostWaitSynthetic, "{{read}}", read, 1)
			if err := os.WriteFile(filepath.Join(dir, "p.go"), []byte(src), 0o600); err != nil {
				t.Fatal(err)
			}
			return parseHostPackageAt(t, dir, "synthetic", 1)
		}
		clean := parse("_ = h")
		if errs := checkPreview1Waits(clean, preview1Handlers(t, clean, 1), census); len(errs) != 0 {
			t.Fatalf("the synthetic package with no wait site fails, so the mutation below asks nothing:\n%s",
				strings.Join(errs, "\n"))
		}
		p := parse("_, _ = h.f.Read(nil)")
		expect(t, checkPreview1Waits(p, preview1Handlers(t, p, 1), census),
			"fd_filestat_get reaches a wait site its row does not list: (*host).fdFilestatGet: h.f.Read")
	})

	p := parseHostPackage(t, "wasi", 100)
	handlers := preview1Handlers(t, p, preview1Supplied)
	if errs := checkPreview1Waits(p, handlers, preview1WaitCensus()); len(errs) != 0 {
		t.Fatalf("the unmutated preview-1 census fails, so no mutation below is attributable:\n%s",
			strings.Join(errs, "\n"))
	}
	for _, m := range []struct {
		name   string
		mutate func(handlers map[string]string, census map[string]hostWaitRow)
		want   string
	}{
		{"a host function with no row", func(h map[string]string, _ map[string]hostWaitRow) {
			h["zz_census"] = "(*host).schedYield"
		}, `the preview-1 import table supplies "zz_census", and the census has no row for it`},
		{"a row whose function is gone", func(_ map[string]string, c map[string]hostWaitRow) {
			c["zz_gone"] = hostWaitRow{class: waitInline, why: "gone"}
		}, `the census has a row for "zz_gone", which the preview-1 import table no longer supplies`},
		{"a reached site dropped from its row", func(_ map[string]string, c map[string]hostWaitRow) {
			row := c["fd_write"]
			row.sites = nil
			c["fd_write"] = row
		}, "fd_write reaches a wait site its row does not list: sink: w.Write"},
		{"a ctx call classed inline", func(_ map[string]string, c map[string]hostWaitRow) {
			row := c["poll_oneoff"]
			row.class = waitInline
			c["poll_oneoff"] = row
		}, "poll_oneoff is classed inline, and its declaration reaches a select on a context's Done"},
		{"an inline call classed ctx", func(_ map[string]string, c map[string]hostWaitRow) {
			row := c["fd_pread"]
			row.class, row.witness = waitCtx, "none"
			c["fd_pread"] = row
		}, "fd_pread is classed ctx, and nothing its declaration reaches selects on a context's Done"},
	} {
		t.Run(m.name, func(t *testing.T) {
			h, c := maps.Clone(handlers), preview1WaitCensus()
			m.mutate(h, c)
			expect(t, checkPreview1Waits(p, h, c), m.want)
		})
	}

	cp := parseHostPackage(t, "component", 500)
	if errs := checkComponentWaits(t, cp, p, componentWaitCensus()); len(errs) != 0 {
		t.Fatalf("the unmutated component census fails, so no mutation below is attributable:\n%s",
			strings.Join(errs, "\n"))
	}
	openAt := hostWaitKey{"internal/component/hostfs.go", "(*fsDescriptor).openAt"}
	giveBack := hostWaitKey{"internal/component/cmsched.go", "(*cmScheduler).giveBack"}
	blockingRead := hostWaitKey{"internal/component/host.go", "(*Host).blockingRead"}
	writeOffAgent := hostWaitKey{"internal/component/hoststdio.go", "(*stdioOut).writeOffAgent"}
	for _, m := range []struct {
		name   string
		mutate func(map[hostWaitKey]hostWaitRow)
		want   string
	}{
		{
			"a component declaration with no row", func(c map[hostWaitKey]hostWaitRow) { delete(c, openAt) },
			"internal/component/hostfs.go's (*fsDescriptor).openAt has wait sites the census has no row for",
		},
		{"an excursion select no shutdown channel reaches", func(c map[hostWaitKey]hostWaitRow) {
			row := c[giveBack]
			row.ends = nil
			c[giveBack] = row
		}, "its select [<-self.resume | <-self.kill] has no case on a context's Done, on abort, or on a channel"},
		{"a none row with no gap", func(c map[hostWaitKey]hostWaitRow) {
			row := c[blockingRead]
			row.class, row.via, row.gap = waitNone, "", ""
			c[blockingRead] = row
		}, "(*Host).blockingRead is classed none and says no gap"},
		{"a ctx row whose excursion has no select and no via", func(c map[hostWaitKey]hostWaitRow) {
			row := c[blockingRead]
			row.via = ""
			c[blockingRead] = row
		}, "(*Host).blockingRead is classed ctx, and its excursion has no select of its own and its row names no via"},
		{"a via the excursion does not call", func(c map[hostWaitKey]hostWaitRow) {
			row := c[writeOffAgent]
			row.via = "(*ReadStream).Read"
			c[writeOffAgent] = row
		}, "(*stdioOut).writeOffAgent waits through internal/wasi's (*ReadStream).Read, its row says, and its " +
			"excursion does not call it"},
	} {
		t.Run(m.name, func(t *testing.T) {
			c := componentWaitCensus()
			m.mutate(c)
			expect(t, checkComponentWaits(t, cp, p, c), m.want)
		})
	}

	// A via whose preview-1 walk reaches no select on a context's Done: package wasi replaced by a synthetic one whose
	// three vias are declared, and whose `(*ReadStream).Read` waits on its context or not.
	t.Run("a via that reaches no context select", func(t *testing.T) {
		parse := func(read string) *hostPackage {
			dir := t.TempDir()
			src := strings.Replace(hostWaitSyntheticVias, "{{read}}", read, 1)
			if err := os.WriteFile(filepath.Join(dir, "p.go"), []byte(src), 0o600); err != nil {
				t.Fatal(err)
			}
			return parseHostPackageAt(t, dir, "synthetic", 3)
		}
		if errs := checkComponentWaits(t, cp, parse("select {\n\tcase <-ctx.Done():\n\t}"),
			componentWaitCensus()); len(errs) != 0 {
			t.Fatalf("the synthetic package whose vias each wait on a context fails, so the mutation below asks "+
				"nothing:\n%s", strings.Join(errs, "\n"))
		}
		expect(t, checkComponentWaits(t, cp, parse("select {}"), componentWaitCensus()),
			"(*Host).blockingRead waits through internal/wasi's (*ReadStream).Read, and nothing that reaches selects "+
				"on a context's Done")
	})
}

// hostWaitSyntheticVias is a package wasi that declares the component census's three vias, with the body of
// `(*ReadStream).Read` that `{{read}}` stands for.
const hostWaitSyntheticVias = `package wasi

import "context"

type ReadStream struct{}

type WriteStream struct{}

func (s *ReadStream) Read(ctx context.Context) {
	{{read}}
}

func (s *WriteStream) Write(ctx context.Context) {
	select {
	case <-ctx.Done():
	}
}

func OpenOffAgent(ctx context.Context) {
	select {
	case <-ctx.Done():
	}
}
`
