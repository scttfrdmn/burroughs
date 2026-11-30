// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
)

// runUDPFree instantiates fixture with the network granted and calls its run(), with a hang guard.
func runUDPFree(t *testing.T, fixture string) (uint32, error) {
	t.Helper()
	b, err := os.ReadFile("testdata/" + fixture)
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	h := NewHost(io.Discard, io.Discard, nil)
	h.InheritNetwork = true
	in, err := InstantiateWithHost(b, h)
	if err != nil {
		t.Fatalf("instantiate %s: %v", fixture, err)
	}
	defer in.Close()
	type out struct {
		res []canon.Value
		err error
	}
	done := make(chan out, 1)
	go func() { r, e := in.CallValues("run"); done <- out{r, e} }()
	select {
	case o := <-done:
		if o.err != nil {
			return 0, o.err
		}
		v, _ := o.res[0].U32()
		return v, nil
	case <-time.After(udpGuard): // a harness hang guard, not a measurement
		t.Fatalf("%s's run neither returned nor trapped within the %v hang guard", fixture, udpGuard)
		return 0, nil
	}
}

// TestAUDPReceiveInAFreeInstanceIsRefusedAtItsStore is #1417's witness, taken before any repair: udp.wat's
// queued-status sequence, a datagram sent and then received through the async lower, in two components alike but for
// their canonical memory's `shared`, with gate:cm-shared-memory on.
//
//   - **The control** (udp-free-unshared.wasm, not a free instance) reads wasmtime 49.0.3's majority value,
//     udp-free-unshared.reading's 0x01000100: the receive STARTED, ok, and its datagram stored.
//   - **The free instance** (udp-free.wasm, ADR 0130) traps at the receive's result store, by the name of ADR 0130's
//     §3 limit. The socket's reader resolves the receive on its own goroutine after the impl's window has closed
//     (#1414), so the store is applied off the agent's goroutine through `offAgentHeap`, and lowering the datagram's
//     `list<u8>` needs `cabi_realloc`, which it refuses. **This is the limit #1417 names, measured**: a single-agent
//     instance serves the same receive. The repair is not designed here. When one lands, this arm reads the control's
//     value instead.
//
// NEUTER, run: offAgentHeap.Realloc answering a fixed pointer (0x50000) rather than the refusal, which is no repair,
// since it runs no realloc, and the free arm fails: its receive is stored and run() reads 0x01000100, the control's
// value. So the refusal is the free instance's only obstacle on this path.
func TestAUDPReceiveInAFreeInstanceIsRefusedAtItsStore(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	t.Setenv(cmSharedMemoryGateEnv, "1")
	want := lineAfter(t, "testdata/udp-free-unshared.reading", "run(): ")
	t.Run("control", func(t *testing.T) {
		v, err := runUDPFree(t, "udp-free-unshared.wasm")
		if err != nil {
			t.Fatalf("run() = %v; want %s, wasmtime's reading", err, want)
		}
		if got := strconv.FormatUint(uint64(v), 10); got != want {
			t.Errorf("run() = %s (%#08x), want %s, wasmtime's reading", got, v, want)
		}
		requireNoSocketGoroutines(t)
	})
	t.Run("free", func(t *testing.T) {
		v, err := runUDPFree(t, "udp-free.wasm")
		if err == nil {
			t.Fatalf("run() = %#08x: the free instance's receive was stored, so #1417's limit no longer holds and this "+
				"arm should now assert the control's %s", v, want)
		}
		if !errors.Is(err, ErrUnsupportedForm) || !strings.Contains(err.Error(), "cabi_realloc") ||
			!strings.Contains(err.Error(), "ADR 0130") {
			t.Fatalf("run() failed, but not by ADR 0130's off-agent refusal: %v", err)
		}
		requireNoSocketGoroutines(t)
	})
}
