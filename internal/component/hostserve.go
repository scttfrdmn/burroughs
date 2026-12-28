// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// Serving `wasi:http/handler@0.3`'s `handle` over net/http (#1385, E2-in-b, ADR 0137).
//
// # A request is a host call
//
// Each request is minted as an own `request` in a host table of its own (newHostTable) and passed to the instance's
// `handle` export through callReturning (ADR 0136), which answers at the guest's `task.return` while its task runs on.
// That is contract §6 R-5's append on #1382: a host call of an export is a call, not a delivery of readiness.
//
// # An instance serves one task at a time, unless its embedder sets a ceiling above one
//
// The instances requests run on are a pool (HTTPServer), each serving one task at a time and taken back only once
// that task has exited and its response is finished, both cleanly. wasmtime counts an instance's concurrency to
// `task.return`; this counts it to the exit, so no task ever enters an instance whose earlier task has returned and
// not exited (ADR 0137's reading of the wit-bindgen panic, and the fork's one-task staging).
//
// **Above a ceiling of one** (ADR 0148), an instance in service takes another request when every task in it is parked,
// up to the ceiling, each task still counted to its exit. A task that ends uncleanly retires its instance rather than
// closing it: it takes no new task, and closes when its last task ends. At the default ceiling every rule is ADR
// 0137's: an instance in service is at its ceiling, so it is never searched, never open and never shared.
//
// # Goroutines
//
// One per request, the task's driver, started by ServeHTTP: the census's site (ADR 0137). ServeHTTP's own goroutine
// is net/http's. The request body's Read is ADR 0122's producer site, counted in the instance's HTTP registry. A
// request's context's AfterFunc, net/http's cancellation of a request whose client went away, runs only the body
// reader's abort, which takes asyncHandles.mu and returns.
//
// # Locks
//
// HTTPServer.mu and serveRequest.mu are leaves. httpIncoming.mu is a leaf: consume-body takes it under
// asyncHandles.mu to record its producer, and no engine lock is taken under it.

// serveIdleMax is how many idle instances a server keeps for the next request: wasmtime's per-instance concurrency
// default (16), reused as a count of warm instances. One returned with this many idle is closed (ADR 0137).
const serveIdleMax = 16

// servePage is the body every failure before an answer is given: wasmtime 49.0.3 serve's page, with its own name for
// wasmtime's (p3serve's err, err-internal and trap rows). No error is in it, as none is in wasmtime's.
const servePage = "<!doctype html>\n<html>\n<head>\n    <title>500 Internal Server Error</title>\n</head>\n<body>\n" +
	"    <center>\n        <h1>500 Internal Server Error</h1>\n        <hr>\n        burroughs\n    </center>\n" +
	"</body>\n</html>"

// writeServePage answers a request with the page: 500, text/html, a Content-Length.
func writeServePage(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=UTF-8")
	h.Set("Content-Length", strconv.Itoa(len(servePage)))
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = io.WriteString(w, servePage) //nolint:errcheck // a client gone is not this handler's to report
}

var errServeClosed = errors.New("component: the HTTP server is closed")

// HTTPServer serves a component's `wasi:http/handler@0.3` `handle` export as an http.Handler (ADR 0137). Its
// instances are made by spawn, each from the component's configuration with a host of its own. The root package's
// spawn walks one loaded form for every instance (ADR 0141), so an instance costs a walk and not a decode.
type HTTPServer struct {
	spawn   func() (*Instantiated, error)
	export  string // "" when the component has no handle export: every request is the page
	ceiling int    // the most tasks one instance holds at once, counted to each task's exit; at least 1 (ADR 0148)
	ctx     context.Context
	cancel  context.CancelFunc

	// departed is called at the start of a served body's abort (copyBody's), once its request's context has ended,
	// before the abort takes any lock. It is nil in the engine, and a field solely so a witness can hold a departure's
	// abort from landing (TestADepartureTheAbortHasNotReachedCutsTheBody): the abort is the context's own goroutine, so
	// its pace is a place no client can show. A witness sets it before the server serves, and it is not written after.
	//
	// **On the server rather than a package `var`** (#1547). As a `var`, an earlier test's abort, which nothing a test
	// waits on bounds, read it after that test had ended and raced the next witness's install under -race. And an abort
	// that read it after the install would have called that witness's door for another server's departure, signalling
	// `entered` for a request that was not the witness's. On the server, only the server's own aborts call it, and every
	// one is started by a request the server took after the field was set.
	//
	// NEUTER, run: see TestAnEarlierServersAbortNeverCallsALaterServersDoor.
	departed func()

	mu     sync.Mutex
	closed bool
	given  uint64                            // admissions so far: the order rule 1 takes the most recent in
	made   int                               // instances made so far: each one's place in a witness's view
	idle   []*servedInstance                 // instances with no task, the most recently returned last
	live   map[*Instantiated]*servedInstance // every instance made and not closed, serving or idle
	reqs   map[*serveRequest]struct{}        // the requests whose task has not ended
}

// servedInstance is one instance the pool holds, and what admission reads of it (ADR 0148). Guarded by HTTPServer.mu,
// except awake, which its tasks' loops move.
type servedInstance struct {
	in      *Instantiated
	made    int    // its place in the order the pool made instances, from 1
	tasks   int    // requests admitted whose two parties have not both finished: ADR 0137's count to the exit
	given   uint64 // the admission it was last given a task at
	retired bool   // a task of it ended uncleanly: it takes no new task, and is closed when its last task ends
	idle    bool   // it is on the idle list
	// awake is how many of its tasks are out of a park: each admitted task until its first WAIT park starts, and
	// from each park's end to the next park's start, holding or awaiting the run slot (taskWatch), and to its exit. It
	// is the instance's own asyncHandles.serveAwake, which the park bound reads as a waker (hostWaitPendingLocked).
	awake *atomic.Int32
}

// parked is ADR 0148's predicate, Burroughs' analog of wasmtime's `run_concurrent` returning Pending: every task of
// the instance has reached a park since its admission and none is out of one, so none holds or awaits the run slot,
// and nothing else holds the slot either. A holder the pool cannot see, a host delivery or a witness's test door,
// counts as a turn in progress, which only places a request elsewhere.
//
// **And the instance's entry slot is free** (`exclusive_thread`), which is wasmtime's third condition,
// `poll_ready_for_concurrent_call`: a new task's entry would not wait. A callback holds it from its entry to its
// return, across any blocking `waitable-set.wait` inside it, so a task waiting there has given the run slot up and
// its instance still cannot take a task: one placed there would wait behind the wait. p3svc's Go reactor waits for an
// outgoing request's answer so, inside its callback.
//
// **It is racy by design**: it decides only where a request goes, never whether a guest is safe. A request placed on
// an instance whose task has just woken waits for the run slot, as the pin's entry would.
//
// NEUTER, run (2026-11-30, darwin/arm64), each half dropped alone:
//   - the run slot: TestAnInstanceTakingItsTurnTakesNoNewTask's run-slot arm places its second request on instance 1,
//     "2 task(s)", both gate states, and its entry-slot arm passes; TestTheParkedPredicateReadsAllThree reads the run
//     slot held alone as parked;
//   - the entry slot: its entry-slot arm places the second request on instance 1, both gate states, and its run-slot
//     arm passes; the predicate witness reads the entry slot held alone as parked;
//   - the first park (awake): only TestTheParkedPredicateReadsAllThree fails, reading a task out of a park alone as
//     parked. **Every served row passes under it**, rows 1 and 9 included: a Go reactor's first entry holds both
//     slots, so no request of theirs found an admitted, unparked task with both free. That half is witnessed only
//     there.
func (si *servedInstance) parked() bool {
	h := si.in.w.async
	return si.awake.Load() == 0 && len(h.runSlot) == 0 && len(h.entrySem) == 0
}

