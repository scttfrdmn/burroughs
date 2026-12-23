// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// countingCloser counts its Close calls.
type countingCloser struct{ closes atomic.Int32 }

func (c *countingCloser) Close() error {
	c.closes.Add(1)
	return nil
}

// TestCloseAllLeavesAGuestOwnAndClosesTheHostObjectBesideIt is closeAll's guest rule (ADR 0188). A guest-defined type's
// own carries the guest's rep, which can equal a host own's rep in the same table: here both are 1. The guest's own is
// at the lower index, so a teardown that treated it as a host own would delete `objs[1]` first, and the host own's
// destructor would then run over nothing.
//
// NEUTER, run: drop `r.types[h.RT()] != nil` from closeAll's test, and the host object is closed 0 times.
func TestCloseAllLeavesAGuestOwnAndClosesTheHostObjectBesideIt(t *testing.T) {
	r := newHostResources()
	guest := &hostResource{rt: int(hostResourceNext.Add(1)), name: guestResourceName, guest: &guestResource{}}
	host := newHostResource("test:close/guest-beside::closer", nil)
	r.mu.Lock()
	gi, err := r.addGuestOwnLocked("test", guest, 1)
	r.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	obj := &countingCloser{}
	hi := r.mint(host, obj)
	if gi != 1 || hi != 2 {
		t.Fatalf("the guest own is at %d and the host own at %d; this row needs them at 1 and 2", gi, hi)
	}
	r.closeAll()
	if got := obj.closes.Load(); got != 1 {
		t.Errorf("closeAll closed the host object %d time(s), want 1", got)
	}
	r.mu.Lock()
	_, gerr := r.table.Get(int(gi))
	r.mu.Unlock()
	if gerr != nil {
		t.Errorf("closeAll removed the guest own: %v; its instance is closing, so no destructor of its runs, and it stays", gerr)
	}
}

// TestADropOfATypeResolvedToNoneTrapsOnADeadIndex is dropUnnamedFunc's witness, over drop-unresolved.wasm: a component
// whose resource type is an import the host answers with no type drops index 5, which its table does not hold. The
// reference's drop removes the handle first (def:canon_resource_drop:"h = inst.handles.remove(i)"), and def:Table.get
// traps on an index the table does not hold, so the drop traps whatever its operand names. No oracle can read this
// row: wasmtime instantiates a component only with every import supplied, and a type import supplied is a type.
//
// The component-model lane witnessed this arm until ADR 0188, through resources/handle-table.wast's drops of index 5,
// 0 and 0xffffffff, and a parent's drop of its child's index. Each of those types is a guest-defined one now, which
// guestDropFunc drops, so the arm had no witness left.
//
// NEUTER, run: return nil for every index in dropUnnamedFunc, and run() returns 1.
func TestADropOfATypeResolvedToNoneTrapsOnADeadIndex(t *testing.T) {
	res, err := runTypedStreamRow(t, readFixture(t, "drop-unresolved.wasm"), "run")
	if err == nil {
		t.Fatalf("run() = %s; the drop of index 5 must trap, since the instance's table holds no handle there", readingOf(res, nil))
	}
	if !strings.Contains(err.Error(), "unknown handle index 5") {
		t.Errorf("run() failed, but not as the drop's trap names it: %v", err)
	}
}

// TestADropRunsItsDestructorInTheDefiningInstance is choice (a)'s witness for a drop in the instance that defined the
// type (ADR 0188), over guest-resource.wasm, against wasmtime 49.0.3's committed reading. The lane's destructor rows
// each drop in another instance than the definer's. Here the export holds its instance's run slot when it drops, so the
// destructor's sync call must re-enter that slot through the dropping Thread's chain rather than wait on it.
//
// NEUTER, run: call the destructor under context.Background() rather than callerChainContext, and self-drop() does
// not return within 10s.
func TestADropRunsItsDestructorInTheDefiningInstance(t *testing.T) {
	_, want := typedStreamRows(t, "guest-resource")
	b := readFixture(t, "guest-resource.wasm")
	for range 3 {
		res, err := runTypedStreamRow(t, b, "self-drop")
		if got := readingOf(res, err); got != want["self-drop"] {
			t.Errorf("self-drop() = %s; wasmtime 49.0.3 reads %s", got, want["self-drop"])
		}
	}
}

