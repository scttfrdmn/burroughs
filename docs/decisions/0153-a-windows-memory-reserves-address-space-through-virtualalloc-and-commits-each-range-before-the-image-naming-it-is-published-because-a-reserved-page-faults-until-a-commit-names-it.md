# 0153 — A Windows memory reserves address space through `VirtualAlloc` and commits each range before the image naming it is published, because a reserved page faults until a commit names it

Date: 2026-12-03 · Status: **accepted**, 2026-12-03, on the approved v0.18.0 plan ([#1480](https://github.com/scttfrdmn/burroughs/issues/1480)), rows X1 and X2. The plan was approved by Scott in plan mode that day, and its row names this route: *"Windows §8 M-1 through `syscall.NewLazyDLL` `VirtualAlloc`, with commit before publish."* The row is restated, with its three conditions, on [#674](https://github.com/scttfrdmn/burroughs/issues/674). **No public surface changes**: everything below is inside `internal/interp`, the Makefile and the Windows workflow. **No contract text changes**: §8 M-1 is read as written. **No stamped ADR is reversed**: [ADR 0076](0076-a-memory-reserves-address-space-through-an-anonymous-mapping-and-the-go-allocator-becomes-the-fallback-rather-than-the-mechanism.md)'s port record shrinks, which is the record that ADR says must shrink when #674 lands, and it gains a pointer postscript. The record is the actor's, so the commits resting on it are `Ratio-Class: carried`. It is committed before its implementation, which follows in the same slice. Filed against [#674](https://github.com/scttfrdmn/burroughs/issues/674) and [#1165](https://github.com/scttfrdmn/burroughs/issues/1165).

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

**§8 M-1, verbatim:** *"`memory.grow` MUST be amortized O(pages touched): address space reserved up front, commit on grow, no full-copy growth path. Go will call it; it is not an exceptional event."*

**Windows is on ADR 0076's non-conformant list as a defect with a filed repair.** Every memory there takes the Go allocator's fallback, so `memory.grow` past a memory's capacity is a full copy. Scott's reason for filing #674 rather than port-scoping the clause: *"Windows can do this. `VirtualAlloc` with `MEM_RESERVE`. It's missing from Go's portable syscall surface, not from the platform."*

**#1165 is the same gap reaching a program.** On the fallback, a shared memory's capacity is `internal/interp/memory.go:sharedReservePages`, 128 pages, and ADR 0073's refusal keeps it from relocating while a sibling agent could hold its image. So a threaded Go guest cannot grow past 8 MiB on Windows. The Windows lane shows it as three mapped failures in `.github/windows-triage.tsv`: `TestGoRuntimeTortureSuite`'s `c1alloc` case, `TestC3BurroughsRunMatchesTheHostReading` and `TestC3MultiMRunsOnAtLeastFourAgents`, each a guest reporting *"out of memory"*.

**What Windows does differently from `mmap`:**
- `VirtualAlloc` with `MEM_RESERVE` takes address space and nothing else. A reserved page is **not accessible** until a `MEM_COMMIT` names it. Touching it raises an access violation, `0xC0000005`.
- The Go runtime does not turn that into a panic. For an address above the first page it prints *"unexpected fault address"* and *"fatal error: fault"*, then exits the process (`runtime/signal_windows.go:sigpanic`). So a missing commit kills the host process rather than failing an assertion.
- On unix, the kernel commits a page when it is first touched. On Windows the engine has to commit it, and *"commit on grow"* is a call the engine makes.

**The route is stdlib-only.** `syscall.VirtualAlloc` does not exist on any GOOS. `GOOS=windows go doc syscall` lists `VirtualLock` and `VirtualUnlock`, and no allocator. `syscall.NewLazyDLL` reaches `kernel32.dll`'s `VirtualAlloc` and `VirtualFree` with no cgo, and [ADR 0005](0005-tooling-gates.md) keeps the engine's `go.mod` dependency-free, so `golang.org/x/sys/windows` is out of reach.

**The ordering question** is the one #674 names: a descriptor visible to any agent must never name a page that is not committed.
- [ADR 0058](0058-the-memory-image-is-published-through-an-atomic-pointer-because-reachability-is-not-a-spawn-time-property.md) publishes a memory's bytes through one atomic pointer. An agent that loads the image may touch every byte of it at its next instruction.
- [ADR 0073](0073-grow-refuses-to-relocate-when-a-sibling-agent-could-hold-the-old-image-and-the-boundary-accessors-take-the-growth-lock.md) runs `grow` under the memory's growth lock, and the boundary accessors read under its read side.

## Options

**(A) Reserve with `PAGE_NOACCESS`; commit the minimum at allocation and each grown range at growth, before the image naming it is published.** Chosen.
- *Keeps:* M-1's sentence literally. The reservation is address space, the commit names exactly the pages the guest asked for, and nothing is copied.
- *Costs:* one `VirtualAlloc` call per successful grow on Windows, inside the growth lock. A new failure mode, a refused commit, which needs a path and a counter. A field on `memory`, because the reslicing arm must know whether its capacity is a reservation. A seam that unix must not pay for.

**(B) Reserve and commit the whole extent in one call (`MEM_RESERVE|MEM_COMMIT`).**
- *Keeps:* the unix shape: `grow` is a bare reslice, with no Windows-only call.
- *Costs:* Windows charges committed memory against the system commit limit (RAM plus page file) whether or not it is touched; it does not overcommit. Rule 2 of ADR 0076 reserves just under 4 GiB for every memory with no declared max, so a few hundred live memories, which `internal/spec` holds, would exhaust the commit limit of a CI runner. That is ADR 0076's rejected property, *"commits what it reserves"*, in the operating system's accounting instead of the allocator's. Rejected.

**(C) Commit on fault, from a vectored exception handler.**
- *Keeps:* a bare reslice, and commit on first touch, as on unix.
- *Costs:* a callback registered through `syscall.NewCallback` runs inside the Go runtime's own exception path, which already handles every access violation in the process. A handler that misclassifies a fault commits memory nobody asked for, and one that throws loses the runtime's diagnostics. Rejected: it trades one call per grow for a process-wide handler.

**(D) Raise `sharedReservePages` on the fallback** (#1165's option 2). It re-buys the `needzero` cost ADR 0051 measured, and it only moves the ceiling. M-1 stays unmet. Rejected.

**(E) `golang.org/x/sys/windows`.** It would supply the constants and `NewLazySystemDLL`, and nothing the stdlib route lacks. Rejected by ADR 0005.

**(F) Leave Windows as a stated non-conformance** (#1165's option 3). Foreclosed by Scott's reason for #674.

## Choice

**(A).**

### 1. The primitive

`internal/interp/reserve_windows.go`, built on `windows && !burroughs_noreserve`:
- `mapReservation` calls `VirtualAlloc(nil, n, MEM_RESERVE, PAGE_NOACCESS)` and builds the `[]byte` over the base with `unsafe.Slice`, at the reserved length.
- `unmapReservation` calls `VirtualFree(base, 0, MEM_RELEASE)`, which releases the whole reservation. `releaseMapping` already passes the full extent, so the base is the reservation's own.
- The five constants are declared by hand from their `winnt.h` values: `MEM_COMMIT` `0x1000`, `MEM_RESERVE` `0x2000`, `MEM_RELEASE` `0x8000`, `PAGE_NOACCESS` `0x01`, `PAGE_READWRITE` `0x04`.
- **`syscall.NewLazyDLL("kernel32.dll")` is not subject to the DLL search-path caveat its documentation states.** The stdlib registers `kernel32.dll` as a system DLL (`syscall`'s own `modkernel32` is `NewLazyDLL(sysdll.Add("kernel32.dll"))`), and `syscall.LoadDLL` loads a registered name from System32 only. The runtime has the same DLL mapped before `main` runs.

### 2. The commit seam

`commitReservation(bs []byte, from, to uint64) bool` commits bytes `[from, to)` of the reservation whose base is `bs`'s, and reports whether the host agreed.
- **On Windows it is a package variable** whose value calls `VirtualAlloc(base+from, to-from, MEM_COMMIT, PAGE_READWRITE)`. An empty range commits nothing and succeeds, because `(memory 0)` is legal and a zero-page grow is too. A variable, for `reserveMapping`'s reason: the refusal arms and the ordering are reachable by a witness only if a test can stand in for the primitive. The indirect call costs nothing next to the system call behind it.
- **On unix and on the fallback ports it is a function that returns `true`**, and the compiler inlines it. Both call sites fold away, and Consequences says how that was checked.

### 3. Where it is called, and the order

- **`internal/interp/memory.go:allocate`**, on the mapping arm, commits `[0, n)` before it returns the slice. `newMemory` publishes the first image only after `allocate` returns, so no agent can load an image whose minimum is uncommitted.
- **`internal/interp/memory.go:memory.grow`**, on the reslicing arm, commits `[len, n)` before `m.img.Store`. The whole of `grow` runs under the growth lock, so the commit is inside ADR 0073's section: a concurrent `grow` cannot publish a range that this one has not yet committed, and the boundary accessors, which hold the read side, never observe a commit in progress. Under ADR 0058, the agent that loads the new image synchronises with the store, and the store follows the commit in the grower's program order, so every page the loader can index was committed before it could see the length.
- **Only a mapped memory commits.** A new field, `memory.mapped`, is set by `newMemory` from `allocate`'s `mapped` return, once, before the memory is reachable. `noMove` cannot answer the question: a shared memory on the fallback is marked too, and its capacity is Go heap that needs no commit.

### 4. A refused commit

Windows can refuse a commit when the commit limit is reached. The failure is counted on a new counter in `internal/interp/reserve.go`, `reservationCommitRefused`, at both sites:
- **At allocation**, the reservation is released and the memory takes the Go allocator's fallback, as a refused mapping does, so `reservationUnavailable` moves too. *"Asked and did not get"* stays true of every memory on the fallback, and the new counter says why.
- **At growth**, `grow` returns `-1` and publishes nothing, which the spec's failure value allows. The counter makes it distinguishable from the two engine limits already named (`growthRefusedPastReservation`, `growthRefusedWithASiblingAgent`).

### 5. Build tags and the port record

- `internal/interp/reserve_other.go` narrows to `!(unix || windows) || burroughs_noreserve`. Its population becomes `js`, `plan9` and `wasip1`, and `burroughs_noreserve` builds on every port.
- ADR 0076's fenced non-conformant list drops `windows`, in the implementation's commit rather than this record's, because the list is held to the build tags and agrees with them only once the code exists. `internal/testenv:TestTheNonConformantPortsAreTheOnesWithoutAMapping` classifies `reserve_windows.go` as the mapping path beside `reserve_unix.go`, so the list stays derived.
- **The `build` target keeps a compile of `reserve_other.go`.** Its `GOOS=windows GOARCH=amd64` cross-compile now selects `reserve_windows.go`, which leaves `reserve_other.go` compiled by nothing in the gate. A second cross-compile, the same port with `-tags burroughs_noreserve`, compiles it. It is the Windows race job's own build, so it is one build that is already in use, not a new oracle.
- `internal/interp/reserve_unix_test.go` becomes `reserve_mapped_test.go`, on `(unix || windows) && !burroughs_noreserve`. Its three tests assert the mapping path, which Windows now has. Under `burroughs_noreserve` there is no mapping path on any port, so the file's own rule (*"a port where the mechanism is absent should have no test"*) excludes it there.

### 6. The Windows lane

- **The race job keeps the Go heap**, so every `go test` step in it gains `-tags burroughs_noreserve`. Until now it needed no tag, because `reserve_other.go` was the Windows default. It is the only race lane where guest memory is on the Go heap for a fixture that is not heap-backed, and it found #975 and #983 that way.
- **A new non-race job runs the default path**, the whole module, with the same corpora. It is measured, not a gate, as the workflow's other job is.

## Consequences

- **§8 M-1 is met on Windows by mechanism,** and the port record says so. #1165's population on the Windows default path is empty: a shared memory's reservation is its declared max, and `sharedReservePages` is not consulted.
- **What the claim rests on, which is #674's third condition.** Two kinds of fact, stated separately:
  - *Measured on CI:* the file selection, by cross-compilation, and the correctness of the commits, by the witnesses below on the Windows lane.
  - *Argued, not measured:* the cost shape. ADR 0076's arm F has no Windows row. The fleet has no Windows measurement host, and a CI runner is not one. The argument is that a grow is one commit call over the grown range, whose cost does not depend on the memory's current size. That is a claim from the mechanism, and the record says so.
- **On Windows the hardware enforces the committed bound.** An engine access past a memory's length faults there, where on unix it reads the reservation's zero pages. That is stricter, and it is what makes the neuters below observable. No software bounds check is removed because of it.
- **A committed range draws on the commit limit.** A guest that grows a memory consumes commit charge, as an allocation would. A refusal is a `-1` from `grow`, counted.
- **The race job's three cap-bound failures stay.** The race job keeps the fallback, and on the fallback the 128-page cap is unchanged. `TestGoRuntimeTortureSuite` and the two C3 tests are expected to pass on the new job and keep failing on the race job. So their rows in `.github/windows-triage.tsv` are still needed after this lands, while they cite #1165 and #674. That is Not decided here.
- **Witnesses, with their neuters pre-registered.** The two child-process witnesses run the engine in a child, so that an access violation is a verdict the parent reports, naming the last step the child began. **None of these neuters had been run when this was accepted;** the postscript below records their runs. The fleet has no Windows host, and the chair runs them on the Windows lane. Until then the Windows witnesses had not been watched failing, which is the condition for trusting them ([controls.md](../laws/controls.md#a-control-isnt-born-until-it-has-been-watched-die)).
  - `TestAReservationsMinimumIsCommittedAtAllocate` (Windows): a mapped memory of 2 pages reserving 1024, read and written at both ends of its minimum. *Neuter:* `allocate` returns the mapping without committing it. The test fails with *`the child died with an access violation (0xC0000005) at step "read the minimum's first byte"`*.
  - `TestAGrownReservationIsCommittedBeforeItIsPublished` (Windows): a shared memory of 1 page reserving 1024, grown to 2, to 129 and to 200 pages, each grown range written at its first byte, read as zero to its end, and written at its last. The child replaces `commitReservation` with a wrapper that records the published length at each commit. *Neuter 1:* `grow` publishes without committing. The test fails with *`the child died with an access violation (0xC0000005) at step "write page 1, the first page grown into"`*. *Neuter 2:* the commit moves after `m.img.Store`. No access faults, because the commit still precedes the write. The test fails with *`commit-witness: FAIL: the range [65536, 131072) was committed while the published image was already 131072 bytes long`*.
  - `TestARefusedCommitFailsTheGrowAndSendsAllocateToTheFallback` (Windows, in-process, because a refused commit touches nothing): with `commitReservation` refusing, `newMemory` takes the fallback, and a `grow` of a mapped memory returns `-1` with its length unchanged. *Neuter:* `grow` ignores the refusal and publishes. The test fails with *"grow returned 1 after its commit was refused"*.
  - `TestASharedMemoryGrowsPastTheFallbacksCapOnTheDefaultPath` (#1165; every port with a mapping, so it runs on the dev box): a shared memory declaring 512 pages grows from 1 to 129 on the default path. **Its neuter runs beside it every time:** the same memory with `reserveMapping` refused must return `-1` at the cap, counted by `growthRefusedPastReservation`. Without that arm, the default arm's pass would not show that 129 pages is past anything.
  - **Must not move:** every test in `reserve_mapped_test.go`, `reserve_test.go`, `memory_test.go` and `reservechurn_test.go`, and `internal/testenv:TestTheNonConformantPortsAreTheOnesWithoutAMapping`.
- **The forecast, pre-registered (P):** no `growbench`, `membench` or `invokebench` row rises more than 2% on janus (linux/amd64). Its basis: on unix the seam is a constant `true`, so `allocate` and `memory.grow` should compile to the same code they compile to today, and `newMemory` gains one byte stored at construction. The object-code comparison is reported in the PR, beside the A/B. The falsifying observation is any such row rising more than 2% in the janus A/B, which the chair takes.

## Not decided here

- **The three cap-bound rows in `.github/windows-triage.tsv`.** They stay needed by the race job after this lands. Whether the race job skips those three tests under `burroughs_noreserve`, or the rows move to a new issue naming the fallback's cap on that lane, is the chair's call. Shutting #1165 and #674 while the rows cite them turns `scripts/triagecheck.sh` red.
- **Reservations under `-race` on Windows.** [ADR 0113](0113-a-reservation-is-mapped-at-a-high-base-address-because-under-race-the-heap-must-live-in-a-fixed-band-that-a-kernel-placed-mapping-can-occupy.md)'s hazard, a fixed race-heap band that reservations can fill, is unmeasured on Windows, which places a reservation at the lowest free address unless told otherwise. No lane runs it.
- **A measured arm F on Windows**, which needs a Windows measurement host.
- **§8 M-2's decommit on Windows** (`MEM_DECOMMIT`), which is M-2's own question on every port.
- **Committing ahead of the guest**, in chunks larger than the grown range, to amortise the call. Not measured, so not taken.
- **The README's platform line, and whether the Windows workflow becomes a gate.** Both stay where `.github/workflows/windows.yml`'s header puts them.
- **`plan9` and the wasm ports,** which stay on the fallback and on ADR 0076's list.

## Postscript (2026-12-04): the neuters ran, the forecast held, and the three rows cite #1494

**Recorded by the chair, before merge, in the PR that implements this decision ([#1489](https://github.com/scttfrdmn/burroughs/pull/1489)).**
- **The Windows lane, unneutered** (run 47283775460, at 12d7d077): all four witnesses pass on `windows-reserve`, and the three cap-bound tests are absent from its failures.
- **The four neuters**, each a one-patch dispatch of a throwaway `stress.yml` on `windows-latest`, at 1b3291e5. Each failed with the message registered above:
  - `allocate` uncommitted (run 47292679837): `TestAReservationsMinimumIsCommittedAtAllocate`, at step *"read the minimum's first byte"*;
  - the commit after the `Store` (run 47292679837): `TestAGrownReservationIsCommittedBeforeItIsPublished`, *"the range [65536, 131072) was committed while the published image was already 131072 bytes long"*;
  - the refusal ignored (run 47292679837): `TestARefusedCommitFailsTheGrowAndSendsAllocateToTheFallback`, *"grow returned 1 after its commit was refused"*;
  - `grow` uncommitted (run 47293014765, the witness alone): `TestAGrownReservationIsCommittedBeforeItIsPublished`, at step *"write page 1, the first page grown into"*.
- **One registration was incomplete about attribution.** With the whole witness set in one invocation, the uncommitted-`grow` neuter is first touched by the in-process `TestASharedMemoryGrowsPastTheFallbacksCapOnTheDefaultPath`, and the test binary dies with `fatal error: fault` before the named witness reports. The defect still fails the job, so the witness set is not vacuous under it. But the summary would have named a crash rather than a step, so the workflow's commit-witness step now runs the two child-process witnesses in their own invocation first.
- **The forecast (P) held.** janus `measured` tasks 301, 302 and 303, base 341d98d6, head 12d7d077, all three arms on go1.26.11: no row of `growbench`, `membench` or `invokebench` rose significantly, and the largest point-estimate rise was +0.76% at p=0.796. The geomeans are in #1489.
- **The rows, decided:** the three cap-bound rows in `.github/windows-triage.tsv` cite [#1494](https://github.com/scttfrdmn/burroughs/issues/1494), the race lane's fallback cap. Skipping the tests on the race job was rejected, because that lane is the only one with guest memory on the Go heap.
