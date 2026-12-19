;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; cancel-readied-thread (#1778): a callee's TASK_CANCELLED callback makes a fresh Thread ready, with
;; `thread.resume-later`, and then cancels its task. The reference's `subtask.cancel` returns as soon as that callback
;; is done, and the ready Thread runs only at a later tick, so `run` reads its flag at once and returns 0. It is
;; cancel-targeted-resume.wast:613's component, with the caller's `thread.yield` loop removed and the flag returned.
(component
  (component $C
    (core module $Table (table (export "tbl") 1 funcref))
    (core instance $table (instantiate $Table))
    (core module $CM
      (import "" "tbl" (table $tbl 1 funcref))
      (import "" "task.cancel" (func $task.cancel))
      (import "" "waitable-set.new" (func $waitable-set.new (result i32)))
      (import "" "thread.new-indirect" (func $thread.new-indirect (param i32 i32) (result i32)))
      (import "" "thread.resume-later" (func $thread.resume-later (param i32)))

      (global $spawned-ran (mut i32) (i32.const 0))
      (func $spawned (param i32) (global.set $spawned-ran (i32.const 1)))
      (elem (table $tbl) (i32.const 0) func $spawned)
      (func (export "ran") (result i32) (global.get $spawned-ran))

      (func (export "park") (result i32)
        (i32.or (i32.const 2 (; WAIT ;))
                (i32.shl (call $waitable-set.new) (i32.const 4))))
      (func (export "park-cb") (param $event i32) (param i32 i32) (result i32)
        (if (i32.ne (local.get $event) (i32.const 6 (; TASK_CANCELLED ;)))
          (then unreachable))
        (call $thread.resume-later (call $thread.new-indirect (i32.const 0) (i32.const 0)))
        (call $task.cancel)
        (i32.const 0 (; EXIT ;)))
    )
    (core type $ThreadFT (func (param i32)))
    (alias core export $table "tbl" (core table $tbl))
    (canon task.cancel (core func $task.cancel))
    (canon waitable-set.new (core func $waitable-set.new))
    (canon thread.new-indirect $ThreadFT (core table $tbl) (core func $thread.new-indirect))
    (canon thread.resume-later (core func $thread.resume-later))
    (core instance $cm (instantiate $CM (with "" (instance
      (export "tbl" (table $tbl))
      (export "task.cancel" (func $task.cancel))
      (export "waitable-set.new" (func $waitable-set.new))
      (export "thread.new-indirect" (func $thread.new-indirect))
      (export "thread.resume-later" (func $thread.resume-later))))))
    (func (export "park") async
      (canon lift (core func $cm "park") async (callback (core func $cm "park-cb"))))
    (func (export "ran") (result u32) (canon lift (core func $cm "ran")))
  )
  (instance $c (instantiate $C))
  (canon lower (func $c "park") async (core func $park'))
  (canon lower (func $c "ran") (core func $ran'))
  (canon subtask.cancel async (core func $subtask.cancel))
  (canon subtask.drop (core func $subtask.drop))

  (core module $Main
    (import "" "park" (func $park (result i32)))
    (import "" "ran" (func $ran (result i32)))
    (import "" "subtask.cancel" (func $subtask.cancel (param i32) (result i32)))
    (import "" "subtask.drop" (func $subtask.drop (param i32)))
    (func (export "run") (result i32)
      (local $packed i32) (local $sub i32)
      (local.set $packed (call $park))
      (if (i32.ne (i32.and (local.get $packed) (i32.const 0xf)) (i32.const 1 (; STARTED ;)))
        (then unreachable))
      (local.set $sub (i32.shr_u (local.get $packed) (i32.const 4)))
      (if (i32.ne (call $subtask.cancel (local.get $sub))
                  (i32.const 4 (; CANCELLED_BEFORE_RETURNED ;)))
        (then unreachable))
      (call $subtask.drop (local.get $sub))
      (call $ran))
  )
  (core instance $main (instantiate $Main (with "" (instance
    (export "park" (func $park'))
    (export "ran" (func $ran'))
    (export "subtask.cancel" (func $subtask.cancel))
    (export "subtask.drop" (func $subtask.drop))))))
  (func (export "run") async (result u32) (canon lift (core func $main "run")))
)