// TestALentBorrowIsCheckedAtTheCalleesReturn is the borrow arm's witness (ADR 0188), over guest-borrow.wasm, against
// wasmtime 49.0.3's committed reading. The lane's borrow rows each lend to the instance that defined the type, which
// receives the rep and holds no handle. Here the callee did not define it, so it receives a borrow handle, counted in its
// call's scope: `release` drops it, and the caller's own is dropped after the lends end, and `keep` returns holding it.
//
// NEUTER, run: skip `lends.returned()` in bindCrossComponent's sync arm, and keep() returns 1. Skip `lends.release()`,
// and release() traps at the caller's drop, its handle still lent. Skip a borrow handle's EndBorrow in guestDropFunc,
// and release() traps as keep() does.
func TestALentBorrowIsCheckedAtTheCalleesReturn(t *testing.T) {
	_, want := typedStreamRows(t, "guest-borrow")
	b := readFixture(t, "guest-borrow.wasm")
	for range 3 {
		res, err := runTypedStreamRow(t, b, "release")
		if got := readingOf(res, err); got != want["release"] {
			t.Errorf("release() = %s; wasmtime 49.0.3 reads %s", got, want["release"])
		}
		res, err = runTypedStreamRow(t, b, "keep")
		text := strings.TrimPrefix(want["keep"], "trap: ")
		var trap *interp.Trap
		if !errors.As(err, &trap) || !strings.Contains(trap.Reason, text) {
			t.Errorf("keep() = %s; wasmtime 49.0.3 traps %q", readingOf(res, err), text)
		}
	}
}

// TestAnAsyncCallsLendEndsWhereItsResolutionIsDelivered is ADR 0198's point 4 witness, over guest-borrow-async.wasm,
// against wasmtime 49.0.3's committed reading and, on `undelivered`, the pin's. The lane's rows lend to an async lift and
// never drop the lender's own after the call, so none of them reads where its lend ends. Here the caller drops it after
// each of four delivery points, which is admitted, and while the call is in flight, and after the resolution but before
// its delivery, which both trap. `cancel-keep` is task.cancel's count of the borrows it holds.
//
// NEUTER, run (2026-12-23, darwin/arm64): skip `st.lends.release()` in deliverLocked, and inline(), event() and sync()
// trap at the caller's drop, "handle index 1 is lent to a call in progress". Release the lends in taskReturn instead,
// at the resolution, which is wasmtime's point, and undelivered() reads wasmtime's 0.
func TestAnAsyncCallsLendEndsWhereItsResolutionIsDelivered(t *testing.T) {
	order, want := typedStreamRows(t, "guest-borrow-async")
	b := readFixture(t, "guest-borrow-async.wasm")
	// wasmtime's text for a drop of a lent handle, and this engine's, which names the rule.
	needles := map[string]string{"cannot remove owned resource while borrowed": "is lent to a call in progress"}
	for range 3 {
		for _, row := range order {
			res, err := runTypedStreamRow(t, b, row)
			if text, isTrap := strings.CutPrefix(want[row], "trap: "); isTrap {
				needle := text
				if n, ok := needles[text]; ok {
					needle = n
				}
				var trap *interp.Trap
				if !errors.As(err, &trap) || !strings.Contains(trap.Reason, needle) {
					t.Errorf("%s() = %s; the reading traps %q", row, readingOf(res, err), text)
				}
				continue
			}
			if got := readingOf(res, err); got != want[row] {
				t.Errorf("%s() = %s; the reading is %s", row, got, want[row])
			}
		}
	}
}

// TestAYieldGivesItsCalleesWaitingSegmentATurn is #1872's witness: a caller that yields until its callee's callback has
// resolved the call gets there on one P. The callee is a callback lift in another instance, past its first suspension,
// so its next segment waits on the caller's fence as a reader (F1), and the yield lets it in before re-taking the slot
// (`giveReaderTurn`). It runs guest-borrow-async's `undelivered` 30 times at GOMAXPROCS 1 and asserts the pin's trap,
// the caller's drop after the resolution and before its delivery. The row answers 0x200 (512) at its spin's hang guard
// of 2^22 yields, and 0x100 plus the lower's answer where the lower did not answer STARTED.
//
// Not parallel: GOMAXPROCS is the process's, and it is restored before any parallel test resumes.
//
// NEUTER, run (2026-12-23, darwin/arm64): read `readers` as 0 in threadYield, so the yield gives no reader its turn, and
// this fails at "undelivered() = 512", the guard, in 3 of 3 runs. Before the repair the existing lend witness read 512
// in 11 of 30 runs at `-test.cpu 1`, and passed 40 of 40 at the default.
func TestAYieldGivesItsCalleesWaitingSegmentATurn(t *testing.T) {
	_, want := typedStreamRows(t, "guest-borrow-async")
	b := readFixture(t, "guest-borrow-async.wasm")
	text := strings.TrimPrefix(want["undelivered"], "trap: ")
	if text == want["undelivered"] {
		t.Fatalf("the reading's undelivered row is %q, not a trap", want["undelivered"])
	}
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	for i := range 30 {
		res, err := runTypedStreamRow(t, b, "undelivered")
		var trap *interp.Trap
		if !errors.As(err, &trap) || !strings.Contains(trap.Reason, "is lent to a call in progress") {
			t.Fatalf("run %d at GOMAXPROCS 1: undelivered() = %s; the pin traps %q", i, readingOf(res, err), text)
		}
	}
}
