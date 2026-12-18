;; A component that defines a resource type with a destructor, mints a handle and drops it itself: the drop runs the
;; destructor as a sync call into the defining instance, which is the dropping instance (ADR 0188).
(component
  (core module $D
    (global $sum (mut i32) (i32.const 0))
    (func (export "dtor") (param i32) (global.set $sum (i32.add (global.get $sum) (local.get 0))))
    (func (export "sum") (result i32) (global.get $sum)))
  (core instance $d (instantiate $D))
  (type $R (resource (rep i32) (dtor (core func $d "dtor"))))
  (core func $new (canon resource.new $R))
  (core func $drop (canon resource.drop $R))
  (core func $rep (canon resource.rep $R))
  (core module $M
    (import "d" "sum" (func $sum (result i32)))
    (import "r" "new" (func $new (param i32) (result i32)))
    (import "r" "drop" (func $drop (param i32)))
    (import "r" "rep" (func $rep (param i32) (result i32)))
    ;; self-drop: two handles, dropped in reverse order; the destructor sees each rep once, so the sum is 7 + 30, and
    ;; a rep read between them reads the second handle's.
    (func (export "self-drop") (result i32) (local $a i32) (local $b i32)
      (local.set $a (call $new (i32.const 7)))
      (local.set $b (call $new (i32.const 30)))
      (if (i32.ne (call $rep (local.get $b)) (i32.const 30)) (then unreachable))
      (call $drop (local.get $b))
      (call $drop (local.get $a))
      (call $sum)))
  (core instance $m (instantiate $M
    (with "d" (instance $d))
    (with "r" (instance (export "new" (func $new)) (export "drop" (func $drop)) (export "rep" (func $rep))))))
  (func (export "self-drop") (result u32) (canon lift (core func $m "self-drop"))))
