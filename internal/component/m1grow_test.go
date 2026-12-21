// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"strings"
	"testing"
)

// m1MinPages is the minimum both p3multim builds declare for their memory, `88 65536 shared` and `88`
// (forkp3/PROVENANCE). The witness checks it, so that a reading of some other core instance's memory fails rather
// than passing on another memory's growth.
const m1MinPages = 88

// TestM1GrowsInPlaceOnBothWasip3Profiles is the witness for contract §8 M-1 on both `wasip3` profiles (W8 of the
// v0.24.0 plan, #1811; the census's rows `M-1 single` and `M-1 threaded`, ADR 0191). M-1 asks that `memory.grow` be
// amortized O(pages touched): address space reserved up front, committed on grow, with no full-copy growth path. Every
// Go program on wasm calls `memory.grow` from its allocator.
//
// Each profile runs a fork-built `wasip3` Go program, a build of p3multim.go.txt, through runC3InProcess. That is
// InstantiateWithHost and CallRun, the two calls `Component.Run` makes (component.go), so the test can hold the core
// instance. The output's oracle is stock Go's. runC3InProcess requires the stdout after READY to equal
// p3multim.reading's, which arm N took from stock Go natively, and every /work answer to equal the chain this file
// recomputes. cmd/burroughs' TestC3BurroughsRunMatchesTheHostReading runs the same two builds through `burroughs run`
// against the same reading.
//
// **The place-read is `interp.Instance.MemoryGrowth` on the guest's own memory**, read after run has returned. Each
// profile's memory must:
//   - be a mapped reservation (ADR 0076), M-1's primitive;
//   - have grown above its declared minimum of 88 pages;
//   - have grown in place at least once, and never by relocation, which copies the whole memory.
//
// The profiles differ in what the output can show:
//
//   - **single:** p3multim-1m.wasm, the stock-shaped build with no spawn door and an unshared memory, on defaults. A
//     relocating grow gives this program the same output, so only the place-read shows M-1 was met. No spawned agent
//     exists, so none grew the memory.
//
//   - **threaded:** p3multim.wasm, the burroughsspawnp3 build, with `gate:cm-shared-memory` opted in. At least one
//     grow must have taken the in-place arm while another agent was inside a call (`InPlaceBesideASibling`). There a
//     relocation would strand the other agents on the old image, so ADR 0073 refuses it and the guest cannot go on.
//     In-place growth is what the output depends on.
//
//     **Which agent makes the grow is not asserted** (grave #1835). This arm required a spawned agent's grow until
//     CI's ubuntu job read `InPlace:12 InPlaceOnASpawnedAgent:0`: the guest's allocator decides which goroutine,
//     and so which agent, calls `memory.grow`. Locally, 3 to 8 of each run's grows were a spawned agent's.
//
//   - **threaded, gate off:** p3multim.wasm refused before any guest code runs, naming the gate.
//
// NEUTER, run (2026-12-21, darwin/arm64): `grow`'s two capacity arms disabled (`case false && n <= uint64(cap(cur))`
// and `case false && m.noMove`), so every grow takes the relocating arm. **The single profile still exits 0 with
// p3multim.reading's stdout**, and fails on the place-read alone: `InPlace:0 … Relocated:10`, "no grow took the in-place
// arm" and "10 grow(s) relocated the guest's memory". The threaded profile never prints READY: a spawned agent's grow is
// refused under ADR 0073, and the guest dies with "fatal error: out of memory".
// NEUTER, run: `allocate`'s reservation skipped (`if false && reserve <= math.MaxInt`), so every memory takes ADR
// 0076's fallback. The single profile fails on `Mapped:false`, "not a reservation", with all 10 grows relocated. The
// threaded profile's fallback capacity is too small for its heap, so a grow is refused past it and the guest dies with
// "fatal error: out of memory" before READY.
func TestM1GrowsInPlaceOnBothWasip3Profiles(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	for _, c := range []struct {
		profile, name, gate string
	}{
		{"single", "p3multim-1m", ""},
		{"threaded", "p3multim", "1"},
	} {
		t.Run(c.profile, func(t *testing.T) {
			t.Setenv(cmSharedMemoryGateEnv, c.gate)
			r := runC3InProcess(t, c.name)
			g, ok := r.core.MemoryGrowth(0)
			if !ok {
				t.Fatalf("M-1 %s: the core instance has no memory 0", c.profile)
			}
			t.Logf("M-1 %s: %s memory 0: %+v", c.profile, c.name, g)
			if g.MinPages != m1MinPages {
				t.Fatalf("M-1 %s: memory 0 declares a minimum of %d pages, want %d: this is not the guest's memory",
					c.profile, g.MinPages, m1MinPages)
			}
			if !g.Mapped {
				t.Errorf("M-1 %s: the guest's memory is not a reservation: it took the allocator's fallback", c.profile)
			}
			if g.Pages <= g.MinPages {
				t.Errorf("M-1 %s: the guest's memory is %d pages, its declared minimum: it never grew, so nothing "+
					"here was asked of grow", c.profile, g.Pages)
			}
			if g.InPlace == 0 {
				t.Errorf("M-1 %s: no grow took the in-place arm", c.profile)
			}
			if g.Relocated != 0 {
				t.Errorf("M-1 %s: %d grow(s) relocated the guest's memory, a full copy M-1 forbids", c.profile,
					g.Relocated)
			}
			switch c.profile {
			case "single":
				if g.InPlaceOnASpawnedAgent != 0 || g.InPlaceBesideASibling != 0 {
					t.Errorf("M-1 single: %d grow(s) counted on a spawned agent and %d beside a sibling, in a build "+
						"with no spawn door", g.InPlaceOnASpawnedAgent, g.InPlaceBesideASibling)
				}
			case "threaded":
				if g.InPlaceBesideASibling == 0 {
					t.Errorf("M-1 threaded: no grow took the in-place arm while a sibling agent could hold the image")
				}
			}
		})
	}
	t.Run("threaded, gate off", func(t *testing.T) {
		t.Setenv(cmSharedMemoryGateEnv, "")
		in, err := InstantiateWithHost(readForkP3(t, "p3multim"), NewHost(nil, nil, nil))
		if err == nil {
			in.Close()
			t.Fatal("p3multim instantiated with gate:cm-shared-memory off")
		}
		if !strings.Contains(err.Error(), "gate:cm-shared-memory") {
			t.Errorf("the refusal does not name gate:cm-shared-memory: %v", err)
		}
	})
}
