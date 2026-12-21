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
//   - **H-4:** a `waitable-set.wait` suspends its calling agent only. Siblings stay runnable, and the suspension is
//     ended by another agent, by Close or by a fault. A spawned M has no callback lift, so its waits on readiness
//     suspend. p3stdin's main starts a goroutine that sleeps for an hour, so when main returns, the runtime's netpoller
//     M is suspended in `waitable-set.wait` with that timer in its set.
//   - **H-1:** a blocking host call blocks its thread only. H-4 puts its built-ins under H-1's guarantee by reference,
//     and they are the only blocking the fork's threaded runtime does here outside a futex wait. Its one blocking
//     import, usleep's sync-lowered `wait-for` (os_wasip3.go), is not called in this run: `syncLowerBlocks` is 0.
//
// H-3, for a thread parked in a blocking host call, is an extension for both profiles, for that last reason. Close's
// end of a built-in's suspension is H-4's own sentence, read below. Its end of a futex wait is §2 T-5.4's, in
// TestThreadedProfileReachesSection2.
//
// The guest is p3stdin.go.txt, F5's stdin witness, on an empty stdin. It runs in process, through InstantiateWithHost
// and CallRun, the two calls `Component.Run` makes (component.go), so the test can hold the core instance and the
// async table. Its oracle is stock Go's output: arm N builds p3stdin.go.txt natively each run, on an empty stdin, and
// each profile's stdout must equal it.
//   - **single:** p3stdin.wasm, F5's stock-shaped build, on defaults;
//   - **threaded:** p3stdin-spawn.wasm, the burroughsspawnp3 build of the same source, with `gate:cm-shared-memory`
//     opted in;
//   - **threaded, gate off:** p3stdin-spawn.wasm refused before any guest code runs, naming the gate.
//
// **The place-read is the engine's counts**, read once run has returned and Close has:
//   - **H-2:** the core instance's `GuestEntries` across the run. Boundary is 1, the `run` call, since this guest
//     declares no post-return. AgentStarts is each spawned M's start, on a goroutine of its own and not a caller's
//     stack: 0 on single, at least 1 on threaded. Reallocs, the entries made inside host calls, is at least 1.
//     interp's TestEveryGuestEntryIsCounted pins that these three are every entry a run makes, so the read is the
//     clause's: every entry made during a host call was the realloc. interp's TestAHostFunctionHasNoPathBackIntoTheGuest
//     pins that no method a host function holds enters guest code but `Realloc`, and
//     TestTheAdapterEntersOnlyItsNamedGuestFunctions pins this package's sites.
//   - **H-4 and H-1, threaded:** at least one `waitable-set.wait` during which another agent finished a host call
//     (`waitSuspendsOvertaken`). So a sibling ran Go code to a host call and back while one M was suspended.
//   - **H-4's end by Close, threaded:** no wait had ended with no event when run returned with exit 0, and at least one
//     had once Close returned (`waitSuspendsAborted`). So Close ended it, not a trap. The core instance's `Fault` is
//     not the discriminator, because a Close that ends a parked agent through the component's kill is recorded there
//     as a thread trap in 3 runs of 10 (#1825).
//
// The unneutered reading (2026-12-21, darwin/arm64): on both profiles Boundary 1 and Reallocs 2. On threaded,
// AgentStarts 2, and one wait, overtaken and ended by Close. The same in 20 runs of 20, and under -race in 4 of 4.
//
// NEUTER, run (2026-12-21, darwin/arm64), H-2: interp's callAdapter, before each canon call with a realloc option,
// also enters the realloc's instance at that function through `invokeIndex`, a second kind of entry from inside a host
// call. **The output is still stock Go's.** Both profiles fail on H-2 alone: "3 boundary entries during the run, want
// 1".
// NEUTER, run, H-4 and H-1: a package mutex in interp, taken by `callAdapter` around every canon call and so held
// across a suspension, the global loop H-1 forbids. The threaded run parks: "run did not return within 20s", the run's
// goroutine in sync.Mutex.Lock at callAdapter, while one M is suspended in waitable-set.wait's select with the hour's
// timer pending.
// NEUTER, run, H-4's end by Close: `waitable-set.wait`'s three teardown arms removed (the context, the abort and the
// store lock), so only a member's wake ends it. The core instance's Close gives up at its 10 s quiesce bound
// (`closeQuiesceInterval`) with the M still in the select, and the test fails on both H-4 reads: "no sibling finished a
// host call while an M was suspended", since the suspension never ended, and "Close ended no suspended
// waitable-set.wait".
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
			closing := false
			defer func() {
				if !closing {
					in.Close()
				}
			}()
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
			abortedAtReturn := in.w.async.waitSuspendsAborted.Load()
			// Close is bounded, because ending a suspended wait is H-4's subject: a teardown that never ends one fails
			// here, naming the place, rather than hanging the test binary.
			closing = true
			closed := make(chan struct{})
			go func() { in.Close(); close(closed) }()
			select {
			case <-closed:
			case <-time.After(forkP3HangGuard):
				t.Fatalf("%s: Close did not return within %v after run returned. %s", c.name, forkP3HangGuard,
					forkP3Place(goroutineStacks(), in.w, &builtinTrace{}))
			}
			if out.String() != wantOut || errb.String() != "" {
				t.Errorf("%s: stdout %q, stderr %q; want stock Go's stdout %q and no stderr", c.name, out.String(),
					errb.String(), wantOut)
			}

			boundary, starts := after.Boundary-before.Boundary, after.AgentStarts-before.AgentStarts
			reallocs := after.Reallocs - before.Reallocs
			h := in.w.async
			t.Logf("H-2 %s: entries during run: %d boundary, %d agent starts, %d reallocs", c.profile, boundary, starts,
				reallocs)
			t.Logf("H-4 %s: %d waitable-set.waits, %d overtaken by a sibling's host call, %d ended with no event; "+
				"%d blocking sync lowers", c.profile, h.waitSuspends.Load(), h.waitSuspendsOvertaken.Load(),
				h.waitSuspendsAborted.Load(), h.syncLowerBlocks.Load())
			if boundary != 1 {
				t.Errorf("H-2 %s: %d boundary entries during the run, want 1, the run call: another entry was made",
					c.profile, boundary)
			}
			if reallocs == 0 {
				t.Errorf("H-2 %s: no host call entered the guest's realloc, so the carve-out was not reached", c.profile)
			}
			if !c.threaded {
				if starts != 0 {
					t.Errorf("H-2 %s: %d agent starts on the single profile, want 0", c.profile, starts)
				}
				return
			}
			if starts == 0 {
				t.Errorf("H-2 %s: no spawned M started", c.profile)
			}
			if h.waitSuspendsOvertaken.Load() == 0 {
				t.Errorf("H-4 %s: no sibling finished a host call while an M was suspended in waitable-set.wait "+
					"(%d waits)", c.profile, h.waitSuspends.Load())
			}
			if abortedAtReturn != 0 {
				t.Errorf("H-4 %s: %d waits had ended with no event before run returned, which only a trap does",
					c.profile, abortedAtReturn)
			}
			if h.waitSuspendsAborted.Load() == abortedAtReturn {
				t.Errorf("H-4 %s: Close ended no suspended waitable-set.wait (%d waits)", c.profile,
					h.waitSuspends.Load())
			}
		})
	}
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
