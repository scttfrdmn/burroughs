// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"testing"
	"time"

	bin "github.com/scttfrdmn/burroughs/internal/binary"
)

// bmm1HCRRounds is the round count. As in `b-mm-2`'s cases, the detector answers per round and deterministically,
// so the count buys schedule diversity rather than a chance of hitting a window.
const bmm1HCRRounds = 20

// bmm1HCRDelay is how long the consumer's host call waits before it returns. It is the ordering between publisher
// and consumer, and it is a delay on purpose (see the test's comment). It is generous because a publisher that
// writes *after* the return races the consumer's read in the unbroken engine too. The floor below reports that
// case as the instrument's fault.
const bmm1HCRDelay = 20 * time.Millisecond

// bmm1HCRAttempts is how many times a round asks before its floor fails, each attempt with twice the last one's
// delay. A loaded Windows runner once scheduled the publisher past a 20 ms delay in one round of twenty (#1912).
// Under `-race` a late publisher is still reported, because its write and the inconclusive attempt's read really
// are concurrent, so the re-ask buys the runs without the detector their verdict and changes nothing about
// what the detector judges.
const bmm1HCRAttempts = 3

// TestBMM1AHostWriteIsVisibleAfterAHostCallReturn is the litmus battery case
// `b-mm-1-a-host-write-is-visible-after-a-host-call-return` (contract §4 B-MM-1, the acquire half at the
// host-call-return crossing). It was built under item D of the §4 plan on #10, the chair's third ruling of
// 2026-10-24.
//
//	Every host→guest transition — host-call return, … — MUST constitute an acquire edge over the entire shared
//	address space for the resuming agent.
//
// **The reading it rests on**, recorded on #10 before it was built: the sentence names no writer, so a host
// publisher's writes ordered before the return are within what it promises the resuming agent. The clause's
// second sentence, the release edge at a guest→host transition, is not this case's subject, because a host
// publisher makes no such transition.
//
// # The witness, and why the signal is a delay
//
// The guest calls host `wait`. That host function starts a host goroutine, which writes a fresh word through
// `Caller.Write`; the write is plain (`memory.write` is a `copy`). `wait` then sleeps and returns, and the
// guest loads the word.
//
// **The publisher-to-consumer signal is a sleep, because every other signal decides the verdict itself.** The
// 2026-09-12 attempt at this crossing used a host flag. As an atomic, the flag's own happens-before ordered the
// write before the read, so `-race` was silent with the engine's edge removed. As a plain variable, the flag
// raced itself, so the unbroken case failed. A sleep neither synchronises nor races. The only happens-before
// edge left from the write to the read is the engine's: the write's `leaveGuest`, and the return's
// `enterGuest`, both `Add`s on ADR 0052's one package-level counter.
//
// **Allowed:** no `-race` report naming the located pair. **Forbidden:** a report whose two halves are the
// host's `memory.write` under `Caller.Write` and the guest's load in `memAccess`, at one address.
//
// **The floor:** every round reads the published value, within bmm1HCRAttempts attempts. An attempt that reads 0
// means the publisher wrote after the return. In that case the read and the write are concurrent even in the
// unbroken engine, and any report is the instrument's. So a floor failure names the delay, not the engine. It was
// one attempt until #1912, when a Windows runner read 0 in one round of twenty, and a round re-asks rather than
// fails since. The neuter's verdict is a `-race` report, which a re-ask cannot withdraw, so the attempts do not
// weaken it.
//
// **The arbiter is `-race`, Go's memory model, on both CI architectures. It is not the hardware.** This
// certifies that Burroughs' Go implementation of the edge has no data race under the schedules explored. It
// does not certify the guest-visible ordering on weak-memory hardware, which is #795's stated limit.
//
// # Watched die
//
// NEUTER, run: `enterGuest` and `leaveGuest` emptied (`boundaryCrossings.Add(1)` removed), which is the missing
// edge B-MM-1 forbids. `-race` reported the pair: the write in `(*memory).write` under `(*Caller).Write`, and the
// read in `(*Instance).memAccess`. That held on darwin/arm64, and on linux/amd64 (janus, pueue task 90). The
// live engine was silent on both, with every round reading the published word (janus task 89).
func TestBMM1AHostWriteIsVisibleAfterAHostCallReturn(t *testing.T) {
	// delay is the current attempt's. The host function runs on Invoke's goroutine, so it reads the value the
	// loop below set before the call.
	delay := bmm1HCRDelay
	wait := HostExtern(ft([]bin.ValType{bin.I32}, nil), func(c *Caller, args []Value) ([]Value, error) {
		addr := uint64(uint32(args[0].Int32()))
		go func() { _ = c.Write(addr, []byte{1, 0, 0, 0}) }()
		time.Sleep(delay)
		return nil, nil
	})
	in := hostLink(t, `(module
		(import "h" "wait" (func $wait (param i32)))
		(memory 1 1 shared)
		(func (export "run") (param $a i32) (result i32)
			(call $wait (local.get $a))
			(i32.load (local.get $a))))`,
		bin.Features{Threads: true}, hostImports(map[string]Extern{"wait": wait}))
	closeAtEnd(t, in)

	for i := range bmm1HCRRounds {
		// A round is up to bmm1HCRAttempts attempts, each on a fresh 16-byte-aligned word and each with twice the
		// last one's delay. An attempt that reads 0 is inconclusive, not a verdict: its publisher wrote after the
		// return (#1912). With one reused word, an attempt's write would race the previous attempt's read, and the
		// report would be the harness's.
		var got int32
		var a int32
		for attempt := range bmm1HCRAttempts {
			a = int32(64 + 16*(i*bmm1HCRAttempts+attempt))
			delay = bmm1HCRDelay << attempt
			v, err := in.Invoke("run", I32(a))
			if err != nil {
				t.Fatalf("round %d, attempt %d: %v", i, attempt+1, err)
			}
			if got = v[0].Int32(); got == 1 {
				break
			}
			t.Logf("round %d, attempt %d read %d at %#x with a %s delay: inconclusive, re-asked on a fresh word",
				i, attempt+1, got, a, delay)
		}
		if got != 1 {
			t.Fatalf("round %d read %d at %#x on all %d attempts, not the published 1. The host publisher wrote "+
				"after the call returned, so the write and the read were concurrent in the unbroken engine too, and "+
				"any race report on this run is the instrument's, not the engine's. The delays, up to %s, did not "+
				"order them", i, got, a, bmm1HCRAttempts, delay)
		}
	}
}
