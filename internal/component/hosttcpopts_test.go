// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"context"
	"encoding/binary"
	"math"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/interp"
)

// ADR 0176's witnesses: a tcp-socket's seven options, at the WIT through the sock harness. wasi-testsuite's
// sockets-tcp-properties and sockets-tcp-listen are their lane's witnesses (W1, cmd/burroughs).

// tcpOptRet is where the option calls lower their results.
const tcpOptRet = 512

// tcpOptPayload is each getter's ok payload offset in its `result<T, error-code>`: the payload is aligned to the larger
// of T's alignment and error-code's (4, for its option<string>).
var tcpOptPayload = map[string]uint64{
	"get-keep-alive-enabled": 4, "get-keep-alive-idle-time": 8, "get-keep-alive-interval": 8, "get-keep-alive-count": 4,
	"get-hop-limit": 4, "get-receive-buffer-size": 8, "get-send-buffer-size": 8,
}

// object is the tcpSocket behind handle idx.
func (s sockHarness) object(t *testing.T, idx int32) *tcpSocket {
	t.Helper()
	sock, release, err := lendAs[*tcpSocket](s.res, tcpSocketResource, idx)
	if err != nil {
		t.Fatalf("lending socket %d: %v", idx, err)
	}
	release()
	return sock
}

// errLabel reads an error-code case at ptr as its label.
func (s sockHarness) errLabel(t *testing.T, ptr uint64) string {
	t.Helper()
	b, err := s.cc.Read(ptr, 1)
	if err != nil {
		t.Fatalf("reading an error-code: %v", err)
	}
	if int(b[0]) >= len(sockErrorCodeLabels) {
		t.Fatalf("error-code case %d is past the enum", b[0])
	}
	return sockErrorCodeLabels[b[0]]
}

// setOpt calls setter name with v, and returns "" for ok or the error's label.
func (s sockHarness) setOpt(t *testing.T, sock *tcpSocket, name string, v uint64) string {
	t.Helper()
	fn, ok := s.host.tcpOptionSetters()[name]
	if !ok {
		t.Fatalf("no setter %s", name)
	}
	if _, err := fn(s.res, s.cc, sock, []interp.Value{interp.I64(int64(v)), interp.I32(tcpOptRet)}); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if b, _ := s.cc.Read(tcpOptRet, 1); b[0] == 0 {
		return ""
	}
	return s.errLabel(t, tcpOptRet+4)
}

// getOpt calls getter name, and returns its value (a bool as 0 or 1) or the error's label.
func (s sockHarness) getOpt(t *testing.T, sock *tcpSocket, name string) (uint64, string) {
	t.Helper()
	fn, ok := s.host.tcpOptionGetters()[name]
	if !ok {
		t.Fatalf("no getter %s", name)
	}
	if _, err := fn(s.res, s.cc, sock, []interp.Value{interp.I32(tcpOptRet)}); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	off := tcpOptPayload[name]
	if b, _ := s.cc.Read(tcpOptRet, 1); b[0] != 0 {
		return 0, s.errLabel(t, tcpOptRet+off)
	}
	b, err := s.cc.Read(tcpOptRet+off, 8)
	if err != nil {
		t.Fatalf("reading %s's value: %v", name, err)
	}
	switch name {
	case "get-keep-alive-enabled", "get-hop-limit":
		return uint64(b[0]), ""
	case "get-keep-alive-count":
		return uint64(binary.LittleEndian.Uint32(b)), ""
	}
	return binary.LittleEndian.Uint64(b), ""
}

// mustGet is getOpt with no error allowed.
func (s sockHarness) mustGet(t *testing.T, sock *tcpSocket, name string) uint64 {
	t.Helper()
	v, label := s.getOpt(t, sock, name)
	if label != "" {
		t.Fatalf("%s = err(%s), want ok", name, label)
	}
	return v
}

