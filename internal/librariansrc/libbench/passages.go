package libbench

// The source passages of the dataset question set (directive 2026-10-17-questions-over-the-datasets,
// section 1).
//
// The `mmlu-*` cases use their downloaded datasets as a haystack: a row's own question is written
// INTO its answering document (mmluDoc, qualityDoc), so lexical search finds it. A question set
// that can have a hard question needs documents that hold only their source text. This file says
// what each dataset's document becomes, adds the two datasets the three in the tree could not
// stand in for, and fetches and caches them as the loaders in corpus.go do.
//
// WHAT EACH DATASET'S DOCUMENT BECOMES
//
//	wikipedia  (added) wikimedia/wikipedia, config 20231101.simple, split train: one document per
//	           article, "# <title>" and the article's text. Source of GENERATED questions: it
//	           gives passages and no questions. The article is the whole passage.
//	squad      (added) rajpurkar/squad, plain_text, validation: one document per distinct
//	           paragraph (the dataset's `context`), nothing else - no title, no question. Source
//	           of GIVEN questions: every row carries its question and the paragraph that answers
//	           it, used as given. Rows of one article give sibling paragraphs, which is what a
//	           ranker meets in a real corpus of one subject.
//	quality    (in the tree) one document per DISTINCT article: the article, without the row's
//	           question, options or answer. The ten rows are two articles (the dataset's
//	           validation split is ordered by article), so ten given questions answer two
//	           documents. Source of GIVEN questions.
//	legalbench (in the tree) one document per row: the bill's title and summary and the
//	           company's name and profile, without the row's label (the lobbying position).
//	           Source of GENERATED questions.
//	mmlu       (in the tree) a row is a question with its choices and has no passage that is not
//	           the question: it is the HAYSTACK only. Rendered as the dataset gives it (category,
//	           stem, choices) without the answer key, and never the target of a question.
//
// Every document's path is OPAQUE (wikipedia/w<page id>.md, squad/s<n>.md, quality/article<n>.md,
// legalbench/doc<n>.md, mmlu/<category>/q<n>.md): a path that carried the title would put the
// subject in a field the lexical index reads, and the point of the set is that the question does
// not hand the ranker the subject's name for free.
//
// WHICH ROWS
//
// Declared here once, before any ranker was asked anything, and not derived from a result:
//
//	wikipedia  24 pages of 100 rows at offsets 0, 10000, ..., 230000 of the 241,787 articles (a
//	           spread through the dataset, whose first rows are alphabetical and whose later rows
//	           run in runs of one kind of stub), 2,400 rows; of those the articles whose text is
//	           1,200 to 12,000 characters become documents. The floor is where an article has more
//	           than a sentence or two to ask about (the median article is 513 characters); the
//	           ceiling is where an article is longer than anything else in the corpus but the
//	           QuALITY articles. It is a window on what a source passage is, applied to the text
//	           alone.
//	squad      10 pages of 100 rows at offsets 0, 1000, ..., 9000 of the 10,570 validation rows.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
)

const (
	wikiDataset   = "wikimedia/wikipedia"
	wikiConfig    = "20231101.simple"
	wikiPages     = 24
	wikiPageRows  = 100
	wikiStride    = 10000
	wikiMinChars  = 1200
	wikiMaxChars  = 12000
	squadDataset  = "rajpurkar/squad"
	squadPages    = 10
	squadPageRows = 100
	squadStride   = 1000
)

// ErrNotCached is what the question-set corpus returns when a dataset is not on this machine. It
// never fetches: tools/bench-datasets is the setup step, as for the other downloaded cases.
var ErrNotCached = errors.New("dataset not cached")

type wikiRow struct {
	ID    string `json:"id"`
	URL   string `json:"url"`
	Title string `json:"title"`
	Text  string `json:"text"`
}

type squadRow struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Context  string `json:"context"`
	Question string `json:"question"`
	Answers  struct {
		Text        []string `json:"text"`
		AnswerStart []int    `json:"answer_start"`
	} `json:"answers"`
}

func wikiCacheDir() string  { return filepath.Join(DatasetRoot(), "shoka-wiki-cache") }
func squadCacheDir() string { return filepath.Join(DatasetRoot(), "shoka-squad-cache") }

