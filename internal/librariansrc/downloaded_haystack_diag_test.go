package librariansrc_test

// The moved gates' assertions, over the corpus `principles/gate-test-acceptance.md` §4
// requires (the 2026-08-26 directive "Finish the rubrics, meet the acceptance criteria,
// and stop losing work to git", §2).
//
// # What §4 says and what it is protecting against
//
//	4. Corpus is MMLU real data downloaded from huggingface.co — NOT procedurally generated
//
// It was written after `directives/2026-07-06-librarian-gate-test-mmlu.md`, whose problem
// statement is one sentence: "Previous test used procedurally generated text with MMLU
// category names. That is not benchmark data." The defect was not that the text was
// generated. It was that generated text WORE THE NAME of a benchmark, so a report saying
// "820 MMLU files" described a corpus the same hand had written beside the question and
// the rubric — a haystack that cannot pose a contest, described as one that can.
//
// # Which gates rest on generated corpora, and what it costs
//
// The four `generated-*` cases (generatedrecall.go, generatedsynthesis.go) are the our-code
// halves of the four `mmlu-*` gates, ordered by the 2026-08-23 "constants against another
// corpus" directive so that the halves which do not need a model could run in a suite that
// must not fetch. Everything about them except the surrounding documents is the mmlu-*
// case's own: the same planted documents, the same question, the same rubric, called and
// not copied.
//
// What they cannot pose is the downloaded haystack's contest — six categories of real MMLU
// prose, ten QuALITY passages and ten legal documents, competing in ordinary English. The
// generated haystack's vocabulary is INVENTED, so its documents compete for none of the
// question's words, and generatedrecall.go says so at length and plants its own near-miss
// cluster to compensate. That is a stated distribution, and it is honest as far as it
// goes; it is not what §4 asks for.
//
// So §4 and `manifest/always-run.md` §4a — "every session must be able to check that the
// product works", with nothing fetched — pull in opposite directions for these four gates,
// and neither can simply win. THIS file is the resolution: the same assertions, over the
// downloaded corpus, run from the dataset cache, opt-in.
//
// # It never fetches, and it never substitutes
//
// DatasetCached asks loadCache exactly what writeMixedCorpus asks it, at the same row
// counts, and touches no network. When the datasets are not here the test says NOT RUN and
// names what is missing. It does NOT fall back to the generated corpus: a silent
// substitution of generated text for a downloaded haystack is the whole thing §4 exists to
// prevent, and doing it inside the test written to satisfy §4 would be the same mistake
// with better manners.
//
// It is a *_diag_test.go, so scripts/ci/go-test.sh's filename-derived pattern excludes it
// from the gate — a cold cache would otherwise turn every CI run into three downloads.
// `manifest/always-run.md` carries it as an item a directive runs and quotes.
//
// # How to run it
//
//	TMPDIR=<where the cache is> go test ./internal/librariansrc/ -run TestDiagTheMovedGatesOverTheDownloadedHaystack -v

