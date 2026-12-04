// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package burroughs

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// A component's stdio and FIFO waits are ones `Close` can end: contract §5 H-3 on the component path (ADR 0159, grave
// #1502). Each witness here was run against the base before the repair (3d02529e, 2026-12-04, darwin/arm64), and each
// failed as its doc records.

// hostWaitGuard bounds every wait these witnesses make on the engine: a Close that does not return, or a call that is
// never ended, fails here rather than hanging the run.
const hostWaitGuard = 30 * time.Second

// heldWriter is a stdout or stderr that never accepts while the test runs: its Write says it has begun, then waits for
// a release only the test's cleanup gives.
type heldWriter struct {
	begun   chan string
	release chan struct{}
}

func newHeldWriter() heldWriter {
	return heldWriter{begun: make(chan string, 1), release: make(chan struct{})}
}

func (w heldWriter) Write(p []byte) (int, error) {
	select {
	case w.begun <- string(p):
	default:
	}
	<-w.release
	return len(p), nil
}

// heldReader is a stdin that never delivers while the test runs: its Read says it has begun, then waits for a release.
type heldReader struct {
	begun   chan struct{}
	release chan struct{}
}

func (r heldReader) Read([]byte) (int, error) {
	select {
	case r.begun <- struct{}{}:
	default:
	}
	<-r.release
	return 0, errors.New("released by the test's cleanup")
}

// closeEndsParkedCall calls export on a Component loaded from wasm under cfg, waits until parked reports the call has
// reached its wait, and closes the Component. It asserts what contract §5 H-3 asks of the case: the parked call is
// ended by the teardown, as T-5.4's termination, and Close returns within its own cancellation bound and a margin
// shorter than the core instance's quiesce bound (`closeQuiesceInterval`, 10 s). Close's error is ErrCloseIncomplete,
// since a call parked in a host import cannot finish a cancellation before the teardown ends it (ADR 0096's bound, as
// TestComponentCloseEndsAgentsBlockedInAWaitAndInAFutexWait's in-flight row reads it).
func closeEndsParkedCall(t *testing.T, cfg ComponentConfig, wasmPath, export string, parked func(t *testing.T)) {
	t.Helper()
	saved := componentCloseBound
	componentCloseBound = 200 * time.Millisecond
	t.Cleanup(func() { componentCloseBound = saved })
	wasm, err := os.ReadFile(wasmPath)
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	comp, err := cfg.LoadComponent(wasm)
	if err != nil {
		t.Fatalf("LoadComponent: %v", err)
	}
	called := make(chan error, 1)
	go func() {
		_, err := comp.Call(context.Background(), export)
		called <- err
	}()
	parked(t)

	start := time.Now()
	closed := make(chan error, 1)
	go func() { closed <- comp.Close() }()
	var closeErr error
	select {
	case closeErr = <-closed:
	case <-time.After(hostWaitGuard):
		t.Fatalf("Close had not returned within %s, with %s parked in its wait: contract §5 H-3 says Close MUST "+
			"interrupt it", hostWaitGuard, export)
	}
	took := time.Since(start)
	if limit := componentCloseBound + 5*time.Second; took > limit {
		t.Errorf("Close took %v, more than %v: it outwaited the parked call rather than ending it (contract §5 H-3)",
			took.Round(time.Millisecond), limit)
	}
	if !errors.Is(closeErr, ErrCloseIncomplete) {
		t.Errorf("Close = %v, want ErrCloseIncomplete: the call was parked in a host import, so its cancellation "+
			"could not finish before the teardown ended it", closeErr)
	}
	select {
	case err := <-called:
		if !errors.Is(err, interp.ErrTerminated) {
			t.Errorf("the parked call returned %v after Close, want T-5.4's termination (interp.ErrTerminated)", err)
		}
		t.Logf("Close returned after %v; the call returned %v", took.Round(time.Millisecond), err)
	case <-time.After(hostWaitGuard):
		t.Fatalf("the parked call had not returned %s after Close: the teardown did not end it (contract §5 H-3)",
			hostWaitGuard)
	}
}

// waitBegun waits for a held writer's or reader's first call: the place the guest's wait has begun at.
func waitBegun[T any](what string, ch <-chan T) func(t *testing.T) {
	return func(t *testing.T) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(hostWaitGuard):
			t.Fatalf("the guest never began its %s within %s", what, hostWaitGuard)
		}
	}
}

// TestCloseEndsAComponentParkedWritingAStdoutThatNeverAccepts is H-3 for a component's stdout (ADR 0159, grave #1502's
// gaps 1 and 2): a WASI 0.2 guest parked in output-stream.blocking-write-and-flush, and a WASI 0.3 guest parked in the
// stream.write its write-via-stream reads, each on a stdout whose Write never returns, are ended by Component.Close.
//
// Failed at the base: the wasi-0.2 row with "Close took 10.203s, more than 5.2s: it outwaited the parked call rather
// than ending it (contract §5 H-3)" and "the parked call had not returned 30s after Close: the teardown did not end it
// (contract §5 H-3)"; the wasi-0.3 row with "Close had not returned within 30s, with wasi:cli/run@0.3.0#run parked in
// its wait: contract §5 H-3 says Close MUST interrupt it", because the write was made under the instance's lock, which
// Close's first step takes.
func TestCloseEndsAComponentParkedWritingAStdoutThatNeverAccepts(t *testing.T) {
	t.Setenv("BURROUGHS_ASYNC", "1")
	for _, c := range []struct{ name, wasm, export string }{
		{"wasi-0.2", "internal/component/testdata/p3hello.wasm", "wasi:cli/run@0.2.3#run"},
		{"wasi-0.3", "internal/component/testdata/p3async-hello.wasm", "wasi:cli/run@0.3.0#run"},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := newHeldWriter()
			t.Cleanup(func() { close(out.release) })
			closeEndsParkedCall(t, ComponentConfig{Stdout: out}, c.wasm, c.export, waitBegun("write of stdout", out.begun))
		})
	}
}

// TestCloseEndsAComponentParkedReadingAStdinThatNeverDelivers is H-3 for WASI 0.2's input-stream.blocking-read (ADR
// 0159, grave #1502's gap 4): p3echo, parked reading a stdin whose Read never returns, is ended by Component.Close.
//
// Failed at the base with "Close took 10.203s, more than 5.2s: it outwaited the parked call rather than ending it
// (contract §5 H-3)" and "the parked call had not returned 30s after Close: the teardown did not end it (contract §5
// H-3)": the read was made directly inside the excursion, which a Stop can see and a shutdown cannot end.
func TestCloseEndsAComponentParkedReadingAStdinThatNeverDelivers(t *testing.T) {
	in := heldReader{begun: make(chan struct{}, 1), release: make(chan struct{})}
	t.Cleanup(func() { close(in.release) })
	closeEndsParkedCall(t, ComponentConfig{Stdin: in, Args: []string{"p3echo.wasm"}},
		"internal/component/testdata/p3echo.wasm", "wasi:cli/run@0.2.6#run", waitBegun("read of stdin", in.begun))
}
