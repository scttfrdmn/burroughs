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

// TestTheStackSwitchingClauseShipsItsSevenConstructors is the release's control in the join (ADR
// 0163 (f)): the shipped join carries the stack-switching clause's seven constructors as grammar
// rows from the pin's parser, encoding to 0xe0-0xe6, and with nothing held buildWithHeld refuses as
// vacuous. Until D1 (#1525) it was the hold's control, comparing the held join with the shipped one.
func TestTheStackSwitchingClauseShipsItsSevenConstructors(t *testing.T) {
	requireRef(t)
	shipped, err := BuildFromPins()
	if err != nil {
		t.Fatalf("BuildFromPins: %v", err)
	}
	if _, herr := buildWithHeld(); !errors.Is(herr, opcodegen.ErrCompose) || !strings.Contains(herr.Error(), "no clause is held") {
		t.Errorf("buildWithHeld with nothing held returned %v, want opcodegen's refusal naming that "+
			"no clause is held — its opcode half is asked first", herr)
	}

	want := map[string]uint32{
		"cont.new": 0xe0, "cont.bind": 0xe1, "suspend": 0xe2, "resume": 0xe3,
		"resume_throw": 0xe4, "resume_throw_ref": 0xe5, "switch": 0xe6,
	}
	tag := gen.SourceTag(testenv.StackSwitchingRefParserMLY)
	seen := 0
	for _, r := range shipped.Rows {
		code, named := want[r.Keyword]
		if !named {
			if r.From == tag {
				t.Errorf("the shipped join has %q from %s, which the clause does not name", r.Keyword, tag)
			}
			continue
		}
		seen++
		t.Logf("shipped %-16s %-16s -> %#02x/%#x  %s:%d", r.Keyword, r.Constructor, r.Prefix, r.Code, r.From, r.Line)
		switch {
		case r.Prefix != 0x00 || r.Code != code:
			t.Errorf("%q joins to %#02x/%#x, want 0x00/%#x", r.Keyword, r.Prefix, r.Code, code)
		case r.Origin != FromGrammar || r.From != tag:
			t.Errorf("%q is a %s row from %q, want a grammar row from %q", r.Keyword, r.Origin, r.From, tag)
		}
	}
	if seen != len(want) {
		t.Errorf("the shipped join has %d of the clause's %d rows", seen, len(want))
	}
}

// TestNamedConstructorClauseRefusesACollision is narrowTo's witness: over the shipped opcode and
// keyword tables, the stack-switching authority named for a constructor the core already supplies
// is refused, and named for one its files do not have is refused — while named for its own seven
// it joins (the test above). The authority is the real one, taken out of the composed list so the
// cases can rename its constructors; the rest of the list is the shipped one.
func TestNamedConstructorClauseRefusesACollision(t *testing.T) {
	requireRef(t)
	ot, err := opcodegen.BuildFromPins()
	if err != nil {
		t.Fatalf("opcodegen.BuildFromPins: %v", err)
	}
	kt, err := keywordgen.BuildFromPins()
	if err != nil {
		t.Fatalf("keywordgen.BuildFromPins: %v", err)
	}
	auths, held, err := pinAuthorities()
	if err != nil {
		t.Fatalf("pinAuthorities: %v", err)
	}
	if len(held) != 0 {
		t.Fatalf("held authorities are %d (%v); none is held since D1 (#1525)", len(held), held)
	}
	i := slices.IndexFunc(auths, func(a Authority) bool { return a.ParserPath == testenv.StackSwitchingRefParserMLY })
	if i < 0 {
		t.Fatalf("no composed authority reads %s", testenv.StackSwitchingRefParserMLY)
	}
	ss := auths[i]
	others := slices.Delete(slices.Clone(auths), i, i+1)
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
			mut := ss
			mut.Constructors = c.ctors
			_, err := ExtractFrom(append(slices.Clone(others), mut), KeywordsOf(kt), OpsOf(ot))
			if !errors.Is(err, c.is) || err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %v containing %q", err, c.is, c.want)
			}
		})
	}
}
