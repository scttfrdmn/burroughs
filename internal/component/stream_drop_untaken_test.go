// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// TestADropOfAPartlyCopiedWriteTraps is `streamDropWritable`'s COPYING rule (ADR 0187), over stream-drop-untaken.wasm,
// against wasmtime 49.0.3's reading: a writer whose parked write a reader has partly copied traps at its drop until it
// takes its event, and drops cleanly after. One instance holds both ends, so this is the order the lane's
// async/drop-stream.wast:160 reaches across two, once its end moves. Each row runs on a fresh instance, since a trap
// locks the store.
func TestADropOfAPartlyCopiedWriteTraps(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	b, err := os.ReadFile("testdata/stream-drop-untaken.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	order, want := typedStreamRows(t, "stream-drop-untaken")
	if len(order) != 2 {
		t.Fatalf("stream-drop-untaken.reading reads %v; want its untaken and taken rows", want)
	}
	for _, row := range order {
		in, err := Instantiate(b)
		if err != nil {
			t.Fatalf("instantiate: %v", err)
		}
		t.Cleanup(in.Close)
		type out struct {
			res []canon.Value
			err error
		}
		ch := make(chan out, 1)
		go func() { r, e := in.CallValues(row); ch <- out{r, e} }()
		var o out
		select {
		case o = <-ch:
		case <-time.After(10 * time.Second): // a harness hang guard, not a measurement
			t.Fatalf("%s() did not return within 10s; the oracle reads %s", row, want[row])
		}
		got := readingOf(o.res, o.err)
		if strings.HasPrefix(want[row], "trap") {
			var trap *interp.Trap
			if !errors.As(o.err, &trap) || !strings.Contains(trap.Reason, "mid-copy") {
				t.Errorf("%s() = %s; want the drop's COPYING trap (the oracle: %s)", row, got, want[row])
			}
			continue
		}
		if got != want[row] {
			t.Errorf("%s() = %s; the oracle reads %s", row, got, want[row])
		}
	}
}

// readingOf renders a call's outcome as a reading row does: the u32 result, or the error.
func readingOf(res []canon.Value, err error) string {
	if err != nil {
		return "error: " + err.Error()
	}
	if len(res) != 1 {
		return fmt.Sprintf("%d results", len(res))
	}
	u, ok := res[0].U32()
	if !ok {
		return fmt.Sprintf("a %s result", res[0].Type.Kind)
	}
	return strconv.FormatUint(uint64(u), 10)
}
