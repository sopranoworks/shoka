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
forbids substituting generated text for it — so it is not in the repository. It is cached
under `TMPDIR`:

```
$TMPDIR/shoka-mmlu-cache   $TMPDIR/shoka-quality-cache   $TMPDIR/shoka-legal-cache
```

```sh
scripts/dev/fetch-bench-datasets.sh
go test ./internal/librariansrc/ \
    -run '^TestLibrarianGate_SubjectReachOnTheFusedRoute$' -count=1 -v -timeout 60m
```

**The one requirement is that the fetch and the gate get the same `TMPDIR`.** `/tmp` — what
`os.TempDir()` answers when nothing names another — is the ordinary answer, and is what both
commands above use. Name one explicitly if you prefer, and give it to both.

**The cache is disposable.** It is derived data with a one-command rebuild, and the system
reaps it when it reaps it: `/tmp` at boot on most Linux hosts, a sandboxed session's scratch
directory with the session. Nothing tries to outlive that — a directory nothing ever cleans
up would be a worse thing to leave behind than a refetch. Expect to run the fetch again; that
is the design, and what makes it harmless is the paragraph below.

**The gates never fetch.** They read the cache (`libbench.DatasetCached`) and, when it is
not there, they FAIL — naming the datasets they wanted and the directory they looked in.
The hermetic cases run either way. An operator on a host that genuinely cannot reach
huggingface.co declares the standing opt-out in the invocation, `SHOKA_GATE_ALLOW_SKIP=1`,
and the run skips saying what it did not check; nothing in the tree ever sets that variable
for itself.

Re-running is safe: a dataset already cached in full is not re-fetched, and the run says
which of the eight it downloaded and which were already there.

The command underneath is `go run ./cmd/bench-datasets`, which calls `libbench`'s own
downloaders — the same URLs, the same row counts, the same cache files the gates read.
There is no second definition of the corpus.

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
