//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package interp

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/compile"
)

// The threads slice's witnesses at the interpreter's seam (ADR 0207, H2 of #1933). Each asserts that
// the instances it judges are compiled, since a declined one runs on the interpreter and passes.

// tierThreadsWakerSrc and tierThreadsWaiterSrc are the battery's vehicle (litmusAgents): two instances
// over one shared memory, the first defining and exporting it and the second importing it.
const tierThreadsWakerSrc = `(module
  (memory (export "mem") 1 4 shared)
  (func (export "notify") (param $addr i32) (param $count i32) (result i32)
    (memory.atomic.notify (local.get $addr) (local.get $count)))
  (func (export "load") (param $addr i32) (result i32) (i32.atomic.load (local.get $addr)))
  (func (export "plainLoad") (param $addr i32) (result i32) (i32.load (local.get $addr)))
  (func (export "size") (result i32) memory.size))`

const tierThreadsWaiterSrc = `(module
  (import "x" "mem" (memory 1 4 shared))
  (func (export "wait") (param $addr i32) (param $timeout i64) (result i32)
    (memory.atomic.wait32 (local.get $addr) (i32.const 0) (local.get $timeout)))
  (func (export "grow") (param i32) (result i32) local.get 0 memory.grow)
  (func (export "store") (param i32 i32) local.get 0 local.get 1 i32.atomic.store))`

// tierPair instantiates the waker under the tier setting wakerTier and the waiter, importing its memory,
// under waiterTier, and asserts each is compiled exactly where its setting says.
func tierPair(t *testing.T, wakerTier, waiterTier string) (waker, waiter *Instance) {
	t.Helper()
	inst := func(src, tier string, imp Imports) *Instance {
		t.Helper()
		t.Setenv("BURROUGHS_COMPILER", tier) // read at each instantiation
		in, trap, err := InstantiateLinked(tierModule(t, src), imp)
		if err != nil || trap != nil {
			t.Fatalf("instantiate: %v, %v", trap, err)
		}
		if compiled := in.tier.ci != nil; compiled != (tier == "1") {
			t.Fatalf("with BURROUGHS_COMPILER=%s the instance is compiled=%v", tier, compiled)
		}
		return in
	}
	waker = inst(tierThreadsWakerSrc, wakerTier, nil)
	waiter = inst(tierThreadsWaiterSrc, waiterTier, func(_, name string) (Extern, bool) { return waker.Export(name) })
	if waker.mems[0] != waiter.mems[0] {
		t.Fatal("the two instances hold different memories, so nothing here is shared")
	}
	return waker, waiter
}

