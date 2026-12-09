// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"errors"
	"math"
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/text"
	"github.com/scttfrdmn/burroughs/internal/validate"
)

// contFeatures is every gate a continuation needs: the proposal's own, GC's function references and
// exception handling's tags (ADR 0163 (a)).
var contFeatures = binary.Features{GC: true, ExceptionHandling: true, StackSwitching: true}

// contInst encodes, decodes under contFeatures, validates and instantiates an import-free module.
// Validated first, because every claim here is about modules the validator admitted: an invalid body
// would say nothing about what a real module meets.
func contInst(t *testing.T, wat string) *Instance {
	t.Helper()
	img, err := text.EncodeModule([]byte(wat))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	m, err := (&binary.Decoder{Features: contFeatures}).DecodeModule(img)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, verr := validate.Module(m); verr != nil {
		t.Fatalf("validate: %v; the claim is asserted over validated modules only", verr)
	}
	in, trap := mustInst(t, m)
	if trap != nil {
		t.Fatalf("instantiate: %v", trap)
	}
	return in
}

// switchTypes is the symmetric coroutine type the proposal's own examples switch through: a `$ks` takes the
// continuation it was switched from and answers i32, so `switch $ks $sw` is `[(ref null $ks)] -> [(ref null $ks)]`.
// `$k0` is a plain `[] -> [i32]` continuation for a resume to handle the switch from, and `$sw` is the switch's tag,
// `[] -> [i32]` because every computation here answers i32.
const switchTypes = `(rec (type $fs (func (param (ref null $ks)) (result i32))) (type $ks (cont $fs)))
	(type $f0 (func (result i32))) (type $k0 (cont $f0))
	(tag $sw (result i32))`

// TestASwitchAnswersTheReferencesOutcome is the row the decline test gave up at E3 (#1528, ADR 0164 (n)), where the
// decline and its test were deleted with the last instruction it named, and the trap order it pre-registers: a
// switch checks its target before it searches for a handler, as the stack-switching pin's instruction-time `Switch`
// arms do, so a null or consumed target traps even where no handler exists. The lane asserts the rest.
//
// The other six instructions' rows left the decline test at E1 (#1526) and E2 (#1527):
// TestEachE1InstructionAnswersTheReferencesOutcome and TestEachE2InstructionAnswersTheReferencesOutcome.
//
// NEUTER, run (2026-12-08, darwin/arm64): `switchTo` searching for its handler before it checks the target. Both rows
// read "unhandled tag (a switch reached no resume with an (on $tag switch) clause for its tag)" where they want the
// trap. The lane stays green under it: no vector in the pin's suite switches to a bad target with no handler around.
func TestASwitchAnswersTheReferencesOutcome(t *testing.T) {
	rows := []struct {
		name, body, want string
	}{
		{"null", `(drop (switch $ks $sw (ref.null $ks))) (i32.const 0)`, "null continuation reference"},
		{"consumed", `(local $k (ref null $ks))
			(local.set $k (cont.new $ks (ref.func $ret)))
			(drop (resume $ks (ref.null $ks) (local.get $k)))
			(drop (switch $ks $sw (local.get $k))) (i32.const 0)`, "continuation already consumed"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			in := contInst(t, `(module `+switchTypes+` (elem declare func $ret)
				(func $ret (type $fs) (i32.const 7))
				(func (export "f") (result i32) `+row.body+`))`)
			_, err := in.Invoke("f")
			var tr *Trap
			if !errors.As(err, &tr) || tr.Reason != row.want {
				t.Errorf("Invoke's error is %v, want the trap %q, which comes before the handler search", err, row.want)
			}
		})
	}
}

