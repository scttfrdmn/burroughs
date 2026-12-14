// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"syscall"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// A tcp-socket's seven options (ADR 0176): keep-alive's flag, idle time, interval and count, the hop limit, and the two
// buffer sizes. ADR 0140's design for UDP, applied to TCP: a set is recorded whatever the state, and goes to the kernel
// where the socket has an OS socket. The record is applied where Go's net makes one: the bind's listen, the connect's
// dial and each accept. A get reads the kernel, or a probe's before there is an OS socket. wasmtime 49.0.3's clamps and
// order of checks are kept method by method (crates/wasi/src/sockets/tcp.rs, TcpSocket's option methods).

// tcpOpt names one of the seven options.
type tcpOpt int

const (
	tcpOptKeepAlive tcpOpt = iota
	tcpOptKeepIdle
	tcpOptKeepInterval
	tcpOptKeepCount
	tcpOptHopLimit
	tcpOptRecvBuffer
	tcpOptSendBuffer
	tcpOptCount // the number of options
)

// tcpOptions is a socket's record: each option's value as the kernel is given it, once set. Idle time and interval are
// whole seconds, the kernel's unit.
type tcpOptions struct {
	set [tcpOptCount]bool
	val [tcpOptCount]int
}

// tcpSockopt is option o's level and name for a socket of family fam. ok is false where the platform has no such
// option (tcpKeepSockopt), which the option's methods answer `not-supported`.
func tcpSockopt(fam int, o tcpOpt) (level, name int, ok bool) {
	switch o {
	case tcpOptKeepAlive:
		return syscall.SOL_SOCKET, syscall.SO_KEEPALIVE, true
	case tcpOptHopLimit:
		level, name = udpSockopt(fam, udpOptHopLimit)
	case tcpOptRecvBuffer:
		level, name = udpSockopt(fam, udpOptRecvBuffer)
	case tcpOptSendBuffer:
		level, name = udpSockopt(fam, udpOptSendBuffer)
	default:
		return tcpKeepSockopt(o)
	}
	return level, name, true
}

// isBufferOpt reports a buffer size, whose ENOBUFS is the kernel declining a size it may clamp, which the WIT accepts.
func isBufferOpt(o tcpOpt) bool { return o == tcpOptRecvBuffer || o == tcpOptSendBuffer }

// applyTCPOptions sets every recorded option on rc.
func applyTCPOptions(rc syscall.RawConn, fam int, opts *tcpOptions) error {
	for o := range tcpOptCount {
		if !opts.set[o] {
			continue
		}
		level, name, ok := tcpSockopt(fam, o)
		if !ok {
			continue // unreachable: a set the platform has no option for is refused, never recorded
		}
		if err := osSetInt(rc, level, name, opts.val[o]); err != nil && (!isBufferOpt(o) || !isNoBufs(err)) {
			return err
		}
	}
	return nil
}

// tcpListenPlain is bind's listen and the probe's: a plain TCP socket with Go's keep-alive off, as wasmtime 49.0.3's
// listener is (ADR 0176).
//
// Its KeepAlive is negative, so an accepted connection's keep-alive options are the kernel's, where net.Listen turns
// Go's own on (idle time 15 s, interval 15 s, count 9, measured on darwin).
//
// MPTCP is off. Go's listeners default to MPTCP on Linux wherever the kernel has it enabled (net/dial.go's
// defaultMPTCPEnabledListen, go1.26.12). An MPTCP socket that has not fallen back to TCP sets five IP-level options
// and reads three, refusing the rest with EOPNOTSUPP, IP_TTL among them, and reads no IPV6 option at all (Linux v6.8,
// net/mptcp/sockopt.c: mptcp_setsockopt_v4, mptcp_getsockopt_v4, mptcp_getsockopt). So the hop limit was
// not-supported on a listener and on the probe. A bind or a probe with the hop limit recorded failed outright, and an
// accept from a plain TCP client, which is a fallback, read 64.
//
// NEUTER, run: this tree without SetMultipathTCP(false), on CI's ubuntu-24.04 and ubuntu-24.04-arm runners (run
// 49378680390), and TestTCPOptionSettersRefuseZeroAndClampAsWasmtime reads get-hop-limit err(not-supported) on the
// probe; the W1 lane fails sockets-tcp-listen at line 48 (a listener's hop limit) and sockets-tcp-properties at line
// 69 (keep-alive's get, its probe applying the recorded hop limit). darwin has no MPTCP, and janus (net.mptcp.enabled
// 0) and OrbStack's kernel (no MPTCP) pass it either way, so this witness is Linux with MPTCP enabled, which CI's
// runners are.
func tcpListenPlain(network, address string) (net.Listener, error) {
	lc := net.ListenConfig{KeepAlive: -1}
	lc.SetMultipathTCP(false)
	return lc.Listen(context.Background(), network, address)
}

