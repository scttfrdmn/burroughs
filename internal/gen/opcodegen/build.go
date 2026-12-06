package opcodegen

import (
	"fmt"
	"os"
	"strings"

	"github.com/scttfrdmn/burroughs/internal/gen"
	"github.com/scttfrdmn/burroughs/internal/testenv"
)

// decodePinSuffix is the subpath every reference pin spells its decoder with. A pin that
// licenses no such file contributes no opcodes and is skipped — which is how a future pin
// whose authority is a lexer or a corpus stays out of this table without naming itself here.
const decodePinSuffix = "interpreter/binary/decode.ml"

// DecodeMLFor returns the pin's licensed decoder, derived from the pin's own file list rather
// than from a path spelled here. Same argument as keywordgen.LexerFor's: `refPins` already
// holds every licensed path, and a second-place spelling is a claim that can drift.
func DecodeMLFor(pin testenv.RefPin) (string, bool) {
	for p := range pin.Floors {
		if strings.HasSuffix(p, decodePinSuffix) {
			return p, true
		}
	}
	return "", false
}

// clause is what one consulted pin is consulted *for*: a single prefix region and the
// citation licensing it.
type clause struct {
	region byte
	// arms narrows the clause to named codes within region — Overlay.Arms, and the only way a
	// pin can be consulted for single-byte opcodes, region 0x00 being the base's.
	arms []uint32
	cite string
	// held, when set, is why this clause is declared and not yet composed, naming the slice
	// that composes it. A held clause is extracted and checked on every build — pinSources
	// returns it, and BuildWithHeld composes it over the real base — so what is held back is the
	// *shipped table's* change, never the clause's verification. The control that grafted the one
	// held clause was previously cited here as TestHeldClausesComposeOverTheRealPins, and became
	// TestTheStackSwitchingClauseShipsAtFullWidth when D1 released it; a later held clause needs
	// its own.
	//
	// It was built for the stack-switching pin (H1 of the v0.19.0 plan, #1518), whose clause
	// composed cleanly and would have shipped three arms with the wrong width, and D1 (#1525, ADR
	// 0163) released it. No clause is held now; the field and its agreement check with
	// testenv.RefPin.Held stay for the next pin that arrives ahead of its decoder, and
	// BuildWithHeld refuses as vacuous until one does.
	held string
}

// consultedClauses is the licence, keyed by the pin's `Dest` — one entry per proposal pin
// whose decoder this table reads a region from.
//
// **Keyed by Dest and not by index or name**, because the identity that has to be stable is
// the checkout directory: `refPins` may be reordered or renamed, and both pins license a file
// called `interpreter/binary/decode.ml`, so `Dest` is the only field that already carries the
// job of telling the two decode.ml authorities apart (`refFloors`' construction panics if it
// does not).
//
// The base pin has no entry: it is not consulted for a clause, it *is* the grammar. Every
// other pin licensing a decoder must have one, checked below — a pin arriving with a decoder
// and no declared region is an error rather than a skip, since a skip is how an authority
// joins the tree and contributes nothing while looking consulted.
var consultedClauses = map[string]clause{
	"third_party/spec-threads/": {
		region: 0xfe,
		cite: "testenv.ThreadsRefDecodeML — \"the limits flags' shared bit, the shared-table " +
			"refusal, and the 0xfe region\"; contract §9 G-2",
	},
	// Seven single-byte arms of region 0x00, by name: the whole-region clause cannot say this,
	// since the region is the core pin's (Overlay.Arms). The codes are the proposal's opcode table
	// (spec-stack-switching/proposals/stack-switching/Explainer.md:1185-1195).
	"third_party/spec-stack-switching/": {
		region: 0x00,
		arms:   []uint32{0xe0, 0xe1, 0xe2, 0xe3, 0xe4, 0xe5, 0xe6},
		cite: "testenv.StackSwitchingRefDecodeML — \"the 0xe0-0xe6 arms and `on_clause`\"; " +
			"contract §9 G-2; ADR 0007's 2026-12-05 amendment",
		// **Held until D1 (#1525, ADR 0163), for the laneidx16 defect found again by printing what
		// the extractor returned.** `resume`, `resume_throw` and `resume_throw_ref` each read a
		// handler vector, `vec on_clause s` (spec-stack-switching/binary/decode.ml:638, :643, :647),
		// and that reader was outside the closed vocabulary, so the three arms extracted as [idx],
		// [idx idx] and [idx], a whole immediate short. Shipped so, the decoder would have read a
		// `resume` and treated its handler count as the next opcode. D1 released the hold with the
		// two things it waited for: ImmOnClauseVec in the vocabulary, with its reader and side table
		// in internal/binary, and the seven gatemap rows, without which a gate-off decoder would
		// accept the arms (#48's defect). TestTheStackSwitchingClauseShipsAtFullWidth pins the
		// widths the shipped table now carries.
	},
}

// BuildFromPins composes the opcode table over the pin set, in the order refPins declares.
//
// The first pin is the base and every later one is an overlay consulted for a single clause;
// see Overlay for why the clause is declared rather than discovered, and keywordgen's
// BuildFromPins for why a generator and its drift check must call one function rather than
// each composing the table their own way.
func BuildFromPins() (*Table, error) {
	base, overlays, _, err := pinSources()
	if err != nil {
		return nil, err
	}
	return Compose(base, overlays...)
}