// NewHTTPServer serves the export named by export, a name HTTPHandlerExport returned, on instances spawn makes, each
// holding at most ceiling tasks at once (ADR 0148). A ceiling below one is one, the default.
func NewHTTPServer(spawn func() (*Instantiated, error), export string, ceiling int) *HTTPServer {
	ctx, cancel := context.WithCancel(context.Background())
	return &HTTPServer{
		spawn: spawn, export: export, ceiling: max(ceiling, 1), ctx: ctx, cancel: cancel,
		live: map[*Instantiated]*servedInstance{}, reqs: map[*serveRequest]struct{}{},
	}
}

// HTTPHandlerExport is the name of this instance's `wasi:http/handler@0.3.x` `handle` export, as callReturning takes
// it, or "" for a component that exports none.
func (in *Instantiated) HTTPHandlerExport() string {
	names := make([]string, 0, len(in.export.exports))
	for name := range in.export.exports {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if !strings.HasPrefix(name, "wasi:http/handler@0.3") {
			continue
		}
		if cd := in.export.exports[name]; cd.inst != nil {
			if rd, ok := cd.inst.export("handle"); ok && rd.fn != nil {
				return name + "#handle"
			}
		}
	}
	return ""
}

// take admits a request to an instance (ADR 0148's order), and counts it there until both its parties have finished:
//
//  1. above a ceiling of one, an instance in service, below the ceiling and not retired, whose every task is parked,
//     the one most recently given a task;
//  2. otherwise an idle instance, the most recently returned;
//  3. otherwise a new one.
//
// At the default ceiling the first is never searched for: every instance in service is at its ceiling, so the order
// is ADR 0137's, an idle instance or a new one.
//
// **The turn rule**: tasks of one instance never run in parallel (ADR 0101), so an instance whose task is computing
// takes no new task, and a burst that computes is spread across instances while parked tasks are packed.
//
// NEUTER, run (2026-11-30, darwin/arm64): skip rule 1, the ceiling ignored so one task an instance, and
// TestEightHoldsParkInOneInstance's ceiling-8 arms lose their place at hold 2, both gate states: "instance 1: 1
// task(s), all parked; instance 2: 1 task(s)", where it wants both on instance 1. Its default arms pass, as they should.
// Drop the `tasks >= ceiling` test, and its ninth hold joins instance 1, "9 task(s), all parked", where it wants a
// second instance. Drop the parked predicate, and TestAnInstanceTakingItsTurnTakesNoNewTask's (parked's comment).
func (s *HTTPServer) take() (*servedInstance, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, errServeClosed
	}
	var si *servedInstance
	if s.ceiling > 1 {
		for _, c := range s.live {
			if c.idle || c.retired || c.tasks == 0 || c.tasks >= s.ceiling || !c.parked() {
				continue
			}
			if si == nil || c.given > si.given {
				si = c
			}
		}
	}
	if si == nil {
		if n := len(s.idle); n > 0 {
			si = s.idle[n-1]
			s.idle = s.idle[:n-1]
			si.idle = false
		}
	}
	if si != nil {
		s.admitLocked(si)
		s.mu.Unlock()
		return si, nil
	}
	s.mu.Unlock()
	in, err := s.spawn()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		in.Close()
		return nil, errServeClosed
	}
	s.made++
	si = &servedInstance{in: in, made: s.made, awake: &in.w.async.serveAwake}
	s.live[in] = si
	s.admitLocked(si)
	s.mu.Unlock()
	return si, nil
}

// admitLocked counts a request in si: a task, out of any park until its loop says it has parked. The caller holds
// s.mu.
func (s *HTTPServer) admitLocked(si *servedInstance) {
	s.given++
	si.given = s.given
	si.tasks++
	si.awake.Add(1)
	s.openLocked(si)
}

// openLocked sets si's waker term (asyncHandles.serveOpen, ADR 0148): an instance in service, below its ceiling and
// not retired, of a server not closed, can take the request a park in it may be waiting for. The caller holds s.mu.
//
// NEUTER, run (2026-11-30, darwin/arm64): store false always, and TestTheParkBoundSeesTheNextRequest's first task
// ends with ErrLiftParkExpired at the shortened bound, "waitable set 1 produced nothing in 20ms", and is answered with
// the page, both gate states. Its second request, on a new instance, is a first there, and its park expires too.
func (s *HTTPServer) openLocked(si *servedInstance) {
	si.in.w.async.serveOpen.Store(!s.closed && !si.retired && si.tasks > 0 && si.tasks < s.ceiling)
}

// retire marks si as taking no new task (ADR 0148): one of its tasks has ended uncleanly, by either party. It is
// closed when its last task ends (release), so the healthy tasks beside the one that failed run on. A trap locks the
// store (ADR 0105), and each co-resident task then ends at its next suspension point with the trap.
//
// NEUTER, run (2026-11-30, darwin/arm64): close the instance here instead, at the unclean finish, and
// TestARetiredInstanceKeepsItsOtherTasks's second /stream, answered and mid-body beside the one whose client went, reads
// the rest of its body as "" and ended cleanly, both gate states: cut, and silently, as a trap after the answer is.
func (s *HTTPServer) retire(si *servedInstance) {
	s.mu.Lock()
	if s.live[si.in] == si && !si.retired {
		si.retired = true
		s.openLocked(si)
	}
	s.mu.Unlock()
}

// release gives a request's place in its instance back, at its second finish (ADR 0137's count to the exit). An
// instance left with no task goes to the idle list when it served cleanly, is not retired and there is room, and is
// otherwise closed; one with tasks left stays in service, and a retired one is closed when its last task ends. An
// instance Close has already taken is Close's.
//
// NEUTER, run: always close, and TestAServedInstanceIsReusedOnlyAfterItsTaskExits reads 0 instances after two
// sequential requests, where it wants 1. Release at the answer instead of here, wasmtime's count to task.return, and
// its hello sent while a held echo's task has returned and not exited enters that echo's instance and is answered
// with the 500 page, its task ending before an answer: the guest fails there on Burroughs too. Under that neuter
// (made as a release in answered, and none in finish) C4's TestC4BurroughsServeMatchesTheHostReading passes, 9 of 9
// and 3 of 3 under -race, **vacuous there**: its client sends each request only once it has read the last response
// to its end, and whether any of its requests entered an instance whose task had answered and not exited was not
// read. The pool witness above is that neuter's place, and failed under it again (#1380).
func (s *HTTPServer) release(si *servedInstance, reuse bool) {
	s.mu.Lock()
	if s.live[si.in] != si {
		s.mu.Unlock()
		return
	}
	si.tasks--
	if !reuse {
		si.retired = true
	}
	if si.tasks > 0 {
		s.openLocked(si)
		s.mu.Unlock()
		return
	}
	if !si.retired && !s.closed && len(s.idle) < serveIdleMax {
		si.idle = true
		s.idle = append(s.idle, si)
		s.openLocked(si)
		s.mu.Unlock()
		return
	}
	delete(s.live, si.in)
	s.mu.Unlock()
	si.in.Close()
}

// instances is how many instances the server holds, serving or idle, for a witness.
func (s *HTTPServer) instances() (live, idle int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.live), len(s.idle)
}

// servedView is one instance as a witness reads the pool (ADR 0148): its place in the order the pool made instances,
// its tasks, counted to each one's exit, whether every task is parked, whether it is retired and whether it is idle.
type servedView struct {
	made    int
	tasks   int
	parked  bool
	retired bool
	idle    bool
}

// views is the pool's per-instance view, for a witness: every instance the server holds, in the order it made them.
func (s *HTTPServer) views() []servedView {
	s.mu.Lock()
	defer s.mu.Unlock()
	vs := make([]servedView, 0, len(s.live))
	for _, si := range s.live {
		vs = append(vs, servedView{made: si.made, tasks: si.tasks, parked: si.parked(), retired: si.retired, idle: si.idle})
	}
	sort.Slice(vs, func(i, j int) bool { return vs[i].made < vs[j].made })
	return vs
}

