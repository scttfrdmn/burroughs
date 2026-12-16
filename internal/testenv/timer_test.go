// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package testenv_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// timerSite keys one engine timer site, as the goroutine census keys a `go` statement: repo-relative path, enclosing
// declaration (`declKey`), and the `time` constructor called.
type timerSite struct{ path, fn, ctor string }

// timerRow is what the census says about a site: how many calls of the constructor the declaration has, whether its
// delivery reaches a host call's own `Caller` write, which function values it calls, and why its delivery writes no
// linear memory while a stop is held.
type timerRow struct {
	count int
	// gated says the delivery reaches a `Caller.Write` through the `*interp.Caller` of the plain host call it runs in,
	// on the agent's own goroutine. That write waits out a stop round (ADR 0155, grave #1488), so it is a host call's
	// boundary write that observes the stop, not a timer's delivery into linear memory. Only a channel timer's or a
	// `Sleep`'s delivery can be gated, because only it runs on the waiting goroutine.
	gated bool
	// values are the function values the delivery calls, sorted. No syntactic resolution follows one, so each is named
	// here and `why` says what it does.
	values []string
	why    string
}

// timerConstructors are the `time` functions that arm a runtime timer.
var timerConstructors = map[string]bool{
	"AfterFunc": true, "NewTimer": true, "After": true, "NewTicker": true, "Tick": true, "Sleep": true,
}

// timerInstrumentDirs are the directories `scripts/ratio.sh` counts as instrument rather than engine.
var timerInstrumentDirs = []string{"internal/gen", "internal/spec", "internal/testenv", "internal/interp/dispatchbench"}

