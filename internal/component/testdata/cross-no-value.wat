;; cross-no-value: a cross-component callee's result that does not lift (ADR 0186, #1717). $B's c is an async-typed
;; sync lift whose core function returns 0xd800, a surrogate, for a `char` result. The model traps lifting it
;; (def:convert_i32_to_char). $A's run async-lowers it and returns state*10 + 1, so a lower that answered RETURNED with
;; nothing stored reads 21. wasmtime 49.0.3 traps.
(component
  (component $B
    (core module $BM
      (func (export "c") (result i32) (i32.const 0xd800)))
    (core instance $bm (instantiate $BM))
    (func (export "c") async (result char) (canon lift (core func $bm "c"))))
  (component $A
    (import "c" (func $c async (result char)))
    (core module $Memory (memory (export "mem") 1))
    (core instance $memory (instantiate $Memory))
    (canon lower (func $c) async (memory (core memory $memory "mem")) (core func $c'))
    (core module $AM
      (import "" "c" (func $c (param i32) (result i32)))
      (func (export "run") (result i32)
        (i32.add (i32.mul (i32.and (call $c (i32.const 4)) (i32.const 0xf)) (i32.const 10)) (i32.const 1))))
    (core instance $am (instantiate $AM (with "" (instance (export "c" (func $c'))))))
    (func (export "run") (result u32) (canon lift (core func $am "run"))))
  (instance $b (instantiate $B))
  (instance $a (instantiate $A (with "c" (func $b "c"))))
  (export "bad-char" (func $a "run")))
