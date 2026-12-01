// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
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
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// F15's client against F15's two committed readings (#1429, ADR 0148's row 1): p3hold, F15's witness service, served
// at ceiling 8 and at the default, its client's stdout compared byte for byte with p3hold.reading, stock go1.26.9's
// arm N, and on F14's rows with p3hold-wasmtime.reading, wasmtime 49.0.3 serve's arm O (forkp3/PROVENANCE).

const (
	p3holdReading         = "testdata/forkp3/p3hold.reading"
	p3holdWasmtimeReading = "testdata/forkp3/p3hold-wasmtime.reading"
)

// f15BurroughsRows are the lines where a Burroughs arm reads as wasmtime's arm O, not as native's arm N: F15's
// Burroughs reading of these bytes (forkp3/PROVENANCE) differs from N at F14's rows 161, 183 and 194, as O does. The
// /remote row is three lines: its content-length, at 194, and its body's two at 196 and 197. Line 153, /trailers-out
// with TE: trailers, reads as N: Burroughs sends an undeclared trailer, which wasmtime's hyper does not.
var f15BurroughsRows = map[int]string{
	161: "/trailers-out without TE: no trailers, hyper's rule, both engines",
	183: "/continue: informational [100], since the WIT has no interim response",
	194: "/remote: content-length 30, since the WIT has no peer address",
	196: "/remote: its body's length and sha",
	197: `/remote: its body, "remote address present: false"`,
}

