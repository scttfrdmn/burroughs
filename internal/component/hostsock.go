// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// WASI 0.3's TCP (#1235's E7a, ADR 0123; #1277's E7b-2, ADR 0125): `wasi:sockets/types@0.3`'s `tcp-socket` as a
// host resource, its async `connect`, `send` and `receive` over streams, `bind`, `listen` and its stream of
// accepted sockets, `set-listen-backlog-size`, and the getters Rust std reaches. Name lookup is E7c's (#1278).
//
// # One OS socket, shared
//
// `sockets.wit` gives the handle and the streams derived from it one OS socket, which closes only when the last
// of them goes. So the connection is reference-counted (`sockConn`): connect's success gives the handle one
// reference, `receive` and `send` take one each and release it when their stream is finished, and the last
// release closes the `net.Conn`. **A listener is counted the same way** (`sockListener`, ADR 0125): bind gives the
// handle one reference, listen's stream takes one, and the last release closes it. An accepted socket holds none.
//
// # Goroutines, and Close
//
// Four kinds run per socket: the dial, the send writer, the receive producer's Read, and the listen stream's
// Accept (hostproducer.go). Each is counted in the instance's registry (`hostNet`) before it starts, and the
// registry refuses to count one after `Close` has stopped it. `Close` cancels every pending dial and closes every
// listener and every connection without a live send writer, which unblocks every Read and Accept, and then **waits
// for every one of them** (walker.close). A connection with a live send writer is left to that writer (ADR 0127,
// grave #1308): it writes the bytes the guest was told were complete, under a write deadline of sendFlushBound,
// and then closes the connection, which ends that connection's Read. This is where a socket differs from stdin,
// whose Read is abandoned (#1274): a socket is the instance's own to close.
//
// # Locks
//
// The order is: the run slot → `asyncHandles.mu` → { `hostResources.mu`, a leaf; `tcpSocket.mu` → `hostNet.mu` }
// (ADR 0125). `asyncHandles.mu` may be held while a socket's lock or the registry's is taken, never the reverse.
// The listen stream's copy mints an own under `asyncHandles.mu`, which is acyclic because `hostResources.mu` is a
// leaf: nothing is taken under it, and no destructor runs under it. A resource lend is taken and released with
// none of the others held.

// tcpSocketResource is `wasi:sockets/types@0.3::tcp-socket`. Its destructor releases the handle's reference to
// the connection, which closes it if no stream holds one.
var tcpSocketResource = newHostResource("wasi:sockets/types::tcp-socket", destroyTCPSocket)

// sendBufCap bounds the bytes a send holds that the guest has written and the connection has not yet taken.
const sendBufCap = 64 << 10

// sendFlushBound is how long, from Close's stop, a send writer has to write the bytes a guest's writes were told
// were complete (ADR 0127, grave #1308): at most sendBufCap of them, the write in flight and the buffer behind it.
// It is the connection's write deadline, so it bounds Close. A peer reading at 32 KiB/s or faster receives every
// byte. It is reached only when the peer has stopped reading and the kernel's buffers are full, and then the bytes
// the deadline cuts off are lost, which is the price of a Close that returns.
const sendFlushBound = 2 * time.Second

// The address families, in `ip-address-family`'s case order, which is its flat encoding.
const (
	familyIPv4 = 0
	familyIPv6 = 1
)

// tcpState is sockets.wit's states. bound and listening are ADR 0125's: bind listens at once, so a bound socket
// has an OS listener, and listen only flips the state and returns the stream.
type tcpState int

const (
	tcpUnbound tcpState = iota
	tcpBound
	tcpListening
	tcpConnecting
	tcpConnected
	tcpClosed
)

// tcpSocket is the object behind a `tcp-socket` handle. Its fields are guarded by mu, which is taken before the
// registry's lock and never with a lock other than `asyncHandles.mu` held outside it (ADR 0125's order).
type tcpSocket struct {
	net    *hostNet
	family int
	mu     sync.Mutex
	state  tcpState
	conn   *sockConn     // the handle's reference, once connected
	ln     *sockListener // the handle's reference, once bound, until a connect from bound releases it
	local  netip.AddrPort
	remote netip.AddrPort
	// received and sent record that receive and send were called: each may be called once.
	received, sent bool
	// backlog is set-listen-backlog-size's last value: recorded, and not applied (ADR 0125), which the WIT permits.
	backlog uint64
	// opts are the options the guest has set, recorded whatever the state and applied where Go's net makes an OS
	// socket: the bind's listen, the connect's dial, and each accept from this socket's listener (ADR 0176).
	opts tcpOptions
}

// sockListener is one OS listener and its reference count, guarded by the registry's lock: sockConn's shape for
// the handle and the listen stream (ADR 0125).
type sockListener struct {
	l      net.Listener
	refs   int
	closed bool
}

// sockConn is one OS connection and its reference count, guarded by the registry's lock.
type sockConn struct {
	c      *net.TCPConn
	refs   int
	closed bool
	// writer is a send writer's goroutine live on the connection: at most one, since send may be called once.
	// leftToWriter is Close's stop having left the connection's close to that writer, for after its flush (ADR 0127).
	writer, leftToWriter bool
}

// sockDial is one pending connect, in its instance's registry until its dial returns, the guest cancels it, or
// Close stops it: E5's claim pattern (hostwait.go), so exactly one of the three resolves it.
type sockDial struct {
	h       *asyncHandles
	sock    *tcpSocket
	cancel  context.CancelFunc
	release func() // the connect's lend of self
	resolve func(canon.Value)
}

// hostNet is one component instance's sockets: its live connections, listeners, pending dials and pending name
// lookups (ADR 0126), its UDP sockets that have an OS socket (ADR 0140), and every socket goroutine it has started. It
// lives in the instance's hostResources, so a nested instance has its own.
type hostNet struct {
	mu        sync.Mutex
	conns     map[*sockConn]struct{}
	listeners map[*sockListener]struct{}
	dials     map[*sockDial]struct{}
	lookups   map[*nameLookup]struct{}
	udps      map[*udpSocket]struct{}
	stopped   bool
	wg        sync.WaitGroup
}

func newHostNet() *hostNet {
	return &hostNet{
		conns: map[*sockConn]struct{}{}, listeners: map[*sockListener]struct{}{}, dials: map[*sockDial]struct{}{},
		lookups: map[*nameLookup]struct{}{}, udps: map[*udpSocket]struct{}{},
	}
}

// adoptUDP registers a UDP socket whose OS socket its bind has just made, so Close can close it (ADR 0140). After
// stop it is refused, and the caller closes the OS socket. The caller may hold the socket's lock, the permitted order.
func (n *hostNet) adoptUDP(s *udpSocket) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.stopped {
		return false
	}
	n.udps[s] = struct{}{}
	return true
}

// forgetUDP removes a UDP socket its destructor has closed.
func (n *hostNet) forgetUDP(s *udpSocket) {
	n.mu.Lock()
	delete(n.udps, s)
	n.mu.Unlock()
}

// startLookup registers a pending name lookup and counts its goroutine, startDial's shape.
func (n *hostNet) startLookup(l *nameLookup) (ended func(), ok bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.stopped {
		return nil, false
	}
	n.lookups[l] = struct{}{}
	n.wg.Add(1)
	return n.wg.Done, true
}

// claimLookup removes l from the registry and reports whether this caller removed it.
func (n *hostNet) claimLookup(l *nameLookup) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, ok := n.lookups[l]; !ok {
		return false
	}
	delete(n.lookups, l)
	return true
}

// adoptListener registers a new listener with one reference, the handle's. After stop it is closed instead.
func (n *hostNet) adoptListener(l net.Listener) (*sockListener, bool) {
	n.mu.Lock()
	if n.stopped {
		n.mu.Unlock()
		_ = l.Close() // the instance is closing; nobody reads the close's error
		return nil, false
	}
	sl := &sockListener{l: l, refs: 1}
	n.listeners[sl] = struct{}{}
	n.mu.Unlock()
	return sl, true
}

// retainListener takes another reference to a live listener, the listen stream's.
func (n *hostNet) retainListener(sl *sockListener) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if sl.closed {
		return false
	}
	sl.refs++
	return true
}