// tcpOptionLabel is an option call's `error-code`: a socket Close has closed is `invalid-state`, and anything else
// maps as a UDP option's error does.
func tcpOptionLabel(err error) string {
	if errors.Is(err, net.ErrClosed) {
		return "invalid-state"
	}
	return udpErrorLabel(udpOpOption, err)
}

// optionStateLocked is `invalid-state` for a socket with no socket to ask: connecting, as wasmtime's TcpSocket::as_fd
// answers, or closed, where wasmtime answers the failed connect's own code (#1682). The caller holds s.mu.
func (s *tcpSocket) optionStateLocked() string {
	if s.state == tcpConnecting || s.state == tcpClosed {
		return "invalid-state"
	}
	return ""
}

// rawConnLocked is the kernel's socket for s: its listener's while bound or listening, its connection's while
// connected, and nil while unbound. The caller holds s.mu and has checked optionStateLocked.
func (s *tcpSocket) rawConnLocked() (syscall.RawConn, error) {
	var sc syscall.Conn
	switch {
	case s.state == tcpConnected && s.conn != nil:
		sc = s.conn.c
	case (s.state == tcpBound || s.state == tcpListening) && s.ln != nil:
		c, ok := s.ln.l.(syscall.Conn)
		if !ok {
			return nil, errors.ErrUnsupported // a test's listener with no OS socket
		}
		sc = c
	default:
		return nil, nil
	}
	return sc.SyscallConn()
}

// probeLocked reads option o before the socket has an OS socket (ADR 0176): from a listener made for the call on the
// family's loopback address, port 0, with the record applied, so the kernel's default and its rounding are the
// kernel's own. Loopback rather than UDP's unspecified address, so the probe accepts nothing from off the host while
// it lives. The caller holds s.mu.
func (s *tcpSocket) probeLocked(level, name int) (int, error) {
	network, addr := "tcp4", netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), 0)
	if s.family == familyIPv6 {
		network, addr = "tcp6", netip.AddrPortFrom(netip.IPv6Loopback(), 0)
	}
	l, err := tcpListenPlain(network, addr.String())
	if err != nil {
		return 0, err
	}
	defer l.Close()
	sc, ok := l.(syscall.Conn)
	if !ok {
		return 0, errors.ErrUnsupported // unreachable: a TCP listener has an OS socket
	}
	rc, err := sc.SyscallConn()
	if err != nil {
		return 0, err
	}
	if err := applyTCPOptions(rc, s.family, &s.opts); err != nil {
		return 0, err
	}
	return osGetInt(rc, level, name)
}

