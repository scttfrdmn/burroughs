// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package burroughs_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/scttfrdmn/burroughs"
)

// C6, v0.18.0's witness (#1479): v1's public thread surface, driven end to end through the public package alone
// (ADR 0081). The row has three parts, and two of them are witnesses that landed with their mechanism, at this door,
// with a neuter per method:
//
//   - (a) the handle's whole sequence on a WAT guest (a clean thread's Join, a trapping thread's Join, Fault, Stop
//     and Resume with an echo flowing again, Close, Wait as ErrTerminated, and every method's after-Close answer)
//     is `TestTheHandleJoinsFaultsStopsAndCloses` (ADR 0152);
//   - (c) `WASIP1Config.Run` returning ErrThreadFault wrapping a *Trap when a guest-started thread traps is
//     `TestWASIP1ConfigRunReportsAThreadsTrapAndAHostTrap`, and `burroughs run` exiting 4 on it is cmd/burroughs's
//     `TestRunExitsFourWhenAGuestStartedThreadTraps` (ADR 0156).
//
// What no witness asked before this file is (b): **a real Go program, stopped and resumed mid-run with the threads
// it started**, through the handle. TestC6AForkBuiltGoProgramIsStoppedAndResumedWithTheThreadsItStarted is that.

// c6Stdout is threads012's stdout for C6. It keeps every write, and holds the guest's first write inside the host
// call until the test lets it go, so that the test acts at a place the guest has reached: `_start` inside a host call,
// after the rendezvous and before its exit.
type c6Stdout struct {
	syncBuffer
	writes  atomic.Int32
	first   chan string   // the first write's bytes; buffered, sent once
	release chan struct{} // closed by letGo, which the first write waits on
	once    sync.Once
}

func (w *c6Stdout) Write(p []byte) (int, error) {
	n, err := w.syncBuffer.Write(p)
	if w.writes.Add(1) == 1 {
		w.first <- string(p)
		<-w.release
	}
	return n, err
}

// letGo lets the first write return. Any number of calls.
func (w *c6Stdout) letGo() { w.once.Do(func() { close(w.release) }) }

// c6Spawned is the fewest threads the program must have started by its first write, and Threads must name them.
// threads012's first line says its rendezvous was met, so three of its goroutines were inside their spin at once, each
// holding an M (guest.go.txt, item 1). `_start`'s own thread can be one of the three, and is never in Threads, so two
// at least were started by the guest. Threads names a thread that has ended until a Join takes it, and nothing here
// joins, so the two are named at the first write whether or not they still run.
const c6Spawned = 2

