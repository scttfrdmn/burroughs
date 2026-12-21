#!/usr/bin/env bash
# ciwatch — resolve a CI run BY HEAD SHA and refuse a verdict whose required jobs did not run.
#
# ## The near-miss this replaces
#
# A green was read off the wrong run. One push produces **two** runs, and the newer finished in 13 seconds
# with `build`, `lint`, `conformance`, `witnesses`, `vuln` and `fuzz-smoke` all **skipped** — reporting
# `conclusion: success`, because a skipped job contributes success. Resolution by recency picks it.
#
# **The cause is deliberate and documented in `ci.yml` itself**, which is why this script exists rather than a
# workflow fix: the `pull_request:` trigger includes `edited` so that the two body-scanning checks see the body
# they will be merged with (#411), and every job whose subject is the *tree* carries
# `if: github.event.action != 'edited'` because an edit cannot change a byte the compiler sees. So editing a PR
# body — which is the normal flow when pasting a measured figure into it — fires a second run that correctly
# skips almost everything and incorrectly looks like the newest verdict.
#
# ## What it asserts
#
# The **job keys are derived from `ci.yml`'s own `jobs:` block**, the same way
# `TestCIGatesCoverWhatCIInvokes` derives CI's make targets — not from a list in this file, which would be the
# copy that drifts. Each key must appear as the prefix of at least one **non-skipped** job in the run. A run
# with a skipped required job is not a verdict, and this says so with the key that was missing.
#
# A matrix job's API name carries its axis (`build (ubuntu-24.04)`), so the check is prefix-based: deriving the
# expanded names would mean parsing `strategy.matrix`, and the prefix answers the question being asked.
#
# ## Usage
#
#   scripts/ciwatch.sh <sha> [stamp-prefix]
#
# Exits 0 only when every derived key is represented by a job that actually RAN and concluded success, in the
# run that can answer for that key's class. It does NOT require any run to have concluded success, because
# since the two-class split no single run's conclusion is the verdict: the tree run may conclude failure on a
# body job that read a superseded body, and a run may conclude success over skipped jobs.
#
# The other exits: 1 fail, 2 a usage or workflow-reading error, 3 no run appeared, 4 a run still unfinished at
# the bound, and 5 stale, when every job passed but, with `CIWATCH_PR` set, the body check was read from a run
# created before the body's last edit (#1650).
#
# Writes its own verdict to <stamp-prefix>.verdict -- `ciwatch_verdict`, the run chosen for each class, and a
# pointer to each run's JSON. Not a copy of a run, which is what it used to be and which made the file say
# `failure` beside a GREEN.
set -uo pipefail

repo=${CIWATCH_REPO:-scttfrdmn/burroughs}
sha=${1:?usage: ciwatch.sh <sha> [stamp-prefix]}
prefix=${2:-/tmp/ciwatch-$sha}
wf=${CIWATCH_WORKFLOW:-.github/workflows/ci.yml}

