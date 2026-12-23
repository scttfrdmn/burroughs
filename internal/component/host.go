// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
	"github.com/scttfrdmn/burroughs/internal/wasi"
)

// guestHeap adapts a CanonCaller to canon.Heap, so the shared value lowerings (canon.StoreString, and
// the list/record lowerings as #718 extends the set) write into guest memory through the canon lower's
// bound realloc and memory — the same code the differential runs against the model heap (#719, ADR
// 0083's implement-once). Offsets are guest byte positions.
type guestHeap struct{ c *interp.CanonCaller }

// StringEncoding is the canon lower's `string-encoding` (#1663), so every string the codec reads from or writes to
// the caller's memory through this heap is in it (canon.EncodedHeap). A host lower is utf8 only (refuseStringEncoding),
// so only a cross-component lower's adapter names another.
func (g guestHeap) StringEncoding() canon.StringEncoding { return callerEncoding(g.c) }

// callerEncoding is c's lower's string-encoding. The decoder names only the three encodings (reader.canonOpts), so an
// unknown name cannot arrive, and reads as utf8 if it did.
func callerEncoding(c *interp.CanonCaller) canon.StringEncoding {
	e, err := canon.ParseStringEncoding(c.StringEncoding())
	if err != nil {
		return canon.UTF8
	}
	return e
}

// Realloc is the caller's side of def:LiftLowerContext.reallocate: the canon lower's realloc, then the reference's
// two traps on what it returned (#1662, `checkReallocated`). Every lowering into a caller reaches it: a host-produced
// value such as a WASI result, a sync cross-component result through `adapterHeap` (ADR 0103), and an async lower's
// result store. Until #1662 it returned the realloc's word as it was, so a misaligned pointer was written at, and an
// empty list, which writes nothing, lowered at any pointer.
func (g guestHeap) Realloc(origPtr, origSize, align, newSize int) (int, error) {
	p, err := g.c.Realloc(uint32(origPtr), uint32(origSize), uint32(align), uint32(newSize))
	if err != nil {
		return 0, err
	}
	if err := checkReallocated("a lowering into the caller", p, align, newSize, g.c.CheckRange); err != nil {
		return 0, err
	}
	return int(p), nil
}

func (g guestHeap) WriteBytes(ptr int, data []byte) error {
	return g.c.Write(uint64(uint32(ptr)), data)
}

func (g guestHeap) StoreInt(v uint64, ptr, nbytes int) error {
	buf := make([]byte, nbytes)
	for i := range nbytes {
		buf[i] = byte(v >> (8 * i))
	}
	return g.c.Write(uint64(uint32(ptr)), buf)
}

// ReadBytes makes a guestHeap a [canon.ReadHeap] too, so the codec's **lifting** arms reach guest memory
// the way its lowering arms already did (#903). `CanonCaller.Read` performs the bounds check against the
// instance's memory, which is the error the codec's string lift delegates its def:load_string_from_range:"trap_if(ptr + byte_length > len(cx.opts.memory))" trap to.
//
// A negative offset cannot reach a guest pointer — the two words a string's flat form carries are
// unsigned i32s — but it is refused rather than converted, because `int` is the codec's offset type and
// `uint64(uint32(negative))` would turn a programming error into a plausible address.
func (g guestHeap) ReadBytes(ptr, n int) ([]byte, error) {
	if ptr < 0 || n < 0 {
		return nil, fmt.Errorf("component: guest read of %d byte(s) at %d: a negative offset is not an address", n, ptr)
	}
	return g.c.Read(uint64(uint32(ptr)), uint64(uint32(n)))
}

// CheckRange validates a span without copying it, which is why `canon.ReadHeap` carries it separately
// from `ReadBytes`: **this** implementation's `ReadBytes` allocates and copies, so using it for a framing
// check over a guest-supplied length would copy up to the whole addressable memory and throw it away.
//
// `CanonCaller.CheckRange` reuses the engine's own effective-address and bounds logic and discards the
// sub-slice it validates, so the condition is the same one an element read would meet.
func (g guestHeap) CheckRange(ptr, n int) error {
	if ptr < 0 || n < 0 {
		return fmt.Errorf("component: guest range of %d byte(s) at %d: a negative offset is not an address", n, ptr)
	}
	return g.c.CheckRange(uint64(uint32(ptr)), uint64(uint32(n)))
}

// The real preview-2 host (PR C.2). The stub host (link_component.go) refuses every wasi import by name;
// this host provides the ten the guest-driven `wasi:cli/run` world reaches. Each import is a canon
// lower, so its impl is a `interp.CanonFunc` dispatched through the canonical-ABI adapter
// (`interp.CanonLowerExtern`, ADR 0084 / §5 H-2 amended): the impl marshals against the memory the
// lower's option names — bound into the `CanonCaller`, since the guest reaches these through a
// memory-less `$imports` trampoline — and, where it lowers a host-produced list, allocates its backing
// through the lower's `cabi_realloc` as agent execution (`CanonCaller.Realloc`).
//
// A stream's `result<_, stream-error>` and `result<u64, stream-error>` flatten past one core value, so
// the guest passes a return pointer and the host writes the lifted result there; the `ok` arm is
// written and the `err` arm is unreachable on the success path (its `own<error>` payload is refused at
// lower time — the deferral recorded on #694). A byte string crosses through the codec's `list<u8>`
// semantics: the guest hands a (ptr, len) pair and the host reads exactly those bytes from the bound
// memory. Stream and error handles are entries in the calling instance's own handle table (ADR 0117,
// hostresource.go); a borrow of one is lent for the call and resolves to the stream it names.

// Host is a preview-2 host: the standard streams, and the resource types and imports a guest reaches them
// through. It holds no handles: those are per component instance (ADR 0117), so one Host can serve several
// instances without one's handle meaning anything in another's. Exited/ExitCode record a guest `exit` or
// `exit-with-code` call.
type Host struct {
	Stdout io.Writer
	Stderr io.Writer
	Stdin  io.Reader
	Args   []string // the guest's argv, lowered by get-arguments
	// Env is the guest's environment, lowered by get-environment as its (name, value) pairs in order (ADR 0170). Nil,
	// the zero value, is an empty environment. Each is one name and its value, split by the caller.
	Env      []EnvVar
	Exited   bool
	ExitCode int32
	// InheritNetwork grants wasi:sockets TCP and UDP any address (ADR 0123; ADR 0140, by Scott's ruling on #1376),
	// wasmtime's `-S inherit-network`. False, the zero value, denies the network: `tcp-socket.create` and
	// `udp-socket.create` answer `access-denied`.
	InheritNetwork bool
	// AllowNameLookup grants wasi:sockets/ip-name-lookup.resolve-addresses (ADR 0126), wasmtime's `-S
	// allow-ip-name-lookup`. False, the zero value, denies it: every name is `permanent-resolver-failure`, the code
	// wasmtime 49.0.3 answers without the flag. It is independent of InheritNetwork, as it is in wasmtime.
	AllowNameLookup bool
	// AllowHTTP grants wasi:http/client.send (ADR 0135), wasmtime's `-S http`. False, the zero value, denies it at the
	// call: send answers `HTTP-request-denied`, where wasmtime 49.0.3 refuses to link the component (Scott's ruling on
	// #1375). The four wasi:http resources work either way, since they touch no network. It is independent of
	// InheritNetwork and AllowNameLookup, as `-S http` is in wasmtime.
	AllowHTTP bool
	// Preopens are the directories WASI 0.3's get-directories grants (ADR 0133), wasmtime's `--dir`: each a descriptor
	// over an os.Root of its own, read-only unless Writable. Empty, the zero value, grants nothing, and get-directories
	// answers an empty list. Each must name an existing directory, or instantiate fails naming it.
	Preopens []Preopen
	// dial is connect's dialer, nil for net.Dialer's. Test-only, so a dial can be held in flight to be cancelled.
	dial func(ctx context.Context, network, address string) (net.Conn, error)
	// lookup is resolve-addresses' resolver, nil for net.DefaultResolver.LookupNetIP (ADR 0126). Test-only, so a
	// lookup can be held in flight, or fail, without a DNS server.
	lookup func(ctx context.Context, network, host string) ([]netip.Addr, error)
	// listen is bind's listener, nil for net.Listen (ADR 0125). Test-only, so an Accept can fail as a test needs.
	listen func(network, address string) (net.Listener, error)
	// start is the monotonic clock's origin and seed is `get-insecure-seed`'s pair (ADR 0119), both set by
	// NewHost, the only constructor. A zero start is preview 1's #815: time.Since saturates, and the clock
	// stands still.
	start time.Time
	seed  [2]uint64
	// stdinReads serialises the WASI 0.3 stdin producers' Reads of Stdin (ADR 0122), so two streams from two
	// read-via-stream calls never Read one io.Reader concurrently. The WIT leaves concurrent streams
	// "implementation-specific"; a reader that is not safe for concurrent use is not the guest's problem.
	stdinReads sync.Mutex
	// stdio guards outs and ins, the outputs and the stdin read streams a Host has built (ADR 0159): one per writer and
	// one per reader, built at first use, so a writer set after NewHost is the one written, as the getters' doc says.
	stdio sync.Mutex
	outs  []*stdioOut
	ins   []hostInput
	// resourceTypeImpls and resourceImpls are test-only extra resource types and imports over them (ADR
	// 0117), the resource half's counterpart of syncImpls, merged into resourceSource() under the same
	// no-shadowing rule. Their keys are unversioned, so each is a wildcard (lookupHost).
	resourceTypeImpls map[string]*hostResource
	resourceImpls     map[string]resourceMethod
	// asyncImpls is the test-only extra async-lower impl source, kept SEPARATE from wasi(): an async impl
	// has a distinct signature (asyncLowerImpl — it can leave its subtask pending), so a single source
	// returning both would let a wrong-source call site compile. It is merged into asyncWasi() under
	// wasi()'s no-shadowing rule, as syncImpls is into wasi(), and its keys are unversioned wildcards
	// (lookupHost). This said "empty in production (no real async impls until 2b)" until the production
	// async imports landed in asyncSource() (ADR 0121), when this stopped being the whole async source.
	asyncImpls map[string]asyncLowerImpl
	// syncImpls is the extra-sync-impl source, merged into wasi() (#863). Kept as its own field rather
	// than by widening wasi()'s literal, so the WASI capability set stays one readable block and an extra
	// cannot be mistaken for one of it. A name WASI already serves is refused at merge, never shadowed.
	//
	// Needed because a guest in the async tier may import a plain function: #862's receipt guest calls
	// `note` from `Drop` glue, which cannot await, so an async impl is the wrong shape for it.
	syncImpls map[string]interp.CanonFunc
}