// Close cancels every task in flight, lets every body go, waits until deadline for each task to end, and then closes
// every instance, idle or not. It reports whether every task ended before the deadline. A request after it is
// answered with the page.
//
// **The wait is bounded, and a task past it can outlive Close**, Component.Close's posture: an instance's Close ends
// a task executing guest code, and does not wake one parked on something no host work will deliver, which then ends
// at its park's bound. Close then reports false, which Component.Close reports as ErrCloseIncomplete.
//
// **Above a ceiling of one** (ADR 0148) the order and the posture are the same, and two of its obligations become
// visible. Its cancel is per task: every task's own loop sees the server's context end, requests its own cancellation
// and is told TASK_CANCELLED in its own callback, with its own context slots. And an instance is closed only once its
// last task has ended or the deadline has passed, since the wait is on requests, not instances. No instance is open
// once Close has begun, so no park in one is kept past its bound by the next request's term.
func (s *HTTPServer) Close(deadline time.Time) bool {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return true
	}
	s.closed = true
	reqs := make([]*serveRequest, 0, len(s.reqs))
	for q := range s.reqs {
		reqs = append(reqs, q)
	}
	for _, si := range s.live {
		s.openLocked(si) // closed: no instance can take the next request, so none is a waker for its parks
	}
	s.mu.Unlock()
	// NEUTER, run: skip the cancel, and TestCloseEndsEveryServedTaskAndItsGoroutine still passes, **vacuous there**:
	// its unanswered stall is ended by abortBodies below, which tells the body it is reading that the body ended. The
	// cancel is for a guest that waits on nothing a body can end, which no p3serve row is; Component.Close's order,
	// cancel and then tear down, is why it is here.
	s.cancel()
	// A task that has answered cannot be cancelled. One still writing its body is told the body's reader has gone, and
	// one still reading its request's body, or awaiting its trailers, is told the body ended, so it exits; a task parked
	// with nothing to wake it would otherwise wait out the park's bound inside Close. Each holds for a body Close finds
	// at any point of its life, recorded or not, Read or not (abortBodies).
	//
	// NEUTER, run: skip it, and TestCloseEndsEveryServedTaskAndItsGoroutine's Close reaches its bound and reports it:
	// its answered echo, reading a body the client holds open, and its forever, writing a body nobody reads, are parked
	// with nothing to end them. (Before Close's last wait was bounded, the test binary timed out inside Close.)
	//
	// **The deadline bounds the let-go too** (ADR 0139, #1398). Each let-go is a delivery, which waits for the run slot
	// on this goroutine, so a guest that answered and then computes without yielding held Close here, before the bounded
	// wait below, and `producerStop` closes only at the instance's Close, after it. Ended at the deadline, a let-go's
	// store is dropped, the wait below finds the deadline passed, and the instance's Close ends the guest.
	//
	// NEUTER, run: pass nil for the let-go's deadline, and TestCloseIsBoundedByItsDeadlineWhileAGuestHoldsTheSlot's
	// Close is still in the let-go, waiting for the slot, at its hang guard.
	expiry, stopExpiry := context.WithDeadline(context.Background(), deadline)
	defer stopExpiry()
	for _, q := range reqs {
		q.abortBodies(expiry.Done())
	}
	complete := waitEnded(reqs, expiry.Done())
	s.mu.Lock()
	ins := make([]*Instantiated, 0, len(s.live))
	for in := range s.live {
		ins = append(ins, in)
	}
	s.live, s.idle = map[*Instantiated]*servedInstance{}, nil
	s.mu.Unlock()
	for _, in := range ins {
		in.Close()
	}
	// A Close that reports true has seen every task end, so no serving goroutine is left running. One that reports false
	// has closed the instances of the tasks the deadline left, and does not wait for their goroutines again.
	return complete
}

// waitEnded waits for every task's end until expired fires, and reports whether all ended.
func waitEnded(reqs []*serveRequest, expired <-chan struct{}) bool {
	for _, q := range reqs {
		select {
		case <-q.ended:
		case <-expired:
			return false
		}
	}
	return true
}

// serveRequest is one request in flight: its instance and host table, the answer and the task's end, and the two
// parties whose finish releases the instance, ServeHTTP's response and the task.
type serveRequest struct {
	srv      *HTTPServer
	in       *Instantiated
	si       *servedInstance // in's place in the pool, which counts this request until its second finish
	held     *hostResources
	incoming *httpIncoming // the request's body
	answer   chan struct{} // closed at task.return, once result is set
	ended    chan struct{} // closed when the task's call has returned

	mu        sync.Mutex
	result    []canon.Value // the lifted result, set at task.return
	body      *httpReqBody  // the response body's reader, once armed
	taskDone  bool
	taskErr   error // what the task's call returned, once taskDone
	abandoned bool  // ServeHTTP has returned without an answer: one that arrives is let go at once
	letGo     bool  // Close has let the bodies go: a response body recorded after it is let go at once
	parts     int   // finishes so far, of two
	clean     bool  // every finish so far was clean
	cancelled bool  // the task was told TASK_CANCELLED in its own callback (cancelDelivered)
}

// parking is the task's loop at a WAIT park's start and end (taskWatch, ADR 0148): a task out of a park holds or
// awaits its instance's run slot, or has not parked since its admission, so its instance takes no new task.
func (q *serveRequest) parking(start bool) {
	if start {
		q.si.awake.Add(-1)
		return
	}
	q.si.awake.Add(1)
}

// cancelDelivered records that the task was told TASK_CANCELLED in its own callback (taskWatch): Close's per-task
// cancel, read by a witness (ADR 0148's row 6). It runs under asyncHandles.mu, and q.mu is a leaf.
func (q *serveRequest) cancelDelivered() {
	q.mu.Lock()
	q.cancelled = true
	q.mu.Unlock()
}

// answered is onReturn: the answer recorded for ServeHTTP, or, for a request whose client went away before it, let go
// at once. Recorded and judged under q.mu, so it and abandon never both miss it, and signalled after the unlock (§4
// B-MM-3). It runs inside the guest's task.return, holding the run slot, so the response it lets go is destroyed
// there.
func (q *serveRequest) answered(r []canon.Value) {
	q.mu.Lock()
	gone := q.abandoned
	if !gone {
		q.result = r
	}
	q.mu.Unlock()
	if gone {
		q.dropAnswer(r, true)
		return
	}
	close(q.answer)
}

// takeResult is the answer once q.answer is closed.
func (q *serveRequest) takeResult() []canon.Value {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.result
}

// abandon is ServeHTTP's return without an answer: an answer already recorded is let go now, and one given later by
// answered.
func (q *serveRequest) abandon() {
	q.mu.Lock()
	q.abandoned = true
	r := q.result
	q.result = nil
	q.mu.Unlock()
	if r != nil {
		q.dropAnswer(r, false)
	}
}

// dropAnswer destroys the response an answer carries, so its body's reader is dropped and a guest writing that body
// is told DROPPED, which lets its task run on to its exit (p3serve's stall and sleep rows, whose handlers answer a
// client already gone and then write a body nobody reads). A task.return holds the run slot already; anywhere else it
// is taken for the destructor's stores.
//
// NEUTER, run: let the answer lie in the host table instead, and TestServingAnAbandonedRequestLetsItsTaskExit's task
// ends with "async-lift park expired with no event", the park's bound, where it wants nil: its body's write was
// parked with nothing to read it.
func (q *serveRequest) dropAnswer(r []canon.Value, inSlot bool) {
	if len(r) != 1 {
		return
	}
	c, payload, ok := r[0].Case()
	if !ok || c != "ok" || payload == nil {
		return
	}
	idx, ok := payload.OwnHandle()
	if !ok {
		return
	}
	resp, err := takeAs[*httpResponse](q.held, httpResponseResource, int32(idx))
	if err != nil {
		return
	}
	if inSlot {
		_ = destroyHTTPResponse(resp) //nolint:errcheck // a *httpResponse's destructor returns no error
		return
	}
	underRunSlot(resp.h, func() {
		_ = destroyHTTPResponse(resp) //nolint:errcheck // a *httpResponse's destructor returns no error
	})
}

