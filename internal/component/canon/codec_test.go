// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package canon

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
)

// The differential fixtures are the reference model's own reading. `gen/gen.py` drives the pinned
// `definitions.py` (component-model @ 2e7895c) over `gen/cases.json` and emits `testdata/fixtures.json`;
// this test compares Burroughs' codec to it with no Python in the loop — the wabt precedent, so
// BURROUGHS_NO_SKIP=1 passes with no interpreter present. Regenerate with `make canon-fixtures`.
const fixturesPath = "testdata/fixtures.json"

type fixtureFile struct {
	Pin         string        `json:"pin"`
	Cases       []fixtureCase `json:"cases"`
	Handles     []handleFix   `json:"handles"`
	Shapes      []shapeFix    `json:"shapes"`
	FlagsBounds []flagsBound  `json:"flags_bounds"`
}

// flagsBound is the model's answer for a flags type of `Labels` labels: its size and alignment, or that
// the model refused to lay it out (its `assert(0 < n <= 32)` fired). ADR 0116.
type flagsBound struct {
	Labels  int  `json:"labels"`
	Refused bool `json:"refused"`
	Size    int  `json:"size"`
	Align   int  `json:"align"`
}

type fixtureCase struct {
	Name     string   `json:"name"`
	Type     typeSpec `json:"type"`
	Value    any      `json:"value"`
	HeapSize int      `json:"heap_size"`
	Store    memFix   `json:"store"`
	Flat     flatFix  `json:"flat"`
}

type typeSpec struct {
	Kind  string     `json:"kind"`
	Elem  *typeSpec  `json:"elem"`
	Cases []caseSpec `json:"cases"`
	// Fields is raw because the two field-carrying kinds spell it differently, as WIT does: a `tuple`'s
	// entries are bare types and a `record`'s are `{name, type}`. Decoding it per kind is the honest
	// mirror of `gen.py`, which reads the same key the same two ways. The alternative — one shape for
	// both — would mean renaming a key in a committed case for a cosmetic reason.
	Fields []json.RawMessage `json:"fields"`
	Ok     *typeSpec         `json:"ok"`
	Err    *typeSpec         `json:"err"`
	Rt     int               `json:"rt"`
	Labels []string          `json:"labels"` // flags and enum (ADR 0116); an option's inner type is Elem
}

type fieldSpec struct {
	Name string   `json:"name"`
	Type typeSpec `json:"type"`
}

type caseSpec struct {
	Name string    `json:"name"`
	Type *typeSpec `json:"type"`
}

type memFix struct {
	Ptr       int           `json:"ptr"`
	MemoryHex string        `json:"memory_hex"`
	Realloc   []reallocCall `json:"realloc"`
	Table     []tableEntry  `json:"table"` // the post-store handle table (empty for non-own types); seeds the lift (#728)
}

type flatFix struct {
	Types     []string      `json:"types"`
	Values    []json.Number `json:"values"`
	MemoryHex string        `json:"memory_hex"`
	Realloc   []reallocCall `json:"realloc"`
	Table     []tableEntry  `json:"table"` // the flat lowering's handle table; seeds lift-flat (#728)
}

func loadFixtures(t *testing.T) fixtureFile {
	t.Helper()
	data, err := os.ReadFile(fixturesPath)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var f fixtureFile
	if err := dec.Decode(&f); err != nil {
		t.Fatalf("decode %s: %v", fixturesPath, err)
	}
	return f
}

