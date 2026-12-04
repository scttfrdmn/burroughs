// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

//go:build !(unix || windows) || burroughs_noreserve

// `burroughs_noreserve` is #1089's test-only fallback tag (the chair's ruling of 2026-11-01, item 1). It selects
// this file on a unix or windows port too, so every memory is a Go allocation instead of a reservation (ADR 0076,
// ADR 0153). That is the bisection's ADR 0076 arm, and the Windows race job's build, and nothing ships with it.

package interp

import "errors"

// mapReservation reports that this port has no reservation primitive, which sends every memory down
// [decision 0076][0076]'s fallback — the Go allocator's path, with `sharedReservePages`' cap and a
// reachable `internal/interp/memory.go:memory.publish`.
//
// The arm is the refused-mapping one and not the decision's rule 3: every memory here *asks* and is told
// no, so `internal/interp/reserve.go:reservationUnavailable` is the counter that moves, which is what makes
// the port's non-conformance a figure rather than an inference.
//
// **The ports this file is compiled for are `plan9`, `js/wasm` and `wasip1/wasm`**, measured by the compile
// probe recorded on `internal/interp/reserve_unix.go:mapReservation`. The two wasm ports are 32-bit, so they
// could not host the reservation even with a primitive; `plan9` has nothing. This list named `windows` too
// until [decision 0153][0153] gave it `VirtualAlloc` in `internal/interp/reserve_windows.go`.
//
// **So contract §8 M-1 is not met on these ports, and that is a stated non-conformance rather than a
// silent one.** Which sentence §9 and a release note may then contain about M-1 is
// [#671](https://github.com/scttfrdmn/burroughs/issues/671) — contract § text, and not this file's to
// decide. What this file owes the question is the counter: every memory here increments
// `internal/interp/reserve.go:reservationUnavailable`, so the degradation is a figure an instrument can
// read rather than a property somebody has to infer.
//
// **Nothing in this tree compiles this file except a cross-compile that exists for it.** `make check` runs
// on the dev box and CI runs on linux, both `unix`, and `windows` now selects its own file, so the `build`
// target cross-compiles `windows/amd64` with `burroughs_noreserve` — the same argument it already makes for
// building the `burroughs_endtable` arm, which is that an arm the gate never builds rots without a signal.
//
// [0076]: ../../docs/decisions/0076-a-memory-reserves-address-space-through-an-anonymous-mapping-and-the-go-allocator-becomes-the-fallback-rather-than-the-mechanism.md
// [0153]: ../../docs/decisions/0153-a-windows-memory-reserves-address-space-through-virtualalloc-and-commits-each-range-before-the-image-naming-it-is-published-because-a-reserved-page-faults-until-a-commit-names-it.md
func mapReservation(int) ([]byte, bool) { return nil, false }

// unmapReservation cannot be reached on these ports, because nothing here maps anything — and it is a
// real error return rather than a `panic` for that reason. A panic would be a claim that the impossible
// case is worth crashing a host over; an error is a claim that the caller counts it, which
// `internal/interp/reserve.go:releaseMapping` does.
func unmapReservation([]byte) error {
	return errors.New("no address-space reservation on this port, so nothing was mapped to release")
}

// commitReservation has nothing to commit on these ports, because nothing here is a reservation: `allocate`
// never reaches its mapping arm, and `grow` asks only for a memory marked `mapped`. A constant `true`, inlined, as
// on unix ([decision 0153][0153]).
func commitReservation([]byte, uint64, uint64) bool { return true }
