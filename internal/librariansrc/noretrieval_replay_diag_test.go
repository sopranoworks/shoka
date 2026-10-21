package librariansrc_test

// The live observation open.md item EM's second half owes.
//
// # What EM found
//
// A question about the corpus's own subject — not about any one document — was answered
// with zero searches issued: the model wrote from its own tool descriptions instead. Every
// field a caller can read (`SearchExhausted`, `RetrievalConverged`, `Citations`) is the same
// value in that state as in the ordinary "the answer cited nothing and that is fine" state,
// so a reader cannot tell the two apart. `pkg/librarian`'s `Trace.NoRetrieval` (this
// directive, same item) is the first half: a fact a caller can branch on, pinned
// hermetically. This is the second half: what a reader is actually handed when the real
// model takes that path.
//
// # Why this is a diagnostic and not a new ladder row
//
// It does not touch `scripts/ci/go-test.sh`'s pattern or the thirteen-row arithmetic. It
// runs through `libbench.RunTrial` — the real client, the real embedder, the real judge,
// built from the repository's own test configuration exactly as `gateBenchConfig` already
// builds them for the ladder — over a real project's documents, copied from `test_data/`
// (opened read-only, nothing written back).
//
// # What it does and does not claim
//
// One run. Whether the model takes the zero-search path is a fact about that model on that
// day, not a property this diagnostic tunes for — `manifest/never.md`'s *Numbers and
// measurement* governs: this reports what happened, not how often it happens.

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// emCase copies a real project's documents in (never read in place: this walks
// `test_data/`, which nothing here writes to, and copies each file's content into the
// trial's own temp store) and asks a question about the AGENT itself rather than about
// any document in the corpus — the shape EM measured the zero-search path on.
type emCase struct{}

func (emCase) Name() string        { return "em-subject-question" }
func (emCase) Tier() libbench.Tier { return libbench.TierSmoke }
func (emCase) Question() string    { return "What does the librarian do with a search?" }
func (emCase) Grade(librarian.Result) libbench.Grade {
	// Not a gate: nothing here is a pass/fail rubric. The diagnostic's assertions read
	// the trial record directly.
	return libbench.Grade{Correct: true}
}

func (emCase) Build(_ context.Context, w libbench.CorpusWriter) error {
	const root = "../../test_data/data/rohrpost/rohrpost-dev"
	var all []string
	if err := filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() || !strings.HasSuffix(p, ".md") {
			return err
		}
		all = append(all, p)
		return nil
	}); err != nil {
		return err
	}
	sort.Strings(all)
	// A real project's own shape, at a size that keeps one real-embedder run inside this
	// diagnostic's own budget — the point under test is the model's choice to search or
	// not, which does not need every document the fixture holds.
	const cap = 40
	if len(all) > cap {
		all = all[:cap]
	}
	for _, p := range all {
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		name := "doc/" + strings.ReplaceAll(strings.TrimPrefix(p, root+"/"), "/", "-")
		if err := w.Write(name, string(b)); err != nil {
			return err
		}
	}
	return nil
}

func TestDiagNoRetrievalWhatAReaderIsHandedByTheRealModel(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDiagNoRetrievalWhatAReaderIsHandedByTheRealModel")()
	cfg := gateBenchConfig(t)
	cfg.Question = emCase{}.Question()

	// DERIVED: a hang bound for one live trial (a bounded loop of real chat and search round trips); the replay
	// fails rather than waits longer, and the figure is a ceiling, not an expected duration.
	ctx, cancel := context.WithTimeout(context.Background(), 900*time.Second)
	defer cancel()
	rec := libbench.RunTrial(ctx, cfg, emCase{})
	if rec.Excluded {
		t.Fatalf("DIAG FAIL: trial did not complete: %s", rec.Error)
	}

	noRetrieval := len(rec.Searches) == 0
	t.Logf("searches=%d search_exhausted=%v references=%v steps=%d",
		len(rec.Searches), rec.SearchExhausted, rec.References, rec.Steps)
	t.Logf("no_retrieval=%v answer=%q", noRetrieval, truncateLive(rec.Answer, 800))

	if noRetrieval {
		t.Logf("MEASURED: the real model answered a question about its own tool with zero " +
			"searches issued. What the reader is handed: the answer above, with " +
			"SearchExhausted=false and References exactly as empty as a normal cited-nothing " +
			"answer — nothing here tells a reader retrieval never ran except Trace.NoRetrieval.")
		if rec.SearchExhausted {
			t.Errorf("DIAG FAIL: SearchExhausted true with zero searches issued — retrieval " +
				"cannot have converged on nothing if it never ran")
		}
	} else {
		t.Logf("MEASURED: the real model searched %d time(s) before answering; this run did "+
			"not reach the state EM describes. Reported as what happened, not retried to "+
			"chase it (manifest/never.md's *Numbers and measurement*).", len(rec.Searches))
	}
}
