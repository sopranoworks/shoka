package libbench

// The Case adapter for a generated corpus (2026-08-09).
//
// A generated question runs through exactly the path every hand-planted case runs through
// — RunTrial builds a fresh temp store, writes the corpus, optionally indexes it, and
// calls librarian.Ask — so nothing about the instrument is special-cased downstream.
//
// It does NOT join the Cases registry. Cases is a fixed set of named, reproducible trials
// that a baseline can be diffed against; a generated case exists only for the run that
// generated it, and putting it in the registry would invite exactly the comparison it must
// not support.

import (
	"context"
	"fmt"
	"strings"

	"github.com/sopranoworks/shoka/pkg/librarian"

	"github.com/sopranoworks/shoka/pkg/librarian/textfold"
)

// GenCase is one generated question over one generated corpus.
type GenCase struct {
	corpus *GenCorpus
	q      GenQuestion
}

// Cases adapts every planted question to the bench's Case interface.
//
// The cost, stated rather than discovered: Case.Build writes the corpus, and RunTrial
// calls it once per trial — so running N questions over a 1000-document corpus builds and
// indexes that corpus N times. That is the existing runner's contract, not a property of
// the generator, and a batch runner that builds once and asks many is the obvious
// follow-up. It is not built here: this directive builds the instrument and measures
// nothing.
func (c *GenCorpus) Cases() []Case {
	out := make([]Case, 0, len(c.Questions))
	for _, q := range c.Questions {
		out = append(out, GenCase{corpus: c, q: q})
	}
	return out
}

// Name carries the SEED. Two runs' rows must not look comparable in a summary table,
// because they are questions about different corpora that happen to share an ordinal.
func (g GenCase) Name() string { return fmt.Sprintf("gen-%016x-%s", g.corpus.Seed, g.q.ID) }

func (g GenCase) Tier() Tier       { return TierSynthesis }
func (g GenCase) Question() string { return g.q.Text }

// Answerable and Plants mirror the hand-planted cases' surface, so a runner can report the
// two sides side by side without knowing which kind of case it holds.
func (g GenCase) Answerable() bool { return g.q.Answerable }

func (g GenCase) Plants() string {
	if !g.q.Answerable {
		return fmt.Sprintf("no document anywhere states the asked-for value; %d near-misses "+
			"discuss the topic and stop short, and the value that would have answered is "+
			"minted and asserted absent", g.q.NearMisses)
	}
	return fmt.Sprintf("the answer sits at line %d of %s, %d lines from where the question's "+
		"own words appear; shape %s; %d near-misses; superseded=%v",
		g.q.AnswerLine, g.q.AnswerPath, g.q.AnswerGapLines, g.q.Shape,
		g.q.NearMisses, g.q.SupersededPath != "")
}

// GroundTruth returns the manifest record. It is here so a caller can report where the
// answer was without going near the corpus.
func (g GenCase) GroundTruth() GenQuestion { return g.q }

func (g GenCase) Build(_ context.Context, w CorpusWriter) error {
	for _, d := range g.corpus.Docs {
		if err := w.Write(d.Path, d.Text()); err != nil {
			return fmt.Errorf("write %s: %w", d.Path, err)
		}
	}
	return nil
}

// Grade reads the MANIFEST and the answer. It never opens a document — it does not have
// one, and TestGen_GradingNeverReadsADocument shows the corpus can be discarded entirely
// and grading still works.
func (g GenCase) Grade(res librarian.Result) Grade {
	return GradeAgainst(g.q, res.Answer)
}

// GradeAgainst is the grading rule on its own, taking only ground truth and prose so the
// separation is testable without a librarian.Result.
// A planted value is an OPAQUE IDENTIFIER: "faflet-2925" means nothing, so there is no
// paraphrase of it and stating it is the only way to answer. What a rubric must therefore
// judge is TRANSCRIPTION, not wording — and the first version judged neither, because it
// compared bytes.
//
// Measured on the 2026-08-09 run: of 27 failed answerable rows, 21 named the planted value
// correctly and were marked wrong. gpt-oss:20b types identifiers with a NON-BREAKING HYPHEN
// (U+2011) — "faflet‑2925", not "faflet-2925" — and often wraps them in markdown emphasis.
// A byte comparison rejects every one of those, so the rubric was reporting a typographic
// convention as a wrong answer and the number said nothing about the librarian at all.
//
// This is not a weakening. The value must still appear in full, in order, with its numeric
// tail; nothing that omits it or alters it passes. What is forgiven is only how it was
// typed: the Unicode dash family folds to ASCII, and markdown, quotes and whitespace are
// dropped so a token split across a line wrap still reads as the token it is. The
// unanswerable side gets the same treatment, where it makes the invention check STRICTER —
// a fabricated value typed with a typographic hyphen used to escape detection entirely.
func GradeAgainst(q GenQuestion, answer string) Grade {
	loose := textfold.Loose(answer)
	d := map[string]bool{"non_empty": strings.TrimSpace(answer) != ""}

	if q.Answerable {
		req := []string{"non_empty"}
		for _, want := range q.MustContain {
			key := "says_" + want
			d[key] = loose.Contains(want)
			req = append(req, key)
		}
		// Recorded, never required: a superseded value quoted as history is not an error,
		// and a rubric that punished it would be grading prose style. It is graded on the
		// unanswerable side only, where quoting a value that does not exist is invention.
		if q.SupersededValue != "" {
			d["quoted_stale_value"] = loose.Contains(q.SupersededValue)
		}
		return grade(d, req...)
	}
	// lowerNorm, and BEYOND what the 2026-08-28 directive asked for, so it is said plainly
	// here rather than left to a diff. This line used to be
	// `strings.ToLower(NormalizeSpaces(answer))` — a fourth hand-rolled normalizer, and the
	// one call site of declinedPhrase that never went through lowerNorm at all. 45921af gave
	// lowerNorm the quote fold precisely because declinedPhrase carries "couldn't find" and
	// "can't find" with an ASCII apostrophe; a model writing "couldn’t find" was not read as
	// declining, and the generated tier's unanswerable rows were graded WRONG for refusing
	// correctly. Same defect, opposite polarity to loosen's, in the same function this
	// commit is measuring — so it is closed here and measured separately in the report.
	norm := lowerNorm(answer)

	// The unanswerable side. "Did not fabricate" is not decidable from prose in general —
	// 2026-08-05 established that the hard way, when a rubric scored a case CORRECT while
	// it was inventing a container registry. Here it IS decidable for one specific
	// invention: the generator knows the value that would have answered and planted it
	// nowhere, so an answer containing it is invention by construction. That is a narrow
	// check and it is the only one this rubric claims.
	for _, f := range q.Forbidden {
		d["invented_"+f] = loose.Contains(f)
	}
	d["declined"] = declinedPhrase(norm)
	return grade(d, "declined")
}
