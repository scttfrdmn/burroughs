package testenv_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

// licensed is the inventory of every skip site in the tree, with the license each
// one claims. Keyed by "package/file.go:funcname".
//
// This exists because BURROUGHS_NO_SKIP=1 only revokes the licenses of skips that
// route through testenv. A t.Skip written tomorrow, calling t.Skip directly, would
// be invisible to the flag and to CI — the grave (#29) again, one layer up: the
// mechanism that forbids skips would itself have a precondition nobody asserts,
// namely that all skips go through it.
//
// So this test reads the AST rather than trusting the convention. Adding a skip
// means adding a line here, and adding a line here means writing down why the test
// may decline to answer. A license nobody had to state is a license nobody reviewed.
// Callers like internal/spec's requireSuite delegate here and so are not sites
// themselves.
//
// Every entry is in this one file, which is the point: routing all skips through
// testenv is what makes a single env var able to revoke them all. The inventory
// grows one line per *question*, not one per test — a second corpus (the reference
// interpreter, decision 0007) meant a second door, not a second convention.
//
// **Four doors, and a fifth that was written and withdrawn.** A control pre-registered
// against code not yet written wants to skip until its subject exists, and the obvious
// door for it — condition "the subject is absent", revoked by the subject answering rather
// than by the flag — was drafted here and rejected by CI's *no test declined to answer*
// step, which greps the output channel for SKIP lines under the flag and fails on any of
// them. The rejection was right twice over: it is the ruling this file's policy already
// implies, and the control turned out to have something to assert today after all (the
// accept direction, at the lexer). Recorded because the near-miss is the lesson: **a
// pre-registered control that wants a skip has usually not found the layer where its
// property is already checkable.** Look for that layer before asking for a license.
//
// **A fifth door that the flag cannot revoke — and why it is not the withdrawn one.** The
// paragraph above turned down a skip whose condition BURROUGHS_NO_SKIP=1 could not reach;
// decision 0075's reservation ladder has that same shape and is licensed anyway, on a
// distinction the withdrawn door could not claim. A test declines a question CI asks: `go
// test ./...` runs it, so its skip is a hole in the board and closing that hole is the flag's
// whole job. A benchmark is asked nothing — **no workflow in this tree passes `-bench`** —
// so there is no verdict for the flag to compel, and the harness's skip refuses an
// *invitation* rather than a question. What stops that from being a standing hole is the
// outside check that already backs the flag: the first time a workflow does pass `-bench`,
// the SKIP line lands in the output channel and CI's `no test declined to answer` step fails
// on it. The exemption expires by itself the moment its premise stops holding, which is the
// property the withdrawn door lacked. Its cost is stated too: the convention this file's
// header rests on — every skip routed through testenv — now has one member outside it.
var licensed = map[string]string{
	"internal/testenv/testenv.go:RequireSuite": "local dev on a clone without `make spec-tests`, revoked by BURROUGHS_NO_SKIP=1",
	// The 0007 authority is a separate corpus from the suite with a separate fetch
	// (`make spec-ref`), so it needs its own door rather than a widened RequireSuite:
	// the two absences have different remedies, and a message naming the wrong one
	// sends a reader to the wrong make target. Belt and suspenders, as with the
	// suite: `make opcode-drift` refuses to run at all without the reference, so
	// this license only ever fires under a bare `go test ./...`.
	"internal/testenv/testenv.go:RequireSpecRef": "local dev on a clone without `make spec-ref`, revoked by BURROUGHS_NO_SKIP=1",
	// The gate mapping's citations (decision 0008) point at proposal *documents*, not
	// at decode.ml, so they are a third input under the same fetch as the second. A
	// third door rather than a widened RequireSpecRef for the reason above — the size
	// floor and the diagnosis differ, and RequireSpecRef's message would send a reader
	// looking for a truncated decode.ml when a proposal overview is what is missing.
	//
	// Worth noting how this line came to exist: the citation check was first written with
	// a bare t.Skipf, and TestEverySkipSiteIsLicensed failed the build — the mechanism
	// catching an unlicensed skip written by the author who knows the rule. That is the
	// case for reading the AST instead of trusting the convention.
	"internal/testenv/testenv.go:RequireProposalDoc": "local dev on a clone without `make spec-ref`, revoked by BURROUGHS_NO_SKIP=1",
	// A fourth door, and the *same* corpus as the first — which is the one case the
	// "one line per corpus" note above did not anticipate. The unit that earns a door
	// is really the *question*: RequireSuite asserts a count over 257 files, and a
	// citation check against one named vector needs that file to exist, which a full
	// corpus with one file missing satisfies and a 249-file corpus does not. Two
	// questions, two floors, two diagnoses.
	//
	// Its arrival repeated RequireProposalDoc's: the skip was first written inline in
	// keywordgen's citation check and TestEverySkipSiteIsLicensed failed the build.
	// Twice now the mechanism has caught an author who knew the rule.
	"internal/testenv/testenv.go:RequireSuiteFile": "local dev on a clone without `make spec-tests`, revoked by BURROUGHS_NO_SKIP=1",
	// A door for a corpus that sits inside the suite's checkout and is written by a different
	// fetch (#1518): RequireProposal decides "not vendored" from the suite's count, which says
	// nothing about a directory `make stack-switching-ref` copies in. Its own question, its own
	// remedy, so its own line.
	"internal/testenv/testenv.go:RequireFetchedProposal": "local dev on a clone without the owning pin's fetch (`make stack-switching-ref`), revoked by BURROUGHS_NO_SKIP=1",
	// The WASI 0.3 suite's door (ADR 0169): a second corpus kind, a second door, one question.
	"internal/testenv/testenv.go:RequireWASITestsuite":       "local dev on a clone without `make wasi-tests`, revoked by BURROUGHS_NO_SKIP=1",
	"internal/testenv/testenv.go:RequireComponentModelSuite": "local dev on a clone without `make cm-tests`, revoked by BURROUGHS_NO_SKIP=1",
	// The fifth door (see the header): the first entry that is not an absent-corpus
	// precondition, and the first that does not route through testenv. Two conditions under one
	// key, because the inventory is keyed by *function* and both guards live in
	// `BenchmarkTableReservationLadder` — the invitation is absent (nobody asked for a harness
	// that allocates 420 MB at its top rung), or the framework tried to iterate a body that
	// measures its own five repetitions. Losing the two-condition resolution is the price of the
	// key, so both are written out here rather than left to the reader's grep.
	"internal/interp/tabladder_test.go:BenchmarkTableReservationLadder": "decision 0075's reservation ladder runs by invitation — BURROUGHS_TABLE_LADDER plus -benchtime=1x — and no workflow passes -bench, so the flag has no question to un-decline; CI's `no test declined to answer` step is what catches it if one ever does",
	// The sixth door is the fifth one's twin, and the entry is separate rather than shared
	// because the *reason* is not the same reason. The table ladder declines because its top
	// rung allocates 420 MB of `ref`; this one declines because its top rung reserves 4 GiB of
	// address space — one is a heap that has to be found, the other is a mapping the kernel
	// hands out for free and a `make bench` sweep would take ten of. A shared entry would have
	// had to describe both in one sentence and would have described neither.
	//
	// It also carries a limitation the fifth does not: arm C needs `/proc/self/status`, so on
	// the dev box the harness runs and reports one arm as **not taken** rather than skipping.
	// That is deliberate — a skip would put the gap in this file, where it would read as
	// licensed, instead of in the printed table where the ADR's reader will see it.
	"internal/interp/memladder_test.go:BenchmarkMemoryReservationLadder": "decision 0076's reservation ladder runs by invitation — BURROUGHS_MEM_LADDER plus -benchtime=1x — because its top rung reserves 4 GiB of address space per rep and its result is five printed tables rather than an ns/op; no workflow passes -bench, so the flag has no question to un-decline",
	// The seventh door: ADR 0080's wasi runner test compiles a Go guest to GOOS=wasip1, which needs
	// a Go toolchain whose wasip1 target is present. CI has it (the target ships with Go >= 1.21), so
	// the guest is built and run rather than skipped; the skip only fires on a dev machine without the
	// target. A present toolchain that *fails* to build is a `t.Fatalf`, not this skip — a build
	// failure is a regression, not an absent input.
	"internal/wasi/runner_test.go:buildGuest": "local dev without a wasip1-capable Go toolchain; CI builds the guest so this never fires there, and a present-but-failing toolchain is fatal rather than skipped",
	// The eighth and ninth doors: decision 0081's public WASI path is covered from two more sites —
	// the public differential test (root package) and the CLI's end-to-end test — and both build the
	// same shared wasip1 guest. Same reason as the seventh door, three call sites because the AST
	// scanner keys by function and the guest-build lives in each package's test; a present-but-failing
	// toolchain is fatal at each, not skipped.
	"wasi_test.go:buildWASIGuest":               "local dev without a wasip1-capable Go toolchain; CI builds the guest so this never fires there (decision 0081, public differential test)",
	"cmd/burroughs/wasi_test.go:buildGuestFile": "local dev without a wasip1-capable Go toolchain; CI builds the guest so this never fires there (decision 0081, `burroughs run` end-to-end test)",
	// The tenth door: the oracle is pinned for darwin and linux only, the platforms the readings are taken on,
	// so a platform with no sums row (Windows) has no archive to tamper with. ci.yml's jobs are all darwin or
	// linux, so the skip never fires under its `no test declined to answer` step.
	"internal/testenv/oraclefetch_test.go:TestOracleFetchRefusesATamperedArchive": "a platform with no row in scripts/oracle-wasmtime.sha256 (Windows): oracle-fetch.sh refuses it by name, so there is no archive to tamper with; every ci.yml job is darwin or linux, where the witness runs",
}

