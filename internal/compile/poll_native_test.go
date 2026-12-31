//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package compile

import (
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// pollLive is how many integer values and how many float values liveSrc keeps live across its loop:
// more than either ISA's callee-saved set holds of either class (arm64: x19 to x26 and v18 to v30;
// amd64: rdx, r12 to r15, and xmm8 to xmm15), so some live in caller-saved registers across the poll.
const pollLive = 20

// pollBound is how long the witness waits for its loop, far above the milliseconds either run takes.
const pollBound = 30 * time.Second

// liveSrc's $live(n, m) sets a_k to m+k and f_k to m+k as a float, adds k+1 to each on each of n trips
// of a call-free loop, and returns the two sums. Every value is live across the loop header's poll.
func liveSrc() string {
	var s strings.Builder
	s.WriteString("(module (func $live (param $n i64) (param $m i64) (result i64 f64)\n")
	for k := range pollLive {
		fmt.Fprintf(&s, "  (local $a%d i64) (local $f%d f64)\n", k, k)
	}
	for k := range pollLive {
		fmt.Fprintf(&s, "  local.get $m i64.const %d i64.add local.set $a%d\n", k, k)
		fmt.Fprintf(&s, "  local.get $m f64.convert_i64_s f64.const %d f64.add local.set $f%d\n", k, k)
	}
	s.WriteString("  block loop\n    local.get $n i64.eqz br_if 1\n")
	for k := range pollLive {
		fmt.Fprintf(&s, "    local.get $a%d i64.const %d i64.add local.set $a%d\n", k, k+1, k)
		fmt.Fprintf(&s, "    local.get $f%d f64.const %d f64.add local.set $f%d\n", k, k+1, k)
	}
	s.WriteString("    local.get $n i64.const 1 i64.sub local.set $n\n    br 0 end end\n")
	s.WriteString("  local.get $a0\n")
	for k := 1; k < pollLive; k++ {
		fmt.Fprintf(&s, "  local.get $a%d i64.add\n", k)
	}
	s.WriteString("  local.get $f0\n")
	for k := 1; k < pollLive; k++ {
		fmt.Fprintf(&s, "  local.get $f%d f64.add\n", k)
	}
	s.WriteString("))")
	return s.String()
}

// Every register the allocator can assign survives a poll that fires, because the poll's call is not a
// call to the allocator: a loop's values stay in registers across it, caller-saved ones included, and
// the poll trampoline saves and restores them all (ADR 0206). The loop keeps more values live than
// either ISA's callee-saved set holds, of each class, and fires the poll two ways: by a stop request held
// set, so every trip's poll leaves to Go, and by the countdown, which runs out once in each PollInterval
// instructions its polls weigh. The loop's body is over 160 of them, so 3<<20 trips run it out dozens
// of times (#1963). Each sum is exact in its type, so a lost register shows as a wrong sum.
//
// Its neuter is the poll trampoline saving only the callee-saved set (and lr on arm64, without which it
// cannot return).
//
// Neuters, run (2026-12-28, darwin/arm64, and linux/amd64 on janus.local). With the callee-saved set
// only, the held stop's loop never ended on either ISA: its counter was lost, and it failed at the
// bound. The countdown's hung on arm64, and on amd64 returned an integer sum of 167733673830224. With
// every integer register saved but only the callee-saved floats, the held stop's float sum was
// 312868.125 on arm64 and 43056375.5625 on amd64, against 457090. The countdown passed there, because
// nothing its exit runs touches a float register, so the float half rests on the held stop.
func TestEveryRegisterSurvivesAPollThatFires(t *testing.T) {
	const m = 12345
	for _, tc := range []struct {
		name  string
		trips uint64
		stop  bool
	}{
		{"stop held", 1000, true},
		{"countdown", 3<<20 + 7, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &testHost{}
			var polls int
			var sink float64
			h.poll = func() { // the stop stays set, so the next poll leaves to Go again
				polls++
				sink += clobberFloats(float64(polls))
			}
			ci, err := compileWat(t, liveSrc()).NewInstance(Binding{}, h)
			if err != nil {
				t.Fatal(err)
			}
			var stop atomic.Bool
			stop.Store(tc.stop)
			res := make([]uint64, 2)
			done := make(chan struct{})
			go func() {
				defer close(done)
				if tr, err := ci.Call(0, 0, []uint64{tc.trips, m}, res, &stop, nil); err != nil || tr != TrapNone {
					t.Errorf("live: %v, %v", tr, err)
				}
			}()
			select {
			case <-done:
			case <-time.After(pollBound):
				// The goroutine is left running: compiled code cannot be stopped from outside it.
				t.Fatalf("the loop did not finish in %v, which a %d-trip loop takes milliseconds to: its counter was lost across a poll", pollBound, tc.trips)
			}
			// Σ_k (m + k + trips·(k+1)) over k < pollLive.
			want := pollLive*m + pollLive*(pollLive-1)/2 + tc.trips*pollLive*(pollLive+1)/2
			if res[0] != want {
				t.Errorf("the integer sum is %d; want %d: an integer register was lost across a poll", res[0], want)
			}
			if f := math.Float64frombits(res[1]); f != float64(want) {
				t.Errorf("the float sum is %v; want %v: a float register was lost across a poll", f, float64(want))
			}
			if tc.stop && uint64(polls) < tc.trips {
				t.Errorf("the poll left to Go %d times in %d trips with the stop held set; want every trip", polls, tc.trips)
			}
			if math.IsNaN(sink) {
				t.Error("clobberFloats's sum is NaN") // read, so the calls are not dead
			}
		})
	}
}

// clobberFloats stands in for the Go code a thread runs while its compiled code is parked or yielding,
// which is any goroutine's: it keeps 24 float64 values live across a loop, so Go's allocator gives them
// float registers from the lowest up, over those compiled code keeps its caller-saved values in. The
// poll's own Go side uses none, so without this the float half of the witness could not fail.
//
//go:noinline
func clobberFloats(x float64) float64 {
	a, b, c, d, e, f, g, h := x+1, x+2, x+3, x+4, x+5, x+6, x+7, x+8
	i, j, k, l, m, n, o, p := x+9, x+10, x+11, x+12, x+13, x+14, x+15, x+16
	q, r, s, u, v, w, y, z := x+17, x+18, x+19, x+20, x+21, x+22, x+23, x+24
	for range 3 {
		a, b, c, d, e, f, g, h = b*0.5+a, c*0.5+b, d*0.5+c, e*0.5+d, f*0.5+e, g*0.5+f, h*0.5+g, i*0.5+h
		i, j, k, l, m, n, o, p = j*0.5+i, k*0.5+j, l*0.5+k, m*0.5+l, n*0.5+m, o*0.5+n, p*0.5+o, q*0.5+p
		q, r, s, u, v, w, y, z = r*0.5+q, s*0.5+r, u*0.5+s, v*0.5+u, w*0.5+v, y*0.5+w, z*0.5+y, a*0.5+z
	}
	return a + b + c + d + e + f + g + h + i + j + k + l + m + n + o + p + q + r + s + u + v + w + y + z
}