// abortBodies is Close's: a response body ServeHTTP is still copying is let go here, its reader dropped by a delivery
// so a guest writing it is told DROPPED even while ServeHTTP is held in a Write to a client that reads nothing, and a
// request body is ended (httpIncoming.abort), so a guest reading it, or awaiting its trailers, is told its end. Either
// way the task can exit before the instance closes, while the deliveries that tell it still run. ServeHTTP's own
// closeServedBody then finds it closed.
//
// **Neither half rests on what is in flight at its instant** (ADR 0137's postscript). Close comes at any moment, and
// there is a moment between a response's head leaving and its body being recorded, and another between one Read of a
// request body and the next, or after the last a guest makes. So a response body recorded after this is let go at
// once (setBody), and the request body's stream is ended by the host itself rather than through a Read, with any Read
// after it refused. A let-go that reached only what was in flight left the body it missed held for ever, and Close
// reached its bound: forever's body, recorded after Close had let the bodies go, on #1401's CI.
//
// `until` ends each let-go's wait for the run slot: Close's deadline (ADR 0139), or nil for never.
func (q *serveRequest) abortBodies(until <-chan struct{}) {
	q.mu.Lock()
	q.letGo = true
	b := q.body
	q.mu.Unlock()
	if b != nil {
		closeServedBody(b, until)
	}
	q.incoming.abort(until)
}

// run is the task's driver, the one goroutine per request ADR 0137 authorises: the call of `handle`, which returns
// when the task exits. Its context is the server's, so a client going away cancels nothing (p3serve's stall and sleep
// rows), and Close cancels every task.
//
// **Every task's own loop sees that context end** (ADR 0148), so Close's cancel is per task even where tasks share an
// instance: each requests its own cancellation and is told TASK_CANCELLED in its own callback.
//
// NEUTER, run (2026-11-30, darwin/arm64): give every task but its instance's first a context Close does not cancel, so
// Close cancels only an instance's first task. TestCloseCancelsEveryTaskOfASharedInstance reads "Close told 1 of the
// 8 tasks sharing one instance TASK_CANCELLED in their own callbacks", both gate states. **Close still ends within its
// bound under it**, which ADR 0148's row 6 predicted it would not: its let-go ends each hold's body (abortBodies), and
// the hold then answers and is told its reader has gone.
func (q *serveRequest) run(arg canon.Value) {
	err := q.in.callReturning(q.srv.ctx, q.srv.export, q.held, q.answered, q, arg)
	q.si.awake.Add(-1) // the task has ended: it holds and awaits nothing (admitLocked counted it out of a park)
	q.mu.Lock()
	q.taskDone, q.taskErr = true, err
	b := q.body
	q.mu.Unlock()
	if b != nil {
		b.taskEnded()
	}
	q.finish(err == nil)
	q.srv.mu.Lock()
	delete(q.srv.reqs, q)
	q.srv.mu.Unlock()
	close(q.ended)
}

// setBody records the response body's reader, and tells it at once if the task has already ended, and lets it go at
// once if Close has let the bodies go already (abortBodies). Recorded and judged under q.mu, so it and abortBodies
// never both miss it. Letting it go before respond's setup delivery is safe in either order of the two: a setup after
// the unlink arms nothing, the body being closed (armLocked), and an unlink after the setup tells the guest's writer
// DROPPED, a write parked on it included.
//
// NEUTER, run: drop the letGo arm, and TestAResponseBodyRecordedAfterCloseIsLetGoAtOnce reads the body open and its
// guest writer not told, where it wants both. That is the place #1401's CI run read in
// TestCloseEndsEveryServedTaskAndItsGoroutine, by chance, with forever parked in its write until Close's bound.
func (q *serveRequest) setBody(b *httpReqBody) {
	q.mu.Lock()
	q.body = b
	done, letGo := q.taskDone, q.letGo
	q.mu.Unlock()
	if done {
		b.taskEnded()
	}
	if letGo {
		closeServedBody(b, nil) // on ServeHTTP's path, not Close's, so no deadline (ADR 0139's named limit)
	}
}

// finish is one party's end: the second releases the instance, reused only if both were clean and the store is not
// locked. The host table is closed first, so an answer nobody took, or a request the call never moved, is destroyed
// while no task runs on the instance.
//
// **An unclean finish retires the instance at once** (ADR 0148), whichever party it is, so no new task enters an
// instance that will not be reused. At the default ceiling no new task could enter it anyway, its one place being this
// request's, so the rule is ADR 0137's there.
func (q *serveRequest) finish(clean bool) {
	q.mu.Lock()
	if q.parts == 0 {
		q.clean = true
	}
	q.parts++
	q.clean = q.clean && clean
	last, ok := q.parts == 2, q.clean
	q.mu.Unlock()
	if !clean {
		q.srv.retire(q.si)
	}
	if !last {
		return
	}
	underRunSlot(q.in.w.async, q.held.closeAll)
	q.srv.release(q.si, ok && q.in.w.lock.trap() == nil)
}

// underRunSlot runs f holding the instance's run slot, deliverHTTP's discipline without asyncHandles.mu, for a store a
// destructor makes, which takes that lock itself. Close's stop abandons the wait, and then f does not run.
func underRunSlot(h *asyncHandles, f func()) {
	if h.agentsRunFree {
		f()
		return
	}
	ch := &runChain{}
	if !h.acquireRun(ch, nil, h.producerStop) {
		return
	}
	defer h.releaseRunFor(ch)
	f()
}

// closing reports whether Close has begun.
func (s *HTTPServer) closing() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// ServeHTTP serves one request: it mints the request, starts the call, and answers at the guest's task.return with
// the response's head, then its body, flushed as it goes, then its trailers (ADR 0137). Then it drains what is left of
// the request's body where net/http will not (drainUnread, ADR 0149).
//
// **The drain is deferred first, so it runs last**: after the body's finish and its leaving the instance's registry,
// so it is the connection's act and never the instance's. Every path that answered arms it, the page included. A
// client gone before the answer, which has nothing left to read, does not, and nor do trailers resolved as an error,
// whose abort cuts the connection. **Nor does a server that is closing drain anything**, so a Close is not held by a
// client that holds its body open.
//
// NEUTER, run (2026-12-01, darwin/arm64): drop the closing test, and TestNoBodyIsDrainedOnceTheServerIsClosing fails
// both gate states, "the server did not close the connection within 1m0s, with Close done and the client holding 990
// bytes of its declared body": /cancel's task ended at Close's cancel, and its ServeHTTP drained a body its client held.
func (s *HTTPServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body *httpIncoming // nil where none was made
	drain := false
	defer func() {
		if drain && !s.closing() {
			drainUnread(r, body)
		}
	}()
	if s.export == "" {
		writeServePage(w)
		drain = true
		return
	}
	si, err := s.take()
	if err != nil {
		writeServePage(w)
		drain = true
		return
	}
	in := si.in
	rc := http.NewResponseController(w)
	// **Full duplex** (ADR 0137): Go's HTTP/1 server otherwise makes the request body unreadable once the response's
	// head has gone, and a guest that answers first and reads after (p3serve's echo and concurrent rows) needs it. An
	// HTTP/2 request is full duplex already, and answers ErrNotSupported.
	//
	// NEUTER, run: skip it, and TestP3ServeMatchesWasmtime's concurrent row fails at its place: the first held
	// request's response head never arrives within the guard, its handler having answered while its body is open.
	_ = rc.EnableFullDuplex() //nolint:errcheck // HTTP/2's ErrNotSupported: full duplex there already
	body = &httpIncoming{body: r.Body, trailer: r.Trailer, rc: rc}
	res := in.w.hostRes
	res.http.addIncoming(body)
	defer res.http.dropIncoming(body)
	defer body.finish()

	q := &serveRequest{
		srv: s, in: in, si: si, held: newHostTable(), incoming: body, answer: make(chan struct{}),
		ended: make(chan struct{}),
	}
	req := incomingRequest(in.w.async, res.http, r, body)
	idx := q.held.mint(httpRequestResource, req)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		q.held.closeAll()
		si.awake.Add(-1) // admitted, and its task never started
		s.release(si, false)
		writeServePage(w)
		drain = true
		return
	}
	s.reqs[q] = struct{}{}
	s.mu.Unlock()
	go q.run(canon.Own(httpRequestResource.rt, uint32(idx)))

	select {
	case <-q.answer:
	case <-q.ended:
		// The task ended without answering: it trapped, exited with no task.return, or Close ended it.
		select {
		case <-q.answer: // answered, and then ended before this select saw the answer
		default:
			writeServePage(w)
			q.finish(true)
			drain = true
			return
		}
	case <-r.Context().Done():
		// The client went away before the answer (p3serve's stall and sleep rows): the task runs on, and its answer is
		// let go when it arrives.
		q.abandon()
		q.finish(false)
		return
	}
	whole, abort := s.respond(w, r, rc, q, q.takeResult())
	q.finish(whole)
	if abort {
		// Trailers resolved as an error: the connection closes before the body ends (p3serve's trailers-err row),
		// which the abort sentinel makes net/http do.
		//
		// NEUTER, run: return without the panic, and TestP3ServeMatchesWasmtime's trailers-err row reads "the response
		// ended" where wasmtime closes the connection first.
		panic(http.ErrAbortHandler)
	}
	drain = true
}

