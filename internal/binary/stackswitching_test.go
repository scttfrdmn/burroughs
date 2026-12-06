package binary

import (
	"errors"
	"strings"
	"testing"
)

// ssImage assembles a module from a type section's entries and, when body is non-nil, one
// function of type 0 whose instructions are body (END appended). Section sizes are derived from
// the payloads, for typeSection's reason: a hand-written length tests the size mechanism instead
// of the grammar.
func ssImage(types [][]byte, body []byte) []byte {
	section := func(id byte, payload []byte) []byte {
		return append([]byte{id, byte(len(payload))}, payload...)
	}
	img := []byte{0x00, 0x61, 0x73, 0x6D, 0x01, 0x00, 0x00, 0x00}
	tp := []byte{byte(len(types))}
	for _, t := range types {
		tp = append(tp, t...)
	}
	img = append(img, section(0x01, tp)...)
	if body != nil {
		img = append(img, section(0x03, []byte{0x01, 0x00})...)
		fn := append([]byte{0x00}, body...) // no locals
		fn = append(fn, 0x0B)
		code := append([]byte{0x01, byte(len(fn))}, fn...)
		img = append(img, section(0x0A, code)...)
	}
	return img
}

// TestStackSwitchingIsRefusedByNameWithTheGateOff is ADR 0163's gate-off witness (§9 G-2): each
// construct the stack-switching gate governs decodes with every gate on, and with every gate on
// but this one is refused by an error that is ErrFeatureDisabled, names `stack switching`, and is
// neither "malformed" nor "illegal opcode".
//
// One row per construct, the seven opcodes each their own: the gate map has a row per opcode, and
// a witness that probed one would pass with six rows missing. `(ref null cont)` is the row that
// holds the gates apart (ADR 0163 (a)) — GC's prefix with GC on, refused by the heap type's gate.
//
// Neuter, pre-registered in the ADR: `enabled`'s arm for the gate returning true makes the seven
// opcode rows fail (accepted with the gate off), and the type rows stay green, since those checks
// read the field directly rather than through `enabled`.
func TestStackSwitchingIsRefusedByNameWithTheGateOff(t *testing.T) {
	on := featuresAllOn(t)
	off := on
	off.StackSwitching = false

	fn := []byte{0x60, 0x00, 0x00} // type 0: [] -> []
	cont := []byte{0x5D, 0x00}     // cont 0
	twoTypes := [][]byte{fn, cont} // a continuation type over type 0
	// The opcode rows carry no continuation type: the decoder judges no index, and a cont type in
	// the type section would be refused first, so the row would witness the type's decline and
	// never reach the opcode's.
	oneType := [][]byte{fn}
	paramOf := func(vt ...byte) [][]byte { // type 0 takes one param of the given type
		return [][]byte{append(append([]byte{0x60, 0x01}, vt...), 0x00)}
	}

	rows := []struct {
		name string
		img  []byte
		what string // the text the decline must carry
	}{
		{"the cont comptype", ssImage(twoTypes, nil), "stack switching"},
		{"contref", ssImage(paramOf(0x68), nil), "stack switching"},
		{"nullcontref", ssImage(paramOf(0x75), nil), "stack switching"},
		{"(ref null cont) under GC's prefix", ssImage(paramOf(0x63, 0x68), nil), "stack switching"},
		{"(ref nocont) under GC's prefix", ssImage(paramOf(0x64, 0x75), nil), "stack switching"},
		{"ref.null cont", ssImage([][]byte{fn}, []byte{0xD0, 0x68, 0x1A}), "stack switching"},
		{"cont.new", ssImage(oneType, []byte{0xE0, 0x01, 0x1A}), "stack switching (cont.new)"},
		{"cont.bind", ssImage(oneType, []byte{0xE1, 0x01, 0x01, 0x1A}), "stack switching (cont.bind)"},
		{"suspend", ssImage(oneType, []byte{0xE2, 0x00}), "stack switching (suspend)"},
		{"resume", ssImage(oneType, []byte{0xE3, 0x01, 0x00}), "stack switching (resume)"},
		{"resume_throw", ssImage(oneType, []byte{0xE4, 0x01, 0x00, 0x00}), "stack switching (resume_throw)"},
		{"resume_throw_ref", ssImage(oneType, []byte{0xE5, 0x01, 0x00}), "stack switching (resume_throw_ref)"},
		{"switch", ssImage(oneType, []byte{0xE6, 0x01, 0x00}), "stack switching (switch)"},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			if _, err := (&Decoder{Features: on}).DecodeModule(r.img); err != nil {
				t.Fatalf("every gate on: %v — the construct is well-formed under the proposal, so "+
					"a refusal here makes the gate-off row below unable to tell a decline from a "+
					"broken image (% x)", err, r.img)
			}
			_, err := (&Decoder{Features: off}).DecodeModule(r.img)
			switch {
			case err == nil:
				t.Fatalf("stack switching off: accepted — the accept-and-ignore #48 found, for a " +
					"construct the gate governs")
			case !errors.Is(err, ErrFeatureDisabled):
				t.Errorf("stack switching off: %v, want ErrFeatureDisabled", err)
			case !strings.Contains(err.Error(), r.what):
				t.Errorf("stack switching off: %q does not name %q — §9 G-2 asks for the feature "+
					"by name", err, r.what)
			}
			// err is non-nil here: the nil case Fatals above.
			for _, banned := range []string{"malformed", "illegal opcode"} {
				if strings.Contains(err.Error(), banned) {
					t.Errorf("stack switching off: %q says %q, the spec's word for an image it "+
						"calls broken, about one it calls well-formed", err, banned)
				}
			}
		})
	}
}

