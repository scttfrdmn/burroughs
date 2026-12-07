// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

// Package callbench measures a Wasm→Wasm call. It is row F0 of the v0.19.0 plan (#1517, #1519): the base arm
// that each frame-stack slice, F1 to F4 (#1521–#1524), is A/B'd against on janus.
//
// # What nothing else here measures
//
// At F0 every Wasm call was a nested Go call (`runFrame` → `call` → `invoke` → `enterFrame`); since F3 (#1523) it is a
// record pushed on the stack and a turn of `runFrame`'s frame loop (`call` → `pushCall`). The frame-stack
// slices move it onto an explicit stack (#1520). No other bench here prices the call itself:
//   - `invokebench` prices the host→guest boundary, with one `Invoke` of an empty body per op;
//   - `stackbench` prices where the interpreter's goroutine stack lands under a branch-heavy loop;
//   - `dispatchbench` and `dropbench` are plain-Go models that never execute a wasm instruction, so they are
//     never effect arms. `loopbench`'s header records how one of them nearly became one.
//
// The search behind that: every `func Benchmark` in the tree, and the guests of each. Four have a guest that makes
// a call, and each times something else with the call as scaffolding: `BenchmarkSP1Arrival` and
// `BenchmarkSP1StraightLine` time a stop's latency, and `invokebench`'s host rows and `internal/wasi/writebench`
// call out to the host.
//
// This package drives the real interpreter, as `loopbench` does. Each guest is wat taken through
// `text.EncodeModule`, the decoder, `validate.Module` and `interp.Instantiate`, and each op is an `Invoke`.
//
// # The rows, and the unit each one reports
//
// Each op is one `Invoke` of the guest's `run`, and `run` makes a fixed number of calls inside it, so the
// boundary's own cost is diluted under the calls'. **So `sec/op` is per `Invoke`, not per call.** Every row also
// reports its own unit through `b.ReportMetric`, and that is the figure to read:
//
//	Leaf          ns/call   `calls` trips of a countdown loop, each adding `(call $one)` to an accumulator
//	LeafNull      ns/trip   Leaf's module with the call replaced by $one's own body, `(i32.const 1)`
//	Nested        ns/call   Leaf with the loop inside `nestDepth` blocks, so their labels are live across each call
//	Fib           ns/call   recursive fib(`fibN`), per activation of $fib (`fibCalls`)
//	Indirect      ns/call   Leaf through `call_indirect` on a one-slot table
//	Ref           ns/call   Leaf through `call_ref`, on a local set to `ref.func $one` before the loop
//	TailChain     ns/call   one `return_call` chain of `calls` tail calls, and `allocs/call`
//	ThrowAcross8  ns/throw  `throws` trips, each a throw from $f1 caught `throwDepth` frames up, in `run`
//
// **$one returns `i32.const 1` rather than nothing, because the correctness check needs it.** An empty callee
// leaves the accumulator nothing to count, so a guest whose call never ran would return the same answer as one
// whose call did. With a value, `run`'s answer is the number of calls that returned.
//
// **Leaf minus LeafNull is the call:** the `call` instruction, the callee's frame entry and its `end`. The two rows
// run the same trips and the same `i32.const 1`, and the null's module still defines $one, so nothing else differs.
// `TestTheNullArmDiffersFromLeafOnlyAtItsStep` pins that. The subtraction is a reading between two rows of one
// binary, and it carries no p-value: an A/B compares each row with itself across arms.
//
// **LeafNull is not the A/B's null.** It makes no call for a slice to change, but a slice that moves pc or fn out of
// Go locals changes the cost of every instruction, LeafNull's included. The floor is the A/B's `--null` arm.
//
// **Nested's blocks enclose the loop rather than the call**, so they are entered once per `Invoke` and the row's
// trips match Leaf's. Nested minus Leaf is then what live labels cost a call, not what entering blocks costs.
//
// # Every guest's answer is asserted
//
// A broken guest must not benchmark fast. Each row computes its answer in Go, and checks `run`'s result once before
// the timed loop and once after it. `TestEveryRowComputesItsAnswer` makes the same check under `go test`. No
// workflow passes `-bench`, so without it CI would never run a guest.
//
// # Gates
//
// Leaf, LeafNull, Nested, Fib and Indirect decode under `binary.DefaultFeatures`. Each other row adds what it needs:
//   - TailChain sets TailCall. The gate is on by default, so this matters only under `BURROUGHS_TAIL_CALL=0`.
//   - ThrowAcross8 sets ExceptionHandling, which is off by default. It does not set GC. `internal/interp`'s EH tests
//     add GC for exnref's heap types, and this guest names none.
//   - Ref turns every gate on, since `call_ref` is folded into GC. `allGates` derives the set from the struct by
//     reflection, so a gate added later is in it without an edit here.
//
// The gates cannot bias a row's timing. They govern what the decoder accepts, and the interpreter reads none of
// them: `grep -n Features internal/interp/*.go`, over the non-test files, matches only comments.
//
// # Allocations
//
// Every row reports allocs/op. That figure includes the allocations made once per `Invoke`, whatever the calls
// inside it do, so no row's allocs/op can read zero, and LeafNull's is not the fixed part of a row that calls.
// TailChain's `allocs/call` removes the fixed part from inside the row: it runs the chain at `calls` tail calls and
// at none, under `testing.AllocsPerRun`, and divides the difference by `calls`. A claim that a tail call stops
// allocating is a claim about that figure, not about allocs/op.
//
// # Running it
//
//	go test ./internal/interp/callbench/ -run XXX -bench .
//	make lab-ab AB='--pkg ./internal/interp/callbench --base <rev> --head <rev> --null'
//
// `--graft` is needed only when an arm's tree predates this package.
package callbench

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/interp"
	"github.com/scttfrdmn/burroughs/internal/text"
	"github.com/scttfrdmn/burroughs/internal/validate"
)

