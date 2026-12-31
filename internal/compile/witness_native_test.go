//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package compile

import (
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/compile/frontend"
)

// depthSrc's $r recurses n deep, so its frame at depth n calls only when n is still above zero:
// r(CallBudget) runs and r(CallBudget+1) exhausts, as on the interpreter. $t is the same recursion as
// a tail call, which consumes no depth.
const depthSrc = `(module
  (func $r (param i32) (result i32)
    local.get 0 i32.eqz
    if (result i32) i32.const 0
    else local.get 0 i32.const 1 i32.sub call $r i32.const 1 i32.add end)
  (func $t (param i32) (result i32)
    local.get 0 i32.eqz
    if (result i32) i32.const 7
    else local.get 0 i32.const 1 i32.sub return_call $t end))`

func TestCompiledCallsExhaustTheStackAtTheInterpretersDepth(t *testing.T) {
	ci, err := compileWat(t, depthSrc).NewInstance(Binding{}, &testHost{})
	if err != nil {
		t.Fatal(err)
	}
	if r, tr := run(t, ci, 0, frontend.CallBudget); tr != TrapNone || uint32(r[0]) != frontend.CallBudget {
		t.Errorf("r(%d) = %v, %v; want it to run", frontend.CallBudget, r, tr)
	}
	if _, tr := run(t, ci, 0, frontend.CallBudget+1); tr != TrapCallStackExhausted {
		t.Errorf("r(%d) trapped %v; want call stack exhausted", frontend.CallBudget+1, tr)
	}
	if r, tr := run(t, ci, 1, 1_000_000); tr != TrapNone || uint32(r[0]) != 7 {
		t.Errorf("t(1000000) = %v, %v; a tail call consumes no depth", r, tr)
	}
}

// spinSrc's $spin counts n down in a loop with no call in it, the shape Go cannot preempt.
const spinSrc = `(module
  (func $spin (param i64) (result i64)
    block loop
      local.get 0 i64.eqz br_if 1
      local.get 0 i64.const 1 i64.sub local.set 0
      br 0 end end
    local.get 0))`

// A collection requested while a call-free compiled loop runs returns while the loop still has far to
// run, because the poll's countdown leaves to Go and yields (ADR 0202's yield). Its neuter is the
// countdown removed: the collection then cannot stop the loop's goroutine until compiled code has
// finished, so it returns at most the Go side of the call's return before the loop's end.
//
// The verdict is how much of the loop is left when the collection returns, which a loaded runner
// shrinks only by stretching the collection to nearly the whole loop (#1914). Until then it was a ratio
// of the two durations, a quarter, and a loaded arm64 runner stretched a prompt collection past that
// while the loop still had seconds to run.
//
// Neuter, run (2026-12-28, darwin/arm64): Call's countdown started at 1<<62, so no poll in the loop
// leaves to Go. The collection then returned with -93µs of the loop left: after it.
func TestACollectionDoesNotWaitForACallFreeCompiledLoop(t *testing.T) {
	ci, err := compileWat(t, spinSrc).NewInstance(Binding{}, &testHost{})
	if err != nil {
		t.Fatal(err)
	}
	// The loop must outlast a prompt collection even on a loaded runner.
	const n = 1 << 31
	const margin = 100 * time.Millisecond // far above a call's return, far below the loop
	start := time.Now()
	done := make(chan time.Time, 1)
	go func() {
		var stop atomic.Bool
		if tr, err := ci.Call(0, 0, []uint64{n}, make([]uint64, 1), &stop, nil); err != nil || tr != TrapNone {
			t.Errorf("spin: %v, %v", tr, err)
		}
		done <- time.Now()
	}()
	time.Sleep(50 * time.Millisecond) // the loop is running
	gcStart := time.Now()
	runtime.GC()
	gcEnd := time.Now()
	loopEnd := <-done
	gc, loop, left := gcEnd.Sub(gcStart), loopEnd.Sub(start), loopEnd.Sub(gcEnd)
	if left < margin {
		t.Errorf("runtime.GC returned with %v of the compiled loop left (collection %v, loop %v), under the %v a prompt collection leaves: the collection waited for compiled code", left, gc, loop, margin)
	}
	t.Logf("loop %v, collection %v, %v of the loop left when it returned", loop, gc, left)
}

// longBody is how many Wasm instructions longSrc's two long regions hold: half the 40000-instruction
// body that held a collection for minutes on #1962's CI (#1963).
const longBody = 20000

