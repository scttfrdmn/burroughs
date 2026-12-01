// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package burroughs_test

import (
	"os"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs"
)

// TestANegativeMaxInstanceTasksIsRefusedAtLoad is ComponentConfig.MaxInstanceTasks' refusal (ADR 0148): a negative
// ceiling is refused at load, by both of a configuration's loads, naming the field, and 0, the default of one, and any
// value above it load.
func TestANegativeMaxInstanceTasksIsRefusedAtLoad(t *testing.T) {
	t.Setenv("BURROUGHS_ASYNC", "1")
	wasm, err := os.ReadFile(p3serveWasm)
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	cfg := burroughs.ComponentConfig{MaxInstanceTasks: -1}
	if c, err := cfg.LoadComponent(wasm); err == nil || !strings.Contains(err.Error(), "ComponentConfig.MaxInstanceTasks is -1") {
		if c != nil {
			c.Close()
		}
		t.Errorf("LoadComponent with MaxInstanceTasks -1: %v; want a refusal naming the field", err)
	}
	if _, err := cfg.Run(wasm); err == nil || !strings.Contains(err.Error(), "ComponentConfig.MaxInstanceTasks is -1") {
		t.Errorf("Run with MaxInstanceTasks -1: %v; want a refusal naming the field", err)
	}
	for _, n := range []int{0, 1, 2, 64} {
		c, err := burroughs.ComponentConfig{MaxInstanceTasks: n}.LoadComponent(wasm)
		if err != nil {
			t.Fatalf("LoadComponent with MaxInstanceTasks %d: %v; want it loaded", n, err)
		}
		c.Close()
	}
}
