//go:build burroughs_compiler

package spec

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/compile"
)

// reachFloor is the least number of the core board's modules the tier must compile, per platform
// (ADR 0203). A lane whose tier compiled nothing would pass every row on the interpreter, so the
// count is held rather than assumed. A platform the first slice has no backend for is written here
// at 0 rather than skipped, so its row says what it is. arm64's floor is the latest slice's own
// count, and a slice that widens the subset raises it to its own: 654 for the first slice (ADR 0203),
// 775 for the memory slice, 792 for the imports slice, 852 for the tables slice, and 865 for the
// globals slice (ADR 0204). linux/amd64's is its own count since amd64's slice, read on janus.local,
// and equals arm64's (ADR 0205). It was 0 until that slice.
var reachFloor = map[string]int{
	"darwin/arm64":  865,
	"linux/arm64":   865,
	"linux/amd64":   865,
	"darwin/amd64":  0,
	"windows/amd64": 0,
	"windows/arm64": 0,
}

// tierReach is the tier's counts when a walk began, so the walk's own reach is the difference: other
// tests in the process compile modules too, and the board is held on what it compiled itself.
type tierReach struct {
	compiled int
	declined map[string]int
}

func startTierReach() tierReach {
	c, d := compile.Counts()
	return tierReach{c, d}
}

// The tier's reach over the core board (ADR 0203): the board's own files, walked as TestPhase1Files
// walks them, with what the walk compiled printed by reason and held at its floor, and every failing
// row named by its line. TestPhase1Files holds the board's bounds and fail ceilings under the tag as
// in a default build. This walk is a second one so that test's text, which other controls cite by
// line, is the same in every build.
func TestTheCompilerTierReachesTheCoreBoard(t *testing.T) {
	requireSuite(t)
	reach := startTierReach()
	for _, f := range boardFiles(t) {
		s, err := ParseFile(filepath.Join(suiteDir, f))
		if err != nil {
			t.Errorf("%s: parse: %v", f, err)
			continue
		}
		r := run(s)
		reach.rows(t, f, r)
		if r.Fail > 0 {
			t.Errorf("%s: %d rows fail under the tag", f, r.Fail)
		}
	}
	reach.check(t)
}

// The comparison arm (ADR 0203): every invocation the core board makes is made on both tiers, and
// its raw answer compared, bit for bit, error text for error text. The board's rows fix most answers,
// but not all of them: a NaN row accepts a class of payloads, and a trap row a family of messages.
// No answer may differ between the tiers, so this arm holds what the rows leave open.
//
// The arm runs each file twice in one process, with BURROUGHS_COMPILER set to 0 and then to 1, which
// tierInit reads at each instantiation. A module the tier declines runs on the interpreter both times,
// so it agrees trivially; the reach the board prints is what says how much of the walk was compiled.
func TestTheTiersGiveEveryBoardInvocationTheSameAnswer(t *testing.T) {
	requireSuite(t)
	compared := 0
	for _, f := range boardFiles(t) {
		interp, ok := answers(t, f, "0")
		if !ok {
			continue
		}
		tier, _ := answers(t, f, "1")
		if len(interp) != len(tier) {
			t.Errorf("%s: the interpreter made %d invocations and the tier %d", f, len(interp), len(tier))
			continue
		}
		for i := range interp {
			if interp[i] != tier[i] {
				t.Errorf("%s: the tiers differ\n  interpreter: %s\n  tier:        %s", f, interp[i], tier[i])
			}
		}
		compared += len(interp)
	}
	t.Logf("compared %d invocations on both tiers", compared)
	if compared == 0 {
		t.Errorf("compared no invocations: the arm judged nothing")
	}
}

// answers runs the core board's file f with the tier set by setting and returns each invocation's
// answer, in order.
func answers(t *testing.T, f, setting string) ([]string, bool) {
	t.Helper()
	return answersFrom(t, filepath.Join(suiteDir, f), setting, engine)
}

// answersFrom runs the file at path on the engine engineFor makes, with the tier set by setting, and
// returns each invocation's answer, in order.
func answersFrom(t *testing.T, path, setting string, engineFor func() Engine) ([]string, bool) {
	t.Helper()
	t.Setenv("BURROUGHS_COMPILER", setting)
	s, err := ParseFile(path)
	if err != nil {
		t.Errorf("%s: parse: %v", filepath.Base(path), err)
		return nil, false
	}
	var log []string
	e := engineFor()
	e.Invoke = func(in Instance, name string, args []Val) ([]Val, error) {
		out, err := invoke(in, name, args)
		var b strings.Builder
		fmt.Fprintf(&b, "%s(", name)
		for i, a := range args {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "%s/%#x", a, a.Bits)
		}
		b.WriteString(") =")
		for _, o := range out {
			fmt.Fprintf(&b, " %s/%#x", o, o.Bits)
		}
		if err != nil {
			fmt.Fprintf(&b, " error %q", err)
		}
		log = append(log, b.String())
		return out, err
	}
	s.RunGated(e)
	return log, true
}

// rows names each of a file's failing rows by its line. The default board names a failure's file
// and bucket, which is enough while its ceiling is 0 on one tier. Under the tag a failure is a row
// the two tiers answer differently, and the lane names it (ADR 0203).
func (tierReach) rows(t *testing.T, file string, r *Result) {
	t.Helper()
	var lines []string
	for _, fs := range r.Buckets {
		for _, f := range fs {
			lines = append(lines, fmt.Sprintf("%s:%d: %s, got %q", file, f.Line, f.Expect, f.Got))
		}
	}
	slices.Sort(lines)
	for _, l := range lines {
		t.Logf("compiler tier: fail %s", l)
	}
}

func (r tierReach) check(t *testing.T) {
	t.Helper()
	compiled, on := r.count(t, "the board")
	if !on {
		return
	}
	platform := runtime.GOOS + "/" + runtime.GOARCH
	floor, ok := reachFloor[platform]
	if !ok {
		t.Logf("compiler tier: no floor row for %s, so its floor is 0", platform)
	}
	boardBound(t, "reachFloor", compiled, floor, 0, floorBound,
		"the compiler tier compiled fewer of the core board's modules on "+platform+
			" than its floor, so the lane judges less of the tier than it did (ADR 0203)")
}

// count prints the walk's reach over what, the population it walked, with its declines by reason, and
// returns how many of its modules the tier compiled. It reports false where the tier is off in this
// run, and then no floor is held.
func (r tierReach) count(t *testing.T, what string) (int, bool) {
	t.Helper()
	c, d := compile.Counts()
	compiled := c - r.compiled
	var reasons []string
	total := 0
	for k, n := range d {
		if n -= r.declined[k]; n > 0 {
			reasons = append(reasons, k)
			total += n
		}
	}
	slices.SortFunc(reasons, func(a, b string) int {
		if na, nb := d[a]-r.declined[a], d[b]-r.declined[b]; na != nb {
			return nb - na
		}
		return strings.Compare(a, b)
	})
	if os.Getenv("BURROUGHS_COMPILER") == "0" {
		t.Logf("compiler tier: off in this run (BURROUGHS_COMPILER=0), so the floor is not held")
		return 0, false
	}
	t.Logf("compiler tier: %d of %s's modules compiled, %d declined", compiled, what, total)
	for _, k := range reasons {
		t.Logf("  declined %5d  %s", d[k]-r.declined[k], k)
	}
	return compiled, true
}
