# 0170 — A component's environment is `ComponentConfig.Env`, in `WASIP1Config.Env`'s `KEY=VALUE` shape, split at the first `=`, and `burroughs run` and `serve` reach it through `--env`

Date: 2026-12-13 · Status: **accepted** on Scott's answer of 2026-12-12, *"Add Env (Recommended)"*. The question offered `ComponentConfig.Env []string`, *"KEY=VALUE", default none, in `WASIP1Config.Env`'s shape*, with `burroughs run --env` reaching a component and `burroughs serve` gaining `--env`. He was asked in session, and the actor it was given to recorded the answer on [#1617](https://github.com/scttfrdmn/burroughs/issues/1617) and [#1621](https://github.com/scttfrdmn/burroughs/issues/1621). So it has no independent provenance (*a `Status:` field is a citation to an approval*, [the law](../laws/decisions-and-thesis.md#a-status-field-is-a-citation-to-an-approval-and-approvals-are-artifacts-with-provenance)). This record decides only what the answer left open: the split, the refusal, the versions served, and the CLI's grammar.

## Context

[0119](0119-wasi-0-3s-random-clocks-and-remaining-cli-functions-are-served-synchronously-a-random-request-is-capped-at-the-oracles-2-26-bytes-and-a-lowers-realloc-runs-in-a-context-of-its-own.md) served `wasi:cli/environment`'s `get-environment` as an empty list. It said so: *"`get-environment` stays empty: #1232 grants neither, and `ComponentConfig.Env` would be public API."* `burroughs run` refused `--env` for a component, *"this build's component host serves an empty environment"*, and `burroughs serve` had no `--env` at all.

The wasi-testsuite wasip3 lane (W1, [0169](0169-the-wasi-testsuite-wasip3-lane-drives-the-burroughs-cli-as-upstreams-adapters-drive-a-runtime-and-every-non-pass-is-a-named-refusal-or-a-filed-defect.md)) found that gap is 12 of its 55 tests:
- `cli-env` runs with an environment and reads it back;
- the 11 `http-client*` tests are services that find the runner's server through `HTTP_SERVER_*`.

Every one of those 12 is mapped to #1621. The approval 0119 named as missing is Scott's answer above.

**The oracle.** `env-pairs.wasm` (`internal/component/testdata/env-pairs.wat`) reads `wasi:cli/environment@0.3.2`'s `get-environment`, and `env-check` names the first step that differs from (`A`, `1`), (`B`, `x=y`), (`C`, `""`) in that order. On wasmtime 49.0.3 (`env-pairs.reading`, 10 of 10 per line):
- `--env A=1 --env B=x=y --env C=` reads 0, and `run` exits 0;
- with no `--env` it reads 1 (no pairs), and `run` exits 1;
- with the first two reordered it reads 2.

So wasmtime splits each entry at its **first** `=`, keeps an empty value as empty, and keeps the order given.

## Options

1. **`Env []string`, `KEY=VALUE`**, `WASIP1Config.Env`'s shape. This is the answer.
2. `Env map[string]string`. It loses the order, which wasmtime keeps and `env-check reordered` reads.
3. `Env []EnvVar{Name, Value}`. It needs no split, but it is a second shape for one idea in one package.

## Decision

1. **`ComponentConfig.Env []string`.** Each entry is `KEY=VALUE`, and the zero value grants no environment, as before.
2. **Each entry is split at its first `=`.** Its name is what is before it and its value is everything after it, so `B=x=y` is (`B`, `x=y`) and `C=` is (`C`, `""`). That is the reading above.
3. **The order is the slice's.** Duplicates are passed as given, as `WASIP1Config.Env`'s are.
4. **An entry with no `=` is refused,** by `Run` and by `LoadComponent` alike, naming the field and the entry, `checkMaxInstanceTasks`'s shape.
   - **Here the two configurations differ.** `WASIP1Config.Env` hands its entries to the guest's `environ` as bytes, and preview 1 has no tuple to split into. A component's environment is `list<tuple<string, string>>`, so an entry with no `=` has no value to give, and inventing an empty one would answer a question the embedder did not ask.
   - The name is not otherwise checked, again as `WASIP1Config.Env`'s is not.
5. **The pairs are served at both `wasi:cli/environment@0.2` and `@0.3`.** `get-environment` already has one implementation registered for both, and its signature is the same in each.
6. **Every instance gets the environment:** `Run`'s, and each instance `Component.Handler` serves a request on, as `Args` reaches them. The slice is copied at load, so an embedder's later change to it does not reach a running component. That is `Preopens`' rule.
7. **`burroughs run --env` reaches a component.** It has the same grammar as for a `wasip1` command: `NAME=VALUE`, or a bare `NAME` taking this environment's value, refused when unset (#830). The refusal *"a component takes no --env"* is removed.
8. **`burroughs serve` gains `--env`,** parsed by run's own flag type, as its other grant flags are (0137). Its usage line and help name it.

## Consequences

- **The public surface grows by one field.** The type's godoc list *"Where this differs from WASIP1Config"* loses *"Env: a component reads its environment through wasi:cli/environment, not modelled here"*, and gains Env with decision 4's difference.
- **The lane's 12 #1621 rows** are expected to pass once `run` and `serve` pass the environment. A row that then passes is stale and is removed. One that still fails is remapped to whatever it now fails on, so the map says what it is.
- **The witnesses** are `env-pairs` at both configured paths against the reading, the refusal of an entry with no `=` at both, and the CLI's `run --env` and `serve --env`. Each has a neuter run at its site.
- **Nothing is gated.** The field is inert at its zero value.
- No contract text changes, and no stamped ADR is reversed. 0119's empty environment was a stated absence pending this approval, not a decision against it.