[ ${#sha} -ge 40 ] || {
	# A truncated SHA made `gh run list --commit` return an empty list once, which reads as "no runs yet".
	echo "ciwatch: FAIL the SHA must be the full 40 characters; a truncated one returns an empty run list" >&2
	exit 2
}
[ -r "$wf" ] || { echo "ciwatch: FAIL cannot read $wf, so the required-job set cannot be derived" >&2; exit 2; }

# --- the required job keys, derived from the workflow ------------------------------------------------------
# **Two classes, derived from the workflow rather than named here.** `ci.yml` says it in as many words:
# *"every job whose subject is the TREE carries `if: github.event.action != 'edited'` … `citations` is the only
# job without it, because it is the only job whose subject is the BODY."* So the guard IS the classifier, and a
# hand-kept list of body-subject jobs would be a second copy of a fact the workflow already states.
#
# Why it matters: a body edit fires a run in which every tree job is **skipped** and only the body job runs —
# and that run is the one holding the **current body**. Applying one rule to both classes picks the wrong run
# for one of them, which is how #839's `citations` job came to fail on citation tokens that no longer existed.
# **Comments are skipped and the guard must be a YAML `if:` KEY, for a reason worth stating.** This tree
# documents itself heavily, and the body-subject job's own block contains a comment that QUOTES the guard --
# "the one job with no if: github.event.action != edited". A plain substring match read that comment as the
# guard, classified every job as tree-subject, left the body class empty, and so silently stopped checking the
# half this whole function exists for. Fourth time in this work that prose quoting code was counted as code,
# so the fix is in the matcher: drop comment lines, then require the key rather than the substring.
#
# **And the explanation lives out here rather than inside the awk program**, because the first draft put it in
# there and its apostrophes closed the surrounding single-quoted string -- the same family of defect one layer
# out. The awk body below is deliberately apostrophe-free.
classify() {
	awk -v want="$1" '
		/^jobs:/ { inj = 1; next }
		inj && /^[a-z]/ { inj = 0 }
		inj && match($0, /^  [A-Za-z][A-Za-z0-9_-]*:[[:space:]]*$/) {
			if (key != "") { emit() }
			key = $0; sub(/^  /, "", key); sub(/:[[:space:]]*$/, "", key); guarded = 0; next
		}
		inj && /^[[:space:]]*#/ { next }
		inj && /^[[:space:]]*if:[[:space:]]*github\.event\.action != .edited./ { guarded = 1 }
		END { if (key != "") emit() }
		function emit() {
			if ((want == "tree" && guarded) || (want == "body" && !guarded)) print key
		}
	' "$wf" | sort -u
}
treekeys=$(classify tree)
bodykeys=$(classify body)
keys=$(printf '%s\n%s\n' "$treekeys" "$bodykeys" | grep -c . >/dev/null; printf '%s\n%s\n' "$treekeys" "$bodykeys" | grep . | sort -u)
nkeys=$(printf '%s\n' "$keys" | grep -c .)
if [ "$nkeys" -lt 3 ]; then
	echo "ciwatch: FAIL derived only $nkeys job key(s) from $wf; the extractor is reading the workflow wrong" >&2
	echo "         and a required-job check with an empty domain passes by asking nothing." >&2
	exit 2
fi
ntree=$(printf '%s\n' "$treekeys" | grep -c .)
nbody=$(printf '%s\n' "$bodykeys" | grep -c .)
if [ "$ntree" -lt 2 ] || [ "$nbody" -lt 1 ]; then
	echo "ciwatch: FAIL classified $ntree tree-subject and $nbody body-subject job(s); the guard pattern and" >&2
	echo "         the workflow disagree, and a class with no members silently stops being checked." >&2
	exit 2
fi
echo "ciwatch: $nkeys required job key(s) from $wf — $ntree tree-subject ($(printf '%s ' $treekeys)), \
$nbody body-subject ($(printf '%s ' $bodykeys))" >&2

# --- fetching, behind a seam so the selection rule has a repeatable witness --------------------------------
#
# Two real CI runs are not a repeatable witness, so with CIWATCH_FIXTURE set to a directory the run list comes
# from <dir>/runs.json and each run from <dir>/<id>.json. Nothing else changes, which is the point: the witness
# drives the real selection code rather than a reimplementation of it.
fetch_runs() {
	if [ -n "${CIWATCH_FIXTURE:-}" ]; then
		# A fixture may declare that the run list is empty for its first N calls, so the bounded wait below
		# can be witnessed rather than asserted. Without this the retry path has no arm: a static fixture
		# either has runs from the start or never gets them, and neither exercises "appeared on attempt 3".
		if [ -f "$CIWATCH_FIXTURE/runs.delay" ]; then
			want=$(tr -dc '0-9' <"$CIWATCH_FIXTURE/runs.delay")
			seen=0
			[ -f "$prefix.delaycount" ] && seen=$(tr -dc '0-9' <"$prefix.delaycount")
			seen=$((seen + 1))
			echo "$seen" >"$prefix.delaycount"
			if [ "$seen" -le "${want:-0}" ]; then
				echo ""
				return
			fi
		fi
		# `runs.after.json`, if present, is the list every call after the first non-empty one returns: a run
		# that GitHub creates after the first listing, which is the shape #1306 is about. `runs.after.delay`
		# holds it back for that many further listings, so a run that appears only after the completion wait
		# has re-listed (#1650's edit run) has an arm too.
		if [ -f "$CIWATCH_FIXTURE/runs.after.json" ] && [ -f "$prefix.listed" ]; then
			adelay=0
			[ -f "$CIWATCH_FIXTURE/runs.after.delay" ] && adelay=$(tr -dc '0-9' <"$CIWATCH_FIXTURE/runs.after.delay")
			aseen=0
			[ -f "$prefix.aftercount" ] && aseen=$(tr -dc '0-9' <"$prefix.aftercount")
			aseen=$((aseen + 1))
			echo "$aseen" >"$prefix.aftercount"
			if [ "$aseen" -gt "${adelay:-0}" ]; then
				python3 -c "$keep_watched" "$CIWATCH_FIXTURE/runs.after.json"
				return
			fi
		fi
		: >"$prefix.listed"
		python3 -c "$keep_watched" "$CIWATCH_FIXTURE/runs.json"
		return
	fi
	gh run list --repo "$repo" --commit "$sha" --json databaseId,workflowName --limit 20 | python3 -c "$keep_watched" -
}

# **Only the workflows the verdict reads are waited on: `ci` and `windows`** (#1211). Every run for the SHA used to
# go into the completion wait. A hand-dispatched `stress` run on main's tip (#1210), six hours of eight runners,
# then held main's verdict past the bound, and `nightly`'s scheduled runs were the same latent case. A run with
# no `workflowName` is kept, which is a fixture's shape from before this.
keep_watched='import json, sys
src = sys.stdin if sys.argv[1] == "-" else open(sys.argv[1])
print(" ".join(str(r["databaseId"]) for r in json.load(src) if r.get("workflowName", "ci") in ("ci", "windows")))'

fetch_run() {
	if [ -n "${CIWATCH_FIXTURE:-}" ]; then
		# A fixture may declare a run UNFINISHED for its first N reads, so the completion poll below can be
		# witnessed rather than asserted — the same shape as `runs.delay` above, one function over. Without
		# it a fixture's run is complete from the first read and the poll has no arm: exactly the gap that
		# let `gh run watch`'s early return ship a false fail (#867), since the fixture used to skip the
		# wait entirely.
		if [ -f "$CIWATCH_FIXTURE/$1.unfinished" ] && [ -f "$CIWATCH_FIXTURE/$1.unfinished.json" ]; then
			uwant=$(tr -dc '0-9' <"$CIWATCH_FIXTURE/$1.unfinished")
			useen=0
			[ -f "$prefix.$1.unfinishedcount" ] && useen=$(tr -dc '0-9' <"$prefix.$1.unfinishedcount")
			useen=$((useen + 1))
			echo "$useen" >"$prefix.$1.unfinishedcount"
			if [ "$useen" -le "${uwant:-0}" ]; then
				cat "$CIWATCH_FIXTURE/$1.unfinished.json"
				return
			fi
		fi
		cat "$CIWATCH_FIXTURE/$1.json"
		return
	fi
	gh run view "$1" --repo "$repo" --json status,conclusion,headSha,jobs,workflowName
}

# fetch_run_created prints run $1's createdAt: from <dir>/<id>.created_at under a fixture (empty when the fixture
# has none), else from the run.
fetch_run_created() {
	if [ -n "${CIWATCH_FIXTURE:-}" ]; then
		cat "$CIWATCH_FIXTURE/$1.created_at" 2>/dev/null || true
		return
	fi
	gh run view "$1" --repo "$repo" --json createdAt --jq .createdAt 2>/dev/null
}

# fetch_body_edit prints the PR body's last change: `lastEditedAt`, or `createdAt` for a body never edited, and
# NOT `updatedAt`, which moves on any change to the PR, a comment included. On #1030 a comment explaining a CI
# failure made a never-edited body read as stale, and prmerge refused a green. Both modes parse the same PR
# record, so the fixture drives the field choice rather than a precomputed answer. Empty when no PR is named or
# the record cannot be read.
fetch_body_edit() {
	[ -n "${CIWATCH_PR:-}" ] || return 0
	if [ -n "${CIWATCH_FIXTURE:-}" ]; then
		pr_json=$(cat "$CIWATCH_FIXTURE/pr.json" 2>/dev/null || echo "")
	else
		pr_json=$(gh api graphql -F n="$CIWATCH_PR" -f o="${repo%%/*}" -f r="${repo#*/}" \
			-f query='query($o:String!,$r:String!,$n:Int!){repository(owner:$o,name:$r){pullRequest(number:$n){lastEditedAt createdAt updatedAt}}}' \
			--jq .data.repository.pullRequest 2>/dev/null)
	fi
	printf '%s' "$pr_json" | python3 -c 'import json,sys
try:
    p = json.load(sys.stdin)
except ValueError:
    raise SystemExit
print(p.get("lastEditedAt") or p.get("createdAt") or "")' 2>/dev/null
}

# fetch_failed_log prints the failed jobs' log of run $1: from <dir>/<id>.log under a fixture (empty when the
# fixture has none), else `gh run view --log-failed`.
#
# **An empty failed-log falls back to the run's full log** (the chair's fourth ruling of 2026-10-24). On #1096's
# first head, GitHub recorded the failed `go test -race` step's conclusion as null. `--log-failed` selects
# steps by conclusion, so it printed nothing and exited 0, and this script refused a log that named no test.
# The full log named seven failures, all mapped. GitHub filled the conclusion in later, so the specimen is the
# record this script kept at the time (`testdata/ciwatch/windows-40113864759.*`), not a re-fetch. The full log
# is classified by the same parser. If it names no test either, the refusal stands.
# A fixture's full log is <dir>/<id>.full.log.
fetch_failed_log() {
	if [ -n "${CIWATCH_FIXTURE:-}" ]; then
		if [ -s "$CIWATCH_FIXTURE/$1.log" ]; then
			cat "$CIWATCH_FIXTURE/$1.log"
		elif [ -f "$CIWATCH_FIXTURE/$1.full.log" ]; then
			echo "ciwatch: run $1's failed-step log is empty; classifying from its full log" >&2
			cat "$CIWATCH_FIXTURE/$1.full.log"
		fi
		return
	fi
	failed_log=$(gh run view "$1" --repo "$repo" --log-failed) || return
	if [ -n "$failed_log" ]; then
		printf '%s\n' "$failed_log"
		return
	fi
	echo "ciwatch: run $1's failed-step log is empty; classifying from its full log" >&2
	gh run view "$1" --repo "$repo" --log
}

# --- wait a BOUNDED time for a run to appear, because "not yet" is not "not coming" -------------------------
#
# This exited 3 the instant no run existed, and the moment it is launched is the moment right after a push —
# exactly when GitHub may not have created the run. It bit once: a watcher launched straight after `git push`
# reported `no run exists ... yet` and ended, having watched nothing.
#
# Exit 3 was never *dishonest* — it claimed no verdict, which is the right direction for a failure and the
# whole reason this script exists rather than `gh pr checks --watch`, which reports the previous commit's
# green. It was simply useless at the one moment it is used.
#
# So the two states are now told apart, and the distinction is the point:
#
#   NO RUN YET      — inside the bound. Keep polling, and say how long has been waited so the operator can see
#                     the difference between progress and a stall.
#   NO RUN IS COMING — the bound is spent. Exit 3, naming the bound, so the message says what was concluded
#                     and on what evidence rather than reporting a momentary absence as a verdict.
#
# The bound is a duration because what is being waited for is a remote system's scheduling latency, which has
# no signal to wait on — the one case where a timer is the right instrument rather than a substitute for one.
run_wait=${CIWATCH_RUN_WAIT:-180}
run_poll=${CIWATCH_RUN_POLL:-10}
waited=0
runs=$(fetch_runs)
while [ -z "${runs// /}" ]; do
	if [ "$waited" -ge "$run_wait" ]; then
		echo "ciwatch: FAIL no run appeared for $sha after ${waited}s (bound ${run_wait}s)." >&2
		echo "         This is 'no run is coming', not 'not yet': the bound is spent. Check the push" >&2
		echo "         landed (git ls-remote) and that the workflow's triggers cover this ref." >&2
		exit 3
	fi
	echo "ciwatch: no run yet for $sha — waited ${waited}s of ${run_wait}s, polling again in ${run_poll}s" >&2
	sleep "$run_poll"
	waited=$((waited + run_poll))
	runs=$(fetch_runs)
done
[ "$waited" -gt 0 ] && echo "ciwatch: a run appeared after ${waited}s" >&2
echo "ciwatch: runs for this SHA: $runs" >&2

# --- wait for EVERY run for this SHA to FINISH, before deciding anything about it --------------------------
#
# This ordering is the repair for a defect #841 shipped: selection ran first, and `run_covers` read a job
# with no conclusion yet as a job that had not run -- the same reading that is correct for `skipped` and
# wrong for `in_progress`. So on a freshly pushed SHA, whose jobs are all pending, the tree class looked
# uncovered and the verdict was "no run ran its tree-subject jobs" on a run that was busy running them.
#
# `assert_class` below already distinguished the three states; this half did not, which is the lesson: the
# distinction was applied where it was being thought about and not where it was equally load-bearing.
#
# Waiting first dissolves the three states rather than handling them. A completed run has no pending jobs,
# so "did this run execute these jobs" becomes a question with an answer, and coverage never has to guess
# about a job's future. Every run for the SHA is waited on because every one of them is in the population a
# class may be selected from -- not a cost, since a run nobody waits on is a run whose verdict is a snapshot.
# **The wait POLLS for `status == completed`; it does not trust `gh run watch`'s exit.**
#
# The ordering above is right and the primitive under it was not. `gh run watch` can exit 0 **without the run
# having completed** — a 502 mid-watch is enough — and when it returned early this script walked straight into
# evaluation, found jobs with no conclusion, and reported them as a FAILURE. Measured on #868: it wrote
#
#   ciwatch: FAIL tree-subject (run 37087257601): unfinished: build (ubuntu-24.04), build (ubuntu-24.04-arm)
#
# while both of those jobs were **in progress**; re-running it unchanged gave GREEN, and all nine jobs
# finished `success`. A false fail on the one path every merge goes through, whose only guard was an operator
# noticing and re-running by hand.
#
# So "unfinished" is a reason to **keep waiting**, never a verdict — the same distinction `assert_class` makes
# between `skipped` and a null conclusion, applied to the wait that is supposed to make it unnecessary. And
# the bound's expiry is **its own outcome**: `unfinished` rather than `fail`, because a reader acts differently
# on "still running" than on "the tree is broken".
#
# The fixture drives this loop too. It used to skip the wait entirely, so no witness could reach it — which is
# how a defect lived in the one step nothing could exercise.
#
# **The default bound is fixture-scale under a fixture**, because the first version defaulted to 2400s/15s
# unconditionally and hung `internal/testenv` until `go test` timed out at 600s. Requiring every fixture test
# to set a bound is a reminder; this is a mechanism. A fixture reads local files, so a run that will complete
# already has.
#
# **The production default is 4200s because the run outgrew 2400s.** On 2026-11-06, main's green `ci` runs took
# 2708s and 2850s from creation to conclusion. The bound counts from when this loop starts waiting on a run,
# which is usually just after the push, so it covers the queue too. The 2400s default expired that day on a normal
# run that went on to pass. 4200s is about 1.5× the slowest of those. A run queued behind other work can still exceed it, and that is `unfinished`, which says so.
if [ -n "${CIWATCH_FIXTURE:-}" ]; then
	job_wait=${CIWATCH_JOB_WAIT:-3}
	job_poll=${CIWATCH_JOB_POLL:-1}
else
	job_wait=${CIWATCH_JOB_WAIT:-4200}
	job_poll=${CIWATCH_JOB_POLL:-15}
fi
# **The run list is re-read after every wait, until a listing names no run not yet waited on (#1306).** It was
# read once, as soon as it was non-empty, and GitHub creates a SHA's runs over several seconds. So a run created
# after that listing was never waited on, and never read. Three times on 2026-11-20 and 21 that gave a false red:
#   - main a54b95c: only `windows` was listed, so the tree class read as uncovered;
#   - PR #1323: the same;
#   - PR #1322: a body edit's run (#839's sequence) was created after the listing, so `citations` was judged on
#     the push run, which had read the old body.
# A wait takes minutes, so by the time the first run completes every run the push or edit created exists. The
# loop below re-lists after each pass and waits on any newcomer.
#
# NEUTER: drop the re-list (leave `runs` as first listed), and TestCIWatchTakesEachJobClassFromItsOwnRun's
# late_run arm reports `FAIL body-subject … citations` from the push run alone, where its verdict is GREEN.
#
# **And a listing that names no new run is not the end while the body's last edit postdates every `ci` run
# (#1650).** A body PATCH always fires a `ci` run, so a run list older than the edit is one the watch waits past,
# for at most `CIWATCH_EDIT_WAIT` seconds. On #1648 a re-watch launched four seconds after the PATCH listed the
# head's runs before the edit's run existed, judged the body on a run from an hour earlier, and printed GREEN.
# Only a `ci` run counts, because the `windows` run an edit fires carries no body job. The wait asks nothing when
# no PR is named, when the edit time cannot be read, or when a `ci` run's creation time cannot, so it can hold a
# watch only for a run that is known to be missing. The bound's expiry is not a verdict: the staleness check
# below reads the same times and reports the body stale.
#
# NEUTER, run: make `edit_run_listed` return 0 unconditionally, and two arms fail. The arm
# the_watch_waits_for_the_edits_run reads the body class from run 2, created before the edit, and exits 5,
# STALE, where its verdict is GREEN from run 3; a_stale_body_check_is_not_green logs no wait.
if [ -n "${CIWATCH_FIXTURE:-}" ]; then
	edit_wait=${CIWATCH_EDIT_WAIT:-3}
	edit_poll=${CIWATCH_EDIT_POLL:-1}
else
	edit_wait=${CIWATCH_EDIT_WAIT:-$run_wait}
	edit_poll=${CIWATCH_EDIT_POLL:-$run_poll}
fi
body_edit=$(fetch_body_edit)
edit_run_listed() {
	[ -n "$body_edit" ] || return 0
	for eid in $runs; do
		ecreated=$(fetch_run_created "$eid")
		[ -n "$ecreated" ] || return 0
		# Lexicographic comparison is correct for ISO-8601 UTC timestamps, which both of these are.
		[ "$ecreated" \< "$body_edit" ] && continue
		ewf=$(fetch_run "$eid" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("workflowName") or "ci")' 2>/dev/null)
		[ "$ewf" = "ci" ] && return 0
	done
	return 1
}
ewaited=0
waited_ids=" "
while :; do
	pending=""
	for id in $runs; do
		case "$waited_ids" in *" $id "*) ;; *) pending="$pending $id" ;; esac
	done
	if [ -z "${pending// /}" ]; then
		edit_run_listed && break
		if [ "$ewaited" -ge "$edit_wait" ]; then
			echo "ciwatch: no ci run created after the body edit at $body_edit appeared within ${edit_wait}s;" >&2
			echo "         the body check below is read from an older run" >&2
			break
		fi
		echo "ciwatch: the body was edited at $body_edit, after every listed ci run was created; waiting for" >&2
		echo "         the edit's run — waited ${ewaited}s of ${edit_wait}s, polling again in ${edit_poll}s" >&2
		sleep "$edit_poll"
		ewaited=$((ewaited + edit_poll))
		relisted=$(fetch_runs)
		[ -n "${relisted// /}" ] && runs=$relisted
		continue
	fi
