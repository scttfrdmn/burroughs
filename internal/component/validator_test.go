// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"strings"
	"testing"
)

// TestASemverIsJudgedAsTheReferenceJudgesIt reads semverReason against the versions extern-names.wast and
// version-suffix.wast state, both ways, with the reason the suite expects. The lane judges the same rows, but only
// where the vendored suite is fetched; this runs everywhere.
func TestASemverIsJudgedAsTheReferenceJudgesIt(t *testing.T) {
	for _, v := range []string{
		"1.0.0", "123456.7890.488", "0.0.0+abcd", "0.0.0+abcd-efg", "0.0.0-abcd+efg", "0.0.0-abcd.1.2+efg.4.ee.5",
		"0.2.6+sha.5114f85", "1.2.3-alpha+sha", "0.3.0-rc-2026-02-09",
	} {
		if why := semverReason(v); why != "" {
			t.Errorf("semverReason(%q) = %q; extern-names.wast and version-suffix.wast accept it", v, why)
		}
	}
	for _, c := range []struct{ v, want string }{
		{"", "empty string"},
		{".", "unexpected character '.'"},
		{"1.", "unexpected end of input"},
		{"a.2", "unexpected character 'a'"},
		{"2.b", "unexpected character 'b'"},
		{"2.0x0", "unexpected character 'x'"},
		{"2.0.0+", "empty identifier segment"},
		{"2.0.0-", "empty identifier segment"},
		{"1", "unexpected end of input"},
		{"0.2", "unexpected end of input"},
		{"01.0.0", "invalid leading zero"},
		{"1.0.0-01", "invalid leading zero"},
	} {
		if why := semverReason(c.v); !strings.Contains(why, c.want) {
			t.Errorf("semverReason(%q) = %q; want it to contain %q", c.v, why, c.want)
		}
	}
}

// TestNamesAreCanonicalizedAsTextMdSays reads strongName against Text.md § Name Uniqueness's own lists at
// fcdecfa3: the set it calls strongly-unique has distinct canonical forms, and each name it says conflicts has the
// canonical form of the name it conflicts with. The 📡 names are left out: they are declined (plainNameReason).
func TestNamesAreCanonicalizedAsTextMdSays(t *testing.T) {
	unique := []string{
		"foo", "foo-bar", "[constructor]foo", "[method]foo.bar", "[static]foo.baz", "foo:bar/baz",
		"[method]foo.get-prop", "[method]foo.set-prop",
	}
	seen := map[string]string{}
	for _, n := range unique {
		k := strongName(n)
		if prev, dup := seen[k]; dup {
			t.Errorf("%q and %q canonicalize to %q; Text.md calls them strongly-unique", prev, n, k)
		}
		seen[k] = n
	}
	for _, c := range []struct{ name, conflictsWith string }{
		{"FOO", "foo"},
		{"[method]foo.foo", "foo"},
		{"foo-BAR", "foo-bar"},
		{"foobar", "foo-bar"},
		{"foob-ar", "foo-bar"},
		{"[static]foobar.FOOBAR", "foo-bar"},
		{"[static]foo-BAR.FOO-bar", "foo-bar"},
		{"[constructor]FOO", "[constructor]foo"},
		{"[method]foo.BAR", "[method]foo.bar"},
		{"[static]foo.bar", "[method]foo.bar"},
		{"[method]foo.baz", "[static]foo.baz"},
		{"foo:bar/BAZ", "foo:bar/baz"},
	} {
		if a, b := strongName(c.name), strongName(c.conflictsWith); a != b {
			t.Errorf("strongName(%q) = %q and strongName(%q) = %q; Text.md says they conflict", c.name, a,
				c.conflictsWith, b)
		}
	}
}

