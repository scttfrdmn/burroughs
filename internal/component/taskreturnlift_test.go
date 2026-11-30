// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// liftTaskReturnValue is `liftTaskReturnAs` with the declared result converted at the call, the form `task.return`
// used until ADR 0144 resolved its type at bind. It is the tests', which drive the lift from a declared `ValType`.
func liftTaskReturnValue(c *interp.CanonCaller, vt ValType, args []interp.Value, owns ownLift) (canon.Value, error) {
	ct, err := canonTypeOf(vt)
	return liftTaskReturnAs(c, ct, err, args, owns)
}

// TestTaskReturnLiftsItsStringResultBeforeTheGuestReusesTheBuffer is the witness for the eager lift
// (#903).
//
// # The claim, and why only a non-scalar can carry it
//
// The model lifts inside `canon_task_return` (definitions.py:canon_task_return:"result = lift_flat_values(cx, MAX_FLAT_PARAMS,") and hands `Task.return_` a value that
// is already lifted (def:Task.return_). Burroughs stored the flat words and lifted them after the callback
// loop exited. For a `u32` the two are the same thing — the value IS the word — so **every committed
// guest in this tree passed either way**, and that is precisely why the defect survived: the only result
// type any fixture used could not distinguish the orders.
//
// For a `string` the words are a `(ptr, len)` into guest memory, and between `task.return` and the
// loop's exit the guest **runs again**. `task-return-string-clobber-synth.wasm` uses that window: it
// resolves with the nine bytes at 1024, then overwrites them with 'X', then exits.
//
// Both readings are nine bytes of valid UTF-8, so a late lift fails with a **wrong value** rather than a
// decode error — the stronger shape, because an engine could pass every UTF-8 check and still be
// returning the guest's scratch.
func TestTaskReturnLiftsItsStringResultBeforeTheGuestReusesTheBuffer(t *testing.T) {
	const want = "burroughs"
	const clobbered = "XXXXXXXXX"

	t.Setenv("BURROUGHS_ASYNC", "1")
	b, err := os.ReadFile("testdata/task-return-string-clobber-synth.wasm")
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	in, err := InstantiateWithHost(b, NewHost(io.Discard, io.Discard, nil))
	if err != nil {
		t.Fatalf("instantiate: %v", err)
	}
	defer in.Close()

	res, err := in.CallValues("run")
	if err != nil {
		t.Fatalf("CallValues(run): %v", err)
	}
	if len(res) != 1 {
		t.Fatalf("run returned %d value(s), want 1", len(res))
	}
	got, ok := res[0].Str()
	if !ok {
		t.Fatalf("run returned a %s, want a string", res[0].Type.Kind)
	}
	if got == clobbered {
		t.Fatalf("run returned %q — the guest's scratch, not its result. This is the late lift: the "+
			"(ptr, len) was kept and read after the callback loop exited, by which time the guest had "+
			"reused the buffer. definitions.py:canon_task_return lifts inside canon_task_return for this reason.", got)
	}
	if got != want {
		t.Fatalf("run returned %q, want %q", got, want)
	}

	// **The anti-vacuity half, and it is not optional.** If the clobber loop never ran, `run` would
	// return "burroughs" for the trivial reason that nothing overwrote it, and everything above would be
	// green while exercising none of the window this fixture exists for. `peek` reports the byte now at
	// 1024, so "the result survived" and "the buffer was overwritten" become two independent facts —
	// and only their conjunction says the result was read *before* the overwrite.
	pk, err := in.CallValues("peek")
	if err != nil {
		t.Fatalf("CallValues(peek): %v", err)
	}
	if len(pk) != 1 {
		t.Fatalf("peek returned %d value(s), want 1", len(pk))
	}
	b0, ok := pk[0].U32()
	if !ok {
		t.Fatalf("peek returned a %s, want a u32", pk[0].Type.Kind)
	}
	if b0 != 'X' {
		t.Fatalf("peek says the byte at 1024 is %#x, want %#x ('X'). The guest did NOT reuse its result "+
			"buffer, so this fixture did not exercise the eager-lift window at all and the assertion "+
			"above passed vacuously.", b0, byte('X'))
	}
}

