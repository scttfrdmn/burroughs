// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package burroughs_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs"
	"github.com/scttfrdmn/burroughs/internal/text"
)

// suspendResumeCommand is a `wasip1` command whose `_start` drives a generator through `suspend` and `resume`; the
// fixture describes itself. Its expected stdout is suspendResumeOutput.
const (
	suspendResumeCommand = "internal/wasi/testdata/suspendresume-wasip1.wat"
	suspendResumeOutput  = "suspended and resumed\n"
)

// TestAWASIP1CommandSuspendsAndResumesWithStackSwitching is ADR 0166's witness on the wasip1 path: a command that
// suspends and resumes runs through every public door that takes a capability set when it supplies
// [burroughs.FeatureStackSwitching], and is refused as [burroughs.ErrGated], naming stack switching, when it does not.
// The without-rows are the off state's own claim: `gate:stack-switching` stays off by default, and supplying the
// capability is not a flip.
//
// NEUTERS, each run (2026-12-10, darwin/arm64), by dropping one assignment from resolveFeatures' stack-switching arm:
//   - `feats.StackSwitching = true`: every supplied row fails ErrGated, "stack switching: feature gate disabled";
//   - `feats.GC = true`: every supplied row fails ErrGated, "gc: feature gate disabled";
//   - `feats.ExceptionHandling = true`: every supplied row fails ErrGated, "exception handling: feature gate disabled".
func TestAWASIP1CommandSuspendsAndResumesWithStackSwitching(t *testing.T) {
	src, err := os.ReadFile(suspendResumeCommand)
	if err != nil {
		t.Fatalf("the fixture is unreadable, so this test's subject was never reached: %v", err)
	}
	wasm, err := text.EncodeModule(src)
	if err != nil {
		t.Fatalf("assembling the command failed, so this test's subject was never reached: %v", err)
	}
	const want = suspendResumeOutput
	supplied := []burroughs.Feature{burroughs.FeatureStackSwitching}

	t.Run("Run, supplied", func(t *testing.T) {
		var out bytes.Buffer
		code, err := burroughs.WASIP1Config{Stdout: &out, Stderr: io.Discard, Features: supplied}.Run(wasm)
		if err != nil || code != 0 {
			t.Fatalf("Run with the capability = (%d, %v), want (0, nil)", code, err)
		}
		if out.String() != want {
			t.Fatalf("stdout = %q, want %q: the resumer did not collect every suspend's payload", out.String(), want)
		}
	})
	t.Run("Start, supplied", func(t *testing.T) {
		var out bytes.Buffer
		p, err := burroughs.WASIP1Config{Stdout: &out, Stderr: io.Discard, Features: supplied}.Start(wasm)
		if err != nil {
			t.Fatalf("Start with the capability: %v", err)
		}
		defer p.Close()
		if code, err := p.Wait(); err != nil || code != 0 {
			t.Fatalf("Wait = (%d, %v), want (0, nil)", code, err)
		}
		if out.String() != want {
			t.Fatalf("stdout = %q, want %q", out.String(), want)
		}
	})
	t.Run("IsCommand, supplied", func(t *testing.T) {
		if ok, err := (burroughs.WASIP1Config{Features: supplied}).IsCommand(wasm); !ok || err != nil {
			t.Fatalf("IsCommand with the capability = (%v, %v), want (true, nil)", ok, err)
		}
	})

	gated := func(t *testing.T, door string, err error) {
		t.Helper()
		if !errors.Is(err, burroughs.ErrGated) {
			t.Fatalf("%s without the capability: %v, want ErrGated", door, err)
		}
		if !strings.Contains(err.Error(), "stack switching") {
			t.Fatalf("%s's refusal %q must name the gate", door, err.Error())
		}
	}
	t.Run("Run, withheld", func(t *testing.T) {
		_, err := burroughs.WASIP1Config{Stdout: io.Discard, Stderr: io.Discard}.Run(wasm)
		gated(t, "Run", err)
	})
	t.Run("Start, withheld", func(t *testing.T) {
		p, err := burroughs.WASIP1Config{Stdout: io.Discard, Stderr: io.Discard}.Start(wasm)
		if p != nil {
			p.Close()
		}
		gated(t, "Start", err)
	})
	t.Run("IsCommand, withheld", func(t *testing.T) {
		ok, err := burroughs.WASIP1Config{}.IsCommand(wasm)
		if ok {
			t.Fatal("IsCommand without the capability answered true for a module this build may not decode")
		}
		gated(t, "IsCommand", err)
	})
	// The package-level probe keeps the default set, as it does for every capability (ADR 0166).
	t.Run("IsWASIP1Command", func(t *testing.T) {
		ok, err := burroughs.IsWASIP1Command(wasm)
		if ok {
			t.Fatal("IsWASIP1Command answered true: it decodes under the default set, where stack switching is off")
		}
		gated(t, "IsWASIP1Command", err)
	})
}
