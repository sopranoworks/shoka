package storage

import (
	"context"
	"iter"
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
	// remembered here rather than run twice.
	terms    []search.Retrieved
	termsRun bool
	coverage TermCoverage
	// byTerms is what the term retrieval measured, by path. It is the number the
	// answer reports as a document's `lexical` score, and it lives here for the same
	// reason `meaning` does: what a retrieval measured is the RETRIEVAL's business,
	// so the answer asks the retrieval rather than looking the path up in a candidate
	// set. A candidate holds one evaluation and there are two columns to report, so
	// the alternative is a candidate that grows a field per retrieval — the shape the
	// path was reorganised to remove.
	byTerms map[string]float64

	// phrase is what the substring walk retrieved, by path: the row it produced,
	// which is where the answer's provenance for a document comes from. Same reason
	// again — the walk remembers what it walked.
	phrase map[string]SearchMatch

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
func (c *projectCorpus) Open() (search.Identity, error) {
	dir, err := c.s.getProjectPath(c.namespace, c.project)
	if err != nil {
		return search.Identity{}, err
	}
	c.dir = dir
	c.st = c.s.vectorForRead(c.namespace, c.project)
	c.meaning = make(map[string]VectorSearchResult)
	c.byTerms = make(map[string]float64)
	c.phrase = make(map[string]SearchMatch)
	// What the field then holds as its own. The corpus is asked once, here, because
	// this is the moment the project was resolved; afterwards the field can say which
	// corpus it is without this value existing at all.
	return search.Identity{Namespace: c.namespace, Project: c.project, Dir: dir}, nil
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

// Terms is the term retrieval, as a STREAM: the documents the query's terms name, most
// informative term first and within each term newest first, each pointing at the part of
// that document which best answers the question and carrying that part's words.
//
// # It is not told how many are wanted
//
// It reads no seat count, truncates nothing and sorts nothing by anything a consumer
// asked for. What it yields, it yields because the postings hold it; what stops it is the
// consumer letting go. The work a document costs — its remaining terms' postings, the
// read that finds its answering part, the words of that part — is paid at the moment it
// is yielded and therefore only for documents something took.
//
// # Where it points, and why not at the term
//
// At the part the document's OWN chunk vectors say is closest to what was asked — not at
// the line the matched term is on. A term's position is where the WORD is, not where the
// ANSWER is: 1820fec measured a judgement being shown a document's title and tags while
// the sentence it answered with sat at line 36. The document is scored whole by BM25 and
// determines no passage, so the passage is asked of the one thing that measures passages.
//
// A document whose parts cannot be measured — no embedder, a backend that would not
// answer, a document the indexer has not reached — points at NO position: line 0, the
// head of the file, and a chunk with no part. 0 is this path's one spelling of "no
// position was determined" and it is never a claim that the answer is on line 0.
//
// # Best-effort
//
// A project whose statistics cannot be read yields nothing. A missing term retrieval
// degrades recall; it must never fail a search.
func (c *projectCorpus) Terms(q search.Q) iter.Seq[search.Retrieved] {
	return func(yield func(search.Retrieved) bool) {
		// The ONE split of the question's text on the term side: the coverage and the
		// stream take this slice rather than re-splitting the string.
		qterms := lexicalTokens(q.Text())
		src := c.s.termSourceFor(c.namespace, c.project, qterms)
		if src == nil {
			// No term table means no measurement — NOT "every term is absent".
			// Reporting the latter would make an unavailable index indistinguishable
			// from a query whose words the corpus does not use.
			return
		}
		c.coverage = coverageOf(src, qterms)
		for h := range termStream(src, qterms) {
			at, err := c.answeringPart(q, h.Path)
			if err != nil {
				// The only ways this can fail are an empty path and a line below
				// zero, neither of which the scoring can produce. Reported rather
				// than repaired.
				c.s.log().Debug("term retrieval: position names nothing",
					slog.String("path", h.Path), slog.String("reason", err.Error()))
				continue
			}
			c.byTerms[h.Path] = h.Score
			if !yield(search.Retrieved{At: at, Score: h.Score}) {
				return
			}
		}
	}
}

// answeringPart is the part of a document that best answers the question, with its
// words — or the document with no part and no position when nothing can measure it.
//
// It is where the term retrieval turns a document into something that points at a
// passage. The measurement is the store's own (chunkVecsForPath), the read is the one
// read this candidate costs, and both states are ordinary.
func (c *projectCorpus) answeringPart(q search.Q, path string) (document.Chunk, error) {
	file := document.NewFileRef(path)
	v := c.bestChunkFor(q, path)
	if !v.Found {
		return document.NewChunk(file, document.Part{}, 0, c.headText(path))
	}
	best := v.BestChunk
	return document.NewStoredChunk(file, best.Part().Ordinal(), best.Span(), best.Vector(),
		c.chunkText(path, v.Best.StartLine, v.Best.EndLine))
}

// Meanings is the cosine retrieval, as a STREAM: the part of each file whose vector is
// closest to the question's, best first, carrying the vector it was measured by and the
// words of the part it measured.
//
// # What streaming does and does not save here
//
// It saves the per-document work after the seats fill: the record rebuilt through the
// stored-chunk constructor, and the read that takes the part's words. It does NOT save
// the scan. A cosine ranking has no first element until every stored part has been
// scored — vectorSearchChunks walks the whole store (st.ForEachChunk) because that is
// what "closest" means — so the ordering exists before the stream does. That is a
// property of the measurement and not of this seam, and it is stated rather than dressed
// up: the stream here yields an order that was computed, where the term stream yields an
// order that was stored.
//
// It returns the chunk and not a number. The evaluation is the QUESTION's, computed where
// the candidate is made, so there is no way for a retrieval to assert a similarity
// nothing measured.
func (c *projectCorpus) Meanings(_ context.Context, q search.Q) (iter.Seq[document.Chunk], error) {
	if c.st == nil {
		// The project has nothing embedded yet. The backend is available, so this is
		// not a degradation — there is simply nothing to retrieve.
		return func(func(document.Chunk) bool) {}, nil
	}
	dq, err := document.NewQuery(q.Text(), q.Vector())
	if err != nil {
		return nil, err
	}
	results, err := c.s.vectorSearchChunks(c.st, dq)
	if err != nil {
		return nil, err
	}
	return func(yield func(document.Chunk) bool) {
		for _, r := range results {
			v := c.s.chunkVecsForPath(c.st, r.Path, dq, document.Chunk{})
			if !v.Found {
				continue
			}
			// The record holds a span and a vector and no words, so the part is built
			// again with the words it spans. This is the one read a meaning candidate
			// costs, and it is paid when the candidate is yielded.
			best := v.BestChunk
			at, cerr := document.NewStoredChunk(best.File(), best.Part().Ordinal(), best.Span(),
				best.Vector(), c.chunkText(r.Path, r.StartLine, r.EndLine))
			if cerr != nil {
				c.s.log().Debug("meaning retrieval: part names nothing",
					slog.String("path", r.Path), slog.String("reason", cerr.Error()))
				continue
			}
			c.meaning[r.Path] = r
			if !yield(at) {
				return
			}
		}
	}, nil
}

// Phrase is the substring walk, as a STREAM: every document that contains the question's
// words, in walk order, each at the line those words are on, carrying them in context.
//
// # It reads nothing extra, and it reads no further than it is pulled
//
// The walk opens a document to decide whether it matches — that is what matching means
// here — and produces the line and the excerpt while it has it open. So what this yields
// is what the walk already made, turned into positions; and because the walk is itself a
// stream, a consumer that stops taking stops the reading. The walk's rows are remembered
// beside it because the ANSWER asks which documents it retrieved, and that is the
// retrieval's business rather than a candidate's.
//
// # A filename-only match names no position in the document
//
// Its words are in the name and not in the text, so there is no line and no excerpt:
// line 0, no words. The contract says exactly this (docs/contracts/mcp-v1.md:486-488),
// and it is why the phrase instrument's one value is containment rather than a
// measurement of anything.
func (c *projectCorpus) Phrase(q search.Q) (iter.Seq[search.Retrieved], error) {
	dq, err := document.NewQuery(q.Text(), nil)
	if err != nil {
		return nil, err
	}
	found, err := c.s.walkMatches(c.namespace, c.project, dq, q.SearchIn().String())
	if err != nil {
		return nil, err
	}
	return func(yield func(search.Retrieved) bool) {
		for m := range found {
			at, cerr := document.NewChunk(document.NewFileRef(m.Path), document.Part{}, m.Offset, m.Snippet)
			if cerr != nil {
				c.s.log().Debug("phrase retrieval: position names nothing",
					slog.String("path", m.Path), slog.String("reason", cerr.Error()))
				continue
			}
			c.phrase[m.Path] = m
			// Containment is not a measurement: the walk answers yes, and 1 is the
			// whole of what it measured. Nothing reads it — see Q.ToCexact.
			if !yield(search.Retrieved{At: at, Score: 1}) {
				return
			}
		}
	}, nil
}

// Judge is the reranker this deployment has, or nil for one that has none.
func (c *projectCorpus) Judge() search.Judge { return c.s.rerankJudge() }

// -- what the ANSWER asks, which is not part of the path --------------------------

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

// retrievedByTerms is what the term retrieval measured for a path, and whether it
// retrieved it at all. It is the `lexical` column of the answer.
//
// The two facts are separate on purpose: a document the retrieval did not reach and a
// document it scored at zero are different things about a search, and reporting them
// alike would put a number on a document nothing measured.
func (c *projectCorpus) retrievedByTerms(path string) (float64, bool) {
	v, ok := c.byTerms[path]
	return v, ok
}

// retrievedByPhrase is the row the substring walk produced for a path, and whether it
// walked to it at all. It is the answer's `exact` provenance.
func (c *projectCorpus) retrievedByPhrase(path string) (SearchMatch, bool) {
	m, ok := c.phrase[path]
	return m, ok
}

// bestChunkFor is the file's highest-scoring part against the question — the
// similarity the answer reports for a substring match, and the chunk span beside it.
//
// What it measures against is what the question's phrase embedded to, kept from the
// one call the derivation made — not whatever the passed question happens to carry,
// because the question the door holds is the unembedded one. A corpus with nothing
// embedded, or one whose question was never embedded, measures nothing and says so.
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