// asyncImplFor is an async host import as the walk binds it: a factory called with the importing
// instance's async table, so the work an impl leaves pending is that instance's, and that instance's Close
// stops it (ADR 0121). A stream consumer's bind has the same shape for the same reason.
//
// **It is handed the instance's resource table too** (ADR 0123), so an async method of a host resource,
// `tcp-socket.connect`, can lend its `self` for the subtask's life. An impl over no resource ignores it.
type asyncImplFor func(async *asyncHandles, res *hostResources) asyncLowerImpl

// asyncWasi is the async-lower impl source — SEPARATE from wasi() by type, so binding an async lower to a
// sync impl (or vice versa) is a compile error, not a runtime surprise. It is the production async imports
// (asyncSource, ADR 0121) with the test-only asyncImpls merged in, each wrapped as a factory that ignores
// the table. A name the production table serves is refused, never shadowed (mergeExtras).
func (h *Host) asyncWasi() map[string]asyncImplFor {
	m := h.asyncSource()
	extras := make(map[string]asyncImplFor, len(h.asyncImpls))
	for name, impl := range h.asyncImpls {
		extras[name] = func(*asyncHandles, *hostResources) asyncLowerImpl { return impl }
	}
	mergeExtras(m, extras, "async import")
	return m
}

// streamConsumer is a host import that CONSUMES a guest-provided stream — it needs the per-instance async
// handle table (to reach the readable end the guest handed it) as well as the host's own resources (stdout),
// so it is a factory the walk calls with the instance's table, kept SEPARATE from wasi()/asyncWasi() by type
// for the same reason those are separate (a wrong-source binding is a compile error). It stays INTERNAL: it
// takes an *asyncHandles, an unexported type, so it cannot appear on the exported API (gate:async #739).
type streamConsumer struct {
	bind func(async *asyncHandles) interp.CanonFunc
	// bindRes, when set, is bound instead of bind, with the instance's resource table as well (ADR 0123): a
	// stream method of a host resource, `tcp-socket.send` or `.receive`, lends its `self` from it.
	bindRes func(async *asyncHandles, res *hostResources) interp.CanonFunc
	// payload is the type of the future the consumer returns, as the host's interface declares it and the
	// consumer lowers its completion at (ADR 0116). The guest's own signature must declare the same type,
	// checked at instantiate (ADR 0118), since the guest reads the bytes the host writes at that type.
	payload func() (canon.Type, error)
	// produces marks the stream PRODUCER (read-via-stream, ADR 0122), whose result is
	// `tuple<stream<u8>, future<payload>>` rather than a consumer's `future<payload>`. It shares this table
	// because it needs what a consumer needs, the instance's async table and a payload checked at instantiate.
	produces bool
	// elem is a producer's stream element as the host declares it, which the guest's declaration must match
	// (checkConsumerPayload); nil is `u8`. read-directory's is `directory-entry` (ADR 0134).
	elem func() canon.Type
	// accepts marks `tcp-socket.listen` (ADR 0125), whose result is `result<stream<own<tcp-socket>>, error-code>`,
	// with no future and so no payload: its signature has a check of its own (checkListenSignature).
	accepts bool
}

// streamConsumers maps an import identity, keyed by compatibility class like wasi()'s, to a host import over a
// stream. stdout's and stderr's write-via-stream are served, only for WASI 0.3, where they replace 0.2's
// `get-stdout` and `get-stderr`; an unlisted consumer reaches the refusing stub. The two are one
// implementation over two writers, read here, when an instantiate builds the host's tables (ADR 0119).
//
// stdin's read-via-stream is the one producer (ADR 0122): the host writes the stream from h.Stdin, read on
// demand, and resolves its future when the source ends or the guest drops the stream.
func (h *Host) streamConsumers() map[string]*streamConsumer {
	m := map[string]*streamConsumer{}
	serve(m, wasiP3, "wasi:cli/stdout::write-via-stream", &streamConsumer{bind: writeViaStream(h.stdioOutFor(h.Stdout)), payload: stdioWriteResultType})
	// NEUTER THIS (h.Stdout for h.Stderr), and TestP3SysMatchesWasmtime's stderr line lands on stdout.
	serve(m, wasiP3, "wasi:cli/stderr::write-via-stream", &streamConsumer{bind: writeViaStream(h.stdioOutFor(h.Stderr)), payload: stdioWriteResultType})
	serve(m, wasiP3, "wasi:cli/stdin::read-via-stream", &streamConsumer{bind: h.readViaStream, payload: stdioWriteResultType, produces: true})
	// tcp-socket's two stream methods (ADR 0123, hostsock.go): receive is a producer in stdin's shape and send a
	// consumer in stdout's, each lending its self from the instance's resource table.
	serve(m, wasiP3, "wasi:sockets/types::[method]tcp-socket.receive", &streamConsumer{bindRes: h.tcpReceive, payload: sockFuturePayloadType, produces: true})
	serve(m, wasiP3, "wasi:sockets/types::[method]tcp-socket.send", &streamConsumer{bindRes: h.tcpSend, payload: sockFuturePayloadType})
	// listen returns a stream the host produces, of accepted sockets (ADR 0125): a producer with no future.
	serve(m, wasiP3, "wasi:sockets/types::[method]tcp-socket.listen", &streamConsumer{bindRes: h.tcpListen, accepts: true})
	// descriptor's two stream methods (ADR 0133, hostfs.go): read-via-stream a producer in receive's shape, and
	// write-via-stream a consumer in send's, each lending its self from the instance's resource table.
	serve(m, wasiP3, "wasi:filesystem/types::[method]descriptor.read-via-stream", &streamConsumer{bindRes: h.fsReadViaStream, payload: fsFuturePayloadType, produces: true})
	serve(m, wasiP3, "wasi:filesystem/types::[method]descriptor.write-via-stream", &streamConsumer{bindRes: h.fsWriteViaStream(false), payload: fsFuturePayloadType})
	// append-via-stream is write-via-stream's consumer with each write at the file's end (ADR 0138).
	serve(m, wasiP3, "wasi:filesystem/types::[method]descriptor.append-via-stream", &streamConsumer{bindRes: h.fsWriteViaStream(true), payload: fsFuturePayloadType})
	// read-directory is a producer of directory entries (ADR 0134), each lowered inside the reader's own stream.read.
	serve(m, wasiP3, "wasi:filesystem/types::[method]descriptor.read-directory", &streamConsumer{bindRes: h.fsReadDirectory, payload: fsFuturePayloadType, produces: true, elem: fsDirEntryType})
	// wasi:http's four functions that carry streams and futures (ADR 0135, hosthttpmsg.go): request.new, response.new
	// and the two consume-bodies. Their whole type is declared in resourceSource's sigs and checked at instantiate.
	h.httpConsumers(m)
	return m
}

