// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package burroughs

// The serve cost instruments (R1, #1423, in v0.17.0's plan #1422): what `burroughs serve` pays to make a pool
// instance, and what one request costs on an instance that has already served. They are the baseline that E1 (#1425,
// load once, instantiate many) and E2 (#1426, the per-request hot path) A/B against, so each row names one subject and
// checks every iteration's answer, so that a request that did no work fails rather than timing as a faster one
// (BenchmarkFanOut's rule).
//
// The rows:
//
//   - BenchmarkServeInstanceCreate: one pool instance from the component's bytes. It times the Component's own spawn,
//     the function the Handler's pool calls for an instance (ADR 0137). Today that is
//     component.InstantiateWithHostFeatures on the component's bytes: decode, validate, link, instantiate, and the
//     core modules' start functions. E1 changes what spawn does, and this row follows it with no edit. The
//     instance's Close is outside the timer. Nothing is called on the instance, so whatever a guest does on its first
//     entry is not here; BenchmarkServeFirstRequest has it.
//   - BenchmarkServeFirstRequest: one request on a pool that has no instance yet, so the pool spawns one and the
//     request is its first. It is InstanceCreate's spawn, the guest's first entry, and the request. Each iteration
//     loads a fresh Component, takes its Handler and closes it, all with the timer stopped. Only the public surface
//     is used, so the row reads E1's change as an embedder's first request sees it.
//   - BenchmarkServeHelloRequest: one request on a warm instance, the smallest handler of each fixture: p3serve's
//     /hello (Rust, wit-bindgen 0.61.1) and p3svc's / (the fork's Go net/http reactor, which reads app.conf through
//     its preopen on every request).
//   - BenchmarkServeBigBody: one large response on a warm instance. p3svc's /big is 1 MiB made in the Go handler and
//     written once. p3serve's /big is 4 MiB in 64 KiB writes. SetBytes makes the row's MB/s the body's.
//   - BenchmarkServeP3svcRoute: each of p3svc's other routes on a warm instance, C4's client's requests (#1380).
//     proxy and proxy-post go out to an in-process peer, and proxy-post streams a 200011-byte request body to it.
//
// **A warm row reports spawns/op, and it is 0 when the row is what it says.** A sequential client can send its next
// request before the last request's task has exited. The pool then has no idle instance and spawns one (ADR 0137
// counts reuse to the task's exit), and that iteration times an instance creation. The counter wraps the
// Component's spawn before the Handler is made, so it counts the pool's own calls.
//
// So the warm-up makes two instances first, from two requests at once. With two, a request that arrives while one task
// is still exiting takes the other, and a sequential client needs no third. The warm-up then runs until 32 requests in
// a row have spawned nothing, or a second of them for a slow route. Both steps were found on janus, by p3serve's hello
// in 10-count runs. With two sequential warm-up requests, every count spawned once in its timed loop (spawns/op 1.1m,
// task 277). With the run of 32 quiet requests and no concurrent pair, 3 of 10 counts still did (task 278).
//
// **What a figure here includes.** Each request goes over loopback TCP through net/http: the server is
// httptest.NewServer over Component.Handler(), `burroughs serve`'s handler, and the client is a keep-alive
// http.Client in the same process. So ns/op is a request's wall time from the client's send to its read of the body's
// end, and B/op and allocs/op count every goroutine's allocations in the process, the client's and the peer's
// included. The configuration is serve's own: AllowHTTP, and for p3svc a read-only /config preopen.
//
// **Every timed region starts on a collected heap.** A row's setup is a LoadComponent, and for p3svc that allocates
// about as much as an instance creation does: hundreds of MB, nearly all of it garbage once the load returns. Left
// uncollected, that garbage is collected on the timed row's time. It would lengthen a creation row by up to a whole
// collection of somebody else's garbage, and then FirstRequest minus InstanceCreate would no longer be the first entry
// and the request. So runtime.GC runs with the timer stopped: after each creation row's untimed setup or Close, and
// before a warm row's loop.
//
// **Why here, and not in a bench package of its own.** InstanceCreate needs the Component's unexported spawn. A
// benchmark that built its own spawn would keep timing today's path after E1 has changed the pool's. The cost is that
// scripts/ab.sh's --graft cannot serve these rows: it copies a package's whole directory, and this directory is the
// engine's. An A/B runs both arms from their own sources, without --graft, which works for any change made after these
// rows landed.
//
// **They do not slow `make check`.** `go test` runs no benchmark without -bench, and no workflow passes -bench
// (internal/testenv's inventory). Run them as
//
//	go test -run '^$' -bench Serve -benchmem -benchtime 3s -count 10 .
//
// where Serve selects this file's rows and no other benchmark in the package. A measured figure goes through pueue's
// `measured` group (CLAUDE.md's lab section), and an A/B passes ab.sh `--pkg . --bench Serve --benchtime 3s`. The
// baseline on #1423 ran at 3s. At the default 1s, p3svc's warm rows were bimodal on janus: in 3 of 10 counts its hello
// took about 10% longer, and benchstat gave it ±11% (task 278). At 3s its hello read ±1% (task 279), though config,
// with 2 slow counts of 10, still read ±7%.

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/component"
)

