// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// ADR 0148's witnesses (#1429, E3): a served instance takes more than one task only up to a ceiling its embedder sets,
// admitted where every task is parked and counted to each task's exit. Each row runs with gate:cm-threads off and on,
// and waits only on places, each under p3serveGuard, a harness hang guard and never a measurement.

// cmThreadsStates is every row's two gate states.
var cmThreadsStates = []string{"0", "1"}

const (
	serveParkWasm = "testdata/servepark/servepark.wasm"
	// serveParkParked is the line servepark's first task writes to stderr just before it WAITs for its wake.
	serveParkParked = "servepark: the first task is parked"
)

// waitPlace waits, under the guard, until check reports the place reached. check also returns what the place is now,
// which the failure names, and whether the place can no longer be reached, which fails at once rather than at the
// guard: a request already placed on the wrong instance will not move.
func waitPlace(t *testing.T, what string, check func() (reached, lost bool, now string)) {
	t.Helper()
	guard := time.Now().Add(p3serveGuard) // a harness hang guard, not a measurement
	for {
		reached, lost, now := check()
		if reached {
			return
		}
		if lost {
			t.Fatalf("%s: lost, at %s", what, now)
		}
		if time.Now().After(guard) {
			t.Fatalf("%s: not reached within %s; the place is %s\n%s", what, p3serveGuard, now, servePlaces())
		}
		runtime.Gosched()
	}
}

// inService is the instances of a view that hold a task.
func inService(vs []servedView) []servedView {
	var out []servedView
	for _, v := range vs {
		if v.tasks > 0 {
			out = append(out, v)
		}
	}
	return out
}

// viewString names a view: each instance by the order it was made, its tasks, and whether they are all parked.
func viewString(vs []servedView) string {
	if len(vs) == 0 {
		return "no instance"
	}
	parts := make([]string, len(vs))
	for i, v := range vs {
		s := fmt.Sprintf("instance %d: %d task(s)", v.made, v.tasks)
		switch {
		case v.idle:
			s += ", idle"
		case v.parked:
			s += ", all parked"
		default:
			s += ", not all parked"
		}
		if v.retired {
			s += ", retired"
		}
		parts[i] = s
	}
	return strings.Join(parts, "; ")
}

// liveInstance is the servedInstance the pool made made-th, for a test door into its run slot.
func liveInstance(t *testing.T, srv *HTTPServer, made int) *servedInstance {
	t.Helper()
	srv.mu.Lock()
	defer srv.mu.Unlock()
	for _, si := range srv.live {
		if si.made == made {
			return si
		}
	}
	t.Fatalf("the pool holds no instance %d", made)
	return nil
}

// sent is a response a client reads in the background: its status line and the headers and body a row prints.
type sent struct {
	c   net.Conn
	out chan string
}

// send writes head on a connection of its own and reads the response in the background, printed by show.
func send(t *testing.T, a *serveArm, head string, show func(*http.Response, []byte, error) string) *sent {
	t.Helper()
	c, err := a.dial()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	if _, werr := io.WriteString(c, head); werr != nil {
		t.Fatal(werr)
	}
	s := &sent{c: c, out: make(chan string, 1)}
	go func() {
		resp, rerr := http.ReadResponse(bufio.NewReader(c), nil)
		if rerr != nil {
			s.out <- "no response: " + errClass(rerr)
			return
		}
		b, berr := io.ReadAll(resp.Body)
		resp.Body.Close()
		s.out <- show(resp, b, berr)
	}()
	return s
}

// read is the response, or the place it had not come by the guard.
func (s *sent) read(t *testing.T, what string) string {
	t.Helper()
	select {
	case got := <-s.out:
		return got
	case <-time.After(p3serveGuard): // a harness hang guard
		t.Fatalf("%s: no response within %s\n%s", what, p3serveGuard, servePlaces())
		return ""
	}
}

// readEnd names how a body read ended: ok, or errClass's name for its error.
func readEnd(err error) string {
	if err == nil {
		return "ok"
	}
	return errClass(err)
}

// showPark prints a servepark response: its status, the x-task it names, and its body's length.
func showPark(resp *http.Response, b []byte, err error) string {
	return fmt.Sprintf("%d %q, x-task %q, body %d bytes, %s", resp.StatusCode, resp.Status, resp.Header.Get("X-Task"),
		len(b), readEnd(err))
}

// sendPark is a GET of servepark.
func sendPark(t *testing.T, a *serveArm) *sent {
	t.Helper()
	return send(t, a, "GET / HTTP/1.1\r\nHost: servepark.test\r\n\r\n", showPark)
}

const (
	parkFirst  = `200 "200 OK", x-task "first", body 0 bytes, ok`
	parkSecond = `200 "200 OK", x-task "second", body 0 bytes, ok`
)

// servedReqs is how many requests the server holds whose task has not ended.
func servedReqs(srv *HTTPServer) int {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	return len(srv.reqs)
}

// waitParkedFirsts waits for the place where n of servepark's first tasks have said they are parked, and every
// instance in service has all its tasks parked.
func waitParkedFirsts(t *testing.T, a *burroughsServe, n int) {
	t.Helper()
	waitPlace(t, fmt.Sprintf("%d first task(s) parked", n), func() (bool, bool, string) {
		said := 0
		a.stderr.mu.Lock()
		for _, l := range a.stderr.lines {
			if strings.HasPrefix(l, serveParkParked) {
				said++
			}
		}
		a.stderr.mu.Unlock()
		vs := a.srv.views()
		all := len(inService(vs)) > 0
		for _, v := range inService(vs) {
			all = all && v.parked
		}
		return said == n && all, said > n, fmt.Sprintf("%d said parked; %s", said, viewString(vs))
	})
}

// TestAnInstanceTakingItsTurnTakesNoNewTask is ADR 0148's row 3, the turn rule, as a place, at ceiling 2. An instance
// whose one task is parked takes no new task while a test door holds one of the two slots a task holds while it runs:
//
//   - **the run slot**, as a task holds it while it executes (ADR 0101);
//   - **the entry slot**, as a callback holds it from its entry to its return, across a blocking wait inside it
//     (`exclusive_thread`), which is where p3svc's Go reactor waits for an outgoing request's answer.
//
// Either way the next request lands on a second instance. Released, the door leaves both instances parked, each with
// one first task, and the next request goes to the one most recently given a task (take's rule 1), whose first it
// wakes; the one after goes to the other. The predicate's third half, a task admitted and not yet parked, has no
// door a task can be held at with both slots free; TestTheParkedPredicateReadsAllThree reads it directly.
//
// NEUTER, run: take's parked predicate dropped (admit to any instance in service below the ceiling). Both arms fail at
// the second request's placement, both gate states: "instance 1: 2 task(s), not all parked", where each wants instance
// 2 with the request.
func TestAnInstanceTakingItsTurnTakesNoNewTask(t *testing.T) {
	for _, door := range []string{"run slot", "entry slot"} {
		for _, gate := range cmThreadsStates {
			t.Run("door="+door+"/cm-threads="+gate, func(t *testing.T) { turnRule(t, gate, door) })
		}
	}
}

// TestTheParkedPredicateReadsAllThree is the parked predicate asked directly (servedInstance.parked, ADR 0148), over
// every combination of its three inputs on an instance's own records: a task out of a park (awake, the first-park
// signal's count), the run slot held, and the entry slot held. It is parked only with all three clear. The first is
// the one no place in a served fixture can hold still while both slots are free: a task between its admission and its
// first entry, or between a park's end and its next take of the slot.
//
// NEUTER, run: each half dropped from parked alone. Each fails here on that input alone: "a task out of a park true,
// the run slot held false, the entry slot held false: parked true", and the run slot's and the entry slot's alike.
func TestTheParkedPredicateReadsAllThree(t *testing.T) {
	for _, awake := range []bool{false, true} {
		for _, run := range []bool{false, true} {
			for _, entry := range []bool{false, true} {
				h := newAsyncHandles()
				si := &servedInstance{in: &Instantiated{w: &walker{async: h}}, awake: &h.serveAwake}
				if awake {
					si.awake.Add(1)
				}
				if run {
					h.runSlot <- struct{}{}
				}
				if entry {
					h.entrySem <- struct{}{}
				}
				if got, want := si.parked(), !awake && !run && !entry; got != want {
					t.Errorf("a task out of a park %v, the run slot held %v, the entry slot held %v: parked %v; want %v",
						awake, run, entry, got, want)
				}
			}
		}
	}
}

