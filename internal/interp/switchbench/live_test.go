// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package switchbench

import (
	"errors"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// liveSrc is BenchmarkLive's guest, row S5 of the v0.20.0 plan (#1574), whose rows and forecast are ADR 0164's S5
// amendment, (v) to (x), committed before this file was written.
//
//   - `park` makes `$n` continuations over `$body`, each recursing to `$d` frames above its bottom record and then
//     suspending `$t`, exactly as SuspendResume's body does, so depth means what it means there ((q)). A handler
//     stores each reference in `$live`, so all `$n` stay live and suspended. It answers how many it parked.
//   - `drop` nulls the first `$n` slots, and `count` answers how many slots are non-null.
//   - `wake` resumes one parked continuation. Its body traps `unreachable` after the suspend, so the trap is what
//     shows the continuation was suspended rather than done.
//   - `fresh` is NewToCompletion's loop at depth 1: `$n` continuations over `$leaf`, each resumed to its return.
const liveSrc = `(module
	(type $f (func (param i32))) (type $k (cont $f))
	(type $fr (func)) (type $kr (cont $fr))
	(type $f0 (func (result i32))) (type $k0 (cont $f0))
	(tag $t)
	(table $live 10000 (ref null $kr))
	(elem declare func $body $leaf)
	(func $body (param $d i32)
		(if (i32.gt_u (local.get $d) (i32.const 0))
			(then (call $body (i32.sub (local.get $d) (i32.const 1))) (return)))
		(suspend $t)
		(unreachable))
	(func (export "park") (param $n i32) (param $d i32) (result i32) (local $i i32)
		(block $done
			(loop $l
				(br_if $done (i32.ge_u (local.get $i) (local.get $n)))
				(table.set $live (local.get $i)
					(block $h (result (ref $kr))
						(resume $k (on $t $h) (local.get $d) (cont.new $k (ref.func $body)))
						(unreachable)))
				(local.set $i (i32.add (local.get $i) (i32.const 1)))
				(br $l)))
		(local.get $i))
	(func (export "drop") (param $n i32)
		(table.fill $live (i32.const 0) (ref.null $kr) (local.get $n)))
	(func (export "count") (result i32) (local $i i32) (local $c i32)
		(block $done
			(loop $l
				(br_if $done (i32.ge_u (local.get $i) (table.size $live)))
				(if (i32.eqz (ref.is_null (table.get $live (local.get $i))))
					(then (local.set $c (i32.add (local.get $c) (i32.const 1)))))
				(local.set $i (i32.add (local.get $i) (i32.const 1)))
				(br $l)))
		(local.get $c))
	(func (export "wake") (param $i i32)
		(resume $kr (table.get $live (local.get $i))))
	(func $leaf (result i32) (i32.const 1))
	(func (export "fresh") (param $n i32) (result i32) (local $acc i32)
		(loop $l
			(local.set $acc (i32.add (local.get $acc) (resume $k0 (cont.new $k0 (ref.func $leaf)))))
			(br_if $l (local.tee $n (i32.sub (local.get $n) (i32.const 1)))))
		(local.get $acc)))`

// liveCounts are (v)'s live counts, and liveDepths its depths. freshConts is the length of `fresh`'s loop.
var (
	liveCounts = []int32{0, 1000, 10000}
	liveDepths = []int32{1, 32}
)

const freshConts = 50_000

// call invokes one of the guest's exports and answers its one result, or 0 for an export with none.
func call(in *interp.Instance, name string, args ...int32) (int32, error) {
	vs := make([]interp.Value, len(args))
	for i, a := range args {
		vs[i] = interp.I32(a)
	}
	got, err := in.Invoke(name, vs...)
	if err != nil {
		return 0, fmt.Errorf("%s%v: %w", name, args, err)
	}
	if len(got) == 0 {
		return 0, nil
	}
	return got[0].Int32(), nil
}

// expect invokes an export that answers a count and checks it.
func expect(in *interp.Instance, want int32, name string, args ...int32) error {
	got, err := call(in, name, args...)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("%s%v answered %d, want %d", name, args, got, want)
	}
	return nil
}

// heapInUse is the heap's in-use bytes, read right after a collection.
func heapInUse() uint64 {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapAlloc
}

// numGC is the collections the runtime has completed.
func numGC() uint32 {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.NumGC
}

