;; async-sync-lift: ADR 0183's point 1 (#1702, A6d). $A.run async-lowers $B.inner, which is async-typed and lifted
;; with the sync ABI, and no hold is lent beneath it. inner suspends with nothing of $B ready to run. The reference's
;; canon_lift returns to the lower at that block(), since only a sync-typed function's lift drives it on
;; (`if not ft.async_`), so nothing traps: the lower answers STARTED, and run returns that state, 1 (suspended). A
;; second call into the same instance, $B.kick, then yield-then-resumes the suspended inner, which returns, and kick
;; returns 1 (kick).
(component
  (component $B
    (canon thread.index (core func $thread.index))
    (canon thread.suspend (core func $thread.suspend))
    (canon thread.yield-then-resume (core func $thread.yield-then-resume))
    (core module $BM
      (import "" "thread.index" (func $thread.index (result i32)))
      (import "" "thread.suspend" (func $thread.suspend (result i32)))
      (import "" "thread.yield-then-resume" (func $thread.yield-then-resume (param i32) (result i32)))
      (global $inner-thread (mut i32) (i32.const 0))
      (func (export "inner") (result i32)
        (global.set $inner-thread (call $thread.index))
        (if (call $thread.suspend) (then unreachable))
        (i32.const 42))
      (func (export "kick") (result i32)
        (if (call $thread.yield-then-resume (global.get $inner-thread)) (then unreachable))
        (i32.const 1))
    )
    (core instance $bm (instantiate $BM (with "" (instance
      (export "thread.index" (func $thread.index))
      (export "thread.suspend" (func $thread.suspend))
      (export "thread.yield-then-resume" (func $thread.yield-then-resume))))))
    (func (export "inner") async (result u32) (canon lift (core func $bm "inner")))
    (func (export "kick") (result u32) (canon lift (core func $bm "kick")))
  )
  (instance $b (instantiate $B))

  (component $A
    (import "inner" (func $inner async (result u32)))
    (core module $Memory (memory (export "mem") 1))
    (core instance $memory (instantiate $Memory))
    (canon lower (func $inner) async (memory (core memory $memory "mem")) (core func $inner'))
    (core module $AM
      (import "" "inner" (func $inner (param i32) (result i32)))
      (func (export "run") (result i32)
        (i32.and (call $inner (i32.const 4)) (i32.const 0xf)))
    )
    (core instance $am (instantiate $AM (with "" (instance
      (export "inner" (func $inner'))))))
    (func (export "run") (result u32) (canon lift (core func $am "run")))
  )
  (instance $a (instantiate $A (with "inner" (func $b "inner"))))
  (export "suspended" (func $a "run"))
  (export "kick" (func $b "kick"))
)
