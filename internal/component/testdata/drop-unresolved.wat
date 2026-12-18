(component
  (import "r" (type $R (sub resource)))
  (core func $drop (canon resource.drop $R))
  (core module $M
    (import "" "drop" (func $drop (param i32)))
    (func (export "run") (result i32) (call $drop (i32.const 5)) (i32.const 1)))
  (core instance $m (instantiate $M (with "" (instance (export "drop" (func $drop))))))
  (func (export "run") (result u32) (canon lift (core func $m "run"))))