for id in $pending; do
	waited_ids="$waited_ids$id "
	jwaited=0
	while :; do
		st=$(fetch_run "$id" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("status",""))')
		[ "$st" = "completed" ] && break
		if [ "$jwaited" -ge "$job_wait" ]; then
			echo "ciwatch: UNFINISHED run $id is still '$st' after ${jwaited}s (bound ${job_wait}s)." >&2
			echo "         This is NOT a failure of the tree: no required job has been read yet. Re-run" >&2
			echo "         ciwatch once the run completes, or raise CIWATCH_JOB_WAIT." >&2
			cat > "$prefix.verdict" <<UNFINISHED
{
  "ciwatch_verdict": "unfinished",
  "sha": "$sha",
  "run": "$id",
  "status": "$st",
  "waited_s": $jwaited,
  "bound_s": $job_wait,
  "note": "The bound expired with the run unfinished. This is neither green nor fail: no required job's conclusion was read. A reader must not treat it as a tree failure."
}
UNFINISHED
			exit 4
		fi
		echo "ciwatch: run $id is '$st' — waited ${jwaited}s of ${job_wait}s, polling again in ${job_poll}s" >&2
		sleep "$job_poll"
		jwaited=$((jwaited + job_poll))
	done
	[ "$jwaited" -gt 0 ] && echo "ciwatch: run $id completed after ${jwaited}s" >&2
