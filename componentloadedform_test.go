// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package burroughs

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/component"
	"github.com/scttfrdmn/burroughs/internal/component/canon"
)

// ADR 0141's witnesses at the root package's own spawn, the door Handler's pool makes its instances through: a
// Component's instances share one loaded form and own their state, and concurrent spawns and requests on one Component
// race on nothing. They are in this package, not burroughs_test, because spawn is unexported. internal/component's
// TestInstancesOfOneLoadedFormShareItAndOwnTheirState holds the per-part identities the walk keeps.

const (
	instanceStateFixture = "internal/component/testdata/instance-state.wasm"
	p3serveFixture       = "internal/component/testdata/p3serve/p3serve.wasm"
)

// loadedFormGuard bounds a request or a wait here: a harness hang guard, not a measurement.
const loadedFormGuard = 60 * time.Second

func readRootFixture(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the committed fixture is missing, so this row has no subject: %v", err)
	}
	return b
}

// stateOf reads instance-state's memory word, global and table slot through guest code.
func stateOf(in *component.Instantiated) ([3]uint32, error) {
	var got [3]uint32
	for i, name := range []string{"mem-word", "global", "table-slot"} {
		res, err := in.CallValues(name)
		if err != nil {
			return got, fmt.Errorf("%s: %w", name, err)
		}
		if len(res) != 1 {
			return got, fmt.Errorf("%s returned %v, want one u32", name, res)
		}
		v, ok := res[0].U32()
		if !ok {
			return got, fmt.Errorf("%s returned %v, want a u32", name, res)
		}
		got[i] = v
	}
	return got, nil
}

// freshInstanceState is a fresh instance-state's reading, wasmtime 49.0.3's (testdata/instance-state.wat).
var freshInstanceState = [3]uint32{42, 7, 1}

// TestAComponentsInstancesShareItsLoadedFormAndNotItsState is ADR 0141 through both load doors: two instances the
// Component's spawn makes and its own instance are walked from one loaded form, by pointer, and a write by guest code
// to one instance's memory, table and global is visible in no other. The loaded form's image is the Component's own:
// the caller's slice, cleared after the load, reaches no instance made afterwards.
//
// NEUTER, run: spawn as `component.InstantiateWithHostFeatures(own, host(nil), feats)` again (ComponentConfig's door)
// and `component.InstantiateWithHost(own, …)` (the bare one), a load per spawn, and both rows fail at the shared
// loaded form.
// NEUTER, run: load from wasm in place of its clone, and both rows' instance made after the caller's slice is cleared
// reads the memory word as 0, its data segment aliasing the cleared bytes.
// NEUTER, run: a core instance kept on the loaded form per module and handed to the next walk (internal/component's
// coreInstanceStep), a per-instance part leaked into the shared form, and both rows fail at every reading after the
// first write: each pool instance reads the Component's own instance's [9 9 2], and then every instance the pool
// instance's [5 5 2].
func TestAComponentsInstancesShareItsLoadedFormAndNotItsState(t *testing.T) {
	wasm := readRootFixture(t, instanceStateFixture)
	doors := []struct {
		name string
		load func([]byte) (*Component, error)
	}{
		{"LoadComponent", LoadComponent},
		{"ComponentConfig.LoadComponent", ComponentConfig{}.LoadComponent},
	}
	for _, d := range doors {
		t.Run(d.name, func(t *testing.T) {
			caller := bytes.Clone(wasm)
			c, err := d.load(caller)
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			defer c.Close()
			a, err := c.spawn()
			if err != nil {
				t.Fatalf("spawn: %v", err)
			}
			defer a.Close()
			b, err := c.spawn()
			if err != nil {
				t.Fatalf("spawn: %v", err)
			}
			defer b.Close()

			form := c.in.Loaded()
			if a.Loaded() != form || b.Loaded() != form {
				t.Fatalf("the Component's instances were walked from %p, %p and %p, not one loaded form", form,
					a.Loaded(), b.Loaded())
			}
			if a == b || a == c.in || b == c.in {
				t.Fatal("spawn returned an instance it had already returned")
			}

			check := func(who string, in *component.Instantiated, want [3]uint32) {
				t.Helper()
				got, serr := stateOf(in)
				if serr != nil {
					t.Fatalf("%s: %v", who, serr)
				}
				if got != want {
					t.Errorf("%s reads %v (memory word, global, table slot), want %v", who, got, want)
				}
			}
			if _, serr := c.in.CallValues("set", canon.U32(9)); serr != nil {
				t.Fatalf("set(9) on the Component's own instance: %v", serr)
			}
			check("the Component's own instance after its set(9)", c.in, [3]uint32{9, 9, 2})
			check("a pool instance after the Component's own set(9)", a, freshInstanceState)
			if _, serr := a.CallValues("set", canon.U32(5)); serr != nil {
				t.Fatalf("set(5) on a pool instance: %v", serr)
			}
			check("the pool instance after its set(5)", a, [3]uint32{5, 5, 2})
			check("a second pool instance after both writes", b, freshInstanceState)
			check("the Component's own instance after the pool instance's set(5)", c.in, [3]uint32{9, 9, 2})

			clear(caller)
			later, err := c.spawn()
			if err != nil {
				t.Fatalf("spawn after the caller's slice was cleared: %v", err)
			}
			defer later.Close()
			check("an instance made after the caller's slice was cleared", later, freshInstanceState)
		})
	}
}

