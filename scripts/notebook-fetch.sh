#!/bin/sh
# notebook-fetch.sh — install the go-notebook source ADR 0196's Set P builds its notebook from, verified by
# the module checksum database and by the sum committed here, with its build clock pinned.
#
# ADR 0196's item 3, joined before B3 by its amendment 2, runs go-notebook's `turing` on every arm. go-notebook is
# upstream material, so it is fetched at run time and never committed, by CLAUDE.md's rule:
#   - the module comes from the Go module proxy at `$version` below, which `go mod download` checks against
#     sum.golang.org, and its `h1:` sum is checked again against `$sum`, committed here;
#   - its origin commit is checked against `$commit`;
#   - its dependencies are vendored into the copy, so a host with no network (janus cannot resolve
#     proxy.golang.org, #1423) builds it from the copied tree, needing only the Go toolchain `$go` in its cache;
#   - the install is a rename of a fully prepared directory, so a refused or failed run leaves any previous
#     install as it was.
#
# **One line of the copy is changed, and the change is checked.** go-notebook v0.5.2 writes its build time into
# every notebook it builds (`internal/gen/provenance.go`, `var timeNow = time.Now`), so two builds of one
# notebook differ, and ADR 0196 builds every module twice and refuses a pair that differs. The package indirects
# the clock "so a test can pin the build time", and this pins it to the Unix epoch. A notebook's `builtAt` then
# reads 1970-01-01T00:00:00Z on every arm. Nothing else in the copy is touched, and the fetch is refused if the
# line is not there to change.
#
# The install root is internal/spec/xbench/testdata/notebook (gitignored), under `testdata` for game-fetch.sh's
# reason: the go tool's `./...` and every tree walk in internal/testenv skip a testdata directory, so go-notebook's
# sources and its markdown are never read as this repository's own.
#
# **Moving the pin is its own slice:** a new version, sum and commit, in the same change, and the reference set's
# figures are re-taken on it.
#
# Overrides, for a witness and nothing else:
#   NOTEBOOK_DIR   the install root (default: <repo>/internal/spec/xbench/testdata/notebook)
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)
module=github.com/scttfrdmn/go-notebook
version=v0.5.2
sum=h1:+kp03qUvpRfww2zE0cGlt/V/6xb/Hi8Qi3MhRTSHBaI=
commit=99533416089828e8f12bf33eaf53ddf79f5ac49e
go=go1.27.3
dest=${NOTEBOOK_DIR:-$root/internal/spec/xbench/testdata/notebook}

die() {
	echo "notebook-fetch: $*" >&2
	exit 1
}

tmp=$(mktemp -d "${TMPDIR:-/tmp}/notebook-fetch.XXXXXX")
trap 'chmod -R u+w "$tmp" 2>/dev/null; rm -rf "$tmp"' EXIT

# Outside any module, so the download is not resolved against this repository's go.mod.
(cd "$tmp" && GOTOOLCHAIN=$go GOWORK=off GOFLAGS='' go mod download -json "$module@$version") >"$tmp/dl.json" ||
	die "go mod download $module@$version failed; on a host with no network, fetch it in the tree that is copied"
field() { sed -n "s/^[[:space:]]*\"$1\": \"\\(.*\\)\",*\$/\\1/p" "$tmp/dl.json" | head -1; }
dir=$(field Dir)
got=$(field Sum)
origin=$(field Hash)
[ "$got" = "$sum" ] || die "$module@$version has sum $got, and the committed sum is $sum. Nothing was installed."
[ "$origin" = "$commit" ] || die "$module@$version is commit $origin, and the committed pin is $commit. Nothing was installed."
[ -f "$dir/go.mod" ] || die "the download names $dir, which holds no go.mod"

new=$dest.new
rm -rf "$new"
mkdir -p "$new"
cp -R "$dir" "$new/src"
chmod -R u+w "$new/src"

prov=$new/src/internal/gen/provenance.go
old='var timeNow = time.Now'
pinned='var timeNow = func() time.Time { return time.Unix(0, 0) }'
[ "$(grep -cx "$old" "$prov")" = 1 ] || die "$prov does not hold exactly one line '$old' to pin. Nothing was installed."
sed "s/^var timeNow = time.Now\$/$pinned/" "$prov" >"$prov.new"
mv "$prov.new" "$prov"
[ "$(grep -cx "$pinned" "$prov")" = 1 ] && [ "$(grep -cx "$old" "$prov")" = 0 ] ||
	die "the build clock in $prov was not pinned. Nothing was installed."

(cd "$new/src" && GOTOOLCHAIN=$go GOWORK=off GOFLAGS='' go mod vendor) || die "go mod vendor failed in the copy"
printf 'module %s\nversion %s\nsum %s\ncommit %s\ngo %s\n' "$module" "$version" "$sum" "$commit" "$go" >"$new/PIN"
rm -rf "$dest"
mv "$new" "$dest"
echo "notebook-fetch: installed $module@$version at $dest (commit $commit, vendored, build clock pinned)"