// TestAnUnhandledSwitchLeavesItsTargetResumable is ADR 0164 (n)'s claim order: the stack-switching pin consumes a
// switch's target in the `Prompt` arm that handles the switch, so a switch nothing handles is the `Suspension`
// outcome and its target is still fresh. `unhandled` switches to `$k` with no resume around it, and `run` then
// resumes the same reference, which answers `$ret`'s 7.
//
// NEUTER, run (2026-12-08, darwin/arm64): `switchTo` claiming its target before the handler search. `run` traps
// "continuation already consumed". The lane stays green under it.
func TestAnUnhandledSwitchLeavesItsTargetResumable(t *testing.T) {
	in := contInst(t, `(module `+switchTypes+` (elem declare func $ret)
		(global $k (mut (ref null $ks)) (ref.null $ks))
		(func $ret (type $fs) (i32.const 7))
		(func (export "make") (global.set $k (cont.new $ks (ref.func $ret))))
		(func (export "unhandled") (result i32) (drop (switch $ks $sw (global.get $k))) (i32.const 0))
		(func (export "run") (result i32) (resume $ks (ref.null $ks) (global.get $k))))`)
	if _, err := in.Invoke("make"); err != nil {
		t.Fatalf("make: %v", err)
	}
	_, err := in.Invoke("unhandled")
	var s *Suspension
	if !errors.As(err, &s) || !strings.HasPrefix(err.Error(), "unhandled tag") {
		t.Fatalf("unhandled: %v, want a *Suspension beginning \"unhandled tag\"", err)
	}
	out, err := in.Invoke("run")
	if err != nil || len(out) != 1 || int32(out[0].Bits) != 7 {
		t.Errorf("run, resuming the switch's target after the switch went unhandled: %v, %v; want [7]", out, err)
	}
}

// TestASwitchPassesASuspendClauseForItsTag is ADR 0164 (n)'s search arm: a switch is handled by the first resume
// with an `(on $tag switch)` clause, the pin's `List.memq` over a prompt's switch list, and a resume whose clause
// for the same tag is a suspend's `(on $tag $l)` does not handle it.
//
// `f` resumes `$a` under `(on $sw switch)`. `$a` resumes `$b` under `(on $sw $h)`, and answers 100 more than that
// resume. `$b` switches to `$c`, which answers 42. The outer resume handles the switch, so `$c` runs in `$a`'s place
// and `f` answers 42; a search that took the inner clause would run `$c` in `$b`'s place, and `f` would answer 142.
//
// NEUTER, run (2026-12-08, darwin/arm64): `handlerFor` taking a clause of either kind for a switch. `f` answers 142,
// and the lane loses one `cont.wast` vector.
func TestASwitchPassesASuspendClauseForItsTag(t *testing.T) {
	in := contInst(t, `(module `+switchTypes+`
		(type $fi (func (param i32) (result i32))) (type $ki (cont $fi))
		(elem declare func $a $b $c)
		(func $c (type $fs) (i32.const 42))
		(func $b (result i32) (drop (switch $ks $sw (cont.new $ks (ref.func $c)))) (i32.const 1))
		(func $a (result i32)
			(drop (block $h (result (ref null $ki))
				(return (i32.add (i32.const 100) (resume $k0 (on $sw $h) (cont.new $k0 (ref.func $b)))))))
			(i32.const 200))
		(func (export "f") (result i32) (resume $k0 (on $sw switch) (cont.new $k0 (ref.func $a)))))`)
	out, err := in.Invoke("f")
	if err != nil || len(out) != 1 || int32(out[0].Bits) != 42 {
		t.Errorf("f: %v, %v; want [42], the target run in place of the outer resume's continuation", out, err)
	}
}

