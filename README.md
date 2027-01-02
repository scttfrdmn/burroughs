<p align="center"><img src="https://burroughs.run/assets/wordmark.png" alt="Burroughs" width="360"></p>

# Burroughs

**Go → Wasm → Burroughs.** The WebAssembly engine for Go, written in pure Go. · [burroughs.run](https://burroughs.run)

> The B5000 favored ALGOL. Burroughs favors Go.

Burroughs is a language-directed WebAssembly runtime, with no cgo and no dependency outside the standard library. Its
host contract is designed to the specification of the Go runtime: real OS threads, engine-native preemption and
stop-the-world, and a defined memory model at every host boundary. Any spec-conforming guest runs correctly here,
because the upstream test suite is the neutrality guarantee. Where a design tradeoff exists, Go wins.

## Install

```console
$ go install github.com/scttfrdmn/burroughs/cmd/burroughs@latest
$ go get github.com/scttfrdmn/burroughs
```

## Quickstart

From a clone, with the example module at `examples/add/add.wat`:

```console
$ go build -o bin/burroughs ./cmd/burroughs

$ ./bin/burroughs run examples/add/add.wasm
add
fib
div

$ ./bin/burroughs run examples/add/add.wasm add i32:2 i32:40
i32:42

$ ./bin/burroughs run examples/add/add.wasm fib i32:20
i32:6765

$ ./bin/burroughs run examples/add/add.wasm div i32:7 i32:0  # exits 4
burroughs: trap: integer divide by zero
```

## Serving HTTP

A WASI 0.3 component that exports `wasi:http/handler` is served as `wasmtime serve` serves one:

```text
$ ./bin/burroughs serve --addr 127.0.0.1:8080 service.wasm
Serving HTTP on http://127.0.0.1:8080/
```

Each request is a call of the component's `handle`, by default on an instance of its own, and the component may make
outgoing requests. `--max-instance-tasks N` lets up to N requests share an instance, each joining only while every
request already in it is waiting, and setting it asserts that the component supports that. `--dir`, `--scratch`,
`--inherit-network` and `--allow-ip-name-lookup` grant what they grant to `run`. From Go, `Component.Handler()` is an
`http.Handler`, served on whatever listener, TLS and timeouts the embedder chooses, with
`ComponentConfig.MaxInstanceTasks` as its ceiling.

## From Go

```go
wasm, err := os.ReadFile("examples/add/add.wasm")
if err != nil {
	log.Fatal(err)
}
in, err := burroughs.Instantiate(wasm)
if err != nil {
	log.Fatal(err)
}
sum, err := in.Call("add", burroughs.I32(2), burroughs.I32(40))
if err != nil {
	log.Fatal(err)
}
fmt.Println(sum[0].Int32())
```

Both are executed: the transcript by `TestREADMETranscriptIsExecutable`, and the Go block is `Example_quickstart`,
whose output `go test` asserts.

## What's different

- **Designed for Go's runtime.** The [host contract](docs/burroughs-contract-v0.1.md) is written to what Go's runtime
  expects of its host: OS threads, engine-driven safepoints, a boundary memory model, and growable stacks. Threads
  are built. Growable stacks are the v2 rung: a `wasip1` guest opts into them, and a Go program built by the Phase 4
  fork parks its goroutines on them.
- **Pure Go, and an interpreter.** No cgo, and Go assembly counts as pure Go (decision 0195). The phase is v5, a
  compiler tier behind a gate with the interpreter kept as its oracle (decisions 0194 and 0195). The tier is built behind a
  build tag that is off by default (decision 0203), so a default build runs the interpreter alone.
- **Every outcome is told apart.** Malformed, invalid, declined, unsupported and gated are separate errors with separate
  exit codes, and a trap is a type a caller can match.
- **Correctness-neutral.** The spec suite is the oracle, and nothing defaults on without its own suite green.

## How the thesis is tested

Three things make the experimental apparatus:
- **Burroughs**, the engine.
- **The Phase 4 Go fork**, a modified Go toolchain whose `wasip1` port starts real threads through Burroughs' spawn
  import, and whose `wasip3` port does the same inside a component through Burroughs' component spawn door. Under
  `burroughsswitch` its goroutines park through stack switching. Stock Go's `wasip1` port is single-threaded. The fork
  is not published.
- **The Go-runtime torture suite** ([#406](https://github.com/scttfrdmn/burroughs/issues/406)): Go programs built
  with the fork, each of whose observable results must match the same program built with stock Go.

[The v0.12.0 threads witness](https://burroughs.run/docs/threads-witness/) is one reading of the apparatus, with what
it does not show.

## Status

*Written against `v0.27.0`.*

- **A compiler tier**, v5, since 2026-12-22 (decision 0195, superseding 0190), on Scott's word at the approval of the
  v0.25.0 plan (#1845). The tier runs behind a gate with the interpreter kept as its oracle, and it is judged by every
  suite and lane, the census's requirement witnesses, and a speedup over the interpreter pre-registered before the
  first measurement (decision 0194). Scott's bar beside it is parity with wazero's compiler, single-threaded. Both
  thresholds were fixed before B3's first measurement (decision 0196). The tier generates machine code for amd64 and
  arm64 from an SSA pipeline ported from wazero's, entered through Go assembly (decision 0202), and contract §10.1 is
  resolved on his sign-off. It is behind the `burroughs_compiler` build tag, off by default (decision 0203). It runs
  on arm64 Linux and macOS and on amd64 Linux.
  - **Since v0.26.0** it compiles the whole of a single-agent Go program: memory, imports and host calls, tables and
    `call_indirect`, and private mutable globals (decisions 0204 and 0205).
  - **Since v0.27.0** it compiles threaded modules too: a shared memory, atomics, `wait` and `notify`, and `spawn`,
    with a module context per spawned agent (decision 0207). It also compiles a component's core instances
    (decision 0208). A threaded Go program built by the Phase 4 fork compiles whole and gives its oracle's output,
    and each of the census's requirement witnesses runs on the tier.
  - **What the lanes show:** every program in Set P, the parity set, compiles whole on both ISAs and gives its
    oracle's output. On the core board and the threads lane, no answer differs between the tier and the interpreter.
  - **v0.27.0's reading of Y:** the tier runs Set P about 57× faster than the interpreter. Its time is 1.305×
    wazero's compiler's by geomean, against the pre-registered 1.10, and mandelbrot's 1.550 is its only ratio over
    1.50.
  - **X's first reading, on Set R:** X is not met. The two members long enough to count read 0.432 and 1.385 of the
    interpreter's time, against a bar that each be faster, with a geomean of at most 0.5. The tier's startup, which
    includes compiling the module, dominates the rest.
  - **Both readings are reported, not judged.** v4's remainder runs beside the tier.
- **The Go port's host contract**, v4, from 2026-12-19 to 2026-12-22 (decision 0190). Contract §10.6 asks which of §§2–8 a Go port
  needs from its host, and v0.24.0 answers it for `GOOS=wasip3` (decision 0191). Each clause is classed for two ports:
  a single-agent one, the stock-shaped port an upstream proposal would start from, and the Phase 4 fork's threaded one,
  run with `gate:cm-shared-memory` on. A clause is a reference requirement when a Go program built by the fork
  exercises it on a public path, judged by stock Go's output, and the witness shows the clause was reached. Every
  other mechanism a Go port could use instead must also be enumerated and ruled out, each with its reason, since the
  fork's bindings are its own choices. Otherwise it is a Burroughs extension, recorded with its reason. The single
  port has 9 requirements and the threaded port 19, each witnessed on a fork-built Go program, and the
  [contract](docs/burroughs-contract-v0.1.md) carries the table under §10.6. v4's closing conditions are read as met
  on the v0.24.0 plan (#1804).
- **v3, the component model and WASI 0.3, closed with `v0.23.0`**, after the phase from 2026-12-11 (decision 0168). Its
  artifacts were built ahead of the phase line, and they are the WASI 0.3 bullets below. Both upstream suites are read on lanes in CI, with every non-pass
  mapped to a filed defect or to the ruling that refuses it. Those suites are WebAssembly/component-model's `test/`
  (decisions 0172 and 0175) and wasi-testsuite's wasip3 tests, run through the `burroughs` CLI (decision 0169). Since
  v0.22.0, neither lane has a wrong answer in a default-on gate outside the files upstream's `nyi.txt` excludes: a
  component is validated at load (decision 0177), and
  the async rows answer what the reference model answers. Two of them read, in some runs, an order the reference allows
  and wasmtime never makes, and are mapped flaky (#1831). v0.23.0 repaired six divergences found off the lanes' rows,
  and built guest-defined resources, nested component types, `thread.yield`, the sync stream copy, and a stream or
  future end crossing between components. v3's closing conditions are read as met again on the v0.23.0 plan (#1731).
  Contract §6 is witnessed on public paths or recorded vacuous with the reason, and §10.2 is resolved
  (decision 0173). The lane's declines go on beside v4 and v5: v0.24.0 and v0.25.0 each build the three largest, and
  the component-model lane's declined rows fall from 71 to 37, and then to 13.
- **v2, stack switching, closed with `v0.20.0`.** Its engine half is built, behind
  `gate:stack-switching`, which is off by default. Behind it, the stack-switching proposal decodes, validates and runs,
  and its own suite is green on its lane. Since v0.20.0, a `wasip1` guest reaches it by naming one capability,
  `FeatureStackSwitching` or `--features=stack-switching`, which opens GC and exception handling with it for that
  guest. The component path refuses that capability by name. A Go program built by the Phase 4 fork under
  `burroughsswitch` parks its goroutines through `switch` on that path, across agents, and its output matches stock
  Go's byte for byte. To get there, Wasm calls stopped recursing on the Go stack, which is on by default. v1, threads
  and safepoints, closed with `v0.18.0`. The MVP core suite is green.
- **On by default:** threads, SIMD, relaxed SIMD, extended constant expressions, tail calls, multi-memory, memory64,
  and the component model. Exception handling and GC stay off.
- **WASI preview 1** runs, with explicit preopens and no default grant. A guest can start its own threads on that
  path. A host that starts the program with `WASIP1Config.Start` can join, fault-check, stop, resume and close
  them through the handle it returns. `WASIP1Config.Run` and `burroughs run` end on the first trap of a
  thread the guest started. A module built by the Phase 4 fork, computing three Benchmarks Game benchmarks, runs
  6.77× faster at GOMAXPROCS 8 than at 1, by geomean, measured on linux/amd64 (decision 0199).
- **WASI 0.3** is served to a component: `wasi:cli`, `wasi:clocks`, `wasi:random`, `wasi:filesystem`, `wasi:sockets`
  TCP, UDP and name lookup, and `wasi:http` outgoing and incoming. Each grant is denied unless given: a directory with
  `--dir` (read-only) or `--scratch` (writable), the network with `--inherit-network` (TCP and UDP) or
  `--allow-ip-name-lookup`, and outgoing HTTP with `--allow-http`, which `burroughs serve` grants as `wasmtime serve`
  does. A Go service built by the Phase 4 fork for `GOOS=wasip3` runs on it under `burroughs serve`: it serves HTTP
  through `wasi:http`, reads its configuration from a preopened directory, makes outgoing requests, streams a response
  as it writes it, sends and reads trailers, and sees a departed client end its request context. With
  `--max-instance-tasks 8` it holds eight requests in one instance. Its client's output matches stock Go's byte for
  byte, except on five lines where it matches wasmtime 49.0.3's. Serve makes every instance from one loaded form, and
  its cost against v0.16.0 is measured in the [changelog](CHANGELOG.md). By default a component executes guest code on
  one agent at a time, and a served instance holds one request at a time.
- **WASI 0.3 across more than one thread** is behind `gate:cm-shared-memory`, off by default
  (`BURROUGHS_CM_SHARED_MEMORY=1`). With it on, a fork-built Go program at GOMAXPROCS 4 runs inside a component on
  four agents at once, and its output matches stock Go's byte for byte. It is a Burroughs-only extension: the
  Canonical ABI requires an unshared canonical memory, so no other engine accepts such a component.
- **Platforms:** 64-bit Linux and macOS are built and tested. Windows is measured and unsupported: a non-gating lane
  runs the suite, and each recurring failure is mapped to an open issue in the
  [triage map](.github/windows-triage.tsv).

The known limits are on [burroughs.run](https://burroughs.run/docs/limits-and-status/) and in each release's block of
the [changelog](CHANGELOG.md).

## Exit codes

| code | meaning |
| --- | --- |
| `0` | the module ran |
| `1` | this invocation's own failure — unreadable file, unspellable value, no such export |
| `2` | wrong arguments |
| `3` | the module was refused: malformed, invalid, unlinkable (an import nobody supplied), or declined under `--strict` |
| `4` | the module executed correctly and the program went wrong — a trap, in a core module, a wasip1 command or a component, a trap on a thread the guest started, or a component call refused because an earlier trap locked the instance |
| `5` | the engine reached something it does not implement in this phase |
| `6` | the module is fine; this build has that proposal's gate off |
| `7` | a component call the **caller** cancelled, or a call that `Close` ended — the module ran correctly and the invoker stopped it |
| `8` | a call on a component or an instance that has been closed — the invoker's own mistake |
| `9` | `Close` reached its bound with a guest still running or cancelling; the instance was torn down anyway |
| `10` | `Stop`'s deadline passed before every call reached a safepoint; the instance is stopped all the same |
| `11` | a request the instance's state refused — a `Stop` while a stop is in effect, or a question about a thread it has no answer for |

`7` to `11` classify the package's sentinels and are not reachable through the CLI today. The
[CLI reference](https://burroughs.run/docs/cli/) says why, and what each code tells whom.

## More

[Docs](https://burroughs.run/docs/) · [Contract](docs/burroughs-contract-v0.1.md) · [Changelog](CHANGELOG.md) ·
[Blog](https://burroughs.run/blog/) · [Working on Burroughs](https://burroughs.run/docs/working-on-burroughs/)

## License

Apache 2.0 — see `LICENSE` and `NOTICE`. © 2026 Scott Friedman.
