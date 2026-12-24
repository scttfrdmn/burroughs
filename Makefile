GO ?= go

# **The toolchain version is read from `go.mod` and exported, so every `go` below runs the version CI
# runs.** One source of truth; nothing here names a version.
#
# # The gap this closes, and why the `toolchain` line alone would not
#
# CI pinned `go-version: '1.26'` and a developer machine ran whatever was installed, so `make ci` green
# meant "green on some toolchain" rather than "green on CI's". That is not hypothetical: GO-2026-6604
# (a Windows `os.Root` escape, fixed in go1.26.9) was invisible to a machine on 1.27 and reported by CI
# on 1.26.8, and its traces ran through the `--scratch` write path — so the gap hid a confinement
# finding on a tree whose local gate was green over 17 gates.
#
# A `toolchain` line in `go.mod` is necessary and **not sufficient**: under the default
# `GOTOOLCHAIN=auto` the go command switches *up* to satisfy it and never down, so 1.27.1 keeps
# running and the line is satisfied. Measured. `GOTOOLCHAIN=go1.26.9` is what pins it exactly, and it
# self-downloads the toolchain on first use.
#
# `?=` so a deliberate override is still possible — `GOTOOLCHAIN=local make vet` to see what the
# installed compiler says. `toolchain-check` is what stops an *accidental* one from passing silently.
GO_TOOLCHAIN := $(shell awk '/^toolchain /{print $$2}' go.mod)
export GOTOOLCHAIN ?= $(GO_TOOLCHAIN)

# Recipes run under bash with `pipefail`. Make's default is `/bin/sh -c`, which does not
# have it, and the cost was a real lost verdict: `make bench` piped `go test -bench` into
# `tee`, so a benchmark package that failed to *compile* left `[build failed]` inside
# new.txt while the pipeline reported success — the target exited 0 and benchstat printed a
# confident table, geomean included, from whichever packages happened to build. The one
# discipline that target exists to serve is *benchstat or it didn't happen*, and it was
# satisfiable by output with a build failure in it (grave #289).
#
# **`-e` is deliberately absent, and that is not timidity.** Adding it would abort a recipe
# at the first non-zero status, which is exactly how `strict` and `conformance` are written
# *not* to behave: `strict` runs `out="$$(go test …)"; status=$$?` and then prints the FAIL
# and SKIP lines it found. Under `-e` the shell would exit on the assignment, make would
# still go red, and the diagnosis would be gone — a verdict that keeps its exit code and
# loses its testimony. Make already fails a recipe on the line's final status, so `-e` buys
# little here and costs the reporting. `pipefail` alone is the surgical change: pipe heads
# stop being silently discarded, and nothing else moves.
#
# That absence is also why `conformance`'s `ls … | wc -l` counter below stays a pipe while
# ci.yml's two copies of it had to become loops: those run under `-e` as well, where the failing
# assignment kills the step *before* the floor can print its diagnosis. Here the assignment's
# status is simply discarded by the next command in the `; \` chain, the count is honestly 0, and
# the floor reports. Verified rather than assumed, both shells. Do not "fix" it for symmetry.
#
# **The flag is in SHELL and not in `.SHELLFLAGS`, and that is a portability fact with teeth.**
# `.SHELLFLAGS` arrived in GNU Make 3.82; macOS ships **3.81**, the last GPLv2 release, where
# it is accepted and **silently ignored**. The first version of this fix used it, went green,
# and did nothing: `SHELL := /bin/bash` took effect, the flags did not, and `make bench` kept
# swallowing build failures on the dev box while the same change would have worked on CI's
# make 4.x. That is decision 0005's own promise inverted — a laptop board and a CI board
# meaning different things — and it is the exact shape a fix is *most* likely to have when it
# is only ever validated in CI. Caught by re-running the falsification locally, which is why
# it is run locally. Embedding the flag in SHELL works on both: 3.81 invokes `$(SHELL) -c`,
# 4.x invokes `$(SHELL) $(.SHELLFLAGS)`, and the flag rides along either way.
SHELL := /bin/bash -o pipefail

# Quality tools are pinned in tools/go.mod via `tool` directives (decision 0005),
# so every target below runs the same version CI runs. Nothing here installs
# anything globally.
TOOL = $(GO) tool -modfile=tools/go.mod

.PHONY: ci ci-gates watref all build test race witnesses vet space hooks test-endtable test-compiler fmt fmt-check lint check vuln deadcode fuzz bench ab lab-ab lab-test xbench lab-xbench xthreads lab-xthreads ratiocite close spec-tests wasi-tests cm-tests spec-ref threads-ref stack-switching-ref tidy conformance strict pipefail-check opcodes opcode-drift keywords keyword-drift opcodes-text opcodes-text-drift memarg memarg-drift gate-census xcorpus cmcorpus canon-fixtures refcite canon-ref triagecheck ratiocheck

# The default gate. `check` is what must be green before a report — it is the
# local mirror of CI, so a surprise in CI means a bug in this line, not a bug in
# the habit.
#
# **The exception, stated where the maxim is: fetched-artifact presence is machine
# state, not repo state.** A gitignored corpus (the suite, either reference pin) is
# either on this box or not, and a gate running where it is already present cannot
# test the case where it is missing — so a CI red on an unfetched corpus is not a bug
# in this line. See docs/laws/operations.md, "The maxim's stated exception". The
# checkable half is the join, not the absence: TestEveryPinnedCorpusIsFetchedByEveryUnitTestJob
# asserts every pinned corpus is fetched by every job that runs unit tests.
all: check

# The gate list, named once so the recipe below cannot drift from it.
CHECK_GATES = pipefail-check toolchain-check fmt-check build vet lint test test-endtable test-compiler deadcode

# **`ci` is what "report green" means, and `check` is not.** Ordered on the #829 review, after
# `make strict` reddened CI on a tree `make check` had just passed green: *"`make strict` caught a
# skip that `make check` passed, so the local gate isn't a mirror of CI. Put `strict` into `check`.
# If it's too slow for that, add a `make ci` target that is the exact CI set, and make 'report
# green' mean `make ci`."*
#
# **The fallback is taken, and the trigger is NOT the one the ruling named.** Speed does not block
# it: measured on the dev box, `check` is 2:04 and `strict` is 1:25, so the union is under four
# minutes. What blocks it is a **precondition**. `strict` runs the whole tree under
# `BURROUGHS_NO_SKIP=1`, which *revokes* the corpus licenses, so a clone without the vendored suite
# fails rather than skips — measured, with the corpus moved aside: **102 test failures**. Folding
# `strict` into `check` would therefore destroy the property `check`'s own comment asserts three
# lines up, that it proves the code sound on *any* clone. The ruling gave the escape hatch for a
# different reason than the one that applies; it is taken on the reason that does.
#
# **And `strict` was never the whole gap, which is why this is a target and not one added gate.**
# CI also invokes `race`, `opcode-drift`, `keyword-drift`, `witnesses`, and — through their scripts
# rather than through `make` — `cite`, `close` and `space`. None was in `CHECK_GATES`. Adding only
# the gate that bit would have left the mirror still not a mirror, and the next gap would arrive the
# same way: green locally, red in CI, with the gate's own comment claiming to be a mirror.
#
# `CI_ONLY_GATES` is the difference, named once and consumed twice: `ci` runs it, and `check`
# **prints it on success** so a green `check` cannot be read as a green CI.
#
# **This list is derived, and the first draft of it was not.** Written from reading `ci.yml`, it
# named `conformance`, `memarg-drift`, `opcodes-text-drift`, `vuln` and `tidy` — none of which
# `ci.yml` invokes — and *omitted* `cite`, `close` and `space`, which it does. So the list was
# rebuilt from the workflow by the two derivations `TestCIGatesCoverWhatCIInvokes` now asserts:
#
#	make <target> in a `run:` body   ->  must be in CI_GATES (or ci's corpus prerequisite)
#	scripts/<x>.sh in a `run:` body  ->  the Makefile target whose recipe invokes that
#	                                     script must be in CI_GATES
#
# The second derivation is the technique `TestEveryPinnedCorpusIsFetchedByEveryUnitTestJob` already
# uses — *its Makefile target comes from the recipe that invokes the script, so the target is never
# typed twice* — and it is what caught the three omissions. Comments and **string literals** are
# stripped before matching, because `echo "run: make fmt"` inside a `run:` body is prose and
# matching it would have put `make fmt` in the gate set, i.e. a formatter that rewrites the tree.
# *Aboutness is not proximity.*
#
# **Scope, stated because it bounds the claim:** the derivations cover `make` and `scripts/`. CI's
# raw `go test`, `golangci-lint` and `govulncheck` steps are not derived, and their local mirrors
# (`test`, `test-endtable`, `lint`, `vuln`) sit in the lists by hand. `vuln` is therefore in
# `CI_ONLY_GATES` on judgement rather than derivation, and is marked as such.
CI_ONLY_GATES = race strict opcode-drift keyword-drift witnesses cite close space vuln
CI_GATES = $(CHECK_GATES) $(CI_ONLY_GATES)

# **An unreached gate is not a passed gate, and the abort must say which is which.**
#
# This was `check: pipefail-check fmt-check build vet lint test deadcode` — a prerequisite list,
# which make walks in order and abandons at the first red. Correct behaviour, and it produced a
# genuinely misleading artifact: a dangling citation in `internal/validate/sig.go` (naming a test
# that never existed) reached a working tree and was caught only by the *cross-architecture* run,
# because `make check` had failed at `fmt-check` and never got as far as the citation gate. The
# transcript said `make: *** [fmt-check] Error 1` and nothing else, so the five gates that never
# ran were indistinguishable from five gates that ran clean — the omission lived in the reader's
# head rather than on the artifact.
#
# So the recipe runs the same gates in the same order and, on the first failure, prints the ones it
# did not reach. Naming them is the whole feature; a reader who sees `NOT reached: lint test
# deadcode` cannot mistake the run for a partial pass. Same shape as `strict`'s grep and
# `deadcode`'s filtered output: *a verdict channel cannot say what*, so the recipe says it.
#
# Two costs, both accepted and stated rather than discovered later. Recursive `$(MAKE)` per gate
# adds a process each (negligible against `go test`), and `check` is now **serial even under
# `-j`**, where the prerequisite form would have run gates concurrently. The second is arguably a
# fix: under `-j` "which gate did not run" has no single answer, because several are in flight when
# one goes red, and a report that cannot be exact about its own subject is the kind of instrument
# this file keeps deleting. (Directive: Scott, PR #295.)
check:
	@failed=""; \
	for g in $(CHECK_GATES); do \
		[ -n "$$failed" ] && continue; \
		$(MAKE) --no-print-directory "$$g" || failed="$$g"; \
	done; \
	if [ -n "$$failed" ]; then \
		rest=""; past=""; \
		for g in $(CHECK_GATES); do \
			if [ "$$g" = "$$failed" ]; then past=1; continue; fi; \
			[ -n "$$past" ] && rest="$$rest $$g"; \
		done; \
		echo; \
		echo "make check FAILED at gate: $$failed"; \
		if [ -n "$$rest" ]; then \
			echo "gates NOT reached — these did not pass, they did not run:$$rest"; \
			echo "a green from them is unavailable, not implied. Fix $$failed and re-run."; \
		else \
			echo "$$failed is the last gate; every other gate ran."; \
		fi; \
		exit 1; \
	fi; \
	echo; \
	echo "make check is green, and it is NOT the reporting gate. It did not run:"; \
	echo "  $(CI_ONLY_GATES)"; \
	echo "Report green from \`make ci\`, which runs those too. This line exists because a green"; \
	echo "check was reported as a green tree and CI was red at strict (#829 review)."

