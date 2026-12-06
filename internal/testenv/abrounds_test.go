// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package testenv_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestABRoundsKeysEachRowByNameAndRound is #1534's witness for `scripts/abrounds.sh`, the per-round table
// `scripts/ab.sh` prints after benchstat.
//
// ab.sh's table took an arm's r-th `Benchmark` line to be round r. A round runs each arm once at `-count=1`,
// and a package with several sub-benchmarks writes one line per row in that run, so F0's callbench, with
// eight rows, had its round 1 printed as rounds 1–8 of one row. The table is now one block per benchmark, and
// a row's round is its occurrence count within its arm's log.
//
// **Driven over fake arm logs, not a real run**, for abtoolchain_test.go's reason: a real run's values cannot
// be chosen. Here every value encodes its arm, its row and its round (arm·1000 + row·100 + round), so a
// mislabelled cell names exactly which of the three it got wrong. Each round's run also writes the header and
// trailer lines a real `-test.bench` run does, and a custom metric after `ns/op`, as callbench's TailChain
// row has, and the logs sit under a directory with a space in it, as the scratch volume's do.
//
// The arms:
//   - two arms writing three rows per round, over four rounds, print three blocks with every cell its own;
//   - one row per round prints one block, which is the table's old shape with the row named above it;
//   - an arm that skipped a row in one round is refused by name, with no table, because its k-th line of that
//     row is no longer round k;
//   - a row only one arm wrote is refused by name;
//   - a loads file with a line short of the round count is refused.
//
// **The script is read before it is run, so `go test`'s cache keys on it.** The cache records the files a test
// opens, and a script handed to `sh` is opened by `sh`, not by the test. Without the read, an edit to the
// script, a neuter included, is answered with the verdict cached before the edit. That is how this test's
// first neuter run passed. The gates are not exposed: `make test`, `strict` and `test-endtable` pass
// `-shuffle=on`, which is outside the cacheable flag set, so they never read a cached verdict. A direct
// `go test -run`, which is how a neuter is run, does.
//
// **Neuter, run** (2026-12-05, darwin/arm64). Applied to the script, run with `-count=1`, and reverted: the
// row's round keyed by its line within the arm's log, the old table's rule (`k = ++line[a]` after the
// per-name count). The three-row arm fails with `Leaf round 2 reads "2\t0.2\t\t", want "2\t0.2\t1102\t2102"`:
// Leaf's second row is the arm's fourth line, so round 2 has no Leaf value. The other four arms pass, as they
// must: the refusals count per name either way, and with one row per round the two keys agree.
func TestABRoundsKeysEachRowByNameAndRound(t *testing.T) {
	script, err := filepath.Abs("../../scripts/abrounds.sh")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(script); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "with space")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	value := func(arm, row, round int) int { return arm*1000 + row*100 + round }

	// writeLog writes arm armIdx's log: one `-test.bench` run per round, each writing every row in rows unless
	// skip(row, round) says that round's run did not write it. Its path holds the space.
	writeLog := func(t *testing.T, name string, armIdx int, rows []string, rounds int, skip func(row, round int) bool) string {
		t.Helper()
		var b strings.Builder
		for r := 1; r <= rounds; r++ {
			b.WriteString("goos: linux\ngoarch: amd64\npkg: example.com/arm\ncpu: fake\n")
			for i, row := range rows {
				if skip != nil && skip(i+1, r) {
					continue
				}
				fmt.Fprintf(&b, "BenchmarkCall/%s-8\t  300\t%d ns/op\t0 B/op\t0 allocs/call\n", row, value(armIdx, i+1, r))
			}
			b.WriteString("PASS\n")
		}
		path := filepath.Join(dir, fmt.Sprintf("%s-%s.txt", t.Name()[strings.LastIndex(t.Name(), "/")+1:], name))
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	writeLoads := func(t *testing.T, n int) string {
		t.Helper()
		var b strings.Builder
		for r := 1; r <= n; r++ {
			fmt.Fprintf(&b, "0.%d\n", r)
		}
		path := filepath.Join(dir, t.Name()[strings.LastIndex(t.Name(), "/")+1:]+"-loads.txt")
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}

	// run invokes the script. ok is false for a non-zero exit, and a script that could not be started at all
	// is fatal rather than a refusal.
	run := func(t *testing.T, args ...string) (stdout, stderr string, ok bool) {
		t.Helper()
		cmd := exec.Command("sh", append([]string{script}, args...)...)
		var o, e strings.Builder
		cmd.Stdout, cmd.Stderr = &o, &e
		if err := cmd.Run(); err != nil {
			var ee *exec.ExitError
			if !errors.As(err, &ee) {
				t.Fatalf("abrounds.sh could not be run at all (%v), which is not a refusal:\n%s", err, e.String())
			}
			if ee.ExitCode() != 2 {
				t.Fatalf("abrounds.sh exited %d, where a refusal exits 2:\n%s", ee.ExitCode(), e.String())
			}
			return o.String(), e.String(), false
		}
		return o.String(), e.String(), true
	}

	// wantTable asserts every block and cell: one block per row, in order, each with a header naming the arms
	// and one line per round carrying that round's load and each arm's value for that row and round.
	wantTable := func(t *testing.T, out string, arms, rows []string, rounds int) {
		t.Helper()
		blocks := strings.Split(strings.TrimRight(out, "\n"), "\n\n")
		if len(blocks) != len(rows) {
			t.Fatalf("the table has %d block(s) for %d row(s):\n%s", len(blocks), len(rows), out)
		}
		for i, row := range rows {
			lines := strings.Split(blocks[i], "\n")
			if want := "BenchmarkCall/" + row + "-8"; lines[0] != want {
				t.Fatalf("block %d is headed %q, want %q:\n%s", i+1, lines[0], want, out)
			}
			if want := "round\tload\t" + strings.Join(arms, "\t"); lines[1] != want {
				t.Fatalf("block %d's columns are %q, want %q", i+1, lines[1], want)
			}
			if len(lines) != 2+rounds {
				t.Fatalf("block %d has %d round line(s), want %d:\n%s", i+1, len(lines)-2, rounds, blocks[i])
			}
			for r := 1; r <= rounds; r++ {
				cells := []string{strconv.Itoa(r), fmt.Sprintf("0.%d", r)}
				for a := range arms {
					cells = append(cells, strconv.Itoa(value(a+1, i+1, r)))
				}
				if want := strings.Join(cells, "\t"); lines[1+r] != want {
					t.Fatalf("%s round %d reads %q, want %q (a cell is arm·1000 + row·100 + round)", row, r, lines[1+r], want)
				}
			}
		}
	}

	t.Run("three_rows_per_round_print_one_block_per_row", func(t *testing.T) {
		rows := []string{"Leaf", "Nested", "Fib"}
		base := writeLog(t, "base", 1, rows, 4, nil)
		head := writeLog(t, "head", 2, rows, 4, nil)
		out, errOut, ok := run(t, "4", writeLoads(t, 4), "base="+base, "head="+head)
		if !ok {
			t.Fatalf("two clean arms were refused:\n%s", errOut)
		}
		wantTable(t, out, []string{"base", "head"}, rows, 4)
	})

	t.Run("one_row_per_round_prints_one_block", func(t *testing.T) {
		rows := []string{"Leaf"}
		base := writeLog(t, "base", 1, rows, 3, nil)
		head := writeLog(t, "head", 2, rows, 3, nil)
		null := writeLog(t, "null", 3, rows, 3, nil)
		out, errOut, ok := run(t, "3", writeLoads(t, 3), "base="+base, "head="+head, "null="+null)
		if !ok {
			t.Fatalf("three clean arms were refused:\n%s", errOut)
		}
		wantTable(t, out, []string{"base", "head", "null"}, rows, 3)
	})

	t.Run("a_row_skipped_in_one_round_is_refused", func(t *testing.T) {
		rows := []string{"Leaf", "Nested"}
		base := writeLog(t, "base", 1, rows, 4, nil)
		head := writeLog(t, "head", 2, rows, 4, func(row, round int) bool { return row == 2 && round == 3 })
		out, errOut, ok := run(t, "4", writeLoads(t, 4), "base="+base, "head="+head)
		if ok {
			t.Fatalf("an arm that wrote Nested three times over four rounds was given a table:\n%s", out)
		}
		if want := "arm head wrote 3 BenchmarkCall/Nested-8 row(s) over 4 round(s)"; !strings.Contains(errOut, want) {
			t.Fatalf("the refusal does not say %q:\n%s", want, errOut)
		}
		if out != "" {
			t.Fatalf("a refusal printed a table anyway:\n%s", out)
		}
	})

	t.Run("a_row_only_one_arm_wrote_is_refused", func(t *testing.T) {
		base := writeLog(t, "base", 1, []string{"Leaf", "Ref"}, 2, nil)
		head := writeLog(t, "head", 2, []string{"Leaf"}, 2, nil)
		out, errOut, ok := run(t, "2", writeLoads(t, 2), "base="+base, "head="+head)
		if ok {
			t.Fatalf("a row only base wrote was given a table:\n%s", out)
		}
		if want := "arm head wrote 0 BenchmarkCall/Ref-8 row(s) over 2 round(s)"; !strings.Contains(errOut, want) {
			t.Fatalf("the refusal does not say %q:\n%s", want, errOut)
		}
	})

	t.Run("a_loads_file_short_of_the_rounds_is_refused", func(t *testing.T) {
		rows := []string{"Leaf"}
		base := writeLog(t, "base", 1, rows, 3, nil)
		head := writeLog(t, "head", 2, rows, 3, nil)
		_, errOut, ok := run(t, "3", writeLoads(t, 2), "base="+base, "head="+head)
		if ok {
			t.Fatal("a loads file with two lines for three rounds was given a table")
		}
		if want := "the loads file has 2 line(s) for 3 round(s)"; !strings.Contains(errOut, want) {
			t.Fatalf("the refusal does not say %q:\n%s", want, errOut)
		}
	})
}
