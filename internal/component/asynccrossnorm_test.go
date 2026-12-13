package component

import (
	"fmt"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/text"
)

// asyncNumericsTwin is values/numerics.wast's first component (component-model test/, fcdecfa3) with $D's four
// lowers made async and $C's four funcs given an async type (#1644). `lift` is the lift's options and `body` the
// tail of each checking core func, so one source serves both async arms of bindCrossComponent: an async lower of
// a sync lift, and of an async (callback) lift.
//
// Each call checks its packed status is RETURNED (2): the callee finishes inside its first segment, so the lower
// returns with the subtask already resolved and no handle.
func asyncNumericsTwin(sig, lift, body, imports string) string {
	return fmt.Sprintf(`(component
  (component $C
    %[4]s
    (core module $M
      %[5]s
      (func (export "expect-zero") (param i32) %[1]s
        (if (i32.ne (local.get 0) (i32.const 0)) (then unreachable)) %[3]s)
      (func (export "expect-neg1") (param i32) %[1]s
        (if (i32.ne (local.get 0) (i32.const -1)) (then unreachable)) %[3]s)
      (func (export "cb") (param i32 i32 i32) (result i32) unreachable)
    )
    (core instance $m (instantiate $M %[6]s))
    (func (export "u8") async (param "x" u8) (canon lift (core func $m "expect-zero") %[2]s))
    (func (export "u16") async (param "x" u16) (canon lift (core func $m "expect-zero") %[2]s))
    (func (export "s8") async (param "x" s8) (canon lift (core func $m "expect-neg1") %[2]s))
    (func (export "s16") async (param "x" s16) (canon lift (core func $m "expect-neg1") %[2]s))
  )
  (component $D
    (import "u8" (func $u8 async (param "x" u8)))
    (import "s8" (func $s8 async (param "x" s8)))
    (import "u16" (func $u16 async (param "x" u16)))
    (import "s16" (func $s16 async (param "x" s16)))
    (core func $u8' (canon lower (func $u8) async))
    (core func $s8' (canon lower (func $s8) async))
    (core func $u16' (canon lower (func $u16) async))
    (core func $s16' (canon lower (func $s16) async))
    (core module $M
      (import "" "u8" (func $u8 (param i32) (result i32)))
      (import "" "s8" (func $s8 (param i32) (result i32)))
      (import "" "u16" (func $u16 (param i32) (result i32)))
      (import "" "s16" (func $s16 (param i32) (result i32)))
      (func $returned (param i32)
        (if (i32.ne (local.get 0) (i32.const 2)) (then unreachable)))
      (func (export "run") (result i32)
        (call $returned (call $u8 (i32.const 0)))
        (call $returned (call $u8 (i32.const 0xff00)))
        (call $returned (call $s8 (i32.const -1)))
        (call $returned (call $s8 (i32.const 0xff)))
        (call $returned (call $s8 (i32.const 0xffff)))
        (call $returned (call $u16 (i32.const 0)))
        (call $returned (call $u16 (i32.const 0xff0000)))
        (call $returned (call $s16 (i32.const -1)))
        (call $returned (call $s16 (i32.const 0xffff)))
        (call $returned (call $s16 (i32.const 0xffffff)))
        (i32.const 42)
      )
    )
    (core instance $m (instantiate $M (with "" (instance
      (export "u8" (func $u8'))
      (export "s8" (func $s8'))
      (export "u16" (func $u16'))
      (export "s16" (func $s16'))
    ))))
    (func (export "run") (result u32) (canon lift (core func $m "run")))
  )
  (instance $c (instantiate $C))
  (instance $d (instantiate $D
    (with "u8" (func $c "u8"))
    (with "s8" (func $c "s8"))
    (with "u16" (func $c "u16"))
    (with "s16" (func $c "s16"))
  ))
  (func (export "run") (alias export $d "run"))
)`, sig, lift, body, imports, coreImportsFor(imports), instantiateWithFor(imports))
}

func coreImportsFor(canonDefs string) string {
	if canonDefs == "" {
		return ""
	}
	return `(import "" "task.return" (func $task.return))`
}

func instantiateWithFor(canonDefs string) string {
	if canonDefs == "" {
		return ""
	}
	return `(with "" (instance (export "task.return" (func $task.return))))`
}

// TestAnAsyncCrossComponentLowerCrossesItsArgumentsAsTheModelDoes is #1644's witness: both async arms of
// bindCrossComponent lift each argument from the caller and lower it for the callee, as the sync arm has since
// #1638. A u8 argument of 0xff00 reaches the callee as 0, and an s8 of 0xff as -1, so the callee's check passes
// and run() returns 42. Unnormalized, the callee sees the caller's word and traps at `unreachable`.
//
// NEUTER THIS by handing the callee onStart's params unchanged in either arm, and that arm's row fails.
func TestAnAsyncCrossComponentLowerCrossesItsArgumentsAsTheModelDoes(t *testing.T) {
	t.Setenv(asyncGateEnv, "") // the default, which is on
	arms := []struct {
		name string
		src  string
	}{
		{"an async lower of a sync lift", asyncNumericsTwin("", "", "", "")},
		{"an async lower of an async lift", asyncNumericsTwin("(result i32)",
			`async (callback (core func $m "cb"))`, "(call $task.return) (i32.const 0)",
			"(canon task.return (core func $task.return))")},
	}
	for _, arm := range arms {
		t.Run(arm.name, func(t *testing.T) {
			b, err := text.EncodeComponent([]byte(arm.src))
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			in, err := Instantiate(b)
			if err != nil {
				t.Fatalf("instantiate: %v", err)
			}
			defer in.Close()
			res, err := in.CallValues("run")
			if err != nil {
				t.Fatalf("run: %v; the model truncates and sign-extends each argument before the callee "+
					"sees it (def:lift_flat_values), so the callee's check cannot fail", err)
			}
			if v, ok := res[0].U32(); len(res) != 1 || !ok || v != 42 {
				t.Fatalf("run() = %v, want u32 42", res)
			}
		})
	}
}
