// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// tcpPeer is a test's TCP peer on 127.0.0.1: a listener, the port of a listener it bound and closed (a connect to it
// is refused), and what it does with each connection it accepts.
type tcpPeer struct {
	ln     net.Listener
	port   int
	closed int
	mu     sync.Mutex
	conns  []net.Conn
	// accepted counts the connections accepted, and down is set by shut, under mu: an accept after it is closed
	// unlogged, so nothing is logged once the test can have ended.
	accepted int
	down     bool
	gotEOF   chan struct{} // closed when a drain peer has read a connection to the end, once (eofOnce)
	eofOnce  sync.Once
	drains   sync.WaitGroup // a drain peer's readers
	// received carries a paced peer's count of the bytes it read, once its read has ended.
	received chan int64
}

// The peers' behaviours: echo is build.sh's (echo until the peer's write half shuts, then close), drain reads to the
// end and then holds the connection open without writing, silent accepts and never reads, and paced is
// tcp-send-tail.reading's peer: a small receive buffer, its write half shut at once, then reads of pacedReadSize
// bytes with pacedReadGap between them, to the end, counted.
const (
	peerEcho = iota
	peerDrain
	peerSilent
	peerPaced
)

// The paced peer's read size and gap, tcp-send-tail.reading's: at most 1 MB/s, slower than the guests that write
// to it, so the host still holds bytes the guest was told it wrote when the guest exits.
const (
	pacedReadSize = 4096
	pacedReadGap  = 4 * time.Millisecond
)

func startPeer(t *testing.T, mode int) *tcpPeer {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	gone, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	p := &tcpPeer{
		ln: ln, port: ln.Addr().(*net.TCPAddr).Port, closed: gone.Addr().(*net.TCPAddr).Port,
		gotEOF: make(chan struct{}), received: make(chan int64, 1),
	}
	_ = gone.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if mode == peerDrain {
				p.drains.Add(1) // before accepted moves, so a witness that has read the count may Wait
			}
			p.mu.Lock()
			if p.down {
				p.mu.Unlock()
				if mode == peerDrain {
					p.drains.Done()
				}
				_ = c.Close() // accepted as shut closed the listener; nobody reads it
				return
			}
			p.conns = append(p.conns, c)
			p.accepted++
			// **A drain peer expects one connection, and logs any other** (#1410). A second one is a stray: another
			// process's connect to a port it had freed as its own closed port, which this listener has since taken.
			// Logged under mu, which shut takes, so never after the test.
			if mode == peerDrain && p.accepted > 1 {
				t.Logf("startPeer: the drain peer on port %d accepted connection %d, from %v; only the first EOF closes gotEOF (#1410)",
					p.port, p.accepted, c.RemoteAddr())
			}
			p.mu.Unlock()
			switch mode {
			case peerEcho:
				go func() {
					defer c.Close()
					_, _ = io.Copy(c, c)
				}()
			case peerDrain:
				go func() {
					defer p.drains.Done()
					_, _ = io.Copy(io.Discard, c)
					// NEUTER, run: close(p.gotEOF) here without the Once, and TestADrainPeerLogsASecondConnection panics
					// the package with "close of closed channel" at its second connection's EOF, as E3's -race run did
					// (#1410).
					p.eofOnce.Do(func() { close(p.gotEOF) })
				}()
			case peerPaced:
				go func() {
					tc, _ := c.(*net.TCPConn)
					_ = tc.SetReadBuffer(smallSocketBuffer)
					_ = tc.CloseWrite()
					buf := make([]byte, pacedReadSize)
					var n int64
					for {
						k, err := tc.Read(buf)
						n += int64(k)
						if err != nil {
							break
						}
						time.Sleep(pacedReadGap) // the peer's pace, the reading's; nothing is asserted on it
					}
					p.received <- n
				}()
			default:
				// A silent peer holds as little as the kernel allows, so a writer to it blocks on the guest's bytes
				// rather than on how far this runner's kernel autotunes its buffers (see smallSendBufferDial).
				if tc, ok := c.(*net.TCPConn); ok {
					_ = tc.SetReadBuffer(smallSocketBuffer)
				}
			}
		}
	}()
	t.Cleanup(p.shut)
	return p
}

// smallSocketBuffer is the socket buffer size the send-blocking witnesses ask for. The kernel rounds it up to its
// own minimum, a few KiB on Linux, darwin and Windows, which is the point: far below the volume the guest writes.
const smallSocketBuffer = 4096

// smallSendBufferDial is the dial seam for a witness that needs a guest's send to block: the connection's send
// buffer is shrunk as small as the kernel allows.
//
// **Why it exists:** the send row of TestCloseEndsASocketsGoroutines needs the guest's write to park, which needs
// the kernel's buffers full. It wrote 4 MiB on the premise that this was more than the buffers hold, a size the
// runner chooses. PR #1280's first CI run failed the row on all four runners. The cause **measured** is the
// volume's other cost: the guest builds its payload in an interpreted loop before its first write, and under
// `-race`, with the whole package in parallel, building 4 MiB took most of the 10 s hang guard (reproduced in
// `make ci` locally, where the row alone passes). Buffers autotuned past 4 MiB on CI is plausible and not measured.
// Shrinking both ends' buffers retires both: the premise is now the guest's volume against a few KiB of kernel
// buffer and the host's 64 KiB, so a 512 KiB volume is ample and an eighth of the build.
func smallSendBufferDial(ctx context.Context, network, address string) (net.Conn, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	if tc, ok := c.(*net.TCPConn); ok {
		_ = tc.SetWriteBuffer(smallSocketBuffer)
	}
	return c, nil
}

// shut closes the peer's listener and every connection it accepted.
func (p *tcpPeer) shut() {
	_ = p.ln.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down = true
	for _, c := range p.conns {
		_ = c.Close()
	}
}

// closedPortTaken reports whether a peer's closed port is held by a socket now, by listening on it: a listen that
// fails means another process took the port after the peer gave it back (#1410), so a connect there no longer reads
// refused and the row cannot tell the engine's answer from that process's. It connects to nothing, so the probe
// cannot be the next stray connection to someone else's peer. The error is the listen's, or nil when it was free.
//
// **No port source avoids the probe.** A socket bound and never listening holds a port no other process can take,
// and Linux refuses a SYN to it, but darwin does not answer one (tcp-bind-listen.reading's connect-before-listen
// waits out a 7.8 s timeout), so the bind-and-close trick stays, with this as its verdict when a row reads otherwise.
func closedPortTaken(port int) (bool, error) {
	ln, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return true, err
	}
	_ = ln.Close() // the probe's own listener; nobody reads the close's error
	return false, nil
}

