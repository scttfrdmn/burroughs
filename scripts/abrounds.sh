#!/bin/sh
# abrounds.sh — the per-round table of an A/B, keyed by benchmark name and round (#1534).
#
# scripts/ab.sh calls it after benchstat. It is a script of its own so that a witness can drive it over fake arm
# logs rather than a real run (internal/testenv/abrounds_test.go).
#
# **The defect it answers.** ab.sh's table took an arm's r-th `Benchmark` line to be round r. That holds only
# for a package that writes one row per round. A round runs the arm once at `-count=1`, and every benchmark the
# `--bench` filter matches writes its row in that run, so a package with eight sub-benchmarks writes eight lines
# per round: lines 1–8 are round 1's eight rows, and the table called them rounds 1–8 of one row. F0's
# `internal/interp/callbench` writes eight, and F1–F4's A/Bs read it. benchstat's table was never affected,
# because benchstat groups by name.
#
# **The repair.** Within one arm's log, the k-th line naming a benchmark is that benchmark's round k, because
# each round appends one run per arm and each run writes each matched row once. So the table is one block per
# benchmark name, in the order names first appear, with one line per round.
#
# **A row that cannot be given a round is refused, not guessed.** If an arm wrote a name some number of times
# other than the round count (a benchmark that skipped in some rounds, or a name only one arm has), the k-th
# occurrence is no longer round k, and the table would mislabel again in a new way. The script names the arm,
# the benchmark and the count, and exits 2 without printing a table. benchstat's table does not depend on it.
#
# usage: abrounds.sh <rounds> <loads-file> <arm>=<log> [<arm>=<log>...]
#   <loads-file> holds one line per round, the 1-minute load that round started at.
set -u

die() { printf 'abrounds.sh: %s\n' "$1" >&2; exit 2; }

[ "$#" -ge 3 ] || die "usage: abrounds.sh <rounds> <loads-file> <arm>=<log> [<arm>=<log>...]"
rounds="$1"
loads="$2"
shift 2
case "$rounds" in ''|*[!0-9]*) die "the round count must be a positive integer, got '$rounds'" ;; esac
[ "$rounds" -ge 1 ] || die "the round count must be a positive integer, got '$rounds'"
[ -s "$loads" ] || die "the loads file $loads is missing or empty"

# The arm names go to awk as one variable and the logs as its files. A `name=path` operand would be read by awk
# as an assignment, not a file, and a log path may hold a space (the scratch volume's does).
names=""
for pair in "$@"; do
	case "$pair" in
	?*=?*) ;;
	*) die "an arm is given as <arm>=<log>, got '$pair'" ;;
	esac
	arm="${pair%%=*}"
	log="${pair#*=}"
	case "$arm" in *[!A-Za-z0-9_-]*) die "an arm name is letters, digits, '-' and '_', got '$arm'" ;; esac
	[ -s "$log" ] || die "arm $arm's log $log is missing or empty"
	names="$names $arm"
done
for pair in "$@"; do
	set -- "$@" "${pair#*=}"
	shift
done

# awk's file index advances on each new FILENAME, which an empty file would never show. Every file was checked
# non-empty above, so the index is the file's position: 1 is the loads file, and 1+a is arm a's log.
awk -v rounds="$rounds" -v names="$names" '
BEGIN { na = split(names, arm, " ") }
FILENAME != prev { f++; prev = FILENAME }
f == 1 { nl++; load[nl] = $1; next }
/^Benchmark/ {
	a = f - 1
	name = $1
	ns = ""
	for (i = 2; i < NF; i++) if ($(i + 1) == "ns/op") ns = $i
	if (!(name in seen)) { seen[name] = 1; order[++nn] = name }
	k = ++count[a, name]
	val[a, name, k] = ns
}
END {
	err = "cat 1>&2"
	if (nl != rounds) {
		printf "abrounds.sh: the loads file has %d line(s) for %d round(s), so a round has no load\n", nl, rounds | err
		exit 2
	}
	if (nn == 0) {
		print "abrounds.sh: no arm log holds a Benchmark line, so there is no row to give a round" | err
		exit 2
	}
	for (j = 1; j <= nn; j++)
		for (a = 1; a <= na; a++)
			if (count[a, order[j]] + 0 != rounds) {
				printf "abrounds.sh: arm %s wrote %d %s row(s) over %d round(s), so its rows cannot be given rounds\n", arm[a], count[a, order[j]] + 0, order[j], rounds | err
				bad = 1
			}
	if (bad) exit 2
	for (j = 1; j <= nn; j++) {
		if (j > 1) print ""
		print order[j]
		printf "round\tload"
		for (a = 1; a <= na; a++) printf "\t%s", arm[a]
		printf "\n"
		for (r = 1; r <= rounds; r++) {
			printf "%d\t%s", r, load[r]
			for (a = 1; a <= na; a++) printf "\t%s", val[a, order[j], r]
			printf "\n"
		}
	}
}
' "$loads" "$@"
