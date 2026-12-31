// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package wasi

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	bin "github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// Zero-page slots the clause-2 guest uses. `[0,4096)` is what `cmd/link/internal/ld/data.go`'s
// `wasmMinDataAddr` documents as *"never accessed in correct execution"*; the guest's counters live at
// `0x0F00..` (A, then B — THE DISCRIMINATOR), clear of the fork's trap marker (`0x10`), its `fd_write` byte
// count (`0x14`) and its gc phase mark (`0x18`). **The host no longer reads the counters** — the guest
// reports them through `burroughs.report` — so the addresses the host still needs are only these two.
const (
	c2AddrPhase = 0x0F08 // 1 = about to block in fd_read, 2 = returned from it
	c2AddrSink  = 0x14   // the fork's fd_write byte count, asserted 0 so the overlap below is checked
)

// c2Hold is how long the host keeps the guest's `fd_read` in flight. The registered reading asks whether
// sibling B advances "during the 400 ms hold", so the number is the registration's, not a tuning knob.
// Since the guest reports its own counters, the measured interval runs from its report before the read to
// its report after: wider than the hold in the present arm, where `main` regains a P only after the
// spinners finish, and the same question (`testdata/clause2/PROVENANCE`).
const c2Hold = 400 * time.Millisecond

// c2Reading is one arm's registered outcome, from phase4/clause2-recon.md's discriminating pair:
//
//	with the notification    sibling B advanced, 10 of 10
//	without it (stubbed)     0 -> 0, delta 0, every run, n=3
type c2Reading struct {
	name    string
	file    string
	n       int
	wantAdv bool
	why     string
}

// TestClause2BlockedGoroutinesPIsHandedOff is Phase 4 **clause 2**'s witness, reconstructed and committed.
//
// # Why this file exists at all
//
// Clause 2's original harness was a scratch test that was never committed, so the gate *"re-run clauses
// 1–3's witnesses"* could not be run: the witness was gone. That is the sibling of a lesson this campaign
// already paid for — **a repair in a disposable artifact dies with it, and so does a witness.** A witness
// that is not committed is not a witness.
//
// # What it shows
//
// A goroutine blocked in `fd_read` must not keep its P. Two **call-free** spinners race: with
// `GOMAXPROCS=2` the blocked goroutine holds one P and sibling A takes the other, so **sibling B can only
// run if the blocked goroutine's P is handed off**. Sibling A advances in both arms — that is observation
// 1, which never depended on the handoff — and **sibling B is the discriminator**.
//
// # The two arms are cross-binary, and that is stated rather than implied
//
// The negative arm is a *different binary*: the same guest source built against a fork whose
// `enterBlockingSyscall`/`exitBlockingSyscall` are stubbed to no-ops. It cannot be a build flag, because
// the mechanism is a build-tagged file pair keyed on `goexperiment.burroughsspawn` and dropping that
// experiment would remove the spawn door too — the arms would then differ in two variables.
//
// Verified **in the emitted artifact** rather than in the build command (standing property 13): the
// positive arm's `syscall.Read` body contains two calls to the mechanism and the negative arm's contains
// none. The provenance of both binaries is in `testdata/clause2/PROVENANCE`.
//
// # The resched pass is pinned OFF in both, and the reason is slice 5
//
// Slice 5 gave this target loop preemption, so a call-free spinner *can* yield its M. That would let one
// agent serve both siblings and the comparison would stop isolating the handoff. Both arms pin
// `-d=ssa/insert_resched_checks/off`, so the arms differ only by the mechanism.
func TestClause2BlockedGoroutinesPIsHandedOff(t *testing.T) {
	// **Fewer REPETITIONS under `-race`, and the figures are untouched.** The registered rate is 10/10 and
	// 0/3, and it is established un-raced. Under `-race` this pair costs 376s at full n, which alongside
	// `internal/spec`'s ~590s crowds the race job's 25-minute budget for the whole tree. The race
	// detector's job here is to find data races in the engine, not to re-establish a rate — and every run
	// still asserts sibling A advanced and sibling B's direction exactly.
	nPos, nNeg := 10, 3
	if raceSlowdown > 1 {
		// 1/1 rather than 3/1: CI's x86-64 runner is ~5x slower than the machine these numbers were first
		// taken on, measured when the package timed out at 25 minutes. One run per arm still asserts every
		// figure and still exercises the engine paths `-race` is here to watch.
		nPos, nNeg = 1, 1
	}
	readings := []c2Reading{{
		name: "mechanism_present", file: "c2_present.wasm", n: nPos, wantAdv: true,
		why: "the blocked goroutine's P is handed off, so sibling B gets one and advances",
	}, {
		name: "mechanism_absent", file: "c2_absent.wasm", n: nNeg, wantAdv: false,
		why: "no handoff, so there is no P for sibling B and its counter never moves",
	}}

	for _, r := range readings {
		t.Run(r.name, func(t *testing.T) {
			var advanced, ran int
			for i := range r.n {
				dA, dB, err := runClause2Arm(t, r.file)
				if err != nil {
					t.Fatalf("run %d: %v", i+1, err)
				}
				ran++
				// **Observation 1, asserted every run in BOTH arms.** If sibling A did not advance, the
				// guest never reached its own subject and sibling B's zero would be vacuous rather than
				// discriminating — the arm would "pass" the negative reading by not running at all.
				if dA == 0 {
					t.Errorf("run %d: sibling A did not advance; the blocking call did not overlap any "+
						"guest execution, so this run says nothing about the handoff", i+1)
				}
				if dB > 0 {
					advanced++
				}
				t.Logf("CLAUSE2 %s run=%d deltaA=%d deltaB=%d", r.name, i+1, dA, dB)
			}
			if ran != r.n {
				t.Fatalf("%d of %d runs executed", ran, r.n)
			}
			// The registered reading is a RATE, so it is asserted as one: all of them or none of them.
			switch {
			case r.wantAdv && advanced != r.n:
				t.Errorf("sibling B advanced in %d of %d runs, want %d of %d — %s",
					advanced, r.n, r.n, r.n, r.why)
			case !r.wantAdv && advanced != 0:
				t.Errorf("sibling B advanced in %d of %d runs, want 0 — %s", advanced, r.n, r.why)
			}
		})
	}
}

