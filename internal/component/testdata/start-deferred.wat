;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; start-deferred (#1702, A6c, ADR 0182): a call into a callback-lifted, async-typed export whose instance's entry is
;; held waits to enter before it starts (def:Task.enter_implicit_thread:"if has_backpressure() or
;; self.inst.num_waiting_to_enter > 0:"), so the async lower answers STARTING, and the subtask moves to STARTED when the
;; callee enters (def:canon_lower.on_start). $Callee's `blocked` holds its instance's entry, blocked in a sync wait inside
;; its first entry, until `stop` writes the future it waits on. $Caller calls `blocked`, then a second export, and each
;; of its exports packs what it read into one u32:
;;   - starting: `quick` returns 3 on its entry, and its lower answers STARTING; once `stop` releases the entry, its
;;     event reads RETURNED: 0 (STARTING) | 2 << 4 | 3 << 8.
;;   - progress: `park` WAITs on an empty set on its entry. Once it enters, its subtask's event reads STARTED, and an
;;     async cancel then resumes it at its WAIT arm and answers CANCELLED_BEFORE_RETURNED: 0 | 1 << 4 | 4 << 8.
;;   - cancel-starting: an async cancel of `quick` while it waits to enter resumes it there, and it is cancelled before
;;     it starts (def:Task.request_cancellation:"if self.state == Task.State.INITIAL:"), so the cancel answers
;;     CANCELLED_BEFORE_STARTED inline, and `blocked` then returns: 0 | 3 << 4 | 2 << 8. sync-cancel-starting is the sync
;;     form's same row.
;; Every $Caller export is async-typed and lifted sync. Measured on wasmtime 49.0.3 (`--invoke`), committed as
;; start-deferred.reading. Assembled with `wasm-tools parse start-deferred.wat -o start-deferred.wasm` (wasm-tools
;; 1.258.0).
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
      (global $ws (mut i32) (i32.const 0))
      (global $futw (mut i32) (i32.const 0))
      (func $start (global.set $ws (call $wsnew)))
      (start $start)
      (func (export "quick") (result i32)
        (call $task.return (i32.const 3))
        (i32.const 0 (; EXIT ;)))
      ;; WAIT on $ws, which stays empty: only a cancellation wakes it.
      (func (export "park") (result i32)
        (i32.or (i32.const 2 (; WAIT ;)) (i32.shl (global.get $ws) (i32.const 4))))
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
    (func (export "quick") async (result u32)
      (canon lift (core func $cm "quick") async (callback (core func $cm "cb-cancel"))))
    (func (export "park") async (result u32)
      (canon lift (core func $cm "park") async (callback (core func $cm "cb-cancel"))))
    (func (export "blocked") async (result u32)
      (canon lift (core func $cm "blocked") async (callback (core func $cm "cb-cancel"))))
    (func (export "stop") (canon lift (core func $cm "stop"))))

  (component $Caller
    (import "quick" (func $quick async (result u32)))
    (import "park" (func $park async (result u32)))
    (import "blocked" (func $blocked async (result u32)))
    (import "stop" (func $stop))
    (core module $Memory (memory (export "mem") 1))
    (core instance $memory (instantiate $Memory))
    (core func $cancel (canon subtask.cancel async))
    (core func $scancel (canon subtask.cancel))
    (core func $wsnew (canon waitable-set.new))
    (core func $wsjoin (canon waitable.join))
    (core func $wswait (canon waitable-set.wait (memory $memory "mem")))
    (core func $quick' (canon lower (func $quick) async (memory $memory "mem")))
    (core func $park' (canon lower (func $park) async (memory $memory "mem")))
    (core func $blocked' (canon lower (func $blocked) async (memory $memory "mem")))
    (core func $stop' (canon lower (func $stop)))
    (core module $DM
      (import "" "mem" (memory 1))
      (import "" "cancel" (func $cancel (param i32) (result i32)))
      (import "" "scancel" (func $scancel (param i32) (result i32)))
      (import "" "wsnew" (func $wsnew (result i32)))
      (import "" "wsjoin" (func $wsjoin (param i32 i32)))
      (import "" "wswait" (func $wswait (param i32 i32) (result i32)))
      (import "" "quick" (func $quick (param i32) (result i32)))
      (import "" "park" (func $park (param i32) (result i32)))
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
      (func (export "starting") (result i32) (local $s1 i32) (local $r i32)
        (local.set $s1 (call $hold))
        (local.set $r (call $quick (i32.const 4)))
        (call $stop)
        (if (i32.ne (call $settle (local.get $s1)) (i32.const 2 (; RETURNED ;))) (then unreachable))
        (call $pack (local.get $r) (call $settle (i32.shr_u (local.get $r) (i32.const 4))) (i32.load (i32.const 4))))
      (func (export "progress") (result i32) (local $s1 i32) (local $r i32) (local $e i32)
        (local.set $s1 (call $hold))
        (local.set $r (call $park (i32.const 4)))
        (call $stop)
        (if (i32.ne (call $settle (local.get $s1)) (i32.const 2 (; RETURNED ;))) (then unreachable))
        (local.set $e (call $settle (i32.shr_u (local.get $r) (i32.const 4))))
        (call $pack (local.get $r) (local.get $e) (call $cancel (i32.shr_u (local.get $r) (i32.const 4)))))
      (func (export "cancel-starting") (result i32) (local $s1 i32) (local $r i32) (local $c i32)
        (local.set $s1 (call $hold))
        (local.set $r (call $quick (i32.const 4)))
        (local.set $c (call $cancel (i32.shr_u (local.get $r) (i32.const 4))))
        (call $stop)
        (call $pack (local.get $r) (local.get $c) (call $settle (local.get $s1))))
      (func (export "sync-cancel-starting") (result i32) (local $s1 i32) (local $r i32) (local $c i32)
        (local.set $s1 (call $hold))
        (local.set $r (call $quick (i32.const 4)))
        (local.set $c (call $scancel (i32.shr_u (local.get $r) (i32.const 4))))
        (call $stop)
        (call $pack (local.get $r) (local.get $c) (call $settle (local.get $s1)))))
    (core instance $dm (instantiate $DM (with "" (instance
      (export "mem" (memory $memory "mem"))
      (export "cancel" (func $cancel)) (export "scancel" (func $scancel))
      (export "wsnew" (func $wsnew)) (export "wsjoin" (func $wsjoin)) (export "wswait" (func $wswait))
      (export "quick" (func $quick')) (export "park" (func $park'))
      (export "blocked" (func $blocked')) (export "stop" (func $stop'))))))
    (func (export "starting") async (result u32) (canon lift (core func $dm "starting")))
    (func (export "progress") async (result u32) (canon lift (core func $dm "progress")))
    (func (export "cancel-starting") async (result u32) (canon lift (core func $dm "cancel-starting")))
    (func (export "sync-cancel-starting") async (result u32) (canon lift (core func $dm "sync-cancel-starting"))))

  (instance $callee (instantiate $Callee))
  (instance $caller (instantiate $Caller
    (with "quick" (func $callee "quick"))
    (with "park" (func $callee "park"))
    (with "blocked" (func $callee "blocked"))
    (with "stop" (func $callee "stop"))))
  (func (export "starting") (alias export $caller "starting"))
  (func (export "progress") (alias export $caller "progress"))
  (func (export "cancel-starting") (alias export $caller "cancel-starting"))
  (func (export "sync-cancel-starting") (alias export $caller "sync-cancel-starting")))
