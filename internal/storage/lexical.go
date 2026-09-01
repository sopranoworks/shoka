package storage

//go:generate go run gen_nonspacing.go

import (
	"fmt"
	"io/fs"
	"iter"
	"math"
	"os"
	"path/filepath"
	"sort"
	"unicode"

	"github.com/sopranoworks/shoka/internal/storage/index"
	"github.com/sopranoworks/shoka/internal/storage/recency"
	"github.com/sopranoworks/shoka/internal/storage/search"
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
	// bm25K1 and bm25B are the parameters the design measured with. They are not
	// tuning knobs to reach for: the design established that no constant closes
	// this gap, and these are simply the standard values the measurement used.
	bm25K1 = 1.5
	bm25B  = 0.75
)

// lexicalTokens splits text into scoring terms: runs of letters and digits,
// lower-cased. Everything else — including the underscore — is a separator.
//
// Splitting on "_" is deliberate. "handler_agent" was one of the queries the model
// actually issued, and as a single token it appears in NO document in the measured
// corpus, so it scored nothing at all; split, its "handler" and "agent" contribute
// and the answering document's BM25 rank improves from 18 to 13. An identifier is
// searched for by the words it is made of far more often than a corpus contains
// that exact identifier as prose.
//
// # Scripts that do not delimit words with whitespace
//
// The rule above assumes a separator exists between words. For a large part of the
// world's text it does not: a Japanese title is one uninterrupted run of letters, so it
// became ONE token that matched nothing, and the same is true of Thai, Lao, Khmer and
// Burmese, which share the property and share no Unicode block with each other or with
// Japanese. A rule that named CJK would have to be extended once per language.
//
// So the switch is the PROPERTY, taken from the Unicode Character Database: a character
// belongs to a script without word delimiters when its Line_Break class is ID
// (ideographic — breaks are permitted between any two, because there is nothing to break
// at), SA (complex context — UAX #14 states these require a dictionary to find breaks, the
// same statement) or CJ (defined as resolving to ID; the small kana and the prolonged
// sound mark). See gen_nonspacing.go. Nothing detects a language, nothing lists a script,
// and scripts nobody here has considered are covered because the standard classifies them.
//
// A run of such characters is emitted as BIGRAMS; a run of anything else keeps exactly the
// treatment above, byte for byte. The boundary between them is a token boundary, so
// "Rohrpostの実装" yields "rohrpost" plus the bigrams of "の実装".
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