# `ci` is the exact CI set: `check`'s gates plus everything CI runs that `check` does not. Same
# unreached-gate reporting as `check`, for the same reason — *an unreached gate is not a passed
# gate* — and the corpora come first, because `strict` and `conformance` fail without them and a
# reader should be told to vendor rather than handed 102 test failures.
# `ci` writes its own verdict to .ci-verdict (untracked), and the TARGET writes it so no caller has to
# remember to. A caller cannot be trusted with it: a gate chained as `make ci > log; echo rc=$$?` hands the
# status to whatever ran last, `pipefail` does not reach a `;`, and a background task's notification carries
# the WRAPPER's exit code. All three happened, and the last one put a commit on a branch over a red gate.
#
# The file records the exit code, the HEAD SHA it ran on, whether the tree was dirty, and a timestamp. The SHA
# is what makes it a verdict about something rather than a mood: `prmerge.sh` refuses to merge unless that SHA
# is the local tip. One consequence worth stating because it changes the working order — the gate must run on
# the COMMITTED tree, so: commit, then `make ci`, then push, then merge. Running it before committing leaves a
# verdict naming the parent commit, which prmerge will correctly refuse.
# The writing is in `scripts/civerdict.sh` and NOT inline here, because inline it was wrong in a way worse
# than having no check at all: a double-quoted recipe line passes literal backslash-quotes into `test -n`,
# which is a non-empty string, so `dirty` was always `yes` and `prmerge.sh` would have refused every merge.
# A recipe carries two escaping layers; a script carries one. The script is also drivable from a witness with
# a controlled tree state, which a recipe is not — and the consumer's witness had already gone green against
# hand-written fixtures while this producer was broken.
# The file is REMOVED first, so a run that dies before writing it leaves **absence rather than staleness**.
# That distinction was earned: when `civerdict.sh` was first called without its executable bit, the write
# failed and the previous run's verdict stayed on disk — a file reading `exit=2 sha=<older commit>` which
# `prmerge.sh` happened to refuse only because the SHA had moved. Had the SHA matched, a dead writer would
# have been indistinguishable from a live green. Absence is a state prmerge already refuses by name.
# **`CI_VERDICT` is a variable so a DRY RUN cannot write the real verdict**, which it otherwise does.
# GNU make executes any recipe line containing `$(MAKE)` even under `-n`, passing `-n` down — and this whole
# recipe is one continued line containing `$(MAKE)`, so `make -n ci` ran `civerdict.sh` for real. The
# recursive dry run "succeeded", so it wrote `exit=0` with the current SHA and `dirty=no`: a **forged green**
# that `prmerge.sh` accepts, produced by merely running the test that asserts this ordering.
# `TestCIRemovesItsVerdictBeforeRunningTheGates` now passes `CI_VERDICT=<tmp>` and asserts the real file is
# untouched by its own run.
CI_VERDICT ?= .ci-verdict

# **One gate at a time, enforced.** Two `make ci` runs overlapped three times in one campaign; the start-SHA
# capture and prmerge's SHA check make an overlap HARMLESS but nothing made it impossible, and removing the
# verdict at gate start cannot stop a run that finishes afterwards — the write happens after the removal, so
# the file comes back. The lock is taken before anything else on the line, released by a trap, and the verdict
# writer checks it still holds it. Overridable so the witness can point at a temp path.
CI_LOCK ?= .ci-lock

# **The SHA is captured BEFORE the gates, not when the verdict is written.** Observed, not theorised: a gate
# started on one commit, ran for minutes, and by the time it wrote, another commit had moved the tip — so
# `git rev-parse HEAD` inside the writer named a tree the gate had never seen. That run happened to be red, but
# a run that PASSES on A and finishes after a commit to B writes `exit=0 sha=B`: a green for a tree never
# tested, which `prmerge.sh` accepts. Passing the start SHA makes a moved tip a mismatch, which prmerge already
# refuses by name.
#
# **The lock is released on INT and TERM as well as EXIT, because an EXIT trap alone does not run
# when the shell is killed by a signal.** Across three kills of superseded gates in one session the
# lock was released twice and left behind once. The reclaim path handles a stale lock and says so
# loudly, but a gate told to stop should release what it holds rather than leave the next run to
# notice.
#
# **Measured, because the obvious reading of "add a TERM trap" is wrong**, with a script mirroring
# this recipe's shape — a trap set, then a long foreground child:
#
#	signal to the shell ALONE, child still running   -> trap DEFERRED, lock stays
#	signal to the shell AND the child                -> child dies, then TERM trap, then EXIT trap
#
# Bash does not run a trap while a foreground command is executing; it notes the signal and runs
# the handler when that command finishes. So this trap earns its keep on the documented route —
# `kill -TERM -- -<pgid>` **where that group is the gate's own**, which delivers to the children too
# — and does nothing for a signal sent
# to the recipe shell alone while `go test` is running. That is worth knowing rather than assuming:
# the fix is real but narrower than it looks.
#
# Both handlers do run in that case, TERM then EXIT, so `release` is called twice. That is safe by
# construction: it does nothing when the file is already gone, and refuses when another pid holds
# it. The exit codes are the signal's own — 130 for INT, 143 for TERM — so a caller reading the
# status still learns which signal ended it.
#
# **That hazard is now fixed in the advice itself.** The `pgid` this lock records is the recipe
# shell's group, which for a gate started with a plain `&` is the *launching* shell's group too —
# so `cilock`'s old unconditional "End it by its process GROUP, not its pid" could kill the reader.
# Observed: a probe of this very trap killed its own driver and returned 144.
#
# `scripts/detach.sh` creates the group it runs the gate in, so it now exports that pgid and
# `cilock.sh` records `group_owned=yes` only on an exact match. Owned groups get the group-kill
# advice; anything else gets the PID first, with the group-kill line naming the group leader and
# saying not to use it if that is a shell or an agent session.
ci:
	@rc=0; me=$$$$; \
	scripts/cilock.sh acquire $(CI_LOCK) $$me || exit 1; \
	trap 'scripts/cilock.sh release $(CI_LOCK) '"$$me"'; exit 130' INT; \
	trap 'scripts/cilock.sh release $(CI_LOCK) '"$$me"'; exit 143' TERM; \
	trap 'scripts/cilock.sh release $(CI_LOCK) '"$$me" EXIT; \
	rm -f $(CI_VERDICT) $(CI_VERDICT).d/$$(git rev-parse HEAD 2>/dev/null || echo unknown); \
	start=$$(git rev-parse HEAD 2>/dev/null || echo unknown); \
	$(MAKE) --no-print-directory ci-gates || rc=$$?; \
	scripts/civerdict.sh $$rc $(CI_VERDICT) $$start $(CI_LOCK) $$me; \
	exit $$rc

ci-gates:
	@$(MAKE) --no-print-directory spec-tests spec-ref threads-ref stack-switching-ref wasi-tests cm-tests
	@failed=""; \
	for g in $(CI_GATES); do \
		[ -n "$$failed" ] && continue; \
		$(MAKE) --no-print-directory "$$g" || failed="$$g"; \
	done; \
	if [ -n "$$failed" ]; then \
		rest=""; past=""; \
		for g in $(CI_GATES); do \
			if [ "$$g" = "$$failed" ]; then past=1; continue; fi; \
			[ -n "$$past" ] && rest="$$rest $$g"; \
		done; \
		echo; \
		echo "make ci FAILED at gate: $$failed"; \
		if [ -n "$$rest" ]; then \
			echo "gates NOT reached — these did not pass, they did not run:$$rest"; \
			echo "a green from them is unavailable, not implied. Fix $$failed and re-run."; \
		else \
			echo "$$failed is the last gate; every other gate ran."; \
		fi; \
		exit 1; \
	fi; \
	echo; \
	echo "make ci is green over $(words $(CI_GATES)) gates."

# The falsification above, kept. `SHELL := /bin/bash -o pipefail` is a claim about how every
# recipe in this file runs, and it is a claim that has already been silently false once — the
# `.SHELLFLAGS` form was ignored by macOS's make 3.81 and nothing said so. A settings line
# nobody checks is an intention, so the property is asserted rather than configured: under
# `pipefail` a pipeline whose head fails is non-zero, so `false | true` is non-zero, so the
# `if` does not fire. Without it the pipeline reports success and this target says which
# mechanism went missing rather than leaving a silently weaker board.
#
# In `check` because that is where the cost of being wrong lands: every swallowed pipe head in
# this file — and the `make bench` build failure that started this (grave #289) — is invisible
# on a green board, which is the one place an instrument's absence must not be free.
#
# # What this does not cover, by design: ad-hoc interactive commands
#
# The domain is **two configured shells** — recipes in this file, via `SHELL` above, and `run:`
# blocks in `ci.yml`, via `defaults.run.shell`, which that workflow's own step asserts by running
# this target beside its own `false | true`. Both are places where a pipe is *written once and read
# by everyone afterwards*, which is what makes a gate the right instrument for them.
#
# A command typed at a prompt during a session is **outside that domain on purpose, and there is no
# gate that could be inside it.** The recurring specimen is a compound command whose last link is a
# counting filter — `docker run … go test … | grep -c FAIL` — where `grep` exits 1 on *zero matches*,
# so a clean run reports failure and the reported exit code is an opinion about matches rather than
# about tests. That is *verdict channel and mechanism channel are different instruments* arriving
# through the shell, and `pipefail` would not have helped: nothing in that pipeline failed. The head
# succeeded, the tail's convention differs from the caller's expectation, and no setting reconciles
# them.
#
# So this is stated rather than gated. Three instances of the same habit earn a sentence at the
# checker saying where the checker's writ ends, not a fourth mechanism: the remedy is to put the
# verdict-bearing command last, or to capture its status before filtering. Written here so the next
# recurrence reads as a **known boundary** rather than as a gap someone should close — an
# instrument's domain being an assertion it cannot check about itself, which is the one thing it can
# do about that. (Ruling: Scott, PR #317 — *"state the boundary, build nothing."*)
pipefail-check:
	@if false | true; then \
		echo "recipes are NOT running with pipefail: a pipe here discards its head's exit"; \
		echo "status, which is how a failing 'go test | tee' reported success (grave #289)."; \
		echo "SHELL is: $(SHELL)  — and note .SHELLFLAGS is ignored by GNU Make < 3.82."; \
		exit 1; \
	fi

# Skip-forbidden mode (grave #407). Exported so every recipe below inherits it —
# see internal/testenv for what it revokes and why. `check` deliberately does NOT
# set it: `check` must stay green on a fresh clone, and the local-dev skip license
# is exactly the case that makes it so.
STRICT = BURROUGHS_NO_SKIP=1

# The board, asserted rather than skipped. Separate from `check` because it needs
# the vendored suite and `check` must stay green on a fresh clone — but CI runs
# both, so this is not optional, it is the other half of the mirror.
#
# Every board test calls requireSuite(), which *skips* when testdata/spec is absent,
# which is why this target refuses to run without it: a skip is not a verdict, and
# a target that passes by asking nothing is the failure the board controls exist to
# prevent. $(STRICT) makes that refusal come from the harness rather than from this
# file — the presence check below is the belt, the flag is the suspenders, and a
# skip would have to defeat both. Includes the all-gates-on lane, where the gated
# count must be zero.
conformance:
	@n="$$(scripts/suite-count.sh testdata/spec)"; \
	if [ "$$n" -lt 250 ]; then \
		echo "spec suite not vendored ($$n files); run: make spec-tests"; exit 1; \
	fi; \
	echo "vendored $$n .wast files"
	$(STRICT) $(GO) test -v -shuffle=on ./internal/spec/ ./internal/binary/
	$(STRICT) $(GO) test -v -run TestAllGatesOnLeavesNothingGated ./internal/spec/