done
	relisted=$(fetch_runs)
	[ -n "${relisted// /}" ] && runs=$relisted
	echo "ciwatch: runs for this SHA after the wait: $runs" >&2
done

# --- TWO classes, TWO runs, because one rule cannot serve both ---------------------------------------------
#
# Tree-subject jobs take their verdict from the newest run in which they actually RAN. A run where they are
# skipped is by construction an edit-triggered one -- that is the only way the guard excludes them -- so "the
# tree jobs ran" is a sufficient discriminator and no knowledge of the event action is needed.
#
# Body-subject jobs take theirs from the newest run of ANY trigger, because that is the run which read the
# CURRENT body. This is the half #839 got wrong: the push run's citations job had read the body as it was
# before a rewrite, and one rule for everything reported that stale reading as the verdict.
#
# Green requires both, and a class with no run to read from is a failure: silence is not a pass.
# **Coverage is decided in python, not by shell globs.** The first version matched tab-separated job names
# with `case` patterns and could not express "key, then a tab" -- so a mid-list `lint` never matched and the
# tree class looked uncovered in a run that had run it. A matrix job's API name carries its axis
# (`build (ubuntu-24.04)`), so the test is prefix-based: a key matches a job named exactly it, or named it
# followed by a space.
run_covers() {
	python3 - "$1" "$2" <<'PYCOV'
import json, sys
v = json.load(open(sys.argv[1]))
want = sys.argv[2].split()
# Only `skipped` means the job did not run. A null or empty conclusion means it has not FINISHED, which is a
# claim about time and not about whether the run executed it -- and after the wait above, belt and braces.
ran = [j["name"] for j in v.get("jobs", []) if j.get("conclusion") != "skipped"]
for key in want:
    if not any(n == key or n.startswith(key + " ") for n in ran):
        raise SystemExit(1)
raise SystemExit(0)
PYCOV
}

