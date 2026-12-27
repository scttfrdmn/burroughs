// The component-model lane links internal/component into this package's test binary, and a fuzz
// build instruments every package it links: with the lane in, FuzzParseNodeProgress ran 300k
// executions in 2.73 s against 1.52 s without, and CI's fuzz-smoke overran its 15 minutes (#1641).
// The fuzz invocations build with burroughs_nocmlane, so a fuzz binary links only what its targets
// reach. Every other build runs the lane.

//go:build !burroughs_nocmlane

package spec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	bin "github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/component"
	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
	"github.com/scttfrdmn/burroughs/internal/testenv"
	"github.com/scttfrdmn/burroughs/internal/text"
)

// The component-model suite's lane (C2, ADR 0172): every command of every file of WebAssembly/
// component-model's `test/` at the pin, run against internal/component, with a verdict per command.

// cmVerdict is one command's outcome.
type cmVerdict int

const (
	// cmPass: the engine gave the answer the command asserts.
	cmPass cmVerdict = iota
	// cmFail: the engine answered, and the answer is not the one asserted. A wrong answer.
	cmFail
	// cmUnsupported: the reader or the engine declined the command by name, before an answer.
	cmUnsupported
	// cmBlocked: the command needs an instance an earlier command did not bring up.
	cmBlocked
)

func (v cmVerdict) String() string {
	switch v {
	case cmPass:
		return "pass"
	case cmFail:
		return "fail"
	case cmUnsupported:
		return "unsupported"
	default:
		return "blocked"
	}
}

// cmRow is one command's verdict, keyed by file and line.
type cmRow struct {
	file    string
	line    int
	head    string
	verdict cmVerdict
	// reason is the decline's name for unsupported, the disagreement for fail, and the blocking
	// command's line for blocked.
	reason string
	// msgAgrees reports, for a trap or a rejection the engine gave, whether its message contains the
	// one the command names. It is counted, not judged (ADR 0172).
	msgChecked, msgAgrees bool
}

// cmCallBound bounds one instantiation or call, so a hang is a verdict rather than a stuck lane. The
// slowest file that answers takes milliseconds, so the bound is two orders of magnitude clear of any
// answer; and a hung call spins a core until its file's instances close, so a longer bound would buy
// nothing but load on the runner.
const cmCallBound = 2 * time.Second

// cmLane runs one file's commands in order.
type cmLane struct {
	file  string
	src   []byte
	feats bin.Features
	defs  map[string]*component.Component
	insts map[string]*component.Instantiated
	all   []*component.Instantiated
	cur   *component.Instantiated
	// curLine is the line of the command that made cur, or that failed to, or whose call hung on it.
	curLine int
	// cmdLine is the line of the command being run.
	cmdLine int
	rows    []cmRow
}

func (l *cmLane) close() {
	for _, in := range l.all {
		in.Close()
	}
}

func (l *cmLane) add(n node, head string, v cmVerdict, reason string) *cmRow {
	l.rows = append(l.rows, cmRow{file: l.file, line: n.line, head: head, verdict: v, reason: reason})
	return &l.rows[len(l.rows)-1]
}

// refusedByName reports whether err is a decline the engine names, rather than an answer: a gate
// that is off, or a form or a construct the engine does not implement.
func refusedByName(err error) (string, bool) {
	r, ok := refusalClass(err)
	if !ok {
		return "", false
	}
	return r + ": " + cmGist(err), true
}

// cmGist is an error's message with its numbers and quoted names folded, so one decline is one
// bucket whatever index or name it was reached at.
func cmGist(err error) string {
	m := reCMQuoted.ReplaceAllString(err.Error(), `"…"`)
	m = reCMNumber.ReplaceAllString(m, "N")
	if r := []rune(m); len(r) > 120 {
		m = string(r[:120]) + "…"
	}
	return m
}

var (
	reCMQuoted = regexp.MustCompile(`"[^"]*"`)
	reCMNumber = regexp.MustCompile(`\b(0x[0-9a-f]+|[0-9]+)\b`)
)

func refusalClass(err error) (string, bool) {
	switch {
	case errors.Is(err, bin.ErrFeatureDisabled):
		return "a gated proposal", true
	case errors.Is(err, component.ErrAsyncGated), errors.Is(err, component.ErrCMThreadsGated),
		errors.Is(err, component.ErrCMThreadsNeedsAsync):
		return "a gate that is off", true
	case errors.Is(err, component.ErrAsyncNotImplemented):
		return "async execution not built", true
	case errors.Is(err, component.ErrCoreModuleDeclined):
		return "a core construct the validator declines", true
	case errors.Is(err, component.ErrUnsupportedForm):
		return "an unsupported form", true
	case errors.Is(err, component.ErrLinkRefused):
		return "a link the engine does not supply", true
	case errors.Is(err, interp.ErrUnsupported), errors.Is(err, interp.ErrUnsupportedOp):
		return "an unimplemented core feature", true
	}
	return "", false
}

// readerDecline reports whether err is the text reader's named decline (ADR 0171).
func readerDecline(err error) (string, bool) {
	msg := err.Error()
	if i := strings.Index(msg, " is not read yet"); i >= 0 {
		return "reader: " + strings.TrimPrefix(msg[:i], "component text: ") + " not read yet", true
	}
	if i := strings.Index(msg, " has no witness"); i >= 0 {
		return "reader: " + strings.TrimPrefix(msg[:i], "component text: ") + " has no witness", true
	}
	return "", false
}

func cmTrap(err error) (*interp.Trap, bool) {
	var t *interp.Trap
	return t, errors.As(err, &t)
}

