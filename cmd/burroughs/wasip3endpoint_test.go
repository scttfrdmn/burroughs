package main

// The HTTP servers a wasi-testsuite spec asks the runner to stand up for a guest's outgoing
// requests (ADR 0169): upstream's `_EndpointServer` and `_EndpointRequestHandler`, in
// `test-runner/wasi_test_runner/test_suite_runner.py` at the pin.
//
// **On raw TCP rather than net/http, and that is the transcription's point.** The echo-headers
// mode replies with the request's headers in their order of first appearance, under their
// lowercased names, Host and Transfer-Encoding included. net/http's server canonicalizes names,
// loses their order, promotes Host to a field and strips Transfer-Encoding, so an echo built on
// it would differ from upstream's in exactly the bytes the test reads. Python's
// `BaseHTTPRequestHandler` is a small HTTP/1.1 reader, and so is this.

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Upstream's ECHO_HEADER_PREFIX and TRAILER_HEADER_PREFIX.
const (
	echoHeaderPrefix    = "x-echo-"
	trailerHeaderPrefix = "x-trailer-"
)

type endpointServer struct {
	ln     net.Listener
	routes map[[2]string]wEndpoint // (method, path), as `server.routes`
	wg     sync.WaitGroup
}

// startEndpointServer is `_start_servers`'s listening arm: bound on 127.0.0.1, port 0.
func startEndpointServer(spec wServer) (*endpointServer, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &endpointServer{ln: ln, routes: map[[2]string]wEndpoint{}}
	for _, e := range spec.endpoints {
		s.routes[[2]string{e.method, e.path}] = e
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			// ThreadingHTTPServer: a thread per connection.
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				s.handle(c)
			}()
		}
	}()
	return s, nil
}

func (s *endpointServer) addr() string { return s.ln.Addr().String() }

func (s *endpointServer) close() {
	_ = s.ln.Close()
	s.wg.Wait()
}

// reserveClosedAddr is `_reserve_closed_addr`: a port bound here, whose address is the guest's closed one once the
// listener is closed, since a connection to it is then refused. Upstream closes it at once. This returns it still
// bound, so the caller can close it after the case's own `burroughs serve` has bound its port, which the kernel then
// cannot draw from the released one (#1921, `caseRunner.releaseClosed`).
func reserveClosedAddr() (net.Listener, error) {
	return net.Listen("tcp", "127.0.0.1:0")
}

type header struct{ name, value string }

type request struct {
	method, target string
	headers        []header
}

// get is email.message's case-insensitive `get`: the first value, or "".
func (r request) get(name string) string {
	for _, h := range r.headers {
		if strings.EqualFold(h.name, name) {
			return h.value
		}
	}
	return ""
}

// handle serves one connection, one request: `_close_after_reply` ends every connection after
// its reply.
func (s *endpointServer) handle(c net.Conn) {
	defer func() { _ = c.Close() }()
	// A bound on a peer that never finishes its request, so close() cannot wait on it forever.
	_ = c.SetDeadline(time.Now().Add(wasip3RequestBound))
	br := bufio.NewReader(c)
	bw := bufio.NewWriter(c)
	defer func() { _ = bw.Flush() }()

	line, err := br.ReadString('\n')
	if err != nil {
		return
	}
	parts := strings.Fields(line)
	if len(parts) < 2 {
		return
	}
	req := request{method: parts[0], target: parts[1]}
	for {
		hl, err := br.ReadString('\n')
		if err != nil {
			return
		}
		hl = strings.TrimRight(hl, "\r\n")
		if hl == "" {
			break
		}
		name, value, _ := strings.Cut(hl, ":")
		// compat32's header_source_parse: leading whitespace stripped, trailing kept.
		req.headers = append(req.headers, header{name, strings.TrimLeft(value, " \t")})
	}
	// BaseHTTPRequestHandler.handle_expect_100, for an HTTP/1.1 request.
	if strings.EqualFold(req.get("Expect"), "100-continue") {
		_, _ = bw.WriteString("HTTP/1.1 100 Continue\r\n\r\n")
		_ = bw.Flush()
	}

	body, trailers := readBody(br, req)
	e, ok := s.routes[[2]string{req.method, req.target}]
	switch {
	case !ok:
		reply(bw, req, 404, nil, nil)
	case e.mode == "echo-body":
		reply(bw, req, 200, nil, body)
	case e.mode == "echo-headers":
		reply(bw, req, 200, echoedHeaders(req, trailers), nil)
	case e.chunks == nil:
		reply(bw, req, e.status, e.headers, []byte(e.body))
	default:
		replyChunked(bw, req, e)
	}
}

