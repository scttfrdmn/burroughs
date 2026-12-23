#!/bin/sh
# xcheck-amd64.sh — run a command on x86-64 from the arm64 dev box, and say which
# instrument answered.
#
# Contract §9 wants both memory models. CI gives both on push; this is the pre-push
# half, for a claim that has to be confirmed before it is written down — a G-1
# demonstration, a redistribution forecast, a flip's own board delta.
#
# Two instruments, in order, and **they are not equivalent**:
#
#   1. `janus.local` (or $XCHECK_HOST) — native x86_64. Real TSO hardware rather than
#      an emulation of it, and fast. Costs a tree copy per run. **The command is queued
#      through scripts/labrun into that host's pueue group, not run directly**: the box is
#      shared with other projects, and an unqueued run lands on top of whatever is
#      measuring at the time. $XCHECK_GROUP selects the group; see its default below.
#   2. the amd64 container — QEMU on the arm64 host. Slower, needs no copy, exact for
#      this purpose all the same: correctness across memory models, not speed. **Not
#      queued, and it does not need to be**: it runs on the dev box, which is nobody
#      else's measurement slot, and it is never a speed instrument — its own reason for
#      existing is that emulated timings would not be figures.
#
# The script exists because the copy in (1) has two traps that a prose recipe records
# and an executable can *assert*:
#
#   - **macOS `tar` writes AppleDouble sidecars** (`._address.wast`) unless
#     COPYFILE_DISABLE=1 and --no-mac-metadata are both given. They land in
#     testdata/spec, the harness globs the directory, and twenty instruments redden on
#     a corpus that is 50% junk.
#   - **The obvious verification cannot see that.** `ls *.wast | wc -l` reported 257 on
#     the poisoned tree and 257 on the clean one, because a shell `*` skips a leading
#     dot and Go's `filepath.Glob` does not. So the count below is taken with `find`,
#     dot-aware on both sides, and **reconciled** against the local count rather than
#     floored — an extent has two ends and a floor only watches one (#317).
#
# It also refuses to conflate "the cross-check failed" with "the cross-check did not
# run": every exit path names the instrument, and a no says *which* no. An unavailable
# instrument is not a lenient one. **Command delivery is a third way to not-run** and was
# not in that enumeration until #344: a far-side 126 or 127 is a `NOT RUN`, because a
# command that was never found never judged anything.
#
# **The shape this script preserves, stated because it is the thing a future edit would
# undo (#344): argument boundaries, across one round of far-side re-parsing.** Both
# transports hand a shell a single string, so the words cannot be passed as words — they
# can only be quoted such that the far-side shell reparses them into the same words. The
# invocation `-run 'A|B'` must arrive as one argument containing a `|`, not as a remote
# pipe. `cmd="$*"` collapsed them and made the script's real contract "I run whatever
# this happens to reparse into"; `shquote "$@"` is what keeps it.
#
# Usage: scripts/xcheck-amd64.sh [command...]        (default: go test ./...)
#        XCHECK_HOST=other.local scripts/xcheck-amd64.sh go test ./internal/spec/
#        XCHECK_GROUP=build scripts/xcheck-amd64.sh go test ./...     (unmeasured: compiles,
#                                                                     unit tests, lint)
set -eu

host=${XCHECK_HOST:-janus.local}
dest=${XCHECK_DEST:-burroughs-xcheck}
image=${XCHECK_IMAGE:-golang:1.26}

# The pueue group the far-side command is queued into. `janus.local` is shared with other
# projects, and an unqueued run lands on top of whatever is measuring at the time — the
# interference showing up as unexplained divergence in *both* projects' numbers.
#
# **The default is `measured`, and that direction is deliberate.** This script's callers are
# both kinds: a correctness cross-check is unmeasured, an amd64 benchmark arm is measured, and
# nothing in an argument vector distinguishes them. The two ways to be wrong are not
# symmetric — over-serialising an unmeasured run costs wall-clock on a queue nobody is
# waiting on, while under-serialising a measured one corrupts the figure silently and the
# corruption is indistinguishable from a real effect. So the safe default is taken and
# `XCHECK_GROUP=build` is passed explicitly where the caller knows its run is unmeasured.
group=${XCHECK_GROUP:-measured}

