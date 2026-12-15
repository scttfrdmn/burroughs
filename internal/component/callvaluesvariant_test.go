// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"testing"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/text"
)

// variantI64Slot exports `f: func(v: variant { s(string), n(u64) }) -> u32`. The variant's joined flat form is
// `(i32, i64, i32)` (def:flatten_variant): the case index, then the string's pointer and the `u64` sharing an
// `i64` slot, then the string's length. So the core func takes an `i64` where the string's pointer arrives.
//
// For case `s` it returns the string's length times 256 plus its first byte. For case `n` it returns the `u64`'s
// low word.
//
// The variant is exported before `f` uses it, since an exported function's variant needs an externally visible
// name (ADR 0177's V5, Text.md's "External Visibility of Types"). It was anonymous until V5 judged that.
const variantI64Slot = `(component
  (core module $M
    (memory (export "mem") 1)
    (global $next (mut i32) (i32.const 1024))
    (func (export "realloc") (param i32 i32 i32 i32) (result i32)
      (local $r i32)
      (local.set $r (global.get $next))
      (global.set $next (i32.add (global.get $next) (local.get 3)))
      (local.get $r))
    (func (export "f") (param $case i32) (param $w i64) (param $len i32) (result i32)
      (if (result i32) (i32.eqz (local.get $case))
        (then
          (i32.add
            (i32.mul (local.get $len) (i32.const 256))
            (i32.load8_u (i32.wrap_i64 (local.get $w)))))
        (else (i32.wrap_i64 (local.get $w)))))
  )
  (core instance $m (instantiate $M))
  (type $V (variant (case "s" string) (case "n" u64)))
  (export $V' "v" (type $V))
  (func (export "f") (param "v" $V') (result u32)
    (canon lift (core func $m "f") (memory (core memory $m "mem")) (realloc (core func $m "realloc"))))
)`

// TestAHostCallLowersAVariantsStringPayloadIntoAnI64Slot is ADR 0174's witness for the one deferred piece whose
// slot is not an `i32`. A host call of `f` with case `s` defers the string to the callee's task (ADR 0098), and the
// pointer is patched into the variant's joined `i64` slot. The model's `('i32', 'i64')` widening keeps its bits
// (def:lower_flat_variant), so the guest reads "hi" at that address and returns 2*256 + 'h'. Case `n` puts the
// `u64` in the same slot.
//
// NEUTER, run: patch every deferred word as an `i32` (`patchWord`), and the case `s` row fails with
// *"interp: "f" parameter 1 is i64, got i32"*. Case `n` defers nothing, and passes.
func TestAHostCallLowersAVariantsStringPayloadIntoAnI64Slot(t *testing.T) {
	b, err := text.EncodeComponent([]byte(variantI64Slot))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	in, err := Instantiate(b)
	if err != nil {
		t.Fatalf("instantiate: %v", err)
	}
	defer in.Close()
	ts, err := in.ExportParamTypes("f")
	if err != nil || len(ts) != 1 {
		t.Fatalf("ExportParamTypes(f) = %v, %v; want one variant", ts, err)
	}
	for _, row := range []struct {
		name    string
		payload canon.Value
		want    uint32
	}{
		{"s", canon.Str("hi"), 2*256 + 'h'},
		{"n", canon.U64(0x1_0000_002a), 42},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := row.payload
			v, err := canon.Variant(ts[0], row.name, &p)
			if err != nil {
				t.Fatalf("variant: %v", err)
			}
			res, err := in.CallValues("f", v)
			if err != nil {
				t.Fatalf("f(%s): %v", row.name, err)
			}
			if got, ok := res[0].U32(); len(res) != 1 || !ok || got != row.want {
				t.Fatalf("f(%s) = %v, want u32 %d", row.name, res, row.want)
			}
		})
	}
}