// TestASwitchToAHostFunctionGetsItsArgumentsInOrder is the host branch of ADR 0164 (n)'s install: a fresh target
// over an imported host function runs on the handling resume's fiber, as a resume's host branch does, with the
// switch's arguments and the reference to the switching computation last. `bound` binds the first argument before
// the switch, so it is on the target's own fiber and the rest join it there, (k)'s rule for a resume.
//
// **The host function's type is a declared subtype of the target's**, `$fh <: $fs`, whose last parameter is the
// abstract `(ref null cont)`. A switch target's last parameter names a concrete continuation type, and a host
// function cannot be linked over a type that names an index (`hostTypeIsLinkable`, decision 0069), so contravariance
// is the only way a host function becomes a switch target. The host's Go type is read from the decoded module, since
// no exported `binary` constructor spells the abstract `cont`.
//
// The host function answers `10*a + len(args)`, so a missing reference reads as 41 or as an underflow, and both rows
// answer 42 only with (4, ref) in that order.
//
// NEUTER, run (2026-12-08, darwin/arm64): `switchTo`'s host branch without its bound arm, so the switch's values go
// to the resumer's fiber and the bound 4 stays on the target's. The `bound` row fails "engine invariant broken: stack
// has 0 values, an instruction wanted 1". No vector in the pin's suite switches to a host function.
func TestASwitchToAHostFunctionGetsItsArgumentsInOrder(t *testing.T) {
	const types = `(rec (type $fs (sub (func (param i32 (ref null $ks)) (result i32)))) (type $ks (cont $fs)))
		(type $fh (sub $fs (func (param i32 (ref null cont)) (result i32))))
		(type $fz (func (param (ref null $ks)) (result i32))) (type $kz (cont $fz))
		(type $f0 (func (result i32))) (type $k0 (cont $f0))`
	rows := []struct{ name, sw string }{
		{"unbound", `(switch $ks $sw (i32.const 4) (cont.new $ks (ref.func $host)))`},
		{"bound", `(switch $kz $sw (cont.bind $ks $kz (i32.const 4) (cont.new $ks (ref.func $host))))`},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			src := `(module ` + types + `
				(import "env" "host" (func $host (type $fh)))
				(tag $sw (result i32))
				(elem declare func $host $a)
				(func $a (result i32) (drop ` + row.sw + `) (drop) (i32.const 0))
				(func (export "f") (result i32) (resume $k0 (on $sw switch) (cont.new $k0 (ref.func $a)))))`
			img, err := text.EncodeModule([]byte(src))
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			m, err := (&binary.Decoder{Features: contFeatures}).DecodeModule(img)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if _, verr := validate.Module(m); verr != nil {
				t.Fatalf("validate: %v", verr)
			}
			// $fh is the third type: the rec group's two, then it.
			host := HostExtern(m.Types[2].Func, func(_ *Caller, args []Value) ([]Value, error) {
				return []Value{I32(10*int32(args[0].Bits) + int32(len(args)))}, nil
			})
			in := hostLink(t, src, contFeatures, hostImports(map[string]Extern{"host": host}))
			out, err := in.Invoke("f")
			if err != nil || len(out) != 1 || int32(out[0].Bits) != 42 {
				t.Errorf("f: %v, %v; want [42], 10*4 + 2 with the switch's argument first and its reference last",
					out, err)
			}
		})
	}
}

// TestSpellerNamesAContinuationTypeAsOne is ADR 0163 (d)'s speller arm: `cont $ft` the stack-switching
// pin's way (`ContT ut -> "cont " ^ string_of_typeuse ut`), never the `func [] -> []` the default
// arm would have printed.
func TestSpellerNamesAContinuationTypeAsOne(t *testing.T) {
	m := &binary.Module{Types: []binary.CompType{
		{Kind: binary.CompFunc, Final: true, RecStart: 0, RecLen: 1, Func: binary.FuncType{Params: []binary.ValType{binary.I32}}},
		{Kind: binary.CompCont, Final: true, RecStart: 1, RecLen: 1, Cont: 0},
	}}
	s := speller{mod: m}
	if got, want := s.externTag(1), "tag (cont (func [i32] -> []))"; got != want {
		t.Errorf("speller spells type 1 as %q, want %q", got, want)
	}
}

// TestEachE1InstructionAnswersTheReferencesOutcome is the three rows the decline test gave up at E1 (#1526, ADR 0164),
// before E3 (#1528) deleted it, each with the outcome the stack-switching pin's `eval.ml` gives the same body:
// `cont.new` over a function returns, a `suspend` nothing handles is the `Suspension` outcome with "unhandled tag",
// and a `resume` of a null traps "null continuation reference". The lane asserts the rest; these say each arm is
// reached and is not the decline.
func TestEachE1InstructionAnswersTheReferencesOutcome(t *testing.T) {
	const types = `(type $f (func)) (type $k (cont $f))`
	t.Run("cont_new", func(t *testing.T) {
		in := contInst(t, `(module `+types+` (elem declare func $g) (func $g)
			(func (export "f") (drop (cont.new $k (ref.func $g)))))`)
		if _, err := in.Invoke("f"); err != nil {
			t.Errorf("Invoke: %v, want a return", err)
		}
	})
	t.Run("suspend", func(t *testing.T) {
		in := contInst(t, `(module `+types+` (tag $t) (func (export "f") (suspend $t)))`)
		_, err := in.Invoke("f")
		var s *Suspension
		if !errors.As(err, &s) || !strings.HasPrefix(err.Error(), "unhandled tag") {
			t.Errorf("Invoke's error is %v, want a *Suspension beginning \"unhandled tag\"", err)
		}
		var tr *Trap
		if errors.As(err, &tr) {
			t.Errorf("Invoke's error %v is a trap; an unhandled suspension is its own outcome", err)
		}
	})
	t.Run("resume", func(t *testing.T) {
		in := contInst(t, `(module `+types+` (func (export "f") (resume $k (ref.null $k))))`)
		_, err := in.Invoke("f")
		var tr *Trap
		if !errors.As(err, &tr) || tr.Reason != "null continuation reference" {
			t.Errorf("Invoke's error is %v, want the trap \"null continuation reference\"", err)
		}
	})
}

