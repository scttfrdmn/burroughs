// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// bmmPiece is the size of each write of p3cat.stdin into the run's stdin pipe, so every host Read of stdin is short
// and returns only once the test has written, while the guest's read waits.
const bmmPiece = 1000

// TestSection4BoundaryOnBothWasip3Profiles is the witness for contract §4 B-MM-1 and B-MM-3 on both `wasip3` profiles
// (W4 of the v0.24.0 plan, #1816; the census's rows `B-MM-1` and `B-MM-3`, single and threaded, ADR 0191).
//   - **B-MM-1:** every host→guest transition is an acquire edge over the whole shared address space. A Go program's
//     stdin is `read-via-stream`: its read parks in `waitable-set.wait`, the host's producer reads the source on a
//     goroutine of its own, and that goroutine writes the payload into the guest's buffer (`copyIntoLocked`). The guest
//     reads it after its wait returns, so the bytes reach it only through that transition's edge.
//   - **B-MM-3:** no engine lock is held across a guest resume. Every Go program on `wasip3` resumes after every
//     `waitable-set.wait`.
//
// **It is also §6 R-3's witness** (W6 of the plan, #1818; the census's rows `R-3`, single and threaded): readiness
// delivery observes B-MM-1, so a stream read's payload is visible to the agent that takes its event. The guest's read
// ends in a STREAM_READ event, which its netpoller takes by `waitable-set.wait` or `waitable-set.poll`, and it reads
// its buffer only after that. The B-MM-1 neuter
// below is R-3's violation: the payload lands after its event is published, and the output changes.
//
// The guest is p3stdin.go.txt, F5's stdin witness, which reads all of stdin and prints its byte count, a checksum, its
// line count and its first line. It is fed p3cat.stdin through an io.Pipe in bmmPiece-byte writes, so each host Read is
// short and returns only after the guest's read has parked. It runs in process, through InstantiateWithHost and
// CallRun, the two calls `Component.Run` makes (component.go), so the test can hold the instance's async table. Its
// oracle is stock Go's output: arm N builds p3stdin.go.txt natively each run, on the same stdin, and each profile's
// stdout must equal it.
//   - **single:** p3stdin.wasm, F5's stock-shaped build, on defaults;
//   - **threaded:** p3stdin-spawn.wasm, the burroughsspawnp3 build of the same source, with `gate:cm-shared-memory`
//     opted in;
//   - **threaded, gate off:** p3stdin-spawn.wasm refused before any guest code runs, naming the gate.
//
// **The place-read is the guest instance's two §4 counts**, read after run has returned:
//   - **B-MM-1:** at least one stdin byte was written into the guest's buffer by a delivery that ran off the reading
//     agent's goroutine, under the run slot or in a free instance (`bytesCopiedOffAgent`). The stdout's checksum shows
//     that every byte arrived intact;
//   - **B-MM-3:** at least one `waitable-set.wait` resumed its agent with an event (`waitResumes`). That the table's
//     lock is free at each resume is what the run depends on, as the neuter shows. Every other engine lock is
//     TestNoEngineLockIsHeldAcrossAChannelOperation's, which reads the source. That is this witness's stated limit.
//
// The unneutered reading (2026-12-21, darwin/arm64): on both profiles, all 20770 bytes copied off the agent. There
// were 28 resumes on single and 26 on threaded. Under -race, 28 and 18, with no race reported. The counts vary by run,
// and the test asserts only the bounds above.
//
// NEUTER, run (2026-12-21, darwin/arm64), B-MM-1: `copyIntoLocked`'s off-agent write moved onto a goroutine of its own,
// after a 1 ms sleep, so that it is outside the delivery and lands after the event is published. **Both profiles' stdout
// differs from stock Go's.** The guest reads its buffer before the payload lands: "checksum a8c7ab63, 280 lines" on
// single and "209bbd9a, 277 lines" on threaded, with a first line of NULs, where stock Go reads "c1c68b27, 310 lines".
// The race detector cannot report this neuter, and was not asked to. Without the sleep, `-race` passes on both memory paths. On the reservation path, the
// guest's memory is an anonymous mapping outside the Go heap that `-race` shadows. On the fallback
// (`burroughs_noreserve`), the boundary accessors take the growth lock (ADR 0073), which orders the stray write before
// the agent's next host call.
// NEUTER, run, B-MM-3: `waitable-set.wait` takes the table's lock at its third resume and holds it for 30 s, so the
// guest resumes with an engine lock held. On both profiles the run misses forkP3HangGuard. The guard's report names an
// agent blocked in `sync.Mutex.Lock` at its next `waitable-set.wait`. Held without the release, the guard's own report
// waits on the same lock, and the binary's 10-minute timeout ends the test.
func TestSection4BoundaryOnBothWasip3Profiles(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	stdin, err := os.ReadFile("testdata/p3cat.stdin")
	if err != nil {
		t.Fatalf("p3cat's stdin is missing (it is committed): %v", err)
	}
	wantOut, wantErr, nerr := runNativeGoTxtOn(t, "p3stdin", stdin)
	if nerr != nil || wantErr != "" {
		t.Fatalf("arm N: stock Go's p3stdin: %v (stderr %q)", nerr, wantErr)
	}
	for _, c := range []struct {
		profile, name, gate string
	}{
		{"single", "p3stdin", ""},
		{"threaded", "p3stdin-spawn", "1"},
	} {
		t.Run(c.profile, func(t *testing.T) {
			t.Setenv(cmSharedMemoryGateEnv, c.gate)
			pr, pw := io.Pipe()
			go func() {
				for rest := stdin; len(rest) > 0; {
					n := min(bmmPiece, len(rest))
					if _, werr := pw.Write(rest[:n]); werr != nil {
						return
					}
					rest = rest[n:]
				}
				_ = pw.Close()
			}()
			var out, errb bytes.Buffer
			in, err := InstantiateWithHost(readForkP3(t, c.name), NewHost(&out, &errb, pr))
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
				t.Fatalf("%s's run did not return within %v. %s", c.name, forkP3HangGuard,
					forkP3Place(goroutineStacks(), in.w, &builtinTrace{}))
			}
			if out.String() != wantOut || errb.Len() != 0 {
				t.Errorf("%s: stdout %q, stderr %q; want stock Go's stdout %q and no stderr", c.name, out.String(),
					errb.String(), wantOut)
			}
			h := in.w.async
			offAgent, resumes := h.bytesCopiedOffAgent.Load(), h.waitResumes.Load()
			t.Logf("%s: %d of %d stdin bytes copied off the reading agent's goroutine; %d waitable-set.wait resumes",
				c.profile, offAgent, len(stdin), resumes)
			if offAgent == 0 {
				t.Errorf("B-MM-1 %s: no stdin byte was written into the guest's buffer off the reading agent's "+
					"goroutine, so no payload crossed a host→guest transition", c.profile)
			}
			if resumes == 0 {
				t.Errorf("B-MM-3 %s: no waitable-set.wait resumed its agent with an event", c.profile)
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