// inconclusiveClosedPort is the verdict on a row that did not read its reading: inconclusive, with the reason, when
// the peer's closed port is held by a socket now (closedPortTaken). Otherwise it is a failure, which the caller reports.
//
// NEUTER, run: answer false at once, and TestATakenClosedPortIsInconclusive fails: with the closed port taken,
// tcp-connect-park's closed row reads 66048, its `listening` value, and the verdict is not inconclusive.
func inconclusiveClosedPort(port int, row string) (string, bool) {
	if taken, err := closedPortTaken(port); taken {
		return fmt.Sprintf("inconclusive: %s did not read its reading, and its closed port %d is held by a socket now "+
			"(listen: %v), so another process took it after the peer gave it back (#1410)", row, port, err), true
	}
	return "", false
}

// closedPortAttempts bounds how often a closed-port row is asked. **An inconclusive attempt is never a pass and never a
// skip** (a skip is not a verdict, and CI runs under BURROUGHS_NO_SKIP=1): it is asked again on a fresh closed port,
// battery_bmm1mp's inconclusive-round shape, and a row whose every attempt is inconclusive fails.
const closedPortAttempts = 3

// askClosedPortAgain reports whether attempt (from 1) of a closed-port row that did not read its reading is to be
// asked again: its port is held by a socket now, and attempts remain. Either way it logs why; a false answer leaves
// the failure to its caller.
//
// NEUTER, run: answer false for a taken port, and TestATakenClosedPortIsInconclusive fails: "the first attempt on a
// taken port is not asked again".
func askClosedPortAgain(t *testing.T, attempt, port int, row string) bool {
	t.Helper()
	why, inconclusive := inconclusiveClosedPort(port, row)
	switch {
	case !inconclusive:
		return false
	case attempt >= closedPortAttempts:
		t.Logf("attempt %d of %d: %s; no attempt was conclusive, so the row fails", attempt, closedPortAttempts, why)
		return false
	}
	t.Logf("attempt %d of %d: %s; asking again on a fresh closed port", attempt, closedPortAttempts, why)
	return true
}

// socketGoroutines lists the goroutines still running at a socket site (ADR 0123): a dial, a send writer, a
// producer's Read of a connection, a listen stream's Accept (ADR 0125), a name lookup (ADR 0126), or a UDP socket's
// reader (ADR 0140). A stdin producer abandoned by another test is not one of them.
func socketGoroutines() []string {
	buf := make([]byte, 1<<22)
	buf = buf[:runtime.Stack(buf, true)]
	var out []string
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "(*sockSend).run") || strings.Contains(g, "(*Host).tcpConnect.func") ||
			strings.Contains(g, "(*streamProducer).acceptOne") || strings.Contains(g, "(*Host).resolveAddresses.func") ||
			strings.Contains(g, "(*udpSocket).read") ||
			(strings.Contains(g, "(*streamProducer).startReadLocked.func") && strings.Contains(g, "net.(*conn).Read")) {
			out = append(out, g)
		}
	}
	return out
}

// requireNoSocketGoroutines fails if a socket goroutine is still running, after a hang guard for one that has
// called its ended and not yet returned.
func requireNoSocketGoroutines(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second) // a harness hang guard, not a measurement
	for {
		gs := socketGoroutines()
		if len(gs) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d socket goroutine(s) outlived Close:\n%s", len(gs), strings.Join(gs, "\n\n"))
		}
		runtime.Gosched()
	}
}

// p3tcpHost is the Host a p3tcp run gets: argv as a command's, and the grant.
func p3tcpHost(out, errb io.Writer, grant bool, args ...string) *Host {
	h := NewHost(out, errb, nil)
	h.Args = append([]string{"p3tcp.wasm"}, args...)
	h.InheritNetwork = grant
	return h
}

func readP3Tcp(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/p3tcp/p3tcp.wasm")
	if err != nil {
		t.Fatalf("p3tcp fixture missing (it is committed): %v", err)
	}
	return b
}

// runP3Tcp runs p3tcp's `run` through CallRun, with a hang guard.
func runP3Tcp(t *testing.T, in *Instantiated) (int, error) {
	t.Helper()
	type result struct {
		code int
		err  error
	}
	done := make(chan result, 1)
	go func() { code, e := in.CallRun(); done <- result{code, e} }()
	select {
	case r := <-done:
		return r.code, r.err
	case <-time.After(20 * time.Second): // a harness hang guard, not a measurement
		t.Fatal("p3tcp's run did not return within the 20s hang guard")
		return 0, nil
	}
}

// TestP3TcpMatchesWasmtime is E7a's std witness (#1235, ADR 0123): an ordinary Rust wasm32-wasip3 program, with no
// bindings, is a TCP client through std's TcpStream. It connects to an echo peer, reads its local and remote
// addresses, writes 100 KiB, shuts its write half, reads the echo to the end, and connects to a port nobody listens
// on. Its stdout, its empty stderr and its exit code must equal wasmtime 49.0.3's, byte for byte, read through
// CallRun as Run reads them, in both gate states:
//
//   - **granted** (`InheritNetwork`, wasmtime's `-S inherit-network`): `testdata/p3tcp.reading`, every property true
//     and the closed port ConnectionRefused;
//   - **denied** (the zero Host, wasmtime with no network flag): `testdata/p3tcp-denied.reading`, both connects
//     PermissionDenied, which is `create`'s access-denied.
//
// The guest prints properties, never a port, so the in-test peer's ports do not reach the comparison. After Close no
// socket goroutine is left running.
//
// Neutered, each run (ADR 0123):
//   - the walk binding connect with no spill: connect is handed the tuple's pointer, one word, and the run fails
//     with *"got 1 flat parameters, want 13"*;
//   - the dial's lend never released: the guest traps dropping the socket it connected, its handle still lent;
//   - the writer's CloseWrite skipped: read_to_end waits for an end the peer never sends, until the hang guard;
//   - get-directories served for 0.2 only again: the run fails at the first socket's close, which wasi-libc follows
//     with a preopens lookup, before the closed-port line.
//
// **Two neuters do NOT fail this witness.** The send sink written inline, though the plan forecast a deadlock here:
// 100 KiB fits the loopback's kernel buffers both ways, so the inline Write never blocks
// (TestCloseEndsASocketsGoroutines' send row is its witness). And tcpCreate's grant check dropped: connect's own check answers
// access-denied, which std reads as the same PermissionDenied (TestTheNetworkIsDeniedAtCreateWithoutTheGrant is its
// witness).
func TestP3TcpMatchesWasmtime(t *testing.T) {
	b := readP3Tcp(t)
	for _, c := range []struct {
		name    string
		grant   bool
		reading string
	}{
		{"granted", true, "testdata/p3tcp.reading"},
		{"denied", false, "testdata/p3tcp-denied.reading"},
	} {
		want, wantExit := readP3CatReading(t, c.reading)
		for _, gate := range []string{"0", "1"} {
			t.Run(c.name+"/cm-threads="+gate, func(t *testing.T) {
				t.Setenv(asyncGateEnv, "1")
				t.Setenv(cmThreadsGateEnv, gate)
				var out, errb bytes.Buffer
				var code int
				for attempt := 1; ; attempt++ {
					peer := startPeer(t, peerEcho)
					out.Reset()
					errb.Reset()
					in, err := InstantiateWithHost(b, p3tcpHost(&out, &errb, c.grant, strconv.Itoa(peer.port), strconv.Itoa(peer.closed)))
					if err != nil {
						t.Fatalf("p3tcp did not instantiate: %v", err)
					}
					var rerr error
					code, rerr = runP3Tcp(t, in)
					in.Close()
					if rerr != nil {
						t.Fatalf("p3tcp did not run to its exit: %v\nstdout so far: %q\nstderr: %q", rerr, out.String(), errb.String())
					}
					got := out.String()
					if got == want {
						break
					}
					// The closed port's connect succeeding, and nothing else differing, is a taken port's shape (#1410).
					if c.grant && strings.Replace(got, "closed port: connected", "closed port: ConnectionRefused", 1) == want &&
						askClosedPortAgain(t, attempt, peer.closed, "p3tcp's closed-port line") {
						continue
					}
					t.Errorf("stdout differs from wasmtime 49.0.3's reading.\n got: %q\nwant: %q", got, want)
					break
				}
				if errb.Len() != 0 {
					t.Errorf("stderr = %q, want nothing, as wasmtime writes", errb.String())
				}
				if code != wantExit {
					t.Errorf("exit code = %d, want wasmtime's %d", code, wantExit)
				}
				requireNoSocketGoroutines(t)
			})
		}
	}
}