# The whole tree with no skip licenses — the local mirror of CI's workflow-level
# BURROUGHS_NO_SKIP=1. `make check` proves the code is sound on any clone; this
# proves nothing declined to answer. Run it after `make spec-tests`.
#
# The grep is not redundant with the flag: the flag closes the skips that route
# through internal/testenv, and TestEverySkipSiteIsLicensed proves that is all of
# them today. This reads the output channel for the case where a future skip escapes
# both. A skip does not fail a test run, so the exit code cannot be asked.
#
# **On failure it prints the `-shuffle` seed first and then everything** (grave #539).
# The FAIL-and-SKIP grep above was the whole failure report, and it is the wrong filter
# for the failing case: `-test.shuffle <seed>` is the one line that makes a shuffled
# order reproducible, it matches neither pattern, and it was therefore discarded on
# exactly the runs that needed it. #540 is a real arm64 failure that cannot be worked
# because no seed survived. The seed goes first so a truncated log still holds it, the
# full output second, and the verdict word last where a reader's tail lands. Volume is
# only a cost on green runs, and on a green run none of this prints.
strict:
	@out="$$($(STRICT) $(GO) test -v -shuffle=on ./... 2>&1)"; \
	status=$$?; \
	printf '%s\n' "$$out" | grep -E '^[[:space:]]*(---[[:space:]]*)?(FAIL|SKIP)' || true; \
	if [ $$status -ne 0 ]; then \
		printf '%s\n' "$$out" | grep -E '^-test\.shuffle ' || echo "(no -test.shuffle line in the output)"; \
		echo "--- full output follows; the seed above reproduces this order via -shuffle=<seed> ---"; \
		printf '%s\n' "$$out"; \
		echo "tests failed"; exit 1; \
	fi; \
	if printf '%s\n' "$$out" | grep -qE '^[[:space:]]*(---[[:space:]]*)?SKIP'; then \
		echo "a test skipped under BURROUGHS_NO_SKIP=1"; exit 1; \
	fi; \
	echo "no SKIP lines"

build:
	$(GO) build -o bin/burroughs ./cmd/burroughs
# `burroughs_endtable` (#136, 0048) is the tree's only build tag — every other gate is a `Features`
# field, so nothing here compiled a tagged arm before. A tagged arm the gate never builds rots
# without a signal, which is the *unbuilt arm* shape rather than a new instrument: this is the same
# build over the same tree, one flag different, not a second oracle.
	$(GO) build -tags burroughs_endtable ./...
# The same argument for a *port* arm, which decision 0076 created. `internal/interp/reserve_other.go`
# is the whole of §8 M-1's non-conformant half, and nothing in this tree compiles it: `make check`
# runs on the dev box and CI runs on linux, both `unix`. So one non-`unix` cross-compile, for the
# same reason and with the same bound — one build, one flag different, not a second oracle.
#
# `windows/amd64` and not `plan9` or a wasm port, because it was the arm that had somewhere to go, and
# decision 0153 took it there: `windows` now selects `reserve_windows.go`, its `VirtualAlloc`
# reservation, which this first line compiles and nothing else in the gate does. So the second line
# keeps `reserve_other.go` compiled, as the same port built with `burroughs_noreserve`. That is the
# Windows race job's own build, so it is one already in use rather than a new arm, and the module does
# not build for `plan9` or a wasm port at all. The three ports left on the file are covered
# incidentally — a break in its shared body breaks every port it is built for, and this build sees it.
	GOOS=windows GOARCH=amd64 $(GO) build ./...
	GOOS=windows GOARCH=amd64 $(GO) build -tags burroughs_noreserve ./...

# -shuffle=on so test order is never load-bearing.
test:
	$(GO) test -shuffle=on ./...

# **A built arm is not a tested arm**, and for two milestones this gate only built it. That was
# defensible while the tagged arm was a probe whose whole body was one file the board never ran; it
# stopped being defensible when 0048 moved the mechanism into `internal/binary`, where the tag now
# changes the *decoder* — `Module`'s layout, `structural`'s recursion, what `DecodeModule` retains.
# A compile error was the only defect the old line could see, and none of the three bugs the port's
# own oracle test catches (a stale scratch buffer, a shifted arena base, an off-by-one on `end`)
# compiles wrong.
#
# `./...` and not the two packages that differ today, because the tag's domain is the module: any
# package may grow a tagged file, and a control scoped to today's cases inherits today's blind spot.
test-endtable:
	$(GO) test -shuffle=on -tags burroughs_endtable ./...

# gate:compiler's lane (ADR 0203): the whole tree under the tag, with the compiler tier used for every
# module it compiles and the interpreter's answers as its oracle. The boards hold their default bounds
# and fail ceilings, the core board prints the tier's reach and holds it above its floor, and the
# comparison arm runs every board invocation on both tiers. `./...` for test-endtable's reason.
test-compiler:
	$(GO) test -shuffle=on -tags burroughs_compiler ./...

# **The timeout is stated because it was inherited, and the inherited one had 7 seconds of room.**
# `go test` applies a 10-minute per-package default when none is given, and `internal/spec` under
# `-race` had grown into it: nine consecutive `main` runs on CI's x86-64 leg ran that one package for
# 430.9, 550.5, 460.6, 562.3, 566.3, 547.5, 540.3, 593.0 and 580.6 seconds, oldest first — a **1.38x
# spread whose maximum sits 6.98s under the limit**, and the last seven all above 540. It fired on
# PR #607's run at 600.050s, where the package was killed mid-test and the arm64 leg of the same
# commit passed at 564.479s. The arm64 leg is flat over those runs (563.5-566.8s, 0.6% spread), so
# the variance being measured is one runner's and not the suite's.
#
# **An unasserted distance is the vacuum**: a pass at 593/600 and a pass at 431/600 printed the same
# word, so nothing could report that the room was gone. Naming the number is what makes the next
# erosion visible — 25m is ~2.5x the largest *completed* observation, and note what that multiplier
# is not measured against: the killed run's true duration is unknown, so this is headroom over the
# biggest number the suite has finished in, not over a measured requirement.
#
# A failsafe, not a budget, in the sense the `fuzz-smoke` job's own timeout comment means it: loose
# enough that runner variance cannot reach it, tight enough that a genuine hang is still caught.
# **Not a conformance bar and not a performance target** — no verdict in this tree reads it.
#
# **AMENDED 2026-09-26: the figures above are stale, and the note was an instrument claim that had gone
# false.** `internal/spec` under `-race` on CI's x86-64 leg measured **760.206s** — above the entire
# 430.9–593.0s range recorded above, so the "2.5x the largest completed observation" multiplier is now
# **2.0x** for that one package. The drift was not discovered by watching; it was discovered when the
# 25-minute timeout fired for an unrelated reason and the log happened to carry the number.
#
# That is what `scripts/budget.sh` now exists for: every timed job prints elapsed against its budget and
# warns past 75%, so the room is reported while there is still room. A timeout alone can only say
# "past 100%", which is the point at which "the work grew" and "the runner drifted" are no longer
# separable — and here they had both happened.
#
# **The Phase 4 clause witnesses are NOT in this target**, and that is deliberate rather than a gap. They
# cost minutes under `-race` (fixed overhead: a Go guest's runtime init plus 8 forced collections in an
# interpreter, measured insensitive to the guest's structure), and squeezing them into a budget already at
# 2.0x only postpones the break. They have their own job — `make witnesses` — with its own budget, on both
# arches, and they run **under `-race` there**. So the question is relocated, not skipped.
#
# **WHAT THIS GATE CANNOT SEE: guest memory on a reservation (#979).** Go's race detector shadows only
# memory the Go runtime allocates. On unix (darwin, Linux, so every leg this gate runs on),
# `interp.allocate` places a linear memory in an anonymous `syscall.Mmap` reservation
# (`reserve_unix.go:mapReservation`) unless its declared max equals its initial size (`reservationFor`
# returns 0). A reservation is outside the shadow, so **a race between two agents' guest-memory accesses is
# invisible here, and a green says nothing about it.** Races on engine structures, which live on the Go
# heap, are still seen.
#
# - **The rule for a race witness over guest memory:** declare max equal to initial, e.g. `(memory 1 1)`
#   or `(memory 1 1 shared)`, so the memory is on the Go heap. That is a real production path on every
#   platform, not a race-only variant of the engine. No engine knob forces heap memory under `-race`;
#   that variant was ruled out on #962.
# - **Where it stands:** the §4 battery and the interp concurrency tests already declare max equal to min,
#   and that is now load-bearing rather than incidental. #979 converted the component witnesses that did
#   not.
# - **Measured:** the same guest, its run slot neutered, gave 0 reports on `(memory 1)` and a report on
#   `(memory 1 1)`.
# - **Windows' race job is the only one that sees guest memory for a fixture that is NOT heap-backed**,
#   because it builds with `-tags burroughs_noreserve`, so `mapReservation` always fails there and every
#   memory is on the Go heap. Windows has a reservation of its own since decision 0153, and the tag is
#   what keeps that job on the heap; a second, non-race job runs the reservation. That makes its reports
#   more significant than its "measured, not a gate" label suggests (see `.github/workflows/windows.yml`).
race:
#
# **AMENDED 2026-10-27 (#1148): 25m → 50m, for the darwin leg.** `macos-15` joined the build matrix after the
# figures above, and it is now the slowest leg by far. `internal/spec` under `-race` there measured **1447.682s**
# on main 0f1e96e (run 40419796411), against 124.895s plain and 140.635s endtable. That left 25m at **1.04×** the
# largest completed observation, and the timeout fired twice in a row on it: #1145's run, and main at 2bfabce (run
# 40438827329). Neither was a hang: the stack at the timeout showed a test running, not parked. **50m is ≈2.07×
# 1447.682s, the "about 2×" this note's own rule asks for.** The budget moves with it, so `budget.sh`'s 75%
# warning stays meaningful.
#
# **AMENDED 2026-11-26 (#1391): 50m → 70m, and the budget 3000s → 4200s, because the work grew.** The job's own
# line, "race used Ns of 3000s", on the eight main runs 95ef893 to 0c3908e (runs 45495634343 to 45764244565):
#
#   | leg              | race used     | of 3000s |
#   |------------------|---------------|----------|
#   | macos-15         | 2164s – 2693s | 72–89%   |
#   | ubuntu-24.04     | 1370s – 2109s | 45–70%   |
#   | ubuntu-24.04-arm | 1559s – 1597s | 51–53%   |
#
# and 2766s (92%) on 95ef893's first attempt, the one #1391 records. Five of the eight macOS readings were past the
# 75% warning.
#
# **What grew, read on the leg whose runner does not drift.** The race step's median on ubuntu-24.04-arm, over sixty
# main runs, was 1469s from 2026-11-12 to 2026-11-23 and 1572s from 413bc77 (2026-11-24) on. Per package there,
# `cmd/burroughs` went from 52s on 8988761 to 189s on d5e9a80 and 488s on 413bc77, which added C3's multi-M witness
# (#1345). `internal/component` went from 87s to 305s to 632s with v0.15.0's and v0.16.0's witnesses.
# `internal/spec` stayed between 1366s and 1480s. Packages run beside one another, and `internal/spec` is arm64's
# critical path, so the job grew by much less than its packages did. macOS's race runner is slower, so the same work
# costs it more of the job: its median went 1922s, then 2091s (2026-11-20 to 11-23), then 2370s. Its spread within
# the last eight, at nearly the same work, is 1.24×, and that part is the runner's. **So both of `budget.sh`'s
# causes are present.** The work that grew is multi-agent witness work, which is what this target runs under
# `-race` for, so it stays here; the Phase 4 clauses were relocated for a different reason.
#
# **The rule, applied.** `internal/spec` under `-race` on macos-15 measured **2025.317s** on aa0a0e4 (run
# 45267840455) and 1985.153s on 13f4960 (run 45685675159). That left 50m at **1.48×** the largest completed
# observation. **70m is ≈2.07× 2025.317s**, the multiplier the last amendment chose. The budget moves with it: the
# worst job reading, 2766s, is 66% of 4200s, so the next growth is reported while there is still room.
	@./scripts/budget.sh 4200 race -- $(GO) test -race -timeout 70m -shuffle=on \
		-skip 'TestClause2|TestClause3' ./...

