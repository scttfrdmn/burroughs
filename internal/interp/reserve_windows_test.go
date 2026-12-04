// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

//go:build !burroughs_noreserve

package interp

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"unsafe"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// # Decision 0153's witnesses, and why two of them run their engine in a child process
//
// On windows a reserved page faults until a commit names it, and an access violation (`0xC0000005`) at an
// address above the first page is not a panic the Go runtime recovers from: it prints *"unexpected fault
// address"* and *"fatal error: fault"* and ends the process (`runtime/signal_windows.go:sigpanic`). A missing
// commit inside an ordinary test would therefore kill the package's test binary, and the lane would report a
// package that failed with no test named, which is a verdict nobody can read.
//
// So the two commit witnesses re-run this test binary as a child, which prints each step before it begins it.
// The parent reads the child's output and reports either survival, or the access violation **and the step the
// child had begun**, or a failed assertion the child stated itself. The pattern is `reserve_raceband_test.go`'s.
//
// **Their neuters were pre-registered at the commit sites in `internal/interp/memory.go` before any ran**, and
// each was run on the Windows lane through a throwaway dispatch of `stress.yml` (runs 47292679837 and
// 47293014765, windows-latest, at 1b3291e5 plus one patch each). Each witness died under its neuter with the
// message registered below. No host this project runs on is windows, so that lane is the only place they run.

const (
	commitChildEnv = "BURROUGHS_COMMIT_CHILD"
	commitStep     = "commit-witness: step "
	commitFail     = "commit-witness: FAIL: "
	commitSurvived = "commit-witness: survived"
)

// TestAReservationsMinimumIsCommittedAtAllocate is decision 0153's first commit site: `allocate` commits the
// minimum before `newMemory` publishes it. The child allocates a mapped memory of 2 pages reserving 1024, and
// reads and writes both ends of its minimum.
//
// NEUTER, run on the Windows lane (run 47292679837): `allocate` returns the mapping without committing it, and
// this test fails with `the child died with an access violation (0xC0000005) at step "read the minimum's first
// byte"`.
func TestAReservationsMinimumIsCommittedAtAllocate(t *testing.T) {
	if os.Getenv(commitChildEnv) == "allocate" {
		commitChildAllocate()
		return
	}
	runCommitChild(t, "TestAReservationsMinimumIsCommittedAtAllocate", "allocate")
}

// TestAGrownReservationIsCommittedBeforeItIsPublished is decision 0153's second commit site, and its ordering.
// The child grows a shared memory of 1 page reserving 1024 to 2, to 129 and to 200 pages. The middle step is past
// `sharedReservePages`, the fallback's cap, so this is #1165's witness on windows too. Each grown range is
// written at its first byte, read as zero to its end, and written at its last.
//
// **Committed by the time `grow` returns is not the claim; committed before the image is published is.** A
// single-threaded child cannot race the window between the two, so it reads the order instead: it replaces
// `commitReservation` with a wrapper that records the published length when the commit is made, which must
// still be the length before the grow.
//
// NEUTER, run on the Windows lane (run 47293014765, this test alone): `grow` publishes without committing, and
// this test fails with `the child died with an access violation (0xC0000005) at step "write page 1, the first
// page grown into"`. NEUTER, run on the Windows lane (run 47292679837): the commit moves after `m.img.Store`,
// and this test fails with `commit-witness: FAIL: the range [65536, 131072) was committed while the published
// image was already 131072 bytes long`.
func TestAGrownReservationIsCommittedBeforeItIsPublished(t *testing.T) {
	if os.Getenv(commitChildEnv) == "grow" {
		commitChildGrow()
		return
	}
	runCommitChild(t, "TestAGrownReservationIsCommittedBeforeItIsPublished", "grow")
}

