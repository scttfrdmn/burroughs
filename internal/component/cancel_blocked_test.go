// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"os"
	"testing"
)

// cancelBlockedNeedles names, for each trap row of cancel-blocked-callee.reading, the phrase Burroughs's trap carries.
var cancelBlockedNeedles = map[string]string{
	"sync-cancel-of-blocked-callee": "cannot block a synchronous task before returning",
}

// TestASyncCancelOfABlockedCalleeMeetsTheSyncTail is grave #1775's witness. A callback lift's core func blocks in a
// wait before it returns any callback code, so the cancel's request does not resume it (def:Task.request_cancellation).
// Its sync-typed caller started it through an async lower and cancels it. The sync cancel's wait then meets the
// caller's sync tail at once, which traps with no candidate, where the sync form waited for a hand-back the blocked
// callee never made. The async cancel is the control, answering BLOCKED. Both rows are read against wasmtime 49.0.3
// (cancel-blocked-callee.reading). gate:async on, in both gate:cm-threads states.
//
// **Neuter, run:** named at subtaskCancel's release.
func TestASyncCancelOfABlockedCalleeMeetsTheSyncTail(t *testing.T) {
	order, want := typedStreamRows(t, "cancel-blocked-callee")
	if len(order) != 2 {
		t.Fatalf("cancel-blocked-callee.reading has %d rows, want 2", len(order))
	}
	b, err := os.ReadFile("testdata/cancel-blocked-callee.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	for _, export := range order {
		for _, gate := range []string{"0", "1"} {
			t.Run(export+"/gate="+gate, func(t *testing.T) {
				t.Setenv(asyncGateEnv, "1")
				t.Setenv(cmThreadsGateEnv, gate)
				res, err := runTypedStreamRow(t, b, export)
				checkSyncCopyRow(t, cancelBlockedNeedles, export, want[export], res, err)
			})
		}
	}
}
