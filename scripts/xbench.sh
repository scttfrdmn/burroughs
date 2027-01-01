#!/bin/sh
# xbench.sh — ADR 0196's cross-engine run, end to end: Set P built, every arm's output checked against its
# oracle, and then (for `run`) the timed rounds and benchstat over one file per arm.
#
# Usage: scripts/xbench.sh check|run [--rev REV] [--rounds N] [--out DIR] [--no-wasmtime] [--only PROG] [--ablate]
#
#   --ablate  ADR 0209's arms in place of the arms below, where the tier has a backend: wazero, then tier,
#             tier-pad (the tier's own layout floor, F_tier), and the ablation arms tier-nonan, tier-nopoll,
#             tier-nodepth and tier-none, all built by scripts/xbench-pad.sh --ablate. `check` adds tier-exits,
#             the unmeasured exit-count build, and prints each program's exit counts. `run` times the seven and
#             then runs BenchmarkTierExit in the same task, the per-exit cost the reading prices the counts at.
#
#   --only  check one program, printing each run's wall time: a sizing aid, never a figure.
#
#   check   builds everything and checks every arm's output at both sizes. Nothing is timed, so it may run
#           anywhere (`make xbench`).
#   run     check, then the rounds. Its figures are figures only on janus's `measured` slot, through
#           `make lab-xbench`, which queues this whole script as one task (xcheck-amd64.sh).
#
# The arms, in this order:
#   wazero    wazero v1.12.0's compiler, built from tools/go.mod's pin, run with no -cachedir.
#   burroughs the interpreter, built from REV (default HEAD) — a commit, never the working tree.
#   tier      REV with -tags burroughs_compiler, its compiler tier on, where the tier has a backend (arm64,
#             and x86-64 on Linux, ADR 0205). Its check also requires every program to compile whole (ADR
#             0204, T6).
#   pad       REV again, with scripts/xbench-pad.sh's inert pad: the run's own layout floor (#580).
#   wasmtime  wasmtime 49.0.3, oracle-fetch.sh's digest, run with its cache off. Context only (ADR 0196).
#
# --rounds must be a multiple of the arm count (ADR 0196, item 4), and the harness refuses any other. Its
# default is the smallest multiple at least 12, 0196's default for its four arms: 12 with four arms, and 15
# with the tier arm's five.
#
# **A host with no network** (janus cannot resolve proxy.golang.org, #1423) gets what this needs from the
# copied tree, since xcheck-amd64.sh copies the working tree with its gitignored files:
#   - the Game install: run scripts/game-fetch.sh here first;
#   - the go-notebook install, for Set P's notebook: run scripts/notebook-fetch.sh here first. It vendors its
#     dependencies, so the far side needs only the Go toolchain its PIN names, in its module cache;
#   - wasmtime for that host: put its release archive at XBENCH_WASMTIME_ARCHIVE (default
#     internal/spec/xbench/testdata/wasmtime-v49.0.3-<uname -m>-linux.tar.xz), which oracle-fetch.sh
#     verifies by digest. The tree's .oracle is this machine's platform, so it is never used on the far side;
#   - wazero: from the host's module cache, as tools/go.mod pins it.
#
# **--setr adds Set R** (ADR 0196, Amendment 3, R1 of #1933, #1941): after Set P's check, `xbench setr check` judges
# the census's members on two arms, `burroughs` and `tier`, by their witnesses' oracles, and after Set P's rounds
# `xbench setr run` times them, into $out/setr. So one task reads X and re-reads Y. The members are the copied tree's
# internal/component/testdata/forkp3, and their oracles are built with the host's `go`. It needs the tier, and takes
# neither --only nor --ablate.
#
# --out defaults to $XBENCH_OUT, else $TMPDIR, else /tmp, outside the tree: a queued task removes its tree
# when it ends, and a copy of the tree must not carry an earlier run's binaries. Everything a figure needs is
# printed to stdout as well, so `pueue log --full <id>` is the record.
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)
die() {
	echo "xbench: $*" >&2
	exit 1
}