// serveDrainMax is how much of a request body left unread drainUnread reads before the connection closes:
// net/http's maxPostHandlerReadBytes, the bound past which net/http gives up a body its handler left (ADR 0149).
const serveDrainMax = 256 << 10

// drainUnread reads what is left of the body of a request ServeHTTP has answered, and discards it, so the
// connection's close is not a reset (ADR 0149, #1445). net/http drains every request body a handler leaves unread, up
// to its bound and after the response's end (finishRequest), **except a declared-length body on a connection that
// closes after the reply**: `(*body).Close` reads nothing there, and a close over unread bytes is a reset, at which
// Windows discards what the client has not yet read of the response. C4's client sends exactly that body, and read
// /proxy-post's 500 without its body, and once without its chunked end. So that body is drained here, as net/http
// drains any other: at most serveDrainMax+1 bytes, past which the rest stays unread and the close resets, as
// net/http's does past its bound. b is the body's reader, nil where none was made; a read deadline left in the past on
// the connection is lifted first (liftCut).
//
// **It runs once ServeHTTP's party has finished** (serveRequest.finish), so neither its outcome nor its duration
// reaches the instance: an unread body is not an unclean end, ADR 0148's retire rule is untouched, and the instance
// can serve its next request while this connection drains. **An instance closed at that finish does not end it**:
// the instance's stop aborts the bodies it still holds (hostHTTP.stop), this one included when ServeHTTP's finish is
// the second, as for a task that trapped before its answer, and that abort is the instance's, not the connection's.
//
// **Its cost, named** (ADR 0149): this drain comes before net/http writes a chunked response's terminator, where
// net/http's own comes after it. So a client that sends the rest of a declared body only once it has read the
// response's end waits for the drain, until it goes or the embedder's server closes the connection; every other body
// is left to net/http for that reason.
//
// NEUTER, run (2026-12-01, darwin/arm64), each alone:
//   - drain nothing, and TestAnUnreadBodyOnAClosingConnectionIsDrainedSoItEndsCleanly fails 6 of 6, both gate states:
//     /proxy-post's 225 bytes, /hello's 182 and /trap's 361, each its whole response, "ending in a reset" where it
//     wants EOF. Both arms of TestADrainLiftsTheDeadlineThatEndedAReadInFlight fail the same way. On the engine before
//     this repair the first witness failed 200 of 200, plain and under -race;
//   - drain without the bound (io.Copy), and TestADrainStopsAtNetHTTPsBound fails both gate states, "the server did not
//     close the connection within 1m0s" with 300 KiB of a declared 2 MiB sent and the rest held;
//   - drain every body (option (a′): the two conditions dropped), and TestNetHTTPsOwnDrainIsLeftAfterTheResponsesEnd
//     fails 4 of 4, its keep-alive and closing-chunked rows in both gate states: each read /hello's body and not its
//     end, an i/o timeout at the client's guard, the drain waiting on a body sent only after that end. The first witness
//     passes under it.
func drainUnread(r *http.Request, b *httpIncoming) {
	if !r.Close || r.ContentLength <= 0 {
		return // a keep-alive or a chunked body: net/http's to drain, after the response's end
	}
	if b != nil {
		b.liftCut()
	}
	_, _ = io.CopyN(io.Discard, r.Body, serveDrainMax+1) //nolint:errcheck // past the bound, or a client gone, the close is what ends it
}

// respond writes an answer: the page for err(code) or a response this host cannot send, and otherwise the response.
// It reports whether the response was sent whole, and whether its trailers failed, so the connection must be cut.
func (s *HTTPServer) respond(w http.ResponseWriter, r *http.Request, rc *http.ResponseController, q *serveRequest,
	result []canon.Value,
) (whole, abort bool) {
	if len(result) != 1 {
		writeServePage(w)
		return false, false
	}
	c, payload, ok := result[0].Case()
	if !ok || c != "ok" || payload == nil {
		// err(error-code): wasmtime logs the code on its stderr and sends only the page; a handler has no log.
		writeServePage(w)
		return true, false
	}
	idx, ok := payload.OwnHandle()
	if !ok {
		writeServePage(w)
		return false, false
	}
	resp, err := takeAs[*httpResponse](q.held, httpResponseResource, int32(idx))
	if err != nil {
		writeServePage(w)
		return false, false
	}
	h := resp.h
	h.mu.Lock()
	gb := resp.body
	resp.body = httpGuestBody{}
	produced := resp.host != nil || (gb.contents != nil && gb.contents.conn != nil && gb.contents.conn.producer != nil)
	h.mu.Unlock()
	if produced {
		// A body the host produces, a send's response or an incoming request's body handed back: a host-to-host copy,
		// which is E2-in-c's (#1386). Nothing of it is sent.
		destroyServed(resp, gb)
		writeServePage(w)
		return false, false
	}

	resp.mu.Lock()
	status, hdrs := resp.status, resp.headers
	resp.mu.Unlock()
	head := w.Header()
	for _, g := range hdrs.entries() {
		vs := make([]string, len(g.values))
		for i, v := range g.values {
			vs[i] = string(v)
		}
		head[http.CanonicalHeaderKey(g.name)] = vs
	}
	declared := declaredLength(head)
	w.WriteHeader(int(status))
	// The head leaves at the answer, whatever body follows (p3serve's late and concurrent rows). A client gone is seen
	// at the body's first write, so the flush's error is not read here.
	_ = rc.Flush()

	b := &httpReqBody{h: h, reg: resp.reg, reader: gb.contents, trailers: gb.trailers}
	res := q.in.w.hostRes
	h.mu.Lock()
	if h.hostIO == nil {
		h.hostIO = sync.NewCond(h.mu)
	}
	// A body being read is a waker for the park bound, for as long as the host reads it: a guest parked on its body's
	// write is woken by the host's next read, however long a slow client takes.
	h.httpPending += 2 // one for the read, one for the delivery below, which lowers its own
	h.mu.Unlock()
	q.setBody(b)
	var setupErr error
	deliverHTTP(h, func() {
		if b.reader == nil {
			b.closing = true // contents none: an empty body
		} else if err := b.setupLocked(resp.caller); err != nil {
			setupErr = err
			b.stopping = true
		}
		take := func(tc *interp.CanonCaller, ptr uint32) error {
			label, f, lerr := liftTrailersValue(tc, res, ptr)
			if lerr != nil {
				return lerr
			}
			b.tSet, b.tErr, b.tFields = true, label, f
			h.hostIO.Broadcast()
			return nil
		}
		if err := armHostTakeLocked(b.trailers, take); err != nil {
			setupErr = err
			b.stopping = true
		}
		h.hostIO.Broadcast()
	})
	whole, label := s.copyBody(w, r, rc, b, declared)
	h.mu.Lock()
	h.httpPending--
	h.mu.Unlock()
	closeServedBody(b, nil)
	// The transmission future (response.new's): ok for a response sent whole, the trailers' own code for one they
	// failed, connection-terminated otherwise. **ok is wasmtime's reading** for a body read whole, fixed-length or
	// chunked, whether its client closes or stays (p3serve's sent-* rows, #1434). **The two codes are Burroughs' own**:
	// wasmtime 49.0.3 resolved ok for a body its client cut part way and for trailers resolved as an error too, each
	// read by a scratch driver and neither in the reading (ADR 0137's postscript of 2026-11-29), so each is a named
	// divergence, kept because a response that did not arrive whole was not delivered.
	//
	// **The delivery reads its own copies** (grave #1920). `whole` is respond's named result, which the return below
	// writes, and the delivery may run after that return: queued in `hostStores` while the instance is in a host call,
	// and applied on its agent's goroutine at `leaveHost`. Captured by reference, a whole response's future read the
	// return's `false` when setup had failed, and `-race` reported the pair on main's macOS leg.
	sent, sentWhole, sentLabel := resp.sent, whole, label
	h.mu.Lock()
	h.httpPending++
	h.mu.Unlock()
	if hook := beforeTransmitDelivery.Load(); hook != nil {
		(*hook)(h)
	}
	deliverHTTP(h, func() {
		switch {
		case sentWhole:
			resolveTransmitLocked(sent, httpResultOK(nil, nil))
		case sentLabel != "":
			resolveTransmitLocked(sent, httpResultErr(nil, sentLabel))
		default:
			resolveTransmitLocked(sent, httpResultErr(nil, "connection-terminated"))
		}
	})
	// setupErr is written by the setup delivery above, under h.mu, so it is read under h.mu too (#1920).
	h.mu.Lock()
	setupFailed := setupErr != nil
	h.mu.Unlock()
	return whole && !setupFailed, label != ""
}