// getOption is option o's value as the kernel reports it, or the call's `error-code`.
func (s *tcpSocket) getOption(o tcpOpt) (v int, label string) {
	level, name, ok := tcpSockopt(s.family, o)
	if !ok {
		return 0, "not-supported"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if l := s.optionStateLocked(); l != "" {
		return 0, l
	}
	rc, err := s.rawConnLocked()
	switch {
	case err != nil:
	case rc == nil:
		v, err = s.probeLocked(level, name)
	default:
		v, err = osGetInt(rc, level, name)
	}
	if err != nil {
		return 0, tcpOptionLabel(err)
	}
	return v, ""
}

// setOption sets option o to v, validated and clamped by the caller: on the kernel's socket where there is one, and
// recorded whatever the state, so a connect from bound and an accept carry it. An error leaves the record as it was.
func (s *tcpSocket) setOption(o tcpOpt, v int) string {
	level, name, ok := tcpSockopt(s.family, o)
	if !ok {
		return "not-supported"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if l := s.optionStateLocked(); l != "" {
		return l
	}
	rc, err := s.rawConnLocked()
	if err == nil && rc != nil {
		if err = osSetInt(rc, level, name, v); err != nil && isBufferOpt(o) && isNoBufs(err) {
			err = nil
		}
	}
	if err != nil {
		return tcpOptionLabel(err)
	}
	s.opts.set[o], s.opts.val[o] = true, v
	return ""
}

// The clamps, wasmtime 49.0.3's clamp_keep_alive_time and clamp_keep_alive_count: Linux's limits, the lowest across
// the platforms it supports, and a floor so a value is never rounded down to 0.
const (
	tcpKeepTimeMax  = math.MaxInt16 // seconds
	tcpKeepCountMax = math.MaxInt8
	nanosPerSecond  = 1_000_000_000
)

// keepSeconds is a keep-alive time in nanoseconds as the kernel is given it: clamped to [1 s, 32767 s], in whole
// seconds.
func keepSeconds(ns uint64) int {
	return int(min(max(ns, nanosPerSecond), tcpKeepTimeMax*nanosPerSecond) / nanosPerSecond)
}

// tcpGetOption is an option getter's: `func() -> result<T, error-code>`, flattened to (self, ret), the kernel's value
// converted by conv.
func (h *Host) tcpGetOption(o tcpOpt, method string, t canon.Type, conv func(int) canon.Value) func(*hostResources, *interp.CanonCaller, *tcpSocket, []interp.Value) ([]interp.Value, error) {
	return func(_ *hostResources, c *interp.CanonCaller, self *tcpSocket, args []interp.Value) ([]interp.Value, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("component: tcp-socket.%s: got %d core args, want 2 (self, ret)", method, len(args)+1)
		}
		ret := uint64(uint32(args[0].Bits))
		v, label := self.getOption(o)
		if label != "" {
			return nil, lowerResult(c, ret, sockErr(&t, label), nil)
		}
		val := conv(v)
		r, verr := canon.Variant(sockResultType(&t), "ok", &val)
		return nil, lowerResult(c, ret, r, verr)
	}
}

// tcpOptionGetters are the seven getters' WIT names, each with its result type and its conversion from the kernel's int.
func (h *Host) tcpOptionGetters() map[string]func(*hostResources, *interp.CanonCaller, *tcpSocket, []interp.Value) ([]interp.Value, error) {
	u64 := canon.Type{Kind: canon.KindU64}
	seconds := func(v int) canon.Value { return canon.U64(uint64(max(v, 0)) * nanosPerSecond) }
	return map[string]func(*hostResources, *interp.CanonCaller, *tcpSocket, []interp.Value) ([]interp.Value, error){
		// darwin answers SO_KEEPALIVE's own value, 8, for on (ADR 0176's measurement).
		"get-keep-alive-enabled": h.tcpGetOption(tcpOptKeepAlive, "get-keep-alive-enabled", canon.Type{Kind: canon.KindBool},
			func(v int) canon.Value { return canon.Bool(v != 0) }),
		"get-keep-alive-idle-time": h.tcpGetOption(tcpOptKeepIdle, "get-keep-alive-idle-time", u64, seconds),
		"get-keep-alive-interval":  h.tcpGetOption(tcpOptKeepInterval, "get-keep-alive-interval", u64, seconds),
		"get-keep-alive-count": h.tcpGetOption(tcpOptKeepCount, "get-keep-alive-count", u32T(),
			func(v int) canon.Value { return canon.U32(uint32(v)) }),
		// Read as a u8, so darwin's IPv6 −1 is 255, as udpGetHopLimit reads it and wasmtime 49.0.3 does.
		"get-hop-limit": h.tcpGetOption(tcpOptHopLimit, "get-hop-limit", u8T(),
			func(v int) canon.Value { return canon.U8(uint8(v)) }),
		"get-receive-buffer-size": h.tcpGetOption(tcpOptRecvBuffer, "get-receive-buffer-size", u64,
			func(v int) canon.Value { return canon.U64(uint64(max(bufferSizeRead(v), 0))) }),
		"get-send-buffer-size": h.tcpGetOption(tcpOptSendBuffer, "get-send-buffer-size", u64,
			func(v int) canon.Value { return canon.U64(uint64(max(bufferSizeRead(v), 0))) }),
	}
}

// tcpSetOption is an option setter's: `func(value: T) -> result<_, error-code>`, flattened to (self, value, ret).
// valid maps the flat value to the kernel's, or to an `error-code`; stateFirst asks the socket's state before valid,
// the order wasmtime 49.0.3 checks the hop limit and the buffer sizes in. Idle time, interval and count refuse 0 first.
func (h *Host) tcpSetOption(o tcpOpt, method string, stateFirst bool, valid func(uint64) (int, string)) func(*hostResources, *interp.CanonCaller, *tcpSocket, []interp.Value) ([]interp.Value, error) {
	return func(_ *hostResources, c *interp.CanonCaller, self *tcpSocket, args []interp.Value) ([]interp.Value, error) {
		if len(args) != 2 {
			return nil, fmt.Errorf("component: tcp-socket.%s: got %d core args, want 3 (self, value, ret)", method, len(args)+1)
		}
		ret := uint64(uint32(args[1].Bits))
		if stateFirst {
			self.mu.Lock()
			label := self.optionStateLocked()
			self.mu.Unlock()
			if label != "" {
				return nil, udpResult(c, ret, label)
			}
		}
		v, label := valid(args[0].Bits)
		if label == "" {
			label = self.setOption(o, v)
		}
		return nil, udpResult(c, ret, label)
	}
}

// tcpOptionSetters are the seven setters' WIT names. Each takes the low bits of its flat word that its type has
// (def:lift_flat_unsigned), and refuses 0 with `invalid-argument` as the WIT says, but keep-alive's flag, which is a
// bool (def:lift_flat: any non-zero word is true).
func (h *Host) tcpOptionSetters() map[string]func(*hostResources, *interp.CanonCaller, *tcpSocket, []interp.Value) ([]interp.Value, error) {
	nonZero := func(v uint64, k int) (int, string) {
		if v == 0 {
			return 0, "invalid-argument"
		}
		return k, ""
	}
	keepTime := func(v uint64) (int, string) { return nonZero(v, keepSeconds(v)) }
	buffer := func(v uint64) (int, string) { return nonZero(v, int(min(v, math.MaxInt32))) }
	return map[string]func(*hostResources, *interp.CanonCaller, *tcpSocket, []interp.Value) ([]interp.Value, error){
		"set-keep-alive-enabled": h.tcpSetOption(tcpOptKeepAlive, "set-keep-alive-enabled", false, func(v uint64) (int, string) {
			if uint32(v) != 0 {
				return 1, ""
			}
			return 0, ""
		}),
		"set-keep-alive-idle-time": h.tcpSetOption(tcpOptKeepIdle, "set-keep-alive-idle-time", false, keepTime),
		"set-keep-alive-interval":  h.tcpSetOption(tcpOptKeepInterval, "set-keep-alive-interval", false, keepTime),
		"set-keep-alive-count": h.tcpSetOption(tcpOptKeepCount, "set-keep-alive-count", false, func(v uint64) (int, string) {
			n := uint32(v)
			return nonZero(uint64(n), int(min(n, tcpKeepCountMax)))
		}),
		"set-hop-limit": h.tcpSetOption(tcpOptHopLimit, "set-hop-limit", true, func(v uint64) (int, string) {
			n := uint8(v)
			return nonZero(uint64(n), int(n))
		}),
		"set-receive-buffer-size": h.tcpSetOption(tcpOptRecvBuffer, "set-receive-buffer-size", true, buffer),
		"set-send-buffer-size":    h.tcpSetOption(tcpOptSendBuffer, "set-send-buffer-size", true, buffer),
	}
}
