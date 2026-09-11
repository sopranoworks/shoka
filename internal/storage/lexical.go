package storage

import (
	"fmt"
	"io/fs"
	"iter"
	"math"
	"os"
	"path/filepath"
	"sort"

	"github.com/sopranoworks/shoka/internal/lexeme"
	"github.com/sopranoworks/shoka/internal/storage/index"
	"github.com/sopranoworks/shoka/pkg/recency"
	"github.com/sopranoworks/shoka/pkg/search"
)

// Term-level lexical scoring (BM25), the signal the 2026-08-04 C5 design measured
// as missing.
//
// SearchFiles lower-cases the WHOLE query and asks strings.Contains, so a
// multi-word query is one literal phrase: over the measured corpus
// "Handler agent per Order" matched 0 of 113 files while "Handler" matched 71 with
// no ranking at all. The lexical signal was absent exactly when it was needed and
// undiscriminating when it was present.
//
// BM25 over the same corpus put the answering document in the top ten on 7 of 13
// of the phrasings a model actually issued, against 2 for cosine alone. That is
// not sufficient on its own — see the design's C5 discussion — but it is the half
// of the remedy that involves no model and no per-search inference cost.
//
// mode:"exact" is untouched: SearchFiles still does substring matching, byte for
// byte. This scoring exists only inside the hybrid path.

const (
	// bm25B is the standard b of Robertson's TREC setting and of every reference
	// implementation named below. Nothing about it is in question.
	//
	// bm25K1 is 1.2, and the comment that used to stand here was wrong about it. It said
	// both were "the parameters the design measured with … the standard values the
	// measurement used". That is true of b. Of k1 it asserts a provenance the design does
	// not contain: reports/2026-08-04-design-c5-ranking-complete.md mentions k1 exactly
	// once, in a parenthesis stating what the scoring was run WITH, and no arm of that
	// design and no measurement anywhere in this tree has ever varied it. The number went
	// INTO the measurement; it did not come out of one.
	//
	// What k1 does is set one thing: where repetition stops paying. Divide the score by
	// (k1+1) — a factor identical for every term and document, so it changes no order —
	// and what is left is idf(t)·f/(f+K). At average length the 25th occurrence of a term
	// is worth 2.10× the 1st at k1=1.2 and 2.36× at 1.5, and that difference is the
	// entirety of the choice. It changes no idf, no admission, no dl and nothing stored.
	//
	// So the argument from what k1 does reaches the band [1.2, 2.0] and stops; anything
	// finer would be an argument about one corpus. The tie-break is therefore provenance,
	// and there the two are not equal. 1.2 is Lucene's, Elasticsearch's and the classic
	// TREC setting in Robertson & Zaragoza. 1.5's actual provenance is that a Python
	// harness defaulted to it — which is not a reason. This carries NO claim about
	// retrieval quality: none can be made without a measurement, and none is needed, because
	// the field's default is the right place for a number nobody here chose.
	//
	// Cost, exactly: none that is stored. k1 is read at search time; a posting holds count
	// and DL and no score. Not a re-index, not a schema change, reversible on the next
	// search.
	bm25K1 = 1.2
	bm25B  = 0.75
)

// lexicalTokens splits text into the scoring terms of the ONE tokenizer, which lives
// behind internal/lexeme.Tokens. It is that, with the span and the flag dropped.
//
// It stays here because its callers want strings; nothing about what a word IS is decided
// in this package any more.
func lexicalTokens(text string) []string {
	var out []string
	lexicalScan(text, func(term string, _ int) { out = append(out, term) })
	if out == nil {
		// strings.FieldsFunc returns an empty non-nil slice when there is nothing to
		// split, and this must match it exactly: "byte-identical for whitespace-delimited
		// text" is asserted against the previous implementation's actual return value, not
		// against a description of it.
		return []string{}
	}
	return out
}

// lexQuery is one question's terms, derived ONCE.
//
// # Why the two lists are one object
//
// Because every consumer of a question's terms must read the same derivation, and the way
// to guarantee that is not a rule anyone has to remember but a value they are all handed.
// requiredTerms and coverageOf filtering independently is how the coverage record comes to
// describe a search that was not run; idfsOf and scoreOver disagreeing is worse, because a
// term missing from the idf table is scored at Go's zero value — weight 0.0, invisible at
// the call site and indistinguishable from a term that was dropped.
type lexQuery struct {
	// all is every token of the question, in the question's own order, repeats
	// included. It is what the term SOURCE is opened over, so that no term any consumer
	// could reach lacks a df, and it is what QueryTermStats reports: that is an
	// instrument for a reader asking what this corpus makes of these words, and filtering
	// it would make it a report of Shoka's own rule instead — hiding precisely the
	// reading that would show the rule was wrong here.
	all []string
	// content is what the search reads: the terms that are not Ordinary. scoreOver,
	// idfsOf, coverageOf and the ranking all take this.
	content []string
}

