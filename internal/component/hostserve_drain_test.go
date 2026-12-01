// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// ADR 0149's witnesses (#1445): a request body ServeHTTP answered without reading is drained where net/http will not
// drain it, a declared-length body on a connection that closes after the reply, so the close is not a reset. Each reads
// a connection's end only once the server has closed it: **a place**, the server's own http.StateClosed, and not a
// duration.

// p3svcWasm is v0.16.0's committed Go service (forkp3/PROVENANCE), C4's guest.
const p3svcWasm = "testdata/forkp3/p3svc.wasm"

// unreadBodyLen is C4's /proxy-post body's length, which p3svc with no preopen answers without reading (#1445).
const unreadBodyLen = 200_011

// serverCloses is a server's record of the connections it has closed, by their client's address, for a witness that
// waits for that place.
type serverCloses struct{ ch chan string }

func newServerCloses() *serverCloses { return &serverCloses{ch: make(chan string, 64)} }

// hook is the server's ConnState. httptest calls it holding the server's lock, so it never waits: a witness waits for
// one connection at a time, so a full record is a witness's leak and not the hook's to wait out.
func (sc *serverCloses) hook(c net.Conn, s http.ConnState) {
	if s != http.StateClosed {
		return
	}
	select {
	case sc.ch <- c.RemoteAddr().String():
	default:
	}
}

// wait waits, up to the guard, for the server to close the connection whose client end is c.
func (sc *serverCloses) wait(c net.Conn) error {
	want := c.LocalAddr().String()
	guard := time.NewTimer(p3serveGuard) // a harness hang guard, not a measurement
	defer guard.Stop()
	for {
		select {
		case got := <-sc.ch:
			if got == want {
				return nil
			}
		case <-guard.C:
			return fmt.Errorf("the server did not close the connection within %s", p3serveGuard)
		}
	}
}

// connEnd names how a client's read of a connection ended: "EOF", the server's FIN, or a reset, or the error.
func connEnd(err error) string {
	switch {
	case err == nil:
		return "EOF"
	case errors.Is(err, syscall.ECONNRESET):
		return "a reset"
	}
	return "an error: " + err.Error()
}

// closedExchange sends head and then body on a connection of its own, the whole request from a goroutine of its own
// so a server that reads none of it cannot hold the client, waits for the server to close the connection, and then
// reads the connection to its end. It returns the response as read, how the read ended, and the write's error.
func closedExchange(t *testing.T, a *serveArm, sc *serverCloses, head string, body []byte) (string, error, error) {
	t.Helper()
	c, err := a.dial()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	wrote := make(chan error, 1)
	go func() {
		_, werr := c.Write(append([]byte(head), body...))
		wrote <- werr
	}()
	if err := sc.wait(c); err != nil {
		t.Fatal(err)
	}
	got, end := io.ReadAll(c)
	return string(got), end, <-wrote
}

// responseOf is the status line and body of the one response raw holds, or why it holds none.
func responseOf(raw string) (status, body string, err error) {
	resp, err := http.ReadResponse(bufio.NewReader(strings.NewReader(raw)), nil)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.Status, string(b), err
}