// encode reads a `(component …)` form to its binary: text through the reader, `binary` by
// concatenation, and `quote` through the reader over the quoted text.
func (l *cmLane) encode(c node) ([]byte, error) {
	ops := c.list[1:]
	if len(ops) > 0 && ops[0].atom == "definition" {
		ops = ops[1:]
	}
	if len(ops) > 0 && !ops[0].isList() && strings.HasPrefix(ops[0].atom, "$") {
		ops = ops[1:]
	}
	if len(ops) > 0 && (ops[0].atom == "binary" || ops[0].atom == "quote") {
		var b []byte
		for _, s := range ops[1:] {
			if !s.isS {
				return nil, fmt.Errorf("a %s form holds strings only", ops[0].atom)
			}
			b = append(b, s.str...)
		}
		if ops[0].atom == "binary" {
			return b, nil
		}
		return text.EncodeComponent(append(append([]byte("(component "), b...), ')'))
	}
	src := c.span(l.src)
	if len(c.list) > 1 && c.list[1].atom == "definition" {
		src = append([]byte("(component"), l.src[c.list[1].end:c.end]...)
	}
	return text.EncodeComponent(src)
}

// componentID is a `(component $id? …)` form's id.
func componentID(c node) string {
	ops := c.list[1:]
	if len(ops) > 0 && ops[0].atom == "definition" {
		ops = ops[1:]
	}
	if len(ops) > 0 && !ops[0].isList() && strings.HasPrefix(ops[0].atom, "$") {
		return ops[0].atom
	}
	return ""
}

// bounded runs f under cmCallBound, for lane l's current command.
//
// **A call that reaches the bound prints every goroutine** (#1795), to stderr, headed by the file and the command's
// line. A runner's sighting then says where each goroutine waits, not only which row hung. #1795's one sighting on CI
// named its row and nothing else, and 0 of about 4000 janus lane runs reproduced it. A hung call is always a `fail`
// row, so the dump prints only in a run that is already red.
func bounded[T any](l *cmLane, f func() (T, error)) (T, error) {
	type out struct {
		v   T
		err error
	}
	ch := make(chan out, 1)
	go func() {
		v, err := f()
		ch <- out{v, err}
	}()
	select {
	case o := <-ch:
		return o.v, o.err
	case <-time.After(cmCallBound):
		buf := make([]byte, 1<<22)
		n := runtime.Stack(buf, true)
		fmt.Fprintf(os.Stderr, "componentlane: %s:%d reached the %v bound; every goroutine:\n%s\ncomponentlane: end of %s:%d's goroutines\n",
			l.file, l.cmdLine, cmCallBound, buf[:n], l.file, l.cmdLine)
		var zero T
		return zero, errCMHang
	}
}

var errCMHang = errors.New("no answer within the lane's bound")

func (l *cmLane) host() *component.Host {
	return component.NewHost(io.Discard, io.Discard, strings.NewReader(""))
}

// load encodes and loads a component form.
func (l *cmLane) load(c node) (*component.Component, cmVerdict, string) {
	img, err := l.encode(c)
	if err != nil {
		if r, ok := readerDecline(err); ok {
			return nil, cmUnsupported, r
		}
		return nil, cmFail, "the reader refused it: " + err.Error()
	}
	comp, err := component.LoadWithFeatures(img, l.feats)
	if err != nil {
		if r, ok := refusedByName(err); ok {
			return nil, cmUnsupported, r
		}
		return nil, cmFail, "rejected a valid component: " + err.Error()
	}
	return comp, cmPass, ""
}

func (l *cmLane) instantiate(comp *component.Component) (*component.Instantiated, cmVerdict, string) {
	in, err := bounded(l, func() (*component.Instantiated, error) { return comp.Instantiate(l.host()) })
	if err != nil {
		if r, ok := refusedByName(err); ok {
			return nil, cmUnsupported, r
		}
		if errors.Is(err, errCMHang) {
			return nil, cmFail, "instantiation hung"
		}
		if t, ok := cmTrap(err); ok {
			return nil, cmFail, "instantiation trapped: " + t.Reason
		}
		return nil, cmFail, "instantiation failed: " + err.Error()
	}
	l.all = append(l.all, in)
	return in, cmPass, ""
}

// call runs `(invoke "name" args…)` on the current instance.
func (l *cmLane) call(inv node) ([]canon.Value, cmVerdict, string, error) {
	if l.cur == nil {
		return nil, cmBlocked, fmt.Sprintf("line %d", l.curLine), nil
	}
	if len(inv.list) < 2 || !inv.list[1].isS {
		return nil, cmUnsupported, "lane: this invoke form", nil
	}
	name := string(inv.list[1].str)
	types, err := l.cur.ExportParamTypes(name)
	if err != nil {
		if r, ok := refusedByName(err); ok {
			return nil, cmUnsupported, r, nil
		}
		return nil, cmFail, "the export is not callable: " + err.Error(), nil
	}
	argNodes := inv.list[2:]
	if len(argNodes) != len(types) {
		return nil, cmFail, fmt.Sprintf("the export takes %d arguments and the command gives %d", len(types), len(argNodes)), nil
	}
	args := make([]canon.Value, len(types))
	for i, a := range argNodes {
		v, berr := buildCMValue(types[i], a.list)
		if berr != nil {
			return nil, cmUnsupported, "lane: argument " + berr.Error(), nil
		}
		args[i] = v
	}
	in := l.cur
	// The bound cancels the call's context too, which requests the task's cancellation, so a call
	// that hangs is asked to end rather than left running.
	// The lane calls as the suite's driver does, one command at a time, so each call is exclusive (ADR 0178).
	ctx, cancel := context.WithTimeout(component.WithExclusiveCall(context.Background()), cmCallBound)
	defer cancel()
	res, err := bounded(l, func() ([]canon.Value, error) { return in.CallValuesCtx(ctx, name, args...) })
	if err != nil {
		if r, ok := refusedByName(err); ok {
			return nil, cmUnsupported, r, nil
		}
		if errors.Is(err, errCMHang) {
			// A hung call holds the instance, so what it blocks is blocked by the hung command, and a read
			// directory's chain (ADR 0175) ends at that command's row rather than at the definition's pass.
			//
			// NEUTER, run: keep curLine at the definition, and the lane fails on three blocked commands of
			// async/, each "blocked by" a definition that passes and so has no row.
			l.cur, l.curLine = nil, l.cmdLine
			return nil, cmFail, "the call hung", err
		}
		return nil, cmPass, "", err
	}
	return res, cmPass, "", nil
}