// runClause2Arm runs one guest once and returns sibling A's and sibling B's counter deltas across the
// host's hold of `fd_read`.
//
// **On the interpreter, in a tagged build too (ADR 0207, H3 of #1933).** The registered reading rests on an
// ordering the PROVENANCE states: sibling A must not finish its 8,000,000-iteration spin during the hold.
// The spin bound is compiled into the guest, and the guest compiles whole on the tier since H3, where A
// finishes inside the hold: deltaA read exactly 8000000 in the absent arm, 3 of 3, and B advanced on the P
// A freed, for a reason unrelated to the handoff. The witness's subject is the fork's runtime, judged at the
// interpreter's speed it was registered at, so the tier is off here, as #1923 turned it off for the tear
// controls. The tier reads BURROUGHS_COMPILER at each instantiation, and a default build ignores it.
// TestTheClause2GuestCompilesOnTheTier holds that the guest is in the tier's reach, so this is not a
// decline under another name.
func runClause2Arm(t *testing.T, file string) (deltaA, deltaB uint32, err error) {
	t.Helper()
	t.Setenv("BURROUGHS_COMPILER", "0")
	img, rerr := os.ReadFile(filepath.Join("testdata", "clause2", file))
	if rerr != nil {
		return 0, 0, fmt.Errorf("read guest: %w", rerr)
	}
	feats := GuestFeatures()
	// ADR 0088's occasion, one path over: a `burroughsspawn` guest has a shared memory and atomics, so
	// `gate:threads` IS load-bearing for it and `GuestFeatures()`'s default would refuse to decode it.
	feats.Threads = true

	var out strings.Builder
	cfg := Config{
		Wasm: img, Args: []string{"clause2"}, Stdin: strings.NewReader("x"),
		Stdout: &out, Stderr: &out, Features: &feats,
	}
	m, derr := decodeGuest(cfg)
	if derr != nil {
		return 0, 0, fmt.Errorf("decode: %w", derr)
	}
	h := newHost(cfg)
	if ferr := h.initFDs(nil); ferr != nil {
		return 0, 0, fmt.Errorf("initFDs: %w", ferr)
	}

	var mstartIdx uint32
	var found bool
	for i := range m.Exports {
		if m.Exports[i].Name == "mstart" && m.Exports[i].Kind == bin.ExternFunc {
			mstartIdx, found = m.Exports[i].Index, true
		}
	}
	if !found {
		return 0, 0, errNoMstart
	}
	// **The spawn import's type is DERIVED from the module, not written here.** Writing it is how this
	// session already lost time twice: a guessed arity links against nothing and the linker's refusal is
	// the only thing that says so. The guest declares `(i32) -> ()`; a future guest that declares
	// something else will still link.
	spawnFT, ok := clause2ImportType(m, "burroughs", "spawn")
	if !ok {
		return 0, 0, errNoSpawnImport
	}

	var in *interp.Instance
	var reads atomic.Int32
	var sinkBytes atomic.Uint32
	// The guest's two reports bracketing the held read: [phase-1][a, b]. See `burroughs.report` below.
	var reported [2][2]atomic.Uint32
	var reports atomic.Int32
	hostImports := h.imports()

	imp := func(mod, name string) (interp.Extern, bool) {
		if mod == "burroughs" && name == "report" {
			// **The guest reports its counters; the host no longer reads them** (the race-classification
			// slice). The host used to sample 0x0F00.. with `Caller.Read` across the hold while the spinners
			// wrote them, which is a host goroutine plain-reading words a guest agent is writing. ADR 0064's
			// #651 amendment makes `Caller` plain on purpose, so that was a race the detector was entitled to
			// report, and Windows, the one platform whose guest memory is on the Go heap (#979), reported it
			// on every run. Now `main` reads the counters itself, with aligned guest loads the engine makes
			// atomic (ADR 0054), and passes them here immediately before and after the held read.
			return interp.HostExtern(
				bin.FuncType{Params: []bin.ValType{bin.I32, bin.I32, bin.I32}},
				func(_ *interp.Caller, v []interp.Value) ([]interp.Value, error) {
					if phase := u32(v, 0); phase == 1 || phase == 2 {
						reported[phase-1][0].Store(u32(v, 1))
						reported[phase-1][1].Store(u32(v, 2))
						reports.Add(1)
					}
					return nil, nil
				}), true
		}
		if mod == "burroughs" && name == "spawn" {
			return interp.HostExtern(spawnFT,
				func(_ *interp.Caller, v []interp.Value) ([]interp.Value, error) {
					tid, e := in.Spawn(mstartIdx, v[0].Int32(), 0)
					if len(spawnFT.Results) == 0 {
						return nil, e
					}
					return []interp.Value{interp.I32(int32(tid))}, e
				}), true
		}
		if mod == module && name == "fd_read" {
			// **The hold is here; the measurement is the guest's two reports on either side of it.** The
			// sink count is still read here, after the hold: no sibling writes 0x14, so that read is not
			// the race the counter sampling was.
			return interp.HostExtern(
				bin.FuncType{
					Params:  []bin.ValType{bin.I32, bin.I32, bin.I32, bin.I32},
					Results: []bin.ValType{bin.I32},
				},
				func(c *interp.Caller, v []interp.Value) ([]interp.Value, error) {
					if reads.Add(1) != 1 {
						// Later reads report EOF: one hold per run keeps the interval unambiguous.
						return clause2SetNread(c, u32(v, 3), 0)
					}
					time.Sleep(c2Hold)
					sinkBytes.Store(clause2Load(c, c2AddrSink))
					return clause2SetNread(c, u32(v, 3), 0)
				}), true
		}
		return hostImports(mod, name)
	}

	var trap *interp.Trap
	in, trap, err = interp.InstantiateLinked(m, imp)
	if err != nil {
		return 0, 0, fmt.Errorf("link: %w", err)
	}
	if trap != nil {
		return 0, 0, fmt.Errorf("instantiate trapped: %w", trap)
	}
	defer func() { _ = in.Close() }()

	done := make(chan struct{})
	go func() { _, _ = in.Invoke("_start"); close(done) }()
	select {
	case <-done:
	case <-time.After(60 * time.Second * raceSlowdown):
		// The guest's spin bound is finite, so a hang here is an engine fault rather than the guest
		// running long — and the negative arm must terminate with a verdict (standing property 4).
		return 0, 0, errArmHung
	}

	if reads.Load() == 0 {
		return 0, 0, errNoRead
	}
	// **The zero-page overlap is CHECKED, not assumed.** `0x0F00..` sits inside the fork's `fd_write`
	// diagnostic sink (`0x20..0x0FFF`); it is safe only while that sink is unused, and `0x14` is the sink's
	// own byte count. A non-zero here means the guest wrote diagnostics and the counters may be its bytes.
	if n := sinkBytes.Load(); n != 0 {
		return 0, 0, fmt.Errorf("fd_write sink recorded %d bytes, so the counter slots may hold "+
			"diagnostic bytes rather than counters", n)
	}
	// Both reports must have arrived, or the deltas are against a zero the guest never said: a missing
	// report is an error, not "no progress", so it cannot manufacture the negative arm's zero.
	if n := reports.Load(); n != 2 {
		return 0, 0, fmt.Errorf("the guest made %d of its 2 counter reports, so there is no bracket to measure", n)
	}
	return reported[1][0].Load() - reported[0][0].Load(), reported[1][1].Load() - reported[0][1].Load(), nil
}

