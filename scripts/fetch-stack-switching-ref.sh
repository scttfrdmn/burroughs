#!/usr/bin/env sh
# Vendor the **stack-switching proposal's** reference interpreter and its suite — the third
# authority pin (ADR 0007's 2026-12-05 amendment, row H1 of the v0.19.0 plan, #1517/#1518).
#
# Gitignored, never committed — same posture as the other three.
#
# # Why a third pin exists at all
#
# ADR 0007's principle is normative: the opcode table is machine-derived from, or machine-checked
# against, the reference interpreter, and *hand-trusted is not on the menu*. Contract §7's
# instructions — `cont.new`, `cont.bind`, `suspend`, `resume`, `resume_throw`, `resume_throw_ref`,
# `switch` at 0xe0-0xe6, the `cont` composite type and the `cont`/`nocont` heap types — are in
# neither of the other two pins. The proposal was never merged into the core spec, and the threads
# proposal branched long before it existed. So the only authority for them is this repository, and
# a hand-written 0xe0-0xe6 row would reopen the hole 0007 exists to close (§9 G-3: a table that
# wrongly accepts a form no vector uses is invisible on the board).
#
# # Why this is a separate script rather than a second `rev=` in another one
#
# The threads amendment's rule, unchanged: *the pins are independently dated, and drift in one must
# never be silently absorbed by the other* (Scott, on the v1 scoping report). One `rev=` per file,
# read by `gen.PinnedRev`, which already serves three scripts.
#
# # The pin is a fork of a recent core, and it is consulted by named arm, never wholesale
#
# Unlike the threads pin, this one branched from a core *newer* than ours, so its decode.ml holds
# every one of the core pin's single-byte arms plus the seven it adds — all inside region 0x00,
# which the core pin declares. The threads pin's whole-region clause cannot express that, and a
# wholesale read of this pin would silently re-source every core arm from a different revision. So
# the generators consult it for **named arms** (0xe0-0xe6, and the keywords that spell them), and
# refuse any named arm the base already has. See opcodegen.Overlay.Arms.
#
# # The suite comes from here too, and lands beside the threads vectors
#
# The vendored testsuite (`fetch-spec-tests.sh`, de54fd2) has `proposals/threads/` and no
# `proposals/stack-switching/`, so the four files the v0.19.0 plan's exit is stated over are copied
# out of this checkout into `testdata/spec/proposals/stack-switching/`. That directory is inside
# the suite's gitignored checkout and holds nothing upstream does, so the copy is untracked there
# and committed nowhere. The copy is compared byte-for-byte against this checkout on every run,
# including the already-at-the-right-rev one, for the reason the threads script gives: *an early
# return can skip its own guard*.
set -e

repo="https://github.com/WebAssembly/stack-switching"
rev="f0b43efd4952e6520592e4d601f2c271ea6cd659" # 2026-11-16, main
dest="third_party/spec-stack-switching"
corpus="testdata/spec/proposals/stack-switching"
files="4" # vectors under test/core/stack-switching at that rev — reconciled below, not a note

if [ -d "$dest/.git" ]; then
  # Before any checkout, and on this path too — the corpus is a separate repository and inherits
  # the machine's `core.autocrlf`, which Git for Windows sets to `true`. See corpus-lf.sh.
  ./scripts/corpus-lf.sh config "$dest"
  if [ "$(git -C "$dest" rev-parse HEAD)" != "$rev" ]; then
    git -C "$dest" fetch --depth 1 origin "$rev"
    git -C "$dest" checkout --detach FETCH_HEAD
  fi
else
  # No --depth 1 clone: a shallow clone of a default branch cannot be checked out at an arbitrary
  # rev. Fetch exactly the one commit wanted instead (fetch-threads-ref.sh's shape, copied).
  mkdir -p "$dest"
  git -C "$dest" init -q
  # After `init` and before `fetch`/`checkout`, so the first materialisation is already LF.
  ./scripts/corpus-lf.sh config "$dest"
  git -C "$dest" remote add origin "$repo"
  git -C "$dest" fetch -q --depth 1 origin "$rev"
  git -C "$dest" checkout -q --detach FETCH_HEAD
fi

# Assert what was asked for rather than trusting the fetch did it, on **every** path including the
# already-at-the-right-rev one (grave-carried from fetch-spec-ref.sh via fetch-threads-ref.sh).
got=$(git -C "$dest" rev-parse HEAD)
if [ "$got" != "$rev" ]; then
  echo "stack-switching reference pin failed: wanted $rev, got $got" >&2
  exit 1
fi

