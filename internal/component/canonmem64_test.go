// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/text"
)

// TestACanonOverA64BitMemoryIsDeclinedByName is grave #1887's witness. A canon whose `(memory …)` option names a
// 64-bit memory is valid: the pin's pointers into it are `i64` (def:MemInst.ptr_type), and the validator reads them so
// (TestALiftOverA64BitMemoryTakesI64Pointers). The component runtime carries only 32-bit pointers, so the walk
// declines the canon by name, as `ErrUnsupportedForm`.
//
// **Its two cases are the defect's two halves:**
//   - **a lift with the 64-bit realloc the pin types** was refused as `ErrCanonOptionInvalid`, a valid component
//     called invalid, because the lift's realloc check wants `(i32 i32 i32 i32) -> i32` for every memory. The lane's
//     values/transcode-memory64.wast:121 is this case, and :6 is its lower's twin;
//   - **a lift with no realloc,** a string result spilled to one `i64`, instantiated, and its call would have read
//     the spilled pointer as 32-bit.
//
// **The control:** the same lift over a 32-bit memory still instantiates, so the refusal is the address type and not
// the canon.
//
// **NEUTER, run:** with `refuse64BitCanonMemory` returning nil, the first case fails with `ErrCanonOptionInvalid` and
// the second by instantiating, and the control still passes.
func TestACanonOverA64BitMemoryIsDeclinedByName(t *testing.T) {
	const withRealloc = `(component
  (core module $M
    (memory (export "mem") %ADDR% 1)
    (func (export "realloc") (param %PTR% %PTR% %PTR% %PTR%) (result %PTR%) unreachable)
    (func (export "f") (param %PTR% %PTR%) unreachable))
  (core instance $m (instantiate $M))
  (func (export "f") (param "s" string)
    (canon lift (core func $m "f") (memory $m "mem") (realloc (func $m "realloc")))))`
	const stringResult = `(component
  (core module $M
    (memory (export "mem") %ADDR% 1)
    (func (export "f") (result %PTR%) unreachable))
  (core instance $m (instantiate $M))
  (func (export "f") (result string) (canon lift (core func $m "f") (memory $m "mem"))))`
	build := func(t *testing.T, wat, addr, ptr string) []byte {
		t.Helper()
		src := strings.NewReplacer("%ADDR%", addr, "%PTR%", ptr).Replace(wat)
		b, err := text.EncodeComponent([]byte(src))
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		if _, err := Load(b); err != nil {
			t.Fatalf("the fixture must be valid, so that what is refused is the walk's: %v", err)
		}
		return b
	}
	for _, tc := range []struct{ name, wat string }{
		{"a_lift_with_the_64-bit_realloc_the_pin_types", withRealloc},
		{"a_lift_with_no_realloc_whose_string_result_spills_to_an_i64", stringResult},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, err := Instantiate(build(t, tc.wat, "i64", "i64"))
			if err == nil {
				in.Close()
				t.Fatal("a canon over a 64-bit memory instantiated, so its calls would carry 32-bit pointers")
			}
			if errors.Is(err, ErrCanonOptionInvalid) {
				t.Fatalf("a valid component was refused as invalid: %v", err)
			}
			if !errors.Is(err, ErrUnsupportedForm) || !strings.Contains(err.Error(), "64-bit memory") ||
				!strings.Contains(err.Error(), "#1888") {
				t.Errorf("refused, but not declined by name as ErrUnsupportedForm: %v", err)
			}
		})
	}
	t.Run("the_control_a_32-bit_memory_still_instantiates", func(t *testing.T) {
		for _, wat := range []string{withRealloc, stringResult} {
			in, err := Instantiate(build(t, wat, "", "i32"))
			if err != nil {
				t.Fatalf("the same canon over a 32-bit memory was refused: %v", err)
			}
			in.Close()
		}
	})
}