treerun=""
bodyrun=""
for id in $runs; do
	fetch_run "$id" > "$prefix.$id.json" 2>&1 || continue
	if [ -z "$bodyrun" ] && run_covers "$prefix.$id.json" "$bodykeys"; then
		bodyrun=$id
	fi
	if [ -z "$treerun" ] && run_covers "$prefix.$id.json" "$treekeys"; then
		treerun=$id
	fi
	if [ -n "$bodyrun" ] && [ -n "$treerun" ]; then
		break
	fi
done
if [ -z "$treerun" ]; then
	echo "ciwatch: FAIL no run for $sha ran its tree-subject jobs ($(printf '%s ' $treekeys))." >&2
	echo "         A run whose required jobs were skipped is not a verdict, whatever its conclusion says." >&2
	exit 1
fi
if [ -z "$bodyrun" ]; then
	echo "ciwatch: FAIL no run for $sha ran its body-subject jobs ($(printf '%s ' $bodykeys))." >&2
	exit 1
fi
if [ "$treerun" = "$bodyrun" ]; then
	echo "ciwatch: one run carries both classes: $treerun" >&2
else
	echo "ciwatch: tree-subject verdict from run $treerun; body-subject from run $bodyrun -- a body edit fired" >&2
	echo "         a second run that skipped the tree jobs and read the CURRENT body (#839's sequence)" >&2
