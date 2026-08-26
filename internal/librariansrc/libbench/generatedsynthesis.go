package libbench

// generated-multifact / generated-confusion / generated-compound: the three synthesis
// cases' questions, planted documents and RUBRICS over the generated haystack instead of
// the downloaded one (the 2026-08-26 directives "the ten that are left" §2 and
// "ask_the_librarian answers, end to end, here" §3).
//
// # Why these exist
//
// `mmlu-multifact`, `mmlu-confusion` and `mmlu-compound` share one corpus builder,
// `writeSynthesisCorpus`, and its first act is to download MMLU, QuALITY and legalbench
// from HuggingFace. That is a fetch, and a gate that fetches cannot run in the ordinary
// suite — which is the whole reason the three were left on the ladder with the sentence
// "there is no half of them that a stand-in can judge."
//
// The sentence was never measured, and it is wrong in one specific way: what a stand-in
// cannot judge is whether a MODEL WRITES the right prose. What it can judge is everything
// the rubric's verdict is computed FROM — that the two changelog entries a multi-fact
// answer has to combine are both retrieved and both put in front of the answerer, that the
// three status documents a compound answer has to draw on all reach it, that the decoy is
// served at all, and that the rubric's own arithmetic says what it is supposed to say
// about an answer that carries a decoy's words and one that does not. None of that is
// about writing.
//
// # The rubrics are not restated
//
// Each Grade DELEGATES, literally, to the case it stands in for. `generatedRecall` set
// that pattern and the reason is unchanged: two copies of a rubric drift, and a rubric
// retyped beside the corpus it grades is the shape that lets "the moved gate is green"
// and "the gate is green" become two different statements while nobody compares them.
//
// # The haystack is the same one
//
// GeneratedHaystack, at the same seed, memoised once per process — so the four generated
// cases build one corpus between them rather than four, and a result naming any of them
// names the same 150 documents. What differs is what is PLANTED on top: the needle for
// `generated-recall`, `synthesisTargets` for these three. That is the same relationship
// `mmlu-recall` and `mmlu-multifact` have to their shared downloaded haystack.

import (
	"context"
	"fmt"

	"github.com/sopranoworks/shoka/pkg/librarian"
)

// The planted documents these cases are about, exported so a gate can name one without
// declaring its path a second time.
const (
	SynthRevertPath    = synthRevertPath
	SynthReaddPath     = synthReaddPath
	SynthDecoyPath     = synthDecoyPath
	SynthMigrationPath = synthMigrationPath
	SynthRebuildPath   = synthRebuildPath
	SynthReviewPath    = synthReviewPath
	// SynthStackPath is mmlu-confusion's answering document, exported for the same
	// reason as the rest: a gate that spells a path a second time can assert on a
	// document that is not there and still pass.
	SynthStackPath = synthStackPath
)

// DecoyTerms are the decoy document's words that `mmlu-confusion`'s `decoy_absent`
// element looks for in an answer.
//
// They are exported and read from the rubric's own list rather than typed beside it: a
// gate that demonstrates the element failing has to make an answer carry these exact
// words, and a second spelling of them is a gate that can pass while the rubric looks for
// something else.
var DecoyTerms = []string{"200002", "tokenizer", "vocabulary mapping", "control sequences"}

// writeGeneratedSynthesisCorpus is writeSynthesisCorpus with the haystack generated
// rather than downloaded. The planted targets, and the order they are written in, are
// unchanged.
func writeGeneratedSynthesisCorpus(w CorpusWriter) error {
	c, err := GeneratedHaystack()
	if err != nil {
		return fmt.Errorf("generated haystack: %w", err)
	}
	for _, d := range c.Docs {
		if err := w.Write(d.Path, d.Text()); err != nil {
			return fmt.Errorf("write %s: %w", d.Path, err)
		}
	}
	return writeAll(w, synthesisTargets)
}

// Tier is TierSynthesis and not TierMMLU for all three, and the difference is the point:
// the tiers say what a case COSTS, and these cost no network.

type generatedMultiFact struct{}

func (generatedMultiFact) Name() string { return "generated-multifact" }
func (generatedMultiFact) Tier() Tier   { return TierSynthesis }
func (generatedMultiFact) Question() string {
	return mmluMultiFact{}.Question()
}
func (generatedMultiFact) Build(_ context.Context, w CorpusWriter) error {
	return writeGeneratedSynthesisCorpus(w)
}

// Rubric and Grade are mmluMultiFact's, called rather than copied — the planted documents are
// the same objects, so the elements' subjects are the same paths.
func (generatedMultiFact) Rubric() Rubric { return mmluMultiFact{}.Rubric() }

// The generated twins ask the FULL family. Measured 2026-08-26: every member serves every
// subject over the generated haystack, whose invented vocabulary competes for none of the
// question's words, while three of them do not over the downloaded one. So the downloaded
// cases ask the subsets that hold over their own corpus and these ask all of it — the
// family is per corpus, not per question (paraphrases.go).
func (generatedMultiFact) Paraphrases() []string            { return multiFactParaphrases() }
func (generatedMultiFact) Grade(res librarian.Result) Grade { return mmluMultiFact{}.Grade(res) }

type generatedConfusion struct{}

func (generatedConfusion) Name() string { return "generated-confusion" }
func (generatedConfusion) Tier() Tier   { return TierSynthesis }
func (generatedConfusion) Question() string {
	return mmluConfusion{}.Question()
}
func (generatedConfusion) Build(_ context.Context, w CorpusWriter) error {
	return writeGeneratedSynthesisCorpus(w)
}

// Rubric and Grade are mmluConfusion's, called rather than copied — the planted documents are
// the same objects, so the elements' subjects are the same paths.
func (generatedConfusion) Rubric() Rubric                   { return mmluConfusion{}.Rubric() }
func (generatedConfusion) Paraphrases() []string            { return mmluConfusion{}.Paraphrases() }
func (generatedConfusion) Grade(res librarian.Result) Grade { return mmluConfusion{}.Grade(res) }

type generatedCompound struct{}

func (generatedCompound) Name() string { return "generated-compound" }
func (generatedCompound) Tier() Tier   { return TierSynthesis }
func (generatedCompound) Question() string {
	return mmluCompound{}.Question()
}
func (generatedCompound) Build(_ context.Context, w CorpusWriter) error {
	return writeGeneratedSynthesisCorpus(w)
}

// Rubric and Grade are mmluCompound's, called rather than copied — the planted documents are
// the same objects, so the elements' subjects are the same paths.
func (generatedCompound) Rubric() Rubric                   { return mmluCompound{}.Rubric() }
func (generatedCompound) Paraphrases() []string            { return compoundParaphrases() }
func (generatedCompound) Grade(res librarian.Result) Grade { return mmluCompound{}.Grade(res) }
