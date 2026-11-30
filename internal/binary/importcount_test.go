// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package binary

import "testing"

// importCountImage is a module importing every extern kind, interleaved, with a different count
// per kind, plus two defined functions after the imported ones.
//
// The counts are 4 functions, 2 tables, 1 memory, 3 globals and 5 tags. They are pairwise distinct
// so that a count filed under the wrong kind reads as a wrong number for both kinds. The kinds are
// interleaved so that a count of positions rather than of kinds is wrong too.
func importCountImage() []byte {
	type imp struct {
		name string
		desc []byte
	}
	fn := []byte{0x00, 0x00}           // func, type 0
	tab := []byte{0x01, 0x70, 0x00, 1} // table, funcref, min 1
	mem := []byte{0x02, 0x00, 1}       // memory, min 1
	glob := []byte{0x03, 0x7f, 0x00}   // global, i32, immutable
	tag := []byte{0x04, 0x00, 0x00}    // tag, attribute 0, type 0
	imports := []imp{
		{"f0", fn},
		{"tag0", tag},
		{"t0", tab},
		{"g0", glob},
		{"tag1", tag},
		{"f1", fn},
		{"mem", mem},
		{"tag2", tag},
		{"g1", glob},
		{"f2", fn},
		{"tag3", tag},
		{"t1", tab},
		{"g2", glob},
		{"tag4", tag},
		{"f3", fn},
	}

	// The import section's payload is past 127 bytes, so its size takes two LEB128 bytes.
	section := func(id byte, payload []byte) []byte {
		out := []byte{id}
		for n := uint(len(payload)); ; n >>= 7 {
			if n < 0x80 {
				out = append(out, byte(n))
				break
			}
			out = append(out, byte(n&0x7f|0x80))
		}
		return append(out, payload...)
	}
	importPayload := []byte{byte(len(imports))}
	for _, im := range imports {
		importPayload = append(importPayload, 1, 'm', byte(len(im.name)))
		importPayload = append(importPayload, im.name...)
		importPayload = append(importPayload, im.desc...)
	}

	img := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
	img = append(img, section(0x01, []byte{0x01, 0x60, 0x00, 0x00})...)                   // type: () -> ()
	img = append(img, section(0x02, importPayload)...)                                    // import
	img = append(img, section(0x03, []byte{0x02, 0x00, 0x00})...)                         // function: two of type 0
	img = append(img, section(0x0a, []byte{0x02, 0x02, 0x00, 0x0b, 0x02, 0x00, 0x0b})...) // code: two empty bodies
	return img
}