// TestTwoExportedLiftsResolveToTheirOwnFunctions is a separate defect's witness that happens to share
// this fixture.
//
// `exportRef` returned the **last** component func of the matching sort for every export name, because
// `parseExports` discarded the sortidx's index. Its comment said that was *"sufficient for the single
// func/instance export shapes this slice reaches"* — accurate about every fixture in the tree, which is
// why nothing caught it. This fixture is the first to export two lifts, and under the old resolution
// both names got `peek`: a `string`-returning export reported a `u32` result and lifted accordingly.
//
// It lives here, beside the eager-lift tests, because the two-export fixture is what exposed it; it is
// its own test because it fails for an unrelated reason and a reader should not have to infer it from a
// string assertion.
func TestTwoExportedLiftsResolveToTheirOwnFunctions(t *testing.T) {
	t.Setenv("BURROUGHS_ASYNC", "1")
	b, err := os.ReadFile("testdata/task-return-string-clobber-synth.wasm")
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	in, err := InstantiateWithHost(b, NewHost(io.Discard, io.Discard, nil))
	if err != nil {
		t.Fatalf("instantiate: %v", err)
	}
	defer in.Close()

	runFn := in.export.exports["run"]
	peekFn := in.export.exports["peek"]
	if runFn.fn == nil || peekFn.fn == nil {
		t.Fatal("the fixture exports two functions; one did not resolve")
	}
	// Distinct functions. Identity first, because two names sharing one function is the defect's
	// signature and every other assertion below is downstream of it.
	if runFn.fn == peekFn.fn {
		t.Fatal("both exports resolved to the same compFunc — every export name is being answered by " +
			"one function, which is what discarding the sortidx's index did")
	}
	if runFn.fn.core.name != "callee" {
		t.Errorf("run resolved to core func %q, want callee", runFn.fn.core.name)
	}
	if peekFn.fn.core.name != "peek" {
		t.Errorf("peek resolved to core func %q, want peek", peekFn.fn.core.name)
	}
	// And each carries its OWN signature. A resolution that got the function right and the signature
	// from elsewhere would still mis-lift.
	if runFn.fn.sig == nil || runFn.fn.sig.Result == nil || runFn.fn.sig.Result.Kind != VString {
		t.Errorf("run's signature does not declare a string result: %+v", runFn.fn.sig)
	}
	if peekFn.fn.sig == nil || peekFn.fn.sig.Result == nil || peekFn.fn.sig.Result.Kind != VU32 {
		t.Errorf("peek's signature does not declare a u32 result: %+v", peekFn.fn.sig)
	}
}

// storedBytes lowers v through the codec and returns the first eight bytes it wrote.
//
// It exists because `canon.Value` has readers for `u32` and `string` only, so a test cannot read a `s8`
// or a `bool` back out to compare it. Two values of the same kind are equal exactly when their lowered
// bytes are equal, and the lowering is the differential-verified `StoreVia` — so this compares through
// machinery that is already an oracle rather than through an accessor written for the test.
//
// Eight bytes covers every scalar (the widest is `u64`/`f64`); the heap is zeroed, so a narrower kind's
// unwritten tail compares equal on both sides.
func storedBytes(t *testing.T, v canon.Value) [8]byte {
	t.Helper()
	h := &bridgeHeap{mem: make([]byte, 1<<12), next: 64}
	if err := canon.StoreVia(h, v, 0); err != nil {
		t.Fatalf("storing a %s: %v", v.Type.Kind, err)
	}
	var out [8]byte
	copy(out[:], h.mem[:8])
	return out
}