// releaseListener drops one reference, and the last closes the listener, with the lock released.
//
// NEUTER: close at every release, and TestTheListenerOutlivesTheHandleWhileItsStreamHoldsIt's read after the
// handle's drop is DROPPED with no socket.
func (n *hostNet) releaseListener(sl *sockListener) {
	n.mu.Lock()
	sl.refs--
	last := sl.refs <= 0 && !sl.closed
	if last {
		sl.closed = true
		delete(n.listeners, sl)
	}
	n.mu.Unlock()
	if last {
		_ = sl.l.Close() // a close's error has no reader: every holder has gone
	}
}

// track counts a socket goroutine about to start, and returns the call that marks it ended. After stop, none is
// counted and none may start.
func (n *hostNet) track() (ended func(), ok bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.stopped {
		return nil, false
	}
	n.wg.Add(1)
	return n.wg.Done, true
}

// trackWriter is track for a send's writer goroutine over sc: it also marks the connection as having a live writer,
// so that Close's stop leaves its close to the writer (ADR 0127). The call it returns ends the goroutine, and closes
// the connection first if the stop left it so. The caller may hold asyncHandles.mu, the permitted order.
func (n *hostNet) trackWriter(sc *sockConn) (ended func(), ok bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.stopped {
		return nil, false
	}
	n.wg.Add(1)
	sc.writer = true
	return func() {
		n.mu.Lock()
		sc.writer = false
		left := sc.leftToWriter
		n.mu.Unlock()
		if left {
			_ = sc.c.Close() // the instance is closing, and the flush has ended; nobody reads the close's error
		}
		n.wg.Done()
	}, true
}

// startDial registers a pending dial and counts its goroutine.
func (n *hostNet) startDial(d *sockDial) (ended func(), ok bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.stopped {
		return nil, false
	}
	n.dials[d] = struct{}{}
	n.wg.Add(1)
	return n.wg.Done, true
}

// claim removes d from the registry and reports whether this caller removed it.
func (n *hostNet) claim(d *sockDial) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, ok := n.dials[d]; !ok {
		return false
	}
	delete(n.dials, d)
	return true
}

// adopt registers a new connection with one reference, the handle's. After stop it is closed instead.
func (n *hostNet) adopt(c *net.TCPConn) (*sockConn, bool) {
	n.mu.Lock()
	if n.stopped {
		n.mu.Unlock()
		_ = c.Close() // the instance is closing; nobody reads the close's error
		return nil, false
	}
	sc := &sockConn{c: c, refs: 1}
	n.conns[sc] = struct{}{}
	n.mu.Unlock()
	return sc, true
}

// retain takes another reference to a live connection.
func (n *hostNet) retain(sc *sockConn) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if sc.closed {
		return false
	}
	sc.refs++
	return true
}

// release drops one reference, and the last closes the connection, with the lock released.
//
// NEUTER: close at every release, and TestTheConnectionOutlivesTheHandleWhileAStreamHoldsIt's read after the
// handle's drop is DROPPED with nothing.
func (n *hostNet) release(sc *sockConn) {
	n.mu.Lock()
	sc.refs--
	last := sc.refs <= 0 && !sc.closed
	if last {
		sc.closed = true
		delete(n.conns, sc)
	}
	n.mu.Unlock()
	if last {
		_ = sc.c.Close() // a close's error has no reader: every holder has gone
	}
}

// stop is Close's: no socket goroutine starts after it, every pending dial is cancelled and its lend released,
// and every listener and every connection without a live send writer is closed, which ends every Accept and Read
// in flight. wait then waits them out. A connection accepted and not yet delivered to the guest is one of the
// connections (ADR 0125).
//
// **A connection with a live send writer is not closed here** (ADR 0127, grave #1308). Its writer may hold bytes
// the guest's writes were told were complete, in its buffer or in a Write in flight, and a close would discard the
// one and abort the other where wasmtime 49.0.3 delivers both. So the connection gets a write deadline of
// sendFlushBound, which bounds that Write and the flush after it, and its close is left to the writer, which
// closes it when it ends (trackWriter). That close ends the connection's Read, and wait waits for the writer.
//
// NEUTER: return before closing the connections, and TestCloseEndsASocketsGoroutines' Close hangs on the
// receive reader blocked in Read.
func (n *hostNet) stop() {
	n.mu.Lock()
	n.stopped = true
	dials := n.dials
	n.dials = map[*sockDial]struct{}{}
	conns := make([]*sockConn, 0, len(n.conns))
	var flushing []*sockConn
	for sc := range n.conns {
		sc.closed = true
		// NEUTER: close a writer's connection here too, as before grave #1308, and both of
		// TestCloseDeliversTheBytesASendWriterHolds' peers read short, tcp-send-tail's 266240 of wasmtime's 294912 and
		// p3tcp's 200704 of 262144, the Write in flight aborted; TestTheStopsFlushEndsAtItsDeadline's wait returns
		// before the bound.
		if sc.writer {
			sc.leftToWriter = true
			flushing = append(flushing, sc)
			continue
		}
		conns = append(conns, sc)
	}
	n.conns = map[*sockConn]struct{}{}
	lns := make([]*sockListener, 0, len(n.listeners))
	for sl := range n.listeners {
		sl.closed = true
		lns = append(lns, sl)
	}
	n.listeners = map[*sockListener]struct{}{}
	lookups := n.lookups
	n.lookups = map[*nameLookup]struct{}{}
	udps := n.udps
	n.udps = map[*udpSocket]struct{}{}
	n.mu.Unlock()
	// Every UDP socket is closed, which ends its reader's ReadFrom, and each receive still pending is dropped with its
	// lend released, resolving nothing, as a dial is (ADR 0140). Each socket's lock is taken with the registry's
	// released: the order is udpSocket.mu → hostNet.mu.
	//
	// NEUTER, run: skip this stop, and TestCloseEndsAGuestParkedInUDPReceive's Close does not return within the hang
	// guard, waiting for the reader its pending receive keeps lent. TestUDPMatchesWasmtime passes under it: no row ends
	// with a receive pending, so Close's destructor of every own closes each socket. (TestP3UdpMatchesWasmtime, run after
	// it, failed on the reader that test leaked, not on its own.)
	for s := range udps {
		s.stop()
	}
	// NEUTER: skip the listeners' close, and TestCloseEndsAGuestParkedInAccept's Close hangs, waiting for an Accept
	// that never returns.
	for _, sl := range lns {
		_ = sl.l.Close() // the instance is closing
	}
	for d := range dials {
		d.cancel()
		d.release()
		d.h.mu.Lock()
		d.h.sockPending--
		d.h.mu.Unlock()
	}
	// A pending name lookup is cancelled and resolves nothing (ADR 0126), as a dial is: its goroutine returns
	// promptly, unclaimed, and wait waits it out.
	//
	// NEUTER: skip the cancel, and TestCloseEndsAPendingLookupAndItsGoroutine's Close waits on the held lookup until
	// the hang guard.
	for l := range lookups {
		l.cancel()
		l.h.mu.Lock()
		l.h.sockPending--
		l.h.mu.Unlock()
	}
	for _, sc := range conns {
		_ = sc.c.Close() // the instance is closing
	}
	// NEUTER: skip the deadline, and TestTheStopsFlushEndsAtItsDeadline's wait does not return within its hang guard:
	// the flush to a peer that never reads never ends. TestP3TcpMatchesWasmtime, TestCloseEndsASocketsGoroutines and
	// TestCloseDeliversTheBytesASendWriterHolds pass under it: their peers read, or their writers hold nothing the
	// kernel will not take.
	deadline := time.Now().Add(sendFlushBound)
	for _, sc := range flushing {
		_ = sc.c.SetWriteDeadline(deadline) //nolint:errcheck // fails only on a closed connection: nothing left to bound
	}
}

// wait returns once every socket goroutine has ended.
func (n *hostNet) wait() { n.wg.Wait() }

// destroyTCPSocket is the handle's destructor: the socket is closed, and its references to the connection and the
// listener go. It also releases an accepted socket that was never delivered (ADR 0125). It takes the socket's
// lock and then the registry's, so it never runs under `hostResources.mu`.
func destroyTCPSocket(obj any) error {
	s, ok := obj.(*tcpSocket)
	if !ok {
		return fmt.Errorf("component: a tcp-socket handle held a %T", obj)
	}
	s.mu.Lock()
	sc, sl := s.conn, s.ln
	s.conn, s.ln, s.state = nil, nil, tcpClosed
	s.mu.Unlock()
	if sc != nil {
		s.net.release(sc)
	}
	if sl != nil {
		s.net.releaseListener(sl)
	}
	return nil
}

