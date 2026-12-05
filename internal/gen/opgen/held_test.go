package opgen

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/gen"
	"github.com/scttfrdmn/burroughs/internal/gen/keywordgen"
	"github.com/scttfrdmn/burroughs/internal/gen/opcodegen"
	"github.com/scttfrdmn/burroughs/internal/testenv"
)

// TestHeldClausesComposeOverTheRealPins is the hold's control in the join: over opcodegen's and
// keywordgen's held builds, the held stack-switching clause composes today, contributes exactly its
// seven constructors as grammar rows encoding to 0xe0-0xe6, and the shipped join carries none of
// them.
func TestHeldClausesComposeOverTheRealPins(t *testing.T) {
	requireRef(t)
	shipped, err := BuildFromPins()
	if err != nil {
		t.Fatalf("BuildFromPins: %v", err)
	}
	held, err := buildWithHeld()
	if err != nil {
		t.Fatalf("buildWithHeld: %v — a held clause that no longer composes is broken now, not on "+
			"the day it is released", err)
	}

	in := map[string]bool{}
	for _, r := range shipped.Rows {
		in[r.Keyword] = true
	}
	want := map[string]uint32{
		"cont.new": 0xe0, "cont.bind": 0xe1, "suspend": 0xe2, "resume": 0xe3,
		"resume_throw": 0xe4, "resume_throw_ref": 0xe5, "switch": 0xe6,
	}
	tag := gen.SourceTag(testenv.StackSwitchingRefParserMLY)
	added := 0
	for _, r := range held.Rows {
		if in[r.Keyword] {
			continue
		}
		added++
		code, ok := want[r.Keyword]
		t.Logf("held %-16s %-16s -> %#02x/%#x  %s:%d", r.Keyword, r.Constructor, r.Prefix, r.Code, r.From, r.Line)
		switch {
		case !ok:
			t.Errorf("the held join adds %q, which no held clause names", r.Keyword)
		case r.Prefix != 0x00 || r.Code != code:
			t.Errorf("%q joins to %#02x/%#x, want 0x00/%#x", r.Keyword, r.Prefix, r.Code, code)
		case r.Origin != FromGrammar || r.From != tag:
			t.Errorf("%q is a %s row from %q, want a grammar row from %q", r.Keyword, r.Origin, r.From, tag)
		}
	}
	if added != len(want) {
		t.Errorf("the held join adds %d rows over the shipped one, want %d", added, len(want))
	}
	for kw := range want {
		if in[kw] {
			t.Errorf("the shipped join already encodes %q, which a held clause holds", kw)
		}
	}
}

// TestNamedConstructorClauseRefusesACollision is narrowTo's witness: over the held opcode and
// keyword tables, the stack-switching authority named for a constructor the core already supplies
// is refused, and named for one its files do not have is refused — while named for its own seven
// it joins (the test above).
func TestNamedConstructorClauseRefusesACollision(t *testing.T) {
	requireRef(t)
	ot, err := opcodegen.BuildWithHeld()
	if err != nil {
		t.Fatalf("opcodegen.BuildWithHeld: %v", err)
	}
	kt, err := keywordgen.BuildWithHeld()
	if err != nil {
		t.Fatalf("keywordgen.BuildWithHeld: %v", err)
	}
	auths, held, err := pinAuthorities()
	if err != nil {
		t.Fatalf("pinAuthorities: %v", err)
	}
	if len(held) != 1 || held[0].ParserPath != testenv.StackSwitchingRefParserMLY {
		t.Fatalf("held authorities are %d (%v), want the stack-switching pin's alone", len(held), held)
	}
	for _, c := range []struct {
		name  string
		ctors []string
		is    error
		want  string
	}{
		{"a constructor the core lexer supplies", []string{"i32_add"}, ErrPartition, "an earlier authority already supplies"},
		{"a constructor the core grammar supplies", []string{"select"}, ErrPartition, "an earlier authority already supplies"},
		{"a constructor neither file names", []string{"resume_now"}, ErrUnrecognized, "neither file names"},
		{"a constructor named twice", []string{"resume", "resume"}, ErrUnrecognized, "twice"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ss := held[0]
			ss.Constructors = c.ctors
			_, err := ExtractFrom(append(slices.Clone(auths), ss), KeywordsOf(kt), OpsOf(ot))
			if !errors.Is(err, c.is) || err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %v containing %q", err, c.is, c.want)
			}
		})
	}
}