# witnesses — Phase 4's clauses 1–3, which are expensive and have their own budget.
#
# **Two invocations, because the two configurations ask different questions.** Without `-race`, every arm
# runs, including the two verifier-liveness arms that break clause 3's heap deliberately. With `-race`, only
# the arms whose subject is the ENGINE run (clause 3's `world_stopped` / `world_not_stopped`, clause 2 at
# 1/1) — a data race in the engine cannot be what makes a guest's own checksum walk pass or fail, so
# running the guest-logic arms under `-race` buys time and no new question.
#
# **THE PRIMARY CHECK IS `go test -json`, not the clock.** `witnessrun.sh` asserts that each named witness
# emitted a `run` and a `pass` event, that none was skipped, that no witness *subtest* was skipped, and that no
# package result was `(cached)`. Each name is checked on its own, so a witness that is renamed or no longer
# matched fails by name instead of vanishing into a green.
#
# That replaced a wall-clock floor as the primary. The floor was earned honestly — a missing `-count=1` had
# served a cached pass at `0s` — but it is a **proxy**: it measures hardware speed as much as execution, so a
# fast machine trips it with nothing wrong and a slow one could clear a cached run. The condition is directly
# observable, so it is observed. *Measure the condition, not its proxy*, applied to an instrument built an hour
# earlier.
#
# **The floor survives as a secondary backstop that binds only in CI**, where the runners it was calibrated
# against actually run; locally it prints its reading and does not fail.
#
# **`-count=1` is load-bearing, not habit, and it lives in the SCRIPT so no caller can leave it out.** The first version omitted it and `budget.sh` reported
# `witnesses-norace used 0s of 1800s (0%)` — a CACHED pass, in the one job whose whole purpose is to be the
# authority for these witnesses. An unrun command looks exactly like a passing one, and the budget gauge is
# what made the zero visible.
#
# ## THE BUDGET IS PINNED, 2026-09-26, from CI's own numbers on both arches
#
# First measured run of this job (`544b576`), both arches green:
#
#   | arch             | witnesses-norace | witnesses-race |
#   |------------------|------------------|----------------|
#   | ubuntu-24.04     |  96s             | 192s           |
#   | ubuntu-24.04-arm | 135s             | 269s           |
#
# **arm64 is the SLOWER arch for this job, which inverts the expectation the `race` failure set up.** There
# x86-64 timed out while arm64 cleared; here arm64 is ~1.4x slower on both halves. Different populations —
# that job is dominated by `internal/spec` — so neither observation predicts the other, and this is why the
# pin comes from *this* job's measurements rather than from the neighbouring job's reputation.
#
# Pins at **2x the slower arch**, per the rule fixed before the numbers existed:
#
#   witnesses-norace  2 x 135s = 270s      floor 48s  (half of the lowest observed, 96s)
#   witnesses-race    2 x 269s = 538s      floor 96s  (half of the lowest observed, 192s)
#
# (Those first pins stood for one run. See the move below — they are kept here because the record of what was
# pinned from which sample is what makes the move checkable rather than a silent re-tuning.)
#
# **RECHECK AFTER THREE RUNS.** This is one sample per arch, and this Makefile documents a 1.38x spread on
# the slow runner elsewhere — so these pins are a first pin, not a settled one. If a later run widens the
# spread, **the pin moves up with it and is recorded here with its date**, the way the `race` note above now
# carries the 760s that falsified it. A pin that silently absorbs a slower run is a pin that has stopped
# measuring anything.
#
# ### RULE, set 2026-10-01: an engine-default change resets every time floor to PROVISIONAL
#
# Twice an engine change has made this job faster than its own floor. A floor is calibrated against an engine,
# so when the default engine changes the floor is **measuring something that no longer exists** — and failing a
# run on it is a gate asserting a stale property. A floor written `~96` in the invocation below is provisional:
# printed and compared, advisory **everywhere**, with a note saying it is unpinned. It is re-armed by dropping
# the `~` once it has been re-pinned from an observation on the new default.
#
# **The marker is single-quoted in the recipe, and that is not style.** Unquoted, `~96` is a *directory-stack
# reference* in zsh — it fails with `not enough directory stack entries` before the script ever runs. Bash
# leaves it alone, and this file's recipes are bash, so it would have worked here and broken for anyone who
# invoked the script from an interactive zsh. Quoting removes the question.
#
# `witnesses-race` was provisional and is now **RE-ARMED at 29s**, pinned from CI's own observation.
#
# **The forecast and the outcome, both recorded, because the ordering is what makes the pin trustworthy.**
# Before the run: *"local numbers are 22s norace and 29s race; CI's norace came in at 40s and 45s, so the race
# arm is predicted at 53–59s."* Observed on CI: **60s (amd64) and 59s (arm64)**. The shape was right and the
# low end was wrong — arm64 landed exactly on the top of the range and amd64 one second above it. Reported as
# what it is rather than rounded into a hit.
#
# Pinned by this file's rule, half the lowest observed: 59 / 2 = 29.5, taken **down** to **29**, because a floor
# that errs low fails no honest run while a floor that errs high fails every fast one.
#
# The `norace` arm's second observation is 48s (amd64) and 47s (arm64), against the 40s that set its 20s pin.
# The pin does not move: the rule reads from the **lowest** observed, and 40s is still it.
#
# ### MOVED 2026-10-01: the norace FLOOR comes DOWN, because the flip made the engine faster than it assumed
#
# The #835 flip (ADR 0048's 2026-09-30 section) changed the default pairing mechanism, and the witnesses job
# got **~2.4x faster**. Both arches then came in *below* the 48s floor and the job failed — not because a
# witness declined to run, which is what the floor exists to catch, but because the floor was calibrated
# against an interpreter that no longer exists:
#
#   | arch             | before the flip (lowest) | after    |
#   |------------------|--------------------------|----------|
#   | ubuntu-24.04     | 96s                      | **40s**  |
#   | ubuntu-24.04-arm | 96s                      | **45s**  |
#
# Re-derived by this file's own rule — **half of the lowest observed** — so 40s gives a floor of **20s**. It is
# a *first* pin on the new default, one sample per arch, and it carries the same recheck obligation every pin
# here does.
#
# **The TIMEOUT stays at 338s, deliberately.** The rule that set it is 2x the slower arch, which would now give
# ~90s — and lowering a timeout on one sample per arch buys no measurement while taking on a real flake risk.
# The budget line already prints utilisation (13% and 11% on this run), which is the signal a reader needs, and
# a timeout is a bound on the catastrophic case rather than an estimate of the normal one.
#
# **What this episode says about the floor itself.** A time floor is a *proxy* for "the witnesses executed", and
# the #825 work replaced it as the primary check: `witnesses` runs with `go test -json` and asserts the witness
# functions **ran**. That direct check is what caught nothing here, correctly — the witnesses did run. So the
# floor survives as a secondary guard, and this move is the second time it has needed re-deriving from a
# changed engine. A proxy that must be re-pinned every time its subject gets faster is worth keeping only
# while it is cheap; it is, and it stays, with this note so the next person sees the pattern rather than a bare
# number.
#
# ### MOVED 2026-09-26, on the SECOND run, and the recheck condition earned its keep immediately
#
#   | arch             | norace run 1 | run 2     | race run 1 | run 2     |
#   |------------------|--------------|-----------|------------|-----------|
#   | ubuntu-24.04     |  96s         | **169s**  | 192s       | **321s**  |
#   | ubuntu-24.04-arm | 135s         | 138s      | 269s       | 273s      |
#
# **x86-64 nearly doubled while arm64 held still**: a **1.76x** run-to-run spread on one arch, wider than the
# 1.38x documented above for a different job. Two consequences, and the second is the one that matters:
#
#   - the pins move to 2x the slowest OBSERVATION, not 2x the slower arch's first one: **338s** and **642s**;
#   - **which arch is "the slow runner" is not a stable fact.** Run 1 said arm64 (135s vs 96s); run 2 says
#     x86-64 (169s vs 138s). A pin derived from "the slower arch" is therefore derived from a property that
#     changes between runs, and the durable rule is *2x the slowest observation on record*, which is what
#     these numbers now are.
#
# The floors are UNCHANGED at 48s and 96s: they come from the LOWEST observation (96s norace, 192s race), and
# run 2 was slower, not faster. A floor that moved up with a slow run would be a floor chasing the ceiling.
#
# ### THE SAMPLE RECORD, because "the slowest observation ON RECORD" needs a record
#
# The pin rule points at the slowest observation, so the observations have to live somewhere a later reader
# can check — otherwise "on record" means "in whoever last touched this file's memory", which is not a record.
# Dated entries, the way the `race` note above carries its 760s, with the **run ID** so each number is
# traceable to the run that produced it.
#
# **Appended at RECHECK POINTS only, not every run.** A log of every run would be a status file by another
# name, and this project does not keep those; what the rule needs is the samples that moved or confirmed a
# pin.
#
#   | date       | run ID      | arch             | norace | race |
#   |------------|-------------|------------------|--------|------|
#   | 2026-09-26 | 36216184624 | ubuntu-24.04     |   96s  | 192s |
#   | 2026-09-26 | 36216184624 | ubuntu-24.04-arm |  135s  | 269s |
#   | 2026-09-26 | 36219470572 | ubuntu-24.04     |  169s  | 321s |
#   | 2026-09-26 | 36219470572 | ubuntu-24.04-arm |  138s  | 273s |
#
# Slowest on record: **169s** norace, **321s** race — both from run 36219470572 on x86-64, which is what the
# current pins of 338s and 642s are twice. Lowest on record: 96s and 192s, which is what the floors are half
# of. **Third sample still owed** before these pins are treated as settled.
#
# **The FLOOR was the other half, and it is now a SANITY BOUND at 5s.** Chair's ruling, 2026-10-09.
#
# It was earned honestly: this gauge's first real run reported `0s of 1800s (0%)` because the target had
# omitted `-count=1`, and an upper-end warning is structurally unable to see a job that did nothing. But a
# wall-clock floor is a **proxy** for "the tests ran", and `witnessrun.sh` came to assert that condition
# *directly* — each named witness emitting `run` and `pass`, not skipped, not served from cache. Once the
# thing itself is asserted, the proxy is pure cost, and it was: calibrated at 96s/192s halved to 48s/96s and
# later re-pinned to 20s/29s, the race arm then failed **twice in six runs** at ~2s under its 29s number
# (#931 and #934) with every clause test passing, `collected=8`, `mutations=600`, and non-zero deltas on both
# clause-2 arms. A ~1-in-3 red over a 2-second margin, on a condition demonstrably satisfied.
#
# So the floor keeps only the job no direct check covers: catching a run that finished in about a second
# because **nothing executed** — a cache hit the `(cached)` grep somehow misses, or an event parse that
# silently reads nothing. 5s is chosen from that purpose rather than from a measurement: a real run is 24s
# and 27s at the low end here, a no-op run is sub-second, and anything in between is not a number this
# project has an interpretation for. It is deliberately **not** half-the-lowest-observed any more, because it
# is no longer calibrated to a workload — *the floor stopped being a measurement and became an assertion
# about zero.*
#
# Floors are still stated in SECONDS, never as a percentage of the budget — a percentage drifts every time
# the budget moves, and the budget moves for reasons (runner drift, added work) unrelated to how fast the
# work *cannot* be. The upper BUDGET is untouched and still the real calibration: 338s and 642s, twice the
# slowest on record.
witnesses:
	@GO=$(GO) ./scripts/witnessrun.sh witnesses-norace 338 5
	@GO=$(GO) ./scripts/witnessrun.sh witnesses-race 642 5 --race

