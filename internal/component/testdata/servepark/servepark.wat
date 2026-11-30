;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; servepark: ADR 0148's hand-written WAT reactor (#1429, E3), in F12-in slice 0's shape (#1387): a core module whose
;; `wasi:http/handler@0.3.0#handle` is async-lifted with a callback, componentized by build.sh with `wasm-tools
;; component embed` and `component new` over the rustup-vendored wasip3 0.8.0 WIT, world wasi:http/service@0.3.0
;; (wit/world.wit). PROVENANCE has the recipe's outputs and wasmtime 49.0.3's readings.
;;
;; **Its first task parks on what only the next request delivers.** A task that finds no wake writer in the
;; instance's global is a FIRST: it makes a stream<u8>, leaves the stream's writable end in the global, starts a
;; one-byte read of the readable end (BLOCKED, since nothing has written), says on stderr that it is parked, and WAITs
;; on its own set. A task that finds a wake writer is a SECOND: it writes one byte into it, which completes at once
;; because the first task's read is in flight (F15's pin rule 1, a same-instance stream write into a read in flight),
;; drops the writer, clears the global, and answers. The first task's read then completes, and it answers. So a second
;; request that enters the first's instance answers both, and one that enters another instance is a first there and
;; parks too. ADR 0148 designed the wake as a future; it is a stream, so the wake is pin rule 1's own shape.
;;
;; Each answer is 200 with no body, an `x-task` header naming `first` or `second`, and trailers ok(none). Each task's
;; state is its own record, found through context slot 0. TASK_CANCELLED is answered by task.cancel and EXIT.
;;
;; Memory: 0x100 and 0x120 the two header lists (name ptr, name len, value ptr, value len); 0x200 "x-task", 0x210
;; "first", 0x220 "second"; 0x300 the stderr line; 0x400 retptr scratch; 0x1000 + slot*32 the per-task record (0 role,
;; 4 set, 8 state, 12 wake readable end, 16 trailers writable end, 20 stderr writable end); 0x5000 the read buffer;
;; 0x5010 the wake byte; 0x6000 the trailers payload ok(none), all zero.
(module
  (import "wasi:http/types@0.3.0" "[static]fields.from-list" (func $fields_from_list (param i32 i32 i32)))
  (import "wasi:http/types@0.3.0" "[static]response.new" (func $response_new (param i32 i32 i32 i32 i32)))
  (import "wasi:http/types@0.3.0" "[resource-drop]request" (func $drop_request (param i32)))
  (import "wasi:http/types@0.3.0" "[stream-new-0][static]response.new" (func $stream_new (result i64)))
  (import "wasi:http/types@0.3.0" "[async-lower][stream-read-0][static]response.new" (func $stream_read (param i32 i32 i32) (result i32)))
  (import "wasi:http/types@0.3.0" "[async-lower][stream-write-0][static]response.new" (func $stream_write (param i32 i32 i32) (result i32)))
  (import "wasi:http/types@0.3.0" "[stream-drop-readable-0][static]response.new" (func $stream_drop_r (param i32)))
  (import "wasi:http/types@0.3.0" "[stream-drop-writable-0][static]response.new" (func $stream_drop_w (param i32)))
  (import "wasi:http/types@0.3.0" "[future-new-1][static]response.new" (func $fut_new (result i64)))
  (import "wasi:http/types@0.3.0" "[async-lower][future-write-1][static]response.new" (func $fut_write (param i32 i32) (result i32)))
  (import "wasi:http/types@0.3.0" "[future-drop-writable-1][static]response.new" (func $fut_drop_w (param i32)))
  (import "wasi:http/types@0.3.0" "[future-drop-readable-2][static]response.new" (func $tx_drop_r (param i32)))
  (import "wasi:cli/stderr@0.3.0" "write-via-stream" (func $err_wvs (param i32) (result i32)))
  (import "wasi:cli/stderr@0.3.0" "[stream-new-0]write-via-stream" (func $err_new (result i64)))
  (import "wasi:cli/stderr@0.3.0" "[async-lower][stream-write-0]write-via-stream" (func $err_write (param i32 i32 i32) (result i32)))
  (import "wasi:cli/stderr@0.3.0" "[stream-drop-writable-0]write-via-stream" (func $err_drop_w (param i32)))
  (import "wasi:cli/stderr@0.3.0" "[future-drop-readable-1]write-via-stream" (func $err_fut_drop_r (param i32)))
  (import "$root" "[waitable-set-new]" (func $ws_new (result i32)))
  (import "$root" "[waitable-join]" (func $join (param i32 i32)))
  (import "$root" "[waitable-set-drop]" (func $ws_drop (param i32)))
  (import "$root" "[context-get-0]" (func $ctx_get (result i32)))
  (import "$root" "[context-set-0]" (func $ctx_set (param i32)))
  (import "[export]$root" "[task-cancel]" (func $task_cancel))
  (import "[export]wasi:http/handler@0.3.0" "[task-return]handle" (func $task_return (param i32 i32 i32 i64 i32 i32 i32 i32)))

  (memory (export "memory") 1)
  (global $seq (mut i32) (i32.const 0))
  (global $wake (mut i32) (i32.const 0)) ;; the first task's wake stream's writable end, 0 for none
  (global $heap (mut i32) (i32.const 0x8000))

  (data (i32.const 0x100) "\00\02\00\00\06\00\00\00\10\02\00\00\05\00\00\00")
  (data (i32.const 0x120) "\00\02\00\00\06\00\00\00\20\02\00\00\06\00\00\00")
  (data (i32.const 0x200) "x-task")
  (data (i32.const 0x210) "first")
  (data (i32.const 0x220) "second")
  (data (i32.const 0x300) "servepark: the first task is parked, its wake read pending\n")
  (data (i32.const 0x5010) "w")

  (func $cabi_realloc (export "cabi_realloc") (param $old i32) (param $oldsz i32) (param $align i32) (param $sz i32) (result i32)
    (local $p i32)
    (local.set $p (i32.and (i32.add (global.get $heap) (i32.sub (local.get $align) (i32.const 1)))
                           (i32.sub (i32.const 0) (local.get $align))))
    (global.set $heap (i32.add (local.get $p) (local.get $sz)))
    (block $ok
      (br_if $ok (i32.le_u (global.get $heap) (i32.mul (memory.size) (i32.const 65536))))
      (drop (memory.grow (i32.add (i32.shr_u (i32.sub (global.get $heap) (i32.mul (memory.size) (i32.const 65536))) (i32.const 16)) (i32.const 1)))))
    (if (local.get $oldsz) (then (memory.copy (local.get $p) (local.get $old) (local.get $oldsz))))
    (local.get $p))

  ;; named traps, so a trap says which
  (func $trap_wake_blocked unreachable)
  (func $trap_bad_event unreachable)
  (func $trap_no_context unreachable)
  (func $trap_fields unreachable)

  (func $wait (param $rec i32) (result i32)
    (i32.or (i32.const 2) (i32.shl (i32.load offset=4 (local.get $rec)) (i32.const 4))))

  ;; respond builds the task's response, answers with it, and writes its trailers: EXIT, or WAIT for the write (state 3).
  (func $respond (param $rec i32) (result i32)
    (local $fields i32) (local $fn i64) (local $r i32)
    (call $fields_from_list (select (i32.const 0x100) (i32.const 0x120) (i32.eqz (i32.load offset=0 (local.get $rec))))
                            (i32.const 1) (i32.const 0x410))
    (if (i32.load8_u (i32.const 0x410)) (then (call $trap_fields)))
    (local.set $fields (i32.load (i32.const 0x414)))
    (local.set $fn (call $fut_new))
    (i32.store offset=16 (local.get $rec) (i32.wrap_i64 (i64.shr_u (local.get $fn) (i64.const 32))))
    ;; contents none: the option's discriminant 0, and no stream
    (call $response_new (local.get $fields) (i32.const 0) (i32.const 0) (i32.wrap_i64 (local.get $fn)) (i32.const 0x420))
    (call $tx_drop_r (i32.load (i32.const 0x424)))
    (call $task_return (i32.const 0) (i32.load (i32.const 0x420)) (i32.const 0) (i64.const 0) (i32.const 0) (i32.const 0) (i32.const 0) (i32.const 0))
    (local.set $r (call $fut_write (i32.load offset=16 (local.get $rec)) (i32.const 0x6000)))
    (if (i32.eq (local.get $r) (i32.const -1)) (then
      (call $join (i32.load offset=16 (local.get $rec)) (i32.load offset=4 (local.get $rec)))
      (i32.store offset=8 (local.get $rec) (i32.const 3))
      (return (call $wait (local.get $rec)))))
    (call $finish (local.get $rec)))

  (func $finish (param $rec i32) (result i32)
    (call $fut_drop_w (i32.load offset=16 (local.get $rec)))
    (call $ws_drop (i32.load offset=4 (local.get $rec)))
    (i32.const 0))

  ;; say writes the stderr line through write-via-stream; a write that blocks is waited for (state 2), else the first
  ;; task waits for its wake (state 1).
  (func $say (param $rec i32) (result i32)
    (local $sn i64) (local $r i32)
    (local.set $sn (call $err_new))
    (i32.store offset=20 (local.get $rec) (i32.wrap_i64 (i64.shr_u (local.get $sn) (i64.const 32))))
    (call $err_fut_drop_r (call $err_wvs (i32.wrap_i64 (local.get $sn))))
    (local.set $r (call $err_write (i32.load offset=20 (local.get $rec)) (i32.const 0x300) (i32.const 59)))
    (if (i32.eq (local.get $r) (i32.const -1)) (then
      (call $join (i32.load offset=20 (local.get $rec)) (i32.load offset=4 (local.get $rec)))
      (i32.store offset=8 (local.get $rec) (i32.const 2))
      (return (call $wait (local.get $rec)))))
    (call $err_drop_w (i32.load offset=20 (local.get $rec)))
    (i32.store offset=8 (local.get $rec) (i32.const 1))
    (call $wait (local.get $rec)))

  (func $handle (export "[async-lift]wasi:http/handler@0.3.0#handle") (param $req i32) (result i32)
    (local $rec i32) (local $sn i64) (local $r i32)
    (local.set $rec (i32.add (i32.const 0x1000) (i32.mul (i32.and (global.get $seq) (i32.const 63)) (i32.const 32))))
    (global.set $seq (i32.add (global.get $seq) (i32.const 1)))
    (memory.fill (local.get $rec) (i32.const 0) (i32.const 32))
    (call $ctx_set (local.get $rec))
    (call $drop_request (local.get $req))
    (i32.store offset=4 (local.get $rec) (call $ws_new))
    (if (global.get $wake) (then
      ;; a SECOND: wake the first, which completes at once, its read being in flight
      (i32.store offset=0 (local.get $rec) (i32.const 1))
      (local.set $r (call $stream_write (global.get $wake) (i32.const 0x5010) (i32.const 1)))
      (if (i32.eq (local.get $r) (i32.const -1)) (then (call $trap_wake_blocked)))
      (call $stream_drop_w (global.get $wake))
      (global.set $wake (i32.const 0))
      (return (call $respond (local.get $rec)))))
    ;; a FIRST: leave the wake writer in the global and read its stream
    (local.set $sn (call $stream_new))
    (global.set $wake (i32.wrap_i64 (i64.shr_u (local.get $sn) (i64.const 32))))
    (i32.store offset=12 (local.get $rec) (i32.wrap_i64 (local.get $sn)))
    (local.set $r (call $stream_read (i32.load offset=12 (local.get $rec)) (i32.const 0x5000) (i32.const 1)))
    (if (i32.ne (local.get $r) (i32.const -1)) (then (call $trap_bad_event)))
    (call $join (i32.load offset=12 (local.get $rec)) (i32.load offset=4 (local.get $rec)))
    (call $say (local.get $rec)))

  (func $callback (export "[callback][async-lift]wasi:http/handler@0.3.0#handle") (param $ev i32) (param $p1 i32) (param $p2 i32) (result i32)
    (local $rec i32) (local $st i32)
    (local.set $rec (call $ctx_get))
    (if (i32.eqz (local.get $rec)) (then (call $trap_no_context)))
    ;; TASK_CANCELLED: the task is cancelled, and ends
    (if (i32.eq (local.get $ev) (i32.const 6)) (then
      (call $task_cancel)
      (return (i32.const 0))))
    (local.set $st (i32.load offset=8 (local.get $rec)))
    ;; 2: the stderr line's write completed; wait for the wake
    (if (i32.eq (local.get $st) (i32.const 2)) (then
      (if (i32.ne (local.get $ev) (i32.const 3)) (then (call $trap_bad_event)))
      (call $join (local.get $p1) (i32.const 0))
      (call $err_drop_w (local.get $p1))
      (i32.store offset=8 (local.get $rec) (i32.const 1))
      (return (call $wait (local.get $rec)))))
    ;; 1: the wake read completed: the first answers
    (if (i32.eq (local.get $st) (i32.const 1)) (then
      (if (i32.ne (local.get $ev) (i32.const 2)) (then (call $trap_bad_event)))
      (call $join (local.get $p1) (i32.const 0))
      (call $stream_drop_r (local.get $p1))
      (return (call $respond (local.get $rec)))))
    ;; 3: the trailers' write completed
    (if (i32.eq (local.get $st) (i32.const 3)) (then
      (if (i32.ne (local.get $ev) (i32.const 5)) (then (call $trap_bad_event)))
      (call $join (local.get $p1) (i32.const 0))
      (return (call $finish (local.get $rec)))))
    (call $trap_bad_event)
    (unreachable))
)
