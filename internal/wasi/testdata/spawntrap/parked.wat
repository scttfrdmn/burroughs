;; ADR 0156's parked row (#1474): `_start` starts a thread through the spawn door and joins it over a futex, which is
;; how a guest builds a join (contract §2 T-5.2: "a guest that needs one builds it over T-3's futex"). The thread
;; traps instead of signalling, and a thread that trapped never notifies (T-5.3's own reason), so `_start` stays
;; parked in an unbounded `memory.atomic.wait32` until something ends the run.
;;
;; The thread writes `trapping` to stdout just before it traps: that line is the place the witnesses wait on.
;;
;; Assembled at test time by the engine's own assembler (`internal/text`), as every other door fixture is, so no
;; committed binary stands beside this text to disagree with it.
(module
  (import "wasi_snapshot_preview1" "fd_write" (func $write (param i32 i32 i32 i32) (result i32)))
  (import "burroughs" "spawn" (func $spawn (param i32)))
  (memory (export "memory") 1 1 shared)
  (data (i32.const 64) "trapping\n")

  ;; The thread: say so, then trap. Had it returned, it would have stored 1 at address 0 and notified it.
  (func (export "mstart") (param i32)
    (i32.store (i32.const 16) (i32.const 64))
    (i32.store (i32.const 20) (i32.const 9))
    (drop (call $write (i32.const 1) (i32.const 16) (i32.const 1) (i32.const 24)))
    unreachable)

  ;; `_start`: start the thread, then wait on address 0 until it reads 1.
  (func (export "_start")
    (call $spawn (i32.const 0))
    (block $joined
      (loop $join
        (br_if $joined (i32.atomic.load (i32.const 0)))
        (drop (memory.atomic.wait32 (i32.const 0) (i32.const 0) (i64.const -1)))
        (br $join)))))
