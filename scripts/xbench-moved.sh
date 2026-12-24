#!/bin/sh
# xbench-moved.sh — how many functions a pad moved off their 64-byte phase, for scripts/xbench-pad.sh (#1880).
#
# It is a script of its own so that a witness can drive it with two phase files rather than two real builds
# (internal/testenv/xbenchmoved_test.go).
#
# **The defect it answers.** xbench-pad.sh counted with `join`, which pairs lines only if both files are sorted
# in the order it compares by. `phase` sorted whole lines with `sort`, and `join` compared field 1, and under
# janus's UTF-8 locale those orders disagree on names such as `interp.init` and `interp.(*Instance)…`. join
# warned *"is not sorted"* and missed pairs, so B3's run (janus task 398) reported 492 of 496 moved, a count
# that can only be low. **The count no longer depends on any order:** awk reads the base file into a table by
# name and compares each pad line against it, so a missed pair cannot happen, whatever the locale.
#
# Usage: scripts/xbench-moved.sh <base.phase> <pad.phase>
#   Each line of both files is "<symbol> <address mod 64>". Prints the number of symbols in both files whose
#   phase differs. A symbol in only one of them is not counted, as join did not count it.
set -eu

[ $# -eq 2 ] || {
	echo "usage: xbench-moved.sh <base.phase> <pad.phase>" >&2
	exit 2
}
awk 'NR == FNR { base[$1] = $2; next } ($1 in base) && base[$1] != $2 { n++ } END { print n + 0 }' "$1" "$2"
