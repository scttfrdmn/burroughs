package main

// The wasi-testsuite spec model, ADR 0169: what one wasm32-wasip3 test asks, read from its JSON
// exactly as upstream's runner reads it. Every type and default here is a transcription of
// upstream's `test-runner/wasi_test_runner/test_case.py` at the pin, cited by symbol, so a
// disagreement between this lane and upstream's harness is a transcription defect with one
// place to look rather than a judgement the lane made.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// wSpec is upstream's `Config`.
type wSpec struct {
	ops       []wOp
	proposals []string
	world     string
	servers   []wServer
}

const (
	worldCommand = "wasi:cli/command"  // WasiWorld.CLI_COMMAND
	worldService = "wasi:http/service" // WasiWorld.HTTP_SERVICE
)

// wOp is one of upstream's operation types (`Operation = Run | Wait | Read | Write | Connect |
// Send | Recv | Request | Kill`), flattened: kind says which, and only that kind's fields are set.
type wOp struct {
	kind string

	// Run.
	args []string
	env  []kv // insertion order, as a Python dict keeps it
	root string

	// Wait.
	exitCode int

	// Read, Write, Connect, Send, Recv.
	id      string
	payload string
	proto   string

	// Request.
	method  string
	path    string
	headers []kv
	body    string
	resp    wResponse

	// Kill.
	signal string
}

type kv struct{ k, v string }

// wResponse is upstream's `Response`: what a request operation expects back.
type wResponse struct {
	status  int
	headers []kv
	body    string
}

// wServer is upstream's `Server`: an HTTP server the runner stands up before the run, exported to
// the guest as `HTTP_SERVER_<NAME>`.
type wServer struct {
	name      string
	closed    bool // ServerKind.CLOSED: an address with nothing listening on it
	endpoints []wEndpoint
}

// wEndpoint is upstream's `Endpoint` with its `EndpointResponse`.
type wEndpoint struct {
	method   string
	path     string
	mode     string // EndpointMode: static, echo-body, echo-headers
	status   int
	headers  []kv
	body     string
	chunks   []string // nil: a Content-Length reply; non-nil: a chunked one
	trailers []kv
}

// upstream's `CONFIG_KEYS`, whose presence selects the v1 form in `Config.from_file`.
var v1Keys = []string{"operations", "proposals", "servers"}

// readWSpec is upstream's `_read_test_config` with `Config.from_file`: the spec beside wasm, or
// the default config (`Config()`: run, then wait for exit 0, in the command world) when none.
func readWSpec(wasm string) (wSpec, error) {
	path := strings.TrimSuffix(wasm, ".wasm") + ".json"
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return wSpec{ops: []wOp{{kind: "run"}, {kind: "wait"}}, world: worldCommand}, nil
	}
	if err != nil {
		return wSpec{}, err
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		return wSpec{}, fmt.Errorf("%s: %w", path, err)
	}
	dir := filepath.Dir(path)

	v1 := false
	for _, k := range v1Keys {
		if raw, ok := top[k]; ok && string(raw) != "null" {
			v1 = true
		}
	}
	if !v1 {
		// The legacy (v0) form, described as Run, Read and Wait operations, with no proposals and
		// the command world, as `Config.from_file`'s second half builds it.
		run, err := readRun(dir, top)
		if err != nil {
			return wSpec{}, fmt.Errorf("%s: %w", path, err)
		}
		ops := []wOp{run}
		for _, id := range []string{"stdout", "stderr"} {
			if raw, ok := top[id]; ok && string(raw) != "null" {
				var p string
				if err := json.Unmarshal(raw, &p); err != nil {
					return wSpec{}, fmt.Errorf("%s: %s: %w", path, id, err)
				}
				ops = append(ops, wOp{kind: "read", id: id, payload: p})
			}
		}
		wait := wOp{kind: "wait"}
		if raw, ok := top["exit_code"]; ok {
			if err := json.Unmarshal(raw, &wait.exitCode); err != nil {
				return wSpec{}, fmt.Errorf("%s: exit_code: %w", path, err)
			}
		}
		return wSpec{ops: append(ops, wait), world: worldCommand}, nil
	}

	s := wSpec{world: worldCommand}
	if raw, ok := top["world"]; ok {
		if err := json.Unmarshal(raw, &s.world); err != nil {
			return wSpec{}, fmt.Errorf("%s: world: %w", path, err)
		}
		if s.world != worldCommand && s.world != worldService {
			return wSpec{}, fmt.Errorf("%s: unknown world %q", path, s.world)
		}
	}
	if raw, ok := top["proposals"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &s.proposals); err != nil {
			return wSpec{}, fmt.Errorf("%s: proposals: %w", path, err)
		}
		for _, p := range s.proposals {
			if p != "http" && p != "sockets" { // WasiProposal
				return wSpec{}, fmt.Errorf("%s: unknown proposal %q", path, p)
			}
		}
	}
	if raw, ok := top["servers"]; ok && string(raw) != "null" {
		var svs []map[string]json.RawMessage
		if err := json.Unmarshal(raw, &svs); err != nil {
			return wSpec{}, fmt.Errorf("%s: servers: %w", path, err)
		}
		for _, sv := range svs {
			server, err := readServer(sv)
			if err != nil {
				return wSpec{}, fmt.Errorf("%s: %w", path, err)
			}
			s.servers = append(s.servers, server)
		}
	}
	if raw, ok := top["operations"]; ok && string(raw) != "null" {
		var ops []map[string]json.RawMessage
		if err := json.Unmarshal(raw, &ops); err != nil {
			return wSpec{}, fmt.Errorf("%s: operations: %w", path, err)
		}
		for i, op := range ops {
			o, err := readOp(dir, op)
			if err != nil {
				return wSpec{}, fmt.Errorf("%s: operation %d: %w", path, i, err)
			}
			s.ops = append(s.ops, o)
		}
	}
	return s, nil
}

