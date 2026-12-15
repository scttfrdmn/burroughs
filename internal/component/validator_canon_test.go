// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/text"
)

// TestALiftOverA64BitMemoryTakesI64Pointers is V6's witness that a sync lift's core signature is flattened with
// the pointer type of its `memory` (def:MemInst.ptr_type): a string result over a 64-bit memory spills to one `i64`. The
// first draft flattened every pointer as `i32`, and rejected the suite's valid transcode-memory64.wast:121, which
// the lane counted only as a move from refused to nyi-fail. The control lifts the same function into an `i32`
// result, which the 64-bit memory makes the wrong type.
func TestALiftOverA64BitMemoryTakesI64Pointers(t *testing.T) {
	const wat = `(component
  (core module $M
    (memory (export "mem") i64 1)
    (func (export "f") (result %s) unreachable))
  (core instance $m (instantiate $M))
  (func (export "f") (result string) (canon lift (core func $m "f") (memory $m "mem"))))`
	for _, tc := range []struct {
		name, result, want string
	}{
		{"an i64 return pointer", "i64", ""},
		{"an i32 return pointer", "i32", "lowered result types `[I64]` do not match result types `[I32]`"},
	} {
		b, err := text.EncodeComponent([]byte(strings.Replace(wat, "%s", tc.result, 1)))
		if err != nil {
			t.Fatalf("%s: encode: %v", tc.name, err)
		}
		_, err = Load(b)
		switch {
		case tc.want == "" && errors.Is(err, ErrComponentInvalid):
			t.Errorf("%s: %v; want it to validate", tc.name, err)
		case tc.want != "" && (!errors.Is(err, ErrComponentInvalid) || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v; want an invalidity naming %q", tc.name, err, tc.want)
		}
	}
}
