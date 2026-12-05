package memarggen

import (
	"strings"
	"testing"
)

// TestUnconsultedPinsWouldContributeNothing checks `unconsulted`'s declarations by measurement: each
// declared pin's lexer is composed after the consulted ones anyway, and must contribute zero rows.
//
// A declaration that a pin has no alignment clause is a negative claim, and a negative claim has no
// target for a sweep to resolve. This gives it one. The day the stack-switching proposal (or a newer
// core it carries) adds a memory instruction, the pin contributes a row, this fails, and the entry's
// reason is shown to be false by the instrument rather than by a reader who happened to look.
func TestUnconsultedPinsWouldContributeNothing(t *testing.T) {
	requireRef(t)
	auths, skipped, err := pinAuthorities()
	if err != nil {
		t.Fatalf("pinAuthorities: %v", err)
	}
	if len(skipped) != len(unconsulted) {
		t.Fatalf("%d pin(s) were read as unconsulted, and %d are declared — a declaration for a pin "+
			"the set no longer offers is a reason about nothing", len(skipped), len(unconsulted))
	}
	for _, s := range skipped {
		tab, err := composeRows(append(append([]Authority{}, auths...), s))
		if err != nil {
			t.Fatalf("composeRows with %s: %v", s.LexerPath, err)
		}
		last := tab.Sources[len(tab.Sources)-1]
		if last.LexerPath != s.LexerPath {
			t.Fatalf("the last source is %s, want the unconsulted %s", last.LexerPath, s.LexerPath)
		}
		t.Logf("%s, composed anyway: contributes %d alignment row(s) over the consulted pins' %d",
			s.LexerPath, last.Total, len(tab.Rows)-last.Total)
		if last.Total != 0 {
			t.Errorf("%s is declared unconsulted (%q) and would contribute %d row(s) %v — the "+
				"declaration is false, and a table that skips it is short by exactly those rows",
				s.LexerPath, unconsultedReason(s.LexerPath), last.Total, last.Kinds())
		}
	}
}

func unconsultedReason(lexer string) string {
	for dest, why := range unconsulted {
		if strings.HasPrefix(lexer, dest) {
			return why
		}
	}
	return ""
}