// writeViaStream implements `wasi:cli/stdout::write-via-stream` and `wasi:cli/stderr::write-via-stream`:
// `func(data: stream<u8>) -> future<result<_, error-code>>`, the real host consumer of the readable stream
// end the guest hands it (the exit-condition path, gate:async increment 4). It reads `data` into w, the
// host's stdout or stderr (a host sink, NOT a guest ptr — the #763 divergence), and returns a host-minted
// future that resolves when the consume completes. The future reuses the readable-future-end kind already on
// main (async_lower.go mints one for a KindFuture result), and completes with `result::ok`, lowered through
// the codec at the future's payload type (#1246).
//
// It is the consumer's bind: given the output, it returns the factory the walk calls with each instance's async
// table. **A writer that can block is written with the instance's lock released** (ADR 0159, grave #1502's gap 2):
// see `stdioConsumer`.
func writeViaStream(out *stdioOut) func(async *asyncHandles) interp.CanonFunc {
	return func(async *asyncHandles) interp.CanonFunc { return writeViaStreamTo(out, async) }
}

// liftStreamArgLocked is the lift of a host import's stream<u8> argument, def:lift_async_value (#1367): handle ri must
// be a readable stream end of the parameter's element, IDLE and joined to no set, and each of the four is a trap, in
// the pin's order. The parameter's type is the host's declaration, stream<u8>, so byteElem is what the end is compared
// with. The link does not check the guest's declared parameter (checkConsumerPayload checks the result), so a guest
// declaring a stream of another element traps here, at the call; it reached the copy's refusal before.
// `op` names the import. The caller holds asyncHandles.mu.
//
// **A wrong kind was ErrLinkRefused**, a Go error an embedder cannot tell from a link failure, and the other three were
// not checked, so the host took a stream of another element, one joined to a set, and one with a read pending. Both
// oracles trap all four.
//
// **The handle is not removed**, where the pin's lift removes it from the caller's table (`cx.inst.handles.remove(i)`),
// so a guest may still name an end it has passed to the host. That is not this check's subject.
func liftStreamArgLocked(h *asyncHandles, op string, ri uint32) (*readableStreamEnd, error) {
	// def:lift_async_value:"trap_if(not isinstance(end, ReadableEndT))", and def:Table.get's trap on an index with no
	// entry, through def:Table.remove.
	//
	// NEUTER, run: return the ErrLinkRefused it was, and TestAHostStreamArgumentLiftsAsThePinDoes' wvs-writable-end,
	// wvs-future-end and wvs-no-handle rows (both gate states) fail on the error not being a trap.
	re, ok := handleAt[*readableStreamEnd](h, ri)
	if !ok {
		return nil, wrongKindTrap(op, ri, "a readable stream end", "def:lift_async_value")
	}
	// NEUTER, run: drop this check, and TestAHostStreamArgumentLiftsAsThePinDoes' wvs-u32-stream rows (both gate states)
	// return 7. This and the two checks below were neutered in one run: each of their rows has only its own defect, and
	// each failed so, while the kind rows and the control passed.
	if !re.elem.same(byteElem) {
		return nil, &interp.Trap{Reason: fmt.Sprintf("%s: end %d is a stream of a different type: its element is %s, "+
			"and the parameter's is u8 (def:lift_async_value: trap_if(end.t != t))", op, ri, re.elem)}
	}
	// NEUTER, run: drop this check, and TestAHostStreamArgumentLiftsAsThePinDoes' wvs-reading-end rows return 7.
	if re.state != copyStateIdle {
		return nil, &interp.Trap{Reason: fmt.Sprintf("%s: end %d is not IDLE (state %s), so it cannot be passed "+
			"(def:lift_async_value: trap_if(end.state != End.State.IDLE))", op, ri, re.state.name())}
	}
	// NEUTER, run: drop this check, and TestAHostStreamArgumentLiftsAsThePinDoes' wvs-joined-end rows return 7.
	if re.set != nil {
		return nil, &interp.Trap{Reason: fmt.Sprintf("%s: end %d is joined to a waitable set, so it cannot be passed "+
			"(def:lift_async_value: trap_if(end.in_waitable_set()))", op, ri)}
	}
	return re, nil
}

// writeViaStreamTo is writeViaStream's consumer over one output and one instance's async table. A write it finds
// parked, whose bytes a writer that can block is owed, is written after the lock is released (ADR 0159).
func writeViaStreamTo(out *stdioOut, async *asyncHandles) interp.CanonFunc {
	return func(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		vals, owed, err := writeViaStreamLocked(out, async, c, args)
		if err != nil || owed == nil {
			return vals, err
		}
		if err := owed(c); err != nil {
			return nil, err
		}
		return vals, nil
	}
}