// TestTheExternNameGrammarIsTheSpecs reads externNameReason over Text.md's grammar: names kebab.wast,
// extern-names.wast and Text.md's examples accept, and names they reject. A 📡 getter or setter is declined.
func TestTheExternNameGrammarIsTheSpecs(t *testing.T) {
	for _, n := range []string{
		"a", "a1", "a-1-b-2-c-3", "B", "B1", "B-1-C-2-D-3", "a11-B11-123-ABC-abc", "ns-1-a:b-1-c/D-2",
		"[constructor]blob", "[method]blob.read", "[static]blob.merge", "wasi:http/types@1.0.0",
		"wasi:cli/run@0.3.0-rc-2026-02-09",
	} {
		if why, err := externNameReason(n); why != "" || err != nil {
			t.Errorf("externNameReason(%q) = %q, %v; the spec's grammar accepts it", n, why, err)
		}
	}
	for _, c := range []struct{ name, want string }{
		{"1", "`1` is not in kebab case"},
		{"", "`` is not in kebab case"},
		{"a--", "is not in kebab case"},
		{"aBc", "`aBc` is not in kebab case"},
		{"wasi/http", "`wasi/http` is not in kebab case"},
		{"WaSi:http/types", "`WaSi` is not in kebab case"},
		{"wasi:HtTp/types", "`HtTp` is not in kebab case"},
		{"wasi:http/TyPeS", "`TyPeS` is not in kebab case"},
		{"wasi:/", "`` is not in kebab case"},
		{"ns:pkg-A/b", "`pkg-A` is not in kebab case"},
		{"[constructor]", "not in kebab case"},
		{"[method]a", "failed to find `.` character"},
		{"[static]a.b.c", "`b.c` is not in kebab case"},
		{"foo:bar:baz/qux", "expected `/` after package name"},
		{"foo:bar/baz/qux", "trailing characters found: `/qux`"},
		{"a:b/c@1", "version `1` is not valid"},
	} {
		why, err := externNameReason(c.name)
		if err != nil || !strings.Contains(why, c.want) {
			t.Errorf("externNameReason(%q) = %q, %v; want a reason containing %q", c.name, why, err, c.want)
		}
	}
	if _, err := externNameReason("[method][get]blob.position"); !errors.Is(err, ErrUnsupportedForm) {
		t.Errorf("a 📡 getter name is not declined: %v", err)
	}
}

// TestANameThatIsNotUTF8IsMalformedAndNotInvalid is binary.wast:1456's row read below the lane: a name whose bytes
// are not UTF-8 is refused by the reader, with a plain decode error, before any validation rule reads it. The kebab
// rule also refuses it, as invalid, which is why the lane cannot tell the two apart and this test can.
func TestANameThatIsNotUTF8IsMalformedAndNotInvalid(t *testing.T) {
	b := []byte{
		0x00, 0x61, 0x73, 0x6d, 0x0d, 0x00, 0x01, 0x00, // component preamble
		0x0a, 0x07, 0x01, 0x00, 0x02, 0xff, 0xfe, 0x03, 0x01, // (import "\ff\fe" (type (sub resource)))
	}
	_, err := Load(b)
	if err == nil || errors.Is(err, ErrComponentInvalid) || !strings.Contains(err.Error(), "malformed UTF-8 encoding") {
		t.Errorf("a non-UTF-8 import name: %v; want a malformedness naming the encoding, not a validation rejection", err)
	}
}

// TestAnOuterAliasOfAFuncIsMalformed is binary.wast:473 read below the lane: an outer alias of a sort outside
// `outeraliassort` is refused by the reader, before the outer-alias index rule could call it invalid.
func TestAnOuterAliasOfAFuncIsMalformed(t *testing.T) {
	b := []byte{
		0x00, 0x61, 0x73, 0x6d, 0x0d, 0x00, 0x01, 0x00, // component preamble
		0x06, 0x05, 0x01, 0x01, 0x02, 0x00, 0x00, // (alias outer 0 0 (func))
	}
	_, err := Load(b)
	if err == nil || errors.Is(err, ErrComponentInvalid) || !strings.Contains(err.Error(), "invalid leading byte (0x1)") {
		t.Errorf("an outer alias of a func: %v; want a malformedness naming the byte, not a validation rejection", err)
	}
}

// componentWithNested is a component whose only section is one nested component, the bytes given.
func componentWithNested(nested []byte) []byte {
	b := []byte{0x00, 0x61, 0x73, 0x6d, 0x0d, 0x00, 0x01, 0x00, 0x04, byte(len(nested))}
	return append(b, nested...)
}