// TestEveryEngineTimerDeliversOutsideLinearMemory is contract §3 SP-3's syntactic control ([ADR 0154]): *"Engine timer
// machinery MUST NOT write to memory locations that guest scheduler notes alias"*, read by the battery's
// pre-registration as *every address the timer machinery writes lies outside every linear memory*.
//
// # The census
//
// Every call of a `time` constructor that arms a runtime timer (`timerConstructors`) in engine code, resolved through
// the file's own import name for `time`, is a site. Engine code is `scripts/ratio.sh`'s: non-test `.go` files, minus
// its instrument directories, inside the walk boundary. A site is keyed by path, enclosing declaration and constructor,
// with an exact count, as `TestEveryEngineGoroutineIsAtASiteADecisionAuthorises` keys a `go` statement. An unlisted
// site fails, and so does a row that matches nothing.
//
// # The write check
//
// A site's **delivery** is the code its wake runs, up to the first boundary that observes a stop:
//   - for `time.AfterFunc`, the function it is given, which runs on the runtime's timer goroutine;
//   - for a channel timer or `Sleep`, the innermost function literal containing the call, or else the whole enclosing
//     declaration, which runs on the goroutine that waits. A canon function's wait is a literal run inside
//     `CanonCaller.Blocking`, whose exit polls. The whole of it and not only what follows the site, because a timer
//     re-armed in a loop wakes into code above it.
//
// The delivery's calls are followed through every declaration of the same package the call can name, and checked
// against the ways engine code writes linear memory. A method call is narrowed to the receiver's type where a
// parameter, a local's composite literal or `var`, or a struct field types the receiver and that type declares the
// method; an untyped receiver reaches every method of the name, the conservative direction. A local bound to a
// function literal is that literal. The writes:
//   - `Write` on an `*interp.Caller` (`caller`), or on an `*interp.CanonCaller` (`canon caller`), the receiver's
//     type read as above;
//   - `interp.WriteBoundaryMemory` (`boundary`), and inside `internal/interp` the declarations under it
//     (`writeUnderGrowthLock`, `(*memory).write` and its siblings);
//   - `canon.Store*`, which writes through a heap over a canon caller (`canon store`).
//
// **A `caller` write from a channel timer's delivery is the one write allowed, and only on a row marked `gated`.**
// That delivery runs on an agent inside its own plain host call, and the write waits out a stop round (ADR 0155):
// it is the host call's boundary write, made after the stop ends. `poll_oneoff`'s event count is the instance, and it
// was grave #1488 before the repair. Every other write any delivery reaches fails, and so does a `caller` write from
// an `AfterFunc`, which runs on a goroutine that is not in any host call.
//
// # What it cannot see, stated before it runs
//
//   - **A function value's target.** Each value a delivery calls is listed (`values`), and its row says what it does.
//   - **An effect another goroutine carries**: a timer that cancels a context ends a round trip, whose own goroutine
//     resolves a subtask. That goroutine is the goroutine census's site, and its store is ADR 0101's discipline.
//   - **Timers the standard library arms for the engine**: `context.WithTimeout`, `context.WithDeadline` and a
//     `net.Conn` deadline call no constructor in engine code.
//   - **A call into another package**, other than the write functions named above. The delivery's own package is the
//     domain, so a timer whose delivery calls an exported writer of another package is read as calling nothing.
//   - **What a declaration's caller does with what it returns.** A channel timer's delivery is its enclosing
//     declaration, so a wait that returns an event for its caller to write is read as writing nothing. Each timer
//     kind that wakes an agent has a held-stop snapshot for that reason: `poll_oneoff`'s, `memory.atomic.wait`'s,
//     and `wait-for`'s (ADR 0154).
//
// NEUTERS, each run (2026-12-03, darwin/arm64):
//   - a scratch file in `internal/wasi` whose `time.AfterFunc` calls a function that calls `Write` on its
//     `*interp.Caller`: this fails with "internal/wasi/zz_timerneuter.go: timerNeuter calls time.AfterFunc 1
//     time(s), and the timer census has no row for it. Its delivery reaches caller (timerNeuterWrite → c.Write)";
//   - that site listed, and marked `gated`: this fails with "timerNeuter's time.AfterFunc: its delivery writes
//     linear memory: caller (timerNeuterWrite → c.Write)", because an `AfterFunc` runs in no host call;
//   - `pollOneoff`'s row with `gated` false: this fails with "(*host).pollOneoff's time.After: its delivery writes
//     linear memory: caller (writeEvent → mWrite → c.Write)".
//
// [ADR 0154]: ../../docs/decisions/0154-sp-3-is-discharged-by-the-existing-timer-waits-behind-a-census-of-every-engine-timer-site-and-a-held-stop-snapshot-which-pass-once-a-host-calls-own-write-waits-out-the-stop.md
func TestEveryEngineTimerDeliversOutsideLinearMemory(t *testing.T) {
	census := map[timerSite]timerRow{
		{"component.go", "(*Component).Close", "Sleep"}: {
			count: 1,
			why: "Close's drain poll, on the embedder's goroutine: between sleeps it reads the active-call count under " +
				"the component's lock, then tears the instance down. It runs in no agent and writes no guest memory.",
		},
		{"internal/component/async_lift.go", "(*asyncHandles).awaitEvent", "NewTimer"}: {
			count: 1, values: []string{"exempt", "f", "p", "r"},
			why: "the stackless park's bound (ADR 0121). Its expiry re-arms while a host wait is a waker, or ends the " +
				"WAIT with an error; the event the park takes is returned to the lift loop, which writes nothing here. " +
				"exempt is fenceReaderEnter's hand-back test, fenceAcquire's inHandBack, which reads the task's state " +
				"under the instance's lock. f is liftParkBoundReached, a test seam that is nil in every non-test run. " +
				"p is fenceRelease's liftTask.publishStart (ADR 0182), which publishes a late start's STARTED event: " +
				"a subtask's flags and its set's wake, under the caller instance's lock, and no guest memory. " +
				"r is a waiting Thread's recorded readiness (waitReady), which the deadlock judgement reads (ADR 0178): " +
				"a predicate over the instance's handles, which writes no guest memory.",
		},
		{"internal/component/async_lift.go", "(*asyncHandles).handBack", "After"}: {
			count: 1, values: []string{"p"},
			why: "the bound on a hand-back's wait for its canceller's acknowledgement (#726): its expiry returns, and " +
				"the hand-back writes no guest memory. p is fenceRelease's liftTask.publishStart (ADR 0182), as in " +
				"awaitEvent's row: a subtask's flags and its set's wake, and no guest memory.",
		},
		{"internal/component/async_subtask.go", "subtaskCancel", "After"}: {
			count: 2, values: []string{"Err"},
			why: "the bounds on subtask.cancel's two waits, each inside its CanonCaller.Blocking excursion, where an " +
				"expiry returns an error from the excursion's body. What subtask.cancel stores is stored after Blocking's " +
				"poll, which observes a stop (contract §5 H-1). Err is the agent's context's (c.Context().Err()), which " +
				"each wait's case on that context returns since ADR 0159: a read of the context's error, no store.",
		},
		{"internal/component/hosthttpsend.go", "(*Host).httpSend", "AfterFunc"}: {
			count: 1, values: []string{"cancelCause"},
			why: "the first-byte-timeout, on the runtime's timer goroutine: httpSend.cancel calls cancelCause, the " +
				"send's context.CancelCauseFunc, and aborts the request body (httpReqBody.abort, a broadcast under the " +
				"instance's lock). It writes no guest memory. Named in ADR 0154 as questionable: the cancel ends the " +
				"round trip, whose own goroutine then resolves the subtask with an error through onResolve, and that " +
				"store writes guest memory off any agent, under ADR 0101's discipline rather than a stop's.",
		},
		{"internal/component/hosthttpsend.go", "(*httpRespBody).Read", "AfterFunc"}: {
			count: 1, values: []string{"cancelCause"},
			why: "the between-bytes-timeout, on the runtime's timer goroutine: it calls the send's cancelCause and " +
				"nothing else, so it writes no guest memory. Questionable for the first-byte-timeout's reason: the " +
				"body's reader fails, and what the stream's consumer stores is not the timer's.",
		},
		{"internal/component/hostwait.go", "(*asyncHandles).startHostWait", "AfterFunc"}: {
			count: 1, values: []string{"resolve"},
			why: "wait-for and wait-until (ADR 0121). fire claims the wait and calls resolve, the async lower's " +
				"onResolve, with no result: the store writes no guest memory and marks the subtask RETURNED under the " +
				"instance's lock. The guest reads the event through waitable-set.wait, which writes it after its " +
				"Blocking poll (TestAWaitForTimerWritesNoLinearMemoryWhileAStopIsHeld).",
		},
		{"internal/interp/futex.go", "(*memory).wait", "NewTimer"}: {
			count: 1,
			why: "memory.atomic.wait's timeout. Its expiry dequeues the waiter and returns 2 as an operand, not a " +
				"store, and the deferred leaveBlocked's poll observes a stop before the guest runs again " +
				"(TestAFutexTimeoutWritesNoLinearMemoryWhileAStopIsHeld).",
		},
		{"internal/interp/host.go", "(*Instance).Close", "NewTimer"}: {
			count: 1, values: []string{"cancel"},
			why: "Close's quiescence tick: each tick cancels every live thread's context again (thread.cancelCtx, " +
				"whose cancel is a context.CancelFunc). It runs on the closer and writes no guest memory.",
		},
		{"internal/interp/hostawake.go", "holdHostAwake", "AfterFunc"}: {
			count: 1,
			why: "a timer that never fires (math.MaxInt64), held so Go's deadlock detector does not end a host whose " +
				"guest waits for ever (ADR 0128). Its function is empty.",
		},
		{"internal/interp/safepoint.go", "(*Instance).Stop", "NewTimer"}: {
			count: 1,
			why: "Stop's deadline: its expiry ends the stopper's wait for SP-1's predicate with an error. It runs on " +
				"the stopper and writes no guest memory.",
		},
		{"internal/wasi/preview1.go", "(*host).pollOneoff", "After"}: {
			count: 1, gated: true, values: []string{"pollWaitsForTest"},
			why: "preview-1 poll_oneoff's clock subscriptions. The select returns on the calling agent, inside its plain " +
				"host call, and the event count is written through that call's Caller (mWriteU32), which waits out a stop " +
				"round (ADR 0155): the write lands after Resume (TestNoTimerDeliveryWritesLinearMemoryWhileAStopIsHeld). " +
				"pollWaitsForTest is a test seam that is nil in every non-test run.",
		},
	}

	pkgs := timerPackages(t)
	found := map[timerSite]*timerFinding{}
	files := 0
	for _, p := range pkgs {
		files += len(p.files)
		for k, f := range p.timerFindings() {
			found[k] = f
		}
	}
	// The vacuity floor, the goroutine census's reason: a walk that read nothing would pass.
	const engineFilesWhenWritten = 40
	if files < engineFilesWhenWritten {
		t.Fatalf("scanned %d engine .go file(s), want at least %d: the walk is not reading the tree", files,
			engineFilesWhenWritten)
	}

	keys := make([]timerSite, 0, len(found))
	for k := range found {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return fmt.Sprint(keys[i]) < fmt.Sprint(keys[j])
	})
	for _, k := range keys {
		f := found[k]
		row, listed := census[k]
		if !listed {
			t.Errorf("%s: %s calls time.%s %d time(s), and the timer census has no row for it.\n"+
				"Its delivery reaches %s, and calls the function values %v.\n"+
				"A timer in engine code is SP-3's subject: add a row that says why its delivery writes no linear "+
				"memory while a stop is held (ADR 0154)", k.path, k.fn, k.ctor, f.count, f.writesString(), f.valueChains())
			continue
		}
		if f.count != row.count {
			t.Errorf("%s: %s calls time.%s %d time(s), and its row says %d: a timer added at a listed site is not "+
				"a listed timer", k.path, k.fn, k.ctor, f.count, row.count)
		}
		var bad []string
		for _, w := range f.writes {
			if w.kind == "caller" && row.gated && k.ctor != "AfterFunc" {
				continue
			}
			bad = append(bad, w.String())
		}
		if len(bad) > 0 {
			t.Errorf("%s: %s's time.%s: its delivery writes linear memory: %s.\n"+
				"SP-3 forbids a timer's delivery any write to linear memory. The one write allowed is a channel "+
				"timer's delivery writing through the Caller of the plain host call it runs in, on a row marked gated, "+
				"because that write waits out a stop (ADR 0155)", k.path, k.fn, k.ctor, strings.Join(bad, "; "))
		}
		if row.gated && !slices.ContainsFunc(f.writes, func(w timerWrite) bool { return w.kind == "caller" }) {
			t.Errorf("%s: %s's row is marked gated, and its delivery reaches no Caller write: the mark is a claim "+
				"about the delivery, so a row whose delivery has changed must change with it", k.path, k.fn)
		}
		if !slices.Equal(f.valueNames(), row.values) {
			t.Errorf("%s: %s's time.%s: its delivery calls the function values %v, and its row names %v. A "+
				"function value's target is not followed, so the row is where each is accounted for",
				k.path, k.fn, k.ctor, f.valueChains(), row.values)
		}
	}
	for k := range census {
		if _, ok := found[k]; !ok {
			t.Errorf("the timer census has a row for %s's %s (time.%s), which matches no site: re-point it or "+
				"delete it", k.path, k.fn, k.ctor)
		}
	}
	t.Logf("timer census: %d site(s) in %d declaration(s) over %d engine file(s)", sumCounts(found), len(found), files)
}

