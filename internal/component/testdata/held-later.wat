;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; held-later (#1767): a first segment that ends at a wait over its own held slot is followed by a later segment, which
;; holds a reader of its caller's fence. The outer component's async-typed `run` parks a write on a future `g`, with its
;; writer end in a set of run's, and starts $C's `hold` through an async lower, passing it the readable ends of `f` and
;; `g`. hold's first segment runs on run's chain, holding $C's run slot: it reads `f`, which blocks, and waits for it,
;; which ends the segment, so the lower answers STARTED. run then writes `f`, which completes hold's read inline, so
;; hold is ready, and polls its set before it blocks.
;;   - hold's later segment reads `g`, which completes run's parked write and notifies its writer end, then returns 43.
;;   - It cannot run while run executes (def:Store.tick runs only at nesting depth zero), so run's poll finds nothing.
;; run then waits for the write's event and for hold's subtask, which gives the slot up, and returns the poll's code.
;; Reads 0, and 5 (FUTURE_WRITE) when the later segment ran before the poll.
;;
;; A resolution would not do as the effect: its result store into run's memory waits for run's slot, which run holds
;; until it blocks. A copy's completion notifies run's end under the store's one lock (ADR 0187), with no slot.
;;
;; The inline write of `f` is where the witness's seam (afterInlineFutureWrite) holds run's execution open, for 300 ms,
;; so an unfenced later segment completes `g` inside it. It changes no answer on wasmtime. Measured on wasmtime 49.0.3
;; (`--invoke`), committed as held-later.reading. Assembled with `wasm-tools parse held-later.wat -o held-later.wasm`
;; (wasm-tools 1.258.0).
(component
  (component $C
    (type $FT (future))
    (core module $Memory (memory (export "mem") 1))
    (core instance $memory (instantiate $Memory))
    (canon task.return (result u32) (core func $task.return))
    (canon future.read $FT async (memory $memory "mem") (core func $fread))
    (canon waitable-set.new (core func $wsnew))
    (canon waitable.join (core func $wsjoin))
    (canon waitable-set.wait (memory $memory "mem") (core func $wswait))
    (core module $CM
      (import "" "mem" (memory 1))
      (import "" "task.return" (func $task.return (param i32)))
      (import "" "fread" (func $fread (param i32 i32) (result i32)))
      (import "" "wsnew" (func $wsnew (result i32)))
      (import "" "wsjoin" (func $wsjoin (param i32 i32)))
      (import "" "wswait" (func $wswait (param i32 i32) (result i32)))
      ;; hold: wait for `f`, which ends the first segment over $C's held slot; once it runs again, read `g`, which
      ;; completes run's parked write, and return 43
      (func (export "hold") (param $f i32) (param $g i32) (result i32) (local $s i32)
        (if (i32.ne (call $fread (local.get $f) (i32.const 0)) (i32.const -1 (; BLOCKED ;))) (then unreachable))
        (local.set $s (call $wsnew))
        (call $wsjoin (local.get $f) (local.get $s))
        (if (i32.ne (call $wswait (local.get $s) (i32.const 8)) (i32.const 4 (; FUTURE_READ ;))) (then unreachable))
        (if (i32.ne (call $fread (local.get $g) (i32.const 0)) (i32.const 0 (; COMPLETED ;))) (then unreachable))
        (call $task.return (i32.const 43))
        (i32.const 0 (; EXIT ;)))
      (func (export "never-cb") (param i32 i32 i32) (result i32) unreachable))
    (core instance $cm (instantiate $CM (with "" (instance
      (export "mem" (memory $memory "mem")) (export "task.return" (func $task.return))
      (export "fread" (func $fread)) (export "wsnew" (func $wsnew)) (export "wsjoin" (func $wsjoin))
      (export "wswait" (func $wswait))))))
    (func (export "hold") async (param "f" $FT) (param "g" $FT) (result u32)
      (canon lift (core func $cm "hold") async (callback (core func $cm "never-cb")))))
  (instance $c (instantiate $C))

  (type $FT (future))
  (core module $Memory (memory (export "mem") 1))
  (core instance $memory (instantiate $Memory))
  (canon future.new $FT (core func $fnew))
  (canon future.write $FT (memory $memory "mem") (core func $fwrite))
  (canon future.write $FT async (memory $memory "mem") (core func $gwrite))
  (canon lower (func $c "hold") async (memory $memory "mem") (core func $hold))
  (canon subtask.drop (core func $sdrop))
  (canon waitable-set.new (core func $wsnew))
  (canon waitable.join (core func $wsjoin))
  (canon waitable-set.poll (memory $memory "mem") (core func $wspoll))
  (canon waitable-set.wait (memory $memory "mem") (core func $wswait))
  (core module $Main
    (import "" "mem" (memory 1))
    (import "" "fnew" (func $fnew (result i64)))
    (import "" "fwrite" (func $fwrite (param i32 i32) (result i32)))
    (import "" "gwrite" (func $gwrite (param i32 i32) (result i32)))
    (import "" "hold" (func $hold (param i32 i32 i32) (result i32)))
    (import "" "sdrop" (func $sdrop (param i32)))
    (import "" "wsnew" (func $wsnew (result i32)))
    (import "" "wsjoin" (func $wsjoin (param i32 i32)))
    (import "" "wspoll" (func $wspoll (param i32 i32) (result i32)))
    (import "" "wswait" (func $wswait (param i32 i32) (result i32)))
    ;; run: park a write on `g`, start hold, write `f`, poll the write's set before blocking, then wait for the write
    ;; and for hold, and return the poll's code
    (func (export "run") (result i32)
      (local $f i64) (local $g i64) (local $gw i32) (local $p i32) (local $sub i32) (local $s i32) (local $r i32)
      (local.set $f (call $fnew))
      (local.set $g (call $fnew))
      (local.set $gw (i32.wrap_i64 (i64.shr_u (local.get $g) (i64.const 32))))
      (if (i32.ne (call $gwrite (local.get $gw) (i32.const 0)) (i32.const -1 (; BLOCKED ;))) (then unreachable))
      (local.set $s (call $wsnew))
      (call $wsjoin (local.get $gw) (local.get $s))
      (local.set $p (call $hold (i32.wrap_i64 (local.get $f)) (i32.wrap_i64 (local.get $g)) (i32.const 24)))
      (if (i32.ne (i32.and (local.get $p) (i32.const 0xf)) (i32.const 1 (; STARTED ;))) (then unreachable))
      (local.set $sub (i32.shr_u (local.get $p) (i32.const 4)))
      (if (i32.ne (call $fwrite (i32.wrap_i64 (i64.shr_u (local.get $f) (i64.const 32))) (i32.const 16))
            (i32.const 0 (; COMPLETED ;))) (then unreachable))
      (local.set $r (call $wspoll (local.get $s) (i32.const 0)))
      (if (i32.eqz (local.get $r))
        (then (if (i32.ne (call $wswait (local.get $s) (i32.const 0)) (i32.const 5 (; FUTURE_WRITE ;)))
                (then unreachable))))
      (call $wsjoin (local.get $gw) (i32.const 0))
      (call $wsjoin (local.get $sub) (local.get $s))
      (if (i32.ne (call $wswait (local.get $s) (i32.const 0)) (i32.const 1 (; SUBTASK ;))) (then unreachable))
      (if (i32.ne (i32.load (i32.const 4)) (i32.const 2 (; RETURNED ;))) (then unreachable))
      (if (i32.ne (i32.load (i32.const 24)) (i32.const 43)) (then unreachable))
      (call $wsjoin (local.get $sub) (i32.const 0))
      (call $sdrop (local.get $sub))
      (local.get $r)))
  (core instance $main (instantiate $Main (with "" (instance
    (export "mem" (memory $memory "mem")) (export "fnew" (func $fnew)) (export "fwrite" (func $fwrite))
    (export "gwrite" (func $gwrite)) (export "hold" (func $hold)) (export "sdrop" (func $sdrop))
    (export "wsnew" (func $wsnew)) (export "wsjoin" (func $wsjoin)) (export "wspoll" (func $wspoll))
    (export "wswait" (func $wswait))))))
  (func (export "run") async (result u32) (canon lift (core func $main "run"))))
