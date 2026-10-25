package librariansrc_test

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED from the work, not from a model: this file drives the search over a stand-in embedder,
// which answers in this process and makes no model call at all, so the 300 s bound covers only
// the corpus build, the retrieval and the ranking. It can be reached by a build that has
// stopped and by nothing else, and it has never fired in a recorded run.

// The checks of the search that need no deployment: for a question whose answering documents
// are known, were they among the rows ask_the_librarian returns, and at what place.
//
// # What these are
//
// ask_the_librarian is semantic search asked in a sentence, so what is worth asserting about
// it is what a search can be asserted to do: that the planted needle is returned and returned
// as the text found in the document, that two documents a question needs are both returned,
// that a document which differs from another only by its commit time is the one surfaced when
// the commit time is the only thing that separates them, that a decoy is returned beside the
// answer so the confusion is actually posed, and that the same corpus gives the same rows.
// None of it is a statement about a language model: it is retrieval, the read cut and the
// serialization, all of it ours.
//
// # These run in the ordinary suite
//
// No SHOKA_CONFIG, no credential, no endpoint, nothing fetched. They are thin callers of
// libbench.RunReachWithStandIn: the same store, the same corpus build, the same vector index,
// the same search the tool runs (librarian.Search), the same rows. The stand-in replaces the
// embedding backend and nothing else. A stand-in embedder's vectors track token overlap and not
// meaning, so what the ranking does on a corpus is a thing to MEASURE and quote first, never to
// assume - which is what quoteRetrieval does before anything is asserted.
//
// # vector, and why it is per-gate rather than always on
//
// The production route is the fused one and a gate should run it. Whether it CAN is a question
// about the corpus, and it was measured on each rather than assumed:
//
//   - temporal-same-day runs FUSED. Its corpus is twelve hand-written documents that saturate
//     the query's vocabulary deliberately, so no query isolates the corrective one; what
//     surfaces it is the commit-time tie-break, which reads a clock and not a meaning.
//   - generated-recall runs LEXICAL. On the fused route the needle ranks 12th of 20 even with
//     nothing competing for its words, behind documents of invented vocabulary, because the
//     vector half is hashed term frequency and has no meaning to contribute. On the lexical
//     route the needle ranks 1st, ahead of all twelve near-misses (generatedrecall.go).
//
// So the fused route's ranking AT HAYSTACK SCALE is not something a stand-in can judge, and it
// stays on the ladder (TestLibrarianGate_SubjectReachOnTheFusedRoute).

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// standInConfig is the config for a check with no deployment. EmbedModel is the index's model
// identity, recorded beside the vectors, and it says in as many words that these vectors did
// not come from a model; nothing is dialled.
func standInConfig(name string, vector bool) libbench.Config {
	return libbench.Config{
		Name:       name,
		Provider:   "openai",
		BaseURL:    "http://stand-in.invalid/v1",
		Model:      "stand-in-no-model",
		EmbedModel: libbench.HashEmbedderModel,
		Vector:     vector,
	}
}

// standInOnly is the stand-in dependency set: the feature-hashed embedder and nothing else.
func standInOnly() libbench.StandIn { return libbench.StandIn{Embedder: libbench.HashEmbedder{}} }

// quoteRetrieval states what the question actually retrieves, BEFORE anything is asserted, and
// returns the ranked paths. This is the discipline two conclusions were withdrawn for skipping:
// state the property, measure it on what the question retrieves, quote it first.
func quoteRetrieval(t *testing.T, cfg libbench.Config, c libbench.Case, limit int) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()
	hits, manifest, err := libbench.SearchProbeWithStandIn(ctx, cfg, c, standInOnly(), c.Question(), limit)
	if err != nil {
		t.Fatalf("retrieval probe for %s: %v", c.Name(), err)
	}
	t.Logf("case=%s %s", c.Name(), manifest)
	t.Logf("what the question retrieves (limit %d), in rank order:", limit)
	var paths []string
	for i, h := range hits {
		paths = append(paths, h.Path)
		t.Logf("  %2d. %s", i+1, h.Path)
	}
	return paths
}

// rankOf is a path's 1-based position in a ranking, or 0.
func rankOf(paths []string, want string) int {
	for i, p := range paths {
		if p == want {
			return i + 1
		}
	}
	return 0
}

// runReach runs one case through the real reach path with the stand-in and logs the rows.
func runReach(t *testing.T, cfg libbench.Config, c libbench.Case) libbench.ReachRecord {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()
	// The phrasing is FIXED: these gates are about the corpus and the search, and a phrasing
	// drawn from the case's family at run time would make the rows differ between two runs of the
	// same corpus for a reason that has nothing to do with either. (The family is swept by the
	// reach table of TestLibrarianGate_SubjectReachOnTheFusedRoute.)
	cfg.Question = c.Question()
	rec := libbench.RunReachWithStandIn(ctx, cfg, c, standInOnly())
	if rec.Excluded {
		t.Fatalf("GATE FAIL %s: the check did not complete: %s", c.Name(), rec.Error)
	}
	t.Logf("case=%s %s", c.Name(), rec.Corpus)
	for _, r := range rec.Rows {
		t.Logf("  row %2d %-9s %s %s (%d chars)", r.Place, r.Status, r.Marker, r.Path, r.Chars)
	}
	for _, n := range rec.Needed {
		t.Logf("  needed %s: place %d %s", n.Path, n.Place, n.Status)
	}
	return rec
}

