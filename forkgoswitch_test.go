// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package burroughs_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/scttfrdmn/burroughs"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// goswitchDir holds v0.20.0's release witness guest, built by the Phase 4 fork; its PROVENANCE describes it.
const goswitchDir = "internal/wasi/testdata/goswitch020"

// TestAForkBuiltGoProgramParksItsGoroutinesWithSwitchAcrossAgents is v0.20.0's release witness (C8, #1579; ADR 0167's
// *Witnesses*). `goswitch020.wasm` is K2's guest built under `burroughsspawn` and `burroughsswitch`, so each M is an
// agent and each goroutine parks through `switch`. It runs through the public `WASIP1Config.Run` with
// [burroughs.FeatureStackSwitching], and nothing else supplied. It must:
//   - **print stock Go's stdout,** byte for byte, against stock Go's native output from the same source at the same
//     argument (`stdout-4.txt`, `stdout-1.txt`);
//   - **switch across agents at `GOMAXPROCS=4`,** read as a place: the engine's count of switches to a continuation
//     another agent suspended (`interp.CountCrossAgentSwitches`, #1577) is above 0;
//   - **cross no agent on one agent:** `goswitch020-sw.wasm`, the same source under `burroughsswitch` alone, counts 0
//     at `GOMAXPROCS=1`. That build, and not the spawn build at 1, is the zero half, because under `burroughsspawn`
//     a GC cycle hands the one P between Ms (ADR 0167, *K2's reading*);
//   - **be refused without the Feature,** as [burroughs.ErrGated].
//
// **Under `-race` the one-agent row is not run**, and the reason is its subject. It is one agent executing guest code,
// so the engine's cross-agent paths, which `-race` is here to watch, are not on it. It costs 248 s under `-race`
// locally, against 85 s for the cross-agent row. CI sets BURROUGHS_NO_SKIP=1, so the row is not created rather than
// skipped, and it runs in every plain lane.
//
// **On the Go-allocator fallback (`burroughs_noreserve`) the cross-agent row is not created**, because its outcome
// there is #1494's named limit and its cost falsified a neighbour:
//   - **The outcome.** A shared memory cannot grow past 128 pages on the fallback, so the guest dies at exit 2, *"out of
//     memory: cannot allocate 524288-byte block"*, as C3's multi-M guest does. Reproduced on darwin with
//     `-tags burroughs_noreserve`, and read in the stderr of #1591's second Windows run.
//   - **The cost.** It fails in 4 s locally. On Windows' race job, the only CI lane that builds the fallback, four agents
//     ran for 284 s and 415 s before it did. On both of #1591's Windows runs,
//     `TestAnEventOnOneAgentCarriesThePayloadAnotherAgentWrote` timed out at its 60 s join with its agents runnable. It
//     passed on the three runs before the row existed.
//
// The row runs on every reservation-path lane, `-race` included.
//
// NEUTERS, run (2026-12-11, darwin/arm64), each with the same stdout as stock's, so each fails at its count:
//   - **the spawn-only build** (`burroughsspawn` alone, never committed; its sha256 is in PROVENANCE) in the
//     cross-agent row: it counts 0, so the count is a reading of `switch` and not of the agents alone;
//   - **the committed spawn build at `GOMAXPROCS=1`** in the one-agent row: it counts 16, 3 of 3 runs, which is K2's
//     figure, so the zero half can fail.
func TestAForkBuiltGoProgramParksItsGoroutinesWithSwitchAcrossAgents(t *testing.T) {
	read := func(t *testing.T, name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(goswitchDir, name))
		if err != nil {
			t.Fatalf("the committed fork-built witness is missing, so this test has no subject: %v", err)
		}
		return b
	}
	supplied := []burroughs.Feature{burroughs.FeatureStackSwitching}
	run := func(t *testing.T, wasm []byte, procs string) (stdout string, crossings uint64) {
		t.Helper()
		var out, errOut bytes.Buffer
		stop := interp.CountCrossAgentSwitches()
		code, err := burroughs.WASIP1Config{
			Args: []string{"goswitch020", procs}, Stdout: &out, Stderr: &errOut, Features: supplied,
		}.Run(wasm)
		crossings = stop()
		if err != nil || code != 0 {
			// The guest's stderr is the cause of a nonzero exit, such as a Go runtime fatal, so it is printed here: on
			// #1591's first Windows run the row failed at exit 2 with its stderr discarded, and the log held no cause.
			msg := errOut.String()
			if len(msg) > 2048 {
				msg = msg[:2048] + "…"
			}
			t.Fatalf("Run at GOMAXPROCS=%s = (%d, %v), want (0, nil)\nstdout: %s\nstderr: %s", procs, code, err,
				out.String(), msg)
		}
		return out.String(), crossings
	}

	if fallbackBuild {
		t.Log("the cross-agent row is not run on the Go-allocator fallback: its guest cannot grow its shared memory past " +
			"128 pages there (#1494), and its run starves its neighbours (see the doc comment)")
	} else {
		t.Run("across agents", func(t *testing.T) {
			got, n := run(t, read(t, "goswitch020.wasm"), "4")
			if want := string(read(t, "stdout-4.txt")); got != want {
				t.Fatalf("stdout\n%s\nwant stock Go's\n%s", got, want)
			}
			if n == 0 {
				t.Fatalf("0 switches to a continuation another agent suspended at GOMAXPROCS=4: no goroutine migrated " +
					"across agents through switch")
			}
			t.Logf("%d cross-agent switches at GOMAXPROCS=4", n)
		})
	}

	if raceBuild {
		t.Log("the one-agent row is not run under -race: one agent executes its guest code, so it is not on the " +
			"cross-agent paths -race watches (see the doc comment)")
	} else {
		t.Run("on one agent", func(t *testing.T) {
			got, n := run(t, read(t, "goswitch020-sw.wasm"), "1")
			if want := string(read(t, "stdout-1.txt")); got != want {
				t.Fatalf("stdout\n%s\nwant stock Go's\n%s", got, want)
			}
			if n != 0 {
				t.Fatalf("%d cross-agent switches from the burroughsswitch-only build on one agent, want 0", n)
			}
		})
	}

	t.Run("without the Feature", func(t *testing.T) {
		_, err := burroughs.WASIP1Config{
			Args: []string{"goswitch020", "4"}, Stdout: io.Discard, Stderr: io.Discard,
		}.Run(read(t, "goswitch020.wasm"))
		if !errors.Is(err, burroughs.ErrGated) {
			t.Fatalf("Run without FeatureStackSwitching = %v, want ErrGated", err)
		}
	})
}