// run executes one file's commands.
func (l *cmLane) run(nodes []node) {
	for _, n := range nodes {
		head := n.head()
		l.cmdLine = n.line
		switch head {
		case "component":
			if len(n.list) > 1 && n.list[1].atom == "instance" {
				l.instanceCmd(n)
				continue
			}
			l.componentCmd(n)
		case "invoke":
			_, v, r, err := l.call(n)
			if v == cmPass && err != nil {
				v, r = cmFail, "the call failed: "+err.Error()
			}
			l.add(n, head, v, r)
		case "assert_return":
			l.assertReturn(n)
		case "assert_trap":
			l.assertTrap(n)
		case "assert_invalid", "assert_malformed":
			l.assertRejected(n)
		default:
			l.add(n, head, cmUnsupported, "lane: this command")
		}
	}
}

func (l *cmLane) componentCmd(n node) {
	head := "component"
	def := len(n.list) > 1 && n.list[1].atom == "definition"
	if def {
		head = "component definition"
	}
	comp, v, r := l.load(n)
	if v != cmPass {
		l.add(n, head, v, r)
		if !def {
			l.cur, l.curLine = nil, n.line
		}
		return
	}
	id := componentID(n)
	if def {
		if id != "" {
			l.defs[id] = comp
		}
		l.add(n, head, cmPass, "")
		return
	}
	in, v, r := l.instantiate(comp)
	l.cur, l.curLine = in, n.line
	if in != nil && id != "" {
		l.insts[id] = in
	}
	l.add(n, head, v, r)
}

func (l *cmLane) instanceCmd(n node) {
	head := "component instance"
	if len(n.list) != 4 {
		l.add(n, head, cmUnsupported, "lane: this instance form")
		return
	}
	comp := l.defs[n.list[3].atom]
	if comp == nil {
		l.cur, l.curLine = nil, n.line
		l.add(n, head, cmBlocked, "its definition did not load")
		return
	}
	in, v, r := l.instantiate(comp)
	l.cur, l.curLine = in, n.line
	if in != nil {
		l.insts[n.list[2].atom] = in
	}
	l.add(n, head, v, r)
}

func (l *cmLane) assertReturn(n node) {
	head := "assert_return"
	if len(n.list) < 2 || n.list[1].head() != "invoke" {
		l.add(n, head, cmUnsupported, "lane: this assert_return form")
		return
	}
	res, v, r, err := l.call(n.list[1])
	if v != cmPass {
		l.add(n, head, v, r)
		return
	}
	if err != nil {
		l.add(n, head, cmFail, "the call failed: "+err.Error())
		return
	}
	want := n.list[2:]
	if len(want) != len(res) {
		l.add(n, head, cmFail, fmt.Sprintf("%d results, want %d", len(res), len(want)))
		return
	}
	for i := range want {
		w, werr := renderWantCM(want[i].list)
		if werr != nil {
			l.add(n, head, cmUnsupported, "lane: result "+werr.Error())
			return
		}
		if g := renderGotCM(res[i]); g != w {
			l.add(n, head, cmFail, fmt.Sprintf("result %d is %s, want %s", i, g, w))
			return
		}
	}
	l.add(n, head, cmPass, "")
}

func expectedMessage(n node) string {
	for i := len(n.list) - 1; i >= 1; i-- {
		if n.list[i].isS {
			return string(n.list[i].str)
		}
	}
	return ""
}

func (l *cmLane) assertTrap(n node) {
	head := "assert_trap"
	if len(n.list) < 2 {
		l.add(n, head, cmUnsupported, "lane: this assert_trap form")
		return
	}
	want := expectedMessage(n)
	switch n.list[1].head() {
	case "invoke":
		_, v, r, err := l.call(n.list[1])
		if v != cmPass {
			l.add(n, head, v, r)
			return
		}
		if err == nil {
			l.add(n, head, cmFail, "the call returned, and the command asserts a trap")
			return
		}
		t, ok := cmTrap(err)
		if !ok {
			l.add(n, head, cmFail, "the call failed without a trap: "+err.Error())
			return
		}
		row := l.add(n, head, cmPass, "")
		row.msgChecked, row.msgAgrees = true, strings.Contains(t.Reason, want)
	case "component":
		head = "assert_trap component"
		comp, v, r := l.load(n.list[1])
		if v != cmPass {
			l.add(n, head, v, r)
			return
		}
		in, err := bounded(l, func() (*component.Instantiated, error) { return comp.Instantiate(l.host()) })
		if err == nil {
			l.all = append(l.all, in)
			l.add(n, head, cmFail, "instantiation succeeded, and the command asserts a trap")
			return
		}
		if rr, ok := refusedByName(err); ok {
			l.add(n, head, cmUnsupported, rr)
			return
		}
		t, ok := cmTrap(err)
		if !ok {
			l.add(n, head, cmFail, "instantiation failed without a trap: "+err.Error())
			return
		}
		row := l.add(n, head, cmPass, "")
		row.msgChecked, row.msgAgrees = true, strings.Contains(t.Reason, want)
	default:
		l.add(n, head, cmUnsupported, "lane: this assert_trap form")
	}
}

// assertRejected judges assert_invalid and assert_malformed: the component must not load. A
// rejection the engine names as a decline is not a rejection for the reason asserted.
func (l *cmLane) assertRejected(n node) {
	head := n.head()
	if len(n.list) < 2 || n.list[1].head() != "component" {
		l.add(n, head, cmUnsupported, "lane: this "+head+" form")
		return
	}
	want := expectedMessage(n)
	img, err := l.encode(n.list[1])
	if err != nil {
		if r, ok := readerDecline(err); ok {
			l.add(n, head, cmUnsupported, r)
			return
		}
		if head == "assert_malformed" {
			row := l.add(n, head, cmPass, "")
			row.msgChecked, row.msgAgrees = true, strings.Contains(err.Error(), want)
			return
		}
		l.add(n, head, cmFail, "the reader refused it: "+err.Error())
		return
	}
	comp, err := component.LoadWithFeatures(img, l.feats)
	if err == nil {
		// Some rules are checked at instantiation here; a refusal there is still a refusal.
		in, ierr := bounded(l, func() (*component.Instantiated, error) { return comp.Instantiate(l.host()) })
		if ierr == nil {
			l.all = append(l.all, in)
			l.add(n, head, cmFail, "accepted a component the command asserts is "+strings.TrimPrefix(head, "assert_"))
			return
		}
		err = ierr
	}
	if r, ok := refusedByName(err); ok {
		l.add(n, head, cmUnsupported, r)
		return
	}
	if _, ok := cmTrap(err); ok || errors.Is(err, errCMHang) {
		l.add(n, head, cmFail, "it loaded and its instantiation trapped or hung, rather than being rejected: "+err.Error())
		return
	}
	row := l.add(n, head, cmPass, "")
	row.msgChecked, row.msgAgrees = true, strings.Contains(err.Error(), want)
}

