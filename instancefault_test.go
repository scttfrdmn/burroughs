// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package burroughs

import (
	"errors"
	"testing"
)

// TestACoreInstanceReportsASpawnedThreadsTrapAsAThreadFault is #1475's second half: a spawned thread's trap reaches
// the public surface as ErrThreadFault wrapping a *Trap, through Call's report and through Fault, and not as a bare
// *Trap that would read as the Call's own.
//
// **Package-internal, because no public path starts a thread on a core Instance.** `Config.Instantiate` links
// nothing, so a module importing the spawn door is ErrUnlinkable (ADR 0082), and `Instance.Fault` is documented as
// always nil for that reason (ADR 0150). The thread here is started through the engine's own `Spawn`, under the
// public instance. What it asks is the public conversion, on the real Call and Fault paths, of a value only the
// engine can produce.
//
// NEUTER, run: `publicError` without its ErrThreadFault arm. The Call's error is a bare *Trap and its row fails with
// "is not ErrThreadFault".
func TestACoreInstanceReportsASpawnedThreadsTrapAsAThreadFault(t *testing.T) {
	in, err := Instantiate(compile(t, `(module (memory 1 1 shared)
		(func (export "boom") (param i32) unreachable)
		(func (export "f") (result i32) i32.const 7))`))
	if err != nil {
		t.Fatalf("Instantiate: %v", err)
	}
	t.Cleanup(func() { _ = in.Close() })
	if f := in.Fault(); f != nil {
		t.Fatalf("Fault before any thread ran = %v, want nil", f)
	}

	tid, err := in.in.Spawn(0, 0, 0) // function 0 is boom
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	if jerr := in.in.Join(tid); jerr == nil {
		t.Fatal("the spawned thread's Join reported no trap, so there is no fault for this test to read")
	}

	isFault := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, ErrThreadFault) {
			t.Errorf("%s = %v, which is not ErrThreadFault: a spawned thread's trap reads as the caller's own", what, err)
		}
		var tr *Trap
		if !errors.As(err, &tr) || tr.Reason != "unreachable" {
			t.Errorf("%s = %v, want it to wrap a *Trap whose Reason is the spec's \"unreachable\"", what, err)
		}
	}
	_, callErr := in.Call("f")
	isFault("the next Call", callErr)
	isFault("Fault", in.Fault())

	// Reported once, retained for ever (ADR 0071): the Call after the report runs.
	if res, err := in.Call("f"); err != nil || len(res) != 1 || res[0] != I32(7) {
		t.Errorf("the Call after the report = (%v, %v), want [i32:7]", res, err)
	}
	isFault("Fault after the report", in.Fault())
}
