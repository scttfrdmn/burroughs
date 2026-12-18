// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestASyncTailIsJudgedBeforeTheDeadlock is #1765, over TestASyncTaskIsWokenByACallbackTaskAtItsYieldArm's exit row.
// `sync-block` suspends while `arm`'s task is at its YIELD arm, so it parks, and the scheduler that served its handoff
// asks for a deadlock judgement as its chain ends. `exit-cb` then EXITs, and its entry kicks the scheduler to judge the
// sync task again, the sync tail's trap being that judgement's answer. A deadlock judgement whose scans ran after the
// exit and before the kick was served found the store at rest, and locked it with "deadlock detected". #1764's
// linux/arm64 race job read that.
//
// The seam afterDeadlockGate holds every judgement open for 300 ms past its gate, long enough for the exit and its kick
// to land inside it.
func TestASyncTailIsJudgedBeforeTheDeadlock(t *testing.T) {
	ctx := WithExclusiveCall(context.Background())
	for i := range 3 {
		ex, closeEx := instantiateCMText(t, "exit", yieldExitWAT)
		wantBoundedU32(t, "exit: arm", syncCallWithin(ctx, ex, "arm", 20*time.Second), 1)
		window := func() { time.Sleep(300 * time.Millisecond) }
		afterDeadlockGate.Store(&window)
		o := syncCallWithin(ctx, ex, "sync-block", 20*time.Second)
		afterDeadlockGate.Store(nil)
		closeEx()
		if !o.ended {
			t.Fatalf("run %d: sync-block did not end", i)
		}
		if o.err == nil || !strings.Contains(o.err.Error(), "cannot block a synchronous task before returning") {
			t.Fatalf("run %d: got %v, want the sync tail's trap", i, o.err)
		}
	}
}