fi

# --- assert each class against its own run ------------------------------------------------------------------
#
# No wait and no re-fetch here, and the absence is deliberate rather than an omission: every run for the SHA
# was waited on BEFORE the selection loop, so the JSON that loop wrote was already taken from a finished run.
# A second fetch would re-ask a question whose answer cannot have changed, and the version of this script that
# fetched here did so because it was the first point at which the run was known to be over.

assert_class() {
	python3 - "$1" "$2" "$3" <<'PYCLS'
import json, sys
path, label, want = sys.argv[1], sys.argv[2], sys.argv[3].split()
v = json.load(open(path))
jobs = v.get("jobs", [])
by = {j["name"]: j.get("conclusion") for j in jobs}
bad, missing, unfinished = [], [], []
for key in want:
    hits = [n for n in by if n == key or n.startswith(key + " ")]
    if not hits:
        missing.append(key)
        continue
    for n in hits:
        c = by[n]
        if c in (None, ""):
            unfinished.append(n)
        elif c == "skipped":
            bad.append(n + " (skipped)")
        elif c != "success":
            bad.append(f"{n} ({c})")
print(f"ciwatch: {label}: {len(want)} key(s) over {len(jobs)} job(s)", file=sys.stderr)
for kind, names in (("missing", missing), ("unfinished", unfinished), ("failed", bad)):
    if names:
        print(f"ciwatch: FAIL {label}: {kind}: " + ", ".join(sorted(names)), file=sys.stderr)
if missing or unfinished or bad:
    raise SystemExit(1)
PYCLS
}

# --- was the body edited after the run that answered for it? (#867) ---------------------------------------
#
# The body is the one MUTABLE input. A body-class green from a run that read a superseded body is a green
# about a body that no longer exists — measured on #866, where the `citations` job had correctly failed
# against a body containing a banned construct, the body was fixed, and the verdict still reported the old
# run's failure.
#
# **An unchecked body is reported as unchecked, never as current.** This script is given a SHA, not a PR, so
# without `CIWATCH_PR` it cannot ask when the body last moved — and claiming "not stale" on that basis would
# be the same class of defect one level out: an absent measurement reported as a favourable one.
body_stale=null
body_stale_note="unchecked: no PR number given (set CIWATCH_PR), so body currency was not measured"
if [ -n "${CIWATCH_PR:-}" ]; then
	# The edit time is read again rather than reused from the wait above, because a body edited during the
	# watch is a body the verdict must be current against. `fetch_body_edit` says which field and why.
	body_updated=$(fetch_body_edit)
	run_created=$(fetch_run_created "$bodyrun")
	if [ -z "$body_updated" ] || [ -z "$run_created" ]; then
		body_stale_note="unchecked: could not read the body's last edit (lastEditedAt or createdAt) or the run's createdAt"
	elif [ "$body_updated" \> "$run_created" ]; then
		# Lexicographic comparison is correct for ISO-8601 UTC timestamps, which both of these are.
		body_stale=true
		body_stale_note="the body was edited at $body_updated, AFTER the body-class run was created at $run_created"
		echo "ciwatch: body edited at $body_updated, after run $bodyrun was created at $run_created" >&2
		echo "         The body class's green is about a body that no longer exists." >&2
	else
		body_stale=false
		body_stale_note="the body-class run ($run_created) is not older than the body's last edit ($body_updated)"
	fi
fi

fail=0
treeok=true
bodyok=true
assert_class "$prefix.$treerun.json" "tree-subject (run $treerun)" "$treekeys" || { fail=1; treeok=false; }
assert_class "$prefix.$bodyrun.json" "body-subject (run $bodyrun)" "$bodykeys" || { fail=1; bodyok=false; }

# --- the Windows run, read against the triage map (#1037) --------------------------------------------------
#
# `windows` is measured, not a gate, so none of its jobs is a required key above, and its failures were read
# by hand at every merge against `.github/windows-triage.tsv`. The chair's rule is that every recurring Windows
# failure maps to an open issue, so a failing name that is NOT in the map is new, and that is a verdict failure.
#
# The run read is the newest `windows` run for the SHA whose job actually ran: an edit-triggered run skips it,
# as the tree class's selection already knows. A failed job that names no failing test (a build or setup
# failure) is a failure too, because the map can classify only a test name. No windows run at all is reported
# as unchecked, never as green.
#
# The comparison is by the top-level name `--- FAIL:` prints, which is how the map is keyed; a subtest's failure
# also fails its parent, so the parent's row covers it.
#
# **The map is read at the SHA judged, not from this checkout's working tree** (#1419): `git show <sha>:` in the
# repository this script lives in. C4's PR #1412 added a row in its head, and the watch ended FAIL because the main
# checkout had moved back to main by the time the run completed, so the head was judged against main's map. The other
# direction forges a green: a row in the working tree excuses a failure the SHA's own map does not. `CIWATCH_TRIAGE`
# names a file to read instead, the override the fixtures use. A map that cannot be read is a failure only when a
# failing name needs it, and says why.
#
# NEUTER, run: `cat` the working tree's "$(dirname "$0")/../.github/windows-triage.tsv" in place of the `git show`,
# and three of TestCIWatchTakesEachJobClassFromItsOwnRun's map-at-the-SHA arms fail: a failure mapped at the SHA and
# not in the checkout reads red, one mapped in the checkout and not at the SHA reads green, and a SHA the repository
# lacks reads green from the checkout's row.
if [ -n "${CIWATCH_TRIAGE:-}" ]; then
	triage=$CIWATCH_TRIAGE
	triage_src=$CIWATCH_TRIAGE
