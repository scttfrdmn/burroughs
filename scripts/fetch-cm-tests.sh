#!/usr/bin/env sh
# Vendor the upstream component-model suite: WebAssembly/component-model's `test/`, the reference
# tests for the component model and its Canonical ABI (ADR 0171, contract §9 G-1). Gitignored;
# never committed.
#
# Pinned by SHA, for fetch-spec-tests.sh's reason (#42): *a count is a claim about a corpus, and
# an unpinned corpus has no identity*. Upstream additions arrive only when `rev` is bumped, as a
# reviewable diff with a changelog line. A bump also re-runs `make cmcorpus`, whose manifest
# records the rev its images were cut from (0171).
#
# `rev=` and `files=` are spelled in fetch-spec-tests.sh's shape so the same readers
# (`gen.PinnedRev`, the testenv controls) read them with no second parser.
#
# # Only the test directory is fetched
#
# A partial clone (`--filter=blob:none`) with a sparse checkout of `test/`: upstream's tree also
# holds the design documents and the reference model, which this lane does not read. The directory
# is the population the lane's board is over, so fetching only it keeps the population and the
# fetch the same thing.
set -e

repo="https://github.com/WebAssembly/component-model"
rev="fcdecfa312c904f46546ab9bc68a686a5c4157f9" # 2026-12-10, main
files="81"                                     # .wast files under test/ at that rev
dest="testdata/component-model"
sub="test"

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
  echo "component-model pin failed: wanted $rev, got $got" >&2
  exit 1
fi

# The exact count for this pin, through suite-count.sh so the shell and Go count one population
# (#340). The suite is one directory deep (`test/<area>/<file>.wast`), so the count is the sum over
# `test/` and each area. A deeper file is counted by Go's walk and not here, and the two disagree
# loudly at the reconciliation below rather than silently.
n=$(./scripts/suite-count.sh "$dest/$sub")
for d in "$dest/$sub"/*/; do
  if [ -d "$d" ]; then n=$((n + $(./scripts/suite-count.sh "$d"))); fi
done
if [ "$n" -ne "$files" ]; then
  echo "component-model vendored at $got holds $n .wast files in $sub, but the pin records $files." >&2
  echo "  If the pin was bumped, update files= beside rev=. If it was not, the corpus has" >&2
  echo "  gained or lost tests since it was fetched, and a board over it would name a corpus" >&2
  echo "  it did not measure." >&2
  exit 1
fi

# No carriage returns in any file: the reader's line numbers are the join's corroborating key, and
# the suite's string literals are compared byte-exactly. The far end refuses an empty list by name,
# so a failed enumeration cannot read as clean.
(cd "$dest" && find "$sub" -type f ! -name '._*' | LC_ALL=C sort) |
  ./scripts/corpus-lf.sh verify "$dest" "$rev"

echo "component-model vendored at $dest ($got, $n .wast files in $sub, reconciled)"
