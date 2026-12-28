package testenv_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// citecheck reads a ported file's upstream text as upstream's, and its `Changed for Burroughs`
// comments as this repo's (#1852). The fixture is a two-commit repository whose second commit adds a
// ported file and a file of this repo's own. Every probe is an ADR citation, which resolves offline
// against a `docs/decisions/` the fixture does not have, so a scanned probe prints a FAIL row naming
// its number and a skipped one prints nothing:
//
//   - 9997, in the ported file's upstream text: must not be scanned;
//   - 9999, in the ported file's marked comment: must be scanned;
//   - 9998, in the plain file: must be scanned.
//
// The ported file also carries an arm64 immediate, which is the specimen. It is assembled at run time,
// because this file is in the diff citecheck reads, and spelling it here would cite issue zero.
//
// Neuter, run (2026-12-24, darwin/arm64): with the ported arm's `if [ -n "$ported" ]` made false, 9997
// appears and the immediate goes to `gh` for resolution. Re-run (2026-12-28) once 9997 was judged by its
// row: the neuter printed the probe's FAIL row, and the test failed on it. The row is not spelled here,
// because citecheck would read it in this file's own diff as a citation (#1918).
func TestCitecheckReadsAPortedFilesMarkedCommentsAndNotItsUpstreamText(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t",
			"GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		if out, gerr := cmd.CombinedOutput(); gerr != nil {
			t.Fatalf("git %v: %v\n%s", args, gerr, out)
		}
	}
	write := func(name, body string) {
		t.Helper()
		if werr := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); werr != nil {
			t.Fatal(werr)
		}
	}
	// Every probe is assembled here, like the immediate: a citation spelled whole in this file is one
	// citecheck reads in this repo's own diff, and it failed the gate the first time this test landed.
	immediate := "#" + "0"
	const upstream, marked, plain = "9997", "9999", "9998"
	cite := func(n string) string { return "ADR " + n }
	row := func(n string) string { return "decision " + n }
	git("init", "-q", "-b", "main")
	write("README", "fixture\n")
	git("add", "README")
	git("commit", "-q", "-m", "base")
	write("p.go", "// Copyright 2020-2023 wazero authors. Licensed under the Apache License, Version 2.0.\n"+
		"// Modified for Burroughs from wazero v1.12.0, p.go.\n"+
		"package p\n\n"+
		"// lsr xn, xm, "+immediate+", and "+cite(upstream)+" is upstream text.\n"+
		"var a = 1\n\n"+
		"// Changed for Burroughs: this comment is ours, and it cites\n"+
		"// "+cite(marked)+".\n"+
		"var b = 2\n")
	write("q.go", "package p\n\n// This file is ours, and it cites "+cite(plain)+".\nvar c = 3\n")
	git("add", "p.go", "q.go")
	git("commit", "-q", "-m", "add")

	// A `gh` that fails every call, so nothing here can reach the network, and a probe that leaked
	// into issue resolution fails loudly instead of resolving.
	shim := t.TempDir()
	if werr := os.WriteFile(filepath.Join(shim, "gh"), []byte("#!/bin/sh\nexit 1\n"), 0o755); werr != nil {
		t.Fatal(werr)
	}
	cmd := exec.Command("sh", filepath.Join(repo, "scripts", "citecheck.sh"), "HEAD")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PATH="+shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	raw, err := cmd.CombinedOutput()
	out := string(raw)
	var ee *exec.ExitError
	if err == nil || !errors.As(err, &ee) {
		t.Fatalf("citecheck.sh exited %v over a fixture with two unresolvable ADR citations, want a "+
			"non-zero exit:\n%s", err, out)
	}
	if !strings.Contains(out, row(marked)) {
		t.Errorf("the ported file's `Changed for Burroughs` comment was not scanned: no row for its "+
			"probe %s:\n%s", marked, out)
	}
	if !strings.Contains(out, row(plain)) {
		t.Errorf("the plain file was not scanned: no row for its probe %s:\n%s", plain, out)
	}
	// Judged by its row, as the other two probes are. The bare number matched a fixture commit's SHA once,
	// `d99997a` in citecheck's summary line, with no row naming it (#1918).
	if strings.Contains(out, row(upstream)) {
		t.Errorf("the ported file's upstream text was scanned: a row names its probe %s:\n%s", upstream, out)
	}
	if strings.Contains(out, immediate) {
		t.Errorf("the ported file's arm64 immediate was read as an issue citation:\n%s", out)
	}
	if !strings.Contains(out, "in 1 ported upstream file(s) not") {
		t.Errorf("the skipped population was not named, so the gap cannot be priced:\n%s", out)
	}
}
