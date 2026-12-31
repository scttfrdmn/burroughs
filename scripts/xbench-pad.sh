#!/bin/sh
# xbench-pad.sh — build ADR 0196's two Burroughs arms from one commit: the arm under measurement, and its
# pad arm, the same commit with a semantically inert pad that shifts internal/interp's code addresses.
#
# ADR 0196 puts a pad arm on every run so that each run carries its own layout floor (#580: a semantically
# inert diff moved unrelated rows 6–9% on linux/amd64). The method is E1's (#1526):
#   - the pad is a noinline function reached only from a branch that never runs, so nothing executes it;
#   - it is written into a scratch worktree outside this tree, built, and thrown away. **It is never
#     committed**: padding the tree to suit a measurement tunes the code to its judge;
#   - `go tool nm` reads both binaries, and the pad is accepted only if it moves internal/interp's
#     functions off their 64-byte phase. A pad that moves nothing would make the floor read zero and
#     prove nothing, so the script grows the pad until most of the functions move, and refuses if none does.
#
#
# With a fourth argument it also builds the tier arm there: the same commit with -tags burroughs_compiler,
# whose compiler tier is on (ADR 0204, T6). It is built before the pad is written, so it carries none.
#
# With --ablate it builds ADR 0209's arms into <dir> instead, each named burroughs-<arm>:
#   - tier, and the four ablation arms tier-nonan, tier-nopoll, tier-nodepth and tier-none, each the tier arm
#     with its burroughs_ablate_* tags;
#   - tier-exits, the unmeasured exit-count build (burroughs_exitcount);
#   - tier-pad, the tier's own layout floor: the tier arm with the pad written into internal/interp and
#     internal/compile, accepted when it moves most of both packages' functions.
# Every arm but tier-pad is built before the pad is written. An arm whose tag selects no file at the commit is
# refused, since go build ignores a tag nothing reads and the arm would be the tier arm under another name.
#
# Usage: scripts/xbench-pad.sh <rev> <base-out> <pad-out> [<tier-out>]
#        scripts/xbench-pad.sh --ablate <rev> <dir>
set -eu

ablate=
if [ "${1:-}" = --ablate ]; then
	ablate=yes
	shift
fi
rev=$1
if [ -n "$ablate" ]; then
	dir=$2
	base_out=$dir/burroughs-tier
	pad_out=$dir/burroughs-tier-pad
	tier_out=
	# The pad arm's build, and the packages whose functions it must move.
	padtags=burroughs_compiler
	pkgs='burroughs/internal/(interp|compile)[.]'
	what='internal/interp and internal/compile'
else
	base_out=$2
	pad_out=$3
	tier_out=${4:-}
	padtags=
	pkgs='burroughs/internal/interp[.]'
	what=internal/interp
fi
root=$(cd "$(dirname "$0")/.." && pwd)

die() {
	echo "xbench-pad: $*" >&2
	exit 1
}

wt=$(mktemp -d "${TMPDIR:-/tmp}/xbench-pad.XXXXXX")
cleanup() {
	git -C "$root" worktree remove --force "$wt" >/dev/null 2>&1 || rm -rf "$wt"
}
trap cleanup EXIT
rmdir "$wt"
git -C "$root" worktree add --detach --quiet "$wt" "$rev" || die "cannot check out $rev in a scratch worktree"

if [ -n "$ablate" ]; then
	# arm <name> <tags> <file>...: the tier arm with more tags, refused unless they select every file at rev.
	arm() {
		name=$1
		tags=burroughs_compiler,$2
		shift 2
		files=$(cd "$wt" && go list -tags "$tags" -f '{{join .GoFiles " "}}' ./internal/compile) ||
			die "go list -tags $tags ./internal/compile failed at $rev"
		for f in "$@"; do
			echo "$files" | tr ' ' '\n' | grep -qx "$f" ||
				die "-tags $tags selects no internal/compile/$f at $rev, so the $name arm would not remove its seam"
		done
		(cd "$wt" && go build -trimpath -tags "$tags" -o "$dir/burroughs-$name" ./cmd/burroughs) ||
			die "the $name arm did not build"
	}
	(cd "$wt" && go build -trimpath -tags burroughs_compiler -o "$base_out" ./cmd/burroughs) ||
		die "the tier arm did not build"
	arm tier-nonan burroughs_ablate_nan ablate_nan.go
	arm tier-nopoll burroughs_ablate_poll ablate_poll.go
	arm tier-nodepth burroughs_ablate_depth ablate_depth.go
	arm tier-none burroughs_ablate_nan,burroughs_ablate_poll,burroughs_ablate_depth \
		ablate_nan.go ablate_poll.go ablate_depth.go
	arm tier-exits burroughs_exitcount exitcount.go
else
	(cd "$wt" && go build -trimpath -o "$base_out" ./cmd/burroughs) || die "the base arm did not build"
	if [ -n "$tier_out" ]; then
		(cd "$wt" && go build -trimpath -tags burroughs_compiler -o "$tier_out" ./cmd/burroughs) ||
			die "the tier arm did not build"
	fi
fi

# phase prints, for every text symbol of the packages pkgs names, its address mod 64, sorted by name. The
# modulus is the shell's arithmetic, because awk's reading of a "0x…" string as a number is not portable. The
# order is C's, so the file reads the same on every host, and nothing counts on it: xbench-moved.sh pairs by
# name (#1880).
phase() {
	go tool nm -sort address "$1" | awk -v re="$pkgs" '$2 == "T" && $3 ~ re { print $3, $1 }' |
		LC_ALL=C sort | while read -r sym addr; do echo "$sym $((0x$addr % 64))"; done
}

phase "$base_out" >"$wt/base.phase"
total=$(wc -l <"$wt/base.phase" | tr -d ' ')
[ "$total" -gt 0 ] || die "nm found no $what functions in the base arm, so no shift can be read"

# writepad <file> <package> <n>: the pad, n statements long.
writepad() {
	{
		echo '// Code generated by scripts/xbench-pad.sh in a scratch worktree. NEVER COMMITTED (ADR 0196).'
		echo
		echo "package $2"
		echo
		echo 'var xbenchPadNever bool'
		echo
		echo '//go:noinline'
		echo 'func xbenchPad(x uint64) uint64 {'
		i=0
		while [ "$i" -lt "$3" ]; do
			echo "	x = x*0x9e3779b97f4a7c15 + $((i + 1))"
			i=$((i + 1))
		done
		echo '	return x'
		echo '}'
		echo
		echo 'func init() {'
		echo '	if xbenchPadNever {'
		echo '		xbenchPadNever = xbenchPad(1) == 0'
		echo '	}'
		echo '}'
	} >"$1"
}

n=1
while [ "$n" -le 16 ]; do
	writepad "$wt/internal/interp/aa_xbenchpad.go" interp "$n"
	[ -z "$ablate" ] || writepad "$wt/internal/compile/aa_xbenchpad.go" compile "$n"
	(cd "$wt" && go build -trimpath ${padtags:+-tags "$padtags"} -o "$pad_out" ./cmd/burroughs) ||
		die "the pad arm did not build"
	phase "$pad_out" | grep -v xbenchPad >"$wt/pad.phase" || true
	moved=$("$root/scripts/xbench-moved.sh" "$wt/base.phase" "$wt/pad.phase")
	if [ $((moved * 2)) -gt "$total" ]; then
		echo "xbench-pad: pad of $n statement(s) moves $moved of $total $what functions off their 64-byte phase"
		exit 0
	fi
	n=$((n + 1))
done
die "no pad up to 16 statements moved more than half of $what's $total functions; the floor would read nothing"
