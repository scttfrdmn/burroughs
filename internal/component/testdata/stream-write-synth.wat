;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; stream-write-synth (#758, TestSynthStreamWriteBindsAndReturnsBlocked): an async lower whose result is a stream<u8>,
;; whose guest then stream.write's the handle at mem[0] with nothing reading it, so the write parks and answers BLOCKED.
;;
;; The write is the ASYNC form. The fixture was committed as a binary alone, and its write carried no `async`, which
;; this engine's decoder dropped, so the sync form was bound as the async one and answered BLOCKED too. ADR 0189 builds
;; the sync form, which waits for its own event, and this source, recovered with `wasm-tools print`, adds the `async`
;; the witness's BLOCKED needs. Assembled with `wasm-tools parse stream-write-synth.wat -o stream-write-synth.wasm`
;; (wasm-tools 1.258.0).
(component
  (core module $memmod
    (memory 1)
    (export "m" (memory 0)))
  (core instance $memi (instantiate $memmod))
  (alias core export $memi "m" (core memory $cm))
  (type $st (stream u8))
  (type $srct
    (instance
      (type (stream u8))
      (type (func async (result 0)))
      (export "get-stream" (func (type 1)))))
  (import "test:async/sink" (instance $src (type $srct)))
  (alias export $src "get-stream" (func $gets))
  (core func $lowered (canon lower (func $gets) async (memory $cm)))
  (core func $swrite (canon stream.write $st async (memory $cm)))
  (core module $runmod
    (import "" "mem" (memory 1))
    (import "" "gets" (func $gets (param i32) (result i32)))
    (import "" "swrite" (func $swrite (param i32 i32 i32) (result i32)))
    (func (export "run") (result i32)
      (local $packed i32) (local $sh i32)
      (local.set $packed (call $gets (i32.const 0)))
      (local.set $sh (i32.load (i32.const 0)))
      (call $swrite (local.get $sh) (i32.const 8) (i32.const 4))))
  (core instance $imports
    (export "mem" (memory $cm))
    (export "gets" (func $lowered))
    (export "swrite" (func $swrite)))
  (core instance $runi (instantiate $runmod (with "" (instance $imports))))
  (alias core export $runi "run" (core func $runf))
  (func (export "run") (result u32) (canon lift (core func $runf))))
