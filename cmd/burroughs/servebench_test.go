// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package main

// C5's cost figure (#1430, v0.17.0's plan #1422, row 8): what `burroughs serve` answers under concurrent clients, as
// requests per second and each request's latency at p50 and p99, over C4's p3svc's / at the default ceiling and F15's
// p3hold's /hello at the default and at --max-instance-tasks 8 (p3svc cannot be served at 8: benchServeRows says
// why). **It gates nothing**: the plan reports it in the release, measured in pueue's `measured` group, and no test or
// threshold reads it.
//
// **What a row times.** serve runs in-process through serveCmd, as C4's and C5's witnesses run it: its flags, its
// http.Server over Component.Handler(), and its stderr, which the guest writes to (p3hold's /hello prints a line per
// request), drained by a goroutine. benchServeClients clients, each a goroutine of its own, sharing a keep-alive
// transport that holds as many idle connections, send the row's request back to back until b.N have been answered
// between them, and every answer is
// checked, its status and its body's length, so that a request that did no work fails rather than timing as a faster
// one (BenchmarkFanOut's rule, R1's rows). A request's latency is its wall time from the client's send to its read of
// the body's end. ns/op is the timed region's wall time over b.N, so it is the reciprocal of req/s, which is reported
// beside it because the plan names it. B/op and allocs/op count every goroutine's allocations in the process: the
// clients', the server's and the guests'.
//
// **p50 and p99 are b.ReportMetric's, p50-ns and p99-ns**, nearest-rank over the b.N latencies of the run benchstat
// reads, so benchstat compares them across arms as it does sec/op.
//
// **What it cannot see.** serve's door shows no spawn, so a row cannot report spawns/op as R1's warm rows do. Before
// the timer, each client sends benchServeWarm requests, so the pool has made the instances the load keeps busy (at the
// default ceiling, one per client in flight and more for a task between its answer and its exit, ADR 0137's count).
// That warm-up was not set against a measured spawn count, because none can be read through serve; a spawn left in a
// timed region shows as a p99 outlier, and on p3svc as a mean that moves with it.
//
// **Against v0.16.0, R1's way** (#1423's baseline, commit 3f2b1c19). v0.16.0 has neither this file nor p3hold.wasm,
// and scripts/ab.sh's --graft would copy this package's serve.go with it, so the base arm is v0.16.0's tree with this
// file and the fixture added, and nothing else: a commit on v0.16.0 holding cmd/burroughs/servebench_test.go and
// internal/component/testdata/forkp3/p3hold.wasm. Its serve has no --max-instance-tasks, so the row at 8 fails there,
// naming why, and the A/B selects the default rows:
//
//	make lab-ab AB="--pkg ./cmd/burroughs --base <it> --head <rev> --bench 'ServeConcurrent///ceiling=default' --benchtime 3s"
//
// The row at 8 is then a head arm's own. The file uses only what cmd/burroughs and its tests had at v0.16.0
// (serveCmd, errUsage, serveGuard, c2Dir, c4Wasm), so it builds on both.
//
// Run as
//
//	go test -run '^$' -bench ServeConcurrent -benchmem -benchtime 3s -count 10 ./cmd/burroughs
//
// It does not slow `make check`: no workflow passes -bench.

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	// benchServeClients is how many clients send at once: the ceiling the rows at 8 ask for, so at either ceiling the
	// load can keep eight tasks in flight.
	benchServeClients = 8
	// benchServeWarm is how many requests each client sends before the timer (the file's header says why it is a
	// count and what it was not set against).
	benchServeWarm = 64
)

// benchServeRow is one row: a fixture served at a ceiling, and the request its clients send, with the answer each must
// get.
type benchServeRow struct {
	fixture, route, path string
	wasm                 string
	ceiling              string // "default", or the --max-instance-tasks value
	status               int
	n                    int64 // the response body's length
}

func (r benchServeRow) name() string {
	return fmt.Sprintf("fixture=%s/route=%s/ceiling=%s/clients=%d", r.fixture, r.route, r.ceiling, benchServeClients)
}

