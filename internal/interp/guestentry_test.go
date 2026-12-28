// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// guestDriverKind classifies a call that starts guest code running: a call of `execute`, the frame loop's driver, or
// of one of its two callers, `run` and `invoke`.
type guestDriverKind string

const (
	// driverItself is `run` and `invoke` calling the driver. They are the entries below, not entries of their own.
	driverItself guestDriverKind = "the driver's own caller"
	// entryBoundary, entryAgentStart and entryRealloc are the three entries `GuestEntries` counts, once an instance
	// exists: an embedder's call, a spawned agent's start, and a canon lower's realloc on its caller's stack.
	entryBoundary   guestDriverKind = "an embedder's call (GuestEntries.Boundary)"
	entryAgentStart guestDriverKind = "a spawned agent's start (GuestEntries.AgentStarts)"
	entryRealloc    guestDriverKind = "a canon lower's realloc (GuestEntries.Reallocs)"
	// entryBeforeInstance is guest code that runs before instantiation returns: a start function and a constant
	// expression. No caller can hold the instance yet, so no host call of it can be in flight.
	entryBeforeInstance guestDriverKind = "instantiation, before the instance exists"
	// insideEntry is guest code a compiled call runs through an import, which the interpreter's call arm runs as a
	// frame of the call it is part of (ADR 0204). It is inside an entry already counted, so it is not one.
	insideEntry guestDriverKind = "a compiled call's import call, inside the entry it is part of"
)

// guestDrivers is every call in this package's non-test sources that starts guest code running, keyed
// `file.go:Func:method`.
//
// **It is what makes `GuestEntries` a census, and so §5 H-2's run-time read** (W5 of the v0.24.0 plan, #1817). A run's
// three counts add up to every entry it made only if no other call starts the driver. A new call of `execute`, `run` or
// `invoke` fails TestEveryGuestEntryIsCounted until it is classified here, and an entry of a kind not counted is a
// change to `GuestEntries` before it is a row.
var guestDrivers = map[string]guestDriverKind{
	"call.go:invoke:execute":       driverItself,
	"exec.go:run:execute":          driverItself,
	"interp.go:invokeIndex:run":    entryBoundary,
	"thread.go:runEntry:invoke":    entryAgentStart,
	"host.go:Realloc:invoke":       entryRealloc,
	"interp.go:build:invoke":       entryBeforeInstance,
	"constexpr.go:runConst:run":    entryBeforeInstance,
	"tier_on.go:CallImport:invoke": insideEntry,
}

// TestEveryGuestEntryIsCounted derives, from the AST, every call of a method named `execute`, `run` or `invoke` in this
// package's non-test sources, and requires the set to be exactly guestDrivers: none missing, none extra. It pins where
// guest code is started, as internal/component's TestTheAdapterEntersOnlyItsNamedGuestFunctions pins where that
// package enters it.
//
// NEUTER, run (2026-12-21, darwin/arm64): with the realloc row deleted from the table, host.go:Realloc:invoke is
// reported as unclassified.
func TestEveryGuestEntryIsCounted(t *testing.T) {
	found := map[string]bool{}
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", name, err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch sel.Sel.Name {
				case "execute", "run", "invoke":
					found[name+":"+fn.Name.Name+":"+sel.Sel.Name] = true
				}
				return true
			})
		}
	}
	if len(found) == 0 {
		t.Fatal("no call of execute, run or invoke found in this package, so this control asks nothing; the derivation is broken")
	}
	var unclassified, stale []string
	for k := range found {
		if _, ok := guestDrivers[k]; !ok {
			unclassified = append(unclassified, k)
		}
	}
	for k := range guestDrivers {
		if !found[k] {
			stale = append(stale, k)
		}
	}
	sort.Strings(unclassified)
	sort.Strings(stale)
	for _, k := range unclassified {
		t.Errorf("%s starts guest code and is not in guestDrivers. Classify it there. If it is an entry GuestEntries "+
			"does not count, count it first: contract §5 H-2's witness reads the counts as every entry a run made", k)
	}
	for _, k := range stale {
		t.Errorf("%s is in guestDrivers but no longer in the source: remove the row, or it reads as covered", k)
	}
}
