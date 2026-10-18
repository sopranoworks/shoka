package libbench

// The material where retrieval has a reason to fail (directive 2026-10-18-where-retrieval-fails, 3),
// saved so that the bench reads it again: testdata/where-retrieval-fails.json holds the questions and the
// documents that were made for them. The rest of its corpus is the dataset-questions corpus
// (QuestionSetDocs) without the documents the file names as removed - the English originals of the
// articles that were translated into Japanese for kind 4b.
//
// Documents carry a commit round. Round 0 is written with the dataset's documents; rounds 1 to 6 are
// written one after another with a pause that puts them on different commit seconds, so that for the
// "commit" variant of kind 1 (no date anywhere) the commit instant is what says which note is the latest.

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

//go:embed testdata/where-retrieval-fails.json
var failureSetFileBytes []byte

//go:embed testdata/where-retrieval-fails-six.json
var failureSetSixBytes []byte

// FailureDoc is a document made for the failure material.
type FailureDoc struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Kind    string `json:"kind"`
	Source  string `json:"source,omitempty"` // the dataset document a translation was made from
	Round   int    `json:"round"`
	Date    string `json:"date,omitempty"` // kind 1: the date the note stands for
}

// FailureQuestion is one question of the failure material.
type FailureQuestion struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"`
	Variant  string   `json:"variant,omitempty"`
	Query    string   `json:"query"`
	LibQuery string   `json:"librarian_query,omitempty"` // the first search the librarian's model issued for it
	Answers  []string `json:"answers"`
	Group    []string `json:"group,omitempty"` // kind 1: the three notes, oldest first
	Latest   string   `json:"latest,omitempty"`
}

// FailureSetFile is testdata/where-retrieval-fails.json.
type FailureSetFile struct {
	Version   int               `json:"version"`
	About     string            `json:"about"`
	Model     string            `json:"model"`
	Removed   []string          `json:"removed"`
	Docs      []FailureDoc      `json:"docs"`
	Questions []FailureQuestion `json:"questions"`
}

// LoadFailureSet parses and validates the saved file.
func LoadFailureSet() (FailureSetFile, error) {
	return loadFailureSet(failureSetFileBytes, "where-retrieval-fails.json")
}

// LoadLatestOfSixSet parses and validates the second saved file: groups of six notes about one defect, with
// nothing else, in a corpus of its own.
func LoadLatestOfSixSet() (FailureSetFile, error) {
	return loadFailureSet(failureSetSixBytes, "where-retrieval-fails-six.json")
}

func loadFailureSet(b []byte, name string) (FailureSetFile, error) {
	var f FailureSetFile
	if err := json.Unmarshal(b, &f); err != nil {
		return f, fmt.Errorf("%s: %w", name, err)
	}
	return f, ValidateFailureSet(f)
}