// readBody is `_read_body` with `_read_chunked` and `_read_trailers`.
func readBody(br *bufio.Reader, req request) ([]byte, []kv) {
	if strings.Contains(strings.ToLower(req.get("Transfer-Encoding")), "chunked") {
		var body []byte
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return body, nil
			}
			size, err := strconv.ParseInt(strings.TrimSpace(strings.SplitN(line, ";", 2)[0]), 16, 64)
			if err != nil {
				return body, nil
			}
			if size == 0 {
				break
			}
			chunk := make([]byte, size)
			if _, err := io.ReadFull(br, chunk); err != nil {
				return append(body, chunk...), nil
			}
			body = append(body, chunk...)
			_, _ = br.Discard(2) // the CRLF terminating each chunk
		}
		var trailers []kv
		for {
			line, err := br.ReadString('\n')
			if err != nil || line == "\r\n" || line == "\n" {
				return body, trailers
			}
			name, value, _ := strings.Cut(line, ":")
			trailers = setKV(trailers, strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(value))
		}
	}
	n, _ := strconv.Atoi(strings.TrimSpace(req.get("Content-Length")))
	if n <= 0 {
		return nil, nil
	}
	body := make([]byte, n)
	got, _ := io.ReadFull(br, body)
	return body[:got], nil
}

// setKV is a dict assignment: a repeated key keeps its first position and takes the last value.
func setKV(kvs []kv, k, v string) []kv {
	for i := range kvs {
		if kvs[i].k == k {
			kvs[i].v = v
			return kvs
		}
	}
	return append(kvs, kv{k, v})
}

// echoedHeaders is `_echoed_headers`.
func echoedHeaders(req request, trailers []kv) []kv {
	out := []kv{{"x-request-method", req.method}, {"x-request-path", req.target}}
	var names []string
	seen := map[string]bool{}
	for _, h := range req.headers {
		n := strings.ToLower(h.name)
		if !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	for _, n := range names {
		for _, h := range req.headers {
			if strings.EqualFold(h.name, n) {
				out = append(out, kv{echoHeaderPrefix + n, h.value})
			}
		}
	}
	for _, t := range trailers {
		out = append(out, kv{trailerHeaderPrefix + t.k, t.v})
	}
	return out
}

// statusLine is `send_response`: the status line, then the Server and Date headers
// BaseHTTPRequestHandler always sends.
func statusLine(bw *bufio.Writer, status int) {
	fmt.Fprintf(bw, "HTTP/1.1 %d %s\r\n", status, http.StatusText(status))
	fmt.Fprintf(bw, "Server: BaseHTTP/0.6 Python/3\r\n")
	fmt.Fprintf(bw, "Date: %s\r\n", time.Now().UTC().Format(http.TimeFormat))
}

// reply is `_reply`.
func reply(bw *bufio.Writer, req request, status int, headers []kv, body []byte) {
	statusLine(bw, status)
	for _, h := range headers {
		fmt.Fprintf(bw, "%s: %s\r\n", h.k, h.v)
	}
	fmt.Fprintf(bw, "Content-Length: %d\r\nConnection: close\r\n\r\n", len(body))
	if req.method != "HEAD" {
		_, _ = bw.Write(body)
	}
}

// replyChunked is `_reply_chunked`.
func replyChunked(bw *bufio.Writer, req request, e wEndpoint) {
	statusLine(bw, e.status)
	for _, h := range e.headers {
		fmt.Fprintf(bw, "%s: %s\r\n", h.k, h.v)
	}
	fmt.Fprintf(bw, "Transfer-Encoding: chunked\r\n")
	if len(e.trailers) > 0 {
		names := make([]string, len(e.trailers))
		for i, t := range e.trailers {
			names[i] = t.k
		}
		fmt.Fprintf(bw, "Trailer: %s\r\n", strings.Join(names, ", "))
	}
	fmt.Fprintf(bw, "Connection: close\r\n\r\n")
	if req.method == "HEAD" {
		return
	}
	for _, c := range e.chunks {
		fmt.Fprintf(bw, "%x\r\n%s\r\n", len(c), c)
	}
	fmt.Fprintf(bw, "0\r\n")
	for _, t := range e.trailers {
		fmt.Fprintf(bw, "%s: %s\r\n", t.k, t.v)
	}
	fmt.Fprintf(bw, "\r\n")
}