// f15Lines is a stdout's lines, without the empty one after its last newline.
func f15Lines(b []byte) []string { return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") }

// TestF15ClientReadsTheCommittedReadings is ADR 0148's row 1 against F15's own readings: F15's client, in-test
// (f15Client), against p3hold served at ceiling 8, its stdout p3hold.reading's byte for byte on every line but F14's
// rows (f15BurroughsRows), where it is p3hold-wasmtime.reading's. Line 8 among the first: "POST /hold x8, one at a time:
// parked, markers [1 2 3 4 5 6 7 8]", which is wasmtime's reading too. At the default ceiling the same client reads
// [1 1 1 1 1 1 1 1] there, F15's Burroughs reading of one task per instance, and line 8 is then the one other line that
// differs.
//
// **F15's client ends its last hold uncleanly**, its client gone before the answer, which retires the shared instance
// (ADR 0148): the holds left in it are released and answered there, and the requests after it go to other instances.
// TestEightHoldsParkInOneInstance releases every hold cleanly instead, and reads the instance going idle.
//
// **Not through `burroughs serve`**: the client's place for each hold is the pool's view, which the public door does
// not show. Through serve, with the hold's stderr line as the place, the same client read the markers [1 1 2 2 3 3 4 4]
// at --max-instance-tasks 8, in one local run: the line comes before the park, so the next hold found its instance's
// one task still running, and the turn rule placed it on another. F15's own client polls the record every 20 ms, and
// wasmtime's 10 of 10 rest on that interval, not on a place.
//
// NEUTER, run: the ceiling ignored, one task an instance (take's rule 1 skipped). The ceiling-8 arms read line 8 as
// the default's, "markers [1 1 1 1 1 1 1 1]", where arm N has [1 2 3 4 5 6 7 8], both gate states, and every other
// line as the readings have it.
func TestF15ClientReadsTheCommittedReadings(t *testing.T) {
	native, err := os.ReadFile(p3holdReading)
	if err != nil {
		t.Fatalf("the committed reading is missing: %v", err)
	}
	wt, err := os.ReadFile(p3holdWasmtimeReading)
	if err != nil {
		t.Fatalf("the committed reading is missing: %v", err)
	}
	nl, ol := f15Lines(native), f15Lines(wt)
	// Vacuity: F15's client prints 199 lines, and the two readings differ only on F14's rows and line 153.
	if len(nl) != 199 || len(ol) != 199 {
		t.Fatalf("p3hold.reading has %d lines and p3hold-wasmtime.reading %d; F15's client prints 199", len(nl), len(ol))
	}
	for i := range nl {
		_, f14 := f15BurroughsRows[i+1]
		if (nl[i] != ol[i]) != (f14 || i+1 == 153 || i+1 == 177 || i+1 == 179 || i+1 == 180) {
			t.Fatalf("the readings' line %d: arm N %q, arm O %q; F15 recorded them differing only on F14's rows", i+1,
				nl[i], ol[i])
		}
	}
	for _, ceiling := range []int{8, 0} {
		for _, gate := range cmThreadsStates {
			t.Run(fmt.Sprintf("ceiling=%d/cm-threads=%s", ceiling, gate), func(t *testing.T) {
				a, state := startHold(t, gate, ceiling)
				parked := func(n int) bool {
					guard := time.Now().Add(p3serveGuard) // a harness hang guard, not a measurement
					for {
						// waitHeld's place across instances (heldPlace): every instance in service parked with no event
						// waiting, n body Reads in flight, and then n tasks in service and no other.
						//
						// **The task count is what the place lacked** (#1461). F15's client sends GET /hello and then its
						// first hold, as the source does, so the first hold can join the hello's instance while the hello's
						// task, which has answered, is still counted there between its exit and its release. The instance
						// reads parked then, and at the release closes the hello's host table under the run slot, so a
						// second hold sent at a place read before it can find the instance taking that turn, and go to a
						// new one: markers [1 1 2 3 4 5 6 7], macOS CI's reading.
						if ok, _, _, _ := heldPlace(a.srv, n); ok {
							return true
						}
						if time.Now().After(guard) {
							return false
						}
						runtime.Gosched()
					}
				}
				logFrom := a.stderr.len()
				got := f15Lines(f15Client("http://"+a.addr, state, parked))
				var diffs []string
				for i := range max(len(got), len(nl)) {
					var g, want string
					if i < len(got) {
						g = got[i]
					}
					from := "arm N"
					if i < len(nl) {
						want = nl[i]
					}
					if _, ok := f15BurroughsRows[i+1]; ok {
						want, from = ol[i], "arm O"
					}
					if ceiling < 8 && i+1 == 8 {
						want = "POST /hold x8, one at a time: parked, markers [1 1 1 1 1 1 1 1]"
						from = "F15's Burroughs reading"
					}
					if g != want && len(diffs) < 10 {
						diffs = append(diffs, fmt.Sprintf("line %d:\n  burroughs: %s\n  %s: %s", i+1, g, from, want))
					}
				}
				if len(diffs) > 0 {
					t.Fatalf("F15's client at ceiling %d, against the committed readings:\n%s", ceiling,
						strings.Join(diffs, "\n"))
				}
				burst, _ := os.ReadFile(filepath.Join(state, "burst-markers"))
				// **The last hold's own account of its departure is the step's premise** (#1463), which the readings leave
				// to stderr. It came before the record /holdstatus answered with, so it is in the log already. Its body
				// must read as cut, never as a clean end: a clean end is a client still there, which the step's race let
				// through (f15Client).
				//
				// NEUTER, run (2026-12-01, darwin/arm64): the source's pw.Close for the body's error, and every arm
				// fails here, 40 of 40 at -count 10: "the last hold read its body's clean end, so its client was still
				// there when it wrote", its line "hold: gone (k 8) after 1 writes, body EOF (EOF); context ended: context
				// canceled". Its stdout matched the readings in all 40, so the comparison alone could not see it.
				gone, _, gerr := a.stderr.waitPrefix(logFrom, "hold: gone")
				switch {
				case gerr != nil:
					t.Fatalf("the last hold logged no departure: %v", gerr)
				case strings.Contains(gone, "body EOF "):
					t.Fatalf("the last hold read its body's clean end, so its client was still there when it wrote: %q", gone)
				}
				t.Logf("ceiling %d: line 8 %q; the burst's markers %q; the last hold's %q (logged, not asserted)", ceiling,
					got[7], strings.TrimSpace(string(burst)), gone)
			})
		}
	}
}

// The rest of this file is F15's client, p3holdclient.go.txt, in-test, as cmd/burroughs' c4Client is p3svc's: the
// same requests in the same order, and its stdout the source's byte for byte on every path that matches a reading.
// What it changes is where it waits: **a hold is sent at the pool's place** (f15Markers), never by the source's 20 ms
// poll of the state directory, and every bound is p3serveGuard, a hang guard, where the source bounds at 10 s. A bound
// reached prints what the source prints, with its bound named. **And the last hold's body is ended with an error**
// where the source closes it, so its server never reads a clean end (#1463, at the step).

func f15Say(out io.Writer, format string, args ...any) { fmt.Fprintf(out, format+"\n", args...) }

func f15Sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:8]) }

