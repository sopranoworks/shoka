#!/usr/bin/env bash
# Fill the benchmark dataset cache the librarian gates read, ahead of the run that needs it.
#
# # What the cache is
#
# The `mmlu-*` cases in internal/librariansrc/libbench build their haystack out of real
# benchmark corpora fetched from huggingface.co — 6 MMLU categories at 20 rows each,
# 10 QuALITY articles, 10 legalbench rows. `principles/gate-test-acceptance.md` §4 requires
# real downloaded data there and forbids substituting generated text for it, so the corpus
# cannot be committed and cannot be manufactured locally. It lives in a cache directory:
#
#   <root>/shoka-mmlu-cache  <root>/shoka-quality-cache  <root>/shoka-legal-cache
#
# # Where <root> is, and how a test finds it
#
# libbench.DatasetRoot(): `~/shoka-measurements/datasets`, or the directory SHOKA_DATASET_DIR
# names. It is NOT under TMPDIR (until 2026-11-04 it was, and /tmp is cleared at boot).
# Tests find it by calling that function; nothing names a path and TMPDIR does not matter.
#
# # What this is for
#
# The live row TestLibrarianGate_SubjectReachOnTheFusedRoute and the three
# downloaded-haystack diagnostics fetch a missing cache themselves (libbench.EnsureDatasets),
# so this script is not a precondition of running them. It is for filling the cache ahead of
# time — before going offline, or to see what is fetched without running a gate — and it is
# the same code: the same URLs at the same row counts writing the same files.
#
# It is safe to re-run: a dataset already cached in full is not re-fetched, and the run
# says which of the eight it downloaded and which were already there.
#
# Exit status is the fetch's: 0 when all eight datasets are cached in full afterwards.

set -euo pipefail

cd "$(dirname "$0")/../.."

# The root is whatever the Go side says it is, asked of it rather than re-derived here, so
# the listing below and the fetch cannot be looking at different directories.
ROOT="${SHOKA_DATASET_DIR:-$HOME/shoka-measurements/datasets}"
export SHOKA_DATASET_DIR="$ROOT"

mkdir -p "$ROOT"

list() {
    for d in "$ROOT"/shoka-mmlu-cache "$ROOT"/shoka-quality-cache "$ROOT"/shoka-legal-cache; do
        if [ -d "$d" ]; then
            printf '%s: %s file(s)\n' "$d" "$(find "$d" -maxdepth 1 -name '*.json' | wc -l)"
            [ "${1:-}" = "long" ] && find "$d" -maxdepth 1 -name '*.json' -printf '  %f  %s bytes\n' | sort
        else
            printf '%s: ABSENT\n' "$d"
        fi
    done
    return 0
}

echo "=== dataset root: $ROOT"
echo "=== cache directories, BEFORE"
list

echo "=== fetching"
rc=0
go run -tags devtool ./tools/bench-datasets || rc=$?

echo "=== cache directories, AFTER"
list long

exit $rc
