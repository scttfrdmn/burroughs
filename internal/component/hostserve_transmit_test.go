// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// transmitRuns is how many responses of each row TestATransmissionQueuedPastRespondsReturnReadsItsOwnCopy sends.
const transmitRuns = 5

// TestATransmissionQueuedPastRespondsReturnReadsItsOwnCopy is grave #1920's witness. respond delivers the transmission
// future's value through deliverHTTP, which queues the delivery in `hostStores` while the instance is in a host call.
// The instance's agent then applies it on its own goroutine at leaveHost, after respond may have returned, and
// respond's return writes its named result `whole`. So the delivery must read copies of its own.
//
// The seam beforeTransmitDelivery holds the instance's host window open just before that delivery, so the delivery
// queues. A second goroutine waits until the store is queued and leaves the window, so the store is applied there,
// not on respond's goroutine. Every response must still resolve its future ok, by the guest's own line, and the seam
// must have queued every delivery, or the witness asked nothing. **The race is judged by `-race`**, which CI's race
// step runs this package under. Without it, the case checks only the queued path's answers.
//
// NEUTER, run (2026-12-28, darwin/arm64, under -race): the delivery's switch reading respond's `whole` again, as
// before the repair. The case failed in 3 of 3 runs with "race detected during execution of test". The read was in
// respond.func2, on the seam's goroutine under leaveHost, and the write was respond's return, the pair main's macOS
// leg reported. Each gate state fails when run alone. Run together, only the first does, because the detector
// reports a racing pair once per process. With the repair, 3 of 3 runs passed under -race.
func TestATransmissionQueuedPastRespondsReturnReadsItsOwnCopy(t *testing.T) {
	var hooked, queued atomic.Int32
	hold := func(h *asyncHandles) {
		hooked.Add(1)
		h.enterHost(nil)
		go func() {
			guard := time.Now().Add(p3serveGuard) // a harness hang guard, not a measurement
			for {
				h.mu.Lock()
				n := len(h.window.hostStores)
				h.mu.Unlock()
				if n > 0 {
					queued.Add(1)
					break
				}
				if time.Now().After(guard) {
					break
				}
				runtime.Gosched()
			}
			h.leaveHost(nil)
		}()
	}
	beforeTransmitDelivery.Store(&hold)
	t.Cleanup(func() { beforeTransmitDelivery.Store(nil) })

	for _, gate := range []string{"0", "1"} {
		t.Run("cm-threads="+gate, func(t *testing.T) {
			hooked.Store(0)
			queued.Store(0)
			a := startBurroughsServe(t, gate)
			for i := range transmitRuns {
				for _, row := range []string{"sent-fixed", "sent-empty"} {
					ls, err := a.transmission("GET /"+row+" HTTP/1.1\r\nHost: p3serve.test\r\nConnection: close\r\n\r\n",
						false, row+": ")
					if err != nil {
						t.Fatalf("%s, request %d: %v", row, i, err)
					}
					want := "guest: " + row + ": the body was written whole true, its trailers taken true, and the " +
						"transmission future resolved ok"
					if got := ls[len(ls)-1]; got != want {
						t.Fatalf("%s, request %d, its transmission delivered from the queue:\n  %s\nwant:\n  %s",
							row, i, got, want)
					}
				}
			}
			waitNoneServing(t, a.srv)
			if h, q := hooked.Load(), queued.Load(); h != 2*transmitRuns || q != h {
				t.Fatalf("the seam ran %d times and queued %d deliveries, want %d of each: the queued path was not "+
					"what this case asked", h, q, 2*transmitRuns)
			}
		})
	}
}
