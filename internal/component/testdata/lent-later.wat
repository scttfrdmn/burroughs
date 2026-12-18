;; Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0
;;
;; lent-later (#1725, D6): a lent first segment's wait is followed by a later segment, which holds a reader of its
;; caller's fence. A sync-typed $A.run calls $B.mid, whose async lower re-enters $A's async-typed `inner` on run's chain
;; (ADR 0183's point 3). mid passes inner two futures. It has parked a write on the second, `g`, whose writer end is in a
;; set of mid's. inner's first segment ends at its wait for the first future while run's hold of $A's run slot is
;; beneath it. mid then writes the first future, so inner is ready, and starts a Thread `t` of its own instance before
;; it returns. run waits for a future inner writes once it runs again, which gives up $A's slot, so inner's later
;; segment and `t` are both ready.
;;   - inner's later segment reads a future of run's whose write is parked, so the read completes inline. It then reads
;;     `g`, which completes mid's parked write and notifies its writer end in $B, and writes run's future.
;;   - t polls mid's set, reads two futures whose writes are parked, so each read completes inline, and polls again. One
;;     Thread runs at a time (def:Store.tick, def:Thread.resume), so inner's later segment runs before t or after it,
;;     never between t's two polls: either the first poll finds the write's FUTURE_WRITE, or the second finds nothing.
;;     t's verdict is 1 for that, and 0 when the write completed between the polls.
;;   - run then calls $B.check, which waits for t's verdict and returns it. Reads 1.
;; The inline reads are where the witness's seam (afterInlineFutureRead) holds a segment open: inner's for 300 ms, and
;; t's for 600 ms, so an unfenced later segment completes `g` between t's polls whichever Thread starts first. They change
;; no answer on wasmtime. Every lift is sync, so no export but inner is async-typed. Measured on wasmtime 49.0.3
;; (`--invoke`), committed as lent-later.reading. Assembled with `wasm-tools parse lent-later.wat -o lent-later.wasm`
;; (wasm-tools 1.258.0).
(component
  (core module $Wiring
    (type $ft (func (result i32)))
    (table (export "tbl") 2 2 funcref)
    (func (export "to-mid") (result i32) (call_indirect (type $ft) (i32.const 0)))
    (func (export "to-check") (result i32) (call_indirect (type $ft) (i32.const 1))))
  (core instance $wiring (instantiate $Wiring))
  (func $to-mid (result u32) (canon lift (core func $wiring "to-mid")))
  (func $to-check (result u32) (canon lift (core func $wiring "to-check")))

  (component $A
    (type $FT (future))
    (import "mid" (func $mid (result u32)))
    (import "check" (func $check (result u32)))
    (core module $Memory (memory (export "mem") 1))
    (core instance $memory (instantiate $Memory))
    (canon lower (func $mid) (core func $mid'))
    (canon lower (func $check) (core func $check'))
    (canon future.new $FT (core func $fnew))
    (canon future.read $FT async (memory $memory "mem") (core func $fread))
    (canon future.write $FT async (memory $memory "mem") (core func $fwrite))
    (canon waitable-set.new (core func $wsnew))
    (canon waitable.join (core func $wsjoin))
    (canon waitable-set.wait (memory $memory "mem") (core func $wswait))
    (core module $AM
      (import "" "mem" (memory 1))
      (import "" "mid" (func $mid (result i32)))
      (import "" "check" (func $check (result i32)))
      (import "" "fnew" (func $fnew (result i64)))
      (import "" "fread" (func $fread (param i32 i32) (result i32)))
      (import "" "fwrite" (func $fwrite (param i32 i32) (result i32)))
      (import "" "wsnew" (func $wsnew (result i32)))
      (import "" "wsjoin" (func $wsjoin (param i32 i32)))
      (import "" "wswait" (func $wswait (param i32 i32) (result i32)))
      (global $wa (mut i32) (i32.const 0))
      (global $ry (mut i32) (i32.const 0))
      ;; run: mid's call must answer 1; then wait for the future inner writes, and return check's verdict
      (func (export "run") (result i32) (local $f i64) (local $ra i32) (local $s i32)
        (local.set $f (call $fnew))
        (local.set $ra (i32.wrap_i64 (local.get $f)))
        (global.set $wa (i32.wrap_i64 (i64.shr_u (local.get $f) (i64.const 32))))
        (local.set $f (call $fnew))
        (global.set $ry (i32.wrap_i64 (local.get $f)))
        (if (i32.ne (call $fwrite (i32.wrap_i64 (i64.shr_u (local.get $f) (i64.const 32))) (i32.const 0))
              (i32.const -1 (; BLOCKED ;))) (then unreachable))
        (if (i32.ne (call $mid) (i32.const 1)) (then unreachable))
        (if (i32.ne (call $fread (local.get $ra) (i32.const 0)) (i32.const -1 (; BLOCKED ;))) (then unreachable))
        (local.set $s (call $wsnew))
        (call $wsjoin (local.get $ra) (local.get $s))
        (if (i32.ne (call $wswait (local.get $s) (i32.const 8)) (i32.const 4 (; FUTURE_READ ;))) (then unreachable))
        (call $check))
      ;; inner: wait for mid's future, which ends the first segment over run's hold; once it runs again, write run's
      ;; future and return 44
      (func (export "inner") (param $rb i32) (param $rg i32) (result i32) (local $s i32)
        (if (i32.ne (call $fread (local.get $rb) (i32.const 0)) (i32.const -1 (; BLOCKED ;))) (then unreachable))
        (local.set $s (call $wsnew))
        (call $wsjoin (local.get $rb) (local.get $s))
        (if (i32.ne (call $wswait (local.get $s) (i32.const 16)) (i32.const 4 (; FUTURE_READ ;))) (then unreachable))
        ;; the later segment: a read that completes inline, then complete mid's parked write, which notifies its end
        ;; in $B, then wake run
        (if (i32.ne (call $fread (global.get $ry) (i32.const 0)) (i32.const 0 (; COMPLETED ;))) (then unreachable))
        (if (i32.ne (call $fread (local.get $rg) (i32.const 0)) (i32.const 0 (; COMPLETED ;))) (then unreachable))
        (drop (call $fwrite (global.get $wa) (i32.const 0)))
        (i32.const 44)))
    (core instance $am (instantiate $AM (with "" (instance
      (export "mem" (memory $memory "mem"))
      (export "mid" (func $mid')) (export "check" (func $check'))
      (export "fnew" (func $fnew)) (export "fread" (func $fread)) (export "fwrite" (func $fwrite))
      (export "wsnew" (func $wsnew)) (export "wsjoin" (func $wsjoin)) (export "wswait" (func $wswait))))))
    (func (export "run") (result u32) (canon lift (core func $am "run")))
    (func (export "inner") async (param "f" $FT) (param "g" $FT) (result u32) (canon lift (core func $am "inner"))))
  (instance $a (instantiate $A (with "mid" (func $to-mid)) (with "check" (func $to-check))))

  (component $B
    (type $FT (future))
    (type $VT (future u8))
    (import "inner" (func $inner async (param "f" $FT) (param "g" $FT) (result u32)))
    (core module $Memory (memory (export "mem") 1))
    (core instance $memory (instantiate $Memory))
    (core module $Table (table (export "tbl") 1 1 funcref))
    (core instance $table (instantiate $Table))
    (core type $start-func-ty (func (param i32)))
    (alias core export $table "tbl" (core table $tbl))
    (core func $thread.new-indirect (canon thread.new-indirect $start-func-ty (core table $tbl)))
    (canon thread.resume-later (core func $thread.resume-later))
    (canon lower (func $inner) async (memory $memory "mem") (core func $inner'))
    (canon future.new $FT (core func $fnew))
    (canon future.read $FT async (memory $memory "mem") (core func $fread))
    (canon future.write $FT async (memory $memory "mem") (core func $fwrite))
    (canon future.new $VT (core func $vnew))
    (canon future.read $VT async (memory $memory "mem") (core func $vread))
    (canon future.write $VT async (memory $memory "mem") (core func $vwrite))
    (canon waitable-set.new (core func $wsnew))
    (canon waitable.join (core func $wsjoin))
    (canon waitable-set.wait (memory $memory "mem") (core func $wswait))
    (canon waitable-set.poll (memory $memory "mem") (core func $wspoll))
    (core module $BM
      (import "" "mem" (memory 1))
      (import "" "tbl" (table $tbl 1 1 funcref))
      (import "" "thread.new-indirect" (func $thread.new-indirect (param i32 i32) (result i32)))
      (import "" "thread.resume-later" (func $thread.resume-later (param i32)))
      (import "" "inner" (func $inner (param i32 i32 i32) (result i32)))
      (import "" "fnew" (func $fnew (result i64)))
      (import "" "fread" (func $fread (param i32 i32) (result i32)))
      (import "" "fwrite" (func $fwrite (param i32 i32) (result i32)))
      (import "" "vnew" (func $vnew (result i64)))
      (import "" "vread" (func $vread (param i32 i32) (result i32)))
      (import "" "vwrite" (func $vwrite (param i32 i32) (result i32)))
      (import "" "wsnew" (func $wsnew (result i32)))
      (import "" "wsjoin" (func $wsjoin (param i32 i32)))
      (import "" "wswait" (func $wswait (param i32 i32) (result i32)))
      (import "" "wspoll" (func $wspoll (param i32 i32) (result i32)))
      (global $ws (mut i32) (i32.const 0))
      (global $rx (mut i32) (i32.const 0))
      (global $rx2 (mut i32) (i32.const 0))
      (global $rv (mut i32) (i32.const 0))
      (global $wv (mut i32) (i32.const 0))
      ;; t: poll, read a future that completes inline, poll again; the verdict is 1 unless inner resolved between them
      (func $t (param i32) (local $s1 i32) (local $s2 i32)
        (local.set $s1 (call $wspoll (global.get $ws) (i32.const 16)))
        (if (i32.ne (call $fread (global.get $rx) (i32.const 0)) (i32.const 0 (; COMPLETED ;))) (then unreachable))
        (if (i32.ne (call $fread (global.get $rx2) (i32.const 0)) (i32.const 0 (; COMPLETED ;))) (then unreachable))
        (local.set $s2 (call $wspoll (global.get $ws) (i32.const 24)))
        (i32.store8 (i32.const 32)
          (i32.or (i32.eq (local.get $s1) (i32.const 5 (; FUTURE_WRITE ;))) (i32.eqz (local.get $s2))))
        (drop (call $vwrite (global.get $wv) (i32.const 32))))
      (elem (table $tbl) (i32.const 0) func $t)
      (func (export "mid") (result i32) (local $f i64) (local $wb i32) (local $g i64) (local $wg i32) (local $packed i32)
        (local.set $f (call $fnew))
        (local.set $wb (i32.wrap_i64 (i64.shr_u (local.get $f) (i64.const 32))))
        ;; a write parked on g, whose writer t polls: inner's later segment completes it
        (local.set $g (call $fnew))
        (local.set $wg (i32.wrap_i64 (i64.shr_u (local.get $g) (i64.const 32))))
        (if (i32.ne (call $fwrite (local.get $wg) (i32.const 0)) (i32.const -1 (; BLOCKED ;))) (then unreachable))
        (global.set $ws (call $wsnew))
        (call $wsjoin (local.get $wg) (global.get $ws))
        (local.set $packed
          (call $inner (i32.wrap_i64 (local.get $f)) (i32.wrap_i64 (local.get $g)) (i32.const 4)))
        (if (i32.ne (i32.and (local.get $packed) (i32.const 0xf)) (i32.const 1 (; STARTED ;))) (then unreachable))
        ;; complete inner's read: inner is ready, and runs again once $A's slot is free
        (if (i32.ne (call $fwrite (local.get $wb) (i32.const 0)) (i32.const 0 (; COMPLETED ;))) (then unreachable))
        ;; a future whose write is parked, so t's read of it completes inline
        (local.set $f (call $fnew))
        (global.set $rx (i32.wrap_i64 (local.get $f)))
        (if (i32.ne (call $fwrite (i32.wrap_i64 (i64.shr_u (local.get $f) (i64.const 32))) (i32.const 0))
              (i32.const -1 (; BLOCKED ;))) (then unreachable))
        (local.set $f (call $fnew))
        (global.set $rx2 (i32.wrap_i64 (local.get $f)))
        (if (i32.ne (call $fwrite (i32.wrap_i64 (i64.shr_u (local.get $f) (i64.const 32))) (i32.const 0))
              (i32.const -1 (; BLOCKED ;))) (then unreachable))
        (local.set $f (call $vnew))
        (global.set $rv (i32.wrap_i64 (local.get $f)))
        (global.set $wv (i32.wrap_i64 (i64.shr_u (local.get $f) (i64.const 32))))
        (call $thread.resume-later (call $thread.new-indirect (i32.const 0) (i32.const 0)))
        (i32.const 1))
      ;; check: wait for t's verdict
      (func (export "check") (result i32) (local $s i32)
        (if (i32.eq (call $vread (global.get $rv) (i32.const 40)) (i32.const -1 (; BLOCKED ;)))
          (then
            (local.set $s (call $wsnew))
            (call $wsjoin (global.get $rv) (local.get $s))
            (if (i32.ne (call $wswait (local.get $s) (i32.const 48)) (i32.const 4 (; FUTURE_READ ;)))
              (then unreachable))))
        (i32.load8_u (i32.const 40))))
    (core instance $bm (instantiate $BM (with "" (instance
      (export "mem" (memory $memory "mem"))
      (export "tbl" (table $tbl))
      (export "thread.new-indirect" (func $thread.new-indirect))
      (export "thread.resume-later" (func $thread.resume-later))
      (export "inner" (func $inner'))
      (export "fnew" (func $fnew)) (export "fread" (func $fread)) (export "fwrite" (func $fwrite))
      (export "vnew" (func $vnew)) (export "vread" (func $vread)) (export "vwrite" (func $vwrite))
      (export "wsnew" (func $wsnew)) (export "wsjoin" (func $wsjoin)) (export "wswait" (func $wswait))
      (export "wspoll" (func $wspoll))))))
    (func (export "mid") (result u32) (canon lift (core func $bm "mid")))
    (func (export "check") (result u32) (canon lift (core func $bm "check"))))
  (instance $b (instantiate $B (with "inner" (func $a "inner"))))

  (canon lower (func $b "mid") (core func $mid'))
  (canon lower (func $b "check") (core func $check'))
  (core module $Elem
    (import "" "tbl" (table 2 2 funcref))
    (import "" "mid" (func $mid (result i32)))
    (import "" "check" (func $check (result i32)))
    (elem (i32.const 0) func $mid $check))
  (core instance $elem (instantiate $Elem (with "" (instance
    (export "tbl" (table $wiring "tbl"))
    (export "mid" (func $mid'))
    (export "check" (func $check'))))))

  (export "run" (func $a "run")))
