// Copyright 2026 Scott Friedman.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	p3hello = "../../internal/component/testdata/p3hello.wasm"
	p3async = "../../internal/component/testdata/p3async-hello.wasm"
)

// TestRunRefusesAnAsyncComponentByName is the gate:async shell's end-to-end witness at the CLI (ADR 0086):
// with gate:components on (the default) but gate:async off (the default), `run p3async-hello.wasm` exits
// exitGated, stdout empty, stderr naming gate:async. The refusal fires because the guest's imports are
// async-lowered — a component the gate:components path alone would otherwise accept.
// TestRunAComponentThatTrapsExitsTrap: a component's trap exits 4, the code a core module's trap gets (#1084).
// Before the public boundary converted it, the engine's internal trap matched no arm of exitCode and exited 1,
// "this invocation's own failure". That was read from the code on #1084, then measured here.
func TestRunAComponentThatTrapsExitsTrap(t *testing.T) {
	t.Setenv("BURROUGHS_COMPONENTS", "")
	var out, errBuf bytes.Buffer
	code := dispatch(&out, &errBuf, []string{"run", "../../internal/component/testdata/cli-run-trap.wasm"})
	if code != exitTrap {
		t.Fatalf("`run cli-run-trap.wasm` exited %d, want %d (exitTrap)\nstderr: %q", code, exitTrap, errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "unreachable") {
		t.Errorf("stderr = %q, want it to name the trap", errBuf.String())
	}
}

// TestRunAComponentsExitIsTheProcesssExit: a component's exit code is this process's, with no diagnostic of
// the CLI's own (#1262, ADR 0120). p3std calls std::process::exit(7), and run-result-err returns err from
// run, which wasmtime 49.0.3 exits 1. stderr holds only what the guest wrote, because a guest's exit is its
// verdict and not a failure of the run (decision 0081's wasiExit).
func TestRunAComponentsExitIsTheProcesssExit(t *testing.T) {
	t.Setenv("BURROUGHS_COMPONENTS", "")
	t.Setenv("BURROUGHS_ASYNC", "1")
	for _, c := range []struct {
		file, stderr string
		code         int
	}{
		{"p3std/p3std.wasm", "p3std: a line to stderr\n", 7},
		{"run-result-err.wasm", "", 1},
	} {
		t.Run(c.file, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			code := dispatch(&out, &errBuf, []string{"run", "../../internal/component/testdata/" + c.file})
			if code != c.code {
				t.Fatalf("`run %s` exited %d, want %d\nstderr: %q", c.file, code, c.code, errBuf.String())
			}
			if got := errBuf.String(); got != c.stderr {
				t.Errorf("stderr = %q, want only the guest's own %q", got, c.stderr)
			}
		})
	}
}

// TestRunAComponentReadsStdin is E6 at the CLI (#1234, ADR 0122): `burroughs run p3cat.wasm < p3cat.stdin`
// reads the process's stdin through WASI 0.3's read-via-stream and exits 0 with wasmtime 49.0.3's stdout, read
// from the committed reading's stdout lines. The CLI hands the component host os.Stdin, so the test points
// os.Stdin at the committed file for the run.
func TestRunAComponentReadsStdin(t *testing.T) {
	t.Setenv("BURROUGHS_COMPONENTS", "")
	t.Setenv("BURROUGHS_ASYNC", "1")
	reading, err := os.ReadFile("../../internal/component/testdata/p3cat.reading")
	if err != nil {
		t.Fatalf("the committed reading is missing: %v", err)
	}
	var want strings.Builder
	for _, ln := range strings.Split(string(reading), "\n") {
		if rest, ok := strings.CutPrefix(ln, "stdout: "); ok {
			want.WriteString(rest + "\n")
		}
	}
	f, err := os.Open("../../internal/component/testdata/p3cat.stdin")
	if err != nil {
		t.Fatalf("the committed stdin is missing: %v", err)
	}
	defer f.Close()
	prev := os.Stdin
	os.Stdin = f
	defer func() { os.Stdin = prev }()
	var out, errBuf bytes.Buffer
	code := dispatch(&out, &errBuf, []string{"run", "../../internal/component/testdata/p3cat/p3cat.wasm"})
	if code != exitOK {
		t.Fatalf("`run p3cat.wasm < p3cat.stdin` exited %d, want 0\nstderr: %q", code, errBuf.String())
	}
	if got := out.String(); got != want.String() {
		t.Errorf("stdout = %q, want wasmtime's %q", got, want.String())
	}
	if errBuf.Len() != 0 {
		t.Errorf("stderr = %q, want nothing", errBuf.String())
	}
}