// The WIT's types, built through the codec's constructors.

// sockErrorCodeLabels are `wasi:sockets/types@0.3`'s `error-code` cases, in order; the last, `other`, carries an
// `option<string>`.
var sockErrorCodeLabels = []string{
	"access-denied", "not-supported", "invalid-argument", "out-of-memory", "timeout", "invalid-state",
	"address-not-bindable", "address-in-use", "remote-unreachable", "connection-refused", "connection-broken",
	"connection-reset", "connection-aborted", "datagram-too-large", "other",
}

func sockErrorCodeType() canon.Type {
	other := canon.OptionType(canon.Type{Kind: canon.KindString})
	cases := make([]canon.Case, len(sockErrorCodeLabels))
	for i, l := range sockErrorCodeLabels {
		cases[i] = canon.Case{Name: l}
	}
	cases[len(cases)-1].Type = &other
	return canon.VariantType(cases...)
}

// sockResultType is `result<ok, error-code>`; nil ok is `result<_, error-code>`, the futures' payload and
// connect's result.
func sockResultType(ok *canon.Type) canon.Type {
	ec := sockErrorCodeType()
	return canon.ResultType(ok, &ec)
}

func sockFuturePayloadType() (canon.Type, error) { return sockResultType(nil), nil }

// sockErr is `result::err(code)` at `result<ok, error-code>`. `other` carries none: a string would be lowered
// through the guest's realloc, from a goroutine's store (ADR 0123).
func sockErr(ok *canon.Type, label string) canon.Value {
	ec := sockErrorCodeType()
	var code canon.Value
	var err error
	if label == "other" {
		none, nerr := canon.None(canon.OptionType(canon.Type{Kind: canon.KindString}))
		if nerr != nil {
			panic(nerr) // unreachable: a constant option type
		}
		code, err = canon.Variant(ec, "other", &none)
	} else {
		code, err = canon.Variant(ec, label, nil)
	}
	if err != nil {
		panic(err) // unreachable: every label passed is one of sockErrorCodeLabels
	}
	v, err := canon.Variant(sockResultType(ok), "error", &code)
	if err != nil {
		panic(err)
	}
	return v
}

// sockOK is `result::ok` at `result<_, error-code>`.
func sockOK() canon.Value {
	v, err := canon.Variant(sockResultType(nil), "ok", nil)
	if err != nil {
		panic(err) // unreachable: a constant type
	}
	return v
}

func u8T() canon.Type  { return canon.Type{Kind: canon.KindU8} }
func u16T() canon.Type { return canon.Type{Kind: canon.KindU16} }
func u32T() canon.Type { return canon.Type{Kind: canon.KindU32} }

func ipv4SocketAddressType() canon.Type {
	return canon.RecordType(canon.Field{Name: "port", Type: u16T()},
		canon.Field{Name: "address", Type: canon.TupleType(u8T(), u8T(), u8T(), u8T())})
}

func ipv6SocketAddressType() canon.Type {
	u := u16T()
	return canon.RecordType(canon.Field{Name: "port", Type: u16T()}, canon.Field{Name: "flow-info", Type: u32T()},
		canon.Field{Name: "address", Type: canon.TupleType(u, u, u, u, u, u, u, u)},
		canon.Field{Name: "scope-id", Type: u32T()})
}

func ipSocketAddressType() canon.Type {
	v4, v6 := ipv4SocketAddressType(), ipv6SocketAddressType()
	return canon.VariantType(canon.Case{Name: "ipv4", Type: &v4}, canon.Case{Name: "ipv6", Type: &v6})
}

// socketAddressValue builds an `ip-socket-address`.
func socketAddressValue(ap netip.AddrPort) (canon.Value, error) {
	tuple := func(t canon.Type, vs ...canon.Value) (canon.Value, error) {
		m := make(map[string]canon.Value, len(vs))
		for i, v := range vs {
			m[strconv.Itoa(i)] = v
		}
		return canon.Record(t, m)
	}
	a := ap.Addr()
	if a.Is4() {
		b := a.As4()
		addr, err := tuple(canon.TupleType(u8T(), u8T(), u8T(), u8T()), canon.U8(b[0]), canon.U8(b[1]), canon.U8(b[2]), canon.U8(b[3]))
		if err != nil {
			return canon.Value{}, err
		}
		rec, err := canon.Record(ipv4SocketAddressType(), map[string]canon.Value{"port": canon.U16(ap.Port()), "address": addr})
		if err != nil {
			return canon.Value{}, err
		}
		return canon.Variant(ipSocketAddressType(), "ipv4", &rec)
	}
	b := a.As16()
	ws := make([]canon.Value, 8)
	ts := make([]canon.Type, 8)
	for i := range 8 {
		ws[i], ts[i] = canon.U16(binary.BigEndian.Uint16(b[2*i:])), u16T()
	}
	addr, err := tuple(canon.TupleType(ts...), ws...)
	if err != nil {
		return canon.Value{}, err
	}
	scope, _ := strconv.ParseUint(a.Zone(), 10, 32) //nolint:errcheck // a named zone has no scope id to report; 0
	rec, err := canon.Record(ipv6SocketAddressType(), map[string]canon.Value{
		"port": canon.U16(ap.Port()), "flow-info": canon.U32(0), "address": addr, "scope-id": canon.U32(uint32(scope)),
	})
	if err != nil {
		return canon.Value{}, err
	}
	return canon.Variant(ipSocketAddressType(), "ipv6", &rec)
}

// decodeSocketAddress reads an `ip-socket-address` from its 12 flat words: the discriminant, then the case's
// fields as def:flatten_type lays them out, every word an i32 (ipv4: port, four octets; ipv6: port, flow-info,
// eight segments, scope-id). op names the method whose argument it is, connect's or bind's, for the messages.
func decodeSocketAddress(op string, w []interp.Value) (family int, ap netip.AddrPort, err error) {
	return decodeSocketAddressOf("tcp-socket."+op, w)
}

// decodeSocketAddressOf is decodeSocketAddress for any method, named in full in the messages: a udp-socket's too
// (ADR 0140).
//
// NEUTER, run: read the ipv6 segments little-endian, and TestUDPMatchesWasmtime's bind-v6, sendto-v6, dial-v6 and max-v6
// rows fail in both gate states: ::1 decodes as 100::, so bind-v6 reads address-not-bindable (0x00008586), and
// TestP3UdpMatchesWasmtime's granted runs differ at the v6 lines. Every ipv4 row passes, and so do bind-refusals'
// and bind-more's ipv6 refusals, which the host makes before the address is used.
func decodeSocketAddressOf(name string, w []interp.Value) (family int, ap netip.AddrPort, err error) {
	if len(w) != 12 {
		return 0, netip.AddrPort{}, fmt.Errorf("component: %s: an ip-socket-address is 12 flat words, got %d", name, len(w))
	}
	word := func(i int) uint32 { return uint32(w[i].Bits) }
	switch word(0) {
	case familyIPv4:
		a := netip.AddrFrom4([4]byte{byte(word(2)), byte(word(3)), byte(word(4)), byte(word(5))})
		return familyIPv4, netip.AddrPortFrom(a, uint16(word(1))), nil
	case familyIPv6:
		var b [16]byte
		for i := range 8 {
			binary.BigEndian.PutUint16(b[2*i:], uint16(word(3+i)))
		}
		a := netip.AddrFrom16(b)
		if s := word(11); s != 0 {
			a = a.WithZone(strconv.FormatUint(uint64(s), 10))
		}
		return familyIPv6, netip.AddrPortFrom(a, uint16(word(1))), nil
	default:
		return 0, netip.AddrPort{}, &interp.Trap{Reason: fmt.Sprintf("%s: ip-socket-address case %d out of range", name, word(0))}
	}
}

// sockErrorLabel maps a Go network error to its `error-code` case (ADR 0123), by errno; anything unrecognised is
// `other`. A dial's own timeout and a deadline are `timeout`.
func sockErrorLabel(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		if l, ok := sockErrnoLabels[errno]; ok {
			return l
		}
	}
	var ne net.Error
	if errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return "timeout"
	}
	return "other"
}