// awaitPlace polls a predicate over the instance's async table under its lock, taken with TryLock so a host
// function blocked holding it fails the guard rather than hanging the poll. A harness hang guard, not a measurement.
func awaitPlace(t *testing.T, h *asyncHandles, what string, onFail func(), pred func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if h.mu.TryLock() {
			ok := pred()
			h.mu.Unlock()
			if ok {
				return
			}
		}
		if time.Now().After(deadline) {
			onFail()
			t.Fatalf("%s: not reached within the 10s hang guard", what)
		}
		runtime.Gosched()
	}
}

// TestCloseEndsASocketsGoroutines is Close's socket rule (ADR 0123), run under -race too: with p3tcp parked on a
// connection, Close returns, the run ends, and no socket goroutine is left running. Unlike stdin's Read, which Close
// abandons (#1274), a socket is the instance's own, so Close closes it and waits its goroutines out. Two places:
//
//   - **parked in receive**: the peer reads the 100 KiB to the guest's shutdown and then holds the connection open,
//     so read_to_end waits with the producer's Read of the connection in flight;
//   - **parked in send**: the peer never reads, and both ends' socket buffers are shrunk to the kernel's minimum
//     (smallSendBufferDial), so 512 KiB is far more than they hold and a guest write parks with the writer
//     goroutine's Write blocked, whatever the runner's kernel would otherwise autotune.
//
// Neutered, each run: walker.close without stopAllSockets, and the receive row's Close hangs, its Read never
// returning; hostNet.stop returning before it closes the connections, the same; the send sink writing the bytes
// inline, and the send row's guest never parks, its stream.write blocked in the Write with asyncHandles.mu held.
// **The send row passes the first two**: the guest parks once the host's 64 KiB buffer is full, before the
// kernel's buffers are, so the Write in flight returns by itself. The receive row is their witness.
func TestCloseEndsASocketsGoroutines(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	b := readP3Tcp(t)
	for _, c := range []struct {
		name  string
		mode  int
		bytes string
		place func(p *tcpPeer, h *asyncHandles) (string, func() bool)
	}{
		{"parked in receive", peerDrain, "102400", func(p *tcpPeer, h *asyncHandles) (string, func() bool) {
			return "a receive Read in flight after the guest's shutdown", func() bool {
				select {
				case <-p.gotEOF:
					return h.producerReads > 0
				default:
					return false
				}
			}
		}},
		{"parked in send", peerSilent, "524288", func(_ *tcpPeer, h *asyncHandles) (string, func() bool) {
			return "a guest write parked on the send stream", func() bool {
				for _, e := range h.entries {
					if w, ok := e.(*writableStreamEnd); ok && w.hasWrite && !w.resolved && w.conn != nil && w.conn.hostSink != nil {
						return true
					}
				}
				return false
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			peer := startPeer(t, c.mode)
			host := p3tcpHost(io.Discard, io.Discard, true,
				strconv.Itoa(peer.port), strconv.Itoa(peer.closed), c.bytes)
			if c.mode == peerSilent {
				host.dial = smallSendBufferDial
			}
			in, err := InstantiateWithHost(b, host)
			if err != nil {
				t.Fatalf("p3tcp did not instantiate: %v", err)
			}
			ran := make(chan error, 1)
			go func() { _, e := in.CallRun(); ran <- e }()
			what, pred := c.place(peer, in.w.async)
			awaitPlace(t, in.w.async, what, peer.shut, pred)
			closed := make(chan struct{})
			go func() { in.Close(); close(closed) }()
			select {
			case <-closed:
			case <-time.After(10 * time.Second): // a harness hang guard, not a measurement
				peer.shut()
				t.Fatal("Close did not return within the 10s hang guard with a socket parked")
			}
			select {
			case <-ran:
			case <-time.After(10 * time.Second): // a harness hang guard, not a measurement
				t.Fatal("the run did not end within 10s of Close")
			}
			requireNoSocketGoroutines(t)
		})
	}
}

// tcpSendTailReading returns every value of one row of testdata/tcp-send-tail.reading, in order.
func tcpSendTailReading(t *testing.T, row string) []string {
	t.Helper()
	b, err := os.ReadFile("testdata/tcp-send-tail.reading")
	if err != nil {
		t.Fatalf("the committed reading is missing, so this witness has no oracle: %v", err)
	}
	var vs []string
	for _, ln := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(ln, row+": "); ok {
			vs = append(vs, rest)
		}
	}
	if len(vs) == 0 {
		t.Fatalf("tcp-send-tail.reading has no row %q", row)
	}
	return vs
}