// TestAnUnreadBodyOnAClosingConnectionIsDrainedSoItEndsCleanly is ADR 0149's witness 1, #1445's shape off Windows:
// each row POSTs unreadBodyLen bytes with a Content-Length and `Connection: close`, as C4's client does, to a guest that
// answers without reading them, and once the server has closed the connection reads it to its end, which must be the
// whole response and then EOF. The rows are p3svc with no preopen at /proxy-post (the Go guest and C4's own shape: a
// chunked 500), p3serve at /hello (a guest that never consumes its body: a chunked 200), and p3serve at /trap (the
// page, with a Content-Length, from a task that ended before its answer).
//
// **Windows is the platform that loses the response**: it discards a client's unread bytes at a reset, so C4's client
// read the 500 with no body once, and the body without its chunked terminator once. macOS and Linux hand the client its
// bytes first, so here the reset shows only past the response's end, and that is the place this witness reads.
//
// NEUTER, run (2026-12-01, darwin/arm64): drain nothing (drainUnread's record), and every row fails, both gate states,
// its whole response read and then a reset. On e08a117's engine, before the repair, it failed 200 of 200 runs, plain
// and under -race. An early build of the repair skipped a body its instance's stop had aborted, and /trap alone failed:
// its task trapped first, so ServeHTTP's finish closed the instance, whose stop aborted the body (ADR 0149's correction).
func TestAnUnreadBodyOnAClosingConnectionIsDrainedSoItEndsCleanly(t *testing.T) {
	type row struct{ path, host, status, body string }
	fixtures := []struct {
		wasm     string
		loadOnce bool
		rows     []row
	}{
		{p3svcWasm, true, []row{{"/proxy-post", "p3svc.test", "500 Internal Server Error", "config: not-exist\n"}}},
		{p3serveWasm, false, []row{
			{"/hello", "p3serve.test", "200 OK", "hello, Method::Post /hello"},
			{"/trap", "p3serve.test", "500 Internal Server Error", servePage},
		}},
	}
	body := bytes.Repeat([]byte{0x3c}, unreadBodyLen)
	for _, gate := range cmThreadsStates {
		for _, f := range fixtures {
			sc := newServerCloses()
			a := startServed(t, gate, servedFixture{wasm: f.wasm, loadOnce: f.loadOnce, connState: sc.hook})
			for _, r := range f.rows {
				t.Run(fmt.Sprintf("cm-threads=%s%s", gate, r.path), func(t *testing.T) {
					head := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n",
						r.path, r.host, len(body))
					raw, end, werr := closedExchange(t, a.serveArm, sc, head, body)
					status, got, rerr := responseOf(raw)
					if end != nil || rerr != nil || status != r.status || got != r.body {
						t.Fatalf("POST %s with %d bytes it never reads, on a closing connection: once the server had "+
							"closed it, the client read %d bytes ending in %s: status %q, body %q (%v); want %q, %q, "+
							"and then EOF (the request's write: %v)", r.path, len(body), len(raw), connEnd(end), status,
							got, rerr, r.status, r.body, werr)
					}
					if werr != nil {
						t.Fatalf("POST %s: the connection ended cleanly, and the request's write failed: %v", r.path, werr)
					}
				})
			}
		}
	}
}

// TestADrainStopsAtNetHTTPsBound is ADR 0149's witness 2: a body past the drain's bound is not read to its end. Its
// client declares 2 MiB, sends 300 KiB, and holds the connection open with the rest unsent, and the server must close
// the connection: the drain stops at serveDrainMax+1 bytes, net/http's own bound, and the close resets over what is
// left, as net/http's does past it. What the client reads after the close is not asked. It passes on the engine
// before the repair too, which drained nothing: it is the bound's witness, not the repair's.
//
// NEUTER, run (2026-12-01, darwin/arm64): drain without the bound, and both gate states fail at the guard, the server
// not closing the connection within 1m0s (drainUnread's record).
func TestADrainStopsAtNetHTTPsBound(t *testing.T) {
	for _, gate := range cmThreadsStates {
		t.Run("cm-threads="+gate, func(t *testing.T) {
			sc := newServerCloses()
			a := startServed(t, gate, servedFixture{wasm: p3serveWasm, connState: sc.hook})
			c, err := a.dial()
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			wrote := make(chan error, 1)
			go func() {
				head := fmt.Sprintf("POST /hello HTTP/1.1\r\nHost: p3serve.test\r\nContent-Length: %d\r\n"+
					"Connection: close\r\n\r\n", 2<<20)
				_, werr := c.Write(append([]byte(head), bytes.Repeat([]byte{0x3c}, 300<<10)...))
				wrote <- werr
			}()
			if err := sc.wait(c); err != nil {
				t.Fatalf("a 2 MiB body of which 300 KiB was sent and the rest held: %v, where a drain stops at "+
					"net/http's 256 KiB", err)
			}
			c.Close()
			<-wrote // ended by the reset or the close, whichever came first; not asked
		})
	}
}