// writeViaStreamLocked is write-via-stream's call under the instance's lock, and the write it owes for a parked
// write's bytes, if it drove one into an output that can block.
func writeViaStreamLocked(out *stdioOut, async *asyncHandles, c *interp.CanonCaller, args []interp.Value) ([]interp.Value, func(*interp.CanonCaller) error, error) {
	if len(args) < 1 {
		return nil, nil, fmt.Errorf("component: write-via-stream: got %d args, want (data)", len(args))
	}
	okv, err := stdioWriteResultOK()
	if err != nil {
		return nil, nil, err
	}
	ri := uint32(args[0].Bits)
	async.mu.Lock()
	defer async.mu.Unlock()
	re, err := liftStreamArgLocked(async, "write-via-stream", ri)
	if err != nil {
		return nil, nil, err
	}
	// A stream the host itself produces (read-via-stream's) has no guest writer to drive the copy, and a
	// host-to-host copy is not built, so it is refused by name (ADR 0122).
	if re.conn != nil && re.conn.producer != nil {
		return nil, nil, fmt.Errorf("%w: write-via-stream of a stream the host produces (a guest forwarding "+
			"read-via-stream's stream without reading it); a host-to-host copy is not built (ADR 0122)", ErrUnsupportedForm)
	}
	// Mint the future the guest awaits; it resolves with `result::ok` when the consume completes.
	//
	// **The payload is typed, not a u32** (#1246). This was `readableFutureEnd{value: 0}`, and the
	// completion wrote `value` as 4 bytes at the reader's pointer where `result<_, error-code>` is 2,
	// zeroing two guest bytes past the result on every completion. It is a default-on path: gate:async
	// is on, and every WASI 0.3 guest that writes stdout reaches it.
	//
	// **The future is typed by its payload** (#1282 item 1), which the link checked is the guest's declared one, so
	// the guest's future.read names the same type and passes checkFutureEndType.
	//
	// NEUTER, run: leave it untyped, and these fail: TestWriteViaStreamCompletionWritesOnlyItsPayloadsBytes,
	// TestWriteViaStreamResolvesAtTheWritersDrop, six of the fork guests' wasmtime differentials in forkp3_test.go,
	// and TestC3MultiMRunsOnAtLeastFourAgents. TestP3StdMatchesWasmtime passes: Rust std never reads that future.
	fe := &readableFutureEnd{payload: &okv, elem: elemOfPayload(&okv)}
	fe.index = async.addLocked(fe)
	// **The writer has already dropped** (#1264, ADR 0122): its drop unlinked this end and left DROPPED pending,
	// so the host's read takes it and the future resolves `ok` inline, as the reference's host would find
	// `other` gone at its read. The drop left `conn` set, so this parked a read on a writer that was gone, and
	// the future never resolved.
	//
	// NEUTER: drop this arm, and TestAWritersDropUnlinksItsReader's write-via-stream after the drop never
	// resolves its future.
	if re.writerDropped {
		re.state = copyStateCopying
		re.pendingEventLocked() // DROPPED -> DONE; nothing pending if a read already took it
		re.state = copyStateDone
		if cerr := fe.completeLocked(copyCompleted); cerr != nil {
			return nil, nil, cerr
		}
		return []interp.Value{interp.I32(int32(fe.index))}, nil, nil
	}
	// Register the host read: sink to the writer. readN takes all the guest offers in a write.
	//
	// **The host reads until the writer drops** (#1261, ADR 0120). A guest keeps one stream open across
	// its writes, as Rust std's stdout does, so a COMPLETED copy re-arms the read: the end stays COPYING
	// with its read pending, and the next write is again the second arriver. That is the reference's
	// owner-less End copying again after each event, until its event is DROPPED
	// (def:StreamEnd.notify.stream_event:"result = CopyResult.DROPPED"), and it is when the future resolves.
	// This resolved the future on the first copy, so a std guest's second println parked on a stream
	// nobody read and trapped "cannot block a synchronous task before returning".
	//
	// NEUTER: resolve the future on every result, and TestP3StdMatchesWasmtime's second line traps, and
	// TestWriteViaStreamResolvesAtTheWritersDrop's future resolves with the writer still open.
	//
	// **A writer that can block is written with the lock released** (ADR 0159, grave #1502's gap 2), by the
	// consumer's own sink and completion (`stdioConsumer`), which re-arm the read only once the bytes are written.
	// A writer that cannot block is written here, under the lock, as it always was.
	//
	// NEUTER, run (2026-12-04, darwin/arm64): take this arm for every writer, with a sink that writes through the
	// output's stream (`out.write`) under the lock, so the write is off the agent and waits on its context but the lock
	// is held across it. TestAStdioWriteThatCanBlockIsMadeWithTheLockReleased fails with "the instance's lock is held
	// while the stdout's Write is in flight, so Close's CancelAll would wait for the Write (grave #1502's gap 2)" and
	// "after 30s, stream.drop-writable had not returned while the stdout's Write was in flight", and the root package's
	// TestCloseEndsAComponentParkedWritingAStdoutThatNeverAccepts's wasi-0.3 row with "Close had not returned within
	// 30s, with wasi:cli/run@0.3.0#run parked in its wait: contract §5 H-3 says Close MUST interrupt it". **The stream
	// alone does not repair gap 2: the lock's release does.**
	if out.stream == nil {
		re.hostSink = out.writeInline
		re.onHostComplete = func(r copyResult) {
			if r == copyCompleted {
				re.resolved, re.delivered, re.progress = false, false, 0
				return
			}
			if cerr := fe.completeLocked(copyCompleted); cerr != nil {
				fe.completeErr = cerr // deferred: onHostComplete cannot return; futureDrop surfaces it
			}
		}
	} else {
		s := &stdioConsumer{out: out, async: async, reader: re, future: fe}
		re.hostSink, re.onHostComplete, re.hostOwes = s.keep, s.completeLocked, s.owedLocked
	}
	re.readN = 1 << 30
	re.hasRead = true
	re.caller = c
	re.state = copyStateCopying
	// If the guest already wrote (guest-first), drive the copy now; otherwise its stream.write drives it. A
	// parked write of 0 copies nothing and completes, and the read re-arms, so this read is left parked as
	// the reference's zero-length arm leaves it (ADR 0120).
	var owed func(*interp.CanonCaller) error
	if re.conn != nil && re.conn.hasWrite && !re.conn.resolved {
		progress, derr := driveStreamCopyLocked(re, re.conn)
		if derr != nil {
			return nil, nil, derr
		}
		re.conn.completeWriteLocked(progress, copyCompleted)
		re.armLocked(progress, copyCompleted)
		owed = re.owesLocked()
	}
	return []interp.Value{interp.I32(int32(fe.index))}, owed, nil
}

// stdioErrorCodeLabels are `wasi:cli/types@0.3`'s `error-code`, read from p3async-hello.wasm with
// `wasm-tools component wit`.
var stdioErrorCodeLabels = []string{"io", "illegal-byte-sequence", "pipe"}

// stdioWriteResultType is `write-via-stream`'s future payload type, `result<_, error-code>` (ADR 0116): a
// 1-byte discriminant and a 1-byte enum payload, size 2 and alignment 1.
//
// # The host's declaration, checked against the guest's signature
//
// The host implements `wasi:cli/stdout@0.3`'s `write-via-stream`, and that WIT fixes the type, so the host's
// declaration is the type the interface promises and the one the completion is lowered at.
//
// **When ADR 0116 chose it, the guest's signature could not be asked.** Its `error-code` is `use`d from
// `wasi:cli/types`, an outer alias of an `alias export` of an imported instance's type export, and the
// decoder recorded every type export as a resource placeholder, so the payload decoded as `future<ref>`.
// ADR 0118 resolves it, and the two are now a checked agreement rather than a substitution: at instantiate
// the guest's declared payload must equal this one (walker.checkConsumerPayload), or the lower is refused.
//
// Built through the codec's constructors on each call; they cannot fail on these constant labels, and are
// checked anyway rather than assumed.
func stdioWriteResultType() (canon.Type, error) {
	ec, err := canon.EnumType(stdioErrorCodeLabels...)
	if err != nil {
		return canon.Type{}, fmt.Errorf("component: write-via-stream: error-code: %w", err)
	}
	return canon.ResultType(nil, &ec), nil
}

// stdioWriteResultOK is `result::ok` at stdioWriteResultType, the value a completed write resolves with.
func stdioWriteResultOK() (canon.Value, error) {
	t, err := stdioWriteResultType()
	if err != nil {
		return canon.Value{}, err
	}
	return canon.Variant(t, "ok", nil)
}

// NewHost builds a preview-2 host over the given streams. Handles are minted per instance, from 1, by the
// instance's table (ADR 0117). The monotonic clock starts here and the insecure seed is drawn here (ADR
// 0119), so every instance one Host serves reads one clock and one seed.
func NewHost(stdout, stderr io.Writer, stdin io.Reader) *Host {
	// NEUTER THIS (drop `start`), and TestP3SysMatchesWasmtime's monotonic line reads false: the clock
	// saturates at 2^63-1 and never advances.
	return &Host{Stdout: stdout, Stderr: stderr, Stdin: stdin, start: time.Now(), seed: newInsecureSeed()}
}

// outputStream is the object behind a `wasi:io/streams` `output-stream` handle. **Not an io.Closer, on
// purpose**: the stdio streams are the process's, so dropping the guest's handle must not close them, and
// a nil destructor closes only an object that is a Closer. It writes through the Host's one output for its writer
// (ADR 0159), which every handle over that writer shares.
type outputStream struct{ out *stdioOut }

// inputStream is the object behind an `input-stream` handle; not a Closer, for outputStream's reason. It reads through
// the Host's one read stream over its reader (ADR 0159), nil for a nil Stdin.
type inputStream struct{ in *wasi.ReadStream }