// closeAndCount closes in, then returns what the paced peer read to its end, each under a harness hang guard.
func closeAndCount(t *testing.T, in *Instantiated, peer *tcpPeer) int64 {
	t.Helper()
	closed := make(chan struct{})
	go func() { in.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(10 * time.Second): // a harness hang guard, not a measurement
		peer.shut()
		t.Fatal("Close did not return within the 10s hang guard")
	}
	select {
	case n := <-peer.received:
		// The count is the first connection's to end, so it is the guest's only if the guest's is the only one. A
		// paced peer listens on an ephemeral port that another process on the runner can reach, and once, in `make
		// ci` with the whole tree's packages in parallel (C2's gate, 2026-11-16), this read 10 bytes where wasmtime's
		// reading is 262144, the row taking 0.31s: the shape of a stray client's connection ending first. It did not
		// recur in 0 of 100 runs alone, 0 of 3 under that run's shuffle seed, or 0 of 60 beside cmd/burroughs' tests.
		// So a stray is named rather than counted as the guest's.
		peer.mu.Lock()
		conns := make([]string, len(peer.conns))
		for i, c := range peer.conns {
			conns[i] = c.RemoteAddr().String()
		}
		peer.mu.Unlock()
		if len(conns) != 1 {
			t.Fatalf("the paced peer accepted %d connections, from %v, where the guest makes one; the first to end "+
				"read %d bytes, and it may not be the guest's", len(conns), conns, n)
		}
		return n
	case <-time.After(10 * time.Second): // a harness hang guard, not a measurement
		peer.shut()
		t.Fatal("the peer's read did not end within 10s of Close")
		return 0
	}
}

// TestCloseDeliversTheBytesASendWriterHolds is grave #1308's witness (ADR 0127): a guest writes to a tcp-socket's
// send stream and exits at once, and every byte its writes were told were complete reaches the peer, as wasmtime
// 49.0.3's do (tcp-send-tail.reading, 10 of 10 per row). The peer is slower than the guest (peerPaced) and both
// ends' socket buffers are shrunk (smallSendBufferDial), so when the guest exits the host still holds bytes the
// guest was told it wrote, and Close is what must write them:
//
//   - **tcp-send-tail**, a hand-written callback-lifted guest: 256 KiB in 64 KiB writes, then two 16 KiB writes and
//     the exit. A 64 KiB write fills the send buffer, so each completes once the writer has taken the one before.
//     The first 16 KiB completes the same way and the writer takes it; the second then completes at once, into
//     the buffer, behind the first's Write, which the slow peer keeps blocked. So at the exit the writer holds a
//     Write in flight **and** bytes in its buffer, C2's specimen (#1308) made certain rather than a race;
//   - **p3tcp**, Rust std's write_all of 256 KiB, shutdown, and a read_to_end the peer ends at once: std's one write
//     loop never leaves bytes in the buffer, so at the exit the writer holds a Write in flight only.
//
// Repaired, it passed 50 of 50 runs and 10 of 10 under -race (darwin/arm64). Neutered, each measured there:
//   - the flush removed (run returning at the stop): tcp-send-tail's peer reads 278528, short the second 16 KiB,
//     50 of 50 runs and 10 of 10 under -race. p3tcp's row passes, its writer's buffer being empty at the stop;
//   - hostNet.stop closing a writer's connection, its Write in flight aborted: tcp-send-tail's peer reads 266240,
//     20 of 20 and 10 of 10 under -race, and p3tcp's 200704, 20 of 20, and 200704 to 208896 under -race, 10 of 10;
//   - both, which is the tree before #1308: the same figures, 50 of 50 and 10 of 10 for each row.
func TestCloseDeliversTheBytesASendWriterHolds(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	t.Run("tcp-send-tail", func(t *testing.T) {
		b, err := os.ReadFile("testdata/tcp-send-tail.wasm")
		if err != nil {
			t.Fatalf("the committed fixture is missing: %v", err)
		}
		peer := startPeer(t, peerPaced)
		h := NewHost(io.Discard, io.Discard, nil)
		h.InheritNetwork = true
		h.dial = smallSendBufferDial
		in, err := InstantiateWithHost(b, h)
		if err != nil {
			t.Fatalf("instantiate: %v", err)
		}
		type out struct {
			res []canon.Value
			err error
		}
		done := make(chan out, 1)
		go func() {
			r, e := in.CallValues("run", canon.U32(uint32(peer.port)), canon.U32(64<<10), canon.U32(256<<10), canon.U32(16<<10))
			done <- out{r, e}
		}()
		var got string
		select {
		case o := <-done:
			if o.err != nil {
				t.Fatalf("run = %v", o.err)
			}
			v, _ := o.res[0].U32()
			got = fmtU32(v)
		case <-time.After(20 * time.Second): // a harness hang guard, not a measurement
			peer.shut()
			t.Fatal("run did not return within the 20s hang guard")
		}
		if want := tcpSendTailReading(t, "tcp-send-tail result")[0]; got != want {
			t.Errorf("run = %s, want wasmtime's %s", got, want)
		}
		if n, want := strconv.FormatInt(closeAndCount(t, in, peer), 10), tcpSendTailReading(t, "tcp-send-tail peer")[0]; n != want {
			t.Errorf("the peer read %s bytes after Close, want wasmtime's %s", n, want)
		}
		requireNoSocketGoroutines(t)
	})
	t.Run("p3tcp", func(t *testing.T) {
		peer := startPeer(t, peerPaced)
		var stdout, stderr bytes.Buffer
		host := p3tcpHost(&stdout, &stderr, true, strconv.Itoa(peer.port), strconv.Itoa(peer.closed), "262144")
		host.dial = smallSendBufferDial
		in, err := InstantiateWithHost(readP3Tcp(t), host)
		if err != nil {
			t.Fatalf("p3tcp did not instantiate: %v", err)
		}
		code, err := runP3Tcp(t, in)
		if err != nil || code != 0 || stderr.Len() != 0 {
			t.Errorf("p3tcp's run = (%d, %v), stderr %q; want wasmtime's exit 0 and empty stderr", code, err, stderr.String())
		}
		if got, want := stdout.String(), strings.Join(tcpSendTailReading(t, "p3tcp stdout"), "\n")+"\n"; got != want {
			t.Errorf("p3tcp's stdout is %q, want wasmtime's %q", got, want)
		}
		if n, want := strconv.FormatInt(closeAndCount(t, in, peer), 10), tcpSendTailReading(t, "p3tcp peer")[0]; n != want {
			t.Errorf("the peer read %s bytes after Close, want wasmtime's %s", n, want)
		}
		requireNoSocketGoroutines(t)
	})
}

// flushPastTheKernel is the bytes TestTheStopsFlushEndsAtItsDeadline puts in a writer's buffer: more than a loopback
// kernel takes from a writer whose peer never reads. darwin's grows its buffers as it waits (measured on
// darwin/arm64 with both ends shrunk as smallSendBufferDial shrinks them: 528384 bytes accepted in 2 s, in 64 KiB
// writes), so the volume is well past it, and past the 2.2 MB the issue measured on Linux.
const flushPastTheKernel = 16 << 20