func wikiCacheKey() string {
	return fmt.Sprintf("wiki-simple-%dx%d-s%d", wikiPages, wikiPageRows, wikiStride)
}
func squadCacheKey() string {
	return fmt.Sprintf("squad-validation-%dx%d-s%d", squadPages, squadPageRows, squadStride)
}

// pagedRows fetches the pages of one dataset and returns every row in page order, or an error
// when any page is short. The envelope is the datasets-server's: {"rows":[{"row":{...}}]}.
func pagedRows[T any](client *http.Client, dataset, config, split string, pages, pageRows, stride int) ([]T, error) {
	var out []T
	for p := 0; p < pages; p++ {
		url := fmt.Sprintf("%s/rows?dataset=%s&config=%s&split=%s&offset=%d&length=%d",
			datasetsBaseURL, dataset, config, split, p*stride, pageRows)
		resp, err := client.Get(url)
		if err != nil {
			return nil, fmt.Errorf("GET %s offset %d: %w", dataset, p*stride, err)
		}
		body, rerr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("GET %s offset %d: HTTP %d", dataset, p*stride, resp.StatusCode)
		}
		if rerr != nil {
			return nil, fmt.Errorf("read %s offset %d: %w", dataset, p*stride, rerr)
		}
		var env struct {
			Rows []struct {
				Row T `json:"row"`
			} `json:"rows"`
		}
		if err := json.Unmarshal(body, &env); err != nil {
			return nil, fmt.Errorf("parse %s offset %d: %w", dataset, p*stride, err)
		}
		if len(env.Rows) != pageRows {
			return nil, shortCorpus(fmt.Sprintf("%s offset %d", dataset, p*stride), len(env.Rows), pageRows)
		}
		for _, r := range env.Rows {
			out = append(out, r.Row)
		}
	}
	return out, nil
}

func downloadWiki(client *http.Client) ([]wikiRow, error) {
	want := wikiPages * wikiPageRows
	if rows, ok := loadCache[wikiRow](wikiCacheDir(), wikiCacheKey(), want); ok {
		return rows, nil
	}
	rows, err := pagedRows[wikiRow](client, wikiDataset, wikiConfig, "train", wikiPages, wikiPageRows, wikiStride)
	if err != nil {
		return nil, err
	}
	saveCache(wikiCacheDir(), wikiCacheKey(), rows)
	return rows, nil
}

func downloadSquad(client *http.Client) ([]squadRow, error) {
	want := squadPages * squadPageRows
	if rows, ok := loadCache[squadRow](squadCacheDir(), squadCacheKey(), want); ok {
		return rows, nil
	}
	rows, err := pagedRows[squadRow](client, squadDataset, "plain_text", "validation", squadPages, squadPageRows, squadStride)
	if err != nil {
		return nil, err
	}
	saveCache(squadCacheDir(), squadCacheKey(), rows)
	return rows, nil
}

// QuestionSetCacheDirs are the two directories the added datasets are cached in.
func QuestionSetCacheDirs() []string { return []string{wikiCacheDir(), squadCacheDir()} }

// FetchQuestionSetDatasets populates the cache of the two ADDED datasets, through this file's own
// downloaders. It is the setup step (tools/bench-datasets) and nothing a test does on the way past.
func FetchQuestionSetDatasets() ([]DatasetFetch, error) {
	client := newHTTPClient()
	var out []DatasetFetch
	_, hadWiki := loadCache[wikiRow](wikiCacheDir(), wikiCacheKey(), wikiPages*wikiPageRows)
	w, err := downloadWiki(client)
	if err != nil {
		return out, fmt.Errorf("wikipedia: %w", err)
	}
	out = append(out, DatasetFetch{Name: "wikipedia(simple)", Rows: len(w), Dir: wikiCacheDir(), Key: wikiCacheKey(), Downloaded: !hadWiki})
	_, hadSquad := loadCache[squadRow](squadCacheDir(), squadCacheKey(), squadPages*squadPageRows)
	sq, err := downloadSquad(client)
	if err != nil {
		return out, fmt.Errorf("squad: %w", err)
	}
	out = append(out, DatasetFetch{Name: "squad(validation)", Rows: len(sq), Dir: squadCacheDir(), Key: squadCacheKey(), Downloaded: !hadSquad})
	return out, nil
}