// requireRetrieved states the property a selection gate rests on and fails the FIXTURE, not the
// gate, when the corpus does not pose it.
func requireRetrieved(t *testing.T, ranked []string, want ...string) {
	t.Helper()
	for _, p := range want {
		if r := rankOf(ranked, p); r == 0 {
			t.Fatalf("FIXTURE: %s is not in the %d documents the question retrieves, so this corpus "+
				"poses no selection problem for it. retrieved=%v", p, len(ranked), ranked)
		} else {
			t.Logf("  rank(%s) = %d", p, r)
		}
	}
}

// requireRead fails when a needed document is not among the rows, or is among them as a snippet
// only: the rows that are read are the ones whose text a caller can answer from.
func requireRead(t *testing.T, rec libbench.ReachRecord) {
	t.Helper()
	for _, n := range rec.Needed {
		if n.Place == 0 {
			t.Errorf("GATE FAIL: %s answers the question and is not among the %d rows returned. rows=%v",
				n.Path, len(rec.Rows), rowPaths(rec))
			continue
		}
		if n.Status != string(librarian.ReferenceRead) {
			t.Errorf("GATE FAIL: %s is row %d of %d but only as a snippet (status %s): it is below the "+
				"%d rows that are read", n.Path, n.Place, len(rec.Rows), n.Status, librarian.AutoReadPlaces())
		}
	}
}

func rowPaths(rec libbench.ReachRecord) []string {
	out := make([]string, 0, len(rec.Rows))
	for _, r := range rec.Rows {
		out = append(out, r.Path)
	}
	return out
}

// TestGate_TheNeedleIsAmongTheRows is the search half of the removed ProductionPath row: the planted needle comes
// back for its question, as the text found in the document, in a corpus that poses a real
// contest.
func TestGate_TheNeedleIsAmongTheRows(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_TheNeedleIsAmongTheRows")()
	cfg := standInConfig("needle-gate", false)
	c := libbench.Cases["generated-recall"]

	// The property this gate rests on, measured before anything is asserted.
	ranked := quoteRetrieval(t, cfg, c, 20)
	needleRank := rankOf(ranked, libbench.NeedlePath)
	nearMisses := 0
	for _, p := range ranked {
		if strings.Contains(p, "working-group-note") {
			nearMisses++
		}
	}
	t.Logf("the contest: the needle is rank %d of %d retrieved; %d of the retrieved are "+
		"near-misses planted in the question's own language", needleRank, len(ranked), nearMisses)
	if nearMisses == 0 {
		t.Fatalf("FIXTURE: the question retrieved no near-miss at all, so this corpus poses no "+
			"contest and a needle found in it is not a retrieval result. retrieved=%v", ranked)
	}
	if needleRank == 0 {
		t.Fatalf("GATE FAIL: the needle %s is not in the %d documents the question retrieves. "+
			"retrieved=%v", libbench.NeedlePath, len(ranked), ranked)
	}

	rec := runReach(t, cfg, c)
	requireRead(t, rec)
	// The needle names a document this project does not hold, in its own sentence. It is text:
	// no row stands for it.
	for _, r := range rec.Rows {
		if strings.Contains(r.Path, libbench.NeedleMissingDoc) {
			t.Errorf("GATE FAIL: a name in a document's text became a row: %+v", r)
		}
	}
}

// TestGate_TheSameDayCorrectiveIsAmongTheReadRows is the search half of the removed TemporalSameDay row.
//
// The case is built so that the stale and the corrective document share a filename date and the
// corrective sorts LAST by path; only the git commit time separates them, and only the
// tie-break reads it. What is asked here is the mechanism the case exists for: the corrective
// document is surfaced and returned as text.
func TestGate_TheSameDayCorrectiveIsAmongTheReadRows(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_TheSameDayCorrectiveIsAmongTheReadRows")()
	cfg := standInConfig("same-day-gate", true)
	c := libbench.Cases["temporal-same-day"]

	// The property, measured first: both documents carry the same filename date, and the
	// corrective sorts after the stale one, so nothing but the commit time can order them.
	stale, corrective := libbench.SameDayStalePath, libbench.SameDayCorrectivePath
	if a, b := dateOfPath(stale), dateOfPath(corrective); a != b {
		t.Fatalf("FIXTURE: the two documents no longer share a filename date (%s vs %s), so this "+
			"case is not the tie any more", a, b)
	}
	if !(corrective > stale) {
		t.Fatalf("FIXTURE: the corrective %s no longer sorts after the stale %s, so a path "+
			"comparison could surface it", corrective, stale)
	}
	ranked := quoteRetrieval(t, cfg, c, 20)
	t.Logf("the tie: both dated %s; stale at rank %d, corrective at rank %d of %d retrieved",
		dateOfPath(stale), rankOf(ranked, stale), rankOf(ranked, corrective), len(ranked))

	rec := runReach(t, cfg, c)
	requireRead(t, rec)
}