// BuildWithHeld is BuildFromPins with every held clause (clause.held) composed after the shipped
// ones: the table the held slices will ship, built today so that the clauses are checked today.
//
// Exported for opgen, whose join over a held pin needs the opcodes that pin's constructors encode
// to. **No generator command calls it**, and that is the hold: the committed table is
// BuildFromPins', and this is what a control composes to prove the held clauses still compose.
func BuildWithHeld() (*Table, error) {
	base, overlays, held, err := pinSources()
	if err != nil {
		return nil, err
	}
	if len(held) == 0 {
		return nil, fmt.Errorf("%w: no clause is held, so a held build is the shipped build and a "+
			"control comparing the two compares a table with itself", ErrCompose)
	}
	return Compose(base, append(overlays, held...)...)
}

// pinSources is everything BuildFromPins does except the composition: the base pin's table,
// and one overlay per later pin whose clause licenses a region.
//
// # Why this is a separate function
//
// So that a control can run the *real* overlay set over a mutated base. Two of
// TestVacuityIsCaughtByTheNamedMechanism's cases name a mechanism that only runs on the
// composed table (checkFloorDomain), and BuildFromPins reads its sources from disk — mutating
// a vendored file to exercise a control is a control that edits its own authority. The
// alternative was for the test to rebuild the overlay list itself, which is the shape where a
// control exercises a copy of the path and reports on the path
// ([controls.md](../../../docs/laws/controls.md)): the copy cannot drift into disagreement with
// the original, because there would no longer be an original.
//
// **Held clauses come back separately** (clause.held), extracted from their pin exactly as a
// composed one is, so the only difference between a held clause and a shipped one is which slice
// BuildFromPins hands to Compose. A held clause that stopped extracting — a moved file, an arm
// renamed upstream — fails here on every build, not on the day it is released.
func pinSources() (base *Table, overlays, held []Overlay, err error) {
	seen := 0
	for _, pin := range testenv.RefPins() {
		path, ok := DecodeMLFor(pin)
		if !ok {
			continue
		}
		tab, sha, err := extractPin(pin, path)
		if err != nil {
			return nil, nil, nil, err
		}
		seen++
		if base == nil {
			base = tab
			continue
		}
		cl, licensed := consultedClauses[pin.Dest]
		if !licensed {
			return nil, nil, nil, fmt.Errorf("%w: pin %s licenses a %s and has no entry in consultedClauses — "+
				"an authority in the tree that contributes nothing reads as one that was consulted; "+
				"declare the region and its citation, or drop the file from the pin's licence",
				ErrCompose, pin.Dest, decodePinSuffix)
		}
		// The clause and the pin must agree on whether it is held: testenv.RefPin.Held is what the
		// controls outside the generators read, so a clause released here while the pin still says
		// held would leave them exempting a pin a shipped table now reads.
		if (cl.held != "") != (pin.Held != "") {
			return nil, nil, nil, fmt.Errorf("%w: pin %s is held=%t in refPins and its clause here is "+
				"held=%t — release or hold both, in the same change", ErrCompose, pin.Dest,
				pin.Held != "", cl.held != "")
		}
		ov := Overlay{
			Name:   strings.TrimSuffix(strings.TrimPrefix(pin.Dest, "third_party/"), "/"),
			Path:   path,
			SHA:    sha,
			Region: cl.region,
			Arms:   cl.arms,
			Clause: cl.cite,
			Table:  tab,
		}
		if cl.held != "" {
			held = append(held, ov)
			continue
		}
		overlays = append(overlays, ov)
	}

	// A floor on the *pin set*, for keywordgen's reason: Compose catches an overlay that
	// contributes nothing and checkFloors catches an extraction that reads nothing, but
	// neither can see a pin set that never offered the overlay. A `refPins` whose threads
	// entry lost its decoder licence would emit a four-region table and drift-check clean
	// against a file regenerated the same way. Counted over *composed* overlays, so a held
	// pin cannot stand in for the threads pin it does not replace.
	if seen-len(held) < 2 {
		return nil, nil, nil, fmt.Errorf("%w: only %d pin licenses a composed %s, want >=2 (core and "+
			"threads); a table built from one authority omits a tracked proposal's region and reads as "+
			"complete", ErrVacuous, seen-len(held), decodePinSuffix)
	}
	return base, overlays, held, nil
}

// extractPin reads one pin's decoder at that pin's own revision.
//
// The revision comes from the pin's `Script`, which is what gen.go's note about the deleted
// `PinnedThreadsRefRev` prescribed. The path stays repo-relative for the emitted header while
// the read is resolved from the root, so the generator (run from the root) and the drift check
// (run from the package directory) stamp one provenance rather than two.
func extractPin(pin testenv.RefPin, path string) (*Table, string, error) {
	script, err := gen.FromRoot(pin.Script)
	if err != nil {
		return nil, "", err
	}
	sha, err := gen.PinnedRev(script)
	if err != nil {
		return nil, "", err
	}
	abs, err := gen.FromRoot(path)
	if err != nil {
		return nil, "", err
	}
	src, err := os.ReadFile(abs)
	if err != nil {
		return nil, "", fmt.Errorf("%w (run: make %s)", err, pin.Target)
	}
	tab, err := Extract(string(src), sha)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", path, err)
	}
	// Stamped here rather than inside Extract, which is handed a string: the reader is the
	// only party that knows which of the two decode.ml files it opened. Through StampPath, so
	// the arms carry it too — see Arm.Path.
	tab.StampPath(path)
	return tab, sha, nil
}
