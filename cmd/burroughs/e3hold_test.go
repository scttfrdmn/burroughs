// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// serve's --max-instance-tasks (#1429, ADR 0148, Scott's ruling): ComponentConfig.MaxInstanceTasks at the CLI. The
// pool's rows are internal/component's (hostserve_ceiling_test.go, f15client_test.go); these read the flag's syntax
// and that it reaches the pool.

// TestServeRefusesAMaxInstanceTasksBelowOne reads serve's --max-instance-tasks: the most requests one instance serves
// at once, so 0 and -1 are usage errors that name the flag, refused before anything listens.
//
// NEUTER, run: drop serve's refusal, and 0 is served, "Serving HTTP on ..." printed and exit 0 at the stop, where it
// wants 2: 0 is ComponentConfig's default, so nothing after the flag refuses it.
func TestServeRefusesAMaxInstanceTasksBelowOne(t *testing.T) {
	t.Setenv("BURROUGHS_ASYNC", "1")
	for _, n := range []string{"0", "-1"} {
		var stdout, stderr syncBuffer
		// The stop is delivered already, so a serve that did listen returns at once rather than serving for ever.
		stop := make(chan os.Signal, 1)
		stop <- os.Interrupt
		code := exitCode(serveCmd(&stdout, &stderr, []string{
			"--addr", "127.0.0.1:0", "--max-instance-tasks", n,
			p3serveWasm,
		}, stop))
		got := stderr.String()
		if code != exitUsage || !strings.Contains(got, "--max-instance-tasks is "+n) || strings.Contains(got, "Serving HTTP") {
			t.Fatalf("--max-instance-tasks %s: exit %d, stderr %q; want %d (usage), naming the flag, before any address",
				n, code, got, exitUsage)
		}
	}
}

// servePark is ADR 0148's WAT reactor: its first task in an instance parks on a wake only the instance's next task
// delivers, and says so on stderr just before it parks.
const (
	serveParkWasm   = "../../internal/component/testdata/servepark/servepark.wasm"
	serveParkParked = "servepark: the first task is parked"
)

// parkServe is `burroughs serve` run in-process through serveCmd, its stderr's lines after the address line counted
// as servepark's parked lines.
type parkServe struct {
	stop   chan os.Signal
	done   chan error
	base   string
	mu     sync.Mutex
	parked int
	more   chan struct{} // closed and replaced at each parked line
}

// startParkServe runs serve with args and waits for its address line.
func startParkServe(t *testing.T, args ...string) *parkServe {
	t.Helper()
	pr, pw := io.Pipe()
	s := &parkServe{stop: make(chan os.Signal, 1), done: make(chan error, 1), more: make(chan struct{})}
	go func() {
		err := serveCmd(io.Discard, pw, args, s.stop)
		_ = pw.Close() // an io.Pipe's Close returns nil
		s.done <- err
	}()
	first := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(pr)
		line := ""
		if sc.Scan() {
			line = sc.Text()
		}
		first <- line
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), serveParkParked) {
				s.mu.Lock()
				s.parked++
				close(s.more)
				s.more = make(chan struct{})
				s.mu.Unlock()
			}
		}
	}()
	var line string
	select {
	case line = <-first:
	case <-time.After(serveGuard):
		t.Fatalf("parked at serve's address line: nothing on stderr within %v (args %q)", serveGuard, args)
	}
	url, ok := strings.CutPrefix(line, "Serving HTTP on ")
	if !ok {
		t.Fatalf("serve's first line on stderr is %q, where it prints \"Serving HTTP on http://ADDR/\"", line)
	}
	s.base = strings.TrimSuffix(url, "/")
	t.Cleanup(func() {
		s.stop <- os.Interrupt
		select {
		case <-s.done: // a stop with tasks parked ends them; what serve reports is its Close's
		case <-time.After(serveGuard):
			t.Errorf("parked at serve's return: it did not return within %v of its stop", serveGuard)
		}
	})
	return s
}

// lines is how many first tasks have said they are parked, and the channel the next line closes.
func (s *parkServe) lines() (int, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.parked, s.more
}

// park is a GET of servepark, its response read in the background: its status and x-task.
func (s *parkServe) park() <-chan string {
	out := make(chan string, 1)
	go func() {
		c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		defer c.CloseIdleConnections()
		resp, err := c.Get(s.base + "/")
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

// TestServeSharesAnInstanceUpToItsCeiling reads that --max-instance-tasks reaches the pool (ADR 0148), through
// servepark. **At the default**, a second request cannot join the first's instance, so it is a first of a second
// instance, and says so: the place is its own parked line, and neither is answered. **At 2**, the first is answered,
// as "first", once a later request joins its instance and wakes it.
//
// **The reactor's line comes before its park**, as anything a guest prints must, so the request sent after it may
// find the instance's one task still running, and the turn rule then places it on another instance, where it is a
// first. The arm at 2 absorbs that: it sends requests one at a time, each once the one before has parked or been
// answered, and the next request pairs with whichever first is parked, so the first is answered within a few. At the
// default no request can pair with any, and the arm fails at its bound, every request a first of its own instance.
//
// NEUTER, run: serve passing no MaxInstanceTasks, so the pool's ceiling is the default. The arm at 2 fails at its
// bound, "8 requests sent, 8 parked as firsts, and the first never answered", and the default arm passes.
func TestServeSharesAnInstanceUpToItsCeiling(t *testing.T) {
	t.Setenv("BURROUGHS_ASYNC", "1")
	t.Run("default", func(t *testing.T) {
		s := startParkServe(t, "--addr", "127.0.0.1:0", serveParkWasm)
		r1 := s.park()
		waitParkedLines(t, s, 1)
		r2 := s.park()
		waitParkedLines(t, s, 2) // the place: the second request is a first too, on an instance of its own
		select {
		case got := <-r1:
			t.Fatalf("at the default, the first request was answered %s, with its wake on no instance", got)
		case got := <-r2:
			t.Fatalf("at the default, the second request was answered %s, a first with no second", got)
		default:
		}
	})
	t.Run("max-instance-tasks=2", func(t *testing.T) {
		s := startParkServe(t, "--max-instance-tasks", "2", "--addr", "127.0.0.1:0", serveParkWasm)
		r1 := s.park()
		waitParkedLines(t, s, 1)
		const bound = 8
		for sent := 2; ; sent++ {
			if sent > bound {
				n, _ := s.lines()
				t.Fatalf("%d requests sent, %d parked as firsts, and the first never answered: no request joined a "+
					"parked first's instance", bound, n)
			}
			_, more := s.lines() // before the send, so the line its task may say is not missed
			ri := s.park()
			select {
			case got := <-r1:
				if got != "200 first" {
					t.Fatalf("the first request was answered %s; want 200, x-task first", got)
				}
				t.Logf("the first was answered once %d request(s) had been sent", sent)
				return
			case <-ri: // a second, which woke a first that was not the first request's
			case <-more: // a first of its own instance: it found no parked instance below the ceiling
			case <-time.After(serveGuard): // a harness hang guard
				t.Fatalf("request %d was neither answered nor parked within %v", sent, serveGuard)
			}
		}
	})
}

// waitParkedLines waits, under the guard, until n first tasks have said they are parked.
func waitParkedLines(t *testing.T, s *parkServe, n int) {
	t.Helper()
	guard := time.After(serveGuard) // a harness hang guard
	for {
		got, more := s.lines()
		if got >= n {
			return
		}
		select {
		case <-more:
		case <-guard:
			t.Fatalf("%d first task(s) said they are parked within %v; want %d", got, serveGuard, n)
		}
	}
}