// clause2Load reads a little-endian u32 from guest memory, or 0 if it cannot be read — a failure to read
// is reported as no progress, which is the conservative direction for the positive arm and cannot manufacture
// the negative one.
func clause2Load(c *interp.Caller, addr uint64) uint32 {
	b, err := c.Read(addr, 4)
	if err != nil || len(b) < 4 {
		return 0
	}
	return binary.LittleEndian.Uint32(b)
}

// clause2SetNread writes `n` to the guest's `nread` out-param and answers ESUCCESS.
func clause2SetNread(c *interp.Caller, ptr, n uint32) ([]interp.Value, error) {
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], n)
	// A failed write becomes an ERRNO, not a Go error: a Go error from a host function is a trap the guest
	// cannot catch, and a short write is something preview 1 spells in its own return value.
	if werr := c.Write(uint64(ptr), b[:]); werr != nil {
		//nolint:nilerr // the errno IS the channel here; returning werr would trap the guest instead
		return ret(errIO), nil
	}
	return ret(errSuccess), nil
}

// Sentinel errors, so a run that proves nothing is distinguishable from one that proves the wrong thing.
var (
	errNoMstart = errors.New("guest exports no `mstart`, so it cannot spawn and the arm proves nothing")
	// **Not attributed to the engine**, which is what the first version of this sentence did. The guest's
	// own spin bound can hang the POSITIVE arm: with the resched pass off, a handed-off P leaves both Ps
	// held by unpreemptible spinners and `main` cannot return from `exitsyscall`. So a hang here is first a
	// question about the guest's bound and only then about the engine.
	errArmHung = errors.New("no return from Invoke within the bound — check the guest's spin bound before " +
		"the engine: an unpreemptible spinner can hold the P `main` needs back")
	errNoRead = errors.New("the guest never called fd_read, so no hold happened and both counters are vacuous")
)

// clause2ImportType answers a named function import's declared type, so a host stub's signature comes from
// the guest rather than from the harness author's memory.
func clause2ImportType(m *bin.Module, mod, name string) (bin.FuncType, bool) {
	for i := range m.Imports {
		im := &m.Imports[i]
		if im.Module == mod && im.Name == name && im.Kind == bin.ExternFunc {
			if int(im.Index) < len(m.Types) && m.Types[im.Index].Kind == bin.CompFunc {
				return m.Types[im.Index].Func, true
			}
		}
	}
	return bin.FuncType{}, false
}

var errNoSpawnImport = errors.New(`guest does not import "burroughs" "spawn", so the door is absent`)