// TestTheHeldPlaceCountsATaskThatHasEnded is heldPlace asked directly (#1461), over a pool's own records: one instance
// holding a hold, parked with its body Read in flight, and beside it a task that has ended and is not yet released,
// which the pool still counts and which neither holds a slot nor is out of a park. inServiceQuiet reads that instance
// quiet, and one body Read is in flight, which was F15's place; heldPlace reads it unsettled until the ended task is
// released.
//
// NEUTER, run (2026-12-01, darwin/arm64): heldPlace without the task count, and this fails: "an instance holding one
// hold and a task that has ended read as the place for one hold: instance 1: 2 task(s), all parked".
func TestTheHeldPlaceCountsATaskThatHasEnded(t *testing.T) {
	h := newAsyncHandles()
	in := &Instantiated{w: &walker{async: h}}
	si := &servedInstance{in: in, made: 1, tasks: 2, awake: &h.serveAwake}
	hold := &serveRequest{si: si, incoming: &httpIncoming{reading: true}}
	srv := &HTTPServer{live: map[*Instantiated]*servedInstance{in: si}, reqs: map[*serveRequest]struct{}{hold: {}}}
	if !inServiceQuiet(srv) || bodiesReading(srv) != 1 {
		t.Fatalf("the witness's premise: the instance quiet %v and %d body Read(s) in flight; want quiet and 1",
			inServiceQuiet(srv), bodiesReading(srv))
	}
	if ok, vs, _, _ := heldPlace(srv, 1); ok {
		t.Errorf("an instance holding one hold and a task that has ended read as the place for one hold: %s",
			viewString(vs))
	}
	srv.mu.Lock()
	si.tasks = 1 // the ended task released
	srv.mu.Unlock()
	if ok, vs, quiet, reading := heldPlace(srv, 1); !ok {
		t.Errorf("once the ended task was released the place for one hold read %s, quiet %v, %d body Read(s) in flight; "+
			"want it settled", viewString(vs), quiet, reading)
	}
}

// turnRule is one arm of TestAnInstanceTakingItsTurnTakesNoNewTask.
func turnRule(t *testing.T, gate, door string) {
	t.Helper()
	a := startServed(t, gate, servedFixture{wasm: serveParkWasm, ceiling: 2})
	r1 := sendPark(t, a.serveArm)
	waitParkedFirsts(t, a, 1)
	h := liveInstance(t, a.srv, 1).in.w.async
	var release func()
	if door == "run slot" {
		// The test door: instance 1's run slot, held as its task would hold it while it runs.
		slot := &runChain{}
		if !h.acquireRun(slot, nil, nil) {
			t.Fatal("the test door could not take instance 1's free run slot")
		}
		release = sync.OnceFunc(func() { h.releaseRunFor(slot) })
	} else {
		// The test door: instance 1's entry slot, held as a callback holds it across a blocking wait inside it.
		h.entrySem <- struct{}{}
		release = sync.OnceFunc(func() { <-h.entrySem })
	}
	t.Cleanup(release)

	r2 := sendPark(t, a.serveArm)
	waitPlace(t, "the second request admitted", func() (bool, bool, string) {
		return servedReqs(a.srv) == 2, false, viewString(a.srv.views())
	})
	if vs := a.srv.views(); len(vs) != 2 || vs[0].tasks != 1 || vs[1].tasks != 1 {
		t.Fatalf("door %s: a request sent while instance 1's one task was taking its turn was placed so: %s; want "+
			"instance 1 with its one task and instance 2 with the request", door, viewString(vs))
	}
	release()
	waitParkedFirsts(t, a, 2) // r1's and r2's

	// Rule 1: both instances are in service, below the ceiling and parked; instance 2 was given a task last.
	r3 := sendPark(t, a.serveArm)
	if got := r3.read(t, "the third request"); got != parkSecond {
		t.Fatalf("the third request read %s; want %s, the second task of instance 2", got, parkSecond)
	}
	if got := r2.read(t, "the second request"); got != parkFirst {
		t.Fatalf("the second request read %s; want %s, woken by the third", got, parkFirst)
	}
	// Answered is not exited: each holds its place until its task exits, and one parked in its trailers' write is a
	// parked task of an instance below its ceiling, given a task more recently than instance 1, so rule 1 would take
	// it (read under -race, where the fourth request became a first of instance 2). The place: instance 2 idle, and
	// instance 1 holding its one first, parked.
	waitPlace(t, "instance 2 idle beside instance 1's first", func() (bool, bool, string) {
		vs := a.srv.views()
		return len(vs) == 2 && vs[0].tasks == 1 && vs[0].parked && vs[1].idle, false, viewString(vs)
	})
	r4 := sendPark(t, a.serveArm)
	if got := r4.read(t, "the fourth request"); got != parkSecond {
		t.Fatalf("the fourth request read %s; want %s, the second task of instance 1", got, parkSecond)
	}
	if got := r1.read(t, "the first request"); got != parkFirst {
		t.Fatalf("the first request read %s; want %s, woken by the fourth", got, parkFirst)
	}
	waitNoneServing(t, a.srv)
	if vs := a.srv.views(); len(vs) != 2 || !vs[0].idle || !vs[1].idle {
		t.Fatalf("after every task ended the pool holds %s; want two instances, idle", viewString(vs))
	}
}

// TestTheParkBoundSeesTheNextRequest is ADR 0148's row 5: at ceiling 2, with the park bound shortened, servepark's
// first task parks on a wake only the next request's task delivers. Its instance is in service and below its ceiling,
// so the next request is a waker for the park (hostWaitPendingLocked's serveOpen term): the park outlives its bound,
// read at the bound itself, twice (liftParkBoundReached), and the first task is answered once the second request
// arrives and wakes it. Between the second's admission, which puts the instance at its ceiling, and its task's run,
// the waker is that task (the serveAwake term): Windows CI's -race run read the bound fire there, before the term,
// and TestTheParkBoundSeesAnAdmittedTaskThatHasNotRun holds that window open.
//
// NEUTER, run: the waker term dropped (hostWaitPendingLocked without serveOpen, and separately openLocked storing
// false). Under each, the first task ends with ErrLiftParkExpired at the 20 ms bound and is answered with the page,
// both gate states, and the second request, a first on a new instance since the first's is retired, reads the page
// too. Re-run (2026-11-30, darwin/arm64) with the serveAwake term in place, which a lone parked task does not count.
func TestTheParkBoundSeesTheNextRequest(t *testing.T) {
	for _, gate := range cmThreadsStates {
		t.Run("cm-threads="+gate, func(t *testing.T) {
			// Registered before the server, so they are undone after its Close, when no park reads them.
			prev := liftParkBound
			liftParkBound = 20 * time.Millisecond
			reached := make(chan struct{}, 1)
			liftParkBoundReached = func(bool) {
				select {
				case reached <- struct{}{}:
				default:
				}
			}
			t.Cleanup(func() { liftParkBound, liftParkBoundReached = prev, nil })
			a := startServed(t, gate, servedFixture{wasm: serveParkWasm, ceiling: 2})
			r1 := sendPark(t, a.serveArm)
			waitParkedFirsts(t, a, 1)
			q1 := servedSince(t, a.srv, map[*serveRequest]bool{})

			// The place: the first task's park has reached its bound twice, so it re-armed once, or its task has ended.
		bound:
			for range 2 {
				select {
				case <-reached:
				case <-q1.ended:
					break bound
				case <-time.After(p3serveGuard): // a harness hang guard
					t.Fatalf("the first task's park never reached its %s bound", liftParkBound)
				}
			}
			r2 := sendPark(t, a.serveArm)
			got1, got2 := r1.read(t, "the first request"), r2.read(t, "the second request")
			q1.mu.Lock()
			terr := q1.taskErr
			q1.mu.Unlock()
			if got1 != parkFirst || got2 != parkSecond {
				t.Fatalf("a first task parked past its bound in an open instance, then a second request:\n  first:  %s "+
					"(its task ended with %v)\n  second: %s\nwant:\n  first:  %s\n  second: %s", got1, terr, got2,
					parkFirst, parkSecond)
			}
			if vs := a.srv.views(); len(vs) != 1 {
				t.Fatalf("the two requests ran on %s; want one instance", viewString(vs))
			}
		})
	}
}

