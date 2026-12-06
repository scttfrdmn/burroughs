package opcodegen

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/testenv"
)

// stackSwitchingClause returns the stack-switching pin's overlay from the real pin set, the base,
// and every other composed overlay — the shipped composition with that one clause left out.
//
// Read through pinSources, never assembled here, so the overlay a case below mutates is the one
// BuildFromPins composes — a control building its own would exercise a copy of the path. Until D1
// (#1525) it came from pinSources' held result; the clause ships now, so it comes from the
// composed one, and the shipped composition minus it is the base the named-arm cases graft onto.
func stackSwitchingClause(tb testing.TB) (base *Table, others []Overlay, ss Overlay) {
	tb.Helper()
	requireEveryPinFetched(tb)
	base, overlays, held, err := pinSources()
	if err != nil {
		tb.Fatalf("pinSources: %v", err)
	}
	if len(held) != 0 {
		tb.Fatalf("pinSources held %d clause(s); none is held since D1 (#1525), and a held clause "+
			"is a table change this witness does not know about", len(held))
	}
	found := false
	for _, ov := range overlays {
		if ov.Path == testenv.StackSwitchingRefDecodeML {
			ss, found = ov, true
			continue
		}
		others = append(others, ov)
	}
	if !found {
		tb.Fatalf("pinSources composed %d overlay(s) and none reads %s — the stack-switching clause "+
			"is held again or not declared at all, and a named-arm case over neither exercises nothing",
			len(overlays), testenv.StackSwitchingRefDecodeML)
	}
	return base, others, ss
}

// TestNamedArmClauseRefusesACollisionAndGraftsWhatTheBaseLacks is the named-arm clause's
// witness (Overlay.Arms), over the real stack-switching decoder.
//
// The real file rather than a synthetic one because the property being guarded is a fact about
// *this* overlay: its decoder is a newer core's, so every core arm is in it, and a collision is
// therefore one wrong code away rather than a contrived case. Each refusal names the mechanism
// it expects by message, since every arm of graftArms returns ErrCompose and `errors.Is` alone
// cannot tell a test which one fired.
func TestNamedArmClauseRefusesACollisionAndGraftsWhatTheBaseLacks(t *testing.T) {
	base, overlays, ss := stackSwitchingClause(t)

	// A base illegal arm the overlay also has, found rather than typed: `illegal` is the
	// authority's own answer for a byte, so a graft over it is the collision that looks least
	// like one.
	var illegal uint32
	found := false
	theirs := map[uint32]bool{}
	for _, a := range ss.Table.Arms {
		if a.Prefix == 0x00 {
			theirs[a.Code] = true
		}
	}
	for _, a := range base.Arms {
		if a.Prefix == 0x00 && a.Illegal && theirs[a.Code] {
			illegal, found = a.Code, true
			break
		}
	}
	if !found {
		t.Fatal("no single-byte arm is illegal in the base and present in the overlay, so the " +
			"illegal-collision case below would be asserting about a byte nobody answers for")
	}

	refusals := []struct {
		name    string
		region  byte
		arms    []uint32
		threads bool // compose the threads overlay first, so region 0xfe exists
		want    string
	}{
		{"an arm the base has (i32.add)", 0x00, []uint32{0x6a}, true, "which the base already has (i32_add"},
		{"an arm the base names illegal", 0x00, []uint32{illegal}, true, "an explicit `illegal` arm"},
		{"one colliding arm among six that would graft", 0x00, []uint32{0xe0, 0xe1, 0xe2, 0x6a}, true, "which the base already has"},
		{"an arm the overlay does not have", 0x00, []uint32{0xe7}, true, "does not have"},
		{"an arm named twice", 0x00, []uint32{0xe0, 0xe0}, true, "twice"},
		{"arms of a region the base does not declare", 0xfe, []uint32{0x00}, false, "which the base does not declare"},
	}
	for _, c := range refusals {
		t.Run(c.name, func(t *testing.T) {
			ov := ss
			ov.Region, ov.Arms = c.region, c.arms
			var with []Overlay
			if c.threads {
				with = append(with, overlays...)
			}
			got, err := Compose(base, append(with, ov)...)
			if err == nil {
				t.Fatalf("Compose accepted the clause %#02x/%x and returned %d arms — a named-arm "+
					"clause that grafts over a base arm is two authorities answering for one byte",
					c.region, c.arms, len(got.Arms))
			}
			if !errors.Is(err, ErrCompose) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("refused by the wrong mechanism: want ErrCompose containing %q, got %v", c.want, err)
			}
		})
	}

	// And the clause as declared grafts, which is what makes the refusals above a property of the
	// collision rather than of the clause shape: the same overlay, the same base, seven codes the
	// base lacks. `without` is the shipped composition minus this clause.
	without, err := Compose(base, overlays...)
	if err != nil {
		t.Fatalf("Compose (without the clause): %v", err)
	}
	composed, err := Compose(base, append(slices.Clone(overlays), ss)...)
	if err != nil {
		t.Fatalf("Compose with the declared clause %x: %v", ss.Arms, err)
	}
	if got, want := len(composed.Arms)-len(without.Arms), len(ss.Arms); got != want {
		t.Fatalf("the clause grafted %d arms, want %d (one per named code)", got, want)
	}
	for _, code := range ss.Arms {
		i := slices.IndexFunc(composed.Arms, func(a Arm) bool { return a.Prefix == 0x00 && a.Code == code })
		if i < 0 {
			t.Errorf("arm 0x00/%#x is named and absent from the composition", code)
			continue
		}
		if a := composed.Arms[i]; a.Path != ss.Path {
			t.Errorf("arm 0x00/%#x was grafted with Path %q, want %q — a grafted row citing the "+
				"region's authority rather than its own is grave #529's half-citation", code, a.Path, ss.Path)
		}
	}
	// A named-arm clause does not move its region: region 0x00's authority is still the core pin,
	// so the emitted regionAuthority is unchanged and only the grafted rows carry a refPath.
	if got, want := composed.Authority(), without.Authority(); !mapsEqual(got, want) {
		t.Errorf("the named-arm clause moved a region's authority: %v, without it %v", got, want)
	}
}