// TestTheStopsFlushEndsAtItsDeadline is the bound on ADR 0127's flush, at the registry: a send writer that is
// holding more than the kernel will take, to a peer that never reads, when the stop comes. The stop leaves the
// connection to the writer, whose flush ends at the write deadline, sendFlushBound; the writer then closes the
// connection, and wait returns. So wait takes at least the bound, and returns: the flush cannot end sooner, the
// peer never reading. It is white-box because the case needs more bytes than the 64 KiB a guest can leave in the
// buffer: a guest cannot fill a darwin kernel that keeps taking bytes from a writer to a peer that never reads.
//
// Repaired, it passed 10 of 10 runs and 10 of 10 under -race (darwin/arm64). Neutered, each measured there:
// hostNet.stop skipping the deadline, and wait does not return within the 10s hang guard (1 of 1, the guard's cost);
// stop closing a writer's connection, as before #1308, and wait returns before the bound, the flush cut off at once,
// 20 of 20 and 10 of 10 under -race; the flush removed, and wait returns at once, 20 of 20.
func TestTheStopsFlushEndsAtItsDeadline(t *testing.T) {
	peer := startPeer(t, peerSilent)
	c, err := smallSendBufferDial(context.Background(), "tcp4", "127.0.0.1:"+strconv.Itoa(peer.port))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	n := newHostNet()
	sc, ok := n.adopt(c.(*net.TCPConn))
	if !ok {
		t.Fatal("adopt refused a connection before any stop")
	}
	ended, ok := n.trackWriter(sc)
	if !ok {
		t.Fatal("trackWriter refused before any stop")
	}
	// The kernel is filled first, until a write is measured to block, so the case is read rather than assumed: a
	// Windows send is accepted whole, whatever its size, when the socket's buffer had room as it started. Against an
	// empty kernel this test's 16 MiB flush ended in 1.749ms on windows-latest (PR #1309's run 43979627783), the
	// kernel holding every byte, which is the right outcome there, and not the case this test is about.
	//
	// NEUTER: skip the fill, and on windows-latest wait returns at once, before the bound; darwin and Linux pass,
	// their kernels refusing 16 MiB.
	fill := make([]byte, 64<<10)
	for i := 0; ; i++ {
		if i == 4096 { // 256 MiB: a harness bound, not a measurement
			t.Fatal("the kernel took 256 MiB from a writer whose peer never reads, so no flush can reach its deadline here")
		}
		if err := c.SetWriteDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
			t.Fatalf("setting the fill's deadline: %v", err)
		}
		if _, err := c.Write(fill); err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				break // full: a write blocked for 100ms with the peer reading nothing
			}
			t.Fatalf("filling the kernel: %v", err)
		}
	}
	if err := c.SetWriteDeadline(time.Time{}); err != nil {
		t.Fatalf("clearing the fill's deadline: %v", err)
	}
	h := newAsyncHandles()
	h.hostIO = sync.NewCond(&h.mu)
	s := &sockSend{h: h, net: n, conn: sc, buf: make([]byte, flushPastTheKernel)}
	start := time.Now()
	// walker.close's order: the producers' stop, which the writer reads, then the sockets'. The writer starts after
	// the first, so it finds the stop and its buffer full at once, and what it writes is the flush.
	h.stopProducers()
	go func() {
		defer ended()
		s.run()
	}()
	n.stop()
	waited := make(chan struct{})
	go func() { n.wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(10 * time.Second): // a harness hang guard, not a measurement
		peer.shut()
		t.Fatal("wait did not return within the 10s hang guard with a writer flushing to a peer that never reads")
	}
	if took := time.Since(start); took < sendFlushBound {
		t.Errorf("wait returned after %v, before the flush's deadline of %v: the writer's connection was closed under it",
			took, sendFlushBound)
	}
	requireNoSocketGoroutines(t)
}

// sockHarness drives the socket host functions directly, at the built-ins, in the producer harness's shape: one async
// table, one resource table, one test caller with a page of memory, and a granted Host.
type sockHarness struct {
	h    *asyncHandles
	res  *hostResources
	cc   *interp.CanonCaller
	host *Host
}

func newSockHarness(t *testing.T) sockHarness {
	t.Helper()
	cc, err := interp.NewCanonCallerForTest(1)
	if err != nil {
		t.Fatalf("harness caller: %v", err)
	}
	host := NewHost(io.Discard, io.Discard, nil)
	host.InheritNetwork = true
	s := sockHarness{h: newAsyncHandles(), res: newHostResources(), cc: cc, host: host}
	t.Cleanup(func() {
		s.res.net.stop()
		s.res.net.wait()
	})
	return s
}

func (s sockHarness) word(t *testing.T, ptr uint64) uint32 {
	t.Helper()
	b, err := s.cc.Read(ptr, 4)
	if err != nil {
		t.Fatalf("reading guest memory: %v", err)
	}
	return binary.LittleEndian.Uint32(b)
}

