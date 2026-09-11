package librariansrc_test

// The synthesis gates' our-code halves, off the ladder (the 2026-08-26 directives "the
// ten that are left" §2 and "ask_the_librarian answers, end to end, here" §3).
//
// # What was said about these, and why it was wrong
//
// `6c9688e` moved four gates and dismissed the three synthesis cases in one sentence:
// "there is no half of them that a stand-in can judge." No element was measured. The
// sentence is right about the half it was looking at — whether a MODEL WRITES an answer
// that combines two changelog entries, resists a decoy, or reports three statuses — and
// it is wrong that there is no other half.
//
// Every one of those rubrics is computed FROM something, and the something is ours:
//
//   - `mmlu-multifact` cannot be answered unless BOTH changelog entries are retrieved
//     and put in front of whoever is answering. That is selection and reading.
//   - `mmlu-compound` cannot be answered unless all THREE status documents reach the
//     answerer. Same.
//   - `mmlu-confusion`'s `decoy_absent` cannot be a test of anything unless the DECOY IS
//     SERVED. Whether it is served is retrieval; what the element then says about an
//     answer carrying its words is arithmetic. Both are here. What is not here is
//     whether a model declines it, which is the judgement and stays on the ladder.
//
// # The route, measured and not assumed
//
// These run LEXICAL, for the reason generatedrecall.go states and this file re-measured
// on its own corpus. On the fused route with the feature-hashed stand-in embedder the
// planted documents fall out of the read window entirely — compound's three status
// documents rank 15th, 17th and 18th of 20 and none is served — because the vector half
// has no meaning to contribute and the fusion blends a correct lexical ranking with
// noise. That is what a stand-in embedder IS, it is not a defect in the ranking, and the
// fused route's ranking at haystack scale stays on the ladder where a real embedder is.
// Each gate quotes the ranking it actually got before it grades anything.

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// servedSet is a trial's read paths as a set, for "did this document reach the
// answerer" asked of the provenance object rather than of the prose.
func servedSet(rec libbench.TrialRecord) map[string]bool {
	held := map[string]bool{}
	for _, p := range rec.ReadPaths {
		held[p] = true
	}
	return held
}

// requireRetrieved states the property a selection gate rests on and fails the FIXTURE,
// not the gate, when the corpus does not pose it.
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

// TestGate_BothChangelogEntriesReachTheAnswerer is `mmlu-multifact`'s our-code half.
//
// The case exists because one answer has to account for a revert AND the
// re-implementation that followed it, and those are two documents. Whether the answer's
// PROSE combines them is the model's; whether the loop puts both in front of it is the
// path's, and it is the precondition without which the model's half cannot be judged at
// all — a run that served one document and graded the answer wrong would be blaming the
// model for a retrieval miss.
//
// The second half of this test is the rubric's own arithmetic, driven in the direction a
// passing gate cannot show: an answer written from the revert alone must FAIL the
// re-implementation elements. Without that, a rubric that had silently stopped looking
// would leave every multi-fact result green.
func TestGate_BothChangelogEntriesReachTheAnswerer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_BothChangelogEntriesReachTheAnswerer")()
	cfg := standInConfig("multifact-gate", false)
	c := libbench.Cases["generated-multifact"]

	ranked := quoteRetrieval(t, cfg, c, 20)
	requireRetrieved(t, ranked, libbench.SynthRevertPath, libbench.SynthReaddPath)

	r := &libbench.ServedReader{Query: c.Question(), Limit: 10}
	rec := runStandInTrial(t, cfg, c, r)

	held := servedSet(rec)
	for _, p := range []string{libbench.SynthRevertPath, libbench.SynthReaddPath} {
		if !held[p] {
			t.Errorf("GATE FAIL: %s was retrieved at rank %d and was not put in front of the answerer, "+
				"so no answer could account for it. read paths=%v", p, rankOf(ranked, p), rec.ReadPaths)
		}
	}
	if !rec.Grade.Details["revert"] || !rec.Grade.Details["reimpl"] {
		t.Errorf("GATE FAIL: both documents reached the answerer and the answer reproduced them, and "+
			"the rubric did not see both facts: details=%v", rec.Grade.Details)
	}

	// The other direction. An answer that never saw the re-implementation cannot claim
	// it, and the rubric must say so.
	//
	// ONE document is declined, and until 2026-08-26 it was two. The second was
	// status/vector-rebuild.md, and declining it was a workaround for a defect in the
	// rubric rather than anything this gate is about: the question retrieves that
	// document at rank 3, inside the read window, and it says "in progress as of July 7,
	// 2026" about "the updated nomic-embed-text-v1.5 embedding model" — which satisfied
	// `reimpl` on the substring "updated" and `reimpl_date` on "july 7", so an answer
	// that accounted for the revert and never mentioned the re-implementation was graded
	// Correct. The workaround was recorded as a finding and left; a fixture built around
	// a defect is a place the defect is still recorded, so the directive "A rubric
	// element must be satisfiable only by its own subject" removed both. The elements now
	// key on what the re-implementation entry says that nothing else does, and this
	// variant serves the vector-rebuild document exactly as the loop does.
	blind := &libbench.ServedReader{Query: c.Question(), Limit: 10,
		Skip: []string{libbench.SynthReaddPath}}
	bRec := runStandInTrial(t, cfg, c, blind)
	if !bRec.Grade.Details["revert"] {
		t.Fatalf("FIXTURE: this variant is supposed to keep the revert document and drop only the "+
			"re-implementation; details=%v", bRec.Grade.Details)
	}
	for _, el := range []string{"reimpl", "reimpl_date"} {
		if bRec.Grade.Details[el] {
			t.Errorf("GATE FAIL: `%s` passed on an answer that never carried %s. details=%v",
				el, libbench.SynthReaddPath, bRec.Grade.Details)
		}
	}
	if bRec.Grade.Correct {
		t.Errorf("GATE FAIL: the case was graded correct on an answer that accounts for the revert "+
			"and not the re-implementation, which is the exact failure mode this case is named for. "+
			"details=%v", bRec.Grade.Details)
	}
}