# Scratch space for labrun's stderr — captured to a file rather than piped, for the reason
# stated at the capture site. Removed on every exit path, including the NOT RUN ones, since
# those exit from inside run_native.
scratch=$(mktemp -d "${TMPDIR:-/tmp}/xcheck-XXXXXX") ||
	{ echo "xcheck: NOT RUN — mktemp failed, so nothing could be captured." >&2; exit 4; }
# **A signal ends the script, and says what it left behind (#1874).** A trap action that does not exit
# returns to the script under /bin/sh. So a TERM to a waiting xcheck once removed the scratch and went on:
# the delivery check below then read a capture that no longer existed and reported *"NOT RUN — never
# queued"* for a task that was queued and running. Now the signal's report names the task labrun
# submitted, when its line was captured, and exits 128 plus the signal's number.
labout=""
interrupted() {
	if [ -n "$labout" ] && [ -f "$labout" ] && grep -q '^submitted ' "$labout"; then
		echo "xcheck: INTERRUPTED by SIG$1 while waiting. The command was queued, and its task may still be running:" >&2
		echo "  $(grep '^submitted ' "$labout" | head -1). Read its result with pueue on that host." >&2
	else
		echo "xcheck: INTERRUPTED by SIG$1 before labrun reported a task id, so whether a task was queued is" >&2
		echo "  not known here. Check pueue on $host before re-running." >&2
	fi
	rm -rf "$scratch"
	exit "$2"
}
trap 'rm -rf "$scratch"' EXIT
trap 'interrupted HUP 129' HUP
trap 'interrupted INT 130' INT
trap 'interrupted TERM 143' TERM
# Quote each argument for exactly one round of re-parsing on the far side. See the
# header: this is #344's fix, and the single-quote escape (`'` -> `'\''`) is what makes
# it total rather than merely usually-right.
shquote() {
	for a in "$@"; do
		printf "'%s' " "$(printf '%s' "$a" | sed "s/'/'\\\\''/g")"
	done
}

if [ "$#" -eq 0 ]; then
	cmd="go test ./..."
else
	cmd=$(shquote "$@")
fi

if [ ! -f go.mod ] || [ ! -d internal ]; then
	echo "xcheck: run from the repository root" >&2
	exit 2
fi

# Dot-aware and sidecar-excluding, so this is the number the *consumer's* globber sees.
#
# Through `suite-count.sh` since #340: this script's `find` expression was the first correct
# shell-side count in the repo and, being the only one, it was still a *second* definition of
# the population. It is now the same one the Makefile, CI, and the fetch script use, and the
# one a control holds against `testenv.SuitePaths`. The far side below keeps its own `find`
# pair on purpose — it counts vectors and sidecars *separately*, which is a different question
# and the one that names a poisoned copy.
localwast=$(scripts/suite-count.sh testdata/spec)

native() {
	ssh -o BatchMode=yes -o ConnectTimeout=10 "$host" 'true' 2>/dev/null
}