func typeFromSpec(t *testing.T, s typeSpec) Type {
	t.Helper()
	optType := func(ts *typeSpec) *Type {
		if ts == nil {
			return nil
		}
		x := typeFromSpec(t, *ts)
		return &x
	}
	switch s.Kind {
	case "list":
		return Type{Kind: KindList, Elem: optType(s.Elem)}
	case "variant":
		cases := make([]Case, len(s.Cases))
		for i, cs := range s.Cases {
			cases[i] = Case{Name: cs.Name, Type: optType(cs.Type)}
		}
		return VariantType(cases...)
	case "result":
		return ResultType(optType(s.Ok), optType(s.Err))
	case "own":
		return OwnType(s.Rt)
	case "borrow":
		return BorrowType(s.Rt)
	case "tuple":
		// A tuple's entries are bare types; `TupleType` despecializes them into a record with fields
		// labelled "0", "1", … exactly as definitions.py:despecialize:"case TupleType(ts) : return RecordType([ FieldType(str(i)," does. The `tuple-u8-u32` and
		// `record-as-tuple-u8-u32` cases assert the two readings are byte-identical, which is what
		// licenses the codec having one field-carrying arm.
		types := make([]Type, len(s.Fields))
		for i := range s.Fields {
			var ts typeSpec
			if err := json.Unmarshal(s.Fields[i], &ts); err != nil {
				t.Fatalf("tuple field %d: %v", i, err)
			}
			types[i] = typeFromSpec(t, ts)
		}
		return TupleType(types...)
	case "record":
		fields := make([]Field, len(s.Fields))
		for i := range s.Fields {
			var fs fieldSpec
			if err := json.Unmarshal(s.Fields[i], &fs); err != nil {
				t.Fatalf("record field %d: %v", i, err)
			}
			if fs.Name == "" {
				// A field with no label would compare equal to another unlabelled one and lose the
				// property `typeEqual` relies on. The generator cannot produce this, so it is a guard
				// against a hand-edited case rather than a reachable path.
				t.Fatalf("record field %d has no name", i)
			}
			fields[i] = Field{Name: fs.Name, Type: typeFromSpec(t, fs.Type)}
		}
		return RecordType(fields...)
	case "flags":
		ft, err := FlagsType(s.Labels...)
		if err != nil {
			t.Fatalf("flags type: %v", err)
		}
		return ft
	case "enum":
		et, err := EnumType(s.Labels...)
		if err != nil {
			t.Fatalf("enum type: %v", err)
		}
		return et
	case "option":
		if s.Elem == nil {
			t.Fatal("option fixture type has no elem")
		}
		return OptionType(typeFromSpec(t, *s.Elem))
	}
	k, ok := map[string]Kind{
		"bool": KindBool, "u8": KindU8, "u16": KindU16, "u32": KindU32, "u64": KindU64,
		"s8": KindS8, "s16": KindS16, "s32": KindS32, "s64": KindS64,
		"f32": KindF32, "f64": KindF64,
		"char": KindChar, "string": KindString,
	}[s.Kind]
	if !ok {
		t.Fatalf("fixture type kind %q is outside the modeled scope", s.Kind)
	}
	return Type{Kind: k}
}

