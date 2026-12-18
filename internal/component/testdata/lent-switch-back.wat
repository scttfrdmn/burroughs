;; lent-switch-back: lent-switch's shape (ADR 0183's point 3, ADR 0185's point 2), except that the Thread inner switches
;; to sets the global and switches back to inner, which returns 42 plus the global, 7, within its first segment. The
;; chain runs under run's hold of $A's run slot and resumes inner with that hold beneath it as it was, so $B's lower
;; answers RETURNED with 49 stored. mid returns the state times 100 plus the result: 249.
(component
  (core module $Wiring
    (type $ft (func (result i32)))
    (table (export "tbl") 1 1 funcref)
    (func (export "to-mid") (result i32) (call_indirect (type $ft) (i32.const 0)))
  )
  (core instance $wiring (instantiate $Wiring))
  (func $to-mid (result u32) (canon lift (core func $wiring "to-mid")))

  (component $A
    (import "mid" (func $mid (result u32)))
    (canon lower (func $mid) (core func $mid'))
    (core module $Table (table (export "tbl") 1 1 funcref))
    (core instance $table (instantiate $Table))
    (core type $start-func-ty (func (param i32)))
    (alias core export $table "tbl" (core table $tbl))
    (core func $thread.new-indirect
      (canon thread.new-indirect $start-func-ty (core table $tbl)))
    (canon thread.index (core func $thread.index))
    (canon thread.suspend-then-resume (core func $thread.suspend-then-resume))
    (core module $AM
      (import "" "tbl" (table $tbl 1 1 funcref))
      (import "" "mid" (func $mid (result i32)))
      (import "" "thread.index" (func $thread.index (result i32)))
      (import "" "thread.new-indirect" (func $thread.new-indirect (param i32 i32) (result i32)))
      (import "" "thread.suspend-then-resume" (func $thread.suspend-then-resume (param i32) (result i32)))
      (global $inner-thread (mut i32) (i32.const 0))
      (global $g (mut i32) (i32.const 0))
      ;; the Thread inner creates and switches to: it sets the global and switches back to inner
      (func $explicit (param i32)
        (global.set $g (i32.const 7))
        (if (call $thread.suspend-then-resume (global.get $inner-thread))
          (then unreachable)))
      (elem (table $tbl) (i32.const 0) func $explicit)
      (func (export "run") (result i32)
        (local $r i32)
        (local.set $r (call $mid))
        (if (i32.ne (global.get $g) (i32.const 7))
          (then unreachable))
        (local.get $r))
      (func (export "inner") (result i32)
        (global.set $inner-thread (call $thread.index))
        (if (call $thread.suspend-then-resume (call $thread.new-indirect (i32.const 0) (i32.const 0)))
          (then unreachable))
        (i32.add (i32.const 42) (global.get $g)))
    )
    (core instance $am (instantiate $AM (with "" (instance
      (export "tbl" (table $tbl))
      (export "mid" (func $mid'))
      (export "thread.index" (func $thread.index))
      (export "thread.new-indirect" (func $thread.new-indirect))
      (export "thread.suspend-then-resume" (func $thread.suspend-then-resume))))))
    (func (export "run") (result u32) (canon lift (core func $am "run")))
    (func (export "inner") async (result u32) (canon lift (core func $am "inner")))
  )
  (instance $a (instantiate $A (with "mid" (func $to-mid))))

  (component $B
    (import "inner" (func $inner async (result u32)))
    (core module $Memory (memory (export "mem") 1))
    (core instance $memory (instantiate $Memory))
    (canon lower (func $inner) async (memory (core memory $memory "mem")) (core func $inner'))
    (core module $BM
      (import "" "mem" (memory 1))
      (import "" "inner" (func $inner (param i32) (result i32)))
      (func (export "mid") (result i32)
        (i32.add
          (i32.mul (i32.and (call $inner (i32.const 4)) (i32.const 0xf)) (i32.const 100))
          (i32.load (i32.const 4))))
    )
    (core instance $bm (instantiate $BM (with "" (instance
      (export "mem" (memory $memory "mem"))
      (export "inner" (func $inner'))))))
    (func (export "mid") (result u32) (canon lift (core func $bm "mid")))
  )
  (instance $b (instantiate $B (with "inner" (func $a "inner"))))

  (canon lower (func $b "mid") (core func $mid'))
  (core module $Elem
    (import "" "tbl" (table 1 1 funcref))
    (import "" "mid" (func $mid (result i32)))
    (elem (i32.const 0) func $mid)
  )
  (core instance $elem (instantiate $Elem (with "" (instance
    (export "tbl" (table $wiring "tbl"))
    (export "mid" (func $mid'))))))

  (export "back" (func $a "run"))
)