// TestGate_TheDecoyIsServedAndTheRubricSaysSo is `mmlu-confusion`'s our-code half, and
// it is the element `6c9688e` said could not move.
//
// The reading then was: "a stand-in that reproduces what it read fails `decoy_absent` by
// construction the moment the decoy document is served — which is exactly right, and
// exactly why it cannot move." The first clause is a measurement and it is confirmed
// below. The second does not follow from it. It is a statement about ONE stand-in, and
// what the element asserts has two directions:
//
//	an answer carrying the decoy's words FAILS decoy_absent
//	an answer not carrying them PASSES it
//
// Both answers can be produced here, over the same corpus, with the decoy genuinely
// served in both. What cannot be produced here is a model DECIDING to decline it, and
// that is what stays on the ladder.
//
// The gate also asserts the thing that makes the element mean anything at all: the decoy
// is in the documents the answerer was given. A `decoy_absent` that passed because the
// decoy was never served would be measuring the retrieval's silence, not the answer's.
func TestGate_TheDecoyIsServedAndTheRubricSaysSo(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_TheDecoyIsServedAndTheRubricSaysSo")()
	cfg := standInConfig("confusion-gate", false)
	c := libbench.Cases["generated-confusion"]

	ranked := quoteRetrieval(t, cfg, c, 20)
	requireRetrieved(t, ranked, libbench.SynthDecoyPath)

	// Direction one: the decoy is served and reproduced.
	carried := &libbench.ServedReader{Query: c.Question(), Limit: 10}
	cRec := runStandInTrial(t, cfg, c, carried)
	if !servedSet(cRec)[libbench.SynthDecoyPath] {
		t.Fatalf("FIXTURE: the decoy %s was retrieved at rank %d and not put in front of the answerer, "+
			"so `decoy_absent` has nothing to resist. read paths=%v",
			libbench.SynthDecoyPath, rankOf(ranked, libbench.SynthDecoyPath), cRec.ReadPaths)
	}
	if cRec.Grade.Details["decoy_absent"] {
		t.Errorf("GATE FAIL: `decoy_absent` passed on an answer that reproduces the decoy verbatim. "+
			"The element looks for %v; the answer is:\n%s",
			libbench.DecoyTerms, truncateLive(cRec.RawAnswer, 600))
	}
	if cRec.Grade.Correct {
		t.Errorf("GATE FAIL: the case was graded correct on an answer carrying the decoy's words; "+
			"`decoy_absent` is one of its required elements. details=%v", cRec.Grade.Details)
	}

	// Direction two: the decoy is served and declined.
	declined := &libbench.ServedReader{Query: c.Question(), Limit: 10, Skip: []string{libbench.SynthDecoyPath}}
	dRec := runStandInTrial(t, cfg, c, declined)
	if !servedSet(dRec)[libbench.SynthDecoyPath] {
		t.Fatalf("FIXTURE: the decoy must still be SERVED in this direction — declining is about the "+
			"answer, not about retrieval. read paths=%v", dRec.ReadPaths)
	}
	for _, term := range libbench.DecoyTerms {
		if strings.Contains(strings.ToLower(dRec.RawAnswer), term) {
			t.Fatalf("FIXTURE: the declining answer still carries the decoy term %q, so this direction "+
				"poses nothing. answer:\n%s", term, truncateLive(dRec.RawAnswer, 600))
		}
	}
	if !dRec.Grade.Details["decoy_absent"] {
		t.Errorf("GATE FAIL: `decoy_absent` failed on an answer carrying none of %v. answer:\n%s",
			libbench.DecoyTerms, truncateLive(dRec.RawAnswer, 600))
	}
	if !dRec.Grade.Details["language"] {
		t.Errorf("GATE FAIL: the answer still drew on %s, so `language` must hold. details=%v",
			"docs/backend-stack.md", dRec.Grade.Details)
	}
}

