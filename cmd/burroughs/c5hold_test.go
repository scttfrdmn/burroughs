// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// C5's files (#1430), v0.17.0's witness, beside C4's in the fork's witness directory: p3hold, F15's witness service
// (#1428), an ordinary Go net/http service built as the fork's GOOS=wasip3 reactor, which serves N tasks on one
// instance, and its two committed readings: arm N's, stock go1.26.9 native, and arm O's, wasmtime 49.0.3 `serve` at its
// default reuse (forkp3/PROVENANCE, "E3's witness service").
const (
	c5Wasm            = c2Dir + "/p3hold.wasm"
	c5Reading         = c2Dir + "/p3hold.reading"
	c5WasmtimeReading = c2Dir + "/p3hold-wasmtime.reading"
)

// c5Sources are p3hold's three committed sources, each under the name F15's builds give it: the handlers, which every
// build compiles, serve_native.go (//go:build !wasip3: http.Serve on argv[1], the state directory argv[2]) and
// serve_reactor.go (//go:build wasip3: wasihttp.Handle, the state directory the preopen /state).
var c5Sources = map[string]string{
	"main.go":          c2Dir + "/p3hold.go.txt",
	"serve_native.go":  c2Dir + "/p3hold_serve_native.go.txt",
	"serve_reactor.go": c2Dir + "/p3hold_serve_reactor.go.txt",
}

// c5GoMod is F15's go.mod, whose sha256 PROVENANCE records (293d0a3c...3520): the module path is in the bytes.
const c5GoMod = "module f15witness\n\ngo 1.26\n"

// c5Guard bounds every wait of C5's runs: a server's address line, a hold's record, each response with its body, and
// serve's return after its stop. It is serveGuard, a harness hang guard and not a measurement, scaled under -race, so a
// run that parks fails at its place. The source client bounds the same waits at 10 s.
const c5Guard = serveGuard

// c5Runs is how many times TestC5BurroughsServeMatchesTheReadings runs each arm, each run a fresh state directory and
// a fresh `burroughs serve`: the plan's 10 of 10 (#1422, row 8), asserted rather than recorded. What can differ
// between runs is an interleaving (where a hold lands, whether a task has exited before the next request arrives,
// whether a departure's abort lands before a body's end), and one run samples one. On an Apple M4 Pro a run took 0.8
// to 1.3 s plain and 10 to 13 s under -race (each run logs its own), so the two arms cost about 21 s and 230 s. C4
// kept to three runs for that price (c4Runs); C5 is the release's witness, and the plan's figure is its claim.
const c5Runs = 10

// c5WasmtimeRows are the lines where a Burroughs arm reads as arm O, wasmtime's, and not as arm N, stock Go's: F14's
// rows, as forkp3/PROVENANCE names them for F15's Burroughs reading of these bytes (lines 161, 183 and 194, "as O
// does"). /remote is three lines: its content-length at 194, and its body's two at 196 and 197.
var c5WasmtimeRows = map[int]string{
	161: "/trailers-out without TE: no trailers, hyper's rule, both engines",
	183: "/continue: informational [100], since the WIT has no interim response",
	194: "/remote: content-length 30, since the WIT has no peer address",
	196: "/remote: its body's length and sha",
	197: `/remote: its body, "remote address present: false"`,
}

// c5NativeRows are the lines where the two readings differ and a Burroughs arm reads as arm N (PROVENANCE's table of
// the arms' differences, F15's Burroughs reading).
var c5NativeRows = map[int]string{
	153: "/trailers-out with TE: trailers: Burroughs sends the undeclared X-Late, which wasmtime's hyper drops",
	177: "/status: the cancel record's content-length 40: Burroughs ends /cancel's context at its client's departure",
	179: "/status: its body's length and sha",
	180: `/status: its body, "cancel: context ended: context canceled"; on wasmtime no channel reaches the handler`,
}

// c5MarkersLine is line 8, the holds' markers: "POST /hold x8, one at a time: parked, markers [1 2 3 4 5 6 7 8]" in
// both readings, and c5DefaultMarkers for an arm at the default ceiling, F15's Burroughs reading of one task per
// instance (PROVENANCE: "differs from N in line 8, markers [1 1 1 1 1 1 1 1]").
const (
	c5MarkersLine    = 8
	c5SharedMarkers  = "POST /hold x8, one at a time: parked, markers [1 2 3 4 5 6 7 8]"
	c5DefaultMarkers = "POST /hold x8, one at a time: parked, markers [1 1 1 1 1 1 1 1]"
)

// c5Released is a released hold's response as the client prints it, arm N's lines 32 to 38: the line that released it,
// and its context still alive. A hold placed on another instance is released and must read it.
const c5Released = `  its response: status 200 "200 OK"
  header Content-Type: ["text/plain; charset=utf-8"]
  content-length 49
  trailer keys before the body: []
  body 49 bytes sha 032ab7e6cf1015be, ok
  body "hold released by \"release\\n\"; context alive true\n"
  trailers after the body: []
`

// c5GuestLines are the prefixes of every line p3hold writes to its stderr, which serve's stderr carries after its
// address line: anything else there (a diagnosis, a trap's message, the guest's own "f15witness: record" failure) is
// not the guest's answer to the client.
var c5GuestLines = []string{"hello: instance ", "hold: waiting ", "hold: released (k ", "hold: gone (k "}

