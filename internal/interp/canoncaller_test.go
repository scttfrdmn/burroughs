// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"sync"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// ADR 0144's interp witnesses: a canon call's caller is built once per stack and depth and never written, and a scoped
// binding's arguments are lent from its stack. One witness for what that buys (a warm canon call allocates nothing) and
// four for what it must not cost: a stored caller keeps its fields, the reuse key is every input, a re-entry through
// realloc leaves the adapter's caller and arguments as they were, and concurrent calls on one instance share nothing.

// canonLoopSrc is a guest whose `run(n)` calls the host's `step(acc)` n times, each from the same frame, and answers the
// last `acc`. `step` answers acc+1, so `run(n)` is n.
const canonLoopSrc = `(module
	(import "env" "step" (func $step (param i32) (result i32)))
	(func (export "run") (param $n i32) (result i32) (local $acc i32)
		(block $out
			(loop $l
				(br_if $out (i32.eqz (local.get $n)))
				(local.set $acc (call $step (local.get $acc)))
				(local.set $n (i32.sub (local.get $n) (i32.const 1)))
				(br $l)))
		(local.get $acc)))`

// TestAWarmCanonCallAllocatesNoCallerOrArguments is ADR 0144's allocation witness: an `Invoke` that makes 1000 calls to
// a scoped canon adapter allocates no more than one that makes 10, so a warm canon call allocates no caller, no
// arguments and no result conversion. The adapter answers through one slice it keeps, so what is counted is the
// engine's.
//
// On main the same guest read two allocations a call for the caller and its `Caller`, one for the argument slice and
// one for `pushHostResults`' `refs`. The slack of 10 is for allocations the runtime makes on another goroutine during
// the measurement, which `AllocsPerRun` counts process-wide. Each neuter recorded at its site (`stack.canonCaller`,
// `callAdapter`'s lent arguments, `pushHostResults`' `refs`) adds at least 990.
func TestAWarmCanonCallAllocatesNoCallerOrArguments(t *testing.T) {
	out := []Value{I32(0)}
	step := CanonLowerExtern(ft([]binary.ValType{binary.I32}, []binary.ValType{binary.I32}),
		func(_ *CanonCaller, args []Value) ([]Value, error) {
			out[0] = I32(args[0].Int32() + 1)
			return out, nil
		}, CanonOptions{ScopedArgs: true})
	in := hostLink(t, canonLoopSrc, binary.Features{}, func(module, name string) (Extern, bool) {
		return step, module == "env" && name == "step"
	})
	allocs := func(n int32) float64 {
		return testing.AllocsPerRun(20, func() {
			r, err := in.Invoke("run", I32(n))
			if err != nil || len(r) != 1 || r[0].Int32() != n {
				t.Fatalf("run(%d) = %v, %v; want %d", n, r, err, n)
			}
		})
	}
	few, many := allocs(10), allocs(1000)
	if many > few+10 {
		t.Fatalf("an Invoke making 1000 canon calls allocated %v objects and one making 10 allocated %v: "+
			"%.2f a call, where a warm canon call should allocate none (ADR 0144)", many, few, (many-few)/990)
	}
}

// canonAlternateSrc is a guest whose `run(n)` calls the host's `keep` and `other` alternately, n times each, from one
// frame, so both are called at one depth on one stack.
const canonAlternateSrc = `(module
	(import "env" "keep" (func $keep))
	(import "env" "other" (func $other))
	(func (export "run") (param $n i32)
		(block $out
			(loop $l
				(br_if $out (i32.eqz (local.get $n)))
				(call $keep)
				(call $other)
				(local.set $n (i32.sub (local.get $n) (i32.const 1)))
				(br $l)))))`

