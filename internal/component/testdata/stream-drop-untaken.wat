;; A writer whose parked write a reader has partly copied is still COPYING until it takes its event
;; (def:drop:"trap_if(end.copying_or_cancelling())"; def:StreamEnd.notify.stream_event sets IDLE at the take).
;; Both ends are one instance's, and the element is a number, so the copy is lawful.
;;   untaken: write 8 bytes (BLOCKED), read 4 of them (COMPLETED, 4), drop the writer: a trap.
;;   taken:   the same, then take the writer's STREAM_WRITE event (COMPLETED, 4), then drop both ends: 42.
(component
  (core module $Memory (memory (export "mem") 1))
  (core instance $memory (instantiate $Memory))
  (type $ST (stream u8))
  (core func $stream.new (canon stream.new $ST))
  (core func $stream.read (canon stream.read $ST async (memory $memory "mem")))
  (core func $stream.write (canon stream.write $ST async (memory $memory "mem")))
  (core func $stream.drop-readable (canon stream.drop-readable $ST))
  (core func $stream.drop-writable (canon stream.drop-writable $ST))
  (core func $waitable-set.new (canon waitable-set.new))
  (core func $waitable.join (canon waitable.join))
  (core func $waitable-set.wait (canon waitable-set.wait (memory $memory "mem")))
  (core module $M
    (import "" "mem" (memory 1))
    (import "" "stream.new" (func $stream.new (result i64)))
    (import "" "stream.read" (func $stream.read (param i32 i32 i32) (result i32)))
    (import "" "stream.write" (func $stream.write (param i32 i32 i32) (result i32)))
    (import "" "stream.drop-readable" (func $stream.drop-readable (param i32)))
    (import "" "stream.drop-writable" (func $stream.drop-writable (param i32)))
    (import "" "waitable-set.new" (func $waitable-set.new (result i32)))
    (import "" "waitable.join" (func $waitable.join (param i32 i32)))
    (import "" "waitable-set.wait" (func $waitable-set.wait (param i32 i32) (result i32)))
    (global $sr (mut i32) (i32.const 0))
    (global $sw (mut i32) (i32.const 0))

    ;; the write of 8 parked, and 4 of it read: the reader's read completes, and the writer's event is pending
    (func $partly-copied
      (local $ret64 i64)
      (local.set $ret64 (call $stream.new))
      (global.set $sr (i32.wrap_i64 (local.get $ret64)))
      (global.set $sw (i32.wrap_i64 (i64.shr_u (local.get $ret64) (i64.const 32))))
      (i64.store (i32.const 8) (i64.const 0x0123456789abcdef))
      (if (i32.ne (call $stream.write (global.get $sw) (i32.const 8) (i32.const 8)) (i32.const -1 (; BLOCKED ;)))
        (then unreachable))
      (if (i32.ne (call $stream.read (global.get $sr) (i32.const 32) (i32.const 4))
                  (i32.const 0x40 (; COMPLETED | 4<<4 ;)))
        (then unreachable))
      (if (i32.ne (i32.load (i32.const 32)) (i32.const 0x89abcdef))
        (then unreachable)))

    (func (export "untaken") (result i32)
      (call $partly-copied)
      (call $stream.drop-writable (global.get $sw)) ;; COPYING: a trap
      (i32.const 7))

    (func (export "taken") (result i32)
      (local $ws i32)
      (call $partly-copied)
      (local.set $ws (call $waitable-set.new))
      (call $waitable.join (global.get $sw) (local.get $ws))
      (if (i32.ne (call $waitable-set.wait (local.get $ws) (i32.const 64)) (i32.const 3 (; STREAM_WRITE ;)))
        (then unreachable))
      (if (i32.ne (i32.load (i32.const 64)) (global.get $sw))
        (then unreachable))
      (if (i32.ne (i32.load (i32.const 68)) (i32.const 0x40 (; COMPLETED | 4<<4 ;)))
        (then unreachable))
      (call $waitable.join (global.get $sw) (i32.const 0))
      (call $stream.drop-writable (global.get $sw)) ;; IDLE once its event is taken
      (call $stream.drop-readable (global.get $sr))
      (i32.const 42))
  )
  (core instance $m (instantiate $M (with "" (instance
    (export "mem" (memory $memory "mem"))
    (export "stream.new" (func $stream.new))
    (export "stream.read" (func $stream.read))
    (export "stream.write" (func $stream.write))
    (export "stream.drop-readable" (func $stream.drop-readable))
    (export "stream.drop-writable" (func $stream.drop-writable))
    (export "waitable-set.new" (func $waitable-set.new))
    (export "waitable.join" (func $waitable.join))
    (export "waitable-set.wait" (func $waitable-set.wait))))))
  (func (export "untaken") async (result u32) (canon lift (core func $m "untaken")))
  (func (export "taken") async (result u32) (canon lift (core func $m "taken")))
)