// lexicalQuery derives both lists from one pass of the tokenizer.
//
// # The question with no content terms
//
// When nothing survives the flag, content is all. That is not convenience: a question that
// is entirely ordinary is one the flag has no opinion about, and the flag's promise is that
// adopting an analyser changes what is FLAGGED, never what is REACHABLE. Falling back
// restores exactly the pre-flag behaviour for exactly the questions the flag has nothing to
// say about, and it is the only reading under which
// principles/gate-test-acceptance.md §11 — no query term is dropped for being a common word
// — continues to hold observationally, because for an all-ordinary question "dropped from
// the requirement" and "dropped by name from the search" are the same behaviour.
//
// Without it, "what is this for" retrieves nothing at all: every one of its terms is
// ordinary, and a term half with no terms yields the empty set while the coverage record
// says the corpus holds none of them.
func lexicalQuery(text string) lexQuery {
	q := lexQuery{}
	for tok := range lexeme.Tokens(text) {
		q.all = append(q.all, tok.Text)
		if !tok.Ordinary {
			q.content = append(q.content, tok.Text)
		}
	}
	if len(q.content) == 0 {
		q.content = q.all
	}
	return q
}

// lexicalScan is the write side's reading of the seam: every term with the 0-based LINE on
// which it begins, in the document's own text.
//
// # It is the one place a line is counted, and the line does not cross the seam
//
// lexeme.Token carries a byte SPAN, because that is what a span is everywhere else on this
// path (chunking.IndexSpan, bestCut, document.Part, the vector record's StartByte) and
// because the seam is handed a document, a path, a chunk's text or a question — and a line
// is meaningless for three of those four. The line is this package's, derived here from the
// span, and it exists for one reason: it is written into every posting a store already
// holds (index.LexTerm.Line, schema version 2). Nothing reads it.
//
// So the counter stays where internal/storage/byte_position_test.go's anchor already
// allowlists it by name, and the anchor is unchanged. The seam counts no lines at all and
// the anchor's walk was widened to it with NO exception, which is strictly stronger than
// what stood before.
//
// The counter advances only up to the token's own start, so a term is reported on the line
// it BEGINS on. It is a byte scan, which is safe because UTF-8 is self-synchronising and no
// continuation byte is 0x0A; and it is monotonic because the seam yields tokens in text
// order.
func lexicalScan(text string, yield func(term string, at int)) {
	line, at := 0, 0
	for tok := range lexeme.Tokens(text) {
		for at < tok.Off {
			if text[at] == '\n' {
				line++
			}
			at++
		}
		yield(tok.Text, line)
	}
}

// lexicalLength is a document's length for BM25's length normalisation, and it is now the
// number of TERMS.
//
// # It used to be a run count, and that was the unit mismatch
//
// It counted maximal runs of letters and digits — one for an unbroken run of a script with
// no spaces, while that same run contributed n-1 bigrams to tf. So dl and tf were in
// different units wherever the two disagreed, and the consequence is not cosmetic: in a
// corpus whose average length is set by spaced text, such a document's dl/avgdl is small,
// K → k1·(1-b), and f/(f+K) is near 1 for every term it holds. A mixed-language corpus
// favoured its non-spacing documents on the term half, and b — the length normalisation —
// is what made the mismatch bite, doing exactly its job on a length measured in the wrong
// unit.
//
// The old comment recorded the evidence for keeping the run count: counting terms instead
// moved five of the thirteen recorded phrasing ranks on the rohrpost corpus, purely through
// avgdl. That is evidence the change moves ranks; it was never an argument that the
// mismatch was right. The argument that WAS given — that the bigrams of a run are
// overlapping views of one run rather than n-1 independent pieces of content — is true, and
// is refuted by tf, which counts them as n-1 pieces. Whatever the right unit is, tf and dl
// must be counted in it.
//
// It counts the seam's yields, which is the same thing lexicalDoc's counter counts, so the
// two cannot mean different things. TestDLAndTFAreInTheSameUnit pins that they agree.
func lexicalLength(text string) int {
	n := 0
	lexicalScan(text, func(string, int) { n++ })
	return n
}