// c5ReadReadings reads the two committed readings and asks them their premises: 199 lines each, the markers line
// [1 2 3 4 5 6 7 8] in both, a difference on exactly the rows named here, and the released response arm N prints.
// **And it asks the comparison itself** (c5Diffs): arm O's reading, served at ceiling 8, must differ on c5NativeRows
// alone, and arm N's on c5WasmtimeRows alone, so a line no row names fails and a named one passes.
func c5ReadReadings(t *testing.T) (native, wasmtime []string) {
	t.Helper()
	nb, err := os.ReadFile(c5Reading)
	if err != nil {
		t.Fatalf("the committed reading is missing: %v", err)
	}
	ob, err := os.ReadFile(c5WasmtimeReading)
	if err != nil {
		t.Fatalf("the committed reading is missing: %v", err)
	}
	native, wasmtime = c4Lines(nb), c4Lines(ob)
	if len(native) != 199 || len(wasmtime) != 199 {
		t.Fatalf("p3hold.reading has %d lines and p3hold-wasmtime.reading %d; F15's client prints 199", len(native),
			len(wasmtime))
	}
	for i := range native {
		_, o := c5WasmtimeRows[i+1]
		_, n := c5NativeRows[i+1]
		if (native[i] != wasmtime[i]) != (o || n) {
			t.Fatalf("the readings' line %d: arm N %q, arm O %q; PROVENANCE records them differing on F15's rows alone",
				i+1, native[i], wasmtime[i])
		}
	}
	if native[c5MarkersLine-1] != c5SharedMarkers || wasmtime[c5MarkersLine-1] != c5SharedMarkers {
		t.Fatalf("the readings' line 8: arm N %q, arm O %q; want %q in both", native[7], wasmtime[7], c5SharedMarkers)
	}
	if n := strings.Count(string(nb), c5Released); n != 15 {
		t.Fatalf("arm N prints the released response %d times; the client releases 15 holds", n)
	}
	for _, c := range []struct {
		arm   string
		lines []string
		want  map[int]string
	}{{"arm O", wasmtime, c5NativeRows}, {"arm N", native, c5WasmtimeRows}} {
		var at []int
		for _, d := range c5Diffs(c.lines, native, wasmtime, false, 199) {
			at = append(at, d.line)
		}
		var want []int
		for l := range c.want {
			want = append(want, l)
		}
		sort.Ints(want)
		if fmt.Sprint(at) != fmt.Sprint(want) {
			t.Fatalf("%s's reading, compared as a Burroughs arm at ceiling 8, differs at lines %v; want %v", c.arm, at,
				want)
		}
	}
	return native, wasmtime
}

// c5Diff is one line where a Burroughs arm's stdout is not what it must be.
type c5Diff struct {
	line            int
	got, want, from string
}

// c5Diffs compares a Burroughs arm's stdout with the readings, up to limit lines: each line arm N's, except
// c5WasmtimeRows, which are arm O's, and line 8 at the default ceiling (apart), which is c5DefaultMarkers.
func c5Diffs(got, native, wasmtime []string, apart bool, limit int) []c5Diff {
	var ds []c5Diff
	for i := range max(len(got), len(native)) {
		var g, want string
		if i < len(got) {
			g = got[i]
		}
		from := "arm N"
		if i < len(native) {
			want = native[i]
		}
		if why, ok := c5WasmtimeRows[i+1]; ok {
			want, from = wasmtime[i], "arm O ("+why+")"
		}
		if apart && i+1 == c5MarkersLine {
			want, from = c5DefaultMarkers, "F15's Burroughs reading of one task per instance"
		}
		if g != want && len(ds) < limit {
			ds = append(ds, c5Diff{line: i + 1, got: g, want: want, from: from})
		}
	}
	return ds
}

// c5Stderr is a server's stderr, read line by line as it is written: serve's, its address line first and then the
// guest's, or arm N's process's. The places a hold is sent at are read here.
type c5Stderr struct {
	mu    sync.Mutex
	lines []string
	more  chan struct{} // closed and replaced at each line, and at the end
	ended bool
	read  chan struct{} // closed once the reader has returned, at the writer's close
}

// readC5Stderr reads r to its end in a goroutine of its own, so a writer is never held by an unread pipe.
func readC5Stderr(r io.Reader) *c5Stderr {
	s := &c5Stderr{more: make(chan struct{}), read: make(chan struct{})}
	go func() {
		defer close(s.read)
		br := bufio.NewReader(r)
		for {
			line, err := br.ReadString('\n')
			s.mu.Lock()
			if line != "" {
				s.lines = append(s.lines, strings.TrimSuffix(line, "\n"))
			}
			s.ended = err != nil
			close(s.more)
			s.more = make(chan struct{})
			s.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return s
}

// The ends of a wait on a server's stderr that are not its line.
var (
	errC5Guard       = errors.New("not within the guard")
	errC5StderrEnded = errors.New("the server's stderr ended first")
	errC5Answered    = errors.New("its response came first")
)

// wait returns the first line that match accepts, waiting for it under deadline. It ends without one at the guard, at
// the stderr's end, and once stop is closed, after one more look.
func (s *c5Stderr) wait(deadline time.Time, stop <-chan struct{}, match func(string) bool) (string, error) {
	guard := time.NewTimer(time.Until(deadline)) // a harness hang guard
	defer guard.Stop()
	stopped := false
	for i := 0; ; {
		s.mu.Lock()
		for ; i < len(s.lines); i++ {
			if match(s.lines[i]) {
				l := s.lines[i]
				s.mu.Unlock()
				return l, nil
			}
		}
		ended, more := s.ended, s.more
		s.mu.Unlock()
		switch {
		case ended:
			return "", errC5StderrEnded
		case stopped:
			return "", errC5Answered
		}
		select {
		case <-more:
		case <-stop:
			stopped, stop = true, nil
		case <-guard.C:
			return "", errC5Guard
		}
	}
}

// snapshot is every line read so far.
func (s *c5Stderr) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.lines)
}

// c5Mode is how the client places its eight sequential holds.
type c5Mode int

const (
	// c5Join is ceiling 8's, and arm N's: each hold must join the ones held, its record "hold: waiting k" for the k-th,
	// and a hold placed on another instance, a first there, is released and sent again (c5Place).
	c5Join c5Mode = iota
	// c5Apart is the default ceiling's: each hold is a first of an instance of its own, its record "hold: waiting 1".
	c5Apart
)