// TestComponentModelSuite is C2's lane: it prints the board by head and by directory.
func TestComponentModelSuite(t *testing.T) {
	dir := filepath.Join("..", "..", testenv.ComponentModelSuiteDir)
	want := componentSuiteFiles(t)
	files := testenv.RequireComponentModelSuite(t, dir, want)
	feats := bin.DefaultFeatures()
	var rows []cmRow
	for _, f := range files {
		src, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f)))
		if err != nil {
			t.Fatal(err)
		}
		nodes, err := newParser(src).parseAll()
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		l := &cmLane{
			file: strings.TrimSuffix(f, ".wast"), src: src, feats: feats,
			defs: map[string]*component.Component{}, insts: map[string]*component.Instantiated{},
		}
		start := time.Now()
		l.run(nodes)
		l.close()
		if os.Getenv("CMLANE_TIMES") != "" {
			t.Logf("TIME %s %v", f, time.Since(start).Round(time.Millisecond))
		}
		rows = append(rows, l.rows...)
	}
	nyi := loadCMNYI(t, dir)
	tri := loadCMTriage(t)
	nyiFails, flakyFailed := judgeCMRows(t, rows, nyi, tri)
	printCMBoard(t, rows, nyi)

	var pass, unsupported, blocked int
	for _, r := range rows {
		switch r.verdict {
		case cmPass:
			pass++
		case cmUnsupported:
			unsupported++
		case cmBlocked:
			blocked++
		default:
		}
	}
	flaky := 0
	for _, m := range tri {
		if m.class == "flaky" {
			flaky++
		}
	}
	t.Logf("fails: %d mapped to filed defects (%d of %d flaky rows failed this run), %d in nyi.txt's files",
		len(rows)-pass-unsupported-blocked-nyiFails, flakyFailed, flaky, nyiFails)
	// The pass floor's slack is the flaky rows', which may pass or not on a given run (ADR 0172).
	boardBound(t, "componentLanePassFloor", pass, componentLanePassFloor, flaky, floorBound,
		"the component-model lane's passes fell")
	boardBound(t, "componentLaneUnsupportedCeiling", unsupported, componentLaneUnsupportedCeiling, 0, ceilingBound,
		"the component-model lane declines more commands than it did")
	boardBound(t, "componentLaneBlockedCeiling", blocked, componentLaneBlockedCeiling, 0, ceilingBound,
		"more of the component-model lane's commands are blocked by an earlier one")
}

// componentLanePassFloor, componentLaneUnsupportedCeiling and componentLaneBlockedCeiling are the
// component-model lane's board at the suite's pin (ADR 0172), each exact and re-based in the PR that
// moves it. The fail column has no bound: the triage map pins it row by row.
//
// The unsupported ceiling rose from 130 to 132 with grave #1887: values/transcode-memory64.wast:6 and :121 had been
// refused as invalid, a wrong answer that `nyi.txt`'s exclusion hid, and they are declined by name now.
const (
	componentLanePassFloor          = 1508
	componentLaneUnsupportedCeiling = 132
	componentLaneBlockedCeiling     = 238
)

// cmTriageRow is one row of the lane's triage map.
type cmTriageRow struct {
	head, class, issue string
}

const cmTriagePath = "testdata/component-model-triage.tsv"

// cmTriageClasses are the map's classes. `fail` and `flaky` map fails (ADR 0172). `declined` and `refused`
// map an `unsupported` command of a read directory: the first to the filed defect whose repair would answer
// it, the second to the ruling that keeps it refused (ADR 0175).
var cmTriageClasses = map[string]bool{"fail": true, "flaky": true, "declined": true, "refused": true}

// cmReadDirs are the suite directories the lane has read (ADR 0175): in each, every `unsupported` command is
// mapped, and every `blocked` one ends at a command that is. One C slice of the v0.21.0 plan added each, and
// since C6 and C8 every directory of the suite is read.
//
// NEUTER, run: drop "async", and the lane fails on each of its 122 rows, mapped in a directory nothing judges.
// (Before C6 the neuter added "validation", not yet read, which failed on its 127 unmapped declines, and at ADR
// 0175 it added "linking", which failed on 61.)
var cmReadDirs = map[string]bool{
	"values": true, "resources": true, "linking": true, "binary": true, "validation": true, "async": true,
}

// loadCMTriage reads the triage map, keyed by `file:line`.
func loadCMTriage(t *testing.T) map[string]cmTriageRow {
	t.Helper()
	b, err := os.ReadFile(cmTriagePath)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]cmTriageRow{}
	for i, ln := range strings.Split(string(b), "\n") {
		if ln == "" || strings.HasPrefix(ln, "#") {
			continue
		}
		f := strings.Split(ln, "\t")
		if len(f) != 4 || !cmTriageClasses[f[2]] {
			t.Fatalf("%s:%d: want `file:line<TAB>head<TAB>fail|flaky|declined|refused<TAB>citation`, got %q",
				cmTriagePath, i+1, ln)
		}
		// A citation is a filed issue, or, for a refusal only, the decision record that keeps it (ADR 0175),
		// which must exist.
		switch adr, isADR := strings.CutPrefix(f[3], "ADR "); {
		case strings.HasPrefix(f[3], "#"):
		case isADR && f[2] == "refused":
			if m, _ := filepath.Glob(filepath.Join("..", "..", "docs", "decisions", adr+"-*.md")); len(m) != 1 {
				t.Fatalf("%s:%d: %s cites ADR %s, which resolves to %d records", cmTriagePath, i+1, f[0], adr, len(m))
			}
		default:
			t.Fatalf("%s:%d: %s's citation %q is not `#issue`, nor `ADR NNNN` on a refused row", cmTriagePath, i+1,
				f[0], f[3])
		}
		if _, dup := out[f[0]]; dup {
			t.Fatalf("%s:%d: %s is mapped twice", cmTriagePath, i+1, f[0])
		}
		out[f[0]] = cmTriageRow{head: f[1], class: f[2], issue: f[3]}
	}
	if len(out) == 0 {
		t.Fatalf("%s maps no rows: a lane judged against an empty map agrees with nothing it fails", cmTriagePath)
	}
	return out
}