// TestTheParkBoundSeesAnAdmittedTaskThatHasNotRun is row 5 at the ceiling: servepark at ceiling 2, the park bound
// shortened, its first task parked on a wake only the second delivers, and the second request admitted to its
// instance, which is then at its ceiling, while a test door holds the instance's Thread table, so the second task
// cannot run yet. **The admitted task is a waker for the first's park** (hostWaitPendingLocked's serveAwake term): it
// is out of a park, and its execution is what will resolve it. So the first's park outlives its bound, read at the
// bound itself twice with the second held, and once the door is released both are answered.
//
// This is the window Windows CI's -race run of row 5 read naturally, and a ring recorder read on darwin/arm64 under
// this door: the second request admitted, the instance at its ceiling and so closed (serveOpen false), and its task not
// yet run when the first's bound fired, which then counted no waker and expired.
//
// NEUTER, run (2026-11-30, darwin/arm64): hostWaitPendingLocked without the serveAwake term, and this witness fails
// at its first decision, "the first task's park expired at its 20ms bound with the second request admitted to its
// instance and not yet run", both gate states; row 5 passes beside it, since its door does not hold the window open.
//
// **The door is taken only once the first's park has decided at its bound once** (#1473). That decision reads the
// door's premise, that the park is armed at the shortened bound and deciding, which the guest's line and the parked
// predicate do not read. awaitEvent tells a park's start, where the predicate reads it parked, and then reads the
// Thread table twice (the task's owner and its fault channel) before its loop. A door taken between the two holds the
// park short of its first select, where its bound never decides: macOS CI read that once, as "decided nothing at its
// 20ms bound within 1m0s". A decision is made only in the loop, past both reads. Each hang guard names the first
// task's place (firstPlace).
//
// NEUTER, run (2026-12-04, darwin/arm64): the re-arm before the door dropped, with a 5 ms sleep (never committed)
// between awaitEvent's start and its first read of the Thread table, to widen the gap CI's run fell into. This witness
// fails at its hang guard 4 of 4 (both gate states, -cpu 1,2): "the first task's park decided nothing at its 20ms
// bound within 1m0s, with the second request admitted and held: the instance's table lock (asyncHandles.mu) free; the
// first task reads parked (1 of the instance's tasks awake, 1 of them held), so its park is held short of its bound's
// decision by something this witness does not read". A goroutine dump puts the first task in threadTable.get, called
// from awaitEvent, behind the door. With the re-arm in place and the same sleep it passes 200 of 200, and the witness
// as it stood before failed 4 of 4 under the sleep, with CI's own line.
func TestTheParkBoundSeesAnAdmittedTaskThatHasNotRun(t *testing.T) {
	for _, gate := range cmThreadsStates {
		t.Run("cm-threads="+gate, func(t *testing.T) {
			prev := liftParkBound
			liftParkBound = 20 * time.Millisecond
			// Each decision at the bound: a re-arm, or an expiry, which is this witness's failure.
			rearmed, expired := make(chan struct{}, 1), make(chan struct{})
			expire := sync.OnceFunc(func() { close(expired) })
			liftParkBoundReached = func(kept bool) {
				if !kept {
					expire()
					return
				}
				select {
				case rearmed <- struct{}{}:
				default:
				}
			}
			t.Cleanup(func() { liftParkBound, liftParkBoundReached = prev, nil })
			a := startServed(t, gate, servedFixture{wasm: serveParkWasm, ceiling: 2})
			r1 := sendPark(t, a.serveArm)
			waitParkedFirsts(t, a, 1)
			q1 := servedSince(t, a.srv, map[*serveRequest]bool{})
			si := liveInstance(t, a.srv, 1)
			// The door's premise, read before it is taken: the first's park has decided at its bound once and kept the
			// park, so it is armed at the shortened bound and deciding, inside its loop. Parked alone does not say so.
			select {
			case <-rearmed:
			case <-expired:
				t.Fatalf("the first task's park expired at its %s bound before the door, in an instance below its "+
					"ceiling: %s", liftParkBound, firstPlace(si, q1, 0))
			case <-time.After(p3serveGuard): // a harness hang guard
				t.Fatalf("the first task's park decided nothing at its %s bound before the door, within %s: %s",
					liftParkBound, p3serveGuard, firstPlace(si, q1, 0))
			}
			// The test door: the instance's Thread table, whose lock a task's implicit Thread is registered under before
			// its first entry (newLiftTask). Held, it lets the second request be admitted, since the predicate reads
			// neither it nor anything it guards, and stops the second task before it runs, while the first's park and
			// its bound, which past the park's start take only the instance's table lock, go on.
			tt := si.in.w.threads
			tt.mu.Lock()
			release := sync.OnceFunc(tt.mu.Unlock)
			t.Cleanup(release)
			r2 := sendPark(t, a.serveArm)
			waitPlace(t, "the second request admitted to the first's instance", func() (bool, bool, string) {
				vs := a.srv.views()
				return servedReqs(a.srv) == 2 && len(vs) == 1 && vs[0].tasks == 2, len(vs) > 1, viewString(vs)
			})
			// The place: the first's park decides at its bound twice, each a re-arm. A re-arm buffered from before the
			// admission is dropped first. One decided before it may still be told after the drop, but the next is decided
			// only after that re-arm, so the second at least is made with the second request admitted and held.
			select {
			case <-rearmed:
			default:
			}
			for range 2 {
				select {
				case <-rearmed:
				case <-expired:
					release() // the expired task ends, through the door it is held at
					t.Fatalf("the first task's park expired at its %s bound with the second request admitted to its "+
						"instance and not yet run: the instance, at its ceiling, counted no waker", liftParkBound)
				case <-time.After(p3serveGuard): // a harness hang guard
					t.Fatalf("the first task's park decided nothing at its %s bound within %s, with the second request "+
						"admitted and held: %s", liftParkBound, p3serveGuard, firstPlace(si, q1, 1))
				}
			}
			release()
			got1, got2 := r1.read(t, "the first request"), r2.read(t, "the second request")
			if got1 != parkFirst || got2 != parkSecond {
				t.Fatalf("a first task parked past its bound beside an admitted second that had not run:\n  first:  %s\n"+
					"  second: %s\nwant:\n  first:  %s\n  second: %s", got1, got2, parkFirst, parkSecond)
			}
		})
	}
}

// firstPlace names where servepark's first task is when its park's bound has decided nothing (#1473), so a hang guard
// names a place. It reads whether the instance's table lock is free, by TryLock with an immediate unlock, retried for
// 100ms so a loop pass holding it for an instant does not read as held; whether the first task still reads parked,
// from the instance's awake count, of which held is how many are other tasks admitted and held short of their first
// park; and whether its task has ended.
func firstPlace(si *servedInstance, q1 *serveRequest, held int) string {
	h := si.in.w.async
	lock := "held at every try for 100ms"
	for end := time.Now().Add(100 * time.Millisecond); time.Now().Before(end); runtime.Gosched() {
		if h.mu.TryLock() {
			h.mu.Unlock()
			lock = "free"
			break
		}
	}
	q1.mu.Lock()
	done, terr := q1.taskDone, q1.taskErr
	q1.mu.Unlock()
	awake := int(si.awake.Load())
	first := "reads parked"
	switch {
	case done:
		first = fmt.Sprintf("has ended (%v)", terr)
	case awake != held:
		first = "is out of its park"
	}
	place := "so its park is held short of its bound's decision by something this witness does not read"
	switch {
	case lock != "free":
		place = "so a goroutine holds the table lock the park's loop takes at each pass and decision"
	case first != "reads parked":
		place = "so its park has ended and no later one decided"
	}
	return fmt.Sprintf("the instance's table lock (asyncHandles.mu) %s; the first task %s (%d of the instance's tasks "+
		"awake, %d of them held), %s", lock, first, awake, held, place)
}

// p3hold is F15's witness service (#1428), handed over for E3 (forkp3/PROVENANCE): an ordinary Go net/http service
// built as the fork's GOOS=wasip3 reactor, which serves N tasks on one instance. Its /hold records that it waits in
// its state directory, then parks reading its request body until a line of that body releases it.
const p3holdWasm = "testdata/forkp3/p3hold.wasm"

// p3holdReleased is a released hold's body: the line that released it, and whether its context was still alive.
const p3holdReleased = `200, body "hold released by \"release\\n\"; context alive true\n", ok`

