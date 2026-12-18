;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; answered-then-suspends (#1760): an exclusive call into a callback lift is answered at its task's `task.return`, and
;; the task then suspends with nothing to resume it. `setup` returns 1 that way. The call has its answer, so no call
;; waits for the suspended Thread, and a later `get` on the same instance runs and returns 7. It is
;; during-sync-scheduling-candidates.wast:304's `setup` without the component's `thread.yield` import.
(component
  (core module $Core
    (import "" "task.return" (func $task.return (param i32)))
    (import "" "thread.suspend" (func $thread.suspend (result i32)))
    (func (export "setup") (result i32)
      (call $task.return (i32.const 1))
      (drop (call $thread.suspend))
      (i32.const 0 (; EXIT ;)))
    (func (export "setup-cb") (param i32 i32 i32) (result i32)
      unreachable)
    (func (export "get") (result i32) (i32.const 7))
  )
  (canon task.return (result u32) (core func $task.return))
  (canon thread.suspend (core func $thread.suspend))
  (core instance $core (instantiate $Core (with "" (instance
    (export "task.return" (func $task.return))
    (export "thread.suspend" (func $thread.suspend))
  ))))
  (func (export "setup") async (result u32)
    (canon lift (core func $core "setup") async (callback (core func $core "setup-cb"))))
  (func (export "get") (result u32)
    (canon lift (core func $core "get")))
)
