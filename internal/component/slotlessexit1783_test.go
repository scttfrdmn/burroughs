// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"context"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
)

// TestACreatedThreadsExitWithNoSlotLeavesCloseFree is grave #1783's witness: a created Thread that ends holding no run
// slot reports no handoff, so its instance's Close returns.
//
// # The defect
//
// `reentrant-ready-close`'s `run` spawns an explicit Thread E and switches to it. E calls $B's `mid`, which re-enters
// $A's `inner` on E's chain. `inner` yield-then-resumes `run`, which returns 42, and stays ready with E's levels of the
// slot saved in its park. When the call returns before the scheduler runs `inner` again, Close's sweep kills `inner`
// there, and a core instance's Close then ends E at a safepoint with its own error (contract §2 T-5.4), so E's exit is
// not the kill's. E held no slot. Its exit reported a `back` handoff, which carries one, and the scheduler served it:
// `free` waited for ever on a slot nobody held, and Close with it. The lane read it at reentrance.wast's Close once on
// CI, and on janus 3 times in about 4000 lane runs under `-race`, at GOMAXPROCS 1 and 2.
//
// # Forcing it
//
// Two seams hold the window. `beforeTickRun` holds the scheduler's first tick, so `inner` stays ready after the call
// returns. `afterParkKill` holds `inner`'s killed park until a core instance's Close is waiting for its host calls, which
// it does only after it has asked every live thread to end. The tick is released there too, so the scheduler is free to
// receive a report before Close stops it.
//
// NEUTER, run: named at cmThread.run's site.
func TestACreatedThreadsExitWithNoSlotLeavesCloseFree(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	t.Setenv(cmThreadsGateEnv, "1")
	b, err := os.ReadFile("testdata/reentrant-ready-close.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	t.Cleanup(func() { beforeTickRun.Store(nil); afterParkKill.Store(nil) })
	reached, release := make(chan struct{}), make(chan struct{})
	var tickOnce, releaseOnce sync.Once
	tick := func() {
		first := false
		tickOnce.Do(func() { first = true; close(reached) })
		if first {
			<-release
		}
	}
	beforeTickRun.Store(&tick)
	defer releaseOnce.Do(func() { close(release) })

	before := threadRuns(goroutineStacks())
	in, err := Instantiate(b)
	if err != nil {
		t.Fatalf("instantiate: %v", err)
	}
	type out struct {
		res []canon.Value
		err error
	}
	ch := make(chan out, 1)
	go func() {
		r, e := in.CallValuesCtx(WithExclusiveCall(context.Background()), "run")
		ch <- out{r, e}
	}()
	var o out
	select {
	case o = <-ch:
	case <-time.After(optionABound):
		t.Fatalf("run did not return within %v", optionABound)
	}
	if o.err != nil || len(o.res) != 1 {
		in.Close()
		t.Fatalf("run returned %v, %v; want 42, as reentrance.wast:786 reads", o.res, o.err)
	}
	if v, ok := o.res[0].U32(); !ok || v != 42 {
		in.Close()
		t.Fatalf("run returned %v; want 42, as reentrance.wast:786 reads", o.res)
	}
	select {
	case <-reached:
	case <-time.After(optionABound):
		in.Close()
		t.Fatalf("the scheduler took no tick within %v of the call: %s", optionABound, agentsPlace(goroutineStacks()))
	}
	if n := threadRuns(goroutineStacks()) - before; n != 1 {
		in.Close()
		t.Fatalf("%d created Threads run at the held tick, want 1 (E, inside its call): the window is not held", n)
	}

	var parkKills atomic.Int32
	park := func() {
		parkKills.Add(1)
		deadline := time.Now().Add(optionABound)
		for !aCoreCloseWaits(goroutineStacks()) {
			if time.Now().After(deadline) {
				break // the Close below then reads what the order gave
			}
			time.Sleep(200 * time.Microsecond)
		}
		releaseOnce.Do(func() { close(release) })
	}
	afterParkKill.Store(&park)
	closed := make(chan struct{})
	go func() { in.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(closeEndsBound):
		t.Fatalf("Close did not return within %v after E ended holding no slot: %s", closeEndsBound,
			agentsPlace(goroutineStacks()))
	}
	if parkKills.Load() < 1 {
		t.Fatal("Close's sweep killed no park, so `inner` was not held ready and the window was not reached")
	}
}

// aCoreCloseWaits reports whether a goroutine is in a core instance's Close, waiting for its host calls to return. That
// wait follows Close's request that every live thread end, which is what turns E's unwinding into a safepoint's end.
func aCoreCloseWaits(stacks string) bool {
	for _, g := range strings.Split(stacks, "\n\n") {
		if strings.HasPrefix(g, "goroutine ") && strings.Contains(g, " [select") &&
			strings.Contains(g, "interp.(*Instance).Close(") {
			return true
		}
	}
	return false
}
