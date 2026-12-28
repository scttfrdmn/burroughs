//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package interp

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

var i32s = []binary.ValType{binary.I32}

// The imports slice's host-call witness (ADR 0204): a Stop reaches an agent parked inside a host
// function that compiled code called, because the call runs the interpreter's own host path, which
// marks the caller blocked (0069). The agent then resumes, and the compiled call returns the host's
// result through the tier.
//
// The premise, that the agent is inside the host function, is the host function's own signal (grave
// #598's ruling), and the assertion is Stop's verdict, as in TestAHostCallMarksItsThreadBlockedSoAStopArrives.
//
// NEUTER, run (2026-12-28, darwin/arm64): CallImport calls the host function's Go function itself,
// with its arguments popped and its results pushed, rather than through runHost. Stop returns
// ErrStopDeadline after 30s, "thread 1 has 0 of 1 callers at a safepoint (0 parked, 0 blocked)".
func TestAStopReachesAnAgentInsideAHostFunctionTheTierCalled(t *testing.T) {
	t.Setenv("BURROUGHS_COMPILER", "1")
	var (
		entered  = make(chan struct{})
		release  = make(chan struct{})
		returned = make(chan struct{})
	)
	in := hostLink(t, `(module
		(import "h" "park" (func $park (param i32) (result i32)))
		(func (export "entry") (param i32) (result i32)
			(i32.add (call $park (local.get 0)) (i32.const 1))))`,
		binary.Features{}, hostImports(map[string]Extern{
			"park": HostExtern(ft(i32s, i32s), func(_ *Caller, args []Value) ([]Value, error) {
				close(entered)
				<-release
				close(returned)
				return []Value{args[0]}, nil
			}),
		}))
	if in.tier.ci == nil {
		t.Fatal("the module was not compiled, so this test would judge only the interpreter")
	}

	type outcome struct {
		out []Value
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		out, err := in.Invoke("entry", I32(41))
		done <- outcome{out, err}
	}()
	<-entered

	if err := in.Stop(30 * time.Second); err != nil {
		t.Fatalf("Stop with an agent parked in a host function the tier called: %v — ErrStopDeadline is what a "+
			"host call without the blocked mark produces", err)
	}
	select {
	case <-returned:
		t.Error("the host call returned during Stop, so the pause disturbed a blocked host call")
	default:
	}
	close(release)
	in.Resume()

	r := <-done
	if r.err != nil || len(r.out) != 1 || int32(uint32(r.out[0].Bits)) != 42 {
		t.Errorf("entry(41) after the stop = %v, %v; want 42, the host's 41 plus one on the tier", r.out, r.err)
	}
}

// A host function's error reaches the embedder as the interpreter delivers it: the same error, with
// the same text, and not an engine invariant. The tier returns an import call's error unchanged, and
// the interpreter's seam does not wrap it.
//
// NEUTER, run (2026-12-28, darwin/arm64): Call wraps an import call's error in ErrInvariant. This test
// reads "interp: engine invariant broken: compile: engine invariant broken: host function trapped: the
// host refuses" on the tier, and the recursion witness below fails at f(5001) the same way.
func TestAHostFunctionsErrorLeavesTheTierUnchanged(t *testing.T) {
	refusal := errors.New("the host refuses")
	src := `(module
		(import "h" "no" (func $no (param i32) (result i32)))
		(func (export "entry") (param i32) (result i32)
			(i32.add (call $no (local.get 0)) (i32.const 1))))`
	imports := hostImports(map[string]Extern{
		"no": HostExtern(ft(i32s, i32s), func(*Caller, []Value) ([]Value, error) { return nil, refusal }),
	})
	errOn := func(tier string) error {
		t.Setenv("BURROUGHS_COMPILER", tier)
		in := hostLink(t, src, binary.Features{}, imports)
		if compiled := in.tier.ci != nil; compiled != (tier == "1") {
			t.Fatalf("with BURROUGHS_COMPILER=%s the module compiled: %v", tier, compiled)
		}
		_, err := in.Invoke("entry", I32(1))
		return err
	}
	onTier, onInterp := errOn("1"), errOn("0")
	if !errors.Is(onTier, refusal) || errors.Is(onTier, ErrEngineInvariant) {
		t.Errorf("on the tier the host's refusal reached the embedder as %v", onTier)
	}
	if onInterp == nil || onTier == nil || onTier.Error() != onInterp.Error() {
		t.Errorf("the tiers deliver the host's error differently:\n\ttier:        %v\n\tinterpreter: %v", onTier, onInterp)
	}
}