// QuestionSetCached reports whether every dataset the question-set corpus is built from is on this
// machine, and what is missing when not, WITHOUT touching the network.
func QuestionSetCached() (bool, string) {
	var missing []string
	if ok, what := DatasetCached(); !ok {
		missing = append(missing, what)
	}
	if _, ok := loadCache[wikiRow](wikiCacheDir(), wikiCacheKey(), wikiPages*wikiPageRows); !ok {
		missing = append(missing, "wikipedia")
	}
	if _, ok := loadCache[squadRow](squadCacheDir(), squadCacheKey(), squadPages*squadPageRows); !ok {
		missing = append(missing, "squad")
	}
	if len(missing) == 0 {
		return true, "mmlu + quality + legalbench + wikipedia + squad, all cached under " + DatasetRoot()
	}
	return false, strings.Join(missing, "; ")
}

// PassageDoc is one document of the question-set corpus.
type PassageDoc struct {
	Path    string `json:"path"`
	Source  string `json:"source"` // wikipedia | squad | quality | legalbench | mmlu
	Title   string `json:"title,omitempty"`
	Content string `json:"-"`
}

// SHA256 is the hash of the document's bytes as written, the identity a question records.
func (d PassageDoc) SHA256() string {
	h := sha256.Sum256([]byte(d.Content))
	return hex.EncodeToString(h[:])
}

// wikiPassageDocs renders the articles that are source passages: text of wikiMinChars to
// wikiMaxChars characters, in dataset order.
func wikiPassageDocs(rows []wikiRow) []PassageDoc {
	var out []PassageDoc
	for _, r := range rows {
		n := len([]rune(r.Text))
		if n < wikiMinChars || n > wikiMaxChars {
			continue
		}
		out = append(out, PassageDoc{
			Path: "wikipedia/w" + r.ID + ".md", Source: "wikipedia", Title: r.Title,
			Content: "# " + r.Title + "\n\n" + strings.TrimSpace(r.Text) + "\n",
		})
	}
	return out
}

// squadPassageDocs gives one document per distinct paragraph, numbered by first appearance, and the
// path each row's paragraph went to (by row index).
func squadPassageDocs(rows []squadRow) ([]PassageDoc, []string) {
	byContext := map[string]string{}
	var docs []PassageDoc
	paths := make([]string, len(rows))
	for i, r := range rows {
		p, ok := byContext[r.Context]
		if !ok {
			p = fmt.Sprintf("squad/s%03d.md", len(docs)+1)
			byContext[r.Context] = p
			docs = append(docs, PassageDoc{Path: p, Source: "squad", Title: r.Title, Content: strings.TrimSpace(r.Context) + "\n"})
		}
		paths[i] = p
	}
	return docs, paths
}

// qualityPassageDocs gives one document per distinct article, numbered by first appearance, and
// the path each row's article went to (by row index).
func qualityPassageDocs(rows []qualityRow) ([]PassageDoc, []string) {
	byArticle := map[string]string{}
	var docs []PassageDoc
	paths := make([]string, len(rows))
	for i, r := range rows {
		p, ok := byArticle[r.Article]
		if !ok {
			p = fmt.Sprintf("quality/article%02d.md", len(docs)+1)
			byArticle[r.Article] = p
			docs = append(docs, PassageDoc{Path: p, Source: "quality", Content: strings.TrimSpace(r.Article) + "\n"})
		}
		paths[i] = p
	}
	return docs, paths
}

// legalPassageDocs renders the legalbench rows without their label.
func legalPassageDocs(rows []legalRow) []PassageDoc {
	out := make([]PassageDoc, 0, len(rows))
	for i, r := range rows {
		var b strings.Builder
		fmt.Fprintf(&b, "# %s\n\n", r.BillTitle)
		fmt.Fprintf(&b, "## Summary\n\n%s\n\n", strings.TrimSpace(r.BillSummary))
		fmt.Fprintf(&b, "## %s\n\n%s\n", r.CompanyName, strings.TrimSpace(r.CompanyDescription))
		out = append(out, PassageDoc{Path: fmt.Sprintf("legalbench/doc%03d.md", i+1), Source: "legalbench", Title: r.BillTitle, Content: b.String()})
	}
	return out
}

