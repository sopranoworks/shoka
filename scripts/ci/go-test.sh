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
# Usage: scripts/ci/go-test.sh [--without-ladder-rows] [extra go test flags...]
#   e.g. scripts/ci/go-test.sh --without-ladder-rows -count=1
#
#   --without-ladder-rows   leave out the ladder rows: the model measurements that ask a real
#       embedder or ranker, named in internal/librariansrc/testdata/ladder.yaml and read from
#       there (no list is written here or in the workflow). CI passes it: a runner serves no
#       model, and Shoka's CI tests Shoka. The rows run in the live scope on the operator's
#       machine. Without the argument the script is unchanged and REACHES the rows, which ask
#       the configured inference server; so it is not run without the argument, on a host or
#       anywhere else, unless the operator is the one running the rows.
#
# Exit status is the first non-zero of the three runs; all three always run, so one
# red does not hide the other two.
set -uo pipefail

cd "$(dirname "$0")/../.."

# The one argument this script reads for itself; everything else goes to go test.
WITHOUT_LADDER=0
GO_TEST_ARGS=()
for arg in "$@"; do
  case "$arg" in
    --without-ladder-rows) WITHOUT_LADDER=1 ;;
    *) GO_TEST_ARGS+=("$arg") ;;
  esac
done
set -- ${GO_TEST_ARGS[@]+"${GO_TEST_ARGS[@]}"}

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
#   internal/librariansrc — 94 tests, 40 of them opt-in diagnostics that drive a
#       live endpoint for minutes at a time (see the package's own doc comment). It is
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
# The root list and the pkg run reach no backend. The narrowed internal/librariansrc run
# below reaches the three ladder rows of the registry (three, since ask_the_librarian stopped
# composing answers: the embedder's reach, the embedder's fused-route reach and the
# cross-encoder's order). That is stated, and pinned: the registry
# `internal/librariansrc/testdata/ladder.yaml` names them and their configuration keys, and
# TestTheOrdinarySuiteSelectsEveryLadderRow (internal/librariansrc) fails if the pattern
# derived below stops selecting one of them.
#
# CI RUNS IT WITH --without-ladder-rows. The rows are measurements of how particular models
# behave and a runner serves none. What they check about Shoka itself - the embeddings and rerank
# wires, the vectors reaching the index and the fused route, the scores becoming the order, a
# failure degrading - is checked by the hermetic TestStandInWire_* tests (internal/librariansrc/
# standin_wire_test.go), which are in the ordinary selection below and so in CI's run.
#
# WITHOUT THE ARGUMENT the run reaches the three rows, and on a machine with no backend they are
# red, each failing on the rung it fell off and naming what consequently went unchecked. That is
# livegate's rule and it is the correct output, not a defect of this script; an operator whose
# host genuinely has no local embedder declares SHOKA_GATE_ALLOW_SKIP=1 in the invocation and
# gets skips that still say what they did not check. Nothing here sets that variable.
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
# THE LADDER ROWS ARE IN THIS PATTERN, DELIBERATELY. All three are declared in non-diag
# files of this package, so the derivation selects them and this run asks the configured
# backend. Which of them the repository's own test configuration
# ACTIVATES — that is, names the keys for — is printed by TestTheLadderActivationPlan,
# which is itself in this pattern and is entirely offline. A row moved into a
# *_diag_test.go file would leave this pattern silently; that is what
# TestTheOrdinarySuiteSelectsEveryLadderRow is for, and it derives the pattern from
# this script's own text so the two cannot disagree.
# No test is excluded by name now (the opt-in live reproduction that was is gone with the
# composed answers it reproduced); the variable stays so the derivation has one place to name
# an exception, and is read by the orchestrator and the pin that holds the two together.
LIBSRC_SKIP=''
# --without-ladder-rows: the rows are the `row:` entries of the registry, read here.
LADDER_ROWS=""
if [ "$WITHOUT_LADDER" -eq 1 ]; then
  LADDER_ROWS=$(sed -n 's/^  - row: *\(Test[A-Za-z0-9_]*\) *$/\1/p' internal/librariansrc/testdata/ladder.yaml)
  if [ -z "$LADDER_ROWS" ]; then
    echo "go-test.sh: --without-ladder-rows found no row in internal/librariansrc/testdata/ladder.yaml" >&2
    exit 2
  fi
  echo "ladder rows left out (read from internal/librariansrc/testdata/ladder.yaml): $(echo "$LADDER_ROWS" | paste -sd ' ' -)"
fi
LIBSRC_PATTERN="^($(
  grep -h '^func Test' $(ls internal/librariansrc/*_test.go | grep -v '_diag_test\.go$') |
    sed 's/^func \(Test[A-Za-z0-9_]*\).*/\1/' |
    { if [ -n "$LIBSRC_SKIP" ]; then grep -v -x "$LIBSRC_SKIP"; else cat; fi; } |
    { if [ -n "$LADDER_ROWS" ]; then grep -v -x -F "$LADDER_ROWS"; else cat; fi; } |
    sort | paste -sd '|' -
))$"
echo "internal/librariansrc -run pattern:"
echo "$LIBSRC_PATTERN"
run go test -timeout "$TIMEOUT" "$@" ./internal/librariansrc/ -run "$LIBSRC_PATTERN"

echo "go-test.sh: exit $fail"
exit "$fail"