// The two fixtures: ADR 0137's p3serve, and C4's p3svc (#1380).
const (
	benchP3serveWasm = "internal/component/testdata/p3serve/p3serve.wasm"
	benchP3svcWasm   = "internal/component/testdata/forkp3/p3svc.wasm"
)

// benchServeGuard bounds each request with its body: a harness hang guard, not a measurement.
const benchServeGuard = 60 * time.Second

// A benchFixture is one component these rows serve.
type benchFixture struct {
	name string // the row's fixture= value
	wasm string
	conf bool // p3svc: a /config preopen holding app.conf, and a peer for its outbound routes
}

var (
	benchP3serve = benchFixture{name: "p3serve", wasm: benchP3serveWasm}
	benchP3svc   = benchFixture{name: "p3svc", wasm: benchP3svcWasm, conf: true}
)

// A benchRoute is one request and the answer every iteration must get: its status and its body's length.
type benchRoute struct {
	name, method, path string
	body               []byte // a request body, sent afresh each iteration
	status             int
	n                  int64 // the response body's length
	throughput         bool  // SetBytes(n), so the row's MB/s is the response body's
}

// The rows' routes. p3svc's answers are p3svc.reading's (the C4 reading), with this file's app.conf, whose greeting
// is the reading's.
var (
	benchP3serveHello = benchRoute{name: "hello", method: "GET", path: "/hello?x=1", status: 200, n: 29}
	benchP3serveBig   = benchRoute{name: "big", method: "GET", path: "/big", status: 200, n: 4 << 20, throughput: true}
	benchP3svcRoot    = benchRoute{name: "root", method: "GET", path: "/", status: 200, n: 28}
	benchP3svcBig     = benchRoute{name: "big", method: "GET", path: "/big", status: 200, n: 1 << 20, throughput: true}
)

// benchP3svcRoutes are p3svc's routes other than / and /big, which have rows of their own.
func benchP3svcRoutes() []benchRoute {
	return []benchRoute{
		{name: "config", method: "GET", path: "/config", status: 200, n: 80},
		{name: "files", method: "GET", path: "/files", status: 200, n: 27},
		{name: "missing", method: "GET", path: "/missing", status: 404, n: 10},
		{name: "proxy", method: "GET", path: "/proxy", status: 200, n: 111},
		{name: "proxy-post", method: "POST", path: "/proxy-post", body: benchPattern(200_011, 0x3c), status: 200, n: 108},
		{name: "peer-down", method: "GET", path: "/peer-down", status: 502, n: 13},
	}
}

// benchPattern is C4's client's pattern (c4Pattern): n deterministic bytes.
func benchPattern(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7+i>>11) ^ seed
	}
	return b
}

// benchServeConfig is `burroughs serve`'s configuration of f (serve.go): its argv, AllowHTTP, and for p3svc the
// read-only grant of a directory as /config. The directory holds C4's three files, and app.conf names a peer and a
// port nothing listens on (writeC4Config's), so every p3svc route answers as in the reading.
func benchServeConfig(b *testing.B, f benchFixture) ComponentConfig {
	b.Helper()
	cfg := ComponentConfig{Args: []string{filepath.Base(f.wasm)}, AllowHTTP: true}
	if !f.conf {
		return cfg
	}
	peer := httptest.NewServer(benchPeerMux())
	b.Cleanup(peer.Close)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	down := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		b.Fatal(err)
	}
	dir := b.TempDir()
	files := map[string]string{
		"app.conf": "greeting=hello from p3svc's app.conf\n" +
			"peer=" + peer.URL + "\n" +
			"down=http://127.0.0.1:" + strconv.Itoa(down) + "\n",
		"notes.txt":         "p3svc's configuration directory, written for the serve benchmarks (#1423)\n",
		"conf.d/extra.conf": "# read by no route\n",
	}
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	cfg.Preopens = []Preopen{{Host: dir, Guest: "/config"}}
	return cfg
}

