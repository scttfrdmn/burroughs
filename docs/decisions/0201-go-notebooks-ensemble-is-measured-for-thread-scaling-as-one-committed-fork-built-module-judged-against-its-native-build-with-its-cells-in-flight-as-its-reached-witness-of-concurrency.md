# 0201 — go-notebook's ensemble is measured for thread scaling as one committed fork-built module, judged against its native build, with its cells in flight as its reached-witness of concurrency

Date: 2026-12-23 · Status: **accepted**, as C2 of the v0.25.0 plan
([#1845](https://github.com/scttfrdmn/burroughs/issues/1845), row
[#1854](https://github.com/scttfrdmn/burroughs/issues/1854)). Scott approved that plan in plan mode on 2026-12-22.
Its C2 row reads: *"Burroughs's side: a witness that runs the committed fork-built notebook through `burroughs run
--env GOMAXPROCS=N -- --headless --json`, judged against native --json, with --serial and GOMAXPROCS=1 as neuters.
Prerequisite: the fork's base builds a go 1.27.0 module, checked outside any checkout."* This records the method
that row needed.
- **Provenance:** the approval was given in plan mode and has no comment to cite, so commits resting on it are
  `Ratio-Class: carried`.
- **What it does not touch:** no contract text changes, no public symbol is added, and no stamped ADR is reversed.
  [ADR 0199](0199-threads-are-measured-on-one-fork-built-artifact-written-here-that-computes-three-of-the-games-benchmarks-at-gomaxprocs-1-2-4-and-8-with-a-chunk-count-as-its-reached-witness-and-one-host-core-as-its-neuter.md)'s
  method, runner and figure stand. Its Consequences named this record as the reuse of its runner, *"when its
  prerequisite holds"*.
- **Two departures from the row's words, taken here and reported as taken:**
  - **The build's analysis runs on stock Go.** Only the compile is the fork's. The Context says why.
  - **turing's row bands are not used.** go-notebook's session measured no gain from them at 96×96, so the workload is
    the ensemble notebook alone. That repository's changes are its own.

## Context

**go-notebook's half is merged,** in scttfrdmn/go-notebook#259 at `7cfc325183c754748c14f3d587e43e70bf8fba94`, as its
own session reported on #1854:
- **A `wasip1` target:** `notebook build --target=wasip1` builds the notebook's native generated main as one batch-only
  WASI module, taking `--headless`, `--json`, `--set` and `--serial`.
- **A stats line:** with `NOTEBOOK_STATS=1`, a headless run prints `{"event":"stats","peakInFlight":N,...}` on
  stderr. `peakInFlight` is the most cells the scheduler had in flight at once.
- **The ensemble notebook:** eight Gray-Scott regimes as eight sibling cells on one level of the graph, so one wave
  fans out eight ways. Its leaf `n` is the step count.
- **FMA:** every product in the kernel is wrapped in `float64()`, which forbids FMA fusion. So its native and `wasip1`
  outputs are bit-identical. With the wrappers stripped, they differed in 9 of 10 cells.

**The prerequisite holds for the compile and fails for the CLI.** The fork's base is Go 1.28 in development, so it
compiles a `go 1.27.0` module. But `notebook build` runs `go` from PATH for two things: its portability analysis and
the compile.
- **The analysis fails on the fork.** It loads the notebook through `go/packages`, and a CLI built with go1.27 cannot
  type-check the fork's go1.28-devel standard library: 120 load errors, *"package requires newer Go version go1.28"*.
- **The failure reads as a portability verdict.** The gate counts a cell it cannot find as blocked, so it reported every
  cell as *"transitively touch net or os/exec"*.
- **The CLI cannot be built with the fork either.** x/tools v0.54.0 needs `go/types/exportdata`, which the fork's
  standard library lacks.

That finding was sent to go-notebook's session.

**`peakInFlight` measures concurrency, not parallelism.** go-notebook's session measured this natively: at GOMAXPROCS=1
it still reads 8, because async preemption interleaves the cells, and only the wall time collapses. D2 found the same
of threads012's rendezvous on a time-slicing host ([#1857](https://github.com/scttfrdmn/burroughs/issues/1857)).
On the fork, though, *"a goroutine that neither allocates nor yields is descheduled only when a stop-the-world is
requested"* (C1's PROVENANCE). A cell that allocates could in principle give its P to another cell at a collection.
Measured, at GOMAXPROCS=1 `peakInFlight` read 1 in 30 of 30 runs at n=10 (darwin/arm64, under a load average of about
16). So on this fork a cell, once running, ran to completion, as on stock `wasip1`.

**An exploratory run** (#1854, darwin/arm64, unqueued, under load) gave native's stdout byte for byte:
- at n=300, at GOMAXPROCS 1, 2, 4 and 8 and under `--serial`;
- `peakInFlight` read the width, and 1 under `--serial`;
- the wall time fell from 72.8 s at width 1 to 12.4 s at width 8.

## Decision

### The artifact

**One module, `internal/wasi/testdata/c2ensemble/ensemble.wasm`, committed with PROVENANCE beside it.**
- **The source:** go-notebook's `examples/ensemble` at the commit above, cloned into a scratch directory outside any
  checkout. Its build clock is pinned as `scripts/notebook-fetch.sh` pins it, so two builds are byte-identical.
- **The build:**
  - **The CLI** is built with stock go1.27.3.
  - **`notebook build --target=wasip1`** runs with a `go` shim first on PATH. The shim sends the one
    `go build -overlay=…` that compiles the generated main to the fork's `bin/go`, under `GOEXPERIMENT=burroughsspawn`.
    It sends everything else to stock go1.27.3, the analysis's `go list` included. Both run with `-trimpath`.
  - **PROVENANCE records the shim's text,** the fork's commit, both toolchains, and the two builds' `cmp`.
- **Why it is committed,** when ADR 0199 wrote its own source rather than commit a fork-built module of upstream source:
  - the row asks for *"the committed fork-built notebook"*;
  - the fork's toolchain is built from a private tree that no runner and no lab host has, so only a committed module
    runs anywhere but here;
  - go-notebook is the consumer this phase serves, under the same owner and licence (Apache 2.0, © 2026 Scott
    Friedman), whose NOTICE PROVENANCE carries;
  - it is not a reference suite. ADR 0196 fetches go-notebook at run time for Set P because every arm there builds it
    from source with stock Go. This module has one builder.
- **Its cost** is 12,662,407 bytes in the repository. p3net's 11,376,226-byte module is the precedent.

### The oracle

**go-notebook's native build, stock go1.27.3, of the same commit with the same pinned clock.** Its `--headless --json
--set n=N` stdout is committed byte for byte at n=10, the witness's size, and at n=300, the timed size.
- **A Wasm module's output does not depend on its host,** so the committed native output is the oracle on every host,
  janus included. janus has no network to build go-notebook natively.
- **The output carries go-notebook's provenance object,** and every target reads the same values:
  - `"dirty": true`, from the clock pin;
  - `"goVersion": "go1.27.3"`, the CLI's, not the fork compiler's.
  PROVENANCE says both.

### The reached-witness

Two marks, each recorded on every run:
1. **`peakInFlight`,** from the notebook's stats line.
   - At width 1 it is 1 on this fork, and that is asserted, on the population in the Context. A run that reads more
     fails naming the premise.
   - At width 2 or more it shows cells in flight at once: concurrency, §2 reached.
2. **The engine's `PeakExecutingAgents`,** in the in-tree witness. It is logged on every row and not asserted.
   - **This record first set a floor of 2 at width 4.** The witness's own width-1 row read 2, because the
     scheduler's own Ms execute guest code too, so that floor would have passed on the neuter row.
   - **Against `peakInFlight` it cannot be asserted either.** A cell allocates, and a collection stops the world, so
     a cell in flight is not always on an executing M.

**Both marks show concurrency, and neither shows parallelism.** That was measured with C1's serialising neuter, never
committed: a one-slot semaphore at the five places `world.executing` moves, so that one agent executes at a time
(darwin/arm64, 2026-12-23, at n=10).
- Every row passed, with native's stdout.
- At width 4, `peakInFlight` read 3, the engine's mark 4, and the row took 3.06 s, against width 1's 3.11 s. A
  collection's stop-the-world parks the M running a cell mid-cell, and the slot passes to an M that starts another.
- So cells were in flight at once, and no two ran at once. C1's in-tree witness is the one that fails under this
  neuter, because its chunks do not allocate.

A measured run at width 2 or more counts as a figure of parallelism only if its `peakInFlight` is at least 2. That is
necessary, not sufficient. The speedup, with pin8 as its neuter, is the claim about cores.

### The neuters

1. **`--serial`,** the row's neuter and C2's own. The notebook runs one cell at a time. `peakInFlight` is 1, and the
   stdout is unchanged.
2. **Width 1,** the row's other neuter. `peakInFlight` is 1, and the stdout is unchanged. It is the baseline every
   speedup is read against.
3. **One host core, `pin8`,** ADR 0199's, in the measured run only.

### The measurement

**ADR 0199's runner,** `scripts/xthreads.sh` and `internal/spec/xbench`'s `threads` command, gains the notebook as a
fourth program, `ensemble`. A `--programs` list chooses what runs, and C1's three are its default, so C1's invocation
is unchanged.
- **Its arms:** procs1, procs2, procs4, procs8 and pin8.
- **Output first:** n=10 and n=300 are each checked against the committed native output before anything is timed.
  The check also runs `--serial` at width 8 and n=10, where the mark must be 1.
- **Timing:** it is timed at n=300, in interleaved, rotated rounds across its arms, with benchstat against procs1.
- **No threshold is pre-registered,** as for C1. The figure is recorded and not judged.
- **It runs on janus's `measured` slot as its own task,** `--programs ensemble`, after tasks 398 (B3) and 399 (C1).
  Task 399 was queued before this program existed, so it times C1's three alone.

### The in-tree witness

A test in `internal/wasi` runs the committed module at n=10 through `Run`, in three configurations:
- **width 1:** stdout equals the committed native output, and `peakInFlight` is 1;
- **width 4:** stdout equals it, and `peakInFlight` is at least 2;
- **`--serial` at width 4:** stdout equals it, and `peakInFlight` is 1.

**Under `-race` only the width-4 row runs.** The two neuters' subject is the guest, as clause 3's guest-logic arms'
is, and they run over the engine paths the width-4 row already exercises. Through a race-built CLI at n=10, width 1
took 51 s and width 4 took 27 s.

**On Windows's race job it runs out of memory,** at the `burroughs_noreserve` fallback's 128-page cap on a shared
memory, as the other multi-M Go guests do. `.github/windows-triage.tsv` maps it to
[#1494](https://github.com/scttfrdmn/burroughs/issues/1494), and it passes on the reservation-path job (#1878).

## The figure, as measured (janus, 2026-12-24)

**The notebook falls from 135.46 s at width 1 to 19.72 s at width 8 at 300 steps, a 6.87× speedup, and pin8 is
2.13% slower than width 1.** Posted with its provenance on
[#1854](https://github.com/scttfrdmn/burroughs/issues/1854) (comment 8035389299).
- **Where:** janus.local, group `measured`, task 400, from main at 37f31670, after tasks 398 and 399. Only the task
  itself was running at its start and at its rounds' end.
- **Output first:** `1 program(s) agree with stock Go on 5 arm(s)`. Every arm matched the committed native output at
  10 and 300 steps, and `--serial` at width 8 read a mark of 1.
- **Rounds:** 10, interleaved and rotated. Every comparison is p=0.000 at n=10.

| arm | seconds | speedup against procs1 |
|---|---:|---:|
| procs1 | 135.46 | |
| procs2 | 71.66 | 1.89× |
| procs4 | 37.07 | 3.65× |
| procs8 | 19.72 | 6.87× |
| pin8 | 138.3 | +2.13% slower |

- **The reached-witness:** `peakInFlight` equalled the width on all 50 timed runs, and read 8 on every pin8 run.
- **The neuter:** under pin8 eight cells were in flight on one core and the run was slower. So `peakInFlight` is
  concurrency, as this record says, and the speedup is the cores'.
- **Beside C1** (task 399, [ADR 0199](0199-threads-are-measured-on-one-fork-built-artifact-written-here-that-computes-three-of-the-games-benchmarks-at-gomaxprocs-1-2-4-and-8-with-a-chunk-count-as-its-reached-witness-and-one-host-core-as-its-neuter.md)),
  whose chunks neither allocate nor yield, the widths give 1.90×, 3.66× and 6.77×. The notebook's cells allocate, and
  it gives 1.89×, 3.65× and 6.87×.

## Consequences

- **C2's figure is about one notebook shape:** eight compute-bound sibling cells on one level. It says nothing about a
  notebook whose levels are narrow, or whose cells allocate heavily.
- **Set P's `turing` is unrelated.** It is a stock single-threaded build, and its subject is v5's tier.
- **Moving go-notebook's pin is its own slice:** a rebuilt module, a new PROVENANCE, and new committed outputs.
- **The shim stays the record's** until go-notebook's CLI can analyse with one toolchain and compile with another, which
  is that repository's call.