// benchServeRows are the rows: p3svc's /, "hello from p3svc's app.conf\n" (p3svc.reading's GET /, with this file's
// app.conf), at the default ceiling, and p3hold's /hello, "hello, world\n" (p3hold.reading's), at the default and at 8.
//
// **p3svc has no row at 8, because it cannot be served there.** It is F12-in slice 1's reactor, which traps a second
// task by name (ADR 0148, and serve's own usage text), and its / parks in its reads of app.conf, so at 8 the turn rule
// admits a second request into its instance. Run at 8, its warm-up read the 500 page, 206 bytes, from the first
// instance a second task entered (2026-12-01, darwin/arm64). A figure for a deployment serve's documentation calls
// unsafe would be the cost of a misconfiguration.
func benchServeRows() []benchServeRow {
	hello := func(ceiling string) benchServeRow {
		return benchServeRow{
			fixture: "p3hold", route: "hello", path: "/hello", wasm: c2Dir + "/p3hold.wasm", ceiling: ceiling,
			status: 200, n: 13,
		}
	}
	return []benchServeRow{
		{fixture: "p3svc", route: "root", path: "/", wasm: c4Wasm, ceiling: "default", status: 200, n: 28},
		hello("default"),
		hello("8"),
	}
}

// benchServer is one row's `burroughs serve`, in-process.
type benchServer struct {
	stop    chan os.Signal
	done    chan error
	drained chan struct{} // closed once serve's stderr has been read to its end
	base    string        // http://ADDR, from serve's address line
	client  *http.Client
	dir     string // the preopened directory, removed at close
}

// startBenchServer runs serve for row as C5 runs it: p3svc with a read-only /config holding app.conf, and p3hold with a
// writable /state, and --max-instance-tasks unless the row is at the default. app.conf names a peer and a port nothing
// listens on in `.invalid` (RFC 6761), since p3svc's / reads the file but dials neither. Then the warm-up.
//
// **The directory is not b.TempDir's**: the framework runs a row several times to size b.N, and a sub-benchmark's
// cleanups run after each, so a b.TempDir under a serve kept across them was gone by the second, and every instance
// the pool made after that answered the 500 page (p3hold) or "config: not-exist" (p3svc). close removes it.
func startBenchServer(b *testing.B, row benchServeRow) *benchServer {
	b.Helper()
	dir, err := os.MkdirTemp("", "servebench-")
	if err != nil {
		b.Fatal(err)
	}
	var args []string
	if row.ceiling != "default" {
		args = append(args, "--max-instance-tasks", row.ceiling)
	}
	switch row.fixture {
	case "p3svc":
		conf := "greeting=hello from p3svc's app.conf\npeer=http://peer.invalid\ndown=http://down.invalid\n"
		if err := os.WriteFile(filepath.Join(dir, "app.conf"), []byte(conf), 0o644); err != nil {
			_ = os.RemoveAll(dir)
			b.Fatal(err)
		}
		args = append(args, "--dir", dir+":/config")
	default:
		args = append(args, "--scratch", dir+":/state")
	}
	args = append(args, "--addr", "127.0.0.1:0", row.wasm)

	pr, pw := io.Pipe()
	s := &benchServer{stop: make(chan os.Signal, 1), done: make(chan error, 1), drained: make(chan struct{}), dir: dir}
	go func() {
		err := serveCmd(io.Discard, pw, args, s.stop)
		_ = pw.Close() // an io.Pipe's Close returns nil
		s.done <- err
	}()
	first := make(chan string, 1)
	go func() {
		defer close(s.drained)
		br := bufio.NewReader(pr)
		line, _ := br.ReadString('\n')
		first <- strings.TrimSuffix(line, "\n")
		_, _ = io.Copy(io.Discard, br) // the guest's lines, to the pipe's close at serve's return
	}()
	var line string
	select {
	case line = <-first:
	case <-time.After(serveGuard):
		b.Fatalf("parked at serve's address line: nothing on stderr within %v (args %q)", serveGuard, args)
	}
	url, ok := strings.CutPrefix(line, "Serving HTTP on ")
	if !ok {
		err := s.close()
		// **v0.16.0's serve has no --max-instance-tasks** (its pool serves one task an instance, ADR 0137), so a row at
		// 8 has no subject there. It fails, naming why, rather than skipping: a skip is not a verdict
		// (internal/testenv's skip inventory), and an A/B against such a tree selects the rows both trees can serve.
		if row.ceiling != "default" && errors.Is(err, errUsage) &&
			strings.Contains(line, "flag provided but not defined: -max-instance-tasks") {
			b.Fatalf("this tree's serve has no --max-instance-tasks (%q), so a ceiling of %s has no subject here; an "+
				"A/B against it selects the default rows, -bench 'ServeConcurrent///ceiling=default'", line, row.ceiling)
		}
		b.Fatalf("serve's first line on stderr is %q, where it prints \"Serving HTTP on http://ADDR/\" once it "+
			"listens; serve returned %v (args %q)", line, err, args)
	}
	s.base = strings.TrimSuffix(url, "/")
	tr := &http.Transport{MaxIdleConnsPerHost: benchServeClients}
	s.client = &http.Client{Transport: tr, Timeout: serveGuard} // a harness hang guard, not a measurement
	if err := s.drive(benchServeClients*benchServeWarm, row, nil); err != nil {
		_ = s.close()
		b.Fatalf("warming %s up: %v", row.name(), err)
	}
	return s
}

