#!/bin/sh
# abtoolchain.sh — which toolchain built each arm of an A/B, and whether the comparison may run on it (#1468).
#
# scripts/ab.sh calls it. It is a script of its own so that a witness can drive the check with two fake `go`
# commands rather than two real builds (internal/testenv/abtoolchain_test.go).
#
# **The defect it answers.** The janus A/Bs ran on janus's installed go1.27.0, not on go.mod's `toolchain`
# line, and no task recorded which. Three facts made that silent:
#
#   - under the default GOTOOLCHAIN=auto, an installed toolchain newer than the pin satisfies the `toolchain`
#     line, so the go command never switches;
#   - the Makefile's `export GOTOOLCHAIN` reaches only commands run on the machine that ran `make`;
#   - pueue captures the lab host's own environment, so nothing the submitter exports reaches the task.
#
# Base and head still shared one toolchain, so each comparison was valid. It was not the toolchain an embedder
# builds Burroughs with, and the record did not say so.
#
#   abtoolchain.sh record <arm> <tree> <file>
#       Runs `go version` in <tree>, under the environment that arm's `go test -c` inherits. That asks the go
#       command the question the build's own toolchain selection answers. Appends one tab-separated line to
#       <file>: the arm, the version, the pin <tree>'s go.mod names (`none` without a `toolchain` line),
#       GOTOOLCHAIN as exported, and the `go version` line verbatim.
#
#   abtoolchain.sh judge <file> [--toolchain-skew] [--off-pin <reason>]
#       Refuses, at exit 1, a comparison whose arms were built by different toolchains, unless --toolchain-skew
#       is given. Refuses one with an arm built by a toolchain other than its own go.mod's pin, unless --off-pin
#       names a reason. A licence that is used is written into <file> and printed, the reason included.
#
#   abtoolchain.sh logline <arm> <file>
#       Prints the line ab.sh writes into that arm's log. Its form is explained at the function.
#
# Arms can differ honestly. v0.15.0's go.mod pins go1.26.9 and later ones go1.26.11, so under
# GOTOOLCHAIN=go1.26.0+auto each arm builds on its own pin, and the two toolchains differ. Under the exact
# GOTOOLCHAIN that `make ab` and the lab command set, both arms build on head's pin and the older base is off
# its own. Both are runs someone may mean to make, so both have a licence. Neither is a default, because
# either one makes part of a measured difference the compiler's.
set -u

die() { printf 'ab.sh: %s\n' "$1" >&2; exit 1; }

# The pin is read the way the Makefile reads it (`GO_TOOLCHAIN`), so this script holds no second definition
# of where the version is written.
pin_of() {
	_p=$(awk '/^toolchain /{print $2; exit}' "$1/go.mod" 2>/dev/null)
	printf '%s\n' "${_p:-none}"
}