// termStat is what one walk learns about one term in one document: how often it occurs,
// and the LINE on which it first occurs.
//
// The line rides in the value the count already needed rather than in a second map,
// which is what keeps the position affordable in a table assembled for every search: the
// map's entry count is unchanged and only the value widens, so the bucket overhead —
// which dominates a map of this shape — is paid once, as before.
//
// First occurrence and not best occurrence. "Best" would be a judgement about where a
// document answers a question, which BM25 does not make and this table cannot support;
// first is a fact the scan observed.
//
// NOTHING READS IT ANY MORE. The term retrieval used to take one of these lines as a
// candidate's position, and it stopped when the position a candidate carries became the
// one the ANSWER reports: that is where the document answers, which the document's own
// part vectors decide, and a term's line is where the word is. The field stays because
// it is written into every posting a store already holds (index.LexTerm.Line, schema
// version 2) and taking it out is a change to the record's layout, not to this path.
type termStat struct {
	count int
	line  int
}

// lexicalStats is one project's term statistics, built by a single walk. It is the
// FALLBACK term source: a project with no readable postings.
//
// # It materialises, and that is stated rather than hidden
//
// Its stream sorts the documents holding a term and yields them, so the population does
// exist here before anything pulls from it. There is nothing to be done about that at
// this seam: this source's whole existence is a walk that has already read and tokenised
// every file in the project, so the documents were materialised before a stream could
// have avoided it. What it does guarantee is the same ORDER the postings give — newest
// first, by the same key — so the two sources answer alike.
type lexicalStats struct {
	tf    map[string]map[string]termStat // path -> term -> frequency and first line
	dl    map[string]int                 // path -> length in tokens
	dfs   map[string]int                 // term -> document frequency
	order map[string]recency.Order       // path -> where it sits in the newest-first order
	n     int                            // document count
	avgdl float64
}

// lexicalDoc derives everything BM25 needs to know about ONE document: its length, and
// its distinct terms with their counts and the line each first occurs on.
//
// It is the single derivation. The write path stores what it returns (indexPut), the
// repair sweep rebuilds from it (workingTreeIndexRecords), and the fallback walk counts
// with it (buildLexicalStats) — so the statistics a search reads out of the index and the
// statistics a walk would compute cannot be derived differently, because there is only
// one derivation.
//
// # The path is part of the document
//
// Filenames in this corpus carry real terms ("initial-vertical-slice-complete"), and
// SearchFiles already matches on them, so the path is tokenised too and its terms count
// toward both tf and dl.
//
// Those terms are recorded on line 0. They are not ON line 0 — they are not in the
// document at all — but a position has to be somewhere, and the start of the document is
// the honest answer for a term that is in its name. It is also the one spelling of "no
// position was determined" that this path already has, everywhere it has one, and a
// second convention for the same absence would be a second thing to read.
func lexicalDoc(rel string, data []byte, ord recency.Order) index.LexDoc {
	// One conversion, not two: this used to be string(data) for the scan and again for
	// the length, which copied every document twice on a path that runs for every file
	// written and (on the fallback) for every file in the corpus.
	text := string(data)

	counts := make(map[string]termStat)
	// dl is counted HERE, as the terms go by, rather than by a second pass over the same
	// bytes: it is the number of tokens, which is the sum of the counts, which is the unit
	// tf is in. lexicalLength is the same count expressed for a caller that has only text,
	// and the two agree by construction rather than by agreement.
	dl := 0
	add := func(t string, line int) {
		dl++
		ts, seen := counts[t]
		ts.count++
		if !seen {
			ts.line = line
		}
		counts[t] = ts
	}
	lexicalScan(rel, func(t string, _ int) { add(t, 0) })
	lexicalScan(text, add)

	terms := make([]index.LexTerm, 0, len(counts))
	for t, ts := range counts {
		terms = append(terms, index.LexTerm{Term: t, Count: ts.count, Line: ts.line})
	}
	// Sorted, because this slice is walked out of a map and then SERIALISED: the
	// lex_docs record encodes the terms in slice order (index.encodeLexDoc), so an
	// unsorted slice makes the same document encode to different bytes on two
	// indexings of the same corpus. Nothing downstream reads the order — every reader
	// treats the record as a set — so this changes no ranking and no answer; what it
	// changes is that the index is now a function of the corpus and not of the run
	// that built it, which is what makes two builds comparable at all.
	sort.Slice(terms, func(i, j int) bool { return terms[i].Term < terms[j].Term })
	return index.LexDoc{
		DL: dl,
		// Where this document's postings sit in each of its terms' ranges. It is
		// HANDED here, not derived: the order belongs to the module that decides what
		// an order is, and its input is the instant the document's commit landed —
		// which this function, looking at a path and some bytes, has no way to know.
		Order: ord.Key(),
		Terms: terms,
	}
}

// termPosting is one document's statistics for one query term, as the retrieval reads
// them: which document, how often the term occurs in it, and the document's length.
type termPosting struct {
	path string
	// order is the document's ordering key, as the walk that yielded it read it. It
	// travels with the posting so that scoring the SAME document for the query's other
	// terms does not have to derive it again — the key is a function of the path, and
	// deriving it means parsing a date per term per document.
	order string
	count int
	dl    int
}