// TestARefusedCommitFailsTheGrowAndSendsAllocateToTheFallback is decision 0153's failure arms, which no host
// refuses on demand, so the seam stands in for one. In-process, because a refused commit touches nothing.
//
// NEUTER, run on the Windows lane (run 47292679837): `grow` ignores the refusal and publishes, and this test
// fails with `grow returned 1 after its commit was refused`.
func TestARefusedCommitFailsTheGrowAndSendsAllocateToTheFallback(t *testing.T) {
	was := commitReservation
	t.Cleanup(func() { commitReservation = was })
	refuse := func([]byte, uint64, uint64) bool { return false }
	lim := binary.Limits{Min: 1, Max: 64, HasMax: true}

	t.Run("at allocate the memory takes the fallback", func(t *testing.T) {
		// Counted as a deliberate refusal, because here a refused commit moves `reservationUnavailable` as
		// `refuseReservation` does, and `TestMain`'s line would otherwise read it as host pressure.
		commitReservation = func([]byte, uint64, uint64) bool { deliberateRefusals.Add(1); return false }
		defer func() { commitReservation = was }()
		refused, unavailable, releaseFailed := reservationCommitRefused.Load(), reservationUnavailable.Load(),
			reservationReleaseFailed.Load()
		mem, err := newMemory(binary.Memory{Limits: lim})
		if err != nil {
			t.Fatalf("newMemory: %v", err)
		}
		if mem.mapped || mem.noMove {
			t.Fatalf("a memory whose minimum the host would not commit came back mapped=%v noMove=%v, want "+
				"neither: it should be on the Go allocator's fallback", mem.mapped, mem.noMove)
		}
		if got := reservationCommitRefused.Load() - refused; got != 1 {
			t.Errorf("reservationCommitRefused moved by %d, want 1", got)
		}
		if got := reservationUnavailable.Load() - unavailable; got != 1 {
			t.Errorf("reservationUnavailable moved by %d, want 1: the memory asked for a reservation and is "+
				"on the fallback", got)
		}
		if got := reservationReleaseFailed.Load() - releaseFailed; got != 0 {
			t.Errorf("releasing the uncommitted reservation failed %d time(s), want 0", got)
		}
		mem.view()[0] = 1 // Go heap now, so this cannot fault
	})

	t.Run("at grow the growth returns -1 and publishes nothing", func(t *testing.T) {
		mem, err := newMemory(binary.Memory{Limits: lim})
		if err != nil {
			t.Fatalf("newMemory: %v", err)
		}
		if !mem.mapped {
			t.Fatalf("the memory took the fallback (reservations refused so far: %d), so this arm asks "+
				"nothing of grow's commit", reservationUnavailable.Load())
		}
		refused := reservationCommitRefused.Load()
		commitReservation = refuse
		got := mem.grow(1, nil)
		commitReservation = was
		if got != -1 {
			t.Fatalf("grow returned %d after its commit was refused, want -1.\nThe image it published names "+
				"a page the host would not commit, and the first touch of it is an access violation", got)
		}
		if n := len(mem.view()); n != pageSize {
			t.Fatalf("the published length is %d after a refused grow, want %d", n, pageSize)
		}
		if n := reservationCommitRefused.Load() - refused; n != 1 {
			t.Errorf("reservationCommitRefused moved by %d, want 1: a refused commit is the third named "+
				"reason a grow fails", n)
		}
		if got := mem.grow(1, nil); got != 1 {
			t.Fatalf("with the host agreeing again, grow returned %d, want 1", got)
		}
		mem.view()[pageSize] = 1
	})
}

// runCommitChild runs `name` as a child in `mode` and reports what it did.
func runCommitChild(t *testing.T, name, mode string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+name+"$", "-test.count=1")
	// GOTRACEBACK=single, whatever the parent has: under `crash` the runtime would hand the fault to Windows
	// Error Reporting rather than exit.
	cmd.Env = append(os.Environ(), commitChildEnv+"="+mode, "GOTRACEBACK=single")
	out, err := cmd.CombinedOutput()
	s := string(out)
	if err == nil && strings.Contains(s, commitSurvived) {
		return
	}
	step := "before its first step"
	if i := strings.LastIndex(s, commitStep); i >= 0 {
		line, _, _ := strings.Cut(s[i+len(commitStep):], "\n")
		step = strconv.Quote(strings.TrimRight(line, "\r"))
	}
	switch {
	case strings.Contains(strings.ToLower(s), "0xc0000005"):
		t.Fatalf("the child died with an access violation (0xC0000005) at step %s.\n%s\n%s",
			step, commitMeaning(step), commitTail(s))
	case strings.Contains(s, commitFail):
		i := strings.Index(s, commitFail)
		line, _, _ := strings.Cut(s[i:], "\n")
		t.Fatalf("%s\n(at step %s)\n%s", strings.TrimRight(line, "\r"), step, commitTail(s))
	default:
		t.Fatalf("the child neither survived nor faulted (err %v), at step %s:\n%s", err, step, commitTail(s))
	}
}

// commitMeaning says which commit an access violation at `step` convicts.
func commitMeaning(step string) string {
	if strings.Contains(step, "minimum") {
		return "That is the minimum `allocate` returned: on windows a reserved page faults until a commit names " +
			"it, so `allocate` handed `newMemory` a reservation whose minimum was not committed (decision 0153)."
	}
	return "That is a range `grow` had just published: on windows a reserved page faults until a commit names " +
		"it, so `grow` published a length whose pages were not committed (decision 0153)."
}

// commitTail is the child's cause of death, then the end of its output, as `reserve_raceband_test.go`'s `tail`.
func commitTail(s string) string {
	cause := "no fault line"
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, "unexpected fault address") || strings.HasPrefix(line, "fatal error:") ||
			strings.HasPrefix(line, "[signal ") || strings.HasPrefix(line, "Exception ") {
			cause = strings.TrimRight(line, "\r")
			break
		}
	}
	if len(s) > 2000 {
		s = "…" + s[len(s)-2000:]
	}
	return "cause: " + cause + "\n" + s
}