// TestTaskReturnLiftsEveryScalarKind is the regression's witness.
//
// `liftTaskReturnValue` handled `u32` alone when the eager lift landed. That was a regression on arrival:
// a non-`u32` scalar from an async cross-component child previously resolved through
// `crossComponentValue`, which has arms for `bool` and all eight integers — and an eagerly lifted value
// takes precedence over the flat words, so those arms became unreachable for the async path. A conforming
// child returning `bool` would have trapped where it used to work. No committed fixture returns one, so
// nothing caught it.
//
// The conversions themselves are **not** asserted here against a table: they are `canon.LiftFlatScalar`,
// which `liftFlat` reaches for every scalar, so `TestCodecMatchesReferenceModel` verifies them against
// `definitions.py` over `gen/cases.json`. What this test owns is the part the differential cannot see —
// that `task.return` **reaches** that function, for every kind, with the word unnarrowed.
func TestTaskReturnLiftsEveryScalarKind(t *testing.T) {
	cases := []struct {
		name string
		vt   ValType
		word uint64
		kind canon.Kind
		want canon.Value // the same value built directly, for a lowered-bytes comparison
	}{
		{"bool-false", ValType{Kind: VBool}, 0, canon.KindBool, canon.Bool(false)},
		{"bool-true-is-nonzero", ValType{Kind: VBool}, 2, canon.KindBool, canon.Bool(true)},
		{"u8-truncates", ValType{Kind: VU8}, 0x1ff, canon.KindU8, canon.U8(0xff)},
		{"u16", ValType{Kind: VU16}, 0xbeef, canon.KindU16, canon.U16(0xbeef)},
		{"u32", ValType{Kind: VU32}, 0xdeadbeef, canon.KindU32, canon.U32(0xdeadbeef)},
		{"u64-keeps-all-64-bits", ValType{Kind: VU64}, 0xdeadbeefcafef00d, canon.KindU64, canon.U64(0xdeadbeefcafef00d)},
		{"s8-sign-extends", ValType{Kind: VS8}, 0xff, canon.KindS8, canon.S8(-1)},
		{"s16-sign-extends", ValType{Kind: VS16}, 0xffff, canon.KindS16, canon.S16(-1)},
		{"s32-sign-extends", ValType{Kind: VS32}, 0xffffffff, canon.KindS32, canon.S32(-1)},
		{"s64-sign-extends", ValType{Kind: VS64}, 0xffffffffffffffff, canon.KindS64, canon.S64(-1)},
		{"char-ascii", ValType{Kind: VChar}, 'A', canon.KindChar, mustChar(t, 'A')},
		{"char-astral", ValType{Kind: VChar}, 0x10FFFF, canon.KindChar, mustChar(t, 0x10FFFF)},
		// ADR 0116: flags is one word too, and only as many bits as there are labels are read
		// (definitions.py:unpack_flags_from_int), so a guest's stray high bits are dropped.
		{"flags-masks-to-its-labels", ValType{Kind: VFlags, Labels: []string{"a", "b", "c"}}, 0xff, canon.KindFlags, mustFlagsABC(t, "a", "b", "c")},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := liftTaskReturnValue(nil, c.vt, []interp.Value{{Bits: c.word}}, nil)
			if err != nil {
				t.Fatalf("lifting a %s from word %#x: %v", c.name, c.word, err)
			}
			if got.Type.Kind != c.kind {
				t.Fatalf("lifted kind %s, want %s", got.Type.Kind, c.kind)
			}
			if g, w := storedBytes(t, got), storedBytes(t, c.want); g != w {
				t.Fatalf("lifted value lowers to % x, want % x — the word was mis-converted on the way "+
					"through, or narrowed before it reached the codec", g, w)
			}
		})
	}

	// The two floats are carried too. Their `want` cannot be built with a constructor — `canon` has no
	// `F32`/`F64` — which is itself why they are checked by kind alone here and by the differential for
	// their value.
	for _, c := range []struct {
		name string
		vt   ValType
		kind canon.Kind
	}{
		{"f32", ValType{Kind: VF32}, canon.KindF32},
		{"f64", ValType{Kind: VF64}, canon.KindF64},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := liftTaskReturnValue(nil, c.vt, []interp.Value{{Bits: 0x3ff0000000000000}}, nil)
			if err != nil {
				t.Fatalf("lifting a %s: %v", c.name, err)
			}
			if got.Type.Kind != c.kind {
				t.Fatalf("lifted kind %s, want %s", got.Type.Kind, c.kind)
			}
		})
	}

	// A floor, because the point of this test is coverage of a closed set: thirteen one-word kinds plus the
	// two floats handled above. (Twelve until ADR 0116 made flags one of them.)
	if len(cases) != 13 {
		t.Fatalf("the table covers %d kind(s); the one-word set this test is about has 13 besides the "+
			"two floats, so a kind has been added or dropped without a decision", len(cases))
	}
}

