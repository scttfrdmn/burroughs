//go:build burroughs_compiler && burroughs_exitcount && ((arm64 && (linux || darwin)) || (amd64 && linux))

package compile

import "testing"

// In the burroughs_exitcount build, every return from compiled code to Call's loop is counted under its exit
// code (ADR 0209): $f calls its import three times and then returns, so the import exit's count grows by three
// and the return's by one. It runs only under the tag, in TestEveryAblationArmBuildsAndRemovesItsSeam. Its
// neuter is the build without the tag, where countExit counts nothing and ExitCounts is nil.
func TestEveryReturnToGoIsCounted(t *testing.T) {
	h := &testHost{imports: func(int, uint64, []uint64) error { return nil }}
	ci, err := compileWat(t, `(module
		(import "env" "h" (func $h))
		(func $f call $h call $h call $h))`).NewInstance(Binding{}, h)
	if err != nil {
		t.Fatal(err)
	}
	before := ExitCounts()
	if _, trap := run(t, ci, 0); trap != TrapNone {
		t.Fatalf("f: %v", trap)
	}
	after := ExitCounts()
	for _, c := range []struct {
		name string
		want uint64
	}{{"call_go_module_function", 3}, {"ok", 1}} {
		if d := after[c.name] - before[c.name]; d != c.want {
			t.Errorf("%s's count grew by %d over one call of f; want %d (before %v, after %v)",
				c.name, d, c.want, before, after)
		}
	}
}