// beforeTransmitDelivery is a test seam, nil outside tests. respond calls it on its own goroutine just before it
// delivers the transmission future's value, with the instance's handles, so a witness can hold the instance's host
// window open and make that delivery queue (TestATransmissionQueuedPastRespondsReturnReadsItsOwnCopy). Atomic,
// because a goroutine left from an earlier test may read it.
var beforeTransmitDelivery atomic.Pointer[func(h *asyncHandles)]

// closeServedBody lets the guest's body go once the host has stopped reading it: httpReqBody.Close for a stream, and
// for contents none only the trailers future's reader, if its value was never taken. `until` ends the delivery's wait
// for the run slot (deliverHTTPUntil): Close's deadline, or nil for never.
func closeServedBody(b *httpReqBody, until <-chan struct{}) {
	if b.reader != nil {
		b.closeUntil(until)
		return
	}
	h := b.h
	h.mu.Lock()
	if b.closed {
		h.mu.Unlock()
		return
	}
	b.closed = true
	if h.hostIO != nil {
		h.hostIO.Broadcast()
	}
	taken := b.tSet
	if !taken {
		h.httpPending++
	}
	h.mu.Unlock()
	if !taken {
		deliverHTTPUntil(h, func() { hostDropFutureReaderLocked(b.trailers) }, until)
	}
}

// servedBodyBufs are copyBody's buffers, one taken for each response it copies and given back when it returns (ADR
// 0144). It made one for every response: 64 KiB, about a sixth of a wit-bindgen guest's hello request's bytes and an
// eighth of a Go guest's. **Nothing keeps a buffer past copyBody**: httpReqBody.Read copies into it, and
// ResponseWriter.Write is an io.Writer, which keeps nothing it is given. A pool and not a buffer per pool instance,
// because a body can still be copied after its task has exited (taskGone, ADR 0137), while its instance serves the next
// request. The size is httpBodyBufCap's, as it was, so a body is read, written and flushed as it was.
//
// NEUTER, run (2026-11-30, darwin/arm64): make the buffer for each response again, and
// TestAServedBodysBufferIsNotMadePerResponse reads 67859 bytes a response on average, where it wants under 32768.
var servedBodyBufs = sync.Pool{New: func() any { return new([httpBodyBufCap]byte) }}

// copyBody copies the guest's body to the writer, flushing after every Read, and then writes its trailers, only for
// a request whose TE names trailers (hyper's rule, p3serve's trailers and trailers-te rows). It reports whether the
// body was sent whole, and the code of trailers resolved as an error. declared is the length the response's head
// declares (declaredLength), or -1.
func (s *HTTPServer) copyBody(w http.ResponseWriter, r *http.Request, rc *http.ResponseController, b *httpReqBody,
	declared int64,
) (whole bool, label string) {
	// A client gone while the guest writes nothing is told by the request's context, which aborts the Read.
	//
	// **Only until the last byte a fixed-length response declares is written** (#1434, ADR 0137's postscript of
	// 2026-11-29). From that Write on the response is whole on the wire, and a client that has read it may go at once,
	// as one that sent `Connection: close` does. So the abort is stopped before that Write, and the body is read on to
	// the guest's own end and its trailers taken, as for a client that stays, which is what wasmtime 49.0.3 does in
	// both cases (p3serve's sent-fixed and sent-fixed-held rows). Left armed, the departure raced the guest's end, and
	// a response whose every byte was written resolved its transmission future err(connection-terminated) and closed
	// its instance. A departure before the stop has started the abort already, so the body is cut, ADR 0137's rule for
	// a client gone mid-body; so is a failed Write, or a failed Flush of the last bytes, which is the client gone
	// before they left. **An empty fixed-length body is whole at its head**, which respond has flushed already, so its
	// client may have gone before this runs, and no abort is armed for it at all: one armed on a context already done
	// starts at once.
	//
	// NEUTER, run: drop the stop at the declared length, and
	// TestAFixedLengthResponseReadWholeIsDeliveredAndItsInstanceReused fails 10 of 10 (5 counts, both cm-threads
	// states), each at sent-fixed's first request: its future "resolved err ErrorCode::ConnectionTerminated" and its
	// instance closed, where it wants ok and the instance idle. TestP3ServeMatchesWasmtime's sent-fixed row fails 9 of
	// 10 the same way, where wasmtime reads ok, and passed once, one drive having lost the race: the first witness's
	// repetition is what makes it this neuter's place. TestAFixedLengthResponseItsClientCutsIsNotDelivered passes under
	// it, as it should: its client goes before the declared length is reached, so no stop is made for it. Arm the
	// abort for an empty body too, and the first witness fails 10 of 10 at sent-empty's first request, and
	// TestP3ServeMatchesWasmtime's sent-empty row 10 of 10, the same way.
	//
	// **The rule is read from the stop, not left to the abort's pace** (grave #1457; ADR 0148's postscript, macOS run
	// 46560552625): a stop that finds the abort started is a departure (departed), and the body is cut at the guest's end, where a body
	// with no length is stopped and a fixed-length body's stop, made before its last bytes, is read. The abort is the
	// context's own goroutine, and a guest that ends once its client has gone, as p3hold's /stream does when its signal's
	// read fails, could have its last bytes read and its end reached before that goroutine set the stop the Read checks:
	// the body then read whole, and the task beside it ended clean, so its instance was neither retired nor closed.
	//
	// NEUTER, run (2026-11-30, darwin/arm64): ignore departed at the guest's end, and
	// TestADepartureTheAbortHasNotReachedCutsTheBody fails 6 of 6, both gate states: "the first /stream's client went
	// before its body's end and the pool holds instance 1: 1 task(s), all parked, not retired".
	stopAbort := func() bool { return true }
	if declared != 0 {
		stopAbort = context.AfterFunc(r.Context(), func() {
			if f := s.departed; f != nil {
				f()
			}
			b.abort()
		})
	}
	departed, stopped := false, false
	stop := func() {
		if !stopped {
			stopped, departed = true, !stopAbort()
		}
	}
	defer stop()
	var written int64
	bp, ok := servedBodyBufs.Get().(*[httpBodyBufCap]byte)
	if !ok {
		bp = new([httpBodyBufCap]byte) // unreachable: the pool's New makes nothing else, and nothing else is Put
	}
	defer servedBodyBufs.Put(bp)
	buf := bp[:]
	for {
		n, err := b.Read(buf)
		if n > 0 {
			last := declared >= 0 && written+int64(n) >= declared
			if last {
				stop()
			}
			if _, werr := w.Write(buf[:n]); werr != nil {
				return false, "" // the client went away: the reader is dropped by closeServedBody (forever)
			}
			written += int64(n)
			// A failed flush is the next write's, except for the last bytes a length declares, which no write follows.
			// ErrNotSupported is a writer that cannot flush, whose bytes leave as it writes them.
			//
			// NEUTER, run: drop this check, and TestTheLastDeclaredBytesAreCutWhenTheirFlushFails reads the body whole.
			if ferr := rc.Flush(); ferr != nil && last && !errors.Is(ferr, http.ErrNotSupported) {
				return false, ""
			}
		}
		if err == nil {
			continue
		}
		var ce *httpCodeError
		switch {
		case errors.Is(err, io.EOF):
			stop()
			if departed {
				return false, "" // the client went before the end: cut, as the abort would have
			}
			// NEUTER, run: write the trailers whatever the TE, and TestP3ServeMatchesWasmtime's trailers row reads
			// x-echo=tail and x-sum=10 where wasmtime, with no TE: trailers, sent neither.
			if acceptsTrailers(r) {
				writeTrailers(w, b)
			}
			return true, ""
		case errors.As(err, &ce):
			return false, ce.label
		default:
			return false, ""
		}
	}
}

