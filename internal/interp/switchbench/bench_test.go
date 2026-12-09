// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

// Package switchbench measures a continuation switch. It is row S2 of the v0.19.0 plan (#1517, #1530): contract
// §7 S-2, *"switch cost SHOULD be O(register save/restore) with no host-call round trip on the switch path"*, read as
// the plan's checkable claim, **a switch's cost is flat in stack depth**, because a switch copies no frames.
//
// The rows, their units and the forecast they are read against are ADR 0164's S2 amendment, (q) and (r), committed
// before this package was written. Each row runs at depth 1 and at depth 1000:
//
//	SuspendResume    ns/trip    a `suspend` a resume's clause handles, and the `resume` that installs it again
//	Switch           ns/switch  two continuations under one `(on $sw switch)` clause, switching to each other
//	NewToCompletion  ns/cont    a `cont.new` over a leaf, its `resume` and the leaf's return
//
// **Depth is what a copying design would pay for, and so it differs by row** ((q)). In SuspendResume and Switch it
// is the number of frames the switching continuation holds above its own bottom record when it switches, in Switch
// for both continuations. In NewToCompletion it is the number of frames below the `resume`, since a fresh
// continuation holds one frame of its own.
//
// **The figures to read are the row's own, reported through `b.ReportMetric`** as in `callbench`, not `sec/op`. Each
// op is two `Invoke`s of the guest's `run`: a long one, which repeats the row's step its full count, and a short one at
// a tenth of the count. Each row reports three figures:
//
//	ns/<unit>        the long Invoke's time over its steps: (r)'s registered figure, Invoke's fixed cost diluted
//	slope-ns/<unit>  the two Invokes' difference in time over their difference in steps: that fixed cost cancelled
//	gcs/op           collections during the op, both Invokes
//
// **The slope is ADR 0164's (t) 1.** The registered run (janus task 351) broke (r)'s flatness on Switch because
// each `Invoke`'s fresh continuations descend and grow their fibers, which 50,000 rounds did not dilute; the slope
// removes that term, since both `Invoke`s pay it. `gcs/op` is there because NewToCompletion's term is the collector's
// ((s), (t) 2), so a run shows it rather than leaving it to a diagnosis.
//
// The reference is `internal/component`'s `BenchmarkSwitchWasm`, the goroutine handoff that the rejected
// goroutine-per-continuation design would have paid, run in the same task.
//
// # Every guest's answer is asserted, and so is its depth
//
// A broken guest must not benchmark fast, and a guest whose depth is not real frames would read flat for free. So
// each row's `run` answers its step count, checked before and after the timed loop and by
// TestEveryRowComputesItsAnswer, and TestEveryRowsDepthIsFrames runs each guest at a depth past the engine's call
// budget and requires `call stack exhausted`.
//
// # Running it
//
//	go test ./internal/interp/switchbench/ -run XXX -bench . -count 10
//	go test ./internal/component/ -run XXX -bench BenchmarkSwitchWasm -count 10
package switchbench

import (
	"errors"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/interp"
	"github.com/scttfrdmn/burroughs/internal/text"
	"github.com/scttfrdmn/burroughs/internal/validate"
)

const (
	// trips is SuspendResume's round trips per long `Invoke`, and conts NewToCompletion's continuations. Each was
	// chosen large for `callbench`'s reason, so that `Invoke`'s fixed cost and a deep row's one descent would be
	// negligible beside it. Task 351 found that false for Switch's deep row, which is why the slope exists. Every
	// count is a multiple of shortDiv.
	trips = 100_000
	conts = 50_000
	// rounds is Switch's loop count per continuation. Each round is one switch by each, so a run makes 2·rounds.
	rounds = 50_000

	// shortDiv is how much shorter the short `Invoke` is than the long one ((t) 1).
	shortDiv = 10

	// pastBudget is a depth no guest can reach: twice the engine's call budget of 10000. It is a property of the
	// engine this package cannot import, so TestEveryRowsDepthIsFrames reads the trap, not the budget.
	pastBudget = 20_000
)

// suspendResumeSrc is SuspendResume's guest. `$body` recurses until it holds `$d` frames above its bottom record,
// then suspends `$t` forever. `run` starts it, then resumes it `$n` times, each resume ended by the next suspend, and
// answers the count.
const suspendResumeSrc = `(module
	(type $f (func (param i32))) (type $k (cont $f))
	(type $fr (func)) (type $kr (cont $fr))
	(tag $t)
	(elem declare func $body)
	(func $body (param $d i32)
		(if (i32.gt_u (local.get $d) (i32.const 0))
			(then (call $body (i32.sub (local.get $d) (i32.const 1))) (return)))
		(loop $l (suspend $t) (br $l)))
	(func (export "run") (param $d i32) (param $n i32) (result i32)
		(local $k (ref null $kr)) (local $c i32)
		(local.set $k (block $h (result (ref $kr))
			(resume $k (on $t $h) (local.get $d) (cont.new $k (ref.func $body)))
			(unreachable)))
		(loop $l
			(local.set $k (block $h (result (ref $kr))
				(resume $kr (on $t $h) (local.get $k))
				(unreachable)))
			(br_if $l (i32.lt_u (local.tee $c (i32.add (local.get $c) (i32.const 1))) (local.get $n))))
		(local.get $c)))`

