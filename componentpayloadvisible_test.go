// Copyright 2026 Scott Friedman.
// SPDX-License-Identifier: Apache-2.0

package burroughs

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/text"
)

// payloadSize is the stdin payload the witness reads, and payloadAt where it lands: the middle of the guest's one
// page, away from the handles at 0.
const (
	payloadSize = 64
	payloadAt   = 0x8000
)

// payloadByte is the payload's byte i, a pattern the guest recomputes, so a stale byte (a zero) is a mismatch.
func payloadByte(i int) byte { return byte(i*7 + 3) }

// payloadVisibleComponent's `run` reads stdin through wasi:cli/stdin@0.3's read-via-stream. It issues one async
// stream.read of 64 bytes at 0x8000, which is BLOCKED, joins the stream to a set, and returns WAIT. The host's
// producer copies the bytes in on a goroutine of its own and makes the read ready. The callback, entered with
// STREAM_READ, compares each byte it was given with the pattern. It returns task.return(mismatches << 16 |
// progress), so a full, current payload reads 64.
//
// **The memory is `(memory 1 1)`**, its maximum equal to its initial size, so it is on the Go heap. Under `-race`
// the detector then sees the producer's write and the guest's read of the same bytes, which it cannot for a memory
// on an address-space reservation (the Makefile's race gate, #979).
const payloadVisibleComponent = `(component
  (type $types-t (instance
    (type $ec (enum "io" "illegal-byte-sequence" "pipe"))
    (export "error-code" (type (eq $ec)))))
  (import "wasi:cli/types@0.3.0" (instance $types (type $types-t)))
  (alias export $types "error-code" (type $error-code))
  (type $stdin-t (instance
    (alias outer 1 $error-code (type $ec))
    (export "error-code" (type $ec2 (eq $ec)))
    (type $s (stream u8))
    (type $r (result (error $ec2)))
    (type $f (future $r))
    (type $t (tuple $s $f))
    (export "read-via-stream" (func (result $t)))))
  (import "wasi:cli/stdin@0.3.0" (instance $stdin (type $stdin-t)))
  (alias export $stdin "read-via-stream" (func $rvs))
  (core module $mm (memory (export "m") 1 1))
  (core instance $mi (instantiate $mm))
  (alias core export $mi "m" (core memory $m))
  (type $bytes (stream u8))
  (core func $rvs-low (canon lower (func $rvs) (memory $m)))
  (core func $sread (canon stream.read $bytes async (memory $m)))
  (core func $wsnew (canon waitable-set.new))
  (core func $wsjoin (canon waitable.join))
  (core func $ret (canon task.return (result u32)))
  (core module $gm
    (import "" "m" (memory 1 1))
    (import "" "rvs" (func $rvs (param i32)))
    (import "" "sread" (func $sread (param i32 i32 i32) (result i32)))
    (import "" "wsnew" (func $wsnew (result i32)))
    (import "" "wsjoin" (func $wsjoin (param i32 i32)))
    (import "" "ret" (func $ret (param i32)))
    ;; read-via-stream's two handles land at 0 (the stream) and 4 (the future).
    (func (export "run") (result i32) (local $set i32)
      (call $rvs (i32.const 0))
      ;; BLOCKED is -1: the host's Read has not delivered yet.
      (if (i32.ne (call $sread (i32.load (i32.const 0)) (i32.const 0x8000) (i32.const 64)) (i32.const -1))
        (then unreachable))
      (local.set $set (call $wsnew))
      (call $wsjoin (i32.load (i32.const 0)) (local.get $set))
      (i32.or (i32.const 2) (i32.shl (local.get $set) (i32.const 4)))) ;; WAIT on the set
    ;; The event's payload is progress << 4 | the copy result; COMPLETED is 0.
    (func (export "cb") (param $code i32) (param i32) (param $payload i32) (result i32)
      (local $n i32) (local $i i32) (local $bad i32)
      (if (i32.ne (local.get $code) (i32.const 2)) (then unreachable)) ;; STREAM_READ
      (local.set $n (i32.shr_u (local.get $payload) (i32.const 4)))
      (block $done
        (loop $each
          (br_if $done (i32.ge_u (local.get $i) (local.get $n)))
          (if (i32.ne (i32.load8_u (i32.add (i32.const 0x8000) (local.get $i)))
                      (i32.and (i32.add (i32.mul (local.get $i) (i32.const 7)) (i32.const 3)) (i32.const 0xff)))
            (then (local.set $bad (i32.add (local.get $bad) (i32.const 1)))))
          (local.set $i (i32.add (local.get $i) (i32.const 1)))
          (br $each)))
      (call $ret (i32.or (i32.shl (local.get $bad) (i32.const 16)) (local.get $n)))
      (i32.const 0)) ;; EXIT
  )
  (core instance $gi (instantiate $gm (with "" (instance
    (export "m" (memory $m)) (export "rvs" (func $rvs-low)) (export "sread" (func $sread))
    (export "wsnew" (func $wsnew)) (export "wsjoin" (func $wsjoin)) (export "ret" (func $ret))))))
  (func (export "run") async (result u32) (canon lift (core func $gi "run") async (callback (func $gi "cb"))))
)`