// commitChildStep announces a step before the child begins it, on stderr, which is unbuffered and is where the
// runtime writes a fault.
func commitChildStep(name string) { fmt.Fprintln(os.Stderr, commitStep+name) }

// commitChildFail is a failed assertion in the child, stated in a line the parent reports.
func commitChildFail(format string, args ...any) {
	fmt.Fprintln(os.Stderr, commitFail+fmt.Sprintf(format, args...))
	os.Exit(3)
}

// commitChildAllocate is the child of TestAReservationsMinimumIsCommittedAtAllocate.
func commitChildAllocate() {
	commitChildStep("allocate a memory of 2 pages reserving 1024")
	mem, err := newMemory(binary.Memory{Limits: binary.Limits{Min: 2, Max: 1024, HasMax: true}})
	if err != nil {
		commitChildFail("newMemory: %v", err)
	}
	img := mem.view()
	if !mem.mapped || cap(img) != 1024*pageSize || len(img) != 2*pageSize {
		commitChildFail("the memory is not a 1024-page reservation with a 2-page minimum (mapped=%v, len %d, "+
			"cap %d; reservations refused so far: %d), so nothing below is about the commit",
			mem.mapped, len(img), cap(img), reservationUnavailable.Load())
	}
	commitChildStep("read the minimum's first byte")
	if img[0] != 0 {
		commitChildFail("the minimum's first byte reads %#x, want 0", img[0])
	}
	commitChildStep("write the minimum's last byte")
	img[len(img)-1] = 0xa5
	commitChildStep("write the minimum's first byte and read both back")
	img[0] = 0x5a
	if img[0] != 0x5a || img[len(img)-1] != 0xa5 {
		commitChildFail("the minimum's ends read %#x and %#x, want 0x5a and 0xa5", img[0], img[len(img)-1])
	}
	fmt.Fprintln(os.Stderr, commitSurvived)
}

// commitChildGrow is the child of TestAGrownReservationIsCommittedBeforeItIsPublished.
func commitChildGrow() {
	commitChildStep("allocate a shared memory of 1 page reserving 1024")
	mem, err := newMemory(binary.Memory{Limits: binary.Limits{Min: 1, Max: 1024, HasMax: true, Shared: true}})
	if err != nil {
		commitChildFail("newMemory: %v", err)
	}
	if !mem.mapped {
		commitChildFail("the memory took the fallback (reservations refused so far: %d), so nothing below is "+
			"about the commit", reservationUnavailable.Load())
	}
	base := unsafe.SliceData(mem.view())
	commitChildStep("write the minimum's first byte")
	mem.view()[0] = 0x5a

	type commit struct{ published, from, to uint64 }
	var commits []commit
	was := commitReservation
	commitReservation = func(bs []byte, from, to uint64) bool {
		commits = append(commits, commit{uint64(len(mem.view())), from, to})
		return was(bs, from, to)
	}
	defer func() { commitReservation = was }()

	for _, to := range []uint64{2, sharedReservePages + 1, 200} {
		from := uint64(len(mem.view())) / pageSize
		commits = commits[:0]
		commitChildStep(fmt.Sprintf("grow from %d pages to %d", from, to))
		if got := mem.grow(to-from, nil); got != int64(from) {
			commitChildFail("growing from %d pages to %d returned %d, want %d. Past %d pages that is the "+
				"fallback's cap, which #1165 found on windows", from, to, got, from, sharedReservePages)
		}
		img := mem.view()
		if unsafe.SliceData(img) != base {
			commitChildFail("growing to %d pages moved the array, which a reservation never needs", to)
		}
		first, end := from*pageSize, to*pageSize
		commitChildStep(fmt.Sprintf("write page %d, the first page grown into", from))
		img[first] = byte(to)
		commitChildStep(fmt.Sprintf("read the rest of the range grown into, to page %d", to-1))
		for i := first + 1; i < end; i++ {
			if img[i] != 0 {
				commitChildFail("byte %d of the range grown into reads %#x, want 0", i, img[i])
			}
		}
		img[end-1] = byte(to)
		if len(commits) != 1 || commits[0].from != first || commits[0].to != end {
			commitChildFail("growing from %d pages to %d committed %+v, want exactly one commit of [%d, %d)",
				from, to, commits, first, end)
		}
		if c := commits[0]; c.published != first {
			commitChildFail("the range [%d, %d) was committed while the published image was already %d bytes "+
				"long, want %d. An agent that loaded the image in between could index pages that were not "+
				"committed", c.from, c.to, c.published, first)
		}
	}
	fmt.Fprintln(os.Stderr, commitSurvived)
}