// TestStackSwitchingGatesHoldEachOtherApart is ADR 0163 (a)'s claim that the gate implies neither GC
// nor exception handling: with stack switching on and GC off, the bare `contref` decodes and the
// GC prefix spelling of it is refused naming GC; with stack switching on and exception handling
// off, a tag section is refused naming exception handling.
func TestStackSwitchingGatesHoldEachOtherApart(t *testing.T) {
	ssOnly := Features{StackSwitching: true}
	paramOf := func(vt ...byte) [][]byte {
		return [][]byte{append(append([]byte{0x60, 0x01}, vt...), 0x00)}
	}
	fn := []byte{0x60, 0x00, 0x00}

	if _, err := (&Decoder{Features: ssOnly}).DecodeModule(ssImage(paramOf(0x68), nil)); err != nil {
		t.Errorf("contref with only stack switching on: %v, want accept — the abbreviation spells "+
			"no GC encoding", err)
	}
	if _, err := (&Decoder{Features: ssOnly}).DecodeModule(ssImage([][]byte{fn, {0x5D, 0x00}}, []byte{0xE0, 0x01, 0x1A})); err != nil {
		t.Errorf("a cont type and cont.new with only stack switching on: %v, want accept", err)
	}
	_, err := (&Decoder{Features: ssOnly}).DecodeModule(ssImage(paramOf(0x63, 0x68), nil))
	if !errors.Is(err, ErrFeatureDisabled) || !strings.Contains(err.Error(), "gc") {
		t.Errorf("(ref null cont) with only stack switching on: %v, want a gc-named decline — the "+
			"prefix is GC's whatever heap type follows it", err)
	}

	tagSection := append(ssImage([][]byte{fn}, nil), 0x0D, 0x03, 0x01, 0x00, 0x00)
	_, err = (&Decoder{Features: ssOnly}).DecodeModule(tagSection)
	if !errors.Is(err, ErrFeatureDisabled) || !strings.Contains(err.Error(), "exception handling") {
		t.Errorf("a tag section with only stack switching on: %v, want an exception-handling-named "+
			"decline — tags stay that gate's", err)
	}
}

// TestHandlerClausesAreRetainedAndAnUnknownKindIsMalformed is the side table's witness (ADR 0163
// (f)): `resume`'s two clause forms are filed under the instruction's index in wire order, an
// empty vector is filed as present and empty, and a third kind byte is the reference's "malformed
// handler clause" — a verdict, so it is malformed, unlike the gate-off rows above.
func TestHandlerClausesAreRetainedAndAnUnknownKindIsMalformed(t *testing.T) {
	on := featuresAllOn(t)
	types := [][]byte{{0x60, 0x00, 0x00}, {0x5D, 0x00}}

	// ref.null 1; resume 1 [(on 3 0) (on 4 switch)]; resume 1 []
	body := []byte{
		0xD0, 0x01,
		0xE3, 0x01, 0x02, 0x00, 0x03, 0x00, 0x01, 0x04,
		0xD0, 0x01,
		0xE3, 0x01, 0x00,
	}
	m, err := (&Decoder{Features: on}).DecodeModule(ssImage(types, body))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	f := &m.Funcs[0]
	hv, ok := f.HandlerVector(1)
	want := []Handler{{Kind: OnLabel, TagIndex: 3, LabelIndex: 0}, {Kind: OnSwitch, TagIndex: 4}}
	if !ok || len(hv) != 2 || hv[0] != want[0] || hv[1] != want[1] {
		t.Errorf("first resume's handlers = %v (filed %v), want %v", hv, ok, want)
	}
	if f.Body[1].Imm0 != 1 {
		t.Errorf("first resume's Imm0 = %d, want its continuation type 1", f.Body[1].Imm0)
	}
	if hv, ok := f.HandlerVector(3); !ok || hv == nil || len(hv) != 0 {
		t.Errorf("second resume's handlers = %v (filed %v), want filed and empty — a resume that "+
			"handles nothing is legal, and an absent vector is not it", hv, ok)
	}
	if _, ok := f.HandlerVector(0); ok {
		t.Error("ref.null at index 0 has a handler vector filed")
	}

	_, err = (&Decoder{Features: on}).DecodeModule(ssImage(types, []byte{0xD0, 0x01, 0xE3, 0x01, 0x01, 0x02, 0x00}))
	if !errors.Is(err, ErrMalformedHandler) || !strings.Contains(err.Error(), "0x02") {
		t.Errorf("a handler kind byte 0x02: %v, want ErrMalformedHandler naming the byte", err)
	}
}
