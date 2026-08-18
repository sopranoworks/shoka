package storage

//go:generate go run gen_nonspacing.go

import (
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/internal/storage/index"
	"github.com/sopranoworks/shoka/internal/storage/ranking"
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
// which it begins, in the document's own text, and returns the byte offset at which each
// of that text's lines begins. lexicalTokens is this, with both dropped.
//
// # One place makes a line
//
// The two products are one traversal because they are one fact. The line a term begins on
// and the line a byte offset falls on are the same question asked from different ends, and
// a second pass answering the second one could disagree with this one about what a line
// is. So this pass answers both: the terms' lines go to the postings (index.LexTerm.Line),
// the line starts go to the file's record (index.IndexRecord.LineStarts), and a search
// that holds a byte position — the exact walk, which has just found a substring — names
// its line by looking it up there (index.IndexRecord.LineAt) rather than counting.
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
func lexicalScan(text string, yield func(term string, at int)) []int {
	var word, run []rune
	// starts holds the byte offset at which each line begins; line 0 begins at 0, so
	// the line the scan is on is always len(starts)-1. wordAt and runAt are the line a
	// term BEGAN on, which is not always the current one — a token cannot span a line
	// break (a newline is neither a letter nor a digit, so it ends every token), but
	// the flush happens after the break has been seen.
	starts := []int{0}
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
	for i, r := range text {
		r = unicode.ToLower(r)
		switch {
		case unicode.Is(nonSpacingScript, r):
			flushWord()
			if len(run) == 0 {
				runAt = len(starts) - 1
			}
			run = append(run, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			flushRun()
			if len(word) == 0 {
				wordAt = len(starts) - 1
			}
			word = append(word, r)
		default:
			flushWord()
			flushRun()
			if r == '\n' {
				// i is the newline's own byte offset in the ORIGINAL text (range
				// over a string yields byte indices, and ToLower does not touch
				// '\n'), so the next line begins one byte later.
				starts = append(starts, i+1)
			}
		}
	}
	flushWord()
	flushRun()
	return starts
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
// first is a fact the scan observed. Which of a query's terms to take the position of is
// a separate decision, made once per candidate, in termLine.
type termStat struct {
	count int
	line  int
}

// lexicalStats is one project's term statistics, built by a single walk.
type lexicalStats struct {
	tf    map[string]map[string]termStat // path -> term -> frequency and first line
	dl    map[string]int                 // path -> length in tokens
	df    map[string]int                 // term -> document frequency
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
func lexicalDoc(rel string, data []byte) (index.LexDoc, []int) {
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
	// The document's own scan is also where its line boundaries are settled; they are
	// returned beside the statistics rather than derived again, because a second
	// derivation is a second thing that can disagree about what a line is.
	starts := lexicalScan(text, add)

	terms := make([]index.LexTerm, 0, len(counts))
	for t, ts := range counts {
		terms = append(terms, index.LexTerm{Term: t, Count: ts.count, Line: ts.line})
	}
	return index.LexDoc{DL: lexicalLength(rel) + lexicalLength(text), Terms: terms}, starts
}

// indexedLexicalStats builds the statistics a query needs from the stored ones, reading
// no file at all.
//
// # Why it fills the same struct
//
// Because §3's "identical scores" is then not a coincidence to be tested for but a
// property of there being one implementation: score, idf, termLine, termCoverage and
// rankedTerms are the same functions over the same fields, and the only thing that
// changes is where the numbers came from. A second BM25 written against the postings
// would be a second thing to keep in step, which is exactly how storage's deleted fuseRRF
// drifted from ranking's.
//
// # Why tf holds only the query's documents
//
// A document scores non-zero exactly when it contains at least one query term, and
// lexicalRank returns only non-zero scores — so the documents in the postings of the
// query's terms ARE the result set. Holding the whole corpus in tf would be holding the
// documents the ranking is about to discard.
//
// avgdl is total/n, the same division buildLexicalStats does over the same integer sums,
// so the two agree bit for bit rather than approximately.
func indexedLexicalStats(ix *index.Index, qterms []string) (*lexicalStats, error) {
	corp, err := ix.LexCorpus()
	if err != nil {
		return nil, err
	}
	if corp.N == 0 {
		// No statistics — NOT an empty corpus. The caller answers this with the walk;
		// see lexicalStatsFor.
		return nil, nil
	}
	postings, err := ix.LexPostings(qterms)
	if err != nil {
		return nil, err
	}
	st := &lexicalStats{
		tf:    make(map[string]map[string]termStat, len(postings)),
		dl:    map[string]int{},
		df:    make(map[string]int, len(qterms)),
		n:     corp.N,
		avgdl: float64(corp.TotalDL) / float64(corp.N),
	}
	for term, ps := range postings {
		// df is the number of documents in the term's posting range. It is counted
		// here rather than stored, so it cannot disagree with the postings it
		// describes.
		st.df[term] = len(ps)
		for _, p := range ps {
			counts, ok := st.tf[p.Path]
			if !ok {
				counts = map[string]termStat{}
				st.tf[p.Path] = counts
			}
			counts[term] = termStat{count: p.Count, line: p.Line}
			st.dl[p.Path] = p.DL
		}
	}
	return st, nil
}

// lexicalStatsFor answers a query's statistics from the index, and falls back to the walk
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
func (s *FSGitStorage) lexicalStatsFor(namespace, projectName string, qterms []string) *lexicalStats {
	if ix := s.indexForRead(namespace, projectName); ix != nil {
		st, err := indexedLexicalStats(ix, qterms)
		if err != nil {
			s.log().Warn("lexical statistics unreadable; falling back to the corpus walk",
				"namespace", namespace, "project", projectName, "err", err)
		} else if st != nil {
			return st
		}
	}
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return nil
	}
	st, err := buildLexicalStats(projectPath)
	if err != nil {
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
func buildLexicalStats(projectPath string) (*lexicalStats, error) {
	st := &lexicalStats{tf: map[string]map[string]termStat{}, dl: map[string]int{}, df: map[string]int{}}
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
		// never disagree about what a document's terms are.
		doc, _ := lexicalDoc(rel, data)
		counts := make(map[string]termStat, len(doc.Terms))
		for _, t := range doc.Terms {
			counts[t.Term] = termStat{count: t.Count, line: t.Line}
			st.df[t.Term]++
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
type TermCoverage struct {
	Present []string // query terms that occur somewhere in the corpus
	Absent  []string // query terms that occur nowhere in it
	Known   bool     // false ⇒ no measurement was possible; the slices mean nothing
}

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
	st := s.lexicalStatsFor(namespace, projectName, qterms)
	if st == nil {
		return nil, fmt.Errorf("lexical statistics unavailable for %s", projectKey(namespace, projectName))
	}
	return st.rankedTerms(query), nil
}

// rankedTerms orders a query's distinct terms by idf, most informative first.
//
// Ties break on the term text so the order is deterministic: a refusal that depended on map
// iteration order would be unreproducible from its own trace.
func (st *lexicalStats) rankedTerms(query string) []TermStat {
	seen := map[string]bool{}
	var out []TermStat
	for _, t := range lexicalTokens(query) {
		if seen[t] {
			continue
		}
		seen[t] = true
		df := st.df[t]
		out = append(out, TermStat{Term: t, DF: df, IDF: st.idf(t), Present: df > 0})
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
// lexicalTokens, the one tokenizer, performed once per search in lexicalHalf and handed
// to every consumer — so a query cannot be split one way here and another way there,
// and is no longer split here at all. Duplicates are collapsed, because "shoka shoka"
// asks about one term.
func (st *lexicalStats) termCoverage(qterms []string) TermCoverage {
	cov := TermCoverage{Known: true}
	seen := map[string]bool{}
	for _, t := range qterms {
		if seen[t] {
			continue
		}
		seen[t] = true
		if st.df[t] > 0 {
			cov.Present = append(cov.Present, t)
		} else {
			cov.Absent = append(cov.Absent, t)
		}
	}
	return cov
}

func (st *lexicalStats) idf(term string) float64 {
	n := float64(st.df[term])
	return math.Log(1 + (float64(st.n)-n+0.5)/(n+0.5))
}

// score returns a document's BM25 score for the query terms; 0 means no term matched.
func (st *lexicalStats) score(qterms []string, path string) float64 {
	counts, ok := st.tf[path]
	if !ok || st.avgdl == 0 {
		return 0
	}
	dl := float64(st.dl[path])
	var s float64
	for _, t := range qterms {
		f := float64(counts[t].count)
		if f == 0 {
			continue
		}
		s += st.idf(t) * (f * (bm25K1 + 1)) / (f + bm25K1*(1-bm25B+bm25B*dl/st.avgdl))
	}
	return s
}

// lexicalHit is one BM25-scored document. Where in it the score's terms are is not
// carried here: lexicalHalf reads that (termLine) at the moment it names the
// candidate, and the position travels inside the candidate's chunk — the one place
// it travels at all.
type lexicalHit struct {
	Path  string
	Score float64
}

// termLine is where a document's score points: the line of the first occurrence of the
// most informative of the query's terms that the document actually contains, ties
// resolving to the earlier line.
//
// # Why the most informative term and not the earliest
//
// Because the earliest occurrence of ANY term systematically lands at the top of the
// document, which in this corpus is the YAML frontmatter — the exact failure 1820fec
// measured, where the model was handed a document's title while its answer sat at line
// 36. Idf is the scorer's own notion of informative, so no second one is introduced.
//
// # What it does and does not claim
//
// It names an occurrence the scan actually saw. It does NOT claim to be where the
// document answers the query: a term's position is where the WORD is, and a document
// that mentions Order-ID ten times has one place that settles it. That is why the chunk
// it goes into is provisional, and why nothing reports it to a caller.
//
// A document whose score comes only from terms in its PATH lands on line 0 — the terms
// are in its name and not in its text, and the start of the document is the honest
// answer. So does a document for which nothing matched at all, which lexicalRank cannot
// produce (it returns only non-zero scores).
func (st *lexicalStats) termLine(qterms []string, path string) int {
	counts := st.tf[path]
	at, best := 0, -1.0
	for _, t := range qterms {
		ts, ok := counts[t]
		if !ok || ts.count == 0 {
			continue
		}
		idf := st.idf(t)
		if idf > best || (idf == best && ts.line < at) {
			at, best = ts.line, idf
		}
	}
	return at
}

// lexicalRank returns every document with a non-zero BM25 score, best first.
// Ties break on path so the order is deterministic. qterms is the caller's one
// split, shared with termCoverage and the statistics read.
func lexicalRank(st *lexicalStats, qterms []string) []lexicalHit {
	if len(qterms) == 0 {
		return nil
	}
	out := make([]lexicalHit, 0, st.n)
	for path := range st.tf {
		if s := st.score(qterms, path); s > 0 {
			out = append(out, lexicalHit{Path: path, Score: s})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Path < out[j].Path
	})
	return out
}

// lexicalHalf reads the term statistics for a query and scores it against them. It
// returns the lexical half's own retrieval output — the top `limit` LEXICAL-ONLY
// candidates the caller may add, as a ranking set in BM25's order — together with
// the score per path and the query's term coverage.
//
// # The set is the half's return, and the position rides inside it
//
// Each candidate's chunk is PROVISIONAL: the document, and the line on which its
// most informative matched term first occurs (termLine), with no partition — this
// half has none, and on the no-embedding path there is none to have. The position
// used to be projected into a parallel map (lexicalOffsets) beside chunks that
// carried the same number unread; the candidate is now the one place the position
// travels, and a consumer that needs it for a path asks the set
// (lexicalPositionOf).
//
// The set carries NO vectors — BM25 ranks whole documents by their terms and
// determines none — which is the type's definition rather than a gap. Nothing that
// can be done with a LexicalSearchCandidates reads a vector, so no vector rule is
// applied on the no-embedding path, which carries this set to the caller untouched.
// Where the fused ranking needs a vector, ranking.FromLexicalSearchCandidates asks
// for it and brings the chunk that vector is of with it.
//
// The rejections possible in the assembly are a duplicate key, which lexicalRank
// cannot produce (it ranks a map of documents), and a part that names nothing,
// which this function cannot produce (termLine returns a line the scan recorded,
// or 0). Both are handled anyway, because "cannot happen" is a claim
// about this loop's input and not a property of the type. A candidate dropped here
// WOULD be lost on the no-embedding path, where withLexical builds the lexical
// additions from this set — which is why the conditions are ruled out at their
// sources, and why TestNoRankedHitIsLostBecomingACandidate holds the assembly to
// exactly the ranking it was handed.
//
// The score map is built over EVERY scored document, BEFORE the truncation, and
// must stay that way: exact and semantic matches read it for paths the truncated
// set does not hold.
//
// It reads the maintained statistics and walks no files; lexicalStatsFor says when that
// is not possible and what happens then.
//
// Best-effort by design: a project that cannot be resolved or statistics that cannot be
// read leave every result empty, and hybrid search proceeds on its other signals. A
// missing lexical half degrades recall; it must never fail a search.
func (s *FSGitStorage) lexicalHalf(namespace, projectName string, q document.Query, limit int) (ranking.LexicalSearchCandidates, map[string]float64, TermCoverage) {
	// The ONE split of the query's text on the lexical side: termCoverage and
	// lexicalRank take this slice rather than re-splitting the string they used to
	// receive — three lexicalTokens calls per search became this one.
	qterms := lexicalTokens(q.Text())
	stats := s.lexicalStatsFor(namespace, projectName, qterms)
	if stats == nil || stats.n == 0 {
		// No term table means no measurement — NOT "every term is absent". Reporting
		// the latter would make an unavailable index indistinguishable from a query
		// whose words the corpus does not use, which is the firing condition.
		return ranking.LexicalSearchCandidates{}, nil, TermCoverage{}
	}
	cov := stats.termCoverage(qterms)
	ranked := lexicalRank(stats, qterms)
	byPath := make(map[string]float64, len(ranked))
	for _, h := range ranked {
		byPath[h.Path] = h.Score
	}
	if limit > 0 && len(ranked) > limit {
		ranked = ranked[:limit]
	}
	// The assembly: each surviving hit becomes a candidate carrying its position.
	// termLine runs AFTER the truncation, so the lookup is done at most `limit`
	// times rather than once per document in the corpus, and it reads the table
	// already in hand: no file is opened and nothing is partitioned. The position is
	// a line because that is what the scan that produced it recorded, at land, and
	// what every surface that reports one reports — so nothing converts it, here or
	// anywhere after.
	var out ranking.LexicalSearchCandidates
	for _, h := range ranked {
		part, named := provisionalChunk(h.Path, stats.termLine(qterms, h.Path), s.log())
		if !named {
			continue
		}
		if err := out.Add(part, h.Score); err != nil {
			s.log().Debug("lexical half: hit not ranked",
				slog.String("path", h.Path), slog.String("reason", err.Error()))
		}
	}
	return out, byPath, cov
}

// provisionalChunk names where the lexical half found a document's terms: the document,
// the line, and no partition.
//
// # Why the provisional state survives the line landing at write time
//
// Not because of where the code sits. The line could be recorded when the document lands
// and is (index.IndexRecord.LineStarts, index.LexTerm.Line); the part could not, and the
// reason is a property of the part rather than of this package.
//
// A document's line boundaries are a function of its bytes and of nothing else. Its
// PARTITION is not: chunking.SplitHeadings takes the configured embedder's derived byte
// bound, so the same bytes partition differently under different embedders, and a
// document that lands before any embedder is configured has no bound at all — there is
// nothing to partition by at the moment of landing. The partition that matters is the one
// the vector worker used, because a part's vector is what a cosine is measured against; a
// part recorded at land under some other bound would name a part that has no vector.
// TestThePartitionIsNotAPropertyOfTheDocument holds all three of those.
//
// So a candidate exists, with a real position and no part, before anything CAN name its
// part — not before anything happens to. That is what provisional IS.
//
// It reports rather than repairs. The only way it can fail is a path that is empty or a
// line below zero, neither of which lexicalHalf can produce, and a candidate it refuses
// would be LOST on the no-embedding path, where withLexical builds the lexical additions
// from the set. That is why the conditions are ruled out at their source rather than
// merely logged here.
func provisionalChunk(path string, line int, log *slog.Logger) (document.Chunk, bool) {
	ch, err := document.NewChunk(document.NewFileRef(path), document.Part{}, line)
	if err != nil {
		log.Debug("lexical half: position names nothing",
			slog.String("path", path), slog.Int("line", line),
			slog.String("reason", err.Error()))
		return document.Chunk{}, false
	}
	return ch, true
}

// lexicalSnippet gives a lexical-only hit something to show. It has no matched
// span to point at — BM25 scores a whole document, not a passage — so it shows the
// document's head, and the offset stays 0, which is truthful: no position was
// determined. Never invent a position the signal did not supply.
func (s *FSGitStorage) lexicalSnippet(namespace, projectName, rel string) string {
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(projectPath, filepath.FromSlash(rel)))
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