// sockErrnoLabels is the POSIX errnos' mapping, with the platform's own numbers added (hostsock_windows.go).
var sockErrnoLabels = func() map[syscall.Errno]string {
	m := map[syscall.Errno]string{
		syscall.ECONNREFUSED:  "connection-refused",
		syscall.ECONNRESET:    "connection-reset",
		syscall.ECONNABORTED:  "connection-aborted",
		syscall.EPIPE:         "connection-broken",
		syscall.ETIMEDOUT:     "timeout",
		syscall.EHOSTUNREACH:  "remote-unreachable",
		syscall.ENETUNREACH:   "remote-unreachable",
		syscall.EADDRINUSE:    "address-in-use",
		syscall.EADDRNOTAVAIL: "address-in-use",
		syscall.EACCES:        "access-denied",
		syscall.EPERM:         "access-denied",
	}
	for k, v := range platformErrnoLabels {
		m[k] = v
	}
	return m
}()

// sockErrResult is a failed Read's or Write's future value: `err(code)` at the futures' payload type.
func sockErrResult(err error) canon.Value { return sockErr(nil, sockErrorLabel(err)) }

// tcpCreate is `[static]tcp-socket.create: func(address-family) -> result<tcp-socket, error-code>`, flattened
// to (family, ret). **With the network not granted it is `err(access-denied)`** (ADR 0123): wasmtime 49.0.3's
// reading with no network flag, measured, and the one switch Scott's stamp mirrors.
//
// NEUTER: drop the grant check, and TestTheNetworkIsDeniedAtCreateWithoutTheGrant's create returns ok with a handle.
// TestP3TcpMatchesWasmtime's denied rows pass under it: connect's own check answers access-denied, and std maps
// both to PermissionDenied.
func (h *Host) tcpCreate(res *hostResources) interp.CanonFunc {
	return func(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) != 2 {
			return nil, fmt.Errorf("component: tcp-socket.create: got %d core args, want 2 (address-family, ret)", len(args))
		}
		fam := uint32(args[0].Bits)
		if fam > familyIPv6 {
			return nil, &interp.Trap{Reason: fmt.Sprintf("tcp-socket.create: ip-address-family case %d out of range", fam)}
		}
		own := canon.OwnType(tcpSocketResource.rt)
		ret := int(uint32(args[1].Bits))
		if !h.InheritNetwork {
			return nil, canon.StoreVia(guestHeap{c}, sockErr(&own, "access-denied"), ret)
		}
		idx := res.mint(tcpSocketResource, &tcpSocket{net: res.net, family: int(fam)})
		handle := canon.Own(tcpSocketResource.rt, uint32(idx))
		v, err := canon.Variant(sockResultType(&own), "ok", &handle)
		return nil, lowerResult(c, uint64(uint32(ret)), v, err)
	}
}

// tcpConnect is `[method]tcp-socket.connect: async func(remote-address: ip-socket-address) -> result<_,
// error-code>`. Its 13 flat parameters spill, and the lower loads them flat (ADR 0123): self, then the address's
// 12 words. self is lent for the subtask's life: released when the dial resolves, is cancelled, or Close stops
// it.
//
// The dial runs on a goroutine of its own, the one dial site, authorised by ADR 0123 in the census
// (TestEveryEngineGoroutineIsAtASiteADecisionAuthorises), started as the impl's host window closes
// (`asyncHandles.afterHost`, #1416). It runs no guest code, and its result reaches the guest through onResolve,
// ADR 0101's discipline. It ends when DialContext returns, which a cancel or Close makes prompt.
func (h *Host) tcpConnect(async *asyncHandles, res *hostResources) asyncLowerImpl {
	return func(c *interp.CanonCaller, onStart func() []interp.Value, onResolve func(canon.Value)) (func(), error) {
		args := onStart()
		if len(args) != 13 {
			return nil, fmt.Errorf("component: tcp-socket.connect: got %d flat parameters, want 13 (self, remote-address)", len(args))
		}
		sock, release, err := lendAs[*tcpSocket](res, tcpSocketResource, args[0].Int32())
		if err != nil {
			return nil, err
		}
		fam, addr, err := decodeSocketAddress("connect", args[1:])
		if err != nil {
			release()
			return nil, err
		}
		// An error the WIT names is the subtask's result, resolved inline: RETURNED, with no dial.
		fail := func(label string) (func(), error) {
			release()
			onResolve(sockErr(nil, label))
			return nil, nil
		}
		if !h.InheritNetwork {
			return fail("access-denied") // unreachable while create refuses: the grant is checked at both
		}
		// **A connect from bound is allowed** (sockets.wit's connect: "If the socket was not already explicitly
		// bound"; ADR 0125). Bound means listening on the OS (bind listens eagerly), so the listener is released
		// once the arguments are accepted, and the dial is made from its address, which keeps the bound port as
		// wasmtime 49.0.3 does (tcp-bind-listen.reading's connect-bound).
		sock.mu.Lock()
		state, sfam, local, opts := sock.state, sock.family, sock.local, sock.opts
		if state == tcpUnbound || state == tcpBound {
			sock.state = tcpConnecting
		}
		sock.mu.Unlock()
		if state != tcpUnbound && state != tcpBound {
			return fail("invalid-state")
		}
		// **The limited broadcast is not unicast either** (#1624): sockets.wit's connect refuses a remote address that is
		// not unicast with `invalid-argument`, and wasmtime 49.0.3 answers so for 255.255.255.255 as for a multicast
		// address (sockets-tcp-connect's test_non_unicast). netip has no IsBroadcast, so it is compared, as bind's
		// tcpUnicastBindable compares it. Without the compare, the dial reaches the OS and answers `other`.
		//
		// NEUTER, run: the broadcast compare dropped. TestConnectRefusesANonUnicastRemoteAddress's broadcast row starts a
		// dial (packed STARTED) and reads `other` (case 14), and the W1 lane's sockets-tcp-connect fails at
		// sockets-tcp-connect.rs:52.
		ip := addr.Addr()
		if fam != sfam || addr.Port() == 0 || ip.IsUnspecified() || ip.Is4In6() || ip.IsMulticast() ||
			ip == netip.AddrFrom4([4]byte{255, 255, 255, 255}) {
			sock.mu.Lock()
			sock.state = state // an argument refused before any attempt leaves the socket as it was
			sock.mu.Unlock()
			return fail("invalid-argument")
		}
		var from *net.TCPAddr
		if state == tcpBound {
			sock.mu.Lock()
			sl := sock.ln
			sock.ln = nil
			sock.mu.Unlock()
			if sl != nil {
				res.net.releaseListener(sl) // the handle's is the only reference: no stream exists until listen
			}
			from = net.TCPAddrFromAddrPort(local)
		}
		network := "tcp4"
		if fam == familyIPv6 {
			network = "tcp6"
		}
		ctx, cancel := context.WithCancel(context.Background())
		d := &sockDial{h: async, sock: sock, cancel: cancel, release: release, resolve: onResolve}
		ended, ok := res.net.startDial(d)
		if !ok {
			cancel()
			return fail("invalid-state") // Close has stopped the instance's sockets
		}
		async.mu.Lock()
		async.sockPending++ // a waker for the park bound until the dial's resolution is stored
		async.mu.Unlock()
		dial := h.dial
		if dial == nil {
			// **The record is applied before the SYN** (ADR 0176), in Control, so the buffer sizes shape the window; and
			// KeepAlive is negative, so the connection's keep-alive is the kernel's and the guest's, not Go's 15 s.
			//
			// NEUTER, run on darwin: drop Control, and TestATCPOptionSetBeforeConnectIsTheConnections reads keep-alive 0
			// and an idle time of 60 s, the kernel's, once connected. Restore Go's default KeepAlive instead, and its unset
			// row reads keep-alive 1, and its set row an idle time of 15 s: Go's keep-alive overwrites the guest's after the
			// dial.
			dialer := net.Dialer{KeepAlive: -1, Control: func(_, _ string, rc syscall.RawConn) error {
				return applyTCPOptions(rc, sfam, &opts)
			}}
			if from != nil {
				dialer.LocalAddr = from
			}
			dial = dialer.DialContext
		}
		// **The dial starts as the impl's host window closes, never inside it** (#1416, #1414's shape). A resolution that
		// arrives while the window is open is queued, and leaveHost applies it before the lower reads whether the
		// subtask has resolved, so a loopback dial that won the race made the lower return RETURNED, where wasmtime
		// 49.0.3 returns STARTED every time (tcp-bind-listen.reading's connect-status). Started from the window's queue
		// instead, the dial's resolution finds the window closed and waits for the run slot, which the caller holds until
		// the lower has returned STARTED. Outside any window (a test's direct call), it starts at once.
		//
		// NEUTER, run: start the dial here at once, as before #1416, with the window widened by a bounded wait for the
		// dial's finish (up to 100 ms, not committed), and TestTcpBindListenMatchesWasmtime's connect-status reads
		// 0x00020002 (RETURNED for both connects) in 40 of 40 runs on darwin; with the dial started from the window's
		// queue and the same widening, 0x00010001 in 40 of 40. **Unwidened, the old start never read RETURNED in this
		// row**: 0 of 1200 runs under -race and 0 of 1200 plain in a Linux container (debian bookworm, linux/arm64; two
		// connects a run), and the repaired start the same. The repair is taken by construction, as the lookup's is
		// measured: the shape is #1414's, and PR #1280's CI met the inline path on both Linux runners, through
		// tcp-connect-park, whose reading masks it.
		async.afterHost(c, func() {
			go func() {
				defer ended()
				conn, derr := dial(ctx, network, addr.String())
				d.finish(res.net.claim(d), conn, derr)
			}()
		})
		return d.cancelSubtask(res.net), nil
	}
}

