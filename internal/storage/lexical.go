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

// Term-level lexical scoring (BM25), the signal a substring match over the whole
// query lacks.
//
// SearchFiles lower-cases the WHOLE query and asks strings.Contains, so a
// multi-word query is one literal phrase: "Handler agent per Order" can match
// no file of a corpus in which "Handler" alone matches most of them, with no
// ranking at all. That signal is absent exactly when it is needed and
// undiscriminating when it is present.
//
// BM25 scores the query term by term and ranks the documents, which finds
// answering documents that cosine alone misses.
//
// mode:"exact" is untouched: SearchFiles still does substring matching, byte for
// byte. This scoring exists only inside the hybrid path.

const (
	// bm25K1 and bm25B are not tuning knobs to reach for: no constant closes
	// this gap, and these are simply standard values.
	bm25K1 = 1.5
	bm25B  = 0.75
)

// lexicalTokens splits text into scoring terms: runs of letters and digits,
// lower-cased. Everything else — including the underscore — is a separator.
//
// A query such as "handler_agent", as a single token,
// appears in NO document of a corpus that writes the words apart, so it scores nothing
// at all; split, its "handler" and "agent" contribute and can move the answering
// document up. An identifier is searched for by the words it is made of far more
// often than a corpus contains that exact identifier as prose.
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
// "Gantryの実装" yields "gantry" plus the bigrams of "の実装".
func lexicalTokens(text string) []string {
	var out []string
	var word, run []rune

	flushWord := func() {
		if len(word) > 0 {
			out = append(out, string(word))
			word = word[:0]
		}
	}
	flushRun := func() {
		if len(run) > 0 {
			out = append(out, lexicalNGrams(run)...)
			run = run[:0]
		}
	}
	for _, r := range strings.ToLower(text) {
		switch {
		case unicode.Is(nonSpacingScript, r):
			flushWord()
			run = append(run, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			flushRun()
			word = append(word, r)
		default:
			flushWord()
			flushRun()
		}
	}
	flushWord()
	flushRun()
	if out == nil {
		// strings.FieldsFunc returns an empty non-nil slice when there is nothing to
		// split, and this must match it exactly: "byte-identical for whitespace-delimited
		// text" is asserted against the previous implementation's actual return value, not
		// against a description of it.
		return []string{}
	}
	return out
}

// lexicalLength is a document's length for BM25's length normalisation, counted as the
// number of whitespace-delimited runs.
//
// It is deliberately NOT the number of terms. The bigrams of a non-spacing run are
// OVERLAPPING VIEWS OF ONE RUN, not n-1 independent pieces of content, so counting them as
// length would inflate every document containing such a run — and because BM25 normalises
// against the corpus average, that inflation reaches every OTHER document's score too.
// In a corpus that contains Japanese, ranks would move purely through avgdl, with no
// English document's terms having changed at all. A change to how one script is indexed
// must not move scores in a language it never touched.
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

// lexicalStats is one project's term statistics, built by a single walk.
type lexicalStats struct {
	tf    map[string]map[string]int // path -> term -> frequency
	dl    map[string]int            // path -> length in tokens
	df    map[string]int            // term -> document frequency
	n     int                       // document count
	avgdl float64
}

// buildLexicalStats walks a project once and tokenises every file.
//
// It rescans rather than consulting a persisted index. The search walk already
// reads every file, and at the size of about a hundred documents building these
// tables costs no more than the search itself, so a rescan is affordable there.
// No size threshold is imposed here: a threshold should come from measuring a
// project large enough to need an index rather than from a guess.
func buildLexicalStats(projectPath string) (*lexicalStats, error) {
	st := &lexicalStats{tf: map[string]map[string]int{}, dl: map[string]int{}, df: map[string]int{}}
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
		toks := append(lexicalTokens(rel), lexicalTokens(string(data))...)
		counts := make(map[string]int, len(toks))
		for _, t := range toks {
			counts[t]++
		}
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
// A per-DOCUMENT count cannot answer that question. A count of how many RETURNED
// DOCUMENTS carry a BM25 score does not say it, because BM25 admits a document when ANY
// single query term matches — so "helm shoka" would read 10 of 10 covered in a corpus
// where "helm" appears nowhere, because every one of those documents contains "shoka".
// The informative half of the query would be invisible.
//
// Asking which TERMS exist is a different question with a different answer: "helm shoka"
// is 1 of 2. It is also independent of how many results were requested and of how they
// were ordered, which a document-level statistic is not.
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
		f := float64(counts[t])
		if f == 0 {
			continue
		}
		s += st.idf(t) * (f * (bm25K1 + 1)) / (f + bm25K1*(1-bm25B+bm25B*dl/st.avgdl))
	}
	return s
}

// lexicalHit is one BM25-scored document.
type lexicalHit struct {
	Path  string
	Score float64
}

// lexicalRank returns every CANDIDATE document with a non-zero BM25 score, best
// first. Ties break on path so the order is deterministic.
//
// keep is what makes a document a candidate at all — a file the vector index does not
// hold is not evaluated, so it is not in this ranking. It is applied here, where the
// list is built, rather than downstream where a score is already attached to it.
//
// The term statistics are NOT filtered. df, avgdl and the document count are
// properties of the corpus, and a file being unevaluable does not remove it from the
// corpus; filtering them would move every surviving document's score for a reason that
// has nothing to do with that document. What is bounded here is the candidate set.
func lexicalRank(st *lexicalStats, query string, keep candidateFilter) []lexicalHit {
	qterms := lexicalTokens(query)
	if len(qterms) == 0 {
		return nil
	}
	out := make([]lexicalHit, 0, st.n)
	for path := range st.tf {
		if !keep(path) {
			continue
		}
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
func (s *FSGitStorage) lexicalHalf(namespace, projectName, query string, limit int, keep candidateFilter) (map[string]float64, []lexicalHit, TermCoverage) {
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
	ranked := lexicalRank(stats, query, keep)
	byPath := make(map[string]float64, len(ranked))
	for _, h := range ranked {
		byPath[h.Path] = h.Score
	}
	if limit > 0 && len(ranked) > limit {
		ranked = ranked[:limit]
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

// rrfK is reciprocal-rank fusion's damping constant, at its conventional 60. RRF
// combines rankings without needing their scores to be commensurable, which
// matters here: a cosine in [0,1] and an unbounded BM25 score cannot be added.
const rrfK = 60

// fuseRRF returns a path -> fused score map over any number of rankings, each
// given as an ordered list of paths.
func fuseRRF(rankings ...[]string) map[string]float64 {
	acc := make(map[string]float64)
	for _, r := range rankings {
		for i, p := range r {
			acc[p] += 1.0 / float64(rrfK+i+1)
		}
	}
	return acc
}