# Every file testenv licenses from *this* pin, plus the proposal document the gatemap rows will
# cite and the four vectors the lane runs. Listed rather than derived because a shell script cannot
# read Go constants; TestEveryPinsFetchScriptAssertsItsAuthorities keeps the two agreeing in the
# direction that matters (every licensed file is here). The extras are the harmless direction by
# that control's own statement — a file the script checks and Go does not license as an oracle is
# an extra assertion — and they are here because the parsers and the lane read them byte-exactly,
# so they belong to the LF population below.
#
# **One list, two consumers** — the presence loop and the LF check after it, for the threads
# script's reason: written twice, the LF check would cover a subset.
#
# syntax/mnemonics.ml joined with D1 (#1525): the const-legality join reads the seven arms'
# constructors from it. valid/valid.ml and valid/match.ml joined in the same change as extras, the
# authority ADR 0163 (g) took the typing rules from, so the files those rules cite are checked
# present on every fetch. binary/encode.ml joined with D1's text half: the heap type bytes for
# `cont` and `nocont` are checked against it.
authorities='interpreter/binary/decode.ml
interpreter/binary/encode.ml
interpreter/text/lexer.mll
interpreter/text/parser.mly
interpreter/syntax/mnemonics.ml
interpreter/valid/valid.ml
interpreter/valid/match.ml
proposals/stack-switching/Explainer.md
test/core/stack-switching/cont.wast
test/core/stack-switching/resume_throw.wast
test/core/stack-switching/validation.wast
test/core/stack-switching/validation_gc.wast'

for f in $authorities; do
  if [ ! -f "$dest/$f" ]; then
    echo "stack-switching reference vendored at $got but $dest/$f is missing" >&2
    exit 1
  fi
  echo "  $f $(wc -c <"$dest/$f" | tr -d ' ') bytes"
done

echo "$authorities" | ./scripts/corpus-lf.sh verify "$dest" "$rev"

# A positive check on the *content*, the threads script's vacuity guard: this pin's only purpose is
# the clauses the other two lack, so a fetch that landed a baseline without them would pass every
# presence and size check above while authorizing nothing. One probe per half of what the pin is
# consulted for: the instruction arms, and the handler clauses `resume` reads.
#
# `|| true` is load-bearing, for the reason fetch-threads-ref.sh records: `grep -c` exits 1 on a
# zero count, which under `set -e` would end the script before it could say why.
for probe in cont_new on_clause; do
  n=$(grep -c "$probe" "$dest/interpreter/binary/decode.ml" || true)
  if [ "$n" -eq 0 ]; then
    echo "stack-switching reference vendored at $got but decode.ml has no '$probe' clause." >&2
    echo "  This pin's only purpose is the clauses the other pins lack; a baseline" >&2
    echo "  without them passes every presence check above and authorizes nothing." >&2
    exit 1
  fi
done

# The lane's population: exactly the proposal's own test directory, copied. The count is a property
# of *this* SHA, reconciled rather than floored (#340, *reconcile an extent, never floor it*), and
# `testenv.RequireProposal` reconciles the copy to the same figure from the Go side. Both sides of
# the copy are enumerated through `suite-count.sh`, the one definition of which files in a directory
# are vectors (#340's AppleDouble grave: a second expression is a second population).
vectors="$dest/test/core/stack-switching"
n=$(scripts/suite-count.sh "$vectors")
if [ "$n" -ne "$files" ]; then
  echo "stack-switching reference vendored at $got holds $n vectors under" >&2
  echo "  test/core/stack-switching, but the pin records $files. If the pin was bumped, update" >&2
  echo "  files= beside rev=; a lane over a different population would name a corpus it did not" >&2
  echo "  measure." >&2
  exit 1
fi

mkdir -p "$corpus"
for v in $(scripts/suite-count.sh --list "$vectors"); do
  cp "$vectors/$v" "$corpus/$v"
done

# Read the copy back rather than trusting `cp`: the lane reads the copy, so the copy is what has to
# be the pin's bytes. An extra file in the destination is refused too — the directory is the lane's
# population, and a vector from anywhere else would be scored as this pin's.
for c in $(scripts/suite-count.sh --list "$corpus"); do
  if [ ! -f "$vectors/$c" ]; then
    echo "$corpus/$c is not one of the pin's vectors; the lane would score a file from somewhere else" >&2
    exit 1
  fi
  if ! cmp -s "$vectors/$c" "$corpus/$c"; then
    echo "$corpus/$c differs from the pin's copy after cp; the lane would score bytes the pin does not hold" >&2
    exit 1
  fi
done
m=$(scripts/suite-count.sh "$corpus")
if [ "$m" -ne "$files" ]; then
  echo "$corpus holds $m vectors after the copy, want $files" >&2
  exit 1
fi

echo "stack-switching reference vendored at $dest ($got); $files vectors copied to $corpus"