// valueFromJSON builds a value through the public constructors — so the differential exercises the
// constructor surface (ADR 0085), including Char's surrogate refusal and List's element-type check, not
// just the codec.
func valueFromJSON(t *testing.T, typ Type, raw any) Value {
	t.Helper()
	switch typ.Kind {
	case KindBool:
		return Bool(raw.(bool))
	case KindU8:
		return U8(uint8(mustParseUint(t, raw.(json.Number))))
	case KindU16:
		return U16(uint16(mustParseUint(t, raw.(json.Number))))
	case KindU32:
		return U32(uint32(mustParseUint(t, raw.(json.Number))))
	case KindU64:
		return U64(mustParseUint(t, raw.(json.Number)))
	case KindS8:
		return S8(int8(mustParseInt(t, raw.(json.Number))))
	case KindS16:
		return S16(int16(mustParseInt(t, raw.(json.Number))))
	case KindS32:
		return S32(int32(mustParseInt(t, raw.(json.Number))))
	case KindS64:
		return S64(mustParseInt(t, raw.(json.Number)))
	case KindF32, KindF64:
		// A float case gives its IEEE bits as a hex string, so a non-canonical NaN payload survives to
		// the codec (Go's float32() would not preserve it). The codec canonicalizes NaN on lower.
		bits, err := strconv.ParseUint(raw.(string)[2:], 16, 64)
		if err != nil {
			t.Fatalf("float bits %v: %v", raw, err)
		}
		return Value{Type: typ, u: bits}
	case KindChar:
		v, err := Char([]rune(raw.(string))[0])
		if err != nil {
			t.Fatal(err)
		}
		return v
	case KindString:
		return Str(raw.(string))
	case KindList:
		arr := raw.([]any)
		vals := make([]Value, len(arr))
		for i, e := range arr {
			vals[i] = valueFromJSON(t, *typ.Elem, e)
		}
		v, err := List(*typ.Elem, vals...)
		if err != nil {
			t.Fatal(err)
		}
		return v
	case KindVariant:
		m := raw.(map[string]any)
		var name string
		var rawPayload any
		for k, val := range m { // a variant value is a single {case: payload} pair
			name, rawPayload = k, val
		}
		var payload *Value
		for _, c := range typ.Cases {
			if c.Name == name && c.Type != nil {
				p := valueFromJSON(t, *c.Type, rawPayload)
				payload = &p
			}
		}
		v, err := Variant(typ, name, payload)
		if err != nil {
			t.Fatal(err)
		}
		return v
	case KindRecord:
		// **A record's fixture value arrives one of two ways**, because a tuple despecialized into a
		// record keeps its JSON spelling: a record case is a JSON object keyed by field label, and a
		// tuple case is a JSON array in field order. Both are turned into the label-keyed map `Record`
		// takes, so the constructor's exact-key check runs on the fixture path too rather than being
		// bypassed by a positional build.
		fields := make(map[string]Value, len(typ.Fields))
		switch src := raw.(type) {
		case map[string]any:
			for i := range typ.Fields {
				f := typ.Fields[i]
				fv, ok := src[f.Name]
				if !ok {
					t.Fatalf("record fixture value has no field %q", f.Name)
				}
				fields[f.Name] = valueFromJSON(t, f.Type, fv)
			}
		case []any:
			if len(src) != len(typ.Fields) {
				t.Fatalf("tuple fixture value has %d element(s), type has %d field(s)",
					len(src), len(typ.Fields))
			}
			for i := range typ.Fields {
				fields[typ.Fields[i].Name] = valueFromJSON(t, typ.Fields[i].Type, src[i])
			}
		default:
			t.Fatalf("record fixture value is %T, want an object (record) or an array (tuple)", raw)
		}
		v, err := Record(typ, fields)
		if err != nil {
			t.Fatal(err)
		}
		return v
	case KindOwn:
		// An own handle's fixture value is its resource representation (an i32 rep); the codec's
		// lower_own assigns the table index, as the reference model does.
		return Own(typ.RT, uint32(mustParseUint(t, raw.(json.Number))))
	case KindFlags:
		// A flags value is the list of labels set, which `gen.py` turns into the model's {label: bool}.
		arr := raw.([]any)
		set := make([]string, len(arr))
		for i, e := range arr {
			set[i] = e.(string)
		}
		v, err := Flags(typ, set...)
		if err != nil {
			t.Fatal(err)
		}
		return v
	case KindEnum:
		v, err := Enum(typ, raw.(string))
		if err != nil {
			t.Fatal(err)
		}
		return v
	case KindOption:
		// `{"none": null}` or `{"some": v}`, the despecialized variant's spelling, so `option<option<T>>`'s
		// `some(none)` and `none` are distinguishable where a bare null would not be.
		m := raw.(map[string]any)
		if p, some := m["some"]; some {
			v, err := Some(typ, valueFromJSON(t, *typ.Elem, p))
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
		v, err := None(typ)
		if err != nil {
			t.Fatal(err)
		}
		return v
	default:
		t.Fatalf("value kind %s outside modeled scope", typ.Kind)
		return Value{}
	}
}

func mustParseUint(t *testing.T, n json.Number) uint64 {
	t.Helper()
	u, err := strconv.ParseUint(n.String(), 10, 64)
	if err != nil {
		t.Fatalf("parse uint %s: %v", n, err)
	}
	return u
}

func mustParseInt(t *testing.T, n json.Number) int64 {
	t.Helper()
	i, err := strconv.ParseInt(n.String(), 10, 64)
	if err != nil {
		t.Fatalf("parse int %s: %v", n, err)
	}
	return i
}

// TestCodecMatchesReferenceModel is PR A's exit for the modeled types: for every fixture case, the
// codec's store image, its realloc sequence, and its flat lowering match the reference model's reading
// byte-for-byte.
func TestCodecMatchesReferenceModel(t *testing.T) {
	f := loadFixtures(t)
	if len(f.Cases) == 0 {
		t.Fatal("no fixtures: run make canon-fixtures")
	}
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) {
			typ := typeFromSpec(t, c.Type)
			v := valueFromJSON(t, typ, c.Value)

			// store: reserve the value's region as the generator does, then store into it.
			sh := newHeap(c.HeapSize)
			ptr, err := sh.realloc(0, 0, alignment(typ), size(typ))
			if err != nil {
				t.Fatal(err)
			}
			if ptr != c.Store.Ptr {
				t.Fatalf("reserved ptr = %d, want %d", ptr, c.Store.Ptr)
			}
			if serr := sh.store(v, ptr); serr != nil {
				t.Fatalf("store: %v", serr)
			}
			if got := hex.EncodeToString(sh.mem); got != c.Store.MemoryHex {
				t.Errorf("store memory:\n got %s\nwant %s", got, c.Store.MemoryHex)
			}
			assertRealloc(t, "store", sh.calls, c.Store.Realloc)
			// The store's handle table matches the model's (empty for non-own types; for an own-bearing
			// type, lower_own's entry — the index the memory holds, its rep/own bit) — #728.
			assertTable(t, "after store", serializeTable(sh.table), c.Store.Table)

			// flat: lower to core values, compare types, values, and the memory the lowering touched.
			fh := newHeap(c.HeapSize)
			flats, err := fh.lowerFlat(v)
			if err != nil {
				t.Fatalf("lowerFlat: %v", err)
			}
			if len(flats) != len(c.Flat.Types) {
				t.Fatalf("flat arity = %d, want %d", len(flats), len(c.Flat.Types))
			}
			for i, fv := range flats {
				if fv.kind != c.Flat.Types[i] {
					t.Errorf("flat[%d] type = %s, want %s", i, fv.kind, c.Flat.Types[i])
				}
				if want := mustParseUint(t, c.Flat.Values[i]); fv.bits != want {
					t.Errorf("flat[%d] bits = %d, want %d", i, fv.bits, want)
				}
			}
			if got := hex.EncodeToString(fh.mem); got != c.Flat.MemoryHex {
				t.Errorf("flat memory:\n got %s\nwant %s", got, c.Flat.MemoryHex)
			}
			assertRealloc(t, "flat", fh.calls, c.Flat.Realloc)

			// lift: load the reference model's stored bytes back and check the value round-trips. This
			// tests load against definitions.py's store output, not against the codec's own store.
			//
			// **Own-bearing types seed the handle table first (#728).** Lifting an `own` (`lift_own`)
			// consumes the handle from the instance table, which is model state the fixture's memory
			// bytes do not carry. The fixture's `store.table` is the model's post-store table, so seeding
			// the load heap from it lets the composed lift run — and matches definitions.py's `lift`: the
			// lifted value (the own's rep) and, checked below, the emptied table. For non-own types the
			// table is empty and the seed is a no-op, so every type round-trips here with no conditional.
			lh := newHeap(c.HeapSize)
			raw, derr := hex.DecodeString(c.Store.MemoryHex)
			if derr != nil {
				t.Fatal(derr)
			}
			copy(lh.mem, raw)
			seedTable(lh.table, c.Store.Table)
			got, lerr := lh.load(c.Store.Ptr, typ)
			if lerr != nil {
				t.Fatalf("load: %v", lerr)
			}
			if !valueEqual(got, v) {
				t.Errorf("lift: load returned a value unequal to the lowered one (%s)", typ.Kind)
			}
			// lift_own consumes the handle, so an own-bearing type's table is emptied afterward.
			if got := serializeTable(lh.table); len(got) != 0 {
				t.Errorf("lift: table not emptied after load, still %+v (lift_own must consume the handle)", got)
			}

			// lift-flat: reconstruct from the flat sequence, reading string/list data from the flat
			// memory. This is the inverse of lowerFlat, completing "every lift and lower" for the type.
			flatVals := make([]uint64, len(c.Flat.Values))
			for i, n := range c.Flat.Values {
				flatVals[i] = mustParseUint(t, n)
			}
			flh := newHeap(c.HeapSize)
			fraw, derr2 := hex.DecodeString(c.Flat.MemoryHex)
			if derr2 != nil {
				t.Fatal(derr2)
			}
			copy(flh.mem, fraw)
			seedTable(flh.table, c.Flat.Table)
			gotFlat, ferr := flh.liftFlat(&coreValueIter{types: c.Flat.Types, vals: flatVals}, typ)
			if ferr != nil {
				t.Fatalf("liftFlat: %v", ferr)
			}
			if !valueEqual(gotFlat, v) {
				t.Errorf("lift-flat: liftFlat returned a value unequal to the lowered one (%s)", typ.Kind)
			}
		})
	}
}