func TestRunRefusesAnAsyncComponentByName(t *testing.T) {
	t.Setenv("BURROUGHS_COMPONENTS", "") // gate:components on (default)
	t.Setenv("BURROUGHS_ASYNC", "0")     // gate:async OFF by explicit opt-out (on is the default since the flip)
	var out, errBuf bytes.Buffer
	code := dispatch(&out, &errBuf, []string{"run", p3async})
	if code != exitGated {
		t.Fatalf("`run p3async-hello.wasm` exited %d, want %d (exitGated)\nstderr: %q", code, exitGated, errBuf.String())
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want empty — a gated async component must not run", out.String())
	}
	if got := errBuf.String(); !strings.Contains(got, "gate:async") {
		t.Errorf("stderr = %q, want it to name gate:async (refuse by name)", got)
	}
}

// TestRunAsyncComponentPrintsHelloWorld is the increment-4 exit condition at the CLI. With gate:async ON,
// `run p3async-hello.wasm` instantiates, runs, and writes the committed reading to stdout — exit 0, byte-for
// -byte the wasmtime output (#759). The async guest reaches stdout through the real write-via-stream host
// consumer (the host-first inline stream copy), not a stub. This is the former no-op-kill test's own
// forecast landed: gate on, the guest runs.
func TestRunAsyncComponentPrintsHelloWorld(t *testing.T) {
	t.Setenv("BURROUGHS_COMPONENTS", "") // gate:components on (default)
	t.Setenv("BURROUGHS_ASYNC", "1")     // gate:async ON
	want, err := os.ReadFile("../../internal/component/testdata/p3async-hello.stdout")
	if err != nil {
		t.Fatalf("committed reading missing (it is committed, #759): %v", err)
	}
	var out, errBuf bytes.Buffer
	code := dispatch(&out, &errBuf, []string{"run", p3async})
	if code != exitOK {
		t.Fatalf("`run p3async-hello.wasm` (gate on) exited %d, want 0\nstderr: %q", code, errBuf.String())
	}
	if out.String() != string(want) {
		t.Errorf("stdout = %q, want %q (the committed wasmtime reading)", out.String(), string(want))
	}
}

// TestRunExecutesAComponent asserts the flipped-on default (2026-09-11, ADR 0084, #720): on a default
// build — the gate unset — `burroughs run p3hello.wasm` runs a cargo-component `wasi:cli/run` guest and
// writes its stdout, checked byte-for-byte against the committed wasmtime 48.0.1 reading. Before the flip
// this test set the gate on explicitly; it now rides the bare default, which is the flip's observable.
// The explicit-off rollback is TestRunRefusesAComponentWhenExplicitlyGatedOff.
func TestRunExecutesAComponent(t *testing.T) {
	t.Setenv("BURROUGHS_COMPONENTS", "") // the default build: the gate is on
	want, err := os.ReadFile("../../internal/component/testdata/p3hello.stdout")
	if err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	code := dispatch(&out, &errBuf, []string{"run", p3hello})
	if code != 0 {
		t.Fatalf("`run p3hello.wasm` exited %d, want 0\nstderr: %q", code, errBuf.String())
	}
	if got := out.Bytes(); !bytes.Equal(got, want) {
		t.Errorf("stdout = %q, want %q (wasmtime 48.0.1's reading)", got, want)
	}
}

