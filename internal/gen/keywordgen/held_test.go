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

// coreLexer is the base pin's lexer alone, stamped as compose stamps its base: the table a
// named-keyword clause grafts onto when no proposal clause has been composed yet. Since D1 (#1525)
// the shipped table already carries the stack-switching keywords, so the cases below that need a
// base *lacking* them graft onto this one rather than onto a second composition written here.
func coreLexer(tb testing.TB) *Table {
	tb.Helper()
	requireRef(tb)
	for _, pin := range testenv.RefPins() {
		path, ok := LexerFor(pin)
		if !ok {
			continue
		}
		tab, meta, err := extractPin(pin, path)
		if err != nil {
			tb.Fatalf("extractPin(%s): %v", path, err)
		}
		return tab.WithSource(meta)
	}
	tb.Fatal("no pin licenses a lexer")
	return nil
}

// TestNamedKeywordClauseRefusesACollisionAndGraftsWhatTheBaseLacks is ComposeNamed's witness, over
// the real stack-switching lexer — opcodegen's named-arm witness one grammar over, and for its
// reason: this overlay holds every core keyword, so a collision is one wrong name away.
//
// Two bases, because the clause has shipped: the shipped table, which already has every keyword the
// clause names, and the core lexer alone, which has none of them.
func TestNamedKeywordClauseRefusesACollisionAndGraftsWhatTheBaseLacks(t *testing.T) {
	ss, meta := stackSwitchingLexer(t)
	shipped, err := BuildFromPins()
	if err != nil {
		t.Fatalf("BuildFromPins: %v", err)
	}
	core := coreLexer(t)

	refusals := []struct {
		name     string
		base     *Table
		keywords []string
		want     string
	}{
		{"a keyword the base has", shipped, []string{"i32.add"}, "which the base already has"},
		{"a threads keyword the base has from its overlay", shipped, []string{"shared"}, "which the base already has"},
		{"a keyword the shipped clause already grafted", shipped, []string{"resume"}, "which the base already has"},
		{"one colliding keyword among grafting ones", core, []string{"resume", "suspend", "i32.add"}, "which the base already has"},
		{"a keyword the overlay does not have", core, []string{"resume.now"}, "does not have"},
		{"a keyword named twice", core, []string{"resume", "resume"}, "twice"},
	}
	for _, c := range refusals {
		t.Run(c.name, func(t *testing.T) {
			got, cerr := ComposeNamed(c.base, ss, meta, c.keywords)
			if cerr == nil {
				t.Fatalf("ComposeNamed accepted %v and returned %d keywords", c.keywords, len(got.Arms))
			}
			if !errors.Is(cerr, errUnrecognized) || !strings.Contains(cerr.Error(), c.want) {
				t.Fatalf("refused by the wrong mechanism: want errUnrecognized containing %q, got %v",
					c.want, cerr)
			}
		})
	}
	if _, verr := ComposeNamed(core, ss, meta, nil); !errors.Is(verr, ErrVacuous) {
		t.Errorf("an empty named clause returned %v, want ErrVacuous: it is a composition equal to "+
			"its base", verr)
	}

	got, err := ComposeNamed(core, ss, meta, []string{"resume"})
	if err != nil {
		t.Fatalf("ComposeNamed(resume): %v", err)
	}
	if len(got.Arms) != len(core.Arms)+1 {
		t.Fatalf("grafting one keyword moved the table from %d to %d", len(core.Arms), len(got.Arms))
	}
	i := slices.IndexFunc(got.Arms, func(a Arm) bool { return a.Keyword == "resume" })
	if i < 0 || got.Arms[i].From != gen.SourceTag(meta.Path) || got.Arms[i].Kind != "RESUME" {
		t.Errorf("the grafted row is %+v, want keyword resume, kind RESUME, from %q", got.Arms[max(i, 0)],
			gen.SourceTag(meta.Path))
	}
}

// TestTheStackSwitchingClauseShipsItsKeywords is the release's control in this grammar (ADR 0163
// (f)): the shipped table lexes exactly the clause's named keywords from the stack-switching lexer,
// and with nothing held BuildWithHeld refuses as vacuous.
//
// Until D1 (#1525) this was the hold's control, comparing the held build with the shipped one. The
// difference it measured is now inside the shipped table, so it is asserted there: every named
// keyword is present and cites the clause's lexer, and no other row does.
func TestTheStackSwitchingClauseShipsItsKeywords(t *testing.T) {
	_, meta := stackSwitchingLexer(t)
	shipped, err := BuildFromPins()
	if err != nil {
		t.Fatalf("BuildFromPins: %v", err)
	}
	if _, herr := BuildWithHeld(); !errors.Is(herr, ErrVacuous) || !strings.Contains(herr.Error(), "no clause is held") {
		t.Errorf("BuildWithHeld with nothing held returned %v, want ErrVacuous naming that no clause "+
			"is held", herr)
	}

	cl, ok := consultedClauses["third_party/spec-stack-switching/"]
	if !ok || cl.held != "" || len(cl.keywords) == 0 {
		t.Fatalf("the stack-switching clause is %+v (declared %v), want a released clause naming its keywords", cl, ok)
	}
	want := slices.Clone(cl.keywords)
	slices.Sort(want)

	tag := gen.SourceTag(meta.Path)
	var fromSS []string
	for _, a := range shipped.Arms {
		if a.From == tag {
			fromSS = append(fromSS, a.Keyword)
		}
	}
	slices.Sort(fromSS)
	if !slices.Equal(fromSS, want) {
		t.Errorf("the shipped table cites %s for %v, want exactly the clause's %v", tag, fromSS, want)
	}
	t.Logf("shipped: %d keywords from %s of %d — %s", len(fromSS), tag, len(shipped.Arms), strings.Join(fromSS, " "))
}