// TestTCPOptionSettersRefuseZeroAndClampAsWasmtime is sockets-tcp-properties' sets on an unbound socket, read back
// through the probe: 0 is invalid-argument for the six numeric options; a nanosecond of idle time or interval reads
// back as one second, the clamp's floor; and the largest value each type holds is accepted, which without the clamps
// the kernel refuses.
//
// NEUTER, run on darwin: keepSeconds without its max(…, 1 s), and the two 1 ns rows read back 60 s and 75 s, the
// kernel taking 0 seconds as its default. The count's clamp dropped, and its u32 max is recorded, so the next probe's
// apply fails: the count's get and every later get read err(other).
func TestTCPOptionSettersRefuseZeroAndClampAsWasmtime(t *testing.T) {
	s := newSockHarness(t)
	sock := s.object(t, s.create(t))
	for _, name := range []string{
		"set-keep-alive-idle-time", "set-keep-alive-interval", "set-keep-alive-count", "set-hop-limit",
		"set-receive-buffer-size", "set-send-buffer-size",
	} {
		if got := s.setOpt(t, sock, name, 0); got != "invalid-argument" {
			t.Errorf("%s(0) = %q, want invalid-argument", name, got)
		}
	}
	for _, row := range []struct {
		set, get string
		v, want  uint64
	}{
		{"set-keep-alive-idle-time", "get-keep-alive-idle-time", 1, nanosPerSecond},
		{"set-keep-alive-interval", "get-keep-alive-interval", 1, nanosPerSecond},
		{"set-keep-alive-idle-time", "get-keep-alive-idle-time", 42 * nanosPerSecond, 42 * nanosPerSecond},
		{"set-keep-alive-interval", "get-keep-alive-interval", 42 * nanosPerSecond, 42 * nanosPerSecond},
		{"set-keep-alive-count", "get-keep-alive-count", 42, 42},
		{"set-hop-limit", "get-hop-limit", 42, 42},
		{"set-receive-buffer-size", "get-receive-buffer-size", 0x10000, 0x10000},
		{"set-send-buffer-size", "get-send-buffer-size", 0x10000, 0x10000},
		{"set-keep-alive-enabled", "get-keep-alive-enabled", 1, 1},
		{"set-keep-alive-enabled", "get-keep-alive-enabled", 0, 0},
	} {
		if got := s.setOpt(t, sock, row.set, row.v); got != "" {
			t.Errorf("%s(%d) = err(%s), want ok", row.set, row.v, got)
			continue
		}
		if got := s.mustGet(t, sock, row.get); got != row.want {
			t.Errorf("%s after %s(%d) = %d, want %d", row.get, row.set, row.v, got, row.want)
		}
	}
	for _, row := range []struct {
		name string
		v    uint64
	}{
		{"set-keep-alive-idle-time", math.MaxUint64},
		{"set-keep-alive-interval", math.MaxUint64},
		{"set-keep-alive-count", math.MaxUint32},
		{"set-hop-limit", math.MaxUint8},
		{"set-receive-buffer-size", math.MaxUint64},
		{"set-send-buffer-size", math.MaxUint64},
	} {
		if got := s.setOpt(t, sock, row.name, row.v); got != "" {
			t.Errorf("%s(%d) = err(%s), want ok: the value is clamped", row.name, row.v, got)
		}
		// The probe applies the record, so a value the kernel refuses fails the get too.
		if _, got := s.getOpt(t, sock, "get"+row.name[len("set"):]); got != "" {
			t.Errorf("get%s after %s(%d) = err(%s), want ok", row.name[len("set"):], row.name, row.v, got)
		}
	}
}