// TestEachE2InstructionAnswersTheReferencesOutcome is the three rows the decline test gave up at E2 (#1527, ADR 0164
// (k), (l)), each with the trap the stack-switching pin's `eval.ml` gives the same
// body, and `resume_throw_ref`'s trap order: its `ResumeThrowRef` arms test the exception reference before the
// continuation, so a body with both null traps "null exception reference". The lane asserts the rest.
//
// NEUTER, run (2026-12-08, darwin/arm64): `resumeThrow` testing the continuation reference before the exception
// reference. The `null_exn_and_null_cont` row reads the trap "null continuation reference", and the other rows pass.
func TestEachE2InstructionAnswersTheReferencesOutcome(t *testing.T) {
	const types = `(type $f (func)) (type $k (cont $f)) (type $f1 (func (param i32))) (type $k1 (cont $f1))`
	rows := []struct {
		name, wat, want string
	}{
		{"cont_bind", `(module ` + types + `
			(func (export "f") (drop (cont.bind $k1 $k (i32.const 1) (ref.null $k1)))))`, "null continuation reference"},
		{"resume_throw", `(module ` + types + ` (tag $e)
			(func (export "f") (resume_throw $k $e (ref.null $k))))`, "null continuation reference"},
		{"null_exn_and_null_cont", `(module ` + types + `
			(func (export "f") (resume_throw_ref $k (ref.null exn) (ref.null $k))))`, "null exception reference"},
		{"null_cont", `(module ` + types + ` (tag $e)
			(func (export "f")
				(block $h (result exnref) (try_table (catch_all_ref $h) (throw $e)) (unreachable))
				(resume_throw_ref $k (ref.null $k))))`, "null continuation reference"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			_, err := contInst(t, row.wat).Invoke("f")
			var tr *Trap
			if !errors.As(err, &tr) || tr.Reason != row.want {
				t.Errorf("Invoke's error is %v, want the trap %q", err, row.want)
			}
		})
	}
}

// bindWrapSrc binds a two-parameter continuation to one parameter. `make` keeps the generation-0 reference in
// `$fresh` and a second copy in `$old`, which the witness rewrites. `bind` binds `$old` with 50 into `$new`,
// `stale` resumes `$fresh`, and `run` resumes `$new` with 8, so `$sub` answers 50 − 8.
const bindWrapSrc = `(module
	(type $f2 (func (param i32 i32) (result i32)))
	(type $k2 (cont $f2))
	(type $f1 (func (param i32) (result i32)))
	(type $k1 (cont $f1))
	(global $fresh (mut (ref null $k2)) (ref.null $k2))
	(global $old (mut (ref null $k2)) (ref.null $k2))
	(global $new (mut (ref null $k1)) (ref.null $k1))
	(elem declare func $sub)
	(func $sub (param i32 i32) (result i32) (i32.sub (local.get 0) (local.get 1)))
	(func (export "make")
		(global.set $fresh (cont.new $k2 (ref.func $sub)))
		(global.set $old (global.get $fresh)))
	(func (export "bind") (global.set $new (cont.bind $k2 $k1 (i32.const 50) (global.get $old))))
	(func (export "stale") (result i32) (resume $k2 (i32.const 1) (i32.const 2) (global.get $fresh)))
	(func (export "run") (result i32) (resume $k1 (i32.const 8) (global.get $new))))`

