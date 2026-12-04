;; ADR 0156's running row (#1474): `_start` starts a thread through the spawn door and joins it by spinning on a word
;; the thread would set. The thread traps instead, so `_start` spins until something ends the run. It executes guest
;; code the whole time, so it is ended at a loop back-edge's safepoint rather than out of a wait, which is the
;; parked row's other half.
;;
;; The thread writes `trapping` to stdout just before it traps: that line is the place the witnesses wait on.
;;
;; Assembled at test time by the engine's own assembler (`internal/text`), as `parked.wat` is.
(module
  (import "wasi_snapshot_preview1" "fd_write" (func $write (param i32 i32 i32 i32) (result i32)))
  (import "burroughs" "spawn" (func $spawn (param i32)))
  (memory (export "memory") 1 1 shared)
  (data (i32.const 64) "trapping\n")

  ;; The thread: say so, then trap. Had it returned, it would have stored 1 at address 0.
  (func (export "mstart") (param i32)
    (i32.store (i32.const 16) (i32.const 64))
    (i32.store (i32.const 20) (i32.const 9))
    (drop (call $write (i32.const 1) (i32.const 16) (i32.const 1) (i32.const 24)))
    unreachable)

  ;; `_start`: start the thread, then spin until address 0 reads 1.
  (func (export "_start")
    (call $spawn (i32.const 0))
    (loop $join
      (br_if $join (i32.eqz (i32.atomic.load (i32.const 0)))))))
