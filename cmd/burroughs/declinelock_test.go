// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"testing"

	"github.com/scttfrdmn/burroughs"
)

// TestALockADeclineSetExitsUnsupported is ADR 0186's CLI reading. A lockdown is coded by its cause, so a lock set by a
// decline, whose error wraps ErrUnsupported as well as ErrInstanceLocked, exits exitUnsupported. A lock set by a trap
// exits exitTrap, as it did. The order is the switch's: ErrUnsupported's arm precedes the lockdown's.
func TestALockADeclineSetExitsUnsupported(t *testing.T) {
	decline := fmt.Errorf("%w: %w: a construct declined by name", burroughs.ErrInstanceLocked, burroughs.ErrUnsupported)
	if got := exitCode(decline); got != exitUnsupported {
		t.Errorf("a decline's lock exits %d, want exitUnsupported (%d)", got, exitUnsupported)
	}
	trap := fmt.Errorf("%w: %w", burroughs.ErrInstanceLocked, &burroughs.Trap{Reason: "unreachable"})
	if got := exitCode(trap); got != exitTrap {
		t.Errorf("a trap's lock exits %d, want exitTrap (%d)", got, exitTrap)
	}
}
