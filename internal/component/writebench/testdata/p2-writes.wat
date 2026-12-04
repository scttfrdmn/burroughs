;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; p2-writes (ADR 0159's falsifier): a WASI 0.2 component whose `write-lines` export gets its stdout once and makes
;; 1000 output-stream.blocking-write-and-flush calls of one 32-byte line, then drops the stream and returns 0. Its
;; imports are host-resource-reuse.wat's. It writes 32000 bytes to stdout. The export is a sync lift of a u32 and not
;; `wasi:cli/run`, because `Component.Call` lifts a sync lift's u32 and not yet its `result`.
;; Assembled with `wasm-tools parse p2-writes.wat -o p2-writes.wasm` (wasm-tools 1.258.0).
(component
  (type $error-t (instance (export "error" (type (sub resource)))))
  (import "wasi:io/error@0.2.3" (instance $error (type $error-t)))
  (alias export $error "error" (type $error-res))
  (type $streams-t (instance
    (export "output-stream" (type (sub resource)))
    (alias outer 1 $error-res (type))
    (export "error" (type (eq 1)))
    (type (own 2))
    (type (variant (case "last-operation-failed" 3) (case "closed")))
    (export "stream-error" (type (eq 4)))
    (type (borrow 0))
    (type (list u8))
    (type (result (error 5)))
    (type (func (param "self" 6) (param "contents" 7) (result 8)))
    (export "[method]output-stream.blocking-write-and-flush" (func (type 9)))))
  (import "wasi:io/streams@0.2.3" (instance $streams (type $streams-t)))
  (alias export $streams "output-stream" (type $output-stream))
  (type $stdout-t (instance
    (alias outer 1 $output-stream (type))
    (export "output-stream" (type (eq 0)))
    (type (own 1))
    (type (func (result 2)))
    (export "get-stdout" (func (type 3)))))
  (import "wasi:cli/stdout@0.2.3" (instance $stdout (type $stdout-t)))
  (alias export $stdout "get-stdout" (func $get-stdout))
  (alias export $streams "[method]output-stream.blocking-write-and-flush" (func $write))

  (core module $mem (memory (export "memory") 1))
  (core instance $memi (instantiate $mem))
  (alias core export $memi "memory" (core memory $memory))

  (core func $get-stdout-low (canon lower (func $get-stdout)))
  (core func $write-low (canon lower (func $write) (memory $memory)))
  (core func $drop-low (canon resource.drop $output-stream))
  (core instance $host
    (export "memory" (memory $memory))
    (export "get-stdout" (func $get-stdout-low))
    (export "write" (func $write-low))
    (export "drop" (func $drop-low)))

  (core module $m
    (import "host" "memory" (memory 1))
    (import "host" "get-stdout" (func $get-stdout (result i32)))
    (import "host" "write" (func $write (param i32 i32 i32 i32)))
    (import "host" "drop" (func $drop (param i32)))
    (data (i32.const 256) "0123456789abcdef0123456789abcde\n")
    ;; run writes the line at 256 1000 times through one stdout handle, each write's result at 16.
    (func (export "run") (result i32) (local $h i32) (local $i i32)
      (local.set $h (call $get-stdout))
      (loop $l
        (call $write (local.get $h) (i32.const 256) (i32.const 32) (i32.const 16))
        (local.set $i (i32.add (local.get $i) (i32.const 1)))
        (br_if $l (i32.lt_u (local.get $i) (i32.const 1000))))
      (call $drop (local.get $h))
      (i32.const 0)))
  (core instance $i (instantiate $m (with "host" (instance $host))))
  (type $st (func (result u32)))
  (func (export "write-lines") (type $st) (canon lift (core func $i "run"))))
