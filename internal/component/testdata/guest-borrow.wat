;; A borrow of a guest-defined resource lent to a component that did not define it (ADR 0188): the callee receives a
;; borrow handle in its own table, counted in its task's scope, and must drop it before it returns.
(component
  ;; $C defines R and makes owns of it.
  (component $C
    (type $R' (resource (rep i32)))
    (export $R "R" (type $R'))
    (core func $new (canon resource.new $R'))
    (core module $CM
      (import "" "new" (func $new (param i32) (result i32)))
      (func (export "make") (param i32) (result i32) (call $new (local.get 0))))
    (core instance $cm (instantiate $CM (with "" (instance (export "new" (func $new))))))
    (func (export "make") (param "rep" u32) (result (own $R)) (canon lift (core func $cm "make"))))
  ;; $M borrows an R it did not define: "release" drops its borrow handle and returns the handle's index, and "keep"
  ;; returns holding it.
  (component $M
    (import "c" (instance $c (export "R" (type (sub resource)))))
    (alias export $c "R" (type $R))
    (core func $drop (canon resource.drop $R))
    (core module $MM
      (import "" "drop" (func $drop (param i32)))
      (func (export "release") (param i32) (result i32) (call $drop (local.get 0)) (local.get 0))
      (func (export "keep") (param i32) (result i32) (local.get 0)))
    (core instance $mm (instantiate $MM (with "" (instance (export "drop" (func $drop))))))
    (func (export "release") (param "b" (borrow $R)) (result u32) (canon lift (core func $mm "release")))
    (func (export "keep") (param "b" (borrow $R)) (result u32) (canon lift (core func $mm "keep"))))
  ;; $U owns an R from $C and lends it to $M, then drops it, which traps while it is still lent.
  (component $U
    (import "c" (instance $c
      (export "R" (type $R (sub resource)))
      (export "make" (func (param "rep" u32) (result (own $R))))))
    (alias export $c "R" (type $R))
    (import "m" (instance $m
      (export "release" (func (param "b" (borrow $R)) (result u32)))
      (export "keep" (func (param "b" (borrow $R)) (result u32)))))
    (core func $make (canon lower (func $c "make")))
    (core func $release (canon lower (func $m "release")))
    (core func $keep (canon lower (func $m "keep")))
    (core func $drop (canon resource.drop $R))
    (core module $UM
      (import "" "make" (func $make (param i32) (result i32)))
      (import "" "release" (func $release (param i32) (result i32)))
      (import "" "keep" (func $keep (param i32) (result i32)))
      (import "" "drop" (func $drop (param i32)))
      ;; release: lend h twice, so the callee's second borrow handle reuses the index its first freed; then drop h,
      ;; which the ended lends admit. 10 * the first index + the second.
      (func (export "release") (result i32) (local $h i32) (local $a i32) (local $b i32)
        (local.set $h (call $make (i32.const 5)))
        (local.set $a (call $release (local.get $h)))
        (local.set $b (call $release (local.get $h)))
        (call $drop (local.get $h))
        (i32.add (i32.mul (local.get $a) (i32.const 10)) (local.get $b)))
      ;; keep: the callee returns holding its borrow handle, which traps its call.
      (func (export "keep") (result i32) (local $h i32)
        (local.set $h (call $make (i32.const 5)))
        (call $keep (local.get $h))))
    (core instance $um (instantiate $UM (with "" (instance
      (export "make" (func $make)) (export "release" (func $release)) (export "keep" (func $keep))
      (export "drop" (func $drop))))))
    (func (export "release") (result u32) (canon lift (core func $um "release")))
    (func (export "keep") (result u32) (canon lift (core func $um "keep"))))
  (instance $c (instantiate $C))
  (instance $m (instantiate $M (with "c" (instance $c))))
  (instance $u (instantiate $U (with "c" (instance $c)) (with "m" (instance $m))))
  (func (export "release") (alias export $u "release"))
  (func (export "keep") (alias export $u "keep")))
