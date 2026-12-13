;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; env-pairs (E1, #1621, ADR 0170): a component that reads `wasi:cli/environment@0.3.2`'s get-environment and checks it
;; is exactly three pairs, in this order: ("A", "1"), ("B", "x=y"), ("C", ""). That is what an Env of
;; `A=1`, `B=x=y`, `C=` gives: each entry is split at its first `=`, so B's value keeps the second `=`, and C's value is
;; empty. `env-check` returns 0 when it is, and otherwise the first step that differed:
;;   1 the list is not 3 pairs long;
;;   2 and 3 pair 0's name and value; 4 and 5 pair 1's; 6 and 7 pair 2's.
;; `wasi:cli/run@0.3.2`'s run returns ok when env-check is 0 and err otherwise, so a Run exits 0 or 1.
;;
;; Assembled with `wasm-tools parse env-pairs.wat -o env-pairs.wasm` (wasm-tools 1.258.0). The readings are
;; env-pairs.reading's, taken on wasmtime 49.0.3.
(component
  (import "wasi:cli/environment@0.3.2" (instance $environment
    (export "get-environment" (func (result (list (tuple string string)))))))

  ;; The memory and the bump realloc the lowering writes the list through.
  (core module $heap
    (memory (export "mem") 1)
    (global $bump (mut i32) (i32.const 1024))
    (func (export "realloc") (param $old i32) (param $oldsize i32) (param $align i32) (param $size i32) (result i32)
      (local $p i32)
      (local.set $p (i32.and
        (i32.add (global.get $bump) (i32.sub (local.get $align) (i32.const 1)))
        (i32.xor (i32.sub (local.get $align) (i32.const 1)) (i32.const -1))))
      (global.set $bump (i32.add (local.get $p) (local.get $size)))
      (local.get $p)))
  (core instance $heapi (instantiate $heap))
  (alias core export $heapi "mem" (core memory $mem))
  (alias core export $heapi "realloc" (core func $realloc))
  (core func $getenv (canon lower (func $environment "get-environment") (memory $mem) (realloc $realloc)))

  (core module $main
    (import "host" "get-environment" (func $get (param i32)))
    (import "host" "mem" (memory 1))
    ;; The expected bytes: "A" at 512, "1" at 513, "B" at 514, "x=y" at 515, "C" at 518.
    (data (i32.const 512) "A1Bx=yC")
    (func $eq (param $a i32) (param $alen i32) (param $b i32) (param $blen i32) (result i32)
      (local $i i32)
      (if (i32.ne (local.get $alen) (local.get $blen)) (then (return (i32.const 0))))
      (block $done
        (loop $next
          (br_if $done (i32.ge_u (local.get $i) (local.get $alen)))
          (if (i32.ne (i32.load8_u (i32.add (local.get $a) (local.get $i)))
                      (i32.load8_u (i32.add (local.get $b) (local.get $i))))
            (then (return (i32.const 0))))
          (local.set $i (i32.add (local.get $i) (i32.const 1)))
          (br $next)))
      (i32.const 1))
    ;; pair is the string at (p + off, p + off + 4) against the expected (e, elen): `step` if it differs, else 0.
    (func $field (param $p i32) (param $e i32) (param $elen i32) (param $step i32) (result i32)
      (if (result i32) (call $eq (i32.load (local.get $p)) (i32.load offset=4 (local.get $p)) (local.get $e) (local.get $elen))
        (then (i32.const 0))
        (else (local.get $step))))
    (func $check (export "env-check") (result i32)
      (local $p i32)
      (local $r i32)
      (call $get (i32.const 0))
      (if (i32.ne (i32.load (i32.const 4)) (i32.const 3)) (then (return (i32.const 1))))
      (local.set $p (i32.load (i32.const 0)))
      ;; Each element is 16 bytes: the name's (ptr, len), then the value's.
      (if (local.tee $r (call $field (local.get $p) (i32.const 512) (i32.const 1) (i32.const 2))) (then (return (local.get $r))))
      (if (local.tee $r (call $field (i32.add (local.get $p) (i32.const 8)) (i32.const 513) (i32.const 1) (i32.const 3))) (then (return (local.get $r))))
      (if (local.tee $r (call $field (i32.add (local.get $p) (i32.const 16)) (i32.const 514) (i32.const 1) (i32.const 4))) (then (return (local.get $r))))
      (if (local.tee $r (call $field (i32.add (local.get $p) (i32.const 24)) (i32.const 515) (i32.const 3) (i32.const 5))) (then (return (local.get $r))))
      (if (local.tee $r (call $field (i32.add (local.get $p) (i32.const 32)) (i32.const 518) (i32.const 1) (i32.const 6))) (then (return (local.get $r))))
      (if (local.tee $r (call $field (i32.add (local.get $p) (i32.const 40)) (i32.const 519) (i32.const 0) (i32.const 7))) (then (return (local.get $r))))
      (i32.const 0))
    (func (export "run") (result i32)
      (i32.ne (call $check) (i32.const 0))))
  (core instance $hosti (export "get-environment" (func $getenv)) (export "mem" (memory $mem)))
  (core instance $maini (instantiate $main (with "host" (instance $hosti))))

  (alias core export $maini "env-check" (core func $checkf))
  (alias core export $maini "run" (core func $runf))
  (func $envcheck (result u32) (canon lift (core func $checkf)))
  (type $runt (func async (result (result))))
  (func $run (type $runt) (canon lift (core func $runf)))
  (instance $r (export "run" (func $run)))
  (export "env-check" (func $envcheck))
  (export "wasi:cli/run@0.3.2" (instance $r))
)