vet:
	$(GO) vet ./...

# gofumpt via golangci-lint's formatters section — a strict superset of gofmt.
fmt:
	$(TOOL) golangci-lint fmt ./...

# Reports which files gofumpt would change without rewriting them, so it is
# usable on a dirty tree — a `git diff` check here would flag the work in
# progress rather than the formatting. The exit code is the verdict; testing for
# non-empty output instead would also trip on `go: downloading ...` lines when
# the module cache is cold.
#
# **The probe above the verdict is #322**, and it is the mechanism channel this
# gate was missing: `fmt --diff` exits 0 both when the tree is clean and when the
# formatter examined nothing at all, so silence had two meanings and the gate
# reported the flattering one. A verdict channel cannot say whether it looked.
#
# So the formatter is first asked a question whose answer is known: a source with
# a blank line at the top of a function body, which is a gofumpt rule that plain
# gofmt leaves alone. If the reformatted text comes back equal to the input (or
# empty), the tool did not run, did not load its formatters, or is not gofumpt —
# and the tree check below would have passed regardless. `--stdin` is used because
# `fmt --diff --stdin` prints the *formatted source* and exits 0 either way, which
# makes it useless as a verdict and exactly right as a liveness probe.
#
# The two halves are deliberately different instruments: the probe proves gofumpt
# is reachable and opinionated, the `./...` run proves the tree agrees with it.
#
# The probe's stderr goes to a file rather than to `/dev/null`, and its exit status
# is tested on its own line, because **the probe was dropping its own mechanism
# channel** (grave #444): with the stream discarded, a formatter that never started
# was indistinguishable from one that answered unchanged, and this recipe reported
# the second — a visible message naming the wrong cause, while CI's `set -e` copy of
# the same two lines aborted with no message at all. Three outcomes, three messages:
# could not run, ran but is not opinionated, ran and the tree disagrees. The stream
# is suppressed *for the comparison* only, because `go: downloading ...` on a cold
# cache would otherwise be compared against the probe.
fmt-check:
	@probe="$$(printf 'package p\n\nfunc F() {\n\n\tx := 0\n\t_ = x\n}\n')"; \
	err="$$(mktemp)"; \
	if ! got="$$(printf '%s\n' "$$probe" | $(TOOL) golangci-lint fmt --diff --stdin 2>"$$err")"; then \
		echo "fmt-check could not run the formatter at all: it exited non-zero before"; \
		echo "answering the probe, so neither 'formatted' nor 'unformatted' is known."; \
		echo "Its stderr follows (grave #444):"; \
		cat "$$err"; \
		rm -f "$$err"; \
		exit 1; \
	fi; \
	rm -f "$$err"; \
	if [ -z "$$got" ] || [ "$$got" = "$$probe" ]; then \
		echo "fmt-check cannot confirm the formatter ran: a deliberately misformatted"; \
		echo "probe came back unchanged or empty, so the tree check below would report"; \
		echo "'formatted' whether or not gofumpt ever looked at it (#322)."; \
		exit 1; \
	fi; \
	$(TOOL) golangci-lint fmt --diff ./... || { echo "run: make fmt"; exit 1; }

lint:
	$(TOOL) golangci-lint run ./...

vuln:
	$(TOOL) govulncheck ./...

# toolchain-check: the toolchain that actually ran must be the one `go.mod` names.
#
# # Why this is a gate and not a comment
#
# `GOTOOLCHAIN` above makes the versions agree by default; this makes a *disagreement* a stated
# failure. The two are not the same guarantee. An override (`GOTOOLCHAIN=local`), a stale
# environment, a CI change that stops honouring `go-version-file`, or a `go.mod` edit that nothing
# re-reads would each leave the build running one toolchain while the repo named another — and the
# symptom would be a green local gate over a red CI, which is exactly the shape that hid
# GO-2026-6604. A silent superset is the failure mode; naming it is the fix.
#
# It prints the version on success, because *the gate that only speaks when it fails leaves a reader
# guessing what it checked*. `make ci`'s own summary quotes this line.
#
# Derived from `go.mod` on both sides — the expected version from the `toolchain` directive, the
# actual from `go version` — so neither is typed here. A gate that hardcoded either would be the
# second source of truth this exists to prevent.
.PHONY: toolchain-check
toolchain-check:
	@want="$(GO_TOOLCHAIN)"; \
	if [ -z "$$want" ]; then \
		echo "toolchain-check: FAIL — go.mod has no 'toolchain' line."; \
		echo "  That line is the one place the version is written, and the Makefile exports"; \
		echo "  GOTOOLCHAIN from it. Without it every machine runs whatever is installed, which is"; \
		echo "  the gap GO-2026-6604 exposed. Add e.g. 'toolchain go1.26.9'."; \
		exit 1; \
	fi; \
	got="$$($(GO) version | awk '{print $$3}')"; \
	if [ "$$got" != "$$want" ]; then \
		echo "toolchain-check: FAIL — ran under $$got, but go.mod names $$want."; \
		echo "  GOTOOLCHAIN is currently '$${GOTOOLCHAIN:-<unset>}'."; \
		echo "  A local gate green on one toolchain says nothing about CI on another: that is how"; \
		echo "  GO-2026-6604 stayed invisible here while CI reported it. Unset any GOTOOLCHAIN"; \
		echo "  override and re-run, or change go.mod's toolchain line if the bump is intended"; \
		echo "  (a toolchain bump is its own gated PR)."; \
		exit 1; \
	fi; \
	echo "toolchain-check: $$got, matching go.mod's toolchain line"

# The unreachable-error grave (#3) promoted to a tool. Every finding is a
# classification question to answer: declared-and-tracked passes, silent fails.
#
# The allowlist is empty, and that is a state worth naming. It held exactly one
# entry — reader.u64, tracked in #19 — from the tooling-gates PR until #36 gave
# limits min/max their true 64-bit width and made it reachable. That is the
# placeholder discipline's intended ending: a deferral retired by a production
# caller, not by an allowlist entry outliving the reason for it. An entry left here
# after its subject became reachable would license the next regression silently,
# which is the suppression-wearing-a-disguise shape the target exists to catch.
#
# **The status is checked, and reading the output alone was grave #544.** This was
# `out="$$(... 2>/dev/null || true)"` followed by an emptiness test. Reading the
# *output* is right — `deadcode` puts findings on stdout and exits 0 either way,
# measured — but `|| true` deleted the only channel that says whether the question
# was asked, so **an empty capture was this gate's spelling of "no dead code"**. A
# flag rename of the kind a toolchain bump produces (`-tests` for `-test`) exits 2
# with `flag provided but not defined` on stderr, and the gate printed one blank
# line and passed. Same shape as a skip: it agreed by asking nothing.
#
# The two channels are now split rather than merged, which is why stderr goes to a
# file instead of into `$$out`: findings are the verdict, the status is the
# mechanism, and `go: downloading ...` on a cold cache is neither. Stderr is
# printed only on the mechanism failure, where it is the whole diagnosis.
#
# **`-e` is absent here and that is what makes the repair expressible.** ci.yml's
# copy of this script was deleted rather than fixed: under that workflow's
# `bash -e` the failing assignment kills the step before `status` can be read, so
# the identical repair prints nothing and exits 2 — grave #539 exactly, measured in
# both shells. *Text mirrors are not failure-behaviour mirrors*, so the step calls
# this target. The cost is the `::error::` annotation, stated rather than found later.
deadcode:
	@err="$$(mktemp)"; \
	out="$$($(TOOL) deadcode -test ./... 2>"$$err")"; status=$$?; \
	if [ "$$status" -ne 0 ]; then \
		echo "deadcode exited $$status without reporting, so an empty finding list is not a"; \
		echo "clean bill of health — the tool did not run (grave #544). Its stderr:"; \
		cat "$$err"; rm -f "$$err"; exit 1; \
	fi; \
	rm -f "$$err"; \
	printf '%s\n' "$$out"; \
	filtered="$$(printf '%s\n' "$$out" | grep -v '^$$' || true)"; \
	if [ -n "$$filtered" ]; then \
		echo "unreachable code with no tracking issue:"; printf '%s\n' "$$filtered"; exit 1; \
	fi

# Local fuzzing. Corpora seed from testdata/spec, so run spec-tests first.
# FUZZTIME overrides the budget: make fuzz FUZZTIME=5m
#
# Wall clock here is deliberate, and the contrast with CI's executions budgets
# (#28) is the whole point of naming it. This target's purpose is "fuzz until I
# get bored", an interactive one whose unit genuinely *is* time; CI's purpose is
# "ask a fixed number of questions", whose unit is executions. Same flag, two
# purposes, so two units. Accepts either form — FUZZTIME=2000000x works.
FUZZTIME ?= 30s
fuzz:
	$(GO) test ./internal/binary/ -run XXX -fuzz FuzzDecodeModule -fuzztime $(FUZZTIME)
	$(GO) test ./internal/binary/ -run XXX -fuzz FuzzULEB -fuzztime $(FUZZTIME)
	$(GO) test -tags burroughs_nocmlane ./internal/spec/ -run XXX -fuzz FuzzWastLexer -fuzztime $(FUZZTIME)
	$(GO) test -tags burroughs_nocmlane ./internal/spec/ -run XXX -fuzz FuzzParseNodeProgress -fuzztime $(FUZZTIME)
	$(GO) test ./internal/binary/ -run XXX -fuzz FuzzConstExprProgress -fuzztime $(FUZZTIME)
	$(GO) test ./internal/text/ -run XXX -fuzz FuzzLexerProgress -fuzztime $(FUZZTIME)

# benchstat or it didn't happen (decision 0005): n=10 and a p-value, or no claim. **A
# p-value exists only for a comparison, and this target runs one arm** — so it cannot
# supply one, and it now says so instead of implying otherwise.
#
# It used to imply otherwise, in three lines. It wrote a hardcoded `new.txt`, so a
# two-arm A/B driven through it overwrote arm A with arm B and the caller ended with one
# file; it printed the old-vs-new comparison as a *suggestion* that nothing ran and no
# rule in this tree produced an `old.txt` for; and it then ran `benchstat` over that
# single file, which prints per-row summaries with no comparison and no p-value. The
# target demanding a p-value ran the one benchstat invocation that cannot print one —
# the defect stated as the rule, in the instrument whose whole purpose *is* the rule —
# and the overwrite produced byte-identical arm logs from differing binaries on janus
# (grave #612).
#
# Two arms go through `ab` below. What is repaired here is the single-arm path: the log
# is named after the rev it was built from rather than after a fixed word, an existing
# log is never overwritten, and the closing text names what one arm can and cannot say.
BENCHCOUNT ?= 10
BENCHPKG ?= ./internal/interp/...
BENCHREV = $(shell git describe --always --dirty --exclude '*' 2>/dev/null || echo unknown)
BENCHOUT ?= bench-$(BENCHREV).txt
bench:
	@test ! -e "$(BENCHOUT)" || { \
		echo "$(BENCHOUT) already exists."; \
		echo "Refusing to overwrite it: a fixed output name is how one arm's log became the other's"; \
		echo "(grave #612). Remove it, or pass BENCHOUT=<file>."; \
		exit 1; \
	}
	$(GO) test $(BENCHPKG) -run XXX -bench . -count=$(BENCHCOUNT) | tee "$(BENCHOUT)"
	@echo
	@echo "One arm, n=$(BENCHCOUNT), written to $(BENCHOUT). What follows is a per-row summary:"
	@echo "there is no comparison in it and no p-value, so no performance claim can cite it."
	@echo "For a claim, run the two-arm protocol:"
	@echo "  make ab AB='--pkg <pkg> --base <rev> --head <rev>'"
	@$(TOOL) benchstat "$(BENCHOUT)"