func mustFlagsABC(t *testing.T, set ...string) canon.Value {
	t.Helper()
	ft, err := canon.FlagsType("a", "b", "c")
	if err != nil {
		t.Fatal(err)
	}
	v, err := canon.Flags(ft, set...)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func mustChar(t *testing.T, r rune) canon.Value {
	t.Helper()
	v, err := canon.Char(r)
	if err != nil {
		t.Fatalf("canon.Char(%#x): %v", r, err)
	}
	return v
}

// TestTaskReturnTrapsOnACharOutsideTheUnicodeScalarRange is the one scalar arm with a model TRAP rather
// than a conversion, so it gets its own test: `convert_i32_to_char` traps past the last code point and
// inside the surrogate range (definitions.py:convert_i32_to_char).
//
// A guest can produce either from one word, so both are guest faults rather than engine errors.
func TestTaskReturnTrapsOnACharOutsideTheUnicodeScalarRange(t *testing.T) {
	for _, c := range []struct {
		name string
		word uint64
	}{
		{"past-the-last-code-point", 0x110000},
		{"far-past-it", 0xFFFFFFFF},
		{"low-surrogate-start", 0xD800},
		{"high-surrogate-end", 0xDFFF},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := liftTaskReturnValue(nil, ValType{Kind: VChar}, []interp.Value{{Bits: c.word}}, nil); err == nil {
				t.Fatalf("a char of %#x lifted successfully; the model traps there", c.word)
			}
		})
	}
	// And the values either side of the surrogate block are fine, so the refusal is a range and not a
	// blanket.
	for _, ok := range []uint64{0xD7FF, 0xE000, 0x10FFFF} {
		if _, err := liftTaskReturnValue(nil, ValType{Kind: VChar}, []interp.Value{{Bits: ok}}, nil); err != nil {
			t.Fatalf("a char of %#x was refused: %v", ok, err)
		}
	}
}

// TestTaskReturnCoversEveryKindCrossComponentValueDoes pins the regression's **shape** rather than its
// instances: the eager lift must carry at least what the path it displaced carried.
//
// `crossComponentValue`'s scalar arms are now reached only by a sync cross-component call. For an async
// one, `task.return`'s lifted value wins — so any kind that switch handles and `liftTaskReturnValue` does
// not is a kind that silently stopped working.
//
// # The domain is derived, and the first draft only said so
//
// This test's comment claimed the domain was *"derived from the two implementations rather than listed,
// so a future arm added to one and not the other fails here"* while the code held a **hand-written list
// of nine kinds**. A tenth arm added to `crossComponentValue` would have passed unnoticed — exactly the
// drift the test advertised catching. *A comment names one constraint, the code embodies another*, and
// the comment is the one a reader trusts.
//
// So the domain now comes from the `ValKind` enum's own extent, read off `valKindName` the way
// `TestBridgeClassifiesEveryValKind` reads it, and membership is **asked of `crossComponentValue`
// itself** rather than asserted: every kind it accepts is a kind the eager lift owes.
func TestTaskReturnCoversEveryKindCrossComponentValueDoes(t *testing.T) {
	// The enum's extent: every kind `valKindName` names is declared, and the first number it renders as
	// `valkind(N)` is one past the end.
	var n int
	for k := range 256 {
		if strings.HasPrefix(valKindName(ValKind(k)), "valkind(") {
			n = k
			break
		}
	}
	// A floor on the derivation, not on the result: a domain of two or three means the extent walk
	// stopped early rather than that the enum shrank.
	if n < 20 {
		t.Fatalf("derived a ValKind extent of %d, below the floor; the enum has more kinds than that, so "+
			"the derivation is wrong rather than the enum small", n)
	}

	var carried, missing []string
	for k := range n {
		vt := ValType{Kind: ValKind(k)}
		// **Membership is asked, not listed.** A compound kind reaches this with its element/field slices
		// empty, which `crossComponentValue` refuses through its default arm along with every other
		// non-scalar — so a degenerate compound cannot smuggle itself into the domain.
		if _, err := crossComponentValue(&FuncType{Result: &vt}, liftResult{flat: []interp.Value{{Bits: 1}}}); err != nil {
			continue // not carried by the sync path, so the eager lift owes nothing for it
		}
		carried = append(carried, valKindName(vt.Kind))
		if _, err := liftTaskReturnValue(nil, vt, []interp.Value{{Bits: 1}}, nil); err != nil {
			missing = append(missing, valKindName(vt.Kind))
		}
	}

	if len(missing) > 0 {
		t.Fatalf("task.return cannot lift %v, which crossComponentValue carries. An async child returning "+
			"one of those used to resolve through that switch and now resolves through the eager lift, so "+
			"each is a kind that silently stopped working.", missing)
	}
	// The floor the chair set: nine kinds are carried today (bool and the eight integers). Fewer means the
	// sync path's switch shrank, which makes this test's domain shrink with it — a green over a domain
	// that quietly emptied is the failure mode a derived domain is otherwise prone to.
	if len(carried) < 9 {
		t.Fatalf("crossComponentValue carries only %d kind(s) (%v); nine are expected, so either an arm "+
			"was removed or the probe stopped reaching them, and this control's domain has silently shrunk",
			len(carried), carried)
	}
	t.Logf("EAGER-LIFT-COVERS %d of %d ValKind(s): %v", len(carried), n, carried)
}

