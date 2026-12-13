# 0171 — The component suite's front end is a Go reader of component text in `internal/text`, and wasm-tools 1.258.0 is a committed witness its bytes must equal with custom sections stripped

Date: 2026-12-13 · Status: **accepted**, as C1 of the v0.21.0 plan ([#1617](https://github.com/scttfrdmn/burroughs/issues/1617)), which Scott approved in plan mode on 2026-12-12. The plan named the choice; this record decides its comparator, its domain and what the reader declines. The approval was given in session and recorded by the actor it was given to, so it has no independent provenance (*a `Status:` field is a citation to an approval*, [the law](../laws/decisions-and-thesis.md#a-status-field-is-a-citation-to-an-approval-and-approvals-are-artifacts-with-provenance)). Its issue is [#1603](https://github.com/scttfrdmn/burroughs/issues/1603).

## Context

v3's second closing condition is *the component-model suite read and mapped* (Scott's answer *"Read and mapped"*, on #1617). The suite is WebAssembly/component-model's `test/`, pinned at `fcdecfa3` (2026-12-10). It holds 81 `.wast` files, and upstream's `nyi.txt` names 7 of them as landing ahead of an implementation. Every one is written in component text.

**Nothing in the tree reads component text.**
- `internal/text` reads core text, and `text.EncodeModule` emits the bytes the core decoder reads ([0011](0011-wat-parser-return-form.md)).
- The 23-byte fixture in #1599 was assembled by hand for that reason.
- A component witness is a `.wat` that wasm-tools compiled, committed beside its `.wasm` (`internal/component/testdata`).

**No reference text reader exists to compare with.** The reference model, `definitions.py`, has no text format. The Explainer's text grammar is informative, and it leaves the desugaring open: where an inline export goes, and in what order an inline alias is hoisted. In practice the wast crate, which wasmtime and wasm-tools share, decides it.

**What the pinned tool encodes.** wasm-tools 1.258.0 `json-from-wast` converts 77 of the 81 files.
- Three of the four it refuses are in `nyi.txt`: `async/big-interleaving-test`, `async/forward` and `values/post-return`. Each uses a `canon` builtin that 1.258.0 does not parse.
- The fourth, `validation/version-suffix`, is not in `nyi.txt`. 1.258.0 has no `(version-suffix …)` attribute.
- The other four `nyi.txt` files convert, and are in the corpus like any other file.

The 77 files hold 831 component-carrying commands, and the tool emits an image for 826 of them. **694 come from component text.** The other 132 come from `binary` literals, and `assert_malformed`'s 5 `quote` forms are text that must fail to read, so they carry no image. Every image carries a `name` custom section in each core module and a `component-name` custom section in each component: they are wasm-tools' encoding of the text's identifiers.

**The precedent.** `make xcorpus` runs wabt once, commits its images with a provenance manifest, and no test invokes it (0011's ruling: *wabt as a one-time generator of a committed cross-check corpus … never as a gate in the verdict path*). `TestTheEncoderEmitsTheModuleTheTextDenotes` compares `text.EncodeModule` byte for byte with that corpus, with one named divergence class.

## Options

1. **A Go reader in `internal/text`, cross-checked by a committed wasm-tools corpus.** This is the plan's choice. It is the most code. It keeps a non-Go binary out of the conformance loop (#8), and every component witness after it can be written in text.
2. **The lane reads wasm-tools' committed output as its input.** It is the least code. But wasm-tools' encoding then becomes a premise of every verdict, which is #8's objection. The 4 files it cannot convert would be unreadable, not refused, and a suite bump would need the tool again.
3. **The lane invokes wasm-tools at run time.** This puts a non-Go binary in the verdict path, which 0011 ruled out.

## Decision

1. **`text.EncodeComponent(src []byte) ([]byte, error)`** reads one `(component …)` form and emits a component binary. The component decoder stays the authority on what the bytes mean and whether they are accepted (0011's form, one level up). A nested `(core module …)` is encoded by the core encoder `text.EncodeModule` already uses, so the core text has one reader.
2. **The reader encodes what the text denotes, not what the engine serves.** A construct the decoder refuses, such as a CM 0.3.1 feature under #1370's ruling 2, is still encoded, from Binary.md at the suite's pin. The decoder refuses it by name, and the lane counts that refusal.
3. **The reader declines two kinds of construct, each by name.**
   - **Not read yet.** A construct this reader has not reached, such as an inline export of a nested component or the `thread.spawn-*` builtins. None occurs in the corpus's text at this pin. A decline is counted, and the count opens at zero, so a new one is a regression. C2's board counts one `unsupported`.
   - **No witness.** A construct the pinned tool cannot encode, such as `version-suffix` and the `nyi.txt` builtins. A construct with no external witness would be one witness talking to itself, which 0011 rules out.
4. **`make cmcorpus` is the witness.** It runs wasm-tools `json-from-wast` once over every file at the suite's pin and asserts the tool's version is `1.258.0`. It commits `testdata/cmcorpus/manifest.json` and `images.bin`. For each image, the manifest records the file, the line, the command, the source form, a digest and an extent, plus the tool's version and the suite's rev. No test invokes the tool and CI never sees it. It has no `-drift` sibling, for xcorpus's reason: a drift check would install the tool the artifact exists to avoid.
5. **The comparator's domain is the images wasm-tools made from component text.** That is 694 at this pin. `binary` literals are not the encoder's output, and a `quote` form must fail to read.
6. **The comparator.** `text.EncodeComponent` of a command's source must equal its corpus image byte for byte, once every custom section is stripped on both sides, at every nesting level.
   - Identifiers denote nothing in the binary, and wasm-tools encodes them as custom sections.
   - Any other difference fails, unless it is in a named class whose reason has been read, as with core's blocktype class.
   - The count compared is held at an exact floor, re-based in the PR that moves it.
   - The tool's desugaring is the authority for order, because no reference text reader exists to be one.
   - **One class is named: an active element segment on table 0 written with `(table $t)`.** The core encoder follows the reference interpreter's `encode.ml`, whose `Active ({it = 0l; _}, c)` arm writes flag 0 for any segment on table 0. wasm-tools keeps flag 2, with the table index, when the text names the table. The class holds where every core section is equal except the element section, and the two element sections decode to equal segments. Its count is held at an exact ceiling, so the class cannot absorb a row unread.
   - **Measured at this record's implementation:** 680 identical, 14 in the element-segment class, 0 failed, 0 declined, 137 not text. The reader reads every one of the 694.
7. **`make cm-tests` fetches the suite.** It fetches component-model's `test/` at `fcdecfa312c904f46546ab9bc68a686a5c4157f9` into a gitignored `testdata/component-model`, in `fetch-wasi-tests.sh`'s form. The script's `files=` is the population every door asserts, and the corpus's test asserts the manifest's rev against the script's. A tree without the suite skips under a license, so `make strict` fails there. C2's lane reads the same checkout.

## Consequences

- The reader is engine code with no public surface, behind `internal/`. A public text entry point would be its own decision.
- The reader covers the corpus's text at this pin, so the C3–C8 slices move the lane's verdicts rather than the reader's reach. A suite bump that adds a form the reader declines shows as a decline count above zero in that bump's PR.
- A component witness in a test can be written as text and encoded at test time. The committed `.wat`/`.wasm` pairs already in `internal/component/testdata` stay as they are. Converting them is not this record's work.
- A suite bump re-runs `make cmcorpus`, and the manifest's rev changes with it. A newer wasm-tools moves the corpus's version, and is its own PR, because it can move what the comparator treats as the denotation.
- `version-suffix` and the 3 `nyi.txt` files stay declined by name until a witness that encodes them is pinned.