// startHold serves p3hold at ceiling, its state directory a writable preopen at /state, as F15 ran it.
func startHold(t *testing.T, gate string, ceiling int) (*burroughsServe, string) {
	t.Helper()
	return startHoldDoor(t, gate, ceiling, nil)
}

// startHoldDoor is startHold with departed as the server's departure door (`HTTPServer.departed`, #1547).
func startHoldDoor(t *testing.T, gate string, ceiling int, departed func()) (*burroughsServe, string) {
	t.Helper()
	state := t.TempDir()
	return startServed(t, gate, servedFixture{
		wasm: p3holdWasm, ceiling: ceiling, loadOnce: true,
		preopens: []Preopen{{Host: state, Guest: "/state", Writable: true}},
		departed: departed,
	}), state
}

// showBody prints a response's status and its body, quoted, and how the body ended.
func showBody(resp *http.Response, b []byte, err error) string {
	return fmt.Sprintf("%d, body %q, %s", resp.StatusCode, b, readEnd(err))
}

// openHold puts hold k in flight: a POST of /hold?k=k whose chunked body the client holds open.
func openHold(t *testing.T, a *serveArm, k int) *sent {
	t.Helper()
	return send(t, a, fmt.Sprintf("POST /hold?k=%d HTTP/1.1\r\nHost: p3hold.test\r\nTransfer-Encoding: chunked\r\n\r\n", k),
		showBody)
}