// loadCMNYI reads upstream's nyi.txt: the files it names as landing ahead of an implementation.
func loadCMNYI(t *testing.T, dir string) map[string]bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "nyi.txt"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, ln := range strings.Split(string(b), "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || strings.HasPrefix(ln, "#") {
			continue
		}
		out[strings.TrimSuffix(strings.TrimPrefix(ln, "./"), ".wast")] = true
	}
	if len(out) == 0 {
		t.Fatalf("%s/nyi.txt names no files", dir)
	}
	return out
}

// judgeCMRows holds the lane's fails against the triage map: a fail outside nyi.txt's files with no
// row fails, and so does a `fail` row whose command did not fail. It returns the fails in nyi.txt's
// files and the flaky rows that failed this run.
func judgeCMRows(t *testing.T, rows []cmRow, nyi map[string]bool, tri map[string]cmTriageRow) (nyiFails, flakyFailed int) {
	t.Helper()
	verdict := map[string]cmVerdict{}
	for _, r := range rows {
		key := fmt.Sprintf("%s:%d", r.file, r.line)
		verdict[key] = r.verdict
		if r.verdict != cmFail {
			continue
		}
		if nyi[r.file] {
			nyiFails++
			continue
		}
		m, ok := tri[key]
		if !ok {
			t.Errorf("%s %s: an unmapped fail: %s. Repair it, or file the defect and map the row in %s",
				key, r.head, r.reason, cmTriagePath)
			continue
		}
		if m.head != r.head {
			t.Errorf("%s: %s maps it as %s, but the command there is %s", key, cmTriagePath, m.head, r.head)
		}
		if m.class == "flaky" {
			flakyFailed++
		}
	}
	for key, m := range tri {
		file := key[:strings.LastIndex(key, ":")]
		if nyi[file] {
			t.Errorf("%s: %s maps a row of a file nyi.txt names, whose non-passes are upstream's exclusion", key, cmTriagePath)
			continue
		}
		v, ran := verdict[key]
		now := "absent from the suite"
		if ran {
			now = v.String()
		}
		switch {
		case m.class == "fail" && v != cmFail:
			t.Errorf("%s: a stale row: %s maps it as a fail (%s), and it is %s now. Delete the row in the PR "+
				"that moved it", key, cmTriagePath, m.issue, now)
		case (m.class == "declined" || m.class == "refused") && !cmReadDirs[cmDir(file)]:
			t.Errorf("%s: %s maps it %s, in a directory the lane has not read (cmReadDirs), where nothing judges it",
				key, cmTriagePath, m.class)
		case (m.class == "declined" || m.class == "refused") && v != cmUnsupported:
			t.Errorf("%s: a stale row: %s maps it %s (%s), and it is %s now. Delete the row in the PR that moved it",
				key, cmTriagePath, m.class, m.issue, now)
		}
	}
	judgeCMReadDirs(t, rows, nyi, tri)
	return nyiFails, flakyFailed
}

// cmDir is a suite file's directory.
func cmDir(file string) string { return strings.SplitN(file, "/", 2)[0] }

// judgeCMReadDirs holds a read directory's declines and blocks against the map (ADR 0175). Every
// `unsupported` command has a `declined` or `refused` row, and a reader decline only a `refused` one, and
// never a *"not read yet"*, which is work the slice owes. Every `blocked` command's chain of blockers ends at
// a command with a row, or one in nyi.txt's files.
//
// NEUTER, run: delete a values/ row, and the lane fails on it as an unmapped decline; map a passing values/
// command `declined`, and it fails as a stale row.
func judgeCMReadDirs(t *testing.T, rows []cmRow, nyi map[string]bool, tri map[string]cmTriageRow) {
	t.Helper()
	byKey := map[string]cmRow{}
	for _, r := range rows {
		byKey[fmt.Sprintf("%s:%d", r.file, r.line)] = r
	}
	type tally struct{ declined, refused, blocked int }
	per := map[string]*tally{}
	for _, r := range rows {
		d := cmDir(r.file)
		if !cmReadDirs[d] || nyi[r.file] {
			continue
		}
		if per[d] == nil {
			per[d] = &tally{}
		}
		key := fmt.Sprintf("%s:%d", r.file, r.line)
		switch r.verdict {
		case cmUnsupported:
			m, ok := tri[key]
			switch {
			case strings.HasPrefix(r.reason, "reader: ") && strings.HasSuffix(r.reason, " not read yet"):
				t.Errorf("%s %s: %s, in a read directory: reading it is the slice's work, not a row", key, r.head, r.reason)
			case !ok || (m.class != "declined" && m.class != "refused"):
				t.Errorf("%s %s: an unmapped decline in read directory %s: %s. Map it `declined` to the filed "+
					"defect that would answer it, or `refused` to the ruling that keeps it, in %s",
					key, r.head, d, r.reason, cmTriagePath)
			case m.head != r.head:
				t.Errorf("%s: %s maps it as %s, but the command there is %s", key, cmTriagePath, m.head, r.head)
			case strings.HasPrefix(r.reason, "reader: ") && m.class != "refused":
				t.Errorf("%s: %s maps a reader decline %s; a reader decline is mapped `refused` or not at all",
					key, cmTriagePath, m.class)
			case m.class == "declined":
				per[d].declined++
			default:
				per[d].refused++
			}
		case cmBlocked:
			root, ok := cmBlockRoot(byKey, r)
			_, mapped := tri[root]
			switch {
			case !ok:
				t.Errorf("%s %s: blocked by a command the lane cannot find (%s)", key, r.head, r.reason)
			case !mapped:
				t.Errorf("%s %s: blocked by %s, which has no row in %s", key, r.head, root, cmTriagePath)
			default:
				per[d].blocked++
			}
		default:
		}
	}
	var ds []string
	for d := range per {
		ds = append(ds, d)
	}
	sort.Strings(ds)
	for _, d := range ds {
		t.Logf("read directory %s: %d declined, %d refused, and %d blocked by a mapped command",
			d, per[d].declined, per[d].refused, per[d].blocked)
	}
}

