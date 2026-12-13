;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; cli-run-two-versions (grave #1618): a component exporting `wasi:cli/run` twice, as every Rust `wasm32-wasip3`
;; test in wasi-testsuite does. `@0.2.0`'s run traps (`unreachable`), as those tests' std `main` stub does, and
;; `@0.3.2`'s returns ok. A run that calls the right one exits 0, every time; one that chose by map order trapped
;; on some runs. No imports, so it runs on the stub host. Assembled with
;; `wasm-tools parse cli-run-two-versions.wat -o cli-run-two-versions.wasm` (wasm-tools 1.258.0).
;;
;; wasmtime 49.0.3: `wasmtime run -Wcomponent-model-async -Sp3 cli-run-two-versions.wasm` exits 0, because its
;; run command calls the p3 `wasi:cli/run@0.3` export when the component has one.
(component
  (core module $m
    (func (export "run02") (result i32) unreachable)
    (func (export "run03") (result i32) (i32.const 0)))
  (core instance $i (instantiate $m))
  (alias core export $i "run02" (core func $run02f))
  (alias core export $i "run03" (core func $run03f))
  (type $rt02 (func (result (result))))
  (type $rt03 (func async (result (result))))
  (func $run02 (type $rt02) (canon lift (core func $run02f)))
  (func $run03 (type $rt03) (canon lift (core func $run03f)))
  (instance $r02 (export "run" (func $run02)))
  (instance $r03 (export "run" (func $run03)))
  (export "wasi:cli/run@0.2.0" (instance $r02))
  (export "wasi:cli/run@0.3.2" (instance $r03))
)
