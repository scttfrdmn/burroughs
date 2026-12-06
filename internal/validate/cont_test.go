// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package validate

import (
	"errors"
	"fmt"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/text"
)

// TestTheCastRestrictionIsVacuousWithoutAContinuationType is the control cont.go's header cites:
// `check_cast` runs on every module's `ref.test`, `ref.cast` and `br_on_cast`, so a rule added for
// stack switching changes no gate-off verdict only if it refuses nothing the gate-off decoder can
// produce.
//
// **The gate-off universe is the decoder's answer, not a list kept here.** Every abstract heap type
// this engine can name is spelled as `(ref.null <name>)` and given to the decoder with GC and
// exception handling on and stack switching off. The ones it admits are the universe. Then every
// one of those, both nullabilities, plus every type a gate-off module can define (func, struct,
// array), is put through checkCast, which must accept them all.
//
// **And the rule is watched refusing**, so the loop above is a measurement of a rule that can fire.
// With the gate on, the two kinds the decoder refused with it off, and a defined continuation type,
// are each refused with ErrInvalidContCast.
func TestTheCastRestrictionIsVacuousWithoutAContinuationType(t *testing.T) {
	gateOff := func(f *binary.Features) { f.GC = true; f.ExceptionHandling = true }
	gateOn := func(f *binary.Features) { gateOff(f); f.StackSwitching = true }

	var offKinds, onlyOn []byte
	for b := range 0x80 {
		name, ok := binary.HeapTypeName(byte(b))
		if !ok {
			continue
		}
		img, err := text.EncodeModule(fmt.Appendf(nil, "(module (func (drop (ref.null %s))))", name))
		if err != nil {
			t.Fatalf("the wat encoder refused (ref.null %s): %v", name, err)
		}
		f := binary.DefaultFeatures()
		gateOff(&f)
		if _, err := (&binary.Decoder{Features: f}).DecodeModule(img); err != nil {
			onlyOn = append(onlyOn, byte(b))
			continue
		}
		offKinds = append(offKinds, byte(b))
	}
	// Exact, because both halves are the claim: twelve forms the gate-off decoder admits, and the
	// two (`cont`, `nocont`) it refuses. A short first list is a universe measured by asking less.
	if len(offKinds) != 12 || len(onlyOn) != 2 {
		t.Fatalf("the gate-off decoder admits %d abstract heap types and refuses %d, want 12 and 2",
			len(offKinds), len(onlyOn))
	}

	const types = `(type (func)) (type (struct)) (type (array i32))`
	off := &validator{mod: decodedModule(t, "(module "+types+")", gateOff)}
	asked := 0
	for _, null := range []bool{false, true} {
		for _, k := range offKinds {
			rt := refAbstract(k, null)
			if err := off.checkCast(rt); err != nil {
				t.Errorf("checkCast refuses %s, which a gate-off module can cast to: %v", rt, err)
			}
			asked++
		}
		for i := range off.mod.Types {
			rt := binary.RefType(uint32(i), null)
			if err := off.checkCast(rt); err != nil {
				t.Errorf("checkCast refuses %s (a %s), which a gate-off module can cast to: %v",
					rt, off.mod.Types[i].Kind, err)
			}
			asked++
		}
	}
	if asked != 30 {
		t.Fatalf("asked checkCast about %d gate-off reference types, want 30 (fifteen heap types, "+
			"both nullabilities)", asked)
	}

	on := &validator{mod: decodedModule(t, "(module "+types+" (type (cont 0)))", gateOn)}
	contIdx := uint32(len(on.mod.Types) - 1)
	if on.mod.Types[contIdx].Kind != binary.CompCont {
		t.Fatalf("type %d is a %s, want the module's continuation type", contIdx, on.mod.Types[contIdx].Kind)
	}
	for _, null := range []bool{false, true} {
		refused := make([]binary.ValType, 0, len(onlyOn)+1)
		for _, k := range onlyOn {
			refused = append(refused, refAbstract(k, null))
		}
		refused = append(refused, binary.RefType(contIdx, null))
		for _, rt := range refused {
			if err := on.checkCast(rt); !errors.Is(err, ErrInvalidContCast) {
				t.Errorf("checkCast(%s) = %v with the gate on, want ErrInvalidContCast; the gate-off "+
					"loop above measured a rule that refuses nothing", rt, err)
			}
		}
		for _, k := range offKinds {
			if err := on.checkCast(refAbstract(k, null)); err != nil {
				t.Errorf("checkCast refuses %s with the gate on: %v", refAbstract(k, null), err)
			}
		}
	}
}
