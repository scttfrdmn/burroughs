#!/bin/sh
# game-fetch.sh — install the Benchmarks Game programs ADR 0196's Set P names, verified by SHA-256.
#
# ADR 0196 (B1 of the v0.25.0 plan, #1848) runs seven of the Computer Language Benchmarks Game's Go programs
# on every arm. They are upstream material, so they are fetched at run time and never committed, by
# CLAUDE.md's rule, and the fetch is pinned the way scripts/oracle-fetch.sh pins wasmtime:
#   - every file comes from one commit of the Game's own repository (`$commit` below), by its raw URL;
#   - every file is checked against the SHA-256 committed beside this script (`game-programs.sha256`);
#   - only the seven programs ADR 0196 chose are unpacked from the source archive, each the Game's
#     single-threaded Go program for its benchmark (no `go` statement in any of them, read 2026-12-22);
#   - the install is a rename of a fully verified directory, so a refused or failed run leaves any previous
#     install as it was.
#
# The install root is internal/spec/xbench/testdata/game (gitignored). It is under `testdata` on purpose:
# the go tool's `./...` and every tree walk in internal/testenv skip a testdata directory, so the Game's Go
# sources and its licence are never read as this repository's own. The licence is installed as LICENSE,
# not LICENSE.md, for oracle-fetch.sh's reason: an upstream markdown file in the tree is read by
# TestMarkdownLinksResolve as this repository's.
#
# **A mismatch is refused, and nothing is installed.** Moving the pin is its own slice: a new commit and
# new sums, in the same change, and the reference set's figures are re-taken on it.
#
# Overrides, for a witness and nothing else:
#   GAME_SRC   a local directory holding the ten files, to verify instead of downloading
#   GAME_DIR   the install root (default: <repo>/internal/spec/xbench/testdata/game)
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)
commit=40296663ed350d5fe4a6ab5e367bab61cb77c219
sums=$root/scripts/game-programs.sha256
dest=${GAME_DIR:-$root/internal/spec/xbench/testdata/game}
base=https://salsa.debian.org/benchmarksgame-team/benchmarksgame/-/raw/$commit

die() {
	echo "game-fetch: $*" >&2
	exit 1
}

if command -v sha256sum >/dev/null 2>&1; then
	sha256() { sha256sum "$1" | awk '{ print $1 }'; }
elif command -v shasum >/dev/null 2>&1; then
	sha256() { shasum -a 256 "$1" | awk '{ print $1 }'; }
else
	die "neither sha256sum nor shasum is installed, so the files cannot be verified"
fi
command -v unzip >/dev/null 2>&1 || die "unzip is not installed, so the source archive cannot be unpacked"

tmp=$(mktemp -d "${TMPDIR:-/tmp}/game-fetch.XXXXXX")
trap 'rm -rf "$tmp"' EXIT

# Each sums row is `<sha256>  <name>`; the archive lives under public/download, the licence at the root.
while read -r want name; do
	[ -n "$name" ] || continue
	if [ -n "${GAME_SRC:-}" ]; then
		cp "$GAME_SRC/$name" "$tmp/$name" || die "GAME_SRC has no $name"
	else
		case $name in
		LICENSE.md) url=$base/LICENSE.md ;;
		*) url=$base/public/download/$name ;;
		esac
		curl -fsSL -o "$tmp/$name" "$url" || die "download failed: $url"
	fi
	got=$(sha256 "$tmp/$name")
	[ "$got" = "$want" ] || die "checksum mismatch for $name: got $got, the committed sum is $want. Nothing was installed."
done <"$sums"

new=$dest.new
rm -rf "$new"
mkdir -p "$new/src"
for p in binarytrees/binarytrees.go-6.go fannkuchredux/fannkuchredux.go-8.go fasta/fasta.go-8.go \
	knucleotide/knucleotide.go-8.go mandelbrot/mandelbrot.go-8.go nbody/nbody.go-8.go \
	spectralnorm/spectralnorm.go-8.go; do
	unzip -q -j "$tmp/benchmarksgame-sourcecode.zip" "$p" -d "$new/src/${p%%/*}" ||
		die "the archive has no $p"
	mv "$new/src/${p%%/*}/${p##*/}" "$new/src/${p%%/*}/main.go"
done
# A module of their own, so a build of them never resolves against this repository's go.mod (the tree's
# module would otherwise enclose them) and records nothing of it in the binary's build info.
printf 'module benchmarksgame\n\ngo 1.26\n' >"$new/src/go.mod"
for f in "$tmp"/*-output.txt "$tmp"/knucleotide-input.txt; do
	cp "$f" "$new/"
done
cp "$tmp/LICENSE.md" "$new/LICENSE"
printf 'commit %s\n' "$commit" >"$new/PIN"
rm -rf "$dest"
mv "$new" "$dest"
echo "game-fetch: installed 7 programs at $dest (commit $commit)"
