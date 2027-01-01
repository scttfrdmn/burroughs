package main

import (
	"bufio"
	"net"
	"strings"
	"testing"
	"time"
)

// closedAddr is the address the runner exported for a case's one closed server.
func closedAddr(t *testing.T, r *caseRunner) string {
	t.Helper()
	if len(r.fails) != 0 || len(r.addrs) != 1 || r.addrs[0].k != "HTTP_SERVER_DEAD" {
		t.Fatalf("startServers: addrs %v, fails %v", r.addrs, r.fails)
	}
	return r.addrs[0].v
}

// refused reports whether a connection to addr is refused, as the guest's must be.
func refused(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return true
	}
	_ = c.Close()
	return false
}

// TestAServiceCasesClosedAddressIsHeldUntilItsServeAnnounces (#1921): a service case's closed address stays bound
// until its `burroughs serve` child has announced its own, so serve's `127.0.0.1:0` cannot be handed the released
// port, and it is refused from the announcement on, before any request the driver sends. A command case's closes
// before its spawn, as upstream's does, since its guest runs at once.
//
// NEUTER, run: releaseClosed called at the end of startServers for every world fails the first row, because a listen
// on the service case's closed address then succeeds before the announcement.
func TestAServiceCasesClosedAddressIsHeldUntilItsServeAnnounces(t *testing.T) {
	spec := wSpec{world: worldService, servers: []wServer{{name: "dead", closed: true}}}
	r := &caseRunner{spec: spec}
	r.startServers()
	d := closedAddr(t, r)
	if ln, err := net.Listen("tcp", d); err == nil {
		_ = ln.Close()
		t.Fatalf("%s could be bound before serve announced, so serve's 127.0.0.1:0 could have drawn it", d)
	}
	r.pipes = map[string]*bufio.Reader{"stderr": bufio.NewReader(strings.NewReader("Serving HTTP on http://127.0.0.1:1/\n"))}
	if a, ok := r.httpServer(); !ok || a != "http://127.0.0.1:1/" {
		t.Fatalf("httpServer = %q, %v; fails %v", a, ok, r.fails)
	}
	if !refused(d) {
		t.Errorf("%s accepted a connection after serve announced, where the guest's must be refused", d)
	}
	r.doCleanup()
	if len(r.fails) != 0 {
		t.Errorf("fails %v", r.fails)
	}

	cmd := &caseRunner{spec: wSpec{world: worldCommand, servers: spec.servers}}
	cmd.startServers()
	if d := closedAddr(t, cmd); !refused(d) {
		t.Errorf("a command case's closed address %s accepted a connection before its spawn", d)
	}
	cmd.doCleanup()
}
