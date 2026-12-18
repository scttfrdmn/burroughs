// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// TestACallerSideReallocsPointerIsCheckedAsTheCalleesIs is #1662's witness: a sync cross-component call's result is
// lowered into the caller through the caller's realloc, and def:LiftLowerContext.reallocate's two traps hold there
// as they do on the callee's side (#1660): alignment first, then bounds, a zero-byte request included. Every row of
// caller-realloc.reading is wasmtime 49.0.3's, 10 of 10.
//
// Before the repair, `misaligned` read 82, its list stored and read back at 66, and `empty-past-end` read 65540, an
// empty list lowered at a pointer past the end. `past-end` trapped at the write, and the check here is that it now
// traps at the realloc's bound. Each trap is matched by the reallocate rule's own message, since wasmtime's wording
// is its own.
//
// NEUTER, run: each of guestHeap.Realloc's two checks, as its comment records.
func TestACallerSideReallocsPointerIsCheckedAsTheCalleesIs(t *testing.T) {
	b, err := os.ReadFile("testdata/caller-realloc.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	raw, err := os.ReadFile("testdata/caller-realloc.reading")
	if err != nil {
		t.Fatalf("the committed reading is missing, so this witness has no oracle: %v", err)
	}
	// wasmtime's message for each trap, and the reallocate rule's text in this engine's.
	traps := map[string]string{
		"unaligned pointer":          "is not aligned to",
		"list content out-of-bounds": "past the end of memory",
	}
	rows := 0
	for _, ln := range strings.Split(string(raw), "\n") {
		if ln == "" || strings.HasPrefix(ln, "#") {
			continue
		}
		export, reading, ok := strings.Cut(ln, ": ")
		if !ok {
			t.Fatalf("caller-realloc.reading: row %q has no `: `", ln)
		}
		rows++
		t.Run(export, func(t *testing.T) {
			res, err := runWaitableDropRow(t, b, export)
			if msg, isTrap := strings.CutPrefix(reading, "trap: "); isTrap {
				want, known := traps[msg]
				if !known {
					t.Fatalf("%s: wasmtime's trap %q has no counterpart here", export, msg)
				}
				var trap *interp.Trap
				if !errors.As(err, &trap) || !strings.Contains(err.Error(), want) ||
					!strings.Contains(err.Error(), "def:LiftLowerContext.reallocate") {
					t.Fatalf("%s() = %v, %v; want the reallocate trap %q (the oracle: %s)", export, res, err, want, reading)
				}
				return
			}
			want, perr := strconv.ParseUint(reading, 10, 32)
			if perr != nil {
				t.Fatalf("%s: reading %q is neither a trap nor a u32", export, reading)
			}
			if err != nil {
				t.Fatalf("%s(): %v; the oracle reads %d", export, err, want)
			}
			if v, ok := res[0].U32(); !ok || uint64(v) != want {
				t.Fatalf("%s() = %v; the oracle reads %d", export, res, want)
			}
		})
	}
	if rows != 6 {
		t.Fatalf("caller-realloc.reading has %d rows, want 6", rows)
	}
}
