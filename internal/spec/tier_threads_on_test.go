//go:build burroughs_compiler

package spec

import (
	"path/filepath"
	"runtime"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/testenv"
)

// threadsReachFloor is the least number of the threads proposal lane's modules the tier must compile,
// per platform (ADR 0207). The lane is the oracle for the tier's atomics, and a lane whose tier compiled
// none of its modules would pass every pinned row on the interpreter, so the count is held as the core
// board's is (reachFloor), re-based exactly by the slice that moves it: 22 since the threads slice (ADR
// 0207, H2), on each platform with a backend. The other 91 modules are declined, 86 of them for defining
// no function.
var threadsReachFloor = map[string]int{
	"darwin/arm64":  22,
	"linux/arm64":   22,
	"linux/amd64":   22,
	"darwin/amd64":  0,
	"windows/amd64": 0,
	"windows/arm64": 0,
}

// The tier's reach over the threads proposal's lane (ADR 0207): its four files, walked under the lane's
// own features, with what the walk compiled printed by reason and held at its floor. TestThreadsProposalLane
// holds the lane's pinned rows under the tag as in a default build, so a row the tier answered differently
// fails there. This walk names the rows that fail, which the lane pins as failing on the interpreter too.
func TestTheCompilerTierReachesTheThreadsLane(t *testing.T) {
	paths := testenv.RequireProposal(t, suiteDir, threadsProposal, threadsLaneFiles)
	_, engineFor := gateLane(threadsLaneFeatures())
	reach := startTierReach()
	for _, p := range paths {
		s, err := ParseFile(p)
		if err != nil {
			t.Errorf("%s: parse: %v", filepath.Base(p), err)
			continue
		}
		reach.rows(t, filepath.Base(p), s.RunGated(engineFor()))
	}
	compiled, on := reach.count(t, "the threads lane")
	if !on {
		return
	}
	platform := runtime.GOOS + "/" + runtime.GOARCH
	floor, ok := threadsReachFloor[platform]
	if !ok {
		t.Logf("compiler tier: no floor row for %s, so its floor is 0", platform)
	}
	boardBound(t, "threadsReachFloor", compiled, floor, 0, floorBound,
		"the compiler tier compiled fewer of the threads lane's modules on "+platform+
			" than its floor, so the lane judges less of the tier's atomics than it did (ADR 0207)")
}

// The comparison arm over the threads lane (ADR 0207): every invocation the lane makes is made on both
// tiers, and its raw answer compared, as TestTheTiersGiveEveryBoardInvocationTheSameAnswer compares the
// core board's.
func TestTheTiersGiveEveryThreadsLaneInvocationTheSameAnswer(t *testing.T) {
	paths := testenv.RequireProposal(t, suiteDir, threadsProposal, threadsLaneFiles)
	_, engineFor := gateLane(threadsLaneFeatures())
	compared := 0
	for _, p := range paths {
		interp, ok := answersFrom(t, p, "0", engineFor)
		if !ok {
			continue
		}
		tier, _ := answersFrom(t, p, "1", engineFor)
		f := filepath.Base(p)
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

// threadsLaneFeatures is the set TestThreadsProposalLane scores the lane under.
func threadsLaneFeatures() binary.Features {
	f := binary.DefaultFeatures()
	f.Threads = true
	return f
}
