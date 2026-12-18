// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package burroughs

import (
	"errors"
	"fmt"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/component"
)

// TestADeclineLockIsUnsupportedAtTheBoundary is ADR 0186's public mapping: a lockdown whose cause is no engine trap
// keeps ErrInstanceLocked, through Component.Call's arm (publicLocked) and a one-shot run's (publicRunTrap). A decline's
// lock wraps ErrUnsupported too, so the CLI's code is its cause's, and an engine error's does not. Before ADR 0186 a
// run's lockdown with no trap in it reached the host as the engine's own sentinel, which no code outside this module
// can name.
func TestADeclineLockIsUnsupportedAtTheBoundary(t *testing.T) {
	decline := fmt.Errorf("%w: %w", component.ErrInstanceLocked,
		fmt.Errorf("%w: a construct declined by name", component.ErrUnsupportedForm))
	engine := fmt.Errorf("%w: %w", component.ErrInstanceLocked, errors.New(`interp: "async5" takes 5 arguments, got 1`))
	for _, row := range []struct {
		name        string
		got         error
		unsupported bool
	}{
		{"Call, a decline", publicLocked(decline), true},
		{"Run, a decline", publicRunTrap(decline), true},
		{"Call, an engine error", publicLocked(engine), false},
		{"Run, an engine error", publicRunTrap(engine), false},
	} {
		if !errors.Is(row.got, ErrInstanceLocked) {
			t.Errorf("%s: %v; want burroughs.ErrInstanceLocked", row.name, row.got)
		}
		if errors.Is(row.got, ErrUnsupported) != row.unsupported {
			t.Errorf("%s: %v; errors.Is(err, ErrUnsupported) = %v, want %v", row.name, row.got,
				errors.Is(row.got, ErrUnsupported), row.unsupported)
		}
	}
}
