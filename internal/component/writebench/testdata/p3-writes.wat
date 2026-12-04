;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; p3-writes (ADR 0159's falsifier): a WASI 0.3 component whose `write-lines` export hands stdout's write-via-stream the
;; readable end of a new stream<u8>, makes 1000 stream.writes of one 32-byte line into its writable end, waiting on a
;; waitable set for any that returns BLOCKED, then drops the writable end and returns 0. Its stdout imports are
;; write-via-stream-error-code.wat's, and its wait is fs-run.wat's. It writes 32000 bytes to stdout. The export is a
;; sync lift of a u32, as p2-writes.wat's is; a single agent's writes are each host-first, so none returns BLOCKED.
;; Assembled with `wasm-tools parse p3-writes.wat -o p3-writes.wasm` (wasm-tools 1.258.0).
(component
  (type $types-t (instance
    (type $ec (enum "io" "illegal-byte-sequence" "pipe"))
    (export "error-code" (type (eq $ec)))))
  (import "wasi:cli/types@0.3.0" (instance $types (type $types-t)))
  (alias export $types "error-code" (type $error-code))
  (type $stdout-t (instance
    (alias outer 1 $error-code (type $ec))
    (export "error-code" (type $ec2 (eq $ec)))
    (type $s (stream u8))
    (type $r (result (error $ec2)))
    (type $f (future $r))
    (export "write-via-stream" (func (param "data" $s) (result $f)))))
  (import "wasi:cli/stdout@0.3.0" (instance $stdout (type $stdout-t)))
  (alias export $stdout "write-via-stream" (func $wvs))
  (type $bytes (stream u8))
  (core module $mm (memory (export "m") 1))
  (core instance $mi (instantiate $mm))
  (alias core export $mi "m" (core memory $m))
  (core func $wvs-low (canon lower (func $wvs)))
  (core func $snew (canon stream.new $bytes))
  (core func $swrite (canon stream.write $bytes async (memory $m)))
  (core func $sdropw (canon stream.drop-writable $bytes))
  (core func $wsnew (canon waitable-set.new))
  (core func $wsjoin (canon waitable.join))
  (core func $wswait (canon waitable-set.wait (memory $m)))
  (core module $gm
    (import "" "m" (memory 1))
    (import "" "wvs" (func $wvs (param i32) (result i32)))
    (import "" "snew" (func $snew (result i64)))
    (import "" "swrite" (func $swrite (param i32 i32 i32) (result i32)))
    (import "" "sdropw" (func $sdropw (param i32)))
    (import "" "wsnew" (func $wsnew (result i32)))
    (import "" "wsjoin" (func $wsjoin (param i32 i32)))
    (import "" "wswait" (func $wswait (param i32 i32) (result i32)))
    (data (i32.const 256) "0123456789abcdef0123456789abcde\n")
    (global $set (mut i32) (i32.const 0))
    ;; await: a handle's event payload once its operation, whose return was r, has completed (fs-run's).
    (func $await (param $w i32) (param $r i32) (result i32)
      (if (i32.ne (local.get $r) (i32.const -1)) (then (return (local.get $r))))
      (if (i32.eqz (global.get $set)) (then (global.set $set (call $wsnew))))
      (call $wsjoin (local.get $w) (global.get $set))
      (drop (call $wswait (global.get $set) (i32.const 192)))
      (call $wsjoin (local.get $w) (i32.const 0))
      (i32.load (i32.const 196)))
    (func (export "run") (result i32) (local $p i64) (local $w i32) (local $i i32)
      (local.set $p (call $snew))
      (local.set $w (i32.wrap_i64 (i64.shr_u (local.get $p) (i64.const 32))))
      (drop (call $wvs (i32.wrap_i64 (local.get $p))))
      (loop $l
        (drop (call $await (local.get $w) (call $swrite (local.get $w) (i32.const 256) (i32.const 32))))
        (local.set $i (i32.add (local.get $i) (i32.const 1)))
        (br_if $l (i32.lt_u (local.get $i) (i32.const 1000))))
      (call $sdropw (local.get $w))
      (i32.const 0)))
  (core instance $gi (instantiate $gm (with "" (instance (export "m" (memory $m)) (export "wvs" (func $wvs-low))
    (export "snew" (func $snew)) (export "swrite" (func $swrite)) (export "sdropw" (func $sdropw))
    (export "wsnew" (func $wsnew)) (export "wsjoin" (func $wsjoin)) (export "wswait" (func $wswait))))))
  (type $st (func (result u32)))
  (func (export "write-lines") (type $st) (canon lift (core func $gi "run"))))
