// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package wasi

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	bin "github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// The guest-side spawn door (#1122, v0.12.0; the chair's ruling of 2026-10-27, item 3). A module that imports
// `"burroughs" "spawn"` and exports `mstart` may start a new agent running `mstart(arg)`. This is contract §2 T-1's
// primitive made reachable from a guest. Its text is an append to T-1 that waits on Scott (#1122); the mechanism
// here is what that text would describe.
//
// It is the Phase 4 fork's binding: under `GOEXPERIMENT=burroughsspawn` the fork's `newosproc` calls the import, and
// `mstart` is the M's entry. The clause tests (`clause2_test.go`, `clause3_test.go`) built exactly this door inside
// their own harness. This is the same door on the public WASIP1 path, so a fork-built Go program runs with real
// threads with nothing supplied beyond the module.
const (
	spawnModule = "burroughs"
	spawnName   = "spawn"
	spawnEntry  = "mstart"
)

// errSpawnDuringInstantiation is what the door answers if a guest calls it before instantiation has returned an
// instance. That is a start function running before `_start`, which no Go guest has. The instance it would spawn on
// does not exist yet, so the call is refused rather than dereferencing nothing.
var errSpawnDuringInstantiation = errors.New(`wasi: "burroughs" "spawn" was called during instantiation, before the instance exists`)

// afterStartForTest, when set, is called with the run's instance once `_start` has returned, and before `Close`. It
// is the seam the end-to-end witness and the torture suite's helper read `PeakLiveAgents` and `PeakExecutingAgents`
// through. It is nil in every non-test build.
var afterStartForTest func(in *interp.Instance)

// beforeStartForTest, when set, is called with the run's instance just before `_start` is invoked. It is where a
// witness takes the instance it reads while the guest runs. The end-to-end witness and the torture suite's helper
// each sampled `ExecutingAgents` here until the exact marks replaced their samplers (#1448, #1458). It is nil in
// every non-test build.
var beforeStartForTest func(in *interp.Instance)

// spawnDoor is one run's door: the import's declared type, the entry function, the hooks every agent it starts
// carries, and the instance, set once instantiation returns.
//
// **The hooks are the only difference between [Run]'s door and [Start]'s** ([ADR 0156]). Run's carry
// `runDoorHooks`, whose Exit hook declares a guest-started thread's fault to end the run. Start's carry none, so the
// handle keeps [ADR 0071]'s answer: the fault is recorded, and the run goes on.
//
// [ADR 0071]: ../../docs/decisions/0071-t-5-is-live-only-membership-a-bounded-status-record-a-fault-in-two-channels-and-a-sentinel-panic-for-the-terminal-unwind.md
// [ADR 0156]: ../../docs/decisions/0156-wasip1config-run-ends-on-the-first-trap-of-a-thread-its-guest-started-by-a-declaration-its-own-spawn-door-makes-while-the-handle-keeps-adr-0071s-answer.md
type spawnDoor struct {
	ft    bin.FuncType
	entry uint32
	hooks interp.AgentHooks
	in    atomic.Pointer[interp.Instance]
}

// spawnDoorFor reports the module's spawn door, or nil if the module does not import one. A module that imports the
// door with the wrong type, or without exporting an `mstart` of type `(i32) -> ()` that the module defines, is
// refused at link, by name. Without that check the guest would fail later, at its first spawn, with nothing to say
// why.
//
// **An imported `mstart` is refused here too** ([#1482](https://github.com/scttfrdmn/burroughs/issues/1482)). A
// re-exported import can have the right type, as `proc_exit` or the door itself does. Every import of a preview-1
// run is a host function, and `interp` refuses a host function as a thread entry only at the spawn (ADR 0069), so
// such a module linked and failed at its first spawn, which is the late failure this check exists to prevent. The
// component door refuses a host `mstart` at link in the same words (`adoptSpawnDoors`).
//
// **Each refusal is a link failure by identity, not only by its text** (grave
// [#1475](https://github.com/scttfrdmn/burroughs/issues/1475)): it wraps [ErrLink] and `interp.ErrLinkFailed`, in
// `link.go`'s own form, so `WASIP1Config.Run` classifies it as `ErrUnlinkable`, as it does the engine's link
// refusals. Before, the four messages began `wasi: link:` and matched no sentinel, so the CLI exited 1 on a module
// it should have called refused.
func spawnDoorFor(m *bin.Module) (*spawnDoor, error) {
	var ft bin.FuncType
	imported := false
	importedFuncs := uint32(0)
	for i := range m.Imports {
		im := &m.Imports[i]
		if im.Kind != bin.ExternFunc {
			continue
		}
		importedFuncs++
		if im.Module == spawnModule && im.Name == spawnName {
			if int(im.Index) >= len(m.Types) || m.Types[im.Index].Kind != bin.CompFunc {
				return nil, fmt.Errorf(`%w: "burroughs" "spawn" is imported with a type that is not a function type (%w)`,
					ErrLink, interp.ErrLinkFailed)
			}
			ft, imported = m.Types[im.Index].Func, true
		}
	}
	if !imported {
		return nil, nil
	}
	i32 := []bin.ValType{bin.I32}
	if !sameVals(ft.Params, i32) || (len(ft.Results) != 0 && !sameVals(ft.Results, i32)) {
		return nil, fmt.Errorf(`%w: "burroughs" "spawn" must have type (i32) -> () or (i32) -> (i32), not %s (%w)`,
			ErrLink, sig(ft), interp.ErrLinkFailed)
	}
	for i := range m.Exports {
		ex := &m.Exports[i]
		if ex.Name != spawnEntry || ex.Kind != bin.ExternFunc {
			continue
		}
		et, ok := funcTypeOf(m, ex.Index, importedFuncs)
		if !ok || !sameVals(et.Params, i32) || len(et.Results) != 0 {
			return nil, fmt.Errorf("%w: the module imports \"burroughs\" \"spawn\", and its %q export must have "+
				"type (i32) -> (), not %s (%w)", ErrLink, spawnEntry, sig(et), interp.ErrLinkFailed)
		}
		if ex.Index < importedFuncs {
			return nil, fmt.Errorf("%w: the module imports \"burroughs\" \"spawn\", and its %q export is an imported "+
				"function, a host function here, which runs no guest body (contract §5, ADR 0069; #1482) (%w)",
				ErrLink, spawnEntry, interp.ErrLinkFailed)
		}
		return &spawnDoor{ft: ft, entry: ex.Index}, nil
	}
	return nil, fmt.Errorf("%w: the module imports \"burroughs\" \"spawn\" but exports no function %q, "+
		"so a spawned agent would have no entry (%w)", ErrLink, spawnEntry, interp.ErrLinkFailed)
}

