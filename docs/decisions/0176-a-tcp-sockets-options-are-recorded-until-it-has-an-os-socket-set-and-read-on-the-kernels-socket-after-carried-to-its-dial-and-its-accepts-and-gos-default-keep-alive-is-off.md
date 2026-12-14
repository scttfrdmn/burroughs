# 0176 — A `tcp-socket`'s options are recorded until it has an OS socket, set and read on the kernel's socket after, carried to its dial and its accepts, and Go's default keep-alive is off

Date: 2026-12-14 · Status: **accepted**, as the repair of [#1625](https://github.com/scttfrdmn/burroughs/issues/1625), a wrong answer the WASI 0.3 lane found (W1, [ADR 0169](0169-the-wasi-testsuite-wasip3-lane-drives-the-burroughs-cli-as-upstreams-adapters-drive-a-runtime-and-every-non-pass-is-a-named-refusal-or-a-filed-defect.md)). The v0.21.0 plan ([#1617](https://github.com/scttfrdmn/burroughs/issues/1617)), which Scott approved in plan mode on 2026-12-12, orders that such a wrong answer is *"a defect, repaired in its own slice"*. This record decides how. It is an engine mechanism inside `internal/component`: no contract text governs it, it adds nothing public, and it reverses no stamped ADR, since [ADR 0123](0123-a-tcp-socket-is-a-host-resource-over-a-shared-connection-connect-is-an-async-method-whose-spilled-parameters-are-loaded-flat-and-send-and-receive-are-host-stream-goroutines-behind-a-network-grant.md) recorded these options as out of scope rather than refused them. So by the #647 review (*"Report decisions taken, not rulings requested"*) it is decided here. The approval was given in session and recorded by the actor it was given to, so it has no independent provenance (*a `Status:` field is a citation to an approval*, [the law](../laws/decisions-and-thesis.md#a-status-field-is-a-citation-to-an-approval-and-approvals-are-artifacts-with-provenance)), and commits resting on it are `Ratio-Class: carried`.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

wasi-testsuite's `sockets-tcp-properties` and `sockets-tcp-listen` are refused at link here: *"import wasi:sockets/types@0.3.2::[method]tcp-socket.get-keep-alive-enabled is not provided"*. The pinned wasmtime 49.0.3 passes both. `tcp-socket` has fourteen methods this host does not serve: keep-alive's enabled flag, idle time, interval and count (a getter and a setter each), the hop limit, and the receive and send buffer sizes. ADR 0123 listed them as out of scope.

**The oracle's rules,** from wasmtime 49.0.3's `crates/wasi/src/sockets/tcp.rs` (`TcpSocket`'s option methods, `clamp_keep_alive_time`, `clamp_keep_alive_count`) and `mod.rs` (`set_unicast_hop_limit`, `set_receive_buffer_size`, `normalize_set_buffer_size`, `normalize_get_buffer_size`):

- Its socket exists from `create`, so every call reads or sets the kernel's option. While connecting, every call is `invalid-state` (`TcpSocket::as_fd`).
- **0 is `invalid-argument`** for idle time, interval, count, hop limit and both buffer sizes. Idle time, interval and count check the value before the state, and the other three check the state first.
- Idle time and interval are nanoseconds, clamped to [1 s, 32767 s] and set in whole seconds. Count is clamped to [1, 127]. A buffer size is clamped to [1, 2³¹−1], and the kernel's `ENOBUFS` is accepted. A buffer size read back on Linux is halved, the rule `bufferSizeRead` already follows for UDP (grave #1628).
- **On macOS an accepted socket is given the listener's buffer sizes, IPv6 hop limit and idle time**, when the guest set them, because the kernel does not copy them. Elsewhere wasmtime leaves the copy to the kernel.

**What Go's `net` does, measured on darwin/arm64** (go1.26.12, a dial and an accept on loopback):

- With `net.Dialer{}` and `net.Listen`, **both the dialed and the accepted connection have keep-alive on**, idle time 15 s, interval 15 s, count 9: Go's default keep-alive. The listener reads keep-alive off, idle time 60 s, interval 75 s, count 8, the kernel's own.
- With `KeepAlive: -1` on the dialer and the `ListenConfig`, both connections read the kernel's values, the listener's.
- With keep-alive on, idle time 42 s, interval 43 s, count 44, both buffers 65536 and a TTL of 42 set on the listener, the accepted socket reads keep-alive on, interval 43 s, count 44 and TTL 42, but **idle time 60 s** and buffers of 342972 and 81660: wasmtime's macOS list, measured.

`sockets-tcp-listen`'s `test_inherited_properties` asserts that an accepted socket's keep-alive flag, idle time, interval, count and hop limit equal its listener's. Under Go's default keep-alive it would fail on the first even with every method served.

## Options

1. **Answer from a record alone.** Each setter records its clamped value, and each getter answers the record or a constant default. It is the least code, and every kernel's own clamp and rounding is lost: the getter would answer what the guest set, not what the socket has.
2. **ADR 0140's design for UDP, applied to TCP.** An option set before the socket has an OS socket is recorded. Where Go's `net` makes the OS socket (the bind's listen, the connect's dial), the record is applied. After that, a set goes to the kernel as well as to the record, and a get reads the kernel. A get with no OS socket reads a probe: a socket made for the call, with the record applied.
3. **Make the OS socket at `create`,** as wasmtime does. Go's `net` has no portable way to make an unbound, unconnected TCP socket and later listen or connect it. This would replace ADR 0123's dial and ADR 0125's eager listen with raw syscalls on every platform.

## Choice

**Option 2.** The kernel stays the authority for what a socket's option is, which option 1 gives up, and Go's `net` stays the way an OS socket is made, which option 3 gives up.

- **The record.** `tcpSocket.opts` holds each of the seven options once set, clamped as wasmtime clamps it. Every successful set records, whatever the state, so a connect from bound (ADR 0125: the listener is closed and the dial is made from its address) and an accept both carry what the guest set.
- **Where the record is applied.** At the bind's listen, to the listener, once `Listen` returns: a listening socket's buffer sizes are what its accepts start from. At the connect's dial, in `net.Dialer.Control`, before the SYN, so the buffer sizes shape the window. At each accept, the listener's record is applied to the accepted socket, with any error ignored, as wasmtime ignores it. **That happens on every platform, not on macOS alone.** Where the kernel copies the option, the set writes the value the socket already has, so the answers are wasmtime's either way, and the code has no platform branch.
- **Go's default keep-alive is off.** The dialer and the `ListenConfig` set `KeepAlive: -1`, so a connection's keep-alive options are the kernel's and the guest's, as in wasmtime. This changes what a guest's connection has today: keep-alive was on, and a guest could not see it or turn it off. Under Go's default it could not set it either, measured on the slice's dial witness: Go sets its keep-alive after the dial, over what `Control` applied, so an idle time of 42 s set before connect read 15 s once connected.
- **A listener is plain TCP.** The `ListenConfig` calls `SetMultipathTCP(false)`, as wasmtime's listener is a TCP socket. Go's listeners default to MPTCP on Linux wherever the kernel has it enabled (go1.26.12's `net/dial.go`, `defaultMPTCPEnabledListen`). An MPTCP socket that has not fallen back to TCP refuses `IP_TTL` and reads no IPV6 option (Linux v6.8, `net/mptcp/sockopt.c`). So on such a host the hop limit was `not-supported` on a listener and on the probe, and a bind with the hop limit recorded failed. This was found on this slice's first CI run. The Ubuntu runners have MPTCP enabled, while darwin, janus (`net.mptcp.enabled` 0) and OrbStack's kernel do not, so the slice's local runs could not see it. The dialer is left at Go's default, which is plain TCP.
- **Reading.** Bound or listening, the listener's socket is read. Connected, the connection's. Unbound, a probe: a TCP listener on the family's loopback address, port 0, with the record applied, read and closed in the call. UDP's probe binds the unspecified address. Loopback is chosen here because a TCP listener there accepts nothing from off the host while it lives. Connecting is `invalid-state`. So is closed, and that differs from wasmtime, which answers the failed connect's own code there, as it does for the address getters. This engine keeps no code for a closed socket, so the difference is [#1682](https://github.com/scttfrdmn/burroughs/issues/1682)'s, for this slice's methods and the address getters alike.
- **The order of checks** is wasmtime's, method by method: idle time, interval and count refuse 0 before asking the state, and the other four ask the state first.
- **The platforms.** The hop limit and the buffer sizes are the options UDP sets (`udpSockopt`), and keep-alive's flag is `SO_KEEPALIVE`. The idle time, interval and count are `TCP_KEEPIDLE`, `TCP_KEEPINTVL` and `TCP_KEEPCNT` on Linux and Windows (3, 17 and 16 there), and `TCP_KEEPALIVE`, `0x101` and `0x102` on darwin. Any other Unix answers `not-supported` for those three. The tree builds for FreeBSD, OpenBSD and NetBSD (measured: `GOOS=… go build ./...` exits 0 for each), but no CI job runs on them, so that answer is unwitnessed. A keep-alive flag reads as on when the kernel answers anything but 0, since darwin answers 8.

## Consequences

- **The board.** The WASI 0.3 lane's `sockets-tcp-properties` and `sockets-tcp-listen` rows leave the map.
- **Witnesses** are the lane's two tests, on every platform CI runs, and unit tests in the sock harness. Those cover the zero refusals, the clamps, `invalid-state` while connecting, a set before connect carried through the dial, a listener's set carried to an accepted socket, and an accepted socket whose keep-alive is the listener's. Each has a neuter run recorded at its site.
- **A behaviour change past the lane.** A guest's dialed or accepted connection no longer has keep-alive on unless the guest sets it. A guest that relied on Go's 15-second probes to notice a dead peer now notices it as the kernel's defaults let it, as under wasmtime. On a Linux host with MPTCP enabled, a guest's listener is TCP where it was MPTCP. An MPTCP-capable client's connection to it is plain TCP.
- **Out of scope, recorded.** A closed socket's code, #1682. `set-listen-backlog-size` stays recorded and not applied (ADR 0125).

## Rollback

Revert the slice. The fourteen methods return to the stub's link refusal, the two rows return to the map as #1625's, and Go's default keep-alive returns.
