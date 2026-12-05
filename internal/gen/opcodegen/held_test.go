package opcodegen

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/testenv"
)

// heldStackSwitching returns the stack-switching pin's held overlay from the real pin set, and
// the shipped composition it is held back from.
//
// Read through pinSources, never assembled here, so the overlay a case below mutates is the one
// BuildWithHeld composes — a control building its own would exercise a copy of the path.
func heldStackSwitching(tb testing.TB) (base *Table, overlays []Overlay, ss Overlay) {
	tb.Helper()
	requireEveryPinFetched(tb)
	base, overlays, held, err := pinSources()
	if err != nil {
		tb.Fatalf("pinSources: %v", err)
	}
	for _, ov := range held {
		if ov.Path == testenv.StackSwitchingRefDecodeML {
			return base, overlays, ov
		}
	}
	tb.Fatalf("pinSources held %d clause(s) and none reads %s — the stack-switching clause is "+
		"either composed into the shipped table already or not declared at all, and a named-arm "+
		"case over neither exercises nothing", len(held), testenv.StackSwitchingRefDecodeML)
	return nil, nil, Overlay{}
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
	base, overlays, ss := heldStackSwitching(t)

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
	// base lacks.
	shipped, err := Compose(base, overlays...)
	if err != nil {
		t.Fatalf("Compose (shipped): %v", err)
	}
	composed, err := Compose(base, append(slices.Clone(overlays), ss)...)
	if err != nil {
		t.Fatalf("Compose with the declared clause %x: %v", ss.Arms, err)
	}
	if got, want := len(composed.Arms)-len(shipped.Arms), len(ss.Arms); got != want {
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
	if got, want := composed.Authority(), shipped.Authority(); !mapsEqual(got, want) {
		t.Errorf("the named-arm clause moved a region's authority: %v, shipped %v", got, want)
	}
}

// TestHeldClausesComposeOverTheRealPins is the hold's control: every held clause composes today,
// the shipped table carries none of it, and the reason the stack-switching clause is held is
// pinned as the reading it is.
//
// # Why the reason is asserted rather than left in a comment
//
// `clause.held` says the clause is held because three of its arms extract a whole immediate
// short. That is a measurement, and a measurement in a comment is true until the day it is not,
// with nothing to say so. Asserted, the day D1 (#1525) adds the handler-vector reader to the
// vocabulary this test fails, naming the arms whose width moved — which is the signal that the
// clause can stop being held, delivered by the instrument rather than remembered by an author.
func TestHeldClausesComposeOverTheRealPins(t *testing.T) {
	_, _, ss := heldStackSwitching(t)

	shipped, err := BuildFromPins()
	if err != nil {
		t.Fatalf("BuildFromPins: %v", err)
	}
	held, err := BuildWithHeld()
	if err != nil {
		t.Fatalf("BuildWithHeld: %v — a held clause that no longer composes is broken now, not on "+
			"the day it is released", err)
	}

	key := func(a Arm) [2]uint32 { return [2]uint32{uint32(a.Prefix), a.Code} }
	inShipped := map[[2]uint32]bool{}
	for _, a := range shipped.Arms {
		inShipped[key(a)] = true
	}
	var grafted []Arm
	for _, a := range held.Arms {
		if !inShipped[key(a)] {
			grafted = append(grafted, a)
		}
	}
	for _, code := range ss.Arms {
		if inShipped[[2]uint32{0x00, code}] {
			t.Errorf("the shipped table already has 0x00/%#x, which the stack-switching clause holds: "+
				"the hold is not holding, and the committed table carries an arm with no gatemap row", code)
		}
	}
	if len(grafted) != len(ss.Arms) {
		t.Fatalf("the held build adds %d arms over the shipped one, want %d — a held composition "+
			"that differs from the shipped one by anything but the held clauses is a second "+
			"implementation of the composition", len(grafted), len(ss.Arms))
	}

	// The reading, printed and then pinned. Every arm's immediates as the extractor returned them,
	// beside whether its source text reads the handler vector the vocabulary does not have.
	lines := strings.Split(testenv.RequireSpecRef(t, ss.Path), "\n")
	wantMnemonic := map[uint32]string{
		0xe0: "cont_new", 0xe1: "cont_bind", 0xe2: "suspend", 0xe3: "resume",
		0xe4: "resume_throw", 0xe5: "resume_throw_ref", 0xe6: "switch",
	}
	// What each arm reads *before* its handler vector, and the extractor's whole answer today.
	wantShort := map[uint32][]Imm{
		0xe3: {ImmIdx}, 0xe4: {ImmIdx, ImmIdx}, 0xe5: {ImmIdx},
	}
	for _, a := range grafted {
		// The arm's own span: its head line through the line before the next arm head. A fixed
		// window was the first draft, and it charged 0xe3's handler vector to 0xe2, a one-line arm
		// sitting directly above it — a citation resolving to the neighbour.
		span := []string{lines[a.Line-1]}
		for i := a.Line; i < len(lines) && !reArmHead.MatchString(lines[i]) && strings.TrimSpace(lines[i]) != ""; i++ {
			span = append(span, lines[i])
		}
		readsHandlers := strings.Contains(strings.Join(span, " "), "vec on_clause s")
		t.Logf("held 0x00/%#x %-16s imms=%v line=%d reads `vec on_clause s`=%v",
			a.Code, a.Mnemonic, a.Imms, a.Line, readsHandlers)
		if a.Mnemonic != wantMnemonic[a.Code] {
			t.Errorf("0x00/%#x extracted as %q, want %q", a.Code, a.Mnemonic, wantMnemonic[a.Code])
		}
		short, isShort := wantShort[a.Code]
		if readsHandlers != isShort {
			t.Errorf("0x00/%#x: reads the handler vector = %v, pinned %v — the arms that read one "+
				"moved upstream, and clause.held's reason names three that may no longer be the three",
				a.Code, readsHandlers, isShort)
		}
		if isShort && !slices.Equal(a.Imms, short) {
			t.Errorf("0x00/%#x now extracts %v, pinned %v (everything *before* its handler vector). "+
				"If the vocabulary has gained the handler-vector reader, this is the change clause.held "+
				"was waiting for: re-pin this arm with the reader in it, and the clause's hold is D1's "+
				"to release with the gatemap rows", a.Code, a.Imms, short)
		}
	}

	// The emitted header states the narrower licence, so a reader of the file cannot take the pin
	// to have been consulted for region 0x00. Emitted from the held table because the shipped one
	// has no named-arm clause to state.
	src, err := held.Emit()
	if err != nil {
		t.Fatalf("Emit (held): %v", err)
	}
	if !strings.Contains(src, "//   arms        0xe0 0xe1 0xe2 0xe3 0xe4 0xe5 0xe6\n") {
		t.Errorf("the held table's header does not name the clause's arms; a header reading " +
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