// c5Placement is the test log's account of one hold's placement: how many times it was sent before its record named
// its place. It is never on stdout, whose lines are the source client's.
type c5Placement struct{ hold, attempts int }

// The rest of this file's client half is F15's client, p3holdclient.go.txt, in-test, as internal/component's f15Client
// is and as c4Client is p3svc's: the same requests in the same order, and its stdout the source's byte for byte on
// every path that matches a reading. What it changes:
//
//   - **where it waits**: a hold's record is waited for at the guest's stderr line, printed just after the record is
//     written, never by the source's 20 ms poll of the state directory, and every bound is c5Guard, a hang guard, where
//     the source bounds at 10 s. A bound reached prints what the source prints, with its bound named;
//   - **where a hold goes**, at ceiling 8 (c5Place): one sent while the last is not yet parked can rightly land on
//     another instance, and it is released and sent again;
//   - **the last hold's body is ended with an error** where the source closes it, so its server never reads a clean
//     end (#1463, internal/component's f15Client at the same step).

func c5Say(out io.Writer, format string, args ...any) { fmt.Fprintf(out, format+"\n", args...) }

func c5Sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:8]) }

func c5Pattern(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7+i>>11) ^ seed
	}
	return b
}

// c5Kind is the client's kind: an error printed by what it is.
func c5Kind(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected-EOF"
	case errors.Is(err, io.EOF):
		return "EOF"
	case strings.Contains(err.Error(), "connection reset"):
		return "reset"
	}
	return "other"
}

func c5Keys(h http.Header) []string {
	ks := []string{}
	for k := range h {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func c5Pairs(h http.Header) string {
	var ps []string
	for _, k := range c5Keys(h) {
		ps = append(ps, k+"="+strings.Join(h[k], ","))
	}
	return "[" + strings.Join(ps, " ") + "]"
}

func c5Head(w io.Writer, label string, resp *http.Response, headers ...string) {
	fmt.Fprintf(w, "%s: status %d %q\n", label, resp.StatusCode, resp.Status)
	for _, h := range headers {
		fmt.Fprintf(w, "  header %s: %q\n", h, resp.Header.Values(h))
	}
	fmt.Fprintf(w, "  content-length %d\n", resp.ContentLength)
	fmt.Fprintf(w, "  trailer keys before the body: %q\n", c5Keys(resp.Trailer))
}

func c5Show(w io.Writer, label string, resp *http.Response, err error, headers ...string) {
	if err != nil {
		fmt.Fprintf(w, "%s: error %s\n", label, c5Kind(err))
		return
	}
	defer resp.Body.Close()
	c5Head(w, label, resp, headers...)
	b, err := io.ReadAll(resp.Body)
	fmt.Fprintf(w, "  body %d bytes sha %s, %s\n", len(b), c5Sum(b), c5Kind(err))
	if len(b) <= 512 {
		fmt.Fprintf(w, "  body %q\n", b)
	}
	fmt.Fprintf(w, "  trailers after the body: %s\n", c5Pairs(resp.Trailer))
}

// c5Stream is /stream: the head and chunk 1 arrive at the handler's Flush; the client says it read chunk 1, through
// the request body, and only then does the handler write chunk 2. So chunk 1 read is a piece of a response read before
// its handler has returned.
func c5Stream(out io.Writer, c *http.Client, base, label string) {
	pr, pw := io.Pipe()
	req, _ := http.NewRequest(http.MethodPost, base+"/stream", pr)
	resp, err := c.Do(req) //nolint:bodyclose // closed below, after the first chunk's read and the rest's
	if err != nil {
		c5Say(out, "%s: error %s", label, c5Kind(err))
		pw.Close()
		return
	}
	c5Head(out, label, resp, "Content-Type")
	first := make(chan []byte, 1)
	go func() {
		b := make([]byte, len("chunk 1\n"))
		n, _ := io.ReadFull(resp.Body, b)
		first <- b[:n]
	}()
	select {
	case got := <-first:
		c5Say(out, "  read %q, then signalled", got)
		io.WriteString(pw, "read chunk 1\n")
		pw.Close()
	case <-time.After(c5Guard):
		c5Say(out, "  chunk 1 not read within %v of the head; the client ends its body", c5Guard)
		pw.Close()
		c5Say(out, "  then read %q", <-first)
	}
	rest, err := io.ReadAll(resp.Body)
	c5Say(out, "  then %q, %s", rest, c5Kind(err))
	resp.Body.Close()
}

// errC5ClientGone ends the last hold's request body (#1463): a body read that fails, so the transport writes no last
// chunk. Its text is no kind c5Kind names, so Do's error, whichever of it and the cancel's the transport returns, reads
// "other", as the readings have it.
var errC5ClientGone = errors.New("c5: the hold's client went")

// c5Hold is one /hold request in flight: its k, its body's writable end, its client's cancel, and its response as
// printed once it has come.
type c5Hold struct {
	k      string
	pw     *io.PipeWriter
	cancel context.CancelFunc
	done   chan struct{} // closed once resp is printed
	resp   string
}

func (h *c5Hold) release() {
	io.WriteString(h.pw, "release\n")
	h.pw.Close()
}

// await is h's response as printed, or, at deadline, the source's line saying it had not come, and whether it came.
func (h *c5Hold) await(deadline time.Time) (string, bool) {
	select {
	case <-h.done:
		return h.resp, true
	case <-time.After(time.Until(deadline)):
		return fmt.Sprintf("  its response: not come within %v of its release\n", c5Guard), false
	}
}

// shown is await's printing alone, the source's await.
func (h *c5Hold) shown(deadline time.Time) string {
	s, _ := h.await(deadline)
	return s
}

// c5Open puts hold k in flight: a POST of /hold?k=k whose body the client holds open.
func c5Open(c *http.Client, base, k string) *c5Hold {
	pr, pw := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, base+"/hold?k="+k, pr)
	h := &c5Hold{k: k, pw: pw, cancel: cancel, done: make(chan struct{})}
	go func() {
		var b strings.Builder
		resp, err := c.Do(req)
		c5Show(&b, "  its response", resp, err, "Content-Type")
		h.resp = b.String()
		close(h.done)
	}()
	return h
}

// c5Marker is hold h's marker, N in its record "hold: waiting N": how many /hold handlers were waiting in its instance
// as it recorded, itself included. It waits for the guest's stderr line, "hold: waiting N (k K, instance ...)", which
// the handler prints just after writing the record, and then reads the record, hold-K in the state directory, which
// must say the same. **Neither is a park**: the handler records before it reads its body (PROVENANCE).
func c5Marker(stderr *c5Stderr, stateDir string, h *c5Hold, deadline time.Time) (int, error) {
	key := " (k " + h.k + ", "
	line, err := stderr.wait(deadline, h.done, func(l string) bool {
		return strings.HasPrefix(l, "hold: waiting ") && strings.Contains(l, key)
	})
	switch {
	case errors.Is(err, errC5Answered):
		return 0, fmt.Errorf("answered before it recorded that it waits:\n%s", h.resp)
	case err != nil:
		return 0, fmt.Errorf("its record's line on the server's stderr: %w (c5Guard, %v)", err, c5Guard)
	}
	s, _ := strings.CutPrefix(line, "hold: waiting ")
	s, _, _ = strings.Cut(s, " ")
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("its line %q names no count", line)
	}
	b, err := os.ReadFile(filepath.Join(stateDir, "hold-"+h.k))
	if err != nil {
		return 0, fmt.Errorf("its record, after its line %q: %w", line, err)
	}
	if want := fmt.Sprintf("hold: waiting %d\n", n); string(b) != want {
		return 0, fmt.Errorf("its record reads %q where its line %q says %q", b, line, want)
	}
	return n, nil
}