// termSource is where the term retrieval gets its documents. Two things implement it —
// the maintained postings and the fallback walk — and the retrieval cannot tell them
// apart, which is what makes the indexed and the walked answers the same answer rather
// than two answers that agree.
//
// # It streams, and it is not asked how many are wanted
//
// stream yields; nothing here takes a count, a limit or a seat number, and nothing
// truncates. What ends a stream is the stream: the documents of that term run out. What
// ends the CONSUMER is its seats, and the two facts never meet — see termStream.
type termSource interface {
	// corpus is the document count and the average document length BM25 normalises by.
	corpus() (n int, avgdl float64)
	// df is a term's document frequency. It is counted from the postings so it cannot
	// drift from them.
	df(term string) int
	// stream is the documents containing a term, NEWEST FIRST, bounded by the field's
	// date range AS KEYS — each one carrying its postings for ALL of qterms. The range
	// bounds the WALK: a document outside it is not reached, not decoded and not
	// scored, which is what makes narrowing cheaper and not merely smaller.
	//
	// Each document is yielded with a function that returns its postings for ALL of
	// qterms, and that function must be called before the consumer moves on — it reads
	// inside the walk's own transaction. A consumer that instead went back to the
	// source for a document's other terms would be opening a second read transaction
	// inside the first, and a bbolt reader nested inside another deadlocks against any
	// writer that arrives between them. One transaction cannot deadlock against
	// itself; see index.LexStream. It is a function and not a value so that a document
	// the consumer SKIPS — one another query term already offered — costs nothing.
	stream(term string, qterms []string, within recency.Range) iter.Seq2[termPosting, func() map[string]termPosting]
	// postings is ONE document's postings for a set of terms, for a caller that has a
	// document in hand and no walk behind it — the ANSWER asking for a row's `lexical`
	// score. The retrieval does not use it: a streamed document arrives with them.
	postings(terms []string, order, path string) map[string]termPosting
}

// indexTerms is the maintained postings as a term source. It holds the index handle, the
// corpus counters and the query's document frequencies — three numbers and a small map,
// read once when the retrieval opens and none of them growing with the corpus.
type indexTerms struct {
	ix    *index.Index
	n     int
	avgdl float64
	dfs   map[string]int
}

func (t *indexTerms) corpus() (int, float64) { return t.n, t.avgdl }
func (t *indexTerms) df(term string) int     { return t.dfs[term] }

func (t *indexTerms) stream(term string, qterms []string, within recency.Range) iter.Seq2[termPosting, func() map[string]termPosting] {
	lo, hi := within.Bounds()
	return func(yield func(termPosting, func() map[string]termPosting) bool) {
		for p, rest := range t.ix.LexStream(term, qterms, lo, hi) {
			if !yield(termPosting{path: p.Path, order: p.Order, count: p.Count, dl: p.DL},
				func() map[string]termPosting { return asTermPostings(rest()) }) {
				return
			}
		}
	}
}

// asTermPostings is the index's postings in this package's shape. One conversion, in one
// place, so neither the walk nor the standalone lookup writes it out again.
func asTermPostings(found map[string]index.LexPosting) map[string]termPosting {
	if len(found) == 0 {
		return nil
	}
	out := make(map[string]termPosting, len(found))
	for term, p := range found {
		out[term] = termPosting{path: p.Path, order: p.Order, count: p.Count, dl: p.DL}
	}
	return out
}

func (t *indexTerms) postings(terms []string, order, path string) map[string]termPosting {
	// order may be empty (a caller with a document in hand and no walk behind it) or
	// stale (a commit landed between the walk and this call and moved the key). Both
	// are the lookup's business, resolved inside its own read transaction — nothing
	// here derives a key, and nothing here can lose a document because one moved.
	found := t.ix.LexPostingsAt(terms, order, path)
	if len(found) == 0 {
		return nil
	}
	out := make(map[string]termPosting, len(found))
	for term, p := range found {
		// p.Order and not the argument: the lookup reports the key it actually read
		// the posting under, which is the current one whether or not the hint was.
		out[term] = termPosting{path: p.Path, order: p.Order, count: p.Count, dl: p.DL}
	}
	return out
}

// indexedTermSource opens the maintained statistics for one query, or reports that there
// are none to open.
//
// It reads the two corpus counters and counts each query term's postings — a walk of
// KEYS, no posting decoded — and nothing else. The documents themselves are not touched
// until something pulls them.
func indexedTermSource(ix *index.Index, qterms []string) (*indexTerms, error) {
	corp, err := ix.LexCorpus()
	if err != nil {
		return nil, err
	}
	if corp.N == 0 {
		// No statistics — NOT an empty corpus. The caller answers this with the walk;
		// see termSourceFor.
		return nil, nil
	}
	dfs, err := ix.LexDF(qterms)
	if err != nil {
		return nil, err
	}
	return &indexTerms{
		ix:    ix,
		n:     corp.N,
		avgdl: float64(corp.TotalDL) / float64(corp.N),
		dfs:   dfs,
	}, nil
}