else
	triage="$prefix.triage.tsv"
	triage_src="$sha:.github/windows-triage.tsv"
fi
triage_err=""
winrun=""
for id in $runs; do
	fetch_run "$id" >"$prefix.$id.win.json" 2>&1 || continue
	if python3 -c 'import json,sys
v = json.load(open(sys.argv[1]))
ran = [j for j in v.get("jobs", []) if j.get("conclusion") not in ("skipped", None, "")]
raise SystemExit(0 if v.get("workflowName") == "windows" and ran else 1)' "$prefix.$id.win.json" 2>/dev/null; then
		winrun=$id
		break
	fi
done
winok=null
winnote="unchecked: no windows run for this SHA ran its job"
if [ -n "$winrun" ]; then
	fetch_failed_log "$winrun" >"$prefix.$winrun.log" 2>&1 || true
	if [ -z "${CIWATCH_TRIAGE:-}" ]; then
		rm -f "$triage"
		if ! git -C "$(cd "$(dirname "$0")/.." && pwd)" show "$sha:.github/windows-triage.tsv" >"$triage" 2>"$triage.err"; then
			triage_err=$(tr -d '"' <"$triage.err" | tr '\n' ' ')
			rm -f "$triage" # a partial or empty map would classify against nothing
		fi
	fi
	if winnote=$(python3 - "$prefix.$winrun.win.json" "$prefix.$winrun.log" "$triage" "$triage_src" "$triage_err" <<'PYWIN'
import json, re, sys
run, log, triage, triage_src, triage_err = sys.argv[1:6]
v = json.load(open(run))
failed = [j["name"] for j in v.get("jobs", []) if j.get("conclusion") not in ("success", "skipped", None, "")]
text = open(log, encoding="utf-8", errors="replace").read()
names = sorted(set(re.findall(r"--- FAIL: (Test[A-Za-z0-9_]+)", text)))
# A package can FAIL with no test named: a build or setup failure, or a timeout panic, which lists the running
# tests but prints no `--- FAIL:`. Go prints a package's names before its result line, so a `FAIL<tab><pkg>`
# with no name since the previous result line is a package failure the map cannot classify, even when every
# other failing name is mapped.
#
# **A timeout is read by its panic, not by the absence of names** (#1827). A package whose earlier tests failed by
# name and which then timed out printed both, so it was not unnamed. Every failure it named was mapped, and the run
# read GREEN with every test after the cutoff unrun (run 50795098398: `internal/component` at 1800.362s, its running
# test 1s in, so §5's new witness never ran). A timeout is no test's failure for the map to classify, and the race
# step's own rule calls it a hang to diagnose, so a package that timed out is red whatever else it printed. It is
# reported with the tests its panic lists as running.
#
# NEUTER, run: drop the `timed` arm, so the result line falls through to the unnamed test. The new
# a_package_timeout_beside_mapped_names_is_red arm of TestCIWatchTakesEachJobClassFromItsOwnRun reads green, as run
# 50795098398 did, and a_package_timeout_is_red still fails as unnamed.
unnamed, timeouts, block, timed, running, listing = [], [], 0, False, [], False
for line in text.splitlines():
    # `gh run view --log-failed` prefixes each line with the job, the step and a timestamp ending in `Z `.
    content = re.sub(r"^.*?\d{4}-\d\d-\d\dT[\d:.]+Z ", "", line)
    if content.lstrip().startswith("--- FAIL: Test"):
        block += 1
    if content.startswith("panic: test timed out"):
        timed, running = True, []
    elif timed and content.strip() == "running tests:":
        listing = True
    elif listing:
        t = re.match(r"\t\t(Test\S+) \(", content)
        if t:
            running.append(t.group(1))
        else:
            listing = False
    m = re.match(r"(ok  |FAIL|\?   )\t(\S+)", content)  # a package result line, as `go test` prints it
    if m:
        if m.group(1) == "FAIL" and timed:
            timeouts.append("%s (running: %s)" % (m.group(2), ", ".join(running) or "none listed"))
        elif m.group(1) == "FAIL" and block == 0:
            unnamed.append(m.group(2))
        block, timed, running, listing = 0, False, [], False
if not failed:
    print("windows job passed")
    raise SystemExit(0)
if timeouts:
    print("%d package(s) timed out, which the map cannot classify, and their later tests did not run: %s"
          % (len(timeouts), "; ".join(timeouts)))
    raise SystemExit(1)
if not names:
    print("windows job failed (%s) and its log names no failing test, which the map cannot classify" % ", ".join(failed))
    raise SystemExit(1)
if unnamed:
    print("%d package(s) failed with no test named, which the map cannot classify: %s" % (len(unnamed), " ".join(unnamed)))
    raise SystemExit(1)
# The map is read only here, where a failing name needs it, so a passing job is not refused for a map it never reads.
mapped = set()
try:
    for line in open(triage, encoding="utf-8"):
        if line.strip() and not line.startswith("#"):
            mapped.add(line.split("\t")[0].strip())
except OSError as e:
    print("%d failing test(s), and the triage map %s could not be read (%s), so none can be classified"
          % (len(names), triage_src, triage_err.strip() or e))
    raise SystemExit(1)
unmapped = [n for n in names if n not in mapped]
if unmapped:
    print("%d failing test(s), %d not in the triage map at %s: %s"
          % (len(names), len(unmapped), triage_src, " ".join(unmapped)))
    raise SystemExit(1)
print("%d failing test(s), all in the triage map at %s" % (len(names), triage_src))
PYWIN
	); then
		winok=true
		echo "ciwatch: windows (run $winrun): $winnote" >&2
	else
		winok=false
		fail=1
		echo "ciwatch: FAIL windows (run $winrun): $winnote" >&2
	fi