// switchSrc is Switch's guest. `$co` takes a depth, a round count and its peer, recurses until it holds `$d` frames
// above its bottom record, and then switches to its peer `$n` times, receiving the peer back from each switch. `run`
// binds two of them to the same depth and count and resumes the first under `(on $sw switch)`, with the second as its
// peer. The first answers its count after its last round, and the second is left suspended, so one run makes
// 2·`$n` switches and answers `$n`.
const switchSrc = `(module
	(rec (type $fs (func (param (ref null $ks)) (result i32))) (type $ks (cont $fs)))
	(type $fco (func (param i32 i32 (ref null $ks)) (result i32))) (type $kco (cont $fco))
	(tag $sw (result i32))
	(elem declare func $co)
	(func $co (param $d i32) (param $n i32) (param $peer (ref null $ks)) (result i32) (local $i i32)
		(if (i32.gt_u (local.get $d) (i32.const 0))
			(then (return (call $co (i32.sub (local.get $d) (i32.const 1)) (local.get $n) (local.get $peer)))))
		(loop $l
			(local.set $peer (switch $ks $sw (local.get $peer)))
			(br_if $l (i32.lt_u (local.tee $i (i32.add (local.get $i) (i32.const 1))) (local.get $n))))
		(local.get $i))
	(func (export "run") (param $d i32) (param $n i32) (result i32)
		(resume $ks (on $sw switch)
			(cont.bind $kco $ks (local.get $d) (local.get $n) (cont.new $kco (ref.func $co)))
			(cont.bind $kco $ks (local.get $d) (local.get $n) (cont.new $kco (ref.func $co))))))`

// newToCompletionSrc is NewToCompletion's guest. `run` is one frame, and `$deep` adds frames until `$loop` is called
// with `$d` frames below it. `$loop` makes `$n` continuations over `$leaf`, resumes each to its return, and answers
// the sum of their results, one each.
const newToCompletionSrc = `(module
	(type $f0 (func (result i32))) (type $k0 (cont $f0))
	(elem declare func $leaf)
	(func $leaf (result i32) (i32.const 1))
	(func $loop (param $n i32) (result i32) (local $acc i32)
		(loop $l
			(local.set $acc (i32.add (local.get $acc) (resume $k0 (cont.new $k0 (ref.func $leaf)))))
			(br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
		(local.get $acc))
	(func $deep (param $d i32) (param $n i32) (result i32)
		(if (result i32) (i32.gt_u (local.get $d) (i32.const 1))
			(then (call $deep (i32.sub (local.get $d) (i32.const 1)) (local.get $n)))
			(else (call $loop (local.get $n)))))
	(func (export "run") (param $d i32) (param $n i32) (result i32)
		(if (result i32) (i32.gt_u (local.get $d) (i32.const 1))
			(then (call $deep (i32.sub (local.get $d) (i32.const 1)) (local.get $n)))
			(else (call $loop (local.get $n))))))`

// row is one sub-benchmark: a guest, `run`'s two arguments, its answer, and the unit its step is priced in.
type row struct {
	name  string
	src   string
	depth int32
	n     int32 // `run`'s step count argument
	want  int32 // `run`'s answer, computed here and not by the guest
	per   int   // units of `unit` in one `Invoke`
	unit  string
}

// short is the row at a tenth of its step count: the short `Invoke` of (t) 1. Every row's answer and units scale with
// its step count, so all three divide.
func (r row) short() row {
	r.n, r.want, r.per = r.n/shortDiv, r.want/shortDiv, r.per/shortDiv
	return r
}

// depths are the two depths each row runs at ((q)).
var depths = []int32{1, 1000}

// rows is the package's table, in the order the rows print.
func rows() []row {
	var rs []row
	for _, d := range depths {
		rs = append(rs,
			row{
				name: fmt.Sprintf("SuspendResume/depth=%d", d), src: suspendResumeSrc, depth: d, n: trips,
				want: trips, per: trips, unit: "ns/trip",
			},
			row{
				name: fmt.Sprintf("Switch/depth=%d", d), src: switchSrc, depth: d, n: rounds,
				want: rounds, per: 2 * rounds, unit: "ns/switch",
			},
			row{
				name: fmt.Sprintf("NewToCompletion/depth=%d", d), src: newToCompletionSrc, depth: d, n: conts,
				want: conts, per: conts, unit: "ns/cont",
			},
		)
	}
	return rs
}

// features is every gate a continuation needs on top of the defaults: the proposal's own, GC's function references
// and exception handling's tags (ADR 0163 (a)).
func features() binary.Features {
	f := binary.DefaultFeatures()
	f.GC, f.ExceptionHandling, f.StackSwitching = true, true, true
	return f
}