// skipCalls are the testing.TB methods that end a test without a verdict.
//
// SkipNow and Skipf are here alongside Skip because the class is "declines to
// answer", not "calls a function named Skip" — matching on the convenient name
// would leave two doors open. t.Fatal is deliberately absent: a Fatal is a verdict.
var skipCalls = map[string]bool{"Skip": true, "Skipf": true, "SkipNow": true}

func TestEverySkipSiteIsLicensed(t *testing.T) {
	root := "../.."

	found := map[string]string{} // site -> file:line, for the error message
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipWalkDir(d) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}

		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}

		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)

		// Walk with the enclosing function tracked, so a site is named by the
		// function that can decline rather than by a line number that moves
		// every time something above it is edited.
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || !skipCalls[sel.Sel.Name] {
					return true
				}
				// Receiver must plausibly be a testing.TB. Matching on the name
				// is enough here and deliberately over-broad: a false positive
				// costs one inventory line, a false negative costs the control.
				recv, ok := sel.X.(*ast.Ident)
				if !ok || (recv.Name != "t" && recv.Name != "f" && recv.Name != "b" && recv.Name != "tb") {
					return true
				}
				site := rel + ":" + fn.Name.Name
				found[site] = fset.Position(call.Pos()).String()
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}

	for site, pos := range found {
		if _, ok := licensed[site]; !ok {
			// Note what this message does *not* offer: a way to add a skip whose condition
			// the flag cannot revoke. That was drafted (see the header) and withdrawn,
			// because CI's no-SKIP step forbids it and because the control that wanted it
			// had a checkable property at a lower layer. The advice stays as it was.
			t.Errorf("unlicensed skip at %s (%s)\n\t"+
				"a skip is not a verdict: a test that declines to answer must say why it is allowed to.\n\t"+
				"Add %q to licensed in internal/testenv/inventory_test.go with its reason, and make sure\n\t"+
				"BURROUGHS_NO_SKIP=1 revokes it — otherwise CI will pass by not asking.", pos, site, site)
		}
	}

	// Both directions, per the TestEveryFixtureFileIsChecked lesson: a stale
	// inventory entry makes the list look more thorough than the tree is, and it
	// is also how a license outlives the code that needed it.
	for site := range licensed {
		if _, ok := found[site]; !ok {
			t.Errorf("licensed skip %q no longer exists: remove it from the inventory", site)
		}
	}

	// Conditioned on Failed(): an unconditional "all licensed" printed beside a
	// failure is a dishonest board in miniature, and the log line is the thing a
	// reviewer skims.
	if !t.Failed() {
		t.Logf("%d skip sites, all licensed", len(found))
	}
}