// TestTaskReturnRefusesAResultKindItCannotLift pins the refusal side: a kind the bridge carries and
// `liftFlatValue` has no arm for is refused by name rather than approximated. Its first sentence said the flat
// lift carried "the scalars, `string` and `list`", which the record and then the variant family (#1320)
// falsified, so it names no list.
//
// Asserted on the lift helper directly rather than through a guest, for the reason
// `TestACrossComponentResultShapeRefusesByName` gives one level over: *a negative claim buys a branch an
// exemption only if something checks the exemption*.
//
// # `list` was in this table and had to come out, and the way it would have stayed green is the lesson
//
// It was here as "carryable by the bridge, not by a flat lift". The list arm now lifts, so the case is
// false — and it would have **passed anyway**. The table calls `liftTaskReturnValue(nil, vt, nil)` with
// no flat values, so the list arm reaches its arity guard first and refuses with *"task.return for a
// list result got 0 flat value(s), want 2"*, which contains "list" and satisfies the assertion. A test
// asserting a refusal by substring cannot tell *which* refusal it got, so this one would have gone on
// reporting that lists are unliftable while the engine lifted them. **Protection by coincidence**: the
// arity guard stood in for the verdict the test was named after.
//
// Two repairs, because the near-miss is about the method and not only about `list`:
//
//   - Each case supplies **well-formed flat values for its own shape**, so the arity guard is satisfied
//     and the refusal under test is the one that fires.
//   - The refusal is matched on its own wording ("no arm for kind"), not just on the kind's name, which
//     an arity message also carries. (It read `LoadVia`, the mechanism an earlier message named, until that
//     message stopped naming one.)
func TestTaskReturnRefusesAResultKindItCannotLift(t *testing.T) {
	for _, c := range []struct {
		name string
		vt   ValType
		flat []interp.Value
		want string
	}{
		// Carryable by the bridge, and lifted only with a table to move it into — the distinction this
		// refusal draws. An `own` is one i32, the handle's index, so one word is its arity and the refusal
		// must be about the KIND. Its lift moves the handle out of the guest's table (def:lift_own), and ADR
		// 0136 gave it an arm that does, for a host caller with a table; `liftTaskReturnValue` passes none.
		// This row named "no arm for kind own" until that arm landed, as its own comment below predicted.
		{
			"own",
			ValType{Kind: VOwn},
			[]interp.Value{interp.I32(1)},
			"its caller has no table to move it into",
		},
		// **`record` was here and has gone, which is the FOURTH time this campaign a specimen chosen
		// because it happened to be unimplemented has expired** — and this table's own repair predicted
		// it in those words one slice ago, when `list` left for the same reason. It now lifts
		// (`TestTaskReturnLiftsARecordFromItsFieldsWords`), so asserting it is refused would assert the
		// opposite of the engine.
		//
		// **The variant family went the same way with #1320**: `variant`, `enum` and `option` were the
		// three rows here, and they now lift (TestTaskReturnLiftsAVariantAsWasmtimeDoes). This comment said
		// the table would then be empty and should be deleted. It was not empty: `own` is carried by the
		// bridge and has no arm here, and the table had never listed it, so the prediction counted only the
		// rows already written. `own` is the row now, until a handle-moving lift gives it an arm. **ADR 0136
		// gave it one**, and the row stayed, because the arm refuses when its caller has no table: the
		// refusal moved from "no arm" to "no table", which is the row's wording now.
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := liftTaskReturnValue(nil, c.vt, c.flat, nil)
			if err == nil {
				t.Fatalf("a %s result lifted successfully from flat values", c.name)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("the refusal %q does not name %q, so this may be a different refusal than the "+
					"one under test — an arity guard also names the kind", err, c.want)
			}
			// And it must NOT be the arity guard, which is the specific way this table went stale: that
			// message is the one that let `list` sit here after the list arm started lifting.
			if strings.Contains(err.Error(), "flat value(s), want") {
				t.Fatalf("the refusal %q is the arity guard, not the kind refusal. The case supplied the "+
					"wrong number of flat values, so this subtest is passing for a reason unrelated to "+
					"its name", err)
			}
		})
	}
}