// TestC6AForkBuiltGoProgramIsStoppedAndResumedWithTheThreadsItStarted is C6's (b): threads012, the fork's committed
// Go guest, through `Start`, stopped and resumed while `_start` is inside its first write, with the threads it started
// named by Threads before, during and after the stop. Then `Wait`, `Close` and its output are read as
// `TestAForkBuiltGoProgramRunsWithRealThreadsThroughTheHandle` reads them.
//
// Only `_start`'s place is arranged here. The program's other agents are wherever a Go runtime with its work done
// leaves them, which this file does not choose: parked in futex waits, timed or not, or in the scheduler looking for
// work, which is guest code a stop must reach at a safepoint. The first write is let go during the stop, so
// `_start`'s return from it is a return into guest code that waits out the stop (SP-4), and only Resume releases the
// rest of the program. That the
// held stop runs no guest code is SP-4's, witnessed with a place by the handle witness's echo loop; here it is asked
// only through the program's completion, with the output it would have had unstopped.
//
// Every wait is a hang guard (lifecycleGuard) on a place: the first write's arrival, or a method's own return.
//
// NEUTERS, one per method, each run on the root package's `*WASIP1Process` (2026-12-04, darwin/arm64). Each fails here:
//   - Threads returning nil: "Threads named [] at the program's first write, want at least 2 …";
//   - Stop returning nil without forwarding: "a second Stop during the first returned <nil>, want ErrStopInProgress";
//   - Resume with an empty body: "Wait had not returned 30s after Resume: Resume did not release the program";
//   - Close returning nil without forwarding: "after Close, Threads still names [2 3 4], want none";
//   - Wait returning (0, nil) without waiting: "Wait returned (0, <nil>) before the program's first write, so the
//     stop's subject was never reached".
//
// Passing, 20 of 20 under -race on the same machine, Threads named 3 to 5 threads at the first write.
func TestC6AForkBuiltGoProgramIsStoppedAndResumedWithTheThreadsItStarted(t *testing.T) {
	wasm, err := os.ReadFile(filepath.Join("internal", "wasi", "testdata", "threads012", "threads012.wasm"))
	if err != nil {
		t.Fatalf("the committed fork-built guest is missing, so this witness has no subject: %v", err)
	}
	var digest uint64
	for w := range 4 {
		digest = digest*1099511628211 ^ threads012Chain(uint64(w)+1) ^ uint64(w)
	}
	want := fmt.Sprintf("%s\ndigest %016x\nworkers 4\ngc VERIFIED nodes 50 finalized 0 collections 8\n",
		threads012Rendezvous, digest)

	out := &c6Stdout{first: make(chan string, 1), release: make(chan struct{})}
	var errOut syncBuffer
	p, err := burroughs.WASIP1Config{
		Args: []string{"threads012"}, Stdin: strings.NewReader(""), Stdout: out,
		Stderr: &errOut,
	}.Start(wasm)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		out.letGo()
		p.Resume()
		_ = p.Close() // the passing path asserts its own Close; a second one is nil
	})

	type waitResult struct {
		code int
		err  error
	}
	waited := make(chan waitResult, 1)
	go func() {
		code, werr := p.Wait()
		waited <- waitResult{code, werr}
	}()

	select {
	case got := <-out.first:
		if got != threads012Rendezvous+"\n" {
			t.Fatalf("the program's first write is %q, want its rendezvous line %q (stderr: %s)", got,
				threads012Rendezvous+"\n", errOut.String())
		}
	case r := <-waited:
		t.Fatalf("Wait returned (%d, %v) before the program's first write, so the stop's subject was never reached "+
			"(stderr: %s)", r.code, r.err, errOut.String())
	case <-timeout():
		t.Fatalf("the program had not made its first write within %s", lifecycleGuard)
	}

	ids := p.Threads()
	if len(ids) < c6Spawned {
		t.Fatalf("Threads named %v at the program's first write, want at least %d: its rendezvous was met, so the "+
			"guest had started at least that many, and a thread is named until a Join takes it", ids, c6Spawned)
	}
	t.Logf("at the program's first write, Threads named %d: %v", len(ids), ids)
	if err := p.Stop(lifecycleGuard); err != nil {
		t.Fatalf("Stop = %v, want nil: `_start` is in a host call, and every thread the program started is in a wait "+
			"or reaches a safepoint", err)
	}
	if err := p.Stop(lifecycleGuard); !errors.Is(err, burroughs.ErrStopInProgress) {
		t.Fatalf("a second Stop during the first returned %v, want ErrStopInProgress", err)
	}
	if got := p.Threads(); !slices.Equal(got, ids) {
		t.Errorf("Threads during the stop named %v, want %v as before it: a held stop starts and ends no thread", got,
			ids)
	}
	out.letGo() // `_start`'s return from its write into guest code waits out the stop (SP-4)
	p.Resume()

	var r waitResult
	select {
	case r = <-waited:
	case <-timeout():
		t.Fatalf("Wait had not returned %s after Resume: Resume did not release the program", lifecycleGuard)
	}
	if r.err != nil || r.code != 0 {
		t.Fatalf("Wait = (%d, %v), want (0, nil) (stdout %q, stderr: %s)", r.code, r.err, out.String(), errOut.String())
	}
	if got := out.String(); got != want {
		t.Fatalf("stdout\n%s\nwant\n%s", got, want)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close = %v, want nil: the program exited, so Close has nothing to end", err)
	}
	if got := p.Threads(); len(got) != 0 {
		t.Errorf("after Close, Threads still names %v, want none", got)
	}
}