// resourceSource is the host's resource half (ADR 0117): the resource types it implements and the imports
// over them, each keyed by name and compatibility class through serve, with the test-only extras merged.
//
// Four types are WASI 0.2's, two are 0.3's terminals, and one is 0.3's TCP socket (ADR 0123). `descriptor` is
// minted by 0.3's `get-directories` and `open-at` (ADR 0133). For 0.2 it is declared although nothing mints one:
// 0.2's `get-directories` grants an empty list, and a guest's `[resource-drop]descriptor` must still name a host
// type rather than fall back to the unnamed-type drop (dropUnnamedFunc; a no-op before #1639).
func (h *Host) resourceSource() hostResourceSource {
	types := map[string]*hostResource{}
	serve(types, wasiP2, "wasi:io/streams::output-stream", outputStreamResource)
	serve(types, wasiP2, "wasi:io/streams::input-stream", inputStreamResource)
	serve(types, wasiP2, "wasi:io/error::error", errorResource)
	// For 0.3 too since ADR 0123, because get-directories is: its own<descriptor> must name a host type.
	serve(types, wasiP2P3, "wasi:filesystem/types::descriptor", descriptorResource)
	// WASI 0.3's terminal types (ADR 0119), declared because the `get-terminal-*` getters in wasi() are
	// served: each returns `option<own<…>>`, and checkHostResources refuses a served import whose own names no
	// host resource (ADR 0118). So without these, every std guest that lowers the getters, p3async-hello
	// first, is refused at instantiate. It also gives a guest's drop of one a host type rather than the
	// unnamed-type drop.
	//
	// NEUTER THIS (delete both lines), and TestGateAsyncGuestRunsToTheCommittedReading and
	// TestP3SysMatchesWasmtime are refused at instantiate, naming get-terminal-stdin's terminal-input.
	serve(types, wasiP3, "wasi:cli/terminal-input::terminal-input", terminalInputResource)
	serve(types, wasiP3, "wasi:cli/terminal-output::terminal-output", terminalOutputResource)
	// wasi:sockets' TCP socket (ADR 0123, hostsock.go) and UDP socket (ADR 0140, hostudp.go). UDP's was not declared
	// until ADR 0140, and a guest's drop of one met the no-op drop then bound for unnamed types.
	serve(types, wasiP3, "wasi:sockets/types::tcp-socket", tcpSocketResource)
	serve(types, wasiP3, "wasi:sockets/types::udp-socket", udpSocketResource)

	m := map[string]resourceMethod{}
	// The stdio getters mint an own of their stream (def:add_own), built at the call so a Stdout set
	// after NewHost is the one written. stdin's stream is an input-stream; it was minted as an
	// output-stream over io.Discard while the handle maps were untyped, and nothing could tell.
	serve(m, wasiP2, "wasi:cli/stdout::get-stdout", mints(outputStreamResource, func() any { return &outputStream{out: h.stdioOutFor(h.Stdout)} }))
	serve(m, wasiP2, "wasi:cli/stderr::get-stderr", mints(outputStreamResource, func() any { return &outputStream{out: h.stdioOutFor(h.Stderr)} }))
	serve(m, wasiP2, "wasi:cli/stdin::get-stdin", mints(inputStreamResource, func() any { return &inputStream{in: h.stdinStream(h.Stdin)} }))

	serve(m, wasiP2, "wasi:io/streams::[method]output-stream.blocking-write-and-flush", method(outputStreamResource, h.streamWrite))
	serve(m, wasiP2, "wasi:io/streams::[method]output-stream.write", method(outputStreamResource, h.streamWrite))
	serve(m, wasiP2, "wasi:io/streams::[method]output-stream.check-write", method(outputStreamResource, h.checkWrite))
	serve(m, wasiP2, "wasi:io/streams::[method]output-stream.blocking-flush", method(outputStreamResource, h.blockingFlush))
	serve(m, wasiP2, "wasi:io/streams::[method]input-stream.blocking-read", method(inputStreamResource, h.blockingRead))

	serve(m, wasiP2, "wasi:io/error::[method]error.to-debug-string", method(errorResource, h.errorToDebugString))

	// tcp-socket's sync methods (ADR 0123): its constructor and the getters Rust std reaches, and bind and the
	// backlog setter (ADR 0125). connect is async (asyncSource), and send, receive and listen take or return
	// streams (streamConsumers). The seven options' getters and setters are ADR 0176's (hosttcpopts.go), so every
	// tcp-socket function is served.
	serve(m, wasiP3, "wasi:sockets/types::[static]tcp-socket.create", h.tcpCreate)
	for name, fn := range h.tcpOptionGetters() {
		serve(m, wasiP3, "wasi:sockets/types::[method]tcp-socket."+name, method(tcpSocketResource, fn))
	}
	for name, fn := range h.tcpOptionSetters() {
		serve(m, wasiP3, "wasi:sockets/types::[method]tcp-socket."+name, method(tcpSocketResource, fn))
	}
	serve(m, wasiP3, "wasi:sockets/types::[method]tcp-socket.bind", method(tcpSocketResource, h.tcpBind))
	serve(m, wasiP3, "wasi:sockets/types::[method]tcp-socket.set-listen-backlog-size", method(tcpSocketResource, h.tcpSetListenBacklogSize))
	serve(m, wasiP3, "wasi:sockets/types::[method]tcp-socket.get-local-address", method(tcpSocketResource, h.tcpGetLocalAddress))
	serve(m, wasiP3, "wasi:sockets/types::[method]tcp-socket.get-remote-address", method(tcpSocketResource, h.tcpGetRemoteAddress))
	serve(m, wasiP3, "wasi:sockets/types::[method]tcp-socket.get-address-family", method(tcpSocketResource, h.tcpGetAddressFamily))
	serve(m, wasiP3, "wasi:sockets/types::[method]tcp-socket.get-is-listening", method(tcpSocketResource, h.tcpGetIsListening))
	// udp-socket's thirteen sync functions (ADR 0140, hostudp.go). send and receive are async (asyncSource).
	serve(m, wasiP3, "wasi:sockets/types::[static]udp-socket.create", h.udpCreate)
	serve(m, wasiP3, "wasi:sockets/types::[method]udp-socket.bind", method(udpSocketResource, h.udpBind))
	serve(m, wasiP3, "wasi:sockets/types::[method]udp-socket.connect", method(udpSocketResource, h.udpConnect))
	serve(m, wasiP3, "wasi:sockets/types::[method]udp-socket.disconnect", method(udpSocketResource, h.udpDisconnect))
	serve(m, wasiP3, "wasi:sockets/types::[method]udp-socket.get-local-address", method(udpSocketResource, h.udpGetLocalAddress))
	serve(m, wasiP3, "wasi:sockets/types::[method]udp-socket.get-remote-address", method(udpSocketResource, h.udpGetRemoteAddress))
	serve(m, wasiP3, "wasi:sockets/types::[method]udp-socket.get-address-family", method(udpSocketResource, h.udpGetAddressFamily))
	serve(m, wasiP3, "wasi:sockets/types::[method]udp-socket.get-unicast-hop-limit", method(udpSocketResource, h.udpGetHopLimit))
	serve(m, wasiP3, "wasi:sockets/types::[method]udp-socket.set-unicast-hop-limit", method(udpSocketResource, h.udpSetHopLimit))
	serve(m, wasiP3, "wasi:sockets/types::[method]udp-socket.get-receive-buffer-size", method(udpSocketResource, h.udpGetBufferSize(udpOptRecvBuffer)))
	serve(m, wasiP3, "wasi:sockets/types::[method]udp-socket.set-receive-buffer-size", method(udpSocketResource, h.udpSetBufferSize(udpOptRecvBuffer)))
	serve(m, wasiP3, "wasi:sockets/types::[method]udp-socket.get-send-buffer-size", method(udpSocketResource, h.udpGetBufferSize(udpOptSendBuffer)))
	serve(m, wasiP3, "wasi:sockets/types::[method]udp-socket.set-send-buffer-size", method(udpSocketResource, h.udpSetBufferSize(udpOptSendBuffer)))

	// WASI 0.3's preopens (ADR 0133, hostfs.go): each call mints an own<descriptor> per granted directory, so it is
	// here rather than in wasi(), as tcp-socket.create is. 0.2's stays in wasi(), an empty list.
	serve(m, wasiP3, "wasi:filesystem/preopens::get-directories", h.getDirectories)

	// wasi:http's four resources and their sync methods (ADR 0135, hosthttp.go), 0.3 only.
	h.httpResourceTypes(types)
	h.httpMethods(m)

	mergeExtras(types, h.resourceTypeImpls, "resource type")
	mergeExtras(m, h.resourceImpls, "resource import")
	return hostResourceSource{types: types, methods: m, sigs: httpSignatures()}
}

// mergeExtras merges test-only entries into a production table, refusing one that would shadow a name the
// table serves under any class — wasi()'s rule for syncImpls, for the resource half.
func mergeExtras[V any](m, extras map[string]V, what string) {
	served := map[string]bool{}
	for k := range m {
		name, _, _ := cutVersion(k)
		served[name] = true
	}
	for name, v := range extras {
		if base, _, _ := cutVersion(name); served[base] {
			panic("component: an extra " + what + " would shadow the host's " + name +
				" — pick another name; the host does not let an extra entry displace a real one")
		}
		m[name] = v
	}
}

