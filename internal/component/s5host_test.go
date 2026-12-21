// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"strings"
	"testing"
	"time"
)

// TestSection5OnBothWasip3Profiles is the witness for contract §5 H-2 on both `wasip3` profiles, and H-1 and H-4 on
// the threaded one (W5 of the v0.24.0 plan, #1817; the census's rows `H-2` single and threaded, `H-1` and `H-4`
// threaded, ADR 0191).
//   - **H-2:** host calls do not re-enter the guest on the caller's stack, beyond the canon options' realloc and
//     post-return (Scott's #694 amendment). Go's runtime start calls get-arguments and get-environment, which return
//     lists, so the host enters the guest's `cabi_realloc` on the calling agent's stack to place them.
//   - **H-4:** a `waitable-set.wait` suspends its calling agent only, and siblings stay runnable. A spawned M has no
//     callback lift, so its waits on readiness suspend. The fork's threaded netpoller is one waitable set shared by
//     every M, so under p3multim's HTTP load one M suspends in `waitable-set.wait` while others run handlers.
//   - **H-1:** a blocking host call blocks its thread only. H-4 puts its built-ins under H-1's guarantee by reference,
//     and they are the only blocking the fork's threaded runtime does here outside a futex wait. Its one blocking
//     import, usleep's sync-lowered `wait-for` (os_wasip3.go), is not called in these runs: `syncLowerBlocks` is
//     logged, and reads 0.
//
// H-3, for a thread parked in a blocking host call, is an extension for both profiles, for that last reason.
//
// **The guests run in process,** through InstantiateWithHost and CallRun, the two calls `Component.Run` makes
// (component.go), so the test can hold the core instance and the async table. Their oracle is stock Go's output.
//   - **single and threaded:** p3stdin.go.txt, F5's stdin witness, on an empty stdin: p3stdin.wasm, F5's stock-shaped
//     build, on defaults, and p3stdin-spawn.wasm, the burroughsspawnp3 build of the same source, with
//     `gate:cm-shared-memory` opted in. Arm N builds p3stdin.go.txt natively each run, and each stdout must equal it;
//   - **threaded, under load:** p3multim.wasm through runC3InProcess, C3's arm, whose stdout must equal
//     p3multim.reading, which arm N took from stock Go;
//   - **threaded, gate off:** p3stdin-spawn.wasm refused before any guest code runs, naming the gate.
//
// **The place-read is the engine's counts**, read once run has returned and Close has:
//   - **H-2, on p3stdin:** the core instance's `GuestEntries` across the run. Boundary is 1, the `run` call, since this
//     guest declares no post-return. AgentStarts is each spawned M's start, on a goroutine of its own and not a
//     caller's stack: 0 on single, at least 1 on threaded. Reallocs, the entries made inside host calls, is at least
//     1. interp's TestEveryGuestEntryIsCounted pins that these three are every entry a run makes, so the read is the
//     clause's: every entry made during a host call was the realloc. interp's TestAHostFunctionHasNoPathBackIntoTheGuest
//     pins that no method a host function holds enters guest code but `Realloc`, and
//     TestTheAdapterEntersOnlyItsNamedGuestFunctions pins this package's sites.
//   - **H-4 and H-1, on p3multim:** at least one `waitable-set.wait` during which another agent finished a host call
//     (`waitSuspendsOvertaken`). So a sibling ran Go code to a host call and back while one M was suspended.
//
// **p3stdin's threaded run is not H-4's witness**, though it was in this PR's first draft. Its one suspension is the
// netpoller's at exit, with an hour's timer pending. On CI's runners it was not there to read: macOS had not yet
// suspended when run returned, and on Linux the run's own exit had ended it.
//
// The unneutered reading (2026-12-21, darwin/arm64): p3stdin reads Boundary 1 and Reallocs 2 on both profiles, and
// AgentStarts 2 on threaded. p3multim reads 13 to 26 waits, of which 9 to 18 were overtaken. Under -race the readings
// are the same. Each count varies by run, and the test asserts only the bounds above.
//
// NEUTER, run (2026-12-21, darwin/arm64), H-2: interp's callAdapter, before each canon call with a realloc option,
// also enters the realloc's instance at that function through `invokeIndex`, a second kind of entry from inside a host
// call. **The output is still stock Go's.** Both profiles fail on H-2 alone: "3 boundary entries during the run, want
// 1".
// NEUTER, run, H-4 and H-1: a package mutex in interp, taken by `callAdapter` around every canon call and so held
// across a suspension, the global loop H-1 forbids. p3multim passes its CPU rendezvous, 4 of 4, then parks under the
// HTTP load: "GET /work?id=57: … Client.Timeout exceeded", with PeakLiveAgents 4.
func TestSection5OnBothWasip3Profiles(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	wantOut, wantErr, nerr := runNativeGoTxt(t, "p3stdin")
	if nerr != nil || wantErr != "" {
		t.Fatalf("arm N: stock Go's p3stdin: %v (stderr %q)", nerr, wantErr)
	}
	for _, c := range []struct {
		profile, name, gate string
		threaded            bool
	}{
		{"single", "p3stdin", "", false},
		{"threaded", "p3stdin-spawn", "1", true},
	} {
		t.Run(c.profile, func(t *testing.T) {
			t.Setenv(cmSharedMemoryGateEnv, c.gate)
			var out, errb lockedBuffer
			in, err := InstantiateWithHost(readForkP3(t, c.name), NewHost(&out, &errb, nil))
			if err != nil {
				t.Fatalf("%s did not instantiate: %v", c.name, err)
			}
			defer in.Close()
			core := coreInstanceWithExport(in, "memory")
			if core == nil {
				t.Fatalf("no core instance of %s exports memory", c.name)
			}
			before := core.GuestEntries()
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
				t.Fatalf("%s's run did not return within %v. %s", c.name, forkP3HangGuard,
					forkP3Place(goroutineStacks(), in.w, &builtinTrace{}))
			}
			after := core.GuestEntries()
			if out.String() != wantOut || errb.String() != "" {
				t.Errorf("%s: stdout %q, stderr %q; want stock Go's stdout %q and no stderr", c.name, out.String(),
					errb.String(), wantOut)
			}
			boundary, starts := after.Boundary-before.Boundary, after.AgentStarts-before.AgentStarts
			reallocs := after.Reallocs - before.Reallocs
			t.Logf("H-2 %s: entries during run: %d boundary, %d agent starts, %d reallocs; %d blocking sync lowers",
				c.profile, boundary, starts, reallocs, in.w.async.syncLowerBlocks.Load())
			if boundary != 1 {
				t.Errorf("H-2 %s: %d boundary entries during the run, want 1, the run call: another entry was made",
					c.profile, boundary)
			}
			if reallocs == 0 {
				t.Errorf("H-2 %s: no host call entered the guest's realloc, so the carve-out was not reached", c.profile)
			}
			switch {
			case !c.threaded && starts != 0:
				t.Errorf("H-2 %s: %d agent starts on the single profile, want 0", c.profile, starts)
			case c.threaded && starts == 0:
				t.Errorf("H-2 %s: no spawned M started", c.profile)
			}
		})
	}
	t.Run("threaded, under load", func(t *testing.T) {
		t.Setenv(cmSharedMemoryGateEnv, "1")
		r := runC3InProcess(t, "p3multim")
		h := r.async
		waits, overtaken := h.waitSuspends.Load(), h.waitSuspendsOvertaken.Load()
		t.Logf("H-4 threaded: %d waitable-set.waits, %d overtaken by a sibling's host call; %d blocking sync lowers",
			waits, overtaken, h.syncLowerBlocks.Load())
		if overtaken == 0 {
			t.Errorf("H-4 threaded: no sibling finished a host call while an M was suspended in waitable-set.wait "+
				"(%d waits)", waits)
		}
	})
	t.Run("threaded, gate off", func(t *testing.T) {
		t.Setenv(cmSharedMemoryGateEnv, "")
		in, err := InstantiateWithHost(readForkP3(t, "p3stdin-spawn"), NewHost(nil, nil, nil))
		if err == nil {
			in.Close()
			t.Fatal("p3stdin-spawn instantiated with gate:cm-shared-memory off")
		}
		if !strings.Contains(err.Error(), "gate:cm-shared-memory") {
			t.Errorf("the refusal does not name gate:cm-shared-memory: %v", err)
		}
	})
}
