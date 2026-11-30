// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"path/filepath"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/spec"
	"github.com/scttfrdmn/burroughs/internal/testenv"
	"github.com/scttfrdmn/burroughs/internal/text"
)

// isBlockHeader reports whether ins opens a construct the pairing table pairs with an END: the four structural
// opcodes `buildEnds` and `matchEnd` count.
func isBlockHeader(ins binary.Instr) bool {
	if ins.Prefix != 0x00 {
		return false
	}
	switch ins.Op {
	case opBlock, opLoop, opIf, opTryTable:
		return true
	}
	return false
}

// eachCorpusModule decodes every module the spec corpus carries, as `TestDecodedPairingTableAgreesWithTheScan`
// does, and hands each to f with the file it came from. It skips under the corpus license when the corpus is absent.
func eachCorpusModule(t *testing.T, f func(file string, m *binary.Module)) {
	t.Helper()
	testenv.RequireSuite(t, scanDistSuiteDir)
	paths, err := testenv.SuitePaths(scanDistSuiteDir)
	if err != nil {
		t.Fatalf("SuitePaths %s after RequireSuite passed: %v", scanDistSuiteDir, err)
	}
	for _, p := range paths {
		s, err := spec.ParseFile(filepath.Join(scanDistSuiteDir, p))
		if err != nil {
			continue // the harness's business; the board scores parse failures
		}
		for _, c := range s.Commands {
			img, ok := scanDistImage(c)
			if !ok {
				continue
			}
			m, err := binary.DecodeModule(img)
			if err != nil {
				continue // most of the suite's modules are meant to fail to decode
			}
			f(p, m)
		}
	}
}

// TestAnEmptyBlocktypeIsExactlyTheZeroArityBlockArityAnswers is ADR 0146's arity witness: the structural arms skip
// `blockArity` when `binary.IsEmptyBlockType` holds and leave all four counts zero, so that predicate must hold
// exactly where `binary.BlockType` reports the empty form, and there `blockArity` must answer four zeros.
//
// **Two populations, because each misses what the other sees.** The corpus is every blocktype a spec module
// declares, at the indices and with the type sections real modules have. The synthetic module is one block of
// every form, so a form the corpus happened not to use (a v128 or an indexed reference result) is still asked.
func TestAnEmptyBlocktypeIsExactlyTheZeroArityBlockArityAnswers(t *testing.T) {
	var empty, typed int
	check := func(where string, m *binary.Module, ins binary.Instr) {
		t.Helper()
		_, _, wantEmpty := binary.BlockType(ins.Imm0, ins.Imm1)
		if got := binary.IsEmptyBlockType(ins.Imm0); got != wantEmpty {
			t.Errorf("%s: IsEmptyBlockType(%#x) = %t, BlockType's empty = %t", where, ins.Imm0, got, wantEmpty)
			return
		}
		if !wantEmpty {
			typed++
			return
		}
		empty++
		in := &Instance{mod: m}
		np, nr, rp, rr, err := in.blockArity(ins.Imm0, ins.Imm1)
		if err != nil || np != 0 || nr != 0 || rp != 0 || rr != 0 {
			t.Errorf("%s: an empty blocktype's blockArity is (%d, %d, %d, %d, %v), want four zeros and no error, "+
				"which is what the arms now leave without asking", where, np, nr, rp, rr, err)
		}
	}
	eachCorpusModule(t, func(file string, m *binary.Module) {
		for i := range m.Funcs {
			for _, ins := range m.Funcs[i].Body {
				if isBlockHeader(ins) {
					check(file, m, ins)
				}
			}
		}
	})
	corpusEmpty, corpusTyped := empty, typed

	src := `(module
		(type $t (func (param i32) (result i32)))
		(type $s (struct))
		(func (param i32) (result i32)
			(block (nop))
			(block (result i32) (i32.const 1)) (drop)
			(block (result i64) (i64.const 1)) (drop)
			(block (result f32) (f32.const 1)) (drop)
			(block (result f64) (f64.const 1)) (drop)
			(block (result v128) (v128.const i64x2 0 0)) (drop)
			(block (result funcref) (ref.null func)) (drop)
			(block (result externref) (ref.null extern)) (drop)
			(block (result (ref null $s)) (ref.null $s)) (drop)
			(loop (nop))
			(loop (result i32) (i32.const 1)) (drop)
			(local.get 0) (block (type $t) (param i32) (result i32)) (drop)
			(local.get 0) (if (then (nop)))
			(local.get 0) (if (result i32) (then (i32.const 1)) (else (i32.const 2))) (drop)
			(try_table (catch_all 0))
			(local.get 0)))`
	img, err := text.EncodeModule([]byte(src))
	if err != nil {
		t.Fatalf("encode the every-form module: %v", err)
	}
	f := binary.DefaultFeatures()
	f.GC, f.ExceptionHandling = true, true
	m, err := (&binary.Decoder{Features: f}).DecodeModule(img)
	if err != nil {
		t.Fatalf("decode the every-form module: %v", err)
	}
	for _, ins := range m.Funcs[0].Body {
		if isBlockHeader(ins) {
			check("the every-form module", m, ins)
		}
	}
	synthEmpty, synthTyped := empty-corpusEmpty, typed-corpusTyped

	// Floors, sized under what the corpus supplies, so an emptied corpus or a decoder that stopped filing
	// blocktypes cannot agree with everything; and exact counts for the synthetic module, which this test wrote.
	// The corpus read 966 empty and 1237 typed when this was written.
	if corpusEmpty < 500 || corpusTyped < 500 {
		t.Errorf("the corpus gave %d empty and %d typed blocktypes, want at least 500 of each", corpusEmpty, corpusTyped)
	}
	if synthEmpty != 4 || synthTyped != 11 {
		t.Errorf("the every-form module gave %d empty and %d typed blocktypes, want 4 and 11", synthEmpty, synthTyped)
	}
	t.Logf("corpus: %d empty and %d typed blocktypes agree; the every-form module: %d and %d",
		corpusEmpty, corpusTyped, synthEmpty, synthTyped)
}