// create is `tcp-socket.create(ipv4)`, returning the own's index.
func (s sockHarness) create(t *testing.T) int32 {
	t.Helper()
	if _, err := s.host.tcpCreate(s.res)(s.cc, []interp.Value{interp.I32(familyIPv4), interp.I32(0)}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if b, _ := s.cc.Read(0, 1); b[0] != 0 {
		t.Fatalf("create returned err, discriminant %d", b[0])
	}
	return int32(s.word(t, 4))
}

// connect calls connect through the async lower with its parameters spilled at 64, the result at 128, and returns
// the lower's packed status.
func (s sockHarness) connect(t *testing.T, sock int32, to netip.AddrPort) uint32 {
	t.Helper()
	addr, err := socketAddressValue(to)
	if err != nil {
		t.Fatal(err)
	}
	// The tuple's image, stored with an own where the signature has a borrow: both are the handle's i32.
	img := canon.TupleType(canon.OwnType(tcpSocketResource.rt), ipSocketAddressType())
	v, err := canon.Record(img, map[string]canon.Value{"0": canon.Own(tcpSocketResource.rt, uint32(sock)), "1": addr})
	if err != nil {
		t.Fatal(err)
	}
	if serr := canon.StoreVia(guestHeap{s.cc}, v, 64); serr != nil {
		t.Fatalf("storing connect's parameters: %v", serr)
	}
	spill := canon.TupleType(canon.BorrowType(tcpSocketResource.rt), ipSocketAddressType())
	ret, err := asyncLowerFuncSpilled(s.host.tcpConnect(s.h, s.res), true, &spill, s.h)(s.cc, []interp.Value{interp.I32(64), interp.I32(128)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	return uint32(ret[0].Int32())
}

// awaitResolved waits for subtask sti to resolve, and returns its state.
func (s sockHarness) awaitResolved(t *testing.T, sti uint32) subtaskState {
	t.Helper()
	var state subtaskState
	awaitPlace(t, s.h, "the connect subtask resolved", func() {}, func() bool {
		st, ok := handleAt[*subtask](s.h, sti)
		if ok && st.resolved {
			state = st.state
		}
		return ok && st.resolved
	})
	return state
}

// connected creates a socket, connects it to the peer, and waits for the connect to resolve ok.
func (s sockHarness) connected(t *testing.T, peer *tcpPeer) int32 {
	t.Helper()
	sock := s.create(t)
	packed := s.connect(t, sock, netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), uint16(peer.port)))
	if packed != uint32(subtaskReturned) {
		if st := s.awaitResolved(t, packed>>4); st != subtaskReturned {
			t.Fatalf("connect resolved %d, want RETURNED", st)
		}
	}
	if b, _ := s.cc.Read(128, 1); b[0] != 0 {
		t.Fatalf("connect returned err, discriminant %d, case %d", b[0], s.word(t, 129)&0xff)
	}
	return sock
}

// receive calls receive and returns the stream's and the future's handles.
func (s sockHarness) receive(t *testing.T, sock int32) (ri, fi uint32) {
	t.Helper()
	if _, err := s.host.tcpReceive(s.h, s.res)(s.cc, []interp.Value{interp.I32(sock), interp.I32(256)}); err != nil {
		t.Fatalf("receive: %v", err)
	}
	return s.word(t, 256), s.word(t, 260)
}

// TestTheNetworkIsDeniedAtCreateWithoutTheGrant is the grant's off state (ADR 0123), read at the WIT where std's
// reading cannot: wasmtime 49.0.3 with no network flag answers `create` itself `err(access-denied)` (its trace,
// measured), and so does a Host without InheritNetwork. p3tcp's denied reading cannot tell create's denial from
// connect's, since std maps both to PermissionDenied.
//
// Neutered, run: tcpCreate's grant check dropped, and create returns ok with a handle. p3tcp's denied rows still
// pass under it, connect's own check answering access-denied.
func TestTheNetworkIsDeniedAtCreateWithoutTheGrant(t *testing.T) {
	s := newSockHarness(t)
	s.host.InheritNetwork = false
	if _, err := s.host.tcpCreate(s.res)(s.cc, []interp.Value{interp.I32(familyIPv4), interp.I32(0)}); err != nil {
		t.Fatalf("create: %v", err)
	}
	b, _ := s.cc.Read(0, 5)
	if b[0] != 1 || b[4] != 0 {
		t.Errorf("create with the network denied = discriminant %d, case %d; want error (1), access-denied (0)", b[0], b[4])
	}
}

// TestConnectRefusesANonUnicastRemoteAddress is sockets-tcp-connect's test_non_unicast, IPv4 half, at the WIT
// (#1624): a connect to a multicast address or to the limited broadcast resolves RETURNED inline with
// `err(invalid-argument)`, as wasmtime 49.0.3 answers both, and no dial is started. The multicast row is the control,
// refused before #1624, so a misread result layout fails it too.
func TestConnectRefusesANonUnicastRemoteAddress(t *testing.T) {
	for _, row := range []struct {
		name string
		ip   netip.Addr
	}{
		{"multicast 224.0.0.1", netip.AddrFrom4([4]byte{224, 0, 0, 1})},
		{"multicast 239.0.0.1", netip.AddrFrom4([4]byte{239, 0, 0, 1})},
		{"limited broadcast 255.255.255.255", netip.AddrFrom4([4]byte{255, 255, 255, 255})},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newSockHarness(t)
			sock := s.create(t)
			packed := s.connect(t, sock, netip.AddrPortFrom(row.ip, 42))
			if packed != uint32(subtaskReturned) {
				st := s.awaitResolved(t, packed>>4)
				t.Errorf("connect returned packed %#x (resolved %d), want RETURNED inline: a dial was started", packed, st)
			}
			b, err := s.cc.Read(128, 8)
			if err != nil {
				t.Fatalf("reading connect's result: %v", err)
			}
			if b[0] != 1 || b[4] != 2 {
				t.Errorf("connect to %v = discriminant %d, case %d; want error (1), invalid-argument (2)", row.ip, b[0], b[4])
			}
		})
	}
}

// TestACancelledConnectResolvesCancelledAndItsDialEnds is connect's cancel (ADR 0123), run under -race too: a dial
// held in flight is cancelled by the guest's async `subtask.cancel`, which reads CANCELLED_BEFORE_RETURNED inline;
// the dial's context is cancelled, so its goroutine returns and the registry has none left; and the lend of self is
// released, so the guest can drop the socket.
//
// Neutered, run: cancelSubtask returning without claiming or resolving, and the cancel reads BLOCKED, the dial left
// waiting on its context until the guard.
func TestACancelledConnectResolvesCancelledAndItsDialEnds(t *testing.T) {
	s := newSockHarness(t)
	entered, returned := make(chan struct{}), make(chan error, 1)
	s.host.dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
		close(entered)
		<-ctx.Done()
		returned <- ctx.Err()
		return nil, ctx.Err()
	}
	sock := s.create(t)
	packed := s.connect(t, sock, netip.MustParseAddrPort("127.0.0.1:9"))
	if state := subtaskState(packed & 0xf); state != subtaskStarted {
		t.Fatalf("connect returned state %d, want STARTED: the dial is held", state)
	}
	select {
	case <-entered:
	case <-time.After(10 * time.Second): // a harness hang guard, not a measurement
		t.Fatal("the dial did not start within the 10s hang guard")
	}
	ret, err := subtaskCancel(s.h, true)(s.cc, []interp.Value{interp.I32(int32(packed >> 4))})
	if err != nil {
		t.Fatalf("subtask.cancel: %v", err)
	}
	if got := uint32(ret[0].Int32()); got != uint32(subtaskCancelledBeforeReturned) {
		t.Errorf("subtask.cancel = %#x, want CANCELLED_BEFORE_RETURNED (4) inline", got)
	}
	select {
	case err := <-returned:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("the dial returned %v, want its context cancelled", err)
		}
	case <-time.After(10 * time.Second): // a harness hang guard, not a measurement
		t.Fatal("the dial was not cancelled within the 10s hang guard")
	}
	waited := make(chan struct{})
	go func() { s.res.net.wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(10 * time.Second): // a harness hang guard, not a measurement
		t.Fatal("the dial's goroutine did not end within the 10s hang guard")
	}
	if err := s.res.drop(tcpSocketResource, sock); err != nil {
		t.Errorf("dropping the socket after the cancel: %v (the connect's lend was not released)", err)
	}
	s.h.mu.Lock()
	pending := s.h.sockPending
	s.h.mu.Unlock()
	if pending != 0 {
		t.Errorf("sockPending = %d after the cancel, want 0: the park bound would read a waker that is gone", pending)
	}
}

