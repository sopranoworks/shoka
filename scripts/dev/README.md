# `scripts/dev` — steps a developer or an operator takes deliberately

Nothing in here runs as part of the suite. Each one exists because the alternative was a
test doing the same thing on the way past, which is how a precondition becomes invisible.

## `fetch-bench-datasets.sh` — fill the benchmark dataset cache

The librarian gates' downloaded tier (`mmlu-recall`, `mmlu-multifact`, `mmlu-confusion`,
`mmlu-compound`) is built from real benchmark corpora fetched from huggingface.co:

| dataset | rows |
|---|---|
| `mmlu/abstract_algebra`, `anatomy`, `astronomy`, `computer_security`, `machine_learning`, `international_law` | 20 each |
| `quality` | 10 |
| `legalbench` | 10 |

`principles/gate-test-acceptance.md` §4 requires that data to be real and downloaded, and
forbids substituting generated text for it — so it is not in the repository. It is cached in
`libbench.DatasetRoot()`, which is `~/shoka-measurements/datasets` unless `SHOKA_DATASET_DIR`
names another directory:

```
<root>/shoka-mmlu-cache   <root>/shoka-quality-cache   <root>/shoka-legal-cache
```

```sh
go test ./internal/librariansrc/ \
    -run '^TestLibrarianGate_SubjectReachOnTheFusedRoute$' -count=1 -v -timeout 60m
```

**A missing cache is fetched by the test that needs it.** The live row
`TestLibrarianGate_SubjectReachOnTheFusedRoute` and the three downloaded-haystack
diagnostics (`always-run.md` §4b) call `libbench.EnsureDatasets`: if the haystack is whole
it asks the network for nothing; if not, it fetches what is missing into the root, and the
run's log says it did. The test finds the cache by calling `DatasetRoot()` — no test names a
path and none depends on `TMPDIR`. So a machine needs network access to huggingface.co once,
not on every run, and `scripts/dev/fetch-bench-datasets.sh` (below) is for filling it by
hand ahead of time, or for a machine that is about to be offline.

**The cache is durable.** It used to be under `TMPDIR`, which is `/tmp` — cleared at boot —
or a session's scratch directory — removed with the session — and on 2026-11-04 the gate and
the three diagnostics could not run, twice in a row, because what they pointed at was gone.
The root is a directory nothing clears. It is still derived data with a one-command rebuild,
so deleting it is safe; it is just not done for you.

```sh
scripts/dev/fetch-bench-datasets.sh
```

A fetch that fails (no route to huggingface.co, a dataset that moved, a short response) is a
FAILURE carrying the fetch's own words and the directory it was writing, and never a smaller
corpus: no partial set is used. A host that genuinely cannot reach huggingface.co and has no
cache declares the standing opt-out in the invocation, `SHOKA_GATE_ALLOW_SKIP=1`; nothing in
the tree ever sets that variable for itself.

Re-running is safe: a dataset already cached in full is not re-fetched, and the run says
which of the eight it downloaded and which were already there.

The command underneath is `go run -tags devtool ./tools/bench-datasets`, which calls `libbench`'s own
downloaders — the same URLs, the same row counts, the same cache files the gates read.
There is no second definition of the corpus.

## The long-line material — one file you put somewhere, for the windows measurement

`internal/librariansrc/longline_windows_diag_test.go` asks whether a chunk's several windows
differ enough for the maximum over them to choose between them. Windows only exist when the
embedding endpoint REFUSES a chunk, so the test needs material that produces a refusal, and
material that does is not something this repository carries.

It reads exactly one file, at exactly one place:

```
$TMPDIR/shoka-longline/source.txt
```

resolved by `os.TempDir()` — `/tmp` when nothing names another, the same answer the benchmark
cache above is resolved with. **Nothing fetches it and nothing generates it: you put it
there.** Like the cache, that directory is reaped; unlike the cache there is no script that
can refill it, so put it back when it goes.

**What the file must be.** UTF-8 text laid out for print — paragraphs separated by blank
lines, lines hard-wrapped inside a paragraph — with at least one paragraph longer than the
chunk bound the configured embedder derives, and dense enough in tokens that the endpoint
refuses a chunk cut from it. The test measures the file to find everything else: it joins each
paragraph's wrapped lines into one line, cuts the document at the bound the endpoint gave, and
reports what it found in counts before it sends anything.

**Nothing of the text is recorded.** Not by the test, not in its log, not in its failure
message. What it prints is counts, byte offsets, lengths, cosines and ranks. The queries it
asks are substrings of the file taken at computed offsets, and only the offsets are reported.

```sh
go test ./internal/librariansrc/ \
    -run '^TestLongLineWindowsOnRealProse$' -count=1 -v -timeout 60m
```

**It never skips.** With no file there, or with a file that does not pose the condition, it
FAILS on the ladder's terms — naming the directory it looked in, the filename it wanted, the
property the file must have, and, when the file is present, the numbers that say which half of
the property is missing. An operator who wants a skip declares the standing opt-out in the
invocation, `SHOKA_GATE_ALLOW_SKIP=1`, and gets one that still says what it did not check;
nothing in the tree ever sets that variable for itself.

## `break-and-restore.sh` — prove a fix with a break, and get the file back

`manifest/always-hold.md` requires every fix to be proved by a break: make the change,
break the thing it protects, quote the failure raw, restore, quote green. This does the
restore from a checksummed copy outside the tree, because `git checkout <path>`,
`git restore`, `git reset --hard` and `git clean` are prohibited outright and have three
times discarded uncommitted work in the same file.

```sh
scripts/dev/break-and-restore.sh <file> <break-script> <command...>
```

It exits 0 when the command FAILED under the break — that is the demonstration. See the
header of the script for the full contract.

## file-add-trial/

`file-add-trial/trial.py` drives real client agents (Claude Code, agy) at `shoka-cli file add`: each run is a
throwaway container (no published port) with a seeded Shoka server, the tree's `shoka-cli`, the skills Shoka
installs and a task phrased without naming the form; a run passes iff the server holds the right bytes at the
right path and nothing else changed. `--agent none` (every task must fail) and `--agent oracle` (every task
must pass) are the harness's own controls. See the `file-add-one-destination-form` report.