const (
	// calls is the loop rows' trip count per `Invoke`, and TailChain's tail-call count. It is large for
	// `loopbench`'s reason: `Invoke`'s fixed cost has to be negligible in the shortest row, which is LeafNull.
	calls = 100_000

	// nestDepth is how many blocks enclose Nested's loop.
	nestDepth = 8

	// fibN is Fib's argument. fibCalls(23) is the same order as `calls`.
	fibN = 23

	// throwDepth is how many frames a throw crosses: $f1 throws, and `run` catches it this many frames up.
	throwDepth = 8

	// throws is ThrowAcross8's trip count per `Invoke`. A throw costs far more than a call, so it is smaller than
	// `calls`, and still large enough to dilute `Invoke`.
	throws = 10_000
)

// oneBody is $one's body. It is also LeafNull's step, which is what makes LeafNull's step the call inlined.
const oneBody = "(i32.const 1)"

// loopGuest is a module whose export `run` makes $n trips of a countdown loop. Each trip adds `step` to an
// accumulator, and `run` returns it. Every step leaves i32 1, so the answer is the trip count.
//
// The countdown is `br_if` on a `local.tee`'d decrement, as in `loopbench`, so it needs $n of at least 1.
type loopGuest struct {
	fields   string // module fields beyond $one's type and definition
	locals   string // `run`'s locals beyond $acc
	prologue string // instructions `run` executes before the loop
	step     string // an expression leaving i32 1, evaluated once per trip
	nest     int    // blocks enclosing the loop
}

var (
	leafGuest     = loopGuest{step: "(call $one)"}
	leafNullGuest = loopGuest{step: oneBody}
	nestedGuest   = loopGuest{step: leafGuest.step, nest: nestDepth}
	indirectGuest = loopGuest{
		fields: "(table 1 funcref) (elem (i32.const 0) $one)",
		step:   "(call_indirect (type $oneT) (i32.const 0))",
	}
	refGuest = loopGuest{
		fields:   "(elem declare func $one)",
		locals:   " (local $f (ref null $oneT))",
		prologue: "(local.set $f (ref.func $one))",
		step:     "(call_ref $oneT (local.get $f))",
	}
)