func sumCounts(found map[timerSite]*timerFinding) int {
	n := 0
	for _, f := range found {
		n += f.count
	}
	return n
}

// timerPkg is one engine package: its parsed non-test files and the indexes a delivery's calls are resolved against.
type timerPkg struct {
	dir        string
	fset       *token.FileSet
	files      []*ast.File
	names      map[*ast.File]map[string]string // per file, import path → local name
	funcs      map[string][]*ast.FuncDecl      // functions, by name
	methods    map[string][]*ast.FuncDecl      // methods of every receiver, by name
	funcFields map[string]bool                 // struct fields of function type, by name
	fieldTypes map[string][]string             // struct fields, by name, their types as written
	types      map[string]bool                 // type names the package declares
}

// timerPackages parses engine code, one `timerPkg` per directory.
func timerPackages(t *testing.T) []*timerPkg {
	t.Helper()
	byDir := map[string]*timerPkg{}
	err := filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(repoRoot, path)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if skipWalkDir(d) || slices.Contains(timerInstrumentDirs, rel) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		dir := filepath.ToSlash(filepath.Dir(rel))
		p := byDir[dir]
		if p == nil {
			p = &timerPkg{dir: dir, fset: token.NewFileSet(), names: map[*ast.File]map[string]string{}}
			byDir[dir] = p
		}
		f, perr := parser.ParseFile(p.fset, path, nil, parser.SkipObjectResolution)
		if perr != nil {
			return perr
		}
		p.files = append(p.files, f)
		return nil
	})
	if err != nil {
		t.Fatalf("walking %s: %v", repoRoot, err)
	}
	out := make([]*timerPkg, 0, len(byDir))
	for _, p := range byDir {
		p.index()
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].dir < out[j].dir })
	return out
}

