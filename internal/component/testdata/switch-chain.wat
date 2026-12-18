;; switch-chain: a switch continues its switcher's segment (ADR 0185; #1739, #1736). Four rows, each on its own pair of
;; instances. In each, $A's run async-lowers an async-typed sync lift of $B whose first segment holds nothing of its
;; caller's.
;;   unlent (D8, #1739): inner switches to a Thread it created, which sets a global to 7 and exits. The chain ends, so
;;     the lower answers STARTED, and run then sync-calls get, which reads the global. state*10 + get: 17.
;;   back: inner switches to a Thread it created, which sets the global and switches back to inner, which returns 42
;;     plus the global within its first segment. So the lower answers RETURNED with 49 stored. state*100 + result: 249.
;;   in-call (D7, #1736): run, a callback task, async-lowers inner, which suspends (STARTED), then sync-lowers kick, a
;;     sync-typed lift that yield-then-resumes inner. inner returns 42 inside kick's call, and kick returns 1. Its
;;     state times 10, plus kick's result: 11.
;;   in-call-via: in-call, except that kick reaches inner through a Thread it creates, which yield-then-resumes inner.
;;     The chain's first switcher is kick, inside run's call, and the Thread that names inner is not: 11.
(component
  ;; unlent and back share $B's shape: inner's created Thread runs $explicit, which sets $g and, for back, switches to
  ;; inner (its index is in $inner-thread).
  (component $B
    (core module $Table (table (export "tbl") 1 1 funcref))
    (core instance $table (instantiate $Table))
    (core type $start-func-ty (func (param i32)))
    (alias core export $table "tbl" (core table $tbl))
    (core func $thread.new-indirect (canon thread.new-indirect $start-func-ty (core table $tbl)))
    (canon thread.index (core func $thread.index))
    (canon thread.suspend-then-resume (core func $thread.suspend-then-resume))
    (core module $BM
      (import "" "tbl" (table $tbl 1 1 funcref))
      (import "" "thread.index" (func $thread.index (result i32)))
      (import "" "thread.new-indirect" (func $thread.new-indirect (param i32 i32) (result i32)))
      (import "" "thread.suspend-then-resume" (func $thread.suspend-then-resume (param i32) (result i32)))
      (global $g (mut i32) (i32.const 0))
      (global $inner-thread (mut i32) (i32.const 0))
      ;; the created Thread: arg 1 switches back to inner
      (func $explicit (param $back i32)
        (global.set $g (i32.const 7))
        (if (local.get $back)
          (then (if (call $thread.suspend-then-resume (global.get $inner-thread)) (then unreachable)))))
      (elem (table $tbl) (i32.const 0) func $explicit)
      (func $go (param $back i32) (result i32)
        (global.set $inner-thread (call $thread.index))
        (if (call $thread.suspend-then-resume (call $thread.new-indirect (i32.const 0) (local.get $back)))
          (then unreachable))
        (i32.add (i32.const 42) (global.get $g)))
      (func (export "inner") (result i32) (call $go (i32.const 0)))
      (func (export "inner-back") (result i32) (call $go (i32.const 1)))
      (func (export "get") (result i32) (global.get $g)))
    (core instance $bm (instantiate $BM (with "" (instance
      (export "tbl" (table $tbl))
      (export "thread.index" (func $thread.index))
      (export "thread.new-indirect" (func $thread.new-indirect))
      (export "thread.suspend-then-resume" (func $thread.suspend-then-resume))))))
    (func (export "inner") async (result u32) (canon lift (core func $bm "inner")))
    (func (export "inner-back") async (result u32) (canon lift (core func $bm "inner-back")))
    (func (export "get") (result u32) (canon lift (core func $bm "get"))))

  (component $AUnlent
    (import "inner" (func $inner async (result u32)))
    (import "get" (func $get (result u32)))
    (core module $Memory (memory (export "mem") 1))
    (core instance $memory (instantiate $Memory))
    (canon lower (func $inner) async (memory (core memory $memory "mem")) (core func $inner'))
    (canon lower (func $get) (core func $get'))
    (core module $AM
      (import "" "inner" (func $inner (param i32) (result i32)))
      (import "" "get" (func $get (result i32)))
      (func (export "run") (result i32)
        (i32.add
          (i32.mul (i32.and (call $inner (i32.const 4)) (i32.const 0xf)) (i32.const 10))
          (call $get))))
    (core instance $am (instantiate $AM (with "" (instance
      (export "inner" (func $inner')) (export "get" (func $get'))))))
    (func (export "run") (result u32) (canon lift (core func $am "run"))))

  (component $ABack
    (import "inner" (func $inner async (result u32)))
    (core module $Memory (memory (export "mem") 1))
    (core instance $memory (instantiate $Memory))
    (canon lower (func $inner) async (memory (core memory $memory "mem")) (core func $inner'))
    (core module $AM
      (import "" "mem" (memory 1))
      (import "" "inner" (func $inner (param i32) (result i32)))
      (func (export "run") (result i32)
        (i32.add
          (i32.mul (i32.and (call $inner (i32.const 4)) (i32.const 0xf)) (i32.const 100))
          (i32.load (i32.const 4)))))
    (core instance $am (instantiate $AM (with "" (instance
      (export "mem" (memory $memory "mem")) (export "inner" (func $inner'))))))
    (func (export "run") (result u32) (canon lift (core func $am "run"))))

  (instance $b-unlent (instantiate $B))
  (instance $a-unlent (instantiate $AUnlent (with "inner" (func $b-unlent "inner")) (with "get" (func $b-unlent "get"))))
  (instance $b-back (instantiate $B))
  (instance $a-back (instantiate $ABack (with "inner" (func $b-back "inner-back"))))

  ;; in-call: #1736's fixture, with a second kick. kick-via reaches inner through a Thread it creates, which
  ;; yield-then-resumes inner: the chain's first switcher is kick-via, inside $A's call, and inner is fenced on $A.
  (component $BCall
    (core module $Table (table (export "tbl") 1 1 funcref))
    (core instance $table (instantiate $Table))
    (core type $start-func-ty (func (param i32)))
    (alias core export $table "tbl" (core table $tbl))
    (core func $thread.new-indirect (canon thread.new-indirect $start-func-ty (core table $tbl)))
    (canon thread.index (core func $thread.index))
    (canon thread.suspend (core func $thread.suspend))
    (canon thread.yield-then-resume (core func $thread.yield-then-resume))
    (core module $BM
      (import "" "tbl" (table $tbl 1 1 funcref))
      (import "" "thread.new-indirect" (func $thread.new-indirect (param i32 i32) (result i32)))
      (import "" "thread.index" (func $thread.index (result i32)))
      (import "" "thread.suspend" (func $thread.suspend (result i32)))
      (import "" "thread.yield-then-resume" (func $thread.yield-then-resume (param i32) (result i32)))
      (global $inner-thread (mut i32) (i32.const 0))
      ;; the Thread kick-via creates: it switches to inner
      (func $via (param i32)
        (if (call $thread.yield-then-resume (global.get $inner-thread)) (then unreachable)))
      (elem (table $tbl) (i32.const 0) func $via)
      (func (export "inner") (result i32)
        (global.set $inner-thread (call $thread.index))
        (if (call $thread.suspend) (then unreachable))
        (i32.const 42))
      (func (export "kick") (result i32)
        (if (call $thread.yield-then-resume (global.get $inner-thread)) (then unreachable))
        (i32.const 1))
      (func (export "kick-via") (result i32)
        (if (call $thread.yield-then-resume (call $thread.new-indirect (i32.const 0) (i32.const 0)))
          (then unreachable))
        (i32.const 1)))
    (core instance $bm (instantiate $BM (with "" (instance
      (export "tbl" (table $tbl))
      (export "thread.new-indirect" (func $thread.new-indirect))
      (export "thread.index" (func $thread.index))
      (export "thread.suspend" (func $thread.suspend))
      (export "thread.yield-then-resume" (func $thread.yield-then-resume))))))
    (func (export "inner") async (result u32) (canon lift (core func $bm "inner")))
    (func (export "kick") (result u32) (canon lift (core func $bm "kick")))
    (func (export "kick-via") (result u32) (canon lift (core func $bm "kick-via"))))
  (component $ACall
    (import "inner" (func $inner async (result u32)))
    (import "kick" (func $kick (result u32)))
    (core module $Memory (memory (export "mem") 1))
    (core instance $memory (instantiate $Memory))
    (canon lower (func $inner) async (memory (core memory $memory "mem")) (core func $inner'))
    (canon lower (func $kick) (core func $kick'))
    (canon task.return (result u32) (core func $task.return))
    (core module $AM
      (import "" "inner" (func $inner (param i32) (result i32)))
      (import "" "kick" (func $kick (result i32)))
      (import "" "task.return" (func $task.return (param i32)))
      (func (export "run") (result i32)
        (call $task.return (i32.add
          (i32.mul (i32.and (call $inner (i32.const 4)) (i32.const 0xf)) (i32.const 10))
          (call $kick)))
        (i32.const 0))
      (func (export "cb") (param i32 i32 i32) (result i32) unreachable))
    (core instance $am (instantiate $AM (with "" (instance
      (export "inner" (func $inner')) (export "kick" (func $kick')) (export "task.return" (func $task.return))))))
    (func (export "run") async (result u32) (canon lift (core func $am "run") async (callback (func $am "cb")))))
  (instance $b-call (instantiate $BCall))
  (instance $a-call (instantiate $ACall (with "inner" (func $b-call "inner")) (with "kick" (func $b-call "kick"))))
  (instance $b-via (instantiate $BCall))
  (instance $a-via (instantiate $ACall (with "inner" (func $b-via "inner")) (with "kick" (func $b-via "kick-via"))))

  (export "unlent" (func $a-unlent "run"))
  (export "back" (func $a-back "run"))
  (export "in-call" (func $a-call "run"))
  (export "in-call-via" (func $a-via "run")))