// mmluHaystackDocs renders the MMLU rows as the haystack: category, stem and choices, no key.
func mmluHaystackDocs() ([]PassageDoc, error) {
	var out []PassageDoc
	for _, cat := range mmluCategories6 {
		rows, ok := loadCache[mmluRow](mmluCacheDir(), cat, mmluPerCategory)
		if !ok {
			return nil, fmt.Errorf("%w: mmlu/%s", ErrNotCached, cat)
		}
		for i, row := range rows {
			var b strings.Builder
			fmt.Fprintf(&b, "# %s - Question %d\n\n%s\n\n", strings.ReplaceAll(cat, "_", " "), i+1, row.Question)
			for j, c := range row.Choices {
				if j < 4 {
					fmt.Fprintf(&b, "- %s) %s\n", answerLetters[j], c)
				}
			}
			out = append(out, PassageDoc{Path: fmt.Sprintf("mmlu/%s/q%03d.md", cat, i+1), Source: "mmlu", Content: b.String()})
		}
	}
	return out, nil
}

// QuestionSetDocs is the whole corpus of the question set, READ from the cache and never fetched,
// in path order. Where a dataset is not cached it returns ErrNotCached naming what is missing.
func QuestionSetDocs() ([]PassageDoc, error) {
	if ok, what := QuestionSetCached(); !ok {
		return nil, fmt.Errorf("%w: %s - tools/bench-datasets is the setup step", ErrNotCached, what)
	}
	var docs []PassageDoc
	wrows, _ := loadCache[wikiRow](wikiCacheDir(), wikiCacheKey(), wikiPages*wikiPageRows)
	docs = append(docs, wikiPassageDocs(wrows)...)
	srows, _ := loadCache[squadRow](squadCacheDir(), squadCacheKey(), squadPages*squadPageRows)
	sdocs, _ := squadPassageDocs(srows)
	docs = append(docs, sdocs...)
	qrows, _ := loadCache[qualityRow](qualityCacheDir(), qualityCacheKey(10), 10)
	qdocs, _ := qualityPassageDocs(qrows)
	docs = append(docs, qdocs...)
	lrows, _ := loadCache[legalRow](legalCacheDir(), legalCacheKey(10), 10)
	docs = append(docs, legalPassageDocs(lrows)...)
	mdocs, err := mmluHaystackDocs()
	if err != nil {
		return nil, err
	}
	docs = append(docs, mdocs...)
	sort.Slice(docs, func(i, j int) bool { return docs[i].Path < docs[j].Path })
	for i := 1; i < len(docs); i++ {
		if docs[i].Path == docs[i-1].Path {
			return nil, fmt.Errorf("two documents at %s", docs[i].Path)
		}
	}
	return docs, nil
}

// GivenQuestion is a question a dataset supplies with its passage.
type GivenQuestion struct {
	Source string
	ID     string
	Query  string
	Answer string // the path of the document that answers it
}

// GivenQuestions are the questions the datasets supply with their passages, used as given: every
// SQuAD row's question over its paragraph and every QuALITY row's question over its article.
// Read from the cache.
func GivenQuestions() ([]GivenQuestion, error) {
	if ok, what := QuestionSetCached(); !ok {
		return nil, fmt.Errorf("%w: %s - tools/bench-datasets is the setup step", ErrNotCached, what)
	}
	var out []GivenQuestion
	srows, _ := loadCache[squadRow](squadCacheDir(), squadCacheKey(), squadPages*squadPageRows)
	_, spaths := squadPassageDocs(srows)
	for i, r := range srows {
		out = append(out, GivenQuestion{"squad", r.ID, strings.TrimSpace(r.Question), spaths[i]})
	}
	qrows, _ := loadCache[qualityRow](qualityCacheDir(), qualityCacheKey(10), 10)
	_, qpaths := qualityPassageDocs(qrows)
	for i, r := range qrows {
		out = append(out, GivenQuestion{"quality", fmt.Sprintf("row%02d", i+1), strings.TrimSpace(r.Question), qpaths[i]})
	}
	return out, nil
}