// index builds the package's resolution tables.
func (p *timerPkg) index() {
	p.funcs, p.methods = map[string][]*ast.FuncDecl{}, map[string][]*ast.FuncDecl{}
	p.funcFields, p.fieldTypes, p.types = map[string]bool{}, map[string][]string{}, map[string]bool{}
	for _, f := range p.files {
		names := map[string]string{}
		for _, im := range f.Imports {
			path, _ := strconv.Unquote(im.Path.Value)
			name := path[strings.LastIndex(path, "/")+1:]
			if im.Name != nil {
				name = im.Name.Name
			}
			names[path] = name
		}
		p.names[f] = names
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil {
					p.funcs[d.Name.Name] = append(p.funcs[d.Name.Name], d)
				} else {
					p.methods[d.Name.Name] = append(p.methods[d.Name.Name], d)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					p.types[ts.Name.Name] = true
					st, ok := ts.Type.(*ast.StructType)
					if !ok {
						continue
					}
					for _, fld := range st.Fields.List {
						_, isFunc := fld.Type.(*ast.FuncType)
						typ := exprString(fld.Type)
						for _, n := range fld.Names {
							if isFunc {
								p.funcFields[n.Name] = true
							}
							p.fieldTypes[n.Name] = append(p.fieldTypes[n.Name], typ)
						}
						if len(fld.Names) == 0 { // an embedded field is named by its type
							p.fieldTypes[embeddedName(fld.Type)] = append(p.fieldTypes[embeddedName(fld.Type)], typ)
						}
					}
				}
			}
		}
	}
}

