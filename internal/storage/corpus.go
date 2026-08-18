package storage

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/internal/storage/search"
	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// projectCorpus is one project's readable side, BOUND before a question is raised of
// it and resolved when the field opens.
//
// It is what search.Corpus is implemented by, and it is why no stage of the
// derivation takes a namespace, a project name or a resolved directory: this value
// knows which project it is because it was made for that project, and every method
// below takes only the question.
//
// # It is per search
//
// One is made at the door and lives exactly as long as one search. That is what lets
// it remember what its own retrievals returned — which the ANSWER asks it for, to
// report a result's provenance — without any of that travelling beside the candidates.
// A candidate names no retrieval; the retrieval remembers what it retrieved.
type projectCorpus struct {
	s         *FSGitStorage
	namespace string
	project   string
	// dir is where the corpus resolved to, settled once when the field opened.
	dir string
	// st is the project's chunk index, or nil for a project with nothing embedded
	// yet. Read once, when the field opens, because both retrievals and the answer
	// ask for it.
	st *vectorindex.Store

	// terms is the term retrieval's output, computed once. Both derivations ask for
	// it — ToCvec contains ToClex — and the retrieval is a corpus scan, so it is
	// remembered here rather than run twice. It is NOT a score map beside the
	// candidates: nothing outside this type reads it, and what the answer reports as
	// a document's term score it reads from the term derivation's own candidates.
	terms    []search.Retrieved
	termsRun bool
	coverage TermCoverage

	// vec is what the question's phrase embedded to, kept from the one call the
	// derivation made. The ANSWER needs it — a substring match's reported similarity
	// is the cosine between the question and that file's best part, which is a
	// different question from anything the retrievals asked — and the question the
	// door holds is the unembedded one, because embedding is ToCvec's and happens
	// inside it. One embed per search either way.
	vec *vector.EvaluationVector

	// meaning is what the cosine retrieval returned, by path: the file's own
	// similarity and the span of the chunk that scored it.
	//
	// This is the provenance the answer's `match` field reports, and it lives here
	// because provenance is the RETRIEVAL's business. A candidate that named which
	// retrieval found it would grow a field per retrieval, which is exactly the shape
	// the path was reorganised to remove; asking the retrieval what it retrieved adds
	// nothing to a candidate and nothing travels beside the set.
	meaning map[string]VectorSearchResult
}

// corpusFor binds a corpus to one project for one search. It is the door's, and the
// door's alone: nothing else in this package makes one.
func (s *FSGitStorage) corpusFor(namespace, projectName string) *projectCorpus {
	return &projectCorpus{s: s, namespace: namespace, project: projectName}
}

// Open resolves the corpus. A project that cannot be resolved is the one failure a
// question can have before it has retrieved anything, and it is reported here rather
// than as an empty result.
func (c *projectCorpus) Open() error {
	dir, err := c.s.getProjectPath(c.namespace, c.project)
	if err != nil {
		return err
	}
	c.dir = dir
	c.st = c.s.vectorForRead(c.namespace, c.project)
	c.meaning = make(map[string]VectorSearchResult)
	return nil
}

// Embedding is what the question's phrase embeds to.
//
// A corpus with no embedder configured returns (nil, nil): not an error, and not a
// degradation of this retrieval — it is what makes the question the term
// derivation's, which is a whole derivation.
func (c *projectCorpus) Embedding(ctx context.Context, q search.Q) (*vector.EvaluationVector, error) {
	if !c.s.VectorConfigured() {
		return nil, nil
	}
	cfg := c.s.currentVecConfig()
	v, err := cfg.Embedder.Embed(ctx, q.Text())
	if err != nil {
		return nil, err
	}
	if v == nil {
		// An Embedder returning (nil, nil) is permitted by the interface and done by
		// neither shipped implementation; it used to be a panic at the first
		// dereference.
		return nil, vector.ErrNilVector
	}
	c.vec = v
	return v, nil
}