// TestATCPOptionCallWhileConnectingIsInvalidState is wasmtime 49.0.3's TcpSocket::as_fd while connecting, and its order
// of checks: every get and set is invalid-state, but idle time, interval and count refuse 0 before asking the state.
//
// NEUTER, run: optionStateLocked answering "" for a connecting socket, and every get and every non-zero set reads ok,
// the probe and the record standing in for a socket the call does not have. The hop limit's and the buffer sizes' 0
// read invalid-argument, their state no longer asked first.
func TestATCPOptionCallWhileConnectingIsInvalidState(t *testing.T) {
	s := newSockHarness(t)
	entered := make(chan struct{})
	s.host.dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	idx := s.create(t)
	sock := s.object(t, idx)
	if packed := s.connect(t, idx, netip.MustParseAddrPort("127.0.0.1:9")); subtaskState(packed&0xf) != subtaskStarted {
		t.Fatalf("connect returned %#x, want STARTED: the dial is held", packed)
	}
	select {
	case <-entered:
	case <-time.After(10 * time.Second): // a harness hang guard, not a measurement
		t.Fatal("the dial did not start within the 10s hang guard")
	}
	for name := range tcpOptPayload {
		if _, got := s.getOpt(t, sock, name); got != "invalid-state" {
			t.Errorf("%s while connecting = %q, want invalid-state", name, got)
		}
	}
	for _, row := range []struct {
		name string
		v    uint64
		want string
	}{
		{"set-keep-alive-enabled", 1, "invalid-state"},
		{"set-keep-alive-idle-time", 42, "invalid-state"},
		{"set-keep-alive-idle-time", 0, "invalid-argument"},
		{"set-keep-alive-interval", 0, "invalid-argument"},
		{"set-keep-alive-count", 0, "invalid-argument"},
		{"set-keep-alive-count", 42, "invalid-state"},
		{"set-hop-limit", 0, "invalid-state"},
		{"set-receive-buffer-size", 0, "invalid-state"},
		{"set-send-buffer-size", 0, "invalid-state"},
	} {
		if got := s.setOpt(t, sock, row.name, row.v); got != row.want {
			t.Errorf("%s(%d) while connecting = %q, want %q", row.name, row.v, got, row.want)
		}
	}
}

// TestATCPOptionSetBeforeConnectIsTheConnections is the dial's half of ADR 0176: keep-alive and an idle time of 42 s
// set on an unbound socket are the connection's once connected, and a socket that set nothing has keep-alive off, as a
// wasmtime connection has, where Go's dialer turns its own on.
//
// The neuters are recorded at the dialer, in tcpConnect.
func TestATCPOptionSetBeforeConnectIsTheConnections(t *testing.T) {
	s := newSockHarness(t)
	peer := startPeer(t, peerSilent)
	t.Cleanup(peer.shut)
	to := netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), uint16(peer.port))

	idx := s.create(t)
	sock := s.object(t, idx)
	for name, v := range map[string]uint64{"set-keep-alive-enabled": 1, "set-keep-alive-idle-time": 42 * nanosPerSecond} {
		if got := s.setOpt(t, sock, name, v); got != "" {
			t.Fatalf("%s(%d) = err(%s), want ok", name, v, got)
		}
	}
	if packed := s.connect(t, idx, to); packed != uint32(subtaskReturned) {
		if st := s.awaitResolved(t, packed>>4); st != subtaskReturned {
			t.Fatalf("connect resolved %d, want RETURNED", st)
		}
	}
	if b, _ := s.cc.Read(128, 1); b[0] != 0 {
		t.Fatalf("connect returned err, case %q", s.errLabel(t, 132))
	}
	if got := s.mustGet(t, sock, "get-keep-alive-enabled"); got != 1 {
		t.Errorf("the connection's keep-alive = %d, want 1: set before connect", got)
	}
	if got := s.mustGet(t, sock, "get-keep-alive-idle-time"); got != 42*nanosPerSecond {
		t.Errorf("the connection's idle time = %d ns, want 42 s: set before connect", got)
	}

	plain := s.object(t, s.connected(t, peer))
	if got := s.mustGet(t, plain, "get-keep-alive-enabled"); got != 0 {
		t.Errorf("an unset connection's keep-alive = %d, want 0, the kernel's: Go's default keep-alive is on", got)
	}
}

