// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package wasi

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// threads012Chain is the guest's `chain`, recomputed here with stock Go. The witness's expected digest must not
// come from the guest itself, or a wrong answer would agree with itself.
func threads012Chain(seed uint64) uint64 {
	x := seed*0x9E3779B97F4A7C15 + 1
	for i := range 200000 {
		x ^= x >> 33
		x *= 0xFF51AFD7ED558CCD
		x ^= x >> 29
		x += uint64(i)
	}
	return x
}

// threads012Rendezvous is the guest's first line when its rendezvous is met. It is fixed by construction: the guest
// prints its `quorum` and its `workers`, both constants of its source.
var threads012Rendezvous = fmt.Sprintf("rendezvous met: %d of 4 workers spinning at once", threads012Quorum)

func threads012Expected() string {
	var digest uint64
	for w := range 4 {
		digest = digest*1099511628211 ^ threads012Chain(uint64(w)+1) ^ uint64(w)
	}
	return fmt.Sprintf("%s\ndigest %016x\nworkers 4\ngc VERIFIED nodes 50 finalized 0 collections 8\n",
		threads012Rendezvous, digest)
}

// TestAForkBuiltGoProgramRunsWithRealThreadsThroughThePublicPath is v0.12.0's end-to-end witness (#1122; the
// chair's ruling of 2026-10-27, item 3), repaired on #1448. `testdata/threads012/threads012.wasm`, built by the
// Phase 4 fork (see its PROVENANCE), runs through `Run`, the public `WASIP1Config.Run`'s body, with nothing supplied
// beyond the module. It must:
//   - **run in parallel, at a place:** the guest's first line says its rendezvous was met, so `threads012Quorum` of
//     its workers were inside a spin that neither allocates nor yields at the same moment, each on its own M;
//   - **be seen in parallel by the engine:** the engine's exact mark of agents executing guest code at once
//     (`PeakExecutingAgents`) is at least the quorum, and at most the peak of agents alive at once;
//   - **compute the right answer:** its stdout equals the expected output, whose digest this test recomputes with
//     stock Go, and whose GC line is fixed by construction (VERIFIED, every node, no finalizer on a reachable
//     node).
//
// **Why both are places.** Until #1448 this witness sampled `ExecutingAgents` every 200 µs and required 3 at once:
// grave #1360's shape, and it read 2 on macOS CI three times on 2026-11-30, once the engine had got faster (E2a,
// E5) and the windows a sample can land in had shrunk. Now the guest's claim is a state it reaches: a spinner leaves
// its spin met only after reading `quorum` inside, itself among them, and on this fork nothing deschedules a goroutine
// inside (the GOMAXPROCS = 1 neuter below is that premise watched), so that read is `quorum` Ms executing guest code
// at one instant. The engine's claim is a mark raised at the transition that reaches it, so no interval can hide
// it. The one timing left is the spinners' bound, a hang guard that only ends a run that cannot meet (its
// population is at `threads012Quorum`).
//
// **Neuters, run** (darwin/arm64, 2026-11-30):
//   - **GOMAXPROCS = 1** (the same source rebuilt with `runtime.GOMAXPROCS(1)`, never committed; its sha256 is in
//     PROVENANCE): fails at the rendezvous, 3 of 3 runs, each in 43 s. The first line reads *"rendezvous NOT MET: at
//     most 1 of 4 workers spinning at once, and a spinner's bound of 67108864 iterations ran out"*: on one P no
//     second worker entered while the first spun out its whole bound, which is the guest's premise watched. The
//     digest and the GC line still matched, so the rendezvous measures parallelism, not the answer. The engine's
//     mark read 2, and peak live 3.
//   - **The engine serialising its agents** (a one-slot semaphore in interp, taken when an agent starts executing
//     guest code and given back when it stops, at the four transitions `world.executing` is kept at; never
//     committed): fails at the rendezvous, 3 of 3 runs (one on the committed build, two on the same source built
//     without `-trimpath`), each in 43 s, with the same first line. The engine's mark read 1 while 4 agents were
//     alive at once: peak live could not have told.
//   - **The mark's raise removed** (`noteExecutingLocked` never raising `peakExecuting`): the rendezvous is met and
//     the witness fails at the mark, *"is 0, below the 3"*. **Its decrement removed**: the mark read 897 against 5
//     alive, and the witness fails at the upper check. (Both on the build without `-trimpath`.)
//   - **The door not served** (`runModule` given a nil door): link fails with *"unknown import: "burroughs"
//     "spawn""*. (Run on #1122.)
//   - **The GC half's own neuter** is clause 3's `c3_notstopped` build (stop-the-world neutered in the fork), which
//     `TestClause3GCAcrossTwoAgents` already runs. It is not repeated here.
func TestAForkBuiltGoProgramRunsWithRealThreadsThroughThePublicPath(t *testing.T) {
	wasm, err := os.ReadFile(filepath.Join("testdata", "threads012", "threads012.wasm"))
	if err != nil {
		t.Fatalf("the committed fork-built guest is missing, so this witness has no subject: %v", err)
	}
	want := threads012Expected()
	var peakLive, peakExec int
	afterStartForTest = func(in *interp.Instance) {
		peakLive, peakExec = in.PeakLiveAgents(), in.PeakExecutingAgents()
	}
	t.Cleanup(func() { afterStartForTest = nil })

	var out, errOut strings.Builder
	code, err := Run(Config{Wasm: wasm, Args: []string{"threads012"}, Stdout: &out, Stderr: &errOut})
	if err != nil {
		t.Fatalf("Run: %v (stderr: %s)", err, errOut.String())
	}
	t.Logf("guest's stderr: %s", strings.TrimSpace(errOut.String()))
	t.Logf("peak live agents %d; peak agents executing guest code at once %d (the engine's mark, exact)",
		peakLive, peakExec)
	if first, _, _ := strings.Cut(out.String(), "\n"); first != threads012Rendezvous {
		t.Fatalf("the guest's rendezvous was not met: its first line is %q, want %q, so %d of its workers were never "+
			"inside their spins at once (exit %d)", first, threads012Rendezvous, threads012Quorum, code)
	}
	if code != 0 {
		t.Fatalf("exit %d, want 0 (stdout %q, stderr: %s)", code, out.String(), errOut.String())
	}
	if out.String() != want {
		t.Fatalf("stdout\n%s\nwant\n%s", out.String(), want)
	}
	if peakExec < threads012Quorum {
		t.Errorf("the engine's mark of agents executing guest code at once is %d, below the %d the guest's met "+
			"rendezvous had inside their spins at once: the mark missed a transition", peakExec, threads012Quorum)
	}
	if peakExec > peakLive {
		t.Errorf("the engine's mark of agents executing guest code at once is %d, above the %d ever alive at once: "+
			"the count missed a transition that lowers it, or counted one twice", peakExec, peakLive)
	}
}

