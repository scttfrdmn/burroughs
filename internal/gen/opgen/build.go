package opgen

import (
	"fmt"
	"os"
	"strings"

	"github.com/scttfrdmn/burroughs/internal/gen"
	"github.com/scttfrdmn/burroughs/internal/gen/keywordgen"
	"github.com/scttfrdmn/burroughs/internal/gen/opcodegen"
	"github.com/scttfrdmn/burroughs/internal/testenv"
)

// parserPinSuffix is the subpath every reference pin spells its text parser with, and it is a
// suffix rather than a path for keywordgen.LexerFor's reason: `refPins` already holds every
// licensed path, so a second-place spelling is the claim gen.FromRoot exists to stop anyone
// making. A pin licensing no such file contributes no constructors and is skipped.
const parserPinSuffix = "interpreter/text/parser.mly"

// ParserFor returns the pin's licensed text parser. The lexer's counterpart is
// keywordgen.LexerFor, used rather than re-derived: one suffix, one owner.
func ParserFor(pin testenv.RefPin) (string, bool) {
	for p := range pin.Floors {
		if strings.HasSuffix(p, parserPinSuffix) {
			return p, true
		}
	}
	return "", false
}

// BuildFromPins composes the join over the pin set, in the order refPins declares.
//
// # One function, because a generator and its drift check are one fact
//
// keywordgen.BuildFromPins states it: if the command composes two pins and the control extracts
// one, the control fails against a table that is correct. That already happened once in this
// tree, and the reason it is restated here rather than cited alone is that this generator has
// *three* composed inputs — the opcode table, the keyword table, and its own authorities — so
// there are three ways for a second composition site to disagree with this one.
//
// # The two predecessors are asked for their composed tables, not their base ones
//
// `opcodegen.BuildFromPins` and `keywordgen.BuildFromPins`, not `Extract`. This matters in
// opposite directions for the two: a keyword table missing the threads pin's mnemonics leaves
// 66 rows unjoinable and the *join* silently smaller, while an opcode table missing the 0xfe
// region leaves those same mnemonics resolving to constructors the table does not hold — which
// is ErrUnrecognized, a loud failure. So the quiet half is the keyword side, and it is the half
// the per-authority contribution check in ExtractFrom is aimed at.
func BuildFromPins() (*Table, error) {
	ot, err := opcodegen.BuildFromPins()
	if err != nil {
		return nil, err
	}
	kt, err := keywordgen.BuildFromPins()
	if err != nil {
		return nil, err
	}

	auths, _, err := pinAuthorities()
	if err != nil {
		return nil, err
	}
	// A floor on the *pin set*, keywordgen's shape one generator over: ExtractFrom's own checks
	// catch an authority that reads nothing and a composition that contributes nothing, but
	// neither can see a pin set that never offered the second authority at all. A `refPins` whose
	// threads entry lost its text licence would join one authority, emit a table 67 rows short,
	// and drift-check clean against a file regenerated the same way. Counted over composed
	// authorities, so a held pin cannot stand in for the threads pin.
	if len(auths) < 2 {
		return nil, fmt.Errorf("%w: only %d pin licenses a %s and a lexer, want >=2 (core and "+
			"threads); a join over one authority omits a tracked proposal's constructors and reads "+
			"as complete", ErrVacuous, len(auths), parserPinSuffix)
	}
	return ExtractFrom(auths, KeywordsOf(kt), OpsOf(ot))
}

// clause is what one proposal pin's text sources are consulted for in the join.
type clause struct {
	// constructors names them (Authority.Constructors). Nil is the first-wins merge, the threads
	// pin's clause: its baseline is older than core's, so everything it names that core does not
	// is its own.
	constructors []string
	// held is opcodegen's clause.held, one generator over: why the clause is declared and not
	// composed into the shipped table, naming the slice that composes it.
	held string
}

// consultedClauses is the licence per proposal pin, keyed by `Dest` (opcodegen's reason). Every
// pin after the base must have an entry, for keywordgen's: a pin read by a rule nobody chose for it
// is the wholesale read.
var consultedClauses = map[string]clause{
	"third_party/spec-threads/": {},
	// The seven instructions, all named by parser.mly's grammar at f0b43ef and none by its lexer's
	// payloads — the kinds CONT_NEW … SWITCH are new there, and every other kind it names, it names
	// with core's constructor.
	"third_party/spec-stack-switching/": {
		constructors: []string{
			"cont_new", "cont_bind", "suspend", "resume", "resume_throw", "resume_throw_ref", "switch",
		},
		held: "D1 (#1525): the join's opcode and keyword halves are held in opcodegen and keywordgen",
	},
}

