# 0169 — The wasi-testsuite wasip3 lane drives the `burroughs` CLI as upstream's adapters drive a runtime, and every non-pass is a named refusal or a filed defect

Date: 2026-12-12 · Status: **accepted** as the actor's design under Scott's answer of 2026-12-12, *"Read and mapped"*. The answer was given in session, in plan mode, on the v0.21.0 plan, and recorded on [#1617](https://github.com/scttfrdmn/burroughs/issues/1617) by the actor it was given to, so it has no independent provenance (*a `Status:` field is a citation to an approval*, [the law](../laws/decisions-and-thesis.md#a-status-field-is-a-citation-to-an-approval-and-approvals-are-artifacts-with-provenance)). Every commit resting on it is `Ratio-Class: carried`. The answer set v3's closing condition 3 as *wasi-testsuite wasip3 read and mapped*, and the plan scheduled this record as row W1 ([#1602](https://github.com/scttfrdmn/burroughs/issues/1602)). The design below is none of the three escalation subjects:
- **no contract text changes;**
- **no public API surface is added:** the lane is a test of `cmd/burroughs`, and the CLI's flags are unchanged;
- **no stamped ADR is reversed.**

So it is decided here.

## Context

Burroughs has served WASI 0.3 to a component since `v0.14.0`: cli, clocks, random, filesystem, sockets (TCP, UDP, name lookup), and http in both directions. **No upstream WASI 0.3 suite has ever judged it.** Each served interface rests on two oracles:
- the pinned reference model, `definitions.py` (ADR 0102);
- wasmtime readings, taken at 49.0.3.

The default-on component gates flipped on those same two oracles (ADRs 0084, 0086, 0100), where contract §9 G-1 names a gate's upstream suite.

**The suite exists.** It is WebAssembly/wasi-testsuite, on its `prod/testsuite-base` branch at de056c60895ff589996da758c91200cda41feebe (2026-11-20).
- **Where the tests live.** `tests/rust/testsuite/wasm32-wasip3/` holds the tests as prebuilt `.wasm` beside JSON specs. Nothing in it needs building.
- **The population is 55 tests.** 49 have a spec. 6 have none (cli-stdio, cli-terminal, monotonic-clock, multi-clock-wait, random, wall-clock), and the runner runs those on its default config.
- **By area:** http 18, filesystem 14, sockets 12, cli 6, clocks 3, random 1, run 1.
- **`manifest.json`** names the suite and is not a test.
- **The first count was wrong.** It read 99, from a recursive tree listing that also matched the 49 source-side duplicates under `tests/rust/wasm32-wasip3/src/bin/` and counted the manifest as a test. It was corrected on #1617 and #1602.

**What a spec says.** A spec names:
- a `root` directory;
- the `proposals` it needs (http 18, sockets 12);
- a `world` (`wasi:http/service` for 14, the command world otherwise);
- `servers`: endpoints the runner must stand up and pass to the guest as `HTTP_SERVER_<NAME>`, in 10 specs;
- `operations`, run in order.

Across the 49 specs the operations are run 35, wait 35, request 20, kill 14, read 3, write 2, connect 1, send 1 and recv 1, with the legacy keys `args`, `env`, `exit_code`, `stdout` and `stderr` desugared into them.

**Upstream's runner** is Python: `test-runner/wasi_test_runner/`, with `test_case.py` and `test_suite_runner.py`.
- It drives a runtime **as a subprocess** through a per-runtime adapter, `adapters/<runtime>.py`, whose `compute_argv` maps a spec to that runtime's command line.
- It judges the run by the spec's own expectations: exit code, read payloads, and responses.
- It reads expected failures per runtime and per OS from `expectations/<runtime>/<os>.toml`. Wasmtime's three files each expect `http-service-uri` and `http-client-path-none` to fail, each citing an upstream WASI issue.
- A per-test timeout defaults to 5 s.

**Precedent in this tree:**
- The core suite is fetched at a pinned commit into a gitignored path by `scripts/fetch-spec-tests.sh`. Its `rev=` field is read by `gen.PinnedRev`, and its `files=` field is reconciled by a control in `internal/testenv`.
- **The project keeps non-Go binaries out of its conformance loop (#8).** This lane needs none: the suite's `.wasm` are data, and the runner is ours.

## Options

**(a) Run upstream's Python runner with a `burroughs` adapter.** This is the most literal reading. Its cost is a Python dependency in CI, with its `requirements.txt`, in the conformance loop, which is the dependency #8 declines. The verdict would also arrive as a report file a Go test would have to parse back.

**(b) A Go runner that calls `ComponentConfig.Run` in process.** This is the fastest option, and it reads no CLI. Its cost is that upstream's tests are written against a process:
- `read` and `write` are stdio pipes;
- `kill` sends a signal;
- a service world announces its address on stderr.

An in-process runner would have to simulate each of those, and every simulation is a place the lane could disagree with upstream's harness for reasons that are ours. It also leaves the CLI, the surface an operator uses, unjudged.

**(c) A Go runner that drives the `burroughs` CLI as a subprocess, operation for operation, with a Go `compute_argv` as the adapter.** The process boundary is upstream's own, so the runner reproduces upstream's operations rather than simulating them. The lane judges `burroughs run` and `burroughs serve`, which are what an operator runs. The binary is the test binary re-executing itself as the CLI, so `-race` and coverage reach it, and nothing is built outside `go test`.

## Decision

**(c).**

1. **The pin.**
   - **Fetch.** `scripts/fetch-wasi-tests.sh` fetches exactly commit de056c60895ff589996da758c91200cda41feebe. It uses a sparse checkout of `tests/rust/testsuite/wasm32-wasip3/` and writes into the gitignored `testdata/wasi-testsuite/`.
   - **Fields.** The script spells `rev="<40 hex>"` and `files="55"`, in `fetch-spec-tests.sh`'s shape, so `gen.PinnedRev` reads them with no second parser.
   - **Target.** `make wasi-tests` runs it.
   - **Assertion.** The lane's test asserts that the checkout is at `rev` and that the population is `files`: the 49 specs plus the spec-less `.wasm`, by the runner's own rule. A pin bump is therefore a reviewable diff with a changelog line.

2. **The runner.** It lives in `cmd/burroughs`, beside the CLI it drives.
   - **Self-exec.** `TestMain` re-executes the test binary as `burroughs` when an environment marker is set, so each test's subprocess is this build.
   - **Operations.** Each upstream operation has one Go function, and its comment names the Python function by symbol, never by line (the runner class's `do_run`, `do_read`, `do_write`, `do_wait`, `do_connect`, `do_send`, `do_recv`, `do_request`, `do_kill`, `do_cleanup`).
   - **Endpoint servers.** `_EndpointServer` and `_EndpointRequestHandler`'s echo and chunked replies are reproduced on `net/http`.
   - **Legacy keys.** They are desugared exactly as `Config.from_file` does.
   - **The adapter.** `compute_argv` is reproduced from `adapters/wasmtime.py`, flag for flag:

   | wasmtime | burroughs | Note |
   |---|---|---|
   | `--env K=V` | `--env K=V` | |
   | `--dir ROOT::/` (read-write) | `--scratch COPY:/` | `burroughs --dir` is read-only (ADR 0083), and `--scratch` is the read-write grant (ADR 0091; ADR 0133 for a component) |
   | proposal `http` → `-Sp3,http` | `--allow-http` | |
   | proposal `sockets` → `-Sp3,inherit-network` | `--inherit-network` | upstream passes no name-lookup grant, so neither does this |
   | world `wasi:http/service` → `serve -Scli --addr=127.0.0.1:0` | `serve --addr 127.0.0.1:0` | the address is read from the first stderr line containing `http://`, as `get_http_server` reads it |

   - **The root is copied.** Each test copies `root` into its own `t.TempDir()`, so the fetched corpus is never written and tests do not share a directory. Upstream writes the root in place and deletes `*.cleanup` afterwards (`_cleanup_test_output`), which serializes its tests.
   - **Not passed.** No other flag is passed. A guest that needs a grant upstream's adapter does not give it fails here as it would there.

3. **The verdict is upstream's.**
   - **Pass.** A test passes when every operation's expectation holds, judged as upstream's runner judges it. Our own expectation of what the guest should do plays no part.
   - **The map.** `cmd/burroughs/testdata/wasip3-expectations.tsv` lists each test expected to fail, one per line: the test name, `fail`, and a reason. The reason is exactly one of:
     - `refused:<name>`: a refusal the CLI states by name. Examples: an interface Burroughs does not serve, such as timezone, or a feature refused under #1370 ruling 2.
     - `#NNNN`: a filed defect.
     - `upstream:<issue URL>`: a failure upstream's own expectations record for wasmtime, citing the same issue.
   - **Lane outcomes.** An unmapped failure fails the lane. So does a mapped test that passes, which is upstream's `Outcome.evaluate` rule: a stale map is a red map, because a map that cannot go stale is a list.
   - **No silent skip.** There is no skip list. A test that cannot run, such as a spec naming an operation the runner lacks, is a failure, mapped like any other.

4. **The bound is a place, not upstream's 5 s.** Each `wait` is bounded at a generous multiple of upstream's default, stated in the test as a constant with the reason. An interpreter under `-race` is not wasmtime's JIT, and a timeout is a deviation from upstream's harness that the lane must say it makes. A run that reaches the bound fails with the operation that was waiting and the process's stderr.

5. **The license, and `make strict`.** A tree without the fetched suite skips under the same license the core lane uses, naming `make wasi-tests`. Under `BURROUGHS_NO_SKIP=1` the skip is a failure. CI fetches the suite in every job that runs the lane.

6. **Platforms.** The lane runs where CI's gating matrix runs `cmd/burroughs`'s tests: `ubuntu-24.04` (amd64, TSO), `ubuntu-24.04-arm` (arm64, weakly ordered) and `macos-15`. That is G-1's two orderings.
   - **Windows** is `windows.yml`, a measured workflow and not a gate. There the runner takes `do_kill`'s own branch: `terminate`, and the `_windows_terminated_by_runner` exit-code allowance.
   - **A failure on one platform only is a row of the lane's own map, scoped to that platform.** The row's optional fourth field is `os:<goos>[,<goos>]`. On those systems the row maps the failure, and everywhere else the test is expected to pass. That is how the map names a difference between platforms, and otherwise it is the same on every OS.
   - **A whole-lane row in `.github/windows-triage.tsv` is not used.** That map keys on the top-level test name, so one row for `TestWASIP3SuiteMatchesUpstreamExpectations` would hide every later Windows failure of the lane.
   - This record said the Windows triage map was the place until the lane's first Windows reading. That reading was `filesystem-rename`, #1631, and it showed the cost of that granularity.

## Consequences

- **The board is new and is printed by the lane:** pass, mapped-fail and unmapped-fail per area. The `unsupported` column of the core lanes does not move, structurally: the core suite's questions are unchanged.
- **Every failure in the first reading gets one of two things, in the PR that lands the lane:** a `refused:` reason that the CLI's own refusal message confirms, or a filed defect with its number.
  - **A wrong answer in a default-on gate's population is a defect.** It is repaired in its own slice, after a neuter run, and no gate moves without Scott's stamp.
  - **v3's closing condition 3** is met when the map holds only `refused:` and `upstream:` reasons.
- **The runner is an instrument,** charged to the WASI 0.3 interfaces it judges, and its PR states its `unsupported` delta as structural.
- **The pin goes stale by design** (#42's posture): upstream additions arrive only when `rev` is bumped.
- **What this record does not decide:**
  - the component-model suite's lane (C1, #1603, which has its own design record);
  - any gate's position;
  - any CLI flag. A test that needs a flag the CLI lacks is mapped `refused:` or filed, and is never answered by adding a flag in the lane's PR.