import (
	"testing"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// downloadedFor pairs a generated case with the downloaded one it stands in for, and
// names the documents the gate is about.
type downloadedFor struct {
	generated  string
	downloaded string
	// answering are the documents that hold what the question asks for. Not reaching
	// one is a retrieval miss and the gate fails on it.
	answering []string
	// contested are documents the case needs SERVED for a rubric element to mean
	// anything — the decoy `decoy_absent` is about. Not serving one is not a retrieval
	// miss; it is the case's own contest failing to be posed over this corpus, which is
	// a different finding and says so.
	contested []string
}

func downloadedGatePairs() []downloadedFor {
	return []downloadedFor{
		{generated: "generated-recall", downloaded: "mmlu-recall",
			answering: []string{libbench.NeedlePath}},
		{generated: "generated-multifact", downloaded: "mmlu-multifact",
			answering: []string{libbench.SynthRevertPath, libbench.SynthReaddPath}},
		{generated: "generated-confusion", downloaded: "mmlu-confusion",
			answering: []string{libbench.SynthStackPath},
			contested: []string{libbench.SynthDecoyPath}},
		{generated: "generated-compound", downloaded: "mmlu-compound",
			answering: []string{
				libbench.SynthMigrationPath, libbench.SynthRebuildPath, libbench.SynthReviewPath}},
	}
}

func TestDiagTheMovedGatesOverTheDownloadedHaystack(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDiagTheMovedGatesOverTheDownloadedHaystack")()
	cached, what := libbench.DatasetCached()
	if !cached {
		t.Fatalf("NOT RUN, and a check that could not run is not a check that passed.\n"+
			"  missing:     the downloaded haystack — %s\n"+
			"  NOT CHECKED: that the moved gates' assertions hold over MMLU real data "+
			"downloaded from huggingface.co, which is what principles/gate-test-acceptance.md §4 "+
			"requires of a gate corpus.\n"+
			"  This test does NOT fall back to the generated corpus. Substituting generated text for "+
			"a downloaded haystack is what §4 exists to prevent.\n"+
			"  Populate the cache by running the mmlu-tier cases once with network access, then "+
			"re-run with the same TMPDIR.", what)
	}
	t.Logf("downloaded haystack: %s", what)

	for _, p := range downloadedGatePairs() {
		t.Run(p.downloaded, func(t *testing.T) {
			cfg := standInConfig("downloaded-"+p.downloaded, false)
			c := libbench.Cases[p.downloaded]

			// The fixture first, as always: what the question retrieves, before anything
			// is graded. A subject that is not reached means the gate would be blaming a
			// model for a retrieval miss.
			ranked := quoteRetrieval(t, cfg, c, 20)
			requireRetrieved(t, ranked, p.answering...)

			r := &libbench.ServedReader{Query: c.Question(), Limit: 10}
			rec := runStandInTrial(t, cfg, c, r)

			held := servedSet(rec)
			for _, s := range p.answering {
				if !held[s] {
					t.Errorf("GATE FAIL: %s was retrieved at rank %d over the DOWNLOADED haystack and "+
						"was not put in front of the answerer. read paths=%v", s, rankOf(ranked, s), rec.ReadPaths)
				}
			}
			// The contested documents, which are a different statement. An element about
			// a document the answerer never saw is not passing because the answer
			// declined it — it is passing because nothing was there to decline, and that
			// is the fixture failing to pose the case's own difference over this corpus.
			for _, s := range p.contested {
				if held[s] {
					continue
				}
				t.Errorf("FIXTURE NOT POSED over the DOWNLOADED haystack: %s ranks %d of %d retrieved "+
					"and never reaches the answerer, so the element it is the subject of passes on an "+
					"answer that was never tempted. This is not a retrieval defect and it is not fixed "+
					"by widening anything: the case's contest exists over the generated haystack, where "+
					"the same document IS served, and not over the corpus §4 requires. Fixing it means "+
					"either a corpus a directive authorises or a question that pulls the document, and "+
					"neither is this test's to choose. read paths=%v",
					s, rankOf(ranked, s), len(ranked), rec.ReadPaths)
			}

			// And the same comparison the generated twin makes: the rubric's verdicts
			// over this corpus, element by element, beside the generated one's. They are
			// logged rather than required equal — the two corpora are different
			// haystacks and the point of running both is to see where they differ, not
			// to assert they cannot.
			gen := libbench.Cases[p.generated]
			gr := &libbench.ServedReader{Query: gen.Question(), Limit: 10}
			genRec := runStandInTrial(t, cfg, gen, gr)
			t.Logf("rubric over the downloaded haystack vs the generated one (%s vs %s):",
				p.downloaded, p.generated)
			for _, k := range sortedDetailKeys(rec.Grade.Details) {
				same := "same"
				if rec.Grade.Details[k] != genRec.Grade.Details[k] {
					same = "DIFFERS"
				}
				t.Logf("  %-24s downloaded=%-5v generated=%-5v  %s",
					k, rec.Grade.Details[k], genRec.Grade.Details[k], same)
			}
		})
	}
}
