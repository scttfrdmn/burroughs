package memarggen

import (
	"fmt"
	"os"

	"github.com/scttfrdmn/burroughs/internal/gen"
	"github.com/scttfrdmn/burroughs/internal/gen/keywordgen"
	"github.com/scttfrdmn/burroughs/internal/testenv"
)

// BuildFromPins composes the table over the pin set, in the order refPins declares.
//
// # One function, because a generator and its drift check are one fact
//
// keywordgen.BuildFromPins states it: if the command composes two pins and the control extracts
// one, the control fails against a table that is correct. That already happened once in this tree.
// A generator and its drift check are one fact about how the artifact is made, so they call one
// function, and this is the only place that knows the table is composed at all.
//
// # The lexer path is keywordgen.LexerFor's, not a second spelling
//
// One suffix, one owner. `refPins` already holds every licensed path, and a pin licensing no text
// lexer contributes no alignments and is skipped — which is how a future pin whose authority is a
// decoder or a corpus stays out of this table without naming itself here.
func BuildFromPins() (*Table, error) {
	auths, _, err := pinAuthorities()
	if err != nil {
		return nil, err
	}
	return ExtractFrom(auths)
}

// unconsulted is every proposal pin whose lexer this table is declared *not* to read, keyed by
// `Dest`, with the reason.
//
// A declaration rather than a skip, because a skip is how an authority joins the tree and
// contributes nothing while looking consulted (opcodegen's consultedClauses). This one is checked
// the other way round: TestUnconsultedPinsWouldContributeNothing composes each entry anyway and
// requires its contribution to be zero, so the reason is a measurement that stops holding loudly.
//
// The stack-switching pin is the first entry. Its proposal adds no memory instruction, and its
// lexer, a newer core's, carries the same alignment arms as ours — so read, it would contribute
// nothing, and checkContributions would refuse the whole table, correctly, over an authority that
// has no alignment clause to be consulted for.
var unconsulted = map[string]string{
	"third_party/spec-stack-switching/": "the stack-switching proposal adds no memory instruction, " +
		"so its lexer has no alignment clause (ADR 0007's 2026-12-05 amendment)",
}

// pinAuthorities reads each pin's lexer at that pin's own revision, in declaration order.
//
// Split from BuildFromPins for the reason composeRows is split from ExtractFrom: a control cannot
// measure a count through a gate that refuses on that count, and
// TestEveryFloorIsBelowItsMeasuredCount needs the composed rows with the floors *not* applied.
//
// The pins declared unconsulted come back as the second result, read exactly as the others, so the
// control that checks the declaration reads what the composition would have read.
func pinAuthorities() (auths, skipped []Authority, err error) {
	for _, pin := range testenv.RefPins() {
		path, ok := keywordgen.LexerFor(pin)
		if !ok {
			continue
		}
		script, err := gen.FromRoot(pin.Script)
		if err != nil {
			return nil, nil, err
		}
		sha, err := gen.PinnedRev(script)
		if err != nil {
			return nil, nil, err
		}
		// Resolved from the repo root for the *read* while `path` stays repo-relative for the
		// emitted header and for every row's citation: the generator runs from the root and the
		// drift check from the package directory, and a citation recording whichever spelling the
		// caller used would make one table emit two provenances (keywordgen.extractPin, verbatim).
		abs, err := gen.FromRoot(path)
		if err != nil {
			return nil, nil, err
		}
		src, err := os.ReadFile(abs)
		if err != nil {
			return nil, nil, fmt.Errorf("%w (run: make %s)", err, pin.Target)
		}
		a := Authority{LexerPath: path, Lexer: string(src), SHA: sha, Scope: pin.Why}
		if _, skip := unconsulted[pin.Dest]; skip {
			skipped = append(skipped, a)
			continue
		}
		auths = append(auths, a)
	}

	// A floor on the *pin set*, not on the table: checkContributions catches an authority that
	// contributes nothing and checkFloors catches an extraction that reads nothing, but neither
	// can see a pin set that never offered the overlay in the first place. A `refPins` whose
	// threads entry lost its lexer licence would compose one authority, emit a table 66 rows
	// short, and drift-check clean against a file regenerated the same way. Counted over the
	// consulted pins, so an unconsulted one cannot stand in for the threads pin.
	if len(auths) < 2 {
		return nil, nil, fmt.Errorf("%w: only %d pin licenses a consulted text lexer, want >=2 (core "+
			"and threads); a table built from one authority omits a tracked proposal's alignments and "+
			"reads as complete", ErrVacuous, len(auths))
	}
	return auths, skipped, nil
}