mode=${1:-}
case "$mode" in
check | run) shift ;;
*) die "usage: scripts/xbench.sh check|run [--rev REV] [--rounds N] [--out DIR] [--no-wasmtime] [--setr]" ;;
esac
rev=HEAD
rounds=
out=
wasmtime=yes
only=
ablate=
setr=
while [ "$#" -gt 0 ]; do
	case "$1" in
	--rev) rev=$2; shift 2 ;;
	--rounds) rounds=$2; shift 2 ;;
	--out) out=$2; shift 2 ;;
	--no-wasmtime) wasmtime=no; shift ;;
	--only) only=$2; shift 2 ;;
	--ablate) ablate=yes; wasmtime=no; shift ;;
	--setr) setr=yes; shift ;;
	*) die "unknown argument $1" ;;
	esac
done
[ -z "$only" ] || [ "$mode" = check ] || die "--only is check's sizing aid; a run times the whole of Set P"
[ -z "$setr" ] || [ -z "$only$ablate" ] || die "--setr runs Set P whole beside Set R, so it takes neither --only nor --ablate"

sha=$(git -C "$root" rev-parse --verify "$rev^{commit}") || die "$rev is not a commit"
short=$(git -C "$root" rev-parse --short "$sha")
# Set R's members are read from this tree, and its arms are built from REV, so the two agree only at the tree's own
# commit: a spawn build rebuilt since REV would be timed on an engine older than it.
[ -z "$setr" ] || [ "$sha" = "$(git -C "$root" rev-parse HEAD)" ] ||
	die "--setr reads Set R's members from this tree, so it runs at HEAD, not at $rev"
[ -n "$out" ] || out=${XBENCH_OUT:-${TMPDIR:-/tmp}}/xbench-$short-$(date +%Y%m%dT%H%M%S)-$$
mkdir -p "$out/bin"
out=$(cd "$out" && pwd)
game=${GAME_DIR:-$root/internal/spec/xbench/testdata/game}

echo "xbench: $mode of $short ($sha) into $out"
echo "xbench: $(uname -sm) on $(hostname -s 2>/dev/null || hostname), $(go version)"

# The Game, verified again where it is used: a copied tree is a second chance for a file to be wrong.
if [ ! -f "$game/PIN" ]; then
	"$root/scripts/game-fetch.sh" ||
		die "no Game install at $game and the fetch failed; on a host with no network, fetch it in the tree that is copied"
fi
if command -v sha256sum >/dev/null 2>&1; then
	sha256() { sha256sum "$1" | awk '{ print $1 }'; }
else
	sha256() { shasum -a 256 "$1" | awk '{ print $1 }'; }
fi
while read -r want name; do
	case $name in
	*.zip | "") continue ;;
	LICENSE.md) f=$game/LICENSE ;;
	*) f=$game/$name ;;
	esac
	[ "$(sha256 "$f")" = "$want" ] || die "$f does not match its committed sum; reinstall with scripts/game-fetch.sh"
done <"$root/scripts/game-programs.sha256"
echo "xbench: the Game at $(cat "$game/PIN"), its oracle files verified"

# go-notebook, for Set P's notebook (ADR 0196's amendment 2), checked again where it is used: the install must be
# the pin notebook-fetch.sh names, with its build clock pinned.
nbdir=${NOTEBOOK_DIR:-$root/internal/spec/xbench/testdata/notebook}
if [ ! -f "$nbdir/PIN" ]; then
	"$root/scripts/notebook-fetch.sh" ||
		die "no go-notebook install at $nbdir and the fetch failed; on a host with no network, fetch it in the tree that is copied"
