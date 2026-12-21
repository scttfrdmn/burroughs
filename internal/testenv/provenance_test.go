// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
package testenv_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// # Every built fixture is the build its PROVENANCE records (H1 of the v0.24.0 plan, #1808)
//
// A fixture whose bytes were built rather than written, a fork-built Go guest or a cargo-built component, carries
// a PROVENANCE beside it that records the recipe and the bytes it produced. Nothing checked the second half: a
// rebuild committed without its record, or a record edited without its rebuild, left a PROVENANCE describing bytes
// the tree no longer holds. v4's witnesses rest on these files (ADR 0191), so a stale record is a stale oracle.
//
// **The rule is one-directional and parses nothing.** For every `.wasm` in a directory that holds a PROVENANCE, that
// PROVENANCE's text must contain the file's actual sha256 and its byte count as a whole number. The files record
// hashes in several forms (an indented record, an inline `name sha256 <hex>, <n> bytes` line, a `core:` line), and
// they keep superseded records and the hashes of neuter builds that are not committed. A parser for one form
// misattributes the others, and the first prototype of this control credited `../p3cat.stdin`'s hash to
// `p3cat.wasm`. A hash is its own key: if the committed bytes' sha256 appears in the text, the text recorded these
// bytes. A recorded hash with no committed file is history and is not checked.
//
// **What it cannot check is stated:** whether the recipe the record describes still builds those bytes. That is a
// rebuild's question, which each PROVENANCE answers in prose ("built twice … compared with cmp"). Its domain is the
// `.wasm` files in a PROVENANCE's own directory, so an input it records elsewhere, such as `../p3cat.stdin`, is
// outside it.
//
// **Its first run found one stale record.** clause3's two guests matched none of the four hash pairs their
// PROVENANCE records: its last section said the committed hashes were "recorded by the committing slice", and no
// commit records them. The repair records the committed files' own hashes, with a note that no rebuild was tried.
//
// NEUTERS, run against the real tree (2026-12-20):
//   - flip one hex digit of p3multim.wasm's recorded sha256 in forkp3/PROVENANCE: the control fails naming
//     internal/component/testdata/forkp3/p3multim.wasm;
//   - delete goswitch020.wasm's `bytes:` line: the control fails naming that file's byte count.
//
// The pure function's every finding is also fed a bad case by TestTheProvenanceControlFailsEachWay.

// fixture is one committed built file and the text of the PROVENANCE beside it.
type fixture struct {
	path       string // repo-relative, slash-separated
	sha256     string
	size       int
	provenance string // the PROVENANCE's repo-relative path
}

// provenanceFindings is the control's judgment over parsed inputs: texts maps a PROVENANCE's path to its contents.
func provenanceFindings(fixtures []fixture, texts map[string]string) []string {
	var out []string
	for _, f := range fixtures {
		text, ok := texts[f.provenance]
		if !ok {
			out = append(out, fmt.Sprintf("%s: its PROVENANCE %s was not read", f.path, f.provenance))
			continue
		}
		if !strings.Contains(text, f.sha256) {
			out = append(out, fmt.Sprintf("%s: %s does not record its sha256 %s, so the record describes other "+
				"bytes than the committed ones", f.path, f.provenance, f.sha256))
		}
		if !regexp.MustCompile(`\b` + strconv.Itoa(f.size) + `\b`).MatchString(text) {
			out = append(out, fmt.Sprintf("%s: %s does not record its byte count %d", f.path, f.provenance, f.size))
		}
	}
	return out
}

// readFixtures walks each package's testdata for PROVENANCE files and hashes every `.wasm` beside each one.
//
// The roots are `internal/*/testdata`, because that is where a fixture lives and skipWalkDir excludes `testdata`
// from every other walk here. Below a root the shared boundary holds, so a nested copy of the tree is not read.
func readFixtures(tb testing.TB) ([]fixture, map[string]string) {
	tb.Helper()
	texts := map[string]string{}
	var fixtures []fixture
	roots, err := filepath.Glob(filepath.Join(repoRoot, "internal", "*", "testdata"))
	if err != nil {
		tb.Fatalf("globbing internal/*/testdata: %v", err)
	}
	for _, root := range roots {
		fixtures = append(fixtures, walkFixtures(tb, root, texts)...)
	}
	sort.Slice(fixtures, func(i, j int) bool { return fixtures[i].path < fixtures[j].path })
	return fixtures, texts
}

