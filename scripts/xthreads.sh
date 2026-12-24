#!/bin/sh
# xthreads.sh — ADR 0199's thread-scaling run (C1 of #1845, #1853), end to end: the engine built from REV, the
# committed fork-built module checked against stock Go's native build of its source, and then (for `run`) the
# interleaved rounds and one benchstat per width against width 1.
#
# Usage: scripts/xthreads.sh check|run [--rev REV] [--rounds N] [--out DIR] [--programs LIST]
#
#   --programs   which programs run, comma-separated: C1's mandelbrot, spectralnorm and fannkuchredux by default,
#                and ADR 0201's `ensemble` (C2 of #1845, #1854), go-notebook's notebook, from its own committed
#                module in internal/wasi/testdata/c2ensemble, judged against the native output committed beside it.
#
#   check   builds the engine and the oracle and checks every arm's output and mark at both sizes. Nothing is
#           timed, so it may run anywhere (`make xthreads`).
#   run     check, then the rounds. Its figures are figures only on janus's `measured` slot, through
#           `make lab-xthreads`, which queues this whole script as one task (xcheck-amd64.sh).
#
# The arms, in this order, all one engine binary on one module (internal/wasi/testdata/c1threads):
#   procs1, procs2, procs4, procs8   `burroughs run --env GOMAXPROCS=N`;
#   pin8                             procs8 under `taskset -c 0`, one host core: the speedup's neuter. Only where
#                                    taskset is on PATH, so on Linux.
#
# What a host with no network needs comes from the copied tree, as for xbench.sh: the Game install (for its
# expected outputs at the test sizes), from scripts/game-fetch.sh run in the tree that is copied.
#
# --out defaults to $XBENCH_OUT, else $TMPDIR, else /tmp, outside the tree. Everything a figure needs is printed
# to stdout as well, so `pueue log --full <id>` is the record.
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)
die() {
	echo "xthreads: $*" >&2
	exit 1
}

mode=${1:-}
case "$mode" in
check | run) shift ;;
*) die "usage: scripts/xthreads.sh check|run [--rev REV] [--rounds N] [--out DIR] [--programs LIST]" ;;
esac
rev=HEAD
rounds=10
out=
programs=
while [ "$#" -gt 0 ]; do
	case "$1" in
	--rev) rev=$2; shift 2 ;;
	--rounds) rounds=$2; shift 2 ;;
	--out) out=$2; shift 2 ;;
	--programs) programs=$2; shift 2 ;;
	*) die "unknown argument $1" ;;
	esac
done

sha=$(git -C "$root" rev-parse --verify "$rev^{commit}") || die "$rev is not a commit"
short=$(git -C "$root" rev-parse --short "$sha")
[ -n "$out" ] || out=${XBENCH_OUT:-${TMPDIR:-/tmp}}/xthreads-$short-$(date +%Y%m%dT%H%M%S)-$$
mkdir -p "$out/bin" "$out/native"
out=$(cd "$out" && pwd)
game=${GAME_DIR:-$root/internal/spec/xbench/testdata/game}

echo "xthreads: $mode of $short ($sha) into $out"
echo "xthreads: $(uname -sm) on $(hostname -s 2>/dev/null || hostname), $(go version)"

if command -v sha256sum >/dev/null 2>&1; then
	sha256() { sha256sum "$1" | awk '{ print $1 }'; }
else
	sha256() { shasum -a 256 "$1" | awk '{ print $1 }'; }
fi
# The Game's expected outputs, verified where they are used.
if [ ! -f "$game/PIN" ]; then
	"$root/scripts/game-fetch.sh" ||
		die "no Game install at $game and the fetch failed; on a host with no network, fetch it in the tree that is copied"
fi
while read -r want name; do
	case $name in
	*-output.txt) [ "$(sha256 "$game/$name")" = "$want" ] || die "$game/$name does not match its committed sum" ;;
	esac
done <"$root/scripts/game-programs.sha256"
echo "xthreads: the Game at $(cat "$game/PIN"), its expected outputs verified"