func embeddedName(e ast.Expr) string {
	s := exprString(e)
	return s[strings.LastIndexAny(s, "*.")+1:]
}

// timerWrite is one way a delivery writes linear memory, and the call chain that reaches it.
type timerWrite struct{ kind, via string }

func (w timerWrite) String() string { return w.kind + " (" + w.via + ")" }

// timerFinding is what the analysis read at one key.
type timerFinding struct {
	count  int
	writes []timerWrite
	values map[string]string // each function value called, and the chain that reached it
}

// valueNames are the function values the delivery calls, sorted, as a row names them.
func (f *timerFinding) valueNames() []string {
	out := make([]string, 0, len(f.values))
	for v := range f.values {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// valueChains are the chains that reached each function value, sorted by value.
func (f *timerFinding) valueChains() string {
	parts := make([]string, 0, len(f.values))
	for _, v := range f.valueNames() {
		parts = append(parts, f.values[v])
	}
	return "[" + strings.Join(parts, "; ") + "]"
}

func (f *timerFinding) writesString() string {
	if len(f.writes) == 0 {
		return "no linear-memory write"
	}
	parts := make([]string, len(f.writes))
	for i, w := range f.writes {
		parts[i] = w.String()
	}
	return strings.Join(parts, "; ")
}

// interpSinks are the declarations inside `internal/interp` that write linear memory, by `declKey`. The analysis
// records one when a delivery reaches it, and does not descend into it.
var interpSinks = map[string]string{
	"(*Caller).Write":        "caller",
	"WriteBoundaryMemory":    "boundary",
	"writeUnderGrowthLock":   "boundary",
	"(*memory).write":        "memory",
	"(*memory).writeNum":     "memory",
	"(*memory).writeEdges":   "memory",
	"(*CanonCaller).Write":   "canon caller",
	"(*CanonCaller).Realloc": "canon caller",
}

const (
	timerTimePath   = "time"
	timerInterpPath = "github.com/scttfrdmn/burroughs/internal/interp"
	timerCanonPath  = "github.com/scttfrdmn/burroughs/internal/component/canon"
)

// timerFindings finds the package's timer sites and analyses each one's delivery.
func (p *timerPkg) timerFindings() map[timerSite]*timerFinding {
	out := map[timerSite]*timerFinding{}
	for _, f := range p.files {
		timeName, ok := p.names[f][timerTimePath]
		if !ok {
			continue
		}
		rel, _ := filepath.Rel(repoRoot, p.fset.Position(f.Pos()).Filename)
		rel = filepath.ToSlash(rel)
		for _, decl := range f.Decls {
			fn, isFunc := decl.(*ast.FuncDecl)
			key := ""
			if isFunc {
				key = declKey(fn)
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				x, ok := sel.X.(*ast.Ident)
				if !ok || x.Name != timeName || !timerConstructors[sel.Sel.Name] {
					return true
				}
				site := timerSite{rel, key, sel.Sel.Name}
				fd := out[site]
				if fd == nil {
					fd = &timerFinding{values: map[string]string{}}
					out[site] = fd
				}
				fd.count++
				a := &timerAnalysis{p: p, file: f, seen: map[ast.Node]bool{}, values: map[string]string{}}
				switch {
				case sel.Sel.Name == "AfterFunc" && len(call.Args) == 2:
					a.root(call.Args[1], fn, "")
				case innermostLit(decl, call) != nil:
					// A channel timer inside a function literal wakes into that literal: a canon function's wait
					// is a literal run inside `CanonCaller.Blocking`, and what follows it outside the literal runs
					// after `Blocking`'s poll, which observes a stop.
					a.body(innermostLit(decl, call).Body, fn, "")
				case isFunc:
					a.body(fn.Body, fn, "")
				}
				fd.writes = append(fd.writes, a.writes...)
				for v, via := range a.values {
					if _, ok := fd.values[v]; !ok {
						fd.values[v] = via
					}
				}
				return true
			})
		}
	}
	return out
}

// innermostLit is the smallest function literal in decl that contains call, or nil.
func innermostLit(decl ast.Decl, call *ast.CallExpr) *ast.FuncLit {
	var best *ast.FuncLit
	ast.Inspect(decl, func(n ast.Node) bool {
		lit, ok := n.(*ast.FuncLit)
		if ok && lit.Pos() <= call.Pos() && call.End() <= lit.End() {
			best = lit // Inspect descends, so a later match is nested inside an earlier one
		}
		return true
	})
	return best
}

// timerAnalysis follows one delivery's calls through its package.
type timerAnalysis struct {
	p      *timerPkg
	file   *ast.File
	seen   map[ast.Node]bool
	writes []timerWrite
	values map[string]string // each function value called, and the chain that reached it
}

// root starts the analysis at an `AfterFunc`'s function argument.
func (a *timerAnalysis) root(e ast.Expr, encl *ast.FuncDecl, via string) {
	switch v := e.(type) {
	case *ast.FuncLit:
		a.body(v.Body, encl, via)
	case *ast.SelectorExpr: // a method value
		a.callees(v.Sel.Name, true, via)
	case *ast.Ident:
		if _, ok := a.p.funcs[v.Name]; ok {
			a.callees(v.Name, false, via)
		} else {
			a.value(v.Name, via)
		}
	}
}

// callees descends into every declaration a call can name.
func (a *timerAnalysis) callees(name string, method bool, via string) {
	decls := a.p.funcs[name]
	if method {
		decls = a.p.methods[name]
	}
	a.descend(decls, via)
}

// descend records a write declaration as its kind, and inspects any other declaration's body.
func (a *timerAnalysis) descend(decls []*ast.FuncDecl, via string) {
	for _, d := range decls {
		if a.p.dir == "internal/interp" {
			if kind, sink := interpSinks[declKey(d)]; sink {
				a.writes = append(a.writes, timerWrite{kind, chain(via, declKey(d))})
				continue
			}
		}
		if d.Body != nil {
			a.body(d.Body, d, chain(via, declKey(d)))
		}
	}
}

// value records a call of a function value the analysis cannot follow, with the first chain that reached it.
func (a *timerAnalysis) value(name, via string) {
	if _, ok := a.values[name]; !ok {
		a.values[name] = chain(via, name)
	}
}

func chain(via, next string) string {
	if via == "" {
		return next
	}
	return via + " → " + next
}

// body inspects one body's calls. `encl` is the declaration it is in, whose parameters type a receiver.
func (a *timerAnalysis) body(b *ast.BlockStmt, encl *ast.FuncDecl, via string) {
	if b == nil || a.seen[b] {
		return
	}
	a.seen[b] = true
	scope, lits := localTypes(encl)
	for k, v := range paramTypes(encl) {
		scope[k] = v
	}
	ast.Inspect(b, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok {
			for k, v := range fieldListTypes(lit.Type.Params) {
				scope[k] = v
			}
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := call.Fun.(type) {
		case *ast.Ident:
			switch {
			case lits[fun.Name] != nil: // a local bound to a literal in this declaration is that literal
				a.body(lits[fun.Name].Body, encl, chain(via, fun.Name))
			case len(a.p.funcs[fun.Name]) > 0:
				a.callees(fun.Name, false, via)
			case timerBuiltins[fun.Name] || a.p.types[fun.Name]:
			default:
				a.value(fun.Name, via)
			}
		case *ast.SelectorExpr:
			a.selectorCall(fun, scope, via)
		}
		return true
	})
}

// selectorCall resolves `X.Sel(...)`.
func (a *timerAnalysis) selectorCall(fun *ast.SelectorExpr, scope map[string]string, via string) {
	name := fun.Sel.Name
	if x, ok := fun.X.(*ast.Ident); ok && scope[x.Name] == "" {
		names := a.p.names[a.file]
		switch {
		case x.Name == names[timerInterpPath] && name == "WriteBoundaryMemory":
			a.writes = append(a.writes, timerWrite{"boundary", chain(via, "interp.WriteBoundaryMemory")})
			return
		case x.Name == names[timerCanonPath] && strings.HasPrefix(name, "Store"):
			a.writes = append(a.writes, timerWrite{"canon store", chain(via, "canon."+name)})
			return
		case slices.Contains(mapValues(names), x.Name):
			return // another package's function
		}
	}
	recv := a.receiverTypes(fun.X, scope)
	if name == "Write" && a.p.dir != "internal/interp" {
		if kind := callerKind(recv); kind != "" {
			a.writes = append(a.writes, timerWrite{kind, chain(via, exprString(fun.X)+".Write")})
			return
		}
	}
	// A method is narrowed to the receiver's type where the type is known and declares it. A known type that
	// declares no such method is another package's, or a field of function type, and an unknown one reaches every
	// method of the name, which is the conservative direction.
	if decls := a.p.methods[name]; len(decls) > 0 {
		var narrowed []*ast.FuncDecl
		for _, d := range decls {
			if slices.Contains(recv, recvTypeName(d)) {
				narrowed = append(narrowed, d)
			}
		}
		switch {
		case len(narrowed) > 0:
			a.descend(narrowed, via)
			return // a method of the receiver's own type, so not a field of function type
		case len(recv) == 0:
			a.descend(decls, via)
		}
	}
	if a.p.funcFields[name] || (len(a.p.fieldTypes[name]) > 0 && len(a.p.methods[name]) == 0) {
		a.value(name, via)
	}
}

// recvTypeName is a method's receiver type name, without its star.
func recvTypeName(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return ""
	}
	return strings.TrimPrefix(exprString(d.Recv.List[0].Type), "*")
}