// ValidateFailureSet checks the shape of the material: unique ids and paths, a query and an answer for
// every question, an answer that is a document of the file or of a dataset, rounds 0 to 3, and for kind 1
// a group of three notes in three directories whose last is the latest, by date in the text variant and by
// round in the commit variant.
func ValidateFailureSet(f FailureSetFile) error {
	if f.Version != 1 {
		return fmt.Errorf("failure set version %d, want 1", f.Version)
	}
	docs := map[string]FailureDoc{}
	for _, d := range f.Docs {
		if d.Path == "" || strings.TrimSpace(d.Content) == "" {
			return fmt.Errorf("document %q: a path and content are required", d.Path)
		}
		if _, dup := docs[d.Path]; dup {
			return fmt.Errorf("document %s appears twice", d.Path)
		}
		if d.Round < 0 || d.Round > 6 {
			return fmt.Errorf("document %s: round %d, want 0 to 6", d.Path, d.Round)
		}
		docs[d.Path] = d
	}
	ids := map[string]bool{}
	for _, q := range f.Questions {
		if q.ID == "" || strings.TrimSpace(q.Query) == "" || len(q.Answers) == 0 {
			return fmt.Errorf("question %q: an id, a query and an answer are required", q.ID)
		}
		if ids[q.ID] {
			return fmt.Errorf("question %s appears twice", q.ID)
		}
		ids[q.ID] = true
		for _, a := range q.Answers {
			if _, ok := docs[a]; !ok && !strings.HasPrefix(a, "squad/") && !strings.HasPrefix(a, "wikipedia/") && !strings.HasPrefix(a, "quality/") {
				return fmt.Errorf("question %s: answer %q is neither a document of this file nor of a dataset", q.ID, a)
			}
		}
		if q.Kind != "1" && q.Kind != "1x" {
			continue
		}
		n := map[string]int{"1": 3, "1x": 6}[q.Kind]
		if len(q.Group) != n || q.Latest != q.Group[n-1] || len(q.Answers) != 1 || q.Answers[0] != q.Latest {
			return fmt.Errorf("question %s: kind %s wants a group of %d whose last is the latest and the only answer", q.ID, q.Kind, n)
		}
		dirs := map[string]bool{}
		for _, p := range q.Group {
			d, ok := docs[p]
			if !ok {
				return fmt.Errorf("question %s: note %s is not a document of this file", q.ID, p)
			}
			dirs[p[:strings.LastIndex(p, "/")]] = true
			if d.Kind != q.Kind+"-"+q.Variant {
				return fmt.Errorf("question %s: note %s is kind %s, want %s-%s", q.ID, p, d.Kind, q.Kind, q.Variant)
			}
		}
		if len(dirs) != n {
			return fmt.Errorf("question %s: the %d notes are in %d directories, want %d", q.ID, n, len(dirs), n)
		}
		for k := 1; k < n; k++ {
			if !(docs[q.Group[k-1]].Date < docs[q.Group[k]].Date) {
				return fmt.Errorf("question %s: the dates do not increase at note %d", q.ID, k+1)
			}
		}
		switch q.Variant {
		case "commit":
			for k := 1; k < n; k++ {
				if !(docs[q.Group[k-1]].Round < docs[q.Group[k]].Round) {
					return fmt.Errorf("question %s: rounds do not increase at note %d, so the commit instant would not say which is latest", q.ID, k+1)
				}
			}
			for _, p := range q.Group {
				if strings.Contains(docs[p].Content, "Date:") {
					return fmt.Errorf("question %s: a commit-variant note carries a date line", q.ID)
				}
			}
		case "text":
			for _, p := range q.Group {
				if !strings.Contains(docs[p].Content, "Date: "+docs[p].Date) {
					return fmt.Errorf("question %s: a text-variant note does not carry its date", q.ID)
				}
			}
		default:
			return fmt.Errorf("question %s: variant %q", q.ID, q.Variant)
		}
	}
	return nil
}

type whereRetrievalFails struct{ six bool }

func (c whereRetrievalFails) Name() string {
	if c.six {
		return "where-retrieval-fails-latest-of-six"
	}
	return "where-retrieval-fails"
}

func (c whereRetrievalFails) load() (FailureSetFile, error) {
	if c.six {
		return LoadLatestOfSixSet()
	}
	return LoadFailureSet()
}

func (c whereRetrievalFails) Questions() ([]SetQuestion, error) {
	f, err := c.load()
	if err != nil {
		return nil, err
	}
	var out []SetQuestion
	for _, q := range f.Questions {
		out = append(out, SetQuestion{ID: q.ID, Source: "failure-" + q.Kind, Origin: "generated", Query: q.Query, Answers: q.Answers})
	}
	return out, nil
}

// Build writes the dataset-questions corpus without the removed documents, then the documents of the file
// by round. A writer that can Sync (the store's) is synced after each round and the next round waits for a
// new commit second; a writer that cannot gets the documents in one run.
func (c whereRetrievalFails) Build(_ context.Context, w CorpusWriter) error {
	f, err := c.load()
	if err != nil {
		return err
	}
	docs, err := QuestionSetDocs()
	if err != nil {
		return err
	}
	removed := map[string]bool{}
	for _, p := range f.Removed {
		removed[p] = true
	}
	for _, d := range docs {
		if !removed[d.Path] {
			if err := w.Write(d.Path, d.Content); err != nil {
				return err
			}
		}
	}
	syncer, _ := w.(interface{ Sync() bool })
	rounds := map[int][]FailureDoc{}
	for _, d := range f.Docs {
		rounds[d.Round] = append(rounds[d.Round], d)
	}
	var order []int
	for r := range rounds {
		order = append(order, r)
	}
	sort.Ints(order)
	for n, r := range order {
		if n > 0 && r > 0 && syncer != nil {
			// DERIVED: a commit's time has the resolution of a second; the next round is written after the
			// second has passed so that the rounds differ on the record.
			time.Sleep(1200 * time.Millisecond)
		}
		for _, d := range rounds[r] {
			if err := w.Write(d.Path, d.Content); err != nil {
				return err
			}
		}
		if syncer != nil && !syncer.Sync() {
			return fmt.Errorf("the write-ahead log did not drain after round %d", r)
		}
	}
	return nil
}