// TestComponentAReadyPayloadIsVisibleToTheGuestThatTakesItsEvent is contract §6 R-3 on the default path (X1d,
// #1614): *"a future reported ready MUST have its payload's writes visible to the polling agent without further
// synchronization."* The payload is stdin's, which the host's producer copies into the guest's pending read on a
// goroutine of its own, under the run slot. The guest takes the read's event in its callback, on the lift's
// goroutine, and checks every byte with plain loads. All 64 are current, and under `-race` (CI's race gate runs
// this package) the detector reports nothing, because the memory is heap-backed.
//
// The internal twin is TestBMM1AsyncWakeIsAnAcquireEdgeOverTheAddressSpace (the §4 battery), which records why
// the edge is structural: the wake that delivers the event is itself the ordering edge.
//
// **R-4's #1334 append is vacuous on the default path, and this is where that is recorded.** Its subject is
// *"where an instance's agents run in parallel (§2 T-1 inside a component)"*. With `gate:cm-shared-memory` off, the
// default, a component cannot start a second agent: the spawn door is refused at its lower (internal/component's
// spawnDoorStep, ADR 0129). So no default-path instance has agents running in parallel to share its table. With
// the gate on, the append is witnessed by TestComponentAnEventOnOneAgentCarriesThePayloadAnotherAgentWrote.
//
// **The copy is on another goroutine, read rather than assumed:** a stack printed in copyIntoLocked during this
// test showed it under `streamProducer.read`, on the goroutine `startReadLocked` creates, not on the guest's.
//
// NEUTER THIS by making the producer's copy land after the read is reported ready: in internal/component's
// copyIntoLocked, return the count at once and write the bytes from another goroutine after a delay. Run: the guest
// read 64 bytes, all 64 of them not the payload's.
func TestComponentAReadyPayloadIsVisibleToTheGuestThatTakesItsEvent(t *testing.T) {
	wasm, err := text.EncodeComponent([]byte(payloadVisibleComponent))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	payload := make([]byte, payloadSize)
	for i := range payload {
		payload[i] = payloadByte(i)
	}
	const runs = 20
	for i := range runs {
		comp, err := ComponentConfig{Stdin: bytes.NewReader(payload)}.LoadComponent(wasm)
		if err != nil {
			t.Fatalf("LoadComponent: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		res, err := comp.Call(ctx, "run")
		cancel()
		_ = comp.Close()
		v, ok := firstU32(res)
		if err != nil || !ok {
			t.Fatalf("run %d: %v, %v; want one u32", i, res, err)
		}
		if bad, n := v>>16, v&0xffff; bad != 0 || n != payloadSize {
			t.Fatalf("run %d: the guest read %d byte(s), %d of them not the payload's; want %d current bytes. "+
				"A ready read's payload must be visible to the guest that takes its event (R-3)", i, n, bad, payloadSize)
		}
	}
}