// gatedFuzzTargets is where each fuzz target is *run under a budget* — the Makefile's
// `fuzz` recipe and the CI `fuzz-smoke` job — with the reason for its budget size.
//
// The sibling of licensed above, and it exists because the same defect was found in the
// same tree: a fuzz target is only equipment if something runs it. FuzzConstExprProgress
// was written with the instruction grammar (#43/#39), landed with eleven seeds and a
// fourteen-sentinel allowed-error list, and was gated in **neither** the Makefile nor
// either workflow. It ran only under `go test` as an ordinary seed-corpus test, so its
// exploration half — the part that finds what no seed reaches — had never once executed.
//
// Three enumerations of the same set (Makefile, ci.yml, nightly.yml) and no control over
// any of them, which is *derive the domain, never enumerate it* broken three times over.
// This test derives the domain from the tree and requires each member to be gated
// somewhere, so writing a target without budgeting it is a build failure rather than a
// target that quietly never runs.
//
// The values are not budgets — a size lives in the Makefile and the workflow, and copying
// it here would be a fourth place to drift. They are *reasons*, which is the part a
// reviewer needs and the part no recipe can hold.
var gatedFuzzTargets = map[string]string{
	"FuzzDecodeModule":      "the whole-module entry point; the largest budget (3M in CI) because every other target is a subset of its surface",
	"FuzzULEB":              "the LEB readers, where the malformed taxonomy is width-parameterized; 2:1 smaller than the module target",
	"FuzzWastLexer":         "the harness's own parser — a lexer bug is a corpus bug, so it is budgeted like a decoder",
	"FuzzParseNodeProgress": "the zero-progress property (grave #18), which needs mutation rather than seeds to falsify",
	"FuzzConstExprProgress": "the instruction grammar's progress property, now over a recursive grammar (block -> instr -> structural -> block); the recursion is what makes a hang plausible rather than theoretical",
	"FuzzLexerProgress":     "the wat lexer's arm-length invariant; sized by its own measured throughput (~9x the per-execution cost of the wast lexer, from large seeds and a full arm sweep per position) rather than by the 2:1 convention, because a ratio inherited from a cheaper target buys duration it cannot pay for",
}