// declaredLength is the body length a response's head declares, read as net/http's WriteHeader reads it: the first
// Content-Length, a base-10 integer of at least 0, or -1 for none or for one net/http drops as invalid.
func declaredLength(h http.Header) int64 {
	cl := h.Get("Content-Length")
	if cl == "" {
		return -1
	}
	v, err := strconv.ParseInt(cl, 10, 64)
	if err != nil || v < 0 {
		return -1
	}
	return v
}

// acceptsTrailers reports whether the request's TE names trailers.
func acceptsTrailers(r *http.Request) bool {
	for _, v := range r.Header.Values("Te") {
		for _, t := range strings.Split(v, ",") {
			if name, _, _ := strings.Cut(strings.TrimSpace(t), ";"); strings.EqualFold(strings.TrimSpace(name), "trailers") {
				return true
			}
		}
	}
	return false
}

// writeTrailers sets the guest's trailers on the writer, after the body, under net/http's TrailerPrefix, so each is
// sent whether or not the guest declared it in a trailer header.
func writeTrailers(w http.ResponseWriter, b *httpReqBody) {
	b.h.mu.Lock()
	f := b.tFields
	b.h.mu.Unlock()
	if f == nil {
		return
	}
	head := w.Header()
	for _, g := range f.entries() {
		vs := make([]string, len(g.values))
		for i, v := range g.values {
			vs[i] = string(v)
		}
		head[http.TrailerPrefix+g.name] = vs
	}
}

// destroyServed lets go of a response this host will not send: its body's ends, as its destructor would, under the
// run slot, since the guest's task may still be running.
func destroyServed(resp *httpResponse, gb httpGuestBody) {
	resp.h.mu.Lock()
	resp.body = gb
	resp.h.mu.Unlock()
	underRunSlot(resp.h, func() {
		_ = destroyHTTPResponse(resp) //nolint:errcheck // a *httpResponse's destructor returns no error
	})
}

// incomingRequest is a request being served as a `request` object (ADR 0137): its method, its target's path and query,
// a scheme and an authority only for an absolute-form target, its headers lowercased, sorted, immutable and without
// the names `fields` forbids, and the host's body.
func incomingRequest(h *asyncHandles, reg *hostHTTP, r *http.Request, body *httpIncoming) *httpRequest {
	method := httpCase{label: "other", other: r.Method}
	if l, ok := httpStandardMethods[r.Method]; ok {
		method = httpCase{label: l}
	}
	pq := r.URL.RequestURI()
	req := &httpRequest{method: method, path: &pq, headers: incomingFields(r), h: h, reg: reg, incoming: body}
	if r.URL.Scheme != "" {
		switch strings.ToLower(r.URL.Scheme) {
		case "http":
			req.scheme = &httpCase{label: "HTTP"}
		case "https":
			req.scheme = &httpCase{label: "HTTPS"}
		default:
			req.scheme = &httpCase{label: "other", other: r.URL.Scheme}
		}
	}
	// NEUTER, run: drop the authority, and TestP3ServeMatchesWasmtime's target-absolute row reads authority None where
	// wasmtime reads Some("p3serve.test"). The target row passes under it: an origin-form target carries none.
	if r.URL.Host != "" {
		a := r.URL.Host
		req.authority = &a
	}
	return req
}

// incomingFields is a request's headers as wasmtime 49.0.3 hands them to a guest (p3serve's dump rows): lowercased
// and immutable, with the eight forbidden names dropped and a `trailer` header, which net/http moves into
// Request.Trailer, put back from the declared keys.
func incomingFields(r *http.Request) *httpFields {
	hdr := make(map[string][]string, len(r.Header)+1)
	for k, vs := range r.Header {
		// NEUTER, run: keep the forbidden names, and TestP3ServeMatchesWasmtime's dump row reads connection,
		// keep-alive and proxy-authorization among the guest's headers, which wasmtime drops.
		if httpForbiddenFields[strings.ToLower(k)] {
			continue
		}
		hdr[k] = vs
	}
	if len(r.Trailer) > 0 {
		keys := make([]string, 0, len(r.Trailer))
		for k := range r.Trailer {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		hdr["Trailer"] = []string{strings.Join(keys, ", ")}
	}
	return fieldsOfHeader(hdr)
}

// httpIncoming is the body of a request being served: the request's Body and Trailer, read by the producer's
// goroutine, and the controller whose read deadline ends a Read in flight. Every field but the three read-only ones
// is guarded by mu.
type httpIncoming struct {
	body    io.Reader
	trailer http.Header // filled by net/http before Read returns the end
	rc      *http.ResponseController

	mu       sync.Mutex
	closed   bool            // ServeHTTP is returning: no Read touches the body after it
	aborted  bool            // Close has let the body go: a Read in flight was ended, and none starts after it
	cut      bool            // a read deadline in the past ended a Read in flight (finish, abort), which liftCut lifts
	reading  bool            // a Read is in flight
	idle     chan struct{}   // closed when the Read in flight returns
	producer *streamProducer // the body's producer, once consume-body has made it
}

var errIncomingClosed = errors.New("component: wasi:http: the request being served has been answered")

// Read is the producer's read of the request body (ADR 0122's site). After Close's abort it reads nothing and fails, as
// a Read the abort ended in flight fails, so a guest is told the same end whichever it was: HTTP-protocol-error, the
// producer's mapping of any failed Read.
//
// NEUTER, run: drop the aborted arm, and TestARequestBodyReadAfterCloseIsRefused reads the body and returns io.EOF,
// where it wants no read and errServeClosed: a held body would have blocked that Read until its client went away. The
// stream's own end (endIncoming) is a delivery, so a read the guest issues before it lands would otherwise start a
// Read that only ServeHTTP's return ends, and a ServeHTTP held in a Write does not return.
func (b *httpIncoming) Read(p []byte) (int, error) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return 0, errIncomingClosed
	}
	if b.aborted {
		b.mu.Unlock()
		return 0, errServeClosed
	}
	b.reading, b.idle = true, make(chan struct{})
	b.mu.Unlock()
	n, err := b.body.Read(p)
	b.mu.Lock()
	b.reading = false
	idle := b.idle
	b.mu.Unlock()
	close(idle) // after the unlock (§4 B-MM-3): finish waits on it only for a Read it saw in flight
	return n, err
}