# The two-arm A/B, executing grave #552's protocol rather than asking each caller to
# re-derive it: arms compiled to binaries up front, their hashes checked distinct, one
# `-count=1` round per arm per round with the slots rotated, and benchstat over two named
# files so every row carries a p-value. Eight ADRs hand-rolled those four steps because
# nothing in the tree could run them, which is how a broken `bench` sat beside eight
# correct measurements without anything contradicting it.
#
# The rounds are driven from out here because they cannot be driven from within: `go test`
# does not interleave two benchmark rows in one binary — `-count=N` runs each benchmark N
# times consecutively, and `-shuffle=on` permutes the blocks once (measured, grave #612).
# Sequential arms make run order a confounder perfectly correlated with the arm.
AB ?=
ab:
	@test -n "$(AB)" || { \
		echo "usage: make ab AB='--pkg ./internal/interp/membench --base main --head HEAD'"; \
		echo "       make ab AB='--pkg ./internal/interp/growbench --base main --head HEAD --null --graft'"; \
		echo "  --graft is what you want whenever the benchmark was written alongside the change:"; \
		echo "  it puts head's copy of the package on every arm, so only the code under test differs."; \
		echo "see scripts/ab.sh --help for the full argument list and what each step is there for."; \
		exit 1; \
	}
	./scripts/ab.sh $(AB)

# The same two runs on shared lab hardware, through that host's pueue queue. See CLAUDE.md's
# "Running tests and benchmarks on lab hardware" for the fleet table and the group semantics;
# the short version is that those boxes carry several projects at once and an unqueued run
# lands on top of whatever is measuring, which both projects then read as divergence in their
# own numbers.
#
# **`bench` and `ab` above are deliberately left local and unqueued.** They run on this dev
# box, which is not lab hardware and not anyone else's measurement slot, so queueing them
# would buy nothing and cost a round trip. The queue governs runs on the *shared* machines.
#
# LABHOST is not a guess. `janus.local` is this repo's own recorded default — the value
# scripts/xcheck-amd64.sh has carried since it was written, and the host named in the
# `verdict from NATIVE x86_64` lines that ADRs 0054, 0058 and 0061 cite, so changing it would
# silently break comparability with every landed x86-64 figure. Override with LABHOST=<host>;
# CLAUDE.md's fleet table says which hosts have a `measured` slot and which are build-only.
LABHOST ?= janus.local
LABTEST ?= go test ./...

# Measured, so `measured`: the whole two-arm protocol goes over as ONE queued task. Not one
# task per arm or per round — another project's job interleaving between rounds is exactly the
# confounder grave #552's interleaving exists to remove, and per-arm tasks would additionally
# give the arms differing provenance, which benchstat answers by splitting the table and
# dropping the p-value.
lab-ab:
	@test -n "$(AB)" || { \
		echo "usage: make lab-ab AB='--pkg ./internal/interp/membench --base main --head HEAD'"; \
		echo "  runs the two-arm protocol on $(LABHOST) in its 'measured' group, as one task."; \
		echo "  same arguments as 'make ab' — see scripts/ab.sh --help."; \
		exit 1; \
	}
	XCHECK_HOST=$(LABHOST) XCHECK_GROUP=measured ./scripts/xcheck-amd64.sh ./scripts/ab.sh $(AB)

# Unmeasured, so `build`: nothing this produces is a figure, and `build` is wide, so it waits
# on other compiles rather than on the box's measurement slot.
lab-test:
	XCHECK_HOST=$(LABHOST) XCHECK_GROUP=build ./scripts/xcheck-amd64.sh $(LABTEST)

# ADR 0196's cross-engine harness (B2 of #1845, #1849). `xbench` builds Set P and checks every arm's output
# against its oracle on this box, and times nothing, so it is unqueued like `ab`. `lab-xbench` is the
# measurement: the whole of scripts/xbench.sh — build, check, every round on every arm, benchstat — as ONE
# task in janus's `measured` group, for lab-ab's reason. XBENCH passes its arguments, e.g. XBENCH='--rev
# <sha>'. janus has no network, so the copied tree must hold the Game (scripts/game-fetch.sh) and that
# host's wasmtime archive; scripts/xbench.sh's header says where.
XBENCH ?=
xbench:
	./scripts/xbench.sh check $(XBENCH)

lab-xbench:
	XCHECK_HOST=$(LABHOST) XCHECK_GROUP=measured ./scripts/xcheck-amd64.sh ./scripts/xbench.sh run $(XBENCH)

# ADR 0199's thread-scaling run (C1 of #1845, #1853), the same pair for one fork-built module at GOMAXPROCS 1, 2,
# 4 and 8, and at 8 on one host core where taskset exists. `xthreads` checks every arm's output and mark against
# stock Go's native build, and times nothing. `lab-xthreads` is the measurement, as ONE task in janus's `measured`
# group. The copied tree must hold the Game (scripts/game-fetch.sh), for its expected outputs.
XTHREADS ?=
xthreads:
	./scripts/xthreads.sh check $(XTHREADS)

lab-xthreads:
	XCHECK_HOST=$(LABHOST) XCHECK_GROUP=measured ./scripts/xcheck-amd64.sh ./scripts/xthreads.sh run $(XTHREADS)

# The engine/instrument ratio every PR's Board line quotes (#117). RATIO defaults to
# the trailing window; pass a rev or a range for one PR:
#   make ratio RATIO=HEAD              make ratio RATIO="--window 6 <rev>"
#
# **Not part of `check`, deliberately.** #117 measured this figure and ruled it a quoted
# context number rather than a bound — it is dominated by PR size, so any threshold on it
# is a threshold on diff length. A target makes the command reachable; a `check`
# dependency would make it a gate, which is the thing the ruling declined.
RATIO ?= --window 6
ratio:
	@./scripts/ratio.sh $(RATIO)

# Every citation a diff adds must resolve to the artifact it names: `#NNNN` to a real issue or
# PR, `decision NNNN` to a `docs/decisions/` file, `grave #N` to something actually labelled
# `type:grave`. Two guessed numbers reached a working tree in consecutive PRs and both were saved
# by luck; the script's header carries the rest.
#
# **Also not part of `check`, but for a different reason than `ratio` above.** The issue half
# needs the network, and `check` must stay green on a fresh clone with no `gh` and no token —
# wiring it in would make the default gate fail for people with no citation problem, which is how
# a gate gets worked around. So the split is deliberate and stated: this target is the *local*
# face, runnable on demand, and `.github/workflows/ci.yml`'s `citations` job is where the verdict
# is **binding**, because CI is where the network exists and where the answer gets recorded. A
# pre-push hook would have been the third option and is the wrong one — `--no-verify` leaves no
# trace that it was skipped, and *a skip is not a verdict*. (Scoping: Scott, PR #285 relay.)
#
#   make cite                       # base `main` against the working tree
#   make cite CITE="<base> <head>"  # an explicit range, e.g. a PR's merge base to its tip
SPACE_BASE ?= origin/main
CITE ?= --worktree main
cite:
	@./scripts/citecheck.sh $(CITE)
	@$(MAKE) --no-print-directory refcite
	@$(MAKE) --no-print-directory triagecheck
	@$(MAKE) --no-print-directory limitcheck
	@$(MAKE) --no-print-directory markercheck
	@$(MAKE) --no-print-directory ratiocheck

# limitcheck — every issue the newest release block cites under Known limits is still open (the chair's second
# ruling of 2026-10-24, after v0.8.0 and v0.9.0 listed #830 as open after v0.7.0 fixed it). It checks only while a
# cut is in progress, meaning `[Unreleased]` holds no entries. The cut procedure runs it with LIMITCHECK=--force.
# An unreadable tracker is a failure, never a pass.
limitcheck:
	@./scripts/limitcheck.py $(LIMITCHECK)

# markercheck — the README's *Written against `vX.Y.Z`* marker names the release being cut (the chair's fifth
# ruling of 2026-10-28, item 4b, #1170). It checks exactly when limitcheck does, by the same test: during a cut, so a
# release PR fails until the front door's status has been re-read and its marker moved. MARKERCHECK=--force in the
# cut procedure.
markercheck:
	@./scripts/markercheck.py $(MARKERCHECK)

# ratiocheck — a PR body's quoted ratio equals what `scripts/ratio.sh` prints for the PR's merge base..head
# (the chair's ruling of 2026-10-17, after a stale substitution file carried #1038's figure into #1039's
# body). `make ratiocheck PR=<n>` checks PR n; with no PR it checks an open PR whose head is HEAD, and says
# so when there is none. Fill a draft with `scripts/ratiocheck.sh fill <body-file>`, which computes and
# substitutes in one step.
ratiocheck:
	@./scripts/ratiocheck.sh $(if $(PR),--pr $(PR))
# triagecheck — every issue in the Windows triage map (`.github/windows-triage.tsv`) is still open (the
# chair's order of 2026-10-17, which moved the map into the tree as data). A closed issue means a row is
# stale; a fetch that fails is a failure, never a pass. `ciwatch.sh` reads the map (#1037): an unmapped
# failing name in the windows run fails its verdict.
triagecheck:
	@./scripts/triagecheck.sh

# refcite — every citation into the Canonical ABI reference names a symbol that exists at its pin (the chair's
# ruling of 2026-10-17). Line numbers rot on every pin move: three of five spot checks of the 2bed77e→2e7895c
# remap were wrong. Its domain is the WHOLE tree rather than a diff, because a pin move breaks citations on
# lines nobody touched — the Makefile's CANON_PIN line is the only line that changes. A live citation resolves
# at CANON_PIN; a record (an ADR, a released CHANGELOG entry) names the pin it read, from CANON_RECORD_PINS.
#
# It also keeps docs/upstream/negative-claims.tsv, the negative claims about the reference that no symbol
# resolves (the chair's third ruling of 2026-10-20, #1040). A pin move re-reads every row there and sets its
# read_at; until then this target fails.
#
# The interpreter is uv's exact CANON_PYTHON here. CI has no uv and sets REFCITE_PY to the runner's
# `python3 -I`: the check needs only `ast`, and the vendored head parses on 3.12, 3.13 and 3.14 (measured).
CANON_VENDOR := internal/component/canon/gen/vendor
CANON_RECORD_PINS := 2bed77e4228841c1d2721996d3ecc169ff96b158 2e7895c76905cd3fb7e6be4ac632258972b1f688
REFCITE_PY ?= uv run --no-project --managed-python --python $(CANON_PYTHON) python3 -I
refcite:
	@$(MAKE) --no-print-directory canon-ref
	@$(REFCITE_PY) scripts/refcite.py --pin $(CANON_PIN) $(foreach p,$(CANON_RECORD_PINS),--record-pin $(p)) \
		--vendor $(CANON_VENDOR) --negative-claims docs/upstream/negative-claims.tsv

