# 0149 — A declared-length request body left unread on a connection that closes after the reply is drained, to net/http's own bound, so the close is not a reset

Date: 2026-11-30 · Status: **accepted**, 2026-11-30, in the slice. The mechanism is inside `internal/component`'s serve loop (`HTTPServer.ServeHTTP`). No contract text changes. **No public surface is added**: no `ComponentConfig` field, no `burroughs serve` flag, no exported identifier, and no option on `Component.Handler()`. ADR 0137's stamp names those as what its surface would be. What changes is how a connection the handler already closes ends: with a FIN rather than a reset, which is what `net/http` already does for every other request body a handler leaves unread. **No stamped ADR is reversed.** ADR 0137's full-duplex body is kept, and so is its rule that no Read of a request body starts once `ServeHTTP` has returned: the drain is `ServeHTTP`'s own, before it returns. ADR 0148's retire rule is untouched (Consequences). So by the #647 review (*"Report decisions taken, not rulings requested. Escalate only for: contract (§) text, public API surface, reversing a stamped ADR"*) it is decided here and reported as a decision taken. The record is the actor's, so the commits resting on it are `Ratio-Class: carried`. It is committed before its implementation, which follows in the same slice. Filed against [#1445](https://github.com/scttfrdmn/burroughs/issues/1445), on the v0.17.0 plan ([#1422](https://github.com/scttfrdmn/burroughs/issues/1422)).

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)). Citations into Go's `net/http` are to go1.26.11's source, the toolchain `make` exports.

## Context

`TestC4BurroughsServeWithNoDirAnswersNotExist` (`cmd/burroughs`) failed twice on Windows CI, at `POST /proxy-post`. Once it read the 500 with an empty body, and once the 18-byte body `config: not-exist\n` read whole and its read ended `other` instead of cleanly. The client sends 200,011 bytes, and with no preopen p3svc answers 500 before reading any of them. #1445 named the likely cause, a reset from closing over an unread request body, and did not drive it.

### What `net/http` does with a body its handler left unread

[ADR 0137](0137-a-request-is-a-host-call-of-handle-on-an-instance-that-serves-one-task-at-a-time-reused-only-after-its-task-exits-and-a-failure-before-the-answer-is-a-fixed-500.md) enables full duplex (`http.ResponseController.EnableFullDuplex`), so `(*response).WriteHeader`'s consumption of the body before the response (`!w.fullDuplex`) is skipped. After the handler returns, `(*response).finishRequest` flushes the response, writes a chunked response's terminator (`w.cw.close()`), and calls `w.reqBody.Close()`. `(*body).Close` then takes one of four arms:

- `b.sawEOF`: the body was read to its end, so nothing is left;
- **`b.hdr == nil && b.closing`: nothing is read** (*"no trailer and closing the connection next. no point in reading to EOF."*);
- `b.doEarlyClose`, set for every server request body: up to `maxPostHandlerReadBytes` (256 KiB) + 1 is read, or nothing when a declared remainder is already past it, and `earlyClose` is set when the end was not reached;
- otherwise the body is read whole.

`hdr` is non-nil for a chunked body until its trailer is read, and `closing` is the request's own `Close` (`t.Close = rr.Close`: `Connection: close`, or HTTP/1.0 without keep-alive). So **the one body `net/http` leaves unread is a declared-length body on a connection that closes after the reply.** That is exactly the C4 client's request: Go's `Transport` with `DisableKeepAlives` sends `Connection: close`, and a `bytes.Reader` body gets a `Content-Length`. `(*response).shouldReuseConnection` is then false, and `(*conn).closeWriteAndWait`, the FIN-then-linger, runs only when `requestBodyLimitHit` or `earlyClose` is set. The closing arm sets neither, so the connection is closed at once, with the body's bytes still unread in its receive buffer. **A close over unread data is an abortive close, a reset**, on Linux, macOS and Windows alike.

What the reset costs the client depends on the platform. macOS and Linux still hand the client the bytes that reached it before the reset, so the reset shows only past the response's end. **Windows discards its receive buffer at a reset**, so the client loses whatever it had not read yet. Depending on when the reset lands, that is the whole body (the first form) or the chunked terminator after the 18 bytes (the second, whose error is `WSAECONNRESET`, which the client's `c4ClientKind` names `other`).

### Reproduced off Windows

Read on darwin/arm64, 2026-11-30, local and unmeasured, by a scratch client. It writes the whole request from a goroutine of its own, waits for the server's `http.StateClosed` (a `ConnState` hook, so the place is the server's close and not a duration), and then reads the connection to its end:

| server | request | after the close, the client reads |
|---|---|---|
| stock `net/http`, a full-duplex handler that answers 500 and never reads | 200,011 bytes, `Connection: close` | the response whole, then **reset** |
| the same | 11 bytes, `Connection: close` | the response whole, then EOF |
| the same handler, draining the body before it returns | 200,011 bytes, `Connection: close` | the response whole, then EOF |
| Burroughs, p3svc with no preopen, `POST /proxy-post` | 200,011 bytes, `Connection: close` | `500`, `Transfer-Encoding: chunked`, `12\r\nconfig: not-exist\n\r\n0\r\n\r\n`, then **reset**, both gate states |
| Burroughs, p3serve, `POST /hello` | the same | `200`, its body, then **reset**, both gate states |

A probe at `httpIncoming.finish` in those Burroughs runs read no Read in flight and no producer: the Go guest never consumed its body. So the read deadline ADR 0137's `finish` sets in the past is not this failure's mechanism. It is a second way a drain would be defeated, though, and the Choice handles it.

## Options

**(a) Drain like `net/http`, where `net/http` does not.** `ServeHTTP` reads and discards what is left of a declared-length body on a closing connection, up to `net/http`'s bound, before it returns. *Cost*: this drain comes before `finishRequest` writes a chunked response's terminator, where `net/http`'s own drain comes after it. Suppose a client declares a length, sends part of it, and sends the rest only once it has read the end of a chunked response. That client waits on the drain while the drain waits on it, until the client goes or the embedder's server closes the connection. Confining the drain to the one arm `net/http` skips confines that hazard to it too.

**(a′) Drain every unread body.** This is a simpler rule. *Cost*: it moves `net/http`'s keep-alive drain, and its closing-chunked drain, ahead of the response's end, so (a)'s hazard reaches every withholding client, where today only the arm (a) takes has it. Declined. A witness (row 3) is placed where it would fail.

**(b) `Connection: close` on a large unread body, after the response is flushed.** It cannot be built: the head leaves at the answer (ADR 0137), before anyone knows whether the guest will read its body, and a header cannot follow the head. **Nor would it be a repair.** `closeAfterReply` is exactly the state in which `(*body).Close` skips its drain, and the C4 client already sends `Connection: close`. On a keep-alive request, a response `Connection: close` would give `net/http`'s own drain, which runs there already. Declined.

**(c) Both.** (b) adds nothing to (a), for the reason above. Declined.