// c5Place puts the i-th sequential hold (from 1) in flight beside the i-1 held, and returns it with its marker.
//
// **At ceiling 8 (c5Join) the marker must reach i**: i handlers waiting in one instance at once, the guest's own count,
// which only a pool that admitted i tasks into one instance can produce. The record is written before the handler parks
// (PROVENANCE), and nothing a client can see says that it has parked, so a hold sent then can find the last one's task
// still running, and the turn rule (ADR 0148) then rightly places it on another instance, where it is a first: "hold:
// waiting 1". Such a hold is released, by its body's own line, read answered, and sent again under a new k. **The
// attempts are bounded by the hang guard alone, never by a count**, and the verdict is the marker. A pool whose ceiling
// is 8 takes the hold beside the held once their tasks have parked and the instance the last first landed on has been
// given back, since its admission's first rule (ADR 0148, HTTPServer.take) then has the holds' instance alone to
// choose; nothing the client sends wakes a held task, so once parked they stay parked, and each attempt's round trip
// gives the other instance time to be given back. A pool whose ceiling never left one never takes it, so its hold 2 is
// a first on every attempt until the guard. That is why this is a place and not a sample (grave #1360's shape, E3's
// "joined within 8 tries"): how many attempts a run takes is the interleaving's, and goes to the log; whether the
// marker reaches i is the pool's. What it does not show is that the pool is quick to share: a pool that took the hold
// only on some later attempt passes too, and the in-package rows (TestEightHoldsParkInOneInstance) read the place itself.
//
// **At the default ceiling (c5Apart) every hold is a first**, sent once: a marker above 1 is two tasks in one instance.
// No hold is released before the eighth has recorded, so eight firsts are eight instances.
func c5Place(c *http.Client, base, stateDir string, stderr *c5Stderr, i int, mode c5Mode) (*c5Hold, int, int, error) {
	deadline := time.Now().Add(c5Guard) // a harness hang guard, the placement's only bound
	// neverJoined is the guard's verdict once firsts attempts have each been a first of another instance: the place
	// was not reached, and how the attempt in flight at the guard stood.
	neverJoined := func(firsts int, then string) error {
		return fmt.Errorf("hold %d: not placed beside the %d held within %v: each of its %d attempt(s) before the "+
			"guard was a first of another instance, its record \"hold: waiting 1\", which is what a ceiling that never "+
			"reached the pool reads; %s", i, i-1, c5Guard, firsts, then)
	}
	for attempt := 1; ; attempt++ {
		k := strconv.Itoa(i)
		if attempt > 1 {
			k += "-" + strconv.Itoa(attempt)
		}
		h := c5Open(c, base, k)
		n, err := c5Marker(stderr, stateDir, h, deadline)
		switch {
		case errors.Is(err, errC5Guard) && attempt > 1:
			return nil, 0, attempt, neverJoined(attempt-1, fmt.Sprintf("the next, k %s, had not recorded", k))
		case err != nil:
			return nil, 0, attempt, fmt.Errorf("hold %d, attempt %d (k %s): %w", i, attempt, k, err)
		case mode == c5Apart && n == 1, mode == c5Join && n == i:
			return h, n, attempt, nil
		case mode == c5Apart:
			return nil, 0, attempt, fmt.Errorf("hold %d: its record reads \"hold: waiting %d\" at the default ceiling, "+
				"where every hold is a first of an instance of its own: %d tasks shared one instance", i, n, n)
		case n != 1:
			return nil, 0, attempt, fmt.Errorf("hold %d, attempt %d (k %s): its record reads \"hold: waiting %d\", "+
				"where beside the %d held it reads %d, and as a first of another instance 1", i, attempt, k, n, i-1, i)
		}
		// A first, on another instance: released, and sent again.
		h.release()
		got, came := h.await(deadline)
		switch {
		case !came:
			return nil, 0, attempt, neverJoined(attempt, fmt.Sprintf("the last, k %s, released, had not been "+
				"answered", k))
		case got != c5Released:
			return nil, 0, attempt, fmt.Errorf("hold %d, attempt %d (k %s), a first of another instance, released, read:\n%s"+
				"where a released hold reads:\n%s", i, attempt, k, got, c5Released)
		case time.Now().After(deadline):
			return nil, 0, attempt, neverJoined(attempt, "the last was answered as released")
		}
	}
}

