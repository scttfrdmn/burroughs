// Copyright 2026 Scott Friedman.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs"
	"github.com/scttfrdmn/burroughs/internal/text"
)

// publicSentinels binds the public package's error classifications to their names, so the exit-code
// taxonomy can be checked against the set it claims to cover.
//
// A binding of a derived domain, not an enumeration of one: TestExitCodesCoverEveryPublicSentinel
// checks these keys against the declarations in the package's own source, so a fifth sentinel added
// upstream fails there rather than silently falling through this switch to exitError — which is the
// failure mode the codes exist to prevent, wearing the disguise of a working CLI.
//
// ErrGated is here because this guard put it here: the sentinel landed in the library first and
// this test failed with `the public package declares ErrGated and this taxonomy does not classify
// it: it would exit 1`. That is the whole claim the derived domain makes, made by the instrument
// rather than about it — the addition was caught by the walk, named, and priced, with no one
// remembering to come here.
var publicSentinels = map[string]error{
	"ErrMalformed":   burroughs.ErrMalformed,
	"ErrInvalid":     burroughs.ErrInvalid,
	"ErrDeclined":    burroughs.ErrDeclined,
	"ErrUnsupported": burroughs.ErrUnsupported,
	"ErrGated":       burroughs.ErrGated,
	"ErrUnlinkable":  burroughs.ErrUnlinkable,
	// ErrCancelled is here for the same reason ErrGated is: it landed in the library (#858's public
	// component interface) and this guard failed with `the public package declares ErrCancelled and
	// this taxonomy does not classify it: it would exit 1`. Second specimen of the derived domain
	// earning itself, and the second time nobody had to remember to come here.
	"ErrCancelled": burroughs.ErrCancelled,
	// #858's `Close`. Third and fourth specimens of this derived domain earning itself.
	"ErrComponentClosed": burroughs.ErrComponentClosed,
	"ErrCloseIncomplete": burroughs.ErrCloseIncomplete,
	// #1040's lockdown. The fifth specimen: this guard failed when the sentinel landed, as it should.
	"ErrInstanceLocked": burroughs.ErrInstanceLocked,
	// The core Instance's lifecycle, ADR 0150. Six more, and this guard failed for each of the six when the
	// sentinels landed and before their codes did: "the public package declares ErrClosed and this taxonomy does
	// not classify it: it would exit 1".
	"ErrThreadFault":    burroughs.ErrThreadFault,
	"ErrTerminated":     burroughs.ErrTerminated,
	"ErrClosed":         burroughs.ErrClosed,
	"ErrStopDeadline":   burroughs.ErrStopDeadline,
	"ErrStopInProgress": burroughs.ErrStopInProgress,
	"ErrUnknownThread":  burroughs.ErrUnknownThread,
}

// declaredSentinels reads the exported `Err*` variables out of the public package's source.
//
// The same shape convert_test.go's AST walk uses on `internal/binary`'s named types, for the same
// reason: the authority is the declaration, and a domain typed out beside the table it checks cannot
// notice an addition. The floor below is the vacuity check — a moved declaration or a renamed file
// yields an empty set, which would make every comparison here an agreement between nothings.
//
// # The domain is the PACKAGE, and it was one file until #858
//
// This read `../../burroughs.go` alone, which made the derivation's own claim narrower than its subject:
// a sentinel declared in any other file of the package — `component.go`, `wasi.go` — escaped it entirely
// and would fall through `exitCode`'s switch to the catch-all **unnoticed**, which is precisely the
// failure this control exists to prevent.
//
// Found by walking into it: #858's `ErrCloseIncomplete` was first declared in `component.go` and this
// test reported *"this taxonomy binds ErrCloseIncomplete, which the public package no longer declares"* —
// the right complaint for the wrong reason. The sentinel moved to `burroughs.go` where the others live,
// **and the domain widened**, because the next one will not necessarily land in the conventional file and
// a convention no instrument checks is not one.
//
// Same shape as `TestMarkdownLinksResolve`, which was `CLAUDE.md`-scoped until #466 for this exact
// reason: a control whose domain is a file cannot see the package.
func declaredSentinels(t *testing.T) []string {
	t.Helper()

	const dir = "../.."
	entries, derr := os.ReadDir(dir)
	if derr != nil {
		t.Fatalf("reading %s: %v", dir, derr)
	}
	var names []string
	files := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		files++
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil,
			parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parsing %s: %v", name, err)
		}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, n := range vs.Names {
					if n.IsExported() && strings.HasPrefix(n.Name, "Err") {
						names = append(names, n.Name)
					}
				}
			}
		}
	}
	slices.Sort(names)
	// Two floors, because the walk and the match fail for unrelated reasons. The file count catches a
	// read that stopped seeing the package; the name count catches declarations that moved out of the
	// form this matches.
	if files < 4 {
		t.Fatalf("read %d non-test .go file(s) in %s; the package's layout changed and this derivation "+
			"is looking at almost nothing", files, dir)
	}
	if len(names) < 4 {
		t.Fatalf("found %d exported sentinels across %d file(s) in %s (%v); the declarations moved, so "+
			"this test is measuring nothing", len(names), files, dir, names)
	}
	return names
}