// readOp is `Config._operations_from_config`: each type's `from_config`, with its defaults.
func readOp(dir string, op map[string]json.RawMessage) (wOp, error) {
	var ty string
	if err := json.Unmarshal(op["type"], &ty); err != nil {
		return wOp{}, fmt.Errorf("type: %w", err)
	}
	str := func(key, def string) (string, error) {
		raw, ok := op[key]
		if !ok {
			return def, nil
		}
		var v string
		err := json.Unmarshal(raw, &v)
		return v, err
	}
	switch ty {
	case "run":
		return readRun(dir, op)
	case "wait":
		o := wOp{kind: ty}
		if raw, ok := op["exit_code"]; ok {
			if err := json.Unmarshal(raw, &o.exitCode); err != nil {
				return wOp{}, err
			}
		}
		return o, nil
	case "read", "write", "connect", "send", "recv":
		// Read's id defaults to "stdout", Write's to "write", Connect's to "server"; Send and
		// Recv require one. Connect's protocol_type defaults to tcp.
		def := map[string]string{"read": "stdout", "write": "write", "connect": "server"}[ty]
		if (ty == "send" || ty == "recv") && op["id"] == nil {
			return wOp{}, fmt.Errorf("%s operation requires 'id' field", ty)
		}
		id, err := str("id", def)
		if err != nil {
			return wOp{}, err
		}
		payload, err := str("payload", "")
		if err != nil {
			return wOp{}, err
		}
		proto, err := str("protocol_type", "tcp")
		if err != nil {
			return wOp{}, err
		}
		return wOp{kind: ty, id: id, payload: payload, proto: proto}, nil
	case "request":
		o := wOp{kind: ty}
		var err error
		if o.method, err = str("method", "GET"); err != nil {
			return wOp{}, err
		}
		if o.path, err = str("path", "/"); err != nil {
			return wOp{}, err
		}
		if o.body, err = str("body", ""); err != nil {
			return wOp{}, err
		}
		if o.headers, err = orderedStrings(op["headers"]); err != nil {
			return wOp{}, fmt.Errorf("headers: %w", err)
		}
		resp := map[string]json.RawMessage{}
		if raw, ok := op["response"]; ok {
			if err = json.Unmarshal(raw, &resp); err != nil {
				return wOp{}, fmt.Errorf("response: %w", err)
			}
		}
		if o.resp, err = readResponse(resp); err != nil {
			return wOp{}, fmt.Errorf("response: %w", err)
		}
		return o, nil
	case "kill":
		sig, err := str("signal", "SIGTERM")
		if err != nil {
			return wOp{}, err
		}
		if _, ok := killSignals[sig]; !ok {
			return wOp{}, fmt.Errorf("unknown signal name: %s", sig)
		}
		return wOp{kind: ty, signal: sig}, nil
	}
	return wOp{}, fmt.Errorf("unsupported operation type %q", ty)
}

