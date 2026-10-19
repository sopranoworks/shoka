#!/usr/bin/env bash
# Fill the benchmark dataset cache the librarian gates read — deliberately, and as often as
# the system reaps it.
#
# # What the cache is
#
# The `mmlu-*` cases in internal/librariansrc/libbench build their haystack out of real
# benchmark corpora fetched from huggingface.co — 6 MMLU categories at 20 rows each,
# 10 QuALITY articles, 10 legalbench rows. `principles/gate-test-acceptance.md` §4 requires
# real downloaded data there and forbids substituting generated text for it, so the corpus
# cannot be committed and cannot be manufactured locally. It lives in a cache under TMPDIR:
#
#   $TMPDIR/shoka-mmlu-cache  $TMPDIR/shoka-quality-cache  $TMPDIR/shoka-legal-cache
#
# # Why it is a script and not something a test does
#
# It used to be filled as a side effect of running the gates: a case's Build reached the
# network and the cache appeared. Two things were wrong with that. The corpus became a
# function of whether the machine had egress at the moment the sweep got there; and an
# absent cache read as a note in a green log rather than as a precondition nobody had met.
# The gates now only READ the cache, they FAIL when it is not there (unless an operator
# declares SHOKA_GATE_ALLOW_SKIP=1), and this script is the only thing that fills it.
#
# # TMPDIR: the fetch and the gate need the same one
#
# The cache goes under $TMPDIR and the gate looks for it under $TMPDIR. That is the whole
# requirement. `/tmp` — what Go's os.TempDir() answers when TMPDIR is unset — is the ordinary
# answer, and it is what this script uses when nothing names another:
#
#   scripts/dev/fetch-bench-datasets.sh
#   go test ./internal/librariansrc/ \
#       -run '^TestLibrarianGate_SubjectReachOnTheFusedRoute$' -count=1 -v -timeout 60m
#
# Name one explicitly if you prefer, and give the same one to both.
#
# # The cache is disposable, and that is the point
#
# It is derived data with a one-command rebuild, and the system reaps it when it reaps it:
# /tmp at boot on most Linux hosts, a sandboxed session's scratch directory with the session.
# Nothing here tries to outlive that, and a directory the system never cleans up would be a
# worse thing to leave behind than a refetch. What makes the impermanence harmless is the
# FAILURE: a gate whose cache is gone does not quietly pass — it fails, naming the eight
# datasets, the directory it looked in, and this command. Expect to run this again. That is
# the design, not a defect in it.
#
# It is safe to re-run: a dataset already cached in full is not re-fetched, and the run
# says which of the eight it downloaded and which were already there.
#
# Exit status is the fetch's: 0 when all eight datasets are cached in full afterwards.

set -euo pipefail

cd "$(dirname "$0")/../.."

# Unset means /tmp, which is what os.TempDir() will answer inside the fetcher and inside the
# gate. Naming it here rather than leaving it implicit is not a policy about where the cache
# should live — it is so the before/after listing below and the Go side are looking at the
# same directory, and so the run says which one it used.
TMPDIR="${TMPDIR:-/tmp}"
export TMPDIR

mkdir -p "$TMPDIR"

echo "=== TMPDIR: $TMPDIR"
echo "=== cache directories, BEFORE"
for d in "$TMPDIR"/shoka-mmlu-cache "$TMPDIR"/shoka-quality-cache "$TMPDIR"/shoka-legal-cache; do
    if [ -d "$d" ]; then
        printf '%s: %s file(s)\n' "$d" "$(find "$d" -maxdepth 1 -name '*.json' | wc -l)"
    else
        printf '%s: ABSENT\n' "$d"
    fi
done

echo "=== fetching"
go run ./cmd/bench-datasets
rc=$?

echo "=== cache directories, AFTER"
for d in "$TMPDIR"/shoka-mmlu-cache "$TMPDIR"/shoka-quality-cache "$TMPDIR"/shoka-legal-cache; do
    if [ -d "$d" ]; then
        printf '%s: %s file(s)\n' "$d" "$(find "$d" -maxdepth 1 -name '*.json' | wc -l)"
        find "$d" -maxdepth 1 -name '*.json' -printf '  %f  %s bytes\n' | sort
    else
        printf '%s: ABSENT\n' "$d"
    fi
done

exit $rc
