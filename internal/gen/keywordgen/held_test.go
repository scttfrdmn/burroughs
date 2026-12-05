package keywordgen

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/gen"
	"github.com/scttfrdmn/burroughs/internal/testenv"
)

// stackSwitchingLexer is the stack-switching pin's lexer, extracted and stamped as compose reads it.
func stackSwitchingLexer(tb testing.TB) (*Table, Source) {
	tb.Helper()
	requireRef(tb)
	for _, pin := range testenv.RefPins() {
		if path, ok := LexerFor(pin); ok && path == testenv.StackSwitchingRefLexerMLL {
			tab, meta, err := extractPin(pin, path)
			if err != nil {
				tb.Fatalf("extractPin(%s): %v", path, err)
			}
			return tab, meta
		}
	}
	tb.Fatalf("no pin licenses %s", testenv.StackSwitchingRefLexerMLL)
	return nil, Source{}
}

// TestNamedKeywordClauseRefusesACollisionAndGraftsWhatTheBaseLacks is ComposeNamed's witness, over
// the shipped table and the real stack-switching lexer — opcodegen's named-arm witness one grammar
// over, and for its reason: this overlay holds every core keyword, so a collision is one wrong name
// away.
func TestNamedKeywordClauseRefusesACollisionAndGraftsWhatTheBaseLacks(t *testing.T) {
	ss, meta := stackSwitchingLexer(t)
	base, err := BuildFromPins()
	if err != nil {
		t.Fatalf("BuildFromPins: %v", err)
	}

	refusals := []struct {
		name     string
		keywords []string
		want     string
	}{
		{"a keyword the base has", []string{"i32.add"}, "which the base already has"},
		{"a threads keyword the base has from its overlay", []string{"shared"}, "which the base already has"},
		{"one colliding keyword among grafting ones", []string{"resume", "suspend", "i32.add"}, "which the base already has"},
		{"a keyword the overlay does not have", []string{"resume.now"}, "does not have"},
		{"a keyword named twice", []string{"resume", "resume"}, "twice"},
	}
	for _, c := range refusals {
		t.Run(c.name, func(t *testing.T) {
			got, cerr := ComposeNamed(base, ss, meta, c.keywords)
			if cerr == nil {
				t.Fatalf("ComposeNamed accepted %v and returned %d keywords", c.keywords, len(got.Arms))
			}
			if !errors.Is(cerr, errUnrecognized) || !strings.Contains(cerr.Error(), c.want) {
				t.Fatalf("refused by the wrong mechanism: want errUnrecognized containing %q, got %v",
					c.want, cerr)
			}
		})
	}
	if _, verr := ComposeNamed(base, ss, meta, nil); !errors.Is(verr, ErrVacuous) {
		t.Errorf("an empty named clause returned %v, want ErrVacuous: it is a composition equal to "+
			"its base", verr)
	}

	got, err := ComposeNamed(base, ss, meta, []string{"resume"})
	if err != nil {
		t.Fatalf("ComposeNamed(resume): %v", err)
	}
	if len(got.Arms) != len(base.Arms)+1 {
		t.Fatalf("grafting one keyword moved the table from %d to %d", len(base.Arms), len(got.Arms))
	}
	i := slices.IndexFunc(got.Arms, func(a Arm) bool { return a.Keyword == "resume" })
	if i < 0 || got.Arms[i].From != gen.SourceTag(meta.Path) || got.Arms[i].Kind != "RESUME" {
		t.Errorf("the grafted row is %+v, want keyword resume, kind RESUME, from %q", got.Arms[max(i, 0)],
			gen.SourceTag(meta.Path))
	}
}

// TestHeldClausesComposeOverTheRealPins is the hold's control in this grammar: every held clause
// composes today, and the shipped table carries none of it. The difference between the two builds
// must be exactly the held clauses' named keywords, which is what makes BuildWithHeld the shipped
// composition plus the held clauses rather than a second composition.
func TestHeldClausesComposeOverTheRealPins(t *testing.T) {
	requireRef(t)
	shipped, err := BuildFromPins()
	if err != nil {
		t.Fatalf("BuildFromPins: %v", err)
	}
	held, err := BuildWithHeld()
	if err != nil {
		t.Fatalf("BuildWithHeld: %v", err)
	}

	var want []string
	for _, cl := range consultedClauses {
		if cl.held != "" {
			want = append(want, cl.keywords...)
		}
	}
	slices.Sort(want)
	if len(want) == 0 {
		t.Fatal("no clause is held, so this control compares a table with itself")
	}

	in := map[string]bool{}
	for _, a := range shipped.Arms {
		in[a.Keyword] = true
	}
	var added []string
	for _, a := range held.Arms {
		if !in[a.Keyword] {
			added = append(added, a.Keyword)
		}
	}
	slices.Sort(added)
	if !slices.Equal(added, want) {
		t.Errorf("the held build adds %v over the shipped one, want exactly the held clauses' %v", added, want)
	}
	for _, kw := range want {
		if in[kw] {
			t.Errorf("the shipped table already lexes %q, which a held clause holds", kw)
		}
	}
	t.Logf("held: %d keywords over the shipped %d — %s", len(added), len(shipped.Arms), strings.Join(added, " "))
}
