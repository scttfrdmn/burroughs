// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"errors"
	"fmt"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// TestTheOperandGuardsAnswerAsTheyDidBeforeTheyInlined is ADR 0147's witness. `needNum` and `needRef` were split
// so they inline, with their messages built out of line, and the split must change neither answer: nil when the
// array holds enough, and below that `ErrEngineInvariant` with the message main built, compared as text.
//
// **The expected text is main's format string, written out here**, so it is an oracle frozen at the split rather
// than a second call of the code under test. The guards are asked directly, over depths below, at and above each
// count, and then through `runFrame` on hand-built, unvalidated bodies, so the inlined copy in the dispatch loop
// is the one that answers: `i32.add` on one operand and `ref.is_null` on none.
//
// **Since the repair recorded in ADR 0147's "The build, as measured", `runFrame` and the locals accessors do not
// call the guards at all**: each site tests `lacksNum` or `lacksRef` and returns `numUnderflow`'s or
// `refUnderflow`'s error itself, with its own count. So the `runFrame` rows are what witness those sites, and two
// rows were added for the accessors, `local.set` and `local.tee` on an empty stack. The direct rows still ask
// `needNum` and `needRef`, which the other families call and which read the same predicates.
//
// NEUTER, run (2026-11-30, darwin/arm64): the i32 arithmetic arm returning numUnderflow(1) where it tests for 2.
// The `i32.add` row fails alone, on its count, and the board stays green, since a validated module never takes that
// branch. And `lacksNum` as `<=`: the four rows whose depth equals the count fail, and the board reads 8503 pass and
// 55268 fail. No `runFrame` row sees that one, because each of them underflows.
func TestTheOperandGuardsAnswerAsTheyDidBeforeTheyInlined(t *testing.T) {
	var asked int
	for depth := range 4 {
		for n := range 4 {
			st := &stack{fiber: fiber{num: make([]uint64, depth), refs: make([]ref, depth)}}
			for _, g := range []struct {
				name string
				got  error
				what string
			}{
				{"needNum", st.needNum(n), "values"},
				{"needRef", st.needRef(n), "references"},
			} {
				asked++
				if depth >= n {
					if g.got != nil {
						t.Errorf("%s(%d) at depth %d = %v, want nil", g.name, n, depth, g.got)
					}
					continue
				}
				want := fmt.Sprintf("%s: stack has %d %s, an instruction wanted %d", ErrEngineInvariant, depth, g.what, n)
				if !errors.Is(g.got, ErrEngineInvariant) || g.got.Error() != want {
					t.Errorf("%s(%d) at depth %d = %v, want %q wrapping ErrEngineInvariant", g.name, n, depth, g.got, want)
				}
			}
		}
	}
	if asked != 32 {
		t.Errorf("asked the guards %d times, want 32", asked)
	}

	oneLocal := []binary.LocalGroup{{Count: 1, Type: binary.I32}}
	for _, row := range []struct {
		name   string
		locals []binary.LocalGroup
		body   []binary.Instr
		want   string
	}{
		{
			"i32.add on one operand", nil,
			[]binary.Instr{{Op: 0x41, Imm0: 1}, {Op: 0x6a}, {Op: 0x0b}},
			"stack has 1 values, an instruction wanted 2",
		},
		{
			"ref.is_null on no reference", nil,
			[]binary.Instr{{Op: opRefIsNull}, {Op: 0x0b}},
			"stack has 0 references, an instruction wanted 1",
		},
		{
			"local.set on an empty stack", oneLocal,
			[]binary.Instr{{Op: 0x21, Imm0: 0}, {Op: 0x0b}},
			"stack has 0 values, an instruction wanted 1",
		},
		{
			"local.tee on an empty stack", oneLocal,
			[]binary.Instr{{Op: 0x22, Imm0: 0}, {Op: 0x0b}},
			"stack has 0 values, an instruction wanted 1",
		},
	} {
		m := &binary.Module{
			Types:   []binary.CompType{{Kind: binary.CompFunc}},
			Funcs:   []binary.Func{{TypeIndex: 0, Locals: row.locals, Body: row.body}},
			Exports: []binary.Export{{Name: "f", Kind: binary.ExternFunc, Index: 0}},
		}
		in, trap := mustInst(t, m)
		if trap != nil {
			t.Fatalf("%s: instantiate: %v", row.name, trap)
		}
		_, err := in.Invoke("f")
		want := fmt.Sprintf("%s: %s", ErrEngineInvariant, row.want)
		if !errors.Is(err, ErrEngineInvariant) || err.Error() != want {
			t.Errorf("%s through runFrame: %v, want %q wrapping ErrEngineInvariant", row.name, err, want)
		}
	}
}