// TestAStoredCanonCallerKeepsItsFields is the reason a caller is never written (ADR 0144). A future's and a stream's
// ends, a host stream copy and a served response store the caller they were handed and use it when a completion comes,
// so a caller must keep its fields after the next call at its depth, with another binding, takes the slot. `keep` and
// `other` are bound with different reallocs and called alternately at one depth; `keep` stores every caller it is
// handed, and each must still name `keep`'s realloc and its own depth and stack when the run is over.
//
// NEUTER, run (2026-11-30, darwin/arm64): write the new caller into the slot's old one (`*c = *new`) instead of
// replacing the slot, and every stored caller names `other`'s realloc: "stored caller 0 names realloc 0x… after the
// run, want keep's 0x…", for all five.
func TestAStoredCanonCallerKeepsItsFields(t *testing.T) {
	keepRealloc, otherRealloc := &Extern{}, &Extern{}
	var stored []*CanonCaller
	var snaps []CanonCaller
	keep := CanonLowerExtern(ft(nil, nil), func(c *CanonCaller, _ []Value) ([]Value, error) {
		stored, snaps = append(stored, c), append(snaps, *c)
		return nil, nil
	}, CanonOptions{Realloc: keepRealloc})
	other := CanonLowerExtern(ft(nil, nil), func(*CanonCaller, []Value) ([]Value, error) { return nil, nil },
		CanonOptions{Realloc: otherRealloc})
	in := hostLink(t, canonAlternateSrc, binary.Features{}, func(module, name string) (Extern, bool) {
		switch {
		case module == "env" && name == "keep":
			return keep, true
		case module == "env" && name == "other":
			return other, true
		}
		return Extern{}, false
	})
	if _, err := in.Invoke("run", I32(5)); err != nil {
		t.Fatal(err)
	}
	if len(stored) != 5 {
		t.Fatalf("keep was called %d times, want 5", len(stored))
	}
	for i, c := range stored {
		if c.realloc != keepRealloc {
			t.Errorf("stored caller %d names realloc %p after the run, want keep's %p", i, c.realloc, keepRealloc)
		}
		if *c != snaps[i] {
			t.Errorf("stored caller %d changed after its call: %+v, was %+v", i, *c, snaps[i])
		}
	}
}

// TestACanonCallersKeyIsEveryInputItsConstructorTakes holds `stack.canonCaller`'s key to `newCanonCaller`'s inputs
// (ADR 0144). The two halves fail for different reasons:
//
//   - the field census fails when `CanonCaller` or `Caller` gains a field, until the field is in the comparison and in
//     this list: a field outside the key is one two calls could differ in and still share a caller;
//   - each input changed alone must give a caller carrying it, and the caller already in the slot must not change.
//
// NEUTER, run (2026-11-30, darwin/arm64): compare the memory alone, and the context, thread id, realloc and thread rows
// fail, each "reused the slot's caller"; build a new caller on every call, and the first check fails.
func TestACanonCallersKeyIsEveryInputItsConstructorTakes(t *testing.T) {
	fields := func(typ reflect.Type) []string {
		var out []string
		for i := range typ.NumField() {
			out = append(out, typ.Field(i).Name)
		}
		sort.Strings(out)
		return out
	}
	// Caller is the embedded one; the stack and the depth are the slot, and the rest are compared. `agent` and
	// `ended` are `callHost`'s: `newCanonCaller` takes neither, so a canon caller's are always nil and false, and they
	// are listed here without being in the key (ADR 0155).
	for _, row := range []struct {
		typ  reflect.Type
		want []string
	}{
		{reflect.TypeOf(CanonCaller{}), []string{"Caller", "depth", "enc", "realloc", "st", "t"}},
		{reflect.TypeOf(Caller{}), []string{"agent", "ctx", "ended", "mem", "memErr", "tid"}},
	} {
		if got := fields(row.typ); !reflect.DeepEqual(got, row.want) {
			t.Errorf("%s's fields are %v, and canonCaller's key was written for %v: add the new field to the "+
				"comparison in stack.canonCaller, then to this list", row.typ, got, row.want)
		}
	}

	type in struct {
		ctx     context.Context
		tid     ThreadID
		mem     *memory
		realloc *Extern
		enc     string
		t       *thread
	}
	ctxA, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctxB, cancelB := context.WithCancel(context.Background())
	defer cancelB()
	base := in{ctx: ctxA, tid: 1, mem: &memory{}, realloc: &Extern{}, enc: "utf8", t: &thread{}}
	st := &stack{}
	const depth = 3
	first := st.canonCaller(base.ctx, base.tid, base.mem, nil, base.realloc, base.enc, base.t, depth)
	snap := *first
	if again := st.canonCaller(base.ctx, base.tid, base.mem, nil, base.realloc, base.enc, base.t, depth); again != first {
		t.Fatal("the same inputs at the same depth built a second caller, so a warm call allocates one")
	}
	for _, row := range []struct {
		name string
		edit func(*in)
		has  func(*CanonCaller, in) bool
	}{
		{"context", func(v *in) { v.ctx = ctxB }, func(c *CanonCaller, v in) bool { return c.ctx == v.ctx }},
		{"thread id", func(v *in) { v.tid = 2 }, func(c *CanonCaller, v in) bool { return c.tid == v.tid }},
		{"memory", func(v *in) { v.mem = &memory{} }, func(c *CanonCaller, v in) bool { return c.mem == v.mem }},
		{"realloc", func(v *in) { v.realloc = &Extern{} }, func(c *CanonCaller, v in) bool { return c.realloc == v.realloc }},
		{"thread", func(v *in) { v.t = &thread{} }, func(c *CanonCaller, v in) bool { return c.t == v.t }},
		{"string encoding", func(v *in) { v.enc = "utf16" }, func(c *CanonCaller, v in) bool { return c.enc == v.enc }},
	} {
		v := base
		row.edit(&v)
		got := st.canonCaller(v.ctx, v.tid, v.mem, nil, v.realloc, v.enc, v.t, depth)
		if got == first || !row.has(got, v) {
			t.Errorf("%s changed alone: reused the slot's caller, or built one without the new %s", row.name, row.name)
		}
		if got.st != st || got.depth != depth {
			t.Errorf("%s changed alone: the caller names stack %p depth %d, want %p depth %d", row.name, got.st,
				got.depth, st, depth)
		}
		// Put the base caller's inputs back in the slot for the next row, as a call with them would.
		st.canonCaller(base.ctx, base.tid, base.mem, nil, base.realloc, base.enc, base.t, depth)
	}
	if *first != snap {
		t.Errorf("the first caller changed while its slot was replaced: %+v, was %+v", *first, snap)
	}
	// A memory that came with an error gets its own caller, and the slot keeps what it had.
	memErr := errors.New("no memory")
	held := st.canonCallers[depth]
	if c := st.canonCaller(base.ctx, base.tid, nil, memErr, base.realloc, base.enc, base.t, depth); !errors.Is(c.memErr, memErr) ||
		st.canonCallers[depth] != held {
		t.Error("a memory error's caller did not carry the error, or took the slot")
	}
}

