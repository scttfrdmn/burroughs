// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package testenv_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestEveryEngineGoroutineIsAtASiteADecisionAuthorises is the module-wide census of concurrency the
// *engine* constructs. Every `go` statement in a non-test file must be at a site a decision doc names,
// and the entry names it.
//
// # It was renamed, and the rename is the lesson rather than housekeeping
//
// It was `TestNothingInEngineCodeCreatesASecondObserver`, placed to protect a claim
// `internal/interp`'s `allocate` makes in prose: *"an unshared memory has no second observer by
// construction, so §0's performance partisanship says leave its allocate-and-blit alone rather than
// reserve address space no guest can race for."* That name asserted a **property** — that nothing
// creates a second observer — and T-1's spawn ([ADR 0068][0068]) makes it flatly false. A property
// name is falsified by whichever proposal discharges it, so *name a control after the rule, not the
// property*: the rule is that a goroutine in engine code is at an authorised site, and no proposal can
// discharge that, because a proposal is the thing that has to obtain the authorisation.
//
// **This tree has now paid for that twice, one proposal apart.** `internal/interp`'s package-scoped
// sibling `TestNoEngineGoroutineLandsWithoutAPrincipalsRuling` was renamed twice for the same defect
// before it was given a rule name — and *it* survived this slice under its own name, which is the
// comparison worth keeping: the two controls watched the same event, and only the one named after a
// rule needed no rename when the event's authorisation arrived.
//
// # What the original claim was, and what became of it
//
// The `allocate` sentence is why an unshared memory does not reserve its maximum, which is why its
// backing array can move under `grow` — and a moving array was a memory-safety question, not a
// performance one, since a concurrent reader could observe the new length paired with the stale
// pointer (#556). **That half is closed by mechanism rather than by census.** [ADR 0058][0058] made
// `memory.img` an `atomic.Pointer[memImage]`, so moving the array is memory-safe for every memory,
// marked or not; [ADR 0056][0056] moved `grow`'s refusal onto a per-memory `noMove` mark that
// `allocate` sets wherever it reserves (#572). What was left of the original worry is a **coherence**
// residual with a stated population — an unshared memory in an instance that has spawned, grown while
// another thread holds an older image — filed as **#586**, and this said it was *"needing §4 (#10) to
// say what is permitted"*. [ADR 0073][0073] closed it without §4 speaking: the outcome set is empty,
// because an agent that stores through the abandoned array cannot read its own store back in its own
// program order, so `grow`'s relocating arm refuses while any agent other than the grower could hold the
// image. It was never memory unsafety and it was never what this control watches.
//
// So this control is no longer the tripwire for `allocate`'s prose. It is the census that keeps the
// *authorisation* honest: engine concurrency arrives one decided site at a time, and an undecided
// `go` anywhere in the module is what it fails on.
//
// # Why a `go` statement and a `Go` call are the trigger, and why the allow list is keyed by function
//
// A second executor needs a second stack, and inside this module the only ways to get one are a `go`
// statement and a call of a method named `Go`. This said *"the only way … is a `go` statement"* until
// R1 of #1933 (#1941): Go 1.25's `sync.WaitGroup.Go` runs its `go` in the standard library, so Set R's
// harness driver started eight goroutines this control could not see, while the two `go` statements
// beside them failed it. Both are in the trigger now, so it stays syntactic and total rather than a
// guess about which function looks concurrent — *a comment's caller list is not the call graph*, and a
// predicate over names would miss the spawn helper nobody thought of.
//
// The census is no longer zero, so the allow list this control did not need now exists — and its key
// is `(path, enclosing function)`. Not a path alone, which would authorise every future `go` in
// `internal/interp/thread.go`; not a line, which re-points itself wrongly on the next insertion
// (*re-key an allow map by content, not by arithmetic*). Each entry carries the decision that
// authorised it and the exact count it may have, and **an entry that matches nothing is a FAIL** — an
// exemption that has rotted would otherwise leave the control green while permitting a site that no
// longer exists.
//
// It deliberately does **not** try to prove a spawned goroutine reaches linear memory. That would be a
// reachability question needing a call graph, it would be the thing an author could argue their way
// past, and it is not the question: any concurrent executor in this engine is a fact a decision doc
// should have named, whether or not it touches memory.
//
// # What it cannot see, stated rather than left to be discovered
//
// **An embedder calling `Invoke` on one instance from two goroutines.** Nothing in this tree documents
// whether that is permitted, and no control here can assert anything about a caller outside the module.
// The public `Instance`'s concurrency contract covers its lifecycle only (ADR 0150): `Close`, `Fault`,
// `Stop` and `Resume` are safe from any goroutine concurrently with a `Call`, and whether two `Call`s may
// run at once is left undecided, in those words. Writing that half down is public-API-surface design,
// which §0 makes partisan and therefore Scott's and chat-Claude's rather than a test's to settle. Spawn
// landing does not change this: it adds threads the engine creates and says nothing about threads an
// embedder brings.
//
// Watched die by injection in both directions, because *a re-pointed control has not been watched die*
// and *"it now permits X"* is a forecast to run: a scratch non-test file containing a `go` statement
// FAILs, a second `go` inside the authorised function FAILs on the pinned count, and the authorised
// site's own `go` removed FAILs on the unmatched-entry arm. The permit direction is the ordinary green
// with spawn on main.
//
// [0056]: ../../docs/decisions/0056-the-no-move-mark-is-set-where-the-reservation-happens-and-grow-refuses-on-the-mark-because-spawn-can-establish-it-while-one-thread-exists.md
// [0058]: ../../docs/decisions/0058-the-memory-image-is-published-through-an-atomic-pointer-because-reachability-is-not-a-spawn-time-property.md
// [0068]: ../../docs/decisions/0068-spawn-drops-0056s-walk-and-refuses-the-two-cases-a-per-instance-world-cannot-express-because-a-thread-belongs-to-exactly-one-stop.md
// [0073]: ../../docs/decisions/0073-grow-refuses-to-relocate-when-a-sibling-agent-could-hold-the-old-image-and-the-boundary-accessors-take-the-growth-lock.md
func TestEveryEngineGoroutineIsAtASiteADecisionAuthorises(t *testing.T) {
	// Keyed by repo-relative slash path and enclosing function, with the count each site may have and
	// the decision that says so. Adding an entry here is not a way to make this control pass: the
	// decision named in it has to exist and to say this.
	type site struct {
		path, fn string
	}
	authorised := map[site]struct {
		count int
		by    string
	}{
		{"internal/interp/thread.go", "(*Instance).spawn"}: {
			count: 1,
			by: "ADR 0068 — T-1's spawn, one OS-thread-locked goroutine per `Spawn`, " +
				"registered in the world before the statement runs",
		},
		{"internal/component/cross_component.go", "liftAsAsyncImpl"}: {
			count: 1,
			by: "ADR 0095 — #888's cross-component async call, one goroutine per call running the " +
				"callee component's lift. It introduces NO new boundary crossing: it resolves the " +
				"parent's subtask through the same `onResolve` under the same `asyncHandles` mutex, " +
				"woken by the same `signalLocked` wake-channel close, as the host-impl blocking arm " +
				"that has shipped since 2a-i-B — what is new is who calls `onResolve`, not where the " +
				"write lands or what orders it. #662's table twin is not reachable: the child's guest " +
				"code runs only on this goroutine, serialized by the child's own `entrySem`. The " +
				"goroutine ends when the child's task resolves, traps, or its park's bound expires.",
		},
		{"internal/component/cross_component.go", "syncLiftAsAsyncImpl"}: {
			count: 1,
			by: "ADR 0183's point 2 — an async cross-component call of an async-typed sync lift, one goroutine per " +
				"call running the callee's lift that the calling goroutine ran before, so the lower can return at the " +
				"callee's first suspension. It adds NO boundary crossing: the callee's guest code runs only under its " +
				"instance's run slot (ADR 0101), and the caller's subtask is resolved through the same `onResolve` " +
				"under `asyncHandles.mu`. #662's table twin is not newly reachable: it starts no agent, since the " +
				"call runs as the core instance's host thread, as every Invoke does, so no second image is held. It " +
				"ends when the callee's call returns, resolved or trapped, or when Close kills the callee's parked " +
				"Thread or ends its wait for the run slot (ADR 0139); `TestCloseEndsASuspendedSyncCalleesGoroutine` " +
				"runs the Close path.",
		},
		{"internal/component/cmthreads.go", "threadNewIndirect"}: {
			count: 1,
			by: "ADR 0100 — a component-model Thread is \"a new pairing of the shared core `thread` " +
				"with its own goroutine and stack\"; one goroutine per `thread.new-indirect`, created " +
				"parked. It runs guest code only when the instance's scheduler resumes it, under the " +
				"running chain's hold on `entrySem` (ADR 0100's handoff amendment), so it never executes " +
				"beside another Thread of the instance. It ends three ways, each witnessed: its entry " +
				"returns (`TestASpawnedThreadRunsAtTheYieldAndHoldsItsOwnIndex`), a sibling's trap kills " +
				"it while parked, or `Close` kills it while parked — never started " +
				"(`TestCloseEndsAParkedThreadsGoroutine`) or inside a handoff " +
				"(`TestCloseEndsAThreadParkedInsideAHandoff`) — because neither `interp.ErrClosed` nor " +
				"`interp.ErrTerminated` can reach a goroutine parked in a select.",
		},
		{"internal/component/cmsched.go", "(*threadTable).scheduler"}: {
			count: 1,
			by: "ADR 0100's handoff amendment — one scheduler goroutine per instance, the only " +
				"goroutine that resumes a component-model Thread, created lazily on the first " +
				"`thread.new-indirect`. It runs NO guest code and is not a T-1 agent, so T-1 and T-6 do " +
				"not apply to it; it never takes `entrySem`, so it cannot block on a slot held by a " +
				"Thread parked mid-callee. `walker.close` ends it LAST, after the parked Threads are " +
				"woken and the core instances closed, and waits for it " +
				"(`TestCloseEndsAThreadParkedInsideAHandoff` exercises that path).",
		},
		{"internal/component/synccall.go", "(*compFunc).runLiftTaskAnsweredAtReturn"}: {
			count: 1,
			by: "ADR 0180's point 1 — an exclusive call of an async export (ADR 0178's mark, the suite's driver), one " +
				"goroutine per call running the loop the calling goroutine ran before, `runLiftTaskToResolution`, so " +
				"the call can be answered at the task's resolution. It adds NO boundary crossing: its guest code runs " +
				"only inside the loop's entries, each under the instance's run slot (ADR 0101), and the call reads the " +
				"result under `asyncHandles.mu`, where `resolveLocked` wrote it. #662's table twin is not newly " +
				"reachable: it starts no agent, so no second image is held. It ends when the loop returns at the " +
				"task's exit, when a trap ends it and locks the store, or when Close ends it as it ends an entry " +
				"waiting for the run slot (ADR 0139); `TestAnExclusiveCallIsAnsweredAtItsTasksResolution` runs it.",
		},
		{"internal/component/hostproducer.go", "(*streamProducer).startReadLocked"}: {
			count: 1,
			by: "ADR 0122 — a host stream producer's Read (WASI 0.3 stdin's read-via-stream), one " +
				"goroutine per Read, at most one in flight per stream, started only when a guest read is " +
				"pending and the producer's buffer is empty. It runs NO guest code. Its result reaches the " +
				"guest by ADR 0101's result-store discipline, as an async lower's `onResolve` does (ADR " +
				"0095's precedent): queued in `hostStores` while the slot's holder is in host code, otherwise " +
				"stored under the run slot and `asyncHandles.mu` — what is new is who stores into the reader, " +
				"not where the bytes land or what orders them. `walker.close` stops delivery and NEVER waits " +
				"for it: a goroutine blocked in Read is abandoned and what it reads is discarded " +
				"(`TestCloseAbandonsAProducerBlockedInRead`, under -race). It ends when its Read returns " +
				"and its delivery is applied or discarded. ADR 0123 extends it to a socket's receive: the " +
				"same site, counted in the instance's socket registry before it starts, and WAITED OUT by " +
				"Close, which closes the connection so the Read returns (`TestCloseEndsASocketsGoroutines`). " +
				"ADR 0125 extends it to a listener: the same site runs one Accept of listen's stream rather " +
				"than one Read, on demand and at most one in flight, counted in the socket registry; the " +
				"accepted connection is adopted into the registry on this goroutine, and minted as an own " +
				"only by the delivery, under the run slot and `asyncHandles.mu`. Close closes the listener so " +
				"the Accept returns, and waits it out (`TestCloseEndsAGuestParkedInAccept`, under -race). " +
				"ADR 0133 extends it to a file's read-via-stream: the same site, one Read of an io.SectionReader " +
				"of the file, counted in the instance's file registry before it starts and waited out by Close, " +
				"which closes the file first (`TestFSDescriptorMatchesWasmtime`, under -race). " +
				"ADR 0135 extends it to an HTTP response's body: the same site, one Read of the body, counted in the " +
				"instance's HTTP registry before it starts and waited out by Close, which cancels the send's " +
				"context first so the Read returns; the trailers are minted as an own only by the delivery that " +
				"sees the end, under the run slot and `asyncHandles.mu` (`TestP3HTTPMatchesWasmtime`, under -race).",
		},
		{"internal/component/hosthttpsend.go", "(*Host).httpSend"}: {
			count: 1,
			by: "ADR 0135 — a wasi:http send's round trip, one goroutine per send that reaches the network, " +
				"counted in the instance's HTTP registry before it starts. It runs NO guest code and touches no " +
				"guest memory: it runs the instance's Transport's RoundTrip, and its outcome reaches the guest " +
				"through the async lower's `onResolve`, ADR 0101's discipline (ADR 0095's precedent), and the " +
				"request's transmission future through the same discipline. One claim decides who resolves: the " +
				"round trip's return, the guest's cancel, or Close, E5's pattern. It ends when RoundTrip returns, " +
				"which a cancel or Close makes prompt by cancelling its context, and Close waits it out " +
				"(`TestCloseEndsASendInFlightAndItsGoroutine`, `TestACancelledSendResolvesCancelledAndItsGoroutineEnds`, " +
				"under -race).",
		},
		{"internal/component/hostserve.go", "(*HTTPServer).ServeHTTP"}: {
			count: 1,
			by: "ADR 0137 — a served request's task driver, one goroutine per request: the host call of the " +
				"instance's wasi:http/handler `handle` export through `callReturning` (ADR 0136), which returns when " +
				"the task exits. Its guest code runs under the instance's run slot as any call's does, and the instance " +
				"serves no other task meanwhile. The answer reaches ServeHTTP, net/http's goroutine, through a buffered " +
				"channel inside `task.return`; nothing it does touches the ResponseWriter. Its context is the server's, " +
				"so a client going away cancels nothing (p3serve's stall and sleep rows), and Close cancels every task, " +
				"lets every body go, closes every instance and waits each out " +
				"(`TestCloseEndsEveryServedTaskAndItsGoroutine`, under -race).",
		},
		{"cmd/burroughs/serve.go", "serve"}: {
			count: 1,
			by: "ADR 0137 — `burroughs serve`'s stop watcher, one per serve: it waits for a stop or for Serve to " +
				"end, and on a stop shuts the net/http server down under a bound. It runs no guest code and touches " +
				"no engine state but through the public Component, and serve joins it before returning " +
				"(`TestServeAComponent`).",
		},
		{"internal/component/hostfs.go", "(*Host).fsWriteViaStream"}: {
			count: 1,
			by: "ADR 0133 — a wasi:filesystem write-via-stream's writer, one goroutine per call, tcp-socket.send's " +
				"shape (ADR 0123), counted in the instance's file registry before it starts. It runs NO guest " +
				"code and touches no guest memory: it waits for bytes the guest's writes copied into a bounded " +
				"host buffer, on a condition over `asyncHandles.mu`, writes them to the file with WriteAt and no " +
				"lock held, and delivers what the write freed under ADR 0101's discipline, which is where a parked " +
				"guest write's copy runs, under the run slot. It ends when the stream is finished, a write fails, " +
				"or Close stops it, after writing what its buffer holds; Close waits it out " +
				"(`TestFSDescriptorMatchesWasmtime`, under -race, which finds no writer left after Close). " +
				"ADR 0138 extends it to append-via-stream: the same site and the same writer, each write's offset " +
				"the file's size at the write, taken under the file's own append lock, a leaf held with no other " +
				"(`TestFSRestMatchesWasmtime`, under -race, which finds no writer left after Close).",
		},
		{"internal/component/hostsock.go", "(*Host).tcpConnect"}: {
			count: 1,
			by: "ADR 0123 — a wasi:sockets connect's dial, one goroutine per connect, counted in the " +
				"instance's socket registry before it starts. It runs NO guest code. Its result reaches the " +
				"guest through the async lower's `onResolve`, ADR 0101's discipline (ADR 0095's precedent), " +
				"and one claim decides who resolves: the dial's return, the guest's cancel, or Close, E5's " +
				"pattern. It ends when DialContext returns, which a cancel or Close makes prompt by " +
				"cancelling its context, and Close waits it out " +
				"(`TestACancelledConnectResolvesCancelledAndItsDialEnds`, under -race).",
		},
		{"internal/component/hostsock.go", "(*Host).tcpSend"}: {
			count: 1,
			by: "ADR 0123 — a wasi:sockets send's writer, one goroutine per send, counted in the " +
				"instance's socket registry before it starts. It runs NO guest code: it waits for bytes the " +
				"guest's writes copied into a bounded host buffer, on a condition over `asyncHandles.mu`, " +
				"writes them to the connection with no lock held, and delivers what the Write freed under " +
				"ADR 0101's discipline, which is where a parked guest write's copy runs, under the run " +
				"slot. It ends when the stream is finished, a Write fails, or Close stops it; Close closes " +
				"the connection so a Write in flight returns, and waits it out " +
				"(`TestCloseEndsASocketsGoroutines`, under -race).",
		},
		{"internal/component/hostlookup.go", "(*Host).resolveAddresses"}: {
			count: 1,
			by: "ADR 0126 — a wasi:sockets/ip-name-lookup resolve-addresses lookup, one goroutine per name that " +
				"is neither a literal nor invalid, counted in the instance's socket registry before it starts. " +
				"It runs NO guest code. Its result reaches the guest through the lower's `onResolve`: the async " +
				"lower's, ADR 0101's discipline (ADR 0095's precedent), or the blocking sync lower's, which " +
				"writes no guest memory and only resolves the subtask under `asyncHandles.mu`, the caller " +
				"lowering the result after its wait. One claim decides who resolves: the lookup's return, the " +
				"guest's cancel, or Close, E5's pattern. It ends when LookupNetIP returns, which a cancel or Close " +
				"makes prompt by cancelling its context, and Close waits it out " +
				"(`TestCloseEndsAPendingLookupAndItsGoroutine`, under -race).",
		},
		{"internal/component/hostudp.go", "(*Host).udpReceive"}: {
			count: 1,
			by: "ADR 0140 — a wasi:sockets udp-socket's reader, at most one per socket, started by a receive when " +
				"none is running and counted in the instance's socket registry before it starts. It runs NO guest code " +
				"and touches no guest memory: it reads one datagram at a time with no lock held, hands each to the " +
				"socket's first pending receive, whose `onResolve` stores it, ADR 0101's discipline (ADR 0095's " +
				"precedent), and holds one for the next receive when none is waiting. One claim decides who resolves a " +
				"receive: the reader's delivery, the guest's cancel, or Close. It ends when no receive is pending, or " +
				"when the socket is closed; Close closes every UDP socket so the ReadFrom returns, and waits it out " +
				"(`TestCloseEndsAGuestParkedInUDPReceive`, under -race).",
		},
		{"internal/wasi/process.go", "Start"}: {
			count: 1,
			by: "ADR 0152 — a WASI preview-1 run's `_start`, one goroutine per `WASIP1Config.Start`. It is not a T-1 " +
				"agent: it is Run's own `Invoke(\"_start\")` moved off the caller's goroutine so that Start can return " +
				"the handle, and it runs guest code only as the instance's own thread, under the world's caller marks, " +
				"as Run's caller does. It writes `_start`'s outcome before closing the channel Wait receives on. It ends " +
				"when `_start` returns, traps or is ended by Close, and the handle's Close waits for it whenever the " +
				"instance's Close completed (`TestTheHandleJoinsFaultsStopsAndCloses`, under -race).",
		},
		{"internal/wasi/stream.go", "(*readStream).startRead"}: {
			count: 1,
			by: "ADR 0157 — a WASI preview-1 stdin's read (grave #1492), one goroutine per read, at most one in flight per " +
				"run's stdin, started only when an fd_read on stdin finds nothing kept and nothing in flight and its source " +
				"can block (an in-memory reader or a regular file is read on the agent's goroutine instead). It asks for one " +
				"iovec's length and no more, so it never reads ahead of the guest. It runs NO guest code and touches NO " +
				"guest memory: it runs `readSome` into a buffer of its own and sends the outcome on the stream's one-slot " +
				"channel, holding the reader and that channel and no reference to the host, the instance or a Caller; the " +
				"fd_read, on its own agent and through its own Caller, writes the bytes. A Read's panic is recovered and " +
				"re-raised on the agent's goroutine (ADR 0070). It ends when its Read returns. Close does not wait for it: " +
				"the fd_read's wait selects on its context, so Close ends the agent as terminated without it, and a Read " +
				"that never returns keeps the goroutine, and the bytes it may still read go to a channel only the closed " +
				"run's host references (`TestCloseEndsAThreadParkedReadingAStdinThatNeverDelivers`, under -race). " +
				"ADR 0158 renames the stream from `stdinStream` and extends it to an opened file that is neither regular " +
				"nor a directory, a FIFO or a device (grave #1499): the same site, the same read, over the `*os.File` " +
				"(`TestCloseEndsAThreadParkedOnAFIFO`'s read row, under -race). ADR 0159 starts it for a component too " +
				"(grave #1502): WASI 0.2's input-stream.blocking-read reads the Host's stdin through the same stream " +
				"(`wasi.ReadStream`), one per stdin, and its wait is inside a blocking excursion that selects on the " +
				"agent's context (`TestCloseEndsAComponentParkedReadingAStdinThatNeverDelivers`, under -race).",
		},
		{"internal/wasi/stream.go", "(*writeStream).startWrite"}: {
			count: 1,
			by: "ADR 0158 — a WASI preview-1 write that can block (grave #1499), one goroutine per write, at most one in " +
				"flight per stream: fd 1 and fd 2 (one stream when they are one writer), or a file opened for writing. It " +
				"is started only for a writer that can block (an in-memory writer, io.Discard or a regular file is written " +
				"on the agent's goroutine instead). It runs NO guest code and touches NO guest memory: it runs `sink` over " +
				"the copy Caller.Read returned and sends the outcome on the stream's one-slot channel, holding the writer, " +
				"that copy and the channel and no reference to the host, the instance or a Caller. A Write's panic is " +
				"recovered and re-raised on the agent's goroutine (ADR 0070). It ends when its Write returns. Close does " +
				"not wait for it: the fd_write's wait selects on its context, and the next write on the stream waits for " +
				"this one before it writes, so no two Writes of a stream are in flight at once " +
				"(`TestCloseEndsAThreadParkedWritingAStdoutThatNeverAccepts`, " +
				"`TestACancelledWriteFinishesBeforeTheNextWriteStarts`, under -race). ADR 0159 starts it for a component " +
				"too (grave #1502): a stdio write whose writer can block, WASI 0.2's output-stream write and WASI 0.3's " +
				"write-via-stream, is made through the same stream (`wasi.WriteStream`), one per Host writer, from inside " +
				"a blocking excursion with the instance's lock released, and what it writes is the copy the stream copy " +
				"read from guest memory (`TestCloseEndsAComponentParkedWritingAStdoutThatNeverAccepts`, " +
				"`TestAStdioWriteThatCanBlockIsMadeWithTheLockReleased`, under -race).",
		},
		{"internal/wasi/fs.go", "openOffAgent"}: {
			count: 1,
			by: "ADR 0158 — a WASI preview-1 path_open whose target can wait in the open system call (grave #1499), one " +
				"goroutine per such open: a target that Stats as neither a regular file nor a directory, a FIFO, a device " +
				"or a socket. It runs NO guest code and touches NO guest memory or host state: it runs the open of a path " +
				"the call already resolved and confined, and sends the file on a one-slot channel. One compare-and-swap " +
				"each decides whether the call or the goroutine owns the file, so a file opened after the call gave up is " +
				"closed by the goroutine. It ends when the open returns, which for a FIFO no writer opens is never. Close " +
				"does not wait for it: the path_open's wait selects on its context (`TestCloseEndsAThreadParkedOnAFIFO`'s " +
				"open row, under -race). ADR 0159 starts it for a component too (grave #1502): WASI 0.3's open-at of such " +
				"a target opens through it (`wasi.OpenOffAgent`), from inside a blocking excursion " +
				"(`TestCloseEndsAComponentParkedOpeningAFIFO`, under -race).",
		},
	}

	seen := map[site]int{}
	var offenders, scanned []string
	err := filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipWalkDir(d, "third_party") {
				return fs.SkipDir
			}
			return nil
		}
		name := d.Name()
		// Non-test files only. A test that spawns goroutines is doing its job — the litmus battery
		// #10 will be nothing but — and the claim is about what the *engine* constructs.
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		rel, rerr := filepath.Rel(repoRoot, path)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		// Full parse, not ImportsOnly: the subject is a statement, so the bodies are the domain.
		fset := token.NewFileSet()
		file, perr := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if perr != nil {
			return perr
		}
		scanned = append(scanned, rel)
		// Walked per declaration so each `go` carries its enclosing function. A `go` outside every
		// `FuncDecl` — in a package-level `var x = func() { go f() }` — gets the empty key, matches no
		// entry, and is an offender, which is the safe direction.
		for _, decl := range file.Decls {
			key := site{path: rel}
			if fn, isFunc := decl.(*ast.FuncDecl); isFunc {
				key.fn = declKey(fn)
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				var at token.Pos
				switch g := n.(type) {
				case *ast.GoStmt:
					at = g.Go
				case *ast.CallExpr:
					// A method named Go — `sync.WaitGroup.Go`, or an errgroup's — starts a goroutine with no
					// `go` statement in this module, so the trigger names it too (R1 of #1933). Any type's Go
					// method matches, which is the safe direction.
					sel, isSel := g.Fun.(*ast.SelectorExpr)
					if !isSel || sel.Sel.Name != "Go" {
						return true
					}
					at = sel.Sel.Pos()
				default:
					return true
				}
				pos := fset.Position(at)
				if _, ok := authorised[key]; ok {
					seen[key]++
					return true
				}
				offenders = append(offenders, rel+":"+
					pos.String()[len(pos.Filename)+1:]+" in "+key.fn)
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking %s: %v", repoRoot, err)
	}
	sort.Strings(offenders)

	// The vacuity check, for the reason its sibling states: a walk that read no Go files would report
	// no offenders and pass, which is indistinguishable from a clean tree. Same floor as
	// `TestNoEngineLockIsHeldAcrossAChannelOperation`, which walks the same population.
	const engineFilesWhenWritten = 40
	if len(scanned) < engineFilesWhenWritten {
		t.Fatalf("scanned %d non-test .go file(s) under %s, want at least %d — the walk is not "+
			"reading the tree, so the assertion below asserted its property of nothing and passed",
			len(scanned), repoRoot, engineFilesWhenWritten)
	}

	if len(offenders) != 0 {
		t.Errorf("these non-test sites start a goroutine at no site a decision authorises: %v\n"+
			"Engine concurrency arrives one decided site at a time, and this control is the census "+
			"that keeps that true module-wide. What a new goroutine inherits, stated so it is not "+
			"discovered later: §4's boundary memory model has its mechanism (ADR 0052) and its "+
			"litmus battery (#10, completed in #1114), and a new goroutine site is outside both until "+
			"a battery case covers it — the threads corpus is not that instrument.\n"+
			"The coherence residual that used to be named here (#586) is closed: ADR 0073 refuses "+
			"a relocation while any agent other than the grower could hold the image, so a write "+
			"through an abandoned array is unreachable rather than undescribed. Its table twin is "+
			"not (#662) — a `table.set` through an abandoned image is still lost.\n"+
			"The way through is a decision doc that names this site and says what it does about "+
			"both, then an entry above citing it. Adding the entry without the decision forges the "+
			"authorisation, and moving the statement to a sibling package does not help: this "+
			"control's domain is the module",
			offenders)
	}

	// **Every entry has to match something, and match exactly as much as it claims.** An entry that
	// resolves to nothing is an exemption that has rotted — the control stays green while authorising
	// a site that no longer exists, and the next `go` written into that function is permitted by a key
	// nothing checked. Pinned to the exact count rather than a floor, because *a floor is not a
	// census*.
	for s, want := range authorised {
		got := seen[s]
		if got == want.count {
			continue
		}
		t.Errorf("%s's %s has %d `go` statement(s), and this control authorises %d (%s).\n"+
			"Too few: the site has moved or gone and the entry now resolves to nothing — re-point it "+
			"or delete it.\n"+
			"Too many: a goroutine has been added at an authorised site, which is not the same as "+
			"being an authorised goroutine. The decision named one",
			s.path, s.fn, got, want.count, want.by)
	}
}

// declKey names a declaration as the allow list above does: `Func`, `(Recv).Func` or `(*Recv).Func`.
// Not `fn.Name.Name` alone — two methods on different types can share a name, and a colliding key
// would authorise a `go` in whichever of them a later author wrote.
func declKey(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	recv := ""
	switch e := fn.Recv.List[0].Type.(type) {
	case *ast.StarExpr:
		if id, ok := e.X.(*ast.Ident); ok {
			recv = "*" + id.Name
		}
	case *ast.Ident:
		recv = e.Name
	}
	if recv == "" {
		return fn.Name.Name
	}
	return "(" + recv + ")." + fn.Name.Name
}