// A suspend inside an import call that compiled code made is the unhandled-suspension outcome, though
// a handler for its tag sits below the compiled frames, as one inside a canon lower's realloc is
// (TestASuspendUnderAReallocIsUnhandled): the import call's driver counts itself on the continuation,
// so the handler search stops there rather than capture the compiled frames and the Go frames over
// them (ADR 0204, Amendment 2). With the tier off the same store handles the suspension, which is the
// answer the tier declines to give, by name.
//
// NEUTER, run (2026-12-28, darwin/arm64): CallImport's count not taken. The search reaches run's
// handler past the compiled frames, and the run panics "index out of range [-1]" in unwind,
// repanicked through Invoke, as the realloc's witness does under its own neuter.
func TestASuspendUnderACompiledFrameIsUnhandled(t *testing.T) {
	onTier := func(tier string) (out []Value, err error) {
		t.Helper()
		t.Setenv("BURROUGHS_COMPILER", tier)
		s := hostLink(t, `(module
			(tag (export "t"))
			(func (export "susp") (suspend 0)))`, contFeatures, nil)
		b := hostLink(t, `(module
			(import "s" "susp" (func $s))
			(func (export "g") (call $s)))`, binary.Features{}, func(_, name string) (Extern, bool) {
			return s.Export(name)
		})
		if compiled := b.tier.ci != nil; compiled != (tier == "1") {
			t.Fatalf("with BURROUGHS_COMPILER=%s module b compiled: %v", tier, compiled)
		}
		a := hostLink(t, `(module
			(import "s" "t" (tag $t))
			(import "b" "g" (func $g))
			(type $f (func))
			(type $k (cont $f))
			(elem declare func $body)
			(func $body (call $g))
			(func (export "run") (result i32)
				(block $h (result (ref $k))
					(resume $k (on $t $h) (cont.new $k (ref.func $body)))
					(return (i32.const 0)))
				(drop)
				(i32.const 1)))`, contFeatures, func(mod, name string) (Extern, bool) {
			if mod == "b" {
				return b.Export(name)
			}
			return s.Export(name)
		})
		return a.Invoke("run")
	}
	if out, err := onTier("0"); err != nil || len(out) != 1 || out[0].Bits != 1 {
		t.Fatalf("with the tier off run returned %v, %v; want 1, the handler's answer", out, err)
	}
	out, err := onTier("1")
	var s *Suspension
	if !errors.As(err, &s) {
		t.Fatalf("on the tier run returned %v, %v; want a *Suspension, since the only handler is under the "+
			"compiled frames", out, err)
	}
}

// The depth is carried across both crossings (ADR 0204), so a recursion that alternates tiers is
// bounded where the interpreter bounds it. f, in module a, calls b's g through its import, and g calls
// a's f back through a table c filled, so on the tier each level of the recursion is an import call
// out of compiled code and a call_indirect into it. f(5000) is the deepest the interpreter allows,
// two frames a level, and f(5001) is exhausted; the tier must agree on both and on the one below.
//
// NEUTER, run (2026-12-28, darwin/arm64): CallImport runs its callee at depth 0 rather than at the
// depth compiled code counted. "f(5001): the tier answers 5001 and the interpreter error: call stack
// exhausted (trap)".
func TestARecursionAcrossTheTiersIsBoundedWhereTheInterpretersIs(t *testing.T) {
	chain := func(tier string) *Instance {
		t.Helper()
		t.Setenv("BURROUGHS_COMPILER", tier)
		b, trap, err := InstantiateLinked(tierModule(t, `(module
			(type $t (func (param i64) (result i64)))
			(table (export "t") 1 funcref)
			(func (export "g") (param i64) (result i64)
				(call_indirect (type $t) (local.get 0) (i32.const 0))))`), nil)
		if err != nil || trap != nil {
			t.Fatalf("b: %v, %v", trap, err)
		}
		a, trap, err := InstantiateLinked(tierModule(t, `(module
			(import "b" "g" (func $g (param i64) (result i64)))
			(func (export "f") (param i64) (result i64)
				(if (result i64) (i64.eqz (local.get 0))
					(then (i64.const 0))
					(else (i64.add (call $g (i64.sub (local.get 0) (i64.const 1))) (i64.const 1))))))`),
			func(_, name string) (Extern, bool) { return b.Export(name) })
		if err != nil || trap != nil {
			t.Fatalf("a: %v, %v", trap, err)
		}
		if compiled := a.tier.ci != nil; compiled != (tier == "1") {
			t.Fatalf("with BURROUGHS_COMPILER=%s module a compiled: %v", tier, compiled)
		}
		_, trap, err = InstantiateLinked(tierModule(t, `(module
			(import "b" "t" (table 1 funcref))
			(import "a" "f" (func $f (param i64) (result i64)))
			(elem (i32.const 0) func $f))`),
			func(mod, name string) (Extern, bool) {
				if mod == "a" {
					return a.Export(name)
				}
				return b.Export(name)
			})
		if err != nil || trap != nil {
			t.Fatalf("c: %v, %v", trap, err)
		}
		return a
	}
	answer := func(a *Instance, n uint64) string {
		out, err := a.Invoke("f", Value{Type: binary.I64, Bits: n})
		if err != nil {
			return "error: " + err.Error()
		}
		return strconv.FormatUint(out[0].Bits, 10)
	}
	onTier, onInterp := chain("1"), chain("0")
	for _, n := range []uint64{4999, 5000, 5001} {
		tier, interp := answer(onTier, n), answer(onInterp, n)
		if tier != interp {
			t.Errorf("f(%d): the tier answers %s and the interpreter %s", n, tier, interp)
		}
		t.Logf("f(%d) = %s", n, interp)
	}
}
