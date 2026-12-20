// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
package testenv_test

import (
	"bufio"
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The census of contract §§2–8 for `GOOS=wasip3`, ADR 0191's instrument (K0 of the v0.24.0 plan, #1804).
//
// v4 answers contract §10.6 clause by clause (ADR 0190): each clause of §§2–8, for each of two `wasip3`
// profiles, is a reference host requirement or a Burroughs extension. The registry holds one row per clause
// and profile, and this control checks what a row claims:
//   - **a `requirement` names its witness,** a test function whose doc comment cites the clause and carries a
//     `NEUTER` line. A requirement cannot be recorded before the witness exists, and a witness renamed after
//     it was cited fails the PR that renames it;
//   - **an `extension` carries its reason;**
//   - **every row carries a citation,** the census reading on #1807 or the issue that will settle an `open`
//     row.
//
// **What it cannot check, stated up front:** whether the witness's place-read really shows its clause was
// reached, and whether the reading's enumeration of alternatives is complete. Both are judgments. The
// readings carry them, and this control checks only that a judgment was made and cited.
//
// **The vocabulary is the contract's,** read by `contractClauses` (clause_test.go) for top-level clauses and
// by contractSubclauseRE here, so an amendment that adds a clause to §§2–8 fails this control until the
// census reads it. No clause count is written in this file.
//
// NEUTERS: each failure of censusFindings is held permanently by TestTheCensusControlFailsEachWay, which
// feeds it one bad row per failure, rather than by a run recorded once. Two more were run against the real
// registry and contract (2026-12-20, darwin/arm64):
//   - drop the `M-2 threaded` row, and the control fails with *"M-2 threaded: no row"*;
//   - make contractSubclauseRE require `.**` as the top-level form does, and the sub-clause vacuity guard
//     fires, with every T-5.x row reported as naming a clause the contract does not define.

const censusPath = "internal/testenv/testdata/host-clause-census.tsv"

var (
	// contractSubclauseRE matches a sub-clause definition — `- **T-5.1 (detached by default).**`. The
	// top-level reader, contractClauseRE, requires `.**` straight after the number, so it does not see
	// these, and T-5's five sub-clauses were stamped one by one (ADR 0071), so each is a row of its own.
	contractSubclauseRE = regexp.MustCompile(`^- \*\*([A-Z][A-Za-z-]*-\d+\.\d+) \(`)

	// censusProfiles are ADR 0191's two `wasip3` profiles, on Scott's answer *"wasip3, two profiles"*.
	censusProfiles = []string{"single", "threaded"}

	censusClasses = map[string]bool{"requirement": true, "extension": true, "open": true}
)

// censusRow is one registry line.
type censusRow struct {
	line                                              int
	clause, profile, class, witness, citation, reason string
}

// censusClauses is the census's domain: every clause and sub-clause the contract defines in §§2–8.
func censusClauses(tb testing.TB) map[string]bool {
	tb.Helper()

	domain := map[string]bool{}
	for c, s := range contractClauses(tb) {
		if s >= 2 && s <= 8 {
			domain[c] = true
		}
	}

	blob, err := os.ReadFile(filepath.Join(repoRoot, contractDoc))
	if err != nil {
		tb.Fatalf("reading the contract at %s: %v", contractDoc, err)
	}
	section, subs := 0, 0
	for _, line := range strings.Split(string(blob), "\n") {
		if m := contractSectionRE.FindStringSubmatch(line); m != nil {
			section, _ = strconv.Atoi(m[1])
			continue
		}
		if m := contractSubclauseRE.FindStringSubmatch(line); m != nil && section >= 2 && section <= 8 {
			domain[m[1]] = true
			subs++
		}
	}
	// Vacuity for the second reader. §2 defines T-5's sub-clauses today, and a reader that silently
	// stopped matching their form would drop five rows from the domain while every other row passed.
	if subs == 0 {
		tb.Errorf("%s: no sub-clause matched %s in §§2–8. T-5.1 to T-5.5 are defined there in that form, "+
			"so the reader has stopped matching it, and the census would no longer ask for their rows",
			contractDoc, contractSubclauseRE)
	}
	return domain
}

// readCensus parses the registry: tab-separated, six fields, `#` lines and blank lines skipped.
func readCensus(tb testing.TB) []censusRow {
	tb.Helper()

	blob, err := os.ReadFile(filepath.Join(repoRoot, censusPath))
	if err != nil {
		tb.Fatalf("reading the census registry at %s: %v", censusPath, err)
	}
	var rows []censusRow
	sc := bufio.NewScanner(bytes.NewReader(blob))
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 6 {
			tb.Errorf("%s:%d: %d tab-separated fields, want 6 (clause, profile, class, witness, citation, "+
				"reason)", censusPath, n, len(f))
			continue
		}
		rows = append(rows, censusRow{n, f[0], f[1], f[2], f[3], f[4], f[5]})
	}
	if err := sc.Err(); err != nil {
		tb.Fatalf("scanning %s: %v", censusPath, err)
	}
	return rows
}

