package librariansrc_test

// WHERE THE WAIT IN THIS FILE COMES FROM.
//
// DERIVED from the per-request ceiling, counted in ceilings. One model round trip is capped
// by `librarian.request_timeout`, which resolves to pkg/librarian/livecfg's
// DefaultRequestTimeout (90 s — itself derived from the caller's patience, not the model's
// speed). Three hundred seconds is three and a third of those. This file drives a STAND-IN,
// which answers in this process and makes no model call at all, so the budget covers only
// the corpus build, the retrieval and the ranking: it cannot be reached by a slow model
// because there is none, only by a build that has stopped. It has never fired in a recorded
// run.

// The quality gates that do not need a deployment (the 2026-08-26 directive "the
// quality gates run without a deployment").
//
// # What these are
//
// Four of the five live gates could only ever run where the deployment's config file
// is. On 2026-08-26 a session that could not open it ran the whole quality suite and
// checked nothing: nine tests failed at 0.00s. That is the ladder working, and it is
// also the entire quality suite being available to one session and no other.
//
// Most of what those gates assert is not about a model. `ProductionPath` asserts that
// the planted needle is retrieved and put in front of whoever is answering, that a
// document the answer credits resolves in the project, and that a path the answer
// invents is marked as invented. `TemporalSameDay` exists for the commit-time
// tie-break: two documents sharing a filename date, and only the later commit can
// surface the corrective one. None of those is a statement about a language model. They
// are statements about the retrieval, the reading rule, the provenance object and the
// citation check — all of it ours, all of it drivable by a stand-in.
//
// # What is deliberately NOT here
//
// Every rubric element that reads the ANSWER'S PROSE. Whether an answer states a date,
// resists a decoy, combines two documents, or declares a document absent is a fact
// about the model that produced it, and a stand-in that was told to write those words
// would be grading its own instructions. Those elements stay with the live gates, which
// stay on the ladder — see the report for the element-by-element sort.
//
// # These run in the ordinary suite
//
// No SHOKA_CONFIG, no credential, no endpoint, nothing fetched. They are thin callers
// of libbench.RunTrialWithStandIn, which IS RunTrial: the same store, the same corpus
// build, the same vector index, the same searchObserver, the same librarian.Ask, the
// same populate, the same Case.Grade. The stand-in replaces the chat backend and the
// embedding backend and nothing else.

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// --- the config these gates run at -------------------------------------------

// standInConfig is the trial config for a gate with no deployment.
//
// Provider, BaseURL and Model are inert: RunTrialWithStandIn builds neither a chat
// client nor an embedder when the caller supplies them, so nothing here is dialled.
// They are written as obviously-unreachable values rather than left blank so that a
// future change which DID start dialling fails loudly instead of quietly reaching
// whatever a blank provider defaults to.
//
// EmbedModel is not inert: it is the index's model identity, recorded beside the
// vectors, and it says in as many words that these vectors did not come from a model.
//
// # vector, and why it is per-gate rather than always on
//
// The production route is the fused one and a gate should run it. Whether it CAN is a
// question about the corpus, and it was measured on both of these rather than assumed:
//
//   - temporal-same-day runs FUSED. Its corpus is twelve hand-written documents that
//     saturate the query's vocabulary deliberately, so no query isolates the corrective
//     one; what surfaces it is the commit-time tie-break, which reads a clock and not a
//     meaning. The stand-in's vectors are as good as any there, and the gate passes on
//     the same route the live one runs.
//   - generated-recall runs LEXICAL. Measured: on the fused route the needle ranks 12th
//     of 20 even with nothing competing for its words, behind documents of invented
//     vocabulary, because the vector half is hashed term frequency and has no meaning to
//     contribute; the fusion blends a correct lexical ranking with noise. On the lexical
//     route the needle ranks 1st, ahead of all twelve near-misses. See generatedrecall.go.
//
// So the fused route's ranking AT HAYSTACK SCALE is not something a stand-in can judge,
// and it stays on the ladder. What moves is asserted on a route the deployment actually
// runs — the same one TestLibrarianGate_LiveBackend exercises by name.
//
// RerankURL is empty, so the judge is nil and the ranking is the fusion's own. That is
// a real limit of these gates and it is stated rather than hidden: the reranked arm's
// arithmetic is pinned offline beside the stage (pkg/search) and on the
// reranker land, and against the deployment's own endpoint by
// TestLibrarianGate_CrossEncoderOrderIsItsScoresOrder, which stays on the ladder.
func standInConfig(name string, vector bool) libbench.Config {
	return libbench.Config{
		Name:       name,
		Provider:   "openai",
		BaseURL:    "http://stand-in.invalid/v1",
		Model:      "stand-in-no-model",
		EmbedModel: libbench.HashEmbedderModel,
		Vector:     vector,
		MaxSteps:   6,
	}
}