// readRun is `Run.from_config`: root is relative to the spec's own directory.
func readRun(dir string, cfg map[string]json.RawMessage) (wOp, error) {
	o := wOp{kind: "run"}
	if raw, ok := cfg["args"]; ok {
		if err := json.Unmarshal(raw, &o.args); err != nil {
			return wOp{}, fmt.Errorf("args: %w", err)
		}
	}
	env, err := orderedStrings(cfg["env"])
	if err != nil {
		return wOp{}, fmt.Errorf("env: %w", err)
	}
	o.env = env
	if raw, ok := cfg["root"]; ok && string(raw) != "null" {
		var r string
		if err := json.Unmarshal(raw, &r); err != nil {
			return wOp{}, fmt.Errorf("root: %w", err)
		}
		if r != "" {
			o.root = filepath.Join(dir, r)
		}
	}
	return o, nil
}

// readResponse is `Response.from_config`: status 200, no headers and an empty body by default.
func readResponse(cfg map[string]json.RawMessage) (wResponse, error) {
	r := wResponse{status: 200}
	if raw, ok := cfg["status"]; ok {
		if err := json.Unmarshal(raw, &r.status); err != nil {
			return r, fmt.Errorf("status: %w", err)
		}
	}
	h, err := orderedStrings(cfg["headers"])
	if err != nil {
		return r, fmt.Errorf("headers: %w", err)
	}
	r.headers = h
	if raw, ok := cfg["body"]; ok {
		if err := json.Unmarshal(raw, &r.body); err != nil {
			return r, fmt.Errorf("body: %w", err)
		}
	}
	return r, nil
}

// readServer is `Server.from_config` with `Endpoint.from_config` and
// `EndpointResponse.from_config`.
func readServer(cfg map[string]json.RawMessage) (wServer, error) {
	var s wServer
	if err := json.Unmarshal(cfg["name"], &s.name); err != nil {
		return s, fmt.Errorf("server name: %w", err)
	}
	if s.name == "" {
		return s, errors.New("server name: empty")
	}
	kind := "listening"
	if raw, ok := cfg["kind"]; ok {
		if err := json.Unmarshal(raw, &kind); err != nil {
			return s, fmt.Errorf("server kind: %w", err)
		}
	}
	switch kind {
	case "closed":
		s.closed = true
		return s, nil
	case "listening":
	default:
		return s, fmt.Errorf("server kind %q", kind)
	}
	var eps []map[string]json.RawMessage
	if raw, ok := cfg["endpoints"]; ok {
		if err := json.Unmarshal(raw, &eps); err != nil {
			return s, fmt.Errorf("endpoints: %w", err)
		}
	}
	for _, ep := range eps {
		e := wEndpoint{method: "GET", path: "/", mode: "static", status: 200}
		for key, dst := range map[string]*string{"method": &e.method, "path": &e.path, "mode": &e.mode} {
			if raw, ok := ep[key]; ok {
				if err := json.Unmarshal(raw, dst); err != nil {
					return s, fmt.Errorf("endpoint %s: %w", key, err)
				}
			}
		}
		e.method = strings.ToUpper(e.method)
		if e.mode == "static" {
			raw, ok := ep["response"]
			if !ok {
				raw = json.RawMessage(`""`)
			}
			// A bare string is shorthand for {status: 200, body: <string>}.
			var short string
			if json.Unmarshal(raw, &short) == nil {
				e.body = short
			} else {
				var rc map[string]json.RawMessage
				if err := json.Unmarshal(raw, &rc); err != nil {
					return s, fmt.Errorf("endpoint response: %w", err)
				}
				base, err := readResponse(rc)
				if err != nil {
					return s, fmt.Errorf("endpoint response: %w", err)
				}
				e.status, e.headers, e.body = base.status, base.headers, base.body
				if raw, ok := rc["chunks"]; ok && string(raw) != "null" {
					if err = json.Unmarshal(raw, &e.chunks); err != nil {
						return s, fmt.Errorf("endpoint chunks: %w", err)
					}
					if e.chunks == nil {
						e.chunks = []string{}
					}
				}
				if e.trailers, err = orderedStrings(rc["trailers"]); err != nil {
					return s, fmt.Errorf("endpoint trailers: %w", err)
				}
			}
		}
		s.endpoints = append(s.endpoints, e)
	}
	return s, nil
}

// orderedStrings decodes a JSON object of strings keeping its key order, because a Python dict
// iterates in insertion order and upstream passes env and headers in that order.
func orderedStrings(raw json.RawMessage) ([]kv, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, fmt.Errorf("want an object, got %v", tok)
	}
	var out []kv
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var v string
		if err := dec.Decode(&v); err != nil {
			return nil, fmt.Errorf("%v: %w", kt, err)
		}
		out = append(out, kv{kt.(string), v})
	}
	return out, nil
}