// valueEqual compares two values for the differential's lift check. Floats compare as canonicalized
// bits (a non-canonical NaN lowered then lifted comes back canonical), matching how the codec and the
// reference model both canonicalize.
//
// **Every kind whose payload is not in `u` needs its own arm, and the default must never be reached by
// one** (#1245). `record` had no arm, so two records fell to `a.u == b.u`, which is 0 == 0 for every
// record: the lift and lift-flat checks on the ten record cases compared nothing, and a codec lifting the
// wrong field values would have passed. The store side was still checked, byte for byte, so only the
// read-back direction was blind. The default is now only for kinds whose whole value is `u`.
func valueEqual(a, b Value) bool {
	if a.Type.Kind != b.Type.Kind {
		return false
	}
	switch a.Type.Kind {
	case KindF32:
		return canonicalizeNaN32(uint32(a.u)) == canonicalizeNaN32(uint32(b.u))
	case KindF64:
		return canonicalizeNaN64(a.u) == canonicalizeNaN64(b.u)
	case KindString:
		return a.s == b.s
	case KindList:
		// Through `elems`, which sees every form a list takes: a packed or segmented list holds nothing
		// in `list` at the top level, so comparing `a.list` would compare two empty slices.
		if a.listLen() != b.listLen() || !typeEqual(a.Type, b.Type) {
			return false
		}
		ae, be := a.elems(), b.elems()
		for i := range ae {
			if !valueEqual(ae[i], be[i]) {
				return false
			}
		}
		return true
	case KindRecord:
		// #1245's repair. NEUTER: delete this arm, and `TestValueEqualSeesARecordsFields` fails while
		// `TestCodecMatchesReferenceModel` stays green — the grave's specimen, run.
		if len(a.list) != len(b.list) || !typeEqual(a.Type, b.Type) {
			return false
		}
		for i := range a.list {
			if !valueEqual(a.list[i], b.list[i]) {
				return false
			}
		}
		return true
	case KindVariant, KindOption:
		if a.u != b.u || (a.payload == nil) != (b.payload == nil) {
			return false
		}
		return a.payload == nil || valueEqual(*a.payload, *b.payload)
	case KindFlags, KindEnum:
		// The labels are part of the value's meaning: bit 1 of `flags{a, b}` is not bit 1 of `flags{x, y}`.
		return a.u == b.u && typeEqual(a.Type, b.Type)
	case KindOwn:
		return a.u == b.u && a.Type.RT == b.Type.RT
	default:
		return a.u == b.u
	}
}