// wasi builds the import-name → canon-lower-impl table the walk consults. The keys are the
// "module::export" identities the loader records; a lowered func whose identity is absent still reaches
// the refusing stub (an unexercised import remains refused, by name).
//
// **Each key carries the compatibility class it serves** (#1229, ADR 0115): `wasi:cli/stdout@0.2::get-stdout`,
// registered through `serve`. A guest at `@0.2.6` (p3echo) and one at `@0.2.3` (p3hello) are one class and
// meet one entry; a guest at `@0.3.0` meets it only if the entry was registered for 0.3. This replaced
// version-stripped keys, under which WASI 0.2 and 0.3 — which share names with different signatures — met
// the same entry, and the 0.3 fixtures ran partly on implementations nobody had said were 0.3's.
func (h *Host) wasi() map[string]interp.CanonFunc {
	m := map[string]interp.CanonFunc{}
	// The stdio getters and every `wasi:io` import take or return resource handles, so they are in
	// resourceSource(), bound with the calling instance's table (ADR 0117). They are 0.2 only: 0.3 hands
	// streams across as values (`write-via-stream`, in streamConsumers).

	// One implementation for both tracks: these signatures are the same in 0.2 and 0.3, which is what the
	// 0.3 fixtures (p3async-hello, p3async-cancel) were relying on when the version was stripped.
	serve(m, wasiP2P3, "wasi:cli/exit::exit", h.exit)

	// get-arguments lowers the host's argv as a non-empty list<string>, and get-environment the host's Env as a
	// list<tuple<string, string>> (ADR 0170), which is empty when none is granted. 0.2's get-directories grants
	// nothing, so it lowers an empty list of its element type — through the codec, so the backing realloc's
	// alignment is the element's, not a hand-hardcoded 4.
	serve(m, wasiP2P3, "wasi:cli/environment::get-arguments", h.getArguments)
	serve(m, wasiP2P3, "wasi:cli/environment::get-environment", h.getEnvironment)
	// The element names the host's descriptor type; it named RT 0, which was `errorRT` too (ADR 0117).
	//
	// **0.2 only since ADR 0133.** It was served for 0.3 here as well (ADR 0123), as an empty list, because
	// wasi-libc asks for the preopens when a program that has used a socket closes one, as wasmtime 49.0.3's trace of
	// p3tcp shows. 0.3's is now resourceSource's, which mints the granted directories, and with none granted its list
	// is empty too, as wasmtime's is with no `--dir`. 0.2's descriptor methods are not served, so 0.2 grants nothing.
	//
	// NEUTER, run: register resourceSource's entry for another class than 0.3, and TestP3TcpMatchesWasmtime's
	// closed-port line is never printed: the call reaches the cross-track refusal.
	serve(m, wasiP2, "wasi:filesystem/preopens::get-directories", h.emptyListOf(
		canon.TupleType(canon.OwnType(descriptorResource.rt), canon.Type{Kind: canon.KindString})))

	// WASI 0.3's synchronous system rows (#1232, ADR 0119; hostsys.go), 0.3 only: 0.2's random and clocks
	// are other interfaces with other signatures, and are not v0.14.0's.
	serve(m, wasiP3, "wasi:random/random::get-random-bytes", h.randomBytes)
	serve(m, wasiP3, "wasi:random/random::get-random-u64", h.randomU64)
	serve(m, wasiP3, "wasi:random/insecure::get-insecure-random-bytes", h.randomBytes)
	serve(m, wasiP3, "wasi:random/insecure::get-insecure-random-u64", h.randomU64)
	serve(m, wasiP3, "wasi:random/insecure-seed::get-insecure-seed", h.insecureSeed)
	serve(m, wasiP3, "wasi:clocks/monotonic-clock::now", h.monotonicNow)
	serve(m, wasiP3, "wasi:clocks/monotonic-clock::get-resolution", h.clockGetResolution)
	serve(m, wasiP3, "wasi:clocks/system-clock::now", h.systemNow)
	serve(m, wasiP3, "wasi:clocks/system-clock::get-resolution", h.clockGetResolution)
	serve(m, wasiP3, "wasi:cli/exit::exit-with-code", h.exitWithCode)
	// cwd and the terminals are none: #1232 grants no cwd, and the host's streams are io.Writers and an
	// io.Reader, which cannot say whether a terminal is behind them. The terminal getters return an own, so
	// their resource types are declared in resourceSource(); none is ever minted.
	serve(m, wasiP3, "wasi:cli/environment::get-initial-cwd", noneOf("get-initial-cwd", canon.Type{Kind: canon.KindString}))
	serve(m, wasiP3, "wasi:cli/terminal-stdin::get-terminal-stdin", noneOf("get-terminal-stdin", canon.OwnType(terminalInputResource.rt)))
	serve(m, wasiP3, "wasi:cli/terminal-stdout::get-terminal-stdout", noneOf("get-terminal-stdout", canon.OwnType(terminalOutputResource.rt)))
	serve(m, wasiP3, "wasi:cli/terminal-stderr::get-terminal-stderr", noneOf("get-terminal-stderr", canon.OwnType(terminalOutputResource.rt)))

	// **No `[resource-drop]` keys** (ADR 0117). Four stood here, bound to a no-op, and no guest could reach
	// them: a key here is a `canon lower`'s identity, and a resource drop is a `canon resource.drop`, which
	// the walk binds itself. A drop of a host type is now real there (walk.go, resolverFor).
	//
	// Extra SYNC impls, the counterpart of `asyncImpls` (#863). A guest in the async tier can import a
	// plain function the host must answer — #862's receipt guest calls `note` from `Drop` glue, which
	// cannot await, so it has to be sync. `asyncImpls` already had a field for its half; this is the other.
	// Their keys are unversioned, so each is a wildcard and serves every class (lookupHost).
	//
	// **A name already served by WASI is REFUSED, not shadowed.** Silently overriding
	// `wasi:cli/exit::exit` with a test's function would be a capability change disguised as a map write,
	// and the guest would have no way to tell. The panic is the right severity for an in-package
	// misconfiguration: `syncImpls` is unexported and set only by a test, so a collision is a programming
	// error at the call site rather than anything a guest or an embedder can provoke. The collision is by
	// version-free name, under any class: a wildcard `wasi:cli/exit::exit` would answer 0.2's and 0.3's guests.
	served := map[string]bool{}
	for k := range m {
		name, _, _ := cutVersion(k)
		served[name] = true
	}
	// The resource imports count as served: `get-stdout` moved to resourceSource(), which resolveHost asks
	// before this table, so an extra impl of that name would be silently unreachable rather than refused.
	for k := range h.resourceSource().methods {
		name, _, _ := cutVersion(k)
		served[name] = true
	}
	// So does the engine's spawn door (#1337), which the lower step binds before any table is asked.
	served[spawnDoorName] = true
	for name, fn := range h.syncImpls {
		if base, _, _ := cutVersion(name); served[base] {
			panic("component: syncImpls would shadow the WASI impl for " + name +
				" — pick another name; the host does not let an extra impl displace a real capability")
		}
		m[name] = fn
	}
	return m
}

// streamErrorType is the WIT `stream-error` variant: `last-operation-failed(own<error>)` or `closed`. The
// own names the host's error type, whose number no other type shares (ADR 0117).
func streamErrorType() canon.Type {
	own := canon.OwnType(errorResource.rt)
	return canon.VariantType(
		canon.Case{Name: "last-operation-failed", Type: &own},
		canon.Case{Name: "closed"},
	)
}

// streamResultType builds `result<ok, stream-error>` — `ok == nil` is `result<_, stream-error>`.
func streamResultType(ok *canon.Type) canon.Type {
	se := streamErrorType()
	return canon.ResultType(ok, &se)
}

// lowerResult lowers a fully-built result value at the guest return pointer through the codec's shared
// `StoreVia` — the same result/variant/own lowering the definitions.py fixtures verify (#724), not a
// hand path. A construction error means the value did not match its declared type — an engine bug.
func lowerResult(c *interp.CanonCaller, ret uint64, v canon.Value, buildErr error) error {
	if buildErr != nil {
		return fmt.Errorf("component: build result value: %w", buildErr)
	}
	return canon.StoreVia(guestHeap{c}, v, int(uint32(ret)))
}

