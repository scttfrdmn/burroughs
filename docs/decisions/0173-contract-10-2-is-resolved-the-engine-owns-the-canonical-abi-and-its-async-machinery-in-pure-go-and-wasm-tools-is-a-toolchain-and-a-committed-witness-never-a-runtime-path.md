# 0173 — Contract §10.2 is resolved: the engine owns the Canonical ABI and its async machinery in pure Go, and wasm-tools is a toolchain and a committed witness, never a runtime path

Date: 2026-12-13 · Status: **accepted**, 2026-12-14, on Scott's stamp of the wording below, in session: *"approved as worded"*, to the recommendation to stamp option 1 as proposed ([recorded on #1654](https://github.com/scttfrdmn/burroughs/pull/1654#issuecomment-7687510074) and [on #11](https://github.com/scttfrdmn/burroughs/issues/11#issuecomment-7687510260) by the actor it was given to). It was held at *proposed* for that stamp, because the resolution is marked in contract text. This is D1 of the v0.21.0 plan ([#1617](https://github.com/scttfrdmn/burroughs/issues/1617), [#1615](https://github.com/scttfrdmn/burroughs/issues/1615)), and it resolves [#11](https://github.com/scttfrdmn/burroughs/issues/11) (`type:contract`). It also marks §10.7, which [ADR 0004](0004-versioning-and-contract-independence.md) resolved and the contract's text never recorded ([#16](https://github.com/scttfrdmn/burroughs/issues/16)).
- **It retires a lean of Scott's, so the stamp is his.** The lean is not an ADR. But the tree departed from it without any decision doc saying so, and only he can retire it.
- **Provenance:** the actor proposed the text, and the stamp is Scott's. It was given in session and recorded by the actor, so it has no independent provenance, and commits resting on it are `Ratio-Class: carried`.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

§10 item 2 reads: *"Component model scope: own canonical-ABI implementation vs interoperating through wasm-tools/jco for lifting/lowering while owning the async/task machinery."*

**Scott's lean, on #11, 2026-08-03:** *"interop through wasm-tools for lifting/lowering; own the async/task machinery."* The same comment set its falsifier: *"The lean is the answer unless v3's measurements contradict it."* #11's body named the tension. [ADR 0003](0003-spec-harness-and-error-contract.md) kept non-Go tooling out of the *oracle* path, and *"whether the same argument applies to the runtime path is exactly what this question has to settle."*

**The tree went the other way, and no record says so.** Each of these is the engine's own Go, with no runtime dependency:
- the loader and the Canonical ABI's lift and lower ([ADR 0084](0084-the-component-loader-and-canonical-abi-lift-lower-for-value-types-sync-only-behind-gate-components.md), `gate:components`);
- the async ABI ([ADR 0086](0086-the-async-canonical-abi-behind-gate-async-opens-phase-3.md), `gate:async`);
- the threads family's first phase ([ADR 0100](0100-phase-1-of-the-shared-everything-threads-family-is-modelled-behind-gate-cm-threads-each-form-landing-only-once-it-has-a-committed-oracle.md), `gate:cm-threads`);
- WASI 0.3's host (since `v0.14.0`).

All three gates are default-on, each by a stamp of Scott's. The semantics are the pinned reference model's (`definitions.py` at 2e7895c, [ADR 0102](0102-the-pinned-reference-defines-the-semantics-and-a-toolchains-stricter-refusal-is-followed-unless-burroughs-implements-and-witnesses-what-the-pin-admits.md)), read against wasmtime 49.0.3. **ADR 0084 does not cite #11 or the lean.** So the lean has stood on #11 for four months, telling its reader that lifting and lowering are to be wasm-tools', while the tree did both itself. That is the foreclosing-words shape: a sentence that tells the next reader the project is in a state it is not.

**v3's measurements, which the lean was waiting for.** Both upstream suites now run on lanes against the engine's own implementation:
- **The component-model suite** at fcdecfa3 ([ADR 0172](0172-the-component-model-suites-lane-runs-each-command-against-internal-component-at-the-default-gates-judges-answers-not-messages-and-maps-every-fail-to-a-filed-defect.md), `TestComponentModelSuite`), read on main 06b61a39, 2026-12-13, darwin/arm64:
  - pass 743, fail 279, unsupported 439, blocked 386, nyi-fail 34;
  - every fail is mapped to a filed defect.
- **wasi-testsuite's wasip3 specs** at de056c60 ([ADR 0169](0169-the-wasi-testsuite-wasip3-lane-drives-the-burroughs-cli-as-upstreams-adapters-drive-a-runtime-and-every-non-pass-is-a-named-refusal-or-a-filed-defect.md), `TestWASIP3SuiteMatchesUpstreamExpectations`), read on the same tree: pass 47, mapped-fail 8, unmapped-fail 0.

The figures are dated, and they are not what this decision rests on. What it rests on is below.

**What interop through wasm-tools could mean at run time.** wasm-tools 1.258.0's subcommands (`wasm-tools --help`) cover the toolchain:
- they parse, print, validate, dump and strip;
- they compose and link components;
- they form a component from a core module (`component new`, `component embed`);
- they generate a guest-side dynamic library for a WIT world (`wit-dylib`, *"for example, of creating a component from an interpreter"*).

None of them lifts or lowers a value at a call. That is a runtime's work, and in the Rust ecosystem it lives in wasmtime's component module, not in wasm-tools. jco's `transpile` does lift and lower, in the JavaScript glue it generates. Neither is reachable from a pure-Go engine at run time.

## Options

1. **Resolve §10.2 as the tree stands, and retire the lean with its reasons.** The engine owns lifting and lowering and the async and task machinery, in pure Go. wasm-tools stays a toolchain and a committed witness, never a runtime path.
2. **Keep the lean: move lifting and lowering to wasm-tools or jco.** Rejected, for three reasons, each sufficient alone:
   - **There is no runtime library to interoperate with** (Context). What does lift and lower, wasmtime's component code and jco's generated JavaScript, is Rust and JavaScript.
   - **No cgo, pure Go** (`CLAUDE.md`'s conventions, and the engine's dependency-free `go.mod`). Linking Rust would need cgo. A subprocess per call is not a runtime path. And a toolchain compiled to Wasm and run inside Burroughs would make every boundary crossing a guest call into a second module.
   - **The lean's split does not hold in the async ABI.** It assigned lifting and lowering to interop and the task machinery to the engine, but the two are one mechanism:
     - a subtask's result is lowered under the caller's run slot, or queued in its in-host window until the holder leaves host code (`internal/component/async_lower.go`'s `onResolve`, [ADR 0101](0101-a-component-instance-executes-one-task-at-a-time-through-a-run-slot-released-only-where-the-reference-suspends.md)'s result-store amendment);
     - a stream copy lowers into guest memory as the read becomes ready (`internal/component/hostproducer.go`'s `copyIntoLocked`);
     - `cabi_realloc` is guest code that a lowering calls while the scheduler holds the slot.
     A lowering outside the engine would have to re-enter its scheduler for each of these.
3. **Leave §10.2 open until v3's closing conditions are met.** Rejected. §10.2 asks about scope, not conformance, and the lanes' defects are tracked where they belong, each as a filed issue. An open item would go on telling its reader that the engine has not decided whether it owns the ABI, when the tree has owned it since ADR 0084 (2026-09-09), with the gate on by default since 2026-09-11 and first released in `v0.6.0`.

## Choice

**Option 1.** The text Scott stamped, now in the contract's §10:

**§10, item 2:**

> 2. Component model scope — **resolved** by Scott's stamp on #11 (ADR
>    0173): the engine owns the canonical ABI's lifting and lowering and the
>    async/task machinery, in pure Go, judged by the pinned reference model
>    and the upstream component-model suite. wasm-tools is a toolchain and a
>    committed cross-check, never a runtime dependency. Kept in place for
>    item 3's reason.

**§10, item 7:**

> 7. Contract versioning — **resolved** by decision 0004 (Scott, 2026-07-30):
>    the contract versions independently of the engine, and every release
>    states which contract version it implements. Kept in place for item 3's
>    reason.

**What interop remains, and where each use is recorded:**
- **wasm-tools as a toolchain.** A guest is formed with it, for example the fork's components by `wasm-tools component new` ([ADR 0114](0114-the-forks-wasi-0-3-work-targets-goos-wasip3-on-goarch-wasm-and-the-wasi-pin-is-0-3-0-semantics-admitting-0-3-x-by-semver.md)). Forming a guest happens before the engine sees it.
- **wasm-tools as a committed witness.** `make cmcorpus` runs wasm-tools 1.258.0 once. Its images are committed with their provenance, and `text.EncodeComponent`'s bytes must equal them with custom sections stripped ([ADR 0171](0171-the-component-suites-front-end-is-a-go-reader-of-component-text-in-internal-text-and-wasm-tools-1-258-0-is-a-committed-witness-its-bytes-must-equal-with-custom-sections-stripped.md)). No test invokes the tool, which is [ADR 0011](0011-wat-parser-return-form.md)'s form.
- **wasmtime 49.0.3 as a second reading.** Its verdicts are recorded and compared, and it never answers in place of the engine.
- **jco** is not used.

## Consequences

- **§10 has one open item, 6** (#15). Its trigger is upstream (golang/go #77141).
- **#11 and #16 are shut when the text lands.** The contract's own §10 becomes #16's index.
- **The contract's version is unchanged** (v0.1), as for every stamp before it (ADR 0160's consequences).
- **No code changes, and no gate moves.**
- **Commits:** this record was one commit. The contract text and the CHANGELOG entry are the commit after the stamp, which replaced `proposed` with the stamp's citation. The PR merged only after that commit.

## Not decided here

- **ADR 0003's oracle rule** is unchanged. It governs the oracle path, and this record governs the runtime path. They agree: non-Go tooling is in neither the runtime nor the verdict.
- **§10.6**, which of §§2–8 an eventual Go port's `GOOS=wasip3` takes as reference host requirements.
- **CM 0.3.1's features**, deferred by #1370's ruling 2 until a Go guest needs one.