// Terms is the term retrieval: every document whose terms the question matched, best
// first, each at the line its most informative matched term first occurs on.
//
// # The position is a line, and it is read rather than counted
//
// It comes from the term table the write-side scan recorded when the document landed
// (index.LexTerm.Line). No file is opened here, nothing is partitioned, and nothing
// converts a byte offset into a line — see TestNoPlaceConvertsAByteOffsetToALine.
//
// # The part is absent, and that is a property of the part
//
// A document's line boundaries are a function of its bytes. Its PARTITION is not:
// chunking.SplitHeadings takes the configured embedder's derived byte bound, so the
// same bytes partition differently under different embedders, and a document that
// landed before any embedder was configured has no bound at all. So what this
// retrieves is a position in a document with no partition, which is what a provisional
// chunk is. TestThePartitionIsNotAPropertyOfTheDocument holds all three of those.
//
// # Best-effort
//
// A project whose statistics cannot be read retrieves nothing. A missing term
// retrieval degrades recall; it must never fail a search.
func (c *projectCorpus) Terms(q search.Q) []search.Retrieved {
	if c.termsRun {
		return c.terms
	}
	c.termsRun = true

	// The ONE split of the question's text on the term side: termCoverage and
	// lexicalRank take this slice rather than re-splitting the string.
	qterms := lexicalTokens(q.Text())
	stats := c.s.lexicalStatsFor(c.namespace, c.project, qterms)
	if stats == nil || stats.n == 0 {
		// No term table means no measurement — NOT "every term is absent". Reporting
		// the latter would make an unavailable index indistinguishable from a query
		// whose words the corpus does not use.
		return nil
	}
	c.coverage = stats.termCoverage(qterms)
	ranked := lexicalRank(stats, qterms)
	// The retrieval bounds its own work at the field's seats. It is not how the bound
	// is enforced — the gate applies it too — so a retrieval that got this wrong would
	// waste its own time and could not widen what is held.
	if n := q.Seats(); n > 0 && len(ranked) > n {
		ranked = ranked[:n]
	}
	out := make([]search.Retrieved, 0, len(ranked))
	for _, h := range ranked {
		// termLine runs AFTER the truncation, so the lookup is done at most `seats`
		// times rather than once per document in the corpus, and it reads the table
		// already in hand.
		at, err := document.NewChunk(document.NewFileRef(h.Path), document.Part{}, stats.termLine(qterms, h.Path))
		if err != nil {
			// The only ways this can fail are an empty path and a line below zero,
			// neither of which the scoring can produce. Reported rather than repaired.
			c.s.log().Debug("term retrieval: position names nothing",
				slog.String("path", h.Path), slog.String("reason", err.Error()))
			continue
		}
		out = append(out, search.Retrieved{At: at, Score: h.Score})
	}
	c.terms = out
	return out
}

// Meanings is the cosine retrieval: the part of each file whose vector is closest to
// the question's, best first, carrying the vector it was measured by.
//
// It returns the chunk and not a number. The evaluation is the QUESTION's, computed
// where the candidate is made, so there is no way for a retrieval to assert a
// similarity nothing measured.
func (c *projectCorpus) Meanings(_ context.Context, q search.Q) ([]document.Chunk, error) {
	if c.st == nil {
		// The project has nothing embedded yet. The backend is available, so this is
		// not a degradation — there is simply nothing to retrieve.
		return nil, nil
	}
	dq, err := document.NewQuery(q.Text(), q.Vector())
	if err != nil {
		return nil, err
	}
	results, err := c.s.vectorSearchChunks(c.st, dq, q.Seats())
	if err != nil {
		return nil, err
	}
	out := make([]document.Chunk, 0, len(results))
	for _, r := range results {
		v := c.s.chunkVecsForPath(c.st, r.Path, dq, document.Chunk{})
		if !v.Found {
			continue
		}
		c.meaning[r.Path] = r
		out = append(out, v.BestChunk)
	}
	return out, nil
}