// c5Client is p3holdclient.go.txt's main, in-test: its stdout, for a server at base whose state directory is stateDir
// and whose stderr is stderr, with its eight sequential holds placed by mode (c5Place). It returns the placements for
// the log, and an error for a hold the guard ended before its place, with stdout so far.
func c5Client(base, stateDir string, stderr *c5Stderr, mode c5Mode) ([]byte, []c5Placement, error) {
	var out bytes.Buffer
	c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, ExpectContinueTimeout: c5Guard}}
	defer c.CloseIdleConnections()

	resp, err := c.Get(base + "/hello") //nolint:bodyclose // c5Show closes it, as at every call below
	c5Show(&out, "GET /hello, before the holds", resp, err, "Content-Type")

	const n = 8
	holds := make([]*c5Hold, n)
	got := make([]int, n)
	placed := make([]c5Placement, n)
	for i := range holds {
		h, marker, attempts, perr := c5Place(c, base, stateDir, stderr, i+1, mode)
		placed[i] = c5Placement{hold: i + 1, attempts: attempts}
		if perr != nil {
			return out.Bytes(), placed, perr
		}
		holds[i], got[i] = h, marker
	}
	c5Say(&out, "POST /hold x%d, one at a time: parked, markers %v", n, slices.Sorted(slices.Values(got)))
	first, last := 0, 0
	for i := range got {
		if got[i] < got[first] {
			first = i
		}
		if got[i] >= got[last] {
			last = i
		}
	}
	if first == last {
		last = (first + 1) % n
	}

	resp, err = c.Get(base + "/hello") //nolint:bodyclose // c5Show closes it
	c5Show(&out, "GET /hello, while the holds are parked", resp, err, "Content-Type")
	c5Stream(&out, c, base, "POST /stream, while the holds are parked")

	// **The body is ended with an error, not closed** (#1463; internal/component's f15Client says why at length). A
	// close lets the transport's write loop send the chunked body's last chunk, and if that runs before the cancel is
	// seen the server reads a clean end with its client still there. A body read that fails ends the write loop with no
	// last chunk and the connection closed by the client, so the server learns of the departure from the connection
	// alone, after which no response can reach Do.
	holds[last].cancel()
	holds[last].pw.CloseWithError(errC5ClientGone)
	c5Say(&out, "the last hold to park: its client goes")
	fmt.Fprint(&out, holds[last].shown(time.Now().Add(c5Guard)))
	resp, err = c.Get(base + "/holdstatus") //nolint:bodyclose // c5Show closes it
	c5Show(&out, "GET /holdstatus", resp, err, "Content-Type")

	holds[first].release()
	c5Say(&out, "the first hold to park, released")
	fmt.Fprint(&out, holds[first].shown(time.Now().Add(c5Guard)))
	var rest []*c5Hold
	for i, h := range holds {
		if i != first && i != last {
			rest = append(rest, h)
		}
	}
	for _, h := range rest {
		h.release()
	}
	deadline := time.Now().Add(c5Guard)
	c5Say(&out, "the other %d, released", len(rest))
	for _, h := range rest {
		fmt.Fprint(&out, h.shown(deadline))
	}

	// Eight more at once, k 9 to 16. Where a burst lands is the host's (ADR 0148: unspecified), so their markers go to
	// the state directory, as the source writes them, and stdout says only that all eight recorded.
	burst := make([]*c5Hold, n)
	for i := range burst {
		burst[i] = c5Open(c, base, strconv.Itoa(n+1+i))
	}
	deadline = time.Now().Add(c5Guard)
	got = make([]int, n)
	all := true
	for i, h := range burst {
		m, merr := c5Marker(stderr, stateDir, h, deadline)
		if merr != nil {
			all = false
			continue
		}
		got[i] = m
	}
	if !all {
		c5Say(&out, "POST /hold x%d at once: not every handler recorded within %v: %v", n, c5Guard, got)
	}
	_ = os.WriteFile(filepath.Join(stateDir, "burst-markers"), fmt.Appendf(nil, "%v\n", slices.Sorted(slices.Values(got))), 0o644)
	c5Say(&out, "POST /hold x%d, at once: all parked %v", n, all)
	for _, h := range burst {
		h.release()
	}
	deadline = time.Now().Add(c5Guard)
	c5Say(&out, "the %d, released", n)
	for _, h := range burst {
		fmt.Fprint(&out, h.shown(deadline))
	}

	c5Stream(&out, c, base, "POST /stream")

	for _, te := range []bool{true, false} {
		req, _ := http.NewRequest(http.MethodGet, base+"/trailers-out", nil)
		label := "GET /trailers-out without TE"
		if te {
			req.Header.Set("TE", "trailers")
			label = "GET /trailers-out with TE: trailers"
		}
		resp, err = c.Do(req) //nolint:bodyclose // c5Show closes it
		c5Show(&out, label, resp, err, "Content-Type", "Trailer")
	}

	up := c5Pattern(100_000+7, 0x5a)
	req, _ := http.NewRequest(http.MethodPost, base+"/trailers-in", io.MultiReader(bytes.NewReader(up)))
	req.Trailer = http.Header{"X-Up-Sum": {c5Sum(up)}, "X-Up-Count": {strconv.Itoa(len(up))}}
	c5Say(&out, "POST /trailers-in: sending %d bytes sha %s", len(up), c5Sum(up))
	resp, err = c.Do(req) //nolint:bodyclose // c5Show closes it
	c5Show(&out, "POST /trailers-in", resp, err, "Content-Type")

	resp, err = c.Get(base + "/cancel") //nolint:bodyclose // closed below, after the line's read
	if err != nil {
		c5Say(&out, "GET /cancel: error %s", c5Kind(err))
	} else {
		c5Head(&out, "GET /cancel", resp, "Content-Type")
		read := make(chan string, 1)
		go func() {
			line := make([]byte, len("waiting for the context\n"))
			n, rerr := io.ReadFull(resp.Body, line)
			read <- fmt.Sprintf("%q (%s)", line[:n], c5Kind(rerr))
		}()
		select {
		case got := <-read:
			c5Say(&out, "  read %s, then the client goes", got)
		case <-time.After(c5Guard):
			c5Say(&out, "  the line not read within %v of the head; the client goes", c5Guard)
		}
		resp.Body.Close()
	}
	resp, err = c.Get(base + "/status") //nolint:bodyclose // c5Show closes it
	c5Show(&out, "GET /status", resp, err, "Content-Type")

	var got1xx []int
	got100 := false
	trace := &httptrace.ClientTrace{
		Got1xxResponse: func(code int, _ textproto.MIMEHeader) error { got1xx = append(got1xx, code); return nil },
		Got100Continue: func() { got100 = true },
	}
	body := c5Pattern(70_000, 0xa5)
	req, _ = http.NewRequestWithContext(httptrace.WithClientTrace(context.Background(), trace), http.MethodPost,
		base+"/continue", bytes.NewReader(body))
	req.Header.Set("Expect", "100-continue")
	c5Say(&out, "POST /continue: sending %d bytes sha %s", len(body), c5Sum(body))
	resp, err = c.Do(req) //nolint:bodyclose // c5Show closes it
	c5Say(&out, "POST /continue: informational %v, 100 Continue %v", got1xx, got100)
	c5Show(&out, "POST /continue", resp, err, "Content-Type", "Link")

	resp, err = c.Get(base + "/remote") //nolint:bodyclose // c5Show closes it
	c5Show(&out, "GET /remote", resp, err, "Content-Type")

	c5Say(&out, "done")
	return out.Bytes(), placed, nil
}

