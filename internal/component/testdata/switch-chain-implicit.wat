;; switch-chain-implicit (#1743): a first segment's switch names another task's implicit Thread, which returns from its
;; lift and so ends the chain with no handoff. $C's outer sync-calls $A's run, a sync-typed lift, whose Thread R suspends
;; into a Thread T it creates. T sync-calls $B's mid through the wiring, and mid async-lowers $A's go, an async-typed
;; sync lift, whose first segment, over T's hold of $A, switches to R. R returns 5. T stores mid's answer in m and sets
;; done. outer = 100*run + get, where get = 10*m + done. wasmtime 49.0.3 reads 500: $C goes on before T resumes. Burroughs
;; refuses the switch by name (#1743), as ADR 0185 ends such a segment only at a handoff.
(component
  (core module $Wiring
    (type $ft (func (result i32)))
    (table (export "tbl") 1 1 funcref)
    (func (export "to-mid") (result i32) (call_indirect (type $ft) (i32.const 0))))
  (core instance $wiring (instantiate $Wiring))
  (func $to-mid (result u32) (canon lift (core func $wiring "to-mid")))

  (component $A
    (import "mid" (func $mid (result u32)))
    (canon lower (func $mid) (core func $mid'))
    (core module $Table (table (export "tbl") 1 1 funcref))
    (core instance $table (instantiate $Table))
    (core type $start-func-ty (func (param i32)))
    (alias core export $table "tbl" (core table $tbl))
    (core func $thread.new-indirect (canon thread.new-indirect $start-func-ty (core table $tbl)))
    (canon thread.index (core func $thread.index))
    (canon thread.suspend-then-resume (core func $thread.suspend-then-resume))
    (core module $AM
      (import "" "tbl" (table $tbl 1 1 funcref))
      (import "" "mid" (func $mid (result i32)))
      (import "" "thread.index" (func $thread.index (result i32)))
      (import "" "thread.new-indirect" (func $thread.new-indirect (param i32 i32) (result i32)))
      (import "" "thread.suspend-then-resume" (func $thread.suspend-then-resume (param i32) (result i32)))
      (global $r (mut i32) (i32.const 0))
      (global $m (mut i32) (i32.const 0))
      (global $done (mut i32) (i32.const 0))
      (func $explicit (param i32)
        (global.set $m (call $mid))
        (global.set $done (i32.const 1)))
      (elem (table $tbl) (i32.const 0) func $explicit)
      (func (export "run") (result i32)
        (global.set $r (call $thread.index))
        (if (call $thread.suspend-then-resume (call $thread.new-indirect (i32.const 0) (i32.const 0)))
          (then unreachable))
        (i32.const 5))
      (func (export "go") (result i32)
        (if (call $thread.suspend-then-resume (global.get $r)) (then unreachable))
        (i32.const 42))
      (func (export "get") (result i32)
        (i32.add (i32.mul (global.get $m) (i32.const 10)) (global.get $done))))
    (core instance $am (instantiate $AM (with "" (instance
      (export "tbl" (table $tbl))
      (export "mid" (func $mid'))
      (export "thread.index" (func $thread.index))
      (export "thread.new-indirect" (func $thread.new-indirect))
      (export "thread.suspend-then-resume" (func $thread.suspend-then-resume))))))
    (func (export "run") (result u32) (canon lift (core func $am "run")))
    (func (export "go") async (result u32) (canon lift (core func $am "go")))
    (func (export "get") (result u32) (canon lift (core func $am "get"))))
  (instance $a (instantiate $A (with "mid" (func $to-mid))))

  (component $B
    (import "go" (func $go async (result u32)))
    (core module $Memory (memory (export "mem") 1))
    (core instance $memory (instantiate $Memory))
    (canon lower (func $go) async (memory (core memory $memory "mem")) (core func $go'))
    (core module $BM
      (import "" "go" (func $go (param i32) (result i32)))
      (func (export "mid") (result i32) (i32.and (call $go (i32.const 4)) (i32.const 0xf))))
    (core instance $bm (instantiate $BM (with "" (instance (export "go" (func $go'))))))
    (func (export "mid") (result u32) (canon lift (core func $bm "mid"))))
  (instance $b (instantiate $B (with "go" (func $a "go"))))

  (canon lower (func $b "mid") (core func $mid'))
  (core module $Elem
    (import "" "tbl" (table 1 1 funcref))
    (import "" "mid" (func $mid (result i32)))
    (elem (i32.const 0) func $mid))
  (core instance $elem (instantiate $Elem (with "" (instance
    (export "tbl" (table $wiring "tbl"))
    (export "mid" (func $mid'))))))

  (component $C
    (import "run" (func $run (result u32)))
    (import "get" (func $get (result u32)))
    (canon lower (func $run) (core func $run'))
    (canon lower (func $get) (core func $get'))
    (core module $CM
      (import "" "run" (func $run (result i32)))
      (import "" "get" (func $get (result i32)))
      (func (export "outer") (result i32)
        (i32.add (i32.mul (call $run) (i32.const 100)) (call $get))))
    (core instance $cm (instantiate $CM (with "" (instance
      (export "run" (func $run')) (export "get" (func $get'))))))
    (func (export "outer") (result u32) (canon lift (core func $cm "outer"))))
  (instance $c (instantiate $C (with "run" (func $a "run")) (with "get" (func $a "get"))))

  (export "outer" (func $c "outer")))
