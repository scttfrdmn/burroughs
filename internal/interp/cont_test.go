// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"errors"
	"fmt"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/text"
	"github.com/scttfrdmn/burroughs/internal/validate"
)

// TestEachContinuationInstructionIsDeclinedByName is ADR 0163 (i)'s arm, asserted per instruction:
// a *validated* module whose exported function reaches one of the seven gets
// ErrContinuationUnimplemented, naming the instruction, and not a trap or "no arm for opcode".
//
// Validated first, because the arm's claim is about modules the validator admitted. An invalid
// body reaching it would say nothing about what a real module meets.
//
// Each row's body reaches its instruction as the first thing it executes, so the error is the
// instruction's and not some earlier arm's.
func TestEachContinuationInstructionIsDeclinedByName(t *testing.T) {
	const types = `(type $f (func)) (type $k (cont $f)) (type $f1 (func (param i32))) (type $k1 (cont $f1))`
	rows := []struct {
		op   uint32
		name string
		wat  string
	}{
		{opContNew, "cont_new", `(module ` + types + ` (elem declare func $g) (func $g)
			(func (export "f") (drop (cont.new $k (ref.func $g)))))`},
		{opContBind, "cont_bind", `(module ` + types + `
			(func (export "f") (drop (cont.bind $k1 $k (i32.const 1) (ref.null $k1)))))`},
		{opSuspend, "suspend", `(module ` + types + ` (tag $t) (func (export "f") (suspend $t)))`},
		{opResume, "resume", `(module ` + types + ` (func (export "f") (resume $k (ref.null $k))))`},
		{opResumeThrow, "resume_throw", `(module ` + types + ` (tag $e)
			(func (export "f") (resume_throw $k $e (ref.null $k))))`},
		{opResumeThrowRef, "resume_throw_ref", `(module ` + types + `
			(func (export "f") (resume_throw_ref $k (ref.null exn) (ref.null $k))))`},
		{opSwitch, "switch", `(module (rec (type $ft (func (param (ref null $ct)))) (type $ct (cont $ft)))
			(tag $swap) (func (export "f") (drop (switch $ct $swap (ref.null $ct)))))`},
	}
	if len(rows) != 7 {
		t.Fatalf("%d rows, want one per stack-switching opcode (7)", len(rows))
	}
	f := binary.Features{GC: true, ExceptionHandling: true, StackSwitching: true}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			img, err := text.EncodeModule([]byte(row.wat))
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			m, err := (&binary.Decoder{Features: f}).DecodeModule(img)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if _, verr := validate.Module(m); verr != nil {
				t.Fatalf("validate: %v; the arm is asserted over validated modules only", verr)
			}
			in, trap := mustInst(t, m)
			if trap != nil {
				t.Fatalf("instantiate: %v", trap)
			}
			_, err = in.Invoke("f")
			var tr *Trap
			if errors.As(err, &tr) {
				t.Fatalf("Invoke returned a trap (%v); a missing engine feature is never the module's failure", err)
			}
			for _, sentinel := range []error{ErrContinuationUnimplemented, binary.ErrUnimplementedProposal, ErrUnsupported} {
				if !errors.Is(err, sentinel) {
					t.Errorf("Invoke's error %v does not wrap %q", err, sentinel)
				}
			}
			if errors.Is(err, ErrUnsupportedOp) {
				t.Errorf("Invoke's error %v wraps ErrUnsupportedOp: the arm exists, and it is this decline", err)
			}
			want := fmt.Sprintf("interp: stack switching: %s (%#02x): continuations are not implemented by this engine",
				row.name, row.op)
			if err == nil || err.Error() != want {
				t.Errorf("Invoke's error is %v, want %q", err, want)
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
