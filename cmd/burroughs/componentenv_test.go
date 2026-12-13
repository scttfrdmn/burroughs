// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs"
)

const envPairsWasm = "../../internal/component/testdata/env-pairs.wasm"

// envPairsRunReading is env-pairs.reading's exit code for a run with the reading's `granted` environment or with
// `none`, wasmtime 49.0.3's.
func envPairsRunReading(t *testing.T, key string) int {
	t.Helper()
	b, err := os.ReadFile("../../internal/component/testdata/env-pairs.reading")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, key+": "); ok {
			n, err := strconv.Atoi(v)
			if err != nil {
				t.Fatalf("env-pairs.reading: %q: %v", line, err)
			}
			return n
		}
	}
	t.Fatalf("env-pairs.reading has no line %q", key+": ")
	return 0
}

// TestRunAComponentWithEnvGivesItsEnvironment is `burroughs run --env` on a component (ADR 0170, Scott's "Add Env" on
// #1621). env-pairs' run exits 0 exactly when its environment is ("A","1"), ("B","x=y"), ("C",""), in that order, as
// wasmtime 49.0.3's does under the same --env flags. A bare NAME takes this environment's value, as for a wasip1
// command, so `--env B` with B set to x=y gives the same environment. With no --env the component gets none.
//
// NEUTER, run: runComponent passing no Env, and both granted rows exit 1, granted nothing, where the reading has 0.
func TestRunAComponentWithEnvGivesItsEnvironment(t *testing.T) {
	t.Setenv("BURROUGHS_ASYNC", "1")
	t.Setenv("B", "x=y")
	for _, c := range []struct {
		name, key string
		flags     []string
	}{
		{"granted", "run granted", []string{"--env", "A=1", "--env", "B=x=y", "--env", "C="}},
		{"granted, B from this environment", "run granted", []string{"--env", "A=1", "--env", "B", "--env", "C="}},
		{"none", "run none", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			code := dispatch(&out, &errBuf, append(append([]string{"run"}, c.flags...), envPairsWasm))
			if want := envPairsRunReading(t, c.key); code != want {
				t.Errorf("burroughs run %s env-pairs.wasm exits %d, want %d (%s); stderr %q",
					strings.Join(c.flags, " "), code, want, c.key, errBuf.String())
			}
		})
	}
}

// errServeLoadStopped ends a serve at its load, once the witness has read the configuration.
var errServeLoadStopped = errors.New("the witness stopped serve at its load")

// TestServePassesEnvToTheComponent is `burroughs serve --env` (ADR 0170): the configuration serve loads holds the
// environment its --env flags ask, in their order and in run's grammar, read at serveLoad as
// TestServeSharesAnInstanceUpToItsCeiling reads MaxInstanceTasks. The configuration's reach to each instance a handler
// serves is TestComponentEnvReachesBothConfiguredPaths' LoadComponent row, and the wasi-testsuite lane's http-client
// tests are a service reading it end to end.
//
// NEUTER, run: serve passing no Env, and the configuration's Env reads [] where --env asks [A=1 B=x=y C=].
func TestServePassesEnvToTheComponent(t *testing.T) {
	var got []string
	prev := serveLoad
	serveLoad = func(cfg burroughs.ComponentConfig, wasm []byte) (*burroughs.Component, error) {
		got = cfg.Env
		return nil, errServeLoadStopped
	}
	t.Cleanup(func() { serveLoad = prev })
	t.Setenv("B", "x=y")
	var out, errBuf bytes.Buffer
	err := serve(&out, &errBuf, []string{"--env", "A=1", "--env", "B", "--env", "C=", "--addr", "127.0.0.1:0", envPairsWasm}, nil)
	if !errors.Is(err, errServeLoadStopped) {
		t.Fatalf("serve returned %v, want the witness's stop at its load (stderr %q)", err, errBuf.String())
	}
	if s := fmt.Sprint(got); s != "[A=1 B=x=y C=]" {
		t.Errorf("serve loaded Env %s, where --env A=1 --env B --env C= (B=x=y here) asks [A=1 B=x=y C=]", s)
	}
}