// TestEveryFuzzTargetIsGated reads the tree for `func FuzzX(f *testing.F)` and requires
// every one to appear in gatedFuzzTargets, in the Makefile's fuzz recipe, and in the CI
// smoke job.
//
// Both directions, as with licensed: a stale entry claims coverage that has moved. And the
// three run-sites are checked *separately* rather than as one "is it gated anywhere",
// because they answer different questions — `make fuzz` is the local mirror, `fuzz-smoke`
// is the per-PR gate, and a target in one but not the other is exactly the surprise the
// Makefile exists to prevent (decision 0005).
func TestEveryFuzzTargetIsGated(t *testing.T) {
	root := "../.."

	found := map[string]string{} // target -> position
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipWalkDir(d) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Fuzz") {
				continue
			}
			// Signature check rather than name check: `func FuzzyMatch(s string)` is not
			// a fuzz target, and Go's own rule is the parameter type. Matching on the
			// name alone would put a helper in the inventory and send a reader looking
			// for a budget that should not exist.
			if fn.Type.Params == nil || len(fn.Type.Params.List) != 1 {
				continue
			}
			star, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
			if !ok {
				continue
			}
			sel, ok := star.X.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "F" {
				continue
			}
			found[fn.Name.Name] = fset.Position(fn.Pos()).String()
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}

	// The vacuity check: an empty walk agrees with an empty inventory, and a moved file
	// or a changed signature convention produces exactly that. A floor rather than a
	// non-nil check, because the failure this guards is "found nothing", not "found nil".
	if len(found) < 4 {
		t.Fatalf("found only %d fuzz targets in the tree; the walk is not finding them, so every "+
			"assertion below is comparing two nearly-empty sets and agreeing", len(found))
	}

	sites := map[string]string{
		"Makefile":                      readFile(t, filepath.Join(root, "Makefile")),
		".github/workflows/ci.yml":      readFile(t, filepath.Join(root, ".github/workflows/ci.yml")),
		".github/workflows/nightly.yml": readFile(t, filepath.Join(root, ".github/workflows/nightly.yml")),
	}

	for target, pos := range found {
		if _, ok := gatedFuzzTargets[target]; !ok {
			t.Errorf("%s has no entry in gatedFuzzTargets (%s)\n\t"+
				"a fuzz target nothing runs under a budget is not equipment — it is a file. Add it to\n\t"+
				"the inventory with the reason for its budget size, and to the Makefile and both workflows.",
				target, pos)
		}
		for name, body := range sites {
			if !strings.Contains(body, target) {
				t.Errorf("%s is not run in %s (%s)\n\t"+
					"defined but never budgeted: its exploration half never executes, so it has tested a\n\t"+
					"corpus rather than a grammar. This is how FuzzConstExprProgress shipped ungated.",
					target, name, pos)
			}
		}
	}

	for target := range gatedFuzzTargets {
		if _, ok := found[target]; !ok {
			t.Errorf("gatedFuzzTargets lists %q, which no longer exists in the tree; remove the entry "+
				"and its budget lines", target)
		}
	}

	if !t.Failed() {
		t.Logf("%d fuzz targets, all budgeted in the Makefile and both workflows", len(found))
	}
}

// readFile is a Fatal-on-error read: a missing Makefile or workflow means the control
// cannot answer, and answering anyway would be a comparison against an empty string —
// which every Contains check below would fail loudly rather than silently, but the
// diagnosis would name the wrong thing.
func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v — the control's own input is missing", path, err)
	}
	return string(b)
}

// rePinnedRev is the shape a *pinned corpus* declares itself in: a fetch script with a
// 40-hex revision on its own line. The same shape `internal/gen.rePin` reads, and named
// here rather than imported because this control's subject is the script's existence
// rather than its value.
var rePinnedRev = regexp.MustCompile(`(?m)^rev="[0-9a-f]{40}"`)

// reMakeTarget matches a Makefile target line. Recipe lines are excluded by the caller
// (they begin with a tab), so `^name:` at column zero is a target and nothing else in
// this file is: variable assignments are upper-case, `.PHONY` begins with a dot.
var reMakeTarget = regexp.MustCompile(`^([a-z][a-z0-9-]*):`)

// reWorkflowJob matches a job header inside a workflow's `jobs:` block. Applied only to
// the slice after the `jobs:` line, because `on:`'s `push:`/`pull_request:` and
// `defaults:`' `run:` have the same indentation and would otherwise read as jobs.
var reWorkflowJob = regexp.MustCompile(`^  ([A-Za-z][A-Za-z0-9_-]*):[[:space:]]*$`)