// module renders the guest's source.
func (g loopGuest) module() string {
	var b strings.Builder
	b.WriteString("(module\n")
	b.WriteString("\t(type $oneT (func (result i32)))\n")
	fmt.Fprintf(&b, "\t(func $one (type $oneT) %s)\n", oneBody)
	if g.fields != "" {
		fmt.Fprintf(&b, "\t%s\n", g.fields)
	}
	fmt.Fprintf(&b, "\t(func (export \"run\") (param $n i32) (result i32) (local $acc i32)%s\n", g.locals)
	if g.prologue != "" {
		fmt.Fprintf(&b, "\t\t%s\n", g.prologue)
	}
	fmt.Fprintf(&b, "\t\t%s(loop $l\n", strings.Repeat("(block ", g.nest))
	fmt.Fprintf(&b, "\t\t\t(local.set $acc (i32.add (local.get $acc) %s))\n", g.step)
	fmt.Fprintf(&b, "\t\t\t(br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))%s\n",
		strings.Repeat(")", g.nest))
	b.WriteString("\t\t(local.get $acc)))\n")
	return b.String()
}

// fibSrc is Fib's guest: `run` calls $fib once, and $fib recurses twice per activation above n=1.
const fibSrc = `(module
	(func $fib (param $n i32) (result i32)
		(if (result i32) (i32.lt_u (local.get $n) (i32.const 2))
			(then (local.get $n))
			(else (i32.add
				(call $fib (i32.sub (local.get $n) (i32.const 1)))
				(call $fib (i32.sub (local.get $n) (i32.const 2)))))))
	(func (export "run") (param $n i32) (result i32) (call $fib (local.get $n))))`

// fib is the answer $fib computes.
func fib(n int) int {
	a, b := 0, 1
	for range n {
		a, b = b, a+b
	}
	return a
}

// fibCalls is how many activations of $fib one `run` makes: one for the call from `run`, and one per recursive call.
func fibCalls(n int) int {
	if n < 2 {
		return 1
	}
	return 1 + fibCalls(n-1) + fibCalls(n-2)
}

// tailSrc is TailChain's guest: `run` calls $chain once, and $chain tail-calls itself $n times, counting each one
// into $acc. The count is what makes the answer depend on the chain. Without it the chain would answer a constant,
// which a chain that returned early would also answer.
const tailSrc = `(module
	(func $chain (param $n i32) (param $acc i32) (result i32)
		(if (result i32) (i32.eqz (local.get $n))
			(then (local.get $acc))
			(else (return_call $chain
				(i32.sub (local.get $n) (i32.const 1))
				(i32.add (local.get $acc) (i32.const 1))))))
	(func (export "run") (param $n i32) (result i32) (call $chain (local.get $n) (i32.const 0))))`

// throwModule renders ThrowAcross8's guest. $f1 throws, $fk calls $f(k-1), and each trip of `run`'s loop calls
// $f`throwDepth` inside a `try_table` that catches the tag. So each throw is `throwDepth` calls deep when it is
// thrown, and is caught in the frame `throwDepth` frames up. A call that returned would reach `unreachable` and
// trap, and an uncaught throw would end the `Invoke`, so a trip that counts is a throw that was caught.
func throwModule() string {
	var b strings.Builder
	b.WriteString("(module\n\t(tag $e)\n\t(func $f1 (throw $e))\n")
	for k := range throwDepth - 1 {
		fmt.Fprintf(&b, "\t(func $f%d (call $f%d))\n", k+2, k+1)
	}
	fmt.Fprintf(&b, `	(func (export "run") (param $n i32) (result i32) (local $acc i32)
		(loop $l
			(block $h
				(try_table (catch $e $h) (call $f%d))
				(unreachable))
			(local.set $acc (i32.add (local.get $acc) (i32.const 1)))
			(br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
		(local.get $acc)))
`, throwDepth)
	return b.String()
}