// BenchmarkLive is ADR 0164's (v): one op parks N continuations at depth d, takes the readings, and drops them.
// The figures are the row's own, reported through `b.ReportMetric`, not `sec/op`:
//
//	B/cont            in-use heap with the N live, minus after they are dropped, over N (not at N = 0)
//	ns/first-suspend  `park`'s time over N (not at N = 0)
//	ms/gc             one runtime.GC() with the N live, after a settling one
//	ns/cont           `fresh`'s time over its continuations, with the N live
//	gcs/new           the collections during `fresh`
func BenchmarkLive(b *testing.B) {
	for _, d := range liveDepths {
		for _, n := range liveCounts {
			b.Run(fmt.Sprintf("live=%d/depth=%d", n, d), func(b *testing.B) {
				in := build(b, "Live", liveSrc)
				defer func() { _ = in.Close() }()
				var parkT, gcT, freshT time.Duration
				var bytes, gcs float64
				for b.Loop() {
					t0 := time.Now()
					if err := expect(in, n, "park", n, d); err != nil {
						b.Fatal(err)
					}
					parkT += time.Since(t0)

					runtime.GC()
					t0 = time.Now()
					runtime.GC()
					gcT += time.Since(t0)
					withLive := heapInUse()

					g0 := numGC()
					t0 = time.Now()
					if err := expect(in, freshConts, "fresh", freshConts); err != nil {
						b.Fatal(err)
					}
					freshT += time.Since(t0)
					gcs += float64(numGC() - g0)

					if _, err := call(in, "drop", n); err != nil {
						b.Fatal(err)
					}
					runtime.GC()
					bytes += float64(withLive) - float64(heapInUse())
				}
				ops := float64(b.N)
				if n > 0 {
					b.ReportMetric(bytes/ops/float64(n), "B/cont")
					b.ReportMetric(float64(parkT.Nanoseconds())/ops/float64(n), "ns/first-suspend")
				}
				b.ReportMetric(float64(gcT.Nanoseconds())/ops/1e6, "ms/gc")
				b.ReportMetric(float64(freshT.Nanoseconds())/ops/freshConts, "ns/cont")
				b.ReportMetric(gcs/ops, "gcs/new")
			})
		}
	}
}

// TestLiveParkHoldsSuspendedContinuations is (x)'s first two guards. `park` answers N and leaves N references in the
// table, and a parked continuation is suspended rather than done: resuming it runs its body past the suspend, to the
// `unreachable` there. `drop` empties the table, and `fresh` answers its count. No workflow passes `-bench`, so this
// is where CI runs the guest.
//
// NEUTER, run (2026-12-10, darwin/arm64): `park`'s handler block storing `ref.null` instead of the reference. The
// count reads 0, want 100, and the test fails at that line.
func TestLiveParkHoldsSuspendedContinuations(t *testing.T) {
	const n = 100
	for _, d := range liveDepths {
		t.Run(fmt.Sprintf("depth=%d", d), func(t *testing.T) {
			in := build(t, "Live", liveSrc)
			defer func() { _ = in.Close() }()
			if err := expect(in, n, "park", n, d); err != nil {
				t.Fatal(err)
			}
			if err := expect(in, n, "count"); err != nil {
				t.Fatalf("the table does not hold every parked continuation: %v", err)
			}
			_, err := call(in, "wake", 0)
			var tr *interp.Trap
			if !errors.As(err, &tr) || tr.Reason != "unreachable" {
				t.Fatalf("wake(0): %v, want the trap \"unreachable\" from past the suspend: the continuation park made "+
					"was not suspended", err)
			}
			if _, err := call(in, "drop", n); err != nil {
				t.Fatal(err)
			}
			if err := expect(in, 0, "count"); err != nil {
				t.Fatalf("drop left references in the table: %v", err)
			}
			if err := expect(in, freshConts/100, "fresh", freshConts/100); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestLiveDepthIsFrames is (x)'s third guard, TestEveryRowsDepthIsFrames' for this guest: `park` at a depth past the
// call budget must trap `call stack exhausted`, which only frames that exist can cause.
func TestLiveDepthIsFrames(t *testing.T) {
	in := build(t, "Live", liveSrc)
	defer func() { _ = in.Close() }()
	_, err := call(in, "park", 1, pastBudget)
	var tr *interp.Trap
	if !errors.As(err, &tr) || tr.Reason != "call stack exhausted" {
		t.Errorf("park(1, %d): %v, want the trap \"call stack exhausted\": the depth parameter does not make frames",
			pastBudget, err)
	}
}
