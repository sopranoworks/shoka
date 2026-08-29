#!/usr/bin/env bash
# The Go test set, as CI runs it and as a human runs it here.
#
# There is one definition of "the tests" and both callers use it, so that "CI is
# green" and "the gate held on this machine" are statements about the same set
# rather than two sets that drifted apart while nobody compared them.
#
# The set is built with `go list`, never `go test ./...` from the root, for the
# reason the exclusions below give: two of the root module's packages must not be
# run the way the rest are, and `./...` cannot say so.
#
# Usage: scripts/ci/go-test.sh [extra go test flags...]
#   e.g. scripts/ci/go-test.sh -count=1
#
# Exit status is the first non-zero of the three runs; all three always run, so one
# red does not hide the other two.
set -uo pipefail

cd "$(dirname "$0")/../.."

# GOFLAGS is not set here and must not be: a flag that changes what runs belongs in
# the invocation, where the log shows it.
TIMEOUT="${SHOKA_CI_TIMEOUT:-30m}"

fail=0
run() {
  echo "+ $*"
  "$@"
  local rc=$?
  echo "rc=$rc  ($1 ${2:-})"
  [ "$rc" -eq 0 ] || fail=$rc
}

# --- The root module ---------------------------------------------------------
#
# Two packages are held out of this list, each for a stated reason:
#
#   internal/librariansrc — 95 tests, most of them opt-in diagnostics that drive a
#       live model for minutes at a time (see the package's own doc comment). It is
#       NOT dropped: it runs below, narrowed by -run to the tests that are part of
#       the gate rather than of an investigation.
#
#   internal/e2e — one test, which builds the tree and runs the whole Playwright
#       suite inside Docker. It is a browser suite wearing a Go test's clothes, it
#       takes minutes, and CI gives it its own job (.github/workflows/ci.yml, the
#       `e2e` job) so that its failures are legible as browser failures and do not
#       arrive inside a package line. Running it here too would run it twice.
#
# WHAT THIS RUN REACHES, stated because it changes what every result here means
# (2026-08-28).
#
# This list REACHES A BACKEND. The `tests` package holds TestLibrarianE2E_MCP, and
# the three runs below together reach all THIRTEEN rows manifest/always-hold.md §4
# holds — one here, two in the pkg run, ten in the narrowed librariansrc run. That
# was true before this comment and nothing said it, which is exactly the state
# `internal/librariansrc/testdata/ladder.yaml` was written to end: the registry
# names the thirteen and their configuration keys, and
# TestTheOrdinarySuiteSelectsEveryLadderRow (internal/librariansrc) fails if the
# pattern derived below stops selecting one of them.
#
# ON A MACHINE WITH NO BACKEND the red set is the thirteen, each failing on the rung
# it fell off and naming what consequently went unchecked. That is livegate's rule
# and it is the correct output, not a defect of this script; an operator whose host
# genuinely has no local LLM declares SHOKA_GATE_ALLOW_SKIP=1 in the invocation and
# gets skips that still say what they did not check. Nothing here sets that
# variable. The red set does NOT change with this comment — the rows were always in
# the pattern; what changes is that a reader is told.
ROOT_PKGS=$(go list ./... | grep -v -e '/internal/librariansrc$' -e '/internal/e2e$')
echo "root module: $(echo "$ROOT_PKGS" | wc -l) packages (go list, minus internal/librariansrc and internal/e2e)"
run go test -timeout "$TIMEOUT" "$@" $ROOT_PKGS

# --- The pkg module ----------------------------------------------------------
#
# Shoka is three modules joined by go.work — the root, ./pkg, and ./build/frontend
# (a build tool with no tests). `go test ./...` from the root reaches NONE of pkg's
# packages, so a change under pkg/ goes untested unless this second run exists.
run go test -C pkg -timeout "$TIMEOUT" "$@" ./...

# --- internal/librariansrc, narrowed -----------------------------------------
#
# The classification is the FILENAME: *_diag_test.go is an opt-in diagnostic, and
# everything else is part of the gate. Deriving the pattern from the tree rather
# than from a list checked in beside it means a test added tomorrow is in the gate
# tomorrow, instead of being silently absent until someone re-reads the list.
#
# One exception, and it is named rather than pattern-matched: TestReproSynthesisFiller
# lives in a non-diag file but is an opt-in live reproduction (SHOKA_REPRO=1). Left in,
# it would contribute a bare skip — a line that confirms nothing — to every CI log.
#
# THE LADDER ROWS ARE IN THIS PATTERN, DELIBERATELY. Ten of the thirteen are declared
# in non-diag files of this package, so the derivation selects them and this run asks
# the configured backend. Which of them the repository's own test configuration
# ACTIVATES — that is, names the keys for — is printed by TestTheLadderActivationPlan,
# which is itself in this pattern and is entirely offline. A row moved into a
# *_diag_test.go file would leave this pattern silently; that is what
# TestTheOrdinarySuiteSelectsEveryLadderRow is for, and it derives the pattern from
# this script's own text so the two cannot disagree.
LIBSRC_SKIP='TestReproSynthesisFiller'
LIBSRC_PATTERN="^($(
  grep -h '^func Test' $(ls internal/librariansrc/*_test.go | grep -v '_diag_test\.go$') |
    sed 's/^func \(Test[A-Za-z0-9_]*\).*/\1/' |
    grep -v -x "$LIBSRC_SKIP" |
    sort | paste -sd '|' -
))$"
echo "internal/librariansrc -run pattern:"
echo "$LIBSRC_PATTERN"
run go test -timeout "$TIMEOUT" "$@" ./internal/librariansrc/ -run "$LIBSRC_PATTERN"

echo "go-test.sh: exit $fail"
exit "$fail"