// A compiled agent's wait is woken by a compiled agent's notify, and a §3 stop reaches the compiled waiter
// while it waits, without waking it: the wait runs as the interpreter's own instruction, whose futex marks
// the thread blocked, so SP-2's predicate counts it as at a safepoint (ADR 0207, choice 3).
//
// NEUTER, run (2026-12-31, darwin/arm64): the wait the exit runs without its blocked mark, by deleting
// `memory.wait`'s enterBlocked and its deferred leave (futex.go), and this test fails after 2s with `stop
// deadline expired before every thread reached a safepoint: ... thread 1 has 0 of 1 callers at a safepoint
// (0 parked, 0 blocked)`.
func TestACompiledWaitIsWokenByACompiledNotifyAndAStopReachesTheWaiter(t *testing.T) {
	waker, waiter := tierPair(t, "1", "1")

	res := make(chan outcome, 1)
	go func() { res <- callOffGoroutine(waiter, "wait", I32(0), I64(int64(30*time.Second))) }()
	awaitQueued(t, waiter, 0, 1)

	if err := waiter.Stop(2 * time.Second); err != nil {
		t.Fatalf("Stop with the compiled waiter in memory.atomic.wait32: %v, want it at a safepoint by its "+
			"blocked mark (contract §3 SP-2)", err)
	}
	select {
	case r := <-res:
		t.Fatalf("the waiter returned %d during the stop, want it still waiting (SP-4)", r.res)
	case <-time.After(100 * time.Millisecond):
	}
	waiter.Resume()

	if woke := call1(t, waker, "notify", I32(0), I32(1)); woke != 1 {
		t.Fatalf("the compiled notify woke %d of the one compiled waiter queued, want 1", woke)
	}
	select {
	case r := <-res:
		if got := r.get(t); got != waitWoken {
			t.Errorf("the compiled wait returned %d, want %d (\"ok\")", got, waitWoken)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the compiled waiter did not return after the notify claimed it")
	}
}

// After an interpreted agent of another instance grows a shared memory, a compiled agent's access past the
// old length succeeds, and its memory.size is the grown one: the memory writes its one binding after each
// grow, and compiled code reads the length from it at every access (ADR 0207, choice 1).
func TestACompiledAgentSeesAGrowByAnotherInstancesInterpretedAgent(t *testing.T) {
	waker, waiter := tierPair(t, "1", "0")

	if got := call1(t, waiter, "grow", I32(1)); got != 1 {
		t.Fatalf("the interpreter's grow returned %d, want the old size 1", got)
	}
	if _, err := waiter.Invoke("store", I32(page1+4), I32(9)); err != nil {
		t.Fatalf("the interpreter's store past the old end: %v", err)
	}
	if got := call1(t, waker, "size"); got != 2 {
		t.Errorf("the compiled memory.size is %d after the interpreter grew the memory to 2", got)
	}
	if got := call1(t, waker, "load", I32(page1+4)); got != 9 {
		t.Errorf("the compiled atomic load past the old end read %d, where the interpreter stored 9", got)
	}
	if got := call1(t, waker, "plainLoad", I32(page1+4)); got != 9 {
		t.Errorf("the compiled plain load past the old end read %d, where the interpreter stored 9", got)
	}
}

// An atomic access that is both unaligned and out of bounds traps "unaligned atomic" on both tiers, since
// the alignment check runs first on the effective address, as the reference orders the two (ADR 0207,
// choice 2). A wait on an unshared memory traps "expected shared memory" on both, since it runs as the
// interpreter's own instruction. The rows are each read with the tier off, then on.
//
// NEUTER, run (2026-12-31, darwin/arm64): atomicMemOpSetup checks the bounds before the alignment, as
// wazevo orders them, and this test fails its five unaligned load, rmw and cmpxchg rows with the tier
// on, each with `out of bounds memory access (trap), want unaligned atomic memory access (trap)`. The
// threads lane's comparison arm stays green under the same neuter, because no row of the proposal's
// suite is both unaligned and out of bounds, which is why this test exists beside it.
func TestAnUnalignedOutOfBoundsAtomicTrapsUnalignedOnBothTiers(t *testing.T) {
	const src = `(module
	  (memory %s)
	  (func (export "load32") (param i32) (result i32) local.get 0 i32.atomic.load)
	  (func (export "load32off") (param i32) (result i32) local.get 0 i32.atomic.load offset=2)
	  (func (export "rmw64") (param i32) (result i64) local.get 0 i64.const 1 i64.atomic.rmw.add)
	  (func (export "cas16") (param i32) (result i32) local.get 0 i32.const 0 i32.const 1 i32.atomic.rmw16.cmpxchg_u)
	  (func (export "wait32") (param i32) (result i32) local.get 0 i32.const 0 i64.const 0 memory.atomic.wait32)
	  (func (export "notify") (param i32) (result i32) local.get 0 i32.const 1 memory.atomic.notify))`
	for _, c := range []struct {
		mem, fn string
		addr    int32
		want    *Trap
	}{
		{"1 1 shared", "load32", page1 - 1, trapUnalignedAtomic},
		{"1 1 shared", "load32off", page1 - 3, trapUnalignedAtomic}, // effective address page1-1
		{"1 1 shared", "load32", page1, trapOOB},                    // aligned, out of bounds
		{"1 1 shared", "rmw64", page1 - 4, trapUnalignedAtomic},
		{"1 1 shared", "cas16", page1 + 1, trapUnalignedAtomic},
		{"1 1 shared", "wait32", page1 + 2, trapUnalignedAtomic},
		{"1 1 shared", "notify", page1 + 2, trapUnalignedAtomic},
		{"1 1 shared", "notify", page1, trapOOB},
		{"1", "wait32", 0, trapExpectedShared},
		{"1", "wait32", 2, trapUnalignedAtomic},
		{"1", "load32", page1 - 1, trapUnalignedAtomic},
	} {
		for _, tier := range []string{"0", "1"} {
			t.Setenv("BURROUGHS_COMPILER", tier)
			in, trap, err := InstantiateLinked(tierModule(t, fmt.Sprintf(src, c.mem)), nil)
			if err != nil || trap != nil {
				t.Fatalf("(memory %s): instantiate: %v, %v", c.mem, trap, err)
			}
			if compiled := in.tier.ci != nil; compiled != (tier == "1") {
				t.Fatalf("(memory %s) with BURROUGHS_COMPILER=%s is compiled=%v", c.mem, tier, compiled)
			}
			_, err = in.Invoke(c.fn, I32(c.addr))
			if !errors.Is(err, c.want) {
				t.Errorf("(memory %s) %s(%d) with BURROUGHS_COMPILER=%s: %v, want %v", c.mem, c.fn, c.addr, tier, err, c.want)
			}
		}
	}
}

// The litmus battery's modules compile (ADR 0207's H2 and H3 reach): each named source of the battery's
// that uses one memory and no other declined feature, so its cases judge the tier under the tag. The rest
// are named with the reason the tier declines them, so a widening that admits one is seen here.
func TestTheLitmusBatterysModulesCompile(t *testing.T) {
	for _, c := range []struct {
		name, src, decline string
	}{
		{"litmusWakerSrc", litmusWakerSrc, ""},
		{"litmusWaiterSrc", litmusWaiterSrc, ""},
		{"litmusSiblingWakerSrc", litmusSiblingWakerSrc, ""},
		{"litmusSiblingWaiterSrc", litmusSiblingWaiterSrc, ""},
		{"litmusParkSrc", litmusParkSrc, ""},
		{"litmusFirstWaiterSrc", litmusFirstWaiterSrc, ""},
		{"litmusTwoMemWakerSrc", litmusTwoMemWakerSrc, "multi-memory"},
		{"litmusTwoMemWaiterSrc", litmusTwoMemWaiterSrc, "multi-memory"},
		{"t6Module", t6Module, ""}, // H3 gives each spawned agent its own context (ADR 0207, choice 4)
	} {
		_, d := compile.Compile(tierModule(t, c.src))
		switch {
		case c.decline == "" && d != nil:
			t.Errorf("%s: declined %v, want it compiled", c.name, d)
		case c.decline != "" && (d == nil || d.Reason != c.decline):
			t.Errorf("%s: declined %v, want %q", c.name, d, c.decline)
		}
	}
}
