# 0196 — v5 is measured end to end on two program sets, against the interpreter for ADR 0194's condition and against wazero's compiler for Scott's bar, with both thresholds pre-registered and a layout floor on every run

Date: 2026-12-22 · Status: **accepted**, 2026-12-22, on Scott's word in session: *"Approved - proceed"*
([recorded on #1848](https://github.com/scttfrdmn/burroughs/issues/1848#issuecomment-7975018780) by the actor it was
given to).
- **What he answered:** thresholds X and Y as stated below, put to him in session with the note that a different Y
  had to be named before B3's first run.
- **What they rest on:**
  - his bar, given in session on 2026-12-22: *"I would desire matching existing engines (single threaded) for now, if
    we do better, great"*;
  - his plan-mode answer naming the engine, *"wazero's compiler, wasmtime as context"*, [recorded on
    #1847](https://github.com/scttfrdmn/burroughs/issues/1847#issuecomment-7974695090).
- **The thresholds are closed once B3's first task is queued.** A threshold amended after the numbers exist is not a
  pre-registration.
- **Provenance:** the words are the actor's account of a session, so the commits resting on them are
  `Ratio-Class: carried`.

## Context

[ADR 0194](0194-the-rung-after-v4-is-v5-a-compiler-tier-behind-a-gate-with-the-interpreter-as-its-oracle-and-the-phase-line-stays-at-v4.md)'s
third condition is that *"the reference set's programs run faster under the tier than under the interpreter"*, by a
threshold *"pre-registered in the tier's first decision doc, before its first measurement."* This is that doc. The
v0.25.0 plan ([#1845](https://github.com/scttfrdmn/burroughs/issues/1845)) registers Scott's bar beside it, not
instead of it, and gives this ADR both thresholds (row B1, [#1848](https://github.com/scttfrdmn/burroughs/issues/1848)).
The project is in v5 by [ADR 0195](0195-the-project-is-in-the-compiler-tier-phase-on-scotts-word-at-the-v0-25-0-plans-approval-go-assembly-is-pure-go-and-adr-0190-is-superseded.md).

**What exists:**
- **Cross-engine harness: none.** wazero appears nowhere in the tree. wasmtime 49.0.3 is fetched by digest
  (`scripts/oracle-fetch.sh`), as an oracle and never as a benchmark arm.
- **Measurement protocol: within the engine only.** `scripts/ab.sh` runs benchmark A/Bs inside the engine, as
  interleaved `-count=1` rounds of `go test -bench` binaries, judged by benchstat. A cross-engine figure has no `go
  test` binary to run.

**Three constraints shape the sets:**
- **wazero runs core modules only.** It has no component model and no WASI 0.3. The census's requirement witnesses,
  which ADR 0190 named as the reference set, are `wasip3` components built by the fork. They can judge the tier
  against the interpreter, but not against wazero.
- **Scott's bar is single-threaded.** Stock Go's `wasip1` port runs one agent, so a stock-built `wasip1` program is
  single-threaded on every engine.
- **Contract §1's first non-goal excludes parity with Cranelift.** wasmtime is Cranelift, so it is context, not a bar.

## Decision

### Two program sets, fixed here

**Set P, the parity set.** These are core `wasip1` modules built by one stock Go release, run by all three arms.
- **Which release:** B2 names it, and the build records it with each module. It is the toolchain `go.mod` pins,
  unless the go-notebook notebook joins. go-notebook's `go.mod` says `go 1.27.0`, and in that case every module is built
  by one 1.27 release, so that no program's figure carries a different compiler from another's.
1. **The Computer Language Benchmarks Game's Go programs:** binary-trees, fannkuch-redux, fasta, k-nucleotide,
   mandelbrot, n-body and spectral-norm.
   - **Source:** the Game's own source archive, fetched by digest at run time. It is never committed, by `CLAUDE.md`'s
     rule for upstream material.
   - **Licence:** the Game's repository's `LICENSE.md` (*"Copyright © 2004-2008 Brent Fulgham, 2005-2024 Isaac
     Gouy"*) has the three conditions of the revised BSD licence, which permits the fetch and the build. The fetch
     records the archive's digest and keeps the licence text beside the built module.
   - **Inputs and oracle:** each program runs on an input sized in B2, and its output is checked against the Game's
     expected-output files.
   - **Choice of program:** where the Game has several Go programs for one benchmark, the single-threaded one (no
     goroutine fan-out) is chosen.
     - On the Game's Go measurements page, read on 2026-12-22, each of the seven has at least one program whose CPU
       seconds are about equal to its elapsed seconds.
     - B2 confirms that a program has no fan-out by reading its source, not its CPU figure. If none qualifies, the
       program with the fewest goroutines is chosen and run at `GOMAXPROCS=1`, and that is said beside its figure.
   - **Why these seven:** pidigits, regex-redux and reverse-complement are left out. pidigits is dominated by
     `math/big`, a library benchmark. regex-redux's work is `regexp`, which item 2 already covers. reverse-complement
     is I/O-bound (the anti-pass list below).
2. **Four standard-library test binaries:** `crypto/sha256`, `compress/flate`, `sort` and `regexp`.
   - **Build:** `go test -c` for `GOOS=wasip1`, from the pinned toolchain's `GOROOT`, so there is no fetch.
   - **Run:** each runs its own benchmarks at a fixed iteration count (`-test.run='^$' -test.bench=. -test.benchtime=Nx`,
     with N sized in B2). *Amended in B2: each times one named benchmark, not `.` (Amendment 1, item 1).*
   - **What is timed:** the process, from outside. The binary's own `ns/op` figure is not read, because each engine
     reports the guest's view of its clock.
3. **A go-notebook notebook,** when the go-notebook session's report holds on a reproduction here (#1854).
   - **Run:** a `wasip1` build run headless, `--serial`.
   - **Oracle:** its `--json` output, whose floats are compared after quantisation. Last-ULP drift between native and
     Wasm builds is reported there, and the comparison here is between Wasm engines on one module, which should agree
     exactly. Quantising anyway costs nothing.
   - **Status:** it joins Set P by a comment on #1848 before B3, or it stays out. Joining after B3 is not a
     pre-registration.

**Set R, the reference set for ADR 0194's condition.** Set P, plus the census's requirement witnesses on both `wasip3`
profiles, from the registry at `internal/testenv/testdata/host-clause-census.tsv`. Set R is run by two arms, the
interpreter and the tier. Set R is fixed at B3: a witness the census adds after B3 is reported, and is not counted.

### Three arms

- **The interpreter.** `burroughs run`, or `burroughs serve` for a witness that is a service, at the commit under
  measurement, with default features.
- **wazero's compiler** at v1.12.0, the latest release when this ADR was written. Its licence is Apache 2.0. Its CLI is
  pinned in `tools/go.mod` by a `tool` directive, so the engine's `go.mod` stays dependency-free (ADR 0005), and it is
  run as `wazero run` with no compilation cache.
- **wasmtime 49.0.3,** as context only. It is fetched by digest as the oracle already is, and run with its compilation
  cache off. Its figure is reported, and no threshold reads it.

The tier itself is the fourth arm once it exists (B5). Every arm runs one process per measurement, with no warm cache.

### What is measured

- **Wall-clock time of the whole process:** start, decode, validation, compilation, run and exit, as a user of each
  CLI sees it. A compiler's compile time is part of its cost. The figure is taken by the harness's parent process and
  recorded as Go benchmark lines (`BenchmarkSetP/<program>/<arm> 1 <ns> ns/op`), so that benchstat reads it.
  *Amended in B2: the name carries no arm, because the file is the arm (Amendment 1, item 3).*
- **Sizing:** each program is sized in B2 so that wazero's run takes at least 1 s. A program whose time is mostly
  startup measures compilation and not execution (the anti-pass list below).
- **Output first:** every arm's output must equal the oracle before any round is timed. A disagreement is a defect to
  file, not a figure.

### The protocol

`scripts/ab.sh`'s rules, carried to processes:
- **Arms as artifacts, built before any round.** The modules are built twice and compared with `cmp`.
- **Rounds interleaved,** with slots rotated, and at least 10 rounds per arm.
- **benchstat over named files,** one per arm.
- **On `janus.local`, through pueue's `measured` group,** with provenance recorded: host, group, task ID, and the
  number of tasks running at submission in every group.
- **Host and guest settings:**
  - the guest sees `GOMAXPROCS=1`;
  - the host processes run at their default `GOMAXPROCS` and are not pinned to a core, as a user would run them;
  - each arm's settings are recorded in the run's output.
- **A layout floor, measured on the run** ([#580](https://github.com/scttfrdmn/burroughs/issues/580)).
  - **Why:** #580 found that a semantically inert diff moved unrelated rows 6–9% on linux/amd64. It recurred on
    `janus.local`'s `measured` slot (#653). That is code layout, and #580's question is bounding it before the next
    performance claim, which this is.
  - **How:** each run carries a **pad arm**. It is the Burroughs arm under measurement, rebuilt with a semantically
    inert local pad that shifts its code's addresses, never committed, which is E1's method (#1526).
  - **What it gives:** the pad arm's geomean delta from its unpadded arm is that run's layout floor, F, reported
    beside every figure.
  - **How it is used:** X and Y are judged on the point estimates. A verdict whose margin to its threshold is
    smaller than F is reported as *within the layout floor*. It counts only when a second revision of the tier reads
    the same side of the threshold.

### Threshold X, ADR 0194's condition 3: the tier against the interpreter, on Set R

Both of these must hold:
- **Each program in Set R** runs faster under the tier than under the interpreter, at benchstat's p < 0.05. Programs
  the anti-pass list excludes are reported and not counted.
- **The geometric mean** of the per-program time ratios (tier ÷ interpreter) is **at most 0.5**, which is at least a
  2× speedup over the set.

### Threshold Y, Scott's bar: the tier against wazero's compiler, on Set P, single-threaded

Both of these must hold:
- **The geometric mean** of the per-program time ratios (tier ÷ wazero's compiler) is **at most 1.10**: within 10% over
  the set, which is what "matching" is read to mean.
- **No program's ratio exceeds 1.50.** A good geomean can hide a single program badly behind.

**How X and Y relate.** Y is the bar Scott set and X is the gate condition ADR 0194 set, and they are judged
separately:
- **X is necessary for the flip.** A tier that meets Y and fails X has made some program slower than the interpreter,
  and the flip waits on that.
- **Y is not necessary for the flip.** A tier that meets X but not Y can still be put to Scott for its flip, with the
  gap to Y stated beside it.
- **Beating wazero** (a geomean under 1.0) is reported as such. It is Scott's *"if we do better, great"*, and no
  threshold asks for it.

### The anti-pass list

Each of these shapes would fake a result. Each is named, with how it would do so, and B3 either excludes a program
showing it or reports the program beside its disqualifier:
1. **Host-call-bound:** the time is in WASI and the host, not in compiled code, so every arm converges on the host's
   cost. #1503's spawned-thread `fd_write` at ×4.4 is the specimen.
2. **I/O- or memory-bandwidth-bound:** the time is in the kernel or in DRAM, so arms converge, and parity is reached
   without any compilation.
3. **Startup-dominated:** a run short enough that decoding and compilation dominate. It measures the front end.
   Sizing guards against it, and the run reports each program's time with an empty `main` beside it.
4. **Interpreter-flattered:** a program on which the interpreter is unusually slow (for example, deep host-call
   chains) makes X easy. The sets are fixed here, before any figure exists, so no program can be chosen after the
   gap is known.
5. **Stateless parallelism:** no shape in either set is multi-threaded. That is C1's subject, with its own
   reached-witness.

## Consequences

- **B2 ([#1849](https://github.com/scttfrdmn/burroughs/issues/1849)) builds this harness:**
  - the wazero pin in `tools/go.mod`;
  - the Game's fetch by digest;
  - the stdlib test builds;
  - the output check;
  - the process timer that emits benchmark lines;
  - a `make` target that runs it locally and through pueue on janus.
- **B3 ([#1850](https://github.com/scttfrdmn/burroughs/issues/1850)) runs it on the interpreter, wazero and wasmtime**
  and posts the figures on #1845. The gap to Y is v5's work, stated as a number. B3's first task ID must post-date
  this ADR's merge commit.
- **The tier's flip (behaviour 4)** reads X and Y from B3's protocol on the tier, with its forecast pre-registered in
  the flip's own record.
- **#580 is answered by the pad arm,** and shuts with this ADR. Its question was to bound the layout floor before
  the next performance claim, and every figure this method produces carries its own floor.
- **Nothing in the engine module changes.** The harness is instrument, charged to v5's tier.

## Amendment 1 (2026-12-23, B2, #1849): what the harness found while it was built

Written in B2, before B3's first task is queued. **It changes no threshold and no member of either set.** It changes
how four things are run or recorded, each found by building the harness. Every timing below was read on the dev box
(darwin/arm64) with `xbench check -v`, at a load set by other sessions. They are sizing aids, not figures.

1. **Each test binary times one named benchmark, not `-test.bench=.`.**
   - **Why:** the whole suite ran for minutes on wazero. `sort`'s ran for 359 s at 20 iterations, and the interpreter
     runs the same compute about 140 times slower (spectral-norm at 1500: 32.6 s against wazero's 0.23 s). So
     `-test.bench=.` would hold janus's one measurement slot for hours per round.
   - **Which benchmark:** one per package, chosen for its work being the package's own:
     - `crypto/sha256`: `BenchmarkHash8K/Sum256`;
     - `compress/flate`: `BenchmarkEncode/Newton/Default/1e6`;
     - `sort`: `BenchmarkSortInt64K`;
     - `regexp`: `BenchmarkMatchClass`.
   - **Their iteration counts,** and every Game program's size, are in `internal/spec/xbench/programs.go`'s `setP`,
     with the rule they were sized by. A control there holds Set P's members and each test binary's single anchored
     benchmark.
   - **The test-size check** runs each package's `Test` functions under `-test.short`, and not its examples. The
     examples write their output to a temporary file, and no arm is given a writable directory.
2. **fannkuch-redux is below the 1 s sizing floor, and stays at 10.**
   - Its work grows factorially, and it has no size between 10 and 11. At 10 it read 0.87 s on wazero, of which
     about 0.33 s is startup (the `empty` row). At 11 it would take about ten times as long, which is about twenty
     minutes per interpreter run.
   - **So it is kept at 10, and the sizing rule has this one exception.** If janus also reads it under 1 s, B3 reports
     it beside the anti-pass list's third item, as the list provides.
3. **A benchmark line's name carries the program, not the arm:** `BenchmarkSetP/<program> 1 <ns> ns/op`.
   - **Why:** the arm is the file. benchstat pairs rows across files by name. With the arm in the name, every row
     would belong to one file only, and no row would carry a comparison.
   - **What else follows from it:** for the same reason, nothing in a file's configuration header names an arm.
     benchstat splits its table on a header value that differs between files, and then drops the p-value. Each
     arm's kind, path and engine digest go in `arms.tsv`, beside the files.
4. **Rounds are a multiple of the arm count, 12 by default.**
   - "At least 10" is kept.
   - **Why a multiple:** with four arms (wazero, the interpreter, its pad arm and wasmtime), only a multiple of four
     puts each arm in each slot equally often. The harness refuses any other count.

## Amendment 2 (2026-12-23, before B3, #1849): go-notebook's turing joins Set P

Written before B3's first task is queued, as item 3 requires, and pre-registered by a comment on #1848. **It changes
no threshold.** It adds the one member item 3 provided for, and says how it is built and judged.

1. **The report held on a reproduction here.** go-notebook's session reported a `wasip1` build of its own examples,
   with no go-notebook change, whose output under wasmtime matches native (#1854). Read here on 2026-12-23, with
   go-notebook v0.5.2:
   - `capacity`'s `--json` output was byte-identical on wasmtime 49.0.3 and the interpreter. Native differed from both
     only in its build time and in the last bits of five floats, the fused multiply-add signature the report names;
   - `turing`'s was byte-identical on wazero, wasmtime and the interpreter, its build time aside.
2. **The notebook is `turing`,** go-notebook's Gray-Scott stencil, chosen before any figure exists:
   - **its work is one cell's compute:** 6000 full-grid steps on a 96×96 grid of floats, with no host call in the
     loop and one JSON write at the end;
   - **it is not a Game program again,** as `mandelbrot` and `nbody` would be;
   - **it is the notebook C2 (#1854) fans out across threads,** so the single-threaded figure here is the one C2's
     speedup is read against;
   - **it is sized at its own defaults** (n=6000, f=30, k=57). On the dev box it read 3.4 s on wazero, 1.0 s on
     wasmtime and 158 s on the interpreter, at a load set by other sessions. Those are sizing aids, not figures.
     It is checked at n=500.
   - `capacity` is not chosen: it reads 0.85 s on the interpreter, and is startup-dominated (the anti-pass list's
     third item).
3. **The build is go-notebook's own, with its clock pinned.**
   - **Why the pin:** v0.5.2 writes its build time into every notebook it builds (`internal/gen/provenance.go`,
     `var timeNow = time.Now`). So two builds differ, and the protocol refuses a pair that differs.
   - **How:** `scripts/notebook-fetch.sh` fetches v0.5.2 from the module proxy. That fetch is checked against
     sum.golang.org, against an `h1:` sum committed in the script, and against its origin commit. The script then
     pins that one line of a copy to the Unix epoch, which the package indirects *"so a test can pin the build
     time"*, and refuses if the line is not there.
   - **Offline:** it vendors the copy's dependencies, so janus, which cannot reach the proxy (#1423), builds from
     the copied tree.
   - **The Go:** go1.27.3, named in the install's `PIN`, because go-notebook needs Go 1.27 and janus's cache holds
     that toolchain. Set P's other members keep the Go that builds them. The manifest records both Gos, and the
     notebook tool's version.
   - **No commit from this tree:** go-notebook also writes the commit and dirty state of the repository enclosing the
     notebook into the module (`git -C dir rev-parse`). The install sits in this repository's tree, so the first
     build carried this tree's commit, and its digest would have moved with every commit here. The harness stops
     git's search at the install (`GIT_CEILING_DIRECTORIES`), and the module carries no commit.
   - **Checked:** pinned, two builds were byte-identical on the dev box. That held from a module cache holding only
     the toolchain, with the proxy off.
4. **The oracle is its native build, within a tolerance, at the test size.** `build` also builds `turing` for the
   host, from the same source with the same tool, and writes its `--json` output at n=500 beside the module.
   - **The judge:** `check` judges every arm's test-size output against it. The source hash must be equal, and
     every value must be present, with each number within 1e-9 of the native one.
   - **Why a tolerance:** native and Wasm differ where the native compiler fuses a multiply-add. On darwin/arm64,
     `turing` read at most 1.6e-15 apart at n=500, and 6e-7 at n=6000, where the drift has grown over the steps.
   - **At the timed size** every arm must equal the first arm byte for byte, as every program must. The Wasm arms
     run one module, and agree exactly.

## Amendment 3 (2026-12-31, R1 of the v0.27.0 plan, #1941): Set R's census members, how they run, and how the startup rule reads them

Written before any Set R figure exists, as the v0.27.0 plan's R1 requires (#1933, approved by Scott in plan mode on
2026-12-30). **It changes no threshold, no member of Set P, and no rule of Set P's.** It names Set R's census members,
says how each is run and judged, and fixes how the anti-pass list's third item reads them. The timings below were read
on the dev box (darwin/arm64) at a load set by other sessions. They are sizing aids, not figures.

1. **The members are the programs the census's seven requirement witnesses run, one per program and profile.** A
   program two witnesses run is one member.
   - **single:** `p3multim-1m` (M-1, §6), `p3stdin` (§4, §5) and `p3sleep` (SP-3);
   - **threaded:** `p3multim` (M-1, §2, §5, §6), `p3trap` (T-5.3), `p3stdin-spawn` (§4, §5) and `p3sleep-spawn` (SP-3).
   - **The empty member is `p3exit0`,** the fork's stock `wasip3` build of an empty `main`. No spawn build of an empty
     `main` is committed, so it stands beside both profiles' members. The spawn door's setup is therefore inside a
     threaded member's time and not inside the empty member's.
2. **Each runs as a `burroughs run` process with its witness's own grants and inputs,** under the interpreter and the
   tier arms. Before any round, each is judged as its witness judges it:
   - `p3stdin` and `p3stdin-spawn` read `internal/component/testdata/p3cat.stdin`, and are judged by stock Go's
     output on the same input;
   - `p3multim` and `p3multim-1m` run with `--inherit-network`. A driver in the harness issues the witness's
     requests: 64 `/work` requests over 8 connections, then the 8 `/hold` requests at once, then `/quit`. Each
     response is judged as the witness judges it, and the stdout after the READY line by `p3multim.reading`;
   - `p3sleep` and `p3sleep-spawn` are judged by stock Go's output, and `p3trap` by stock Go's stdout, its panic
     line, and an exit that is not 0.

   The threaded members run with `gate:cm-shared-memory` on, and every member runs with `gate:async` on.
3. **Sizing is not applied to them.** None has a size parameter except `p3multim`'s procs. Resizing one would mean
   rebuilding a census witness's program, and Set R takes the census's programs as they are.
4. **The startup rule, for a census member:** a member whose interpreter-arm median is under 1 s, Set P's sizing
   floor, is startup-dominated.
   - **What follows:** it is reported beside the empty member and not counted, as X's text already provides for an
     excluded program. This amendment reads "not counted" as covering both of X's clauses: the geomean is taken over
     the counted members, since a startup-dominated ratio measures the front end in a geomean too.
   - **That reading favours the tier,** since the tier's startup is the larger, so the reading over every member is
     reported beside it as context, and judges nothing.
   - **Which arm it reads:** the interpreter's alone. So no change to the tier's own startup can move a member into
     the count or out of it.
   - **No other exclusion is added for these members.** The anti-pass list's other items stand as written.
5. **What the sizing aids forecast, stated so the reading cannot be fitted to them afterwards:**
   - five members read under 0.2 s on the interpreter: `p3trap` 0.11 s, `p3stdin` and `p3stdin-spawn` 0.09 s,
     `p3sleep` and `p3sleep-spawn` 0.19 s, of which 0.1 s is their sleeps. The empty member read 0.065 s. All five
     are expected to be excluded by item 4;
   - `p3multim-1m` read 6.04 s on the interpreter and 2.21 s on the tier, in-process through the witness's driver.
     That is the median of three on main at 6e13ff8a, after C2. It read 5.95 s and 2.30 s before C2;
   - **`p3multim` read 1.92 s on the interpreter and 2.21 s on the tier,** in-process through §2's witness, as the
     median of three on 6e13ff8a. It read 2.14 s and 2.44 s before C2. Four agents already run its CPU phase in
     parallel on the interpreter. What is left is its driver's requests and the tier's compile time. It is counted.
     So on these aids, X's per-program clause is forecast to fail on it. That is reported, and no exclusion is added
     after seeing it.
6. **The tier's startup on these programs** is about 0.35 s over the interpreter's for each, the empty member's 0.414 s
   against 0.065 s. That is the compile at instantiation of a program's whole core module. It is recorded on #1931's
   startup family (#1953), whose subject it is.