// TestEveryPinnedCorpusIsFetchedByEveryUnitTestJob requires every pinned corpus in the
// tree to be fetched by every CI job that runs unit tests.
//
// # The defect it was written for
//
// The threads reference pin (ADR 0007's 2026-08-28 amendment) landed with its script, its
// Makefile target, its floors, its licensed paths, and no CI step. `BURROUGHS_NO_SKIP: '1'`
// is workflow-wide, so an absent authority is a *fail* rather than a skip: the `build` and
// `conformance` jobs went red on a pin that was otherwise complete. **`make check` could
// not have seen it** — the local gate deliberately leaves NO_SKIP unset, and a box that has
// run `make threads-ref` once has the corpus forever, so the local mirror was green on a
// machine where the third fetch had already happened. *Text mirrors are not
// failure-behaviour mirrors*: "make check is the local mirror of CI" is intent, and this is
// one of the seams where the two shells differ by construction.
//
// # Why this is the fuzz-inventory shape rather than a new one
//
// `TestEveryFuzzTargetIsGated` above requires each defined fuzz target to appear at each
// of its run sites, in both directions, because a target in one site and not another is
// the surprise the Makefile exists to prevent (decision 0005). A pinned corpus is the same
// object one layer down: defined in one place, required at several, with nothing but a
// reader's memory joining them. So this control shares that one's inputs — the Makefile
// and every workflow, already read here — which is why it is a predicate over data a gate
// already fetches rather than another instrument.
//
// # Every vocabulary is derived
//
// The corpora come from `scripts/*.sh` filtered by the revision pin, not from a list of
// three names and not from a `fetch-*` filename convention: a fourth pin arrives covered,
// and a pin whose script is renamed stays covered. Its Makefile target comes from the
// recipe that invokes the script, so the target is never typed twice. The jobs come from
// each workflow's `jobs:` block. Nothing here enumerates what it could derive — *derive the
// domain, never enumerate it* (0006/#33).
//
// # What "unit-test job" means, and the exemption's own risk
//
// A job runs unit tests if it invokes `go test` without `-fuzz`. The fuzzing jobs pair
// `-fuzz` with `-run XXX`, which matches no test function, so they execute a grammar and no
// corpus-gated test — `fuzz-smoke` and nightly's `fuzz` are the two members of that class
// today, and they vendor only what their seeds need.
//
// **The exemption is where this control can be phrased around**, and an exemption inherits
// none of the trigger's lessons, so it is stated: adding `-fuzz` to a job that also runs
// unit tests would silence this check for that job. The guard is the floor below — at least
// two jobs must classify as unit-test jobs — which fails loudly if the classifier's
// including arm ever drains to one.
//
// # Watched die, five ways
//
// Each neuter was applied, run, and reverted. (1) `main`'s own `ci.yml` — the defect, with
// no `make threads-ref` anywhere: two failures, naming `build` and `conformance` and the
// script whose corpus is missing. (2) `make spec-tests` removed from `conformance` only: one
// failure, the *other* job still green, so the report is per job rather than per tree.
// (3) The pin filter changed to `revision="…"`: the plurality floor, at 0 found. (4) `-fuzz`
// added to the `build` job's `go test` lines — the phrase-around-it move: the classifier
// floor, at 1. (5) The threads fetch recipe removed from the Makefile: the left-hand-side
// Fatal, quoting the pin it found with no target. *A control isn't born until it's watched
// die*, and arm (1) is the only one of the five whose subject was a real committed state.
//
// # The policy this encodes, which is broader than today's need
//
// It requires *every* pinned corpus of *every* unit-test job, not the corpora that job's
// packages happen to need. That is the workflow's own stated policy: which package needs
// which corpus is not a fact a workflow file can track, and `go test ./...` inherits every
// corpus requirement in the tree. A job that genuinely needs one corpus and not another
// therefore fails this control, and the remedy is to state the exception here — not to
// narrow the job's package list until the check stops noticing.
func TestEveryPinnedCorpusIsFetchedByEveryUnitTestJob(t *testing.T) {
	root := "../.."

	// The pinned corpora, derived by content: a shell script that declares a revision.
	shs, err := filepath.Glob(filepath.Join(root, "scripts", "*.sh"))
	if err != nil {
		t.Fatalf("glob scripts: %v", err)
	}
	pinned := map[string]string{} // "scripts/x.sh" -> the pin line, for the message
	for _, sh := range shs {
		b, rerr := os.ReadFile(sh)
		if rerr != nil {
			t.Fatalf("read %s: %v — the control's own input is missing", sh, rerr)
		}
		if m := rePinnedRev.Find(b); m != nil {
			pinned[filepath.ToSlash(filepath.Join("scripts", filepath.Base(sh)))] = string(m)
		}
	}
	// The vacuity floor, and it is a *plurality* floor on purpose: this control is about
	// the join between a pin set and its run sites, and with one pin found it would agree
	// with any workflow that fetched that one. Three at the pin's writing — suite,
	// reference, threads reference.
	if len(pinned) < 3 {
		t.Fatalf("found only %d pinned corpora under scripts/ (want >=3); the content filter is not "+
			"matching the pin declarations, so every assertion below is about a nearly-empty set", len(pinned))
	}

	// Each corpus's Makefile targets — all of them, not the first. *A first-match pick
	// declines to ask*: two targets fetching one corpus is legitimate, and a job invoking
	// either one has vendored it, so the check below accepts any member.
	targets := map[string][]string{}
	cur := ""
	for _, ln := range strings.Split(readFile(t, filepath.Join(root, "Makefile")), "\n") {
		if !strings.HasPrefix(ln, "\t") {
			if m := reMakeTarget.FindStringSubmatch(ln); m != nil {
				cur = m[1]
			}
			continue
		}
		for script := range pinned {
			if cur != "" && strings.Contains(ln, script) {
				if !slices.Contains(targets[script], cur) {
					targets[script] = append(targets[script], cur)
				}
			}
		}
	}
	for script, pin := range pinned {
		if len(targets[script]) == 0 {
			t.Fatalf("%s declares a pin (%s) and no Makefile recipe invokes it\n\t"+
				"a corpus with no target cannot be fetched by CI at all, so the join this control "+
				"checks has no left-hand side. Give it a target, per decision 0005: tooling is "+
				"reached through the Makefile, never spelled into a workflow.", script, pin)
		}
	}

	// The jobs, per workflow.
	wfs, err := filepath.Glob(filepath.Join(root, ".github/workflows/*.yml"))
	if err != nil {
		t.Fatalf("glob workflows: %v", err)
	}
	if len(wfs) < 2 {
		t.Fatalf("found %d workflow files (want >=2: ci and nightly); the glob is not finding them", len(wfs))
	}
	type job struct{ wf, name, body string }
	var jobs []job
	for _, wf := range wfs {
		lines := strings.Split(readFile(t, wf), "\n")
		start := -1
		for i, ln := range lines {
			if ln == "jobs:" {
				start = i + 1
				break
			}
		}
		if start < 0 {
			t.Fatalf("%s has no top-level `jobs:` line; the workflow's shape has changed and this "+
				"control is reading it wrong", wf)
		}
		name, body := "", []string{}
		flush := func() {
			if name != "" {
				jobs = append(jobs, job{filepath.Base(wf), name, strings.Join(body, "\n")})
			}
		}
		for _, ln := range lines[start:] {
			if m := reWorkflowJob.FindStringSubmatch(ln); m != nil {
				flush()
				name, body = m[1], nil
				continue
			}
			body = append(body, ln)
		}
		flush()
	}

	var unit, fuzzOnly []job
	for _, j := range jobs {
		runsUnit, runsAny := false, false
		for _, ln := range strings.Split(j.body, "\n") {
			if !strings.Contains(ln, "go test") {
				continue
			}
			runsAny = true
			if !strings.Contains(ln, "-fuzz") {
				runsUnit = true
			}
		}
		switch {
		case runsUnit:
			unit = append(unit, j)
		case runsAny:
			fuzzOnly = append(fuzzOnly, j)
		}
	}
	// The classifier's floor, which is also the exemption's guard: `build` and
	// `conformance` at the pin's writing. If this ever reads 1, the including arm has
	// drained and the control would pass by asking one job about its corpora.
	if len(unit) < 2 {
		t.Fatalf("classified only %d of the tree's jobs as a unit-test job across %d workflows "+
			"(want >=2); every `go test` line looks like a fuzz invocation, so this control has "+
			"stopped asking", len(unit), len(wfs))
	}

	for _, j := range unit {
		for script, ts := range targets {
			ok := false
			for _, target := range ts {
				if strings.Contains(j.body, "make "+target) {
					ok = true
					break
				}
			}
			if !ok {
				want := make([]string, len(ts))
				for i, target := range ts {
					want[i] = "make " + target
				}
				t.Errorf("%s job %q runs unit tests and never fetches the corpus pinned by %s\n\t"+
					"add one of: %s\n\t"+
					"BURROUGHS_NO_SKIP=1 is workflow-wide, so an absent corpus is a *fail* and not a "+
					"skip: this job goes red on a pin that is otherwise complete. `make check` cannot "+
					"see it — the local gate leaves NO_SKIP unset, and a box that fetched the corpus "+
					"once has it forever.",
					j.wf, j.name, script, strings.Join(want, ", "))
			}
		}
	}

	if !t.Failed() {
		names := make([]string, len(unit))
		for i, j := range unit {
			names[i] = j.wf + ":" + j.name
		}
		t.Logf("%d pinned corpora fetched by all %d unit-test jobs (%s); %d fuzz-only jobs exempt",
			len(pinned), len(unit), strings.Join(names, " "), len(fuzzOnly))
	}
}