else
	echo "ciwatch: windows: $winnote" >&2
fi

# --- the verdict file carries THIS SCRIPT's verdict, not a run's conclusion ---------------------------------
#
# It used to be `cp` of the chosen tree run's JSON, and that was a trap this script built for its own reader.
# Once the two classes can come from different runs, **a run's own `conclusion` is no longer the verdict**: the
# first green under the repaired selection had a tree run whose six tree jobs all passed and whose `citations`
# job had failed against a body that no longer existed, so the file said `"conclusion": "failure"` beside a
# `GREEN` on stderr. The standing rule for reading a CI result is *read the verdict file's status field* --
# which would have returned the opposite of the truth, to the one reader the file exists for.
#
# So the file states what the script decided, names which run answered for each class, and keeps a pointer to
# the per-run JSON rather than impersonating it. `conclusion` is deliberately absent: the honest reason a
# reader cannot have that key is that no single run holds it.
#
# **A stale body check is its own verdict, `stale`, and never `green`** (#1650). It was recorded only as
# `body_stale: true` beside `"ciwatch_verdict": "green"`, an exit status of 0 and a last line reading GREEN, on
# #1648. prmerge refused it, but a reader takes the last line, and a caller keys on the exit status. So the word,
# the status and the line all say it now. It is not `fail` either, because no job failed: the body check read a
# body that has since moved, and the repair is a re-watch once the edit's run exists. A failure outranks it.
#
# NEUTER, run: leave `verdict` as green when `body_stale` is true, and the arm a_stale_body_check_is_not_green
# exits 0 where it wants 5.
if [ "$fail" -ne 0 ]; then
	verdict=fail
elif [ "$body_stale" = true ]; then
	verdict=stale
else
	verdict=green
fi
cat > "$prefix.verdict" <<VERDICT
{
  "ciwatch_verdict": "$verdict",
  "sha": "$sha",
  "tree_subject": { "run": "$treerun", "ok": $treeok, "keys": "$(printf '%s ' $treekeys)", "json": "$prefix.$treerun.json" },
  "body_subject": { "run": "$bodyrun", "ok": $bodyok, "keys": "$(printf '%s ' $bodykeys)", "json": "$prefix.$bodyrun.json" },
  "body_stale": $body_stale,
  "body_stale_note": "$body_stale_note",
  "windows": { "run": "$winrun", "ok": $winok, "note": "$winnote", "triage": "$triage_src" },
  "note": "A run's own conclusion is NOT this verdict: a tree run may conclude failure on a body job that read a superseded body, and a run may conclude success over skipped jobs. Read ciwatch_verdict."
}
VERDICT

# --- the merge gate's record (the chair's ruling of 2026-10-23) ---------------------------------------------
#
# A merge was made past this script's own FAIL line, because a person read the wrapper's exit code instead
# (#1087). The verdict is therefore also written where `editroute.py`'s merge route reads it:
# `.ci-verdict.d/ci-<sha>`, beside `make ci`'s local record `.ci-verdict.d/<sha>`. The route refuses a merge
# unless both are green for the PR's head, and unless main's tip has a green record of its own, so a red
# main stops the next merge. A fixture run writes it only where CIWATCH_VERDICT_DIR points, never into the
# repository.
verdict_dir=${CIWATCH_VERDICT_DIR:-}
if [ -z "$verdict_dir" ] && [ -z "${CIWATCH_FIXTURE:-}" ]; then
	verdict_dir="$(cd "$(dirname "$0")/.." && pwd)/.ci-verdict.d"
fi
#
# **The windows run is recorded beside the tree run** (#1207). A red can come from either, and
# `explainred.sh` reads the failing test names from the record's runs. With only `run=` recorded, a red that
# was only in the windows run left explainred reading the tree run's green log. Then an issue filed for the
# Windows failure, and naming it, was refused as naming none of the run's failing tests. b72f070 was the first
# such red.
if [ -n "$verdict_dir" ]; then
	mkdir -p "$verdict_dir"
	printf 'ciwatch=%s\nsha=%s\nrun=%s\nwinrun=%s\nwhen=%s\n' "$verdict" "$sha" \
		"$treerun" "$winrun" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" >"$verdict_dir/ci-$sha"
fi

if [ "$verdict" = fail ]; then
	echo "ciwatch: FAIL not green" >&2
	exit 1
fi
if [ "$verdict" = stale ]; then
	echo "ciwatch: STALE, not green: every required job ran and passed, but the body check was read from run" >&2
	echo "         $bodyrun, created before the body's last edit. Re-run this watch once the edit's run exists." >&2
	exit 5
fi
echo "ciwatch: GREEN, and every required job ran" >&2