// finish is the dial's return. Unclaimed, the guest's cancel or Close resolved it already, and a connection
// that arrived anyway is closed. Claimed, the socket is connected or closed and the subtask resolves with the
// result.
func (d *sockDial) finish(claimed bool, c net.Conn, derr error) {
	defer d.cancel()
	if !claimed {
		if c != nil {
			_ = c.Close() // nobody holds it
		}
		return
	}
	v := sockOK()
	tc, isTCP := c.(*net.TCPConn)
	switch {
	case derr != nil:
		v = sockErr(nil, sockErrorLabel(derr))
		d.sock.mu.Lock()
		d.sock.state = tcpClosed // "After a failed connection attempt, the socket will be in the closed state"
		d.sock.mu.Unlock()
	case !isTCP:
		_ = c.Close() // unreachable: a tcp dial returns a *net.TCPConn
		v = sockErr(nil, "other")
	default:
		sc, ok := d.sock.net.adopt(tc)
		d.sock.mu.Lock()
		if ok {
			d.sock.state, d.sock.conn = tcpConnected, sc
			d.sock.local, _ = netip.ParseAddrPort(tc.LocalAddr().String())   //nolint:errcheck // a TCP address parses
			d.sock.remote, _ = netip.ParseAddrPort(tc.RemoteAddr().String()) //nolint:errcheck // a TCP address parses
		} else {
			d.sock.state = tcpClosed
			v = sockErr(nil, "invalid-state")
		}
		d.sock.mu.Unlock()
	}
	// NEUTER: never release, and TestP3TcpMatchesWasmtime's guest traps dropping the socket it connected, its
	// handle still lent.
	d.release()
	d.resolve(v)
	d.h.mu.Lock()
	d.h.sockPending--
	d.h.mu.Unlock()
}

// cancelSubtask is the connect subtask's onCancel: it runs as host code on the canceller's goroutine, so its
// CANCELLED resolution is queued and applied before the canceller reads the subtask's state (hostWait.cancel's
// shape). A dial that returned first has resolved it, and the cancel does nothing (#1009).
//
// NEUTER: return without claiming or resolving, and TestACancelledConnectResolvesCancelledAndItsDialEnds's
// cancel reads BLOCKED.
func (d *sockDial) cancelSubtask(n *hostNet) func() {
	return func() {
		if !n.claim(d) {
			return
		}
		d.cancel()
		d.sock.mu.Lock()
		d.sock.state = tcpClosed
		d.sock.mu.Unlock()
		d.release()
		d.resolve(canon.NoResolution())
		d.h.mu.Lock()
		d.h.sockPending--
		d.h.mu.Unlock()
	}
}

// tcpGetLocalAddress and tcpGetRemoteAddress are `get-local-address` and `get-remote-address: func() ->
// result<ip-socket-address, error-code>`, flattened to (self, ret). The local address is a bound, listening or
// connected socket's (ADR 0125: bind listens at once, so the port is exact from bind, as wasmtime 49.0.3 reads it
// between bind and listen), and the remote address a connected socket's; anything else is `invalid-state`.
//
// NEUTER: answer the local address for a connected socket only, as E7a did, and TestP3TcpServeMatchesWasmtime's
// listener address line reads NotConnected (std's invalid-state) rather than the property;
// TestTcpBindListenMatchesWasmtime's local-between, listen-unbound and connect-bound rows read invalid-state too.
func (h *Host) tcpGetLocalAddress(_ *hostResources, c *interp.CanonCaller, self *tcpSocket, args []interp.Value) ([]interp.Value, error) {
	return tcpAddressGetter(c, self, args, "get-local-address", func(s *tcpSocket) (netip.AddrPort, bool) {
		return s.local, s.state == tcpBound || s.state == tcpListening || s.state == tcpConnected
	})
}

func (h *Host) tcpGetRemoteAddress(_ *hostResources, c *interp.CanonCaller, self *tcpSocket, args []interp.Value) ([]interp.Value, error) {
	return tcpAddressGetter(c, self, args, "get-remote-address", func(s *tcpSocket) (netip.AddrPort, bool) {
		return s.remote, s.state == tcpConnected
	})
}

// tcpAddressGetter lowers which's address, or `invalid-state` when which reports the socket has none. which runs
// under the socket's lock.
func tcpAddressGetter(c *interp.CanonCaller, self *tcpSocket, args []interp.Value, name string, which func(*tcpSocket) (netip.AddrPort, bool)) ([]interp.Value, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("component: tcp-socket.%s: got %d core args, want 2 (self, ret)", name, len(args)+1)
	}
	ret := uint64(uint32(args[0].Bits))
	addrT := ipSocketAddressType()
	self.mu.Lock()
	ap, has := which(self)
	self.mu.Unlock()
	if !has {
		return nil, lowerResult(c, ret, sockErr(&addrT, "invalid-state"), nil)
	}
	av, err := socketAddressValue(ap)
	if err != nil {
		return nil, fmt.Errorf("component: tcp-socket.%s: %w", name, err)
	}
	v, verr := canon.Variant(sockResultType(&addrT), "ok", &av)
	return nil, lowerResult(c, ret, v, verr)
}

// tcpGetAddressFamily is `get-address-family: func() -> ip-address-family`, one flat i32.
func (h *Host) tcpGetAddressFamily(_ *hostResources, _ *interp.CanonCaller, self *tcpSocket, _ []interp.Value) ([]interp.Value, error) {
	return []interp.Value{interp.I32(int32(self.family))}, nil
}

// tcpGetIsListening is `get-is-listening: func() -> bool`: whether the socket is in the listening state.
func (h *Host) tcpGetIsListening(_ *hostResources, _ *interp.CanonCaller, self *tcpSocket, _ []interp.Value) ([]interp.Value, error) {
	self.mu.Lock()
	listening := self.state == tcpListening
	self.mu.Unlock()
	if listening {
		return []interp.Value{interp.I32(1)}, nil
	}
	return []interp.Value{interp.I32(0)}, nil
}

// tcpUnicastBindable reports whether ip may be bound by a socket of family fam: its family, and a unicast address
// that is not IPv4-mapped (sockets.wit's bind: `invalid-argument` otherwise). The unspecified address is allowed.
func tcpUnicastBindable(fam int, ap netip.AddrPort) bool {
	ip := ap.Addr()
	if (fam == familyIPv4) != ip.Is4() || ip.Is4In6() || ip.IsMulticast() {
		return false
	}
	return ip != netip.AddrFrom4([4]byte{255, 255, 255, 255})
}

// wsaEADDRNOTAVAIL is Windows' WSAEADDRNOTAVAIL. A POSIX kernel never returns the number, so one table serves both.
const wsaEADDRNOTAVAIL syscall.Errno = 10049

// bindErrorLabel is a bind's `error-code`: an address the host has no interface for is `address-not-bindable`,
// where ADR 0123's table, written for connect, says `address-in-use`; every other error maps by that table.
func bindErrorLabel(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) && (errno == syscall.EADDRNOTAVAIL || errno == wsaEADDRNOTAVAIL) {
		return "address-not-bindable"
	}
	return sockErrorLabel(err)
}