// termSourceFor answers a query's statistics from the index, and falls back to the walk
// when there are none.
//
// # Exactly when the walk runs
//
// Only when the index cannot answer at all: no index handle (missing, corrupt, or built
// at an older schema version and not yet rebuilt), a read error, or a corpus count of
// zero. It does NOT run because a file was written a moment ago — indexPut is
// synchronous, under the same per-file lock as the working-tree write and strictly after
// it, so a document is in the postings before Write returns.
//
// That is why the gate is not IndexHealthy: that compares the sweep's marker against git
// HEAD, the marker only advances in the sweep, and gating on it would send every search
// after every write down the walk — which is the walk with extra steps.
//
// A project whose index has never been built therefore gets correct, slow answers until
// the next sweep pass rebuilds it, rather than wrong fast ones.
func (s *FSGitStorage) termSourceFor(namespace, projectName string, qterms []string) termSource {
	if ix := s.indexForRead(namespace, projectName); ix != nil {
		src, err := indexedTermSource(ix, qterms)
		if err != nil {
			s.log().Warn("lexical statistics unreadable; falling back to the corpus walk",
				"namespace", namespace, "project", projectName, "err", err)
		} else if src != nil {
			return src
		}
	}
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return nil
	}
	st, err := buildLexicalStats(projectPath, func(rel string) recency.Order {
		return s.orderOf(namespace, projectName, rel)
	})
	if err != nil || st == nil || st.n == 0 {
		return nil
	}
	return st
}

// buildLexicalStats walks a project once and tokenises every file.
//
// It is the FALLBACK now, not the search path: the statistics are maintained at write
// time (internal/storage/index/lexical.go) and a search reads them. This runs only when
// there are none to read — see lexicalStatsFor for the exact conditions — and when the
// repair sweep rebuilds them.
func buildLexicalStats(projectPath string, orderOf func(rel string) recency.Order) (*lexicalStats, error) {
	st := &lexicalStats{tf: map[string]map[string]termStat{}, dl: map[string]int{},
		dfs: map[string]int{}, order: map[string]recency.Order{}}
	err := filepath.WalkDir(projectPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != projectPath && derivativeWalkSkipDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if derivativeWalkSkipFile(d.Name()) {
			return nil
		}
		rel, relErr := filepath.Rel(projectPath, p)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		data, readErr := os.ReadFile(p)
		if readErr != nil {
			return nil // unreadable file is not a scoring error
		}
		// The same derivation the write path stores, so the walk and the index can
		// never disagree about what a document's terms are — including the ordering
		// key, which both take from the same record through the same module.
		ord := orderOf(rel)
		doc := lexicalDoc(rel, data, ord)
		st.order[rel] = ord
		counts := make(map[string]termStat, len(doc.Terms))
		for _, t := range doc.Terms {
			counts[t.Term] = termStat{count: t.Count, line: t.Line}
			st.dfs[t.Term]++
		}
		st.tf[rel] = counts
		st.dl[rel] = doc.DL
		st.n++
		return nil
	})
	if err != nil {
		return nil, err
	}
	if st.n > 0 {
		total := 0
		for _, l := range st.dl {
			total += l
		}
		st.avgdl = float64(total) / float64(st.n)
	}
	return st, nil
}

// TermCoverage is which of a query's terms exist in the corpus at all.
//
// It replaces a per-DOCUMENT count that could not answer the question it was being asked.
// The old statistic counted how many RETURNED DOCUMENTS carried a BM25 score, and BM25
// admits a document when ANY single query term matches — so "helm shoka" read 10 of 10
// covered in a corpus where "helm" appears nowhere, because every one of those documents
// contained "shoka". The informative half of the query was invisible.
//
// Asking which TERMS exist is a different question with a different answer: "helm shoka"
// is 1 of 2. It is also independent of how many results were requested and of how they
// were ordered, which the document-level statistic was not.
//
// It is an ALIAS for search.Coverage: the fact is the ANSWER's, so it lives where the
// answer is made, and every caller here and in the librarian's adapter keeps naming it
// storage.TermCoverage.
type TermCoverage = search.Coverage

// TermStat is one query term with what the corpus knows about it.
//
// IDF is the same function BM25 scores with, so "more informative" here means exactly what
// it means to the ranker — no second notion of importance is introduced.
type TermStat struct {
	Term    string
	DF      int // documents containing it; 0 means it occurs nowhere
	IDF     float64
	Present bool
}