// cmBlockRoot follows a blocked row's `line N` attributions to the first command that is not blocked, and
// returns its key. A chain is within one file, and each link points at an earlier line, so it ends.
func cmBlockRoot(byKey map[string]cmRow, r cmRow) (string, bool) {
	for r.verdict == cmBlocked {
		rest, ok := strings.CutPrefix(r.reason, "line ")
		if !ok {
			return "", false
		}
		num, _, _ := strings.Cut(rest, ":")
		n, err := strconv.Atoi(num)
		if err != nil || n >= r.line {
			return "", false
		}
		next, ok := byKey[fmt.Sprintf("%s:%d", r.file, n)]
		if !ok {
			return "", false
		}
		r = next
	}
	return fmt.Sprintf("%s:%d", r.file, r.line), true
}

// componentSuiteFiles reads the pin's population.
func componentSuiteFiles(t *testing.T) int {
	t.Helper()
	pin, err := os.ReadFile(filepath.Join("..", "..", testenv.ComponentModelPinScript))
	if err != nil {
		t.Fatal(err)
	}
	m := reComponentFiles.FindSubmatch(pin)
	if m == nil {
		t.Fatalf("%s declares no files=", testenv.ComponentModelPinScript)
	}
	n, err := strconv.Atoi(string(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// printCMBoard prints the board by head and by directory. A fail in a file nyi.txt names is its own
// column, upstream's exclusion, so the fail column is the mapped defects alone.
func printCMBoard(t *testing.T, rows []cmRow, nyi map[string]bool) {
	t.Helper()
	const nyiCol = 4
	type cell [5]int
	byHead := map[string]*cell{}
	byDir := map[string]*cell{}
	reasons := map[string]int{}
	var total cell
	msgChecked, msgAgree := 0, 0
	for _, r := range rows {
		if byHead[r.head] == nil {
			byHead[r.head] = &cell{}
		}
		d := strings.SplitN(r.file, "/", 2)[0]
		if byDir[d] == nil {
			byDir[d] = &cell{}
		}
		col := int(r.verdict)
		if r.verdict == cmFail && nyi[r.file] {
			col = nyiCol
		}
		byHead[r.head][col]++
		byDir[d][col]++
		total[col]++
		if r.verdict == cmUnsupported {
			reasons[r.reason]++
		}
		if r.msgChecked {
			msgChecked++
			if r.msgAgrees {
				msgAgree++
			}
		}
	}
	line := func(k string, c *cell) {
		t.Logf("  %-22s pass %4d  fail %4d  unsupported %4d  blocked %4d  nyi-fail %3d",
			k, c[cmPass], c[cmFail], c[cmUnsupported], c[cmBlocked], c[nyiCol])
	}
	keys := func(m map[string]*cell) []string {
		var ks []string
		for k := range m {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		return ks
	}
	t.Logf("component-model suite, by head:")
	for _, k := range keys(byHead) {
		line(k, byHead[k])
	}
	t.Logf("by directory:")
	for _, k := range keys(byDir) {
		line(k, byDir[k])
	}
	line("total", &total)
	t.Logf("messages: %d of %d checked agree", msgAgree, msgChecked)
	var rs []string
	for r, n := range reasons {
		rs = append(rs, fmt.Sprintf("%4d %s", n, r))
	}
	sort.Strings(rs)
	t.Logf("unsupported, by reason:\n\t%s", strings.Join(rs, "\n\t"))
	if os.Getenv("CMLANE_FAILS") != "" {
		for _, r := range rows {
			if r.verdict == cmFail || os.Getenv("CMLANE_FAILS") == "all" {
				t.Logf("%s %s:%d %s: %s", strings.ToUpper(r.verdict.String()), r.file, r.line, r.head, r.reason)
			}
		}
	}
}

// valueOperands turns a value form into its head and operands: a list `(u32.const 1)` gives its
// elements, and a field's value, written bare after the name, is the field's tail.
func cmValueHead(v []node) (string, []node, error) {
	if len(v) == 0 || v[0].isList() || v[0].isS {
		return "", nil, fmt.Errorf("value form %v", v)
	}
	return v[0].atom, v[1:], nil
}

// fieldValue is a `(field "name" value…)`'s name and value tokens.
func fieldValue(f node) (string, []node, error) {
	if f.head() != "field" || len(f.list) < 3 || !f.list[1].isS {
		return "", nil, fmt.Errorf("field form")
	}
	return string(f.list[1].str), f.list[2:], nil
}

// payloadValue is a value written as one parenthesized operand, or bare.
func payloadValue(ops []node) []node {
	if len(ops) == 1 && ops[0].isList() {
		return ops[0].list
	}
	return ops
}

func parseCMInt(s string, bits int, signed bool) (uint64, error) {
	s = strings.ReplaceAll(s, "_", "")
	neg := strings.HasPrefix(s, "-")
	body := strings.TrimPrefix(strings.TrimPrefix(s, "-"), "+")
	u, err := strconv.ParseUint(body, 0, 64)
	if err != nil {
		return 0, err
	}
	if neg {
		u = -u
	}
	if bits < 64 {
		mask := uint64(1)<<bits - 1
		u &= mask
		if signed && u&(1<<(bits-1)) != 0 {
			u |= ^mask
		}
	}
	return u, nil
}

func parseCMFloat(s string, bits int) (uint64, error) {
	s = strings.ReplaceAll(s, "_", "")
	if strings.Contains(s, "nan") {
		if bits == 32 {
			return 0x7fc00000, nil
		}
		return 0x7ff8000000000000, nil
	}
	f, err := strconv.ParseFloat(s, bits)
	if err != nil {
		return 0, err
	}
	if bits == 32 {
		return uint64(math.Float32bits(float32(f))), nil
	}
	return math.Float64bits(f), nil
}

var cmIntKinds = map[canon.Kind]struct {
	name   string
	bits   int
	signed bool
}{
	canon.KindU8: {"u8", 8, false}, canon.KindU16: {"u16", 16, false}, canon.KindU32: {"u32", 32, false},
	canon.KindU64: {"u64", 64, false}, canon.KindS8: {"s8", 8, true}, canon.KindS16: {"s16", 16, true},
	canon.KindS32: {"s32", 32, true}, canon.KindS64: {"s64", 64, true},
}

// buildCMValue builds a value of type t from its written form.
func buildCMValue(t canon.Type, v []node) (canon.Value, error) {
	head, ops, err := cmValueHead(v)
	if err != nil {
		return canon.Value{}, err
	}
	str := func(i int) (string, error) {
		if i >= len(ops) || !ops[i].isS {
			return "", fmt.Errorf("%s wants a string", head)
		}
		return string(ops[i].str), nil
	}
	atom := func(i int) (string, error) {
		if i >= len(ops) || ops[i].isList() || ops[i].isS {
			return "", fmt.Errorf("%s wants an atom", head)
		}
		return ops[i].atom, nil
	}
	if k, ok := cmIntKinds[t.Kind]; ok {
		if head != k.name+".const" {
			return canon.Value{}, fmt.Errorf("%s for a %s", head, k.name)
		}
		a, err := atom(0)
		if err != nil {
			return canon.Value{}, err
		}
		u, err := parseCMInt(a, k.bits, k.signed)
		if err != nil {
			return canon.Value{}, err
		}
		return canon.LiftFlatScalar(t, u)
	}
	switch t.Kind {
	case canon.KindBool:
		a, err := atom(0)
		if err != nil || head != "bool.const" {
			return canon.Value{}, fmt.Errorf("%s for a bool", head)
		}
		return canon.Bool(a == "true"), nil
	case canon.KindF32, canon.KindF64:
		bits := 32
		if t.Kind == canon.KindF64 {
			bits = 64
		}
		a, err := atom(0)
		if err != nil || head != fmt.Sprintf("f%d.const", bits) {
			return canon.Value{}, fmt.Errorf("%s for an f%d", head, bits)
		}
		u, err := parseCMFloat(a, bits)
		if err != nil {
			return canon.Value{}, err
		}
		return canon.LiftFlatScalar(t, u)
	case canon.KindChar:
		s, err := str(0)
		if err != nil {
			return canon.Value{}, err
		}
		r := []rune(s)
		if len(r) != 1 {
			return canon.Value{}, fmt.Errorf("char.const %q is not one character", s)
		}
		return canon.Char(r[0])
	case canon.KindString:
		s, err := str(0)
		if err != nil {
			return canon.Value{}, err
		}
		return canon.Str(s), nil
	case canon.KindList:
		var elems []canon.Value
		for _, o := range ops {
			e, err := buildCMValue(*t.Elem, o.list)
			if err != nil {
				return canon.Value{}, err
			}
			elems = append(elems, e)
		}
		return canon.List(*t.Elem, elems...)
	case canon.KindRecord:
		fields := map[string]canon.Value{}
		if head == "tuple.const" {
			if len(ops) != len(t.Fields) {
				return canon.Value{}, fmt.Errorf("tuple of %d for %d fields", len(ops), len(t.Fields))
			}
			for i, o := range ops {
				e, err := buildCMValue(t.Fields[i].Type, o.list)
				if err != nil {
					return canon.Value{}, err
				}
				fields[t.Fields[i].Name] = e
			}
			return canon.Record(t, fields)
		}
		for _, o := range ops {
			name, fv, err := fieldValue(o)
			if err != nil {
				return canon.Value{}, err
			}
			var ft *canon.Type
			for i := range t.Fields {
				if t.Fields[i].Name == name {
					ft = &t.Fields[i].Type
				}
			}
			if ft == nil {
				return canon.Value{}, fmt.Errorf("record has no field %q", name)
			}
			e, err := buildCMValue(*ft, payloadValue(fv))
			if err != nil {
				return canon.Value{}, err
			}
			fields[name] = e
		}
		return canon.Record(t, fields)
	case canon.KindVariant:
		var name string
		var rest []node
		switch head {
		case "variant.const":
			s, err := str(0)
			if err != nil {
				return canon.Value{}, err
			}
			name, rest = s, ops[1:]
		case "result.ok":
			name, rest = "ok", ops
		case "result.err":
			name, rest = "error", ops
		default:
			return canon.Value{}, fmt.Errorf("%s for a variant", head)
		}
		for _, c := range t.Cases {
			if c.Name != name {
				continue
			}
			if c.Type == nil {
				return canon.Variant(t, name, nil)
			}
			p, err := buildCMValue(*c.Type, payloadValue(rest))
			if err != nil {
				return canon.Value{}, err
			}
			return canon.Variant(t, name, &p)
		}
		return canon.Value{}, fmt.Errorf("variant has no case %q", name)
	case canon.KindEnum:
		s, err := str(0)
		if err != nil {
			return canon.Value{}, err
		}
		return canon.Enum(t, s)
	case canon.KindOption:
		if head == "option.none" {
			return canon.None(t)
		}
		p, err := buildCMValue(*t.Elem, payloadValue(ops))
		if err != nil {
			return canon.Value{}, err
		}
		return canon.Some(t, p)
	case canon.KindFlags:
		var set []string
		for i := range ops {
			s, err := str(i)
			if err != nil {
				return canon.Value{}, err
			}
			set = append(set, s)
		}
		return canon.Flags(t, set...)
	default:
		// The integers are read above; a handle, a future or a stream has no written form here.
		return canon.Value{}, fmt.Errorf("a %s argument", t.Kind)
	}
}

// renderWantCM renders a written value in the lane's comparison form.
func renderWantCM(v []node) (string, error) {
	head, ops, err := cmValueHead(v)
	if err != nil {
		return "", err
	}
	strs := func() ([]string, error) {
		var out []string
		for _, o := range ops {
			if !o.isS {
				return nil, fmt.Errorf("%s wants strings", head)
			}
			out = append(out, string(o.str))
		}
		return out, nil
	}
	for _, k := range cmIntKinds {
		if head == k.name+".const" {
			if len(ops) != 1 {
				return "", fmt.Errorf("%s arity", head)
			}
			u, err := parseCMInt(ops[0].atom, k.bits, k.signed)
			if err != nil {
				return "", err
			}
			return renderCMInt(k.name, k.signed, u), nil
		}
	}
	switch head {
	case "bool.const":
		return "bool " + ops[0].atom, nil
	case "f32.const", "f64.const":
		bits := 32
		if head == "f64.const" {
			bits = 64
		}
		u, err := parseCMFloat(ops[0].atom, bits)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("f%d %#x", bits, u), nil
	case "char.const":
		s, err := strs()
		if err != nil || len(s) != 1 {
			return "", fmt.Errorf("char.const")
		}
		return fmt.Sprintf("char %q", s[0]), nil
	case "str.const":
		s, err := strs()
		if err != nil || len(s) != 1 {
			return "", fmt.Errorf("str.const")
		}
		return strconv.Quote(s[0]), nil
	case "list.const", "tuple.const":
		var parts []string
		for _, o := range ops {
			p, err := renderWantCM(o.list)
			if err != nil {
				return "", err
			}
			parts = append(parts, p)
		}
		if head == "tuple.const" {
			return "tuple(" + strings.Join(parts, ", ") + ")", nil
		}
		return "list[" + strings.Join(parts, ", ") + "]", nil
	case "record.const":
		var parts []string
		for _, o := range ops {
			name, fv, err := fieldValue(o)
			if err != nil {
				return "", err
			}
			p, err := renderWantCM(payloadValue(fv))
			if err != nil {
				return "", err
			}
			parts = append(parts, name+": "+p)
		}
		return "record{" + strings.Join(parts, ", ") + "}", nil
	case "variant.const", "result.ok", "result.err":
		var name string
		rest := ops
		switch head {
		case "variant.const":
			if len(ops) == 0 || !ops[0].isS {
				return "", fmt.Errorf("variant.const")
			}
			name, rest = string(ops[0].str), ops[1:]
		case "result.ok":
			name = "ok"
		default:
			name = "error"
		}
		if len(rest) == 0 {
			return "variant " + name, nil
		}
		p, err := renderWantCM(payloadValue(rest))
		if err != nil {
			return "", err
		}
		return "variant " + name + "(" + p + ")", nil
	case "enum.const":
		s, err := strs()
		if err != nil || len(s) != 1 {
			return "", fmt.Errorf("enum.const")
		}
		return "enum " + s[0], nil
	case "option.none":
		return "none", nil
	case "option.some":
		p, err := renderWantCM(payloadValue(ops))
		if err != nil {
			return "", err
		}
		return "some(" + p + ")", nil
	case "flags.const":
		s, err := strs()
		if err != nil {
			return "", err
		}
		sort.Strings(s)
		return "flags{" + strings.Join(s, ", ") + "}", nil
	}
	return "", fmt.Errorf("value form %s", head)
}

func renderCMInt(name string, signed bool, u uint64) string {
	if signed {
		return fmt.Sprintf("%s %d", name, int64(u))
	}
	return fmt.Sprintf("%s %d", name, u)
}

// renderGotCM renders a lifted value in the comparison form renderWantCM writes.
func renderGotCM(v canon.Value) string {
	if k, ok := cmIntKinds[v.Type.Kind]; ok {
		u, _ := v.Scalar()
		return renderCMInt(k.name, k.signed, u)
	}
	switch v.Type.Kind {
	case canon.KindBool:
		u, _ := v.Scalar()
		return "bool " + strconv.FormatBool(u != 0)
	case canon.KindF32:
		u, _ := v.Scalar()
		return fmt.Sprintf("f32 %#x", u)
	case canon.KindF64:
		u, _ := v.Scalar()
		return fmt.Sprintf("f64 %#x", u)
	case canon.KindChar:
		u, _ := v.Scalar()
		return fmt.Sprintf("char %q", string(rune(u)))
	case canon.KindString:
		s, _ := v.Str()
		return strconv.Quote(s)
	case canon.KindList:
		es, _ := v.List()
		parts := make([]string, len(es))
		for i, e := range es {
			parts[i] = renderGotCM(e)
		}
		return "list[" + strings.Join(parts, ", ") + "]"
	case canon.KindRecord:
		fs, _ := v.Record()
		tuple := true
		for i, f := range v.Type.Fields {
			if f.Name != strconv.Itoa(i) {
				tuple = false
			}
		}
		parts := make([]string, len(fs))
		for i, f := range fs {
			if tuple {
				parts[i] = renderGotCM(f)
			} else {
				parts[i] = v.Type.Fields[i].Name + ": " + renderGotCM(f)
			}
		}
		if tuple {
			return "tuple(" + strings.Join(parts, ", ") + ")"
		}
		return "record{" + strings.Join(parts, ", ") + "}"
	case canon.KindVariant:
		name, p, _ := v.Case()
		if p == nil {
			return "variant " + name
		}
		return "variant " + name + "(" + renderGotCM(*p) + ")"
	case canon.KindEnum:
		s, _ := v.EnumLabel()
		return "enum " + s
	case canon.KindOption:
		p, some, _ := v.Option()
		if !some {
			return "none"
		}
		return "some(" + renderGotCM(p) + ")"
	case canon.KindFlags:
		s, _ := v.FlagSet()
		s = append([]string(nil), s...)
		sort.Strings(s)
		return "flags{" + strings.Join(s, ", ") + "}"
	default:
		// The integers are rendered above; any other kind renders as its type, which no written
		// value equals, so a result of that kind fails visibly rather than matching.
		return "<" + v.Type.String() + ">"
	}
}