// bindLocked binds the socket to addr by listening on it at once (ADR 0125's eager listen): one portable call,
// and Go sets SO_REUSEADDR on a POSIX listener, as sockets.wit's implementor note asks. The socket is bound, with
// the listener registered and the handle holding its one reference, or it is left unbound with the error's code,
// so the bind may be retried. The caller holds s.mu and has checked the state and the address.
func (h *Host) bindLocked(s *tcpSocket, addr netip.AddrPort) (label string) {
	network := "tcp4"
	if s.family == familyIPv6 {
		network = "tcp6"
	}
	listen := h.listen
	if listen == nil {
		listen = tcpListenNoKeepAlive
	}
	l, err := listen(network, addr.String())
	if err != nil {
		return bindErrorLabel(err)
	}
	// The record is applied once the listener exists (ADR 0176): its buffer sizes are what its accepts start from. A
	// test's listener with no OS socket takes none.
	//
	// NEUTER, run on darwin: skip the apply, and TestATCPOptionSetBeforeTheBindIsTheListeners reads the listener's
	// keep-alive 0 and its idle time 60 s, the kernel's default.
	if sc, ok := l.(syscall.Conn); ok {
		rc, rerr := sc.SyscallConn()
		if rerr == nil {
			rerr = applyTCPOptions(rc, s.family, &s.opts)
		}
		if rerr != nil {
			_ = l.Close() // the bind failed; nobody holds the listener
			return tcpOptionLabel(rerr)
		}
	}
	local, perr := netip.ParseAddrPort(l.Addr().String())
	if perr != nil {
		_ = l.Close() // unreachable: a TCP listener's address parses
		return "other"
	}
	sl, ok := s.net.adoptListener(l)
	if !ok {
		return "invalid-state" // Close has stopped the instance's sockets
	}
	s.state, s.ln, s.local = tcpBound, sl, local
	return ""
}

// tcpBind is `[method]tcp-socket.bind: func(local-address: ip-socket-address) -> result<_, error-code>`, flattened
// to (self, the address's 12 words, ret). A socket that is not unbound is `invalid-state`; an address of another
// family, multicast, broadcast or IPv4-mapped is `invalid-argument`, as tcp-bind-listen.reading reads them.
//
// NEUTER: drop the state check, and TestTcpBindListenMatchesWasmtime's bind-refusals row reads its second bind ok.
func (h *Host) tcpBind(_ *hostResources, c *interp.CanonCaller, self *tcpSocket, args []interp.Value) ([]interp.Value, error) {
	if len(args) != 13 {
		return nil, fmt.Errorf("component: tcp-socket.bind: got %d core args, want 14 (self, local-address, ret)", len(args)+1)
	}
	fam, addr, err := decodeSocketAddress("bind", args[:12])
	if err != nil {
		return nil, err
	}
	ret := uint64(uint32(args[12].Bits))
	label := ""
	switch {
	case !h.InheritNetwork:
		label = "access-denied" // unreachable while create refuses: the grant is checked at both
	case fam != self.family || !tcpUnicastBindable(fam, addr):
		label = "invalid-argument"
	}
	if label == "" {
		self.mu.Lock()
		if self.state != tcpUnbound {
			label = "invalid-state"
		} else {
			label = h.bindLocked(self, addr)
		}
		self.mu.Unlock()
	}
	if label != "" {
		return nil, lowerResult(c, ret, sockErr(nil, label), nil)
	}
	return nil, lowerResult(c, ret, sockOK(), nil)
}

// unspecifiedAddr is the address an implicit bind takes: the family's unspecified address, port 0.
func unspecifiedAddr(fam int) netip.AddrPort {
	if fam == familyIPv6 {
		return netip.AddrPortFrom(netip.IPv6Unspecified(), 0)
	}
	return netip.AddrPortFrom(netip.IPv4Unspecified(), 0)
}

// acceptElem is the listen stream's element, `own<tcp-socket>` at the host's RT, as ADR 0124's descriptor with its
// own arm set: what both of the stream's ends carry, and what a guest's `stream.read` of its declared
// `stream<own<tcp-socket>>` is compared with, structurally (checkStreamEndType).
var acceptElem = func() *elemType {
	t := canon.OwnType(tcpSocketResource.rt)
	return &elemType{known: true, modeled: true, t: &t, size: canon.ElemSize(t), align: canon.Alignment(t), own: tcpSocketResource}
}()

// tcpListen is `[method]tcp-socket.listen: func() -> result<stream<tcp-socket>, error-code>`, flattened to (self,
// ret), served by ADR 0122's producer with an accept source (ADR 0125). An unbound socket is bound implicitly to
// its family's unspecified address, port 0, as the WIT requires. A socket that is not then bound (listening,
// connecting, connected or closed) is `invalid-state`. Otherwise it is listening, the stream takes a reference to
// the listener, and the stream's readable end is the result, lowered as `result<u32, error-code>`, whose layout is
// the stream's: receive's hand-lowered handles' shape, through the codec.
func (h *Host) tcpListen(async *asyncHandles, res *hostResources) interp.CanonFunc {
	return func(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) != 2 {
			return nil, fmt.Errorf("component: tcp-socket.listen: got %d core args, want 2 (self, ret)", len(args))
		}
		sock, release, err := lendAs[*tcpSocket](res, tcpSocketResource, args[0].Int32())
		if err != nil {
			return nil, err
		}
		defer release()
		ret := uint64(uint32(args[1].Bits))
		u := u32T()
		label := ""
		var sl *sockListener
		if !h.InheritNetwork {
			label = "access-denied" // unreachable while create refuses: the grant is checked at both
		} else {
			sock.mu.Lock()
			if sock.state == tcpUnbound {
				label = h.bindLocked(sock, unspecifiedAddr(sock.family))
			}
			switch {
			case label != "":
			case sock.state != tcpBound || sock.ln == nil || !res.net.retainListener(sock.ln):
				label = "invalid-state"
			default:
				sock.state, sl = tcpListening, sock.ln
			}
			sock.mu.Unlock()
		}
		if label != "" {
			return nil, lowerResult(c, ret, sockErr(&u, label), nil)
		}
		n := res.net
		p := &streamProducer{h: async, accept: &sockAccept{ln: sl, net: n, res: res, family: sock.family, owner: sock}, track: n.track}
		p.onDone = func(bool) { n.releaseListener(sl) }
		async.mu.Lock()
		ri := p.mintAcceptLocked()
		async.mu.Unlock()
		idx := canon.U32(uint32(ri))
		v, verr := canon.Variant(sockResultType(&u), "ok", &idx)
		return nil, lowerResult(c, ret, v, verr)
	}
}

// sockAccept is a listen stream's source (ADR 0125): the stream's reference to the listener, the registry its
// accepted connections are adopted into, the table they are minted in, and the family they inherit. owner is the
// listening socket, whose recorded options each accepted socket is given (ADR 0176).
type sockAccept struct {
	ln     *sockListener
	net    *hostNet
	res    *hostResources
	family int
	owner  *tcpSocket
}

// accept is one Accept, on the producer's goroutine with no lock held. A connection is adopted into the registry
// at once, so Close closes it whether or not it is ever delivered, and built into a connected socket with its two
// addresses and the listener's family, holding the adoption's reference.
//
// NEUTER: build the socket over an unadopted connection (a sockConn the registry does not hold), and
// TestAnAcceptedConnectionNeverDeliveredIsClosedAtClose's client reads nothing until its deadline.
func (a *sockAccept) accept() (*tcpSocket, error) {
	c, err := a.ln.l.Accept()
	if err != nil {
		return nil, err
	}
	tc, ok := c.(*net.TCPConn)
	if !ok {
		_ = c.Close() // unreachable: a TCP listener accepts a *net.TCPConn
		return nil, fmt.Errorf("component: tcp-socket.listen: accepted a %T", c)
	}
	sc, ok := a.net.adopt(tc)
	if !ok {
		return nil, net.ErrClosed // Close has stopped the instance's sockets, and adopt closed it
	}
	// **An accepted socket is given the listener's recorded options** (ADR 0176), on every platform: darwin's kernel
	// does not copy the buffer sizes, the IPv6 hop limit or the idle time, which wasmtime 49.0.3 sets there itself, and
	// where a kernel copies one the set writes what the socket already has. An error is ignored, as wasmtime ignores it.
	//
	// NEUTER, run on darwin: skip the apply, and TestAnAcceptedTCPSocketHasItsListenersOptions reads the accepted
	// socket's idle time as 60 s, the kernel's default, not its listener's 42 s. Its keep-alive still reads 1, which
	// darwin's kernel copies. Where a kernel copies the idle time too, as wasmtime 49.0.3 assumes Linux's does, the
	// neuter is vacuous.
	a.owner.mu.Lock()
	opts := a.owner.opts
	a.owner.mu.Unlock()
	if rc, rerr := tc.SyscallConn(); rerr == nil {
		_ = applyTCPOptions(rc, a.family, &opts) //nolint:errcheck // wasmtime 49.0.3 ignores it too
	}
	s := &tcpSocket{net: a.net, family: a.family, state: tcpConnected, conn: sc}
	s.local, _ = netip.ParseAddrPort(tc.LocalAddr().String())   //nolint:errcheck // a TCP address parses
	s.remote, _ = netip.ParseAddrPort(tc.RemoteAddr().String()) //nolint:errcheck // a TCP address parses
	return s, nil
}

