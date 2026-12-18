;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; exit-keeper (#1757): a cross-component callee that returns EXIT before its task resolves ends its first segment
;; then, so a Thread of the task that it readied runs only as a later segment, fenced on its caller. $C's `exiter`
;; readies `keeper` and returns EXIT; `keeper` resolves the task with 43. The caller asserts its lower answers STARTED
;; and its cancel BLOCKED, then waits for `keeper`'s RETURNED. It is cancel-targeted-resume.wast:97's component, with
;; its export renamed.
(component
  (component $C
    (core module $Table (table (export "tbl") 1 funcref))
    (core instance $table (instantiate $Table))
    (core module $CM
      (import "" "tbl" (table $tbl 1 funcref))
      (import "" "task.return" (func $task.return (param i32)))
      (import "" "thread.new-indirect" (func $thread.new-indirect (param i32 i32) (result i32)))
      (import "" "thread.resume-later" (func $thread.resume-later (param i32)))

      ;; keeps the task alive once the implicit thread is gone, then resolves it
      (func $keeper (param i32) (call $task.return (i32.const 43)))
      (elem (table $tbl) (i32.const 0) func $keeper)

      (func (export "exiter") (result i32)
        (call $thread.resume-later (call $thread.new-indirect (i32.const 0) (i32.const 0)))
        (i32.const 0 (; EXIT ;)))
      (func (export "unreachable-cb") (param i32 i32 i32) (result i32)
        unreachable)
    )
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
      (canon lift (core func $cm "exiter") async (callback (core func $cm "unreachable-cb"))))
  )
  (instance $c (instantiate $C))
  (core module $Memory (memory (export "mem") 1))
  (core instance $memory (instantiate $Memory))
  (canon lower (func $c "exiter") async (memory (core memory $memory "mem")) (core func $exiter'))
  (canon subtask.cancel async (core func $subtask.cancel))
  (canon subtask.drop (core func $subtask.drop))
  (canon waitable.join (core func $waitable.join))
  (canon waitable-set.new (core func $waitable-set.new))
  (canon waitable-set.wait (memory (core memory $memory "mem")) (core func $waitable-set.wait))

  (core module $Main
    (import "" "mem" (memory 1))
    (import "" "exiter" (func $exiter (param i32) (result i32)))
    (import "" "subtask.cancel" (func $subtask.cancel (param i32) (result i32)))
    (import "" "subtask.drop" (func $subtask.drop (param i32)))
    (import "" "waitable.join" (func $waitable.join (param i32 i32)))
    (import "" "waitable-set.new" (func $waitable-set.new (result i32)))
    (import "" "waitable-set.wait" (func $waitable-set.wait (param i32 i32) (result i32)))
    (func (export "run") (result i32)
      (local $packed i32) (local $sub i32) (local $ws i32)
      (local.set $packed (call $exiter (i32.const 24)))
      (if (i32.ne (i32.and (local.get $packed) (i32.const 0xf)) (i32.const 1 (; STARTED ;)))
        (then unreachable))
      (local.set $sub (i32.shr_u (local.get $packed) (i32.const 4)))

      ;; nothing to resume: the implicit thread is gone and the explicit thread
      ;; is not it
      (if (i32.ne (call $subtask.cancel (local.get $sub)) (i32.const -1 (; BLOCKED ;)))
        (then unreachable))

      ;; the explicit thread resolves the task, never seeing the cancellation
      (local.set $ws (call $waitable-set.new))
      (call $waitable.join (local.get $sub) (local.get $ws))
      (if (i32.ne (call $waitable-set.wait (local.get $ws) (i32.const 0))
                  (i32.const 1 (; SUBTASK ;)))
        (then unreachable))
      (if (i32.ne (i32.load (i32.const 0)) (local.get $sub)) (then unreachable))
      (if (i32.ne (i32.load (i32.const 4)) (i32.const 2 (; RETURNED ;))) (then unreachable))
      (if (i32.ne (i32.load (i32.const 24)) (i32.const 43)) (then unreachable))
      (call $waitable.join (local.get $sub) (i32.const 0))
      (call $subtask.drop (local.get $sub))
      (i32.const 42))
  )
  (core instance $main (instantiate $Main (with "" (instance
    (export "mem" (memory $memory "mem"))
    (export "exiter" (func $exiter'))
    (export "subtask.cancel" (func $subtask.cancel))
    (export "subtask.drop" (func $subtask.drop))
    (export "waitable.join" (func $waitable.join))
    (export "waitable-set.new" (func $waitable-set.new))
    (export "waitable-set.wait" (func $waitable-set.wait))))))
  (func (export "exit-keeper") async (result u32) (canon lift (core func $main "run")))
)
