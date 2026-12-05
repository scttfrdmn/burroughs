# 0160 — Contract §10.4 is resolved: H-3's MUST is engine shutdown on every public door that makes a host call, and its MAY is the Component Model's `subtask.cancel`

Date: 2026-12-04 · Status: **accepted**, 2026-12-04, on Scott's stamp of the wording below, in session: *"yes"*, to the recommendation *"Stamp R2 as written"*, which is option 1 ([recorded on #13](https://github.com/scttfrdmn/burroughs/issues/13#issuecomment-7426329523) by the actor it was given to). It was held at *proposed* for that stamp. This is row R2 of the v0.18.0 plan ([#1480](https://github.com/scttfrdmn/burroughs/issues/1480)), and it resolves [#13](https://github.com/scttfrdmn/burroughs/issues/13) (`type:contract`).
- **The ruling it carries out:** Scott's, in session on 2026-12-03, recorded on #13: *"resolve §10.4"*. The MUST is met by engine shutdown, and the MAY is a v3 matter, served on the component path by `subtask.cancel`. The contract text removes *"(open: §10.4)"* and marks §10 item 4 resolved, as #12 did for T-5. *"The wording comes back for Scott's stamp."*
- **The text is the actor's, and the stamp is Scott's.** The ruling fixed what the text must say, not its words, and §§0–9 are not edited without Scott's sign-off. So this record was proposed until the stamp existed. The ruling and the stamp were both given in session, so both records are the actor's own, and the commits resting on them are `Ratio-Class: carried`.

**Every citation into this tree names a symbol rather than a line** ([ADR 0047](0047-a-location-citation-is-path-qualified-and-names-a-symbol-and-the-positional-population-is-pinned-rather-than-banned.md)).

## Context

H-3 reads: *"Cancellation: a thread parked in a blocking host call MUST be interruptible by engine shutdown and MAY be interruptible by a guest-visible cancel primitive (open: §10.4)."* §10 item 4 reads *"Cancellation of blocked host calls (H-3)."*