// lexicalScan is the tokenizer itself: it yields every term with the 0-based LINE on
// which it begins, in the document's own text. lexicalTokens is this, with the line
// dropped.
//
// # It is the one place a line is counted
//
// The counter here is the only one in this package, and it runs on the WRITE side, over a
// document that has just landed. Nothing on the search path counts: the substring walk
// finds its match in the document's lines and reports the line it found it on, and every
// other position a search reports is a part's own recorded span.
//
// # Why the line, and where the counter is affordable
//
// Because a line is what a position IS everywhere it is reported — the result's offset,
// the auto-read's seek, the judge's window — and a scan that yielded anything else would
// oblige something downstream to convert, which means opening the document and counting
// from zero, per candidate, per search.
//
// A line number is CUMULATIVE: the counter has to run over every rune before the term.
// That was the objection when this scan ran on the SEARCH path, over every file in the
// corpus, on every query. It does not run there any more. The statistics are maintained
// at write time (internal/storage/index/lexical.go) and a search reads them, so this pass
// happens once, when a document lands — the same move the commit time made. The counter
// is one comparison per rune on a loop that is already visiting every rune, and it is
// paid once per document instead of once per document per search.
//
// buildLexicalStats still runs it over a whole project, but only as the FALLBACK for a
// project with no statistics to read, which already reads and tokenises every file.
//
// # The line is a line of the ORIGINAL text
//
// The loop lower-cases rune by rune rather than lower-casing the document first, which
// is not a micro-optimisation but a correctness requirement: strings.ToLower is
// Map(unicode.ToLower) and can change a rune's byte length (U+0130 becomes two runes'
// worth of bytes), so a position into the lower-cased copy is not a position into the
// file. The rune sequence this produces is the same one, term for term, and '\n' is
// unaffected by ToLower — so the count is the file's own.
//
// It also stops the walk copying every document to lower-case it.
//
// A term is reported on the line it BEGINS on.
//
// # Why it yields rather than returning a slice
//
// So buildLexicalStats — which reads and tokenises every document in the project when it
// runs — can count terms without materialising a []string of every token in the corpus
// first. That slice was the walk's largest single allocation and nothing but the counting
// loop ever looked at it.
func lexicalScan(text string, yield func(term string, at int)) {
	var word, run []rune
	// line is the line the scan is on. wordAt and runAt are the line a term BEGAN on,
	// which is not always the current one — a token cannot span a line break (a
	// newline is neither a letter nor a digit, so it ends every token), but the flush
	// happens after the break has been seen.
	line := 0
	wordAt, runAt := 0, 0

	flushWord := func() {
		if len(word) > 0 {
			yield(string(word), wordAt)
			word = word[:0]
		}
	}
	flushRun := func() {
		if len(run) > 0 {
			for _, g := range lexicalNGrams(run) {
				yield(g, runAt)
			}
			run = run[:0]
		}
	}
	for _, r := range text {
		r = unicode.ToLower(r)
		switch {
		case unicode.Is(nonSpacingScript, r):
			flushWord()
			if len(run) == 0 {
				runAt = line
			}
			run = append(run, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			flushRun()
			if len(word) == 0 {
				wordAt = line
			}
			word = append(word, r)
		default:
			flushWord()
			flushRun()
			if r == '\n' {
				line++
			}
		}
	}
	flushWord()
	flushRun()
}

// lexicalLength is a document's length for BM25's length normalisation, counted as the
// number of whitespace-delimited runs — which is exactly what len(lexicalTokens(text))
// was before this change, and therefore exactly what every recorded measurement was taken
// against.
//
// It is deliberately NOT the number of terms. The bigrams of a non-spacing run are
// OVERLAPPING VIEWS OF ONE RUN, not n-1 independent pieces of content, so counting them as
// length would inflate every document containing such a run — and because BM25 normalises
// against the corpus average, that inflation reaches every OTHER document's score too.
// That is not hypothetical: measured on the rohrpost corpus, which contains Japanese, five
// of the thirteen recorded phrasing ranks moved when dl was the term count (the fused
// rank<=3 count went 2/13 to 5/13) purely through avgdl, with no English document's terms
// having changed at all. A change to how one script is indexed must not move scores in a
// language it never touched.
func lexicalLength(text string) int {
	n := 0
	inRun := false
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if !inRun {
				n++
				inRun = true
			}
			continue
		}
		inRun = false
	}
	return n
}

// lexicalNGrams turns one run of non-spacing script into terms.
//
// BIGRAMS, and the choice is not arbitrary. Unigrams over-match: a single ideograph occurs
// in a large fraction of documents, so its idf collapses and it discriminates nothing —
// which is the failure BM25 was introduced to fix, reintroduced from the other side.
// Trigrams miss the two-character compounds that make up most of the vocabulary in these
// scripts, so a two-character query would find nothing at all. Bigrams index every
// adjacent pair, so any query of two or more characters has a term in common with a
// document containing it, and the cost is bounded: a run of n characters yields n-1 terms
// against 1 today.
//
// A run of ONE character yields that character, so a single-character query is still
// searchable rather than silently dropped.
func lexicalNGrams(run []rune) []string {
	if len(run) < 2 {
		return []string{string(run)}
	}
	out := make([]string, 0, len(run)-1)
	for i := 0; i+1 < len(run); i++ {
		out = append(out, string(run[i:i+2]))
	}
	return out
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
	add := func(t string, line int) {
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
		DL: lexicalLength(rel) + lexicalLength(text),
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
	qterms := lexicalTokens(query)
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
	return rankedTermsOf(st, lexicalTokens(query))
}

// rankedTermsOf orders a query's distinct terms by idf, most informative first, over
// whichever source answered. It is the order the term retrieval streams them in.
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