// doorSpawnsForTest, when set, is called inside the door's host function with the run's instance and the spawn's
// argument, before the spawn. It is where a witness starts a stop round while the spawner is inside the door's
// blocked mark (ADR 0151). It is nil in every non-test build.
var doorSpawnsForTest func(in *interp.Instance, arg int32)

// extern is the door as a host function: spawn `mstart(arg)` on a new agent, and return its tid if the import
// declares a result.
//
// # Through `SpawnFromHost`, because this spawner is blocked in a host call
//
// The door runs inside `callHost`'s blocked mark, so a stop round can begin while the spawner is here, and
// `Spawn` refuses during one. The door returned that refusal as its error, which `callHost` turned into a host
// trap in the guest agent (#1476). `SpawnFromHost` waits the round out instead, which costs the round nothing:
// this spawner is already at a safepoint ([ADR 0151]).
//
// The new agent carries the door's hooks: [Run]'s declare a fault to end the run, and [Start]'s are empty.
//
// # `ErrClosed` is answered with a nil error, so the spawner ends as terminated rather than as a fault
//
// A `Close` during the wait (or before it) makes the spawn refuse with `ErrClosed`. By then `Close` has set the
// terminal marks of every live thread, this spawner's among them, so `callHost`'s poll on the way back into the
// guest ends it with `ErrTerminated`, which `Instance.Fault` does not report. Returned as this function's error,
// the refusal would take `callHost`'s trap branch, which does not poll, and the spawner would retire with a trap
// that `Fault` reports: a guest fault, told to an embedder that shut the guest down. The value returned is never
// pushed, and is well-typed anyway, with tid 0, which names no thread.
//
// The premise is that the spawner belongs to the closed world. It holds by construction: this door is served to one
// module, `in` is that run's only instance, and only its threads run the guest code that calls the import.
//
// [ADR 0151]: ../../docs/decisions/0151-a-spawn-made-from-inside-a-host-call-waits-out-a-stop-round-rather-than-refusing-because-its-spawner-is-already-at-a-safepoint-and-the-refusal-reached-the-guest-as-a-trap.md
func (d *spawnDoor) extern() interp.Extern {
	return interp.HostExtern(d.ft, func(c *interp.Caller, v []interp.Value) ([]interp.Value, error) {
		in := d.in.Load()
		if in == nil {
			return nil, errSpawnDuringInstantiation
		}
		if doorSpawnsForTest != nil {
			doorSpawnsForTest(in, v[0].Int32())
		}
		tid, err := in.SpawnFromHost(c, d.entry, v[0].Int32(), d.hooks)
		if errors.Is(err, interp.ErrClosed) {
			// NEUTER, run (2026-12-03, darwin/arm64): return the error here, and
			// TestACloseDuringAWaitingSpawnEndsTheSpawnerAsTerminated reads `Fault()` = "burroughs: a thread of this
			// instance ended in a trap: thread 2: host function trapped: instance is closed: …".
			return d.results(0), nil
		}
		if err != nil {
			return nil, err
		}
		return d.results(tid), nil
	})
}

// results is the door's answer: the tid, if the import declares a result, and nothing otherwise.
func (d *spawnDoor) results(tid interp.ThreadID) []interp.Value {
	if len(d.ft.Results) == 0 {
		return nil
	}
	return []interp.Value{interp.I32(int32(tid))}
}

// funcTypeOf is function index idx's type: imported functions occupy the first importedFuncs indices, and defined
// functions follow.
func funcTypeOf(m *bin.Module, idx, importedFuncs uint32) (bin.FuncType, bool) {
	var ti uint32
	switch {
	case idx < importedFuncs:
		n := uint32(0)
		for i := range m.Imports {
			if m.Imports[i].Kind != bin.ExternFunc {
				continue
			}
			if n == idx {
				ti = m.Imports[i].Index
				break
			}
			n++
		}
	case int(idx-importedFuncs) < len(m.Funcs):
		ti = m.Funcs[idx-importedFuncs].TypeIndex
	default:
		return bin.FuncType{}, false
	}
	if int(ti) >= len(m.Types) || m.Types[ti].Kind != bin.CompFunc {
		return bin.FuncType{}, false
	}
	return m.Types[ti].Func, true
}

// sig spells a function type the way the refusals name the wanted one, `(i32) -> ()`.
func sig(ft bin.FuncType) string {
	join := func(vs []bin.ValType) string {
		var b strings.Builder
		b.WriteByte('(')
		for i, v := range vs {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(v.String())
		}
		b.WriteByte(')')
		return b.String()
	}
	return join(ft.Params) + " -> " + join(ft.Results)
}

func sameVals(a, b []bin.ValType) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