**The ruling's premise is that the MUST is met.** It was false when the ruling was given, and three slices of the plan made it true:
- **Preview 1's `fd_read` on stdin**: grave [#1492](https://github.com/scttfrdmn/burroughs/issues/1492), [ADR 0157](0157-a-preview-1-fd-read-on-stdin-waits-on-its-context-while-a-goroutine-reads-only-what-it-asked-for-so-close-ends-a-thread-parked-there-and-a-cancelled-read-keeps-its-bytes.md).
- **Every other preview-1 host call that can wait outside the engine**, and a census keyed by host function that fails on one no row lists: grave [#1499](https://github.com/scttfrdmn/burroughs/issues/1499), [ADR 0158](0158-every-preview-1-host-call-that-can-wait-outside-the-engine-waits-on-its-context-while-a-goroutine-makes-the-call-and-a-census-keyed-by-host-function-says-how-shutdown-reaches-each.md).
- **The component path's five cases the census found**: grave [#1502](https://github.com/scttfrdmn/burroughs/issues/1502), [ADR 0159](0159-a-components-stdio-writes-stdin-read-and-fifo-open-wait-on-the-agents-context-through-preview-1s-streams-and-a-sync-subtask-cancel-waits-on-it-too-so-close-ends-every-component-host-wait.md). The census has no `none` row after it.

**The public doors.** Engine shutdown reaches a host call through two of them:
- `WASIP1Process.Close`, the preview-1 handle `WASIP1Config.Start` returns (since v0.18.0, ADR 0152). `WASIP1Config.Run` ends its run through the same teardown.
- `Component.Close`, for a loaded component and its `Handler`.

**The core `Instance` makes no host call.** `Instantiate` links nothing (ADR 0029, ADR 0082), and an embedder cannot register a host function (#804). So H-3 is vacuous there, and its `Close` (ADR 0150) ends a call in flight at its next safepoint.

**What shutdown cannot end, and so must name.** T-5.4 says *"a case that provably cannot be ended MUST be named in the engine's documentation and reported as shutdown's error rather than returned over silently."* The census prints two gaps, and both are one case: ADR 0158's swap window (α).
- A target that `Stat`s as a regular file and is swapped for a FIFO before the open is opened on the agent's goroutine.
- That holds for preview 1's `path_open` and for WASI 0.3's `open-at` (`(*fsDescriptor).openFile`), and for a directory swapped before `OpenRoot`.
- `Close` waits out its bound and returns `ErrCloseIncomplete` naming the thread still running, so the case is reported. The public `Close` docs do not name it, and T-5.4 says they must.

**The MAY.** The battery's H-3 entry registered no MAY case, *"for T-5's reason: an allowed-outcome set authored now would be this battery inventing the semantics."* The Component Model has since supplied the semantics. A guest that cancels a pending host call with `subtask.cancel` sees it end as cancelled, and `TestWaitCancelMatchesWasmtime` reads that against wasmtime 49.0.3. Preview 1 has no guest-visible cancel, and the ruling sends the MAY to v3 rather than inventing one.

## Options

1. **Remove *"(open: §10.4)"* and append a stamp note, as #12 did for T-5 (the ruling's form).** The clause's words are unchanged apart from the parenthesis. The note records the resolution: the MUST's doors, the case named under T-5.4, and the MAY's primitive. §10 item 4 is marked resolved in place, kept for item 3's reason, which is that deleting an item renumbers every citation below it.
2. **Strike the MAY sentence.** It would make H-3 a pure MUST. Rejected: the ruling resolves the MAY rather than removing it, and the MAY permits what `subtask.cancel` does. Striking it would make a served behaviour look like one the contract has no view on.
3. **Define a guest-visible cancel primitive in the contract now.** Rejected by Scott's lean of 2026-08-03 on #13: inventing one before WASI 0.3's would mean aligning two designs later.
4. **Leave §10.4 open until the swap window is closed.** Rejected: T-5.4 already says what an unendable case requires, which is to be named and reported, and the window meets both once its sentence is written. Closing it needs `O_NONBLOCK` on the open or a refusal, each with the accept-direction costs ADR 0158 states.

## Choice

**Option 1.** The proposed text, for Scott's stamp:

**§5, H-3:**

> - **H-3.** Cancellation: a thread parked in a blocking host call MUST be
>   interruptible by engine shutdown and MAY be interruptible by a
>   guest-visible cancel primitive.
>   *§10.4 resolved by Scott's stamp on #13 (ADR 0160), dated DATE. The MUST
>   is met by `WASIP1Process.Close` (and the teardown `WASIP1Config.Run`
>   shares with it) and by `Component.Close`: every host call that can wait
>   outside the engine waits on its call's context, and a census keyed by host
>   function fails on one that does not (ADRs 0157–0159). The core `Instance`
>   links no host function, so the clause is vacuous there. One case is named
>   under T-5.4 rather than ended: a target swapped for a FIFO between an
>   open's `Stat` and the open itself is opened on the agent's thread, and
>   `Close` reports it as `ErrCloseIncomplete`. The MAY is v3's: on the
>   component path the guest-visible cancel is the Component Model's own
>   `subtask.cancel`, and this contract defines no primitive beside it, so that
>   one cancellation design is aligned with WASI 0.3 rather than two.*

**§10, item 4:**

> 4. Cancellation of blocked host calls (H-3) — **resolved** by Scott's stamp
>    on #13 (ADR 0160): the MUST is engine shutdown, and the MAY is the
>    Component Model's `subtask.cancel`, a v3 matter. Kept in place for item
>    3's reason.

`DATE` is the stamp's date, filled when it is given: the contract reads *"dated 2026-12-04"*. The text above is otherwise what was stamped, word for word, and the contract carries it so.

## Consequences

- **The battery** (`docs/litmus-battery-preregistration.md`):
  - H-3's quotation loses *"(open: §10.4)"*, which `TestEveryClauseInSectionsTwoThroughFiveIsPreregistered` holds to the contract's own words.
  - The MAY paragraph becomes case `h3-a-guest-cancel-is-subtask-cancel`, discharging the MAY half on the component path, with `TestWaitCancelMatchesWasmtime` as its witness.
- **The public `Close` docs name the swap window**, `WASIP1Process.Close`'s and `Component.Close`'s, as T-5.4 requires. No signature changes.
- **#13 is shut** when the text lands.
- **The contract's version is unchanged** (v0.1). Each earlier stamp, on #694, #737 and #12, amended in place with a note, and ADR 0004 versions the contract on its own track.
- **Commits:** the contract text, the battery and the docs are one slice, merged only after the stamp. The branch held the proposed text until the stamp, and the contract and battery edits are the commit after it.

## Not decided here

- **Closing the swap window** is ADR 0158's (α), with its costs.
- **A guest-visible cancel for preview 1.** Preview 1 has none, and the ruling sends the MAY to v3.
