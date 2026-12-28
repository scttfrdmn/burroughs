//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package interp

import "testing"

// TestTheTearControlsRunOnTheInterpreter is #1923's witness. The numeric tear control's module, a private
// mutable global its two exports write and read, is in the tier's subset from T5 on, so a tagged build
// compiled it, and its agents' compiled trips ended before the other agent started: no trial overlapped,
// on CI's arm64 leg three times before this repair. The controls judge the interpreter's synchronisation of a global's storage
// (decision 0063), so buildTearModule turns the tier off for them. This test compiles the same shape of
// module with the tier on, so the second half cannot pass for a module the tier would have declined
// anyway, and then asks buildTearModule for it.
//
// NEUTER, run (2026-12-28, darwin/arm64): buildTearModule's Setenv removed. The second half fails with
// "buildTearModule's instance was compiled", and the first passes either way. The controls themselves did
// not fail under it on this machine in twenty runs: their agents still overlapped here, as they did not
// on CI's arm64 runner.
func TestTheTearControlsRunOnTheInterpreter(t *testing.T) {
	const src = `(module
	  (global $g (mut i64) (i64.const 0))
	  (func (export "write") (global.set $g (i64.const -1)))
	  (func (export "read") (result i64) (global.get $g)))`

	t.Setenv("BURROUGHS_COMPILER", "1")
	on, trap, err := InstantiateLinked(tierModule(t, src), nil)
	if err != nil || trap != nil {
		t.Fatalf("instantiate with the tier on: %v, %v", trap, err)
	}
	if on.tier.ci == nil {
		t.Fatal("the tier declined the module, so the second half would pass for the wrong reason")
	}

	if in := buildTearModule(t, src); in.tier.ci != nil {
		t.Fatal("buildTearModule's instance was compiled, so the tear controls would judge the tier's " +
			"globals and not the interpreter's")
	}
}
