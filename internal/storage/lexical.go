package storage

//go:generate go run gen_nonspacing.go

import (
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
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

// lexicalScan is the tokenizer itself: it yields every term with the BYTE OFFSET at
// which it begins, in the document's own bytes. lexicalTokens is this, with the offsets
// dropped.
//
// # Why a byte offset, and not the line
//
// It used to yield the line, counted by incrementing on every newline. The increment is
// cheap; what it buys is not. A line number is CUMULATIVE — knowable only by having
// scanned everything before it — so the counter has to run over every rune of every file
// in the corpus, including the files that never enter the candidate pool, the candidates
// that are never converted, and every search on the path that has no embedder and
// resolves nothing at all.
//
// A byte offset is LOCAL. The scan knows one at the moment it sees a term, with no
// reference to anything before it, and the range loop already has it. The conversion to a
// line is then paid once per candidate that actually converts — see resolveLexicalLines.
//
// # The offset is into the ORIGINAL text
//
// The loop lower-cases rune by rune rather than lower-casing the document first, which
// is not a micro-optimisation but a correctness requirement: lower-casing can change a
// rune's byte length (U+0130 becomes two runes' worth of bytes), so an offset into
// strings.ToLower(text) is not an offset into the file, and the conversion counts
// newlines in the FILE. strings.ToLower is Map(unicode.ToLower), so the rune sequence
// this produces is the same one, term for term.
//
// It also stops the walk copying every document to lower-case it.
//
// A term is reported at the offset it BEGINS at.
//
// # Why it yields rather than returning a slice
//
// So buildLexicalStats — which reads every document in the project on every search — can
// count terms without materialising a []string of every token in the corpus first. That
// slice was the walk's largest single allocation and nothing but the counting loop ever
// looked at it.
func lexicalScan(text string, yield func(term string, at int)) {
	var word, run []rune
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
				runAt = i
			}
			run = append(run, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			flushRun()
			if len(word) == 0 {
				wordAt = i
			}
			word = append(word, r)
		default:
			flushWord()
			flushRun()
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
// and the BYTE OFFSET at which it first occurs.
//
// The offset rides in the value the count already needed rather than in a second map,
// which is what keeps the position affordable on a table rebuilt for every search: the
// map's entry count is unchanged and only the value widens, so the bucket overhead —
// which dominates a map of this shape — is paid once, as before.
//
// First occurrence and not best occurrence. "Best" would be a judgement about where a
// document answers a question, which BM25 does not make and this table cannot support;
// first is a fact the scan observed. Which of a query's terms to take the position of is
// a separate decision, made once per candidate, in termOffset.
type termStat struct {
	count int
	at    int
}

// lexicalStats is one project's term statistics, built by a single walk.
type lexicalStats struct {
	tf    map[string]map[string]termStat // path -> term -> frequency and first line
	dl    map[string]int                 // path -> length in tokens
	df    map[string]int                 // term -> document frequency
	n     int                            // document count
	avgdl float64
}

// buildLexicalStats walks a project once and tokenises every file.
//
// It rescans rather than consulting a persisted index. The design measured 0.19s
// to build these tables cold over 113 documents / 1.17 MB, against a search
// latency of roughly 215 ms, and the search walk already reads every file — so a
// rescan is affordable at that size. No size threshold is imposed here, because
// none has been measured; when a project large enough to need an index appears,
// the threshold should come from measuring that project rather than from a guess.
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
		// The path itself is part of the document: filenames in this corpus carry
		// real terms ("initial-vertical-slice-complete"), and SearchFiles already
		// matches on them.
		//
		// The path's terms are recorded at offset 0. They are not AT offset 0 — they are
		// not in the document at all — but a position has to be somewhere, and the start
		// of the document is the honest answer for a term that is in its name.
		counts := make(map[string]termStat)
		add := func(t string, at int) {
			ts, seen := counts[t]
			ts.count++
			if !seen {
				ts.at = at
			}
			counts[t] = ts
		}
		lexicalScan(rel, func(t string, _ int) { add(t, 0) })
		lexicalScan(string(data), add)
		st.tf[rel] = counts
		st.dl[rel] = lexicalLength(rel) + lexicalLength(string(data))
		for t := range counts {
			st.df[t]++
		}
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
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return nil, err
	}
	st, err := buildLexicalStats(projectPath)
	if err != nil {
		return nil, err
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
// contains t. Nothing extra is scanned. Terms are produced by lexicalTokens — the ONE
// tokenizer, shared with indexing and with scoring — so a query cannot be split one way
// here and another way there. Duplicates are collapsed, because "shoka shoka" asks about
// one term.
func (st *lexicalStats) termCoverage(query string) TermCoverage {
	cov := TermCoverage{Known: true}
	seen := map[string]bool{}
	for _, t := range lexicalTokens(query) {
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

// lexicalHit is one BM25-scored document, and where in it the score's terms are.
type lexicalHit struct {
	Path  string
	Score float64
	// At is the BYTE OFFSET at which the document's most informative matched term first
	// occurs — the position a PROVISIONAL chunk carries. It is not a part and not a
	// line: this half has no partition, and turning a byte offset into a line means
	// reading the document, which is work only the candidates that convert should pay.
	//
	// It is 0 until lexicalHalf fills it in, and lexicalHalf fills it in for every hit
	// it returns.
	At int
}

// termOffset is where a document's score points: the byte offset of the first occurrence
// of the most informative of the query's terms that the document actually contains, ties
// resolving to the earlier offset.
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
// A document whose score comes only from terms in its PATH lands on offset 0 — the terms
// are in its name and not in its text, and the start of the document is the honest
// answer. So does a document for which nothing matched at all, which lexicalRank cannot
// produce (it returns only non-zero scores).
func (st *lexicalStats) termOffset(qterms []string, path string) int {
	counts := st.tf[path]
	at, best := 0, -1.0
	for _, t := range qterms {
		ts, ok := counts[t]
		if !ok || ts.count == 0 {
			continue
		}
		idf := st.idf(t)
		if idf > best || (idf == best && ts.at < at) {
			at, best = ts.at, idf
		}
	}
	return at
}

// lexicalRank returns every document with a non-zero BM25 score, best first.
// Ties break on path so the order is deterministic.
func lexicalRank(st *lexicalStats, query string) []lexicalHit {
	qterms := lexicalTokens(query)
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

// lexicalHalf builds the term statistics for a project and scores the query
// against them. It returns the score per path and the ranked list of the top
// `limit` LEXICAL-ONLY candidates the caller may add.
//
// Best-effort by design: a project path that cannot be resolved or a walk that
// fails leaves both results empty, and hybrid search proceeds on its other
// signals. A missing lexical half degrades recall; it must never fail a search.
func (s *FSGitStorage) lexicalHalf(namespace, projectName, query string, limit int) (map[string]float64, []lexicalHit, TermCoverage) {
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return nil, nil, TermCoverage{}
	}
	stats, err := buildLexicalStats(projectPath)
	if err != nil || stats.n == 0 {
		// No term table means no measurement — NOT "every term is absent". Reporting
		// the latter would make an unavailable index indistinguishable from a query
		// whose words the corpus does not use, which is the firing condition.
		return nil, nil, TermCoverage{}
	}
	cov := stats.termCoverage(query)
	ranked := lexicalRank(stats, query)
	byPath := make(map[string]float64, len(ranked))
	for _, h := range ranked {
		byPath[h.Path] = h.Score
	}
	if limit > 0 && len(ranked) > limit {
		ranked = ranked[:limit]
	}
	// Where each surviving hit's terms are — AFTER the truncation, so the lookup is
	// done at most `limit` times rather than once per document in the corpus. It reads
	// the table the walk already built: no file is opened, nothing is partitioned, and
	// no index is consulted. The position is a byte offset because that is what the scan
	// saw; converting it to a line is the conversion's job and is paid only by the
	// candidates that convert.
	qterms := lexicalTokens(query)
	for i := range ranked {
		ranked[i].At = stats.termOffset(qterms, ranked[i].Path)
	}
	return byPath, ranked, cov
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