// TestTheConnectionOutlivesTheHandleWhileAStreamHoldsIt is sockets.wit's shared ownership (ADR 0123): the receive
// stream holds the connection, so a guest that drops its tcp-socket handle first still reads what the peer sends.
//
// Neutered, run: hostNet.release closing at every release, and the read after the handle's drop is DROPPED with
// nothing, the connection closed under the stream.
func TestTheConnectionOutlivesTheHandleWhileAStreamHoldsIt(t *testing.T) {
	s := newSockHarness(t)
	peer := startPeer(t, peerSilent)
	sock := s.connected(t, peer)
	ri, _ := s.receive(t, sock)
	if err := s.res.drop(tcpSocketResource, sock); err != nil {
		t.Fatalf("dropping the handle: %v", err)
	}
	var c net.Conn
	awaitPlace(t, s.h, "the peer accepted", func() {}, func() bool {
		peer.mu.Lock()
		defer peer.mu.Unlock()
		if len(peer.conns) > 0 {
			c = peer.conns[0]
		}
		return c != nil
	})
	if _, err := c.Write([]byte("hi")); err != nil {
		t.Fatalf("the peer's write: %v", err)
	}
	_ = c.(*net.TCPConn).CloseWrite()
	if got := uint32(mustRet(t)(streamRead(s.h, byteElem)(s.cc, []interp.Value{interp.I32(int32(ri)), interp.I32(512), interp.I32(8)}))); got != asyncBlocked {
		t.Fatalf("the first read = %#x, want BLOCKED: nothing has been read yet", got)
	}
	var re *readableStreamEnd
	awaitPlace(t, s.h, "the receive read resolved", func() {}, func() bool {
		re, _ = handleAt[*readableStreamEnd](s.h, ri)
		return re != nil && re.resolved
	})
	b, _ := s.cc.Read(512, 2)
	if re.result != copyCompleted || re.progress != 2 || string(b) != "hi" {
		t.Errorf("the read after the handle's drop = result %d, progress %d, %q; want COMPLETED, 2, \"hi\"",
			re.result, re.progress, b)
	}
}

// TestAReceiveDropShutsTheReadHalf is receive's drop (ADR 0123): the guest dropping the receive stream is
// `shutdown(SHUT_RD)`, as sockets.wit states, so the connection's read half is shut and a Read of it returns at once.
//
// Neutered, run: the CloseRead dropped, and the Read waits out its 2s deadline.
func TestAReceiveDropShutsTheReadHalf(t *testing.T) {
	s := newSockHarness(t)
	peer := startPeer(t, peerSilent)
	sock := s.connected(t, peer)
	ri, _ := s.receive(t, sock)
	obj, release, err := lendAs[*tcpSocket](s.res, tcpSocketResource, sock)
	if err != nil {
		t.Fatal(err)
	}
	conn := obj.conn.c
	release()
	if _, err := streamDropReadable(s.h, byteElem)(s.cc, []interp.Value{interp.I32(int32(ri))}); err != nil {
		t.Fatalf("stream.drop-readable: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second)) // the neuter's bound, not a measurement
	_, rerr := conn.Read(make([]byte, 1))
	var ne net.Error
	if errors.As(rerr, &ne) && ne.Timeout() {
		t.Errorf("a Read after the receive stream's drop waited out its deadline: the read half was not shut")
	}
}

func mustRet(t *testing.T) func([]interp.Value, error) int32 {
	t.Helper()
	return func(v []interp.Value, err error) int32 {
		t.Helper()
		if err != nil {
			t.Fatalf("built-in: %v", err)
		}
		return v[0].Int32()
	}
}

// TestAnAsyncLowerLoadsItsSpilledParameters is the spill's general mechanism (ADR 0123), on a fixture rather than on
// connect: async-spill-params.wasm's `wide` takes tuple<u8, u64, s16, u32, u32>, five flat words, past
// MAX_FLAT_ASYNC_PARAMS, so its core function takes the tuple's pointer. The host impl reads the five words it would
// have been handed unspilled, at their core types, with s16's sign extended into its i32; a pointer not aligned to
// the tuple's 8, and a tuple past the end of memory, are the guest's traps (def:lift_flat_values).
//
// Neutered, run: asyncLowerFuncWith skipping the load, and the impl is handed the pointer, one word.
func TestAnAsyncLowerLoadsItsSpilledParameters(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	b, err := os.ReadFile("testdata/async-spill-params.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	var got []interp.Value
	h := NewHost(io.Discard, io.Discard, nil)
	h.asyncImpls = map[string]asyncLowerImpl{
		"test:spill/wide::wide": func(_ *interp.CanonCaller, onStart func() []interp.Value, onResolve func(canon.Value)) (func(), error) {
			got = onStart()
			onResolve(canon.Value{})
			return nil, nil
		},
	}
	in, err := InstantiateWithHost(b, h)
	if err != nil {
		t.Fatalf("instantiate: %v", err)
	}
	defer in.Close()
	if _, err := in.CallValues("call", canon.U32(16)); err != nil {
		t.Fatalf("call(16): %v", err)
	}
	want := []interp.Value{interp.I32(200), interp.I64(0x0102030405060708), interp.I32(-3), interp.I32(7), interp.I32(9)}
	if len(got) != len(want) {
		t.Fatalf("the impl was handed %d words (%v), want the tuple's %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("word %d = %v, want %v", i, got[i], want[i])
		}
	}
	// Each trap locks its instance (#1040), so each is asked of a fresh one.
	for _, c := range []struct {
		ptr   uint32
		names string
	}{{4, "not aligned"}, {65520, "parameter tuple"}} {
		tin, err := InstantiateWithHost(b, h)
		if err != nil {
			t.Fatalf("instantiate: %v", err)
		}
		_, err = tin.CallValues("call", canon.U32(c.ptr))
		tin.Close()
		var trap *interp.Trap
		if !errors.As(err, &trap) || !strings.Contains(err.Error(), c.names) {
			t.Errorf("call(%d) err = %v, want a trap naming %q", c.ptr, err, c.names)
		}
	}
}

// tcpConnectParkReading reads one row of testdata/tcp-connect-park.reading.
func tcpConnectParkReading(t *testing.T, row string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/tcp-connect-park.reading")
	if err != nil {
		t.Fatalf("the committed reading is missing, so this witness has no oracle: %v", err)
	}
	for _, ln := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(ln, row+": "); ok {
			return rest
		}
	}
	t.Fatalf("tcp-connect-park.reading has no row %q", row)
	return ""
}

// runConnectPark calls tcp-connect-park.wasm's callback-lifted run(port) on a granted Host and returns its result.
func runConnectPark(t *testing.T, h *Host, port int) string {
	t.Helper()
	b, err := os.ReadFile("testdata/tcp-connect-park.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing: %v", err)
	}
	in, err := InstantiateWithHost(b, h)
	if err != nil {
		t.Fatalf("instantiate: %v", err)
	}
	defer in.Close()
	type out struct {
		res []canon.Value
		err error
	}
	done := make(chan out, 1)
	go func() { r, e := in.CallValues("run", canon.U32(uint32(port))); done <- out{r, e} }()
	select {
	case o := <-done:
		if o.err != nil {
			t.Fatalf("run(%d) = %v", port, o.err)
		}
		v, _ := o.res[0].U32()
		return fmtU32(v)
	case <-time.After(10 * time.Second): // a harness hang guard, not a measurement
		t.Fatal("run neither returned nor trapped within the 10s hang guard")
		return ""
	}
}

// TestTcpConnectParkMatchesWasmtime is connect at the ABI, below std (ADR 0123): tcp-connect-park.wasm's
// callback-lifted task connects through the async lower, with its parameters spilled, and waits for the subtask.
// Against a listening port its event is RETURNED with `ok`, and against a closed one RETURNED with an error, as
// wasmtime 49.0.3 reads them under `-S inherit-network`. **The closed row is asked again on a fresh port** when it
// reads otherwise and its port is held by a socket now: another process took it (#1410, askClosedPortAgain).
func TestTcpConnectParkMatchesWasmtime(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	for _, row := range []string{"listening", "closed", "port-zero"} {
		t.Run(row, func(t *testing.T) {
			for attempt := 1; ; attempt++ {
				peer := startPeer(t, peerSilent)
				port := map[string]int{"listening": peer.port, "closed": peer.closed, "port-zero": 0}[row]
				// port-zero resolves before connect's lower returns, so it is the fixture's inline-RETURNED arm, every
				// run. NEUTER: the fixture as first committed (join the packed result's index unconditionally), and
				// this row traps "waitable.join: handle 0 is not a waitable", as PR #1280's second CI run did by
				// chance on Linux.
				h := NewHost(io.Discard, io.Discard, nil)
				h.InheritNetwork = true
				got, want := runConnectPark(t, h, port), tcpConnectParkReading(t, row)
				if got == want {
					return
				}
				if row == "closed" && askClosedPortAgain(t, attempt, port, "tcp-connect-park's closed row") {
					continue
				}
				t.Errorf("run(%s port) = %s, want wasmtime's %s", row, got, want)
				return
			}
		})
	}
}

// TestATakenClosedPortIsInconclusive is #1410's verdict at the closed-port trick. A peer's closed port taken by another
// socket, simulated by listening on it here, makes tcp-connect-park's closed row read its listening value, and
// inconclusiveClosedPort calls that inconclusive; with the port free, before it is taken, the verdict is a failure.
// askClosedPortAgain asks a taken port's row again while attempts remain, and not at the last.
func TestATakenClosedPortIsInconclusive(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	// The witness's own premise is a free closed port, so it takes a fresh peer until it has one, within the bound.
	var peer *tcpPeer
	for attempt := 1; peer == nil; attempt++ {
		p := startPeer(t, peerSilent)
		if _, taken := inconclusiveClosedPort(p.closed, "the witness's closed port"); !taken {
			peer = p
		} else if attempt >= closedPortAttempts {
			t.Fatalf("every one of %d peers' closed ports was taken before the witness took one", closedPortAttempts)
		}
	}
	thief, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(peer.closed)))
	if err != nil {
		t.Fatalf("the closed port %d, free a moment ago, could not be taken here: %v", peer.closed, err)
	}
	defer thief.Close()
	h := NewHost(io.Discard, io.Discard, nil)
	h.InheritNetwork = true
	got, want := runConnectPark(t, h, peer.closed), tcpConnectParkReading(t, "closed")
	if got == want {
		t.Fatalf("with its closed port taken the closed row read %s, its reading: the witness's premise does not hold", got)
	}
	if _, ok := inconclusiveClosedPort(peer.closed, "closed"); !ok {
		t.Errorf("with its closed port taken the closed row read %s (want %s), and the verdict is a failure, not "+
			"inconclusive", got, want)
	}
	if !askClosedPortAgain(t, 1, peer.closed, "closed") {
		t.Errorf("the first attempt on a taken port is not asked again")
	}
	if askClosedPortAgain(t, closedPortAttempts, peer.closed, "closed") {
		t.Errorf("the last of %d attempts on a taken port is asked again, past the bound", closedPortAttempts)
	}
}

