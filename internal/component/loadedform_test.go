// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"reflect"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
)

// ADR 0141's witnesses inside the package: instances walked from one loaded form share it, its core modules and its
// nested components' loaded forms, and own everything the walk creates; and nothing they do writes the loaded form.
// The root package's TestAComponentsInstancesShareItsLoadedFormAndNotItsState holds the same through the Component's
// own spawn.

// readFixture reads a committed fixture, failing the test when it is missing: a missing fixture is a row with no
// subject, never a pass.
func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("the committed fixture is missing, so this row has no subject: %v", err)
	}
	return b
}

// instanceState reads instance-state's three values through guest code: the memory word, the global and the table
// slot's function's result.
func instanceState(t *testing.T, in *Instantiated) [3]uint32 {
	t.Helper()
	var got [3]uint32
	for i, name := range []string{"mem-word", "global", "table-slot"} {
		res, err := in.CallValues(name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(res) != 1 {
			t.Fatalf("%s returned %v, want one u32", name, res)
		}
		v, ok := res[0].U32()
		if !ok {
			t.Fatalf("%s returned %v, want a u32", name, res)
		}
		got[i] = v
	}
	return got
}

// freshState is what a fresh instance of instance-state reads, wasmtime 49.0.3's reading (testdata/instance-state.wat).
var freshState = [3]uint32{42, 7, 1}

// TestInstancesOfOneLoadedFormShareItAndOwnTheirState is ADR 0141's sharing and distinctness, held by place: two
// instances of one loaded instance-state share the loaded form, its nested component's loaded form and the very
// `*binary.Module` each core instance runs, while every part the walk creates is each one's own, and a write by guest
// code to one instance's memory, table and global is not visible in the other's, nor in a third made afterwards.
//
// NEUTER, run: `Load(w.c.NestedComponents[d.Item])` in walker.componentStep again, a load per walk, and the nested
// form and its core module are no longer shared: this fails at the nested identity, and at the nested core instance's
// module in both instances.
// NEUTER, run: a core instance kept on the loaded form per module and handed to the next walk (coreInstanceStep
// reusing the first `interp.Instance` it made for a module), a per-instance part leaked into what every walk shares,
// and this fails at both core instances' distinctness and the memory's, then at the second instance reading the
// first one's write as [9 9 2], and at a third instance made afterwards reading the same.
func TestInstancesOfOneLoadedFormShareItAndOwnTheirState(t *testing.T) {
	c, err := Load(readFixture(t, "instance-state.wasm"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(c.CoreModules) != 1 || len(c.nestedForms) != 1 || c.nestedForms[0].c == nil ||
		len(c.nestedForms[0].c.CoreModules) != 1 {
		t.Fatalf("instance-state did not load as one core module and one nested component with one: %d, %+v",
			len(c.CoreModules), c.nestedForms)
	}
	inner := c.nestedForms[0].c
	a, err := c.Instantiate(NewHost(io.Discard, io.Discard, nil))
	if err != nil {
		t.Fatalf("Instantiate a: %v", err)
	}
	defer a.Close()
	b, err := c.Instantiate(NewHost(io.Discard, io.Discard, nil))
	if err != nil {
		t.Fatalf("Instantiate b: %v", err)
	}
	defer b.Close()

	// Shared: the loaded form, the nested component's, and each core instance's module.
	if a.Loaded() != c || b.Loaded() != c {
		t.Fatalf("the instances were walked from %p and %p, not from the loaded form %p", a.Loaded(), b.Loaded(), c)
	}
	if len(a.w.nested) != 1 || len(b.w.nested) != 1 {
		t.Fatalf("want one nested component each, got %d and %d", len(a.w.nested), len(b.w.nested))
	}
	if a.w.nested[0].c != inner || b.w.nested[0].c != inner {
		t.Errorf("the instances' nested components are %p and %p, not the one loaded form %p", a.w.nested[0].c,
			b.w.nested[0].c, inner)
	}
	// toClose is the walk's core instances in the order they came up: the state module's, then the nested one's.
	if len(a.w.toClose) != 2 || len(b.w.toClose) != 2 {
		t.Fatalf("want two core instances each, got %d and %d", len(a.w.toClose), len(b.w.toClose))
	}
	for i, want := range []any{c.CoreModules[0], inner.CoreModules[0]} {
		if got := any(a.w.toClose[i].Module()); got != want {
			t.Errorf("the first instance's core instance %d runs module %p, not the loaded module %p", i, got, want)
		}
		if got := any(b.w.toClose[i].Module()); got != want {
			t.Errorf("the second instance's core instance %d runs module %p, not the loaded module %p", i, got, want)
		}
	}
	ca, cb := a.w.toClose[0], b.w.toClose[0]

	// Each instance's own: every part the walk creates.
	distinct := []struct {
		what string
		x, y any
	}{
		{"walker", a.w, b.w},
		{"nested walker", a.w.children[0], b.w.children[0]},
		{"core instance", ca, cb},
		{"nested core instance", a.w.toClose[1], b.w.toClose[1]},
		{"host-resource table", a.w.hostRes, b.w.hostRes},
		{"nested host-resource table", a.w.children[0].hostRes, b.w.children[0].hostRes},
		{"async handle table and run slot", a.w.async, b.w.async},
		{"nested async handle table", a.w.children[0].async, b.w.children[0].async},
		{"Thread table", a.w.threads, b.w.threads},
		{"store lock", a.w.lock, b.w.lock},
	}
	for _, d := range distinct {
		if d.x == d.y {
			t.Errorf("the two instances share their %s (%p)", d.what, d.x)
		}
	}
	mem, ok := ca.Export("mem")
	if !ok {
		t.Fatal("instance-state's core module exports no memory")
	}
	if cb.UsesMemory(mem) {
		t.Error("the second instance's core instance uses the first one's memory")
	}

	// Each instance's own, read by guest code. The nested component's export answers through both.
	for _, in := range []*Instantiated{a, b} {
		res, aerr := in.CallValues("answer")
		if aerr != nil || len(res) != 1 {
			t.Fatalf("answer: %v, %v", res, aerr)
		}
		if v, _ := res[0].U32(); v != 41 {
			t.Fatalf("answer = %d, want 41", v)
		}
	}
	if got := instanceState(t, a); got != freshState {
		t.Fatalf("a fresh instance reads %v, want %v", got, freshState)
	}
	if _, serr := a.CallValues("set", canon.U32(9)); serr != nil {
		t.Fatalf("set(9): %v", serr)
	}
	if got, want := instanceState(t, a), [3]uint32{9, 9, 2}; got != want {
		t.Fatalf("after set(9) the instance reads %v, want %v", got, want)
	}
	if got := instanceState(t, b); got != freshState {
		t.Errorf("after the first instance's set(9), the second reads %v (memory word, global, table slot), want %v: "+
			"a write by one instance reached another", got, freshState)
	}
	third, err := c.Instantiate(NewHost(io.Discard, io.Discard, nil))
	if err != nil {
		t.Fatalf("Instantiate a third: %v", err)
	}
	defer third.Close()
	if got := instanceState(t, third); got != freshState {
		t.Errorf("an instance made after the write reads %v, want %v: the write reached the loaded form", got,
			freshState)
	}
}

// loadedFormDiff names the first part of two loaded forms that differ, or "" when they are deep-equal: each exported
// field by name, deep, then each nested component's form, recursively, its error by its message.
//
// **Every field of Component is compared or the comparison refuses.** An unexported field other than nestedForms has
// no comparison here, so it is reported as a difference naming itself: a field added to the loaded form is either
// compared or fails this witness, never passed over.
func loadedFormDiff(a, b *Component) string {
	av, bv := reflect.ValueOf(a).Elem(), reflect.ValueOf(b).Elem()
	for i := range av.NumField() {
		f := av.Type().Field(i)
		switch {
		case f.IsExported():
			if !reflect.DeepEqual(av.Field(i).Interface(), bv.Field(i).Interface()) {
				return f.Name
			}
		case f.Name == "nestedForms":
			// compared below, by form and by message
		case f.Name == "rawVals":
			if !reflect.DeepEqual(a.rawVals, b.rawVals) {
				return f.Name
			}
		case f.Name == "typeEscapes":
			if !reflect.DeepEqual(a.typeEscapes, b.typeEscapes) {
				return f.Name
			}
		default:
			return "the unexported field " + f.Name + ", which this comparison does not know; extend loadedFormDiff"
		}
	}
	if len(a.nestedForms) != len(b.nestedForms) {
		return fmt.Sprintf("nestedForms: %d against %d", len(a.nestedForms), len(b.nestedForms))
	}
	for i := range a.nestedForms {
		x, y := a.nestedForms[i], b.nestedForms[i]
		if (x.err == nil) != (y.err == nil) || (x.err != nil && x.err.Error() != y.err.Error()) {
			return fmt.Sprintf("nestedForms[%d]'s error: %v against %v", i, x.err, y.err)
		}
		if (x.c == nil) != (y.c == nil) {
			return fmt.Sprintf("nestedForms[%d]: one loaded and one not", i)
		}
		if x.c != nil {
			if d := loadedFormDiff(x.c, y.c); d != "" {
				return fmt.Sprintf("nestedForms[%d].%s", i, d)
			}
		}
	}
	return ""
}

// TestTheLoadedFormIsUnchangedByItsInstances is ADR 0141's proof, part 4: a loaded form that instances have been made
// from, driven and closed is deep-equal to a fresh load of the same bytes, the image included, since its core modules
// alias it. Each row drives two instances of one loaded form, over fixtures that write memory, tables and globals,
// instantiate one nested component four times, spawn and run component-model Threads under gate:cm-threads, and run
// agents at once in a free instance under gate:cm-shared-memory.
//
// Its calibration is in the row: the comparison is shown to see a flipped immediate in a function body, and a
// flipped byte of the image a data segment aliases, each restored once seen.
func TestTheLoadedFormIsUnchangedByItsInstances(t *testing.T) {
	rows := []struct {
		name    string
		fixture string
		env     map[string]string
		drive   func(t *testing.T, in *Instantiated)
	}{
		{"memory, table and global writes", "instance-state.wasm", nil, func(t *testing.T, in *Instantiated) {
			t.Helper()
			if _, err := in.CallValues("set", canon.U32(9)); err != nil {
				t.Fatalf("set(9): %v", err)
			}
			if got, want := instanceState(t, in), [3]uint32{9, 9, 2}; got != want {
				t.Fatalf("after set(9) the instance reads %v, want %v", got, want)
			}
		}},
		{
			"a nested component instantiated four times", "fanout/fanout.wasm",
			map[string]string{asyncGateEnv: "1"},
			func(t *testing.T, in *Instantiated) {
				t.Helper()
				res, err := in.CallValues("go", canon.U32(4), canon.U32(1), canon.U32(1000))
				if err != nil {
					t.Fatalf("go(4, 1, 1000): %v", err)
				}
				if len(res) != 1 {
					t.Fatalf("go(4, 1, 1000) = %v, want one u32", res)
				}
				if v, ok := res[0].U32(); !ok || v != 4000 {
					t.Fatalf("go(4, 1, 1000) = %v, want u32 4000", res)
				}
			},
		},
		{
			"component-model Threads", "cmthreads/spawn.wasm",
			map[string]string{cmThreadsGateEnv: "1", asyncGateEnv: "1"},
			func(t *testing.T, in *Instantiated) {
				t.Helper()
				if got, want := callRunBounded(t, in), readCmthreadsResult(t, "spawn.reading"); got != want {
					t.Fatalf("run returned %#x, spawn.reading records %#x", got, want)
				}
			},
		},
		{
			"agents of a free instance", "spawn-door.wasm",
			map[string]string{cmSharedMemoryGateEnv: "1"},
			nil,
		},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			for k, v := range r.env {
				t.Setenv(k, v)
			}
			wasm := readFixture(t, r.fixture)
			used, err := Load(bytes.Clone(wasm))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			fresh, err := Load(bytes.Clone(wasm))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if d := loadedFormDiff(used, fresh); d != "" {
				t.Fatalf("two fresh loads of %s differ at %s, so this comparison has no baseline", r.fixture, d)
			}
			for range 2 {
				var out bytes.Buffer
				in, ierr := used.Instantiate(NewHost(&out, io.Discard, nil))
				if ierr != nil {
					t.Fatalf("Instantiate: %v", ierr)
				}
				func() {
					defer in.Close()
					if r.drive != nil {
						r.drive(t, in)
						return
					}
					code, rerr := in.CallRun()
					if rerr != nil || code != 0 {
						t.Fatalf("run: exit %d, %v", code, rerr)
					}
					if got, want := out.String(), spawnDoorWant(); got != want {
						t.Errorf("stdout\n%s\nwant\n%s", got, want)
					}
				}()
			}
			if d := loadedFormDiff(used, fresh); d != "" {
				t.Fatalf("the loaded form of %s differs from a fresh load at %s after two instances of it ran: "+
					"something wrote it after load", r.fixture, d)
			}
			calibrate(t, used, fresh)
		})
	}
}

// calibrate shows loadedFormDiff seeing a write in each of the two places a write would land: a function body's
// immediate, and a byte of the image a data segment aliases. Each is restored once seen. A form with no function body
// or no data segment calibrates what it has.
func calibrate(t *testing.T, used, fresh *Component) {
	t.Helper()
	mods := used.CoreModules
	for _, f := range used.nestedForms {
		if f.c != nil {
			mods = append(mods[:len(mods):len(mods)], f.c.CoreModules...)
		}
	}
	bodies, datas := false, false
	for _, m := range mods {
		if !bodies && len(m.Funcs) > 0 && len(m.Funcs[0].Body) > 0 {
			ins := &m.Funcs[0].Body[0]
			ins.Imm0 ^= 1
			if loadedFormDiff(used, fresh) == "" {
				t.Error("calibration: a flipped immediate in a function body is not seen by the comparison")
			}
			ins.Imm0 ^= 1
			bodies = true
		}
		for i := range m.Datas {
			if !datas && len(m.Datas[i].Init) > 0 {
				m.Datas[i].Init[0] ^= 1
				if loadedFormDiff(used, fresh) == "" {
					t.Error("calibration: a flipped byte of the image a data segment aliases is not seen")
				}
				m.Datas[i].Init[0] ^= 1
				datas = true
			}
		}
	}
	if !bodies {
		t.Error("calibration: the loaded form has no function body to flip, so the comparison is not shown to see one")
	}
	if d := loadedFormDiff(used, fresh); d != "" {
		t.Fatalf("calibration did not restore what it flipped: %s", d)
	}
}
