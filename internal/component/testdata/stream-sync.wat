;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; stream-sync (#1272, ADR 0189): stream.read and stream.write in their SYNC form, on one stream<u8> per export minted
;; by stream.new, each copy of one element. The value written is 7. A stream copy returns its count packed with its
;; result, (n << 4) | code, so a one-element COMPLETED is 16.
;;
;; def:copy waits for its own event when the form is sync and the copy did not complete inline
;; (def:copy:"end.wait_for_pending_event()"), and traps a sync copy on an end joined to a set
;; (def:copy:"trap_if(end.in_waitable_set() and not opts.async_)").
;;
;;   - sync-write-to-parked-read, sync-read-of-parked-write: the other end's copy is parked (async), so the sync copy
;;     completes inline and returns 16; the read's row adds the byte, 16 | (7 << 8).
;;   - sync-write-after-reader-dropped: the reader's drop left the writer a DROPPED of no element, which the sync write
;;     takes inline: 1.
;;   - sync-write-joined, sync-read-joined: the end is joined to a set, so the sync copy traps.
;;   - sync-write-no-reader, sync-read-no-writer: nothing else can complete the copy, so the sync wait is never woken.
;;     The export is async-typed, so the pin's sync tail does not judge it: both oracles hang.
;;   - sync-write-no-reader-sync-typed: the same in a sync-typed export, which the sync tail judges.
;;
;; Every export but the last is async-typed and lifted sync. Measured on wasmtime 49.0.3 (`--invoke`, with
;; `component-model-more-async-builtins`), committed as stream-sync.reading. Assembled with `wasm-tools parse
;; stream-sync.wat -o stream-sync.wasm` (wasm-tools 1.258.0). The memory is 1 1, so heap-backed.
(component
  (core module $mm (memory (export "m") 1 1))
  (core instance $mi (instantiate $mm))
  (alias core export $mi "m" (core memory $m))
  (type $s (stream u8))
  (core func $snew (canon stream.new $s))
  (core func $aread (canon stream.read $s async (memory $m)))
  (core func $awrite (canon stream.write $s async (memory $m)))
  (core func $sread (canon stream.read $s (memory $m)))
  (core func $swrite (canon stream.write $s (memory $m)))
  (core func $sdropr (canon stream.drop-readable $s))
  (core func $wsnew (canon waitable-set.new))
  (core func $wsjoin (canon waitable.join))
  (core module $gm
    (import "" "mem" (memory 1 1))
    (import "" "snew" (func $snew (result i64)))
    (import "" "aread" (func $aread (param i32 i32 i32) (result i32)))
    (import "" "awrite" (func $awrite (param i32 i32 i32) (result i32)))
    (import "" "sread" (func $sread (param i32 i32 i32) (result i32)))
    (import "" "swrite" (func $swrite (param i32 i32 i32) (result i32)))
    (import "" "sdropr" (func $sdropr (param i32)))
    (import "" "wsnew" (func $wsnew (result i32)))
    (import "" "wsjoin" (func $wsjoin (param i32 i32)))
    (global $r (mut i32) (i32.const 0))
    (global $w (mut i32) (i32.const 0))
    ;; 64: the write buffer (7)  128: the read buffer
    (func $split
      (local $s i64)
      (local.set $s (call $snew))
      (global.set $r (i32.wrap_i64 (local.get $s)))
      (global.set $w (i32.wrap_i64 (i64.shr_u (local.get $s) (i64.const 32))))
      (i32.store8 (i32.const 64) (i32.const 7))
      (i32.store8 (i32.const 128) (i32.const 0)))
    (func $join (param $h i32)
      (call $wsjoin (local.get $h) (call $wsnew)))

    (func (export "sync-write-to-parked-read") (result i32)
      (call $split)
      (drop (call $aread (global.get $r) (i32.const 128) (i32.const 1)))
      (call $swrite (global.get $w) (i32.const 64) (i32.const 1)))
    (func (export "sync-read-of-parked-write") (result i32)
      (call $split)
      (drop (call $awrite (global.get $w) (i32.const 64) (i32.const 1)))
      (i32.or (call $sread (global.get $r) (i32.const 128) (i32.const 1))
              (i32.shl (i32.load8_u (i32.const 128)) (i32.const 8))))
    (func (export "sync-write-after-reader-dropped") (result i32)
      (call $split)
      (call $sdropr (global.get $r))
      (call $swrite (global.get $w) (i32.const 64) (i32.const 1)))
    (func (export "sync-write-joined") (result i32)
      (call $split)
      (call $join (global.get $w))
      (call $swrite (global.get $w) (i32.const 64) (i32.const 1)))
    (func (export "sync-read-joined") (result i32)
      (call $split)
      (call $join (global.get $r))
      (call $sread (global.get $r) (i32.const 128) (i32.const 1)))
    (func (export "sync-write-no-reader") (result i32)
      (call $split)
      (call $swrite (global.get $w) (i32.const 64) (i32.const 1)))
    (func (export "sync-read-no-writer") (result i32)
      (call $split)
      (call $sread (global.get $r) (i32.const 128) (i32.const 1))))
  (core instance $gi (instantiate $gm (with "" (instance (export "mem" (memory $m))
    (export "snew" (func $snew)) (export "aread" (func $aread)) (export "awrite" (func $awrite))
    (export "sread" (func $sread)) (export "swrite" (func $swrite)) (export "sdropr" (func $sdropr))
    (export "wsnew" (func $wsnew)) (export "wsjoin" (func $wsjoin))))))
  (type $at (func async (result u32)))
  (type $st (func (result u32)))
  (func (export "sync-write-to-parked-read") (type $at) (canon lift (core func $gi "sync-write-to-parked-read")))
  (func (export "sync-read-of-parked-write") (type $at) (canon lift (core func $gi "sync-read-of-parked-write")))
  (func (export "sync-write-after-reader-dropped") (type $at)
    (canon lift (core func $gi "sync-write-after-reader-dropped")))
  (func (export "sync-write-joined") (type $at) (canon lift (core func $gi "sync-write-joined")))
  (func (export "sync-read-joined") (type $at) (canon lift (core func $gi "sync-read-joined")))
  (func (export "sync-write-no-reader") (type $at) (canon lift (core func $gi "sync-write-no-reader")))
  (func (export "sync-read-no-writer") (type $at) (canon lift (core func $gi "sync-read-no-writer")))
  (func (export "sync-write-no-reader-sync-typed") (type $st) (canon lift (core func $gi "sync-write-no-reader"))))