// TestABindThatWouldWrapMovesTheContinuation is ADR 0164 (k)'s wrap witness, (g)'s for a bind: a bind that would
// wrap a continuation's 32-bit generation moves it to a new object, so the generation-0 reference `cont.new` made can
// never match again, and the bound reference resumes with its value in place.
//
// The generation is set through (g)'s test door: `$old`'s object is stored fresh at 2³² − 1 and `$old`'s reference
// rewritten to match, so `bind` is the bind that wraps. Without the retirement the object itself returns to
// generation 0, and `$fresh` matches it.
//
// NEUTER, run (2026-12-08, darwin/arm64): `contBind`'s wrap branch removed. All three rows fail: `$new` names the
// old object at generation 0; `stale` resumes the bound object and fails "engine invariant broken: "stale" declares
// 1 numeric results and left 2 values on the stack" rather than trapping; and `run` then traps "continuation already
// consumed", since `stale` consumed the object.
func TestABindThatWouldWrapMovesTheContinuation(t *testing.T) {
	in := contInst(t, bindWrapSrc)
	if _, err := in.Invoke("make"); err != nil {
		t.Fatalf("make: %v", err)
	}
	oldG := in.globals[1]
	r := oldG.loadRef()
	if r.Null || r.Obj == nil || r.Obj.cont == nil || r.Addr != 0 {
		t.Fatalf("after make, $old is %+v, want a continuation at generation 0", r)
	}
	old := r.Obj
	old.cont.state.Store(uint64(math.MaxUint32)<<2 | contFresh)
	r.Addr = math.MaxUint32
	oldG.storeRef(r)

	if _, err := in.Invoke("bind"); err != nil {
		t.Fatalf("bind: %v", err)
	}
	if n := in.globals[2].loadRef(); n.Obj == old || n.Addr != 0 {
		t.Errorf("after the wrapping bind, $new names object %p at generation %d, want a new object at 0 (the old "+
			"was %p)", n.Obj, n.Addr, old)
	}
	_, err := in.Invoke("stale")
	var tr *Trap
	if !errors.As(err, &tr) || tr.Reason != "continuation already consumed" {
		t.Errorf("resuming the generation-0 reference after the wrap: %v, want the trap \"continuation already "+
			"consumed\"", err)
	}
	out, err := in.Invoke("run")
	if err != nil || len(out) != 1 || int32(out[0].Bits) != 42 {
		t.Errorf("run, resuming the new object: %v, %v; want [42], 50 − 8 with the bound 50 first", out, err)
	}
}

// TestABoundHostContinuationGetsItsArgumentsInOrder is ADR 0164 (k)'s host witness: `cont.new` over an imported
// host function, bound to its first parameter and resumed with its second, calls the host function with both, in
// declaration order. A fresh host continuation runs on the resumer's fiber, and the bound value is on the
// continuation's, so the resume has to bring it back under the other.
//
// `10*a + b` from (3, 7) is 37, and the reversed order is 73, so an order defect reads as a number, not an error.
//
// NEUTER, run (2026-12-08, darwin/arm64): the host branch's two moves in `resume` removed. The host function is
// called with one value on the resumer's stack where it takes two: "engine invariant broken: stack has 0 values, an
// instruction wanted 1".
func TestABoundHostContinuationGetsItsArgumentsInOrder(t *testing.T) {
	pair := HostExtern(ft([]binary.ValType{binary.I32, binary.I32}, []binary.ValType{binary.I32}),
		func(_ *Caller, args []Value) ([]Value, error) {
			return []Value{I32(10*int32(args[0].Bits) + int32(args[1].Bits))}, nil
		})
	in := hostLink(t, `(module
		(import "env" "pair" (func $pair (param i32 i32) (result i32)))
		(type $f2 (func (param i32 i32) (result i32)))
		(type $k2 (cont $f2))
		(type $f1 (func (param i32) (result i32)))
		(type $k1 (cont $f1))
		(elem declare func $pair)
		(func (export "run") (result i32)
			(resume $k1 (i32.const 7) (cont.bind $k2 $k1 (i32.const 3) (cont.new $k2 (ref.func $pair))))))`,
		contFeatures, hostImports(map[string]Extern{"pair": pair}))
	out, err := in.Invoke("run")
	if err != nil || len(out) != 1 || int32(out[0].Bits) != 37 {
		t.Errorf("run: %v, %v; want [37], 10*3 + 7 with the bound 3 first", out, err)
	}
}

