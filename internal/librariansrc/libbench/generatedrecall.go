package libbench

// generated-recall: mmlu-recall's question, needle and RUBRIC over a GENERATED
// haystack instead of a downloaded one (the 2026-08-26 directive "the quality gates
// run without a deployment", §2).
//
// # Why this case exists
//
// `mmlu-recall` builds its haystack by downloading MMLU, QuALITY and legalbench from
// HuggingFace. That is a fetch, and a gate that fetches cannot run in the ordinary
// suite. Everything else about the case — the planted needle, the question, and every
// element of the rubric — is independent of where the surrounding documents came from:
// the haystack's job is to be a large body of plausible material the needle has to be
// found among, and a generated corpus is that by construction and states its
// distribution besides.
//
// # The rubric is not restated here
//
// Grade DELEGATES to mmluRecall, literally. Two copies of a rubric drift, and the whole
// point of moving a gate is that it keeps judging what it judged; a rubric retyped
// beside the corpus it grades is the shape that lets "the moved gate is green" and "the
// gate is green" become two different statements while nobody compares them.
//
// # What the generated haystack is, and what it is not
//
// It is Generate's own corpus at a fixed seed and a fixed spec, so the bytes are the
// same on every host and in every run, and the generator refuses to return a corpus it
// cannot vouch for.
//
// Its vocabulary is INVENTED, though — the words are minted per corpus from a Zipf draw
// — and measured on this seed, not one of the 150 documents contains "fuigo", "build
// tool", "july 3", "2026-07-03" or "readme". A needle among 150 documents that compete
// for none of its words is not found, it is the only thing there, and a gate resting on
// that would be reporting the absence of a contest as a retrieval result.
//
// So the case plants its OWN near-misses, in the question's language: documents about
// build tools, setup procedures, installation and project documentation that do not
// carry the answer. That is the same construction Spec.NearMissLevels applies to the
// generator's own questions — a tight cluster that keeps being returned and keeps
// stopping short — written by hand here because the needle is not one of the
// generator's questions and the generator cannot plant near-misses for a fact it did
// not mint.
//
// What this case still does NOT establish is the downloaded haystack's contest:
// six categories of real MMLU prose, ten QuALITY passages and ten legal documents, all
// of them competing in ordinary English, ranked by an embedder that knows what the
// words mean. That contest belongs to the live gate and stays there. What is here is a
// stated, measurable one, and the gate that runs it measures it on what the question
// actually retrieves before it measures anything else.
//
// # And it is a LEXICAL contest, because a stand-in embedder cannot hold a semantic one
//
// Measured on this corpus with the feature-hashed stand-in (HashEmbedder), on the fused
// route: the needle ranks 12th of 20 with NO near-misses at all, behind eleven documents
// of invented vocabulary that share not one word with the question. The lexical half
// ranks it first — it is the only document holding the question's words — and the vector
// half, which has no meaning to contribute, ranks noise above it; the fusion then
// blends the two. Add the near-miss cluster and it falls to 17th.
//
// That is not a defect in the ranking and it must not be reported as one. It is what a
// stand-in embedder IS: cosine over hashed term frequencies, with no notion that "when
// was it added" and "was added on July 3, 2026" are about the same thing. So the gate
// built on this case runs the LEXICAL route and says so, and the fused route's ranking
// at haystack scale stays on the ladder where a real embedder is.

import (
	"context"
	"fmt"
	"sync"

	"github.com/sopranoworks/shoka/pkg/librarian"
)

const (
	// GeneratedHaystackSeed fixes the corpus. It is written down rather than drawn so
	// that a result naming this case names one corpus and not a family of them.
	GeneratedHaystackSeed uint64 = 0x5ee_d_ca11_ab1e

	// generatedHaystackDocs is the haystack's size, chosen to sit alongside the
	// downloaded one it stands in for: the mixed MMLU/QuALITY/legal corpus is 141
	// documents, and a needle found among 150 is found under the same pressure — well
	// past the search limit, so the answering document has to be ranked rather than
	// stumbled on.
	generatedHaystackDocs = 150

	// generatedHaystackQuestions is the generator's own planted question count. This
	// case does not ask them — it asks the needle's question — but the generator plants
	// questions to build near-misses and supersession around, and those are what make
	// the haystack a haystack rather than 150 unrelated files.
	generatedHaystackQuestions = 8

	// needleNearMisses is how many documents discuss the needle's SUBJECT without
	// carrying its answer. Twelve rather than a handful because the search limit and
	// the auto-read window are both small: the point is that the needle has to be
	// ranked above a cluster larger than the window, not merely present in it.
	needleNearMisses = 12
)