// TestANestedComponentsInvalidityIsItsParents is ADR 0177 choice 4: a nested component that the validator rejects
// fails its parent's load, though nothing instantiates it, and one that uses a form the reader declines leaves the
// parent loading, its decline deferred to the walk as ADR 0141 has it.
//
// NEUTER, run: return nil from checkNested, and the first case loads.
func TestANestedComponentsInvalidityIsItsParents(t *testing.T) {
	invalid := []byte{
		0x00, 0x61, 0x73, 0x6d, 0x0d, 0x00, 0x01, 0x00, // component preamble
		0x0a, 0x08, 0x01, 0x00, 0x03, 0x61, 0x42, 0x63, 0x03, 0x01, // (import "aBc" (type (sub resource)))
	}
	if _, err := Load(invalid); !errors.Is(err, ErrComponentInvalid) {
		t.Fatalf("the nested component alone: %v; want ErrComponentInvalid, so this case measures nothing", err)
	}
	if _, err := Load(componentWithNested(invalid)); !errors.Is(err, ErrComponentInvalid) {
		t.Errorf("a parent defining an invalid nested component: %v; want ErrComponentInvalid", err)
	}

	declined := []byte{
		0x00, 0x61, 0x73, 0x6d, 0x0d, 0x00, 0x01, 0x00, // component preamble
		// (type (map u8 u8)), a value type the reader declines (#1636). It was a nested component type until #1667.
		0x07, 0x04, 0x01, 0x63, 0x7d, 0x7d,
	}
	if _, err := Load(declined); !errors.Is(err, ErrUnsupportedForm) {
		t.Fatalf("the nested component alone: %v; want ErrUnsupportedForm, so this case measures nothing", err)
	}
	if _, err := Load(componentWithNested(declined)); err != nil {
		t.Errorf("a parent defining a nested component that uses a declined form: %v; want it to load", err)
	}
}

// TestAModuleTypesRulesAreJudgedOnlyWhereItWasRead reads coreModuleType on the bodies after a module type's 0x50,
// for the two rules no lane row witnesses (a limit whose minimum exceeds its maximum, and a tag's type index out of
// bounds), and for its conservatism: a declaration it does not decode makes the module type opaque, not invalid. A
// byte the grammar does not allow is malformed (B1), so the undecoded form is a real one, a `rec` group, and the
// malformed cases are beside it.
func TestAModuleTypesRulesAreJudgedOnlyWhereItWasRead(t *testing.T) {
	imp := []byte{0x00, 0x01, 'a', 0x01, 'b'} // core:import "a" "b"
	cat := func(parts ...[]byte) []byte {
		var out []byte
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	for _, tc := range []struct {
		name string
		body []byte
		want string // "" for valid, "opaque" for errOpaque, "malformed: " and its words, else the invalidity's words
	}{
		{"a func import of its type", cat([]byte{0x02, 0x01, 0x60, 0x00, 0x00}, imp, []byte{0x00, 0x00}), ""},
		{
			"a memory of minimum 2 and maximum 1", cat([]byte{0x01}, imp, []byte{0x02, 0x01, 0x02, 0x01}),
			"size minimum must not be greater than maximum",
		},
		{
			"a table of minimum 2 and maximum 1", cat([]byte{0x01}, imp, []byte{0x01, 0x70, 0x01, 0x02, 0x01}),
			"size minimum must not be greater than maximum",
		},
		{"a tag of type 0 with no types", cat([]byte{0x01}, imp, []byte{0x04, 0x00, 0x00}), "type index out of bounds"},
		{"a declaration it does not decode, a rec group", []byte{0x01, 0x01, 0x4E, 0x00}, "opaque"},
		{"a declaration byte past 0x03", []byte{0x01, 0x07}, "malformed: for module type declaration"},
		{"a core type that is not a rectype", []byte{0x01, 0x01, 0x00}, "malformed: for core type"},
		{"a subtype with no composite type", []byte{0x01, 0x01, 0x50, 0x00, 0x01}, "malformed: for composite type"},
		{"a truncated body", []byte{0x01, 0x00, 0x01}, "opaque"},
	} {
		r := &reader{b: tc.body}
		_, err := r.coreModuleType()
		switch tc.want {
		case "":
			if err != nil {
				t.Errorf("%s: %v; want it valid", tc.name, err)
			}
		case "opaque":
			if !errors.Is(err, errOpaque) {
				t.Errorf("%s: %v; want errOpaque", tc.name, err)
			}
		default:
			if words, ok := strings.CutPrefix(tc.want, "malformed: "); ok {
				if err == nil || errors.Is(err, errOpaque) || errors.Is(err, ErrComponentInvalid) ||
					!strings.Contains(err.Error(), words) {
					t.Errorf("%s: %v; want a malformedness naming %q", tc.name, err, words)
				}
				continue
			}
			if !errors.Is(err, ErrComponentInvalid) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s: %v; want an invalidity naming %q", tc.name, err, tc.want)
			}
		}
	}
}