// longSrc's $loop(n, x) adds n to x longBody/4 times on each of n trips of one loop, so its loop's body
// is long. $calls(n, x) runs a short loop that calls $long on each of n trips, and $long adds its
// argument to itself longBody/2 times with no loop in it, so its function's body is long. Each add
// reads the one before it, so the work is as long as the code.
func longSrc() string {
	var s strings.Builder
	s.WriteString("(module\n")
	s.WriteString("  (func $loop (param $n i64) (param $x i64) (result i64)\n    block loop\n")
	s.WriteString("      local.get $n i64.eqz br_if 1\n")
	for range longBody / 4 {
		s.WriteString("      local.get $x local.get $n i64.add local.set $x\n")
	}
	s.WriteString("      local.get $n i64.const 1 i64.sub local.set $n\n      br 0 end end\n    local.get $x)\n")
	s.WriteString("  (func $calls (param $n i64) (param $x i64) (result i64)\n    block loop\n")
	s.WriteString("      local.get $n i64.eqz br_if 1\n      local.get $x call $long local.set $x\n")
	s.WriteString("      local.get $n i64.const 1 i64.sub local.set $n\n      br 0 end end\n    local.get $x)\n")
	s.WriteString("  (func $long (param $x i64) (result i64)\n    local.get $x\n")
	for range longBody / 2 {
		s.WriteString("    local.get $x i64.add\n")
	}
	s.WriteString("  ))")
	return s.String()
}

// A collection requested while compiled code runs a long loop body, or a short loop that calls a long
// function, returns while the code still has far to run, because each poll weighs its countdown by
// the instructions of its region (ADR 0206, Amendment 2, #1963). A poll that subtracted one charged a
// whole longBody-instruction trip as one instruction, so the countdown ran out once in PollInterval
// trips, far past the end of either run here, and the collection waited for the code.
//
// The trip count is fixed, so a slow runner stretches the run rather than shrinking what is left of it.
// With every weight one, neither run's countdown can run out: trips times the instructions a trip's
// polls charged is under PollInterval. With the weights, each runs out every few hundred trips.
//
// Neuters, run (2026-12-31, darwin/arm64). With every weight one, both runs failed: the collection
// returned 178µs and 385µs after the code did, having taken 345ms and 754ms. With the entry polls'
// weights one and the loops' kept, the long loop body passed and the long function failed; with the
// loops' one and the entry polls' kept, the reverse. Each row is its own site's witness.
//
// It carries the yield's repair too (#1965), though not deterministically. With the slow path calling
// runtime.Gosched directly, the long loop body's row failed on three of six Linux CI legs: a stack scan
// missed the microseconds Gosched left the goroutine runnable, and the collection took 356–610 ms of a
// run of 456–652 ms. The failure needs OS-level CPU contention, so the neuter's reading is ADR 0206's
// Amendment 3, from a loaded container, not a row here.
func TestACollectionDoesNotWaitForALongCompiledRegion(t *testing.T) {
	const trips = 300_000
	const margin = 100 * time.Millisecond // far above a call's return, far below either run
	if 2*trips >= PollInterval {          // with every weight one, a trip's polls charge at most two
		t.Fatalf("%d trips could run the countdown out with every weight one, so the neuter could pass", trips)
	}
	mod := compileWat(t, longSrc())
	for _, tc := range []struct {
		name string
		fn   int
	}{
		{"a long loop body", 0},
		{"a short loop calling a long function", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ci, err := mod.NewInstance(Binding{}, &testHost{})
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			done := make(chan time.Time, 1)
			go func() {
				var stop atomic.Bool
				if tr, err := ci.Call(tc.fn, 0, []uint64{trips, 1}, make([]uint64, 1), &stop, nil); err != nil || tr != TrapNone {
					t.Errorf("%s: %v, %v", tc.name, tr, err)
				}
				done <- time.Now()
			}()
			time.Sleep(50 * time.Millisecond) // the code is running
			gcStart := time.Now()
			runtime.GC()
			gcEnd := time.Now()
			end := <-done
			gc, run, left := gcEnd.Sub(gcStart), end.Sub(start), end.Sub(gcEnd)
			if left < margin {
				t.Errorf("runtime.GC returned with %v of the compiled run left (collection %v, run %v), under the %v a prompt collection leaves: the collection waited for compiled code", left, gc, run, margin)
			}
			t.Logf("run %v, collection %v, %v of the run left when it returned", run, gc, left)
		})
	}
}

// §3's stop reaches a call-free compiled loop: a stop request is read by the loop's own poll, which
// leaves to Go and calls poll, where the interpreter parks the thread. Here poll stands in for the
// park, recording that it ran and clearing the request. Its neuter is the poll removed: then nothing
// in the loop reads the request, and poll is never called.
func TestAStopRequestReachesACallFreeCompiledLoop(t *testing.T) {
	h := &testHost{}
	ci, err := compileWat(t, spinSrc).NewInstance(Binding{}, h)
	if err != nil {
		t.Fatal(err)
	}
	var stop atomic.Bool
	parked := make(chan struct{}, 1)
	poll := func() {
		stop.Store(false)
		select {
		case parked <- struct{}{}:
		default:
		}
	}
	h.poll = poll
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		if tr, err := ci.Call(0, 0, []uint64{1 << 33}, make([]uint64, 1), &stop, nil); err != nil || tr != TrapNone {
			t.Errorf("spin: %v, %v", tr, err)
		}
	}()
	time.Sleep(20 * time.Millisecond)
	stop.Store(true)
	select {
	case <-parked:
	case <-finished:
		t.Fatal("the loop finished without reaching the stop")
	case <-time.After(2 * time.Second):
		t.Fatal("the stop was not reached within 2s")
	}
	<-finished
}