// TestATCPOptionSetBeforeTheBindIsTheListeners is the bind's half: options recorded on an unbound socket are its
// listener's once bound.
//
// The neuter is recorded at the apply, in bindLocked.
func TestATCPOptionSetBeforeTheBindIsTheListeners(t *testing.T) {
	s := newSockHarness(t)
	sock := s.object(t, s.create(t))
	for name, v := range map[string]uint64{"set-keep-alive-enabled": 1, "set-keep-alive-idle-time": 42 * nanosPerSecond} {
		if got := s.setOpt(t, sock, name, v); got != "" {
			t.Fatalf("%s(%d) = err(%s), want ok", name, v, got)
		}
	}
	sock.mu.Lock()
	label := s.host.bindLocked(sock, netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), 0))
	sock.mu.Unlock()
	if label != "" {
		t.Fatalf("bind = err(%s), want ok", label)
	}
	if got := s.mustGet(t, sock, "get-keep-alive-enabled"); got != 1 {
		t.Errorf("the listener's keep-alive = %d, want 1: set before the bind", got)
	}
	if got := s.mustGet(t, sock, "get-keep-alive-idle-time"); got != 42*nanosPerSecond {
		t.Errorf("the listener's idle time = %d ns, want 42 s: set before the bind", got)
	}
}

// TestAnAcceptedTCPSocketHasItsListenersOptions is the accept's half, sockets-tcp-listen's test_inherited_properties
// with the listener's options set: a listener given keep-alive and an idle time of 42 s after its bind accepts a
// socket with both, darwin's kernel copying the first and not the second. A listener that set nothing accepts a
// socket with keep-alive off, its own, where net.Listen's accepted connections have Go's keep-alive on.
//
// The neuter of the apply is recorded in sockAccept.accept. NEUTER, run: bind through net.Listen again, and the unset
// row reads keep-alive 1, and the W1 lane fails sockets-tcp-listen at line 38, its keep-alive comparison.
func TestAnAcceptedTCPSocketHasItsListenersOptions(t *testing.T) {
	for _, row := range []struct {
		name string
		set  map[string]uint64
		want map[string]uint64
	}{
		{
			"set",
			map[string]uint64{"set-keep-alive-enabled": 1, "set-keep-alive-idle-time": 42 * nanosPerSecond},
			map[string]uint64{"get-keep-alive-enabled": 1, "get-keep-alive-idle-time": 42 * nanosPerSecond},
		},
		{"unset", nil, map[string]uint64{"get-keep-alive-enabled": 0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newSockHarness(t)
			sock := s.object(t, s.create(t))
			sock.mu.Lock()
			label := s.host.bindLocked(sock, netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), 0))
			ln, local := sock.ln, sock.local
			sock.mu.Unlock()
			if label != "" {
				t.Fatalf("bind = err(%s), want ok", label)
			}
			for name, v := range row.set {
				if got := s.setOpt(t, sock, name, v); got != "" {
					t.Fatalf("%s(%d) on the listener = err(%s), want ok", name, v, got)
				}
			}
			a := &sockAccept{ln: ln, net: s.res.net, res: s.res, family: familyIPv4, owner: sock}
			type result struct {
				s   *tcpSocket
				err error
			}
			got := make(chan result, 1)
			go func() {
				as, err := a.accept()
				got <- result{as, err}
			}()
			c, err := net.Dial("tcp4", local.String())
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			defer c.Close()
			var r result
			select {
			case r = <-got:
			case <-time.After(10 * time.Second): // a harness hang guard, not a measurement
				t.Fatal("the accept did not return within the 10s hang guard")
			}
			if r.err != nil {
				t.Fatalf("accept: %v", r.err)
			}
			for name, want := range row.want {
				if v := s.mustGet(t, r.s, name); v != want {
					t.Errorf("the accepted socket's %s = %d, want %d", name, v, want)
				}
			}
		})
	}
}
