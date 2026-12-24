# 0199 — threads are measured on one fork-built artifact, written here, that computes three of the Game's benchmarks at GOMAXPROCS 1, 2, 4 and 8, with a chunk count as its reached-witness and one host core as its neuter

Date: 2026-12-23 · Status: **accepted**, as C1 of the v0.25.0 plan
([#1845](https://github.com/scttfrdmn/burroughs/issues/1845), row
[#1853](https://github.com/scttfrdmn/burroughs/issues/1853)). Scott approved that plan in plan mode on 2026-12-22.
Its C1 row reads *"Benchmarks-game programs built by the fork, at GOMAXPROCS 1, 2, 4 and 8, on one artifact. Oracle:
stock Go's output, hashed where it is floating point. Reached: a guest-side high-water count of chunks in flight,
taken at chunk entry. Neuter: at GOMAXPROCS=1 the count and the speedup collapse while the output stays equal"*, and
this records the method that row needed.
- **Provenance:** the approval was given in plan mode and has no comment to cite, so commits resting on it are
  `Ratio-Class: carried`.
- **What it does not touch:** no contract text changes, no public symbol is added, and no stamped ADR is reversed.
  [ADR 0196](0196-v5-is-measured-end-to-end-on-two-program-sets-against-the-interpreter-and-wazeros-compiler-with-both-thresholds-pre-registered-and-a-layout-floor-on-every-run.md)'s
  sets, arms and thresholds are unchanged. Its anti-pass item 5 names this record as where a multi-threaded shape is
  measured.
- **One departure from the row's words, taken here and reported as taken:** the programs are written here, not taken
  from the Game. The Context says why.

## Context

**Threads have never been measured for throughput.** The records show parallelism only at places: threads012's
rendezvous ([#1448](https://github.com/scttfrdmn/burroughs/issues/1448)) and the engine's exact count of agents
executing guest code at once (`Instance.PeakExecutingAgents`). This is the first throughput figure.

**The Game's parallel Go programs choose their own parallelism.** At the commit `scripts/game-fetch.sh` pins, the
source archive holds 27 Go programs for ADR 0196's seven benchmarks. Read on 2026-12-23:
- **mandelbrot:**
  - `.go-2` calls `runtime.GOMAXPROCS(pool)` with `pool = 8`;
  - `.go-3` and `.go-4` set `pool` to twice `runtime.NumCPU()` and call `runtime.GOMAXPROCS(pool)`;
  - `.go-6` calls `runtime.GOMAXPROCS(pool)` with `pool = 4`.
- **spectral-norm:**
  - `.go-2` sets its worker count to twice `NumCPU()` and calls `runtime.GOMAXPROCS` with it;
  - `.go-4` fixes `nCPU = 4` and calls `runtime.GOMAXPROCS(nCPU)`.
- **fannkuch-redux:** `.go-2` calls `runtime.GOMAXPROCS(256)`, and `.go-3` calls `runtime.GOMAXPROCS(4)`.
- **binary-trees:** `.go-5` calls `runtime.GOMAXPROCS(4)`. `.go-2` and `.go-3` leave it alone, but they are
  allocation-bound, ADR 0196's anti-pass item 2.
- **k-nucleotide:** the four parallel programs leave it alone, but size their fan-out by `NumCPU()` or by the frame
  lengths, and their work is map updates, also anti-pass item 2.
- **n-body and fasta:** n-body's three programs have no fan-out. fasta's two draw every random number from one
  serial generator. They fan out only each block's conversion, size themselves by `NumCPU()`, and write their output
  in order, which is the I/O shape.

So a Game program run *"at GOMAXPROCS 1, 2, 4 and 8, on one artifact"* either overrides the environment's value with
its own or is a shape the anti-pass list excludes. On the fork's `wasip1` build, `NumCPU()` reports 2, the least that
gives the scheduler a second P, whatever the host has. So a program that sizes itself by `NumCPU()` runs at the same
width on every host.

**Two more reasons the programs cannot be the Game's own:**
- **The reached-witness is guest code.** A count of chunks in flight is taken inside the program, and the Game's
  source has no such count. Adding one changes the program, and the figure would then not be the Game's.
- **The artifact is committed.** The fork's toolchain is built from its own private tree, which no runner and no lab
  host has. So a fork-built module must be committed to be run anywhere but here, as threads012's is. A fork-built
  module of the Game's source is the Game's source compiled. ADR 0196 fetches that source at run time and never
  commits it, by `CLAUDE.md`'s rule for upstream material.

**What makes a chunk count a parallelism witness.** On the fork, *"nothing deschedules a goroutine that neither
allocates nor yields unless a stop-the-world is requested"* (threads012's guest, `internal/wasi/testdata/threads012/guest.go.txt`).
A chunk that allocates nothing and calls nothing keeps its P from its entry to its exit. So two chunks in flight at
once are two Ms inside guest code over overlapping intervals: §2's threads, reached. That shows concurrency, not that
two host cores ran at once. A host can time-slice two OS threads on one core, so the speedup is the claim about
cores, and a neuter is needed for it, not only for the count.

## Decision

### The artifact

**One module, `c1threads.wasm`, from one source written here (`guest.go.txt`), computes three of the Game's
benchmarks:** mandelbrot, spectral-norm and fannkuch-redux. Its first argument names the benchmark and its second
the size.
- **Why these three:** each is compute-bound and splits into independent chunks. The other four are serial (n-body),
  I/O-shaped (fasta), or allocation- or map-bound (binary-trees and k-nucleotide, anti-pass item 2).
- **Each computes the Game's function and prints the Game's output format.** At the Game's test size (200, 100 and
  7), its stock-Go native output is byte-identical to the Game's expected-output file at the pinned commit. That is
  checked once, when it is built, and recorded in its PROVENANCE. The expected outputs are never committed.
- **Built by the fork:** `GOEXPERIMENT=burroughsspawn GOOS=wasip1 GOARCH=wasm` with the fork's own `bin/go`, and
  `-trimpath`. It is built twice in a scratch directory outside any checkout, compared by `cmp`, and committed with
  PROVENANCE beside its source, as threads012 is.
- **One artifact for every width:** the module never calls `runtime.GOMAXPROCS(n)`. Its width is the `GOMAXPROCS`
  environment variable, passed by `burroughs run --env GOMAXPROCS=N`, which the fork's `wasip1` runtime reads at
  `schedinit`.

### The program's shape

- **Eight workers, whatever the width.** A run starts 8 worker goroutines that take chunk indices from one atomic
  counter until none are left. The worker count does not follow `GOMAXPROCS`, so at width 1 the eight workers exist
  and the count of 1 is observed, not built in.
- **Chunks:**
  - **mandelbrot:** one row of the image;
  - **spectral-norm:** a block of rows of one matrix-vector product, with one fan-out per product;
  - **fannkuch-redux:** a block of permutation indices, started from its first index's permutation.

  Each run has many more chunks than workers.
- **A chunk allocates nothing and calls nothing.** It writes into a slot of a buffer allocated before the fan-out,
  and its loops are written inline, with no call the compiler would emit. So it keeps its P from its entry to its
  exit.
- **Output does not depend on the schedule.** Each chunk writes only its own slot. Every reduction runs after the
  fan-out, serially, in index order: spectral-norm's dot products, and fannkuch-redux's checksum and maximum. So the
  output is the same bytes at every width, and equal to stock Go's.
- **stdout carries only the benchmark's output,** written once at the end. **stderr carries the reached-witness:**
  the most chunks in flight at once, the worker count, and `runtime.GOMAXPROCS(0)`.

### The reached-witness

At chunk entry a worker adds 1 to an in-flight count and raises a high-water mark to the new value by
compare-and-swap. At exit it subtracts 1. Neither is a call: both are atomic intrinsics.
- **At width 1** the mark is 1 on every run. A chunk entered keeps the only P until it exits.
- **At width ≥ 2** a run's figure counts only if its mark is at least 2. A run whose mark is 1 at width ≥ 2 is
  reported beside its figure. It is not a figure of parallelism.

### The neuters

1. **Width 1 (the row's neuter):** the same artifact at `GOMAXPROCS=1`. Its mark is 1, its output is equal, and it
   is the baseline every speedup is read against.
2. **One host core, `pin8`:** the same artifact at `GOMAXPROCS=8`, with the host process confined to one core by
   `taskset -c 0` on janus. Its expected reading: its mark may exceed 1, because the host time-slices the Ms
   mid-chunk, and **no program runs faster than at width 1 at benchstat's p < 0.05**. If it does, the speedup is not
   the cores' and the figure is not recorded as a thread-scaling figure. This neuter is what tells the count's claim
   (concurrency, §2 reached) from the speedup's (cores).

### The measurement

- **Where:** janus.local's `measured` group, through `scripts/xcheck-amd64.sh`, as ADR 0196's runs are, with
  `scripts/labprov`'s provenance (host, group, task, and the tasks running at submit).
- **Arms:** five, all running the same engine binary on the same module: `procs1`, `procs2`, `procs4`, `procs8` and
  `pin8`. One engine binary means no layout confounder between arms, so no pad arm is needed (ADR 0196's layout floor
  exists for two binaries).
- **Output first:** every arm runs every benchmark at the Game's test size and at the timed size. Each output is
  checked against stock Go's native output from the same source, built and run on the measuring host. Only then is
  anything timed. A disagreement stops the run.
- **Rounds:** interleaved and rotated as ADR 0196's are, with the round count a multiple of the arm count. Each run
  is one process. The host process keeps its default `GOMAXPROCS`, except `pin8`'s single core.
- **The figure:** benchstat over `procs1` against each other arm, per benchmark, with each run's mark recorded beside
  it. **No threshold is pre-registered.** This is the first figure, recorded and not judged, and closing condition 5
  of #1845 asks for it recorded with its reached-witness and its neuter.
- **Timed sizes** are chosen so that `procs8` takes at least 1 s, ADR 0196's floor, and are sized before the run.

### The in-tree witness

A test in `internal/wasi` runs the committed module at the Game's test sizes, through `Run`, at `GOMAXPROCS=1` and at
`GOMAXPROCS=4`:
- every output's SHA-256 equals stock Go's, committed in the test;
- at width 1, the mark is 1;
- at width 4, the mark is at least 2, and the engine's `PeakExecutingAgents` is at least the mark.

A run that cannot meet the mark at width 4 fails naming it. The population the test's bound was sampled against is
recorded beside it, as threads012's is.

## The build, as measured (darwin/arm64, 2026-12-23)

- **The outputs:** at the Game's test sizes, stock Go's native build (go1.26.12) and the module under the engine, at
  widths 1 and 4, are each byte-identical to the Game's expected-output files. Both fork builds are byte-identical
  (`internal/wasi/testdata/c1threads/PROVENANCE`).
- **The chunks' calls,** read from the module's disassembly:
  - each chunk function calls its prologue's `morestack` at entry, its panic paths, and the fork's safepoint poll at
    its loop back-edges;
  - fannkuch-redux's also calls `runtime.wasmDiv`, a leaf with no call;
  - `enter` and `leave` are inlined.

  So the only calls a chunk executes are the polls. Eight workers on one P read a mark of 1 on every width-1 run, which
  a poll that yielded unrequested would have raised.
- **The neuters of the in-tree witness, run:**
  - **Width 1** reads a mark of 1 on every run.
  - **An engine that serialises its agents** (one slot, never committed) fails every width-4 row at the mark, with
    every output still the Game's. The engine's own `PeakExecutingAgents` still read 3 or 4 there, because that slot
    is taken after the transition it counts. So the module's mark is the one asserted at a floor.
- **`scripts/xthreads.sh check`** at the commit: every arm agrees with stock Go at both sizes, and the mark reads the
  width at every width, 1, 2, 4 and 8. Its wall times were read beside other work, so they were used for sizing and
  are not figures.

## The figure, as measured (janus, 2026-12-24)

**The three benchmarks' geomean falls from 22.40 s at width 1 to 3.311 s at width 8, a 6.77× speedup, and pin8 is
2.01% slower than width 1.** Posted with its provenance on
[#1853](https://github.com/scttfrdmn/burroughs/issues/1853) (comment 8035380850).
- **Where:** janus.local, group `measured`, task 399, at b218c033. That is #1870's branch before its rebase, with
  the same module, runner and engine as its merge, 8d38d440. Only the task itself was running at its start and at its
  rounds' end.
- **Output first:** `3 benchmarks agree with stock Go on 5 arm(s)`, at both sizes.
- **Rounds:** 10, interleaved and rotated. Every comparison is p=0.000 at n=10, with spreads of 1% or less.

| benchmark | procs1 | procs2 | procs4 | procs8 | pin8 |
|---|---:|---:|---:|---:|---:|
| mandelbrot (1000) | 26.51 s | 1.90× | 3.69× | 6.92× | +1.45% |
| spectralnorm (700) | 17.275 s | 1.88× | 3.60× | 6.50× | +3.04% |
| fannkuchredux (9) | 24.54 s | 1.90× | 3.68× | 6.89× | +1.53% |
| geomean | 22.40 s | 1.90× | 3.66× | 6.77× | +2.01% |

- **The reached-witness:** every one of the 150 timed runs read a mark equal to its width, and pin8 read 8.
- **The neuter's forecast held:** no program ran faster under pin8 than at width 1. Every one ran slower, at
  p=0.000. So the figure is recorded as a thread-scaling figure: the speedup is the cores'.
- **The prerequisite of C2's reuse held.** C2 ran this runner on go-notebook's notebook
  ([ADR 0201](0201-go-notebooks-ensemble-is-measured-for-thread-scaling-as-one-committed-fork-built-module-judged-against-its-native-build-with-its-cells-in-flight-as-its-reached-witness-of-concurrency.md)).

## Consequences

- **C1's figure is a figure about Burroughs's threads on Go's scheduler,** for one guest shape: compute-bound chunks
  that neither allocate nor yield. It says nothing about allocation-heavy or I/O-heavy programs. Those are the
  anti-pass shapes, and a figure for them is a later row's.
- **The programs are not the Game's,** so the figure is not comparable to the Game's published Go numbers, and is
  never quoted as one. The outputs are the Game's, so the work is the Game's.
- **wazero and wasmtime are not arms.** Neither serves the fork's `"burroughs" "spawn"` import, so neither can run
  the module. A stock-built `wasip1` program is single-threaded on every engine, which is Set P's subject, not C1's.
- **C2 ([#1854](https://github.com/scttfrdmn/burroughs/issues/1854)) reuses the runner** for go-notebook's notebook,
  with its own reached-count, when its prerequisite holds.