// allGates is every gate on. It is derived from the struct, as `internal/spec`'s gate lanes derive theirs, so a gate
// added later is in the set without an edit here.
func allGates(tb testing.TB) binary.Features {
	tb.Helper()
	var f binary.Features
	v := reflect.ValueOf(&f).Elem()
	for i := range v.NumField() {
		if v.Field(i).Kind() != reflect.Bool {
			tb.Fatalf("Features.%s is %s, not a bool, so allGates cannot turn it on", v.Type().Field(i).Name, v.Field(i).Kind())
		}
		v.Field(i).SetBool(true)
	}
	return f
}

// row is one sub-benchmark: a guest, the gates it decodes under, `run`'s argument and answer, and its unit.
type row struct {
	name  string
	src   string
	gates binary.Features
	arg   int32 // `run`'s parameter
	want  int32 // `run`'s answer, computed here and not by the guest
	per   int   // units of `unit` in one `Invoke`
	unit  string
	// tailAllocs adds TailChain's `allocs/call`.
	tailAllocs bool
}

// rows is the package's table, in the order the rows print.
func rows(tb testing.TB) []row {
	tb.Helper()
	def := binary.DefaultFeatures()
	tail := def
	tail.TailCall = true
	eh := def
	eh.ExceptionHandling = true
	return []row{
		{name: "Leaf", src: leafGuest.module(), gates: def, arg: calls, want: calls, per: calls, unit: "ns/call"},
		{name: "LeafNull", src: leafNullGuest.module(), gates: def, arg: calls, want: calls, per: calls, unit: "ns/trip"},
		{name: "Nested", src: nestedGuest.module(), gates: def, arg: calls, want: calls, per: calls, unit: "ns/call"},
		{
			name: "Fib", src: fibSrc, gates: def, arg: fibN, want: int32(fib(fibN)), per: fibCalls(fibN),
			unit: "ns/call",
		},
		{name: "Indirect", src: indirectGuest.module(), gates: def, arg: calls, want: calls, per: calls, unit: "ns/call"},
		{name: "Ref", src: refGuest.module(), gates: allGates(tb), arg: calls, want: calls, per: calls, unit: "ns/call"},
		{
			name: "TailChain", src: tailSrc, gates: tail, arg: calls, want: calls, per: calls, unit: "ns/call",
			tailAllocs: true,
		},
		{
			name: fmt.Sprintf("ThrowAcross%d", throwDepth), src: throwModule(), gates: eh, arg: throws, want: throws,
			per: throws, unit: "ns/throw",
		},
	}
}

// build takes a row's guest through encode, decode under its gates, validation and instantiation.
func build(tb testing.TB, r row) *interp.Instance {
	tb.Helper()
	img, err := text.EncodeModule([]byte(r.src))
	if err != nil {
		tb.Fatalf("%s: encode: %v\n%s", r.name, err, r.src)
	}
	m, err := (&binary.Decoder{Features: r.gates}).DecodeModule(img)
	if err != nil {
		tb.Fatalf("%s: decode: %v\n%s", r.name, err, r.src)
	}
	if _, err := validate.Module(m); err != nil {
		tb.Fatalf("%s: the guest does not validate: %v\n%s", r.name, err, r.src)
	}
	in, trap, lerr := interp.Instantiate(m)
	if lerr != nil {
		tb.Fatalf("%s: link: %v", r.name, lerr)
	}
	if trap != nil {
		tb.Fatalf("%s: instantiate: %v", r.name, trap)
	}
	if derr := in.Deferred(); derr != nil {
		tb.Fatalf("%s: instantiate fell short: %v", r.name, derr)
	}
	return in
}

