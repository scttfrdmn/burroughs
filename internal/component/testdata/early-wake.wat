;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; early-wake (#1720, D5): a cross-component callee whose first entry waits to enter takes a fresh chain when it
;; enters, so its caller does not resume in the middle of the entry's segment. $Callee's `blocked` holds its
;; instance's entry, blocked in a sync wait inside its first entry, until `stop` writes the future it waits on.
;; $Caller writes a future of its own, which blocks with no reader, and calls `drain` with the future's readable end.
;; `drain` waits to enter, so its lower answers STARTING. Once `stop` releases the entry, `drain` enters, reads the
;; future, which completes the caller's write in the middle of its segment, and returns 3. The caller waits for its
;; write's event, and then cancels `drain`, whose subtask has RETURNED by then in the reference: the caller resumes
;; only between the callee's segments.
;;   - early-wake: `drain` is callback-lifted. pack(STARTING, RETURNED, 3) = 0 | 2 << 4 | 3 << 8.
;;   - early-wake-sync: `drain-sync` is an async-typed sync lift, which waits for the instance's exclusive hold
;;     (def:Task.needs_exclusive). The same pack.
;; Every $Caller export is async-typed and lifted sync. Measured on wasmtime 49.0.3 (`--invoke`), committed as
;; early-wake.reading. Assembled with `wasm-tools parse early-wake.wat -o early-wake.wasm` (wasm-tools 1.258.0).
(component
  (component $Callee
    (core module $Memory (memory (export "mem") 1))
    (core instance $memory (instantiate $Memory))
    (type $FT (future))
    (core func $task.cancel (canon task.cancel))
    (core func $task.return (canon task.return (result u32)))
    (core func $wsnew (canon waitable-set.new))
    (core func $wsjoin (canon waitable.join))
    (core func $wswait (canon waitable-set.wait (memory $memory "mem")))
    (core func $fnew (canon future.new $FT))
    (core func $fread (canon future.read $FT async (memory $memory "mem")))
    (core func $fwrite (canon future.write $FT async (memory $memory "mem")))
    (core module $CM
      (import "" "mem" (memory 1))
      (import "" "task.cancel" (func $task.cancel))
      (import "" "task.return" (func $task.return (param i32)))
      (import "" "wsnew" (func $wsnew (result i32)))
      (import "" "wsjoin" (func $wsjoin (param i32 i32)))
      (import "" "wswait" (func $wswait (param i32 i32) (result i32)))
      (import "" "fnew" (func $fnew (result i64)))
      (import "" "fread" (func $fread (param i32 i32) (result i32)))
      (import "" "fwrite" (func $fwrite (param i32 i32) (result i32)))
      (global $futw (mut i32) (i32.const 0))
      ;; Read the caller's future, whose write is pending, so the read completes it; then return 3.
      (func (export "drain") (param $r i32) (result i32)
        (if (i32.ne (call $fread (local.get $r) (i32.const 0)) (i32.const 0 (; COMPLETED ;))) (then unreachable))
        (call $task.return (i32.const 3))
        (i32.const 0 (; EXIT ;)))
      (func (export "drain-sync") (param $r i32) (result i32)
        (if (i32.ne (call $fread (local.get $r) (i32.const 0)) (i32.const 0 (; COMPLETED ;))) (then unreachable))
        (i32.const 3))
      (func (export "cb-cancel") (param $code i32) (param $i i32) (param $p i32) (result i32)
        (if (i32.ne (local.get $code) (i32.const 6 (; TASK_CANCELLED ;))) (then unreachable))
        (call $task.cancel)
        (i32.const 0 (; EXIT ;)))
      ;; Block in a sync wait on a future only `stop` writes.
      (func (export "blocked") (result i32)
        (local $f i64) (local $r i32) (local $s i32)
        (local.set $f (call $fnew))
        (local.set $r (i32.wrap_i64 (local.get $f)))
        (global.set $futw (i32.wrap_i64 (i64.shr_u (local.get $f) (i64.const 32))))
        (if (i32.ne (call $fread (local.get $r) (i32.const 0)) (i32.const -1 (; BLOCKED ;))) (then unreachable))
        (local.set $s (call $wsnew))
        (call $wsjoin (local.get $r) (local.get $s))
        (if (i32.ne (call $wswait (local.get $s) (i32.const 16)) (i32.const 4 (; FUTURE_READ ;))) (then unreachable))
        (call $task.return (i32.const 5))
        (i32.const 0 (; EXIT ;)))
      (func (export "stop")
        (if (i32.ne (call $fwrite (global.get $futw) (i32.const 0)) (i32.const 0 (; COMPLETED ;))) (then unreachable))))
    (core instance $cm (instantiate $CM (with "" (instance
      (export "mem" (memory $memory "mem"))
      (export "task.cancel" (func $task.cancel)) (export "task.return" (func $task.return))
      (export "wsnew" (func $wsnew)) (export "wsjoin" (func $wsjoin)) (export "wswait" (func $wswait))
      (export "fnew" (func $fnew)) (export "fread" (func $fread)) (export "fwrite" (func $fwrite))))))
    (func (export "drain") async (param "f" $FT) (result u32)
      (canon lift (core func $cm "drain") async (callback (core func $cm "cb-cancel"))))
    (func (export "drain-sync") async (param "f" $FT) (result u32)
      (canon lift (core func $cm "drain-sync")))
    (func (export "blocked") async (result u32)
      (canon lift (core func $cm "blocked") async (callback (core func $cm "cb-cancel"))))
    (func (export "stop") (canon lift (core func $cm "stop"))))

  (component $Caller
    (type $FT (future))
    (import "drain" (func $drain async (param "f" $FT) (result u32)))
    (import "drain-sync" (func $drain-sync async (param "f" $FT) (result u32)))
    (import "blocked" (func $blocked async (result u32)))
    (import "stop" (func $stop))
    (core module $Memory (memory (export "mem") 1))
    (core instance $memory (instantiate $Memory))
    (core func $cancel (canon subtask.cancel async))
    (core func $wsnew (canon waitable-set.new))
    (core func $wsjoin (canon waitable.join))
    (core func $wswait (canon waitable-set.wait (memory $memory "mem")))
    (core func $fnew (canon future.new $FT))
    (core func $fwrite (canon future.write $FT async (memory $memory "mem")))
    (core func $drain' (canon lower (func $drain) async (memory $memory "mem")))
    (core func $drain-sync' (canon lower (func $drain-sync) async (memory $memory "mem")))
    (core func $blocked' (canon lower (func $blocked) async (memory $memory "mem")))
    (core func $stop' (canon lower (func $stop)))
    (core module $DM
      (import "" "mem" (memory 1))
      (import "" "cancel" (func $cancel (param i32) (result i32)))
      (import "" "wsnew" (func $wsnew (result i32)))
      (import "" "wsjoin" (func $wsjoin (param i32 i32)))
      (import "" "wswait" (func $wswait (param i32 i32) (result i32)))
      (import "" "fnew" (func $fnew (result i64)))
      (import "" "fwrite" (func $fwrite (param i32 i32) (result i32)))
      (import "" "drain" (func $drain (param i32 i32) (result i32)))
      (import "" "drain-sync" (func $drain-sync (param i32 i32) (result i32)))
      (import "" "blocked" (func $blocked (param i32) (result i32)))
      (import "" "stop" (func $stop))
      ;; `blocked`'s lower: STARTED, or the call is wrong. Its result goes to 8.
      (func $hold (result i32) (local $ret i32)
        (local.set $ret (call $blocked (i32.const 8)))
        (if (i32.ne (i32.and (local.get $ret) (i32.const 0xf)) (i32.const 1 (; STARTED ;))) (then unreachable))
        (i32.shr_u (local.get $ret) (i32.const 4)))
      ;; Wait for the subtask's event, and return its state. The subtask leaves the set after.
      (func $settle (param $sub i32) (result i32) (local $ws i32)
        (local.set $ws (call $wsnew))
        (call $wsjoin (local.get $sub) (local.get $ws))
        (if (i32.ne (call $wswait (local.get $ws) (i32.const 16)) (i32.const 1 (; SUBTASK ;))) (then unreachable))
        (call $wsjoin (local.get $sub) (i32.const 0)) ;; leave the set, so a cancel may follow
        (i32.load (i32.const 20)))
      ;; status | a << 4 | b << 8, each a nibble.
      (func $pack (param $s i32) (param $a i32) (param $b i32) (result i32)
        (i32.or (i32.and (local.get $s) (i32.const 0xf))
          (i32.or (i32.shl (i32.and (local.get $a) (i32.const 0xf)) (i32.const 4))
            (i32.shl (i32.and (local.get $b) (i32.const 0xf)) (i32.const 8)))))
      ;; Write a future with no reader yet (BLOCKED), and return its ends: readable in the low word.
      (func $pending (result i64) (local $f i64)
        (local.set $f (call $fnew))
        (if (i32.ne (call $fwrite (i32.wrap_i64 (i64.shr_u (local.get $f) (i64.const 32))) (i32.const 0))
              (i32.const -1 (; BLOCKED ;))) (then unreachable))
        (local.get $f))
      ;; Wait for the write end's event, which the callee's read completes, then cancel the callee's subtask.
      (func $finish (param $f i64) (param $s1 i32) (param $r i32) (result i32) (local $ws i32)
        (call $stop)
        (if (i32.ne (call $settle (local.get $s1)) (i32.const 2 (; RETURNED ;))) (then unreachable))
        (local.set $ws (call $wsnew))
        (call $wsjoin (i32.wrap_i64 (i64.shr_u (local.get $f) (i64.const 32))) (local.get $ws))
        (if (i32.ne (call $wswait (local.get $ws) (i32.const 16)) (i32.const 5 (; FUTURE_WRITE ;))) (then unreachable))
        (call $pack (local.get $r) (call $cancel (i32.shr_u (local.get $r) (i32.const 4))) (i32.load (i32.const 4))))
      (func (export "early-wake") (result i32) (local $s1 i32) (local $f i64)
        (local.set $s1 (call $hold))
        (local.set $f (call $pending))
        (call $finish (local.get $f) (local.get $s1)
          (call $drain (i32.wrap_i64 (local.get $f)) (i32.const 4))))
      (func (export "early-wake-sync") (result i32) (local $s1 i32) (local $f i64)
        (local.set $s1 (call $hold))
        (local.set $f (call $pending))
        (call $finish (local.get $f) (local.get $s1)
          (call $drain-sync (i32.wrap_i64 (local.get $f)) (i32.const 4)))))
    (core instance $dm (instantiate $DM (with "" (instance
      (export "mem" (memory $memory "mem"))
      (export "cancel" (func $cancel))
      (export "wsnew" (func $wsnew)) (export "wsjoin" (func $wsjoin)) (export "wswait" (func $wswait))
      (export "fnew" (func $fnew)) (export "fwrite" (func $fwrite))
      (export "drain" (func $drain')) (export "drain-sync" (func $drain-sync'))
      (export "blocked" (func $blocked')) (export "stop" (func $stop'))))))
    (func (export "early-wake") async (result u32) (canon lift (core func $dm "early-wake")))
    (func (export "early-wake-sync") async (result u32) (canon lift (core func $dm "early-wake-sync"))))

  (instance $callee (instantiate $Callee))
  (instance $caller (instantiate $Caller
    (with "drain" (func $callee "drain"))
    (with "drain-sync" (func $callee "drain-sync"))
    (with "blocked" (func $callee "blocked"))
    (with "stop" (func $callee "stop"))))
  (func (export "early-wake") (alias export $caller "early-wake"))
  (func (export "early-wake-sync") (alias export $caller "early-wake-sync")))