func assertRealloc(t *testing.T, what string, got, want []reallocCall) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s realloc count = %d, want %d\n got %+v\nwant %+v", what, len(got), len(want), got, want)
		return
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("%s realloc[%d] = %+v, want %+v", what, i, got[i], want[i])
		}
	}
}

// TestMisLoweredVariantIsRefused is #694 refinement 2's positive assertion: a variant sent down the
// wrong branch reads as a plausible value, so the two silent mis-layouts are witnessed refused. A wrong
// payload offset (not aligned to the cases' max alignment) and a wrong discriminant width (u16 where
// the case count needs only u8) each produce a plausible-but-wrong image the model does not.
func TestMisLoweredVariantIsRefused(t *testing.T) {
	u8t := Type{Kind: KindU8}
	u64t := Type{Kind: KindU64}

	// (1) Payload offset: the largest case is u64, so the payload aligns to offset 8 after the 1-byte
	// discriminant. A codec that packed it right after the discriminant would put it at offset 1.
	vt := VariantType(Case{Name: "a", Type: &u8t}, Case{Name: "b", Type: &u64t})
	const pval = uint64(0x1122334455667788)
	pv := U64(pval)
	v, err := Variant(vt, "b", &pv)
	if err != nil {
		t.Fatal(err)
	}
	h := newHeap(64)
	p, err := h.realloc(0, 0, alignment(vt), size(vt))
	if err != nil {
		t.Fatal(err)
	}
	if serr := h.store(v, p); serr != nil {
		t.Fatal(serr)
	}
	if h.mem[0] != 1 {
		t.Fatalf("discriminant = %d, want case index 1", h.mem[0])
	}
	var pbuf [8]byte
	for i := range 8 {
		pbuf[i] = byte(pval >> (8 * i))
	}
	off := alignTo(1, 8) // = 8
	if !bytes.Equal(h.mem[off:off+8], pbuf[:]) {
		t.Errorf("payload at offset %d = % x, want % x", off, h.mem[off:off+8], pbuf)
	}
	if bytes.Equal(h.mem[1:9], pbuf[:]) {
		t.Error("payload packed at offset 1 — the mis-alignment this asserts against")
	}

	// (2) Discriminant width: all-u8 cases have max alignment 1, so a 1-byte discriminant puts the
	// payload at offset 1. A 2-byte discriminant (wrong for ≤256 cases) would push it to offset 2.
	vt2 := VariantType(Case{Name: "a", Type: &u8t}, Case{Name: "b", Type: &u8t})
	pv2 := U8(0x42)
	v2, err := Variant(vt2, "b", &pv2)
	if err != nil {
		t.Fatal(err)
	}
	h2 := newHeap(64)
	p2, err := h2.realloc(0, 0, alignment(vt2), size(vt2))
	if err != nil {
		t.Fatal(err)
	}
	if serr := h2.store(v2, p2); serr != nil {
		t.Fatal(serr)
	}
	if h2.mem[0] != 1 {
		t.Fatalf("discriminant = %d, want case index 1", h2.mem[0])
	}
	if h2.mem[1] != 0x42 {
		t.Fatalf("payload at offset 1 = %#x, want 0x42 — a wider discriminant would push it to offset 2", h2.mem[1])
	}
}

