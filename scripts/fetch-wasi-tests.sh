#!/usr/bin/env sh
# Vendor the upstream WASI 0.3 test suite: WebAssembly/wasi-testsuite's wasm32-wasip3 tests, the
# oracle for the WASI 0.3 interfaces a component is served (ADR 0169, contract §9 G-1).
# Gitignored; never committed.
#
# Pinned by SHA, for fetch-spec-tests.sh's reason (#42): *a count is a claim about a corpus, and
# an unpinned corpus has no identity*. The pin is a commit on upstream's `prod/testsuite-base`
# branch, the branch that carries the tests as prebuilt `.wasm` beside their JSON specs, so
# nothing here builds a guest. Upstream additions arrive only when `rev` is bumped, as a
# reviewable diff with a changelog line.
#
# `rev=` and `files=` are spelled in fetch-spec-tests.sh's shape so the same readers
# (`gen.PinnedRev`, the testenv controls) read them with no second parser.
#
# # Only the wasip3 directory is fetched
#
# A partial clone (`--filter=blob:none`) with a sparse checkout of the one directory the lane
# reads: upstream's tree also holds the wasip1 suites, the C and AssemblyScript sources and its
# build system, none of which this lane asks anything of. The directory is the population the
# lane's board is over, so fetching only it keeps the population and the fetch the same thing.
set -e

repo="https://github.com/WebAssembly/wasi-testsuite"
rev="de056c60895ff589996da758c91200cda41feebe" # 2026-11-20, prod/testsuite-base
files="55"                                     # tests at that rev, by upstream's rule: one per .wasm
dest="testdata/wasi-testsuite"
sub="tests/rust/testsuite/wasm32-wasip3"

if [ -d "$dest/.git" ]; then
  # Before any checkout, and on this path too, for fetch-spec-tests.sh's reason: the corpus is a
  # separate repository and inherits the machine's `core.autocrlf`. See corpus-lf.sh.
  ./scripts/corpus-lf.sh config "$dest"
  if [ "$(git -C "$dest" rev-parse HEAD)" != "$rev" ]; then
    git -C "$dest" fetch -q --depth 1 --filter=blob:none origin "$rev"
    git -C "$dest" checkout -q --detach FETCH_HEAD
  fi
else
  mkdir -p "$dest"
  git -C "$dest" init -q
  # After `init` and before `fetch`/`checkout`, so the first materialisation is already LF.
  ./scripts/corpus-lf.sh config "$dest"
  git -C "$dest" remote add origin "$repo"
  # Before the checkout, so the checkout materialises (and the partial clone downloads) only
  # this directory's blobs.
  git -C "$dest" sparse-checkout set --no-cone "$sub/"
  git -C "$dest" fetch -q --depth 1 --filter=blob:none origin "$rev"
  git -C "$dest" checkout -q --detach FETCH_HEAD
fi

# Assert what was asked for on EVERY path, including the already-at-the-right-rev one:
# fetch-spec-ref.sh's grave, inherited on purpose (*an early return can skip its own guard*).
got=$(git -C "$dest" rev-parse HEAD)
if [ "$got" != "$rev" ]; then
  echo "wasi-testsuite pin failed: wanted $rev, got $got" >&2
  exit 1
fi

# The exact count for this pin, by upstream's own rule: `run_tests_from_test_suite` globs
# `*.wasm`, so a test is a `.wasm`, whether or not a `.json` spec sits beside it (6 have none at
# this rev and run on the default config). AppleDouble sidecars are excluded, for #340's reason.
n=0
for f in "$dest/$sub"/*.wasm; do
  case "${f##*/}" in
  ._*) continue ;;
  esac
  if [ -e "$f" ]; then n=$((n + 1)); fi
done
if [ "$n" -ne "$files" ]; then
  echo "wasi-testsuite vendored at $got holds $n tests (.wasm) in $sub, but the pin records $files." >&2
  echo "  If the pin was bumped, update files= beside rev=. If it was not, the corpus has" >&2
  echo "  gained or lost tests since it was fetched, and a board over it would name a corpus" >&2
  echo "  it did not measure." >&2
  exit 1
fi

# No carriage returns in any spec or fixture: a spec's expected payloads and the fixture files
# a filesystem test reads are compared byte-exactly. The `.wasm` are binary and not in the list.
# The far end refuses an empty list by name, so a failed enumeration cannot read as clean.
(cd "$dest" && find "$sub" -type f ! -name '*.wasm' ! -name '._*' | LC_ALL=C sort) |
  ./scripts/corpus-lf.sh verify "$dest" "$rev"

echo "wasi-testsuite vendored at $dest ($got, $n tests in $sub, reconciled)"
