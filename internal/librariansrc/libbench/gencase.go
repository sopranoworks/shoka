package libbench

// The Case adapter for a generated corpus (2026-08-09).
//
// A generated question runs through exactly the path every hand-planted case runs through
// — RunReach builds a fresh temp store, writes the corpus, optionally indexes it, and
// puts the question to the search — so nothing about the instrument is special-cased downstream.
//
// It does NOT join the Cases registry. Cases is a fixed set of named, reproducible trials
// that a baseline can be diffed against; a generated case exists only for the run that
// generated it, and putting it in the registry would invite exactly the comparison it must
// not support.

import (
	"context"
	"fmt"
)

// GenCase is one generated question over one generated corpus.
type GenCase struct {
	corpus *GenCorpus
	q      GenQuestion
}

// Cases adapts every planted question to the bench's Case interface.
//
// The cost, stated rather than discovered: Case.Build writes the corpus, and RunReach
// calls it once per check — so running N questions over a 1000-document corpus builds and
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

// Needed is the document the planted value sits in, and nothing for an unanswerable question:
// the generator knows the answering document by construction and records it in the manifest.
func (g GenCase) Needed() []string {
	if !g.q.Answerable || g.q.AnswerPath == "" {
		return nil
	}
	return []string{g.q.AnswerPath}
}

// Decoys is the earlier document carrying a different value, when the question has one.
func (g GenCase) Decoys() []string {
	if g.q.SupersededPath == "" {
		return nil
	}
	return []string{g.q.SupersededPath}
}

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
