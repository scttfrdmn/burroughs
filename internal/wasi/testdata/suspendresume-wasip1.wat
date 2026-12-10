;; A wasip1 command whose _start drives a generator (ADR 0166's witness, #1572). The continuation suspends $yield
;; once per byte of a message, the resumer stores each payload, and the message is written to fd 1 when the
;; continuation returns. Its expected stdout is "suspended and resumed\n".
;;
;; It needs all three gates FeatureStackSwitching opens together: stack switching for (cont $f), cont.new, suspend
;; and resume; GC for the (ref null $k) local and the handler block's (ref $k); exception handling for the tag
;; section. Assembled at test time by internal/text, so no binary is committed for it.
(module
  (import "wasi_snapshot_preview1" "fd_write" (func $fd_write (param i32 i32 i32 i32) (result i32)))
  (type $f (func))
  (type $k (cont $f))
  (tag $yield (param i32))
  (memory (export "memory") 1)
  (data (i32.const 0x100) "suspended and resumed\n")
  (elem declare func $gen)
  (func $gen (local $i i32)
    (loop $l
      (suspend $yield (i32.load8_u (i32.add (i32.const 0x100) (local.get $i))))
      (br_if $l (i32.lt_u (local.tee $i (i32.add (local.get $i) (i32.const 1))) (i32.const 22)))))
  (func (export "_start") (local $k (ref null $k)) (local $c i32) (local $n i32)
    (local.set $k (cont.new $k (ref.func $gen)))
    (block $done
      (loop $next
        (block $h (result i32 (ref $k))
          (resume $k (on $yield $h) (local.get $k))
          (br $done))
        (local.set $k)
        (local.set $c)
        (i32.store8 (i32.add (i32.const 0x200) (local.get $n)) (local.get $c))
        (local.set $n (i32.add (local.get $n) (i32.const 1)))
        (br $next)))
    (i32.store (i32.const 0) (i32.const 0x200))
    (i32.store (i32.const 4) (local.get $n))
    (drop (call $fd_write (i32.const 1) (i32.const 0) (i32.const 1) (i32.const 8)))))
