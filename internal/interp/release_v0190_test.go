// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/text"
	"github.com/scttfrdmn/burroughs/internal/validate"
)

// The release guest's parameters, as pre-registered on #1532.
const (
	relThreads = 4    // green threads in the ring
	relRounds  = 50   // rounds each thread logs
	relYields  = 100  // the generator's suspends
	relDepth   = 5000 // the recursion inside a continuation
)

// Part five's words in the shared memory: the reference's flag, the gate, each agent's arrival, and the data.
const (
	relFlag     = 0x40
	relGate     = 0x44
	relArrivedA = 0x48
	relArrivedB = 0x4c
	relData     = 0x80
	relLog      = 0x1000
)

// releaseSrc is v0.19.0's release guest (#1532): one module, five parts, each an export.
//
//   - green: four continuations in a ring, each logging (id, round) and then switching to the next thread, read from
//     $q. The thread a switch arrives from is stored back into $q, so $q holds each suspended thread's live reference.
//     Thread 3's last round returns the log's length.
//   - generator: a continuation suspends $yield with 1..100, and the consumer sums the payloads. It answers
//     sum·1000 + the number of suspends.
//   - deep: a continuation recurses to the given depth and returns it.
//   - throw: a continuation suspends inside a try_table catching $e, and the resumer resume_throws $e with 7. The
//     continuation's handler answers the payload + 1. -1, -2 and -3 name the three ways it can go wrong.
//   - agentA, agentB: A fills a word, suspends, and publishes the reference behind a flag, then spins in a
//     continuation on the gate. B waits for the flag, spins in its own continuation on the gate, and then resumes A's
//     continuation, which loads the word on B.
const releaseSrc = `(module
	(rec (type $fs (func (param (ref null $ks)) (result i32))) (type $ks (cont $fs)))
	(type $ft (func (param i32 (ref null $ks)) (result i32))) (type $kt (cont $ft))
	(type $fg (func (result i32))) (type $kg (cont $fg))
	(type $fd (func (param i32) (result i32))) (type $kd (cont $fd))
	(tag $sw (result i32))
	(tag $yield (param i32))
	(tag $t0)
	(tag $e (param i32))
	(memory (export "mem") 1 1 shared)
	(table $q 4 (ref null $ks))
	(table $slots 1 (ref null $kg))
	(global $n (mut i32) (i32.const 0))
	(elem declare func $thread $gen $deep $catcher $body $spin)

	(func $thread (param $id i32) (param $prev (ref null $ks)) (result i32) (local $r i32)
		(loop $l
			(if (i32.eqz (ref.is_null (local.get $prev)))
				(then (table.set $q (i32.rem_u (i32.add (local.get $id) (i32.const 3)) (i32.const 4)) (local.get $prev))))
			(i32.store (i32.add (i32.const 0x1000) (i32.shl (global.get $n) (i32.const 2)))
				(i32.or (i32.shl (local.get $id) (i32.const 16)) (local.get $r)))
			(global.set $n (i32.add (global.get $n) (i32.const 1)))
			(if (i32.and (i32.eq (local.get $id) (i32.const 3)) (i32.eq (local.get $r) (i32.const 49)))
				(then (return (global.get $n))))
			(local.set $r (i32.add (local.get $r) (i32.const 1)))
			(local.set $prev (switch $ks $sw
				(table.get $q (i32.rem_u (i32.add (local.get $id) (i32.const 1)) (i32.const 4)))))
			(br $l))
		(unreachable))
	(func (export "green") (result i32) (local $i i32)
		(loop $l
			(table.set $q (local.get $i) (cont.bind $kt $ks (local.get $i) (cont.new $kt (ref.func $thread))))
			(br_if $l (i32.lt_u (local.tee $i (i32.add (local.get $i) (i32.const 1))) (i32.const 4))))
		(resume $ks (on $sw switch) (ref.null $ks) (table.get $q (i32.const 0))))
	(func (export "logAt") (param $k i32) (result i32)
		(i32.load (i32.add (i32.const 0x1000) (i32.shl (local.get $k) (i32.const 2)))))

	(func $gen (result i32) (local $i i32)
		(loop $l
			(local.set $i (i32.add (local.get $i) (i32.const 1)))
			(suspend $yield (local.get $i))
			(br_if $l (i32.lt_u (local.get $i) (i32.const 100))))
		(i32.const 0))
	(func (export "generator") (result i32) (local $k (ref null $kg)) (local $sum i32) (local $n i32)
		(local.set $k (cont.new $kg (ref.func $gen)))
		(block $done
			(loop $l
				(block $h (result i32 (ref $kg))
					(resume $kg (on $yield $h) (local.get $k))
					(drop)
					(br $done))
				local.set $k
				local.get $sum
				i32.add
				local.set $sum
				(local.set $n (i32.add (local.get $n) (i32.const 1)))
				(br $l)))
		(i32.add (i32.mul (local.get $sum) (i32.const 1000)) (local.get $n)))

	(func $deep (param $d i32) (result i32)
		(if (result i32) (i32.eqz (local.get $d))
			(then (i32.const 0))
			(else (i32.add (call $deep (i32.sub (local.get $d) (i32.const 1))) (i32.const 1)))))
	(func (export "deep") (param $d i32) (result i32)
		(resume $kd (local.get $d) (cont.new $kd (ref.func $deep))))

	(func $catcher (result i32)
		(i32.add
			(block $c (result i32)
				(try_table (catch $e $c) (suspend $t0))
				(return (i32.const -1)))
			(i32.const 1)))
	(func (export "throw") (result i32) (local $k (ref null $kg))
		(local.set $k (block $h (result (ref $kg))
			(drop (resume $kg (on $t0 $h) (cont.new $kg (ref.func $catcher))))
			(return (i32.const -2))))
		(drop (block $esc (result i32)
			(return (try_table (result i32) (catch $e $esc)
				(resume_throw $kg $e (i32.const 7) (local.get $k))))))
		(i32.const -3))

	(func $body (param $a i32) (result i32)
		(memory.fill (local.get $a) (i32.const 1) (i32.const 16))
		(suspend $t0)
		(i32.load (local.get $a)))
	(func $spin (param $w i32) (result i32)
		(i32.atomic.store (local.get $w) (i32.const 1))
		(loop $l (br_if $l (i32.eqz (i32.atomic.load (i32.const 0x44)))))
		(i32.const 1))
	(func (export "agentA") (result i32)
		(table.set $slots (i32.const 0) (block $h (result (ref $kg))
			(drop (resume $kd (on $t0 $h) (i32.const 0x80) (cont.new $kd (ref.func $body))))
			(unreachable)))
		(i32.atomic.store (i32.const 0x40) (i32.const 1))
		(resume $kd (i32.const 0x48) (cont.new $kd (ref.func $spin))))
	(func (export "agentB") (result i32)
		(loop $w (br_if $w (i32.eqz (i32.atomic.load (i32.const 0x40)))))
		(drop (resume $kd (i32.const 0x4c) (cont.new $kd (ref.func $spin))))
		(resume $kg (table.get $slots (i32.const 0))))
	(func (export "open") (i32.atomic.store (i32.const 0x44) (i32.const 1)))
	(func (export "word") (param $a i32) (result i32) (i32.atomic.load (local.get $a))))`