// TestRunRefusesAComponentWhenExplicitlyGatedOff is the flip's rollback, witnessed pre-need (#720's
// forecast). Before the 2026-09-11 flip "off" was the default and this test set the gate to "" to reach
// it; now the default is on, so the rollback path is an explicit `BURROUGHS_COMPONENTS=0`. Same three
// assertions — refuse by exitGated, empty stdout, stderr names gate:components — so the revert is
// exercised before anyone reaches for it, not discovered when they do. The refuse-by-name path is the
// same code in both gate positions; only the default differs.
func TestRunRefusesAComponentWhenExplicitlyGatedOff(t *testing.T) {
	t.Setenv("BURROUGHS_COMPONENTS", "0") // the rollback: the gate is explicitly off
	var out, errBuf bytes.Buffer
	code := dispatch(&out, &errBuf, []string{"run", p3hello})
	if code != exitGated {
		t.Errorf("`run p3hello.wasm` (gate explicitly off) exited %d, want %d (exitGated)\nstderr: %q",
			code, exitGated, errBuf.String())
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want empty — a gated component must not run", out.String())
	}
	if got := errBuf.String(); !strings.Contains(got, "gate:components") {
		t.Errorf("stderr = %q, want it to name gate:components (refuse by name)", got)
	}
}

// TestRunRefusesAComponentWhoseCoreModuleIsGated is #1596's CLI exit. A component whose core module uses a
// proposal whose gate is off (GC: a struct type) is well-formed, so it exits 6 naming the proposal, as the same
// core module does on its own. Until #1596 every component door let the decoder's refusal cross with no public
// sentinel, and this exited 1, the code for the invocation's own failure. When `gate:gc` flips, this fails as an
// exit 0 or a later refusal, and its subject moves to a proposal still gated off.
func TestRunRefusesAComponentWhoseCoreModuleIsGated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gated-core.wasm")
	gated := []byte{
		0x00, 0x61, 0x73, 0x6d, 0x0d, 0x00, 0x01, 0x00, // component preamble
		0x01, 0x0d, // core module section, 13 bytes
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00, // core module preamble
		0x01, 0x03, 0x01, 0x5f, 0x00, // type section: one struct type, no fields
	}
	if err := os.WriteFile(path, gated, 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	if code := dispatch(&out, &errBuf, []string{"run", path}); code != exitGated {
		t.Errorf("`run gated-core.wasm` exited %d, want %d (exitGated)\nstderr: %q", code, exitGated, errBuf.String())
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want empty: a gated component must not run", out.String())
	}
	if got := errBuf.String(); !strings.Contains(got, "gc: feature gate disabled") {
		t.Errorf("stderr = %q, want it to name the gated proposal (gc)", got)
	}
}

// TestRunExecutesTheSecondGuest is #715's CLI exit: `burroughs run p3echo.wasm` (gate on), with stdin
// piped, echoes its argv and stdin byte-identical to the committed wasmtime reading — the args path
// (host-lowered list<string>) and the blocking-read path reached through the CLI, not just the API.
func TestRunExecutesTheSecondGuest(t *testing.T) {
	t.Setenv("BURROUGHS_COMPONENTS", "1")
	const guest = "../../internal/component/testdata/p3echo.wasm"
	want, err := os.ReadFile("../../internal/component/testdata/p3echo.stdout")
	if err != nil {
		t.Fatal(err)
	}
	// Pipe "hello\n" as the process stdin the CLI reads (run.go uses os.Stdin).
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = w.WriteString("hello\n"); _ = w.Close() }()
	oldStdin := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = oldStdin; _ = r.Close() }()

	var out, errBuf bytes.Buffer
	code := dispatch(&out, &errBuf, []string{"run", guest})
	if code != 0 {
		t.Fatalf("`run p3echo.wasm` exited %d, want 0\nstderr: %q", code, errBuf.String())
	}
	if got := out.Bytes(); !bytes.Equal(got, want) {
		t.Errorf("stdout = %q, want %q (wasmtime 48.0.1's reading)", got, want)
	}
}
