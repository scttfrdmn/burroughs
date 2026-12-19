;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; lock-ended-thread (grave #1772): a created Thread whose wait the store's lock ends. Each export readies a Thread T,
;; yields to it, and traps once T is parked: T's wait is a waitable-set.wait on an empty set (wait-ended-by-lock) or a
;; sync future.read of a future no one writes (sync-read-ended-by-lock). The trap locks the store (ADR 0105), which
;; ends T's wait, and T unwinds holding no run slot. Both oracles read the trap; the witness then asks that the
;; instance's Close return.
;;
;; Measured on wasmtime 49.0.3 (`-W component-model-threading=y -W
;; component-model-async=y,component-model-more-async-builtins=y --invoke`), committed as lock-ended-thread.reading.
;; Assembled with `wasm-tools parse lock-ended-thread.wat -o lock-ended-thread.wasm` (wasm-tools 1.258.0).
(component
  (core module $mm
    (memory (export "m") 1 1)
    (table (export "t") 1 1 funcref))
  (core instance $mi (instantiate $mm))
  (alias core export $mi "m" (core memory $cm))
  (type $fut (future u8))
  (core type $bodyt (func (param i32)))
  (core func $new (canon thread.new-indirect (core type $bodyt) (core table $mi "t")))
  (core func $yieldto (canon thread.yield-then-resume))
  (core func $wsnew (canon waitable-set.new))
  (core func $wswait (canon waitable-set.wait (memory $cm)))
  (core func $fnew (canon future.new $fut))
  (core func $sread (canon future.read $fut (memory $cm)))
  (core module $g
    (import "" "t" (table 1 1 funcref))
    (import "" "new" (func $new (param i32 i32) (result i32)))
    (import "" "yieldto" (func $yieldto (param i32) (result i32)))
    (import "" "wsnew" (func $wsnew (result i32)))
    (import "" "wswait" (func $wswait (param i32 i32) (result i32)))
    (import "" "fnew" (func $fnew (result i64)))
    (import "" "sread" (func $sread (param i32 i32) (result i32)))
    ;; T's body: mode 0 waits on an empty set, mode 1 reads a fresh future synchronously. Neither is ever woken.
    (func $body (param $mode i32)
      (if (local.get $mode)
        (then (drop (call $sread (i32.wrap_i64 (call $fnew)) (i32.const 64))))
        (else (drop (call $wswait (call $wsnew) (i32.const 64))))))
    (elem (i32.const 0) $body)
    (func $run (param $mode i32)
      (drop (call $yieldto (call $new (i32.const 0) (local.get $mode))))
      unreachable)
    (func (export "wait-ended-by-lock") (call $run (i32.const 0)))
    (func (export "sync-read-ended-by-lock") (call $run (i32.const 1))))
  (core instance $gi (instantiate $g (with "" (instance (export "t" (table $mi "t"))
    (export "new" (func $new)) (export "yieldto" (func $yieldto)) (export "wsnew" (func $wsnew))
    (export "wswait" (func $wswait)) (export "fnew" (func $fnew)) (export "sread" (func $sread))))))
  (type $at (func async))
  (func (export "wait-ended-by-lock") (type $at) (canon lift (core func $gi "wait-ended-by-lock")))
  (func (export "sync-read-ended-by-lock") (type $at) (canon lift (core func $gi "sync-read-ended-by-lock"))))