// TestAnArgumentIsJudgedAgainstItsImportInWasmparsersWords reads V3's matcher on resolved types, and core subtyping on
// limits, where the lane's instantiation.wast rows read them only when the vendored suite is fetched. The words are
// the suite's expected text; "" is a match.
func TestAnArgumentIsJudgedAgainstItsImportInWasmparsersWords(t *testing.T) {
	m := matcher{e: side{c: &Component{}}, a: side{c: &Component{}}}
	u32, str := ValType{Kind: VU32}, ValType{Kind: VString}
	rec := func(name string, vt ValType) ValType {
		return ValType{Kind: VRecord, Fields: []NamedVal{{Name: name, Type: vt}}}
	}
	opt := ValType{Kind: VOption, Elem: &ValType{Kind: VS32}}
	for _, tc := range []struct {
		name string
		got  error
		want string
	}{
		{"u32 for u32", m.defined(u32, u32), ""},
		{"string for u32", m.defined(u32, str), "expected primitive `u32` found primitive `string`"},
		{"a record for u32", m.defined(u32, rec("f", u32)), "expected primitive, found record"},
		{"u32 for a record", m.defined(rec("f", u32), u32), "expected record, found u32"},
		{
			"a tuple field for u32", m.defined(rec("x", u32), rec("x", ValType{Kind: VTuple, Elems: []ValType{{Kind: VU8}}})),
			"expected u32, found tuple",
		},
		{"u32 for an option field", m.defined(rec("x", opt), rec("x", u32)), "type mismatch in record field `x`"},
		{"field b for field a", m.defined(rec("a", u32), rec("b", u32)), "expected field name `a`, found `b`"},
		{"a field named in another case", m.defined(rec("a-b", u32), rec("A-B", u32)), ""},
		{
			"a result for none", m.function(&FuncType{}, &FuncType{Result: &str}),
			"expected a result, found none",
		},
		{
			"param y for param x",
			m.function(&FuncType{Params: []NamedVal{{Name: "y", Type: u32}}}, &FuncType{Params: []NamedVal{{Name: "x", Type: u32}}}),
			"expected parameter named `y`, found `x`",
		},
	} {
		switch {
		case tc.want == "" && tc.got != nil:
			t.Errorf("%s: %v; want a match", tc.name, tc.got)
		case tc.want != "" && (tc.got == nil || !strings.Contains(tc.got.Error(), tc.want)):
			t.Errorf("%s: %v; want a mismatch naming %q", tc.name, tc.got, tc.want)
		}
	}
	table := func(lo, hi uint64, hasMax bool) CoreExtern {
		return CoreExtern{Kind: 0x01, Elem: 0x70, Lim: coreLim{Min: lo, Max: hi, HasMax: hasMax}}
	}
	for _, tc := range []struct {
		name string
		x, y CoreExtern
		want bool
	}{
		{"table 2 as table 1", table(2, 0, false), table(1, 0, false), true},
		{"table 1 as table 2", table(1, 0, false), table(2, 0, false), false},
		{"table 2 3 as table 2 2", table(2, 3, true), table(2, 2, true), false},
		{"table 2 as table 1 2", table(2, 0, false), table(1, 2, true), false},
		{"a func as a global", CoreExtern{Kind: 0x00}, CoreExtern{Kind: 0x03, Val: 0x7F}, false},
	} {
		if got := coreSubtype(tc.x, tc.y); got != tc.want {
			t.Errorf("%s: coreSubtype = %v, want %v", tc.name, got, tc.want)
		}
	}
}
