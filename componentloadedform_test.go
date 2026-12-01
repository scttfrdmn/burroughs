// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package burroughs

import (
	"bytes"
	"errors"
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
// race on nothing. ADR 0148's ceiling is read at Handler here too, with a door at that spawn. They are in this package,
// not burroughs_test, because spawn is unexported. internal/component's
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

// servepark is ADR 0148's WAT reactor: its first task in an instance parks on a wake only the instance's next task
// delivers, and says so on stderr just before it parks; a second answers both, each with an x-task header naming it.
const (
	serveParkFixture = "internal/component/testdata/servepark/servepark.wasm"
	serveParkLine    = "servepark: the first task is parked"
)

// parkLines is a Component's Stderr that counts servepark's parked lines.
type parkLines struct {
	mu   sync.Mutex
	buf  []byte
	n    int
	more chan struct{} // closed and replaced at each parked line
}

func (p *parkLines) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.buf = append(p.buf, b...)
	for {
		i := bytes.IndexByte(p.buf, '\n')
		if i < 0 {
			return len(b), nil
		}
		if bytes.HasPrefix(p.buf[:i], []byte(serveParkLine)) {
			p.n++
			close(p.more)
			p.more = make(chan struct{})
		}
		p.buf = p.buf[i+1:]
	}
}

func (p *parkLines) lines() (int, <-chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.n, p.more
}

// TestAHandlerAtTwoPairsTwoTasksInOneInstance is ComponentConfig.MaxInstanceTasks' reach to the pool at
// Component.Handler (ADR 0148), with a door at this package's spawn: its first call makes an instance, and every later
// one is refused, so a request the pool would place on a new instance is answered with the 500 page and makes
// nothing. At MaxInstanceTasks 2, servepark's first request is a first, parked, and requests are then sent one at a
// time until one joins its instance, which answers both: the joiner "second", and the first "first".
//
// **A request refused at the door is asked again, under the hang guard alone, and no count of them is a verdict.**
// servepark's parked line comes before its park, so a request sent after the line may be admitted while the first's
// task still runs, and the turn rule then rightly refuses it the instance, which the door makes cost nothing. From the
// first's park on, its instance is parked, below its ceiling and the only one, so the next request admitted joins it.
// At the default no request can join it, and every one is refused at the door until the guard. cmd/burroughs'
// TestServeSharesAnInstanceUpToItsCeiling reads --max-instance-tasks into this configuration; serve's door has no
// such door, and no place for the park.
//
// NEUTER, run (2026-11-30, darwin/arm64): Handler passing 1 for the ceiling, and this witness fails at its guard: "no
// request joined the first's instance within 1m0s: 883440 refused at the door".
func TestAHandlerAtTwoPairsTwoTasksInOneInstance(t *testing.T) {
	t.Setenv("BURROUGHS_ASYNC", "1")
	stderr := &parkLines{more: make(chan struct{})}
	c, err := ComponentConfig{Stderr: stderr, MaxInstanceTasks: 2}.LoadComponent(readRootFixture(t, serveParkFixture))
	if err != nil {
		t.Fatalf("LoadComponent servepark: %v", err)
	}
	defer c.Close()
	// The door, set before Handler makes its pool, which takes spawn then.
	spawn := c.spawn
	var spawnMu sync.Mutex
	spawns := 0
	c.spawn = func() (*component.Instantiated, error) {
		spawnMu.Lock()
		spawns++
		n := spawns
		spawnMu.Unlock()
		if n > 1 {
			return nil, errors.New("the witness's door: no instance after the first")
		}
		return spawn()
	}
	ts := httptest.NewServer(c.Handler())
	defer ts.Close()
	client := &http.Client{Timeout: loadedFormGuard}
	get := func() <-chan string {
		out := make(chan string, 1)
		go func() {
			resp, err := client.Get(ts.URL + "/")
			if err != nil {
				out <- "error: " + err.Error()
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body) // what it ends with is not this row's
			resp.Body.Close()
			out <- fmt.Sprintf("%d %s", resp.StatusCode, resp.Header.Get("X-Task"))
		}()
		return out
	}

	guard := time.After(loadedFormGuard) // a harness hang guard for the whole row, not a measurement
	r1 := get()
	// The place a request is first sent at: the first's line, so its instance is the door's one.
	for n, more := stderr.lines(); n < 1; n, more = stderr.lines() {
		select {
		case <-more:
		case <-guard:
			t.Fatalf("servepark's first request said nothing within %s", loadedFormGuard)
		}
	}
	refused := 0
	for {
		ri := get()
		var got string
		select {
		case got = <-ri:
		case <-guard:
			t.Fatalf("no request joined the first's instance within %s: %d refused at the door", loadedFormGuard,
				refused)
		}
		if got == "500 " {
			refused++ // admitted while the first's task ran: the door refused it a new instance
			continue
		}
		if got != "200 second" {
			t.Fatalf("a request sent while the first was parked read %s; want 200, x-task second, or the door's 500", got)
		}
		select {
		case got = <-r1:
		case <-guard:
			t.Fatalf("a second joined the first's instance and the first was not answered within %s", loadedFormGuard)
		}
		if got != "200 first" {
			t.Fatalf("the first request, joined by a second, read %s; want 200, x-task first", got)
		}
		t.Logf("a request joined the first's instance after %d refused at the door (logged, not asserted)", refused)
		return
	}
}
