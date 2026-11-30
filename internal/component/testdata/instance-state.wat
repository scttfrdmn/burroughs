;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; instance-state: ADR 0141's distinctness fixture. Instances walked from one loaded form share its core modules and
;; its nested component, and each owns its memory, its table and its global.
;;   - `mem-word`, `global` and `table-slot` read the memory word at 16 (a data segment's 42), the mutable global
;;     (initialized to 7), and the function table slot 0 holds (`$one`, which returns 1);
;;   - `set(v)` stores v at 16, sets the global to v, and points table slot 0 at `$two`, which returns 2;
;;   - `answer` is a nested component's, whose own core module returns 41, so the fixture has a nested component and a
;;     second core module to share.
;; So a fresh instance reads 42, 7 and 1, and after `set(9)` the same instance reads 9, 9 and 2. The state's module is
;; at the top level, so its data segment aliases the image the component was loaded from (a nested component's bytes
;; are copied out of the image at load).
;;
;; On wasmtime 49.0.3, each `run --invoke` a fresh instance: `mem-word()` 42, `global()` 7, `table-slot()` 1,
;; `answer()` 41.
;; Assembled with `wasm-tools parse instance-state.wat -o instance-state.wasm` (wasm-tools 1.258.0).
(component
  (core module $m
    (memory (export "mem") 1)
    (global $g (mut i32) (i32.const 7))
    (table $t 1 funcref)
    (type $rt (func (result i32)))
    (func $one (result i32) (i32.const 1))
    (func $two (result i32) (i32.const 2))
    (elem (table $t) (i32.const 0) func $one)
    (elem declare func $two)
    (data (i32.const 16) "\2a\00\00\00")
    (func (export "set") (param $v i32)
      (i32.store (i32.const 16) (local.get $v))
      (global.set $g (local.get $v))
      (table.set $t (i32.const 0) (ref.func $two)))
    (func (export "mem-word") (result i32) (i32.load (i32.const 16)))
    (func (export "global") (result i32) (global.get $g))
    (func (export "table-slot") (result i32) (call_indirect $t (type $rt) (i32.const 0))))
  (core instance $i (instantiate $m))
  (func (export "set") (param "v" u32) (canon lift (core func $i "set")))
  (func (export "mem-word") (result u32) (canon lift (core func $i "mem-word")))
  (func (export "global") (result u32) (canon lift (core func $i "global")))
  (func (export "table-slot") (result u32) (canon lift (core func $i "table-slot")))
  (component $inner
    (core module $n
      (func (export "answer") (result i32) (i32.const 41)))
    (core instance $j (instantiate $n))
    (func (export "answer") (result u32) (canon lift (core func $j "answer"))))
  (instance $s (instantiate $inner))
  (export "answer" (func $s "answer")))