// build takes a guest through encode, decode under the gates, validation and instantiation.
func build(tb testing.TB, name, src string) *interp.Instance {
	tb.Helper()
	img, err := text.EncodeModule([]byte(src))
	if err != nil {
		tb.Fatalf("%s: encode: %v", name, err)
	}
	m, err := (&binary.Decoder{Features: features()}).DecodeModule(img)
	if err != nil {
		tb.Fatalf("%s: decode: %v", name, err)
	}
	if _, err := validate.Module(m); err != nil {
		tb.Fatalf("%s: the guest does not validate: %v", name, err)
	}
	in, trap, lerr := interp.Instantiate(m)
	if lerr != nil {
		tb.Fatalf("%s: link: %v", name, lerr)
	}
	if trap != nil {
		tb.Fatalf("%s: instantiate: %v", name, trap)
	}
	if derr := in.Deferred(); derr != nil {
		tb.Fatalf("%s: instantiate fell short: %v", name, derr)
	}
	return in
}

// check is the row's verdict on one `run`.
func (r row) check(got []interp.Value, err error) error {
	if err != nil {
		return fmt.Errorf("%s: run(%d, %d): %w", r.name, r.depth, r.n, err)
	}
	if len(got) != 1 || got[0].Int32() != r.want {
		return fmt.Errorf("%s: run(%d, %d) returned %v, want [%d]: the guest is not doing the work the row is "+
			"priced by", r.name, r.depth, r.n, got, r.want)
	}
	return nil
}

// invoke runs the row's `run` once and answers its time and verdict.
func (r row) invoke(in *interp.Instance) (time.Duration, error) {
	depth, n := interp.I32(r.depth), interp.I32(r.n)
	t0 := time.Now()
	got, err := in.Invoke("run", depth, n)
	d := time.Since(t0)
	return d, r.check(got, err)
}

// BenchmarkSwitch is the package's rows, one sub-benchmark each. See the package comment for each row's figures.
func BenchmarkSwitch(b *testing.B) {
	for _, r := range rows() {
		b.Run(r.name, func(b *testing.B) {
			in := build(b, r.name, r.src)
			defer func() { _ = in.Close() }()
			s := r.short()
			// Once each outside the timed loop, so a broken guest fails here rather than inside the first measurement.
			for _, x := range []row{r, s} {
				if _, err := x.invoke(in); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			var long, short time.Duration
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			gcs := ms.NumGC
			for b.Loop() {
				dl, err := r.invoke(in)
				if err != nil {
					b.Fatal(err)
				}
				ds, err := s.invoke(in)
				if err != nil {
					b.Fatal(err)
				}
				long, short = long+dl, short+ds
			}
			runtime.ReadMemStats(&ms)
			ops := float64(b.N)
			b.ReportMetric(float64(long.Nanoseconds())/ops/float64(r.per), r.unit)
			b.ReportMetric(float64((long-short).Nanoseconds())/ops/float64(r.per-s.per), "slope-"+r.unit)
			b.ReportMetric(float64(ms.NumGC-gcs)/ops, "gcs/op")
		})
	}
}

// TestEveryRowComputesItsAnswer runs each row's guest at its long and its short step count and checks both answers.
// No workflow passes `-bench`, so this is the only place CI runs a guest, and a guest that broke would otherwise go
// unseen until a lab run.
func TestEveryRowComputesItsAnswer(t *testing.T) {
	for _, r := range rows() {
		t.Run(r.name, func(t *testing.T) {
			in := build(t, r.name, r.src)
			defer func() { _ = in.Close() }()
			for _, x := range []row{r, r.short()} {
				if _, err := x.invoke(in); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// TestEveryRowsDepthIsFrames is the flatness forecast's vacuity guard: a guest whose depth parameter made no frames
// would read flat at every depth. Each guest is run at `pastBudget` with one step and must trap `call stack
// exhausted`, which only frames that exist can cause, and the same guest at depth 1000 returns, which
// TestEveryRowComputesItsAnswer checks.
//
// NEUTER, run (2026-12-09, darwin/arm64): SuspendResume's `run` starting `$body` at depth 0 whatever its argument.
// Its row returns at 20000 rather than trapping, and TestEveryRowComputesItsAnswer still passes, so the answer check
// alone would not have caught a depth that is not frames.
func TestEveryRowsDepthIsFrames(t *testing.T) {
	for _, r := range rows() {
		if r.depth != depths[len(depths)-1] {
			continue
		}
		t.Run(r.name, func(t *testing.T) {
			in := build(t, r.name, r.src)
			defer func() { _ = in.Close() }()
			_, err := in.Invoke("run", interp.I32(pastBudget), interp.I32(1))
			var tr *interp.Trap
			if !errors.As(err, &tr) || tr.Reason != "call stack exhausted" {
				t.Errorf("run(%d, 1): %v, want the trap \"call stack exhausted\": the depth parameter does not "+
					"make frames, so a flat reading would be vacuous", pastBudget, err)
			}
		})
	}
}