run_native() {
	if [ "$localwast" -eq 0 ]; then
		echo "xcheck: testdata/spec is empty — run 'make spec-tests' first; a skip is not a verdict." >&2
		exit 3
	fi

	# **The far side runs on go.mod's toolchain exactly (#1468).** Under the default GOTOOLCHAIN=auto, a host's
	# installed go newer than the pin satisfies the `toolchain` line, so the janus A/Bs ran on janus's go1.27.0.
	# The Makefile's export does not reach the task, because pueue captures the host's own environment. So the
	# pin rides inside the queued command, as LAB_CONCURRENT does below. It is read the way the Makefile reads it,
	# so no version is written here, and checked for shape because it is pasted into a far-side shell string.
	# A host with no network must have the toolchain installed first: docs/laws/operations.md, "Lab runs use
	# the pinned toolchain", has the recipe.
	pin=$(awk '/^toolchain /{print $2; exit}' go.mod)
	case "$pin" in
	*[!0-9A-Za-z.+-]*) pin="" ;;
	go[0-9]*) ;;
	*) pin="" ;;
	esac
	if [ -z "$pin" ]; then
		echo "xcheck: NOT RUN — go.mod has no usable 'toolchain' line, so $host would run whatever go it has installed." >&2
		exit 4
	fi

	# **A fresh tree per invocation, extracted, checked and removed by the queued task itself (#1188).**
	# The copy used to `rm -rf ~/$dest` and untar into it over plain ssh, then queue only the command.
	# So an earlier xcheck task still queued or running in that tree had it replaced underneath it, and
	# pueue could not order a direct write against its own tasks (Scott, 2026-10-29: *"you should always
	# use pueue"*). Now the only thing written outside the queue is a tarball at a path no task has ever
	# used. The task unpacks it, reconciles the corpus there, runs the command, and removes its tree.
	nonce="$(git rev-parse --short HEAD 2>/dev/null || echo nogit)-$$-$(date +%s)"
	home=$(ssh -o BatchMode=yes "$host" 'echo "$HOME"')
	# An absolute far-side path, because pueue's `-w` is not passed through a shell that would
	# expand a `~`. labrun quotes it into the submission single-quoted, so a tilde would arrive
	# literally and the task would start in a directory named `~`.
	case "$home" in
	/*) ;;
	*) echo "xcheck: NOT RUN — could not resolve \$HOME on $host (got '$home')." >&2; exit 4 ;;
	esac
	remote_root="$home/$dest-$nonce"
	arch=$(ssh -o BatchMode=yes "$host" 'uname -m' 2>/dev/null) || arch=unknown
	echo "xcheck: native $arch via $host — copying the working tree (uncommitted state included) to $remote_root"
	COPYFILE_DISABLE=1 tar -c --no-mac-metadata --exclude bin -f - . 2>/dev/null |
		ssh -o BatchMode=yes "$host" "cat > '$remote_root.tar'"

	# The far side's own preamble. The two assertions the prose recipe could only ask for politely run
	# here, inside the task, against the tree the command will actually run in. The vectors are counted by
	# the copied tree's own suite-count.sh, the definition `localwast` came from, so the two sides cannot
	# disagree about what a vector is. The sidecars are counted separately, which is the poisoning check
	# and a different question from the population. A copy failure prints a
	# `xcheck-copy:` line and exits 3, and the check after labrun turns that back into this script's
	# FAIL to copy, so a poisoned corpus is never read as the command's verdict.
	pre="f() { echo \"xcheck-copy: \$1\"; cd / && rm -rf '$remote_root' '$remote_root.tar'; exit 3; };"
	pre="$pre mkdir -p '$remote_root' && tar -x -C '$remote_root' -f '$remote_root.tar' && rm -f '$remote_root.tar'"
	pre="$pre && cd '$remote_root' || f 'extraction failed';"
	pre="$pre n=\$(sh scripts/suite-count.sh testdata/spec);"
	pre="$pre s=\$(find testdata/spec -maxdepth 1 -name '._*' | wc -l | tr -d ' ');"
	pre="$pre [ \"\$s\" -eq 0 ] || f \"\$s AppleDouble sidecars in testdata/spec: the corpus is poisoned\";"
	pre="$pre [ \"\$n\" = $localwast ] || f \"testdata/spec holds $localwast .wast here, \$n on $host: a lossy or junk copy\";"
	post="st=\$?; cd / && rm -rf '$remote_root'; exit \$st"
	echo "xcheck: the task reconciles the corpus at $localwast vectors before running: $cmd"

	# The submit-time concurrency count, for the provenance block scripts/labprov writes into
	# each arm log. Taken here rather than on the runner because it is a fact about the moment
	# of queueing: by the time the task runs it is at the head of its group, and a count taken
	# then would describe a different instant and quietly answer a different question.
	concurrent=$(ssh -o BatchMode=yes "$host" "pueue status --json" 2>/dev/null |
		uv run --no-project python3 -c '
import json, sys
try:
    tasks = json.load(sys.stdin)["tasks"]
except Exception:
    print("unknown"); raise SystemExit
print(sum(1 for t in tasks.values()
          if isinstance(t.get("status"), dict) and "Running" in t["status"]))
' 2>/dev/null) || concurrent=unknown
	[ -n "$concurrent" ] || concurrent=unknown

	echo "xcheck: the task runs under GOTOOLCHAIN=$pin, go.mod's toolchain line"
	echo "xcheck: queueing into $host:$group — $concurrent task(s) running on that box at submit time"
	echo "xcheck: follow it live with: ssh $host 'pueue follow <id>' (the id is printed below)"

	# **Queued, not run directly, and the whole command is one task.** Per-round or per-arm
	# submission would let another project's job interleave between the rounds of an A/B, which
	# is exactly the confounder grave #552's interleaved protocol exists to remove — and it
	# would also give the arms differing `lab-task-id` provenance, which benchstat answers by
	# splitting the table and dropping the p-value (measured; see scripts/labprov).
	#
	# `sh -c "$cmd"` preserves this script's #344 contract exactly. The far side reparses once,
	# as it always did: labrun applies two levels of quoting and pueue's own shell removes one,
	# so the string handed to `sh -c` is the same string the bare `ssh` used to hand a remote
	# shell — argument boundaries intact, `-run 'A|B'` still one argument holding a `|`.
	#
	# LAB_CONCURRENT and GOTOOLCHAIN ride *inside* the command rather than being exported here:
	# pueue captures the environment of the `pueue add` process on the far side, so a local export
	# never reaches the task.
	#
	# stderr goes to a file and is replayed rather than piped through `tee`, because this is
	# `/bin/sh` with no pipefail and the status of a pipeline belongs to its last command — the
	# mistake would hand back `tee`'s success as the cross-check's verdict.
	labout="$scratch/labrun.err"
	st=0
	# `-w` is the far-side home, which exists when the task is added. The tree does not exist until
	# the task's own preamble makes it.
	LABRUN_DIR="$home" "$(dirname "$0")/labrun" "$host" "$group" -- \
		sh -c "$pre GOTOOLCHAIN=$pin LAB_CONCURRENT=$concurrent $cmd; $post" 2>"$labout" || st=$?
	cat "$labout" >&2

	if grep -q 'xcheck-copy: ' "$labout"; then
		echo "xcheck: FAIL to copy — $(grep -o 'xcheck-copy: .*' "$labout" | head -1 | sed 's/^xcheck-copy: //')." >&2
		echo "  The corpus on $host is not this tree's, so the board would redden for the copy, not the arch." >&2
		exit 3
	fi

	# **A positive delivery check, not an inference from the code.** labrun prints its
	# `submitted …` line only after `pueue add` returned an id, so the line's *absence* means
	# the task never entered the queue. Without this, a submit failure exits 1 and is
	# indistinguishable from `go test` reporting a real failure — a mechanism failure wearing a
	# verdict's clothes, which is precisely what #344 was filed for one transport earlier.
	if ! grep -q '^submitted ' "$labout"; then
		echo "xcheck: NOT RUN — the command was never queued on $host:$group." >&2
		echo "  labrun produced no 'submitted' line, so pueue never returned a task id." >&2
		echo "  A mechanism failure, not a verdict. Nothing about the code has been learned." >&2
		exit 4
	fi
	return "$st"
}

docker_state() {
	# A hung daemon does not refuse, it hangs, and `docker run` inherits the hang. So
	# the probe is bounded and its three answers are three different facts.
	if ! command -v docker >/dev/null 2>&1; then
		echo "absent"
		return
	fi
	# Status captured from the probe's own invocation, before anything else runs: `$?`
	# read one command later belongs to whatever ran last, which here would be the
	# `[` of the elif.
	probe=0
	timeout 10 docker version --format '{{.Server.Version}}' >/dev/null 2>&1 || probe=$?
	case "$probe" in
	0) echo "serving" ;;
	124) echo "hung" ;;
	*) echo "down" ;;
	esac
}

# A far-side 126 or 127 is the shell reporting that it never ran the command: 127 not
# found, 126 found and not executable. Reporting either as a `verdict` is what #344 was
# filed for — the run said `verdict from NATIVE x86_64, exit 127` and neither channel
# could distinguish "the suite failed on x86-64" from "the suite never started". Note
# what this cannot catch and does not claim to: a command that starts, runs partially,
# and exits 1 is indistinguishable from a real fail, which is why the delivery *shape*
# is fixed above rather than merely detected here.
#
# **The queue adds three more ways to not-run, and they are here for #344's reason rather
# than by analogy.** labrun spells its own mechanism failures as 98 (the daemon reported no
# result for the task) and 99 (the task was not Done when `pueue wait` returned), and ssh
# spells a transport failure as 255. None of the three is the command's own status, and
# `go test` returns none of them. The residual gap is named rather than papered over: labrun
# failing in a way that exits 1 is still indistinguishable from a real failure here, which is
# why run_native additionally asserts the `submitted` line *positively* instead of trying to
# enumerate every code a broken submit could produce.
not_run_if_undelivered() {
	case "$1" in
	126 | 127)
		echo "xcheck: NOT RUN — $2 could not run the command (exit $1: $([ "$1" = 127 ] && echo 'not found' || echo 'not executable'))." >&2
		echo "  Delivered as: $cmd" >&2
		echo "  A mechanism failure, not a verdict. Nothing about the code has been learned." >&2
		exit 4
		;;
	98 | 99)
		echo "xcheck: NOT RUN — $2 queued the command but no result came back (labrun exit $1:" >&2
		echo "  $([ "$1" = 98 ] && echo 'the daemon reported no result' || echo 'the task was not Done when the wait returned'))." >&2
		echo "  A mechanism failure, not a verdict. Ask the queue: ssh $host 'pueue status'." >&2
		exit 4
		;;
	255)
		echo "xcheck: NOT RUN — ssh to $host failed during the queued run (exit 255)." >&2
		echo "  A transport failure, not a verdict. The task may still be running: ssh $host 'pueue status'." >&2
		exit 4
		;;
	esac
}

run_container() {
	echo "xcheck: emulated amd64 via $image (QEMU) — no copy, mounting the tree; running: $cmd"
	docker run --rm --platform linux/amd64 -v "$PWD":/src -w /src "$image" sh -c "$cmd"
}

if native; then
	# `st=0; cmd || st=$?` and not `cmd; st=$?`: under `set -e` the second form never
	# reaches the assignment on failure, so the verdict line would print only for
	# passes — a report that can only say yes.
	st=0
	run_native || st=$?
	# The far side's own `uname -m`, not this script's name: on orion.local the verdict is arm64's.
	not_run_if_undelivered "$st" "NATIVE $arch ($host)"
	echo "xcheck: verdict from NATIVE $arch ($host), exit $st"
	exit "$st"
fi

echo "xcheck: $host unreachable over ssh — falling back to the container." >&2
state=$(docker_state)
case "$state" in
serving)
	st=0
	run_container || st=$?
	not_run_if_undelivered "$st" "EMULATED amd64 ($image under QEMU)"
	echo "xcheck: verdict from EMULATED amd64 ($image under QEMU), exit $st"
	exit "$st"
	;;
hung)
	echo "xcheck: NOT RUN — the Docker daemon is up and not answering (probe hit its bound)." >&2
	echo "  Restart it and ask again. This is a mechanism failure, not a verdict: nothing" >&2
	echo "  about the code has been learned, and CI's x86-64 runner is where the answer is." >&2
	exit 4
	;;
down | absent)
	echo "xcheck: NOT RUN — no native host and no Docker daemon ($state)." >&2
	echo "  A mechanism failure, not a verdict. CI's x86-64 runner answers on push." >&2
	exit 4
	;;
esac