// c5Attempts names the placements that took more than one attempt, for the log.
func c5Attempts(ps []c5Placement) string {
	var parts []string
	for _, p := range ps {
		if p.attempts > 1 {
			parts = append(parts, fmt.Sprintf("hold %d in %d", p.hold, p.attempts))
		}
	}
	if len(parts) == 0 {
		return "every hold placed at its first attempt"
	}
	return strings.Join(parts, ", ") + " attempts"
}

// requireC5Stderr asks a server's stderr, once it has ended: its address line first, then the guest's lines alone
// (c5GuestLines), and the last hold's account of its departure, which the readings leave to stderr. **That account is
// the client's step's premise** (#1463): the hold's body must read as cut, never as a clean end, which is a client
// still there when it wrote.
func requireC5Stderr(t *testing.T, arm string, lines []string) {
	t.Helper()
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "Serving HTTP on http://127.0.0.1:") {
		t.Fatalf("%s's stderr begins %q, where its first line is \"Serving HTTP on http://ADDR/\"", arm, lines)
	}
	var gone []string
	for i, l := range lines[1:] {
		if !slices.ContainsFunc(c5GuestLines, func(p string) bool { return strings.HasPrefix(l, p) }) {
			t.Errorf("%s's stderr line %d is %q, which is none of the guest's lines %q", arm, i+2, l, c5GuestLines)
		}
		if strings.HasPrefix(l, "hold: gone (k ") {
			gone = append(gone, l)
		}
	}
	switch {
	case len(gone) != 1:
		t.Errorf("%s's stderr has %d departure line(s) %q, where one hold's client goes", arm, len(gone), gone)
	case strings.Contains(gone[0], "body EOF "):
		t.Errorf("%s: the last hold read its body's clean end, so its client was still there when it wrote: %q", arm,
			gone[0])
	}
}

// c5Serve is `burroughs serve` run in-process, through serveCmd in a goroutine, as C4's c4Serve runs it: its stop a
// channel of the test's, its stdout the component's, and its stderr read line by line (c5Stderr), its address line
// first and then the guest's.
type c5Serve struct {
	stop    chan os.Signal
	done    chan error
	stdout  syncBuffer
	stderr  *c5Stderr
	base    string // http://ADDR, from the address line
	stopped bool
	err     error
}

// startC5Serve runs `burroughs serve` with args and waits for its address line, which serve prints once its listener
// is bound: never for a duration. **No port is chosen ahead of the listen**, and p3hold dials nothing, so no row here
// has a closed port for another process to take (#1410's rule has no subject in C5).
func startC5Serve(t *testing.T, args ...string) *c5Serve {
	t.Helper()
	pr, pw := io.Pipe()
	s := &c5Serve{stop: make(chan os.Signal, 1), done: make(chan error, 1), stderr: readC5Stderr(pr)}
	go func() {
		err := serveCmd(&s.stdout, pw, args, s.stop)
		_ = pw.Close() // an io.Pipe's Close returns nil
		s.done <- err
	}()
	t.Cleanup(func() { s.close(t) })
	line, err := s.stderr.wait(time.Now().Add(c5Guard), nil, func(string) bool { return true })
	if err != nil {
		t.Fatalf("parked at serve's address line: %v (c5Guard, %v; args %q)", err, c5Guard, args)
	}
	url, ok := strings.CutPrefix(line, "Serving HTTP on ")
	if !ok || !strings.HasPrefix(url, "http://127.0.0.1:") || !strings.HasSuffix(url, "/") {
		err := s.close(t)
		t.Fatalf("serve's first line on stderr is %q, where it prints \"Serving HTTP on http://ADDR/\" once it "+
			"listens; serve returned %v", line, err)
	}
	s.base = strings.TrimSuffix(url, "/")
	return s
}

