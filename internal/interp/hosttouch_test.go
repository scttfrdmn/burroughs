// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"bytes"
	"runtime"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// These are ADR 0155's engine-side witnesses (grave #1488): the barrier `Stop` drains, and the two ways a `Caller`
// stops being gated. The preview-1 witnesses, which drive the gate through `poll_oneoff` and `fd_read`, are in
// `internal/wasi`.

// hostTouchBound is the hang guard on every wait below. Each wait is on a place, and the bound only turns a wedge
// into a FAIL.
const hostTouchBound = 30 * time.Second

// touchModule calls host function "f" once from its export "go", and has a memory for the host to touch.
const touchModule = `(module (import "h" "f" (func $f)) (memory 1) (func (export "go") (call $f)))`

// TestStopWaitsForAHostAccessAlreadyInFlight is ADR 0155's Choice 4: a host function's write that read `stopReq` clear
// before a stop's broadcast is complete by the time `Stop` returns.
//
// The write is held at the one place it can be held after its gate: the test holds the memory's growth lock, so the
// write has taken its touch lock read-shared (the test waits until `TryLock` fails) and is blocked on the growth lock.
// The test then calls `Stop`. The thread is in a host call, so the round needs no arrival, and `Stop` reaches its
// drain, which the test sees as a writer waiting on the touch lock (`TryRLock` fails). Only then is the write released,
// and when `Stop` returns, its bytes are in memory.
//
// NEUTER, run (2026-12-03, darwin/arm64): an empty `drainTouches`, and this fails with "Stop returned <nil> while a
// host function's write that passed its gate was still in flight".
func TestStopWaitsForAHostAccessAlreadyInFlight(t *testing.T) {
	entered := make(chan *Caller, 1)
	goWrite := make(chan struct{})
	wrote := make(chan error, 1)
	f := HostExtern(ft(nil, nil), func(c *Caller, _ []Value) ([]Value, error) {
		entered <- c
		<-goWrite
		wrote <- c.Write(16, []byte{1, 2, 3, 4})
		return nil, nil
	})
	in := hostLink(t, touchModule, binary.Features{}, hostImports(map[string]Extern{"f": f}))
	closeAtEnd(t, in)
	invoked := make(chan error, 1)
	go func() {
		_, err := in.Invoke("go")
		invoked <- err
	}()

	var c *Caller
	select {
	case c = <-entered:
	case <-time.After(hostTouchBound):
		t.Fatalf("the host function was not entered within %s", hostTouchBound)
	}
	agent, mem := c.agent, in.mems[0]

	mem.growMu.Lock()
	close(goWrite)
	// The place: the write holds its touch lock, so an exclusive one is refused.
	for agent.touch.TryLock() {
		agent.touch.Unlock()
		runtime.Gosched()
	}

	stopped := make(chan error, 1)
	go func() { stopped <- in.Stop(hostTouchBound) }()
	draining, quit := make(chan struct{}), make(chan struct{})
	defer close(quit)
	go func() {
		// The place: `Stop` is waiting for the exclusive lock, so a new read lock is refused.
		for agent.touch.TryRLock() {
			agent.touch.RUnlock()
			select {
			case <-quit:
				return
			default:
				runtime.Gosched()
			}
		}
		close(draining)
	}()
	select {
	case <-draining:
	case err := <-stopped:
		mem.growMu.Unlock()
		t.Fatalf("Stop returned %v while a host function's write that passed its gate was still in flight: an "+
			"access that read stopReq clear before the broadcast must be done before the stop is", err)
	case <-time.After(hostTouchBound):
		mem.growMu.Unlock()
		t.Fatalf("Stop neither returned nor reached its drain within %s", hostTouchBound)
	}
	mem.growMu.Unlock()

	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("Stop returned %v, want nil: the only thread is in a host call", err)
		}
	case <-time.After(hostTouchBound):
		t.Fatalf("Stop did not return within %s of the write's release", hostTouchBound)
	}
	if got, err := mem.read(16, 0, 4); err != nil || !bytes.Equal(got, []byte{1, 2, 3, 4}) {
		t.Errorf("memory at 16 reads %v (%v) when Stop has returned, want [1 2 3 4]: the write in flight at the "+
			"broadcast completes before Stop does", got, err)
	}
	if err := <-wrote; err != nil {
		t.Errorf("the in-flight write returned %v, want nil", err)
	}

	in.Resume()
	select {
	case err := <-invoked:
		if err != nil {
			t.Errorf("Invoke: %v", err)
		}
	case <-time.After(hostTouchBound):
		t.Fatalf("Invoke did not return within %s of Resume", hostTouchBound)
	}
}

