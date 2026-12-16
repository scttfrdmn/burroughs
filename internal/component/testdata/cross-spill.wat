;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; cross-spill (#1701): each side's flat limit on a cross-component call is its own (def:flatten_functype).
;;
;; $Top's lifts take seventeen u32 parameters, past MAX_FLAT_PARAMS (16), so each core function takes one pointer
;; to the list, stored through $Top's realloc (def:lower_flat_values). `async5` takes five, which no lift spills.
;; `ret17` returns a 17-field tuple through `task.return`, past MAX_FLAT_PARAMS too, so its one core word is a
;; pointer to the result in $Top's memory (def:canon_task_return). `ret17-bad` hands it a misaligned one.
;;
;; $Bottom lowers them. A sync lower spills past 16, and an async lower past MAX_FLAT_ASYNC_PARAMS (4), so every
;; lower here passes a pointer to a list it stored in its own memory, five values included.
;;
;; Every list is 1..n and every callee answers its weighted sum, the sum of (i+1)*p[i]: 1785 for seventeen, 55 for
;; five. So a zeroed list reads 0, and a pointer read as the first word reads something else. `ret17`'s fields are
;; 100+i, whose weighted sum is 16932. $Top's realloc is a bump allocator from 1024, eight-aligned.
;;
;; Assembled with `wasm-tools parse cross-spill.wat -o cross-spill.wasm` (wasm-tools 1.258.0).
(component
  (component $Top
    (core module $Mem
      (memory (export "mem") 1)
      (global $next (mut i32) (i32.const 1024))
      (func (export "realloc") (param i32 i32 i32 i32) (result i32)
        (local $p i32)
        (local.set $p (i32.and (i32.add (global.get $next) (i32.const 7)) (i32.const -8)))
        (global.set $next (i32.add (local.get $p) (local.get 3)))
        (local.get $p)))
    (core instance $mem (instantiate $Mem))
    (core module $Core
      (import "" "mem" (memory 0))
      (import "" "task.return-u32" (func $ret (param i32)))
      (import "" "task.return17" (func $ret17 (param i32)))
      (func $wsum (param $ptr i32) (param $n i32) (result i32)
        (local $i i32) (local $acc i32)
        (block $done
          (loop $l
            (br_if $done (i32.ge_u (local.get $i) (local.get $n)))
            (local.set $acc (i32.add (local.get $acc)
              (i32.mul (i32.add (local.get $i) (i32.const 1))
                (i32.load (i32.add (local.get $ptr) (i32.shl (local.get $i) (i32.const 2)))))))
            (local.set $i (i32.add (local.get $i) (i32.const 1)))
            (br $l)))
        (local.get $acc))
      (func (export "sync17") (param $ptr i32) (result i32)
        (call $wsum (local.get $ptr) (i32.const 17)))
      (func (export "async17") (param $ptr i32) (result i32)
        (call $ret (call $wsum (local.get $ptr) (i32.const 17)))
        (i32.const 0 (; EXIT ;)))
      (func (export "async5") (param i32 i32 i32 i32 i32) (result i32)
        (call $ret
          (i32.add (local.get 0)
            (i32.add (i32.mul (local.get 1) (i32.const 2))
              (i32.add (i32.mul (local.get 2) (i32.const 3))
                (i32.add (i32.mul (local.get 3) (i32.const 4)) (i32.mul (local.get 4) (i32.const 5)))))))
        (i32.const 0 (; EXIT ;)))
      (func $fill17 (param $ptr i32)
        (local $i i32)
        (block $done
          (loop $l
            (br_if $done (i32.ge_u (local.get $i) (i32.const 17)))
            (i32.store (i32.add (local.get $ptr) (i32.shl (local.get $i) (i32.const 2)))
              (i32.add (i32.const 100) (local.get $i)))
            (local.set $i (i32.add (local.get $i) (i32.const 1)))
            (br $l))))
      (func (export "ret17") (result i32)
        (call $fill17 (i32.const 512))
        (call $ret17 (i32.const 512))
        (i32.const 0 (; EXIT ;)))
      (func (export "ret17-bad") (result i32)
        (call $fill17 (i32.const 512))
        (call $ret17 (i32.const 514))
        (i32.const 0 (; EXIT ;)))
      (func (export "cb") (param i32 i32 i32) (result i32)
        unreachable))
    (type $t17 (tuple u32 u32 u32 u32 u32 u32 u32 u32 u32 u32 u32 u32 u32 u32 u32 u32 u32))
    (core func $task.return-u32 (canon task.return (result u32)))
    (core func $task.return17 (canon task.return (result $t17) (memory (core memory $mem "mem"))))
    (core instance $core (instantiate $Core
      (with "" (instance
        (export "mem" (memory $mem "mem"))
        (export "task.return-u32" (func $task.return-u32))
        (export "task.return17" (func $task.return17))))))
    (func (export "sync17") async
      (param "a0" u32) (param "a1" u32) (param "a2" u32) (param "a3" u32) (param "a4" u32) (param "a5" u32)
      (param "a6" u32) (param "a7" u32) (param "a8" u32) (param "a9" u32) (param "a10" u32) (param "a11" u32)
      (param "a12" u32) (param "a13" u32) (param "a14" u32) (param "a15" u32) (param "a16" u32) (result u32)
      (canon lift (core func $core "sync17") (memory (core memory $mem "mem")) (realloc (core func $mem "realloc"))))
    (func (export "async17") async
      (param "a0" u32) (param "a1" u32) (param "a2" u32) (param "a3" u32) (param "a4" u32) (param "a5" u32)
      (param "a6" u32) (param "a7" u32) (param "a8" u32) (param "a9" u32) (param "a10" u32) (param "a11" u32)
      (param "a12" u32) (param "a13" u32) (param "a14" u32) (param "a15" u32) (param "a16" u32) (result u32)
      (canon lift (core func $core "async17") async (callback (core func $core "cb"))
        (memory (core memory $mem "mem")) (realloc (core func $mem "realloc"))))
    (func (export "async5") async (param "a0" u32) (param "a1" u32) (param "a2" u32) (param "a3" u32) (param "a4" u32)
      (result u32)
      (canon lift (core func $core "async5") async (callback (core func $core "cb"))))
    (func (export "ret17") async (result $t17)
      (canon lift (core func $core "ret17") async (callback (core func $core "cb")) (memory (core memory $mem "mem"))))
    (func (export "ret17-bad") async (result $t17)
      (canon lift (core func $core "ret17-bad") async (callback (core func $core "cb")) (memory (core memory $mem "mem")))))

  (component $Bottom
    (type $t17 (tuple u32 u32 u32 u32 u32 u32 u32 u32 u32 u32 u32 u32 u32 u32 u32 u32 u32))
    (import "sync17" (func $sync17 async
      (param "a0" u32) (param "a1" u32) (param "a2" u32) (param "a3" u32) (param "a4" u32) (param "a5" u32)
      (param "a6" u32) (param "a7" u32) (param "a8" u32) (param "a9" u32) (param "a10" u32) (param "a11" u32)
      (param "a12" u32) (param "a13" u32) (param "a14" u32) (param "a15" u32) (param "a16" u32) (result u32)))
    (import "async17" (func $async17 async
      (param "a0" u32) (param "a1" u32) (param "a2" u32) (param "a3" u32) (param "a4" u32) (param "a5" u32)
      (param "a6" u32) (param "a7" u32) (param "a8" u32) (param "a9" u32) (param "a10" u32) (param "a11" u32)
      (param "a12" u32) (param "a13" u32) (param "a14" u32) (param "a15" u32) (param "a16" u32) (result u32)))
    (import "async5" (func $async5 async (param "a0" u32) (param "a1" u32) (param "a2" u32) (param "a3" u32)
      (param "a4" u32) (result u32)))
    (import "ret17" (func $ret17 async (result $t17)))
    (core module $Memory (memory (export "mem") 1))
    (core instance $memory (instantiate $Memory))
    (core func $sync17-s (canon lower (func $sync17) (memory (core memory $memory "mem"))))
    (core func $sync17-a (canon lower (func $sync17) async (memory (core memory $memory "mem"))))
    (core func $async17-a (canon lower (func $async17) async (memory (core memory $memory "mem"))))
    (core func $async5-a (canon lower (func $async5) async (memory (core memory $memory "mem"))))
    (core func $ret17-a (canon lower (func $ret17) async (memory (core memory $memory "mem"))))
    (core module $Core
      (import "" "mem" (memory 1))
      (import "" "sync17-s" (func $sync17-s (param i32) (result i32)))
      (import "" "sync17-a" (func $sync17-a (param i32 i32) (result i32)))
      (import "" "async17-a" (func $async17-a (param i32 i32) (result i32)))
      (import "" "async5-a" (func $async5-a (param i32 i32) (result i32)))
      (import "" "ret17-a" (func $ret17-a (param i32) (result i32)))
      (func $setup (param $ptr i32) (param $n i32)
        (local $i i32)
        (block $done
          (loop $l
            (br_if $done (i32.ge_u (local.get $i) (local.get $n)))
            (i32.store (i32.add (local.get $ptr) (i32.shl (local.get $i) (i32.const 2)))
              (i32.add (local.get $i) (i32.const 1)))
            (local.set $i (i32.add (local.get $i) (i32.const 1)))
            (br $l))))
      (func $wsum (param $ptr i32) (param $n i32) (result i32)
        (local $i i32) (local $acc i32)
        (block $done
          (loop $l
            (br_if $done (i32.ge_u (local.get $i) (local.get $n)))
            (local.set $acc (i32.add (local.get $acc)
              (i32.mul (i32.add (local.get $i) (i32.const 1))
                (i32.load (i32.add (local.get $ptr) (i32.shl (local.get $i) (i32.const 2)))))))
            (local.set $i (i32.add (local.get $i) (i32.const 1)))
            (br $l)))
        (local.get $acc))
      (func (export "call-sync17-s") (result i32)
        (call $setup (i32.const 64) (i32.const 17))
        (call $sync17-s (i32.const 64)))
      (func (export "call-sync17-a") (result i32)
        (call $setup (i32.const 64) (i32.const 17))
        (if (i32.ne (call $sync17-a (i32.const 64) (i32.const 256)) (i32.const 2 (; RETURNED ;)))
          (then unreachable))
        (i32.load (i32.const 256)))
      (func (export "call-async17-a") (result i32)
        (call $setup (i32.const 64) (i32.const 17))
        (if (i32.ne (call $async17-a (i32.const 64) (i32.const 256)) (i32.const 2 (; RETURNED ;)))
          (then unreachable))
        (i32.load (i32.const 256)))
      (func (export "call-async5-a") (result i32)
        (call $setup (i32.const 64) (i32.const 5))
        (if (i32.ne (call $async5-a (i32.const 64) (i32.const 256)) (i32.const 2 (; RETURNED ;)))
          (then unreachable))
        (i32.load (i32.const 256)))
      (func (export "call-ret17-a") (result i32)
        (if (i32.ne (call $ret17-a (i32.const 512)) (i32.const 2 (; RETURNED ;)))
          (then unreachable))
        (call $wsum (i32.const 512) (i32.const 17))))
    (core instance $core (instantiate $Core
      (with "" (instance
        (export "mem" (memory $memory "mem"))
        (export "sync17-s" (func $sync17-s))
        (export "sync17-a" (func $sync17-a))
        (export "async17-a" (func $async17-a))
        (export "async5-a" (func $async5-a))
        (export "ret17-a" (func $ret17-a))))))
    (func (export "call-sync17-s") async (result u32) (canon lift (core func $core "call-sync17-s")))
    (func (export "call-sync17-a") async (result u32) (canon lift (core func $core "call-sync17-a")))
    (func (export "call-async17-a") async (result u32) (canon lift (core func $core "call-async17-a")))
    (func (export "call-async5-a") async (result u32) (canon lift (core func $core "call-async5-a")))
    (func (export "call-ret17-a") async (result u32) (canon lift (core func $core "call-ret17-a"))))

  (instance $top (instantiate $Top))
  (instance $bottom (instantiate $Bottom
    (with "sync17" (func $top "sync17"))
    (with "async17" (func $top "async17"))
    (with "async5" (func $top "async5"))
    (with "ret17" (func $top "ret17"))))
  (export "call-sync17-s" (func $bottom "call-sync17-s"))
  (export "call-sync17-a" (func $bottom "call-sync17-a"))
  (export "call-async17-a" (func $bottom "call-async17-a"))
  (export "call-async5-a" (func $bottom "call-async5-a"))
  (export "call-ret17-a" (func $bottom "call-ret17-a"))
  (export "sync17" (func $top "sync17"))
  (export "async17" (func $top "async17"))
  (export "ret17-bad" (func $top "ret17-bad")))