// close stops serve once, as an interrupt does, and returns what serve returned, once its stderr has ended.
func (s *c5Serve) close(t *testing.T) error {
	t.Helper()
	if s.stopped {
		return s.err
	}
	s.stopped = true
	s.stop <- os.Interrupt
	select {
	case s.err = <-s.done:
	case <-time.After(c5Guard):
		t.Fatalf("parked at serve's return: it did not return within %v of its stop", c5Guard)
	}
	select {
	case <-s.stderr.read:
	case <-time.After(c5Guard):
		t.Fatalf("parked at serve's stderr: no end within %v of its return", c5Guard)
	}
	return s.err
}

// c5Arm is one of the two configurations C5 serves p3hold in, each with its flags and its placement.
type c5Arm struct {
	name  string
	flags []string
	mode  c5Mode
}

var c5Arms = []c5Arm{
	{name: "max-instance-tasks=8", flags: []string{"--max-instance-tasks", "8"}, mode: c5Join},
	{name: "default", mode: c5Apart},
}

// runC5Serve is one run of the witness on `burroughs serve`: a fresh state directory, serve with arm's flags and the
// directory a writable /state, its line, the client, and serve's stop. serve must return nil at its stop and write
// nothing to stdout (the guest writes none), its stderr must be its address line and the guest's lines
// (requireC5Stderr), and no goroutine the run started is left.
func runC5Serve(t *testing.T, arm c5Arm) []byte {
	t.Helper()
	before := c4LiveGoroutines()
	state := t.TempDir()
	args := append(slices.Clone(arm.flags), "--scratch", state+":/state", "--addr", "127.0.0.1:0", c5Wasm)
	t0 := time.Now()
	s := startC5Serve(t, args...)
	ready := time.Since(t0)
	c0 := time.Now()
	got, placed, cerr := c5Client(s.base, state, s.stderr, arm.mode)
	client := time.Since(c0)
	serr := s.close(t)
	if cerr != nil {
		t.Fatalf("burroughs serve %q: %v\nplacements: %s; stdout so far:\n%s", args, cerr, c5Attempts(placed), got)
	}
	if serr != nil {
		t.Errorf("serve returned %v at its stop, where it returns nil", serr)
	}
	if out := s.stdout.String(); out != "" {
		t.Errorf("serve's stdout, the component's, is %q, where the guest writes nothing", out)
	}
	requireC5Stderr(t, "burroughs serve", s.stderr.snapshot())
	requireNoC4Goroutines(t, before)
	burst, _ := os.ReadFile(filepath.Join(state, "burst-markers"))
	t.Logf("burroughs serve %q: %s; %s; the burst's markers %s; ready %.2fs, client %.2fs (logged, not asserted)",
		args[:len(args)-1], c4Describe(got), c5Attempts(placed), strings.TrimSpace(string(burst)), ready.Seconds(),
		client.Seconds())
	return got
}

// TestC5BurroughsServeMatchesTheReadings is C5 (#1430), v0.17.0's witness: p3hold.wasm, F15's witness service, served
// by
//
//	burroughs serve [--max-instance-tasks 8] --scratch STATE:/state --addr 127.0.0.1:0 p3hold.wasm
//
// in-process, through serveCmd, with F15's client outside the instance (c5Client). Through the public door alone, it
// reads the four things v0.17.0's plan names (#1422, row 8): a Go net/http service that
//
//  1. **serves concurrent requests on one instance**: at --max-instance-tasks 8, eight /holds wait in one instance at
//     once, by the guest's own count, "hold: waiting 8" (c5Place's place), and line 8 reads
//     "markers [1 2 3 4 5 6 7 8]", arm N's and arm O's; at the default ceiling each is a first of an instance of its
//     own, and line 8 reads "markers [1 1 1 1 1 1 1 1]", F15's Burroughs reading of one task per instance;
//  2. **streams a response its client reads in pieces before the handler returns**: /stream's chunk 1, read before
//     the handler, waiting on the client's signal, writes chunk 2 (lines 16 to 21, and 140 to 145);
//  3. **sends and reads trailers**: /trailers-out with TE: trailers (lines 146 to 153, arm N's, the undeclared one
//     included) and /trailers-in's echo of the request's (lines 162 to 169);
//  4. **sees its client's departure end its request context**: the gone hold's "context canceled" (lines 22 to 30) and
//     the record /cancel's handler wrote when its client went (lines 170 to 181).
//
// Each arm runs c5Runs times. Its stdout must be p3hold.reading's (arm N, stock Go native) on every line but F14's
// rows (c5WasmtimeRows), which are p3hold-wasmtime.reading's (arm O), and at the default line 8; c5ReadReadings asks
// the readings and the comparison their premises first. Each run also asks serve's own record (runC5Serve). The
// default arm's stdout is F15's Burroughs reading of one task per instance (PROVENANCE's 9da80998...) byte for byte.
//
// The neuters, each made with the editor, run and reverted (2026-12-01, darwin/arm64). Those in
// internal/component/hostserve.go are recorded here, at the witness that read them, since each site's own NEUTER
// comments name the internal witnesses that read it first; serve.go's two are at its MaxInstanceTasks line as well.
//
// NEUTER, run: serve passing no MaxInstanceTasks (serve.go). The arm at 8 fails at hold 2, at the guard: "hold 2: not
// placed beside the 1 held within 1m0s: each of its 10127 attempt(s) before the guard was a first of another
// instance, its record "hold: waiting 1", which is what a ceiling that never reached the pool reads". The default arm
// passes, as it must: it is the state the neuter makes.
// NEUTER, run: serve passing MaxInstanceTasks 8 whatever the flag says (serve.go). The default arm fails 10 of 10 at
// hold 3: "its record reads "hold: waiting 2" at the default ceiling, where every hold is a first of an instance of
// its own". Hold 2, sent before hold 1 parked, is a first elsewhere, and hold 3 joins one of the two. Nothing makes
// this a certainty: the default arm's claim is a safety claim, and its falsification target is the arm at 8.
// NEUTER, run (harness): c5Place taking a first of another instance as placed, with no second attempt. The arm at 8
// fails 10 of 10 at hold 3: "its record reads "hold: waiting 2", where beside the 2 held it reads 3".
// NEUTER, run: copyBody (hostserve.go) flushing only a declared length's last bytes, so a chunk the guest flushes waits
// in net/http's buffer. The arm at 8 fails at line 20, /stream's "chunk 1 not read within 1m0s of the head; the client
// ends its body", where arm N reads `read "chunk 1\n", then signalled`: the piece is read only once the handler ends.
// NEUTER, run: copyBody writing no trailers. Both arms fail at line 153 alone, "trailers after the body: [X-Count=
// X-Sum=]", the declared names with no values, where arm N has "[X-Count=3 X-Late=undeclared X-Sum=f2aa5417cc3b75ea]".
// NEUTER, run: httpIncoming.trailersValue (hostserve.go) delivering no trailers. Both arms fail at /trailers-in's lines
// 165, 167 and 168, its echo "trailers after the body [X-Up-Count= X-Up-Sum=]", 164 bytes where arm N's is 186.
// NEUTER, run: copyBody arming no departure abort. Both arms fail at /status's lines 177, 179 and 180, "cancel: no
// record within 5s", which is arm O's line, wasmtime's, where arm N's is "cancel: context ended: context canceled".
// The gone hold still reads its context canceled (lines 22 to 30): its departure is seen at its refused write.
// NEUTER, run (harness): the source's pw.Close for the last hold's body error (#1463). Every arm fails at the
// departure's premise (requireC5Stderr), 21 of 21 with arm N: "the last hold read its body's clean end, so its client
// was still there when it wrote", its line "hold: gone (k 8-2) after 1 writes, body EOF (EOF)". Every stdout matched
// the readings, so the comparison alone could not see it.
// NEUTER, run (harness): c5Diffs naming no line. c5ReadReadings fails before any serve: "arm O's reading, compared as
// a Burroughs arm at ceiling 8, differs at lines []; want [153 177 179 180]".
func TestC5BurroughsServeMatchesTheReadings(t *testing.T) {
	t.Setenv("BURROUGHS_COMPONENTS", "")
	t.Setenv("BURROUGHS_ASYNC", "1")
	native, wasmtime := c5ReadReadings(t)
	for _, arm := range c5Arms {
		t.Run(arm.name, func(t *testing.T) {
			for i := range c5Runs {
				t.Run(fmt.Sprintf("run=%d", i+1), func(t *testing.T) {
					got := runC5Serve(t, arm)
					if ds := c5Diffs(c4Lines(got), native, wasmtime, arm.mode == c5Apart, 10); len(ds) > 0 {
						var msg []string
						for _, d := range ds {
							msg = append(msg, fmt.Sprintf("line %d:\n  burroughs: %s\n  %s: %s", d.line, d.got, d.from, d.want))
						}
						t.Fatalf("burroughs serve, %s, against the committed readings (%s):\n%s", arm.name, c4Describe(got),
							strings.Join(msg, "\n"))
					}
				})
			}
		})
	}
}