record() {
	[ $# -eq 3 ] || die "internal: usage is abtoolchain.sh record <arm> <tree> <file>"
	_arm=$1 _tree=$2 _file=$3
	# stderr is merged so that a failure can be quoted whole. Only the `go version` line is parsed below, so a
	# `go: downloading go1.26.11 (linux/amd64)` line on first use cannot be read as the version.
	_out=$(cd "$_tree" && go version 2>&1) || die "arm $_arm: 'go version' failed in $_tree, so the toolchain that would build this arm cannot be selected on this host:
$_out
GOTOOLCHAIN is '${GOTOOLCHAIN:-<unset>}'. An exact version on a host with no network must be installed there first:
see docs/laws/operations.md, \"Lab runs use the pinned toolchain\". This is a mechanism failure, not a slow arm."
	# Counted, not first-matched: exactly one `go version` line is what makes the field below the version.
	_line=$(printf '%s\n' "$_out" | grep '^go version ')
	_n=$(printf '%s' "$_line" | grep -c . || true)
	[ "$_n" = "1" ] || die "arm $_arm: 'go version' in $_tree printed $_n 'go version' lines, where one was expected:
$_out"
	# `go version go1.26.11 linux/amd64`, or `go version devel go1.28-abcdef <date> linux/amd64`.
	_ver=$(printf '%s\n' "$_line" | awk '$3 ~ /^go[0-9]/ { print $3; exit } $3 == "devel" && $4 ~ /^go[0-9]/ { print $4; exit }')
	[ -n "$_ver" ] || die "arm $_arm: no toolchain version in '$_line'. This is a failure to read the go command's
output, not a finding about the arm."
	printf '%s\t%s\t%s\t%s\t%s\n' "$_arm" "$_ver" "$(pin_of "$_tree")" "${GOTOOLCHAIN:-<unset>}" "$_line" >>"$_file" ||
		die "cannot write $_file"
}

# arms <file> prints the arm records, without the comment lines ab.sh and the judge write.
arms() { grep -v '^#' "$1"; }

judge() {
	[ $# -ge 1 ] || die "internal: usage is abtoolchain.sh judge <file> [--toolchain-skew] [--off-pin <reason>]"
	_file=$1
	shift
	_skew=0 _offpin=0 _reason=""
	while [ $# -gt 0 ]; do
		case "$1" in
		--toolchain-skew) _skew=1; shift ;;
		--off-pin)
			[ $# -ge 2 ] && [ -n "$2" ] || die "--off-pin needs a reason. It is printed into the record beside the arms it licenses."
			_offpin=1 _reason=$2
			shift 2
			;;
		*) die "internal: judge does not take '$1'" ;;
		esac
	done
	_n=$(arms "$_file" | grep -c . || true)
	[ "${_n:-0}" -ge 2 ] || die "internal: $_n arm(s) recorded in $_file. A comparison has at least two, so there was nothing to judge."
	_summary=$(arms "$_file" | awk -F'\t' '{ printf "%s%s %s", sep, $1, $2; sep = ", " }')
	# awk, not `sort -u`: the witness also runs on the Windows runner, where a `sort` on PATH may be Windows' own.
	_nvers=$(arms "$_file" | awk -F'\t' '!seen[$2]++ { n++ } END { print n + 0 }')

	if [ "$_nvers" -gt 1 ]; then
		[ "$_skew" -eq 1 ] || die "the arms were built by different toolchains ($_summary).

A difference between these arms is partly the compiler's, so the board cannot say how much of it is the
code's. Build both arms on one toolchain and re-run. If two toolchains are the comparison you mean, pass
--toolchain-skew and it is recorded. No round was started."
		note "$_file" "toolchain skew, licensed by --toolchain-skew: $_summary"
	elif [ "$_skew" -eq 1 ]; then
		note "$_file" "--toolchain-skew was given, and every arm was built by one toolchain, so the licence is unused"
	fi

	_off=$(arms "$_file" | awk -F'\t' '$2 != $3 { printf "%s%s built by %s, its go.mod pins %s", sep, $1, $2, $3; sep = "; " }')
	if [ -n "$_off" ]; then
		[ "$_offpin" -eq 1 ] || die "an arm was not built by the toolchain its own go.mod pins: $_off.

GOTOOLCHAIN is '${GOTOOLCHAIN:-<unset>}'. Under the default 'auto', an installed toolchain newer than the pin
satisfies the toolchain line, which is how the janus A/Bs ran on go1.27.0 (#1468). 'make ab' exports
GOTOOLCHAIN from go.mod, and the lab command sets it. A base older than the pin's last move builds off its own
pin under either of them. If that is the comparison you mean, pass --off-pin \"<reason>\" and it is recorded.
No round was started."
		note "$_file" "off-pin, licensed by --off-pin: $_off. Reason given: $_reason"
	elif [ "$_offpin" -eq 1 ]; then
		note "$_file" "--off-pin was given (\"$_reason\"), and every arm was built by its own go.mod's pin, so the licence is unused"
	fi

	note "$_file" "toolchains: $_summary"
}

# note <file> <text> writes one licence or verdict line into the record and prints it.
note() {
	printf '# %s\n' "$2" >>"$1" || die "cannot write $1"
	printf 'ab.sh: %s\n' "$2"
}

# logline prints `Toolchain go1.26.11 built arm base; its go.mod pins go1.26.11; GOTOOLCHAIN=go1.26.11`.
#
# **It must not be a `key: value` line, because the value differs between arms whenever skew is licensed.**
# benchstat reads `key: value` lines as configuration and splits its table on any key whose value differs
# between the files, which drops the `vs base` column and the p-value without saying so (scripts/labprov's
# header has the measurement). Its parser (golang.org/x/perf/benchfmt, `parseKeyValueLine`) takes a key only
# when the line's first character is lower case. So the line starts with a capital and holds no colon.
#
# Measured, not assumed, with benchstat at tools/go.mod's pin. Two arm logs with these lines reading go1.26.11
# and go1.27.0 kept one table with its `vs base` column and a p-value. The same two logs with
# `toolchain: go1.26.11` and `toolchain: go1.27.0` printed two one-arm tables and no p-value.
logline() {
	[ $# -eq 2 ] || die "internal: usage is abtoolchain.sh logline <arm> <file>"
	arms "$2" | awk -F'\t' -v a="$1" '$1 == a { printf "Toolchain %s built arm %s; its go.mod pins %s; GOTOOLCHAIN=%s\n", $2, $1, $3, $4; found = 1 } END { exit !found }' ||
		die "internal: arm $1 has no toolchain record in $2"
}

[ $# -ge 1 ] || die "internal: usage is abtoolchain.sh record|judge|logline ..."
_cmd=$1
shift
case "$_cmd" in
record) record "$@" ;;
judge) judge "$@" ;;
logline) logline "$@" ;;
*) die "internal: abtoolchain.sh has no '$_cmd' subcommand" ;;
esac