fi
for k in version sum commit go; do
	want=$(sed -n "s/^$k=//p" "$root/scripts/notebook-fetch.sh")
	[ "$(sed -n "s/^$k //p" "$nbdir/PIN")" = "$want" ] ||
		die "the go-notebook install's $k is not notebook-fetch.sh's $want; reinstall with scripts/notebook-fetch.sh"
done
grep -qx 'var timeNow = func() time.Time { return time.Unix(0, 0) }' "$nbdir/src/internal/gen/provenance.go" ||
	die "the go-notebook install's build clock is not pinned; reinstall with scripts/notebook-fetch.sh"
nbgo=$(sed -n 's/^go //p' "$nbdir/PIN")
echo "xbench: go-notebook $(sed -n 's/^version //p' "$nbdir/PIN") at $(sed -n 's/^commit //p' "$nbdir/PIN"), built with $nbgo"

# The engines. wazero's tool build reads only the module cache once tools/go.sum holds its sums.
(cd "$root/tools" && go build -trimpath -o "$out/bin/wazero" github.com/tetratelabs/wazero/cmd/wazero) ||
	die "wazero did not build from tools/go.mod"
# The tier arm runs where the compiler tier has a backend: arm64 on Linux and macOS, and x86-64 on Linux
# (ADR 0205). Elsewhere every module would decline, and the tier arm's check refuses a declined module. This
# comment named arm64 alone until amd64's slice.
case $(uname -s)/$(uname -m) in
Linux/aarch64 | Linux/arm64 | Darwin/arm64 | Linux/x86_64) tier=$out/bin/burroughs-tier ;;
*) tier= ;;
esac
[ -z "$setr" ] || [ -n "$tier" ] || die "--setr needs the tier, which has no backend on $(uname -s)/$(uname -m)"
if [ -n "$ablate" ]; then
	[ -n "$tier" ] || die "--ablate needs the tier, which has no backend on $(uname -s)/$(uname -m)"
	"$root/scripts/xbench-pad.sh" --ablate "$sha" "$out/bin"
	set -- -arm "wazero=wazero:$out/bin/wazero"
	for a in tier tier-pad tier-nonan tier-nopoll tier-nodepth tier-none; do
		set -- "$@" -arm "$a=tier:$out/bin/burroughs-$a"
	done
	[ "$mode" = run ] || set -- "$@" -arm "tier-exits=tier:$out/bin/burroughs-tier-exits"
else
	"$root/scripts/xbench-pad.sh" "$sha" "$out/bin/burroughs" "$out/bin/burroughs-pad" ${tier:+"$tier"}
	set -- -arm "wazero=wazero:$out/bin/wazero" -arm "burroughs=burroughs:$out/bin/burroughs"
	[ -z "$tier" ] || set -- "$@" -arm "tier=tier:$tier"
	set -- "$@" -arm "pad=burroughs:$out/bin/burroughs-pad"
fi
if [ "$wasmtime" = yes ]; then
	# The tree's own install, if it runs here: a copied tree's .oracle is the copying machine's platform,
	# and a binary for another platform fails to execute, so it is never mistaken for this host's.
	wt=$root/.oracle/wasmtime-49.0.3/wasmtime
	if ! "$wt" --version 2>/dev/null | grep -q '^wasmtime 49\.0\.3 '; then
		archive=${XBENCH_WASMTIME_ARCHIVE:-$root/internal/spec/xbench/testdata/wasmtime-v49.0.3-$(uname -m)-linux.tar.xz}
		if [ -f "$archive" ]; then
			ORACLE_ARCHIVE=$archive ORACLE_DIR=$out/oracle "$root/scripts/oracle-fetch.sh"
		else
			ORACLE_DIR=$out/oracle "$root/scripts/oracle-fetch.sh"
		fi
		wt=$out/oracle/wasmtime-49.0.3/wasmtime
	fi
	echo "xbench: $("$wt" --version) at $wt"
	set -- "$@" -arm "wasmtime=wasmtime:$wt"