// threads012Quorum is the guest's `quorum`: how many of its 4 workers must be inside their spins at once for its
// rendezvous to be met, and so the floor on the engine's exact mark. 3 rather than 4 leaves the Go runtime one P
// to spare while the spinners hold theirs.
//
// **The guest's spin bound, and the population it is set against.** A spinner gives up after `spinBound` = 2^26 =
// 67,108,864 iterations: a hang guard that ends a run that cannot meet at a named line, never what is asserted. The
// longest spin of each met run, from the guest's stderr, on the committed build (darwin/arm64, 2026-11-30, 800 runs,
// all passing; "beside the load" is a concurrent `go test ./internal/interp/`):
//   - plain: at most 1,831 in 100 runs alone, and 12,161 in 100 beside the load;
//   - `-race`: at most 4,650 in 100 alone, and 3,631 in 100 beside the load;
//   - `-cpu 1`: at most 45,543 in 100 alone, and 44,243 in 100 beside the load; `-cpu 2`: 40,574 and 39,525.
//
// The worst, 45,543, is 1/1473 of the bound. One host P is the slow case because a spinner keeps its turn until
// the host preempts it, every 10 ms, while the Ms it waits for start on the same P. **Not measured against:** CI's
// runners, which this slice could not sample. A run that cannot meet pays the whole bound, 43 s here (the neuters
// above), and more under `-race`. The engine's mark read 4 in every plain and `-cpu` run, and 4 or 5 under `-race`.
const threads012Quorum = 3
