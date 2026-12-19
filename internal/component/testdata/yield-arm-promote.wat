;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; yield-arm-promote.wat: grave #1787's fixture, the component of the component-model suite's
;; async/during-sync-scheduling-candidates.wast lines 144 to 233, verbatim (at the lane's pin, fcdecfa3).
;;
;; `setup` is an async callback task whose callback returns YIELD for ever, so its implicit Thread waits at its YIELD arm
;; and is ready. `run-promote`, sync-typed, switches to it with `thread.yield-then-promote` and traps unless the callback
;; ran. Burroughs re-enters such a task at once rather than waiting at the arm, so it declines the promote by name
;; (#1759). Its test read the hold as a snapshot, and the task's own re-entry takes the hold before naming itself its
;; holder. A promote read in between found the hold held by no one it knew, took the plain yield, and trapped.
(component
  (component $C
    (core module $Core
      (import "" "task.return" (func $task.return (param i32)))
      (import "" "thread.index" (func $thread.index (result i32)))
      (import "" "thread.yield" (func $thread.yield (result i32)))
      (import "" "thread.yield-then-promote" (func $thread.yield-then-promote (param i32) (result i32)))

      (global $setup-thread (mut i32) (i32.const 0))
      (global $in-sync-call (mut i32) (i32.const 0))
      (global $cb-ran (mut i32) (i32.const 0))

      (func (export "setup") (result i32)
        (global.set $setup-thread (call $thread.index))
        (call $task.return (i32.const 1))
        (i32.const 1 (; YIELD ;)))

      ;; Since setup's YIELD may nondeterministically complete without
      ;; suspending, 'setup-cb' may also be called (with a NONE event) while no
      ;; non-async-typed call is in progress; either way it parks the thread
      ;; again so it stays available for the next 'run*'.
      (func (export "setup-cb") (param i32 i32 i32) (result i32)
        (if (global.get $in-sync-call)
          (then (global.set $cb-ran (i32.const 1))))
        (i32.const 1 (; YIELD ;)))

      (func (export "run") (result i32)
        (global.set $cb-ran (i32.const 0))
        (global.set $in-sync-call (i32.const 1))
        (loop $again
          (drop (call $thread.yield))
          (br_if $again (i32.eqz (global.get $cb-ran))))
        (global.set $in-sync-call (i32.const 0))
        (i32.const 42))

      (func (export "run-promote") (result i32)
        (global.set $cb-ran (i32.const 0))
        (global.set $in-sync-call (i32.const 1))
        (drop (call $thread.yield-then-promote (global.get $setup-thread)))
        (if (i32.eqz (global.get $cb-ran))
          (then unreachable))
        (global.set $in-sync-call (i32.const 0))
        (i32.const 42))
    )
    (canon task.return (result u32) (core func $task.return))
    (canon thread.index (core func $thread.index))
    (canon thread.yield (core func $thread.yield))
    (canon thread.yield-then-promote (core func $thread.yield-then-promote))
    (core instance $core (instantiate $Core (with "" (instance
      (export "task.return" (func $task.return))
      (export "thread.index" (func $thread.index))
      (export "thread.yield" (func $thread.yield))
      (export "thread.yield-then-promote" (func $thread.yield-then-promote))
    ))))
    (func (export "setup") async (result u32)
      (canon lift (core func $core "setup") async (callback (core func $core "setup-cb"))))
    (func (export "run") (result u32)
      (canon lift (core func $core "run")))
    (func (export "run-promote") (result u32)
      (canon lift (core func $core "run-promote")))
  )
  (component $D
    (import "run" (func $run (result u32)))
    (core module $Core
      (import "" "task.return" (func $task.return (param i32)))
      (import "" "run" (func $run (result i32)))

      (func (export "driver") (result i32)
        (call $task.return (call $run))
        (i32.const 0 (; EXIT ;)))

      (func (export "driver-cb") (param i32 i32 i32) (result i32)
        unreachable)
    )
    (canon task.return (result u32) (core func $task.return))
    (canon lower (func $run) (core func $run'))
    (core instance $core (instantiate $Core (with "" (instance
      (export "task.return" (func $task.return))
      (export "run" (func $run'))
    ))))
    (func (export "driver") async (result u32)
      (canon lift (core func $core "driver") async (callback (core func $core "driver-cb"))))
  )
  (instance $c (instantiate $C))
  (instance $d (instantiate $D (with "run" (func $c "run"))))
  (func (export "setup") (alias export $c "setup"))
  (func (export "run") (alias export $c "run"))
  (func (export "run-promote") (alias export $c "run-promote"))
  (func (export "driver") (alias export $d "driver"))
)
