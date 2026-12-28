//go:build burroughs_compiler && arm64 && (linux || darwin)

package compile

import (
	"runtime"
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

// A collection requested while a call-free compiled loop runs returns long before the loop ends,
// because the poll's countdown leaves to Go and yields (ADR 0202's yield). Its neuter is the countdown
// removed: the collection then waits for the loop.
func TestACollectionDoesNotWaitForACallFreeCompiledLoop(t *testing.T) {
	ci, err := compileWat(t, spinSrc).NewInstance(Binding{}, &testHost{})
	if err != nil {
		t.Fatal(err)
	}
	// Calibrate: the loop must run far longer than the bound the collection is held to.
	const n = 1 << 31
	start := time.Now()
	done := make(chan time.Duration, 1)
	go func() {
		var stop atomic.Bool
		if tr, err := ci.Call(0, 0, []uint64{n}, make([]uint64, 1), &stop, nil); err != nil || tr != TrapNone {
			t.Errorf("spin: %v, %v", tr, err)
		}
		done <- time.Since(start)
	}()
	time.Sleep(50 * time.Millisecond) // the loop is running
	gcStart := time.Now()
	runtime.GC()
	gc := time.Since(gcStart)
	loop := <-done
	if loop < 500*time.Millisecond {
		t.Fatalf("the loop ran %v, too short to tell a waiting collection from a prompt one", loop)
	}
	if gc > loop/4 {
		t.Errorf("runtime.GC took %v while the loop ran %v: the collection waited for compiled code", gc, loop)
	}
	t.Logf("loop %v, collection %v", loop, gc)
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