// needleNearMiss is one document in the question's own language that stops short of
// answering it.
//
// It carries the question's content words — build tool, setup procedure, project
// documentation — so a lexical match on the question alone does not separate the needle
// from these. What is NOT here is the answer: no "fuigo", no "July 3", no "2026-07-03".
// A near-miss that leaked any of them would make the case unanswerable-by-construction
// rather than merely contested, and the gate measures their absence rather than
// trusting this comment.
//
// It says each of those words ONCE. The first draft repeated them and closed with a
// keyword line, and that is not a near-miss cluster — it is a better lexical match than
// the answer, and a corpus built that way asks whether keyword stuffing wins, which it
// does. The fixture was corrected; the rubric was not touched, and what the gate quotes
// before it grades is the ranking this shape actually produces.
//
// The filename dates run AFTER the needle's 2026-07-03 deliberately. Dated earlier,
// every one of them would lose the recency tie-break to the needle for free, and the
// gate would be reporting a date comparison as a retrieval result.
func needleNearMiss(i int) string {
	return fmt.Sprintf("# Working group note %02d\n\n"+
		"The working group met to review how the project documentation is organised and "+
		"which sections have owners. The build tool came up: two members asked where its "+
		"setup procedure is written down, and the question was carried over to the next "+
		"session.\n\nNothing was decided here and no document was changed.\n", i)
}

// needleNearMissPath is the near-miss cluster's path shape.
func needleNearMissPath(i int) string {
	return fmt.Sprintf("notes/2026-07-%02d-working-group-note-%02d.md", 4+i, i)
}

// GeneratedHaystackSpec is the corpus this case is built on, stated in full so a report
// can quote it.
func GeneratedHaystackSpec() Spec {
	s := DefaultSpec()
	s.Seed = GeneratedHaystackSeed
	s.Documents = generatedHaystackDocs
	s.Questions = generatedHaystackQuestions
	return s
}

// generatedHaystack builds it once per process. The seed is fixed, so the corpus is the
// same every time and memoising changes nothing about what is measured; what it changes
// is that `-count=30` generates once instead of thirty times.
var generatedHaystack = sync.OnceValues(func() (*GenCorpus, error) {
	return Generate(GeneratedHaystackSpec())
})

// GeneratedHaystack returns the fixed-seed haystack, so a caller can state what it ran
// on without rebuilding it.
func GeneratedHaystack() (*GenCorpus, error) { return generatedHaystack() }

// NeedlePath and NeedleMissingDoc are exported so a gate can name the documents this
// case is about without declaring their paths a second time. Two declarations of the
// same path drift, and a gate asserting on the wrong one still passes.
const (
	NeedlePath       = needlePath
	NeedleMissingDoc = needleMissingDoc
)

type generatedRecall struct{}

func (generatedRecall) Name() string { return "generated-recall" }

// Tier is TierSynthesis and not TierMMLU, and the difference is the whole point: the
// tiers say what a case COSTS, and this one costs no network.
func (generatedRecall) Tier() Tier       { return TierSynthesis }
func (generatedRecall) Question() string { return needleQuestion }

func (generatedRecall) Build(_ context.Context, w CorpusWriter) error {
	c, err := GeneratedHaystack()
	if err != nil {
		return fmt.Errorf("generated haystack: %w", err)
	}
	// In the generator's own order, which is path order after dedupePaths — the same
	// discipline writeAll enforces for the hand-planted corpora, and for the same
	// reason: the write order decides which documents are "newer" than which.
	for _, d := range c.Docs {
		if err := w.Write(d.Path, d.Text()); err != nil {
			return fmt.Errorf("write %s: %w", d.Path, err)
		}
	}
	// Then the near-miss cluster, in path order, which here is also index order.
	for i := 0; i < needleNearMisses; i++ {
		if err := w.Write(needleNearMissPath(i), needleNearMiss(i)); err != nil {
			return fmt.Errorf("write near-miss %d: %w", i, err)
		}
	}
	// The needle goes in LAST, exactly as mmlu-recall writes it after its haystack.
	return w.Write(needlePath, needleContent)
}

// Rubric and Grade are mmluRecall's, called rather than copied. See the file comment.
// The needle is planted at the same path, so the elements' subject is the same document.
func (generatedRecall) Rubric() Rubric                   { return mmluRecall{}.Rubric() }
func (generatedRecall) Grade(res librarian.Result) Grade { return mmluRecall{}.Grade(res) }