// QueryTermStats reports a query's terms with their df and idf, most informative first.
//
// It exists so the coverage rule can compare a query's own terms against each other rather
// than against a constant: a cut on idf would be a number fitted to one corpus's df
// distribution, while "which of these words carries more information" is scale-free.
//
// It builds the same tables BM25 builds and splits with the same tokenizer; nothing extra
// is scanned and there is no second splitter.
func (s *FSGitStorage) QueryTermStats(namespace, projectName, query string) ([]TermStat, error) {
	// The whole question, ordinary terms included — see lexQuery.all for why an
	// instrument is not filtered by the rule it exists to let a reader check.
	qterms := lexicalQuery(query).all
	src := s.termSourceFor(namespace, projectName, qterms)
	if src == nil {
		return nil, fmt.Errorf("lexical statistics unavailable for %s", projectKey(namespace, projectName))
	}
	return rankedTermsOf(src, qterms), nil
}

// rankedTerms orders a query's distinct terms by idf, most informative first.
//
// Ties break on the term text so the order is deterministic: a refusal that depended on map
// iteration order would be unreproducible from its own trace.
func (st *lexicalStats) rankedTerms(query string) []TermStat {
	return rankedTermsOf(st, lexicalQuery(query).content)
}

// rankedTermsOf orders a query's distinct terms by idf, most informative first, over
// whichever source answered. It is the order the term retrieval streams them in.
//
// It takes a slice and decides nothing about WHICH terms, because it has two callers with
// two sets: the retrieval hands it the question's content terms, and QueryTermStats hands
// it the whole question. A set-agnostic function is what lets those be different without a
// second ordering existing.
func rankedTermsOf(src termSource, qterms []string) []TermStat {
	seen := map[string]bool{}
	var out []TermStat
	for _, t := range qterms {
		if seen[t] {
			continue
		}
		seen[t] = true
		df := src.df(t)
		out = append(out, TermStat{Term: t, DF: df, IDF: idfOf(src, t), Present: df > 0})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].IDF != out[j].IDF {
			return out[i].IDF > out[j].IDF
		}
		return out[i].Term < out[j].Term
	})
	return out
}

// termCoverage splits a query's terms by whether the corpus contains them.
//
// The df table BM25 already builds is the source: df[t] > 0 means at least one document
// contains t. Nothing extra is scanned. qterms is the CALLER's split — the output of
// lexicalTokens, the one tokenizer, performed once per search in the term retrieval and handed
// to every consumer — so a query cannot be split one way here and another way there,
// and is no longer split here at all. Duplicates are collapsed, because "shoka shoka"
// asks about one term.
func (st *lexicalStats) termCoverage(qterms []string) TermCoverage {
	return coverageOf(st, qterms)
}

// coverageOf splits a query's terms by whether the corpus contains them, over whichever
// source answered.
func coverageOf(src termSource, qterms []string) TermCoverage {
	cov := TermCoverage{Known: true}
	// What a term this corpus does not hold at all would carry. It is the top of this
	// question's own scale and it is the same for every absent term, because idf is a
	// function of df and every absent term has df 0 — so one call answers it, and no
	// constant enters.
	cov.IDFAbsent = idfForDF(src, 0)
	// What a term occurring in HALF this corpus's documents would carry: the point at
	// which a term stops telling most documents apart. It is the bar the informativeness
	// rule compares against (pkg/librarian/coverage.go, SearchCoverage.Uncovered), and it
	// is computed here, from this corpus's own document count, on this corpus's own
	// instrument — so no number reaches the consumer and no constant enters.
	//
	// It happens to be ln 2 for every corpus size, because idf(d) is log((N+1)/(d+0.5))
	// and the half-point puts (d+0.5) at (N+1)/2. That is a property of the formula and a
	// reason the bar is scale-free; it is NOT a licence to write the number down, here or
	// anywhere. If the ranker's idf changes, this moves with it and the consumer does not.
	cov.IDFHalf = idfForDFf(src, float64(nOf(src))/2)
	// What a term in exactly ONE document would carry: the most any term this corpus
	// HOLDS can possibly carry. It is not a second bar — it is what says whether the bar
	// is a question this corpus can answer at all. A corpus of one or two documents has
	// no minority for a term to sit in, so nothing it holds could clear IDFHalf, and a
	// "no" from a comparison whose yes is unreachable is an absent measurement rather
	// than a positive one. Same instrument, same source, one more call.
	cov.IDFTop = idfForDF(src, 1)
	seen := map[string]bool{}
	for _, t := range qterms {
		if seen[t] {
			continue
		}
		seen[t] = true
		if src.df(t) > 0 {
			cov.Present = append(cov.Present, t)
			// The most informative term the corpus HOLDS. A max and not a sum: the
			// question is whether the corpus holds anything this question is about,
			// and one such term is enough to answer it — summing would let a handful
			// of function words out-vote it in either direction.
			if idf := idfOf(src, t); idf > cov.IDFPresent {
				cov.IDFPresent = idf
			}
		} else {
			cov.Absent = append(cov.Absent, t)
		}
	}
	return cov
}

