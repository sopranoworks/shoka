package storage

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
func lexicalTokens(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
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
		st.dl[rel] = len(toks)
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
func (s *FSGitStorage) lexicalHalf(namespace, projectName, query string, limit int) (map[string]float64, []lexicalHit) {
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return nil, nil
	}
	stats, err := buildLexicalStats(projectPath)
	if err != nil || stats.n == 0 {
		return nil, nil
	}
	ranked := lexicalRank(stats, query)
	byPath := make(map[string]float64, len(ranked))
	for _, h := range ranked {
		byPath[h.Path] = h.Score
	}
	if limit > 0 && len(ranked) > limit {
		ranked = ranked[:limit]
	}
	return byPath, ranked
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