// benchPeerMux is C4's peer (c4PeerMux): /data, 100003 bytes with X-Peer-Data and no Content-Length, and /echo, the
// length and sha256 of the body it read.
func benchPeerMux() *http.ServeMux {
	data := make([]byte, 100_003)
	for i := range data {
		data[i] = byte(i*13+i>>9) ^ 0xc4
	}
	m := http.NewServeMux()
	m.HandleFunc("/data", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Peer-Data", "c4-peer-v1")
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write(data)
	})
	m.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		got, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "reading the body failed", http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, "peer read %d bytes sha256 %x, method %s\n", len(got), sha256.Sum256(got), r.Method)
	})
	return m
}

// loadServeBench reads f and loads it under cfg, closing the Component at the benchmark's end.
func loadServeBench(b *testing.B, f benchFixture, cfg ComponentConfig) *Component {
	b.Helper()
	wasm, err := os.ReadFile(f.wasm)
	if err != nil {
		b.Fatal(err)
	}
	c, err := cfg.LoadComponent(wasm)
	if err != nil {
		b.Fatalf("loading %s: %v", f.wasm, err)
	}
	b.Cleanup(func() {
		if err := c.Close(); err != nil {
			b.Errorf("closing %s's Component: %v", f.name, err)
		}
	})
	return c
}

// benchClient is a keep-alive client, closing its connections at the benchmark's end.
func benchClient(b *testing.B) *http.Client {
	b.Helper()
	tr := &http.Transport{MaxIdleConnsPerHost: 2}
	b.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: benchServeGuard}
}

// benchDo sends rt to base and reads its body to the end, failing unless the status and the body's length are rt's.
func benchDo(b *testing.B, client *http.Client, base string, rt benchRoute) {
	b.Helper()
	if err := benchRequest(client, base, rt); err != nil {
		b.Fatal(err)
	}
}

// benchRequest is benchDo's request, returning its failure, for a goroutine that may not call b.Fatal.
func benchRequest(client *http.Client, base string, rt benchRoute) error {
	var body io.Reader
	if rt.body != nil {
		body = bytes.NewReader(rt.body)
	}
	req, err := http.NewRequest(rt.method, base+rt.path, body)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", rt.method, rt.path, err)
	}
	n, err := io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if err != nil {
		return fmt.Errorf("%s %s: reading the body after %d bytes: %w", rt.method, rt.path, n, err)
	}
	if resp.StatusCode != rt.status || n != rt.n {
		return fmt.Errorf("%s %s: status %d with %d body bytes, want %d with %d", rt.method, rt.path, resp.StatusCode,
			n, rt.status, rt.n)
	}
	return nil
}

// BenchmarkServeInstanceCreate is one pool instance from the component's bytes: the Component's spawn, which the
// Handler's pool calls (ADR 0137). See the file's header.
func BenchmarkServeInstanceCreate(b *testing.B) {
	for _, f := range []benchFixture{benchP3serve, benchP3svc} {
		b.Run("fixture="+f.name, func(b *testing.B) {
			c := loadServeBench(b, f, benchServeConfig(b, f))
			b.ReportAllocs()
			for b.Loop() {
				in, err := c.spawn()
				if err != nil {
					b.Fatalf("spawn: %v", err)
				}
				b.StopTimer()
				in.Close()
				runtime.GC()
				b.StartTimer()
			}
		})
	}
}