# canon-ref — vendor `definitions.py` at CANON_PIN and at each record pin, named by SHA so a file can never be
# read as another pin's. Fetched once per SHA: a commit's raw file is immutable. Into a temp name first, so a
# failed fetch leaves nothing a later run would accept.
canon-ref:
	@mkdir -p $(CANON_VENDOR)
	@for sha in $(CANON_PIN) $(CANON_RECORD_PINS); do \
		f=$(CANON_VENDOR)/definitions-$$sha.py; \
		test -s $$f && continue; \
		curl -fsSL "https://raw.githubusercontent.com/WebAssembly/component-model/$$sha/design/mvp/canonical-abi/definitions.py" \
			-o $$f.part && mv $$f.part $$f || { rm -f $$f.part; echo "canon-ref: FAIL fetching $$sha" >&2; exit 1; }; \
	done

# spacecheck — a double space between two word characters is refused, because it is the signature of a
# backtick executed away by an unquoted shell string. Three losses in one session earned a mechanism rather
# than a resolution to be careful; the script carries their transcripts and its own false-positive class.
#
# **Two invocations, two populations**, which is citecheck's and closecheck's shape for the same reason: the
# added lines of docs and PROVENANCE files, and the commit MESSAGES in the range. Neither hides the other.
#
# `make hooks` installs the commit-msg hook that runs the message half locally, before a bad message is ever
# written down. The hook is the mechanism; `git commit -F` from a quoted heredoc is the habit.
space:
	@./scripts/spacecheck.sh --worktree $(SPACE_BASE)
	@./scripts/spacecheck.sh --range-msgs $(SPACE_BASE) HEAD

hooks:
	@git config core.hooksPath .githooks
	@echo "hooks: core.hooksPath -> .githooks (commit-msg installed)"

# closecheck — no PR body or commit message may close an issue by keyword (grave #314).
#
# A **separate script from citecheck.sh, not a fourth phase inside it**, and the reason is the
# population rather than the subject. citecheck.sh scans the lines a *diff adds*; this scans
# *commit messages and the PR body*, which are not in the diff at all. Folding them would give one
# tool two domains and one printed coverage line that could not describe either honestly — the
# opposite of the rule that put the domain line there. Same revision grammar, so the two read as
# siblings.
#
# Local face only, on `cite`'s scoping ruling: the `--pr` half needs the network, so CI is where
# the verdict is binding.
#
# The `--body` form is the offline half of that split, ordered by Scott on the #396 report: a body is
# a file before it is a PR, so the file can be scanned before the push instead of the PR after it.
# `--pr` remains the binding form because it also covers the title.
#
#   make close                       # commit messages on this branch, base `main`
#   make close CLOSE="--pr 313"      # the PR title and body; needs gh
#   make close CLOSE="--body pr.md"  # a body before it is a PR, offline
CLOSE ?= --worktree main
close:
	@./scripts/closecheck.sh $(CLOSE)

# blockercheck — a litmus case's `Status: blocked — #N` whose #N is CLOSED is stale (recon #742, F1).
# A separate sweep, NOT a phase of `make check`, for closecheck's reason: it queries issue state over the
# network and `make check` is hermetic. Reports; it does not edit — a stale case's registration is
# corrected in that case's own PR.
blockercheck:
	@./scripts/blockercheck.sh

# The engine module only. Deliberately NOT tools/go.mod: a tool modfile has no
# packages of its own, so tidy pulls in the tools' transitive test dependencies
# and — via the module proxy — adds this very repo as a requirement of its own
# tooling (`require github.com/scttfrdmn/burroughs v0.0.1`). `go get -tool` is
# what maintains that file. Verified the hard way; see decision 0005.
tidy:
	$(GO) mod tidy

spec-tests:
	./scripts/fetch-spec-tests.sh

# The upstream WASI 0.3 suite: wasi-testsuite's wasm32-wasip3 tests at a pinned commit, the oracle
# cmd/burroughs's wasip3 lane drives the CLI against (ADR 0169). Its own target and its own `rev=`
# for threads-ref's reason: the pins are independently dated.
wasi-tests:
	./scripts/fetch-wasi-tests.sh

# The upstream component-model suite: WebAssembly/component-model's `test/` at a pinned commit, read
# by the component text reader's cross-check and by the component-model lane (ADR 0171). Its own
# target and its own `rev=` for threads-ref's reason.
cm-tests:
	./scripts/fetch-cm-tests.sh

# The reference interpreter — the authority for accept-direction facts the suite
# cannot falsify (decision 0007). Not needed to build or to run the board; needed to
# generate and drift-check the opcode table.
spec-ref:
	./scripts/fetch-spec-ref.sh

# The threads proposal's reference interpreter — the *second* authority pin (ADR 0007's
# 2026-08-28 amendment). Separate from spec-ref rather than folded into it: the pins are
# independently dated so drift in one is never silently absorbed by the other, and a
# single target running both fetches would make one `make` invocation move two pins.
#
# The threads proposal was never merged into the core spec, so at bdd7164 all nine files
# spec-ref licenses contain zero occurrences of `atomic` and zero of `shared`. Everything
# contract §§2-5 needs is behind this target and nowhere else.
threads-ref:
	./scripts/fetch-threads-ref.sh

# The stack-switching proposal's reference interpreter and its four vectors — the *third* authority
# pin (ADR 0007's 2026-12-05 amendment, H1 of the v0.19.0 plan). Its own target and its own `rev=`
# for threads-ref's reason. Listed after `spec-tests` wherever both run: the vectors are copied into
# the suite's checkout (`testdata/spec/proposals/stack-switching/`), a directory that checkout does
# not have at de54fd2, so the copy is untracked there and is the lane's population alone.
stack-switching-ref:
	./scripts/fetch-stack-switching-ref.sh

# Regenerate the Canonical ABI differential fixtures from the pinned reference model (ADR 0084, slice 2).
# It fetches `definitions.py` @ the pin into a gitignored vendor dir and drives it over gen/cases.json.
# Run offline when the cases or the pin change; the output (testdata/fixtures.json) is committed and CI
# compares to it with no Python in the loop — the wabt precedent (`spec-images`), so BURROUGHS_NO_SKIP=1
# passes with no interpreter present.
# Moved to fcdecfa3 from 2e7895c on 2026-12-14, by the v0.22.0 plan (#1687, approved by Scott in plan mode that
# day), so the model is read at the pin of the component-model suite (scripts/fetch-cm-tests.sh). The suite's async
# rows encode 25 upstream commits that 2e7895c predates (#1689). Every canon fixture regenerated byte-identically
# but for its `pin` field. The previous move, to 2e7895c from 2bed77e on
# 2026-10-17, was the chair's ruling of that date. It needs Python >= 3.14, because it uses deferred annotations,
# so the interpreter is named exactly: CANON_PYTHON.
CANON_PIN := fcdecfa312c904f46546ab9bc68a686a5c4157f9
CANON_PYTHON := 3.14.8
canon-fixtures:
	@mkdir -p internal/component/canon/gen/vendor
	curl -fsSL "https://raw.githubusercontent.com/WebAssembly/component-model/$(CANON_PIN)/design/mvp/canonical-abi/definitions.py" \
		-o internal/component/canon/gen/vendor/definitions.py
	cd internal/component/canon/gen && uv run --no-project --managed-python --python $(CANON_PYTHON) python3 gen.py > ../testdata/fixtures.json
	@echo "regenerated internal/component/canon/testdata/fixtures.json from definitions.py @ $(CANON_PIN)"

# Regenerate the canon built-in table from `Binary.md` at the SAME pin (#771, ADR 0092). Spec facts only —
# opcode, name, proposal marker — because Burroughs' status per built-in is authored in Go beside the witness
# that compares the two; generating the status from the engine would make that comparison vacuous.
#
# Shares CANON_PIN with `canon-fixtures` deliberately: the two read different files from one revision, and a
# pin that could differ between them is a pin that will. The witness asserts the table's recorded pin equals
# this variable, so bumping CANON_PIN without re-running this target fails the suite rather than going unread.
#
# `definitions.py` is NOT the authority for this table and the difference is measured: at this pin it defines
# 44 `canon_*` functions against Binary.md's 47 productions, missing exactly the three 🧵② shared-everything
# -threads forms. The binary grammar is what a decoder must be total over, so the grammar is what is read.
canon-builtins:
	./scripts/gen-canon-builtins.py "$(CANON_PIN)" > internal/component/testdata/canon-builtins.tsv
	@echo "regenerated internal/component/testdata/canon-builtins.tsv from Binary.md @ $(CANON_PIN)"

# Regenerate the opcode table from the vendored reference (decision 0007). The output
# is committed, so this is run when the pin moves, not on every build.
opcodes: spec-ref threads-ref stack-switching-ref
	$(GO) run ./internal/gen/opcodegen/cmd/opcodegen -o internal/binary/optable.go
	@echo "regenerated internal/binary/optable.go"

# Condition 4 of 0007: re-extract from the pinned reference and assert the committed
# table still agrees. Drift becomes a build failure rather than a diff nobody ordered.
#
# Its own target rather than part of `check`, for the same reason `conformance` is:
# `check` must pass on a fresh clone with nothing vendored, and this needs
# third_party/spec. $(STRICT) is the point — without it the drift check would *skip*
# when the reference is absent, reporting agreement with an authority it never read,
# which is the #29 grave in a code generator. CI runs it, so it is not optional.
#
# The whole package rather than a -run list of test names: an enumeration is a sample,
# so a control added later would silently not run here, and the gate would quietly
# narrow while still reporting green. -count=1 because a cached result is a verdict
# about a previous tree.
#
# Two guards since the table is composed, for keyword-drift's reason: the extraction reads
# *both* pins' decoders, so a tree holding only the core pin fails on a `refPins` walk whose
# message is about vacuity, and sends the reader to re-run the target they already ran. Which
# pin a recipe needs is not a fact the recipe can infer — it is stated, per pin.
#
# The stack-switching pin is guarded too, because its clause is composed into the committed table
# (since D1, #1525, released it): the generator extracts it on every run, so a tree without it
# fails on that read. Before D1 the clause was held (opcodegen's clause.held) and was still read.
opcode-drift:
	@if [ ! -f third_party/spec/interpreter/binary/decode.ml ]; then \
		echo "reference not vendored; run: make spec-ref"; exit 1; \
	fi
	@if [ ! -f third_party/spec-threads/interpreter/binary/decode.ml ]; then \
		echo "threads reference not vendored; run: make threads-ref"; exit 1; \
	fi
	@if [ ! -f third_party/spec-stack-switching/interpreter/binary/decode.ml ]; then \
		echo "stack-switching reference not vendored; run: make stack-switching-ref"; exit 1; \
	fi
	$(STRICT) $(GO) test -v -shuffle=on -count=1 ./internal/gen/opcodegen/

# Regenerate the gate census: every accepted arm of the opcode table with the gate
# governing it (decision 0012, #91).
#
# **No corpus dependency, and that is the interesting part.** Unlike `opcodes` and
# `keywords`, both inputs are already committed — optable.go (generated) and gatemap.go
# (hand-authored) — so this runs on a fresh clone with nothing vendored, and its drift
# check is therefore part of `check` rather than a separate `conformance`-style target.
# A control whose inputs are in the tree should gate every commit; one whose inputs are
# fetched cannot.
#
# The flip side of the same coin: `make opcodes` can now move the census, so the two are
# run together when the pin moves. That coupling is intended — an arm arriving upstream
# inside a whole-region gate range is exactly the event #91 filed, and a census the
# regeneration does not touch would be the staleness defect of #87 in a golden file.
# The wat2wasm reference corpus for #67's half 2. Regenerated deliberately and rarely: the point of committing
# the oracle's output is that no test path calls the oracle, so this target exists to be run when the suite pin
# moves and at no other time. Needs wabt on PATH; the control does not.
watref:
	$(GO) test ./internal/spec/ -run TestEncodedModulesMatchTheReference -update-watref -count=1 -v