// acceptTransient reports an Accept error the listen stream skips (sockets.wit's listen: *"skip over non-fatal
// errors returned by accept"*): the Linux manual's list the WIT quotes, but ENONET, which only Linux defines, with
// ECONNABORTED, ECONNRESET and EINTR. The four ADR 0123's table labels are read through it, so Windows' numbers count.
// Anything else, a closed listener first, is fatal and ends the stream.
//
// NEUTER: return false, and TestATransientAcceptErrorDoesNotEndTheStream's read is DROPPED.
func acceptTransient(err error) bool {
	switch sockErrorLabel(err) {
	case "connection-aborted", "connection-reset", "remote-unreachable":
		return true
	}
	var errno syscall.Errno
	return errors.As(err, &errno) && acceptTransientErrnos[errno]
}

// acceptTransientErrnos are the transient errnos ADR 0123's table has no label for.
var acceptTransientErrnos = map[syscall.Errno]bool{
	syscall.EPROTO: true, syscall.ENOPROTOOPT: true, syscall.ENETDOWN: true, syscall.EHOSTDOWN: true,
	syscall.EOPNOTSUPP: true, syscall.EINTR: true,
}

// tcpSetListenBacklogSize is `[method]tcp-socket.set-listen-backlog-size: func(value: u64) -> result<_,
// error-code>`, flattened to (self, value, ret). 0 is `invalid-argument` before any state is asked, a connecting,
// connected or closed socket `invalid-state`, and anything else is recorded and ok: the value is not applied (ADR
// 0125), which the WIT permits. wasi-libc's listen() calls it with max(backlog, 1) on every path, and fails if it
// does, so it is ok on a listening socket too.
func (h *Host) tcpSetListenBacklogSize(_ *hostResources, c *interp.CanonCaller, self *tcpSocket, args []interp.Value) ([]interp.Value, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("component: tcp-socket.set-listen-backlog-size: got %d core args, want 3 (self, value, ret)", len(args)+1)
	}
	v, ret := args[0].Bits, uint64(uint32(args[1].Bits))
	label := ""
	if v == 0 {
		label = "invalid-argument"
	} else {
		self.mu.Lock()
		switch self.state {
		case tcpConnecting, tcpConnected, tcpClosed:
			label = "invalid-state"
		default:
			self.backlog = v
		}
		self.mu.Unlock()
	}
	if label != "" {
		return nil, lowerResult(c, ret, sockErr(nil, label), nil)
	}
	return nil, lowerResult(c, ret, sockOK(), nil)
}

// takeStream marks a socket's receive or send taken, and returns its connection with a reference for the stream,
// or nil when the socket is not connected or the stream was taken before: the WIT's `invalid-state`.
func (s *tcpSocket) takeStream(send bool) *sockConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	taken := &s.received
	if send {
		taken = &s.sent
	}
	if s.state != tcpConnected || s.conn == nil || *taken {
		return nil
	}
	if !s.net.retain(s.conn) {
		return nil
	}
	*taken = true
	return s.conn
}

// tcpReceive is `[method]tcp-socket.receive: func() -> tuple<stream<u8>, future<result<_, error-code>>>`,
// flattened to (self, ret): read-via-stream's shape, served by ADR 0122's producer over the connection (ADR
// 0123). The end of input is `ok`, the WIT's graceful shutdown, and any other Read error its code. The guest's
// drop of the stream is `shutdown(SHUT_RD)`. A second receive, or one before connecting, is a finished stream
// and `err(invalid-state)`.
func (h *Host) tcpReceive(async *asyncHandles, res *hostResources) interp.CanonFunc {
	return func(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) != 2 {
			return nil, fmt.Errorf("component: tcp-socket.receive: got %d core args, want 2 (self, ret)", len(args))
		}
		sock, release, err := lendAs[*tcpSocket](res, tcpSocketResource, args[0].Int32())
		if err != nil {
			return nil, err
		}
		defer release()
		p := &streamProducer{h: async, ok: sockOK(), mapErr: sockErrResult}
		if sc := sock.takeStream(false); sc != nil {
			n := res.net
			p.src, p.track = sc.c, n.track
			// NEUTER: drop the CloseRead, and TestAReceiveDropShutsTheReadHalf's Read waits out its deadline.
			p.onDone = func(readerDropped bool) {
				if readerDropped {
					_ = sc.c.CloseRead() //nolint:errcheck // the stream is gone; nobody reads the shutdown's error
				}
				n.release(sc)
			}
		} else {
			bad := sockErr(nil, "invalid-state")
			p.final, p.refused = &bad, true
		}
		async.mu.Lock()
		ri, fi := p.mintLocked()
		async.mu.Unlock()
		var buf [8]byte
		binary.LittleEndian.PutUint32(buf[0:], uint32(ri))
		binary.LittleEndian.PutUint32(buf[4:], uint32(fi))
		if werr := c.Write(uint64(uint32(args[1].Bits)), buf[:]); werr != nil {
			return nil, fmt.Errorf("component: tcp-socket.receive: writing the stream and future handles: %w", werr)
		}
		return nil, nil
	}
}

// sockSend is one send: the guest's stream, read by the host into a bounded buffer, and the writer goroutine that
// drains the buffer to the connection (ADR 0123). Every field is guarded by h.mu.
type sockSend struct {
	h      *asyncHandles
	net    *hostNet
	conn   *sockConn
	reader *readableStreamEnd // the guest's stream, whose host read is this send's
	future *readableFutureEnd
	buf    []byte // written by the guest and not yet taken by a Write
	// inFlight is the bytes a Write has taken and not returned from, which count against the cap. closing is the
	// guest's writer having dropped: drain, then CloseWrite. done is the send finished, or stopped.
	inFlight int
	closing  bool
	done     bool
}

// free is the room the buffer has for a guest write.
func (s *sockSend) free() int { return sendBufCap - len(s.buf) - s.inFlight }

// armLocked re-arms the host's read of the guest's stream at the room the buffer has, or leaves no read pending
// when it is full, so a guest write parks until the writer drains. With room and a guest write parked, the copy
// runs now, reading guest memory, so the caller holds the run slot as well as h.mu.
func (s *sockSend) armLocked() error {
	re := s.reader
	re.resolved, re.delivered, re.progress = false, false, 0
	room := s.free()
	if room <= 0 {
		re.hasRead = false
		return nil
	}
	re.readN, re.hasRead = uint32(room), true
	if w := re.conn; w != nil && w.hasWrite && !w.resolved {
		progress, err := driveStreamCopyLocked(re, w)
		if err != nil {
			return err
		}
		w.completeWriteLocked(progress, copyCompleted)
		re.armLocked(progress, copyCompleted)
	}
	return nil
}