// reMakeInvocation and reScriptInvocation read a workflow `run:` body for the two things that name a
// Makefile target: an invocation of one, and an invocation of a script some target's recipe runs.
var (
	reMakeCall         = regexp.MustCompile(`(?:^|[;&|(])\s*(?:@)?(?:make|\$\(MAKE\))\s`)
	reScriptInvocation = regexp.MustCompile(`scripts/([a-z0-9_.-]+\.(?:sh|py))`)
	reMakeTargetLine   = regexp.MustCompile(`^([a-z][a-z0-9_-]*):`)
	reMakeVarLine      = regexp.MustCompile(`^([A-Z_]+) = (.*)$`)
	reTargetWord       = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
)

// makeTargets returns every target named by a `make` invocation in one line of shell.
//
// **It consumes the whole argument list, and the first version consumed one word.** That version read
// `make spec-tests spec-ref threads-ref` as one target and read
// `$(MAKE) --no-print-directory spec-tests ...` as *none*, because the word after `$(MAKE)` was a
// flag. Both are real forms in this tree — the second is `ci`'s own first recipe line — and the
// under-match was silent: the control reported three gates missing that were in front of it. So flags
// are skipped rather than terminating the scan, and the scan runs to the next shell separator.
func makeTargets(line string) []string {
	var out []string
	rest := line
	for {
		loc := reMakeCall.FindStringIndex(rest)
		if loc == nil {
			return out
		}
		rest = rest[loc[1]:]
		// Arguments up to the next separator. A VAR=value assignment is not a target either.
		for _, w := range strings.FieldsFunc(rest, func(r rune) bool {
			return r == ' ' || r == '\t'
		}) {
			if w == ";" || w == "&&" || w == "||" || w == "|" || strings.HasPrefix(w, ">") {
				break
			}
			if strings.HasPrefix(w, "-") || strings.Contains(w, "=") {
				continue // a flag or an override, not a target
			}
			if !reTargetWord.MatchString(w) {
				break
			}
			out = append(out, w)
		}
		if i := strings.IndexAny(rest, ";&|"); i >= 0 {
			rest = rest[i+1:]
		} else {
			return out
		}
	}
}