// TestNetHTTPsOwnDrainIsLeftAfterTheResponsesEnd is ADR 0149's witness 3: every body but a declared-length one on a
// closing connection is net/http's to drain, after the response's end, and is not drained ahead of it. Each row's
// client sends its body only once it has read the response's end, which only a drain after that end lets arrive:
//
//   - a declared-length body on a keep-alive connection, and then a second request on that connection, answered;
//   - a chunked body on a closing connection, which then ends cleanly.
//
// It passes on the engine before the repair, whose net/http drained both. NEUTER, run (2026-12-01, darwin/arm64):
// drain every body (option (a′)), and all four fail, each reading /hello's body and then an i/o timeout at the guard
// where its end should be (drainUnread's record).
func TestNetHTTPsOwnDrainIsLeftAfterTheResponsesEnd(t *testing.T) {
	const n = 1000
	for _, gate := range cmThreadsStates {
		t.Run("cm-threads="+gate, func(t *testing.T) {
			sc := newServerCloses()
			a := startServed(t, gate, servedFixture{wasm: p3serveWasm, connState: sc.hook})
			withheld := func(t *testing.T, head string) (net.Conn, *bufio.Reader) {
				t.Helper()
				c, err := a.dial()
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { c.Close() })
				if _, werr := io.WriteString(c, head); werr != nil {
					t.Fatal(werr)
				}
				br := bufio.NewReader(c)
				resp, err := http.ReadResponse(br, nil)
				if err != nil {
					t.Fatalf("the response's head, with the body withheld: %v", err)
				}
				defer resp.Body.Close()
				if b, err := io.ReadAll(resp.Body); err != nil || resp.StatusCode != http.StatusOK {
					t.Fatalf("the response's end, with the body withheld: %s %q, %v; want 200 and its end", resp.Status,
						b, err)
				}
				return c, br
			}
			t.Run("keep-alive", func(t *testing.T) {
				c, br := withheld(t, fmt.Sprintf("POST /hello HTTP/1.1\r\nHost: p3serve.test\r\nContent-Length: %d\r\n\r\n",
					n))
				if _, err := io.WriteString(c, strings.Repeat("<", n)+
					"GET /hello HTTP/1.1\r\nHost: p3serve.test\r\nConnection: close\r\n\r\n"); err != nil {
					t.Fatal(err)
				}
				resp, err := http.ReadResponse(br, nil)
				if err != nil {
					t.Fatalf("a second request on the connection, after the first's body: %v", err)
				}
				defer resp.Body.Close()
				if b, err := io.ReadAll(resp.Body); err != nil || string(b) != "hello, Method::Get /hello" {
					t.Fatalf("the second request read %s %q, %v; want 200 and its greeting", resp.Status, b, err)
				}
			})
			t.Run("closing-chunked", func(t *testing.T) {
				c, br := withheld(t, "POST /hello HTTP/1.1\r\nHost: p3serve.test\r\nTransfer-Encoding: chunked\r\n"+
					"Connection: close\r\n\r\n")
				if _, err := fmt.Fprintf(c, "%x\r\n%s\r\n0\r\n\r\n", n, strings.Repeat("<", n)); err != nil {
					t.Fatal(err)
				}
				if err := sc.wait(c); err != nil {
					t.Fatal(err)
				}
				if rest, err := io.ReadAll(br); err != nil || len(rest) != 0 {
					t.Fatalf("after the response and its chunked body, the connection read %q and ended in %s; want "+
						"nothing and then EOF", rest, connEnd(err))
				}
			})
		})
	}
}

// TestADrainLiftsTheDeadlineThatEndedAReadInFlight is ADR 0149's witness 4: a body whose Read was in flight when a read
// deadline in the past ended it is still drained once its client has sent it, so the connection ends cleanly. Two acts
// set that deadline, and each is an arm: finish, ServeHTTP's own, and abort, which an instance's stop calls for the
// bodies it holds (hostHTTP.stop) when ServeHTTP's finish is the one that closes the instance, before the body's own
// finish runs. No served fixture has a body Read in flight at either place, so the handler is the witness's own, over
// an httpIncoming as ServeHTTP's is: it starts a Read its client cannot satisfy, the client having sent the head
// alone, and once that Read is in flight answers with a fixed length, ends the Read by the arm's act, finishes the
// body, and drains once its client has read the response and sent its declared body.
//
// NEUTER, run (2026-12-01, darwin/arm64): lift nothing, and both arms fail 5 of 5 with a reset (liftCut's record);
// record no cut at abort, and by=abort alone fails 5 of 5 with a reset (abort's record).
func TestADrainLiftsTheDeadlineThatEndedAReadInFlight(t *testing.T) {
	for _, arm := range []string{"finish", "abort"} {
		t.Run("by="+arm, func(t *testing.T) { cutRead(t, arm) })
	}
}

