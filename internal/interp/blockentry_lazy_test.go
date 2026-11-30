// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

//go:build !burroughs_scanlane && !burroughs_endtable && !burroughs_sitememo

package interp

import (
	"testing"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// TestEveryHeaderTheTableAnswersIsPairedWithItsEND is ADR 0146's end witness, in the default lane: the structural
// arms read the END from `endAt` and call `endOf` only when it declines, so on the table `frameEnds` builds for a
// decoded body, `endAt` must answer at every structural header with `matchEnd`'s END, and decline everywhere else.
//
// **`matchEnd` is the oracle**, for `TestDecodedPairingTableAgreesWithTheScan`'s reason in the tagged lane: it is
// the scan lane's mechanism, and the table is built by a different one (`buildEnds`' stack of open headers). The
// non-header half is not decoration either: an answer at a slot no header opens would be a branch target taken.
//
// Lane B's table is checked by that tagged test, and reads through the same `endAt`; lanes A and D decline always,
// which `exec.go`'s fallback makes exactly their old behaviour.
func TestEveryHeaderTheTableAnswersIsPairedWithItsEND(t *testing.T) {
	var modules, funcs, tabled, headers, blanks int
	eachCorpusModule(t, func(file string, m *binary.Module) {
		modules++
		in := &Instance{mod: m}
		for i := range m.Funcs {
			fn := &m.Funcs[i]
			funcs++
			tbl := in.frameEnds(fn)
			if tbl != nil {
				tabled++
			}
			for pc, ins := range fn.Body {
				end, ok := endAt(tbl, pc)
				if !isBlockHeader(ins) {
					if ok {
						t.Fatalf("%s func %d: endAt answers %d at %d, where no header opens (op %#02x/%#02x)",
							file, i, end, pc, ins.Prefix, ins.Op)
					}
					blanks++
					continue
				}
				want, err := matchEnd(fn.Body, pc)
				if err != nil {
					t.Fatalf("%s func %d: matchEnd failed at %d on a decoded body: %v", file, i, pc, err)
				}
				if !ok || end != want {
					t.Fatalf("%s func %d: at the header at %d endAt answers (%d, %t), matchEnd %d",
						file, i, pc, end, ok, want)
				}
				headers++
			}
		}
	})
	// Floors under what the corpus supplies, so a corpus that stopped decoding, or tables that came back empty,
	// cannot agree with everything.
	for _, f := range []struct {
		name     string
		got, min int
	}{
		{"modules decoded", modules, 500},
		{"functions seen", funcs, 2000},
		{"functions with a table", tabled, 500},
		{"headers answered", headers, 1000},
		{"blank slots declined", blanks, 2000},
	} {
		if f.got < f.min {
			t.Errorf("%s = %d, want at least %d", f.name, f.got, f.min)
		}
	}
	t.Logf("%d modules · %d functions, %d with a table · %d headers paired as matchEnd pairs them, %d blank slots "+
		"declined", modules, funcs, tabled, headers, blanks)
}
