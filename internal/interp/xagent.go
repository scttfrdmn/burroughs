// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"math"
	"sync"
	"sync/atomic"
)

// xagent is the count of switches to a continuation another agent suspended, which K2's witness reads
// (ADR 0167, [#1577]). A Go program built under the fork's `burroughsswitch` and `burroughsspawn` runs each M
// as an agent and parks each goroutine through `switch`, so a goroutine one M parks and another M resumes is
// one such switch. That is the place the witness asserts, rather than a timing: the count is above 0 when
// goroutines migrate, and 0 when one agent runs them all.
//
// **Test-only, and costing one atomic load per capture and per switch while nothing counts.** While a count
// runs, `capture` stamps each head it suspends with its agent's tag (`contObj.by`), and `switchTo` compares
// its target's stamp with its own agent's after the claim. An agent is a stack, which is one per agent's run
// (`stack`'s doc). Tags are kept under a lock, so a count serializes every capture and switch it sees. That
// cost is paid only by a test that asked for the count.
//
// **A lower bound, never an overcount.**
//   - Tags come from a counter no count resets, and a count reads only stamps at or above the first tag it
//     gave. So a head suspended before the count began, under no count or an earlier one, is not counted when
//     it is switched to, and an earlier count's tags cannot be mistaken for this one's.
//   - Tags are 16 bits. Once the counter reaches the last one, every later stack shares it, and a switch
//     between two of them is not counted.
//
// Neither can count a switch whose target its own agent suspended, which is what the zero half of the witness
// needs.
//
// [#1577]: https://github.com/scttfrdmn/burroughs/issues/1577
var xagent struct {
	on    atomic.Bool
	count atomic.Uint64
	mu    sync.Mutex
	tags  map[*stack]uint16 // nil while nothing counts
	next  uint16            // the next tag to give; 0 is never given
	base  uint16            // the first tag the running count gave
}

// CountCrossAgentSwitches starts counting switches whose target continuation was suspended by a different
// agent from the one switching to it, and answers the function that stops the count and returns it. For tests
// only (`xagent`'s doc). One count runs at a time: a second call while one runs panics, since two tests
// sharing one count would each read the other's switches.
func CountCrossAgentSwitches() (stop func() uint64) {
	xagent.mu.Lock()
	defer xagent.mu.Unlock()
	if xagent.tags != nil {
		panic("interp: CountCrossAgentSwitches called while a count is running")
	}
	if xagent.next == 0 {
		xagent.next = 1
	}
	xagent.tags = map[*stack]uint16{}
	xagent.base = xagent.next
	xagent.count.Store(0)
	xagent.on.Store(true)
	return func() uint64 {
		xagent.mu.Lock()
		defer xagent.mu.Unlock()
		xagent.on.Store(false)
		xagent.tags = nil
		return xagent.count.Load()
	}
}

// xagentTag answers this stack's tag in the running count, giving it the next one on first sight, or 0 if the
// count stopped since the caller's check. 0 is no agent's tag, and `capture` stamps it for "unstamped".
func (s *stack) xagentTag() uint16 {
	xagent.mu.Lock()
	defer xagent.mu.Unlock()
	return s.xagentTagLocked()
}

func (s *stack) xagentTagLocked() uint16 {
	if xagent.tags == nil {
		return 0
	}
	t, ok := xagent.tags[s]
	if !ok {
		t = xagent.next
		if xagent.next < math.MaxUint16 {
			xagent.next++
		}
		xagent.tags[s] = t
	}
	return t
}

// xagentSwitch counts a switch from this stack to a target whose stamp is by, if this count stamped it and
// another agent's suspension did.
func (s *stack) xagentSwitch(by uint16) {
	xagent.mu.Lock()
	defer xagent.mu.Unlock()
	if xagent.tags == nil || by < xagent.base {
		return
	}
	if by != s.xagentTagLocked() {
		xagent.count.Add(1)
	}
}
