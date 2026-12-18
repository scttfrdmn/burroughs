// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"os"
	"sync"
	"testing"
	"time"
)

// TestACloseInsideASuspensionsSegmentEndEndsItsThread is grave #1734's witness. An async lower of an async-typed sync
// lift returns at the callee's first block (ADR 0183's point 1). Until ADR 0185 the callee's Thread ended the segment
// before it marked itself parked or waiting. A Close the caller made in between found the Thread running, skipped it,
// and left it parked once it marked itself: Close then took the core instance's 10s quiesce interval, and the callee's
// goroutine never returned. TestCloseEndsASuspendedSyncCalleesGoroutine reached that once, on a loaded runner.
//
// The seams hold the window open every run. afterSegmentEnd holds the callee at its segment's end until
// afterCloseSweep says Close's sweep has run. Since ADR 0185's point 4 that end follows the mark, so the sweep finds
// the Thread marked. wasmtime 49.0.3 reads 1, STARTED, for each call: async-sync-lift's committed reading records it,
// and the `wait` fixture read the same, by `--invoke`.
//
//   - **The `suspend` row** blocks in thread.suspend, so it parks (`park`). Either repair ends it: the mark before the
//     end, or park's late kill, whose own witness is TestAMarkMadeAfterClosesSweepIsKilled's `park` row. NEUTER, run:
//     end the segment before the mark again and drop park's late kill, and Close takes 10s, and the goroutine has not
//     returned 5s after, 2 of 2. Either alone passes.
//   - **The `wait` row** blocks in a waitable-set.wait on an empty set (`suspending`). Its wait ends on the agent's
//     context, which the core instance's Close cancels, so it needs no late kill and passed without one. It is the
//     property's witness on that path. NEUTER, run: drop the context case from waitableSetWait's fn, and Close takes
//     10s, and the goroutine has not returned 5s after.
func TestACloseInsideASuspensionsSegmentEndEndsItsThread(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	t.Setenv(cmThreadsGateEnv, "1")
	rows := []struct{ name, fixture, export string }{
		{"suspend", "async-sync-lift.wasm", "suspended"},
		{"wait", "async-sync-lift-wait.wasm", "waiting"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			b, err := os.ReadFile("testdata/" + row.fixture)
			if err != nil {
				t.Fatalf("the committed fixture is missing: %v", err)
			}
			returned := make(chan struct{})
			var retOnce sync.Once
			ret := func() { retOnce.Do(func() { close(returned) }) }
			afterSyncLiftReturn.Store(&ret)
			swept := make(chan struct{})
			var sweptOnce sync.Once
			sweep := func() { sweptOnce.Do(func() { close(swept) }) }
			afterCloseSweep.Store(&sweep)
			// held is whether the callee's segment end waited for the sweep, so a row whose window was not held fails
			// rather than passes over nothing.
			held := make(chan bool, 1)
			var holdOnce sync.Once
			hold := func() {
				holdOnce.Do(func() {
					select {
					case <-swept:
						held <- true
					case <-time.After(10 * time.Second): // a harness bound on Close starting, not a measurement
						held <- false
					}
				})
			}
			afterSegmentEnd.Store(&hold)
			t.Cleanup(func() {
				afterSyncLiftReturn.Store(nil)
				afterCloseSweep.Store(nil)
				afterSegmentEnd.Store(nil)
			})
			in, err := Instantiate(b)
			if err != nil {
				t.Fatalf("instantiate: %v", err)
			}
			res, err := in.CallValues(row.export)
			if err != nil {
				in.Close()
				t.Fatalf("%s(): %v; wasmtime reads 1", row.export, err)
			}
			if v, ok := res[0].U32(); !ok || v != 1 {
				in.Close()
				t.Fatalf("%s() = %v; wasmtime reads 1", row.export, res)
			}
			start := time.Now()
			in.Close()
			took := time.Since(start)
			select {
			case <-returned:
			case <-time.After(5 * time.Second):
				t.Fatalf("Close took %v, and the suspended callee's goroutine had not returned 5s after it", took)
			}
			if !<-held {
				t.Fatal("the callee's segment end did not wait for Close's sweep, so the window this witness is about was not held")
			}
			if took > 5*time.Second {
				t.Fatalf("Close took %v: it waited out an instance it could not quiesce", took)
			}
		})
	}
}

// TestAMarkMadeAfterClosesSweepIsKilled is grave #1734's repair at each place a Thread parks in a bare select, on a
// table Close has swept (`closeParked`). Each row's control makes the same mark on an open table, which leaves it as
// it was. Since ADR 0185's point 4 every park marks its Thread before its segment ends, so all three are reached by a
// Close from another goroutine while a call runs, which no seam here holds open. The `park` row was the mark the
// end-to-end witness reached until then.
func TestAMarkMadeAfterClosesSweepIsKilled(t *testing.T) {
	closedKill := func(ch chan struct{}) bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
	table := func(closed bool) *threadTable {
		tt := &threadTable{array: []*cmThread{nil}}
		if closed {
			tt.closeParked()
		}
		return tt
	}
	implicit := func() *cmThread {
		th := &cmThread{implicit: true}
		th.owner = th
		return th
	}
	for _, closed := range []bool{false, true} {
		name := map[bool]string{false: "open", true: "closed"}[closed]
		t.Run("park/"+name, func(t *testing.T) {
			tt, th := table(closed), implicit()
			tt.park(th, threadSuspended)
			if killed := th.state == threadKilled && closedKill(th.kill); killed != closed {
				t.Fatalf("park on a %s table: state %v, kill closed %v", name, th.state, closedKill(th.kill))
			}
		})
		t.Run("parkLent/"+name, func(t *testing.T) {
			tt, th := table(closed), implicit()
			tt.parkLent(th, threadSuspended)
			if killed := th.state == threadKilled && closedKill(th.kill); killed != closed {
				t.Fatalf("parkLent on a %s table: state %v, kill closed %v", name, th.state, closedKill(th.kill))
			}
		})
		t.Run("add/"+name, func(t *testing.T) {
			tt := table(closed)
			th := &cmThread{state: threadSuspended, resume: make(chan error, 1), kill: make(chan struct{})}
			tt.add(th)
			if killed := th.state == threadKilled && closedKill(th.kill); killed != closed {
				t.Fatalf("add on a %s table: state %v, kill closed %v", name, th.state, closedKill(th.kill))
			}
		})
	}
}
