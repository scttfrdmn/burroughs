#!/usr/bin/env bash
# Rebuild servepark.wasm from servepark.wat (#1429 E3, ADR 0148's row 5 fixture).
#
# **Run deliberately and out of CI.** The committed servepark.wasm IS the artefact; this script exists so it can be
# regenerated when a tool moves, not so anything on the test path invokes wasm-tools (p3serve/build.sh's shape).
#
# The core module is hand-written WAT, componentized over wit/world.wit with the WASI 0.3.0 WIT the rustup nightly's
# std vendors (library/vendor/wasip3-0.8.0+wasi-0.3.0/wit/deps), staged in a scratch copy and not committed, as
# p3serve's is. The build is deterministic: two builds are byte-identical.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
: "${NIGHTLY:=$HOME/.rustup/toolchains/nightly-aarch64-apple-darwin}"
: "${WASM_TOOLS:=wasm-tools}"
WIT_DEPS="$NIGHTLY/lib/rustlib/src/rust/library/vendor/wasip3-0.8.0+wasi-0.3.0/wit/deps"
[ -d "$WIT_DEPS" ] || { echo "build.sh: no pinned WIT at $WIT_DEPS" >&2; exit 2; }

: "${EXPECT_WASM_TOOLS:=wasm-tools 1.258.0}"
got=$("$WASM_TOOLS" --version | awk 'NR == 1 {print $1, $2}')
[ "$got" = "$EXPECT_WASM_TOOLS" ] || {
	echo "build.sh: $WASM_TOOLS is '$got', and the committed artefact was built with '$EXPECT_WASM_TOOLS'." >&2
	exit 2
}

scratch_root=${TMPDIR:-/tmp}
[ -d "$HOME/.xtmp" ] && scratch_root="$HOME/.xtmp"
work=$(mktemp -d "$scratch_root/servepark-build.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/wit/deps"
cp "$here/wit/world.wit" "$work/wit/"
for f in random clocks cli filesystem sockets http; do cp "$WIT_DEPS/$f.wit" "$work/wit/deps/"; done

# The output is deleted before the build, so a failed build cannot leave the old artefact to be read.
rm -f "$here/servepark.wasm"
"$WASM_TOOLS" parse "$here/servepark.wat" -o "$work/servepark.core.wasm"
"$WASM_TOOLS" component embed "$work/wit" -w service "$work/servepark.core.wasm" -o "$work/servepark.embed.wasm"
"$WASM_TOOLS" component new "$work/servepark.embed.wasm" -o "$here/servepark.wasm"
"$WASM_TOOLS" validate --features all "$here/servepark.wasm"
shasum -a 256 "$here/servepark.wasm"
wc -c <"$here/servepark.wasm"