// TestADrainPeerLogsASecondConnection is #1410's startPeer repair: a drain peer that accepts a second connection, as a
// stray from another process's closed-port connect is, logs it and reads it to its end, and gotEOF is closed once.
// Before the repair the second EOF closed gotEOF again, and the package panicked with "close of closed channel".
func TestADrainPeerLogsASecondConnection(t *testing.T) {
	peer := startPeer(t, peerDrain)
	for range 2 {
		c, err := net.Dial("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(peer.port)))
		if err != nil {
			t.Fatalf("dial the drain peer: %v", err)
		}
		_ = c.Close() // the peer reads to this EOF; nobody reads the close's error
	}
	deadline := time.Now().Add(10 * time.Second) // a harness hang guard, not a measurement
	for {
		peer.mu.Lock()
		n := peer.accepted
		peer.mu.Unlock()
		if n == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the drain peer accepted %d connections within the 10s hang guard, want 2", n)
		}
		runtime.Gosched()
	}
	drained := make(chan struct{})
	go func() { peer.drains.Wait(); close(drained) }()
	select {
	case <-drained:
	case <-time.After(10 * time.Second): // a harness hang guard, not a measurement
		t.Fatal("the drain peer's two readers did not reach their EOFs within the 10s hang guard")
	}
	select {
	case <-peer.gotEOF:
	default:
		t.Error("both connections were read to their end, and gotEOF is not closed")
	}
}

// TestAPendingDialOutlivesTheParkBound is the socket term of the park bound's waker (ADR 0123): with liftParkBound
// at 5 ms and a dial that answers after 60 ms, tcp-connect-park.wasm's callback-lifted wait still reads wasmtime's
// `listening` row. A pending dial is a waker, as a producer's Read is, so the bound does not end a wait the dial is
// going to satisfy. (p3tcp cannot witness this: its `run` is sync-lifted, and the bound is the callback loop's.)
//
// Neutered, run: hostWaitPendingLocked without the socket term, and run fails with ErrLiftParkExpired.
func TestAPendingDialOutlivesTheParkBound(t *testing.T) {
	t.Setenv(asyncGateEnv, "1")
	prev := liftParkBound
	liftParkBound = 5 * time.Millisecond
	defer func() { liftParkBound = prev }()
	peer := startPeer(t, peerSilent)
	h := NewHost(io.Discard, io.Discard, nil)
	h.InheritNetwork = true
	h.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		time.Sleep(60 * time.Millisecond) // the setup's delay, past the bound twelve times; nothing is asserted on it
		var d net.Dialer
		return d.DialContext(ctx, network, address)
	}
	if got := runConnectPark(t, h, peer.port); got != tcpConnectParkReading(t, "listening") {
		t.Errorf("run = %s, want wasmtime's %s", got, tcpConnectParkReading(t, "listening"))
	}
}