// close stops serve, as an interrupt does, and returns what it returned once its stderr has ended, and then removes
// its directory.
func (s *benchServer) close() error {
	if s.client != nil {
		s.client.CloseIdleConnections()
	}
	s.stop <- os.Interrupt
	var err error
	select {
	case err = <-s.done:
	case <-time.After(serveGuard):
		return fmt.Errorf("parked at serve's return: it did not return within %v of its stop", serveGuard)
	}
	select {
	case <-s.drained:
	case <-time.After(serveGuard):
		return fmt.Errorf("parked at serve's stderr: no end within %v of its return", serveGuard)
	}
	if rerr := os.RemoveAll(s.dir); rerr != nil {
		return errors.Join(err, rerr)
	}
	return err
}

// get sends row's request and reads its body to the end, failing unless the status and the body's length are row's.
func (s *benchServer) get(row benchServeRow) error {
	resp, err := s.client.Get(s.base + row.path)
	if err != nil {
		return fmt.Errorf("GET %s: %w", row.path, err)
	}
	n, err := io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if err != nil {
		return fmt.Errorf("GET %s: reading the body after %d bytes: %w", row.path, n, err)
	}
	if resp.StatusCode != row.status || n != row.n {
		return fmt.Errorf("GET %s: status %d with %d body bytes, want %d with %d", row.path, resp.StatusCode, n,
			row.status, row.n)
	}
	return nil
}

// drive sends n of row's requests from benchServeClients clients at once, each sending its next as soon as its last is
// answered, and records the i-th request's latency in lat[i] when lat is not nil. It returns the first failure, after
// which no client sends another.
func (s *benchServer) drive(n int, row benchServeRow, lat []time.Duration) error {
	var next atomic.Int64
	var first atomic.Pointer[error]
	var wg sync.WaitGroup
	for range benchServeClients {
		wg.Go(func() {
			for {
				i := next.Add(1) - 1
				if i >= int64(n) || first.Load() != nil {
					return
				}
				t0 := time.Now()
				if err := s.get(row); err != nil {
					first.CompareAndSwap(nil, &err)
					return
				}
				if lat != nil {
					lat[i] = time.Since(t0)
				}
			}
		})
	}
	wg.Wait()
	if err := first.Load(); err != nil {
		return *err
	}
	return nil
}

// benchPercentile is the p-th percentile of sorted, by nearest rank.
func benchPercentile(sorted []time.Duration, p int) time.Duration {
	i := (len(sorted)*p + 99) / 100
	return sorted[max(i, 1)-1]
}

// BenchmarkServeConcurrent is C5's cost figure: requests per second and p50/p99 latency for `burroughs serve` under
// benchServeClients concurrent clients, over p3svc's / at the default ceiling and p3hold's /hello at the default and
// at --max-instance-tasks 8 (benchServeRows). See the file's header.
func BenchmarkServeConcurrent(b *testing.B) {
	b.Setenv("BURROUGHS_COMPONENTS", "")
	b.Setenv("BURROUGHS_ASYNC", "1")
	for _, row := range benchServeRows() {
		// One serve a row, made at the row's first run and kept across the runs the framework makes to size b.N, so a
		// run's timer starts on a warm pool; a row the -bench pattern does not select makes none.
		var s *benchServer
		b.Run(row.name(), func(b *testing.B) {
			if s == nil {
				s = startBenchServer(b, row)
			}
			lat := make([]time.Duration, b.N)
			runtime.GC() // the timed region starts on a collected heap (R1's rule)
			b.ReportAllocs()
			b.ResetTimer()
			t0 := time.Now()
			err := s.drive(b.N, row, lat)
			elapsed := time.Since(t0)
			b.StopTimer()
			if err != nil {
				b.Fatal(err)
			}
			slices.Sort(lat)
			b.ReportMetric(float64(b.N)/elapsed.Seconds(), "req/s")
			b.ReportMetric(float64(benchPercentile(lat, 50).Nanoseconds()), "p50-ns")
			b.ReportMetric(float64(benchPercentile(lat, 99).Nanoseconds()), "p99-ns")
		})
		if s != nil {
			if err := s.close(); err != nil {
				b.Errorf("%s: serve's stop: %v", row.name(), err)
			}
		}
	}
}