// releaseHold sends the line that releases a hold, and ends its body.
func releaseHold(t *testing.T, h *sent) {
	t.Helper()
	if _, err := io.WriteString(h.c, "8\r\nrelease\n\r\n0\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
}

// bodiesReading is how many served requests have a Read of their request body in flight: a hold parked in its read.
func bodiesReading(srv *HTTPServer) int {
	srv.mu.Lock()
	qs := make([]*serveRequest, 0, len(srv.reqs))
	for q := range srv.reqs {
		qs = append(qs, q)
	}
	srv.mu.Unlock()
	n := 0
	for _, q := range qs {
		q.incoming.mu.Lock()
		if q.incoming.reading {
			n++
		}
		q.incoming.mu.Unlock()
	}
	return n
}

// heldPlace reads the place a hold is sent at, and the place after the last, in this order: every instance in service
// parked with no event waiting, each in one snapshot (inServiceQuiet); then n body Reads in flight; then the pool's
// view, its tasks summing to n, no task but the holds. It reports whether all three hold, with the view and the first
// two readings.
//
// **The view is read last** (#1461). A task that has ended stays counted in its instance until its release, and its
// release first closes its host table under the run slot (serveRequest.finish). So an instance with such a task in it
// reads parked, the ended task being neither out of a park nor holding a slot, and takes the run slot by itself a moment
// later, which turns away a request sent then. Read last, a sum of n means every task that had ended at the quiet
// reading has been released since, its turn at the run slot with it, because no request is sent while the place is
// awaited. Read first, as waitHeld read it, a task ending after the read could hide behind a hold not yet admitted.
func heldPlace(srv *HTTPServer, n int) (ok bool, vs []servedView, quiet bool, reading int) {
	quiet = inServiceQuiet(srv)
	reading = bodiesReading(srv)
	vs = inService(srv.views())
	tasks := 0
	for _, v := range vs {
		tasks += v.tasks
	}
	return quiet && reading == n && tasks == n, vs, quiet, reading
}

// waitHeld is the place a hold is sent at, and the place after the last: n holds in flight, each parked in its body's
// read, with its Read in flight, on exactly instances instances in service, every one of them with all its tasks
// parked, and no other task (heldPlace). **A hold's record is not its park**: the guest records before it reads
// (PROVENANCE), so the place is the pool's view and the engine's Read, not the record. A request on more instances
// than wanted will not move, so it fails at once.
func waitHeld(t *testing.T, a *burroughsServe, n, instances int) {
	t.Helper()
	waitPlace(t, fmt.Sprintf("%d hold(s) parked on %d instance(s)", n, instances), func() (bool, bool, string) {
		settled, vs, parked, reading := heldPlace(a.srv, n)
		now := fmt.Sprintf("%s; quiet %v; %d body Read(s) in flight", viewString(vs), parked, reading)
		return settled && len(vs) == instances, len(vs) > instances || (settled && len(vs) != instances), now
	})
}

// holdMarkers is each hold's record, "hold: waiting N", read from the state directory for k from 1 to n: N is how many
// holds waited in the hold's instance when it recorded, so eight holds in one instance read 1 to 8.
func holdMarkers(t *testing.T, state string, n int) []int {
	t.Helper()
	got := make([]int, n)
	for i := range got {
		b, err := os.ReadFile(filepath.Join(state, "hold-"+strconv.Itoa(i+1)))
		s, ok := strings.CutPrefix(string(b), "hold: waiting ")
		v, aerr := strconv.Atoi(strings.TrimSuffix(s, "\n"))
		if err != nil || !ok || aerr != nil {
			t.Fatalf("hold %d's record is %q, %v; want \"hold: waiting N\"", i+1, b, err)
		}
		got[i] = v
	}
	return got
}

// TestEightHoldsParkInOneInstance is ADR 0148's row 1: F15's sequential holds, as a place. At ceiling 8, hold k+1 is
// sent only once the pool reports one instance in service holding k tasks, all parked, each in its body's Read. After
// the eighth: one instance live, none idle, eight tasks, all parked, and the guest's markers [1 2 3 4 5 6 7 8],
// wasmtime 49.0.3's reading (p3hold-wasmtime.reading's line 8). **The ceiling is its own place**: a ninth hold, sent
// while the eight are parked, lands on a second instance. Each hold is then released by the service's own means, a line
// of its body, and answered, and the instances go idle with no task. At the default ceiling the same client reads
// [1 1 1 1 1 1 1 1] on eight instances, F15's Burroughs reading of one task per instance.
//
// This is not F15's client: its last hold's client leaves before its answer, which retires the shared instance (ADR
// 0148), so here every hold is released cleanly. TestF15ClientReadsTheCommittedReadings runs F15's client against
// the committed readings, and cmd/burroughs' TestServeSharesAnInstanceUpToItsCeiling reads the flag at the public door.
//
// NEUTER, run: the ceiling ignored, one task an instance (take's rule 1 skipped): the ceiling-8 arms lose their place at
// hold 2, two instances with one task each, both gate states, and the default arms pass. take's `tasks >= ceiling`
// test dropped: the ninth hold joins instance 1, which holds 9.
func TestEightHoldsParkInOneInstance(t *testing.T) {
	for _, ceiling := range []int{8, 0} {
		for _, gate := range cmThreadsStates {
			t.Run(fmt.Sprintf("ceiling=%d/cm-threads=%s", ceiling, gate), func(t *testing.T) { eightHolds(t, gate, ceiling) })
		}
	}
}

// eightHolds is one arm of TestEightHoldsParkInOneInstance.
func eightHolds(t *testing.T, gate string, ceiling int) {
	t.Helper()
	a, state := startHold(t, gate, ceiling)
	// A request first, so the holds find an instance made, as F15's client sends one.
	if got := send(t, a.serveArm, "GET /hello HTTP/1.1\r\nHost: p3hold.test\r\n\r\n", showBody).read(t, "GET /hello"); got !=
		`200, body "hello, world\n", ok` {
		t.Fatalf("GET /hello read %s", got)
	}
	waitNoneServing(t, a.srv)
	const n = 8
	shared := ceiling >= n
	holds := make([]*sent, 0, n+1)
	for i := range n {
		holds = append(holds, openHold(t, a.serveArm, i+1))
		on := 1
		if !shared {
			on = i + 1
		}
		waitHeld(t, a, i+1, on)
	}
	vs := a.srv.views()
	markers := holdMarkers(t, state, n)
	want := []int{1, 2, 3, 4, 5, 6, 7, 8}
	wantInstances := 1
	if !shared {
		want, wantInstances = []int{1, 1, 1, 1, 1, 1, 1, 1}, n
	}
	if fmt.Sprint(markers) != fmt.Sprint(want) || len(vs) != wantInstances || len(inService(vs)) != wantInstances {
		t.Fatalf("eight sequential holds at ceiling %d: markers %v on %s; want %v on %d instance(s), none idle", ceiling,
			markers, viewString(vs), want, wantInstances)
	}
	if shared {
		holds = append(holds, openHold(t, a.serveArm, n+1))
		waitHeld(t, a, n+1, 2)
		if vs := inService(a.srv.views()); vs[0].tasks != n || vs[1].tasks != 1 {
			t.Fatalf("a ninth hold sent while eight were parked at ceiling %d was placed so: %s; want instance 1 at its "+
				"ceiling and the ninth on instance 2", ceiling, viewString(vs))
		}
	}
	for i, h := range holds {
		releaseHold(t, h)
		if got := h.read(t, fmt.Sprintf("hold %d, released", i+1)); got != p3holdReleased {
			t.Fatalf("hold %d, released, read %s; want %s", i+1, got, p3holdReleased)
		}
	}
	waitNoneServing(t, a.srv)
	for _, v := range a.srv.views() {
		if !v.idle || v.tasks != 0 || v.retired {
			t.Fatalf("after every hold was released the pool holds %s; want every instance idle, with no task and not "+
				"retired", viewString(a.srv.views()))
		}
	}
	t.Logf("ceiling %d: markers %v; after the release, %s", ceiling, markers, viewString(a.srv.views()))
}

// streamed is a POST of p3hold's /stream: its head and chunk 1 arrive at the handler's flush, and the handler then
// parks reading its request body for the client's signal before it writes chunk 2.
type streamed struct {
	c    net.Conn
	resp *http.Response
}

// openStream sends /stream and reads its head and chunk 1, so its task has answered and is mid-body.
func openStream(t *testing.T, a *serveArm) *streamed {
	t.Helper()
	c, err := a.dial()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	if _, werr := io.WriteString(c, "POST /stream HTTP/1.1\r\nHost: p3hold.test\r\nTransfer-Encoding: chunked\r\n\r\n"); werr != nil {
		t.Fatal(werr)
	}
	_ = c.SetReadDeadline(time.Now().Add(p3serveGuard))     // a harness hang guard; a deadline set on a live conn cannot fail
	resp, err := http.ReadResponse(bufio.NewReader(c), nil) //nolint:bodyclose // finish reads it to its end, or the cleanup closes its connection
	if err != nil {
		t.Fatalf("/stream's head: %v", err)
	}
	first := make([]byte, len("chunk 1\n"))
	if _, err := io.ReadFull(resp.Body, first); err != nil || string(first) != "chunk 1\n" {
		t.Fatalf("/stream's chunk 1 read %q, %v", first, err)
	}
	return &streamed{c: c, resp: resp}
}

// finish sends the client's signal, ends the request body, and reads the rest of the response: its bytes, quoted,
// and how it ended.
func (s *streamed) finish(t *testing.T) string {
	t.Helper()
	if _, err := io.WriteString(s.c, "d\r\nread chunk 1\n\r\n0\r\n\r\n"); err != nil {
		return "the signal's write failed: " + errClass(err)
	}
	rest, err := io.ReadAll(s.resp.Body)
	return fmt.Sprintf("%q, %s", rest, readEnd(err))
}

// quietRead is one served instance read in one critical section of its table's lock: the pool's own predicate
// (servedInstance.parked, as take reads it), its HTTP count, which is one for each response body being copied once
// every delivery of theirs is done, and how many waitable sets a waiter is parked on hold an event.
type quietRead struct {
	parked  bool
	pending int
	events  int
}

// quietState reads si as one snapshot. **One critical section, because a park's start and its end are each told
// under this lock** (awaitEvent), together with the set counting the task a waiter and the take of what ends the park:
// so the snapshot never sees the task parked beside an event it did not count, or an event gone beside a task still
// parked. Read in two sections, as this first was, the event was read before the park (its set had no waiter yet, so
// it went uncounted) and the predicate after it (the task parked), and a recorder read the place reported quiet 6 µs
// after the task had taken that event (#1455, about 1 run in 20 under -race). **A parked task whose event has arrived
// reads parked until it takes it**, which is what the event count is for: p3serve's respond drops its trailers writer
// unused, so wit-bindgen writes the default, and that write completes at ServeHTTP's setup delivery, after the echo
// has parked.
func quietState(si *servedInstance) quietRead {
	h := si.in.w.async
	h.mu.Lock()
	defer h.mu.Unlock()
	q := quietRead{parked: si.parked(), pending: h.httpPending}
	for _, e := range h.entries {
		if s, ok := e.(*waitableSet); ok && s.waiting > 0 && s.hasPendingEventLocked() {
			q.events++
		}
	}
	return q
}

// inServiceQuiet reports whether every instance in service reads parked with no event waiting, each read in one
// snapshot (quietState). It is the place a request is sent at, so that request finds every instance it may join
// admissible, rather than parked by a reading taken apart from the table's lock.
func inServiceQuiet(srv *HTTPServer) bool {
	srv.mu.Lock()
	var sis []*servedInstance
	for _, si := range srv.live {
		if si.tasks > 0 {
			sis = append(sis, si)
		}
	}
	srv.mu.Unlock()
	for _, si := range sis {
		if q := quietState(si); !q.parked || q.events != 0 {
			return false
		}
	}
	return true
}

// waitStreamsQuiet is the place after waitHeld for n answered /streams on instance 1: every delivery of their response
// bodies done, so its HTTP count is the n bodies' copies alone (respond's own), no event waiting for a parked task, and
// the instance still parked. An answered task's instance can read parked while ServeHTTP's setup or re-arm delivery
// waits for, or holds, its run slot, or while the event that delivery completed waits for its task.
func waitStreamsQuiet(t *testing.T, a *burroughsServe, n int) {
	t.Helper()
	si := liveInstance(t, a.srv, 1)
	waitPlace(t, fmt.Sprintf("%d answered /stream(s) quiet", n), func() (bool, bool, string) {
		q := quietState(si)
		vs := a.srv.views()
		return len(vs) == 1 && q.parked && bodiesReading(a.srv) == n && q.pending == n && q.events == 0, false,
			fmt.Sprintf("%s; parked %v, %d HTTP deliveries or copies pending, %d event(s) waiting", viewString(vs),
				q.parked, q.pending, q.events)
	})
}

// p3holdStreamRest is /stream's response after chunk 1, read whole: chunk 2, naming the client's signal.
const p3holdStreamRest = `"chunk 2, after the signal \"read chunk 1\\n\" (ok); full duplex ok, flush ok\n", ok`

// TestARetiredInstanceKeepsItsOtherTasks is ADR 0148's row 4, retire and not close: two /stream tasks of p3hold share
// one instance at ceiling 2, each answered and mid-body, and the first's client goes away mid-body. That retires the
// instance. **The second's response arrives whole**, a third request lands on a new instance, and the shared instance
// is closed once its tasks have both exited.
//
// NEUTER, run: close the instance at the unclean finish (retire closing it). The second's response is cut: the rest of
// its body reads "" and ends cleanly, both gate states, the silent truncation of a trap after the answer.
func TestARetiredInstanceKeepsItsOtherTasks(t *testing.T) {
	for _, gate := range cmThreadsStates {
		t.Run("cm-threads="+gate, func(t *testing.T) {
			a, _ := startHold(t, gate, 2)
			first := openStream(t, a.serveArm)
			waitHeld(t, a, 1, 1)
			waitStreamsQuiet(t, a, 1)
			second := openStream(t, a.serveArm)
			waitHeld(t, a, 2, 1)
			waitStreamsQuiet(t, a, 2)

			first.c.Close() // the first's client goes away, mid-body
			// Retired, or closed already: a pool that closed it is read at the second's response, where it is cut.
			waitPlace(t, "the shared instance retired", func() (bool, bool, string) {
				vs := a.srv.views()
				return len(vs) == 0 || len(vs) == 1 && vs[0].retired, false, viewString(vs)
			})
			if got := send(t, a.serveArm, "GET /hello HTTP/1.1\r\nHost: p3hold.test\r\n\r\n", showBody).read(t,
				"GET /hello"); got != `200, body "hello, world\n", ok` {
				t.Fatalf("GET /hello, sent once the shared instance was retired, read %s", got)
			}
			if got := second.finish(t); got != p3holdStreamRest {
				t.Fatalf("the second /stream, beside the one whose client went, read the rest of its body as %s; want "+
					"%s, whole", got, p3holdStreamRest)
			}
			// The place: GET /hello's instance, made second, idle, and the retired one closed once its tasks ended.
			waitPlace(t, "the retired instance closed once its last task ended", func() (bool, bool, string) {
				vs := a.srv.views()
				return len(vs) == 1 && vs[0].made == 2 && vs[0].idle, false, viewString(vs)
			})
		})
	}
}

// TestADepartureTheAbortHasNotReachedCutsTheBody is row 4 with its departure's abort held from landing: two /stream
// tasks of p3hold share one instance at ceiling 2, the first's client goes mid-body, and a test door
// (`HTTPServer.departed`) holds that departure's abort, the request context's own goroutine, at its start. The first's
// guest then reads its signal's failure, writes chunk 2 and ends, so its body reaches its end with the abort started
// and not landed. **The body is cut there, and the instance retired**, read at the place both of the first's parts have
// finished, with the door still held; then the door opens, and the second's response arrives whole.
//
// This is the order macOS CI's run of row 4 read naturally (run 46560552625), and a ring recorder read on darwin/arm64
// under -race beside a load, 1 run in 115: the abort entered 34 ms after the client's close, the body's last Read and
// its end came 8 ms after that with the context done, and the body read whole, both of the first's finishes clean.
//
// NEUTER, run (2026-11-30, darwin/arm64): copyBody's end ignoring departed, and this witness fails at its place 6 of 6
// (3 counts, both gate states): "the first /stream's client went before its body's end and the pool holds instance 1:
// 1 task(s), all parked, not retired" (cm-threads=1 reading the second "not all parked").
func TestADepartureTheAbortHasNotReachedCutsTheBody(t *testing.T) {
	for _, gate := range cmThreadsStates {
		t.Run("cm-threads="+gate, func(t *testing.T) {
			// The door: each departure's abort on this witness's server records its start and waits for the door. It is the
			// server's own (#1547), so no other server's abort reaches it, and nothing is left to undo after the server's
			// Close.
			door, entered := make(chan struct{}), make(chan struct{}, 1)
			open := sync.OnceFunc(func() { close(door) })
			a, _ := startHoldDoor(t, gate, 2, func() {
				select {
				case entered <- struct{}{}:
				default:
				}
				<-door
			})
			t.Cleanup(open) // registered after the server's, so it runs first: no abort is held past the server's Close
			first := openStream(t, a.serveArm)
			waitHeld(t, a, 1, 1)
			waitStreamsQuiet(t, a, 1)
			q1 := servedSince(t, a.srv, map[*serveRequest]bool{})
			second := openStream(t, a.serveArm)
			waitHeld(t, a, 2, 1)
			waitStreamsQuiet(t, a, 2)

			first.c.Close() // the first's client goes away, mid-body
			select {
			case <-entered:
			case <-time.After(p3serveGuard): // a harness hang guard
				t.Fatalf("the first /stream's client went and its abort did not start within %s", p3serveGuard)
			}
			// The place: both of the first's parts finished, its task's and its response's, and the second of them has
			// released its place in the instance, with its abort held. An unclean finish retires the instance before that
			// release, whichever part it is, and the release itself retires it for a request not clean.
			waitPlace(t, "the first /stream's task and response both finished, and its place released", func() (bool, bool, string) {
				q1.mu.Lock()
				parts := q1.parts
				q1.mu.Unlock()
				vs := a.srv.views()
				return parts == 2 && len(vs) == 1 && vs[0].tasks == 1, len(vs) != 1,
					fmt.Sprintf("%d of its part(s) finished; %s", parts, viewString(vs))
			})
			if vs := a.srv.views(); !vs[0].retired {
				open()
				t.Fatalf("the first /stream's client went before its body's end and the pool holds %s, not retired",
					viewString(vs))
			}
			open()
			if got := second.finish(t); got != p3holdStreamRest {
				t.Fatalf("the second /stream, beside the one whose client went, read the rest of its body as %s; want "+
					"%s, whole", got, p3holdStreamRest)
			}
		})
	}
}

// TestAnEarlierServersAbortNeverCallsALaterServersDoor is #1547's witness: a departure's abort calls its own server's
// door and no other's, though it starts after a second server has installed a door of its own. That is the order a
// straggler takes, an abort of a test that has ended running into the next test's door, made here on purpose: the
// first server's /stream is mid-body when the second server is started, and its client goes only after.
//
// One gate state, because the door is read at the abort's start, before any gate's code runs.
//
// NEUTER, run (2026-12-08, darwin/arm64): the door back as a package `var` that startServed writes, which is the shape
// before #1547. Under -race this witness fails twice: it names the second server's door called for the first server's
// departure, and the race detector reports startServed's write against the abort's read, as `make ci`'s race step
// read on #1546's gate. Without -race it fails the first way alone.
func TestAnEarlierServersAbortNeverCallsALaterServersDoor(t *testing.T) {
	gate := cmThreadsStates[0]
	signal := func(c chan struct{}) func() {
		return func() {
			select {
			case c <- struct{}{}:
			default:
			}
		}
	}
	enteredA, enteredB := make(chan struct{}, 1), make(chan struct{}, 1)
	a, _ := startHoldDoor(t, gate, 1, signal(enteredA))
	first := openStream(t, a.serveArm)
	waitHeld(t, a, 1, 1)
	waitStreamsQuiet(t, a, 1)
	startHoldDoor(t, gate, 1, signal(enteredB)) // installed while the first's request is mid-body

	first.c.Close() // so the first's abort starts after the second's door exists
	select {
	case <-enteredA:
	case <-enteredB:
		t.Fatalf("the first server's departure called the second server's door: an abort reached a door that is not " +
			"its own server's (#1547)")
	case <-time.After(p3serveGuard): // a harness hang guard
		t.Fatalf("the first server's client went and neither door was called within %s", p3serveGuard)
	}
	select {
	case <-enteredB:
		t.Fatalf("the first server's departure called its own door and the second server's too (#1547)")
	default:
	}
}

// TestCloseCancelsEveryTaskOfASharedInstance is ADR 0148's row 6: eight unanswered holds share one instance at
// ceiling 8, held at row 1's places, and Close ends every task within its bound, **each by its own TASK_CANCELLED**,
// read on the engine's side (taskWatch's cancelDelivered, at the delivery to the task's own callback), and leaves no
// serving goroutine and no instance. The service prints no per-task cancel cause (PROVENANCE: ctx.Err() only, in one
// shared record), and a cancel does not end a parked hold's body read, so each hold sees its cancellation once Close's
// let-go has ended its body. The guest's own lines are logged, not asserted: each hold says it went "after 0 writes",
// its context already ended when its body did.
//
// NEUTER, run: Close cancels only an instance's first task (every later task's call given a context Close does not
// cancel). It fails at the engine's reading, "Close told 1 of the 8 tasks", both gate states. ADR 0148 predicted Close
// would reach its bound with seven parked; it did not, since its let-go ends each hold's body anyway, which is why the
// row reads each task's own cancellation and not Close's verdict.
func TestCloseCancelsEveryTaskOfASharedInstance(t *testing.T) {
	for _, gate := range cmThreadsStates {
		t.Run("cm-threads="+gate, func(t *testing.T) {
			a, state := startHold(t, gate, 8)
			const n = 8
			holds := make([]*sent, n)
			for i := range holds {
				holds[i] = openHold(t, a.serveArm, i+1)
				waitHeld(t, a, i+1, 1)
			}
			a.srv.mu.Lock()
			qs := make([]*serveRequest, 0, len(a.srv.reqs))
			for q := range a.srv.reqs {
				qs = append(qs, q)
			}
			a.srv.mu.Unlock()
			from := a.stderr.len()
			if !a.srv.Close(time.Now().Add(p3serveGuard)) {
				t.Fatalf("Close reached its bound with eight holds in one instance:\n%s", servePlaces())
			}
			told := 0
			for _, q := range qs {
				q.mu.Lock()
				if q.cancelled {
					told++
				}
				q.mu.Unlock()
			}
			if told != n {
				t.Fatalf("Close told %d of the %d tasks sharing one instance TASK_CANCELLED in their own callbacks; want "+
					"every one", told, n)
			}
			deadline := time.Now().Add(p3serveGuard) // a harness hang guard for a goroutine between its last act and its end
			for gs := serveGoroutines(); len(gs) > 0; gs = serveGoroutines() {
				if time.Now().After(deadline) {
					t.Fatalf("%d serving goroutine(s) outlived Close:\n%s", len(gs), strings.Join(gs, "\n\n"))
				}
				runtime.Gosched()
			}
			if vs := a.srv.views(); len(vs) != 0 {
				t.Fatalf("Close left %s", viewString(vs))
			}
			for i, h := range holds {
				t.Logf("hold %d's client read %s", i+1, h.read(t, fmt.Sprintf("hold %d", i+1)))
			}
			a.stderr.mu.Lock()
			lines := append([]string(nil), a.stderr.lines[from:]...)
			a.stderr.mu.Unlock()
			gone, _ := os.ReadFile(filepath.Join(state, "hold-gone"))
			t.Logf("the guest's lines after Close:\n  %s\nits hold-gone record: %q", strings.Join(lines, "\n  "), gone)
		})
	}
}

// TestABurstOfHoldsStaysWithinTheCeiling is ADR 0148's row 9: eight holds sent at once, at ceiling 8 and at ceiling 2,
// every one parked and then released and answered, and no instance above its ceiling at the place where all eight are
// parked. **Placement is not asserted**: wasmtime lands a burst on eight instances by arrival, and the turn rule's
// placement depends on when each request finds its instance parked. At ceiling 8 the bound cannot be exceeded by eight
// requests, so that arm asserts only that every hold is answered; the ceiling's own place is
// TestEightHoldsParkInOneInstance's ninth hold, and the arm at ceiling 2 is where a burst could exceed it.
func TestABurstOfHoldsStaysWithinTheCeiling(t *testing.T) {
	for _, ceiling := range []int{8, 2} {
		for _, gate := range cmThreadsStates {
			t.Run(fmt.Sprintf("ceiling=%d/cm-threads=%s", ceiling, gate), func(t *testing.T) {
				a, _ := startHold(t, gate, ceiling)
				const n = 8
				holds := make([]*sent, n)
				for i := range holds {
					holds[i] = openHold(t, a.serveArm, i+1)
				}
				var at []servedView
				waitPlace(t, "every hold of the burst parked", func() (bool, bool, string) {
					settled, vs, _, reading := heldPlace(a.srv, n)
					over := false
					for _, v := range vs {
						over = over || v.tasks > ceiling
					}
					at = vs
					return settled, over, fmt.Sprintf("%s; %d body Read(s) in flight", viewString(vs), reading)
				})
				for _, v := range at {
					if v.tasks > ceiling {
						t.Fatalf("a burst at ceiling %d placed %s", ceiling, viewString(at))
					}
				}
				for i, h := range holds {
					releaseHold(t, h)
					if got := h.read(t, fmt.Sprintf("hold %d, released", i+1)); got != p3holdReleased {
						t.Fatalf("hold %d of the burst, released, read %s; want %s", i+1, got, p3holdReleased)
					}
				}
				waitNoneServing(t, a.srv)
				t.Logf("ceiling %d: the burst was placed %s (logged, not asserted)", ceiling, viewString(at))
			})
		}
	}
}

// wbPanic is wit-bindgen 0.61.1's assertion at a task's start, which a second task of p3serve's instance fails while
// the first is suspended, on any engine (ADR 0148: its task word is one static per instance).
const wbPanic = "assertion failed: task_state::get().is_null()"

// TestP3ServeIsSafeOnlyAtTheDefaultCeiling is ADR 0148's row 2: a held echo of p3serve, answered and parked reading a
// body its client holds open, and then a GET /hello. **At the default ceiling** the hello lands on a second instance
// and is answered 200, which is TestAServedInstanceIsReusedOnlyAfterItsTaskExits's shape read through the pool's view.
// **The calibration at ceiling 2** asserts the unsafe outcome, so the default arm is not vacuous: the hello enters the
// echo's instance, wit-bindgen's assertion fails in the guest, and the hello is answered with the page. This is the
// Burroughs reading of the diagnosis ADR 0148 read on wasmtime 49.0.3 only. What the held echo itself then reads is
// logged, with each task's end.
func TestP3ServeIsSafeOnlyAtTheDefaultCeiling(t *testing.T) {
	for _, ceiling := range []int{0, 2} {
		for _, gate := range cmThreadsStates {
			t.Run(fmt.Sprintf("ceiling=%d/cm-threads=%s", ceiling, gate), func(t *testing.T) {
				a := startServed(t, gate, servedFixture{wasm: p3serveWasm, ceiling: ceiling})
				seen := map[*serveRequest]bool{}
				held := holdEcho(t, a.serveArm)
				echo := servedSince(t, a.srv, seen)
				// **Quiet, not only parked, and read in one snapshot** (quietState): the echo answers and reads its
				// body before ServeHTTP's setup delivery of its response body has run, and that delivery holds the run
				// slot and completes the echo's default trailers write, whose event wakes it once more. So a hello sent
				// at a parked view could find the instance taking a turn: under -race it took a second instance, 3 of 3.
				// The place: its response body recorded, its body's Read in flight (its client has sent no body byte, so
				// the Read is one blocked on the client), and, in one critical section of the instance's lock, the pool's
				// predicate true, its delivery done (httpPending down to the body copy's own count) and no event waiting.
				si := liveInstance(t, a.srv, 1)
				waitPlace(t, "the held echo parked and quiet", func() (bool, bool, string) {
					echo.mu.Lock()
					recorded := echo.body != nil
					echo.mu.Unlock()
					q := quietState(si)
					vs := a.srv.views()
					return len(vs) == 1 && q.parked && bodiesReading(a.srv) == 1 && recorded && q.pending == 1 &&
							q.events == 0, false,
						fmt.Sprintf("%s; parked %v, response body recorded %v, %d HTTP deliveries or reads pending, %d "+
							"event(s) waiting", viewString(vs), q.parked, recorded, q.pending, q.events)
				})
				from := a.stderr.len()
				ls, err := a.exchange("GET /hello HTTP/1.1\r\nHost: p3serve.test\r\n\r\n")
				if err != nil || len(ls) == 0 {
					t.Fatalf("GET /hello beside a held echo: %v, %v", ls, err)
				}
				placed := viewString(a.srv.views())
				if ceiling == 0 {
					if vs := a.srv.views(); ls[0] != "status: 200 OK" || len(vs) != 2 {
						t.Fatalf("at the default ceiling, GET /hello beside a held echo read %v on %s; want 200 on a "+
							"second instance", ls, placed)
					}
					held.finish(t, "held")
					return
				}
				// The calibration: the unsafe outcome, at its place. A hello answered is one placed elsewhere, so it fails
				// at once rather than at the stderr wait's guard.
				if made := madeInstances(a.srv); ls[0] == "status: 200 OK" || made != 1 {
					t.Fatalf("at ceiling 2, GET /hello beside a held echo read %v, the pool having made %d instance(s) (%s); "+
						"want the page, in the echo's instance", ls, made, placed)
				}
				var line string
				var werr error
				for next := from; ; {
					line, next, werr = a.stderr.waitPrefix(next, "")
					if werr != nil || strings.Contains(line, wbPanic) {
						break
					}
				}
				if ls[0] != "status: 500 Internal Server Error" || werr != nil {
					t.Fatalf("at ceiling 2, GET /hello beside a held echo read %v on %s, and the guest's stderr %v; want the "+
						"page, and %q on the guest's stderr", ls, placed, werr, wbPanic)
				}
				_, _ = fmt.Fprintf(held.c, "4\r\nheld\r\n0\r\n\r\n") // a write to a connection the trap may have cut
				b, berr := io.ReadAll(held.resp.Body)
				select {
				case <-echo.ended:
				case <-time.After(p3serveGuard): // a harness hang guard
					t.Fatalf("the held echo's task did not end within %s of the trap", p3serveGuard)
				}
				echo.mu.Lock()
				eerr := echo.taskErr
				echo.mu.Unlock()
				t.Logf("ceiling 2: GET /hello entered the held echo's instance (the pool has made %d), was answered %s, and "+
					"the guest said %q. The held echo then read %d bytes, %q, %s, and its task ended with: %v",
					madeInstances(a.srv), ls[0], line, len(b), b, readEnd(berr), eerr)
			})
		}
	}
}

// heldPeer is p3svc's peer for its /proxy route, which holds every /data request until it is released: so /proxy's
// task is parked on an outgoing request nobody has answered.
type heldPeer struct {
	url     string
	entered chan struct{}
	release func() // idempotent
}

// startHeldPeer is a peer that holds every request, unread, until it is released, or its client goes.
func startHeldPeer(t *testing.T) *heldPeer {
	t.Helper()
	released := make(chan struct{})
	p := &heldPeer{entered: make(chan struct{}, 4), release: sync.OnceFunc(func() { close(released) })}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.entered <- struct{}{}
		select {
		case <-released:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "peer data\n") // the client's read of it is the check
	})}
	go func() { _ = srv.Serve(ln) }() // Serve's error is the Close below
	t.Cleanup(func() {
		p.release()
		_ = srv.Close() // closes the listener and every connection
	})
	p.url = "http://" + ln.Addr().String()
	return p
}

