//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package compile

import (
	"testing"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/validate"
)

// selectModule is a module of one function, (param i32) (result i32), whose body selects between 11
// and 22 on its argument through `select t*` with the type vector spelled as vec, and adds 5. The
// instruction after the select is the one a misread vector would take for its type.
func selectModule(vec ...byte) []byte {
	body := []byte{0x00, 0x41, 0x0b, 0x41, 0x16, 0x20, 0x00, 0x1c}
	body = append(body, vec...)
	body = append(body, 0x41, 0x05, 0x6a, 0x0b)
	code := append([]byte{0x01, byte(len(body))}, body...)
	img := []byte{
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
		0x01, 0x06, 0x01, 0x60, 0x01, 0x7f, 0x01, 0x7f, // (type (func (param i32) (result i32)))
		0x03, 0x02, 0x01, 0x00, // one function of type 0
		0x0a, byte(len(code)),
	}
	return append(img, code...)
}

// `select t*` gives what the interpreter gives whatever its vector's spelling (frontend
// skipSelectTypes). The first row is valid: a vector of one i32 whose length is the non-minimal
// LEB128 0x81 0x00, which validation admits. The second is the zero-length vector `select (result)`
// encodes, which validation refuses and the interpreter runs with the annotation discarded, as its own
// control-flow tests give it on a path that does not validate.
//
// Neuter, run (2026-12-28, darwin/arm64 and linux/amd64 on janus): with lower.go's typed select back to
// wazevo's two-byte step, both rows fail on both ISAs, each declined by a panic in its compilation.
func TestATypedSelectsVectorIsReadAtItsEncodedLength(t *testing.T) {
	for _, row := range []struct {
		name  string
		vec   []byte
		valid bool
	}{
		{"one type, its length a two-byte LEB128", []byte{0x81, 0x00, 0x7f}, true},
		{"no types, which only an unvalidated path admits", []byte{0x00}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			m, err := binary.DecodeModule(selectModule(row.vec...))
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if _, err := validate.Module(m); (err == nil) != row.valid {
				t.Fatalf("validate gave %v, want valid=%v", err, row.valid)
			}
			cm, d := Compile(m)
			if d != nil {
				t.Fatalf("declined: %v", d)
			}
			ci, err := cm.NewInstance(Binding{}, &testHost{})
			if err != nil {
				t.Fatal(err)
			}
			for arg, want := range map[uint64]uint32{0: 27, 1: 16} {
				if r, tr := run(t, ci, 0, arg); tr != TrapNone || uint32(r[0]) != want {
					t.Errorf("f(%d) = %v, %v; want %d", arg, r, tr, want)
				}
			}
		})
	}
}