func f15Pattern(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7+i>>11) ^ seed
	}
	return b
}

// f15Kind is the client's kind: an error printed by what it is.
func f15Kind(err error) string {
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

func f15Keys(h http.Header) []string {
	ks := []string{}
	for k := range h {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func f15Pairs(h http.Header) string {
	var ps []string
	for _, k := range f15Keys(h) {
		ps = append(ps, k+"="+strings.Join(h[k], ","))
	}
	return "[" + strings.Join(ps, " ") + "]"
}

func f15Head(w io.Writer, label string, resp *http.Response, headers ...string) {
	fmt.Fprintf(w, "%s: status %d %q\n", label, resp.StatusCode, resp.Status)
	for _, h := range headers {
		fmt.Fprintf(w, "  header %s: %q\n", h, resp.Header.Values(h))
	}
	fmt.Fprintf(w, "  content-length %d\n", resp.ContentLength)
	fmt.Fprintf(w, "  trailer keys before the body: %q\n", f15Keys(resp.Trailer))
}

func f15Show(w io.Writer, label string, resp *http.Response, err error, headers ...string) {
	if err != nil {
		fmt.Fprintf(w, "%s: error %s\n", label, f15Kind(err))
		return
	}
	defer resp.Body.Close()
	f15Head(w, label, resp, headers...)
	b, err := io.ReadAll(resp.Body)
	fmt.Fprintf(w, "  body %d bytes sha %s, %s\n", len(b), f15Sum(b), f15Kind(err))
	if len(b) <= 512 {
		fmt.Fprintf(w, "  body %q\n", b)
	}
	fmt.Fprintf(w, "  trailers after the body: %s\n", f15Pairs(resp.Trailer))
}

func f15Stream(out io.Writer, c *http.Client, base, label string) {
	pr, pw := io.Pipe()
	req, _ := http.NewRequest(http.MethodPost, base+"/stream", pr)
	resp, err := c.Do(req) //nolint:bodyclose // closed below, after the first chunk's read and the rest's
	if err != nil {
		f15Say(out, "%s: error %s", label, f15Kind(err))
		pw.Close()
		return
	}
	f15Head(out, label, resp, "Content-Type")
	first := make(chan []byte, 1)
	go func() {
		b := make([]byte, len("chunk 1\n"))
		n, _ := io.ReadFull(resp.Body, b)
		first <- b[:n]
	}()
	select {
	case got := <-first:
		f15Say(out, "  read %q, then signalled", got)
		io.WriteString(pw, "read chunk 1\n")
		pw.Close()
	case <-time.After(p3serveGuard):
		f15Say(out, "  chunk 1 not read within %v of the head; the client ends its body", p3serveGuard)
		pw.Close()
		f15Say(out, "  then read %q", <-first)
	}
	rest, err := io.ReadAll(resp.Body)
	f15Say(out, "  then %q, %s", rest, f15Kind(err))
	resp.Body.Close()
}

// errF15ClientGone ends the last hold's request body (#1463): a body read that fails, so the transport writes no last
// chunk. Its text is no kind f15Kind names, so Do's error, whichever of it and the cancel's the transport returns, reads
// "other", as the readings have it.
var errF15ClientGone = errors.New("f15: the hold's client went")

type f15Hold struct {
	k      int
	pw     *io.PipeWriter
	cancel context.CancelFunc
	out    chan string
}

func (h *f15Hold) release() {
	io.WriteString(h.pw, "release\n")
	h.pw.Close()
}

func (h *f15Hold) await(deadline time.Time) string {
	select {
	case s := <-h.out:
		return s
	case <-time.After(time.Until(deadline)):
		return fmt.Sprintf("  its response: not come within %v of its release\n", p3serveGuard)
	}
}

func f15Open(c *http.Client, base string, k int) *f15Hold {
	pr, pw := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/hold?k=%d", base, k), pr)
	h := &f15Hold{k: k, pw: pw, cancel: cancel, out: make(chan string, 1)}
	go func() {
		var b strings.Builder
		resp, err := c.Do(req)
		f15Show(&b, "  its response", resp, err, "Content-Type")
		h.out <- b.String()
	}()
	return h
}

// f15Markers is the client's markers: the records of the n holds from k0, "hold: waiting N", each N in k order (0
// where none came), and whether all came. **The place is the pool's, not the record's**: the guest records before it
// reads its body (PROVENANCE), so a record seen, or the stderr line after it, is not yet a park, and the next hold
// sent then finds the instance's one task running and, by the turn rule, takes another instance. parked waits for
// reading holds parked in their body reads.
func f15Markers(parked func(n int) bool, reading int, dir string, k0, n int) ([]int, bool) {
	all := parked(reading)
	got := make([]int, n)
	for i := range got {
		b, err := os.ReadFile(filepath.Join(dir, "hold-"+strconv.Itoa(k0+i)))
		s, ok := strings.CutPrefix(string(b), "hold: waiting ")
		if err != nil || !ok || !strings.HasSuffix(s, "\n") {
			all = false
			continue
		}
		v, err := strconv.Atoi(strings.TrimSuffix(s, "\n"))
		if err != nil || v <= 0 {
			all = false
			continue
		}
		got[i] = v
	}
	return got, all
}

// f15Client is p3holdclient.go.txt's main, in-test: its stdout, for a server at base whose state directory is
// stateDir. parked is the place a hold is sent at: n holds parked in their body reads (f15Markers).
func f15Client(base, stateDir string, parked func(n int) bool) []byte {
	var out bytes.Buffer
	c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, ExpectContinueTimeout: p3serveGuard}}
	defer c.CloseIdleConnections()

	resp, err := c.Get(base + "/hello") //nolint:bodyclose // f15Show closes it, as at every call below
	f15Show(&out, "GET /hello, before the holds", resp, err, "Content-Type")

	const n = 8
	holds := make([]*f15Hold, n)
	for i := range holds {
		holds[i] = f15Open(c, base, i+1)
		f15Markers(parked, i+1, stateDir, i+1, 1)
	}
	got, all := f15Markers(parked, n, stateDir, 1, n)
	if !all {
		f15Say(&out, "POST /hold x%d: not every handler recorded within %v: %v", n, p3serveGuard, got)
	}
	f15Say(&out, "POST /hold x%d, one at a time: parked, markers %v", n, slices.Sorted(slices.Values(got)))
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

	resp, err = c.Get(base + "/hello") //nolint:bodyclose // f15Show closes it
	f15Show(&out, "GET /hello, while the holds are parked", resp, err, "Content-Type")
	f15Stream(&out, c, base, "POST /stream, while the holds are parked")

	// **The body is ended with an error, not closed** (#1463). The source cancels and then closes the body, and the two
	// race in Go's transport (go1.26's persistConn): the close lets the write loop send the chunked body's last chunk,
	// and if that runs before roundTrip has seen the cancel and closed the connection, the server reads a clean end with
	// its client still there. The hold then writes "still holding", as for a client gone, and Do returns that response
	// if its head arrives first, which macOS CI read at line 23: status 200 where the readings have an error. Neither
	// cancelling alone nor closing the body after Do returns can take the race away, since Do waits for the write loop
	// (mapRoundTripError's writeLoopDone) and the write loop waits on the body: under either, the request hung until
	// the guard. A body read that fails ends the write loop with no last chunk written and the connection closed by the
	// client (writeLoop's pc.close), so whichever runs first, the server never reads a clean end: it learns of the
	// departure from the connection alone, after which no response can reach Do. The handler reads its body cut,
	// writes once, and its context ends at the refused write, "context canceled", the record the readings have. Under
	// the source's close it read a clean end, 40 of 40 locally, and wrote once to a client still connected. How the body
	// ended is not in the readings: the guest prints it to stderr, since wasmtime 49.0.3 answered it either way from run
	// to run (p3hold.go.txt's /hold).
	holds[last].cancel()
	holds[last].pw.CloseWithError(errF15ClientGone)
	f15Say(&out, "the last hold to park: its client goes")
	fmt.Fprint(&out, holds[last].await(time.Now().Add(p3serveGuard)))
	resp, err = c.Get(base + "/holdstatus") //nolint:bodyclose // f15Show closes it
	f15Show(&out, "GET /holdstatus", resp, err, "Content-Type")

	holds[first].release()
	f15Say(&out, "the first hold to park, released")
	fmt.Fprint(&out, holds[first].await(time.Now().Add(p3serveGuard)))
	var rest []*f15Hold
	for i, h := range holds {
		if i != first && i != last {
			rest = append(rest, h)
		}
	}
	for _, h := range rest {
		h.release()
	}
	deadline := time.Now().Add(p3serveGuard)
	f15Say(&out, "the other %d, released", len(rest))
	for _, h := range rest {
		fmt.Fprint(&out, h.await(deadline))
	}

	burst := make([]*f15Hold, n)
	for i := range burst {
		burst[i] = f15Open(c, base, n+1+i)
	}
	got, all = f15Markers(parked, n, stateDir, n+1, n)
	if !all {
		f15Say(&out, "POST /hold x%d at once: not every handler recorded within %v: %v", n, p3serveGuard, got)
	}
	_ = os.WriteFile(filepath.Join(stateDir, "burst-markers"), fmt.Appendf(nil, "%v\n", slices.Sorted(slices.Values(got))), 0o644)
	f15Say(&out, "POST /hold x%d, at once: all parked %v", n, all)
	for _, h := range burst {
		h.release()
	}
	deadline = time.Now().Add(p3serveGuard)
	f15Say(&out, "the %d, released", n)
	for _, h := range burst {
		fmt.Fprint(&out, h.await(deadline))
	}

	f15Stream(&out, c, base, "POST /stream")

	for _, te := range []bool{true, false} {
		req, _ := http.NewRequest(http.MethodGet, base+"/trailers-out", nil)
		label := "GET /trailers-out without TE"
		if te {
			req.Header.Set("TE", "trailers")
			label = "GET /trailers-out with TE: trailers"
		}
		resp, err = c.Do(req) //nolint:bodyclose // f15Show closes it
		f15Show(&out, label, resp, err, "Content-Type", "Trailer")
	}

	up := f15Pattern(100_000+7, 0x5a)
	req, _ := http.NewRequest(http.MethodPost, base+"/trailers-in", io.MultiReader(bytes.NewReader(up)))
	req.Trailer = http.Header{"X-Up-Sum": {f15Sum(up)}, "X-Up-Count": {strconv.Itoa(len(up))}}
	f15Say(&out, "POST /trailers-in: sending %d bytes sha %s", len(up), f15Sum(up))
	resp, err = c.Do(req) //nolint:bodyclose // f15Show closes it
	f15Show(&out, "POST /trailers-in", resp, err, "Content-Type")

	resp, err = c.Get(base + "/cancel") //nolint:bodyclose // closed below, after the line's read
	if err != nil {
		f15Say(&out, "GET /cancel: error %s", f15Kind(err))
	} else {
		f15Head(&out, "GET /cancel", resp, "Content-Type")
		read := make(chan string, 1)
		go func() {
			line := make([]byte, len("waiting for the context\n"))
			n, rerr := io.ReadFull(resp.Body, line)
			read <- fmt.Sprintf("%q (%s)", line[:n], f15Kind(rerr))
		}()
		select {
		case got := <-read:
			f15Say(&out, "  read %s, then the client goes", got)
		case <-time.After(p3serveGuard):
			f15Say(&out, "  the line not read within %v of the head; the client goes", p3serveGuard)
		}
		resp.Body.Close()
	}
	resp, err = c.Get(base + "/status") //nolint:bodyclose // f15Show closes it
	f15Show(&out, "GET /status", resp, err, "Content-Type")

	var got1xx []int
	got100 := false
	trace := &httptrace.ClientTrace{
		Got1xxResponse: func(code int, _ textproto.MIMEHeader) error { got1xx = append(got1xx, code); return nil },
		Got100Continue: func() { got100 = true },
	}
	body := f15Pattern(70_000, 0xa5)
	req, _ = http.NewRequestWithContext(httptrace.WithClientTrace(context.Background(), trace), http.MethodPost,
		base+"/continue", bytes.NewReader(body))
	req.Header.Set("Expect", "100-continue")
	f15Say(&out, "POST /continue: sending %d bytes sha %s", len(body), f15Sum(body))
	resp, err = c.Do(req) //nolint:bodyclose // f15Show closes it
	f15Say(&out, "POST /continue: informational %v, 100 Continue %v", got1xx, got100)
	f15Show(&out, "POST /continue", resp, err, "Content-Type", "Link")

	resp, err = c.Get(base + "/remote") //nolint:bodyclose // f15Show closes it
	f15Show(&out, "GET /remote", resp, err, "Content-Type")

	f15Say(&out, "done")
	return out.Bytes()
}