gate-census:
	$(GO) test ./internal/binary/ -run TestGateCensusIsClassifiedArmByArm -update-census -count=1
	@echo "regenerated internal/binary/testdata/gate-census.txt"

# The `claudemd-ledger` target stood here: a golden per-entry byte ledger over CLAUDE.md's
# index entries, re-based whenever a recall key moved. It is retired with the rest of the
# index economy (Scott's directive, the four-workstream brief) — CLAUDE.md is a brief and a
# pointer page now, and a per-entry byte budget over a page of pointers rations nothing.
# `internal/testenv/laws_test.go` carries the account of what dissolved and what was
# re-pointed instead.

# Regenerate the wat keyword table from the same vendored reference, one grammar over
# (decision 0009). Same shape as `opcodes` above and deliberately not folded into it:
# two authorities (decode.ml, lexer.mll), two extractors, two committed tables, and a
# single target would make "regenerate the binary table" and "regenerate the text table"
# indistinguishable in a log and in a diff.
keywords: spec-ref threads-ref stack-switching-ref
	$(GO) run ./internal/gen/keywordgen/cmd/keywordgen -o internal/text/keywords.go
	@echo "regenerated internal/text/keywords.go"

# The keyword table's drift check — 0007's condition 4 in the wat grammar, and the
# reason the table is allowed to be a committed artifact at all.
#
# Two guards, not one, and the second is a finding rather than caution. keywordgen's
# tests read *both* corpora: lexer.mll for the extraction, and one suite vector
# (obsolete-keywords.wast) for the citation check that proves the eleven mnemonics this
# table omits are the eleven the suite asks about. Under $(STRICT) a missing suite file
# is a hard failure, so guarding only the reference would send a reader to `make
# spec-ref` for an absence `make spec-tests` fixes. Same lesson as ci.yml's vendoring
# order: which package needs which corpus is not a fact a recipe can infer, so each
# recipe states its own preconditions.
#
# Whole package, -count=1, $(STRICT): see opcode-drift above for each. Scoped to the
# generator package rather than ./internal/text/... for opcode-drift's symmetry — this
# target owns the *table's* agreement with the authority, and widening it to every future
# text package would make an unrelated failure read as reference drift.
keyword-drift:
	@if [ ! -f third_party/spec/interpreter/text/lexer.mll ]; then \
		echo "reference not vendored; run: make spec-ref"; exit 1; \
	fi
	@if [ ! -f third_party/spec-threads/interpreter/text/lexer.mll ]; then \
		echo "threads reference not vendored; run: make threads-ref"; exit 1; \
	fi
	@if [ ! -f third_party/spec-stack-switching/interpreter/text/lexer.mll ]; then \
		echo "stack-switching reference not vendored; run: make stack-switching-ref"; exit 1; \
	fi
	@if [ ! -f testdata/spec/obsolete-keywords.wast ]; then \
		echo "spec suite not vendored; run: make spec-tests"; exit 1; \
	fi
	$(STRICT) $(GO) test -v -shuffle=on -count=1 ./internal/gen/keywordgen/

# Regenerate the wat mnemonic→opcode table (decision 0014). Third generator, and the only
# one that is a *join*: it reads no opcodes of its own, it links the two tables above
# through the reference's own constructor names.
#
# Three sources at one revision — decode.ml, parser.mly, lexer.mll — which is why it depends
# on `spec-ref` like the other two and not on their committed outputs. Reading optable.go's
# *text* would make this a parser of generated Go, and the seam is the extractor's Go types,
# not its emitted source.
#
# Named `opcodes-text` rather than `optable` or `opcodes-wat` because the pair it belongs to
# is (`opcodes`, `opcodes-text`): same fact, two directions — one says what a byte decodes
# to, the other what a mnemonic encodes to.
opcodes-text: spec-ref threads-ref stack-switching-ref
	$(GO) run ./internal/gen/opgen/cmd/opgen -o internal/text/opcodes.go
	@echo "regenerated internal/text/opcodes.go"

# The join's drift check. 0007's condition 4 a third time, and it has a failure mode the
# other two do not: the join can go vacuous *on one side*, so its floors are per-partition
# and the package's tests pin exact counts rather than only floors. A floor of 350 stayed
# green while a regexp silently lost 25 wrapped lexer arms (411 of 436) — see the package's
# TestWrappedArmsAreRead.
#
# Six files across two pins, and the second pin's three are as load-bearing as the first's: the
# join is composed now (#524), so a tree holding only the core pin fails on a `refPins` walk whose
# message is about vacuity and sends the reader to re-run the target they already ran — opcode-drift's
# finding, restated because the same absence reaches this package through three readers rather than
# one. Which pin a recipe needs is not a fact the recipe can infer; it is stated, per pin.
#
# No suite vector is guarded, unlike keyword-drift: this package's tests read none. Each recipe
# states its own preconditions, which is the whole reason that rule exists — an inherited guard
# would send a reader to fix an absence that is not there.
#
# Whole package, -count=1, $(STRICT): see opcode-drift for each.
opcodes-text-drift:
	@if [ ! -f third_party/spec/interpreter/binary/decode.ml ] || \
	    [ ! -f third_party/spec/interpreter/text/parser.mly ] || \
	    [ ! -f third_party/spec/interpreter/text/lexer.mll ]; then \
		echo "reference not vendored; run: make spec-ref"; exit 1; \
	fi
	@if [ ! -f third_party/spec-threads/interpreter/binary/decode.ml ] || \
	    [ ! -f third_party/spec-threads/interpreter/text/parser.mly ] || \
	    [ ! -f third_party/spec-threads/interpreter/text/lexer.mll ]; then \
		echo "threads reference not vendored; run: make threads-ref"; exit 1; \
	fi
	@if [ ! -f third_party/spec-stack-switching/interpreter/binary/decode.ml ] || \
	    [ ! -f third_party/spec-stack-switching/interpreter/text/parser.mly ] || \
	    [ ! -f third_party/spec-stack-switching/interpreter/text/lexer.mll ]; then \
		echo "stack-switching reference not vendored; run: make stack-switching-ref"; exit 1; \
	fi
	$(STRICT) $(GO) test -v -shuffle=on -count=1 ./internal/gen/opgen/

# Regenerate the natural-alignment table (#127). Fourth generator, third reader of lexer.mll,
# and the first whose *values* the suite cannot check at all.
#
# The other three tables are checkable in the reject direction: a wrong opcode or a missing
# keyword makes some vector fail. A wrong natural alignment does not — `align=` is optional in
# the text, the flags byte it defaults into is a legal alignment, and validation rejects only
# *over*-alignment. So a mistyped default yields an image that decodes clean and differs from
# its source in a byte no assert_malformed inspects. That is contract §9 G-3, and it is the whole
# argument for machine-reading these 111 numbers rather than typing them.
#
# **Both pins, and the atomic rows are where the argument is strongest** (#524). For every one of the
# threads pin's 66 mnemonics the natural alignment is also the *only legal* one, an atomic access
# having to be naturally aligned, so a wrong row there is not a slow module but a rejected one.
memarg: spec-ref threads-ref stack-switching-ref
	$(GO) run ./internal/gen/memarggen/cmd/memarggen -o internal/text/memarg.go
	@echo "regenerated internal/text/memarg.go"

# The alignment table's drift check. 0007's condition 4 a fourth time.
#
# Two packages, not one, and the second is the consolidation clause's receipt. `mllex` is the
# shared arm reader all three lexer.mll generators now call — the wrapped-arm shape's third
# occurrence un-froze the tooling, so the substrate moved to one place rather than being avoided
# three times. Its tests are what stand behind every floor in the other three targets: if the
# arm reader silently truncates a wrapped body, memarggen loses rows, opgen loses joins, and
# nothing in either package's own tests would name the cause. A shared reader's drift check
# belongs to whichever target is closest to it, and this is that target.
#
# Only the references are guarded — no suite vector is read, and there is no vector that could be.
#
# Two lexers across two pins, stated per pin: the table is composed now (#524), so a tree holding
# only the core pin fails on a `refPins` walk whose message is about vacuity and sends the reader to
# re-run the target they already ran. Which pin a recipe needs is not a fact the recipe can infer.
#
# Whole packages, -count=1, $(STRICT): see opcode-drift for each.
memarg-drift:
	@if [ ! -f third_party/spec/interpreter/text/lexer.mll ]; then \
		echo "reference not vendored; run: make spec-ref"; exit 1; \
	fi
	@if [ ! -f third_party/spec-threads/interpreter/text/lexer.mll ]; then \
		echo "threads reference not vendored; run: make threads-ref"; exit 1; \
	fi
	@if [ ! -f third_party/spec-stack-switching/interpreter/text/lexer.mll ]; then \
		echo "stack-switching reference not vendored; run: make stack-switching-ref"; exit 1; \
	fi
	$(STRICT) $(GO) test -v -shuffle=on -count=1 ./internal/gen/mllex/ ./internal/gen/memarggen/

# Regenerate the #67 cross-check corpus: independently produced binary images of the suite's
# must-succeed text modules (0011's second appendix, #67 half 2).
#
# **This is the one target that needs a tool the project does not pin, and that is why its
# output is committed.** wabt supplies a statement of what a text module denotes that does not
# come from Burroughs — comparing our encoder to our decoder is one witness talking to itself,
# which 0011 rules inadmissible. So wabt runs *here*, once, and the images plus a provenance
# manifest go into the tree; no test invokes it, CI never sees it, and a fresh clone gets the
# control with nothing fetched and nothing installed. Same posture the generated tables have
# toward the reference interpreter, for the reason #8 states: a non-Go binary in the
# conformance loop is reproducibility debt where the project can least afford it.
#
# No `-drift` sibling, and the asymmetry is deliberate rather than an omission. The other
# generated artifacts are drift-checked because their input is *vendored at a pin a fetch can
# move*, so a committed table can silently stop agreeing with the reference in the tree. This
# corpus's inputs are the suite pin (asserted by the package's own test against
# `gen.PinnedSuiteRev`, so a bump fails the board) and a wabt version the manifest records.
# A drift check would have to install wabt in CI, which is exactly the dependency the
# committed artifact exists to avoid — the check would reintroduce the thing it verifies the
# absence of.
xcorpus: spec-tests
	@command -v wast2json >/dev/null 2>&1 || { \
		echo "wast2json not found; install wabt (brew install wabt)"; exit 1; }
	$(GO) run ./internal/gen/xcorpus/cmd/xcorpus
	@echo "regenerated testdata/xcorpus/ (manifest.json, images.bin)"

# The component text reader's cross-check corpus (ADR 0171), in xcorpus's form and for its reason:
# wasm-tools states what a component's text denotes without coming from Burroughs, so it runs here,
# once, and the images and their manifest are committed. No test invokes it and CI never sees it.
# The generator refuses any wasm-tools but the pinned one (`cmcorpus.PinnedTool`), because a newer
# tool can encode the same text differently. No `-drift` sibling, for xcorpus's reason.
cmcorpus: cm-tests
	@command -v wasm-tools >/dev/null 2>&1 || { \
		echo "wasm-tools not found; install it (cargo install wasm-tools --version 1.258.0)"; exit 1; }
	$(GO) run ./internal/gen/cmcorpus/cmd/cmcorpus
	@echo "regenerated testdata/cmcorpus/ (manifest.json, images.bin)"
