<!-- Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0 -->

# Laws — Operations

The operational recipes: waiting on a CI verdict, confirming a cross-architecture claim before
pushing, recovering from a squash merge's rewritten history, and running the two sweeps whose second
population only exists once the PR does.

The first three were relocated from `CLAUDE.md`, **verbatim**, when that file became a brief and a
pointer page.
Nothing was rewritten in the move — only the heading depth, which does not change the anchors
`CLAUDE.md` links to. These are recipes rather than laws, so they carry no `###` law heading and
no recall key: they are here because they exist nowhere else, and a page of pointers is the wrong
place for a shell snippet.

## Waiting on CI

**Wait on the verdict, never on a timer — and wait in the background.** After
pushing, resolve the run for `HEAD` and watch it detached:

```bash
SHA=$(git rev-parse HEAD)
for _ in $(seq 30); do   # the run takes a moment to appear; poll, don't guess
  RUN=$(gh run list --commit "$SHA" --limit 1 --json databaseId -q '.[0].databaseId')
  [ -n "$RUN" ] && break
  sleep 2
done
if [ -z "$RUN" ]; then   # no run — say WHICH no, don't just time out
  gh pr list --head "$(git branch --show-current)" --state open --json number \
    -q 'if length == 0 then "no open PR for this branch: ci.yml is `push: branches: [main]` plus `pull_request`, so a topic-branch push creates no run until its PR exists. Open the PR, then resolve the run." else "PR exists and no run appeared in 60s — that is a real anomaly, not a wait." end'
  exit 1
fi
V=/tmp/ci-verdict-$SHA.txt
echo "SHA=$SHA RUN=$RUN" > "$V"                # stamp the identity FIRST — see below
# The watch goes through scripts/detach.sh, which writes its own pid and process group into $V
# before starting and bounds the run four ways. Launch it with run_in_background.
scripts/detach.sh "$V" 1800 -- sh -c "
  gh run watch $RUN --compact --exit-status > /tmp/ci-frames.log 2>&1
  echo \"WATCH_EXIT=\$?\" >> $V
  gh run view $RUN --json jobs -q '.jobs[] | \"\(.conclusion)\t\(.name)\"' >> $V"
```

**The loop's negative has two meanings and must say which.** `ci.yml` triggers on
`push` to `main` only, plus `pull_request` — so a push to a topic branch produces
**no run at all** until its PR is opened, and `gh run watch ""` then 404s. The
mechanism is behaving correctly, but the bare loop reports that identically to
"the run has not appeared yet" — a different condition with a different remedy
(open the PR versus wait longer). *A bounded wait that cannot distinguish its own
failure modes is a timer with better manners*; the branch above asks the question
that separates them. It fired for real on #80, and the first reading was "flake
in the poll". (Directive: Scott, PR #82.)

Three separate mistakes are being avoided, and they were made in that order:

