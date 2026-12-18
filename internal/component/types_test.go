// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"os"
	"testing"
)

func findExportFunc(c *Component, name string) *FuncType {
	for _, td := range c.Types {
		if td.Kind != TDInstance {
			continue
		}
		for _, e := range td.Inst.Exports {
			if e.Name == name {
				return e.Func
			}
		}
	}
	return nil
}

// TestComponentTypesDecodeToTheSignatures is C.1's exit: p3hello's type section decodes (consumed
// exactly), and the signatures the marshaling reaches resolve to concrete value types against each
// instance type's nested type space — the depth C.2 needs.
func TestComponentTypesDecodeToTheSignatures(t *testing.T) {
	b, err := os.ReadFile(fixtureWasm)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Load(b)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	// output-stream.blocking-write-and-flush: (self: borrow<output-stream>, contents: list<u8>)
	// -> result<_, stream-error>.
	w := findExportFunc(c, "[method]output-stream.blocking-write-and-flush")
	if w == nil {
		t.Fatal("blocking-write-and-flush not decoded")
	}
	if len(w.Params) != 2 {
		t.Fatalf("write params = %d, want 2", len(w.Params))
	}
	if w.Params[0].Type.Kind != VBorrow {
		t.Errorf("write self = kind %d, want VBorrow", w.Params[0].Type.Kind)
	}
	if w.Params[1].Type.Kind != VList || w.Params[1].Type.Elem == nil || w.Params[1].Type.Elem.Kind != VU8 {
		t.Errorf("write contents = %+v, want list<u8>", w.Params[1].Type)
	}
	if w.Result == nil || w.Result.Kind != VResult {
		t.Errorf("write result = %+v, want result", w.Result)
	}

	// get-stdout: () -> own<output-stream>.
	gs := findExportFunc(c, "get-stdout")
	if gs == nil {
		t.Fatal("get-stdout not decoded")
	}
	if len(gs.Params) != 0 || gs.Result == nil || gs.Result.Kind != VOwn {
		t.Errorf("get-stdout = %+v -> %+v, want () -> own", gs.Params, gs.Result)
	}
}

// TestUnmodeledTypeFormRefusedByName witnesses the refuse-by-name discipline for the type section: a
// type form beyond the guest-driven depth (here the map valtype, 0x63) refuses at parse, by the sentinel.
//
// **Its form was the nested component type, 0x41, until #1667 modeled it**, and its fixture was the opcode
// with no declaration count after it. So once 0x41 was read the fixture failed as a short read, and the test
// passed asserting only that Load failed. It asserts the sentinel now, so a fixture that fails for another
// reason fails it.
func TestUnmodeledTypeFormRefusedByName(t *testing.T) {
	comp := append(append([]byte(nil), componentPreamble...), section(byte(SectionType), 0x01, 0x63, 0x7d, 0x7d)...)
	if _, err := Load(comp); !errors.Is(err, ErrUnsupportedForm) {
		t.Fatalf("Load of a map type (0x63): %v; want ErrUnsupportedForm, an unmodeled type form refused by name", err)
	}
}

// TestUnmodeledTypeFormsRefuseByName widens TestUnmodeledTypeFormRefusedByName across the refused-by-name
// set the loader's type decoder bounds: each refuses at parse, naming the form, so the flip's claim is bounded
// by a witnessed boundary rather than an assumed one (#720 forecast; the #714 lesson).
//
// Since #1667 the set holds a component or instance type's core:type declaration of a form declCoreType does not
// decode, where it held every core:type declaration and the nested component type. A declaration has no length
// of its own, so the reader cannot step past it. NEUTER, run: return a zero CoreTypeDef with no error from
// declCoreType's two declines, and both of their cases fail.
//
// The async type forms (async func 0x43, stream 0x66, future 0x65) that this test once bounded here have
// **moved to the gate:async bind refusal** (ADR 0086): they now *decode* (recognized async surface) and
// refuse by name at bind while gate:async is off — witnessed in gate_async_test.go. Decode staying
// permissive so the refusal fires at bind, naming the gate, is the same shape the value-kind refusals have.
func TestUnmodeledTypeFormsRefuseByName(t *testing.T) {
	for _, tc := range []struct {
		name string
		body []byte // a type section body: count=1 then the form
	}{
		{"map-0x63", []byte{0x01, 0x63, 0x7d, 0x7d}},
		{"fixed-length-list-0x67", []byte{0x01, 0x67, 0x7d, 0x02}},
		// instancetype, 1 decl, core:type, an empty rec group: a form the grammar allows and declCoreType does not
		// decode.
		{"instancetype-core-rec-group", []byte{0x01, 0x42, 0x01, 0x00, 0x4e, 0x00}},
		// componenttype, 1 decl, core:type, a module type whose one declaration is an import of a global of a
		// multi-byte value type, which coremodtype.go leaves opaque.
		{"componenttype-core-module-opaque", []byte{
			0x01, 0x41, 0x01, 0x00, 0x50, 0x01, 0x00, 0x01, 'a', 0x01, 'b', 0x03, 0x64, 0x70, 0x00,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			comp := append(append([]byte(nil), componentPreamble...), section(byte(SectionType), tc.body...)...)
			if _, err := Load(comp); !errors.Is(err, ErrUnsupportedForm) {
				t.Fatalf("Load of %s: %v; want ErrUnsupportedForm, an unmodeled type form that must refuse by name",
					tc.name, err)
			}
		})
	}
}

// TestAComponentTypeWithNoTypesLoads loads two component types whose type space is empty when a core module's
// import or export is declared. `wasm-tools validate` accepts both. The first draft of B3 read the last type
// before asking whether the declaration was a type, so each panicked with index out of range [-1], through
// every door (#1667, found by the slice's neuter run).
//
// NEUTER, run: read `sp.local[len(sp.local)-1]` in declSpace.annotation before the isType check, and the test
// panics with index out of range [-1]. `burroughs run` panicked on each case's component the same way.
func TestAComponentTypeWithNoTypesLoads(t *testing.T) {
	for _, tc := range []struct {
		name string
		wasm []byte
	}{
		// (component (type (component (core type $m (module)) (import "a" (core module (type $m))))))
		{"import", []byte{
			0x00, 0x61, 0x73, 0x6d, 0x0d, 0x00, 0x01, 0x00, 0x07, 0x0d, 0x01, 0x41, 0x02, 0x00, 0x50, 0x00, 0x03,
			0x00, 0x01, 0x61, 0x00, 0x11, 0x00,
		}},
		// (component (core type $t (module)) (type (component (export "a" (core module (type $t))))))
		{"export", []byte{
			0x00, 0x61, 0x73, 0x6d, 0x0d, 0x00, 0x01, 0x00, 0x03, 0x03, 0x01, 0x50, 0x00, 0x07, 0x10, 0x01, 0x41,
			0x02, 0x02, 0x00, 0x10, 0x02, 0x01, 0x00, 0x04, 0x00, 0x01, 0x61, 0x00, 0x11, 0x00,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := Load(tc.wasm)
			if err != nil {
				t.Fatalf("Load: %v; want it to load, as wasm-tools validate accepts it", err)
			}
			if len(c.Types) != 1 || c.Types[0].Kind != TDComponent || c.Types[0].Comp == nil {
				t.Fatalf("Types = %+v, want one component type", c.Types)
			}
		})
	}
}
