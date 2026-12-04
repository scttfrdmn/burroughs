// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package testenv_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// TestABRefusesAComparisonAcrossToolchains is #1468's witness for `scripts/abtoolchain.sh`, the check that
// `scripts/ab.sh` makes over the toolchain that built each arm.
//
// The janus A/Bs ran on janus's installed go1.27.0, not on go.mod's `toolchain go1.26.11`, and no task recorded
// which. ab.sh now records each arm's `go version` and refuses two cases: arms built by two toolchains, unless
// --toolchain-skew is given, and an arm built off its own go.mod's pin, unless --off-pin names a reason.
//
// **The check is driven here, not ab.sh whole.** A whole run builds two test binaries and runs its rounds on
// whatever toolchain is installed, so the two versions this needs could not be chosen. The check is therefore a
// script of its own, which ab.sh calls on every arm it builds. Here it runs against two fake `go` commands, one
// printing go1.26.11 and one go1.27.0. Each arm's is first on PATH while that arm is recorded, over an arm tree
// whose go.mod pin is chosen per case.
//
// The arms:
//   - two arms on one toolchain that is each one's pin pass, and both are in the record;
//   - two arms each on its own pin, where the pins differ, are refused by name, and pass with --toolchain-skew,
//     which is recorded. v0.15.0's go1.26.9 against a later go1.26.11 is the real case. The arm-log lines
//     differ here, so this is also where each is asserted not to be a benchstat `key: value` line;
//   - two arms on one toolchain that is not their pin are refused by name, and pass with --off-pin, whose reason
//     is recorded. An empty reason is refused;
//   - an arm whose `go version` fails is refused as a toolchain that cannot be selected, which is what a lab
//     host without the pinned toolchain installed will print.
//
// The skew arm keeps both arms on their own pins so that only the skew check can refuse it. With an arm off its
// pin, the off-pin check would refuse it too, and a neuter of the skew check would still pass this test.
//
// **Neuters, run** (2026-12-03, darwin/arm64). Each was applied to the script, run, and reverted:
//   - the skew check removed, its `if [ "$_nvers" -gt 1 ]` made `if false`. The skew arm fails with "a
//     comparison across two toolchains ran", the script having printed `toolchains: base go1.26.11, head
//     go1.27.0` as a pass. The other three arms pass;
//   - the off-pin check removed, its `if [ -n "$_off" ]` made `if false`. The off-pin arm fails with "a
//     comparison off the pin ran", over `toolchains: base go1.27.0, head go1.27.0`. The other three arms pass.
//
// Each refusal assertion is fatal, so a neutered arm stops at it and its licence half does not run.
func TestABRefusesAComparisonAcrossToolchains(t *testing.T) {
	script, err := filepath.Abs("../../scripts/abtoolchain.sh")
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()

	// shim writes a directory whose `go` prints body, and returns the directory.
	shim := func(name, body string) string {
		dir := filepath.Join(work, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "go"), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	shims := map[string]string{}
	for _, v := range []string{"go1.26.11", "go1.27.0"} {
		shims[v] = shim("shim-"+v, "echo 'go version "+v+" linux/amd64'\n")
	}

	// tree writes an arm's source tree, whose go.mod pins pin.
	tree := func(t *testing.T, pin string) string {
		t.Helper()
		dir := t.TempDir()
		mod := "module example.com/arm\n\ngo 1.26\n\ntoolchain " + pin + "\n"
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	// run invokes the script with path, when set, first on PATH. ok is false for a non-zero exit, and a script
	// that could not be started at all is fatal rather than a refusal.
	run := func(t *testing.T, path string, args ...string) (out string, ok bool) {
		t.Helper()
		cmd := exec.Command("sh", append([]string{script}, args...)...)
		cmd.Env = os.Environ()
		if path != "" {
			cmd.Env = append(cmd.Env, "PATH="+path+string(os.PathListSeparator)+os.Getenv("PATH"))
		}
		b, err := cmd.CombinedOutput()
		if err != nil {
			var ee *exec.ExitError
			if !errors.As(err, &ee) {
				t.Fatalf("abtoolchain.sh could not be run at all (%v), which is not a refusal:\n%s", err, b)
			}
			return string(b), false
		}
		return string(b), true
	}

	// record writes a two-arm record: base built by baseGo over a tree pinning basePin, and head likewise.
	record := func(t *testing.T, baseGo, basePin, headGo, headPin string) string {
		t.Helper()
		file := filepath.Join(t.TempDir(), "toolchains.txt")
		for _, a := range []struct{ arm, goV, pin string }{{"base", baseGo, basePin}, {"head", headGo, headPin}} {
			if out, ok := run(t, shims[a.goV], "record", a.arm, tree(t, a.pin), file); !ok {
				t.Fatalf("recording arm %s failed:\n%s", a.arm, out)
			}
		}
		return file
	}
	read := func(t *testing.T, file string) string {
		t.Helper()
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	t.Run("arms_on_one_toolchain_that_is_their_pin_pass", func(t *testing.T) {
		file := record(t, "go1.26.11", "go1.26.11", "go1.26.11", "go1.26.11")
		if out, ok := run(t, "", "judge", file); !ok {
			t.Fatalf("two arms on one toolchain, each on its own pin, were refused:\n%s", out)
		}
		rec := read(t, file)
		for _, arm := range []string{"base", "head"} {
			if !strings.Contains(rec, arm+"\tgo1.26.11\tgo1.26.11\t") {
				t.Errorf("the record has no go1.26.11 line for arm %s:\n%s", arm, rec)
			}
		}
	})

	t.Run("arms_on_two_toolchains_are_refused_unless_licensed", func(t *testing.T) {
		file := record(t, "go1.26.11", "go1.26.11", "go1.27.0", "go1.27.0")
		out, ok := run(t, "", "judge", file)
		if ok {
			t.Fatalf("a comparison across two toolchains ran:\n%s", out)
		}
		if !strings.Contains(out, "the arms were built by different toolchains (base go1.26.11, head go1.27.0)") {
			t.Errorf("the skewed arms were refused, but not for their skew:\n%s", out)
		}
		if out, ok := run(t, "", "judge", file, "--toolchain-skew"); !ok {
			t.Fatalf("--toolchain-skew did not license the skew:\n%s", out)
		}
		if rec := read(t, file); !strings.Contains(rec, "# toolchain skew, licensed by --toolchain-skew: base go1.26.11, head go1.27.0") {
			t.Errorf("the licensed skew is not in the record:\n%s", rec)
		}
		// benchstat takes a line as configuration only when its first character is lower case, and it splits
		// its table on a configuration value that differs between arm logs. These two lines differ.
		for _, arm := range []string{"base", "head"} {
			line, ok := run(t, "", "logline", arm, file)
			if !ok {
				t.Fatalf("arm %s has no log line:\n%s", arm, line)
			}
			line = strings.TrimSpace(line)
			if r, _ := utf8.DecodeRuneInString(line); !unicode.IsUpper(r) || strings.Contains(line, ":") {
				t.Errorf("arm %s's log line %q could be read by benchstat as a `key: value` configuration line", arm, line)
			}
		}
	})

	t.Run("arms_off_their_pin_are_refused_unless_a_reason_is_given", func(t *testing.T) {
		file := record(t, "go1.27.0", "go1.26.11", "go1.27.0", "go1.26.11")
		out, ok := run(t, "", "judge", file)
		if ok {
			t.Fatalf("a comparison off the pin ran:\n%s", out)
		}
		if !strings.Contains(out, "an arm was not built by the toolchain its own go.mod pins: base built by go1.27.0, its go.mod pins go1.26.11") {
			t.Errorf("the off-pin arms were refused, but not for being off their pin:\n%s", out)
		}
		if out, ok := run(t, "", "judge", file, "--off-pin", ""); ok || !strings.Contains(out, "--off-pin needs a reason") {
			t.Errorf("an empty --off-pin reason was not refused for being empty:\n%s", out)
		}
		const reason = "base predates the pin's last move"
		if out, ok := run(t, "", "judge", file, "--off-pin", reason); !ok {
			t.Fatalf("--off-pin did not license the arms off their pin:\n%s", out)
		}
		if rec := read(t, file); !strings.Contains(rec, "Reason given: "+reason) {
			t.Errorf("the --off-pin reason is not in the record:\n%s", rec)
		}
	})

	t.Run("an_arm_whose_toolchain_cannot_be_selected_is_refused_as_that", func(t *testing.T) {
		broken := shim("shim-unavailable", "echo 'go: download go1.26.11 for linux/amd64: toolchain not available' >&2\nexit 1\n")
		file := filepath.Join(t.TempDir(), "toolchains.txt")
		out, ok := run(t, broken, "record", "base", tree(t, "go1.26.11"), file)
		if ok {
			t.Fatalf("an arm whose go version failed was recorded:\n%s", out)
		}
		if !strings.Contains(out, "the toolchain that would build this arm cannot be selected on this host") ||
			!strings.Contains(out, "toolchain not available") {
			t.Errorf("the failure does not name the toolchain, or does not quote the go command:\n%s", out)
		}
	})
}