// madeInstances is how many instances the pool has made: a request that entered an instance already made leaves it
// where it was, however soon a trap closes that instance.
func madeInstances(srv *HTTPServer) int {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	return srv.made
}

// p3svcGreeting is p3svc's GET / with the configuration TestP3svcTrapsASecondTaskByName writes.
const p3svcGreeting = `200, body "hello from p3svc's app.conf\n", ok`

// TestP3svcTrapsASecondTaskByName is ADR 0148's row 2's second calibration: p3svc, v0.16.0's committed Go service
// built from F12-in's slice-1 reactor, which serves one task in flight and traps a second by name (ADR 0137's option
// 2). Its peer holds every request it is sent. Two shapes:
//
//   - **proxy-post**: a POST /proxy-post whose client holds its body open after five bytes parks in its callback's WAIT,
//     reading that body, with both of its instance's slots free. At ceiling 2 the next request, GET /, enters its
//     instance, and the second task traps in runtime.wasip3ReactorSecondTask, which locks the store (ADR 0105). At the
//     default it lands on a second instance and is answered.
//   - **proxy**: a GET /proxy waits for its peer's answer in a blocking waitable-set.wait inside its callback, which
//     holds the instance's entry slot across the wait. **This is ADR 0148's probe shape, which wasmtime 49.0.3 put into
//     the same instance 6 of 6.** At ceiling 2 on Burroughs the GET / lands on a second instance, the predicate's entry
//     half, and is answered; released, /proxy is answered too.
//
// What each request then reads, and each task's end, is logged.
func TestP3svcTrapsASecondTaskByName(t *testing.T) {
	for _, arm := range []struct {
		shape   string
		ceiling int
	}{{"proxy-post", 0}, {"proxy-post", 2}, {"proxy", 2}} {
		for _, gate := range cmThreadsStates {
			t.Run(fmt.Sprintf("%s/ceiling=%d/cm-threads=%s", arm.shape, arm.ceiling, gate), func(t *testing.T) {
				secondTask(t, gate, arm.shape, arm.ceiling)
			})
		}
	}
}