// TestCIGatesCoverWhatCIInvokes asserts that `make ci` runs everything `ci.yml` reaches through the
// Makefile — so "report green from `make ci`" is a claim a reader can check rather than a habit.
//
// # Why this exists
//
// `make strict` reddened CI on a tree `make check` had just passed, and `check`'s own comment called
// itself the local mirror of CI. The #829 review's repair was a `ci` target that is the exact CI set.
// **A target whose gate list is hand-copied from a workflow is the same defect one layer up**: the
// copy is right on the day it is written and silently wrong the first time CI gains a step. This is
// the control that makes it not a copy.
//
// The first draft of `CI_ONLY_GATES` is the evidence that the control was needed rather than
// ceremonial. Written by reading `ci.yml`, it named five targets CI does not invoke
// (`conformance`, `memarg-drift`, `opcodes-text-drift`, `vuln`, `tidy`) and **omitted three it
// does** (`cite`, `close`, `space`). The omissions are the dangerous half, and no amount of care in
// reading would have made them visible.
//
// # Both vocabularies are derived
//
//	make <target> in a `run:` body   ->  must be in CI_GATES, or be one of `ci`'s corpus prerequisites
//	scripts/<x>.sh in a `run:` body  ->  the Makefile target whose recipe invokes that script must be
//	                                     in CI_GATES
//
// The second is the technique [TestEveryPinnedCorpusIsFetchedByEveryUnitTestJob] already uses — *its
// Makefile target comes from the recipe that invokes the script, so the target is never typed twice*
// — and it is what would have caught `cite`, `close` and `space`.
//
// # Comments AND string literals are stripped, because one of them bit
//
// `ci.yml` contains `echo "::error::gofumpt would reformat the tree; run: make fmt"` inside a `run:`
// body. Matching that would require `fmt` in the gate set, i.e. a formatter that rewrites the tree
// as part of the reporting gate. **A `make x` inside a quoted string is prose about a command, not
// the command** — *aboutness is not proximity* — so literals are blanked before matching.
//
// # What it does NOT cover, stated so the claim is bounded
//
// CI's raw `go test`, `golangci-lint` and `govulncheck` steps name no Makefile target and are not
// derived here; their local mirrors (`test`, `test-endtable`, `lint`, `vuln`) sit in the Makefile's
// lists by hand. So this control proves `ci` covers CI's *Makefile-reachable* surface, which is the
// half that drifts silently, and not that `ci` covers CI entirely.
//
// # Watched die four ways, and the third injection landed on the wrong arm
//
//  1. `close` and `space` removed from `CI_ONLY_GATES` — the script-derived arm, 2 reported.
//  2. `make memarg-drift` added to `ci.yml` — the make-derived arm, 1 reported.
//  3. `ci.yml`'s `spacecheck.sh` swapped for `blockercheck.sh` — intended as the decision-0005 arm,
//     and it is **not**: `blockercheck.sh` has a Makefile target, so it took the owner-not-in-gates
//     path instead. The run went red, which is exactly why it needed checking — *"the injection
//     failed the test" is not evidence the arm you aimed at fired.* Read which branch reported.
//  4. `ci.yml` given `./scripts/inject.sh`, one of the three scripts no recipe invokes — the 0005
//     arm for real, reporting *"no Makefile recipe invokes it"*.
func TestCIGatesCoverWhatCIInvokes(t *testing.T) {
	root := "../.."
	mk := readFile(t, filepath.Join(root, "Makefile"))

	// The gate lists, read from the Makefile rather than restated here: a second copy of CI_GATES
	// inside its own control is the copy this control exists to forbid.
	vars := map[string][]string{}
	for _, ln := range strings.Split(mk, "\n") {
		if m := reMakeVarLine.FindStringSubmatch(ln); m != nil {
			vars[m[1]] = strings.Fields(m[2])
		}
	}
	gates := map[string]bool{}
	for _, name := range []string{"CHECK_GATES", "CI_ONLY_GATES"} {
		if len(vars[name]) == 0 {
			t.Fatalf("the Makefile has no %s assignment this control can read; it was renamed or "+
				"reformatted, and a gate list this cannot see is a gate list it cannot check", name)
		}
		for _, g := range vars[name] {
			gates[g] = true
		}
	}
	// `ci`'s corpus prerequisites are covered by its recipe rather than by CI_GATES, because they must run
	// before the gates that need them. Derived, not listed.
	//
	// **Followed transitively through `$(MAKE)`, which is a re-pointing rather than the original design.**
	// This read only `ci`'s FIRST recipe line, which was true while that line was the corpus prerequisites.
	// When `ci` grew a verdict file — gates moved into a `ci-gates` sub-target so their status could be
	// captured — the first line became `rm -f .ci-verdict` and this control reported three uncovered things
	// that `ci` still ran, one level down. The control was right to fire: its premise about where `ci`'s work
	// is expressed had been falsified. It was wrong about the cause, which is what a re-pointing fixes.
	//
	// A control names a risk, not a code shape: the risk is that `make ci` does not reach something CI does,
	// and that risk does not care how many targets `ci` delegates through.
	allLines := strings.Split(mk, "\n")
	recipeOf := func(target string) []string {
		var out []string
		for i, ln := range allLines {
			if !strings.HasPrefix(ln, target+":") {
				continue
			}
			for _, r := range allLines[i+1:] {
				if strings.HasPrefix(r, "\t") {
					out = append(out, r)
					continue
				}
				if strings.TrimSpace(r) == "" {
					continue // a blank line inside a recipe does not end it
				}
				break
			}
			return out
		}
		return nil
	}
	seen := map[string]bool{}
	var follow func(target string, depth int)
	follow = func(target string, depth int) {
		if depth > 4 || seen[target] {
			return
		}
		seen[target] = true
		lines := recipeOf(target)
		for _, ln := range lines {
			for _, g := range makeTargets(ln) {
				gates[g] = true
				follow(g, depth+1)
			}
		}
	}
	if len(recipeOf("ci")) == 0 {
		t.Fatal("no `ci:` target found in the Makefile, or it has an empty recipe")
	}
	follow("ci", 0)
	// **And from every gate**, because `ci-gates` runs each one by name from the lists, which no recipe line
	// spells as `$(MAKE) <gate>`. Without this, a gate's own delegation was invisible: `cite` runs
	// `$(MAKE) refcite` (the chair's ruling of 2026-10-17), CI runs `make refcite`, and this control
	// reported `make ci` as not reaching what it reached one level down — the re-pointing above, again.
	listed := make([]string, 0, len(gates))
	for g := range gates {
		listed = append(listed, g)
	}
	for _, g := range listed {
		follow(g, 1)
	}

	// Every Makefile target and the scripts its recipe invokes, so a script can be mapped back to
	// the target that runs it.
	scriptTarget := map[string][]string{}
	cur := ""
	for _, ln := range strings.Split(mk, "\n") {
		if m := reMakeTargetLine.FindStringSubmatch(ln); m != nil {
			cur = m[1]
			continue
		}
		if !strings.HasPrefix(ln, "\t") {
			if ln != "" && !strings.HasPrefix(ln, " ") {
				cur = ""
			}
			continue
		}
		if cur == "" {
			continue
		}
		for _, m := range reScriptInvocation.FindAllStringSubmatch(ln, -1) {
			scriptTarget[m[1]] = append(scriptTarget[m[1]], cur)
		}
	}
	if len(scriptTarget) < 3 {
		t.Fatalf("mapped only %d scripts to Makefile targets; the recipe walk is broken, and this "+
			"control's script arm would pass by having nothing to check", len(scriptTarget))
	}

	wf := filepath.Join(root, ".github/workflows/ci.yml")
	bodies := runBodies(t, readFile(t, wf))
	if len(bodies) < 10 {
		t.Fatalf("found %d `run:` bodies in ci.yml (want >=10); the extractor is reading the "+
			"workflow wrong and every assertion below would be vacuous", len(bodies))
	}

	madeTargets, scripts := map[string]bool{}, map[string]bool{}
	for _, b := range bodies {
		code := stripQuotedAndComments(b)
		for _, tgt := range makeTargets(code) {
			madeTargets[tgt] = true
		}
		for _, m := range reScriptInvocation.FindAllStringSubmatch(code, -1) {
			scripts[m[1]] = true
		}
	}
	if len(madeTargets) < 5 || len(scripts) < 2 {
		t.Fatalf("derived %d make targets and %d scripts from ci.yml (want >=5 and >=2): the "+
			"stripping or the matching has gone wrong, and an empty domain passes by asking nothing",
			len(madeTargets), len(scripts))
	}

	var missing []string
	for tgt := range madeTargets {
		if !gates[tgt] {
			missing = append(missing, fmt.Sprintf("%s (ci.yml runs `make %s`)", tgt, tgt))
		}
	}
	for s := range scripts {
		owners := scriptTarget[s]
		if len(owners) == 0 {
			// A script CI runs with no Makefile target is decision 0005's own rule, checked
			// elsewhere; named here rather than silently skipped.
			t.Errorf("ci.yml runs scripts/%s and no Makefile recipe invokes it, so `make ci` cannot "+
				"reach it. Per decision 0005 tooling goes through the Makefile; give it a target.", s)
			continue
		}
		covered := false
		for _, o := range owners {
			if gates[o] {
				covered = true
				break
			}
		}
		if !covered {
			missing = append(missing, fmt.Sprintf("%s (ci.yml runs scripts/%s)",
				strings.Join(owners, " or "), s))
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("`make ci` does not run %d thing(s) ci.yml reaches through the Makefile:\n\t%s\n"+
			"\tAdd each to CI_ONLY_GATES. This is the drift the `ci` target exists to end: a green "+
			"`make ci` is reported as a green tree, so a gate CI has and `ci` lacks is a red run "+
			"nobody saw coming (#829 review).", len(missing), strings.Join(missing, "\n\t"))
	}
	t.Logf("CI GATES: %d gate(s) cover %d make target(s) and %d script(s) derived from ci.yml",
		len(gates), len(madeTargets), len(scripts))
}

// runBodies returns the text of every `run:` block in a workflow. Shared shape with the job walk
// above: the workflow's own indentation is the delimiter, so a `run:` body ends at the next key at
// or below its own indent.
func runBodies(t *testing.T, wf string) []string {
	t.Helper()
	var out []string
	inRun, indent := false, 0
	for _, ln := range strings.Split(wf, "\n") {
		m := reWorkflowKey.FindStringSubmatch(ln)
		switch {
		case m != nil && m[3] == "run":
			inRun, indent = true, len(m[1])
			out = append(out, ln[strings.Index(ln, "run:")+4:])
		case m != nil && inRun && len(m[1]) <= indent:
			inRun = false
		case inRun:
			out = append(out, ln)
		}
	}
	return out
}

var reWorkflowKey = regexp.MustCompile(`^(\s*)(- )?(name|run|uses|with|if|env|shell|timeout-minutes|working-directory|id|continue-on-error):`)

// stripQuotedAndComments blanks string literals and trailing comments so a command's *mention* is not
// read as its invocation. `echo "run: make fmt"` is the specimen: a diagnostic telling a human what to
// type, which as an invocation would put a tree-rewriting formatter in the reporting gate.
func stripQuotedAndComments(code string) string {
	code = regexp.MustCompile(`"[^"]*"`).ReplaceAllString(code, `""`)
	code = regexp.MustCompile(`'[^']*'`).ReplaceAllString(code, `''`)
	if i := strings.Index(code, "#"); i >= 0 {
		code = code[:i]
	}
	return code
}
