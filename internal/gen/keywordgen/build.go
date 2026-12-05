package keywordgen

import (
	"fmt"
	"os"
	"strings"

	"github.com/scttfrdmn/burroughs/internal/gen"
	"github.com/scttfrdmn/burroughs/internal/testenv"
)

// lexerPinSuffix is the subpath every reference pin spells its text lexer with. A pin that
// licenses no such file contributes no keywords and is skipped — which is how a future pin
// whose authority is a decoder or a corpus stays out of this table without naming itself here.
const lexerPinSuffix = "interpreter/text/lexer.mll"

// LexerFor returns the pin's licensed text lexer, derived from the pin's own file list rather
// than from a path spelled here. `refPins` already holds every licensed path, and a
// second-place spelling is the claim gen.FromRoot exists to stop anyone making.
func LexerFor(pin testenv.RefPin) (string, bool) {
	for p := range pin.Floors {
		if strings.HasSuffix(p, lexerPinSuffix) {
			return p, true
		}
	}
	return "", false
}

// BuildFromPins composes the keyword table over the pin set, in the order refPins declares.
//
// # Why this is a function and not a loop in the command
//
// The drift control has to build the table the same way the generator does, or it compares
// the committed file against a differently-composed one and reports drift that is really a
// disagreement between two copies of the composition. That is what happened on the first
// draft: the command composed two pins, the control extracted one, and the control failed
// against a table that was correct. A generator and its drift check are *one* fact about how
// the artifact is made, so they call one function.
//
// # The order is the composition order and the first pin is the base
//
// That is a property of the declared list rather than of this loop: `RefPins` returns a fresh
// slice precisely so a caller cannot reorder the package's own list, and the core pin is
// declared first because every other pin is a proposal whose baseline predates part of core.
// Composing in the other direction deletes core clauses rather than adding proposal ones —
// see Compose for the measurements.
func BuildFromPins() (*Table, error) {
	tab, _, err := compose(false)
	return tab, err
}

// BuildWithHeld is BuildFromPins with every held clause composed after the shipped ones —
// opcodegen.BuildWithHeld, one grammar over, and exported for the same consumer: opgen's join over
// a held pin. No generator command calls it; the committed table is BuildFromPins'.
func BuildWithHeld() (*Table, error) {
	tab, held, err := compose(true)
	if err != nil {
		return nil, err
	}
	if held == 0 {
		return nil, fmt.Errorf("%w: no clause is held, so a held build is the shipped build and a "+
			"control comparing the two compares a table with itself", ErrVacuous)
	}
	return tab, nil
}

// clause is what one proposal pin's lexer is consulted for.
type clause struct {
	// keywords names the keywords this pin contributes (ComposeNamed). Nil means the difference
	// rule (Compose), which is the threads pin's clause and is right for it — see Compose.
	keywords []string
	// held, when set, is why the clause is declared and not yet composed into the shipped table,
	// naming the slice that composes it — opcodegen's clause.held, one grammar over, and checked
	// the same way: TestHeldClausesComposeOverTheRealPins composes it on every run.
	held string
}

// consultedClauses is the licence per proposal pin, keyed by the pin's `Dest` for opcodegen's
// reason: it is the field that already tells the pins' same-named files apart.
//
// **Every pin after the base must have an entry**, which is opcodegen's rule adopted here when the
// third pin arrived. While the pin set was {core, threads} the difference rule applied to whatever
// lexer a pin licensed, and that was correct for the one pin it ever met; a pin with a newer
// baseline would have been read through it without anyone choosing to. Declared, the threads
// entry says the difference rule is its clause, and a fourth pin cannot arrive composed by a rule
// written for the second.
var consultedClauses = map[string]clause{
	"third_party/spec-threads/": {},
	// The 13 keywords the pin's lexer adds at f0b43ef, every one the proposal's: the two heap
	// types and their abbreviations, the seven instructions, the handler clause's `on`, and the
	// script command `assert_suspension`.
	"third_party/spec-stack-switching/": {
		keywords: []string{
			"assert_suspension", "cont", "cont.bind", "cont.new", "contref", "nocont",
			"nullcontref", "on", "resume", "resume_throw", "resume_throw_ref", "suspend", "switch",
		},
		// The text half ships with the decode half, for the decode half's reason one layer up:
		// opcodegen holds 0xe0-0xe6 until D1, and these keywords lexing with no parser shape and no
		// opcode behind them would change what the reader says about a module rather than what it
		// can read — `unknown operator resume` becoming some later refusal, with nothing gained.
		held: "D1 (#1525): the seven instructions' opcodes are held in opcodegen, and the text " +
			"shapes for `cont` types and handler clauses are D1's",
	},
}

