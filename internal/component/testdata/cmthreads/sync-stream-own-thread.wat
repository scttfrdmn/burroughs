;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; sync-stream-own-thread (#1272, ADR 0189): a SYNC stream.read or stream.write that a Thread of its own instance
;; completes, the wake stream-sync.wat's hang rows cannot have. Each export is a sync-typed, sync-lifted `run` that
;; creates a stream<u8>, readies a Thread T and then makes its sync copy of one element, which waits
;; (def:copy:"end.wait_for_pending_event()"). The sync tail has a candidate, T, so the wait is admitted; T's async copy
;; is the second arriver and completes both ends, so the sync copy returns a one-element COMPLETED, (1 << 4) | 0, packed
;; with the byte at the read buffer: 16 | (7 << 8).
;;
;;   - sync-read-own-thread: T writes 7; run's sync read waits for it.
;;   - sync-write-own-thread: T reads; run's sync write of 7 waits for it.
;;   - sync-read-own-thread-control: T does nothing, so no candidate can complete the read and the sync tail traps.
;;   - sync-read-cancelled-by-thread: T cancels run's waiting read, which traps in T, the reader having a sync waiter
;;     (def:cancel_copy:"trap_if(end.has_sync_waiter)").
;;   - sync-write-cancelled-by-thread: the same of run's waiting write.
;;   - sync-read-joined-by-thread: T joins run's waiting reader to a set, which traps in T
;;     (def:canon_waitable_join:"trap_if(w.has_sync_waiter)").
;;
;; Measured on wasmtime 49.0.3 (`-W component-model-threading=y -W
;; component-model-async=y,component-model-more-async-builtins=y --invoke`), committed as ../stream-sync.reading.
;; Assembled with `wasm-tools parse sync-stream-own-thread.wat -o sync-stream-own-thread.wasm` (wasm-tools 1.258.0).
;; The memory is 1 1, so heap-backed.
(component
  (core module $memmod (memory (export "m") 1 1))
  (core instance $memi (instantiate $memmod))
  (alias core export $memi "m" (core memory $cm))
  (type $str (stream u8))
  (core type $bodyt (func (param i32)))
  (core func $snew (canon stream.new $str))
  (core func $aread (canon stream.read $str (memory $cm) async))
  (core func $awrite (canon stream.write $str (memory $cm) async))
  (core func $sread (canon stream.read $str (memory $cm)))
  (core func $swrite (canon stream.write $str (memory $cm)))
  (core func $later (canon thread.resume-later))
  (core func $scr (canon stream.cancel-read $str))
  (core func $scw (canon stream.cancel-write $str))
  (core func $wsnew (canon waitable-set.new))
  (core func $wsjoin (canon waitable.join))
  (core module $tmod
    (import "" "mem" (memory 1 1))
    (import "" "aread" (func $aread (param i32 i32 i32) (result i32)))
    (import "" "awrite" (func $awrite (param i32 i32 i32) (result i32)))
    (import "" "scr" (func $scr (param i32) (result i32)))
    (import "" "scw" (func $scw (param i32) (result i32)))
    (import "" "wsnew" (func $wsnew (result i32)))
    (import "" "wsjoin" (func $wsjoin (param i32 i32)))
    (table (export "t") 6 6 funcref)
    ;; slot 0, T writes 7 into the writable end at mem[20]; slot 1, T reads the readable end at mem[16] into 128;
    ;; slot 2, T does nothing; slot 3, T cancels the read on mem[16]; slot 4, T joins mem[16] to a set; slot 5, T
    ;; cancels the write on mem[20].
    (func $tw (param i32)
      (i32.store8 (i32.const 64) (i32.const 7))
      (drop (call $awrite (i32.load (i32.const 20)) (i32.const 64) (i32.const 1))))
    (func $tr (param i32)
      (drop (call $aread (i32.load (i32.const 16)) (i32.const 128) (i32.const 1))))
    (func $tn (param i32))
    (func $tc (param i32)
      (drop (call $scr (i32.load (i32.const 16)))))
    (func $tj (param i32)
      (call $wsjoin (i32.load (i32.const 16)) (call $wsnew)))
    (func $tcw (param i32)
      (drop (call $scw (i32.load (i32.const 20)))))
    (elem (i32.const 0) $tw $tr $tn $tc $tj $tcw))
  (core instance $ti (instantiate $tmod (with "" (instance (export "mem" (memory $cm))
    (export "aread" (func $aread)) (export "awrite" (func $awrite)) (export "scr" (func $scr))
    (export "scw" (func $scw)) (export "wsnew" (func $wsnew)) (export "wsjoin" (func $wsjoin))))))
  (core func $new (canon thread.new-indirect (core type $bodyt) (core table $ti "t")))
  (core module $m
    (import "" "mem" (memory 1 1))
    (import "" "snew" (func $snew (result i64)))
    (import "" "sread" (func $sread (param i32 i32 i32) (result i32)))
    (import "" "swrite" (func $swrite (param i32 i32 i32) (result i32)))
    (import "" "new" (func $new (param i32 i32) (result i32)))
    (import "" "later" (func $later (param i32)))
    ;; 16: ri  20: wi  64: the write buffer  128: the read buffer
    (func $setup (param $slot i32) (local $s i64)
      (local.set $s (call $snew))
      (i32.store (i32.const 16) (i32.wrap_i64 (local.get $s)))
      (i32.store (i32.const 20) (i32.wrap_i64 (i64.shr_u (local.get $s) (i64.const 32))))
      (i32.store8 (i32.const 128) (i32.const 0))
      (call $later (call $new (local.get $slot) (i32.const 0))))
    (func $packed (param $r i32) (result i32)
      (i32.or (local.get $r) (i32.shl (i32.load8_u (i32.const 128)) (i32.const 8))))
    (func $read (param $slot i32) (result i32)
      (call $setup (local.get $slot))
      (call $packed (call $sread (i32.load (i32.const 16)) (i32.const 128) (i32.const 1))))
    (func $write (param $slot i32) (result i32)
      (call $setup (local.get $slot))
      (i32.store8 (i32.const 64) (i32.const 7))
      (call $packed (call $swrite (i32.load (i32.const 20)) (i32.const 64) (i32.const 1))))
    (func (export "sync-read-own-thread") (result i32) (call $read (i32.const 0)))
    (func (export "sync-write-own-thread") (result i32) (call $write (i32.const 1)))
    (func (export "sync-read-own-thread-control") (result i32) (call $read (i32.const 2)))
    (func (export "sync-read-cancelled-by-thread") (result i32) (call $read (i32.const 3)))
    (func (export "sync-read-joined-by-thread") (result i32) (call $read (i32.const 4)))
    (func (export "sync-write-cancelled-by-thread") (result i32) (call $write (i32.const 5))))
  (core instance $mi (instantiate $m
    (with "" (instance (export "mem" (memory $cm)) (export "snew" (func $snew)) (export "sread" (func $sread))
                       (export "swrite" (func $swrite)) (export "new" (func $new)) (export "later" (func $later))))))
  (type $rt (func (result u32)))
  (func (export "sync-read-own-thread") (type $rt) (canon lift (core func $mi "sync-read-own-thread")))
  (func (export "sync-write-own-thread") (type $rt) (canon lift (core func $mi "sync-write-own-thread")))
  (func (export "sync-read-own-thread-control") (type $rt) (canon lift (core func $mi "sync-read-own-thread-control")))
  (func (export "sync-read-cancelled-by-thread") (type $rt) (canon lift (core func $mi "sync-read-cancelled-by-thread")))
  (func (export "sync-read-joined-by-thread") (type $rt) (canon lift (core func $mi "sync-read-joined-by-thread")))
  (func (export "sync-write-cancelled-by-thread") (type $rt)
    (canon lift (core func $mi "sync-write-cancelled-by-thread"))))
