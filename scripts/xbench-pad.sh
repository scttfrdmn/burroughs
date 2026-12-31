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
# **The pad must be able to grow, and under --ablate each package's must grow on its own** (A2 of #1933,
# #1944). janus task 431 refused the tier's pad arm at b478aafd, because two defects let no size move
# internal/interp:
#   - each statement was `x = x*c + i`, and the compiler folds a chain of those into one multiply-add. From two
#     statements on the pad was 29 bytes on linux/amd64, whatever its count, so "grows" grew nothing. Each
#     statement now ends in a rotate, which no multiply folds across, and the pad grows by about 12 bytes a
#     statement;
#   - one size was written into both packages. On amd64 a function is 32-byte aligned, and internal/compile is
#     laid out before internal/interp. So a pad that moves internal/compile by 32 bytes moves internal/interp
#     by 64, which is its old phase: 3 of its 511 functions moved, at every size. The two sizes are now
#     searched separately, and the pair is accepted when it moves most of each package's functions.
#
#
# With a fourth argument it also builds the tier arm there: the same commit with -tags burroughs_compiler,
# whose compiler tier is on (ADR 0204, T6). It is built before the pad is written, so it carries none.
#
# With --ablate it builds ADR 0209's arms into <dir> instead, each named burroughs-<arm>:
#   - tier, and the four ablation arms tier-nonan, tier-nopoll, tier-nodepth and tier-none, each the tier arm
#     with its burroughs_ablate_* tags;
#   - tier-exits, the unmeasured exit-count build (burroughs_exitcount);
#   - tier-pad, the tier's own layout floor: the tier arm with a pad written into internal/interp and another
#     into internal/compile, each sized on its own, accepted when they move most of each package's functions.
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
	# The pad arm's build, the packages whose functions it must move, and the sizes searched for each pad: up to
	# 8 statements in each package, so at most 64 builds.
	padtags=burroughs_compiler
	pkgs='burroughs/internal/(interp|compile)[.]'
	what='internal/interp and internal/compile'
	padpkgs='compile interp'
	csizes='1 2 3 4 5 6 7 8'
	isizes='1 2 3 4 5 6 7 8'
else
	base_out=$2
	pad_out=$3
	tier_out=${4:-}
	padtags=
	pkgs='burroughs/internal/interp[.]'
	what=internal/interp
	padpkgs=interp
	csizes=0
	isizes='1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16'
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
for p in $padpkgs; do
	grep "burroughs/internal/${p}[.]" "$wt/base.phase" >"$wt/base.$p" ||
		die "nm found no internal/$p functions in the base arm, so no shift can be read"
done

# accepted <pad.phase>: whether the pad arm moves more than half of each padded package's functions off their
# 64-byte phase. Either way it leaves the counts in $counts.
accepted() {
	ok=yes
	counts=
	for p in $padpkgs; do
		grep "burroughs/internal/${p}[.]" "$1" >"$wt/pad.$p" || true
		t=$(wc -l <"$wt/base.$p" | tr -d ' ')
		m=$("$root/scripts/xbench-moved.sh" "$wt/base.$p" "$wt/pad.$p")
		counts="$counts${counts:+, }$m of internal/$p's $t"
		[ $((m * 2)) -gt "$t" ] || ok=
	done
	[ -n "$ok" ]
}

# writepad <file> <package> <n>: the pad, n statements long. Each statement ends in a rotate so that the chain
# cannot fold into one multiply-add (see the header).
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
			echo '	x = x<<13 | x>>51'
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

# The search: internal/compile's pad size outside (0 when only internal/interp is padded), internal/interp's
# inside, and the first pair that moves most of each package is the arm.
for nc in $csizes; do
	[ "$nc" -eq 0 ] || writepad "$wt/internal/compile/aa_xbenchpad.go" compile "$nc"
	for ni in $isizes; do
		writepad "$wt/internal/interp/aa_xbenchpad.go" interp "$ni"
		(cd "$wt" && go build -trimpath ${padtags:+-tags "$padtags"} -o "$pad_out" ./cmd/burroughs) ||
			die "the pad arm did not build"
		phase "$pad_out" | grep -v xbenchPad >"$wt/pad.phase" || true
		if accepted "$wt/pad.phase"; then
			if [ "$nc" -eq 0 ]; then
				echo "xbench-pad: pad of $ni statement(s) moves $counts functions off their 64-byte phase"
			else
				echo "xbench-pad: pads of $nc statement(s) in internal/compile and $ni in internal/interp move $counts functions off their 64-byte phase"
			fi
			exit 0
		fi
	done
done
die "no pad searched moved more than half of each of $what's functions (last: $counts); the floor would read nothing"