// compose builds the table over the pin set, with the held clauses applied after the shipped
// ones when withHeld is set, and returns how many held clauses it applied.
//
// One function for both, so the held composition a control runs is the shipped composition plus
// the held clauses and nothing else — a separately written loop would be the control exercising a
// copy of the path ([controls.md](../../../docs/laws/controls.md)).
func compose(withHeld bool) (*Table, int, error) {
	var (
		tab    *Table
		seen   int
		held   int
		parked []func(*Table) (*Table, error)
	)
	for _, pin := range testenv.RefPins() {
		path, ok := LexerFor(pin)
		if !ok {
			continue
		}
		next, meta, err := extractPin(pin, path)
		if err != nil {
			return nil, 0, err
		}
		if tab == nil {
			seen++
			tab = next.WithSource(meta)
			continue
		}
		cl, licensed := consultedClauses[pin.Dest]
		if !licensed {
			return nil, 0, fmt.Errorf("%w: pin %s licenses a %s and has no entry in consultedClauses "+
				"— a lexer composed by a rule nobody chose for it is the wholesale read; declare its "+
				"clause, or drop the file from the pin's licence", ErrVacuous, pin.Dest, lexerPinSuffix)
		}
		// opcodegen.pinSources' agreement check, one generator over: testenv.RefPin.Held is what
		// the controls outside the generators read.
		if (cl.held != "") != (pin.Held != "") {
			return nil, 0, fmt.Errorf("%w: pin %s is held=%t in refPins and its clause here is "+
				"held=%t — release or hold both, in the same change", ErrVacuous, pin.Dest,
				pin.Held != "", cl.held != "")
		}
		apply := func(base *Table) (*Table, error) {
			if cl.keywords == nil {
				return Compose(base, next, meta)
			}
			return ComposeNamed(base, next, meta, cl.keywords)
		}
		if cl.held != "" {
			held++
			parked = append(parked, apply)
			continue
		}
		seen++
		if tab, err = apply(tab); err != nil {
			return nil, 0, err
		}
	}

	// A floor on the *pin set*, not on the table: Compose's own vacuity check catches an
	// overlay that contributes nothing, and checkFloor catches an extraction that reads
	// nothing, but neither can see a pin set that never offered the overlay in the first
	// place. A `refPins` whose threads entry lost its lexer licence would compose one
	// authority, emit a table 70 keywords short, and drift-check clean against a file
	// regenerated the same way — the shape this package's Floor doc is about, one level up.
	// Counted over *composed* pins, so a held pin cannot stand in for the threads pin.
	if seen < 2 {
		return nil, 0, fmt.Errorf("%w: only %d pin licenses a composed %s, want >=2 (core and "+
			"threads); a table built from one authority omits a tracked proposal's grammar and reads "+
			"as complete", ErrVacuous, seen, lexerPinSuffix)
	}
	if !withHeld {
		return tab, 0, nil
	}
	for _, apply := range parked {
		var err error
		if tab, err = apply(tab); err != nil {
			return nil, 0, err
		}
	}
	return tab, held, nil
}

// extractPin reads one pin's lexer at that pin's own revision.
//
// The revision comes from the pin's `Script`, which is what gen.go's note about the deleted
// `PinnedThreadsRefRev` prescribed: *a generator that needs the threads revision reads its
// pin's own Script and passes it to PinnedRev, which is why that function keeps a path
// parameter.* This is that caller.
func extractPin(pin testenv.RefPin, path string) (*Table, Source, error) {
	script, err := gen.FromRoot(pin.Script)
	if err != nil {
		return nil, Source{}, err
	}
	sha, err := gen.PinnedRev(script)
	if err != nil {
		return nil, Source{}, err
	}
	// Resolved from the repo root for the *read* while `path` stays repo-relative for the
	// emitted header: the generator runs from the root and the drift check runs from the
	// package directory, and a header that recorded whichever spelling the caller happened
	// to use would make the same table emit two different provenances.
	abs, err := gen.FromRoot(path)
	if err != nil {
		return nil, Source{}, err
	}
	src, err := os.ReadFile(abs)
	if err != nil {
		return nil, Source{}, fmt.Errorf("%w (run: make %s)", err, pin.Target)
	}
	tab, err := Extract(string(src), sha)
	if err != nil {
		return nil, Source{}, fmt.Errorf("%s: %w", path, err)
	}
	return tab, Source{Path: path, SHA: sha, Scope: pin.Why}, nil
}
