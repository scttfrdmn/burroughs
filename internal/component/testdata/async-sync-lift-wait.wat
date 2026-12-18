;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; async-sync-lift-wait (grave #1734): async-sync-lift's shape, with inner's first block a waitable-set.wait on an
;; empty set rather than a thread.suspend. $A.run async-lowers $B.inner, which is async-typed and lifted with the sync
;; ABI, and no hold is lent beneath it. The wait ends inner's first segment, so the lower answers STARTED, and run
;; returns that state, 1. Nothing ever wakes inner: the fixture is Close's subject, and Close must end the wait.
;; Assembled with `wasm-tools parse async-sync-lift-wait.wat -o async-sync-lift-wait.wasm` (wasm-tools 1.258.0).
(component
  (component $B
    (core module $Memory (memory (export "mem") 1))
    (core instance $memory (instantiate $Memory))
    (canon waitable-set.new (core func $ws.new))
    (canon waitable-set.wait (memory (core memory $memory "mem")) (core func $ws.wait))
    (core module $BM
      (import "" "ws.new" (func $ws.new (result i32)))
      (import "" "ws.wait" (func $ws.wait (param i32 i32) (result i32)))
      (func (export "inner") (result i32)
        (drop (call $ws.wait (call $ws.new) (i32.const 0)))
        (i32.const 42)))
    (core instance $bm (instantiate $BM (with "" (instance
      (export "ws.new" (func $ws.new))
      (export "ws.wait" (func $ws.wait))))))
    (func (export "inner") async (result u32) (canon lift (core func $bm "inner")))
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
        (i32.and (call $inner (i32.const 4)) (i32.const 0xf))))
    (core instance $am (instantiate $AM (with "" (instance
      (export "inner" (func $inner'))))))
    (func (export "run") (result u32) (canon lift (core func $am "run")))
  )
  (instance $a (instantiate $A (with "inner" (func $b "inner"))))
  (export "waiting" (func $a "run"))
)