// TestMisLoweredStringIsRefused is ADR 0084's positive assertion for strings: a string lowered by rune
// count rather than UTF-8 byte length reads as a plausible value (the pointer is right, the length is
// close), so the hazard is witnessed by constructing the discriminating case and showing the codec does
// not produce it. "café" is 4 runes but 5 UTF-8 bytes; a codec that lowered the rune count would pass a
// length no reader could tell was wrong until the bytes ran short.
func TestMisLoweredStringIsRefused(t *testing.T) {
	const s = "café" // 4 runes, 5 UTF-8 bytes
	runeCount := len([]rune(s))
	byteLen := len([]byte(s))
	if runeCount == byteLen {
		t.Fatal("test string must be multibyte for the assertion to discriminate")
	}

	h := newHeap(64)
	flats, err := h.lowerFlat(Str(s))
	if err != nil {
		t.Fatal(err)
	}
	gotLen := int(flats[1].bits)
	if gotLen == runeCount {
		t.Fatalf("string lowered to rune count %d — the mis-lowering this asserts against", runeCount)
	}
	if gotLen != byteLen {
		t.Fatalf("string length = %d, want UTF-8 byte length %d", gotLen, byteLen)
	}
	// And the bytes actually written are the UTF-8 encoding, not a truncation.
	ptr := int(flats[0].bits)
	if !bytes.Equal(h.mem[ptr:ptr+byteLen], []byte(s)) {
		t.Errorf("lowered bytes = % x, want % x", h.mem[ptr:ptr+byteLen], []byte(s))
	}
}

// TestStoreViaRefusesUncomposableKinds witnesses the lower-side refuse-by-name boundary: StoreVia — the
// guest element store the host lowers through — refuses a kind it does not compose, by name, and writes
// nothing. tuple (as a non-empty list<tuple> element) is the kind the concrete `store` lowers but StoreVia
// does not; a guest that lowers one extends StoreVia rather than mis-lowering (the #720 forecast's bounded
// claim, the #714 lesson). f32 and f64 were refused here too until a guest did lower one: the upstream
// suite's `async/cross-abi-calls` returns an f64 across two components, and #1676 extended StoreVia and
// LoadVia together. (char is composed as a 4-byte scalar, not refused.)
func TestStoreViaRefusesUncomposableKinds(t *testing.T) {
	for _, k := range []Kind{KindTuple} {
		h := newHeap(64)
		err := StoreVia(h, Value{Type: Type{Kind: k}}, 0)
		if err == nil {
			t.Errorf("StoreVia lowered kind %s, want a refusal by name", k)
			continue
		}
		if !strings.Contains(err.Error(), k.String()) {
			t.Errorf("StoreVia refusal %q does not name the kind %s", err, k)
		}
		for i, b := range h.mem {
			if b != 0 {
				t.Errorf("kind %s: StoreVia wrote mem[%d]=%#x on a refused kind (must write nothing)", k, i, b)
				break
			}
		}
	}
}
