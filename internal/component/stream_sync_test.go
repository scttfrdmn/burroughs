// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"os"
	"testing"
)

// streamSyncThreadRows are stream-sync.reading's rows that cmthreads/sync-stream-own-thread.wasm exports: each needs a
// Thread, so each runs with gate:cm-threads on only, as every cmthreads fixture does.
var streamSyncThreadRows = map[string]bool{
	"sync-read-own-thread":           true,
	"sync-write-own-thread":          true,
	"sync-read-own-thread-control":   true,
	"sync-read-cancelled-by-thread":  true,
	"sync-read-joined-by-thread":     true,
	"sync-write-cancelled-by-thread": true,
}

// streamSyncNeedles names, for each trap row of stream-sync.reading, the phrase Burroughs's trap carries.
var streamSyncNeedles = map[string]string{
	"sync-write-joined":               "stream.write: end 2 is joined to a waitable set",
	"sync-read-joined":                "stream.read: end 1 is joined to a waitable set",
	"sync-write-no-reader-sync-typed": "trap_if(not candidates)",
	"sync-read-own-thread-control":    "trap_if(not candidates)",
	"sync-read-cancelled-by-thread":   "stream.cancel-read: end 1 has a sync copy waiting on it",
	"sync-read-joined-by-thread":      "waitable.join: end 1 has a sync copy waiting on it",
	"sync-write-cancelled-by-thread":  "stream.cancel-write: end 2 has a sync copy waiting on it",
}

// TestASyncStreamCopyWaitsAsThePinDoes is ADR 0189's witness: stream.read and stream.write in their SYNC form. Before
// it, the sync read was refused at instantiate (ADR 0122), and the sync write was bound as the async one, so a sync
// write that did not complete inline returned BLOCKED to a caller that cannot take it. Every row of
// stream-sync.reading was read on wasmtime 49.0.3 before the code. They are #1352's future rows, made of a
// one-element stream copy, whose COMPLETED is packed with its count, (1 << 4) | 0:
//
//   - **A sync copy that finds the other end's copy parked completes inline**, and returns its payload.
//   - **One that does not waits for its own event** (def:copy:"end.wait_for_pending_event()"). With nothing to wake it,
//     an async-typed export hangs, and this asserts the place: the call is parked in the copy's wait, and Close then
//     ends it. A sync-typed export traps at the sync tail. A Thread of the instance that makes the other copy wakes it.
//   - **A sync copy on a joined end traps**, and so does another Thread's cancel, of either end, or join of an end
//     whose sync copy is waiting (def:cancel_copy's and def:canon_waitable_join's `has_sync_waiter`).
//
// stream-sync.wasm's rows run in both gate:cm-threads states; the thread rows with the gate on, as cmthreads fixtures
// do. gate:async on.
//
// **Neuters, run:** named at their sites.
func TestASyncStreamCopyWaitsAsThePinDoes(t *testing.T) {
	order, want := typedStreamRows(t, "stream-sync")
	if len(order) != 14 {
		t.Fatalf("stream-sync.reading has %d rows, want 14", len(order))
	}
	b, err := os.ReadFile("testdata/stream-sync.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	for _, export := range order {
		reading := want[export]
		if streamSyncThreadRows[export] {
			t.Run(export+"/gate=1", func(t *testing.T) {
				_, res, err := callBounded(t, "sync-stream-own-thread", export)
				checkSyncCopyRow(t, streamSyncNeedles, export, reading, res, err)
			})
			continue
		}
		for _, gate := range []string{"0", "1"} {
			t.Run(export+"/gate="+gate, func(t *testing.T) {
				t.Setenv(asyncGateEnv, "1")
				t.Setenv(cmThreadsGateEnv, gate)
				if reading == "hang" {
					requireParkedInSyncCopy(t, b, export)
					return
				}
				res, err := runTypedStreamRow(t, b, export)
				checkSyncCopyRow(t, streamSyncNeedles, export, reading, res, err)
			})
		}
	}
}