fi
# Each arm is two words, -arm and its value.
if [ -z "$rounds" ]; then
	arms=$(($# / 2))
	rounds=$(((12 + arms - 1) / arms * arms))
fi

(cd "$root" && go build -o "$out/bin/xbench" ./internal/spec/xbench) || die "the harness did not build"
(cd "$root/tools" && go build -o "$out/bin/benchstat" golang.org/x/perf/cmd/benchstat) || die "benchstat did not build"
# The notebook tool, from the install's own vendored dependencies, so it builds with no network, and with no
# version-control stamp from the repository the install sits in.
(cd "$nbdir/src" && GOTOOLCHAIN=$nbgo GOWORK=off GOFLAGS=-mod=vendor GIT_CEILING_DIRECTORIES=$nbdir \
	go build -trimpath -buildvcs=false -o "$out/bin/notebook" ./cmd/notebook) ||
	die "the notebook tool did not build from the go-notebook install"
xb=$out/bin/xbench
"$xb" build -game "$game" -out "$out" -notebook "$nbdir/src" -notebook-tool "$out/bin/notebook" -notebook-go "$nbgo"
cat "$out/manifest.tsv"
if [ -n "$only" ]; then
	"$xb" check -game "$game" -out "$out" -only "$only" -v "$@"
else
	"$xb" check -game "$game" -out "$out" "$@"
fi
# Set R's arms are Set P's `burroughs` and `tier`, built from REV, and its members the copied tree's.
run_setr() {
	sub=$1
	shift
	"$xb" setr "$sub" -interp "$out/bin/burroughs" -tier "$tier" -forkp3 "$root/internal/component/testdata/forkp3" \
		-stdin "$root/internal/component/testdata/p3cat.stdin" -out "$out/setr" "$@"
}
[ -z "$setr" ] || run_setr check -v
[ "$mode" = run ] || exit 0

# Contention, per group, at the rounds' start and end. labprov's count is the submitter's, at queueing; these
# are the runner's, over the run itself, and per group because `measured` excludes only `measured`: a long
# `build` task on the same box is the contamination this exists to show. Never fatal.
running() {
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
"$xb" run -game "$game" -out "$out" -rounds "$rounds" -prov "$out/prov.txt" "$@"
echo "xbench: running at the rounds' end, per group (this task included): $(running)"
cat "$out/prov.txt" "$out/arms.tsv"

# One benchstat per comparison ADR 0196 reads, each over two files so its rows carry a p-value: the
# interpreter against wazero (Y's subject, and the gap B3 posts), against wasmtime (context), and against
# its own pad (the floor F every ratio is read beside).
cd "$out"
for f in wazero burroughs tier pad wasmtime tier-pad tier-nonan tier-nopoll tier-nodepth tier-none; do
	[ -f "$f.bench" ] || continue
	echo
	echo "xbench: ---- $f.bench ----"
	cat "$f.bench"
done
# Run from $out with bare names, so benchstat's columns are the arms' names.
# Under --ablate there is no interpreter arm, so the pairs are ADR 0209's: each arm against the tier, and the
# tier and tier-none against wazero.
pairs="wazero:burroughs burroughs:pad wasmtime:burroughs wazero:tier burroughs:tier"
[ -z "$ablate" ] ||
	pairs="tier:tier-pad tier:tier-nonan tier:tier-nopoll tier:tier-nodepth tier:tier-none wazero:tier wazero:tier-none"
for pair in $pairs; do
	a=${pair%:*}
	b=${pair#*:}
	[ -f "$a.bench" ] && [ -f "$b.bench" ] || continue
	echo
	echo "xbench: benchstat $a.bench $b.bench"
	"$out/bin/benchstat" "$a.bench" "$b.bench"
done
if [ -n "$setr" ]; then
	# Set R's rounds, after Set P's, with the same provenance block. setr run checks again before its first round.
	echo
	echo "xbench: Set R (ADR 0196, Amendment 3)"
	run_setr run -prov "$out/prov.txt"
	echo "xbench: running at Set R's end, per group (this task included): $(running)"
	cat "$out/setr/arms.tsv"
	for f in interp tier; do
		echo
		echo "xbench: ---- setr/$f.bench ----"
		cat "$out/setr/$f.bench"
	done
	echo
	echo "xbench: benchstat setr/interp.bench setr/tier.bench"
	(cd "$out/setr" && "$out/bin/benchstat" interp.bench tier.bench)
fi
if [ -n "$ablate" ]; then
	# The per-exit cost, from the copied tree's tests, in the same task as the arms it prices.
	echo
	echo "xbench: BenchmarkTierExit, the per-exit cost ADR 0209 prices the exit counts at"
	(cd "$root" && go test -run '^$' -bench '^BenchmarkTierExit$' -count 10 -tags burroughs_compiler ./internal/interp/) \
		>"$out/exit.bench" || die "BenchmarkTierExit failed"
	cat "$out/exit.bench"
	"$out/bin/benchstat" "$out/exit.bench"
fi
echo
echo "xbench: done; $rounds rounds, results in $out"