**(d) A drain bounded by a duration**, as `net/http`'s `rstAvoidanceDelay` (500 ms) bounds its linger. It would end (a)'s hazard. But it makes the repair a race against the scheduler, on exactly the slow Windows host where the failure was read (that run's client took 21.33 s), and the losing side of that race is the reset. Declined. The hazard is named in its place.

**(e) Hijack the connection and half-close it**, `closeWriteAndWait`'s FIN-then-linger by hand. That ends `net/http`'s ownership of the connection, cannot apply to HTTP/2, and is far more mechanism than a body within the bound needs. Declined.

## Choice

**(a).** `drainUnread`, called by `ServeHTTP` as its last act:

- **Which bodies:** a request whose connection closes after the reply (`r.Close`, `net/http`'s `closing`) and whose body has a declared length (`r.ContentLength > 0`, `net/http`'s `hdr == nil`). Every other body `net/http` drains itself, after the response's end.
- **On which paths:** every path that answered, the page included. It is not drained for a client gone before the answer, which has nothing left to read (`serveRequest.abandon`'s path), or for trailers resolved as an error, whose abort cuts the connection (`http.ErrAbortHandler`). Nor is anything drained once the server is closing (`HTTPServer.Close` has begun, read by `HTTPServer.closing`), so a Close is not held by a client that holds its body open.
- **How much:** at most `serveDrainMax` + 1 bytes, where `serveDrainMax` is `net/http`'s `maxPostHandlerReadBytes` (256 KiB), read as `(*body).Close` reads it (`io.CopyN` into `io.Discard`). Past the bound the rest stays unread, and the close resets as it does today. That is `net/http`'s posture past its bound.
- **Where:** after `httpIncoming.finish`, `ServeHTTP`'s last act on the body for the guest, which refuses every later Read by the producer and ends one in flight. It is also after the body leaves the instance's HTTP registry (`hostHTTP.dropIncoming`). So the drain belongs to the connection and never to the instance.
- **A Read ended by a read deadline in the past** leaves that deadline set on the connection, and the drain's first read would fail on it. Two acts set one: `httpIncoming.finish`, and `httpIncoming.abort`, which Close's let-go and an instance's stop (`hostHTTP.stop`) both call. Each records that it set one (`httpIncoming.cut`), and the drain lifts it to none first (`httpIncoming.liftCut`).

*Corrected in the implementing commit, before any merge.* As first committed, this Choice skipped a body Close had let go, read from `httpIncoming.aborted`. Witness 1's `/trap` row read the reset under that rule, both gate states. A task that traps before its answer ends first, so `ServeHTTP`'s finish is the second, and its `release` closes the instance. The instance's stop then aborts every body it still holds, so the body read as let go when only its instance had been. The skip now reads the server's own state, and the abort's deadline is recorded as `finish`'s is.

## Consequences

- **The C4 no-dir row's close is a FIN.** Its client reads the 500 and then the connection's end, on every platform.
- **The retire rule (ADR 0148) is untouched. An unread body at the response's end is not an unclean end, and never was**: `serveRequest.finish` has never read the request body's state. The drain runs after `ServeHTTP`'s party has finished, so neither its outcome nor its duration reaches the request's clean flag or the instance's release. **At the default ceiling nothing changes**: the instance is released at its second finish, as before, and can serve the next request while this connection drains. Only `ServeHTTP`'s goroutine, which is `net/http`'s, lives until the drain ends.
- **No guest sees it.** The guest's party has finished and the producer is closed. No p3serve row sends a declared-length body on a closing connection and leaves it unread, so `p3serve.reading` is untouched, as are wasmtime's rows.
- **Named limits:**
  - **(a)'s hazard**: suppose a client sends the rest of a declared body only once it has read the end of a chunked response whose guest never read the body. That client waits for the drain until it goes, or until the embedder's server closes the connection (`burroughs serve`: its stop's 5 s bound, `serveShutdownBound`). `HTTPServer.Close` ends no drain already begun, just as it cannot end `net/http`'s own: only a drain that would begin after it is skipped. A drain holds no task, so Close's wait, which is on tasks, is not held by one.
  - **Past the bound**, the close is a reset, as today.
  - **An embedder's `Server.ReadTimeout` no longer bounds a drain after a cut Read.** Lifting the deadline sets none, since a `ResponseController` cannot read the deadline it replaces.
  - **HTTP/2 has no drain.** Its requests never have `Close` set, and its streams end with their own frames.

## Witnesses, pre-registered

Each is in `internal/component/hostserve_drain_test.go`, with both gate states where a guest runs. Each neuter is run and recorded at its site.

1. **The repair.** p3svc with no preopen at `POST /proxy-post` (the Go guest and the CI shape: a chunked 500), p3serve at `POST /hello` (a guest that never consumes its body: chunked 200), and p3serve at `POST /trap` (the page, with a `Content-Length`, from a task that ended before its answer). Each sends 200,011 bytes with `Connection: close`, and each reads, once the server has closed the connection, the response whole and then EOF. *Neuter*: skip the drain, and each reads a reset after its response.
2. **The bound.** A declared 2 MiB of which 300 KiB is sent, the client holding the connection open: the server closes it. *Neuter*: drain without the bound, and the server has not closed it within the guard.
3. **`net/http`'s own drain is left where it is.** A client that sends its body only once it has read the response's end, on a keep-alive connection, where it then sends a second request on the same connection and reads it, and with a chunked body on a closing connection, which then ends cleanly. *Neuter*: drop the two conditions (option (a′)), and neither response's end arrives within the guard.
4. **A cut Read.** A handler over an `httpIncoming` whose Read is in flight when `finish` ends it, and which drains once its client has read the response and then sent its declared body: the connection ends cleanly. *Neuter*: do not lift the deadline, and it ends in a reset.
5. **A server that is closing drains nothing.** p3hold's `/cancel`, which answers and waits for its context without reading its body, is sent part of a declared body on a closing connection, and the client holds the rest. Close cancels the task, and the server closes the connection. *Neuter*: drain it anyway, and the server has not closed the connection within the guard. Witness 5 was added in the implementing commit, since the rule it reads was in the Choice and had no witness among the four.

**Forecast.** Locally (darwin/arm64), witness 1 fails 100% without the repair and passes 100% with it. `TestC4BurroughsServeWithNoDirAnswersNotExist` passes at the same rate before and after, since macOS hands the client its bytes ahead of the reset, so it is not this repair's local witness. On Windows, its two forms do not recur. That half cannot be read here, and is read on Windows CI after the merge.

## Rollback

Remove `drainUnread`'s call from `ServeHTTP`, and the `cut` record from `httpIncoming.finish` and `httpIncoming.abort`. Nothing else depends on them.
