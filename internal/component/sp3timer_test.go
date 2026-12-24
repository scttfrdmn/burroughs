// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"strings"
	"testing"
	"time"
)

// TestSP3TimerWakesArriveAsSetEventsOnBothWasip3Profiles is the witness for contract §3 SP-3 on both `wasip3`
// profiles (W3 of the v0.24.0 plan, #1815; the census's rows `SP-3 single` and `SP-3 threaded`, ADR 0191). SP-3 asks
// for a deadline/timer wake facility as a first-class API, whose delivery is disjoint from guest-visible
// synchronization state: engine timer machinery must not write where the guest's scheduler notes are.
//
// **Every Go timer on `wasip3` is `wasi:clocks/monotonic-clock#wait-for`.** The fork's netpoller async-lowers it, joins
// the subtask to its waitable set beside the I/O it has outstanding, and blocks in the sync `waitable-set.wait`. The
// host's timer (`hostWait.fire`) resolves the subtask RETURNED with no result, so it writes no guest memory. The wake
// reaches the guest as a SUBTASK event, which `waitable-set.wait` stores, on the guest's own agent, at the pointer the
// guest passed. No note of the guest's is written.
//
// The guest is p3sleep.go.txt, built twice by the fork. A goroutine parks reading an os.Pipe while main sleeps five
// times for 20 ms, so each sleep's timer is the only thing that can end the netpoller's wait. Then main writes the
// pipe. It runs in process, through InstantiateWithHost and CallRun, the two calls `Component.Run` makes (component.go),
// so the test can hold the instance's async table. Its oracle is stock Go's output: arm N builds p3sleep.go.txt
// natively each run, and each profile's stdout must equal it.
//   - **single:** p3sleep.wasm, stock-shaped with no spawn door, on defaults;
//   - **threaded:** p3sleep-spawn.wasm, the burroughsspawnp3 build of the same source, with `gate:cm-shared-memory`
//     opted in;
//   - **threaded, gate off:** p3sleep-spawn.wasm refused before any guest code runs, naming the gate.
//
// **Why not p3multim:** its only timers are its /work handlers' 1 ms sleeps, which expire before the scheduler
// reaches the netpoller whenever the interpreter is slow. Under -race (2026-12-21, darwin/arm64) p3multim-1m registered
// none, 0 fired, and p3multim's count fell from 9 to 2 between two runs.
//
// **The place-read is the guest instance's three timer counts**, read after run has returned:
//   - at least one clock wait's RETURNED event was delivered by `waitable-set.wait` or `waitable-set.poll`. Only a
//     timer's fire makes that event (`subtask.clockWait`): a cancel resolves the subtask CANCELLED, and a deadline
//     already past resolves inline, with no subtask;
//   - no more such events were delivered than timers fired.
//
// The unneutered reading (2026-12-21, darwin/arm64): each profile 5 fired, 5 delivered by wait, none by poll, plain and
// under -race. The test asserts only the bounds above.
//
// NEUTER, run (2026-12-21, darwin/arm64): `waitUntilMark` made sync-shaped, sleeping out the duration in the lower and
// resolving inline, so no subtask is left for a set. **Both profiles still give stock Go's stdout**, and each fails on
// the place-read alone: "no timer's wake reached the guest as a waitable-set event (0 timers fired)".
// NEUTER, run: `hostWait.fire` claims its wait and never resolves it, so the delivery is withheld. Neither profile's
// run returns. Each fails at forkP3HangGuard: "1 goroutine(s) parked in waitable-set.wait's select … with 0
// wait-for/wait-until timer(s) pending".
//
// **A hang's report names its place (#1871).** The threaded profile has hung on CI, each occurrence recorded on
// #1871, parked in `waitable-set.wait` with no timer pending and its set's two readable stream ends copying with no event. That
// dump cannot tell a netpoll break that was never written from one written whose read the engine never completed.
// So the guard prints the guest's stdout so far, which names the last sleep that returned, and the guest's last
// async built-in calls (builtinTrace). The trace shows whether a `stream.write` followed the netpoller's last
// `waitable-set.wait`, and what it returned. The run's stdout and stderr are behind a mutex, because the guard
// reads them while the guest's agents may still be writing.
func TestSP3TimerWakesArriveAsSetEventsOnBothWasip3Profiles(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	wantOut, wantErr, nerr := runNativeGoTxt(t, "p3sleep")
	if nerr != nil || wantErr != "" {
		t.Fatalf("arm N: stock Go's p3sleep: %v (stderr %q)", nerr, wantErr)
	}
	for _, c := range []struct {
		profile, name, gate string
	}{
		{"single", "p3sleep", ""},
		{"threaded", "p3sleep-spawn", "1"},
	} {
		t.Run(c.profile, func(t *testing.T) {
			t.Setenv(cmSharedMemoryGateEnv, c.gate)
			var out, errb lockedBuffer
			tr := &builtinTrace{}
			builtinWrap = tr.wrap // this instantiation's walk only (no test in the package runs in parallel)
			in, err := InstantiateWithHost(readForkP3(t, c.name), NewHost(&out, &errb, nil))
			builtinWrap = nil
			if err != nil {
				t.Fatalf("%s did not instantiate: %v", c.name, err)
			}
			defer in.Close()
			type result struct {
				code int
				err  error
			}
			done := make(chan result, 1)
			go func() { code, err := in.CallRun(); done <- result{code, err} }()
			select {
			case r := <-done:
				if r.err != nil || r.code != 0 {
					t.Fatalf("%s: run: exit %d, %v (stdout %q, stderr %q)", c.name, r.code, r.err, out.String(),
						errb.String())
				}
			case <-time.After(forkP3HangGuard):
				t.Fatalf("%s's run did not return within %v. %s\nthe guest's stdout so far: %q",
					c.name, forkP3HangGuard, forkP3Place(goroutineStacks(), in.w, tr), out.String())
			}
			if out.String() != wantOut || errb.String() != "" {
				t.Errorf("%s: stdout %q, stderr %q; want stock Go's stdout %q and no stderr", c.name, out.String(),
					errb.String(), wantOut)
			}
			h := in.w.async
			fired := h.timersFired.Load()
			byWait, byPoll := h.timerEventsByWait.Load(), h.timerEventsByPoll.Load()
			t.Logf("SP-3 %s: %d timers fired; their events delivered %d by waitable-set.wait, %d by waitable-set.poll",
				c.profile, fired, byWait, byPoll)
			if byWait+byPoll == 0 {
				t.Errorf("SP-3 %s: no timer's wake reached the guest as a waitable-set event (%d timers fired)",
					c.profile, fired)
			}
			if byWait+byPoll > fired {
				t.Errorf("SP-3 %s: %d timer events delivered, more than the %d timers that fired", c.profile,
					byWait+byPoll, fired)
			}
		})
	}
	t.Run("threaded, gate off", func(t *testing.T) {
		t.Setenv(cmSharedMemoryGateEnv, "")
		in, err := InstantiateWithHost(readForkP3(t, "p3sleep-spawn"), NewHost(nil, nil, nil))
		if err == nil {
			in.Close()
			t.Fatal("p3sleep-spawn instantiated with gate:cm-shared-memory off")
		}
		if !strings.Contains(err.Error(), "gate:cm-shared-memory") {
			t.Errorf("the refusal does not name gate:cm-shared-memory: %v", err)
		}
	})
}