// BenchmarkServeFirstRequest is one request on a pool with no instance yet: the pool's spawn, the guest's first
// entry, and the request. See the file's header.
func BenchmarkServeFirstRequest(b *testing.B) {
	for _, tc := range []struct {
		f  benchFixture
		rt benchRoute
	}{{benchP3serve, benchP3serveHello}, {benchP3svc, benchP3svcRoot}} {
		b.Run("fixture="+tc.f.name+"/route="+tc.rt.name, func(b *testing.B) {
			wasm, err := os.ReadFile(tc.f.wasm)
			if err != nil {
				b.Fatal(err)
			}
			cfg := benchServeConfig(b, tc.f)
			// One server for every iteration, serving the iteration's own Component's Handler.
			var cur atomic.Pointer[http.Handler]
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				(*cur.Load()).ServeHTTP(w, r)
			}))
			b.Cleanup(ts.Close)
			client := benchClient(b)
			b.ReportAllocs()
			for b.Loop() {
				b.StopTimer()
				c, err := cfg.LoadComponent(wasm)
				if err != nil {
					b.Fatalf("loading %s: %v", tc.f.wasm, err)
				}
				h := c.Handler()
				cur.Store(&h)
				runtime.GC()
				b.StartTimer()
				benchDo(b, client, ts.URL, tc.rt)
				b.StopTimer()
				if err := c.Close(); err != nil {
					b.Fatalf("closing %s's Component: %v", tc.f.name, err)
				}
				b.StartTimer()
			}
		})
	}
}

// benchWarm is a warm row: rt served on and on by f's Handler, after a warm-up that makes two instances and ends once
// 32 requests in a row (or a second's worth, at least 2) have spawned no instance. It reports spawns/op, the pool's spawns within the timed
// loop per request, which is 0 when every request was served on a warm instance.
func benchWarm(b *testing.B, f benchFixture, rt benchRoute) {
	b.Helper()
	c := loadServeBench(b, f, benchServeConfig(b, f))
	spawn := c.spawn
	var spawns atomic.Int64
	c.spawn = func() (*component.Instantiated, error) {
		spawns.Add(1)
		return spawn()
	}
	ts := httptest.NewServer(c.Handler())
	b.Cleanup(ts.Close)
	client := benchClient(b)
	// Two instances first, from two requests at once, repeated until the pool has spawned two (see the file's header).
	for try := 0; spawns.Load() < 2; try++ {
		if try == 8 {
			b.Fatalf("two requests at once made %d instances in %d tries, want 2", spawns.Load(), try)
		}
		errs := make(chan error, 2)
		for range 2 {
			go func() { errs <- benchRequest(client, ts.URL, rt) }()
		}
		for range 2 {
			if err := <-errs; err != nil {
				b.Fatal(err)
			}
		}
	}
	// Then the warm-up ends once 32 requests in a row have spawned nothing, or, for a route slow enough that 32 would
	// cost more than its row, once at least 2 have and they took a second.
	const quietWant, quietMin, quietFor, warmMax = 32, 2, time.Second, 1024
	quiet, since := 0, time.Now()
	for warm := 0; quiet < quietWant && (quiet < quietMin || time.Since(since) < quietFor); warm++ {
		if warm == warmMax {
			b.Fatalf("the pool was still spawning after %d warm-up requests (%d spawns)", warm, spawns.Load())
		}
		n := spawns.Load()
		benchDo(b, client, ts.URL, rt)
		quiet++
		if spawns.Load() != n {
			quiet, since = 0, time.Now()
		}
	}
	before := spawns.Load()
	b.ReportAllocs()
	if rt.throughput {
		b.SetBytes(rt.n)
	}
	runtime.GC()
	for b.Loop() {
		benchDo(b, client, ts.URL, rt)
	}
	b.ReportMetric(float64(spawns.Load()-before)/float64(b.N), "spawns/op")
}

// BenchmarkServeHelloRequest is one request on a warm instance, each fixture's smallest handler. See the file's
// header.
func BenchmarkServeHelloRequest(b *testing.B) {
	b.Run("fixture=p3serve", func(b *testing.B) { benchWarm(b, benchP3serve, benchP3serveHello) })
	b.Run("fixture=p3svc", func(b *testing.B) { benchWarm(b, benchP3svc, benchP3svcRoot) })
}

// BenchmarkServeBigBody is one large response on a warm instance: p3svc's 1 MiB, and p3serve's 4 MiB. See the file's
// header.
func BenchmarkServeBigBody(b *testing.B) {
	b.Run("fixture=p3svc", func(b *testing.B) { benchWarm(b, benchP3svc, benchP3svcBig) })
	b.Run("fixture=p3serve", func(b *testing.B) { benchWarm(b, benchP3serve, benchP3serveBig) })
}

// BenchmarkServeP3svcRoute is each of p3svc's other routes on a warm instance. See the file's header.
func BenchmarkServeP3svcRoute(b *testing.B) {
	for _, rt := range benchP3svcRoutes() {
		b.Run("route="+rt.name, func(b *testing.B) { benchWarm(b, benchP3svc, rt) })
	}
}
