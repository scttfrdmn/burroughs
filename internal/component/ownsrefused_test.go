package component

import (
	"errors"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// TestAnOwnResultWithNoTableTrapsWhereTheModelsLiftWould is ownsRefused's witness (#1763). An embedder's call of a
// sync export whose result is an own has no table to move it into, so the own is refused by name. Before that, the
// handle is read with def:lift_own's four traps, as the model's lift reads it before anything is handed on. A handle
// that passes is refused and left where it was. The lane's resources/handle-table.wast:324 is the wrong type's row
// against the suite; this reads the other three traps and the refusal.
//
// NEUTER, run: skip the switch in ownsRefused, and the four trapping rows read the refusal, not a trap.
func TestAnOwnResultWithNoTableTrapsWhereTheModelsLiftWould(t *testing.T) {
	r1 := &hostResource{rt: 1, name: "R1", guest: &guestResource{}}
	r2 := &hostResource{rt: 2, name: "R2", guest: &guestResource{}}
	types := map[uint32]*hostResource{1: r1, 2: r2}
	from := newHostTable()
	own := from.table.Add(r1.rt, 100, true)
	borrow := from.table.Add(r1.rt, 101, false)
	lent := from.table.Add(r1.rt, 102, true)
	if _, err := from.table.LiftBorrow(lent, r1.rt); err != nil {
		t.Fatalf("lending handle %d: %v", lent, err)
	}
	lift := ownsRefused(from, func(i uint32) *hostResource { return types[i] })

	for _, row := range []struct {
		name string
		rt   int
		idx  int
		trap string // empty for the refusal
	}{
		{"an own of the result's type", r1.rt, own, ""},
		{"an own of another resource type", r2.rt, own, "used with the wrong type"},
		{"an index the table does not hold", r1.rt, 9, "unknown handle index 9"},
		{"a borrow", r1.rt, borrow, "is a borrow, not an own"},
		{"an own lent to a call in progress", r1.rt, lent, "is lent to a call in progress"},
	} {
		_, err := lift(canon.Type{Kind: canon.KindOwn, RT: row.rt}, int32(row.idx)) //nolint:gosec // a small test index
		var trap *interp.Trap
		switch {
		case row.trap == "" && (!errors.Is(err, ErrUnsupportedForm) || errors.As(err, &trap)):
			t.Errorf("%s: %v; want the own refused by name, not a trap", row.name, err)
		case row.trap != "" && (!errors.As(err, &trap) || !strings.Contains(trap.Reason, row.trap)):
			t.Errorf("%s: %v; want a trap naming %q", row.name, err, row.trap)
		}
	}
	if h, err := from.table.Get(own); err != nil || h.Rep() != 100 || !h.Own() {
		t.Errorf("the refused own's handle %d: %+v, %v; want it left in the table, rep 100", own, h, err)
	}
}