// TestTheStackSwitchingClauseShipsAtFullWidth is the release's control (ADR 0163 (f)): the
// shipped table carries the seven arms, each extracted at the width its source text reads, and
// the three that read a handler vector end in ImmOnClauseVec.
//
// # Why the widths are pinned rather than left to the agreement tests
//
// Until D1 (#1525) this was the hold's control, and it pinned the *short* reading — 0xe3-0xe5
// extracting one immediate fewer than their source reads, because `vec on_clause s` was outside
// the vocabulary. That reading is what the hold existed for, so its reversal is asserted here
// arm by arm: a vocabulary regression that dropped the reader again would make these three arms
// extract short with the drift check still green, since it compares a table with a table
// regenerated the same way.
func TestTheStackSwitchingClauseShipsAtFullWidth(t *testing.T) {
	_, _, ss := stackSwitchingClause(t)

	shipped, err := BuildFromPins()
	if err != nil {
		t.Fatalf("BuildFromPins: %v", err)
	}
	if _, herr := BuildWithHeld(); !errors.Is(herr, ErrCompose) || !strings.Contains(herr.Error(), "no clause is held") {
		t.Errorf("BuildWithHeld with nothing held returned %v, want ErrCompose naming that no clause "+
			"is held: a held build equal to the shipped one compares a table with itself", herr)
	}

	wantMnemonic := map[uint32]string{
		0xe0: "cont_new", 0xe1: "cont_bind", 0xe2: "suspend", 0xe3: "resume",
		0xe4: "resume_throw", 0xe5: "resume_throw_ref", 0xe6: "switch",
	}
	wantImms := map[uint32][]Imm{
		0xe0: {ImmIdx}, 0xe1: {ImmIdx, ImmIdx}, 0xe2: {ImmIdx},
		0xe3: {ImmIdx, ImmOnClauseVec}, 0xe4: {ImmIdx, ImmIdx, ImmOnClauseVec},
		0xe5: {ImmIdx, ImmOnClauseVec}, 0xe6: {ImmIdx, ImmIdx},
	}
	lines := strings.Split(testenv.RequireSpecRef(t, ss.Path), "\n")
	got := 0
	for _, a := range shipped.Arms {
		want, named := wantImms[a.Code]
		if a.Prefix != 0x00 || !named {
			continue
		}
		got++
		// The arm's own span: its head line through the line before the next arm head. A fixed
		// window was the first draft, and it charged 0xe3's handler vector to 0xe2, a one-line arm
		// sitting directly above it — a citation resolving to the neighbour.
		span := []string{lines[a.Line-1]}
		for i := a.Line; i < len(lines) && !reArmHead.MatchString(lines[i]) && strings.TrimSpace(lines[i]) != ""; i++ {
			span = append(span, lines[i])
		}
		readsHandlers := strings.Contains(strings.Join(span, " "), "vec on_clause s")
		t.Logf("shipped 0x00/%#x %-16s imms=%v line=%d reads `vec on_clause s`=%v",
			a.Code, a.Mnemonic, a.Imms, a.Line, readsHandlers)
		if a.Path != ss.Path {
			t.Errorf("0x00/%#x ships citing %q, want %q", a.Code, a.Path, ss.Path)
		}
		if a.Mnemonic != wantMnemonic[a.Code] {
			t.Errorf("0x00/%#x extracted as %q, want %q", a.Code, a.Mnemonic, wantMnemonic[a.Code])
		}
		if !slices.Equal(a.Imms, want) {
			t.Errorf("0x00/%#x ships %v, pinned %v", a.Code, a.Imms, want)
		}
		endsInHandlers := len(a.Imms) > 0 && a.Imms[len(a.Imms)-1] == ImmOnClauseVec
		if readsHandlers != endsInHandlers {
			t.Errorf("0x00/%#x: its source reads the handler vector = %v, its shipped immediates end "+
				"in one = %v — a handler vector the table does not carry is every later byte shifted",
				a.Code, readsHandlers, endsInHandlers)
		}
	}
	if got != len(ss.Arms) {
		t.Fatalf("the shipped table carries %d of the clause's %d arms", got, len(ss.Arms))
	}

	// The emitted header states the narrower licence, so a reader of the file cannot take the pin
	// to have been consulted for region 0x00.
	src, err := shipped.Emit()
	if err != nil {
		t.Fatalf("Emit: %v", err)
	}
	if !strings.Contains(src, "//   arms        0xe0 0xe1 0xe2 0xe3 0xe4 0xe5 0xe6\n") {
		t.Errorf("the shipped table's header does not name the clause's arms; a header reading " +
			"`region 0x00  spec-stack-switching` alone claims the whole single-byte space")
	}
}

func mapsEqual(a, b map[byte]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