// receiverTypes reads the types a receiver expression can have, each without its star: a parameter's or a local's
// in scope, or a struct field's by name.
func (a *timerAnalysis) receiverTypes(x ast.Expr, scope map[string]string) []string {
	var out []string
	switch v := x.(type) {
	case *ast.Ident:
		if t := scope[v.Name]; t != "" {
			out = []string{t}
		}
	case *ast.SelectorExpr:
		out = slices.Clone(a.p.fieldTypes[v.Sel.Name])
	}
	for i, t := range out {
		out[i] = strings.TrimPrefix(t, "*")
	}
	return out
}

// callerKind names the write a `Write` on a receiver of one of these types is.
func callerKind(types []string) string {
	kind := ""
	for _, t := range types {
		switch t {
		case "interp.CanonCaller":
			return "canon caller"
		case "interp.Caller":
			kind = "caller"
		}
	}
	return kind
}

// localTypes are the locals a declaration types by a composite literal (`x := &T{…}`, `x := T{…}`) or a `var`, and
// the locals it binds to a function literal (`f := func() {…}`).
func localTypes(fn *ast.FuncDecl) (map[string]string, map[string]*ast.FuncLit) {
	out, lits := map[string]string{}, map[string]*ast.FuncLit{}
	if fn == nil || fn.Body == nil {
		return out, lits
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt:
			if s.Tok != token.DEFINE || len(s.Lhs) != len(s.Rhs) {
				return true
			}
			for i, rhs := range s.Rhs {
				id, ok := s.Lhs[i].(*ast.Ident)
				if !ok {
					continue
				}
				if u, ok := rhs.(*ast.UnaryExpr); ok && u.Op == token.AND {
					rhs = u.X
				}
				if cl, ok := rhs.(*ast.CompositeLit); ok && cl.Type != nil {
					out[id.Name] = exprString(cl.Type)
				}
				if lit, ok := rhs.(*ast.FuncLit); ok {
					lits[id.Name] = lit
				}
			}
		case *ast.ValueSpec:
			if s.Type != nil {
				for _, n := range s.Names {
					out[n.Name] = exprString(s.Type)
				}
			}
		}
		return true
	})
	return out, lits
}