// streamWrite marshals output-stream.write / blocking-write-and-flush: (self, contents: list<u8>) ->
// result<_, stream-error>, flattened to (self, ptr, len, ret). It lifts the list<u8> from guest memory,
// writes it to the stream `self` names, and lowers Ok — or, when the write fails,
// Err(last-operation-failed(own<error>)) minted from the underlying error (#694's deferred err arm).
// Both arms lower through the codec (#724), not a hand path.
//
// `self` arrives lent (`method`, ADR 0117): a handle this instance does not hold, or one naming another
// type, traps before this runs. It was a lookup in a map every instance of the Host shared, and an unknown
// handle was refused as a link error.
//
// **A write to a writer that can block is one `Close` can end** (contract §5 H-3; ADR 0159, grave #1502's gap 1):
// it is made through the output's stream, inside a blocking excursion that waits on the agent's context
// (`(*stdioOut).writeOffAgent`). It called the writer here, on the agent's goroutine and outside any excursion, so a
// stdout that never accepted held `Close` to the core instance's bound, and held a `Stop` too (H-1). A writer that
// cannot block is still written here.
func (h *Host) streamWrite(res *hostResources, c *interp.CanonCaller, self *outputStream, args []interp.Value) ([]interp.Value, error) {
	if len(args) != 3 {
		return nil, fmt.Errorf("component: stream write: got %d core args, want 4 (self, ptr, len, ret)", len(args)+1)
	}
	ptr := uint64(uint32(args[0].Bits))
	n := uint64(uint32(args[1].Bits))
	ret := uint64(uint32(args[2].Bits))
	// **Through the codec, which this function's doc comment already claimed** (#903). It read raw bytes
	// with `c.Read` and said it lifted "the list<u8> from the bound memory (canon load over u8)" — a
	// comment naming one mechanism while the code embodied another, and the reason it could say so with a
	// straight face is that for `list<u8>` the two agree byte for byte: a u8 element is one byte at a
	// one-byte stride, so the codec's load loop and a raw read produce the same slice.
	//
	// Routed properly now that there is a lifting abstraction to route through. It is behaviour-preserving
	// for this element type by the argument above, and it means the next element type to arrive here gets
	// the framing from the verified codec rather than from a second hand path.
	buf, err := canon.LoadListU8(guestHeap{c}, int(ptr), int(n))
	if err != nil {
		return nil, fmt.Errorf("component: stream write: reading contents: %w", err)
	}
	if werr := self.out.write(c, buf); werr != nil {
		// The error is minted in the calling instance's table, an own the guest drops or debug-strings.
		own := canon.Own(errorResource.rt, uint32(res.mint(errorResource, werr)))
		se, serr := canon.Variant(streamErrorType(), "last-operation-failed", &own)
		if serr != nil {
			return nil, serr
		}
		v, verr := canon.Variant(streamResultType(nil), "error", &se)
		return nil, lowerResult(c, ret, v, verr)
	}
	v, verr := canon.Variant(streamResultType(nil), "ok", nil)
	return nil, lowerResult(c, ret, v, verr)
}

// checkWrite marshals output-stream.check-write: (self) -> result<u64, stream-error>, flattened to
// (self, ret). It reports a large writable budget (the ok arm), so the guest never blocks on capacity.
// `self` is lent and checked by `method` though no field of it is read: a handle the instance does not hold
// traps here as it would at a write.
func (h *Host) checkWrite(_ *hostResources, c *interp.CanonCaller, _ *outputStream, args []interp.Value) ([]interp.Value, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("component: check-write: got %d core args, want 2 (self, ret)", len(args)+1)
	}
	ret := uint64(uint32(args[0].Bits))
	u := canon.U64(1 << 30) // a large writable budget, so the guest never blocks on capacity
	okT := canon.Type{Kind: canon.KindU64}
	v, verr := canon.Variant(streamResultType(&okT), "ok", &u)
	return nil, lowerResult(c, ret, v, verr)
}

// blockingFlush marshals output-stream.blocking-flush: (self) -> result<_, stream-error>, always Ok.
func (h *Host) blockingFlush(_ *hostResources, c *interp.CanonCaller, _ *outputStream, args []interp.Value) ([]interp.Value, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("component: blocking-flush: got %d core args, want 2 (self, ret)", len(args)+1)
	}
	ret := uint64(uint32(args[0].Bits))
	v, verr := canon.Variant(streamResultType(nil), "ok", nil)
	return nil, lowerResult(c, ret, v, verr)
}

// exitError is a guest's `wasi:cli/exit` call, carried out of the guest as the host function's error (#1262,
// ADR 0120). A host function's error unwinds the interpreter, which is what an exit must do: the WIT's
// `exit` does not return, and Rust std follows the call with `unreachable`. [Instantiated.CallRun] unwraps
// it into the run's code, preview 1's `exitError` shape (internal/wasi), so an exit is neither a trap nor a
// silent success. Unexported: an embedder's [Component.Call] sees it only as an error that names the exit.
//
// **It is not an [interp.InstanceEnder], and a created Thread's exit does not need it to be** (#1265). That
// declaration is read only by the interpreter's `world.retire`, for an agent spawned over a shared memory, and
// a component-model Thread is not one: it runs on its instance's host agent, so its exit returns through
// `InvokeCMThread` to the scheduler, which routes it to the Thread's owner and locks the store
// (`threadTable.routeFault`). The run ends at the lock. Where it did not, the YIELD arm had no lock case
// (`threadTable.yieldPoint`).
//
// **A spawned agent is one** (ADR 0130), and its exit still does not need this type to declare it (#1357, ADR
// 0132). The agent's Exit hook, `threadTable.agentEnded`, routes the exit as it routes a trap, and returns either
// as an agentEndsInstance, which is the declaration: one rule for both, because a trap on an agent leaves a run
// parked in `memory.atomic.wait32` on a locked store exactly as an exit does.
type exitError struct{ code int32 }

func (e exitError) Error() string {
	return fmt.Sprintf("component: the guest exited with code %d (wasi:cli/exit)", e.code)
}

// exitReport is an export call's error when the guest exited during it (#1265). The interpreter wraps the host
// function's exitError as interp.ErrHostTrap, so the call's error read *"host function trapped: component: the
// guest exited with code N"*, and an exit is not a trap. This says only what exitError says, and unwraps to the
// whole chain: errors.As still reaches the exitError, errors.Is still reaches ErrHostTrap (which `isTrap` reads
// to lock the store), and nothing that matched the call's error before stops matching.
//
// An internal type and no exported one: whether [Component.Call] gives an embedder an exit to match is public
// API, and Scott's question.
type exitReport struct {
	err  error // the call's error, which holds the exitError
	code int32
}

func (e *exitReport) Error() string { return exitError{code: e.code}.Error() }
func (e *exitReport) Unwrap() error { return e.err }

// reportExit is err as an exitReport when the guest exited during the call, and err unchanged otherwise. A call
// another Thread's exit ended in flight is reported as that exit, and still matches ErrInstanceLocked through the
// chain. A call refused at entry never reaches here.
//
// NEUTER: return err, and TestAComponentCallReportsAnExitAsAnExit and TestAnExportCallsExitKeepsItsChain get
// "host function trapped: component: the guest exited with code 7 (wasi:cli/exit)". Return nil from Unwrap, and
// the second loses errors.As to the exitError and errors.Is to interp.ErrHostTrap.
func reportExit(err error) error {
	var ee exitError
	if err == nil || !errors.As(err, &ee) {
		return err
	}
	return &exitReport{err: err, code: ee.code}
}

// exit marshals cli/exit.exit: (status: result<_, _>) -> (), flattened to a single discriminant i32
// (0 = ok/success, 1 = error). It records the exit and ends the run with it (ADR 0120).
//
// NEUTER: return nil, as before ADR 0120, and TestSharedTrackEntriesStillServe gets nil for the exitError.
// No guest witness fails under it: Rust std's process::exit calls exit-with-code (exitWithCode), not this.
func (h *Host) exit(_ *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
	h.Exited = true
	if len(args) == 1 && args[0].Int32() != 0 {
		h.ExitCode = 1
	}
	return nil, exitError{code: h.ExitCode}
}