1. **`sleep N && gh pr checks` — a duration is not a completion signal.** It
   guesses low and reports a pending run as though that were news, or guesses high
   and wastes the difference; either way the shell, not the CI system, decided
   when to look. Read the verdict from the run rather than from the shell — the
   CI instance of *a command's exit status belongs to whatever ran last*.
   (Directive: Scott, PR #331.)
2. **`gh pr checks --watch` races the run's creation.** It watches whatever checks
   exist *now*, so seconds after a push it finds the previous commit's run,
   reports pass, and exits 0 — a stale green. Always resolve the run id from the
   pushed SHA. `--exit-status` then makes failure non-zero. This is *a verdict
   without an identity check is hearsay*: binding the verdict to the SHA it
   judges is the CI face of stamp-don't-deduce.
   - **`--exit-status` has a third meaning, and it is *the watcher lost the API*.** Non-zero
     from `gh run watch` says the watch did not complete successfully, which includes
     failing to *fetch* the run at all: on PR #681 it printed `failed to get run: HTTP 502`
     eleven minutes in and exited **1** while the run was still `in_progress` with every
     completed job `success`. Read as a verdict that is a red on a green run, and the whole
     slice gets re-diagnosed. So the watcher's status answers *did the watch survive* and
     the run's `.jobs[]` answers *did the work pass* — which is why the recipe above writes
     `WATCH_EXIT` and the job list to **separate lines** of the verdict file rather than
     treating the first as a summary of the second. This is [verdict channel and mechanism
     channel are different
     instruments](evidence-and-instruments.md#verdict-channel-and-mechanism-channel-are-different-instruments)
     at the CI boundary, and it is the one case where relaunching a watcher on the same run
     id does **not** breach *one run, one watcher*: the first watcher is gone, and the
     `detach: end reason=` line in its stamp file is what says so. Read that line before
     launching the second — a relaunch on a live watcher is the #658 collision, and the two
     situations differ only in a fact the stamp file already holds.
3. **Blocking the tool call wastes the wait.** Watch with `run_in_background` and
   keep working; the completion arrives as a notification. A five-minute CI run
   should cost five minutes of *CI*, not five minutes of doing nothing.
4. **`--json conclusion` cannot tell "everything passed" from "nothing ran".** A run's
   conclusion is an **aggregate**, and a run whose jobs were all skipped concludes
   `success` — truthfully. On #422, one SHA had **three** `pull_request` runs; the one
   that finished in under a minute had `citations` green and `build`, `lint`,
   `conformance`, `vuln` and `fuzz-smoke` all **`skipped`**, while the run carrying the
   verdict was still `in_progress` for another ten minutes. Reading the fast one's
   conclusion is a green over a population of one job. So read `.jobs[]` and assert the
   named jobs are **present and `success`, never `skipped`** — both `build` matrix legs
   included. Note that this is *not* mistake 2 with a different symptom: mistake 2 is the
   **wrong instance** (a stale SHA) and identity-checking fixes it, while this is the
   **empty instance** on the *right* SHA, which no amount of SHA-binding can catch. It is
   [a skip is not a verdict](boards-and-buckets.md#a-skip-is-not-a-verdict) one level up —
   a skipped job passes by asking nothing, and an aggregate over skips passes by asking
   nothing louder. A body-only `gh pr edit` creates a fresh `pull_request` run that is
   *supposed* to skip everything but the citations sweep, which is exactly why the skip has
   to be read rather than summed away. (Directive: Scott, PR #424.)
   - **Second occurrence, and the cause turns the hazard into a prediction: `gh pr edit`
     spawns a run that fires only the body-scoped jobs, so an empty instance is *expected
     after every body edit*.** PR #424's own SHA carried three runs for the same reason
     #422's did — one push plus two body edits — and the operative consequence is an
     ordering one: **the newest run on a SHA is systematically the emptiest, and the run
     carrying the verdict is the oldest**, because the push created it and the edits came
     after. Resolving "the latest run for this SHA" is therefore not a neutral tie-break
     but the reliably wrong choice on any PR whose body was edited, which is all of them
     here — the body *is* the report, so it is edited at least once after the push it
     describes. This is worth more than *watch out for empty runs*: a rule that says
     **when** to expect one is recognized rather than re-diagnosed, and re-diagnosis is
     what the second occurrence cost. (Directive: Scott, on the #424 merge — *"that makes
     it expected after every body edit rather than an anomaly, which is a better fact."*)
   - **And the same edit sequence leaves real reds on the SHA, so a red is disposed of on
     two halves or not at all.** #424's middle run *failed*: one assertion, a self-citation
     in the PR body, whose subject is the body and not the tree, and whose fix was an edit
     rather than a commit — so no later SHA exists to supersede it and the failing run sits
     on the merge candidate permanently. **A red whose subject is a superseded body is only
     superseded when a later run on the corrected body ran the same check and was green.**
     Both halves are load-bearing: the failing check identified down to its single
     assertion, *and* a later run in which **that same job** ran and passed. The first half
     alone is an excuse; the second alone is a green from a different question, since a run
     that skipped the job proves nothing about it — which is this mistake's own lesson
     turned back on the disposition. That is
     [a re-run green doesn't refute a fail](evidence-and-instruments.md#a-re-run-green-doesnt-refute-a-fail--explaining-the-fail-does)
     satisfied rather than waived: the cause is bounded, not called a flake.
   - **Third occurrence, and the hazard got worse: the newest run can now read `success` over a
     branch whose verdict is `failure`.** #422's and #424's empty greens sat beside a verdict run
     that was still `in_progress`, so reading the newest one reported *not yet known* as pass. On
     #554 the verdict run had already **completed `failure`** — two of seven jobs red — and the
     newest run on that same SHA concluded `success` over one real job and five `skipped`. So the
     wrong reading is no longer *premature*, it is **contradicted**: the emptiest run outranks a
     decided red, and nothing about the aggregate says so. The consequence for a report is a
     stronger rule than *read the job list*: **no run's conclusion but the push's may enter a
     report**, and it enters as the named jobs present-and-`success`, never as the run's own
     verdict. A parked branch is where this bites hardest — it is red for as long as it is parked,
     so every body edit adds another green above the red that explains why it is parked.
   - **The same instance is the first in which the two-halves disposition above was *applied* rather
     than derived, and it is worth naming because the halves came from different mechanisms.** #554's
     middle run failed on `citations`, down to its single assertion: three citations of the PR's own
     number in the body, a subject that is the body and not the tree. The newest run saw the
     corrected body, ran **that same job**, and passed. Both halves satisfied, and neither by the
     tool that made the mess — the local `citecheck --pr` and CI's `citations` job are two mechanisms
     agreeing in the right order, so the repair is confirmed by something other than the instrument
     that produced it. Worth naming because the second witness was **not arranged**: CI was not known
     to score a body edit, and it scored it both ways. That the intermediate red was real and public
     for about ninety seconds is
     the unavoidable shape of a sweep that runs after delivery: `closecheck` has a `--body <file>`
     form and can run before posting, `citecheck` has only `--pr`, which reads the *posted* body.
   - **`run_attempt` names membership in an attempt, not execution during it, so a job's attempt
     number is not evidence the job ran.** A `--job`-scoped re-run bumps the *run's* attempt
     counter, and every job on that run then reports the new number — including the jobs nobody
     re-executed, whose conclusions are carried forward from the previous attempt. So a verdict
     file recording `attempt=2` above seven `success` lines is, in the `--job` case, one job's
     attempt-2 result plus six of attempt 1's, and the attempt stamp says nothing about which is
     which. `started_at` is what separates them: a job that actually ran in the attempt started
     after the attempt did. This is the identity discipline of mistake 2 pointed one level down —
     binding the verdict to a SHA does not bind a *job's* verdict to the attempt whose number it
     carries — and it matters most exactly where the `--job` re-run is most attractive, namely a
     single red job on an otherwise-green run, where the carried-forward six are what the reader
     wants to trust. (Directive: Scott, on the #679 review.)

**And `sleep` is never how you wait for a signal that exists — background it and let the
wake-up arrive.** This is mistake 1 restated because restating it was necessary: it was
committed *again*, on an already-backgrounded watch: `sleep 200` polling a task's own output
file while its completion notification was in flight. Polling a background task with a timer is
strictly worse than a bare `sleep` — the signal exists and the timer replaces it with a guess.
The test is one question — **does a completion signal exist?** If yes, wait on the signal; if
no (GitHub has no "run created" event), poll for the *condition* in a bounded loop that gives up
loudly — the one honest `sleep` here, honest because it re-asks a real question where a bare
`sleep` asserts an answer. If nothing else is ready to do, say what is pending and stop: an idle
turn costs nothing, a blocked tool call costs the whole wait. (Directive: Scott, PR #103 —
*"stop using sleep"*; the rule was already written here, by the agent that broke it.)

The first two are *verdict channel and mechanism channel are different instruments* applied to
time and to identity: ask the right channel, and ask it about the right run. The fourth is the
same pair applied to *extent* — the right channel, the right run, and a question narrow enough
that the answer cannot be true of an empty set.

**And write the sentinel block to a different file from the refresh stream.** `gh run watch`
redraws a live display of hundreds of lines; if the `WATCH_EXIT` / `FINAL` / `JOB` sentinel is
appended to that same capture, the grep that harvests the verdict is scanning a haystack the
watch wrote — and on PR #460 `grep -E '^JOB'` matched the watch's own **`JOBS`** section headers,
returning dozens of progress rows as if they were the job list. Anchoring the pattern (`^JOB `)
repairs that one instance; **redirecting the two streams to two files removes the collision's
room to exist**, which is the stronger move because the display's vocabulary is upstream's to
change. The general form, with its other specimen, is
[a control is a pattern plus the text it is
handed](evidence-and-instruments.md#a-control-is-a-pattern-plus-the-text-it-is-handed), whose narrow
form this is.
This compounds with mistake 4 rather than restating it: there, a sentinel over the wrong run
reports an empty green; here, a sentinel over the *right* run is answered by the watch's own
chrome, and neither SHA-binding nor reading `.jobs[]` can see it.

**And the verdict file states the SHA it watched, stamped before the watch starts.** Mistake 2 binds
the *watch* to a SHA; nothing so far binds the **artifact**, and a verdict file that does not name its
subject is unattributable the moment a second one exists. Two backgrounded watches on one branch
completed together and only one of the two output files opened with an identifying line — so a red
belonging to a commit **two behind** was one sentence away from being reported as `HEAD`'s. What
recovered it was `gh run list --json databaseId,headSha,conclusion`, which put the red on the older
commit and showed the commit after it fully green. `--exit-status` yields a number with no subject and a
job list yields a subject with no identity; neither is a verdict on its own. Stamp `SHA=` and `RUN=`
into the file **first**, so the identity survives a killed watch that never appends anything — the kill
mode above is exactly when an unstamped file is left behind to be misread later. And when a file's SHA
is missing, never infer it from recency: the newest run on a SHA is
[systematically the emptiest](#waiting-on-ci), and the newest *file* is not evidence about which commit
it describes. Note what a re-resolution does not buy: the following commit's green was over a
`CHANGELOG.md`-only diff, so it was byte-identical Go and [refuted
nothing](evidence-and-instruments.md#a-re-run-green-doesnt-refute-a-fail--explaining-the-fail-does).
Folded in here rather than filed, on the ruling that misattributing a verdict is the most load-bearing
failure available in this recipe. (Directive: Scott, on the #539/#540 report — *"every watch output file
records the SHA it watched … charged overhead, not a new PR."*)

**One run, one watcher, one verdict file — and the question that protects it is about the watcher, not
about the run.** Two watchers on one run both write the path above, and the *later* finisher wins, which
is not the more correct one by any mechanism: on #568 the surviving line came from the earlier watcher and
carried a real bug the replacement had already fixed (`echo "… conclusion=$(gh api …) watch-exit=$?"`
expands the substitution first, so `$?` is the api call's status). What starts it every time is reading an
**absent verdict file as a dead watcher**. It is not evidence of that: the file above is written by the
watch's own final commands, so it does not exist while the watch is working, and absence is the normal
mid-flight state.

The rule this file already carried aimed the reader at `gh run list` / `jobs?filter=all` to disambiguate —
and that is **a correct rule aimed at the wrong subject**. Those endpoints answer *is the run finished*;
the question is *is the watcher alive*, and the two are independent in both directions: a live run is
consistent with a dead watcher, and a finished run with a live watcher still appending. On #554 the run
was queried one command before the second watcher was started, came back `in_progress`, and that answer
licensed nothing — the recurrence happened with the rule in hand. Ask the process, not its subject: the
backgrounded task's own status is the answer, and it is not in the GitHub API at all. If a second watcher
is started anyway, give it a **watcher-distinct path** so neither can overwrite the other; agreement
between two files is luck, not a property, and on #554 they happened to agree. (Directive: Scott, on the
#554 report — *"the rule's disambiguator answers 'is the run finished' when the question was 'is the
watcher alive'. A correct rule aimed at the wrong subject."*)

**And a job's `run_attempt` names the attempt it belongs to, never the attempt it ran in.** This paragraph
used to say something else — that `gh run rerun --job <id>` *can re-run the whole run*, so a job's attempt
must be read per job rather than from the flag. The second half is right and insufficient; the first half is
a mechanic that does not exist, and it was minted by reading the field this section now warns about (grave
[#633](https://github.com/scttfrdmn/burroughs/issues/633)). A partial re-run bumps the **run's** attempt
number and re-labels *every* job with it, carrying the un-re-executed jobs' conclusions forward under the
new number. So seven attempt-2 rows do not mean seven jobs ran.

Measured on the specimen the false version was written from — run `33451294518` (PR #566), whose attempt 2
opened at `run_started_at` `23:50:10`. `jobs?filter=all` returns **14 rows for 7 jobs**, and of the seven at
attempt 2 exactly one started after that instant (`citations`, `23:50:14`); the other six repeat attempt 1's
windows *to the second* (`build (ubuntu-24.04)`: `23:35:08`→`23:49:33` under both numbers). Replicated on run
`33916148605` (PR #632): same shape, one executed, six carried. **`--job` re-ran the job it named**, and the
report that said otherwise was reading a grouping key as a record of execution.

Two things follow, and the second is the one to carry:

- **The discriminator is time.** A job executed in attempt *n* iff its `started_at` is at or after that
  attempt's `run_started_at`. Quote that, not the attempt number, when a report claims a job's verdict is
  fresh.
- **`filter=all` is what makes carrying visible at all.** The default `filter=latest` returns only the
  latest attempt's rows — seven green, nothing on any row saying six of them are copies of a previous
  attempt. So the population rule survives its own falsified premise: read `jobs?filter=all`, and read the
  timestamps in it.

The original error was favourable, which is why it stood for four days: it over-reported a green (seven
jobs fresh where one was) and it is the direction nobody re-checks — *an unmeasured complement is not an
empty one*, and a forecast beaten is a forecast falsified. (Scott ordered a line here on the re-run
mechanic; taking the measurement it needed is what produced the grave. Ordered in session and held by no
artifact, so the commit carrying it is `Ratio-Class: carried`.)

### A launched process is a claim that something will end it

Every one of the mistakes above is about *reading* a verdict. This one is about the process that does the
reading, and it is a different failure: a watcher that outlives its verdict is a leak. One session launched
several, relaunched them after the harness killed one mid-run, and at one point had two on the same run.
The rule Scott stated for it: **no process starts without naming what ends it** — the same shape as a hard
limit being a claim about a distribution, and this project has now paid for both.

The claim is made once, in `scripts/detach.sh` ([ADR
0072](../decisions/0072-a-detached-run-is-bounded-by-a-wall-clock-timeout-and-the-sessions-liveness-because-the-launching-shell-exits-before-the-work-does.md)),
rather than re-typed per launch. **Why an artifact and not a discipline:** a habit cannot hold a timeout,
cannot record a pid *before* the work starts, and cannot be read by a later session looking for an orphan.
This is not policing typed commands — that ruling stands — it is removing this command from the set that is
typed.

Four things about it are worth knowing away from the script:

- **The bound is a timeout *and* a liveness poll, and the liveness subject is the session, not the parent.**
  Measured: the shell that types a background command is **gone within about two seconds** while its child
  runs on, so *"exit when your parent dies"* read against the immediate parent would end a watcher having
  watched nothing. And `$PPID` cannot see the truth anyway — in `zsh` a subshell inherits the variable
  rather than recomputing it, so a child reads its *grandparent* and never updates on reparenting. What a
  watcher must not outlive is the session that wanted the answer.
- **The pid goes in the stamp file before the work starts.** A pid written at exit is recorded exactly in
  the runs that did not leak. The process *group* goes beside it, because a watcher spawns `gh` and the
  killable handle is the group.
- **A terminal line is written on every path, including expiry.** A verdict file that does not exist cannot
  say whether the run was green or whether the watcher died, and that ambiguity is what one killed watcher
  actually cost.
- **The launcher must not outlive its own child.** Found by the certification battery, and found by the row
  that *used* the kill handle the script advertises: killing the group takes the status-recording wrapper
  with it, so a naive loop polls out the whole remaining deadline over a child that no longer exists — the
  leak class reproduced inside its own repair. Anything that ends the child from outside must end the
  launcher too.

**A second watcher on one run is still possible**, so *one run, one watcher, one verdict file* remains a
discipline rather than a mechanism. What changed is that the first watcher's pid is now in the file, so the
collision is visible instead of silent. (Scott's order, in session on the #658 review, held by no artifact —
so every commit in the slice carrying it is `Ratio-Class: carried`.)

**The launch is routed, because a watch backgrounded with `&` never reports.** `scripts/detach.sh … &` inside a
foreground command hands the watch to the shell, which the harness does not track. So no completion
notification arrives, and the actor waits on a signal that cannot come. `run_in_background` is the only launch
that reports. Three recorded occurrences, each caught by hand, with the process group ended from the stamp's
`kill_handle` and the watch relaunched:

1. 2026-10-28: main's push watch for 9e93247, #1166's merge.
2. 2026-10-29: the burroughs.run Pages watch for 9c941d3.
3. 2026-10-29: main's push watch for 719f032, #1177's merge, appended to the end of an issue-comment command.
   This came **after** a session note saying not to, so a note was not enough.

Three occurrences pass [the two-occurrence
bar](graves-and-sweeps.md#a-new-law-needs-two-recorded-occurrences-and-the-laws-that-have-not-fired-are-listed-at-each-cut).
On the chair's ruling of 2026-10-30 (item 1), `scripts/editroute.py`'s route 10 refuses a command whose program
is `scripts/detach.sh` and which a trailing `&` backgrounds. It finds the program past `VAR=value`, `env`,
`nohup` and a `bash`/`sh` wrapper. `2>&1` is a redirection and not a backgrounding, so the ordinary `detach.sh …
> log 2>&1; tail …` under `run_in_background` passes. **Witness:** `TestEditRouteHookRefusesBashEditsOfTrackedFiles`
refuses all three shapes and permits the ordinary form. **Neuter, run:** with the route's arm removed, exactly
the three refused arms fail.

### Merging: a verdict for the head, and a watched main, before every merge

**The procedure** (the chair's ruling of 2026-10-23):
1. `make ci` on the PR's head. It writes `.ci-verdict.d/<sha>`.
2. `scripts/ciwatch.sh <head-sha>` on the PR's CI run. It writes `.ci-verdict.d/ci-<sha>`.
3. `gh pr merge`.
4. **At once, `scripts/ciwatch.sh <merge-sha>` on main's push run**, which writes main's record.
5. If main is red, nothing else merges until it is repaired, or its red is explained by an open issue that owns it
   (`scripts/explainred.sh <sha> <issue>`). **The explanation is checked** (the chair's ruling of 2026-10-24):
   - the issue must be open;
   - it must have existed before the red run, or name one of the run's failing tests in its body;
   - every use is logged to `.ci-verdict.d/explained.log`, and listed in the next report to the chair.

**The hook fails closed.** A command `editroute.py` cannot tokenise is refused whole, naming the parse error, so an
unbalanced quote around `gh pr merge` cannot get past route 8.

**The hook enforces it, so no habit does.** `editroute.py`'s route 8 refuses `gh pr merge` unless the PR's
current head has a green `make ci` record and a green `ciwatch` record, and main's tip has a green or explained
`ciwatch` record. Each record is found by its `sha=` line, compared with the SHA that must be green, so a green
record for an older commit of the PR does not admit the merge. A head or main SHA that `gh` cannot supply is a
refusal. Witness: `TestTheMergeRouteRefusesWithoutAGreenVerdictForTheHead`, whose neuter (the comparison removed)
admits the stale case.

**Why both records:**
- **#1087 was merged past `ciwatch: FAIL not green`**: the actor read the watcher's exit code, which is the
  wrapper's. Its local gate was green, so the local record alone would have admitted it.
- **Main went red from #1085, and nothing reported it** until the actor went back. An unwatched main is now as
  much a refusal as a red one.

### Cutting a release

The procedure `v0.8.0` and `v0.9.0` were cut by, written down because it lived in their PR bodies:
1. **A release PR.**
   - Derive the version from `git tag`.
   - Move `[Unreleased]` under `## [x.y.z] - <date>`, leaving an empty `[Unreleased]` at the top, and update the
     link references.
   - Lead the block with every default-behaviour change, then the instruments, the platforms, the claim, the board
     (`make conformance`), and the known limits.
2. **`make limitcheck LIMITCHECK=--force` on that tree** (the chair's second ruling of 2026-10-24).
   - Every issue cited under Known limits must be open.
   - Read every `note` line it prints. A merged PR naming a limit in its title is how #830's fix went unnoticed:
     `v0.8.0` and `v0.9.0` listed #830 as open after #832 had fixed it in `v0.7.0`. The issue was still open, so
     only the note would have caught it.
   - **`make markercheck MARKERCHECK=--force` on the same tree**: the README's status must say it is written against
     the release being cut (see step 6's last bullet).
3. **Post the block** on the release issue, with the principal's authorisation recorded there.
4. **Merge through route 8. Then re-check on the merge SHA:**
   - `make ci`;
   - `make conformance`;
   - main's push run, by `ciwatch`;
   - the posted block diffed against the merged CHANGELOG;
   - signing, on a throwaway local tag.
5. **The signed annotated tag** on the merge commit, then push it, verify it (`git tag -v`), and record it on the
   release issue.
6. **A release re-runs the site build** (the chair's site order of 2026-10-27). The site,
   [`scttfrdmn/burroughs.run`](https://github.com/scttfrdmn/burroughs.run), generates its release block from this
   repository's CHANGELOG at the latest tag, and runs its examples against that tag.
   - Dispatch its `pages.yml` once the tag is pushed (`gh workflow run pages.yml -R scttfrdmn/burroughs.run`), and
     read the run's verdict.
   - Re-check the site's facts against the new tag, in that release's own fact pass, posted on an engine issue. #1146
     was the first, and #1841 was `v0.24.0`'s. A page that states what the previous release did
     or did not do is the foreclosing-words shape on a public surface.
   - **Draft a post on the site's blog at each cut, and at any other event of interest** (Scott, in session on
     2026-12-22, [#1842](https://github.com/scttfrdmn/burroughs/issues/1842)). Draft it from the records: the
     CHANGELOG block at the tag, the ADRs, and the issues as read through the API. An independent fact pass reads
     it and is posted on an engine issue, and the post is pushed on Scott's go, like every site push. A post that
     names a phase or a rung is re-read at the next move of the phase line, because the blog's own ladder is the
     foreclosing-words shape too. The blog stopped at `v0.12.0` for twelve releases while the docs moved at every
     cut, because this list named the docs and not the blog.
   - **The README's status is the same shape on this repository's own front door** (the chair's fifth ruling of
     2026-10-28, item 4b, #1170). Re-read its status section against the tree in the release PR, and move its
     *Written against `vX.Y.Z`* marker to the release being cut. `make markercheck MARKERCHECK=--force` (step 2)
     fails until it names that release, and `make ci` runs it too while a cut is in progress, so the release PR
     cannot merge with a front door describing the release before.
7. **List what has not fired, and post it on the release issue** (the chair's fifth ruling of 2026-10-28, item 6).
   Run `scripts/unfired.py <previous-tag>` from the main checkout, where the refusal log is, and post its output
   for Scott to retire any law or route on it. What "fired" means, and why the list is an upper bound, is in
   [the law it serves](graves-and-sweeps.md#a-new-law-needs-two-recorded-occurrences-and-the-laws-that-have-not-fired-are-listed-at-each-cut).

## Local cross-architecture verification

The dev box is arm64 — the weakly-ordered side, contract §9's own reason both CI
runners exist (`ci.yml`'s own header: x86-64/TSO plus AArch64/weakly-ordered). CI
gives both on push; a claim needing confirmation *before* pushing — a G-1
demonstration, a redistribution forecast, a flip's own board delta — needs the other
architecture locally, and **`scripts/xcheck-amd64.sh` is how**:

```bash
./scripts/xcheck-amd64.sh                              # go test ./...
./scripts/xcheck-amd64.sh go test ./internal/spec/ -run TestAllGatesOnLeavesNothingGated -v
```

It prefers **native x86_64 on `janus.local`** — real TSO hardware, not an emulation
of it — over the amd64 container under QEMU, and its header carries the reasons it is
a script rather than a recipe here. The operative governance is only
this: **every exit path names its instrument**; unavailability is `NOT RUN` at exit 4,
*mechanism and not verdict*, with CI's x86-64 runner answering one push later; and **a
PR asserting a cross-architecture claim states which instrument confirmed it**.

## Lab runs use the pinned toolchain, so the host must already have it

A lab A/B is `make lab-ab`. It runs `scripts/xcheck-amd64.sh`, which queues one pueue task on `janus.local`, and
the task runs `scripts/ab.sh`. `make lab-test` takes the same path with `go test`. **Both run on `go.mod`'s
`toolchain` line exactly**, decided on [#1468](https://github.com/scttfrdmn/burroughs/issues/1468): a figure is
about the Burroughs an embedder builds, and the pin is what builds it.

They did not before. R1's baseline and v0.17.0's janus A/Bs ran on janus's installed go1.27.0, and no task
recorded it. Base and head shared that toolchain, so each comparison was valid, but it was not the shipped
toolchain and the record did not say so. Three facts made it silent:

- under the default `GOTOOLCHAIN=auto`, an installed go newer than the pin satisfies the `toolchain` line;
- the Makefile's `export GOTOOLCHAIN` reaches only commands run on the machine that ran `make`;
- pueue captures the host's own environment, so nothing the submitter exports reaches the task.

What is in place now:

- `xcheck-amd64.sh` puts `GOTOOLCHAIN=<pin>` into the command it queues, beside `LAB_CONCURRENT`. It reads the
  pin the way the Makefile does, and it is `NOT RUN` when `go.mod` has no usable `toolchain` line. The container
  fallback is not pinned. It is never a speed instrument, so no figure comes from it.
- `ab.sh` records each arm's `go version` in `$OUTDIR/toolchains.txt`, in that arm's log as a `Toolchain …`
  line, and in the task's output, both before the rounds and in the last lines, which are the lines
  `scripts/labrun` shows. The log line is not `key: value`, because benchstat splits its table on a
  configuration value that differs between arm logs and drops the p-value. `scripts/abtoolchain.sh` carries
  the measurement.
- `ab.sh` refuses arms built by two toolchains unless `--toolchain-skew` is given. It refuses an arm built off
  its own `go.mod`'s pin unless `--off-pin "<reason>"` is given, and the reason goes into the record. A base
  older than the pin's last move builds on head's pin in the lab, so it needs `--off-pin`. To build each arm on
  its own pin instead, the command is `env GOTOOLCHAIN=go1.26.0+auto ./scripts/ab.sh … --toolchain-skew`, given
  to `xcheck-amd64.sh` directly, with every pin installed on the host.

### Installing the pin on a host with no network

`janus.local` cannot resolve `proxy.golang.org` ([#1423](https://github.com/scttfrdmn/burroughs/issues/1423)).
So `GOTOOLCHAIN=<pin>` there has nothing to download, and every lab run fails at its first `go` command until
the pin is installed. `ab.sh` names that failure as a toolchain the host cannot select. Two facts decide how to
install it. Both were measured on the dev box with the network refused (`HTTPS_PROXY` at a closed port, a fresh
`GOPATH`, and darwin/arm64 standing in for linux/amd64), and both read the same in `cmd/go`'s source:

1. **The toolchain in `GOMODCACHE` is not enough.** Every switch re-verifies `golang.org/toolchain` against
   `sum.golang.org`, even with the zip, ziphash, info, mod and the unpacked tree all in the cache. Neither
   `GONOSUMDB=golang.org/toolchain` nor `GOSUMDB=off` exempts it. The one exception is a `GOPROXY` that is a
   single `file://` URL, and with it `GONOSUMDB` applies (`useSumDB`, in `cmd/go/internal/modfetch/sumdb.go`).
2. **An executable named for the pin on `PATH` is found before any download** (`Exec`, in
   `cmd/go/internal/toolchain/select.go`). A switch that finds it never asks the checksum database.

So the recipe copies the dev box's zip, info and mod to the host as a one-module `file://` proxy. The host's own
go command fetches from that proxy into its `GOMODCACHE`, and the hash it computes is compared with the one the
dev box checked against `sum.golang.org`, before the toolchain runs. Then the pin is linked into `~/.local/bin`.
Every host action is a pueue `build` task, except one write: a tarball at a path no task has used, the same
write `xcheck-amd64.sh` makes. From the repo root on the dev box:

```bash
host=janus.local
pin=$(awk '/^toolchain /{print $2; exit}' go.mod)    # read, never typed
v=v0.0.1-$pin.linux-amd64
m=golang.org/toolchain@$v

# 1. The dev box's copy. `go mod download` checks it against sum.golang.org, and fetches it if absent.
j=$(cd / && GOTOOLCHAIN=local go mod download -json "$m") || { printf '%s\n' "$j"; false; }
sum=$(printf '%s\n' "$j" | sed -n 's/^[[:space:]]*"Sum": "\(h1:[^"]*\)".*/\1/p')
src=$(dirname "$(printf '%s\n' "$j" | sed -n 's/^[[:space:]]*"Zip": "\(.*\)",$/\1/p')")
echo "$m $sum"

# 2. The install script, which runs inside the task.
w=$(mktemp -d)
cat > "$w/install.sh" <<'EOF'
set -eu
pin=$1 m=$2 sum=$3
d=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$d/proxy/golang.org/toolchain/@v"
mv "$d"/v0.0.1-* "$d/proxy/golang.org/toolchain/@v/"
cd /
# Into GOMODCACHE without running it: the host's go hashes the zip's bytes itself.
j=$(GOTOOLCHAIN=local GOPROXY="file://$d/proxy" GONOSUMDB=golang.org/toolchain go mod download -json "$m") ||
	{ printf '%s\n' "$j"; exit 1; }
got=$(printf '%s\n' "$j" | sed -n 's/^[[:space:]]*"Sum": "\(h1:[^"]*\)".*/\1/p')
mc=$(GOTOOLCHAIN=local go env GOMODCACHE)
if [ "$got" != "$sum" ]; then
	echo "install: $m hashes to '$got' here, not $sum. Nothing ran and nothing was linked."
	echo "install: remove $d, $mc/$m and $mc/cache/download/golang.org/toolchain/@v/${m#*@}.* before retrying."
	exit 1
fi
# The first switch, through the file:// exception. It sets the toolchain's exec bits and runs it once.
GOPROXY="file://$d/proxy" GONOSUMDB=golang.org/toolchain GOTOOLCHAIN="$pin" go version
# Every later switch finds this link on PATH first, so it never asks sum.golang.org.
mkdir -p "$HOME/.local/bin"
ln -sf "$mc/$m/bin/go" "$HOME/.local/bin/$pin"
rm -rf "$d"
EOF

# 3. Stage both on the host, at a path no task has used.
stage=burroughs-toolchain-$pin-$(date +%s)
COPYFILE_DISABLE=1 tar -c --no-mac-metadata -f - -C "$src" "$v.zip" "$v.info" "$v.mod" -C "$w" install.sh |
	ssh "$host" "cat > ~/$stage.tar"
rm -r "$w"

# 4. Install, as a build task.
home=$(ssh "$host" 'echo "$HOME"')
LABRUN_DIR=$home scripts/labrun "$host" build -- sh -c \
	'd=$HOME/$1 && mkdir "$d" && tar -x -C "$d" -f "$d.tar" && rm "$d.tar" && sh "$d/install.sh" "$2" "$3" "$4"' \
	install "$stage" "$pin" "$m" "$sum"

# 5. Verify, as its own task, under the environment pueue captures.
LABRUN_DIR=$home scripts/labrun "$host" build -- sh -c 'command -v "$1" && cd / && GOTOOLCHAIN="$1" go version' \
	verify "$pin"
```

Step 5 must print the link's path and `go version go1.26.11 linux/amd64`, or whatever the pin is. If
`command -v` prints nothing, `~/.local/bin` is not on the `PATH` pueue captured from the non-interactive ssh
environment, so put the link in a directory that is. `make lab-test LABTEST='go version'` then checks the path a
lab A/B takes, at the cost of one tree copy.

**When the pin moves, run it again.** A toolchain bump is its own gated PR, and on a host with no network this
recipe is part of that PR's work. Until it runs, every lab run on that host stops at its first `go` command. A
base older than the move needs its old pin installed only for a run that builds each arm on its own pin. To
undo the install, remove the link in a `build` task. Lab runs then fail the same way until it is restored.

The recipe was rehearsed on the dev box as written, with darwin-arm64 for linux-amd64, a fake `ssh` and
`labrun`, and the far side's network refused. **It ran on `janus.local` on 2026-12-03, before this section
merged:**
- `build` task 297 installed `golang.org/toolchain@v0.0.1-go1.26.11.linux-amd64` (`h1:KyINmJ/FQdKRmDYGuTAAXkumyeR2DyUlSNHZj7XaLFg=`);
- task 298 read `/home/scttfrdmn/.local/bin/go1.26.11` and `go version go1.26.11 linux/amd64` under the environment pueue captures.

The tar carried macOS provenance headers, which the far side's tar ignored by name.

## After a squash merge, local main diverges from origin/main — verify, don't force

`gh pr merge --squash` rewrites history on GitHub: the merge commit's tree is
identical to the branch just merged, but its hash is new, so a local checkout of
that same branch now points at a commit `origin/main` has never heard of and a
plain `git pull`/`git checkout main` reports "diverged." The fix is **verify then
reset, never reset first**:

```bash
git checkout main && git fetch origin
git diff origin/main <the-branch-or-commit-just-merged>   # must be empty
git reset --hard origin/main                              # only after the diff is empty
```

An empty diff is the check that makes `reset --hard` safe here — it confirms the
"divergence" is purely the squash rewriting the commit's identity, not a real
content difference. This surfaced three times in one session, each time re-derived
from scratch; the pattern is mechanical once named; don't re-derive it.

### Rewriting a branch's commit messages is licensed, and an empty tree diff is the licence

The standing posture is *corrections by posting, not editing* — a record is appended to, never altered,
so the wrong version stays readable beside the right one. **A commit message on a branch bound for a
squash merge is the one place that posture cannot reach**, and the reason is mechanical rather than a
preference: `gh pr merge --squash` builds the merge commit's body by concatenating the branch's messages,
so a later commit saying *"the message above carries a banned form"* does not retract it. It ships both.
The scanned population is `BASE..HEAD`, and every message in it is still in that population after the
one that apologises for it.

So a message that carries a closing keyword next to a reference, or any other construct the sweeps ban,
is repaired **in place, by rewriting the message**, and the correction is recorded in the rewritten
message itself rather than in a follow-up commit.

```bash
git branch backup-pre-msgfix                              # the pre-rewrite tip, kept until the check passes
git rebase -i --root      # or `commit --amend`, or `filter-branch --msg-filter` — messages only
git diff --stat backup-pre-msgfix HEAD                    # must be empty
```

**The empty diff is the whole safety argument**, and it is the same argument the section above makes for
`reset --hard`: an interactive rebase can silently drop or reorder a hunk, and a message-only rewrite is
distinguished from a content change by exactly one observation — the trees are identical. Keep the backup
ref until that diff comes back empty; the check is worthless taken afterwards.

**The specimen is #613's two message rewrites**, and the durable form of the check is the pair of commits
themselves: `d1b1698` → `74bc525` and `3ead596` → `a812479` have byte-identical trees
(`139f826…` and `10348973…` respectively, still resolvable with `git rev-parse <rev>^{tree}`), which is
the check above surviving the slice it was run on. Both were rewritten because a `CHANGELOG.md` entry
quoted a state-changing keyword in front of a reference; harmless in the changelog, where nothing parses
it, and live the moment the sentence was quoted into the PR body. The first rewrite of the first message
then FAILed the commit-message scan by **quoting** the offending form, which is the section below's rule
arriving from the other direction, and its second rewrite describes the form instead.

## Opening a PR: the body is a scanned population, and `make check` cannot see it

Two of the repo's sweeps scan **two populations each**, and the make targets reach only one of them:

| target | population it scans | the population it cannot |
|---|---|---|
| `make close` | commit messages in `BASE..HEAD` | the PR title and body |
| `make cite` | added lines of the diff | the PR title and body |

The body half needs a PR number, so it can only run **after** `gh pr create` — which means it is not
part of the local gate at all and has to be a step in the opening sequence:

```bash
gh pr create --title … --body-file /tmp/pr-N.md
sh scripts/closecheck.sh --pr <n>     # the body channel: closing keywords
sh scripts/citecheck.sh  --pr <n>     # the body channel: self-citation
```

**The specimen is #398**, whose body opened with the keyword `Closes` immediately followed by its
issue reference. The PR's own plan said "closecheck and citecheck, both channels"; `make close` ran,
reported `0 banned constructs` over 67 commit-message lines, and that green was read as the sweep's
verdict. It was one channel's verdict. CI failed the `citations` job on the exact construct the ban
exists for — a squash message is derived from the body, so the keyword would have taken the issue's
state with no lesson comment first, which is grave #314's whole subject.

**And the first draft of this entry tripped the other channel, twice, in the commit message that added
it** — once quoting the offending line and once describing its effect, both with the reference on the
same line as the keyword. That is *a ban reported in the banned form is still the banned form*: the
scanner reads tokens, not quotation marks. Hence the phrasing above, which keeps the keyword and the
reference apart, and hence the rule that the report about a sweep is inside that sweep's population —
re-run `closecheck.sh` **after** writing the commit that describes a closecheck failure.

**And it recurred in a second instrument on #519, which is what makes it a shape rather than a
closecheck quirk.** `citecheck.sh --pr`'s discharge-claim check FAILed a body sentence that paired the
words *recorded in* with an ADR number — read as "this PR changed that ADR" when the claim was about the
tree's past. citecheck's own diff-mode note draws exactly that distinction out loud, and body mode cannot
draw it, because a body has no past tense a scanner can see. Then the bullet **reporting** that FAIL
failed identically, by quoting the sentence. So the generalization is not about closing keywords: **any
two-token co-occurrence check has this property, and the report about the check is inside its
population.** Remedy that worked: name the words and the number in separate sentences. The remedy that
does *not* work is an exemption — an exemption inherits none of the trigger's lessons, and here the
checker's reading of the words was fair each time.

Both halves' `--pr` arm fetches the body **live** rather than from the webhook payload, so a body
edited after the failure is scanned by `gh run rerun --failed` without a new push. That is a property
of the scripts, checked by `TestPRFetchFailureIsNeverAPass`, and not something to assume of a job in
general.

*A make target is a population, not a question* — this is the two-channel rule (`make check` is the
local mirror of CI, so a surprise in CI is a bug in the Makefile) meeting the one check whose subject
does not exist yet when the Makefile runs. The mirror is incomplete **by construction** here, which is
why the sequence above is written down instead of a Makefile target being fixed.

### Sweep the file, then publish it — and only one sibling can

**Sweep the file, then publish it.** A body is a file before it is a PR, so the sweep belongs on the
file, where a failure costs an edit and nothing else. `closecheck.sh` has that form
(`--body <file>`, offline, with its own control in `internal/testenv/closebody_test.go`).
`citecheck.sh` **does not** — it names the gap in its own error output, pointing at `--body` as a
closecheck form — so its body channel is reachable only through `--pr`, and `--pr` reads what has already
been published. The cycle the missing flag forces is: edit, publish, check, find, edit again.

**Each turn of that cycle costs two things, and the second is the one worth writing down.**

- **A red run attached to the PR.** On #641's SHA `16b33c1`, two of five runs are `edited`-event failures
  — one defect published twice, a label claim distributed over a run of two numbers — and neither is
  tree-state. Nothing in a run's name says so: `ci` / `failure` is what a reviewer sees, so the disposal
  is to state both reds in the Board rather than leave a reviewer to walk over them.
- **A fourth trap for verdict resolution.** [Waiting on CI](#waiting-on-ci) already says the newest run
  on a SHA is the emptiest; body edits are what make that concrete. Four of that SHA's five runs are
  `citations`-only with the other **six jobs skipped**, so anything resolving `.workflow_runs[0]` after an
  edit reads a green over almost nothing. That SHA's verdict file was correct only because it was written
  before the first edit — the ordering saved it, not the method.

So the practice is the ordering, and it holds even where the tool cooperates: run every sweep that has a
file form against the file, and treat a published-then-checked body as a body whose check has already cost
a run. The missing flag is filed as
[#643](https://github.com/scttfrdmn/burroughs/issues/643) rather than built where it was found, because it
is a new instrument and *a repair the verdict did not compel is its own work*. Scott, on the #641 review:
*"**Sweep the file, then publish it** is the practice, and the asymmetry it exposes is real — `closecheck`
has a `--body` form and `citecheck` doesn't, so one sibling can check before publishing and the other
can't."*

### A target's name is a claim about which population was scanned

Running both channels is half the discipline. The other half is on the **report**, and it is a citation
rule: the name you write beside a figure says which population produced it, so `make close` and
`closecheck.sh --pr N` are not two spellings of one verdict. They scan different populations — the table
above is the whole reason — and attributing one arm's green to the other arm's name is a false claim about
what was checked, in the sentence whose entire job is to say what was checked.

**The specimen is #613's own Board line**, which read *"`make close`: 0 banned constructs"*. The figure was
real and the run was real; it came from `closecheck.sh --pr 613`, the **body** arm. The commit-message arm
was red at that moment — that is what the two message rewrites one section up exist for — so the sentence
named the failing channel and reported the passing channel's number. Nothing in it was invented; the
attribution was.

**And the wrong name is the more likely error, because the target is the habitual name for the check.**
`make close` is what a person types, what the Makefile declares, and what `CLAUDE.md` names; `closecheck.sh
--pr N` is the arm that exists only in the opening sequence above. So the drift runs one way, toward the
familiar name, and the remedy is the same one the whole citation family runs on: **name the invocation, not
the check** — `closecheck.sh --pr 613`, with the population it scanned, and a second sentence for the
commit-message arm with its own number or its own red. A Board line reporting one figure under a target's
name is asserting the union of two populations from one of them.

## The maxim's precondition: the mirror holds where the Makefile observes a superset of CI

*A surprise in CI is a bug in the Makefile* is not a free-standing rule. It is an **inference from
containment**: if `make check` observes everything CI observes, then a difference between them can only
be the local gate's deficiency. Write the condition down and the maxim reads in full:

> `make check` is the local mirror of CI **where the Makefile observes a superset of what CI observes.**
> A surprise inside that region is a bug in the Makefile. A surprise outside it is the gap itself, and
> the gap is what to name.

**Nothing below is an exception, and nothing counts them.** They were written as exceptions — first as
*the* exception, then amended to *the second*, while `CLAUDE.md` still said *one* — and a count is a
foreclosing word, true when written and falsified by the next addition, which had already happened
twice before this section stopped counting. With the precondition stated, each is just a place where
containment fails, so they need no number and no closed list: a new one is a new instance, not an
amendment to an arithmetic. (Ruling: Scott, on the #541 report — *"Your own closing sentence states the
precondition … write the precondition into the maxim and let the instances sit under it unnumbered.
That retires the question permanently instead of answering it each time."* The earlier
naming-instead-of-counting step was the agent's, on the #539/#540 report, and it answered the question
once more instead of retiring it.)

Containment can fail in either direction, and the direction determines what to do:

- **CI observes more.** The subject is not in the Makefile's domain at all, so no `make` target could
  have caught it and the mirror is incomplete *by construction*. Look for the artifact the gap is a
  statement about, and put a control on that. Instances: a fetched artifact's presence, below; and [a
  PR body, which does not exist until the PR
  does](#opening-a-pr-the-body-is-a-scanned-population-and-make-check-cannot-see-it).
- **The Makefile observes more.** Then invoking the maxim sends the reader to repair the better of the
  two instruments. Ask which half is worse before assuming; the instance is
  [below](#an-instance-of-the-other-direction-the-makefile-can-be-the-better-half).

*Text mirrors are not failure-behaviour mirrors*; so are absence mirrors, and so is a mirror whose two
halves run in two shells.

### An instance: the toolchain version is machine state, and so is the vulnerability database

Both halves of the `vuln` gate's verdict came from outside the repo, and each failed containment in a
different direction.

**The toolchain.** CI pinned `go-version: '1.26'`, which resolves to whatever the newest 1.26 patch is
on the runner that day; a developer machine ran whatever was installed. So `make ci` green meant
*"green on some toolchain"*, and the two gates were never asking the same question. The cost was
measured: CI reported **GO-2026-6604** — `os.Root.Mkdir` can follow a junction out of the root on
Windows — against the 1.26.8 it had resolved, on a tree whose local gate was green over 17 gates, with
the advisory's three live traces running through `internal/wasi/fs.go`'s `--scratch` write path. The gap
hid a **confinement** finding, not a cosmetic one.

The repair makes the version repo state: `go.mod`'s `toolchain` line is the one place it is written, the
Makefile exports `GOTOOLCHAIN` from it, CI reads it through `go-version-file: go.mod`, and
`make toolchain-check` fails when the version that actually ran is a different one. The last part is the
load-bearing part — the first three make the versions *agree by default*, and only the gate makes a
disagreement a **stated failure** rather than a silent superset.

**Two corrections the measurement forced, both worth keeping.** First: a `toolchain` line is necessary
and **not sufficient.** Under the default `GOTOOLCHAIN=auto` the go command switches *up* to satisfy it
and never down, so a machine on 1.27.1 keeps running 1.27.1 and the line is satisfied; exactness needs
`GOTOOLCHAIN=go1.26.9`. Second, and sharper: the first account of this instance said the local gate was
green *because the local toolchain was newer than the fix*. **That was wrong.** The advisory affects both
release lines — fixed in `go1.26.9` **and** `go1.27.2` — so 1.27.1 was never past it, and running the
gate on 1.27.1 afterwards reproduced the failure. The local gate had been green because the advisory was
not yet in the database when it ran.

**Which is the second half, and it cannot be pinned away.** `govulncheck`'s oracle is a network resource
that changes under you, so the same tree and the same toolchain can be green at one hour and red the
next, with nothing in the repo different. That is containment failing in the *CI observes more* direction
with no repair available — the honest move is to know it, so that a `vuln` gate that flips without a
code change is read as a new advisory rather than as a regression. It is also why "the vuln gate was
green" is a claim with a timestamp attached, not a property of a commit.

### An instance: fetched-artifact presence is machine state, not repo state

There is a class the Makefile cannot observe: **whether a fetched artifact is present on the machine.**
A gitignored corpus —
the spec suite, either reference pin — is machine state, and a local gate running on a box that
already holds the artifact cannot test the case where it is missing. The absence is not in the
Makefile's domain, so no `make check` can be written that would have caught it. (Ruling: Scott, on the
#518 review — *"record it with the maxim, where someone invoking the maxim will see it."*)

The specimen. The threads reference pin (ADR 0007's 2026-08-28 amendment) landed with its fetch
script, its `make threads-ref` target, its per-file floors, its licensed paths and eight controls that
read it — and no CI step fetching it. `BURROUGHS_NO_SKIP: '1'` is workflow-wide, so an absent
authority is a **fail** and not a skip, and two jobs went red on an otherwise complete pin. `make
check` was green, truthfully: the local gate deliberately leaves `NO_SKIP` unset, and this box had run
`make threads-ref` an hour earlier, so the mirror was green *on a machine where the fetch had already
happened*. Nothing in the Makefile was wrong. What the invocation of the maxim would have produced is
a search for a Makefile bug that does not exist.

Two consequences, and the second is the one that generalizes:

- **A new corpus's CI step is part of the corpus, not a follow-up to it.** Script, target, floors,
  licensed paths, controls, *and* a fetch step in every job that runs its tests — one PR, because the
  local gate cannot report the missing member.
- **The join is checkable even though the absence is not.** `TestEveryPinnedCorpusIsFetchedByEveryUnitTestJob`
  (`internal/testenv`) asserts that every corpus declaring a revision pin under `scripts/` is fetched
  by every job that runs `go test` without `-fuzz` — a predicate over the Makefile and the workflows,
  both of which the tree *does* hold. The machine's state is unobservable; the *claim* the workflow
  makes about it is a text, and a text is in a control's domain. Wherever containment fails, look for
  the artifact the gap is a statement about.

(Ruling: Scott, on the #539/#540 report — *"record the second beside the first."*)

### An instance of the other direction: the Makefile can be the better half

Containment also fails the other way, **and then invoking the maxim sends the reader to repair the
better of the two instruments.**

The specimen is grave #539. `ci.yml`'s `no test declined to answer` step and `make strict` ran the same
command, `go test -v -shuffle=on ./...`, captured into `out="$(…)"`. The recipe captured `status=$?`
next and printed the FAIL and SKIP lines; the workflow step relied on `-e` and printed nothing. So a
red job's entire record was a group header, 82 seconds of silence, and `exit code 1`, with the step's
*name* — asserting a skip that was never detected — as the only cause on offer. `make strict` was
green and correct throughout, on the same tree. **Running the local mirror could not have exposed
this**, because the local mirror was the half that worked.

Three things this fixes in how the pair is read:

- **Ask which half is worse before assuming.** The maxim's operative content is *the two must agree*;
  *the Makefile is wrong* is the inference from containment, and containment is what this instance
  denies. `-e` is deliberately absent from `SHELL` here — the Makefile header argues for that at
  length, and names this workflow while doing it: *"ci.yml's two copies of it had to become loops:
  those run under `-e` as well, where the failing assignment kills the step before the floor can print
  its diagnosis."* The tree therefore held both halves of the diagnosis before #539 and still lost a
  verdict, because the sentence naming the hazard sat in the file that did not have it.
- **The better instrument is not the complete one.** `make strict` was better on three counts —
  captures the status, prints FAIL and SKIP unconditionally, separates *tests failed* from *a test
  skipped* — and shared a fourth defect with the step it beat: its filter is `(FAIL|SKIP)`, so
  `-test.shuffle <seed>`, the one line that makes a shuffled order reproducible, matched nothing and
  was discarded on exactly the runs that needed it. #540 is unworkable for that reason. A comparison
  that ranks two instruments answers *which* and never *whether*, so the winner still gets audited.
- **The remedy is one implementation, not a second correct copy.** The repair replaced the step's
  script with `run: make strict`. A third correct copy would have left three texts that can drift in
  two shells; calling the target removes the mirror's room to exist, the same move as [writing the
  sentinel block to a different file from the refresh
  stream](#waiting-on-ci) — remove the collision's room rather than out-argue it.

**The second specimen, grave #544, sharpens the third bullet from *unnecessary* to *impossible*.** The
`deadcode` gate existed in both halves and both halves suppressed the tool's exit status with `|| true`,
so an `out="$(…)"` that captured nothing because the tool never ran was indistinguishable from a clean
tree: an empty capture was the gate's spelling of *no dead code*. The correct repair is to stop
discarding the status. Measured, identical script, two shells:

```console
$ bash --noprofile --norc -e -o pipefail -c 'out="$(deadcode -tests ./... 2>err)"; status=$?; echo "REACHED $status"; cat err'
step exit=2                       # nothing printed at all

$ /bin/sh -c 'out="$(deadcode -tests ./... 2>err)"; status=$?; echo "REACHED $status"; head -1 err'
REACHED 2
flag provided but not defined: -tests
```

So the mirror was not merely redundant here, it was **hostile to its own repair**: under `-e` the
failing assignment kills the step on line one, and the fix cannot be written in the CI copy at all.
Which also means the `|| true` that destroyed the verdict channel was the same token protecting the
testimony channel — remove it in the wrong half and #539 comes back. One more reason the remedy is one
implementation: a mirror can make a defect unfixable in the half you happen to be editing.

And the sweep the previous grave asked for had not happened. #539's own lesson is *a repair to a defect
whose file records a prior instance of the same shape isn't done until it sweeps*, and #544 was found
because a principal pointed at it, not by that sweep. Running it afterwards over `ci.yml` and the
Makefile — every command-substitution assignment, every `|| true`, every `2>/dev/null` — found no third
silent-pass instance: the two `suite-count.sh` floors fail loudly under `-e`, and the byte-size reads
suppress to `0`, which is below every floor. A sweep that comes up empty is still the sweep; skipping it
is what let this one wait for a pointer.

## Reading the tracker's state: the queue comes from the issues API, never from a cached listing

`decision-needed:scott` **is** the decisions-needed queue (`CLAUDE.md`, `## Where the work is
tracked`), so "the queue is empty" and "three items are waiting on you" are state claims about the
tracker made in a report to a principal. **No sweep in this repo can check them** — `citecheck.sh`
resolves pointers in the tree, and the tracker is outside every instrument's domain. The only defence
is the sourcing.

```bash
# The queue, by label. Excludes PRs: the issues endpoint returns both.
gh api --paginate 'repos/scttfrdmn/burroughs/issues?state=open&labels=decision-needed:scott&per_page=100' \
  --jq '.[] | select(.pull_request == null) | "\(.number) \(.title)"'

# One issue's labels, when the claim is about a specific issue rather than a population.
gh issue view <n> -R scttfrdmn/burroughs --json labels -q '.labels[].name'
```

**Not `gh issue list --label`.** It answers from a search index that lags the label mutation, so a
label removed a moment ago is still returned — the specimen is eight `decision-needed:scott` removals
still listed after every one had been applied, which would have gone into a report as *"eight items
await your ruling"* on the same turn they were discharged. The failure direction is the dangerous one:
the stale answer is the *pre-mutation* state, so a queue you have just drained reads as full, and a
queue you have just filled reads as empty.

The two channels agreed exactly when this entry was written — `type:decision` open: 14 by both,
all-open issues: 79 by both, `decision-needed:scott`: 0 by both. **That agreement is not the
measurement and does not license the listing**: agreement is what the index looks like when nothing
has changed recently, which is most of the time and never the moment a claim is being made. The
discriminating measurement is the one above, taken seconds after a mutation.

Two properties of the API arm worth stating, because both are ways to under-report a queue:

- **`per_page=100` is not "all"** — without `--paginate` the 101st item is silently absent, which is
  *a first-match pick declines to ask* in a paginated dress.
- **The issues endpoint returns pull requests**, which over-reports in the other direction; the
  `select(.pull_request == null)` filter is what makes the count a count of issues. Today the label
  populations happen to carry no PRs, so dropping the filter changes nothing — a
  passing-population coincidence, not a property.

(Ruling: Scott, PR #490 review — *"any state claim about the queue is read from the issues API, never
from a cached CLI listing. Put the procedure wherever the queue is documented."* Hence both this entry
and the pointer beside the label's definition in `CLAUDE.md`.)
