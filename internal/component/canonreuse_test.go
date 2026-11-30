// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// ADR 0144's component witnesses: a type a host's WIT or an export's signature fixes is built once and read by every
// call after, `task.return` lifts by the type it was bound with, and a served response's body buffer is not made per
// response. The interp half (a warm canon call allocates no caller and no lent arguments) is
// internal/interp/canoncaller_test.go's.

// TestAWarmHostCallBuildsNoCanonType is ADR 0144's allocation witness for canon types: after its first read, each type
// a request reads, its layout, its element descriptors and an export signature's facts allocate nothing, and the
// trailers lift that read them on every request allocates only the bytes it copies out of guest memory.
//
// On main the same reads built every type at each call, and the trailers lift laid out error-code and the option of
// trailers on every call.
//
// NEUTERS, run (2026-11-30, darwin/arm64): have httpErrorCodeType build its type on each read, and its row reads 17.
// Make httpTypes build the whole set on every read (a plain function in place of sync.OnceValue), and every row but the
// signature facts' fails, at 524, and the trailers lift's at 525. Resolve a compFunc's facts on every read (sigTypes
// calling resolveSigFacts directly), and its row reads 3.
func TestAWarmHostCallBuildsNoCanonType(t *testing.T) {
	fn := &compFunc{sig: &FuncType{
		Params: []NamedVal{{Name: "body", Type: ValType{Kind: VList, Elem: &ValType{Kind: VU8}}}},
		Result: &ValType{Kind: VRecord, Fields: []NamedVal{{Name: "n", Type: ValType{Kind: VU32}}}},
	}}
	cc, err := interp.NewCanonCallerForTest(1)
	if err != nil {
		t.Fatal(err)
	}
	// A trailers value of `ok(none)` at 0: both discriminants zero, which a fresh memory already is.
	liftNone := func() {
		label, f, lerr := liftTrailersValue(cc, nil, 0)
		if lerr != nil || label != "" || f != nil {
			t.Fatalf("lifting ok(none) answered %q, %v, %v", label, f, lerr)
		}
	}
	for _, row := range []struct {
		name string
		read func()
		max  float64
	}{
		{"error-code", func() { _ = httpErrorCodeType() }, 0},
		{"error-code, shared", func() { _ = httpErrorCodeTypeShared() }, 0},
		{"header-error", func() { _ = headerErrorType() }, 0},
		{"request-options-error", func() { _ = requestOptionsErrorType() }, 0},
		{"method", func() { _ = httpMethodType() }, 0},
		{"scheme", func() { _ = httpSchemeType() }, 0},
		{"the trailers payload", func() { _ = trailersPayloadType() }, 0},
		{"the transmission payload", func() { _ = transmitPayloadType() }, 0},
		{"the trailers element", func() { _ = trailersPayloadElem() }, 0},
		{"the transmission element", func() { _ = transmitPayloadElem() }, 0},
		{"an export signature's facts", func() { _ = fn.sigTypes() }, 0},
		// The one allocation is Caller.Read's copy of the value's bytes.
		{"the trailers lift", liftNone, 1},
	} {
		row.read()
		// 100 runs, because AllocsPerRun divides in integers and counts every goroutine's allocations: fewer than 100
		// a goroutine left by an earlier test makes during the measurement cannot move a row by one.
		if n := testing.AllocsPerRun(100, row.read); n > row.max {
			t.Errorf("%s: a warm read allocated %v objects, want at most %v (ADR 0144)", row.name, n, row.max)
		}
	}
	if facts := fn.sigTypes(); facts.unmodeled || facts.resultErr != nil || facts.result.Kind != canon.KindRecord {
		t.Errorf("the signature's facts are %+v, want a carryable signature and a record result", *facts)
	}
}

// TestTaskReturnLiftsByTheTypeItWasBoundWith is the bind-time half of ADR 0144: `taskReturn` resolves the declared
// result's codec type when it is bound, and every call lifts by that type. The witness changes the declaration after
// the bind, to a type whose flat form is two words, and calls with the one word a u32 is.
//
// NEUTER, run (2026-11-30, darwin/arm64): resolve the type inside the closure again, and the call traps "task.return for
// a string value has 1 flat value(s) left, want 2".
func TestTaskReturnLiftsByTheTypeItWasBoundWith(t *testing.T) {
	vt := ValType{Kind: VU32}
	h := newAsyncHandles()
	task := &liftTask{}
	h.lift = task
	ret := taskReturn(h, &vt, nil, nil)
	vt = ValType{Kind: VString}
	cc, err := interp.NewCanonCallerForTest(1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ret(cc, []interp.Value{interp.I32(42)}); err != nil {
		t.Fatalf("task.return of a u32 bound as one: %v", err)
	}
	if task.lifted == nil {
		t.Fatal("task.return lifted nothing")
	}
	if v, ok := task.lifted.U32(); !ok || v != 42 {
		t.Fatalf("task.return lifted %v, want the u32 42", *task.lifted)
	}
}

// TestAServedBodysBufferIsNotMadePerResponse is ADR 0144's witness for copyBody's buffer: copying a short body
// allocates, on average, far less than the 64 KiB buffer it made for every response on main.
//
// **The bound is half the buffer, and `-race` is why it is not lower.** Under the race detector `sync.Pool.Put` drops
// a quarter of what it is given, by design, so a quarter of the responses make a buffer: the first bound, a quarter of
// the buffer, failed under `-race` at 17209 bytes a response. A GC that empties the pool costs one buffer for that GC,
// not one for each response.
//
// NEUTER, run (2026-11-30, darwin/arm64): make the buffer for each response again (servedBodyBufs' neuter at its
// site), and a response reads 67859 bytes.
func TestAServedBodysBufferIsNotMadePerResponse(t *testing.T) {
	s := &HTTPServer{}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	serve := func() {
		w := httptest.NewRecorder()
		b := &httpReqBody{h: newAsyncHandles(), buf: []byte("hello"), closing: true, tSet: true}
		whole, label := s.copyBody(w, r, http.NewResponseController(w), b, -1)
		if !whole || label != "" || w.Body.String() != "hello" {
			t.Fatalf("copyBody answered %v %q and wrote %q, want the body whole", whole, label, w.Body.String())
		}
	}
	serve()
	const n = 200
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range n {
		serve()
	}
	runtime.ReadMemStats(&after)
	if per := (after.TotalAlloc - before.TotalAlloc) / n; per >= httpBodyBufCap/2 {
		t.Fatalf("a response's body copy allocated %d bytes on average, want under %d: its 64 KiB buffer is made "+
			"per response (ADR 0144)", per, httpBodyBufCap/2)
	}
}