// TestConcurrentSpawnsAndRequestsOnOneComponentRaceOnNothing is ADR 0141's `-race` witness: concurrent spawns and
// requests on one Component, every instance of which walks one loaded form. p3serve's Handler serves GETs at once
// while its spawn makes and closes instances beside them, and instance-state's spawn makes instances at once, each
// writing its own state and reading back its own value and no other's. Afterwards each Component's loaded form is
// deep-equal to a fresh load of its bytes in every exported field, its core modules and the image among them. Run
// under `-race`, a write to the shared form from two instances is the report; run plain, it holds the per-instance
// values and the form.
func TestConcurrentSpawnsAndRequestsOnOneComponentRaceOnNothing(t *testing.T) {
	t.Setenv("BURROUGHS_ASYNC", "1")
	serveWasm := readRootFixture(t, p3serveFixture)
	stateWasm := readRootFixture(t, instanceStateFixture)
	served, err := ComponentConfig{}.LoadComponent(serveWasm)
	if err != nil {
		t.Fatalf("LoadComponent p3serve: %v", err)
	}
	defer served.Close()
	state, err := LoadComponent(stateWasm)
	if err != nil {
		t.Fatalf("LoadComponent instance-state: %v", err)
	}
	defer state.Close()

	ts := httptest.NewServer(served.Handler())
	defer ts.Close()
	client := &http.Client{Timeout: loadedFormGuard}

	const width = 8
	var wg sync.WaitGroup
	errs := make(chan error, 3*width)
	for i := range width {
		wg.Add(3)
		go func() {
			defer wg.Done()
			resp, err := client.Get(ts.URL + "/hello?x=1")
			if err != nil {
				errs <- fmt.Errorf("GET /hello %d: %w", i, err)
				return
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				errs <- fmt.Errorf("GET /hello %d: reading the body: %w", i, err)
				return
			}
			if resp.StatusCode != http.StatusOK || string(body) != "hello, Method::Get /hello?x=1" {
				errs <- fmt.Errorf("GET /hello %d: %d %q, want 200 and the guest's line", i, resp.StatusCode, body)
			}
		}()
		go func() {
			defer wg.Done()
			in, err := served.spawn()
			if err != nil {
				errs <- fmt.Errorf("p3serve spawn %d: %w", i, err)
				return
			}
			in.Close()
		}()
		go func() {
			defer wg.Done()
			in, err := state.spawn()
			if err != nil {
				errs <- fmt.Errorf("instance-state spawn %d: %w", i, err)
				return
			}
			defer in.Close()
			v := uint32(100 + i)
			if _, serr := in.CallValues("set", canon.U32(v)); serr != nil {
				errs <- fmt.Errorf("instance-state set(%d): %w", v, serr)
				return
			}
			got, err := stateOf(in)
			if err != nil {
				errs <- fmt.Errorf("instance-state %d: %w", i, err)
				return
			}
			if want := [3]uint32{v, v, 2}; got != want {
				errs <- fmt.Errorf("instance-state %d read %v after its own set(%d), want %v: another instance's "+
					"write reached it", i, got, v, want)
			}
		}()
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(loadedFormGuard):
		t.Fatalf("the concurrent spawns and requests did not finish within %s", loadedFormGuard)
	}
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	for _, r := range []struct {
		name string
		c    *Component
		wasm []byte
	}{{"p3serve", served, serveWasm}, {"instance-state", state, stateWasm}} {
		fresh, err := component.Load(bytes.Clone(r.wasm))
		if err != nil {
			t.Fatalf("Load %s: %v", r.name, err)
		}
		if f := exportedFieldDiff(r.c.in.Loaded(), fresh); f != "" {
			t.Errorf("%s's loaded form differs from a fresh load of its bytes at %s after the concurrent spawns and "+
				"requests: something wrote it after load", r.name, f)
		}
	}
}

// exportedFieldDiff names the first exported field of two loaded forms that is not deep-equal, or "". The nested
// components' forms are unexported, and internal/component's TestTheLoadedFormIsUnchangedByItsInstances compares
// them; the core modules, with the internal form and the image they alias, are exported, and are what this reads.
func exportedFieldDiff(a, b *component.Component) string {
	av, bv := reflect.ValueOf(a).Elem(), reflect.ValueOf(b).Elem()
	for i := range av.NumField() {
		if f := av.Type().Field(i); f.IsExported() &&
			!reflect.DeepEqual(av.Field(i).Interface(), bv.Field(i).Interface()) {
			return f.Name
		}
	}
	return ""
}
