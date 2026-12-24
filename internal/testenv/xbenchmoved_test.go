// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package testenv_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestXbenchPadCountsEveryMovedFunctionInWhateverOrderItsFilesAre is #1880's witness for
// `scripts/xbench-moved.sh`, the count `scripts/xbench-pad.sh` accepts a pad on.
//
// B3's run on janus (task 398) printed join's *"is not sorted"* warnings and then *"moves 492 of 496"*. The pad
// script sorted whole lines and join compared field 1, and under a UTF-8 locale that ignores punctuation in
// collation those two orders disagree, so join missed pairs and the count could only be low. The count now pairs
// lines by name in awk, so no order is assumed.
//
// **The arms:**
//   - **two files in different orders,** the base in C's order and the pad in the order a punctuation-blind
//     collation gives the same names. Two of them are the names janus's join warned on. All four moved, and the
//     count is 4;
//   - **a symbol in only one file** is not counted, which is what join did and what the pad script's "of $total"
//     reading assumes;
//   - **an unmoved symbol** is not counted;
//   - **a wrong argument count** is a usage error, never a count of 0.
//
// **Neuter, run** (2026-12-24, darwin/arm64): the awk line replaced by the old
// `join "$1" "$2" | awk '$2 != $3' | wc -l`. The first arm fails, counting 2 moved where 4 did, and the other
// three pass. That is darwin's join, which printed no warning, so the neuter fails here without the locale janus
// had: what loses the pairs is the order, not the warning.
func TestXbenchPadCountsEveryMovedFunctionInWhateverOrderItsFilesAre(t *testing.T) {
	script, absErr := filepath.Abs("../../scripts/xbench-moved.sh")
	if absErr != nil {
		t.Fatal(absErr)
	}
	work := t.TempDir()
	const g = "github.com/scttfrdmn/burroughs/internal/interp."

	write := func(name string, lines ...string) string {
		p := filepath.Join(work, name)
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// Through `sh`, as the other script witnesses here run theirs: Windows cannot exec a script by its path.
	run := func(args ...string) (string, error) {
		cmd := exec.Command("sh", append([]string{script}, args...)...)
		cmd.Env = append(os.Environ(), "LC_ALL=C")
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}

	cases := []struct {
		name      string
		base, pad []string
		want      string
	}{
		{
			name: "two orders",
			base: []string{g + "(*Instance).execFD.func1 32", g + "Instance.run 8", g + "init 0", g + "zeta 16"},
			pad:  []string{g + "init 1", g + "(*Instance).execFD.func1 33", g + "Instance.run 9", g + "zeta 17"},
			want: "4",
		},
		{
			name: "only in one",
			base: []string{g + "a 0", g + "b 0"},
			pad:  []string{g + "a 1", g + "c 5"},
			want: "1",
		},
		{
			name: "unmoved",
			base: []string{g + "a 0", g + "b 8"},
			pad:  []string{g + "b 8", g + "a 0"},
			want: "0",
		},
	}
	for i, tc := range cases {
		base := write(tc.name+".base", tc.base...)
		pad := write(tc.name+".pad", tc.pad...)
		got, err := run(base, pad)
		if err != nil {
			t.Fatalf("case %d (%s): xbench-moved.sh failed: %v\n%s", i, tc.name, err, got)
		}
		if got != tc.want {
			t.Errorf("case %d (%s): xbench-moved.sh counted %q moved, want %q", i, tc.name, got, tc.want)
		}
	}

	got, err := run(filepath.Join(work, "two orders.base"))
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 2 {
		t.Fatalf("one argument: want a usage error with exit 2, got err=%v, output %q", err, got)
	}
	if !strings.Contains(got, "usage:") {
		t.Errorf("one argument: the refusal does not say how to call it: %q", got)
	}
}