// TestTaskReturnLiftsARecordFromItsFieldsWords is where `record` moved when its arm landed, for the
// reason `list` moved before it: a kind is asserted in exactly one place and that place says what is
// true.
//
// # What a record adds over the kinds before it
//
// Its flat form is the **concatenation of its fields'**, so the word count is a property of the whole
// tree rather than of the top-level kind. That is why the arity check moved from per-arm (`len(args) ==
// n`) to "the walk consumed exactly what arrived" — and the second form is stronger: it catches a record
// whose fields together consumed too few words, which no per-kind count could see.
//
// The end-to-end witness is `TestAnEmbedderReadsARecordResult` in the root package, driving a guest that
// clobbers its own string field after resolving. This is the unit half: the word accounting, which needs
// no guest.
func TestTaskReturnLiftsARecordFromItsFieldsWords(t *testing.T) {
	pair := ValType{Kind: VRecord, Fields: []NamedVal{
		{Name: "a", Type: ValType{Kind: VU32}},
		{Name: "b", Type: ValType{Kind: VU32}},
	}}

	// Two u32 fields are two words, and a record of scalars needs no memory — so this lifts with a nil
	// caller, which is itself the assertion that nothing here reaches guest memory.
	v, err := liftTaskReturnValue(nil, pair, []interp.Value{interp.I32(7), interp.I32(9)}, nil)
	if err != nil {
		t.Fatalf("a record{a: u32, b: u32} did not lift from two words: %v", err)
	}
	a, ok := v.Field("a")
	if !ok {
		t.Fatalf("the lifted record has no field \"a\": %v", v)
	}
	if u, uok := a.U32(); !uok || u != 7 {
		t.Errorf("field \"a\" = %v, want u32(7) — the fields must come off the words in DECLARED order", a)
	}
	b, _ := v.Field("b")
	if u, uok := b.U32(); !uok || u != 9 {
		t.Errorf("field \"b\" = %v, want u32(9)", b)
	}

	// **Too few words**, which is the case the old per-kind arity check could not express: a record's
	// expected count comes from its fields, so one word for a two-u32 record must be refused.
	if _, err := liftTaskReturnValue(nil, pair, []interp.Value{interp.I32(7)}, nil); err == nil {
		t.Error("a two-field record lifted from one word")
	}
	// **Too many**, which the walk catches by consuming less than arrived rather than by counting up
	// front. Without the caller's `used != len(args)` comparison this would pass, having lifted a
	// correct record and ignored a word the guest meant as part of the result.
	if _, err := liftTaskReturnValue(nil, pair,
		[]interp.Value{interp.I32(7), interp.I32(9), interp.I32(11)}, nil); err == nil {
		t.Error("a two-field record lifted from three words; the extra word was silently dropped")
	}

	// An empty record is refused before `canon.Record` is reached, so the trap names the record rather
	// than a layout rule three frames down. Unreachable through the decoder, which refuses the type.
	if _, err := liftTaskReturnValue(nil, ValType{Kind: VRecord}, nil, nil); err == nil {
		t.Error("a record with no fields lifted")
	}
}