// TestAResumeThrowsClausesHandleALaterSuspend is ADR 0164 (l)'s clause witness: a `resume_throw` installs its own
// handler clauses, as a `resume` does, so a continuation that catches the thrown exception and then suspends a tag
// only the `resume_throw` handles reaches that handler. No vector in the pin's suite puts a clause on a
// `resume_throw` that a later suspend uses.
//
// `$body` suspends `$first` inside a `try_table` for `$exn`. `run` resumes it under a clause for `$first` alone,
// then throws `$exn` into it with a `resume_throw` whose one clause is for `$t`. The body catches `$exn` and
// suspends `$t` with 42, and `run` answers what the clause's label received.
//
// NEUTER, run (2026-12-08, darwin/arm64): `handlerFor` reading clauses only at a `resume`'s record. The `$t` suspend
// finds no handler: "unhandled tag (a suspend with 1 numeric and 0 reference values reached no handler)".
func TestAResumeThrowsClausesHandleALaterSuspend(t *testing.T) {
	in := contInst(t, `(module
		(type $f (func (result i32)))
		(type $k (cont $f))
		(tag $exn)
		(tag $first)
		(tag $t (param i32))
		(elem declare func $body)
		(func $body (result i32)
			(block $h
				(try_table (catch $exn $h)
					(suspend $first)))
			(suspend $t (i32.const 42))
			(i32.const -1))
		(func (export "run") (result i32)
			(local $k (ref null $k))
			(block $h1 (result (ref $k))
				(drop (resume $k (on $first $h1) (cont.new $k (ref.func $body))))
				(return (i32.const -2)))
			(local.set $k)
			(block $h2 (result i32 (ref $k))
				(drop (resume_throw $k $exn (on $t $h2) (local.get $k)))
				(return (i32.const -3)))
			(drop)))`)
	out, err := in.Invoke("run")
	if err != nil || len(out) != 1 || int32(out[0].Bits) != 42 {
		t.Errorf("run: %v, %v; want [42], the value the $t clause's label received", out, err)
	}
}

// rotationSrc is a three-deep chain: `run` resumes $l1, which resumes $l2, which resumes $l3, and $l3 suspends $t
// with 3. Only `run`'s resume handles $t, so the suspension passes two resumes and captures all three continuations.
// `$again` resumes the captured chain from another frame with 40, under a handler of its own that must not fire.
// Each level adds its own constant to what its resume returned, so the result says which resumer each level's
// return reached: 40 + 300 at $l3, + 20000 at $l2, + 1000000 at $l1, which `$again`'s resume returns.
const rotationSrc = `(module
	(type $fr (func (result i32)))
	(type $kr (cont $fr))
	(type $fp (func (param i32) (result i32)))
	(type $kp (cont $fp))
	(tag $t (param i32) (result i32))
	(elem declare func $l1 $l2 $l3)
	(func $l3 (result i32)
		(i32.add (suspend $t (i32.const 3)) (i32.const 300)))
	(func $l2 (result i32)
		(i32.add (resume $kr (cont.new $kr (ref.func $l3))) (i32.const 20000)))
	(func $l1 (result i32)
		(i32.add (resume $kr (cont.new $kr (ref.func $l2))) (i32.const 1000000)))
	(func $again (param $k (ref $kp)) (result i32)
		(block $h (result i32 (ref $kp))
			(return (resume $kp (on $t $h) (i32.const 40) (local.get $k))))
		(drop) (drop)
		(i32.const -3))
	(func (export "run") (result i32)
		(local $k (ref null $kp))
		(block $h (result i32 (ref $kp))
			(drop (resume $kr (on $t $h) (cont.new $kr (ref.func $l1))))
			(return (i32.const -1)))
		(local.set $k)
		(if (i32.ne (i32.const 3)) (then (return (i32.const -2))))
		(call $again (ref.as_non_null (local.get $k)))))`