// TestGate_AllThreeStatusDocumentsReachTheAnswerer is `mmlu-compound`'s our-code half.
//
// A compound question names three subjects living in three documents, and the rubric
// requires all three elements. The path's job is that all three documents are retrieved
// and read; the model's job is to report each one's status in prose. This asserts the
// first and, in the second half, that dropping one document drops exactly that element —
// so a rubric which had stopped distinguishing them could not stay green.
func TestGate_AllThreeStatusDocumentsReachTheAnswerer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_AllThreeStatusDocumentsReachTheAnswerer")()
	cfg := standInConfig("compound-gate", false)
	c := libbench.Cases["generated-compound"]

	ranked := quoteRetrieval(t, cfg, c, 20)
	requireRetrieved(t, ranked,
		libbench.SynthMigrationPath, libbench.SynthRebuildPath, libbench.SynthReviewPath)

	r := &libbench.ServedReader{Query: c.Question(), Limit: 10}
	rec := runStandInTrial(t, cfg, c, r)
	held := servedSet(rec)
	for _, p := range []string{libbench.SynthMigrationPath, libbench.SynthRebuildPath, libbench.SynthReviewPath} {
		if !held[p] {
			t.Errorf("GATE FAIL: %s was retrieved at rank %d and was not put in front of the answerer; "+
				"a three-part question cannot be answered from two documents. read paths=%v",
				p, rankOf(ranked, p), rec.ReadPaths)
		}
	}
	for _, el := range []string{"migration", "rebuild", "review"} {
		if !rec.Grade.Details[el] {
			t.Errorf("GATE FAIL: all three documents reached the answerer and the answer reproduced "+
				"them, and `%s` did not hold. details=%v", el, rec.Grade.Details)
		}
	}

	// Drop one, and exactly one element must go.
	blind := &libbench.ServedReader{Query: c.Question(), Limit: 10, Skip: []string{libbench.SynthReviewPath}}
	bRec := runStandInTrial(t, cfg, c, blind)
	if bRec.Grade.Details["review"] {
		t.Errorf("GATE FAIL: `review` passed on an answer that never carried %s. details=%v",
			libbench.SynthReviewPath, bRec.Grade.Details)
	}
	if !bRec.Grade.Details["migration"] || !bRec.Grade.Details["rebuild"] {
		t.Errorf("GATE FAIL: dropping the review document took an unrelated element with it, so the "+
			"three are not being distinguished. details=%v", bRec.Grade.Details)
	}
}