// TestTaskReturnLiftsAListFromItsFlatPair is the positive case `list` moved into when the arm landed, so
// the kind is asserted in exactly one place and that place says what is true.
//
// The end-to-end witness is `TestAnEmbedderReadsAListResult` in the root package, which drives a guest
// that clobbers its own backing after resolving. This one is the unit half: it pins the **arity** (two
// words, `(ptr, count)`) and the refusal of a nil element type, neither of which needs a guest.
func TestTaskReturnLiftsAListFromItsFlatPair(t *testing.T) {
	lu32 := ValType{Kind: VList, Elem: &ValType{Kind: VU32}}

	// A list is two flat words. One is a wrong arity and must be refused as one — the guard the table
	// above now asserts it is NOT getting.
	_, err := liftTaskReturnValue(nil, lu32, []interp.Value{interp.I32(0)}, nil)
	if err == nil {
		t.Fatal("a list result lifted from one flat value; a list is (ptr, count)")
	}
	// **"left, want 2", not "got 1, want 2"** — the arity check moved when the record arm landed. It
	// was per-kind (`len(args) != n` for this arm's own `n`); a record's flat form is its fields'
	// concatenated, so the expected count stopped being a property of the top-level kind and the walk
	// now reports what it consumed, with the caller comparing that to what arrived. The wording follows
	// the mechanism: a field sees the words *left*, not the whole frame.
	if !strings.Contains(err.Error(), "flat value(s) left, want 2") {
		t.Errorf("the one-word refusal %q does not name the arity it wanted", err)
	}

	// A list type with no element type is refused, and **the layer that refuses it is the bridge, not
	// the lift arm**. Worth asserting as such rather than as "it fails somehow": `canonTypeOf` walks the
	// result type before the arm is reached and declines a `list` with a nil `Elem` as unmodeled, so the
	// arm's own nil check never fires.
	//
	// The arm keeps that check anyway and its comment says it is unreachable — a nil there would be a
	// dereference inside a guest-driven load, which is the one failure mode worth a redundant guard. The
	// first draft of this test asserted the arm's wording and failed, which is how the layering got
	// established rather than assumed.
	_, err = liftTaskReturnValue(nil, ValType{Kind: VList}, []interp.Value{interp.I32(0), interp.I32(0)}, nil)
	if err == nil {
		t.Fatal("a list with no element type lifted successfully")
	}
	if !strings.Contains(err.Error(), "not modeled") {
		t.Errorf("the refusal %q is not the bridge's unmodeled-type refusal; if the arm's own guard now "+
			"fires first, the two layers have swapped and the arm's 'unreachable' comment is wrong", err)
	}
}

// TestTaskReturnChecksItsFlatArity covers the arity guard, which is the arm that would otherwise index
// past the end of a short argument slice.
//
// `nil` is a legitimate `*interp.CanonCaller` here: the arity check runs before anything reads memory,
// which is itself the property being relied on — a guard that dereferenced the caller first would turn a
// wrong arity into a nil dereference.
func TestTaskReturnChecksItsFlatArity(t *testing.T) {
	if _, err := liftTaskReturnValue(nil, ValType{Kind: VU32}, nil, nil); err == nil {
		t.Fatal("a u32 result with zero flat values lifted successfully")
	}
	if _, err := liftTaskReturnValue(nil, ValType{Kind: VString}, nil, nil); err == nil {
		t.Fatal("a string result with zero flat values lifted successfully")
	}
	// One word is right for a u32 and wrong for a string: the two must not share a check.
	if _, err := liftTaskReturnValue(nil, ValType{Kind: VString}, []interp.Value{interp.I32(0)}, nil); err == nil {
		t.Fatal("a string result with one flat value lifted successfully; a string is two words")
	}
}