// TestASuspendThroughThreeContinuationsIsOneSwap is ADR 0164 (b)'s witness, the rotation: a suspend handled two
// resumes out captures a chain of three continuations with one swap, a resume from a different frame installs the
// chain with one swap, and each level's return reaches its own resumer.
//
// The result is 1020340 only if every level returns into the right fiber: $l3's 340 into $l2's resume, $l2's 20340
// into $l1's, and $l1's into `$again`'s. A chain installed with the wrong fiber on the agent returns into the wrong
// frame, and the sum or the arity check says so.
//
// NEUTER, run (2026-12-08, darwin/arm64): `suspend` swapping with the innermost continuation (`st.cont`) rather
// than the head, which leaves the agent on $l2's fiber instead of `run`'s: "engine invariant broken: a switch moves
// 1 numeric and 0 reference values from a fiber holding 0 and 0". It fails only this test, since the wrap witness's
// chain is one deep, where the innermost is the head.
func TestASuspendThroughThreeContinuationsIsOneSwap(t *testing.T) {
	in := contInst(t, rotationSrc)
	out, err := in.Invoke("run")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(out) != 1 || int32(out[0].Bits) != 1020340 {
		t.Errorf("run returned %v, want [1020340]: 40 + 300 at $l3, + 20000 at $l2, + 1000000 at $l1", out)
	}
}

// wrapSrc runs `$body` to its first suspend (`start`), keeping the fresh reference in `$fresh` and the suspended
// one in `$cur`. `step` resumes `$cur` to the body's second suspend, `stale` resumes `$fresh` again, and `finish`
// resumes `$cur` to the body's end.
const wrapSrc = `(module
	(type $f (func))
	(type $k (cont $f))
	(tag $t)
	(global $fresh (mut (ref null $k)) (ref.null $k))
	(global $cur (mut (ref null $k)) (ref.null $k))
	(elem declare func $body)
	(func $body (suspend $t) (suspend $t))
	(func (export "start")
		(global.set $fresh (cont.new $k (ref.func $body)))
		(block $h (result (ref $k))
			(resume $k (on $t $h) (global.get $fresh))
			(unreachable))
		(global.set $cur))
	(func (export "step")
		(block $h (result (ref $k))
			(resume $k (on $t $h) (global.get $cur))
			(unreachable))
		(global.set $cur))
	(func (export "stale")
		(block $h (result (ref $k))
			(resume $k (on $t $h) (global.get $fresh))
			(return))
		(drop))
	(func (export "finish")
		(block $h (result (ref $k))
			(resume $k (on $t $h) (global.get $cur))
			(return))
		(unreachable)))`

// TestAWrappedGenerationRetiresItsObject is ADR 0164 (g)'s witness: a suspend that would wrap a continuation's 32-bit
// generation moves the chain to a new object, so a reference from the old object's generation 0 can never match
// again, and the new reference resumes.
//
// The generation is set through the test door the ADR names: `$cur`'s object is stored at 2³² − 1, suspended, and
// `$cur`'s reference is rewritten to match, so `step`'s suspend is the one that wraps. `$fresh` holds the
// generation-0 reference `cont.new` made. Without the retirement the object itself returns to generation 0, and
// `$fresh` matches it.
//
// NEUTER, run (2026-12-08, darwin/arm64): `suspend`'s wrap branch removed. All three rows fail: `$cur` names the
// old object at generation 0, `stale` returns nil where it should trap, and `finish` traps "continuation already
// consumed", since `stale` resumed the body to its end.
func TestAWrappedGenerationRetiresItsObject(t *testing.T) {
	in := contInst(t, wrapSrc)
	if _, err := in.Invoke("start"); err != nil {
		t.Fatalf("start: %v", err)
	}
	cur := in.globals[1]
	r := cur.loadRef()
	if r.Null || r.Obj == nil || r.Obj.cont == nil || r.Addr != 1 {
		t.Fatalf("after start, $cur is %+v, want a continuation at generation 1", r)
	}
	old := r.Obj
	old.cont.state.Store(uint64(math.MaxUint32)<<2 | contSuspended)
	r.Addr = math.MaxUint32
	cur.storeRef(r)

	if _, err := in.Invoke("step"); err != nil {
		t.Fatalf("step: %v", err)
	}
	if n := cur.loadRef(); n.Obj == old || n.Addr != 0 {
		t.Errorf("after the wrapping suspend, $cur names object %p at generation %d, want a new object at 0 (the "+
			"old was %p)", n.Obj, n.Addr, old)
	}
	_, err := in.Invoke("stale")
	var tr *Trap
	if !errors.As(err, &tr) || tr.Reason != "continuation already consumed" {
		t.Errorf("resuming the generation-0 reference after the wrap: %v, want the trap \"continuation already "+
			"consumed\"", err)
	}
	if _, err := in.Invoke("finish"); err != nil {
		t.Errorf("finish, resuming the new object to the body's end: %v", err)
	}
}

