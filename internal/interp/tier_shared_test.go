//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package interp

import (
	"testing"

	"github.com/scttfrdmn/burroughs/internal/compile"
)

// sharedCompileSrc keeps a count in a private mutable global and another in its memory, and bump returns
// their sum after adding 1 to the first and 10 to the second, so each instance's state is read back.
const sharedCompileSrc = `(module
	(memory 1)
	(global $n (mut i32) (i32.const 0))
	(func (export "bump") (result i32)
		(global.set $n (i32.add (global.get $n) (i32.const 1)))
		(i32.store (i32.const 0) (i32.add (i32.load (i32.const 0)) (i32.const 10)))
		(i32.add (global.get $n) (i32.load (i32.const 0)))))`

// ADR 0208, Amendment 1, item 6 (C2 of #1933, #1940): a decoded module instantiated twice compiles once, and its two
// instances share the compiled module while each keeps its own globals and memory. Each instantiation is still
// counted, so a lane's floor reads what it read. The same source decoded again is another module, with its own
// compile.
//
// NEUTER, run (2026-12-31, darwin/arm64): tierInit calling compile.Compile, so every instance compiles its module
// again: "two instances of one decoded module ran on two compiled modules".
func TestAModuleInstantiatedTwiceCompilesOnce(t *testing.T) {
	t.Setenv("BURROUGHS_COMPILER", "1")
	m := tierModule(t, sharedCompileSrc)
	before, _ := compile.Counts()
	inst := func() *Instance {
		t.Helper()
		in, trap, err := Instantiate(m)
		if err != nil || trap != nil {
			t.Fatalf("instantiate: %v %v", err, trap)
		}
		if in.tier.ci == nil {
			t.Fatal("the module was not compiled, so this test would judge only the interpreter")
		}
		return in
	}
	a, b := inst(), inst()
	if after, _ := compile.Counts(); after-before != 2 {
		t.Errorf("two instantiations moved the compiled count by %d; want 2, one per instantiation", after-before)
	}
	if a.tier.ci.Module() != b.tier.ci.Module() {
		t.Fatal("two instances of one decoded module ran on two compiled modules")
	}
	if got := []int32{call1(t, a, "bump"), call1(t, a, "bump"), call1(t, b, "bump")}; got[0] != 11 || got[1] != 22 || got[2] != 11 {
		t.Errorf("bump on a, a, then b returned %v; want [11 22 11], each instance's global and memory its own", got)
	}
	c, trap, err := Instantiate(tierModule(t, sharedCompileSrc))
	if err != nil || trap != nil || c.tier.ci == nil {
		t.Fatalf("instantiate the source decoded again: %v %v, compiled %v", err, trap, c != nil && c.tier.ci != nil)
	}
	if c.tier.ci.Module() == a.tier.ci.Module() {
		t.Error("the source decoded again shared the first decode's compiled module; want a compile of its own")
	}
}