// abort is Close's let-go of the request body (abortBodies): it ends a Read in flight by a read deadline in the past,
// refuses every Read after it, and ends the body's stream itself (endIncoming), so the guest is told the body's end
// whatever it is doing, reading or not. The first two are under mu, so it never touches the controller after finish,
// and so a Read either is in flight when it runs or starts after it and finds it. `until` is Close's deadline, which
// ends the delivery's wait for the run slot (ADR 0139). The deadline is recorded (cut), as finish's is, since it stays
// on the connection after the Read it ended; an instance's stop aborts the bodies it holds too (hostHTTP.stop).
//
// NEUTER, run (2026-12-01, darwin/arm64): set the deadline without recording it, and
// TestADrainLiftsTheDeadlineThatEndedAReadInFlight's by=abort arm fails 5 of 5, its connection "ended in a reset" where
// the drain reads the body and the close is a FIN; its by=finish arm passes 5 of 5. That witness's premise was first
// read from the cut record itself, and under this neuter it failed there ("abort ended no Read") rather than at the
// reset, so it now reads the Read's own error.
func (b *httpIncoming) abort(until <-chan struct{}) {
	b.mu.Lock()
	b.aborted = true
	if !b.closed && b.reading {
		// A controller that cannot is HTTP/2's, whose body closes at the return.
		b.cut = b.rc.SetReadDeadline(time.Unix(1, 0)) == nil
	}
	p := b.producer
	b.mu.Unlock()
	endIncoming(p, until)
}

// endIncoming ends a request body's stream at Close's let-go, by a delivery under ADR 0101's discipline, since the end
// may complete a guest's read of the trailers future, which writes its memory. **The let-go cannot rest on a Read**: a
// producer Reads only while its guest has a read pending (ADR 0122), so a guest that has stopped reading its body and
// awaits that body's trailers, as p3serve's echo does once its response's write is told DROPPED, has no Read for the
// deadline to end, and would wait for a future only this host can resolve. nil, a body not consumed yet, has nothing
// to end here: consumeLocked ends it when it is made.
//
// NEUTER, run: skip this call in abort, and TestCloseEndsATaskAwaitingTheTrailersOfABodyItStoppedReading's Close
// reaches its bound with the echo parked in awaitEvent, its write told DROPPED and its trailers never resolved, and its
// ServeHTTP held in a Write.
func endIncoming(p *streamProducer, until <-chan struct{}) {
	if p == nil {
		return
	}
	h := p.h
	h.mu.Lock()
	if p.done {
		h.mu.Unlock()
		return
	}
	h.httpPending++
	h.mu.Unlock()
	deliverHTTPUntil(h, func() { endIncomingLocked(p) }, until)
}

// endIncomingLocked finishes the stream now, as a failed Read would: its future err(HTTP-protocol-error), the code a
// Read the abort ended in flight gives, unless the source had already ended with nothing left undelivered; what was
// read and not delivered dropped; and the writer dropped, so a pending read is told DROPPED. A Read still in flight is
// discarded at its delivery, which finds the producer done. The caller holds p.h.mu and the run slot.
func endIncomingLocked(p *streamProducer) {
	if p.done {
		return
	}
	if p.final == nil || p.queuedLocked() {
		v := p.mapErr(errServeClosed)
		p.final = &v
	}
	p.dropQueueLocked()
	p.finishLocked()
}

// finish is ServeHTTP's last act on the body for the guest: net/http forbids a Read after the handler returns, so none
// starts after this, and one in flight is ended by a read deadline in the past and waited out. That deadline stays on
// the connection, and is recorded (cut) so a drain lifts it (liftCut, ADR 0149).
func (b *httpIncoming) finish() {
	b.mu.Lock()
	b.closed = true
	reading, idle := b.reading, b.idle
	ended := reading && b.rc.SetReadDeadline(time.Unix(1, 0)) == nil
	b.cut = b.cut || ended
	b.mu.Unlock()
	if ended {
		<-idle
	}
}

// liftCut lifts a read deadline finish or abort left in the past on the connection to end a Read in flight, once
// finish has run, so drainUnread's read is not refused by it. A ResponseController cannot read the deadline it
// replaces, so the lift sets none, and an embedder's Server.ReadTimeout does not bound a drain after a cut Read (ADR
// 0149's named limit).
//
// NEUTER, run (2026-12-01, darwin/arm64): lift nothing, and both arms of
// TestADrainLiftsTheDeadlineThatEndedAReadInFlight fail 5 of 5, by=finish and by=abort: the drain's first read is
// refused by the deadline, and the connection "ended in a reset" where it wants a FIN.
func (b *httpIncoming) liftCut() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cut {
		_ = b.rc.SetReadDeadline(time.Time{}) //nolint:errcheck // a controller that cannot is HTTP/2's, which is never drained
	}
}

// consumeLocked is request.consume-body of a request being served: ADR 0122's producer over its body, whose future is
// the trailers, `ok(some(trailers))` at the end, the trailers minted as an immutable own at that delivery, or
// `ok(none)`; `err(HTTP-protocol-error)` for a Read that fails, the one code p3serve's stall row reads; and `ok(none)` at
// the reader's drop. `res` is read at once and its value dropped, as for a send's response. The caller holds
// asyncHandles.mu.
func (b *httpIncoming) consumeLocked(h *asyncHandles, res *hostResources, resEnd *readableFutureEnd) (si, ti int, err error) {
	opt := canon.OptionType(fieldsOwnT())
	none := optionValue(fieldsOwnT(), nil)
	p := &streamProducer{
		h:     h,
		src:   b,
		ok:    httpResultOK(&opt, &none),
		track: res.http.track,
		// NEUTER, run: answer internal-error, and TestP3ServeMatchesWasmtime's stall row reads its trailers "err
		// ErrorCode::InternalError" where wasmtime reads HttpProtocolError.
		mapErr: func(error) canon.Value { return httpResultErr(&opt, "HTTP-protocol-error") },
		atEnd:  func() canon.Value { return b.trailersValue(res) },
	}
	si, ti = p.mintLocked()
	// Recorded for Close's let-go (endIncoming), or, consumed after it, ended now: the ends were minted just now, so no
	// read of them is pending and the end writes no guest memory. mu is a leaf, so it is taken here under
	// asyncHandles.mu, and abort either finds the producer or has set aborted before this reads it.
	//
	// NEUTER, run: skip the end, and TestARequestBodyConsumedAfterCloseIsEndedAtOnce reads the stream not ended and no
	// trailers value, where it wants error(HTTP-protocol-error). No p3serve row reaches this arm.
	b.mu.Lock()
	b.producer = p
	aborted := b.aborted
	b.mu.Unlock()
	if aborted {
		endIncomingLocked(p)
	}
	err = armHostTakeLocked(resEnd, func(c *interp.CanonCaller, ptr uint32) error {
		_, lerr := liftTransmitValue(c, ptr)
		return lerr
	})
	return si, ti, err
}

// trailersValue is the trailers future's value at the end of the body: the request's trailers as an immutable own
// minted now, or none. Run under asyncHandles.mu and the run slot, by the delivery that saw the end.
func (b *httpIncoming) trailersValue(res *hostResources) canon.Value {
	opt := canon.OptionType(fieldsOwnT())
	sent := http.Header{}
	for k, vs := range b.trailer {
		if len(vs) > 0 {
			sent[k] = vs
		}
	}
	if len(sent) == 0 {
		none := optionValue(fieldsOwnT(), nil)
		return httpResultOK(&opt, &none)
	}
	handle := canon.Own(httpFieldsResource.rt, uint32(res.mint(httpFieldsResource, fieldsOfHeader(sent))))
	some := optionValue(fieldsOwnT(), &handle)
	return httpResultOK(&opt, &some)
}
