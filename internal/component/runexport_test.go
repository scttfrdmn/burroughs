package component

import (
	"io"
	"os"
	"strings"
	"testing"
)

// TestCallRunChoosesTheHighestRunExportEveryTime is grave #1618's witness. cli-run-two-versions exports
// `wasi:cli/run@0.2.0`, whose run traps, beside `@0.3.2`, whose run returns ok, as every Rust
// `wasm32-wasip3` test in wasi-testsuite does. CallRun must run `@0.3.2` on every instantiation, as the
// pinned wasmtime 49.0.3 does (`wasmtime run -Wcomponent-model-async -Sp3` exits 0; the reading is in the
// fixture's header).
//
// **The repetitions are what make it a witness.** The defect chose by Go's map order, which is random per
// range over a two-entry map, so one run passes half the time. 64 runs that each pick the trapping export
// with probability ½ leave the neutered loop a 2^-64 chance of passing. The neuter is recorded at
// runExport: restored, `burroughs run wall-clock.wasm` exited 0, 0, 0, 0, 4, 4 over six runs (#1618).
func TestCallRunChoosesTheHighestRunExportEveryTime(t *testing.T) {
	wasm, err := os.ReadFile("testdata/cli-run-two-versions.wasm")
	if err != nil {
		t.Fatal(err)
	}
	const reps = 64
	for i := range reps {
		in, err := InstantiateWithHost(wasm, NewHost(io.Discard, io.Discard, strings.NewReader("")))
		if err != nil {
			t.Fatalf("instantiate: %v", err)
		}
		code, err := in.CallRun()
		in.Close()
		if err != nil || code != 0 {
			t.Fatalf("run %d of %d: (%d, %v), want (0, nil): CallRun called wasi:cli/run@0.2.0, whose run "+
				"traps, where wasmtime 49.0.3 runs @0.3.2", i+1, reps, code, err)
		}
	}
}

// TestRunVersionLessIsATotalOrder pins runExport's order: by version, with `@0.3` above `@0.2`, a release
// above its pre-releases, an unversioned name below every versioned one, and the name as the last key.
func TestRunVersionLessIsATotalOrder(t *testing.T) {
	ascending := []string{
		"wasi:cli/run",
		"wasi:cli/run@bad",
		"wasi:cli/run@0.2.0",
		"wasi:cli/run@0.2.3",
		"wasi:cli/run@0.2.10",
		"wasi:cli/run@0.3.0-rc-2025-09-16",
		"wasi:cli/run@0.3.0",
		"wasi:cli/run@0.3.2",
		"wasi:cli/run@1.0.0",
	}
	for i := range ascending {
		for j := range ascending {
			got := runVersionLess(ascending[i], ascending[j])
			if want := i < j; got != want {
				t.Errorf("runVersionLess(%q, %q) = %v, want %v", ascending[i], ascending[j], got, want)
			}
		}
	}
}
