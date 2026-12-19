;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; cancel-blocked-callee (grave #1775): a subtask.cancel of a cross-component callee blocked inside its entry. $C's
;; `blocked` is a callback lift whose core func waits on an empty waitable set before it returns any callback code, so
;; it is in no callback loop and cannot take TASK_CANCELLED. $D, sync-typed, starts it through an async lower, which
;; answers STARTED once the callee's first segment ends at that wait, and then cancels it.
;;
;;   - sync-cancel-of-blocked-callee: the sync cancel. The reference's request_cancellation does not resume a Thread
;;     that is not cancellable, so the canceller's wait_until(subtask.resolved) meets $D's sync tail at once, which has
;;     no candidate and traps.
;;   - async-cancel-of-blocked-callee: the async cancel, the control: it answers BLOCKED (4294967295), and $D returns it.
;;
;; Measured on wasmtime 49.0.3 (`-W component-model-async=y,component-model-more-async-builtins=y --invoke`),
;; committed as cancel-blocked-callee.reading. Assembled with `wasm-tools parse cancel-blocked-callee.wat -o
;; cancel-blocked-callee.wasm` (wasm-tools 1.258.0).
(component
  (component $C
    (core module $Mem (memory (export "m") 1 1))
    (core instance $mem (instantiate $Mem))
    (alias core export $mem "m" (core memory $cm))
    (core func $wsnew (canon waitable-set.new))
    (core func $wswait (canon waitable-set.wait (memory $cm)))
    (core module $CM
      (import "" "wsnew" (func $wsnew (result i32)))
      (import "" "wswait" (func $wswait (param i32 i32) (result i32)))
      (func (export "blocked") (result i32)
        (drop (call $wswait (call $wsnew) (i32.const 0)))
        unreachable)
      (func (export "cb") (param i32 i32 i32) (result i32)
        unreachable))
    (core instance $ci (instantiate $CM (with "" (instance
      (export "wsnew" (func $wsnew)) (export "wswait" (func $wswait))))))
    (func (export "blocked") async (canon lift (core func $ci "blocked") async (callback (core func $ci "cb")))))
  (component $D
    (import "c" (instance $c (export "blocked" (func async))))
    (core func $start (canon lower (func $c "blocked") async))
    (core func $cancel (canon subtask.cancel))
    (core func $acancel (canon subtask.cancel async))
    (core module $DM
      (import "" "start" (func $start (result i32)))
      (import "" "cancel" (func $cancel (param i32) (result i32)))
      (import "" "acancel" (func $acancel (param i32) (result i32)))
      (func $started (result i32)
        (local $r i32)
        (local.set $r (call $start))
        (if (i32.ne (i32.and (local.get $r) (i32.const 0xf)) (i32.const 1 (; STARTED ;)))
          (then unreachable))
        (i32.shr_u (local.get $r) (i32.const 4)))
      (func (export "sync-cancel-of-blocked-callee") (result i32)
        (call $cancel (call $started)))
      (func (export "async-cancel-of-blocked-callee") (result i32)
        (call $acancel (call $started))))
    (core instance $di (instantiate $DM (with "" (instance
      (export "start" (func $start)) (export "cancel" (func $cancel)) (export "acancel" (func $acancel))))))
    (func (export "sync-cancel-of-blocked-callee") (result u32)
      (canon lift (core func $di "sync-cancel-of-blocked-callee")))
    (func (export "async-cancel-of-blocked-callee") (result u32)
      (canon lift (core func $di "async-cancel-of-blocked-callee"))))
  (instance $c (instantiate $C))
  (instance $d (instantiate $D (with "c" (instance $c))))
  (export "sync-cancel-of-blocked-callee" (func $d "sync-cancel-of-blocked-callee"))
  (export "async-cancel-of-blocked-callee" (func $d "async-cancel-of-blocked-callee")))