// Passage is the text of what a candidate points at, for the judge.
//
// A resolved candidate names a part, so the passage is that part's lines; a
// provisional one names a document and a position, so it is the document's head —
// which is what the term retrieval has always had to show, because BM25 scores a
// whole document and determines no passage.
func (c *projectCorpus) Passage(_ search.Q, at document.Chunk) string {
	if at.Resolved() {
		span := at.Span()
		return c.chunkText(at.Key(), span.StartLine, span.EndLine)
	}
	return c.headText(at.Key())
}

// Judge is the reranker this deployment has, or nil for one that has none.
func (c *projectCorpus) Judge() search.Judge { return c.s.rerankJudge() }

// -- what the ANSWER asks, which is not part of the path --------------------------

// substrings is the exact retrieval: the walk, unchanged byte for byte. It is the
// answer's material rather than the derivation's — the two derivations are BM25 and
// the cosine — and it is here so the door needs no namespace either.
func (c *projectCorpus) substrings(q search.Q) ([]SearchMatch, error) {
	dq, err := document.NewQuery(q.Text(), nil)
	if err != nil {
		return nil, err
	}
	return c.s.SearchFiles(c.namespace, c.project, dq, q.SearchIn().String())
}

// coverageOfTerms is which of the question's terms exist in the corpus at all. It is
// a property of the QUESTION and the corpus, so it does not vary with the limit or the
// ordering, and it belongs to no candidate.
func (c *projectCorpus) coverageOfTerms() TermCoverage { return c.coverage }

// retrievedByMeaning is what the cosine retrieval returned for a path, and whether it
// returned it at all. It is the provenance the answer reports.
func (c *projectCorpus) retrievedByMeaning(path string) (VectorSearchResult, bool) {
	r, ok := c.meaning[path]
	return r, ok
}

// bestChunkFor is the file's highest-scoring part against the question — the
// similarity the answer reports for a substring match, and the chunk span beside it.
func (c *projectCorpus) bestChunkFor(q search.Q, path string) pathChunkView {
	if c.st == nil {
		return pathChunkView{}
	}
	dq, err := document.NewQuery(q.Text(), c.vec)
	if err != nil {
		return pathChunkView{}
	}
	return c.s.chunkVecsForPath(c.st, path, dq, document.Chunk{})
}

// hasChunkIndex reports whether the project has anything embedded at all.
func (c *projectCorpus) hasChunkIndex() bool { return c.st != nil }

// chunkText reads a file's [startLine,endLine) lines and returns a trimmed,
// length-capped excerpt. Best-effort: "" on any read error.
func (c *projectCorpus) chunkText(rel string, startLine, endLine int) string {
	data, err := os.ReadFile(filepath.Join(c.dir, filepath.FromSlash(rel)))
	if err != nil {
		return ""
	}
	lines := strings.Split(string(data), "\n")
	if startLine < 0 {
		startLine = 0
	}
	if endLine > len(lines) {
		endLine = len(lines)
	}
	if startLine >= endLine {
		return ""
	}
	text := strings.TrimSpace(strings.Join(lines[startLine:endLine], "\n"))
	// Rune-aware: this corpus holds Japanese documents, and a byte slice at 300 would
	// cut one in half. makeSnippet is rune-aware for the same reason.
	const maxRunes = 300
	if r := []rune(text); len(r) > maxRunes {
		text = string(r[:maxRunes]) + "…"
	}
	return text
}

// headText gives a document with no determined passage something to show: its head,
// with the offset left at 0, which is truthful — no position was determined. Never
// invent a position the signal did not supply.
func (c *projectCorpus) headText(rel string) string {
	data, err := os.ReadFile(filepath.Join(c.dir, filepath.FromSlash(rel)))
	if err != nil {
		return ""
	}
	text := strings.TrimSpace(string(data))
	const maxRunes = 200
	if r := []rune(text); len(r) > maxRunes {
		text = string(r[:maxRunes]) + "…"
	}
	return text
}