// canonReentrySrc is a guest that re-enters itself through a scoped canon adapter's realloc, on its own stack: `run(d)`
// calls `$nest(d)`, which calls the host's `lower(d, 100d+7)`, and the adapter re-enters the guest twice through
// `cabi_realloc`: first with align 1, which traps, and which the adapter survives; then with align 4, which calls
// `$nest(d-1)`, so host → guest → host → guest nests d deep on the one stack. `lower(0, _)` answers 7 without
// re-entering, and `lower(d, _)` answers 10·v + 3 where v is the inner answer, so `run(d)` is 7 followed by d threes.
const canonReentrySrc = `(module
	(import "env" "lower" (func $lower (param i32 i32) (result i32)))
	(memory (export "mem") 1)
	(func $nest (param $d i32) (result i32)
		(call $lower (local.get $d) (i32.add (i32.mul (local.get $d) (i32.const 100)) (i32.const 7))))
	(func (export "cabi_realloc") (param $p i32) (param $s i32) (param $align i32) (param $n i32) (result i32)
		(if (i32.eq (local.get $align) (i32.const 1)) (then (unreachable)))
		(call $nest (local.get $n)))
	(func (export "run") (param $d i32) (result i32)
		(call $nest (local.get $d))))`

// TestAReentryThroughReallocKeepsTheAdaptersCallerAndArguments is ADR 0144's reentrancy witness. `CanonCaller.Realloc`
// is the one path by which host code re-enters the guest on the caller's stack, so it is where a lent argument window
// or a reused caller could be overwritten by a call above it. At every depth, after a realloc that trapped and one that
// nested the adapter again, the adapter's two arguments and every field of its caller are what they were when it was
// entered.
//
// NEUTER, run (2026-11-30, darwin/arm64): lend every window from the bottom of the region, and every nesting adapter
// reads its arguments as a call above it left them ("lower(2)'s arguments read (1, 107) after its re-entries, want (2,
// 207)"). Keep one caller for the stack and write it in place, and every nesting adapter's caller reads a deeper call's
// depth ("depth 3, was 1").
func TestAReentryThroughReallocKeepsTheAdaptersCallerAndArguments(t *testing.T) {
	realloc := &Extern{}
	var failures []string
	lower := CanonLowerExtern(ft([]binary.ValType{binary.I32, binary.I32}, []binary.ValType{binary.I32}),
		func(c *CanonCaller, args []Value) ([]Value, error) {
			d, tag := args[0].Int32(), args[1].Int32()
			if tag != 100*d+7 {
				failures = append(failures, fmt.Sprintf("lower(%d) was entered with tag %d, want %d", d, tag, 100*d+7))
			}
			if d == 0 {
				return []Value{I32(7)}, nil
			}
			snap := *c
			var trap *Trap
			if _, err := c.Realloc(0, 0, 1, 0); !errors.As(err, &trap) || trap.Reason != "unreachable" {
				failures = append(failures, fmt.Sprintf("the trapping re-entry at depth %d returned %v", d, err))
			}
			v, err := c.Realloc(0, 0, 4, uint32(d-1))
			if err != nil {
				return nil, err
			}
			if args[0].Int32() != d || args[1].Int32() != tag {
				failures = append(failures, fmt.Sprintf("lower(%d)'s arguments read (%d, %d) after its re-entries, "+
					"want (%d, %d)", d, args[0].Int32(), args[1].Int32(), d, tag))
			}
			if *c != snap {
				failures = append(failures, fmt.Sprintf("lower(%d)'s caller changed across its re-entries: depth %d, "+
					"was %d", d, c.depth, snap.depth))
			}
			return []Value{I32(int32(v)*10 + 3)}, nil
		},
		CanonOptions{Realloc: realloc, ScopedArgs: true},
	)
	in := hostLink(t, canonReentrySrc, binary.Features{}, func(module, name string) (Extern, bool) {
		return lower, module == "env" && name == "lower"
	})
	exp, ok := in.Export("cabi_realloc")
	if !ok {
		t.Fatal("the guest exports no cabi_realloc")
	}
	*realloc = exp
	want := int32(7)
	for d := range int32(7) {
		if d > 0 {
			want = want*10 + 3
		}
		failures = nil
		r, err := in.Invoke("run", I32(d))
		if err != nil || len(r) != 1 || r[0].Int32() != want {
			t.Fatalf("run(%d) = %v, %v; want %d", d, r, err, want)
		}
		for _, f := range failures {
			t.Errorf("run(%d): %s", d, f)
		}
	}
}

