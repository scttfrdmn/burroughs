// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"strings"
	"testing"
)

// TestSection6OnBothWasip3Profiles is the witness for contract §6 R-1, R-2 and R-5 on both `wasip3` profiles, and R-4
// on the threaded one (W6 of the v0.24.0 plan, #1818; the census's rows `R-1`, `R-2` and `R-5` single and threaded,
// and `R-4` threaded, ADR 0191). R-3 is TestSection4BoundaryOnBothWasip3Profiles', whose B-MM-1 neuter is R-3's
// violation.
//   - **R-1:** batch readiness, as Scott's #1334 amendment states it: a guest drains every ready event without
//     blocking, by `waitable-set.poll` until NONE. On the threaded profile it also requires the wake: a wait blocked on
//     one agent returns when another agent makes an event ready on its set. The fork's netpollBreak is that wake, one
//     byte written into a stream whose read is joined to the netpoller's set.
//   - **R-2:** readiness is pulled by the guest's scheduler, never pushed into guest code. A Go program's `run` is a
//     sync lift, so its scheduler calls netpoll from findRunnable, and nothing else delivers an event.
//   - **R-4:** the loop is shared, with a handle table per instance that the instance's agents share (#1334's append).
//     The fork's threaded netpoller is one set used by every M, so an event is taken by whichever M polls.
//   - **R-5:** `waitable-set.wait` and `waitable-set.poll` are the guest's pull surface. Both deliver events here.
//
// **The guest is p3multim.go.txt, C3's server, on both profiles,** run in process through runC3InProcess: its stdout
// must equal p3multim.reading, which arm N took from stock Go.
//   - **single:** p3multim-1m.wasm, the fork's stock-shaped build, with no spawn door, an unshared memory and
//     GOMAXPROCS clamped to 1, on defaults;
//   - **threaded:** p3multim.wasm, the burroughsspawnp3 build, with `gate:cm-shared-memory` opted in;
//   - **threaded, gate off:** p3multim.wasm refused before any guest code runs, naming the gate.
//
// **The place-read is the async table's counts and the core instance's guest entries,** read after run has returned:
//   - **R-1, both profiles:** some agent took at least two events from one set by consecutive polls, with no NONE and
//     no wait of its own between them (`longestDrain`);
//   - **R-1, threaded:** at least one wait parked, then took a STREAM_READ that another agent's `stream.write` had
//     completed (`crossAgentWakes`);
//   - **R-2, both profiles:** the run made one boundary entry, the run call. Every other entry was a realloc inside a
//     host call or a spawned M's start (`GuestEntries`). interp's TestEveryGuestEntryIsCounted pins those as every
//     entry a run can make, so no entry delivered readiness;
//   - **R-4, threaded:** at least one event, taken by wait or by poll, was of a stream copy another agent had started
//     (`eventsTakenOffArmer`), on the one set every M shares;
//   - **R-5, both profiles:** at least one event by each of `waitable-set.wait` and `waitable-set.poll` (`waitResumes`
//     and `pollEvents`).
//
// On the single profile there is one agent, so both cross-agent counts must read 0. Each is checked as a bound on
// its counter.
//
// **The witness's limits.** R-1's shutdown wake, a wait ended by Close, is not read here: the run ends by its own exit,
// and Close's end of a blocked wait is crossagentwake_test.go's, on inline WAT. R-2's callback form, a stackless lift
// entered only after it returned WAIT or YIELD, is not read either. No committed fork guest has a threaded build of a
// served program, and that form is TestComponentEveryEntryIsACallOrACallbackAfterWaitOrYield's, on inline WAT, in the
// root package. armedBy and readiedBy are stamped on stream events only, which are the netpoller's I/O and its break.
// A future's or a subtask's event counts toward neither.
//
// The unneutered reading (2026-12-21, darwin/arm64, 10 runs): single reads a longest drain of 7, 119 events by poll
// and 27 or 28 by wait, with Boundary 1 and Reallocs 3. Threaded reads a longest drain of 6 or 7, 138 to 143 events
// by poll and 10 to 23 by wait. It has 5 to 9 cross-agent wakes and 32 to 73 events of another agent's copy, with
// Boundary 1, AgentStarts 4 or 5 and Reallocs 3. Under -race, 3 runs: single reads a longest drain of 7, 119 events by poll and 27
// by wait, and threaded a longest
// drain of 7, 136 to 142 events by poll, 17 to 30 by wait, 9 to 13 cross-agent wakes and 61 to 71 events of another
// agent's copy. Each count varies by run, and the test asserts only the bounds above.
//
// NEUTER, run (2026-12-21, darwin/arm64), R-1's batch: `waitable-set.poll` answers NONE to an agent's second
// consecutive poll that would take an event. **The output is still stock Go's.** Both profiles fail on R-1 alone:
// "longest drain 1".
// NEUTER, run, R-1's wake: `stream.write`'s copy into a guest's pending read arms the read with the reader's set
// detached, so the event is neither queued nor woken. Run on threaded only, whose break is that write: it parks under
// the HTTP load, "GET /work?id=59: … Client.Timeout exceeded", PeakLiveAgents 5, with 4 goroutines in
// memory.atomic.wait32.
// NEUTER, run, R-2: interp's `CanonCaller.Blocking`, at each guest instance's tenth blocking call, enters the guest's
// `cabi_realloc` through `invokeIndex` after the call's blocking part returns: a push. Threaded's output is still stock Go's, and it
// fails on R-2 alone, "2 boundary entries during the run, want 1". Single's one M is stalled by the entry, and its
// first request times out: "GET /work?id=0: … Client.Timeout exceeded".
// NEUTER, run, R-4: `waitable-set.poll` traps on a set another agent made, the per-agent table K1 ruled out. It fires
// once, a poll by agent 4 on the set agent 2 made, and threaded parks at its first request, "GET /work?id=0: …
// Client.Timeout exceeded", PeakLiveAgents 4, ExecutingAgents 0. Single passes.
// NEUTER, run, R-5: `waitable-set.poll` always answers NONE. **The output is still stock Go's**, every event taken by
// wait: 147 on single and 159 on threaded. Both fail on R-1, "longest drain 0", and on R-5, "0 events by
// waitable-set.poll".
func TestSection6OnBothWasip3Profiles(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	for _, c := range []struct {
		profile, name, gate string
		threaded            bool
	}{
		{"single", "p3multim-1m", "", false},
		{"threaded", "p3multim", "1", true},
	} {
		t.Run(c.profile, func(t *testing.T) {
			t.Setenv(cmSharedMemoryGateEnv, c.gate)
			r := runC3InProcess(t, c.name)
			h, e := r.async, r.entries
			drain, polls, waits := h.longestDrain.Load(), h.pollEvents.Load(), h.waitResumes.Load()
			wakes, offArmer := h.crossAgentWakes.Load(), h.eventsTakenOffArmer.Load()
			t.Logf("%s: longest drain %d; %d events by poll, %d by wait; %d cross-agent wakes; %d events of another "+
				"agent's copy; entries during run: %d boundary, %d agent starts, %d reallocs", c.profile, drain, polls,
				waits, wakes, offArmer, e.Boundary, e.AgentStarts, e.Reallocs)
			if drain < 2 {
				t.Errorf("R-1 %s: no agent took two events from one set by consecutive polls (longest drain %d)",
					c.profile, drain)
			}
			if polls == 0 || waits == 0 {
				t.Errorf("R-5 %s: %d events by waitable-set.poll and %d by waitable-set.wait, want at least one each",
					c.profile, polls, waits)
			}
			if e.Boundary != 1 {
				t.Errorf("R-2 %s: %d boundary entries during the run, want 1, the run call: another entry was made",
					c.profile, e.Boundary)
			}
			if !c.threaded {
				if e.AgentStarts != 0 || wakes != 0 || offArmer != 0 {
					t.Errorf("single: %d agent starts, %d cross-agent wakes and %d events of another agent's copy, with "+
						"one agent: want 0 each", e.AgentStarts, wakes, offArmer)
				}
				return
			}
			if wakes == 0 {
				t.Errorf("R-1 threaded: no wait parked and then took an event another agent's stream.write made ready")
			}
			if offArmer == 0 {
				t.Errorf("R-4 threaded: no M took an event of a stream copy another M had started")
			}
		})
	}
	t.Run("threaded, gate off", func(t *testing.T) {
		t.Setenv(cmSharedMemoryGateEnv, "")
		in, err := InstantiateWithHost(readForkP3(t, "p3multim"), NewHost(nil, nil, nil))
		if err == nil {
			in.Close()
			t.Fatal("p3multim instantiated with gate:cm-shared-memory off")
		}
		if !strings.Contains(err.Error(), "gate:cm-shared-memory") {
			t.Errorf("the refusal does not name gate:cm-shared-memory: %v", err)
		}
	})
}