// TestC5HostServerMatchesItsReading is C5's arm N: p3hold's three sources built by stock Go, the Go running this test,
// and run as a host process, `p3hold-native 127.0.0.1:0 STATE`, as F15's harness ran it. The client is C5's (c5Client),
// placing its holds as at ceiling 8, where one process always reads "hold: waiting k" for the k-th, and its stdout must
// be p3hold.reading byte for byte. The reading is F15's, taken with go1.26.9; this arm keeps it honest wherever CI
// runs, and shows that C5's client, with its own places, prints the source client's lines.
func TestC5HostServerMatchesItsReading(t *testing.T) {
	bin, goVersion := buildForkModuleForHost(t, c5Sources, c5GoMod, "p3hold-native")
	arm := "arm N (" + goVersion + ")"
	want, err := os.ReadFile(c5Reading)
	if err != nil {
		t.Fatalf("the committed reading is missing: %v", err)
	}
	before := c4LiveGoroutines()
	state := t.TempDir()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "127.0.0.1:0", state)
	var stdout bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, pw
	if serr := cmd.Start(); serr != nil {
		t.Fatalf("%s's server did not start: %v", arm, serr)
	}
	_ = pw.Close() // the child holds its own copy; the reader ends at the child's exit
	stderr := readC5Stderr(pr)
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait() // a kill's error is the stop's own
		close(exited)
	}()
	stop := func() {
		_ = cmd.Process.Kill() // it may have exited; the wait below is the fact
		<-exited
		<-stderr.read
		_ = pr.Close()
	}
	line, err := stderr.wait(time.Now().Add(c5Guard), nil, func(string) bool { return true })
	url, ok := strings.CutPrefix(line, "Serving HTTP on ")
	if err != nil || !ok || !strings.HasSuffix(url, "/") {
		stop()
		t.Fatalf("%s's first line on stderr is %q (%v), where it prints \"Serving HTTP on http://ADDR/\" once it "+
			"listens", arm, line, err)
	}
	got, placed, cerr := c5Client(strings.TrimSuffix(url, "/"), state, stderr, c5Join)
	stop()
	if cerr != nil {
		t.Fatalf("%s: %v; stdout so far:\n%s", arm, cerr, got)
	}
	if stdout.Len() != 0 {
		t.Errorf("%s's server printed %q on stdout, where it prints nothing", arm, stdout.String())
	}
	requireC5Stderr(t, arm, stderr.snapshot())
	requireNoC4Goroutines(t, before)
	t.Logf("%s %s/%s: %s; %s", arm, runtime.GOOS, runtime.GOARCH, c4Describe(got), c5Attempts(placed))
	if !bytes.Equal(got, want) {
		t.Errorf("%s's client stdout (%s) differs from p3hold.reading (%s):\n%s", arm, c4Describe(got),
			c4Describe(want), c4FirstDiffs(arm, c4Lines(got), c4Lines(want)))
	}
}