// walkFixtures reads one testdata root's PROVENANCE files into texts and returns the fixtures beside them.
func walkFixtures(tb testing.TB, root string, texts map[string]string) []fixture {
	tb.Helper()
	var fixtures []fixture
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && skipWalkDir(d) {
				return fs.SkipDir
			}
			return nil
		}
		if d.Name() != "PROVENANCE" {
			return nil
		}
		rel, err := filepath.Rel(repoRoot, path)
		if err != nil {
			return err
		}
		prov := filepath.ToSlash(rel)
		blob, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		texts[prov] = string(blob)
		entries, err := os.ReadDir(filepath.Dir(path))
		if err != nil {
			return err
		}
		for _, e := range entries {
			if e.IsDir() || filepath.Ext(e.Name()) != ".wasm" {
				continue
			}
			bs, err := os.ReadFile(filepath.Join(filepath.Dir(path), e.Name()))
			if err != nil {
				return err
			}
			sum := sha256.Sum256(bs)
			fixtures = append(fixtures, fixture{
				path:       filepath.ToSlash(filepath.Join(filepath.Dir(rel), e.Name())),
				sha256:     hex.EncodeToString(sum[:]),
				size:       len(bs),
				provenance: prov,
			})
		}
		return nil
	})
	if err != nil {
		tb.Fatalf("walking %s for PROVENANCE files: %v", root, err)
	}
	return fixtures
}

// TestEveryProvenanceRecordsItsCommittedBytes is H1's control (#1808).
func TestEveryProvenanceRecordsItsCommittedBytes(t *testing.T) {
	fixtures, texts := readFixtures(t)
	// Vacuity: a walk that found nothing would pass every rule. The tree has held fork-built fixtures since
	// v0.12.0, so none found means the walk is looking in the wrong place.
	if len(texts) == 0 || len(fixtures) == 0 {
		t.Fatalf("found %d PROVENANCE files and %d fixtures under internal/: the walk checks nothing", len(texts),
			len(fixtures))
	}
	for _, f := range provenanceFindings(fixtures, texts) {
		t.Error(f)
	}
	t.Logf("%d fixtures under %d PROVENANCE files", len(fixtures), len(texts))
}

// TestTheProvenanceControlFailsEachWay feeds provenanceFindings one bad case per finding, so each neuter is
// permanent rather than a run recorded once.
func TestTheProvenanceControlFailsEachWay(t *testing.T) {
	const sum = "4df7d18f274961499f201f41b8609814bb674f97d43e4c02442fe346b03e4d92"
	good := fixture{path: "d/g.wasm", sha256: sum, size: 2667491, provenance: "d/PROVENANCE"}
	text := "  g.wasm\n    sha256: " + sum + "\n    bytes:  2667491\n"
	if f := provenanceFindings([]fixture{good}, map[string]string{"d/PROVENANCE": text}); len(f) != 0 {
		t.Fatalf("a fixture whose record holds its sha256 and byte count has findings: %v", f)
	}
	inline := "    g.wasm sha256 " + sum + ", 2667491 bytes\n"
	if f := provenanceFindings([]fixture{good}, map[string]string{"d/PROVENANCE": inline}); len(f) != 0 {
		t.Fatalf("the inline record form has findings: %v", f)
	}
	for _, c := range []struct {
		name  string
		text  string
		texts bool
		want  string
	}{
		{"a flipped hash", strings.Replace(text, "4df7", "4df8", 1), true, "does not record its sha256"},
		{"no byte count", strings.Replace(text, "2667491", "-", 1), true, "does not record its byte count"},
		{
			"a byte count inside a longer number", strings.Replace(text, "2667491", "26674910", 1), true,
			"does not record its byte count",
		},
		{"no PROVENANCE read", text, false, "was not read"},
	} {
		texts := map[string]string{}
		if c.texts {
			texts["d/PROVENANCE"] = c.text
		}
		f := provenanceFindings([]fixture{good}, texts)
		if len(f) != 1 || !strings.Contains(f[0], c.want) || !strings.Contains(f[0], "d/g.wasm") {
			t.Errorf("%s: findings %v, want one naming d/g.wasm and %q", c.name, f, c.want)
		}
	}
}