// check is the row's verdict on one `run`.
func (r row) check(got []interp.Value, err error) error {
	if err != nil {
		return fmt.Errorf("%s: run(%d): %w", r.name, r.arg, err)
	}
	if len(got) != 1 || got[0].Int32() != r.want {
		return fmt.Errorf("%s: run(%d) returned %v, want [%d]: the guest is not doing the work the row is priced by",
			r.name, r.arg, got, r.want)
	}
	return nil
}

// tailAllocsPerCall is the allocations one tail call makes, with `Invoke`'s own removed. The chain runs at `r.arg`
// tail calls and at none, and the difference is divided by `r.arg`.
func tailAllocsPerCall(tb testing.TB, in *interp.Instance, r row) float64 {
	tb.Helper()
	at := func(n int32) float64 {
		var err error
		a := testing.AllocsPerRun(3, func() {
			if _, e := in.Invoke("run", interp.I32(n)); e != nil {
				err = e
			}
		})
		if err != nil {
			tb.Fatalf("%s: run(%d) under AllocsPerRun: %v", r.name, n, err)
		}
		return a
	}
	return (at(r.arg) - at(0)) / float64(r.arg)
}

// BenchmarkCall is the package's rows, one sub-benchmark each. See the package comment for each row's unit.
func BenchmarkCall(b *testing.B) {
	for _, r := range rows(b) {
		b.Run(r.name, func(b *testing.B) {
			in := build(b, r)
			defer func() { _ = in.Close() }()
			// Once outside the timed loop, so a broken guest fails here rather than inside the first measurement.
			if err := r.check(in.Invoke("run", interp.I32(r.arg))); err != nil {
				b.Fatal(err)
			}
			var perTail float64
			if r.tailAllocs {
				perTail = tailAllocsPerCall(b, in, r)
			}
			b.ReportAllocs()
			arg := interp.I32(r.arg)
			var got []interp.Value
			var err error
			for b.Loop() {
				if got, err = in.Invoke("run", arg); err != nil {
					b.Fatal(r.check(got, err))
				}
			}
			if cerr := r.check(got, err); cerr != nil {
				b.Fatal(cerr)
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(r.per), r.unit)
			if r.tailAllocs {
				b.ReportMetric(perTail, "allocs/call")
			}
		})
	}
}

// TestEveryRowComputesItsAnswer runs each row's guest once and checks its answer. No workflow passes `-bench`, so
// this is the only place CI runs a guest, and a guest that broke would otherwise go unseen until a lab run.
func TestEveryRowComputesItsAnswer(t *testing.T) {
	for _, r := range rows(t) {
		t.Run(r.name, func(t *testing.T) {
			in := build(t, r)
			defer func() { _ = in.Close() }()
			if err := r.check(in.Invoke("run", interp.I32(r.arg))); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestTheNullArmDiffersFromLeafOnlyAtItsStep pins the two properties that make Leaf minus LeafNull the call: the
// guests differ in their step and in nothing else, and the null's step is $one's body. Both are assertions about the
// source, and an edit to either guest could falsify them without failing a row.
func TestTheNullArmDiffersFromLeafOnlyAtItsStep(t *testing.T) {
	n := leafNullGuest
	n.step = leafGuest.step
	if n != leafGuest {
		t.Errorf("LeafNull's guest differs from Leaf's in more than its step:\nLeaf     %+v\nLeafNull %+v",
			leafGuest, leafNullGuest)
	}
	if leafNullGuest.step != oneBody {
		t.Errorf("LeafNull's step is %q, want $one's body %q: the null must be the call inlined", leafNullGuest.step,
			oneBody)
	}
	if got := strings.Count(leafGuest.module(), "(call $one)"); got != 1 {
		t.Errorf("Leaf's module has %d `(call $one)`, want 1: the row is priced per trip as one call", got)
	}
}
