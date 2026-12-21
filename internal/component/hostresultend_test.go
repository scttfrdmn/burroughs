// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/interp"
	"github.com/scttfrdmn/burroughs/internal/text"
)

// hostResultEndWAT is ADR 0193's component. `in-set` and `idle` are sync lifts whose result is a `future<u8>`'s
// readable end: `in-set` joins the end to a waitable set first, and `idle` keeps the writable end in a global.
// `write-after` writes through that global, async, and returns the write's code. `callback` is an async (callback)
// lift with the same result type.
const hostResultEndWAT = `(component
  (core module $Memory (memory (export "mem") 1))
  (core instance $memory (instantiate $Memory))
  (type $FT (future u8))
  (core module $M
    (import "" "mem" (memory 1))
    (import "" "future.new" (func $future.new (result i64)))
    (import "" "future.write" (func $future.write (param i32 i32) (result i32)))
    (import "" "waitable.join" (func $waitable.join (param i32 i32)))
    (import "" "waitable-set.new" (func $waitable-set.new (result i32)))
    (global $w (mut i32) (i32.const 0))
    (func (export "in-set") (result i32)
      (local $rx i32)
      (local.set $rx (i32.wrap_i64 (call $future.new)))
      (call $waitable.join (local.get $rx) (call $waitable-set.new))
      (local.get $rx))
    (func (export "idle") (result i32)
      (local $ret64 i64)
      (local.set $ret64 (call $future.new))
      (global.set $w (i32.wrap_i64 (i64.shr_u (local.get $ret64) (i64.const 32))))
      (i32.wrap_i64 (local.get $ret64)))
    (func (export "write-after") (result i32)
      (call $future.write (global.get $w) (i32.const 0)))
    (func (export "callback") (result i32) unreachable)
    (func (export "callback-cb") (param i32 i32 i32) (result i32) unreachable))
  (canon future.new $FT (core func $future.new))
  (canon future.write $FT async (memory (core memory $memory "mem")) (core func $future.write))
  (canon waitable.join (core func $waitable.join))
  (canon waitable-set.new (core func $waitable-set.new))
  (core instance $m (instantiate $M (with "" (instance
    (export "mem" (memory $memory "mem"))
    (export "future.new" (func $future.new))
    (export "future.write" (func $future.write))
    (export "waitable.join" (func $waitable.join))
    (export "waitable-set.new" (func $waitable-set.new))))))
  (func (export "in-set") async (result $FT) (canon lift (core func $m "in-set")))
  (func (export "idle") (result $FT) (canon lift (core func $m "idle")))
  (func (export "write-after") (result u32) (canon lift (core func $m "write-after")))
  (func (export "callback") async (result $FT)
    (canon lift (core func $m "callback") async (callback (core func $m "callback-cb")))))`

// TestAHostCallOfAStreamOrFutureResultLiftsItsEnd is ADR 0193's witness, for #1673. A host call of a sync lift whose
// result is a stream or future runs. The end is lifted in the callee's slot with def:lift_async_value's traps, then
// dropped, and the call is declined by name:
//   - **in-set** returns an end joined to a waitable set, and the lift traps as the reference's does
//     (def:lift_async_value:"trap_if(end.in_waitable_set())");
//   - **idle** returns an IDLE end, which lifts and is dropped, and the call is declined with ADR 0193's reason. The
//     same instance's `write-after` then reads the drop: its write returns DROPPED (1), as def:End.drop notifies a
//     writer, where a writer whose reader is live would read BLOCKED. The instance is not locked by the decline;
//   - **callback** is an async lift with the same result. Its `task.return` cannot lift the end, so it is refused
//     before the call, as before.
//
// NEUTERS, run (2026-12-21, darwin/arm64):
//   - refuse every unmodeled signature in callValues as before, and in-set and idle are refused before the call;
//   - skip the lift in invokeSync, and in-set and idle return callValues's "returned without its result's future end
//     being lifted";
//   - skip the drop in liftAndDrop, and write-after reads BLOCKED, 4294967295.
func TestAHostCallOfAStreamOrFutureResultLiftsItsEnd(t *testing.T) {
	t.Setenv(asyncGateEnv, "") // the default, which is on
	b, err := text.EncodeComponent([]byte(hostResultEndWAT))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	fresh := func(t *testing.T) *Instantiated {
		t.Helper()
		in, err := Instantiate(b)
		if err != nil {
			t.Fatalf("instantiate: %v", err)
		}
		t.Cleanup(in.Close)
		return in
	}

	t.Run("in-set", func(t *testing.T) {
		_, err := fresh(t).CallValues("in-set")
		var trap *interp.Trap
		if !errors.As(err, &trap) || !strings.Contains(err.Error(), "joined to a waitable set") {
			t.Fatalf("in-set() = %v; want the lift's trap (def:lift_async_value: trap_if(end.in_waitable_set()))", err)
		}
	})

	t.Run("idle", func(t *testing.T) {
		in := fresh(t)
		_, err := in.CallValues("idle")
		if !errors.Is(err, ErrUnsupportedForm) || !strings.Contains(err.Error(), "ADR 0193") {
			t.Fatalf("idle() = %v; want ADR 0193's decline after the end was lifted and dropped", err)
		}
		res, err := in.CallValues("write-after")
		if err != nil {
			t.Fatalf("write-after(): %v; the decline must leave the instance callable", err)
		}
		if v, ok := res[0].U32(); !ok || v != 1 {
			t.Fatalf("write-after() = %v; want DROPPED (1), since the host call dropped the reader", res)
		}
	})

	t.Run("callback", func(t *testing.T) {
		_, err := fresh(t).CallValues("callback")
		if !errors.Is(err, ErrUnsupportedForm) || !strings.Contains(err.Error(), "does not model") {
			t.Fatalf("callback() = %v; want the refusal before the call", err)
		}
	})
}