// TestARetainedCallerDoesNotWaitOnAStop is ADR 0155's Choice 7, in its two arms:
//   - **ended**: a `Caller` whose host call has returned reads during a stop without waiting, which is what lets an
//     embedder that stops the world read through one it kept;
//   - **open**: a read through a `Caller` whose call is still open waits, and proceeds when the call returns, while
//     the stop is still held, rather than at `Resume`.
//
// Each arm waits on places: the read's return, or the touch seam firing.
//
// NEUTERS, each run (2026-12-03, darwin/arm64):
//   - `awaitTouch` without its `c.ended` case: both arms fail, the ended arm with "a read through a Caller whose
//     call had ended waited out the stop", and the open arm as below;
//   - `unmarkHostCall` without its close of `hostCallEnded`: the open arm fails with "a read waiting on an open
//     Caller did not proceed within 30s of its call's return, with the stop still held".
func TestARetainedCallerDoesNotWaitOnAStop(t *testing.T) {
	t.Run("ended", func(t *testing.T) {
		kept := make(chan *Caller, 1)
		f := HostExtern(ft(nil, nil), func(c *Caller, _ []Value) ([]Value, error) {
			kept <- c
			return nil, nil
		})
		in := hostLink(t, touchModule, binary.Features{}, hostImports(map[string]Extern{"f": f}))
		closeAtEnd(t, in)
		if _, err := in.Invoke("go"); err != nil {
			t.Fatalf("Invoke: %v", err)
		}
		c := <-kept

		waited := make(chan struct{}, 1)
		restore := SetHostTouchWaitsForTest(func() {
			select {
			case waited <- struct{}{}:
			default:
			}
		})
		defer restore()
		if err := in.Stop(hostTouchBound); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		defer in.Resume()
		read := make(chan error, 1)
		go func() {
			_, err := c.Read(0, 4)
			read <- err
		}()
		select {
		case err := <-read:
			if err != nil {
				t.Errorf("the read returned %v, want nil", err)
			}
		case <-waited:
			t.Fatal("a read through a Caller whose call had ended waited out the stop: it is used outside any host " +
				"call, so no stop of its agent's holds it, and a stopper reading through it would wait on itself")
		case <-time.After(hostTouchBound):
			t.Fatalf("the read neither returned nor waited within %s", hostTouchBound)
		}
	})

	t.Run("open", func(t *testing.T) {
		handed := make(chan *Caller, 1)
		release := make(chan struct{})
		f := HostExtern(ft(nil, nil), func(c *Caller, _ []Value) ([]Value, error) {
			handed <- c
			<-release
			return nil, nil
		})
		in := hostLink(t, touchModule, binary.Features{}, hostImports(map[string]Extern{"f": f}))
		closeAtEnd(t, in)
		invoked := make(chan error, 1)
		go func() {
			_, err := in.Invoke("go")
			invoked <- err
		}()
		var c *Caller
		select {
		case c = <-handed:
		case <-time.After(hostTouchBound):
			t.Fatalf("the host function was not entered within %s", hostTouchBound)
		}

		waited := make(chan struct{}, 1)
		restore := SetHostTouchWaitsForTest(func() {
			select {
			case waited <- struct{}{}:
			default:
			}
		})
		defer restore()
		if err := in.Stop(hostTouchBound); err != nil {
			t.Fatalf("Stop with the only thread in a host call: %v", err)
		}
		read := make(chan error, 1)
		go func() {
			_, err := c.Read(0, 4)
			read <- err
		}()
		select {
		case <-waited:
		case err := <-read:
			t.Fatalf("a read through an open Caller returned (%v) during the stop without waiting: its call is "+
				"still open, so §3 SP-2 holds it", err)
		case <-time.After(hostTouchBound):
			t.Fatalf("the read neither returned nor waited within %s", hostTouchBound)
		}

		close(release)
		select {
		case err := <-read:
			if err != nil {
				t.Errorf("the read returned %v, want nil", err)
			}
		case <-time.After(hostTouchBound):
			t.Errorf("a read waiting on an open Caller did not proceed within %s of its call's return, with the "+
				"stop still held: from the return on, the Caller is used outside any host call", hostTouchBound)
		}

		in.Resume()
		select {
		case err := <-invoked:
			if err != nil {
				t.Errorf("Invoke: %v", err)
			}
		case <-time.After(hostTouchBound):
			t.Fatalf("Invoke did not return within %s of Resume", hostTouchBound)
		}
	})
}
