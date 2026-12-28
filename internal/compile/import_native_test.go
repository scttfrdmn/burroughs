//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package compile

import (
	"testing"
)

// importSrc calls its import from a recursion n frames deep, with the recursion's depth and an
// argument, and returns the import's result plus one.
const importSrc = `(module
	(import "env" "f" (func $f (param i64 i32) (result i64)))
	(func $d (param i64) (result i64)
		(if (result i64) (i64.eqz (local.get 0))
			(then (i64.add (call $f (i64.const 7) (i32.const -1)) (i64.const 1)))
			(else (call $d (i64.sub (local.get 0) (i64.const 1))))))
	(func (export "c") (param i64) (result i64)
		(call $d (local.get 0))))`

// TestACallToAnImportLeavesToTheHost: compiled code calls its import through the import's trampoline,
// which exits to Go with the import's index, its arguments in the slots, and the depth compiled code
// counted for the call; the host's results come back as the call's.
//
// It is also where the slice found that a direct call's relocation was resolved by the local function
// index, which agrees with the module's only when there are no imports. As first written, with the
// table indexed by the local index and ResolveRelocations told of no imports, c's call to $d landed on
// c itself, and c 10 recursed to "call stack exhausted" (trap 5) without reaching the host.
func TestACallToAnImportLeavesToTheHost(t *testing.T) {
	type seen struct {
		idx   int
		depth uint64
		a     uint64
		b     uint32
	}
	var got []seen
	h := &testHost{imports: func(idx int, depth uint64, vals []uint64) error {
		got = append(got, seen{idx, depth, vals[0], uint32(vals[1])})
		vals[0] = 40
		return nil
	}}
	ci, err := compileWat(t, importSrc).NewInstance(Binding{}, h)
	if err != nil {
		t.Fatal(err)
	}
	res, trap := run(t, ci, 1, 10)
	if trap != TrapNone {
		t.Fatalf("c 10: %v", trap)
	}
	if res[0] != 41 {
		t.Errorf("c 10 = %d, want the host's 40 plus 1", res[0])
	}
	// c's frame is at depth 0, $d's eleven frames at 1 to 11, and the import's call is counted at 12.
	want := seen{0, 12, 7, 0xffffffff}
	if len(got) != 1 || got[0] != want {
		t.Errorf("the host saw %+v, want one call %+v", got, want)
	}
}