// buildWithHeld is BuildFromPins with every held clause applied, over opcodegen's and keywordgen's
// own held builds — the join the held slices will ship, built today so the clauses are checked
// today. Not called by the generator command; the committed table is BuildFromPins'.
func buildWithHeld() (*Table, error) {
	ot, err := opcodegen.BuildWithHeld()
	if err != nil {
		return nil, err
	}
	kt, err := keywordgen.BuildWithHeld()
	if err != nil {
		return nil, err
	}
	auths, held, err := pinAuthorities()
	if err != nil {
		return nil, err
	}
	if len(held) == 0 {
		return nil, fmt.Errorf("%w: no clause is held, so a held build is the shipped build",
			ErrVacuous)
	}
	return ExtractFrom(append(auths, held...), KeywordsOf(kt), OpsOf(ot))
}

// pinAuthorities reads each pin's text sources at that pin's own revision, in declaration order.
//
// **Both files or neither, and a pin holding one is an error rather than a skip.** The partition
// check is over a pin's two files together — a kind named by its grammar and a keyword named by
// its lexer are the two halves 0014's premise is about — so a pin whose parser was read and whose
// lexer was not would have its grammar constructors composed against another pin's payloads, and
// the "overlap 0" premise would be checked across revisions. A skip is also how an authority
// joins the tree and contributes nothing while looking consulted (opcodegen's consultedClauses
// makes the same call for the same reason).
//
// Held clauses come back as the second result, read exactly as composed ones are (opcodegen's
// pinSources makes the same split for the same reason).
func pinAuthorities() (out, held []Authority, err error) {
	for _, pin := range testenv.RefPins() {
		mly, hasMLY := ParserFor(pin)
		lex, hasLex := keywordgen.LexerFor(pin)
		switch {
		case !hasMLY && !hasLex:
			continue
		case hasMLY != hasLex:
			return nil, nil, fmt.Errorf("%w: pin %s licenses one of its two text sources (parser=%v, "+
				"lexer=%v); this generator's rows come from both files read at one revision, and "+
				"half a pin would have its constructors joined against another pin's payloads",
				ErrPartition, pin.Dest, hasMLY, hasLex)
		}
		// The first authority found is the base, and the base has no clause: it is the grammar.
		var cl clause
		if len(out)+len(held) > 0 {
			var licensed bool
			if cl, licensed = consultedClauses[pin.Dest]; !licensed {
				return nil, nil, fmt.Errorf("%w: pin %s licenses a %s and a lexer and has no entry in "+
					"consultedClauses — a join over an authority read by a rule nobody chose for it is "+
					"the wholesale read; declare its clause", ErrPartition, pin.Dest, parserPinSuffix)
			}
			// opcodegen.pinSources' agreement check: testenv.RefPin.Held is what the controls
			// outside the generators read.
			if (cl.held != "") != (pin.Held != "") {
				return nil, nil, fmt.Errorf("%w: pin %s is held=%t in refPins and its clause here is "+
					"held=%t — release or hold both, in the same change", ErrPartition, pin.Dest,
					pin.Held != "", cl.held != "")
			}
		}

		script, err := gen.FromRoot(pin.Script)
		if err != nil {
			return nil, nil, err
		}
		sha, err := gen.PinnedRev(script)
		if err != nil {
			return nil, nil, err
		}
		// Read from the repo root while the paths stay repo-relative for the emitted header and
		// for every row's citation: the generator runs from the root and the drift check from the
		// package directory, and a citation recording whichever spelling the caller used would
		// make one table emit two provenances (keywordgen.extractPin, verbatim reasoning).
		parser, err := readFromRoot(mly, pin.Target)
		if err != nil {
			return nil, nil, err
		}
		lexer, err := readFromRoot(lex, pin.Target)
		if err != nil {
			return nil, nil, err
		}
		a := Authority{
			ParserPath: mly, LexerPath: lex,
			Parser: parser, Lexer: lexer,
			SHA: sha, Scope: pin.Why,
			Constructors: cl.constructors,
		}
		if cl.held != "" {
			held = append(held, a)
			continue
		}
		out = append(out, a)
	}
	return out, held, nil
}

// readFromRoot reads a repo-relative path, naming the make target that fetches it on failure —
// the corpus-absence message every generator here gives, since a missing pin is machine state
// and the remedy is a fetch rather than a code change.
func readFromRoot(path, target string) (string, error) {
	abs, err := gen.FromRoot(path)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		return "", fmt.Errorf("%w (run: make %s)", err, target)
	}
	return string(b), nil
}
