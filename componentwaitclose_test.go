// Copyright 2026 Scott Friedman.
// SPDX-License-Identifier: Apache-2.0

package burroughs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/text"
)

// waitForeverComponent's `block` parks in `waitable-set.wait` on a set nothing is joined to, so nothing but shutdown
// can end the wait. It is async-typed and lifted with no async option. The reference runs its sync tail only for a
// function type that is not async (def:canon_lift:"trap_if(not candidates)"), so nothing traps the block.
const waitForeverComponent = `(component
  (core module $mm (memory (export "m") 1))
  (core instance $mi (instantiate $mm))
  (alias core export $mi "m" (core memory $m))
  (canon waitable-set.new (core func $ws.new))
  (canon waitable-set.wait (memory $m) (core func $ws.wait))
  (core module $M
    (import "" "ws.new" (func $ws.new (result i32)))
    (import "" "ws.wait" (func $ws.wait (param i32 i32) (result i32)))
    (func (export "block") (result i32)
      (drop (call $ws.wait (call $ws.new) (i32.const 0)))
      (i32.const 1))
  )
  (core instance $c (instantiate $M (with "" (instance
    (export "ws.new" (func $ws.new))
    (export "ws.wait" (func $ws.wait))
  ))))
  (func (export "block") async (result u32) (canon lift (core func $c "block")))
)`

// TestComponentCloseEndsACallBlockedInAWaitableSetWait is contract §6 R-1's shutdown clause, as amended on #1334, on
// the default path (X1a, #1611): *"[a blocked `waitable-set.wait`] MUST also return when the instance or engine is
// shut down"*. A call parked in `waitable-set.wait` on an empty set is ended by `Component.Close`, within Close's
// bound, and no engine goroutine survives.
//
// **R-1's cross-agent wake is vacuous on the default path**, and this is where that is recorded. The clause is about
// *"another agent of the same instance"*, and an agent is §2 T-1's, started by `spawn`. With `gate:cm-shared-memory`
// off, the default, a component cannot start one: the spawn door is refused at its lower (internal/component's
// spawnDoorStep), because an agent shares the component's shared canonical memory, which only that gate admits (ADR
// 0129, #1370 ruling 3). A cm-threads Thread is not an agent: one instance's Threads run one at a time on its run slot
// (ADR 0101). So no default-path instance has a second agent to make an event ready. With the gate on, the wake is
// witnessed publicly by TestComponentAnEventOnOneAgentCarriesThePayloadAnotherAgentWrote, whose agent A waits on the
// write agent B completes, and the shutdown clause across agents by TestComponentCloseEndsAgentsBlockedInAWaitAndInAFutexWait.
//
// NEUTER THIS by dropping waitableSetWait's context and abort arms (internal/component/async_waitset.go). Run: Close
// took 10.2s, interp's quiesce interval, and block had not returned 10s after it.
func TestComponentCloseEndsACallBlockedInAWaitableSetWait(t *testing.T) {
	wasm, err := text.EncodeComponent([]byte(waitForeverComponent))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	saved := componentCloseBound
	componentCloseBound = 200 * time.Millisecond
	defer func() { componentCloseBound = saved }()
	baseline := len(engineGoroutineStacks())
	comp, err := LoadComponent(wasm)
	if err != nil {
		t.Fatalf("LoadComponent: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, cerr := comp.Call(context.Background(), "block")
		done <- cerr
	}()
	// The wait's name is bare, for the inlining reason TestComponentCloseEndsAgentsBlockedInAWaitAndInAFutexWait gives.
	if !parkedAtLeast("waitableSetWait", 1) {
		place := enginePlaces()
		_ = comp.Close()
		t.Fatalf("block never parked in waitable-set.wait. %s", place)
	}
	start := time.Now()
	closeErr := comp.Close()
	took := time.Since(start)
	if limit := componentCloseBound + 5*time.Second; took > limit {
		t.Errorf("Close took %v, more than %v: it outwaited a call blocked in waitable-set.wait rather than ending it "+
			"(R-1's shutdown clause)", took, limit)
	}
	// **The cancellation Close requests first cannot end this wait, so Close reaches its bound.** A core
	// `waitable-set.wait` is `wset.wait()`, with the implicit thread not cancellable (def:canon_waitable_set_wait), and
	// def:Task.request_cancellation resumes a started task's thread only if it is. So the teardown ends it, as it ends
	// the in-flight row of TestComponentCloseEndsAgentsBlockedInAWaitAndInAFutexWait.
	if !errors.Is(closeErr, ErrCloseIncomplete) {
		t.Errorf("Close = %v, want ErrCloseIncomplete: the wait is not cancellable, so only the teardown ends it", closeErr)
	}
	select {
	case cerr := <-done:
		if cerr == nil {
			t.Errorf("block returned nil after Close; a wait nothing can make ready returns only by shutdown, with its error")
		}
		t.Logf("Close returned %v after %v; block returned %v", closeErr, took.Round(time.Millisecond), cerr)
	case <-time.After(10 * time.Second):
		t.Fatalf("block did not return within 10s of Close (Close returned %v after %v)", closeErr, took)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(engineGoroutineStacks()) > baseline && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if left := engineGoroutineStacks(); len(left) > baseline {
		t.Fatalf("%d engine goroutines survived Close (%d before):\n%s", len(left), baseline, strings.Join(left, "\n\n"))
	}
}