// cutRead is one arm of TestADrainLiftsTheDeadlineThatEndedAReadInFlight.
func cutRead(t *testing.T, arm string) {
	t.Helper()
	const n = 100_000
	sc := newServerCloses()
	sent := make(chan struct{})
	send := sync.OnceFunc(func() { close(sent) }) // also deferred, so a witness that fails first releases the handler
	// The premise, as the handler read it: "" for a Read the arm's act ended, or why not. **It is read from the Read's
	// own error, a deadline exceeded, and never from the cut record** the mechanism keeps, so a neuter of that record
	// fails at the connection's end and not here.
	cut := make(chan string, 1)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.EnableFullDuplex() // HTTP/1, which has it, as ServeHTTP's
		b := &httpIncoming{body: r.Body, trailer: r.Trailer, rc: rc}
		read := make(chan error, 1)
		go func() {
			_, err := b.Read(make([]byte, 512)) // ended by the arm's act, which is what the witness reads
			read <- err
		}()
		guard := time.Now().Add(p3serveGuard) // a harness hang guard, not a measurement
		for inFlight := false; !inFlight; {
			b.mu.Lock()
			inFlight = b.reading
			b.mu.Unlock()
			if !inFlight && time.Now().After(guard) {
				cut <- "the body's Read was not in flight within the guard"
				return
			}
			runtime.Gosched()
		}
		w.Header().Set("Content-Length", "2")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok") // the client reads it, which is what is asked
		_ = rc.Flush()
		var rerr error
		if arm == "abort" {
			b.abort(nil) // the body has no producer, so this ends the Read and nothing else
			rerr = <-read
		}
		b.finish()
		if arm == "finish" {
			rerr = <-read
		}
		if !errors.Is(rerr, os.ErrDeadlineExceeded) {
			cut <- fmt.Sprintf("the Read in flight ended with %v, where %s's deadline in the past ends it", rerr, arm)
			return
		}
		cut <- ""
		select {
		case <-sent:
		case <-time.After(p3serveGuard): // a harness hang guard
			return
		}
		drainUnread(r, b)
	})
	ts := httptest.NewUnstartedServer(h)
	ts.Config.ConnState = sc.hook
	ts.Start()
	defer ts.Close()
	c, err := net.DialTimeout("tcp", ts.Listener.Addr().String(), p3serveGuard)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	defer send() // registered last, so it runs before the connection's and the server's closes
	_ = c.SetDeadline(time.Now().Add(p3serveGuard))
	if _, werr := fmt.Fprintf(c, "POST /cut HTTP/1.1\r\nHost: cut.test\r\nContent-Length: %d\r\nConnection: close\r\n\r\n",
		n); werr != nil {
		t.Fatal(werr)
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("the response's head: %v", err)
	}
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || string(b) != "ok" {
		t.Fatalf("the response read %q, %v; want ok", b, err)
	}
	if why := <-cut; why != "" {
		t.Fatalf("the witness's premise does not hold: %s", why)
	}
	if _, err := c.Write(bytes.Repeat([]byte{0x3c}, n)); err != nil {
		t.Fatalf("the declared body, sent once the response was read: %v", err)
	}
	send()
	if err := sc.wait(c); err != nil {
		t.Fatal(err)
	}
	if rest, end := io.ReadAll(br); end != nil || len(rest) != 0 {
		t.Fatalf("a body whose Read %s ended, sent once its response was read: after the close the connection read "+
			"%d more bytes and ended in %s, where the drain reads it and the close is a FIN", arm, len(rest),
			connEnd(end))
	}
}

// TestNoBodyIsDrainedOnceTheServerIsClosing is ADR 0149's witness 5: once Close has begun, no body is drained, so a
// server that is closing is not held by a client that holds its body open. The client POSTs to p3hold's /cancel, which
// answers, flushes a line, and waits for its context without reading its body, with a declared length on a closing
// connection. It sends ten bytes of that body and holds the rest. **The place** is the answer's line read by the
// client: the handler is waiting with no Read of its body in flight, so Close's let-go sets no read deadline that would
// end a drain on its own. Close then cancels the task, which ends, and the server must close the connection with the
// client still holding its body.
//
// NEUTER, run (2026-12-01, darwin/arm64): drop ServeHTTP's closing test, and both gate states fail at the guard, the
// server not closing the connection within 1m0s, with Close done (ServeHTTP's record).
func TestNoBodyIsDrainedOnceTheServerIsClosing(t *testing.T) {
	for _, gate := range cmThreadsStates {
		t.Run("cm-threads="+gate, func(t *testing.T) {
			sc := newServerCloses()
			a := startServed(t, gate, servedFixture{
				wasm: p3holdWasm, loadOnce: true, connState: sc.hook,
				preopens: []Preopen{{Host: t.TempDir(), Guest: "/state", Writable: true}},
			})
			c, err := a.dial()
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if _, werr := io.WriteString(c, "POST /cancel HTTP/1.1\r\nHost: p3hold.test\r\nContent-Length: 1000\r\n"+
				"Connection: close\r\n\r\n"+strings.Repeat("<", 10)); werr != nil {
				t.Fatal(werr)
			}
			br := bufio.NewReader(c)
			resp, err := http.ReadResponse(br, nil) //nolint:bodyclose // its connection is closed by the defer
			if err != nil {
				t.Fatalf("/cancel's response head: %v", err)
			}
			if line, err := bufio.NewReader(resp.Body).ReadString('\n'); err != nil || line != "waiting for the context\n" {
				t.Fatalf("/cancel's first line read %q, %v; want its wait's", line, err)
			}
			if !a.srv.Close(time.Now().Add(p3serveGuard)) {
				t.Fatalf("Close did not see /cancel's task end within its bound")
			}
			if err := sc.wait(c); err != nil {
				t.Fatalf("%v, with Close done and the client holding 990 bytes of its declared body: a server that "+
					"is closing drains nothing", err)
			}
		})
	}
}