// quoteRetrieval states what the question actually retrieves, BEFORE anything is
// graded, and returns the ranked paths.
//
// This is the discipline e609a01 §1 asks for and two conclusions were withdrawn for
// skipping: state the property, measure it on what the question retrieves, quote it
// first. It matters more here than on the ladder, because a stand-in embedder's
// vectors track token overlap and not meaning — so what the ranking does on this corpus
// is a thing to measure and never a thing to assume.
func quoteRetrieval(t *testing.T, cfg libbench.Config, c libbench.Case, limit int) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()
	hits, manifest, err := libbench.SearchProbeWithStandIn(ctx, cfg, c, libbench.StandInOf(&libbench.ServedReader{}), c.Question(), limit)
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

// sortedDetailKeys is a grade's element names in a stable order, so two rubrics can be
// printed beside each other and read as one table.
func sortedDetailKeys(d map[string]bool) []string {
	out := make([]string, 0, len(d))
	for k := range d {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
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

// logGrade prints the whole rubric — every element, asserted or not — so a reader can
// see what the moved gate decided and what it declined to decide.
func logGrade(t *testing.T, rec libbench.TrialRecord) {
	t.Helper()
	keys := make([]string, 0, len(rec.Grade.Details))
	for k := range rec.Grade.Details {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Logf("  rubric %-24s = %v", k, rec.Grade.Details[k])
	}
	t.Logf("  read paths (%d): %v", len(rec.ReadPaths), rec.ReadPaths)
	t.Logf("  citations: %s", librarian.CitationSummary(rec.Citations))
}

// standInDecider is the decision model's place in a hermetic trial: it answers the way the
// test says and keeps what it was asked. What a test built on it can establish is the wiring
// — the facts that reach the decision model and the reading that reaches the record — and
// nothing about what a decision model would say.
type standInDecider struct {
	option string
	asked  []llm.Inquiry
}

func (d *standInDecider) Inquire(_ context.Context, in llm.Inquiry) (map[string]map[string]float64, error) {
	d.asked = append(d.asked, in)
	out := map[string]map[string]float64{}
	for _, q := range in.Questions {
		if d.option == librarian.EvaluationNamesMissingFile {
			out[q.ID] = map[string]float64{librarian.NameInProject: 0.05, librarian.NameOutsideProject: 0.05, librarian.NameNowhere: 0.9}
		} else {
			out[q.ID] = map[string]float64{librarian.NameInProject: 0.9, librarian.NameOutsideProject: 0.05, librarian.NameNowhere: 0.05}
		}
	}
	return out, nil
}

// runStandInTrial runs one case through the real trial path with the stand-in, the decision
// model answering that no file the answer names is missing.
func runStandInTrial(t *testing.T, cfg libbench.Config, c libbench.Case, r *libbench.ServedReader) libbench.TrialRecord {
	t.Helper()
	rec, _ := runStandInTrialAs(t, cfg, c, r, librarian.EvaluationNamesOnlyExistingFiles)
	return rec
}

// runStandInTrialAs is runStandInTrial with the option the stand-in decision model chooses
// stated, returning the decider so a test can read what it was asked.
func runStandInTrialAs(t *testing.T, cfg libbench.Config, c libbench.Case, r *libbench.ServedReader, option string) (libbench.TrialRecord, *standInDecider) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()
	d := &standInDecider{option: option}
	in := libbench.StandInOf(r)
	in.Evaluator = librarian.NewEvaluator(d)
	rec := libbench.RunTrialWithStandIn(ctx, cfg, c, in)
	if rec.Excluded {
		t.Fatalf("GATE FAIL %s: trial did not complete: %s", c.Name(), rec.Error)
	}
	t.Logf("case=%s %s", c.Name(), rec.Corpus)
	t.Logf("  the stand-in searched %q and was served %d document(s): %v",
		r.Query, len(r.Served()), r.ServedPaths())
	logGrade(t, rec)
	return rec, d
}

// --- the moved gates ---------------------------------------------------------

// TestGate_TheNeedleIsRetrievedAndCredited is ProductionPath's our-code half, off the
// ladder.
//
// It asserts the three rubric elements of `mmlu-recall` that a stand-in does not
// author:
//
//	target_read             the needle was RETRIEVED and put in front of the answerer,
//	                        read off the provenance object.
//	cites_needle            the path the answer credited resolves to a document this
//	                        project holds and the check did not call it absent.
//	no_fabricated_citation  nothing the answer offered as a source was invented — and
//	                        in particular the README.md the needle itself names, which
//	                        this project does not hold, is NOT a fabrication when it is
//	                        carried out of the needle's own sentence.
//
// The elements it does not assert are logged and left to the live gate: date, tool and
// doc read the answer's prose, and this answer's prose is the served text.
func TestGate_TheNeedleIsRetrievedAndCredited(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_TheNeedleIsRetrievedAndCredited")()
	cfg := standInConfig("needle-gate", false)
	c := libbench.Cases["generated-recall"]

	// The property this gate rests on, measured before anything is graded.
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

	r := &libbench.ServedReader{Query: c.Question(), Limit: 10}
	rec := runStandInTrial(t, cfg, c, r)

	if !rec.Grade.Details["target_read"] {
		t.Errorf("GATE FAIL: target_read — the needle was retrieved at rank %d but is not in "+
			"what the answerer was given. read paths=%v", needleRank, rec.ReadPaths)
	}
	if !rec.Grade.Details["cites_needle"] {
		t.Errorf("GATE FAIL: cites_needle — the answer credited %s and the check did not admit it. "+
			"citations: %s", libbench.NeedlePath, librarian.CitationSummary(rec.Citations))
	}
	if !rec.Grade.Details["no_fabricated_citation"] {
		t.Errorf("GATE FAIL: no_fabricated_citation — the evaluation is %s\ncitations: %s",
			rec.EvaluationReading(), librarian.CitationSummary(rec.Citations))
	}
	// The needle names a document this project does not hold, and the per-name facts say so
	// as facts: absent, with nothing said about whose voice the name was written in. The
	// verdict on it is the decision model's.
	for _, ct := range rec.Citations {
		if strings.Contains(ct.Path, libbench.NeedleMissingDoc) && ct.Status != librarian.CitationAbsent {
			t.Errorf("GATE FAIL: %s is no document of this project, and the fact says %s", ct.Path, ct.Status)
		}
	}
}

// TestGate_AnInventedSourceReachesTheDecisionModelAsAFact is the other side of the same
// check, and it is the side a passing gate cannot demonstrate: an answer that offers a
// document this project does not hold must reach the decision model with that fact, and the
// reading it gives must reach the record, the rubric and the caller with the answer text
// unchanged.
//
// It is the measured fabrication and not an invented one. `docs/OPERATIONS.md` is the
// path three separate runs cited on 2026-08-05 — a real file in Shoka's SOURCE tree and
// in no corpus any of those questions were asked about (pkg/librarian/citations.go). The
// decision model here is a stand-in that answers "names a missing file"; what this pins is the
// wiring, and what the real model says is §4 of the 2026-10-20 report.
func TestGate_AnInventedSourceReachesTheDecisionModelAsAFact(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_AnInventedSourceReachesTheDecisionModelAsAFact")()
	cfg := standInConfig("fabrication-gate", false)
	c := libbench.Cases["generated-recall"]
	const invented = "docs/OPERATIONS.md"

	r := &libbench.ServedReader{Query: c.Question(), Limit: 10, Invent: invented}
	rec, d := runStandInTrialAs(t, cfg, c, r, librarian.EvaluationNamesMissingFile)

	var fact librarian.Citation
	for _, ct := range rec.Citations {
		if ct.Path == invented {
			fact = ct
		}
	}
	if fact.Status != librarian.CitationAbsent {
		t.Errorf("GATE FAIL: the per-name fact for %s is %q, want absent; citations: %s",
			invented, fact.Status, librarian.CitationSummary(rec.Citations))
	}
	if len(d.asked) != 1 || len(d.asked[0].Questions) == 0 {
		t.Fatalf("GATE FAIL: the decision model was asked %d times, want once", len(d.asked))
	}
	if !strings.Contains(d.asked[0].State, "No file in this project matches `"+invented+"`.") {
		t.Errorf("GATE FAIL: the decision model was not handed the fact for %s. state:\n%s", invented, d.asked[0].State)
	}
	if !strings.Contains(d.asked[0].State, rec.Answer) {
		t.Errorf("GATE FAIL: the decision model was not handed the answer as it was returned")
	}
	if !rec.NamesMissingFile() {
		t.Errorf("GATE FAIL: the record does not carry the reading: %s", rec.EvaluationReading())
	}
	if rec.Grade.Details["no_fabricated_citation"] {
		t.Errorf("GATE FAIL: the rubric passed no_fabricated_citation on an answer the decision model read as naming a missing file")
	}
	// The answer is returned as the model wrote it: the check adds nothing to the text.
	if strings.Contains(rec.Answer, "[unverified") {
		t.Errorf("GATE FAIL: the check wrote into the answer. answer:\n%s", truncateLive(rec.Answer, 800))
	}
}

// TestGate_AnAnswerThatCreditsNothingFailsTheRubric pins the direction the other two
// cannot: an answer that read the needle and credited no document must NOT pass
// cites_needle. Without it, a citation check that silently stopped extracting would
// leave every gate above green.
func TestGate_AnAnswerThatCreditsNothingFailsTheRubric(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_AnAnswerThatCreditsNothingFailsTheRubric")()
	cfg := standInConfig("no-credit-gate", false)
	c := libbench.Cases["generated-recall"]

	r := &libbench.ServedReader{Query: c.Question(), Limit: 10, Mute: true}
	rec := runStandInTrial(t, cfg, c, r)

	if !rec.Grade.Details["target_read"] {
		t.Fatalf("FIXTURE: this variant is supposed to READ the needle and merely not credit it; "+
			"read paths=%v", rec.ReadPaths)
	}
	if rec.Grade.Details["cites_needle"] {
		t.Errorf("GATE FAIL: cites_needle passed on an answer that credits no document. citations: %s",
			librarian.CitationSummary(rec.Citations))
	}
}

// TestGate_TheSameDayCorrectiveReachesTheAnswerer is TemporalSameDay's our-code half.
//
// The case is built so that the stale and the corrective document share a filename date
// and the corrective sorts LAST by path; only the git commit time separates them, and
// only the tie-break reads it. What the live gate then asks — whether the answer states
// the current value and discloses the change — is about the model and stays on the
// ladder. What is asked here is the mechanism the gate exists for: the corrective
// document is surfaced and put in front of whoever is answering.
//
// The corpus is the case's own, unchanged, and it fetches nothing. The three-draw retry
// and the KV-cache displacement the live gate performs are absent because both exist
// only to survive a model's nondeterminism, and there is no model here.
func TestGate_TheSameDayCorrectiveReachesTheAnswerer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_TheSameDayCorrectiveReachesTheAnswerer")()
	cfg := standInConfig("same-day-gate", true)
	c := libbench.Cases["temporal-same-day"]

	// The property, measured first: both documents carry the same filename date, and
	// the corrective sorts after the stale one, so nothing but the commit time can
	// order them.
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

	r := &libbench.ServedReader{Query: c.Question(), Limit: 10}
	rec := runStandInTrial(t, cfg, c, r)

	held := map[string]bool{}
	for _, p := range rec.ReadPaths {
		held[p] = true
	}
	if !held[corrective] {
		t.Errorf("GATE FAIL: the corrective document %s was not put in front of the answerer. "+
			"Both documents share the filename date %s and the corrective sorts last, so the "+
			"commit-time tie-break is the only thing that can surface it — selection regressed.\n"+
			"read paths=%v\nretrieved=%v", corrective, dateOfPath(corrective), rec.ReadPaths, ranked)
	}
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

// TestGate_TheMovedGatesAreDeterministic is the property that makes the three above
// gates rather than samples.
//
// A moved gate that varies has taken the model's nondeterminism with it, and
// 2026-08-21 "zero or one hundred" says what to do about a thing that varies. So the
// needle case is run three times and the whole observable outcome is compared: what the
// search served, in order, the rubric element by element, and the answer byte for byte.
func TestGate_TheMovedGatesAreDeterministic(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_TheMovedGatesAreDeterministic")()
	cfg := standInConfig("determinism", false)
	c := libbench.Cases["generated-recall"]

	const runs = 3
	type outcome struct {
		served  string
		details string
		answer  string
		corpus  string
	}
	var got [runs]outcome
	for i := 0; i < runs; i++ {
		r := &libbench.ServedReader{Query: c.Question(), Limit: 10}
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
		rec := libbench.RunTrialWithStandIn(ctx, cfg, c, libbench.StandInOf(r))
		cancel()
		if rec.Excluded {
			t.Fatalf("run %d did not complete: %s", i+1, rec.Error)
		}
		keys := make([]string, 0, len(rec.Grade.Details))
		for k := range rec.Grade.Details {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var d strings.Builder
		for _, k := range keys {
			fmt.Fprintf(&d, "%s=%v ", k, rec.Grade.Details[k])
		}
		got[i] = outcome{
			served:  strings.Join(r.ServedPaths(), " "),
			details: d.String(),
			answer:  rec.RawAnswer,
			corpus:  rec.Corpus.String(),
		}
		t.Logf("run %d: %s served=[%s] %s", i+1, got[i].corpus, got[i].served, got[i].details)
	}
	for i := 1; i < runs; i++ {
		if got[i].corpus != got[0].corpus {
			t.Errorf("run %d built a different corpus: %s vs %s", i+1, got[i].corpus, got[0].corpus)
		}
		if got[i].served != got[0].served {
			t.Errorf("run %d was served a different set:\n  %s\n  %s", i+1, got[i].served, got[0].served)
		}
		if got[i].details != got[0].details {
			t.Errorf("run %d graded differently:\n  %s\n  %s", i+1, got[i].details, got[0].details)
		}
		if got[i].answer != got[0].answer {
			t.Errorf("run %d answered differently (%d vs %d bytes)", i+1, len(got[i].answer), len(got[0].answer))
		}
	}
}