// tcpSend is `[method]tcp-socket.send: func(data: stream<u8>) -> future<result<_, error-code>>`, flattened to
// (self, data) -> future: write-via-stream's shape with a writer goroutine for its sink (ADR 0123). A second
// send, or one before connecting, resolves `err(invalid-state)` inline and unlinks the stream, so the guest's
// writes complete DROPPED.
//
// The writer goroutine is the one send site, authorised by ADR 0123 in the census. It runs no guest code: it
// waits for bytes on the instance's host-I/O condition, writes them with no lock held, and delivers what the
// Write freed under ADR 0101's discipline. It ends when the stream is finished, a Write fails, or Close stops it.
func (h *Host) tcpSend(async *asyncHandles, res *hostResources) interp.CanonFunc {
	return func(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) != 2 {
			return nil, fmt.Errorf("component: tcp-socket.send: got %d core args, want 2 (self, data)", len(args))
		}
		sock, release, err := lendAs[*tcpSocket](res, tcpSocketResource, args[0].Int32())
		if err != nil {
			return nil, err
		}
		defer release()
		ri := uint32(args[1].Bits)
		sc := sock.takeStream(true)
		async.mu.Lock()
		defer async.mu.Unlock()
		// The data argument lifts as write-via-stream's does, and traps as the pin's lift does (#1367).
		re, lerr := liftStreamArgLocked(async, "tcp-socket.send", ri)
		if lerr != nil {
			if sc != nil {
				res.net.release(sc) // under h.mu, the permitted order
			}
			return nil, lerr
		}
		if re.conn != nil && re.conn.producer != nil {
			if sc != nil {
				res.net.release(sc)
			}
			return nil, fmt.Errorf("%w: tcp-socket.send of a stream the host produces; a host-to-host copy is not built "+
				"(ADR 0122)", ErrUnsupportedForm)
		}
		okv := sockOK()
		fe := &readableFutureEnd{payload: &okv, elem: elemOfPayload(&okv)} // typed by its payload (#1282 item 1)
		fe.index = async.addLocked(fe)
		var ended func()
		if sc != nil {
			if e, tok := res.net.trackWriter(sc); tok {
				ended = e
			} else {
				res.net.release(sc)
				sc = nil
			}
		}
		if sc == nil {
			bad := sockErr(nil, "invalid-state")
			fe.payload = &bad
			unlinkHostReadLocked(re)
			if cerr := fe.completeLocked(copyCompleted); cerr != nil {
				return nil, cerr
			}
			return []interp.Value{interp.I32(int32(fe.index))}, nil
		}
		if async.hostIO == nil {
			async.hostIO = sync.NewCond(&async.mu)
		}
		s := &sockSend{h: async, net: res.net, conn: sc, reader: re, future: fe}
		if re.writerDropped {
			s.closing = true // the guest dropped its writer before sending: nothing to write, then CloseWrite
		} else {
			// NEUTER: write the bytes to the connection here, inline, and TestCloseEndsASocketsGoroutines' send row
			// never parks: its stream.write is blocked in the Write with asyncHandles.mu held, so Close could not take
			// it either. TestP3TcpMatchesWasmtime passes under it, its 100 KiB fitting the kernel's buffers.
			re.hostSink = func(b []byte) error {
				s.buf = append(s.buf, b...)
				async.hostIO.Broadcast()
				return nil
			}
			re.onHostComplete = func(r copyResult) {
				if r == copyCompleted {
					// The copy ran under the lock the caller holds; re-arming here needs no copy of its own, since no
					// write is parked behind the one that just completed.
					re.resolved, re.delivered, re.progress = false, false, 0
					if room := s.free(); room > 0 {
						re.readN = uint32(room)
					} else {
						re.hasRead = false
					}
					return
				}
				s.closing = true // DROPPED: the guest's writer is gone
				async.hostIO.Broadcast()
			}
			re.caller, re.state = c, copyStateCopying
			if err := s.armLocked(); err != nil {
				ended()
				res.net.release(sc)
				return nil, err
			}
		}
		go func() {
			defer ended()
			s.run()
		}()
		return []interp.Value{interp.I32(int32(fe.index))}, nil
	}
}

// unlinkHostReadLocked makes the guest's stream one whose reader has gone, as stream.drop-readable does: a parked
// write completes DROPPED, and the next completes DROPPED inline. The caller holds h.mu.
func unlinkHostReadLocked(re *readableStreamEnd) {
	re.hostSink, re.onHostComplete, re.hasRead = nil, nil, false
	if w := re.conn; w != nil {
		if w.hasWrite && !w.resolved {
			w.completeWriteLocked(0, copyDropped)
		}
		w.readerDropped, w.conn, re.conn = true, nil, nil
	}
}

// run is the writer goroutine's body: wait for bytes, write them with no lock held, deliver what the Write freed,
// and at the writer's drop CloseWrite and resolve the future. At Close's stop it flushes what the buffer holds.
func (s *sockSend) run() {
	h := s.h
	for {
		h.mu.Lock()
		for len(s.buf) == 0 && !s.closing && !h.producersStopped {
			h.hostIO.Wait()
		}
		if h.producersStopped {
			// Close (grave #1308, ADR 0127): every byte in the buffer is one a guest's write was told was complete,
			// so it is written, as wasmtime 49.0.3, whose kernel already holds such bytes, delivers them. A Write in
			// flight at the stop was let finish, since the stop does not close a writer's connection, and its
			// delivery was dropped. The flush delivers nothing to the guest and holds no lock. The stop has left the
			// connection's close to this goroutine (trackWriter), and its write deadline (hostNet.stop) bounds the
			// Write.
			//
			// NEUTER: return without the flush, and TestCloseDeliversTheBytesASendWriterHolds' tcp-send-tail peer reads
			// 278528 of wasmtime's 294912, its last 16 KiB lost from the buffer, and TestTheStopsFlushEndsAtItsDeadline's
			// wait returns before the bound. Its p3tcp row passes: std's one write loop leaves the buffer empty.
			pending := s.buf
			s.buf = nil
			h.mu.Unlock()
			if len(pending) > 0 {
				_, _ = s.conn.c.Write(pending) //nolint:errcheck // the guest has gone: nobody is left to tell of a loss
			}
			return
		}
		if len(s.buf) == 0 { // closing, and drained
			h.sockPending++ // a waker until the future's resolution is stored
			h.mu.Unlock()
			// NEUTER: skip the CloseWrite, and TestP3TcpMatchesWasmtime's read_to_end waits for an end of stream the
			// peer never sends, until the hang guard.
			cerr := s.conn.c.CloseWrite()
			s.deliver(func() { s.finishLocked(cerr) })
			return
		}
		chunk := s.buf
		s.buf, s.inFlight = nil, len(chunk)
		h.sockPending++ // a waker while the Write is in flight: its delivery may complete a parked write
		h.mu.Unlock()
		_, werr := s.conn.c.Write(chunk)
		s.deliver(func() {
			s.inFlight = 0
			if werr != nil {
				s.finishLocked(werr)
				return
			}
			if err := s.armLocked(); err != nil {
				s.finishLocked(err)
			}
		})
		if werr != nil {
			return
		}
	}
}

// deliver runs a store under ADR 0101's discipline, as the producer's does: queued for the run slot's holder while
// it is in host code, otherwise under the slot on a chain of its own, and dropped if Close has stopped the table.
// f runs under h.mu; the sockPending the caller raised is lowered whether it runs or not.
func (s *sockSend) deliver(f func()) {
	h := s.h
	apply := func() {
		h.mu.Lock()
		h.sockPending--
		if !h.producersStopped && !s.done {
			f()
		}
		h.mu.Unlock()
	}
	h.mu.Lock()
	if h.producersStopped {
		h.sockPending--
		h.mu.Unlock()
		return
	}
	if h.window.inHost > 0 {
		h.window.hostStores = append(h.window.hostStores, apply)
		h.mu.Unlock()
		return
	}
	h.mu.Unlock()
	// A free instance's delivery takes no slot (#1336, ADR 0130's §3), as a producer's does (`deliverStore`).
	if h.agentsRunFree {
		apply()
		return
	}
	ch := &runChain{}
	if !h.acquireRun(ch, nil, h.producerStop) {
		h.mu.Lock()
		h.sockPending--
		h.mu.Unlock()
		return
	}
	defer h.releaseRunFor(ch)
	apply()
}

// finishLocked ends the send: the future resolves `ok`, or the error's code with the stream unlinked so later
// writes complete DROPPED, and the stream's reference to the connection is released. The caller holds h.mu.
func (s *sockSend) finishLocked(err error) {
	s.done = true
	if err != nil {
		bad := sockErr(nil, sockErrorLabel(err))
		s.future.payload = &bad
		unlinkHostReadLocked(s.reader)
	}
	if cerr := s.future.completeLocked(copyCompleted); cerr != nil {
		s.future.completeErr = cerr // surfaced at the future's drop, as write-via-stream's is
	}
	s.net.release(s.conn)
}
