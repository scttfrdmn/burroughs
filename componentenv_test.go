// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package burroughs_test

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs"
)

const (
	envPairsWasm    = "internal/component/testdata/env-pairs.wasm"
	envPairsReading = "internal/component/testdata/env-pairs.reading"
)

// envPairsGranted is the reading's `granted` environment, wasmtime's `--env A=1 --env B=x=y --env C=`, as Env entries.
var envPairsGranted = []string{"A=1", "B=x=y", "C="}

// envReading is the value env-pairs.reading records for key, a line `<key>: <value>`.
func envReading(t *testing.T, key string) int {
	t.Helper()
	b, err := os.ReadFile(envPairsReading)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, key+": "); ok {
			n, err := strconv.Atoi(v)
			if err != nil {
				t.Fatalf("%s: %q: %v", envPairsReading, line, err)
			}
			return n
		}
	}
	t.Fatalf("%s has no line %q", envPairsReading, key+": ")
	return 0
}

// TestComponentEnvReachesBothConfiguredPaths is ComponentConfig.Env at the public boundary (ADR 0170, Scott's "Add
// Env" on #1621): Run and LoadComponent each give the component its environment as wasmtime 49.0.3 does, each entry
// split at its first "=", in order; the zero value and the bare LoadComponent give none. env-pairs.wasm's env-check
// names the first step that differs from ("A","1"), ("B","x=y"), ("C",""), and its run returns ok exactly when none
// does. Every row's want is env-pairs.reading's.
//
// Neutered, run: getEnvironment lowering an empty list, and both granted rows read 1, the reordered row 1. Either
// path's `h.Env = env` dropped, and that path's granted row reads 1.
func TestComponentEnvReachesBothConfiguredPaths(t *testing.T) {
	t.Setenv("BURROUGHS_ASYNC", "1")
	wasm, err := os.ReadFile(envPairsWasm)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("LoadComponent", func(t *testing.T) {
		bare, err := burroughs.LoadComponent(wasm)
		if err != nil {
			t.Fatalf("LoadComponent: %v", err)
		}
		defer bare.Close()
		for _, c := range []struct {
			name, key string
			load      func() (*burroughs.Component, error)
		}{
			{"granted", "env-check granted", func() (*burroughs.Component, error) {
				return burroughs.ComponentConfig{Env: envPairsGranted}.LoadComponent(wasm)
			}},
			{"reordered", "env-check reordered", func() (*burroughs.Component, error) {
				return burroughs.ComponentConfig{Env: []string{"B=x=y", "A=1", "C="}}.LoadComponent(wasm)
			}},
			{"zero config", "env-check none", func() (*burroughs.Component, error) {
				return burroughs.ComponentConfig{}.LoadComponent(wasm)
			}},
			{"bare", "env-check none", func() (*burroughs.Component, error) { return bare, nil }},
		} {
			comp, err := c.load()
			if err != nil {
				t.Fatalf("%s: LoadComponent: %v", c.name, err)
			}
			res, err := comp.Call(context.Background(), "env-check")
			if err != nil {
				t.Fatalf("%s: env-check: %v", c.name, err)
			}
			if v, _ := res[0].U32(); int(v) != envReading(t, c.key) {
				t.Errorf("%s: env-check() = %d, want %d (%s)", c.name, v, envReading(t, c.key), c.key)
			}
			if comp != bare {
				comp.Close()
			}
		}
	})
	t.Run("Run", func(t *testing.T) {
		for _, c := range []struct {
			name, key string
			env       []string
		}{
			{"granted", "run granted", envPairsGranted},
			{"zero config", "run none", nil},
		} {
			code, err := burroughs.ComponentConfig{Env: c.env}.Run(wasm)
			if err != nil {
				t.Fatalf("%s: Run: %v", c.name, err)
			}
			if code != envReading(t, c.key) {
				t.Errorf("%s: Run exits %d, want %d (%s)", c.name, code, envReading(t, c.key), c.key)
			}
		}
	})
}

// TestAComponentEnvEntryWithNoEqualsIsRefused is ADR 0170's decision 4: an Env entry with no "=" has no value to
// give a component's (name, value) pairs, so Run and LoadComponent both refuse it, naming the entry, and neither
// instantiates. "C=" is not such an entry: it is C with an empty value, and the granted row above reads it.
//
// Neutered, run: hostEnv taking an entry with no "=" as its name with an empty value, and both rows succeed.
func TestAComponentEnvEntryWithNoEqualsIsRefused(t *testing.T) {
	t.Setenv("BURROUGHS_ASYNC", "1")
	wasm, err := os.ReadFile(envPairsWasm)
	if err != nil {
		t.Fatal(err)
	}
	cfg := burroughs.ComponentConfig{Env: []string{"A=1", "NOVALUE"}}
	check := func(path string, err error) {
		t.Helper()
		if err == nil {
			t.Errorf("%s accepted Env entry \"NOVALUE\", which has no \"=\"", path)
			return
		}
		if !strings.Contains(err.Error(), `ComponentConfig.Env[1] is "NOVALUE"`) {
			t.Errorf("%s's refusal does not name the entry: %v", path, err)
		}
	}
	comp, err := cfg.LoadComponent(wasm)
	if comp != nil {
		comp.Close()
	}
	check("LoadComponent", err)
	_, err = cfg.Run(wasm)
	check("Run", err)
}
