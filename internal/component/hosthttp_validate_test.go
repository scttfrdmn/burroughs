// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import "testing"

// TestValidPathWithQueryTakesAQueryWithNoPath is #1623's path half: wasi-testsuite's http-request sets each of these
// as a request's path-with-query and reads it back as written, and wasmtime 49.0.3 passes it. "?foo", a query with no
// path, was refused. The relative forms the test asserts refused stay refused, and "" is still "/".
func TestValidPathWithQueryTakesAQueryWithNoPath(t *testing.T) {
	for _, abs := range []string{"/", "/a/b/c", "/a/../../bar", "/?foo", "?foo", "//hi"} {
		if got, ok := validPathWithQuery(abs); !ok || got != abs {
			t.Errorf("validPathWithQuery(%q) = %q, %v; want %q, true", abs, got, ok, abs)
		}
	}
	for _, rel := range []string{"a/b/c", "../..", "http://example.com"} {
		if got, ok := validPathWithQuery(rel); ok {
			t.Errorf("validPathWithQuery(%q) = %q, true; want it refused", rel, got)
		}
	}
	if got, ok := validPathWithQuery(""); !ok || got != "/" {
		t.Errorf(`validPathWithQuery("") = %q, %v; want "/", true`, got, ok)
	}
}

// TestValidAuthorityRefusesNothingAfterTheAt is #1623's authority half: wasi-testsuite's http-request's valid and
// invalid authorities, which wasmtime 49.0.3 answers as the test asserts. ":@", userinfo with no host after it, was
// accepted. The one IP-literal character the test's loop asks, "[", is refused.
func TestValidAuthorityRefusesNothingAfterTheAt(t *testing.T) {
	for _, valid := range []string{
		"1.2.3.4", "example.com", "localhost", "1.2.3.4:80", "example.com:80", "localhost:80",
		"user@1.2.3.4:80", "user@example.com:80", "user@localhost:80", "user:pass@1.2.3.4:80",
		"user:pass@example.com:80", "user:pass@localhost:80", "user:pass%20@localhost:80",
	} {
		if !validAuthority(valid) {
			t.Errorf("validAuthority(%q) = false, want true", valid)
		}
	}
	for _, invalid := range []string{"::", ":@", "@@", "@:", " ", "", "#", "localhost:what", "["} {
		if validAuthority(invalid) {
			t.Errorf("validAuthority(%q) = true, want false", invalid)
		}
	}
}