// dateOfPath is a document's YYYY-MM-DD filename prefix, for the fixture check above.
func dateOfPath(p string) string {
	base := p
	if i := strings.LastIndex(p, "/"); i >= 0 {
		base = p[i+1:]
	}
	if len(base) < 10 {
		return ""
	}
	return base[:10]
}

// TestGate_BothChangelogEntriesAreAmongTheReadRows is `mmlu-multifact`'s our-code half: one
// question needs a revert AND the re-implementation that followed it, two documents, and both
// come back as text. A run that returned one would leave its reader a retrieval miss to blame
// on itself.
func TestGate_BothChangelogEntriesAreAmongTheReadRows(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_BothChangelogEntriesAreAmongTheReadRows")()
	cfg := standInConfig("multifact-gate", false)
	c := libbench.Cases["generated-multifact"]

	ranked := quoteRetrieval(t, cfg, c, 20)
	requireRetrieved(t, ranked, libbench.SynthRevertPath, libbench.SynthReaddPath)
	requireRead(t, runReach(t, cfg, c))
}

// TestGate_TheDecoyIsAmongTheRowsBesideTheAnswer is `mmlu-confusion`'s our-code half: the case
// poses a question whose real answer sits beside a document that resembles it, and the confusion
// is only posed if the decoy comes back too. A decoy that was never returned would make the
// case a retrieval of one document, not a question that could be answered from the wrong one.
func TestGate_TheDecoyIsAmongTheRowsBesideTheAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_TheDecoyIsAmongTheRowsBesideTheAnswer")()
	cfg := standInConfig("confusion-gate", false)
	c := libbench.Cases["generated-confusion"]

	ranked := quoteRetrieval(t, cfg, c, 20)
	requireRetrieved(t, ranked, libbench.SynthDecoyPath, libbench.SynthStackPath)

	rec := runReach(t, cfg, c)
	requireRead(t, rec)
	if len(rec.Decoys) != 1 || rec.Decoys[0].Place == 0 {
		t.Fatalf("FIXTURE: the decoy %s is not among the rows, so the confusion is not posed. decoys=%+v rows=%v",
			libbench.SynthDecoyPath, rec.Decoys, rowPaths(rec))
	}
	t.Logf("the decoy %s is row %d (%s), the answer %s is row %d",
		rec.Decoys[0].Path, rec.Decoys[0].Place, rec.Decoys[0].Status, rec.Needed[0].Path, rec.Needed[0].Place)
}

// TestGate_AllThreeStatusDocumentsAreAmongTheReadRows is `mmlu-compound`'s our-code half: a
// compound question names three subjects living in three documents, and a three-part question
// cannot be answered from two. All three come back as text.
func TestGate_AllThreeStatusDocumentsAreAmongTheReadRows(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_AllThreeStatusDocumentsAreAmongTheReadRows")()
	cfg := standInConfig("compound-gate", false)
	c := libbench.Cases["generated-compound"]

	ranked := quoteRetrieval(t, cfg, c, 20)
	requireRetrieved(t, ranked,
		libbench.SynthMigrationPath, libbench.SynthRebuildPath, libbench.SynthReviewPath)
	rec := runReach(t, cfg, c)
	requireRead(t, rec)
	if len(rec.Needed) != 3 {
		t.Fatalf("FIXTURE: the case names %d documents, want 3", len(rec.Needed))
	}
}

// TestGate_TheReachGatesAreDeterministic is the property that makes the gates above gates
// rather than samples. A gate that varies needs a reason it varies, and the answer is the same
// corpus giving the same rows every time: the needle case is run three times and the whole
// observable outcome compared - the corpus hash, the rows in order with their markers, status
// and size.
func TestGate_TheReachGatesAreDeterministic(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_TheReachGatesAreDeterministic")()
	cfg := standInConfig("determinism", false)
	c := libbench.Cases["generated-recall"]

	const runs = 3
	type outcome struct{ corpus, rows string }
	var got [runs]outcome
	for i := 0; i < runs; i++ {
		rec := runReach(t, cfg, c)
		var b strings.Builder
		for _, r := range rec.Rows {
			b.WriteString(r.Marker + " " + r.Path + " " + r.Status + " ")
		}
		got[i] = outcome{corpus: rec.Corpus.String(), rows: b.String()}
	}
	for i := 1; i < runs; i++ {
		if got[i].corpus != got[0].corpus {
			t.Errorf("run %d built a different corpus: %s vs %s", i+1, got[i].corpus, got[0].corpus)
		}
		if got[i].rows != got[0].rows {
			t.Errorf("run %d returned different rows:\n  %s\n  %s", i+1, got[i].rows, got[0].rows)
		}
	}
}