// getArguments lowers the host's argv as a non-empty `list<string>` at the return pointer (its sole
// arg) — the first host-produced list with real payload. Each string's bytes are allocated in guest
// memory through the guest's realloc; the list backing is `count` string records (ptr, len) of 8 bytes.
func (h *Host) getArguments(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("component: get-arguments: got %d core args, want 1 (ret)", len(args))
	}
	// list<string> lowered by the codec's shared framing (canon.StoreList/StoreString via StoreVia),
	// against guest memory — the same code the definitions.py list<string> fixtures verify (#718), not a
	// hand path.
	elems := make([]canon.Value, len(h.Args))
	for i, s := range h.Args {
		elems[i] = canon.Str(s)
	}
	v, err := canon.List(canon.Type{Kind: canon.KindString}, elems...)
	if err != nil {
		return nil, err
	}
	return nil, canon.StoreVia(guestHeap{c}, v, int(uint32(args[0].Bits)))
}

// EnvVar is one entry of a component's environment: a name and its value (ADR 0170).
type EnvVar struct{ Name, Value string }

// getEnvironment marshals get-environment: `func() -> list<tuple<string, string>>`, flattened to (ret). It lowers the
// host's Env in its order through the codec's list and string framing, as get-arguments does. With no Env the list is
// empty, which is what 0119 served before ADR 0170, and the model's realloc for a zero-length list is still made.
//
// NEUTER, run: lower an empty list whatever Env holds, and TestComponentEnvReachesBothConfiguredPaths' granted rows read
// env-check 1 (no pairs) where env-pairs.reading has 0, and Run exits 1.
func (h *Host) getEnvironment(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("component: get-environment: got %d core args, want 1 (ret)", len(args))
	}
	str := canon.Type{Kind: canon.KindString}
	pairType := canon.TupleType(str, str) // a tuple is a record whose fields are "0" and "1"
	elems := make([]canon.Value, len(h.Env))
	for i, e := range h.Env {
		pair, err := canon.Record(pairType, map[string]canon.Value{"0": canon.Str(e.Name), "1": canon.Str(e.Value)})
		if err != nil {
			return nil, fmt.Errorf("component: get-environment: %w", err)
		}
		elems[i] = pair
	}
	v, err := canon.List(pairType, elems...)
	if err != nil {
		return nil, fmt.Errorf("component: get-environment: %w", err)
	}
	return nil, canon.StoreVia(guestHeap{c}, v, int(uint32(args[0].Bits)))
}

// blockingRead marshals input-stream.blocking-read: (self: borrow<input-stream>, len: u64) ->
// result<list<u8>, stream-error>, flattened to (self, len, ret). It reads up to `len` bytes from the
// stream `self` names, the host stdin, **through the blocking excursion** (§5 H-1/H-3,
// `CanonCaller.Blocking`), then — after the wake, never while blocked — lowers the result: Ok(list<u8>)
// when bytes were read, Err(closed) at EOF (the stream-error variant's `closed` case, no payload). `self` stays
// lent across the read, so a drop of it from another agent meanwhile traps rather than freeing the stream under the
// read (ADR 0117).
//
// **The read is one `Close` can end** (contract §5 H-3; ADR 0159, grave #1502's gap 4). It is made through the
// Host's read stream over its stdin (`wasi.ReadStream`, preview 1's `fd_read` mechanism, ADR 0157), whose wait
// selects on the agent's context: a source that can block is read on a goroutine of its own, never ahead of what the
// call asked for, and a cancelled read's bytes are kept for the next. It read the source directly inside the
// excursion, which made the agent safe for a `Stop` (H-1) and not for a shutdown, so a stdin that never delivered
// held `Close` to the core instance's bound.
//
// NEUTER, run (2026-12-04, darwin/arm64): read the Host's stdin directly inside the excursion, as the base did, and the
// root package's TestCloseEndsAComponentParkedReadingAStdinThatNeverDelivers fails with "Close took 10.202s, more than
// 5.2s: it outwaited the parked call rather than ending it (contract §5 H-3)" and "the parked call had not returned
// 30s after Close: the teardown did not end it (contract §5 H-3)". Read through the stream with
// `context.Background()`, a context no teardown cancels, and it fails so too, at 10.203s.
func (h *Host) blockingRead(_ *hostResources, c *interp.CanonCaller, self *inputStream, args []interp.Value) ([]interp.Value, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("component: blocking-read: got %d core args, want 3 (self, len, ret)", len(args)+1)
	}
	maxLen := args[0].Bits // u64
	ret := uint64(uint32(args[1].Bits))

	const readCap = 1 << 16
	n := maxLen
	if n > readCap {
		n = readCap
	}
	var data []byte
	if self.in != nil && n > 0 {
		// A panic of the reader's `Read` is re-raised once the excursion has closed, as `writeOffAgent`'s is.
		var raised any
		err := c.Blocking(func() error {
			defer func() { raised = recover() }()
			var rerr error
			data, _, rerr = self.in.Read(c.Context(), uint32(n))
			return rerr
		})
		if raised != nil {
			panic(raised)
		}
		if err != nil {
			return nil, err
		}
	}

	// result<list<u8>, stream-error>, lowered through the codec (#724): Ok(list<u8>) when bytes were
	// read, else Err(closed) at EOF (the stream-error variant's payloadless `closed` case).
	listU8 := canon.Type{Kind: canon.KindList, Elem: &canon.Type{Kind: canon.KindU8}}
	if len(data) > 0 {
		us := make([]canon.Value, len(data))
		for i, b := range data {
			us[i] = canon.U8(b)
		}
		lst, lerr := canon.List(canon.Type{Kind: canon.KindU8}, us...)
		if lerr != nil {
			return nil, lerr
		}
		v, verr := canon.Variant(streamResultType(&listU8), "ok", &lst)
		return nil, lowerResult(c, ret, v, verr)
	}
	closed, cerr := canon.Variant(streamErrorType(), "closed", nil)
	if cerr != nil {
		return nil, cerr
	}
	v, verr := canon.Variant(streamResultType(&listU8), "error", &closed)
	return nil, lowerResult(c, ret, v, verr)
}

// errorToDebugString marshals error.to-debug-string: (self: borrow<error>) -> string, flattened to
// (self, ret). `self` is the lent error, and its message is lowered as a string. An unknown handle used to
// lower a placeholder, "stream error"; it now traps, as def:lift_borrow refuses an index the instance does
// not hold (ADR 0117).
func (h *Host) errorToDebugString(_ *hostResources, c *interp.CanonCaller, self error, args []interp.Value) ([]interp.Value, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("component: error.to-debug-string: got %d core args, want 2 (self, ret)", len(args)+1)
	}
	// The string is lowered by the codec's one string lowering (canon.StoreString), against guest memory
	// — the same code the definitions.py string fixtures verify (#719), not a hand path.
	return nil, canon.StoreString(guestHeap{c}, self.Error(), int(uint32(args[0].Bits)))
}

// emptyListOf marshals a `() -> list<elem>` import this host grants nothing (0.2's get-directories; it was
// get-environment's too until ADR 0170): its sole core argument is the return pointer, and it lowers an *empty* list of the
// given element type through the codec (`canon.StoreVia`/`StoreList`). The model allocates even for a
// zero-length list — `store_list` calls `realloc(0, 0, elem_align, 0)` and stores the returned pointer
// (definitions.py) — so the header is (realloc(...), 0), not (0, 0), and the realloc's alignment is the
// element's, taken from `elem` by the codec rather than a hand-hardcoded 4. No element is lowered (the
// list is empty), so a `tuple`/`own` element only needs its size and alignment, not its lowering (#725).
// The lowering is byte-verified by the canon differential's empty-`list<tuple>` fixture.
func (h *Host) emptyListOf(elem canon.Type) interp.CanonFunc {
	return func(c *interp.CanonCaller, args []interp.Value) ([]interp.Value, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("component: list getter: got %d core args, want 1 (ret)", len(args))
		}
		v, err := canon.List(elem)
		if err != nil {
			return nil, fmt.Errorf("component: empty list value: %w", err)
		}
		return nil, canon.StoreVia(guestHeap{c}, v, int(uint32(args[0].Bits)))
	}
}
