;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; reentrant-ready-close.wat: grave #1783's fixture, the component of the component-model suite's
;; async/reentrance.wast lines 674 to 785, verbatim (at the lane's pin, fcdecfa3).
;;
;; $A's `run` spawns an explicit Thread and suspend-then-resumes it. The explicit Thread calls $B's `mid`, which
;; re-enters $A's `inner`. `inner` yields, yield-then-resumes `run`, which returns 42, and stays ready. When the call
;; returns before `inner` runs again, Close's sweep kills `inner` in its park, and a core instance's Close can then end
;; the explicit Thread at a safepoint with Close's own error. That Thread holds no run slot, since `inner` gave it on.
;; Its exit reported a handoff carrying one, and the scheduler's `free` waited for ever, and Close with it.
(component
  (core module $Wiring
    (type $ft (func (result i32)))
    (table (export "tbl") 1 1 funcref)
    (func (export "to-mid") (result i32) (call_indirect (type $ft) (i32.const 0)))
  )
  (core instance $wiring (instantiate $Wiring))
  (func $to-mid (result u32) (canon lift (core func $wiring "to-mid")))

  (component $A
    (import "mid" (func $mid (result u32)))
    (canon lower (func $mid) (core func $mid'))
    (core module $Table (table (export "tbl") 1 1 funcref))
    (core instance $table (instantiate $Table))
    (core type $start-func-ty (func (param i32)))
    (alias core export $table "tbl" (core table $tbl))
    (core func $thread.new-indirect
      (canon thread.new-indirect $start-func-ty (core table $tbl)))
    (canon thread.index (core func $thread.index))
    (canon thread.suspend-then-resume (core func $thread.suspend-then-resume))
    (canon thread.yield-then-resume (core func $thread.yield-then-resume))
    (canon thread.yield-then-promote (core func $thread.yield-then-promote))
    (core module $AM
      (import "" "tbl" (table $tbl 1 1 funcref))
      (import "" "mid" (func $mid (result i32)))
      (import "" "thread.index" (func $thread.index (result i32)))
      (import "" "thread.new-indirect" (func $thread.new-indirect (param i32 i32) (result i32)))
      (import "" "thread.suspend-then-resume" (func $thread.suspend-then-resume (param i32) (result i32)))
      (import "" "thread.yield-then-resume" (func $thread.yield-then-resume (param i32) (result i32)))
      (import "" "thread.yield-then-promote" (func $thread.yield-then-promote (param i32) (result i32)))
      (global $outer-thread (mut i32) (i32.const 0))
      (global $explicit-thread (mut i32) (i32.const 0))
      (global $phase (mut i32) (i32.const 0))

      ;; the explicit thread spawned by "run"; the call into $B only returns
      ;; once the reentrant "inner" call has run all the way to completion
      (func $explicit (param i32)
        (if (i32.ne (global.get $phase) (i32.const 0)) (then unreachable))
        (if (i32.ne (call $mid) (i32.const 43)) (then unreachable))
        (if (i32.ne (global.get $phase) (i32.const 3)) (then unreachable)))
      (elem (table $tbl) (i32.const 0) func $explicit)

      (func (export "run") (result i32)
        (global.set $outer-thread (call $thread.index))
        (global.set $explicit-thread (call $thread.new-indirect (i32.const 0) (i32.const 0)))
        ;; switch to a fresh explicit thread of this same task, suspending
        (if (call $thread.suspend-then-resume (global.get $explicit-thread))
          (then unreachable))
        ;; resumed by "inner"'s implicit thread, which stayed ready
        (if (i32.ne (global.get $phase) (i32.const 1)) (then unreachable))
        (global.set $phase (i32.const 2))
        ;; resolves this task, but the explicit thread is still on the stack
        (i32.const 42))

      ;; sync-typed, so reentering $A doesn't need the exclusive lock; runs on
      ;; the implicit thread of a fresh task
      (func (export "inner") (result i32)
        (if (i32.ne (global.get $phase) (i32.const 0)) (then unreachable))
        ;; the explicit thread is running (this reentrant call is on top of
        ;; it), so it is not "ready" and this must fall back to a plain yield
        ;; without switching
        (if (call $thread.yield-then-promote (global.get $explicit-thread))
          (then unreachable))
        (global.set $phase (i32.const 1))
        ;; switch to run's implicit thread, staying ready ourselves
        (if (call $thread.yield-then-resume (global.get $outer-thread))
          (then unreachable))
        ;; "run" returned, and instead of returning to the caller the sync
        ;; mini-scheduler picked this thread back up
        (if (i32.ne (global.get $phase) (i32.const 2)) (then unreachable))
        (global.set $phase (i32.const 3))
        (i32.const 43))
    )
    (core instance $am (instantiate $AM (with "" (instance
      (export "tbl" (table $tbl))
      (export "mid" (func $mid'))
      (export "thread.index" (func $thread.index))
      (export "thread.new-indirect" (func $thread.new-indirect))
      (export "thread.suspend-then-resume" (func $thread.suspend-then-resume))
      (export "thread.yield-then-resume" (func $thread.yield-then-resume))
      (export "thread.yield-then-promote" (func $thread.yield-then-promote))))))
    (func (export "run") (result u32) (canon lift (core func $am "run")))
    (func (export "inner") (result u32) (canon lift (core func $am "inner")))
  )
  (instance $a (instantiate $A (with "mid" (func $to-mid))))

  (component $B
    (import "inner" (func $inner (result u32)))
    (canon lower (func $inner) (core func $inner'))
    (core module $BM
      (import "" "inner" (func $inner (result i32)))
      ;; sync-typed export making a sync call back into $A
      (func (export "mid") (result i32) (call $inner))
    )
    (core instance $bm (instantiate $BM (with "" (instance
      (export "inner" (func $inner'))))))
    (func (export "mid") (result u32) (canon lift (core func $bm "mid")))
  )
  (instance $b (instantiate $B (with "inner" (func $a "inner"))))

  (canon lower (func $b "mid") (core func $mid'))
  (core module $Elem
    (import "" "tbl" (table 1 1 funcref))
    (import "" "mid" (func $mid (result i32)))
    (elem (i32.const 0) func $mid)
  )
  (core instance $elem (instantiate $Elem (with "" (instance
    (export "tbl" (table $wiring "tbl"))
    (export "mid" (func $mid'))))))

  (export "run" (func $a "run"))
)