// barrierSrc is a continuation whose body calls the host's `lower`, a canon lower whose function calls the guest's
// `cabi_realloc`, which suspends $t. `run` resumes the body under a handler for $t, outside the realloc.
const barrierSrc = `(module
	(import "env" "lower" (func $lower))
	(type $f (func))
	(type $k (cont $f))
	(tag $t)
	(memory (export "mem") 1)
	(elem declare func $body)
	(func (export "cabi_realloc") (param i32 i32 i32 i32) (result i32)
		(suspend $t)
		(i32.const 0))
	(func $body (call $lower))
	(func (export "run") (result i32)
		(block $h (result (ref $k))
			(resume $k (on $t $h) (cont.new $k (ref.func $body)))
			(return (i32.const 0)))
		(drop)
		(i32.const 1)))`

// TestASuspendUnderAReallocIsUnhandled is ADR 0164 (f)'s witness: a suspend inside a realloc running on a
// continuation's fiber is the unhandled-suspension outcome, though a handler for its tag sits outside the realloc.
// The reference's host `invoke` starts a configuration with no `Prompt`, so the same program is unhandled there;
// here the realloc's driver counts itself on the continuation (`CanonCaller.Realloc`), and the search stops at it.
//
// NEUTER, run (2026-12-08, darwin/arm64): the count not taken, so the search reaches `run`'s handler past the
// realloc's Go frames. The handler then runs inside the realloc's driver, on `run`'s fiber, and the run panics
// "index out of range [-1]", repanicked through `Invoke`. Run twice: with the count in `invoke`, and again after
// E1's A/B moved it to `CanonCaller.Realloc` (`Realloc`'s doc says why).
func TestASuspendUnderAReallocIsUnhandled(t *testing.T) {
	realloc := &Extern{}
	lower := CanonLowerExtern(ft(nil, nil), func(c *CanonCaller, _ []Value) ([]Value, error) {
		_, err := c.Realloc(0, 0, 1, 0)
		return nil, err
	}, CanonOptions{Realloc: realloc})
	in := hostLink(t, barrierSrc, contFeatures, func(module, name string) (Extern, bool) {
		if module == "env" && name == "lower" {
			return lower, true
		}
		return Extern{}, false
	})
	exp, ok := in.Export("cabi_realloc")
	if !ok {
		t.Fatal("the guest exports no cabi_realloc")
	}
	*realloc = exp

	out, err := in.Invoke("run")
	var s *Suspension
	if !errors.As(err, &s) {
		t.Fatalf("run returned %v, %v; want a *Suspension, since the only handler is outside the realloc", out, err)
	}
	// And the run left the agent where it began: a second run reaches the same outcome rather than a stack the
	// first left on a continuation's fiber.
	if _, err := in.Invoke("run"); !errors.As(err, &s) {
		t.Errorf("a second run returned %v; want the same *Suspension", err)
	}
}

// gcSink keeps TestAGCObjectKeepsItsSizeClass's allocations from being optimised away.
var gcSink *gcObj

// TestAGCObjectKeepsItsSizeClass is ADR 0164 (a)'s allocation witness: `gcObj` gained `cont` and went from 40 to 48
// bytes, and a struct or array allocation still takes the 48-byte slot it took before, since Go has no 40-byte size
// class. Read from the allocator, as bytes per allocation over many, and not from the size: the claim is about the
// class, and the size is only half of it.
//
// NEUTER, run (2026-12-08, darwin/arm64): a 16-byte field added to `gcObj`, which reads "takes 64 B, want the 48 B
// class". `mayNotLeave` put back to an `int` in the same run failed TestAnInvokeAllocatesInBasesSizeClasses at
// 328 B, which is ADR 0164 (b)'s other layout claim.
func TestAGCObjectKeepsItsSizeClass(t *testing.T) {
	const class, n = 48, 1 << 16
	in := &Instance{}
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	for range n {
		gcSink = in.alloc(0, nil)
	}
	runtime.ReadMemStats(&m1)
	if got := (m1.TotalAlloc - m0.TotalAlloc) / n; got != class {
		t.Errorf("a gcObj allocation takes %d B, want the %d B class it took at 40 B (unsafe.Sizeof is %d)",
			got, class, unsafe.Sizeof(gcObj{}))
	}
}
