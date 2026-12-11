// Copyright 2026 Scott Friedman.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs"
)

// suspendResumeGuest is the wasip1 command ADR 0166's witnesses share; the fixture describes itself.
const suspendResumeGuest = "../../internal/wasi/testdata/suspendresume-wasip1.wat"

// TestRunAStackSwitchingCommandWithTheFeature is ADR 0166 at the CLI: `--features=stack-switching` reaches the
// engine, and a command that suspends and resumes runs and exits 0 with its output. Without the flag it exits
// exitGated. Given `--` it gets the hint, and the hint names the capability it needs.
//
// NEUTER, run (2026-12-10, darwin/arm64): resolveFeatures' stack-switching arm made to set nothing, and the supplied
// row exits 6 with "proposal gate is off in this build: stack switching: feature gate disabled", after the hint.
func TestRunAStackSwitchingCommandWithTheFeature(t *testing.T) {
	src, err := os.ReadFile(suspendResumeGuest)
	if err != nil {
		t.Fatalf("the fixture is unreadable, so this test's subject was never reached: %v", err)
	}
	path := writeModule(t, "suspendresume.wasm", string(src))

	var out, errBuf bytes.Buffer
	if code := dispatch(&out, &errBuf, []string{"run", "--features=stack-switching", path}); code != 0 {
		t.Fatalf("with --features=stack-switching: exit %d, want 0\nstderr: %q", code, errBuf.String())
	}
	if got, want := out.String(), "suspended and resumed\n"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}

	out.Reset()
	errBuf.Reset()
	if code := dispatch(&out, &errBuf, []string{"run", path}); code != exitGated {
		t.Errorf("without --features: exit %d, want exitGated (%d)\nstderr: %q", code, exitGated, errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := dispatch(&out, &errBuf, []string{"run", path, "--", "x"}); code != exitGated {
		t.Errorf("without --features, given --: exit %d, want exitGated (%d)\nstderr: %q", code, exitGated,
			errBuf.String())
	}
	if got := errBuf.String(); !strings.Contains(got, "--features=stack-switching") {
		t.Errorf("stderr = %q, want the hint to name the capability this guest needs", got)
	}
}

// TestTheGatedHintNamesEveryCapability ties the CLI's one copy of the recognized set, [hintedFeatures], and the
// engine's refusal of an unknown name to the package's [burroughs.Feature] constants, derived with a parser rather
// than listed here: a list in this test would be a third copy, and a new capability would be missing from all three
// at once. Its three rows are the gated hint, the refusal and `--features`' usage (#1588), each asked of the running
// binary's stderr, because that is what a user reads.
//
// The derivation is calibrated against the two constants this test can name, so a parser that finds nothing cannot
// pass it vacuously.
func TestTheGatedHintNamesEveryCapability(t *testing.T) {
	declared := declaredFeatures(t)
	for _, known := range []burroughs.Feature{burroughs.FeatureThreads, burroughs.FeatureStackSwitching} {
		if !containsFeature(declared, string(known)) {
			t.Fatalf("the parser found %q and missed %q, so its domain is wrong and every row below is vacuous",
				declared, known)
		}
	}

	// The hint, which fires only for a gated wasip1 command given a command-only flag: the threads guest under the
	// rollback, as in TestRunSuppliesCapabilitiesFromTheCommandLine.
	t.Setenv("BURROUGHS_THREADS", "0")
	var out, errBuf bytes.Buffer
	if code := dispatch(&out, &errBuf, []string{"run", atomicsGuest, "--", "x"}); code != exitGated {
		t.Fatalf("the gated guest exited %d, want exitGated (%d), so the hint was never asked for\nstderr: %q",
			code, exitGated, errBuf.String())
	}
	for _, f := range declared {
		if got := errBuf.String(); !strings.Contains(got, "--features="+f) {
			t.Errorf("the gated hint %q does not name --features=%s", got, f)
		}
	}

	// The engine's refusal of an unknown name, which lists what this build recognizes.
	out.Reset()
	errBuf.Reset()
	if code := dispatch(&out, &errBuf, []string{"run", "--features=no-such-cap", atomicsGuest}); code != exitUnsupported {
		t.Fatalf("an unknown capability exited %d, want exitUnsupported (%d)\nstderr: %q", code, exitUnsupported,
			errBuf.String())
	}
	for _, f := range declared {
		if got := errBuf.String(); !strings.Contains(got, strconv.Quote(f)) {
			t.Errorf("the unknown-name refusal %q does not name %q among what this build recognizes", got, f)
		}
	}

	// `--features`' own usage, which `burroughs run -h` prints, and which read "currently: threads" from A2 until #1588.
	// NEUTER, run (2026-12-11, darwin/arm64): the usage given back its literal "currently: threads", and this row
	// fails with "… does not name stack-switching".
	out.Reset()
	errBuf.Reset()
	dispatch(&out, &errBuf, []string{"run", "-h"})
	_, entry, found := strings.Cut(errBuf.String(), "  -features value\n")
	if !found {
		t.Fatalf("`burroughs run -h` printed no --features entry, so this row has no subject\nstderr: %q", errBuf.String())
	}
	entry, _, _ = strings.Cut(entry, "\n  -")
	for _, f := range declared {
		if !strings.Contains(entry, f) {
			t.Errorf("--features' usage %q does not name %s", strings.TrimSpace(entry), f)
		}
	}
}

// declaredFeatures is the value of every constant of type `Feature` declared in the package's non-test files.
func declaredFeatures(t *testing.T) []string {
	t.Helper()
	const dir = "../.."
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("reading %s: %v", dir, err)
	}
	var values []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parsing %s: %v", name, err)
		}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				if id, ok := vs.Type.(*ast.Ident); !ok || id.Name != "Feature" {
					continue
				}
				for _, v := range vs.Values {
					lit, ok := v.(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						t.Fatalf("%s: a Feature constant whose value is not a string literal; this parser cannot read it",
							name)
					}
					s, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatalf("%s: %v", name, err)
					}
					values = append(values, s)
				}
			}
		}
	}
	return values
}

func containsFeature(fs []string, f string) bool {
	for _, g := range fs {
		if g == f {
			return true
		}
	}
	return false
}
