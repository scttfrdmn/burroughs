// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"context"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/text"
)

// keeperWAT is cancel-targeted-resume.wast:97's callee, exported to the embedder: `exiter` starts an explicit
// Thread and EXITs before its task resolves, and the explicit Thread, its keeper, then resolves the task with 43.
const keeperWAT = `(component
  (core module $Table (table (export "tbl") 1 funcref))
  (core instance $table (instantiate $Table))
  (core module $CM
    (import "" "tbl" (table $tbl 1 funcref))
    (import "" "task.return" (func $task.return (param i32)))
    (import "" "thread.new-indirect" (func $thread.new-indirect (param i32 i32) (result i32)))
    (import "" "thread.resume-later" (func $thread.resume-later (param i32)))
    (func $keeper (param i32) (call $task.return (i32.const 43)))
    (elem (table $tbl) (i32.const 0) func $keeper)
    (func (export "exiter") (result i32)
      (call $thread.resume-later (call $thread.new-indirect (i32.const 0) (i32.const 0)))
      (i32.const 0 (; EXIT ;)))
    (func (export "unreachable-cb") (param i32 i32 i32) (result i32)
      unreachable))
  (core type $ThreadFT (func (param i32)))
  (alias core export $table "tbl" (core table $tbl))
  (canon task.return (result u32) (core func $task.return))
  (canon thread.new-indirect $ThreadFT (core table $tbl) (core func $thread.new-indirect))
  (canon thread.resume-later (core func $thread.resume-later))
  (core instance $cm (instantiate $CM (with "" (instance
    (export "tbl" (table $tbl))
    (export "task.return" (func $task.return))
    (export "thread.new-indirect" (func $thread.new-indirect))
    (export "thread.resume-later" (func $thread.resume-later))))))
  (func (export "exiter") async (result u32)
    (canon lift (core func $cm "exiter") async (callback (core func $cm "unreachable-cb")))))`

// TestAnEmbeddersCallIsAnsweredByAThreadThatOutlivesTheImplicitOne is A2's embedder half (#1698): at fcdecfa3 a
// callback task's implicit Thread may EXIT before the task resolves, and an explicit Thread of it may resolve it
// afterwards. The embedder's call waits for that resolution (runLiftTaskToResolution) and returns the keeper's 43.
//
// NEUTER, run: return runLiftTask's result as it is, and the call fails with "component: the task's implicit thread
// exited before the task resolved".
func TestAnEmbeddersCallIsAnsweredByAThreadThatOutlivesTheImplicitOne(t *testing.T) {
	b, err := text.EncodeComponent([]byte(keeperWAT))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	for _, gate := range []string{"1"} { // explicit Threads are gate:cm-threads', whose off state refuses them by name
		t.Setenv(asyncGateEnv, "1")
		t.Setenv(cmThreadsGateEnv, gate)
		in, err := Instantiate(b)
		if err != nil {
			t.Fatalf("gate=%q: instantiate: %v", gate, err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		res, err := in.CallValuesCtx(ctx, "exiter")
		cancel()
		in.Close()
		if err != nil {
			t.Errorf("gate=%q: the call failed: %v", gate, err)
			continue
		}
		if len(res) != 1 {
			t.Errorf("gate=%q: got %d results, want 1", gate, len(res))
			continue
		}
		if v, ok := res[0].U32(); !ok || v != 43 {
			t.Errorf("gate=%q: got %v, want u32 43, the keeper's task.return", gate, res[0])
		}
	}
}