// nOf is the corpus's document count, which is the half of termSource.corpus() this file
// asks for by name rather than by discarding the other return value at four call sites.
func nOf(src termSource) int {
	n, _ := src.corpus()
	return n
}

func (st *lexicalStats) corpus() (int, float64) { return st.n, st.avgdl }

func (st *lexicalStats) df(term string) int { return st.dfs[term] }

func (st *lexicalStats) postings(terms []string, _ string, path string) map[string]termPosting {
	counts, ok := st.tf[path]
	if !ok {
		return nil
	}
	out := make(map[string]termPosting, len(terms))
	for _, term := range terms {
		c, has := counts[term]
		if !has || c.count == 0 {
			continue
		}
		out[term] = termPosting{path: path, count: c.count, dl: st.dl[path]}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (st *lexicalStats) stream(term string, qterms []string, within recency.Range) iter.Seq2[termPosting, func() map[string]termPosting] {
	return func(yield func(termPosting, func() map[string]termPosting) bool) {
		paths := make([]string, 0, len(st.tf))
		for path, counts := range st.tf {
			if counts[term].count == 0 {
				continue
			}
			// The same bound the postings apply, applied to the same documents by the
			// same comparison: a walk that answered a narrowed search with documents
			// outside the range would make the two sources two answers.
			if !within.Holds(st.order[path]) {
				continue
			}
			paths = append(paths, path)
		}
		// The postings' order, reproduced: the ordering key ascending, then the path,
		// which is exactly what a cursor over the term's key range walks.
		sort.Slice(paths, func(i, j int) bool {
			ki, kj := st.order[paths[i]].Key(), st.order[paths[j]].Key()
			if ki != kj {
				return ki < kj
			}
			return paths[i] < paths[j]
		})
		for _, path := range paths {
			p := termPosting{path: path, order: st.order[path].Key(),
				count: st.tf[path][term].count, dl: st.dl[path]}
			if !yield(p, func() map[string]termPosting { return st.postings(qterms, "", path) }) {
				return
			}
		}
	}
}

func (st *lexicalStats) idf(term string) float64 { return idfOf(st, term) }

// idfOf is BM25's inverse document frequency, over whichever source answered.
func idfOf(src termSource, term string) float64 {
	return idfForDF(src, src.df(term))
}

// idfForDF is the same logarithm as a function of the document frequency alone, so a
// caller that needs what a df it does NOT have a term for would score — coverageOf, for
// the top of a question's own scale — asks for it directly instead of looking up a term
// chosen for having no postings.
func idfForDF(src termSource, df int) float64 { return idfForDFf(src, float64(df)) }

// idfForDFf is idfForDF over a df that need not be a whole document.
//
// It exists for ONE caller — coverageOf, asking what a term in HALF this corpus's documents
// would carry — and half of an odd document count is not an integer. Rounding it would make
// the answer depend on the parity of N, which is not a property of anything. The formula is
// written once, here, and idfForDF is this with a whole df.
func idfForDFf(src termSource, df float64) float64 {
	n, _ := src.corpus()
	return math.Log(1 + (float64(n)-df+0.5)/(df+0.5))
}

// score returns a document's BM25 score for the query terms; 0 means no term matched.
func (st *lexicalStats) score(qterms []string, path string) float64 {
	return scoreOf(st, qterms, path)
}

// idfsOf is each distinct query term's inverse document frequency, computed ONCE.
//
// It is a map and not a call per (term, document) because idf is a property of the term
// and the corpus, identical for every document scored: a logarithm evaluated inside the
// per-document loop is one logarithm per term per document, and the number of documents
// scored follows a term's document frequency.
func idfsOf(src termSource, qterms []string) map[string]float64 {
	out := make(map[string]float64, len(qterms))
	for _, t := range qterms {
		if _, done := out[t]; done {
			continue
		}
		out[t] = idfOf(src, t)
	}
	return out
}

// scoreOf is BM25 for one document, over whichever source answered, computing the
// query's idfs itself and letting the source find the document's ordering key.
//
// It is the convenience form, for a caller with one document in hand — the ANSWER asking
// for a row's `lexical` column, and the tests. The retrieval uses scoreWith, which is
// handed both. The empty order is what "look it up" spells: the key is a property of the
// stored postings now, not of the path, so nothing here can reproduce one.
func scoreOf(src termSource, qterms []string, path string) float64 {
	return scoreWith(src, qterms, idfsOf(src, qterms), "", path)
}

// scoreWith is BM25 for one document, given the query's idfs and the document's ordering
// key.
//
// It asks the source for the query's terms in that document, TOGETHER — one lookup for
// the document rather than one per term — and multiplies by an idf that was computed once
// for the whole search. Both matter because the number of documents scored follows the
// query terms' document frequencies: a keepBest set is offered every document its terms
// name, so anything paid per (term, document) is paid df times.
func scoreWith(src termSource, qterms []string, idfs map[string]float64, order, path string) float64 {
	_, avgdl := src.corpus()
	if avgdl == 0 {
		return 0
	}
	return scoreOver(avgdl, qterms, idfs, src.postings(qterms, order, path))
}

// scoreOver is BM25 over postings a caller already holds — which is what the retrieval
// holds, because a streamed document arrives with them (termDoc). It is the same
// arithmetic scoreWith performs; the difference is only where the postings came from.
func scoreOver(avgdl float64, qterms []string, idfs map[string]float64, ps map[string]termPosting) float64 {
	if avgdl == 0 || len(ps) == 0 {
		return 0
	}
	// Over the QUERY's terms, in the query's own order — every one of them, repeats
	// included, exactly as this loop always ran — and never over the map: a sum of
	// floats depends on the order it is added in, and a ranking whose scores came out
	// of a map's iteration order would differ from itself between two runs of the same
	// search. The map is the lookup; the loop is the query.
	var s float64
	for _, t := range qterms {
		p, ok := ps[t]
		if !ok || p.count == 0 {
			continue
		}
		dl := float64(p.dl)
		f := float64(p.count)
		s += idfs[t] * (f * (bm25K1 + 1)) / (f + bm25K1*(1-bm25B+bm25B*dl/avgdl))
	}
	return s
}

// lexicalHit is one BM25-scored document. Where in it the score's terms are is not
// carried here and is not carried anywhere: BM25 scores a whole document and determines
// no passage, so the position a candidate gets is the part its document's own vectors
// say answers the question, named by the retrieval and travelling inside the candidate's
// chunk — the one place it travels at all.
type lexicalHit struct {
	Path  string
	Score float64
}

// termStream is the term retrieval: the documents a query's terms name, yielded one at a
// time, with the BM25 score of each.
//
// # The order, and why it is this one
//
// The query's terms, MOST INFORMATIVE FIRST — idf descending, ties on the term text so a
// trace is reproducible — and within each term, its documents NEWEST FIRST, which is the
// order the postings' keys impose and not something sorted here. A document already
// yielded under an earlier term is skipped.
//
// The two halves answer two different questions and neither is a fallback for the other.
// Taking the terms in idf order is what keeps a rare term's documents from being crowded
// out: they arrive before a term that occurs everywhere gets to offer anything. Taking a
// term's documents newest first is what decides the case idf cannot — a term that carries
// no information scores its documents alike, so the order IS the result, and the answer
// "the newest ones" is one a reader can name. It used to be "the ones whose paths sort
// first", which is not.
//
// # It does not know how many are wanted
//
// No seat count reaches here, nothing is truncated and nothing is sorted by anything a
// consumer asked for. A consumer that has what it needs stops ranging; the streams close
// behind it. Both worst cases end by the same mechanism and there is no third: a term in
// one document ends because its stream ends, and a term in every document ends because
// the consumer stopped pulling. No threshold on df, no stop-word list, no special case.
func termStream(src termSource, qterms []string, within recency.Range) iter.Seq[lexicalHit] {
	return func(yield func(lexicalHit) bool) {
		if src == nil || len(qterms) == 0 {
			return
		}
		n, avgdl := src.corpus()
		if n == 0 || avgdl == 0 {
			return
		}
		seen := make(map[string]struct{})
		// Once for the whole search, not once per document: see idfsOf.
		idfs := idfsOf(src, qterms)
		for _, ts := range rankedTermsOf(src, qterms) {
			if !ts.Present {
				continue
			}
			for p, rest := range src.stream(ts.Term, qterms, within) {
				if _, dup := seen[p.path]; dup {
					// Skipped BEFORE anything is built for it: another of the
					// query's terms has already offered this document, and the
					// postings it would be scored with are behind a function that
					// has not been called.
					continue
				}
				seen[p.path] = struct{}{}
				score := scoreOver(avgdl, qterms, idfs, rest())
				if score <= 0 {
					continue
				}
				if !yield(lexicalHit{Path: p.path, Score: score}) {
					return
				}
			}
		}
	}
}