# The engine, the module and its source, all from REV, through a scratch worktree outside this tree.
wt=$(mktemp -d "${TMPDIR:-/tmp}/xthreads.XXXXXX")
cleanup() {
	git -C "$root" worktree remove --force "$wt" >/dev/null 2>&1 || rm -rf "$wt"
}
trap cleanup EXIT
rmdir "$wt"
git -C "$root" worktree add --detach --quiet "$wt" "$sha" || die "cannot check out $sha in a scratch worktree"
(cd "$wt" && go build -trimpath -o "$out/bin/burroughs" ./cmd/burroughs) || die "the engine did not build"
td=$wt/internal/wasi/testdata/c1threads
cp "$td/c1threads.wasm" "$out/c1threads.wasm"
want=$(sed -n 's/^ *sha256: *//p' "$td/PROVENANCE" | head -1)
[ "$(sha256 "$out/c1threads.wasm")" = "$want" ] || die "the module does not match the sha256 its PROVENANCE records"
echo "xthreads: module sha256 $want"
# ADR 0201's notebook, where REV holds it: its module, verified as the C1 module is, and its committed native outputs.
nd=$wt/internal/wasi/testdata/c2ensemble
if [ -d "$nd" ]; then
	mkdir -p "$out/c2ensemble"
	cp "$nd/ensemble.wasm" "$nd"/expected-n*.json "$out/c2ensemble/"
	nwant=$(sed -n 's/^ *sha256: *//p' "$nd/PROVENANCE" | head -1)
	[ "$(sha256 "$out/c2ensemble/ensemble.wasm")" = "$nwant" ] ||
		die "the notebook's module does not match the sha256 its PROVENANCE records"
	echo "xthreads: notebook module sha256 $nwant"
fi
# The oracle: stock Go's native build of the module's own source, with the Go that runs this script.
cp "$td/guest.go.txt" "$out/native/main.go"
printf 'module c1threads\n\ngo 1.26\n' >"$out/native/go.mod"
(cd "$out/native" && GOFLAGS= GOWORK=off go build -trimpath -o "$out/bin/c1native" .) || die "the native oracle did not build"

(cd "$root" && go build -o "$out/bin/xbench" ./internal/spec/xbench) || die "the harness did not build"
(cd "$root/tools" && go build -o "$out/bin/benchstat" golang.org/x/perf/cmd/benchstat) || die "benchstat did not build"
pin=
if command -v taskset >/dev/null 2>&1; then
	pin=-pin
	echo "xthreads: taskset is on PATH, so the pin8 arm runs"
else
	echo "xthreads: no taskset here, so the pin8 arm does not run"
fi
xb=$out/bin/xbench
set -- -module "$out/c1threads.wasm" -engine "$out/bin/burroughs" -native "$out/bin/c1native" -game "$game" -out "$out"
[ -z "$pin" ] || set -- "$@" "$pin"
[ ! -d "$out/c2ensemble" ] || set -- "$@" -notebook "$out/c2ensemble"
[ -z "$programs" ] || set -- "$@" -programs "$programs"
if [ "$mode" = check ]; then
	"$xb" threads check "$@"
	exit 0
fi

running() {
	# As xbench.sh's: the tasks running per group, never fatal.
	command -v pueue >/dev/null 2>&1 && command -v uv >/dev/null 2>&1 || { echo "unknown (pueue or uv absent)"; return; }
	pueue status --json 2>/dev/null | uv run --no-project python3 -I -c '
import json, sys
try:
    tasks = json.load(sys.stdin)["tasks"].values()
except Exception:
    print("unknown"); raise SystemExit
n = {}
for t in tasks:
    if isinstance(t.get("status"), dict) and "Running" in t["status"]:
        n[t.get("group", "?")] = n.get(t.get("group", "?"), 0) + 1
print(",".join(f"{g}={c}" for g, c in sorted(n.items())) or "none")
' 2>/dev/null || echo unknown
}
{
	sh "$root/scripts/labprov" 2>/dev/null || true
	echo "lab-running-at-start: $(running)"
} >"$out/prov.txt"
"$xb" threads run -rounds "$rounds" -prov "$out/prov.txt" "$@"
echo "xthreads: running at the rounds' end, per group (this task included): $(running)"
cat "$out/prov.txt"

cd "$out"
for f in procs1 procs2 procs4 procs8 pin8; do
	[ -f "$f.bench" ] || continue
	echo
	echo "xthreads: ---- $f.bench ----"
	cat "$f.bench"
done
echo
echo "xthreads: ---- marks.tsv ----"
cat marks.tsv
# One benchstat per width, each over two files so its rows carry a p-value, run from $out with bare names.
for f in procs2 procs4 procs8 pin8; do
	[ -f "$f.bench" ] || continue
	echo
	echo "xthreads: benchstat procs1.bench $f.bench"
	"$out/bin/benchstat" procs1.bench "$f.bench"
done
echo
echo "xthreads: done; $rounds rounds, results in $out"
