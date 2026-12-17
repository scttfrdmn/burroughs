;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; caller-realloc (#1662): a sync cross-component call's result is lowered into the caller through the CALLER's
;; realloc, and def:LiftLowerContext.reallocate's two traps hold on that side as they do on the callee's:
;; `trap_if(ptr != align_to(ptr, alignment))`, then `trap_if(ptr + new_byte_length > len(self.opts.memory))`, the
;; second for a zero-byte request too. The callee returns a `list<u32>`, [7, 9] or [], and the caller's realloc returns
;; whatever pointer the row set first. Each export returns the sum of the list it got back plus the pointer it was
;; stored at, so a stored list reads as a number and a trap reads as a trap.
;;
;; Rows: `aligned` and `empty-at-end` are the controls, the second at the bound itself (65536 + 0 is not past a
;; one-page memory). `misaligned` and `empty-past-end` are #1662's two wrong answers. `past-end` is a write past the
;; end, which trapped before the repair at the write, and `misaligned-past-end` is -1, both misaligned and past the
;; end, whose trap is the alignment one because the reference checks alignment first.
;;
;; Measured on wasmtime 49.0.3 (`--invoke`), committed as caller-realloc.reading.
;; Assembled with `wasm-tools parse caller-realloc.wat -o caller-realloc.wasm` (wasm-tools 1.258.0).
(component
  (component $callee
    (core module $m
      (memory (export "mem") 1)
      (data (i32.const 32) "\07\00\00\00\09\00\00\00")
      (func (export "two") (result i32)
        (i32.store (i32.const 16) (i32.const 32))
        (i32.store (i32.const 20) (i32.const 2))
        (i32.const 16))
      (func (export "none") (result i32)
        (i32.store (i32.const 24) (i32.const 32))
        (i32.store (i32.const 28) (i32.const 0))
        (i32.const 24)))
    (core instance $i (instantiate $m))
    (alias core export $i "mem" (core memory $mem))
    (func (export "two") (result (list u32)) (canon lift (core func $i "two") (memory $mem)))
    (func (export "none") (result (list u32)) (canon lift (core func $i "none") (memory $mem))))
  (instance $c (instantiate $callee))

  ;; The caller's memory and its realloc, which returns the pointer `set` last stored.
  (core module $heap
    (memory (export "mem") 1)
    (global $next (mut i32) (i32.const 0))
    (func (export "realloc") (param i32 i32 i32 i32) (result i32) (global.get $next))
    (func (export "set") (param i32) (global.set $next (local.get 0))))
  (core instance $h (instantiate $heap))
  (alias core export $h "mem" (core memory $hmem))
  (alias core export $h "realloc" (core func $hrealloc))
  (core func $two (canon lower (func $c "two") (memory $hmem) (realloc $hrealloc)))
  (core func $none (canon lower (func $c "none") (memory $hmem) (realloc $hrealloc)))

  (core module $run
    (import "h" "mem" (memory 1))
    (import "h" "set" (func $set (param i32)))
    (import "c" "two" (func $two (param i32)))
    (import "c" "none" (func $none (param i32)))
    ;; The result pair lands at 8: the list's pointer, then its length. The sum reads the stored elements.
    (func $sum (result i32) (local $p i32) (local $n i32) (local $s i32)
      (local.set $p (i32.load (i32.const 8)))
      (local.set $n (i32.load (i32.const 12)))
      (local.set $s (local.get $p))
      (block $done
        (loop $l
          (br_if $done (i32.eqz (local.get $n)))
          (local.set $s (i32.add (local.get $s) (i32.load (local.get $p))))
          (local.set $p (i32.add (local.get $p) (i32.const 4)))
          (local.set $n (i32.sub (local.get $n) (i32.const 1)))
          (br $l)))
      (local.get $s))
    (func (export "aligned") (result i32)
      (call $set (i32.const 64)) (call $two (i32.const 8)) (call $sum))
    (func (export "misaligned") (result i32)
      (call $set (i32.const 66)) (call $two (i32.const 8)) (call $sum))
    (func (export "past-end") (result i32)
      (call $set (i32.const 65532)) (call $two (i32.const 8)) (call $sum))
    (func (export "misaligned-past-end") (result i32)
      (call $set (i32.const -1)) (call $two (i32.const 8)) (call $sum))
    (func (export "empty-at-end") (result i32)
      (call $set (i32.const 65536)) (call $none (i32.const 8)) (call $sum))
    (func (export "empty-past-end") (result i32)
      (call $set (i32.const 65540)) (call $none (i32.const 8)) (call $sum)))
  (core instance $r (instantiate $run
    (with "h" (instance $h))
    (with "c" (instance (export "two" (func $two)) (export "none" (func $none))))))
  (func (export "aligned") (result u32) (canon lift (core func $r "aligned")))
  (func (export "misaligned") (result u32) (canon lift (core func $r "misaligned")))
  (func (export "past-end") (result u32) (canon lift (core func $r "past-end")))
  (func (export "misaligned-past-end") (result u32) (canon lift (core func $r "misaligned-past-end")))
  (func (export "empty-at-end") (result u32) (canon lift (core func $r "empty-at-end")))
  (func (export "empty-past-end") (result u32) (canon lift (core func $r "empty-past-end"))))