// TestASyncLiftRefusesANonScalarResultRatherThanReadingItsReturnPointer answers the chair's question on
// the #913 review: what does a **sync** lift declaring a `string` result do today?
//
// It refuses by name, and this pins that — because the alternative is not a wrong error but a **plausible
// wrong value**. A sync result flattening wider than one word returns through a return **pointer**
// (`MAX_FLAT_RESULTS` is 1, definitions.py:canon_lift.thread_func:"assert(types_match_values(flat_ft.results, flat_results))"), so the single flat word is an address. The `u32` path
// would read that address as the number and hand it back as data.
//
// Asserted on the lift helper directly: no committed guest is a sync lift declaring a string result, and
// *a negative claim buys a branch an exemption only if something checks the exemption.*
//
// **Since ADR 0103 the answer to the chair's question changed, and this test's subject narrowed with it.** A
// sync lift returning a `string` now returns it: `invokeSync` lifts a spilled result from the lift's memory
// before `post-return` and hands it back lifted (`TestASyncCrossComponentCallCrossesAsValues`). What this
// still pins is the flat-word helper: handed a spilled kind with only its flat word, the return pointer, it
// must refuse rather than read the pointer as data. It no longer requires the old message's hint that a
// string crosses through `task.return`, because that hint pointed away from a sync path that now carries it.
func TestASyncLiftRefusesANonScalarResultRatherThanReadingItsReturnPointer(t *testing.T) {
	// One flat word, as a sync lift with a spilled result really does return — an address, here a
	// plausible-looking one.
	retPtr := []interp.Value{interp.I32(1024)}

	for _, kind := range []ValKind{VString, VList, VRecord} {
		vt := kind
		sig := &FuncType{Result: &ValType{Kind: vt}}
		_, err := liftFlatResult("echo", sig, liftResult{flat: retPtr})
		if err == nil {
			t.Fatalf("a sync lift returning %s was accepted; its flat word is a return pointer, so the "+
				"value handed back would be the address read as data", valKindName(vt))
		}
		if !errors.Is(err, ErrUnsupportedForm) {
			t.Errorf("%s: refusal is not ErrUnsupportedForm: %v", valKindName(vt), err)
		}
		// The message must name the kind and both obstacles, because "u32 only" alone was the stale
		// sentence this replaced — it described the engine as narrower than it is now that the async path
		// carries a string.
		msg := strings.ToLower(err.Error())
		for _, want := range []string{valKindName(vt), "pointer", "post-return"} {
			if !strings.Contains(msg, strings.ToLower(want)) {
				t.Errorf("%s: the refusal %q does not mention %q", valKindName(vt), err, want)
			}
		}
		// And it must NOT claim this kind crosses from an async export — true of `string`, false of
		// `list` and `record`, which the eager lift refuses too. A refusal that misdirects is worse than
		// one that only declines.
		if vt != VString && strings.Contains(msg, "returning "+strings.ToLower(valKindName(vt))+" works") {
			t.Errorf("%s: the refusal claims an async export returning it works, which is false — the "+
				"eager lift refuses compound kinds as well", valKindName(vt))
		}
	}

	// And a sync u32 result still works, so the refusal is about width and not about sync lifts.
	out, err := liftFlatResult("compute", &FuncType{Result: &ValType{Kind: VU32}},
		liftResult{flat: []interp.Value{interp.I32(7)}})
	if err != nil {
		t.Fatalf("a sync u32 result was refused: %v", err)
	}
	if got, ok := out[0].U32(); !ok || got != 7 {
		t.Fatalf("a sync u32 result lifted to %v (ok=%v), want 7", got, ok)
	}
}

// TestLiftedResultWinsOverTheFlatWords pins the precedence rule, which is the half of the repair that
// lives outside `task.return`. An eager lift that nothing preferred would be dead work.
func TestLiftedResultWinsOverTheFlatWords(t *testing.T) {
	sig := &FuncType{Result: &ValType{Kind: VString}}
	lifted := canon.Str("burroughs")

	// The flat words are deliberately nonsense: if they were consulted, the result would not be the
	// string, and on this path they cannot even be lifted (no memory, no caller).
	out, err := liftFlatResult("run", sig, liftResult{
		flat:   []interp.Value{interp.I32(9999), interp.I32(9999)},
		lifted: &lifted,
	})
	if err != nil {
		t.Fatalf("a resolution carrying an eagerly-lifted string: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("got %d value(s), want 1", len(out))
	}
	if got, ok := out[0].Str(); !ok || got != "burroughs" {
		t.Fatalf("got %q (ok=%v), want burroughs — the flat words were preferred over the lifted value",
			got, ok)
	}

	// And a lifted value whose kind disagrees with the declaration is refused rather than passed on: a
	// mis-typing is a mis-typing whichever side produced it.
	u := canon.U32(7)
	if _, err := liftFlatResult("run", sig, liftResult{lifted: &u}); err == nil {
		t.Fatal("a u32 lifted value satisfied a string-declaring export")
	}
	if _, err := liftFlatResult("run", &FuncType{}, liftResult{lifted: &lifted}); err == nil {
		t.Fatal("an export declaring no result accepted a lifted string")
	}
}
