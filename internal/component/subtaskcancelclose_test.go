// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// TestCloseEndsASyncSubtaskCancelWhoseHostNeverResolves is contract §5 H-3 for a sync `subtask.cancel` (ADR 0159, grave
// #1502's gap 5). cancel-wat-parent's `go` starts its `run` import, a host impl here whose cancel handler never
// resolves the subtask, and cancels it with the sync form, which waits for the resolution. Close ends the wait in both
// of the canceller's shapes:
//
//   - **through the component** (`component`), the canceller is a Thread that holds the run slot, so `suspending`
//     hands its wait an `abort`, and Close's `killParked` closes it;
//   - **through a core-level Invoke** (`core-invoke`), the canceller has no Thread record and holds no slot, so
//     `suspending` hands it no `abort` (the population `runslot.go` names), and the wait's case on its context is
//     what Close reaches. No public door makes such a call: a component's core instances are not reachable from the
//     root package, so this row is the case run at the one door that reaches it.
//
// Close returns within a margin shorter than the core instance's quiesce bound (`closeQuiesceInterval`), and the
// canceller returns T-5.4's termination.
//
// The core-invoke row failed at the base (3d02529e, 2026-12-04, darwin/arm64) with "Close took 10.002s, more than 5s:
// it outwaited the sync subtask.cancel rather than ending it (contract §5 H-3)", and its canceller returned "thread
// terminated by shutdown" only once `subtaskCancelBound` (30 s) had expired. The component row passed there.
func TestCloseEndsASyncSubtaskCancelWhoseHostNeverResolves(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	wasm, err := os.ReadFile("testdata/asynclift/cancel-wat-parent/parent.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	for _, door := range []string{"component", "core-invoke"} {
		t.Run(door, func(t *testing.T) {
			cancelled := make(chan struct{}, 1)
			h := NewHost(io.Discard, io.Discard, nil)
			h.asyncImpls = map[string]asyncLowerImpl{
				"run": func(_ *interp.CanonCaller, onStart func() []interp.Value, _ func(canon.Value)) (func(), error) {
					onStart()
					// The cancel handler resolves nothing, so the sync cancel waits until Close ends it.
					return func() {
						select {
						case cancelled <- struct{}{}:
						default:
						}
					}, nil
				},
			}
			h.syncImpls = map[string]interp.CanonFunc{
				"report": func(_ *interp.CanonCaller, _ []interp.Value) ([]interp.Value, error) { return nil, nil },
			}
			in, err := InstantiateWithHost(wasm, h)
			if err != nil {
				t.Fatalf("instantiate: %v", err)
			}
			called := make(chan error, 1)
			go func() {
				if door == "component" {
					_, err := in.CallValues("go")
					called <- err
					return
				}
				ci := coreInstanceWithExport(in, "go")
				if ci == nil {
					called <- errors.New("no core instance exports go")
					return
				}
				_, err := ci.Invoke("go")
				called <- err
			}()
			select {
			case <-cancelled:
			case err := <-called:
				t.Fatalf("go returned %v before its cancellation began", err)
			case <-time.After(30 * time.Second):
				t.Fatal("go never reached its subtask.cancel within 30s")
			}
			start := time.Now()
			closed := make(chan struct{})
			go func() {
				in.Close()
				close(closed)
			}()
			select {
			case <-closed:
			case <-time.After(60 * time.Second):
				t.Fatal("Close had not returned within 60s")
			}
			took := time.Since(start)
			if limit := 5 * time.Second; took > limit {
				t.Errorf("Close took %v, more than %v: it outwaited the sync subtask.cancel rather than ending it "+
					"(contract §5 H-3)", took.Round(time.Millisecond), limit)
			}
			select {
			case err := <-called:
				if !errors.Is(err, interp.ErrTerminated) {
					t.Errorf("the canceller returned %v after Close, want T-5.4's termination (interp.ErrTerminated)", err)
				}
				t.Logf("Close returned after %v; the canceller returned %v", took.Round(time.Millisecond), err)
			case <-time.After(60 * time.Second):
				t.Fatal("the canceller had not returned 60s after Close")
			}
		})
	}
}
