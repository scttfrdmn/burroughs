;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; failed-call-orphan.wat: grave #1786's fixture. A sync-typed export readies a Thread it created, then traps.
;;
;; `run` creates a Thread with `thread.new-indirect` and makes it ready with `thread.resume-later`, which leaves it
;; to a later tick, then executes `unreachable`. The helper divides by its argument, 0, so it traps with a different
;; reason from `run`'s if it ever runs.
;;
;; The reference locks the store inside `run`'s trap (def:trap, `store.lock_down()`), so the helper never runs, and
;; the call reports `unreachable`. Burroughs set a failed embedder call's lock only in `storeLock.finish`, after the
;; lift had released its run slot. In that gap the scheduler could run the helper, whose trap took the lock, so the
;; call reported a lock over "integer divide by zero".
(component
  (core module $Table (table (export "__indirect_function_table") 1 funcref))
  (core instance $table (instantiate $Table))
  (core module $Core
    (import "" "thread.new-indirect" (func $thread.new-indirect (param i32 i32) (result i32)))
    (import "" "thread.resume-later" (func $thread.resume-later (param i32)))
    (import "" "__indirect_function_table" (table $tbl 1 funcref))

    (func $helper (param i32)
      (drop (i32.div_u (i32.const 1) (local.get 0))))
    (elem (table $tbl) (i32.const 0) func $helper)

    (func (export "run") (result i32)
      (call $thread.resume-later (call $thread.new-indirect (i32.const 0) (i32.const 0)))
      unreachable)
  )
  (core type $start-func-ty (func (param i32)))
  (alias core export $table "__indirect_function_table" (core table $indirect-function-table))
  (core func $thread.new-indirect
    (canon thread.new-indirect $start-func-ty (core table $indirect-function-table)))
  (canon thread.resume-later (core func $thread.resume-later))
  (core instance $core (instantiate $Core (with "" (instance
    (export "thread.new-indirect" (func $thread.new-indirect))
    (export "thread.resume-later" (func $thread.resume-later))
    (export "__indirect_function_table" (table $indirect-function-table))
  ))))
  (func (export "run") (result u32)
    (canon lift (core func $core "run")))
)