// canonContextSrc is a guest whose `run(k, n)` sets its context slot 0 through the host's `put` and reads it back
// through `get` n times, each value its own (k·10000 + i), and traps if a read is not the value it put.
const canonContextSrc = `(module
	(import "env" "put" (func $put (param i32)))
	(import "env" "get" (func $get (result i32)))
	(func (export "run") (param $k i32) (param $n i32) (local $i i32) (local $v i32)
		(block $out
			(loop $l
				(br_if $out (i32.ge_u (local.get $i) (local.get $n)))
				(local.set $v (i32.add (i32.mul (local.get $k) (i32.const 10000)) (local.get $i)))
				(call $put (local.get $v))
				(if (i32.ne (call $get) (local.get $v)) (then (unreachable)))
				(local.set $i (i32.add (local.get $i) (i32.const 1)))
				(br $l)))))`

// TestConcurrentCanonCallsOnOneInstanceShareNothing is ADR 0144's concurrency witness, read under `-race`: eight
// `Invoke`s on one instance at once, each on its own stack and all on the instance's one host thread, make canon calls
// that write and read their stack's context slot through their caller, with a lent argument. A caller or a window shared
// between two stacks is a race, and a value another stack put is a trap.
//
// NEUTER, run (2026-11-30, darwin/arm64): share the caller slots between stacks (one package-level array, as a store on
// the thread or the binding would be), and under -race the run reports data races in `stack.canonCaller`; without
// -race, most agents trap "unreachable", having read another agent's context.
func TestConcurrentCanonCallsOnOneInstanceShareNothing(t *testing.T) {
	put := CanonLowerExtern(ft([]binary.ValType{binary.I32}, nil), func(c *CanonCaller, args []Value) ([]Value, error) {
		return nil, c.ContextSet(0, uint32(args[0].Int32()))
	}, CanonOptions{ScopedArgs: true})
	get := CanonLowerExtern(ft(nil, []binary.ValType{binary.I32}), func(c *CanonCaller, _ []Value) ([]Value, error) {
		v, err := c.ContextGet(0)
		return []Value{I32(int32(v))}, err
	}, CanonOptions{ScopedArgs: true})
	in := hostLink(t, canonContextSrc, binary.Features{}, func(module, name string) (Extern, bool) {
		switch {
		case module == "env" && name == "put":
			return put, true
		case module == "env" && name == "get":
			return get, true
		}
		return Extern{}, false
	})
	const agents, calls = 8, 2000
	var wg sync.WaitGroup
	errs := make(chan error, agents)
	for k := range int32(agents) {
		wg.Go(func() {
			if _, err := in.Invoke("run", I32(k+1), I32(calls)); err != nil {
				errs <- fmt.Errorf("agent %d: %w", k+1, err)
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