// witnessDoc returns the doc comment of the top-level function `name` in the repo-relative Go file `path`.
func witnessDoc(path, name string) (string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filepath.Join(repoRoot, path), nil, parser.ParseComments)
	if err != nil {
		return "", err
	}
	for _, d := range file.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name.Name == name {
			if fd.Doc == nil {
				return "", nil
			}
			return fd.Doc.Text(), nil
		}
	}
	return "", fmt.Errorf("no function %s in %s", name, path)
}

// citesClause reports whether text cites clause as a whole token. `T-5` is not cited by `T-5.1`, and `M-1`
// is not cited by `B-MM-1`, so the token must not continue into a sub-clause or start inside a longer one.
func citesClause(text, clause string) bool {
	for i := 0; ; {
		j := strings.Index(text[i:], clause)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(clause)
		before := start == 0 || !isClauseByte(text[start-1])
		if before && !continuesClause(text, end) {
			return true
		}
		i = start + 1
	}
}

// continuesClause reports whether the token ending at text[end] goes on into a longer clause ID: another digit
// (`Q-1` inside `Q-12`, a family the contract has never had) or a sub-clause (`T-5` inside `T-5.1`). A sentence's
// full stop after `T-5` does not.
func continuesClause(text string, end int) bool {
	if end == len(text) {
		return false
	}
	if isDigit(text[end]) {
		return true
	}
	return text[end] == '.' && end+1 < len(text) && isDigit(text[end+1])
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

func isClauseByte(b byte) bool {
	return isDigit(b) || b == '-' || b == '.' || (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

// censusFindings is the control's judgment, a pure function of the domain, the rows and a doc reader.
func censusFindings(domain map[string]bool, rows []censusRow, doc func(path, name string) (string, error)) []string {
	var out []string
	bad := func(r censusRow, format string, a ...any) {
		out = append(out, fmt.Sprintf("%s:%d: %s %s: ", censusPath, r.line, r.clause, r.profile)+
			fmt.Sprintf(format, a...))
	}

	seen := map[string][]int{}
	for _, r := range rows {
		if !domain[r.clause] {
			bad(r, "names a clause the contract does not define in §§2–8")
		}
		known := false
		for _, p := range censusProfiles {
			known = known || r.profile == p
		}
		if !known {
			bad(r, "profile %q is not one of ADR 0191's two, %v", r.profile, censusProfiles)
		}
		if !censusClasses[r.class] {
			bad(r, "class %q is not requirement, extension or open", r.class)
		}
		if blank(r.citation) {
			bad(r, "carries no citation: a classed row cites its census reading, and an open row the issue "+
				"that will settle it")
		}
		switch r.class {
		case "extension":
			if blank(r.reason) {
				bad(r, "is an extension with no reason (ADR 0190: an extension is recorded with its reason)")
			}
		case "requirement":
			path, name, ok := strings.Cut(r.witness, ":")
			if blank(r.witness) || !ok || path == "" || name == "" {
				bad(r, "is a requirement whose witness %q is not path/to/file_test.go:TestName", r.witness)
				break
			}
			text, err := doc(path, name)
			if err != nil {
				bad(r, "is a requirement whose witness %s does not resolve: %v", r.witness, err)
				break
			}
			if !citesClause(text, r.clause) {
				bad(r, "is a requirement whose witness %s does not cite %s in its doc comment", r.witness,
					r.clause)
			}
			if !strings.Contains(text, "NEUTER") {
				bad(r, "is a requirement whose witness %s carries no NEUTER line, so nothing records that "+
					"its reached-assertion fails when the clause is not reached (ADR 0190's second "+
					"condition)", r.witness)
			}
		}
		k := r.clause + "\t" + r.profile
		seen[k] = append(seen[k], r.line)
	}

	var clauses []string
	for c := range domain {
		clauses = append(clauses, c)
	}
	sort.Strings(clauses)
	for _, c := range clauses {
		for _, p := range censusProfiles {
			switch lines := seen[c+"\t"+p]; {
			case len(lines) == 0:
				out = append(out, fmt.Sprintf("%s: %s %s: no row. Every clause of §§2–8 is classed for "+
					"both profiles (ADR 0191)", censusPath, c, p))
			case len(lines) > 1:
				out = append(out, fmt.Sprintf("%s: %s %s: more than one row, at lines %v", censusPath, c, p,
					lines))
			}
		}
	}
	return out
}

func blank(s string) bool { s = strings.TrimSpace(s); return s == "" || s == "-" }

// TestEveryHostClauseIsCensused is ADR 0191's control over the registry. It prints the registry's classes
// per profile on every run, so the census's state is read from the instrument rather than written down.
func TestEveryHostClauseIsCensused(t *testing.T) {
	domain := censusClauses(t)
	rows := readCensus(t)
	for _, f := range censusFindings(domain, rows, witnessDoc) {
		t.Error(f)
	}

	counts := map[string]map[string]int{}
	for _, r := range rows {
		if counts[r.profile] == nil {
			counts[r.profile] = map[string]int{}
		}
		counts[r.profile][r.class]++
	}
	for _, p := range censusProfiles {
		t.Logf("census %s: %d clauses; requirement %d, extension %d, open %d", p, len(domain),
			counts[p]["requirement"], counts[p]["extension"], counts[p]["open"])
	}
}

// TestTheCensusControlFailsEachWay holds each of censusFindings' failures with a fixture, one bad row per
// failure, so the control's neuters are permanent rather than runs recorded once.
func TestTheCensusControlFailsEachWay(t *testing.T) {
	domain := map[string]bool{"T-1": true, "T-5": true, "T-5.1": true}
	good := func() []censusRow {
		var rows []censusRow
		n := 1
		for _, c := range []string{"T-1", "T-5", "T-5.1"} {
			for _, p := range censusProfiles {
				rows = append(rows, censusRow{n, c, p, "open", "-", "#1807", "K1 reads it"})
				n++
			}
		}
		return rows
	}
	docs := map[string]string{
		"w_test.go:TestGood":      "TestGood runs a fork-built guest (T-1).\n\nNEUTER, run: drop the spawn, and it fails.\n",
		"w_test.go:TestNoNeuter":  "TestNoNeuter runs a fork-built guest (T-1).\n",
		"w_test.go:TestSubOnly":   "TestSubOnly cites T-5.1 only.\n\nNEUTER, run: it fails.\n",
		"w_test.go:TestOtherOnly": "TestOtherOnly cites B-MM-1 only.\n\nNEUTER, run: it fails.\n",
	}
	doc := func(path, name string) (string, error) {
		if d, ok := docs[path+":"+name]; ok {
			return d, nil
		}
		return "", fmt.Errorf("no function %s in %s", name, path)
	}
	with := func(i int, edit func(*censusRow)) []censusRow {
		rows := good()
		edit(&rows[i])
		return rows
	}

	if f := censusFindings(domain, good(), doc); len(f) != 0 {
		t.Fatalf("the good fixture has findings, so every case below proves nothing: %v", f)
	}
	ok := with(0, func(r *censusRow) { r.class, r.witness = "requirement", "w_test.go:TestGood" })
	if f := censusFindings(domain, ok, doc); len(f) != 0 {
		t.Errorf("a requirement whose witness cites its clause and carries a NEUTER line has findings: %v", f)
	}

	cases := []struct {
		name string
		rows []censusRow
		want string
	}{
		{"a dropped row", good()[1:], "T-1 single: no row"},
		{"a duplicate row", append(good(), good()[0]), "more than one row"},
		// Q is a family the contract has never had, so the tree's clause-citation control
		// (TestEveryContractClauseCitationResolves) does not read this fixture as a dangling citation.
		{"an unknown clause", with(0, func(r *censusRow) { r.clause = "Q-1" }), "does not define"},
		{"an unknown profile", with(0, func(r *censusRow) { r.profile = "wasip1" }), "is not one of"},
		{"an unknown class", with(0, func(r *censusRow) { r.class = "vacuous" }), "is not requirement"},
		{"no citation", with(0, func(r *censusRow) { r.citation = "-" }), "no citation"},
		{
			"an extension with no reason", with(0, func(r *censusRow) { r.class, r.reason = "extension", "" }),
			"no reason",
		},
		{
			"a requirement with no witness", with(0, func(r *censusRow) { r.class = "requirement" }),
			"is not path/to/file_test.go:TestName",
		},
		{
			"a requirement whose witness is missing",
			with(0, func(r *censusRow) { r.class, r.witness = "requirement", "w_test.go:TestGone" }),
			"does not resolve",
		},
		{
			"a requirement whose witness has no NEUTER line",
			with(0, func(r *censusRow) { r.class, r.witness = "requirement", "w_test.go:TestNoNeuter" }),
			"no NEUTER line",
		},
		{
			"T-5 claimed by a witness citing only T-5.1",
			with(2, func(r *censusRow) { r.class, r.witness = "requirement", "w_test.go:TestSubOnly" }),
			"does not cite T-5 ",
		},
		{
			"T-1 claimed by a witness citing only B-MM-1",
			with(0, func(r *censusRow) { r.class, r.witness = "requirement", "w_test.go:TestOtherOnly" }),
			"does not cite T-1 ",
		},
	}
	for _, c := range cases {
		f := censusFindings(domain, c.rows, doc)
		hit := false
		for _, s := range f {
			hit = hit || strings.Contains(s, c.want)
		}
		if !hit {
			t.Errorf("%s: no finding contains %q; findings: %v", c.name, c.want, f)
		}
	}
}