// secondTask is one arm of TestP3svcTrapsASecondTaskByName.
func secondTask(t *testing.T, gate, shape string, ceiling int) {
	t.Helper()
	peer := startHeldPeer(t)
	conf := t.TempDir()
	if err := os.WriteFile(filepath.Join(conf, "app.conf"), []byte("greeting=hello from p3svc's app.conf\n"+
		"peer="+peer.url+"\ndown=http://127.0.0.1:1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := startServed(t, gate, servedFixture{
		wasm: "testdata/forkp3/p3svc.wasm", ceiling: ceiling,
		preopens: []Preopen{{Host: conf, Guest: "/config"}}, loadOnce: true,
	})
	t.Cleanup(peer.release) // before the server's Close, which would otherwise wait out its bound on the peer
	seen := map[*serveRequest]bool{}
	var first *sent
	if shape == "proxy-post" {
		// **The head alone, with no body bytes**: a request body Read in flight is a stable park only when it is blocked
		// on its client. With a chunk sent beside the head, the Read in flight at the place could be the one returning
		// that chunk, whose delivery woke the task just after the place: make ci's 2 of 2 lanes and 1 run in 40 alone,
		// and a recorder's read of one, the place, then 4 µs later a STREAM_READ of the chunk's 5 bytes, then GET /'s
		// admission finding the task out of its park and holding both slots.
		first = send(t, a.serveArm, "POST /proxy-post HTTP/1.1\r\nHost: p3svc.test\r\nTransfer-Encoding: chunked\r\n\r\n",
			showBody)
	} else {
		first = send(t, a.serveArm, "GET /proxy HTTP/1.1\r\nHost: p3svc.test\r\n\r\n", showBody)
	}
	q1 := servedSince(t, a.srv, seen)
	select {
	case <-peer.entered:
	case <-time.After(p3serveGuard): // a harness hang guard
		t.Fatalf("%s's request never reached the peer\n%s", shape, servePlaces())
	}
	si1 := liveInstance(t, a.srv, 1)
	in1 := si1.in // kept, so its store's lock is read after the pool has closed it
	h := in1.w.async
	waitPlace(t, shape+"'s task at its place", func() (bool, bool, string) {
		vs := a.srv.views()
		if shape == "proxy-post" {
			// Parked with no event waiting, read in one snapshot (quietState), and its one body Read in flight, which
			// is blocked on the client, since the client has sent no body byte.
			q := quietState(si1)
			return len(vs) == 1 && q.parked && q.events == 0 && bodiesReading(a.srv) == 1, false,
				fmt.Sprintf("%s; parked %v, %d event(s) waiting", viewString(vs), q.parked, q.events)
		}
		// In its callback's blocking wait: the entry slot held, the run slot given up.
		return len(h.entrySem) == 1 && len(h.runSlot) == 0, false, fmt.Sprintf("%s; entry slot %d, run slot %d",
			viewString(vs), len(h.entrySem), len(h.runSlot))
	})
	root := send(t, a.serveArm, "GET / HTTP/1.1\r\nHost: p3svc.test\r\n\r\n", showBody)
	// **Read from its answer and the pool's count, never from its served record**: a second task of /proxy-post's
	// instance aborts at its entry, and its record can leave the server before a wait for it looks (servedSince waited
	// out its guard so, 1 run in about 20).
	got := root.read(t, "GET /")
	made := madeInstances(a.srv)
	if shape == "proxy" || ceiling == 0 {
		if got != p3svcGreeting || made != 2 {
			t.Fatalf("%s at ceiling %d: GET / read %s, the pool having made %d instance(s); want the greeting, on a "+
				"second instance", shape, ceiling, got, made)
		}
		peer.release()
		if shape == "proxy-post" {
			_, _ = io.WriteString(first.c, "0\r\n\r\n") // the held body's end; the peer answers whatever it read
		}
		t.Logf("%s at ceiling %d: GET / read %s on instance 2; %s read %s", shape, ceiling, got, shape,
			first.read(t, shape))
		return
	}
	// The calibration: the unsafe outcome, at its place. The trap is the one that locked the instance's store: the first,
	// and GET /'s, since /proxy-post's task is parked and ends only at its next suspension point, with that trap.
	terr := in1.w.lock.trap()
	a.stderr.mu.Lock()
	said := strings.Join(a.stderr.lines, "\n  ")
	a.stderr.mu.Unlock()
	// **Read as `unreachable`, not by its function**: a Burroughs trap carries its reason and no frames, so the name
	// wasmtime logs, runtime.wasip3ReactorSecondTask, is not readable here, and the guest writes nothing to stderr first.
	// What places it is the default arm: the same GET / on a second instance is answered.
	var trap *interp.Trap
	if made != 1 || !strings.HasPrefix(got, "500,") || !errors.As(terr, &trap) || trap.Reason != "unreachable" {
		t.Fatalf("proxy-post at ceiling 2: GET / read %s, the pool having made %d instance(s), the store's trap %v; want "+
			"the page, in /proxy-post's instance, and the guest's abort, an unreachable trap. The guest said:\n  %s", got,
			made, terr, said)
	}
	peer.release()
	_, _ = io.WriteString(first.c, "0\r\n\r\n") // a write to a connection the trap may have cut
	fgot := first.read(t, shape)
	q1.mu.Lock()
	ferr := q1.taskErr
	q1.mu.Unlock()
	t.Logf("proxy-post at ceiling 2: GET / entered /proxy-post's instance and read %s; its task ended with: %v. "+
		"/proxy-post then read %s, its task ending with: %v", got, terr, fgot, ferr)
}