// releaseInst builds the release guest with every gate a continuation needs on top of the defaults.
func releaseInst(t *testing.T) *Instance {
	t.Helper()
	img, err := text.EncodeModule([]byte(releaseSrc))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	f := binary.DefaultFeatures()
	f.GC, f.ExceptionHandling, f.StackSwitching = true, true, true
	m, err := (&binary.Decoder{Features: f}).DecodeModule(img)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, verr := validate.Module(m); verr != nil {
		t.Fatalf("validate: %v", verr)
	}
	in, trap := mustInst(t, m)
	if trap != nil {
		t.Fatalf("instantiate: %v", trap)
	}
	closeAtEnd(t, in)
	return in
}

// partI32 runs an export that answers one i32, failing under the part's name.
func partI32(t *testing.T, in *Instance, part, name string, args ...Value) int32 {
	t.Helper()
	got, err := in.Invoke(name, args...)
	if err != nil {
		t.Fatalf("%s: %s: %v", part, name, err)
	}
	if len(got) != 1 {
		t.Fatalf("%s: %s answered %d values, want 1", part, name, len(got))
	}
	return got[0].Int32()
}

// TestTheV0190GuestRunsEveryContinuationEndToEnd is v0.19.0's release witness (#1532), pre-registered on that issue
// before it was written. One WAT guest runs every artifact the release adds, through the internal API with the gate
// on: green threads through `switch`, a generator through suspend and resume, deep recursion inside a continuation
// (S-1), `resume_throw` across a handler, and a stop and a resume of two agents, one of which resumes the other's
// continuation (S-4). Every failure names its part.
//
// # Each part's neuter, run as registered (2026-12-09, darwin/arm64), failing that part alone, by name
//
//  1. green threads: `switchTo` handing its target a null in place of the switched-from reference. Fails "green
//     threads: green: continuation already consumed (trap)".
//  2. generator: a suspend's one-value payload dropped, with a zero pushed in its place. Fails "generator: the
//     consumer summed 0 over 100 suspends, want 5050 over 100".
//  3. deep recursion: `pushCall` refusing a record past 64 while a continuation runs. Fails "deep recursion: deep:
//     call stack exhausted (trap)".
//  4. resume_throw across a handler: `resumeThrow` raising at the resumer for a suspended continuation, as it does
//     for a fresh one. Fails "resume_throw across a handler: answered -3, want 8: the exception escaped the
//     continuation to the resumer".
//  5. stop and resume on two agents: every guest poll skipped while a continuation runs, which is all 29 sites in
//     exec.go, arrayop.go and bulk.go, applied to a scratch copy of the module. Fails "stop and resume on two agents:
//     Stop with both agents spinning inside continuations: … 0 of 2 callers at a safepoint", after Stop's 30s
//     deadline. **A first attempt guarded only the frame-loop head and two branch sites, and the part passed**,
//     because the spin loop reaches another site. So a neuter that does not fail has to be shown to have reached its
//     subject before it is read as a hole in the witness.
func TestTheV0190GuestRunsEveryContinuationEndToEnd(t *testing.T) {
	in := releaseInst(t)

	t.Run("green threads", func(t *testing.T) {
		const part = "green threads"
		if n := partI32(t, in, part, "green"); n != relThreads*relRounds {
			t.Fatalf("%s: the ring logged %d entries, want %d", part, n, relThreads*relRounds)
		}
		for k := range int32(relThreads * relRounds) {
			got := partI32(t, in, part, "logAt", I32(k))
			want := (k%relThreads)<<16 | k/relThreads
			if got != want {
				t.Fatalf("%s: log entry %d is thread %d round %d, want thread %d round %d: the ring did not switch "+
					"in order", part, k, got>>16, got&0xffff, want>>16, want&0xffff)
			}
		}
	})

	t.Run("generator", func(t *testing.T) {
		const part = "generator"
		got := partI32(t, in, part, "generator")
		if sum, n := got/1000, got%1000; sum != relYields*(relYields+1)/2 || n != relYields {
			t.Fatalf("%s: the consumer summed %d over %d suspends, want %d over %d", part, sum, n,
				relYields*(relYields+1)/2, relYields)
		}
	})

	t.Run("deep recursion", func(t *testing.T) {
		const part = "deep recursion"
		if got := partI32(t, in, part, "deep", I32(relDepth)); got != relDepth {
			t.Fatalf("%s: the continuation answered %d, want %d", part, got, relDepth)
		}
	})

	t.Run("resume_throw across a handler", func(t *testing.T) {
		const part = "resume_throw across a handler"
		got := partI32(t, in, part, "throw")
		why := map[int32]string{
			-1: "the continuation's suspend returned normally, so no exception was raised at it",
			-2: "the continuation returned without suspending",
			-3: "the exception escaped the continuation to the resumer",
		}
		if got != 8 {
			t.Fatalf("%s: answered %d, want 8: %s", part, got, why[got])
		}
	})

	t.Run("stop and resume on two agents", func(t *testing.T) {
		const part = "stop and resume on two agents"
		type res struct {
			v   int32
			err error
		}
		start := func(name string) <-chan res {
			ch := make(chan res, 1)
			go func() {
				v, err := in.Invoke(name)
				r := res{err: err}
				if err == nil {
					r.v = v[0].Int32()
				}
				ch <- r
			}()
			return ch
		}
		a, b := start("agentA"), start("agentB")
		opened := false
		// No agent is left spinning whatever fails below (grave #599): resume, open the gate, and wait.
		t.Cleanup(func() {
			in.Resume()
			if !opened {
				if _, err := in.Invoke("open"); err != nil {
					t.Errorf("%s: opening the gate during cleanup: %v", part, err)
				}
				for _, ch := range []<-chan res{a, b} {
					select {
					case <-ch:
					case <-time.After(30 * time.Second):
						t.Errorf("%s: an agent was still spinning 30s after the gate opened (grave #599)", part)
					}
				}
			}
		})

		// The premise, waited on: both agents are spinning inside their continuations. The deadline detects a hang.
		deadline := time.Now().Add(10 * time.Second)
		for partI32(t, in, part, "word", I32(relArrivedA)) == 0 || partI32(t, in, part, "word", I32(relArrivedB)) == 0 {
			if time.Now().After(deadline) {
				t.Fatalf("%s: the two agents did not reach their continuations' loops within 10s", part)
			}
			time.Sleep(time.Millisecond)
		}

		if err := in.Stop(30 * time.Second); err != nil {
			t.Fatalf("%s: Stop with both agents spinning inside continuations: %v", part, err)
		}
		in.world.mu.Lock()
		callers, parked := in.host.callers, in.host.parked
		in.world.mu.Unlock()
		in.Resume()
		if callers != 2 || parked != 2 {
			t.Fatalf("%s: at the stop there were %d callers and %d parked, want 2 and 2", part, callers, parked)
		}

		if _, err := in.Invoke("open"); err != nil {
			t.Fatalf("%s: open: %v", part, err)
		}
		opened = true
		ra, rb := <-a, <-b
		if ra.err != nil || ra.v != 1 {
			t.Fatalf("%s: agent A answered %d, %v, want 1", part, ra.v, ra.err)
		}
		if rb.err != nil || rb.v != 0x01010101 {
			t.Fatalf("%s: agent B's resume of A's continuation answered %#x, %v, want %#x: B did not see A's fill",
				part, uint32(rb.v), rb.err, 0x01010101)
		}
	})
}