// TestExitCodesCoverEveryPublicSentinel is the coverage claim the taxonomy makes about itself: every
// classification the library can return has a code of its own.
//
// **Coverage is a claim, and this is the one an exit-code switch cannot check about itself.** A
// sentinel with no arm returns exitError — indistinguishable from an unreadable file — so the failure
// is a script drawing the wrong conclusion, not a crash. Both directions are checked: a declared
// sentinel with no binding, and a binding for something no longer declared.
func TestExitCodesCoverEveryPublicSentinel(t *testing.T) {
	declared := declaredSentinels(t)
	for _, name := range declared {
		if _, ok := publicSentinels[name]; !ok {
			t.Errorf("the public package declares %s and this taxonomy does not classify it: it "+
				"would exit %d, which means \"this invocation's own failure\"", name, exitError)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(publicSentinels)) {
		if !slices.Contains(declared, name) {
			t.Errorf("this taxonomy binds %s, which the public package no longer declares", name)
		}
	}

	// And each one classifies as something other than the catch-all, wrapped the way the library
	// wraps it — a sentinel matched only when it is the error *itself* would pass a bare comparison
	// and fail on every real return.
	want := map[string]int{
		"ErrMalformed":   exitRefused,
		"ErrInvalid":     exitRefused,
		"ErrDeclined":    exitRefused,
		"ErrUnlinkable":  exitRefused,
		"ErrUnsupported": exitUnsupported,
		// Deliberately *not* exitRefused, which is grave #301 stated as a number: a gated module is
		// well-formed, so a caller told "refused" would go looking for the defect in their module.
		"ErrGated": exitGated,
		// Deliberately not exitError either: the module ran correctly and the CALLER stopped it, so
		// "this invocation's own failure" names the wrong party.
		"ErrCancelled": exitCancelled,
		// And deliberately two codes rather than one: calling a closed component is the INVOKER's
		// mistake, an incomplete close is the GUEST refusing to stop. An operator seeing the second
		// learns something about the module that the first does not say.
		"ErrComponentClosed": exitClosed,
		"ErrCloseIncomplete": exitCloseIncomplete,
		// ADR 0150. The core Instance shares 4, 7 and 8 with the questions they already answer, and its two new
		// questions take 10 and 11.
		"ErrThreadFault":    exitTrap,
		"ErrTerminated":     exitCancelled,
		"ErrClosed":         exitClosed,
		"ErrStopDeadline":   exitStopDeadline,
		"ErrStopInProgress": exitRequestRefused,
		"ErrUnknownThread":  exitRequestRefused,
	}
	for name, sentinel := range publicSentinels {
		got := exitCode(fmt.Errorf("wrapped: %w", sentinel))
		if got == exitError {
			t.Errorf("%s exits %d, the catch-all", name, got)
		}
		if w, ok := want[name]; ok && got != w {
			t.Errorf("%s exits %d, want %d", name, got, w)
		}
	}

	// The codes are distinct, which is the whole point of having more than one.
	codes := []int{
		exitOK, exitError, exitUsage, exitRefused, exitTrap, exitUnsupported, exitGated,
		exitCancelled, exitClosed, exitCloseIncomplete, exitStopDeadline, exitRequestRefused,
	}
	if slices.Compact(slices.Sorted(slices.Values(codes)))[0] != exitOK ||
		len(slices.Compact(slices.Sorted(slices.Values(codes)))) != len(codes) {
		t.Errorf("the exit codes are not distinct: %v", codes)
	}
	if exitCode(nil) != exitOK {
		t.Errorf("success exits %d", exitCode(nil))
	}
	if exitCode(errUsage) != exitUsage {
		t.Errorf("a usage error exits %d", exitCode(errUsage))
	}
	if exitCode(&burroughs.Trap{Reason: "unreachable"}) != exitTrap {
		t.Errorf("a trap exits %d", exitCode(&burroughs.Trap{Reason: "unreachable"}))
	}
}

// writeModule assembles a module and writes it where the CLI can read it, since `run` takes a path.
func writeModule(t *testing.T, name, src string) string {
	t.Helper()
	wasm, err := text.EncodeModule([]byte(src))
	if err != nil {
		t.Fatalf("assembling the fixture failed, so this test's subject was never reached: %v", err)
	}
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, wasm, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestRunSubcommandOutcomes exercises the CLI the way a user does — through argv, reading stdout and
// stderr — over every outcome the library can produce.
//
// **The stream each message lands on is asserted, not just its presence.** A decline printed to stdout
// would corrupt the output of anyone piping a result, and a result printed to stderr would be invisible
// to them; both are "the text appeared somewhere" to a test that concatenates the two, which is why
// this one does not.
func TestRunSubcommandOutcomes(t *testing.T) {
	valid := writeModule(t, "valid.wasm", `(module
		(func (export "answer") (result i32) i32.const 42)
		(func (export "add") (param i32 i32) (result i32) local.get 0 local.get 1 i32.add)
		(func (export "divz") (param i32) (result i32) local.get 0 i32.const 0 i32.div_s)
		(func (export "nothing"))
		(memory (export "mem") 1))`)
	// The `declining` fixture is retired with #427, which typed `fd 0x100..0x12f` and so drained the
	// population every specimen here was drawn from — see the note where `decliningWAT` used to be in
	// the root package. Two rows go with it, "a decline runs and reports on stderr" and "--strict
	// refuses a decline", and what they asserted is worth naming as lost coverage rather than quietly
	// dropped: that a decline exits 0 with its result on stdout and its report on stderr, and that
	// `--strict` turns the same module into `exitRefused` with empty stdout. Both are properties of code
	// paths with no reachable input at this boundary now. #326 is the vehicle if a derived specimen ever
	// gives them one again.
	invalid := writeModule(t, "invalid.wasm", `(module (func (export "f") (result i32) i64.const 42))`)
	// GC's struct type since ADR 0110 flipped memory64, whose `(memory i64 1)` stood here; GC stays off (#172).
	gated := writeModule(t, "gated.wasm", `(module (type $s (struct (field i32))))`)
	malformed := filepath.Join(t.TempDir(), "malformed.wasm")
	if err := os.WriteFile(malformed, []byte("not a wasm module"), 0o600); err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		argv       []string
		code       int
		stdout     string
		stderrHas  []string
		stdoutHas  []string
		emptyOut   bool
		stderrNone bool
	}{
		"call an export": {
			argv: []string{valid, "add", "i32:2", "i32:40"}, code: exitOK,
			stdout: "i32:42\n", stderrNone: true,
		},
		"unsigned spelling of a negative i32": {
			argv: []string{valid, "add", "i32:4294967295", "i32:1"}, code: exitOK,
			stdout: "i32:0\n",
		},
		"a function with no results prints nothing": {
			argv: []string{valid, "nothing"}, code: exitOK, emptyOut: true, stderrNone: true,
		},
		"list exports": {
			argv: []string{valid}, code: exitOK,
			stdout: "answer\nadd\ndivz\nnothing\n", stderrNone: true,
		},
		"invalid is refused, naming the rule": {
			argv: []string{invalid, "f"}, code: exitRefused,
			emptyOut: true, stderrHas: []string{"type mismatch"},
		},
		"malformed is refused": {
			argv: []string{malformed}, code: exitRefused, emptyOut: true,
		},
		// Grave #301 at the shell: a code of its own, and the message names the proposal so the
		// remedy — a gate flip, not an edit to the module — is legible without reading this source.
		"a gated proposal has its own code": {
			argv: []string{gated}, code: exitGated, emptyOut: true,
			stderrHas: []string{"gc", "gate"},
		},
		"a trap has its own code": {
			argv: []string{valid, "divz", "i32:1"}, code: exitTrap,
			emptyOut: true, stderrHas: []string{"integer divide by zero"},
		},
		"an unspellable argument is the caller's error": {
			argv: []string{valid, "add", "i32:1", "bogus:2"}, code: exitError,
			emptyOut: true, stderrHas: []string{"bogus"},
		},
		"an unknown export is the caller's error": {
			argv: []string{valid, "nosuch"}, code: exitError, emptyOut: true,
		},
		"a missing file is the caller's error": {
			argv: []string{filepath.Join(t.TempDir(), "absent.wasm")}, code: exitError, emptyOut: true,
		},
		"no arguments is a usage error": {
			argv: nil, code: exitUsage, emptyOut: true, stderrHas: []string{"usage: burroughs run"},
		},
	} {
		var out, errOut bytes.Buffer
		code := exitCode(runCmd(&out, &errOut, tc.argv))
		if code != tc.code {
			t.Errorf("%s: exit %d, want %d (stderr: %s)", name, code, tc.code, errOut.String())
		}
		if tc.stdout != "" && out.String() != tc.stdout {
			t.Errorf("%s: stdout %q, want %q", name, out.String(), tc.stdout)
		}
		if tc.emptyOut && out.Len() != 0 {
			t.Errorf("%s: stdout is %q, want nothing", name, out.String())
		}
		for _, want := range tc.stdoutHas {
			if !strings.Contains(out.String(), want) {
				t.Errorf("%s: stdout %q lacks %q", name, out.String(), want)
			}
		}
		for _, want := range tc.stderrHas {
			if !strings.Contains(errOut.String(), want) {
				t.Errorf("%s: stderr %q lacks %q", name, errOut.String(), want)
			}
		}
		if tc.stderrNone && errOut.Len() != 0 {
			t.Errorf("%s: stderr is %q, want nothing — a successful run has no diagnostics", name, errOut.String())
		}
	}
}

// TestRunPrintsResultsItCanReadBack closes the CLI's own round trip: the spelling `run` prints is the
// spelling `run` accepts.
//
// Asserted through the CLI rather than only through ParseValue, because that is where the property is
// *used* — the library round trip can hold while the CLI prints results through some other path. Same
// reason the coverage law names how a thing is called as a dimension of its own.
func TestRunPrintsResultsItCanReadBack(t *testing.T) {
	path := writeModule(t, "echo.wasm", `(module
		(func (export "i32") (param i32) (result i32) local.get 0)
		(func (export "i64") (param i64) (result i64) local.get 0)
		(func (export "f32") (param f32) (result f32) local.get 0)
		(func (export "f64") (param f64) (result f64) local.get 0))`)

	for _, arg := range []string{
		"i32:42", "i32:-1", "i64:-9223372036854775808", "i64:9223372036854775807",
		"f32:1.5", "f32:-inf", "f32:nan", "f32:nan:0x200000",
		"f64:1.5", "f64:inf", "f64:nan", "f64:nan:0x4000000000000",
	} {
		typ, _, _ := strings.Cut(arg, ":")
		var out, errOut bytes.Buffer
		if err := runCmd(&out, &errOut, []string{path, typ, arg}); err != nil {
			t.Errorf("run %s %s: %v", typ, arg, err)
			continue
		}
		if got := strings.TrimSpace(out.String()); got != arg {
			t.Errorf("run %s %s printed %q; the CLI cannot read back what it prints", typ, arg, got)
		}
	}
}