// TestImportCountsAreTakenOnceAtDecodeForEveryKind is ADR 0142's witness for the import counts: a
// decoded module carries them, every accessor answers from them, they agree with a walk of Imports,
// and DefinedFunc maps the function index space by them.
//
// NEUTER, run (2026-11-29, darwin/arm64, go1.26.11). Each was run and reverted:
//   - **`m.countImports()` dropped from DecodeModule:** this test fails at its counted check and
//     nowhere else, because every accessor falls back to the walk and answers correctly. That is the
//     fallback working, and it is why the check is here: without it, the cache could be removed with
//     nothing failing.
//   - **countImports counting one function import too few:** this test and the literal one below
//     fail, and so do validate's TestAcceptsValidModulesTheBoardCannotSee and
//     TestElemSegmentFunctionIndicesResolve. internal/interp panics in
//     TestBMM1AHostWriteIsVisibleAfterAHostCallReturn, `index out of range` in `Instance.link`, whose
//     import slots are sized by ImportedFuncs, and the board panics under InstantiateLinked too.
//   - **countImports counting one function import too many**, which links and so reaches the
//     interpreter's `resolveCall`: this test fails on ImportedFuncs and on DefinedFunc 4, 5 and 6,
//     validate's TestReturnCallReadsTheFunctionIndexSpace refuses its valid module, and interp's
//     TestImportSlotIndicesAreCountedPerKind reads size1 = 5, glob = 7 and callf = 13, each export
//     resolving to the defined function before it, with size0 reported as an import nothing
//     supplied. Fourteen interp tests fail before one hangs at the package timeout
//     (TestCloseTerminatesTheAgentInsideTheAdaptersRealloc, whose call resolves to an empty slot). The
//     board reads 61800 pass and 1969 fail, against 63769 and 0. Its largest buckets are
//     `"check_t0" takes 0 arguments, got 1` (1080) and `"check" takes 0 arguments, got 1` (450),
//     which are calls resolved to the wrong function.
func TestImportCountsAreTakenOnceAtDecodeForEveryKind(t *testing.T) {
	m, err := (&Decoder{Features: Features{ExceptionHandling: true}}).DecodeModule(importCountImage())
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !m.imports.counted {
		t.Fatal("DecodeModule returned a module whose import counts were never taken, so every " +
			"accessor walks Imports again: ADR 0142's cache is not there, and nothing else fails " +
			"when it is not")
	}
	if len(m.Imports) != 15 || len(m.Funcs) != 2 {
		t.Fatalf("the image decoded to %d imports and %d defined functions, want 15 and 2", len(m.Imports), len(m.Funcs))
	}

	for _, row := range []struct {
		kind ExternKind
		got  func() int
		want int
	}{
		{ExternFunc, m.ImportedFuncs, 4},
		{ExternTable, m.ImportedTables, 2},
		{ExternMemory, m.ImportedMems, 1},
		{ExternGlobal, m.ImportedGlobals, 3},
		{ExternTag, m.ImportedTags, 5},
	} {
		if got := row.got(); got != row.want {
			t.Errorf("%s imports: the accessor answers %d, want %d", row.kind, got, row.want)
		}
		if walked := m.scanImports(row.kind); walked != row.want {
			t.Errorf("%s imports: a walk of Imports counts %d, want %d, so the image is not the one "+
				"this test describes", row.kind, walked, row.want)
		}
	}

	// The function index space: four imports, then the two defined functions at 4 and 5.
	for idx := range uint32(4) {
		if _, ok := m.DefinedFunc(idx); ok {
			t.Errorf("DefinedFunc(%d) found a defined function; index %d is an import", idx, idx)
		}
	}
	for i, idx := range []uint32{4, 5} {
		fn, ok := m.DefinedFunc(idx)
		if !ok || fn != &m.Funcs[i] {
			t.Errorf("DefinedFunc(%d) = %p, %v, want &Funcs[%d] (%p)", idx, fn, ok, i, &m.Funcs[i])
		}
	}
	if _, ok := m.DefinedFunc(6); ok {
		t.Error("DefinedFunc(6) found a function past the end of the index space")
	}
}

// TestAModuleDecodeModuleDidNotFinishWalksItsImports is the fallback's witness: a struct literal
// carries no counts, and its accessors answer from Imports rather than from a zero array.
func TestAModuleDecodeModuleDidNotFinishWalksItsImports(t *testing.T) {
	decoded, err := (&Decoder{Features: Features{ExceptionHandling: true}}).DecodeModule(importCountImage())
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	literal := &Module{Imports: decoded.Imports, Funcs: decoded.Funcs}
	if literal.imports.counted {
		t.Fatal("a struct literal reads as counted")
	}
	for _, k := range []ExternKind{ExternFunc, ExternTable, ExternMemory, ExternGlobal, ExternTag} {
		if got, want := literal.importedCount(k), decoded.importedCount(k); got != want {
			t.Errorf("%s imports: a literal with the decoded module's Imports answers %d, the decoded "+
				"module %d", k, got, want)
		}
	}
	if _, ok := literal.DefinedFunc(3); ok {
		t.Error("the literal's DefinedFunc(3) found a defined function; index 3 is an import")
	}
	if fn, ok := literal.DefinedFunc(4); !ok || fn != &literal.Funcs[0] {
		t.Errorf("the literal's DefinedFunc(4) = %p, %v, want its Funcs[0]", fn, ok)
	}
}

// TestImportCountsCoverEveryExternKind holds externKinds to the kinds ExternKind names, so a kind
// added to the decoder is counted rather than indexing past the array.
func TestImportCountsCoverEveryExternKind(t *testing.T) {
	named := 0
	for b := range 256 {
		k := ExternKind(b)
		if k.String() == "unknown" {
			continue
		}
		named++
		if int(k) >= externKinds {
			t.Errorf("ExternKind %#02x (%s) is named and outside externKinds (%d): a module importing "+
				"one would have no count for it", b, k, externKinds)
		}
	}
	if named != externKinds {
		t.Errorf("ExternKind names %d kinds and externKinds is %d", named, externKinds)
	}
}