func mapValues(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// paramTypes are a declaration's receiver and parameters, by name, their types as written.
func paramTypes(fn *ast.FuncDecl) map[string]string {
	out := map[string]string{}
	if fn == nil {
		return out
	}
	for k, v := range fieldListTypes(fn.Recv) {
		out[k] = v
	}
	for k, v := range fieldListTypes(fn.Type.Params) {
		out[k] = v
	}
	return out
}

func fieldListTypes(fl *ast.FieldList) map[string]string {
	out := map[string]string{}
	if fl == nil {
		return out
	}
	for _, f := range fl.List {
		typ := exprString(f.Type)
		if typ == "" {
			typ = "?"
		}
		for _, n := range f.Names {
			out[n.Name] = typ
		}
	}
	return out
}

// timerBuiltins are the predeclared functions and conversions a call can name without naming a function value.
var timerBuiltins = map[string]bool{
	"append": true, "cap": true, "clear": true, "close": true, "complex": true, "copy": true, "delete": true,
	"imag": true, "len": true, "make": true, "max": true, "min": true, "new": true, "panic": true, "print": true,
	"println": true, "real": true, "recover": true,
	"bool": true, "byte": true, "rune": true, "string": true, "error": true, "any": true,
	"int": true, "int8": true, "int16": true, "int32": true, "int64": true,
	"uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true, "uintptr": true,
	"float32": true, "float64": true, "complex64": true, "complex128": true,
}