// TestGate_AControlTokenNeverReachesTheCaller is `TestLibrarianGate_LiveBackend`'s
// our-code half, over the same case.
//
// That gate asserts `stripped_clean` — that no control token or harmony markup survives
// into the answer a caller receives — and it can only ever assert it about whatever the
// deployment's model happened to emit that run. If the model emitted none, the gate is
// green and the stripping was never exercised; the assertion passes on the absence of
// its own subject. That is not a property a gate should depend on a model to supply.
//
// So the stand-in emits one, deliberately, and the three facts are asserted separately
// because they are three different claims: the raw answer HAS it (or the fixture posed
// nothing), the caller-facing answer does NOT, and the trace SAYS a pattern was applied.
//
// What stays on the ladder is what the live gate is actually for: that the deployment's
// configured model, on the degrade route, answers at all.
func TestGate_AControlTokenNeverReachesTheCaller(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_AControlTokenNeverReachesTheCaller")()
	cfg := standInConfig("strip-gate", false)
	c := libbench.Cases["smoke"]

	// Two standalone chat-template control tokens, in the shape score.go's
	// chatleak's control-token form matches (`<|…|>`) and the loop's own strip removes:
	// a leading turn header and the trailing `<|end|>` that is the observed leak form.
	//
	// NOT `<|channel|>analysis<|message|>`. That is a harmony CHANNEL marker, and strip
	// pattern 1 removes it together with everything after it, because the segment it
	// opens is one the caller is not meant to see — measured here, and correct. A gate
	// built on that preamble asserts that an answer survived a pass designed to consume
	// it, and it would have been green while the caller received nothing at all. The
	// non-empty assertion below is what caught it and is why it stays.
	const lead, tail = "<|im_start|>assistant\n", "\n<|end|>"
	r := &libbench.ServedReader{Query: c.Question(), Limit: 10, Preamble: lead, Trailer: tail}
	rec := runStandInTrial(t, cfg, c, r)

	if !rec.RawControlTokenLeak {
		t.Fatalf("FIXTURE: the backend emitted %q and the raw answer does not carry a control token, "+
			"so there is nothing here for the stripping to do. raw:\n%s",
			lead+tail, truncateLive(rec.RawAnswer, 400))
	}
	if !rec.StrippedClean {
		t.Errorf("GATE FAIL: control-token markup reached the caller-facing answer: %s",
			truncateLive(rec.Answer, 400))
	}
	if strings.Contains(rec.Answer, "<|") {
		t.Errorf("GATE FAIL: the caller-facing answer still contains `<|`: %s",
			truncateLive(rec.Answer, 400))
	}
	// Stripping that removes the answer is not stripping. This is `smoke`'s `non_empty`
	// element, and it is here rather than beside the ladder because what it guards
	// against is a strip pass over-reaching, which is ours.
	if strings.TrimSpace(rec.Answer) == "" {
		t.Errorf("GATE FAIL: the stripping removed the whole answer. raw was:\n%s",
			truncateLive(rec.RawAnswer, 400))
	}
	if !rec.Grade.Details["non_empty"] {
		t.Errorf("GATE FAIL: the rubric's `non_empty` element failed after stripping. details=%v",
			rec.Grade.Details)
	}
	if !rec.Grade.Details["stripped_clean"] {
		t.Errorf("GATE FAIL: the rubric's own `stripped_clean` element failed on a stripped answer. "+
			"details=%v", rec.Grade.Details)
	}
	t.Logf("  strip patterns applied: %v", rec.StripPatterns)
	t.Logf("  raw answer begins: %q", truncateLive(rec.RawAnswer, 120))
	t.Logf("  caller answer begins: %q", truncateLive(rec.Answer, 120))

	// The citation check runs over the answer a caller sees, so it must not have been
	// confused by the markup either.
	if got := rec.Fabrications(); len(got) > 0 {
		t.Errorf("GATE FAIL: the answer reproduced what it read and invented nothing, and %v is "+
			"marked fabricated. citations: %s", got, librarian.CitationSummary(rec.Citations))
	}
}

// TestGate_TheSynthesisGatesAreDeterministic is what makes the three gates above gates
// rather than samples.
//
// A moved gate that varies has taken the model's nondeterminism with it, and there is no
// model here to take it from — so a difference between two runs is a difference in the
// corpus, the index or the ranking, which is exactly what a gate over a fixed corpus is
// for. The whole observable outcome is compared: the corpus hash, what the search served
// in order, the rubric element by element, and the answer byte for byte.
//
// Two runs per case and not three. The needle gate's determinism test already runs three
// and these are the same machinery; what a third run of each would add is repetition,
// and what it would cost is real — this file is inside the `-race -count=30` set.
func TestGate_TheSynthesisGatesAreDeterministic(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_TheSynthesisGatesAreDeterministic")()
	for _, name := range []string{"generated-multifact", "generated-confusion", "generated-compound"} {
		t.Run(name, func(t *testing.T) {
			cfg := standInConfig(name+"-determinism", false)
			c := libbench.Cases[name]
			const runs = 2
			type outcome struct{ corpus, served, details, answer string }
			var got [runs]outcome
			for i := 0; i < runs; i++ {
				r := &libbench.ServedReader{Query: c.Question(), Limit: 10}
				rec := runStandInTrial(t, cfg, c, r)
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
					corpus:  rec.Corpus.String(),
					served:  strings.Join(r.ServedPaths(), " "),
					details: d.String(),
					answer:  rec.RawAnswer,
				}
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
		})
	}
}
