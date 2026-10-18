package libbench

// The material where retrieval has a reason to fail (directive 2026-10-18-where-retrieval-fails, 3),
// saved so that the bench reads it again: testdata/where-retrieval-fails.json holds the questions and the
// documents that were made for them. The rest of its corpus is the dataset-questions corpus
// (QuestionSetDocs) without the documents the file names as removed - the English originals of the
// articles that were translated into Japanese for kind 4b.
//
// Documents carry a commit round. Round 0 is written with the dataset's documents; rounds 1 to 3 are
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
	var f FailureSetFile
	if err := json.Unmarshal(failureSetFileBytes, &f); err != nil {
		return f, fmt.Errorf("where-retrieval-fails.json: %w", err)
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
		if d.Round < 0 || d.Round > 3 {
			return fmt.Errorf("document %s: round %d, want 0 to 3", d.Path, d.Round)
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
		if q.Kind != "1" {
			continue
		}
		if len(q.Group) != 3 || q.Latest != q.Group[2] || len(q.Answers) != 1 || q.Answers[0] != q.Latest {
			return fmt.Errorf("question %s: kind 1 wants a group of three whose last is the latest and the only answer", q.ID)
		}
		dirs := map[string]bool{}
		for _, p := range q.Group {
			d, ok := docs[p]
			if !ok {
				return fmt.Errorf("question %s: note %s is not a document of this file", q.ID, p)
			}
			dirs[p[:strings.LastIndex(p, "/")]] = true
			if d.Kind != "1-"+q.Variant {
				return fmt.Errorf("question %s: note %s is kind %s, want 1-%s", q.ID, p, d.Kind, q.Variant)
			}
		}
		if len(dirs) != 3 {
			return fmt.Errorf("question %s: the three notes are in %d directories, want 3", q.ID, len(dirs))
		}
		dates := []string{docs[q.Group[0]].Date, docs[q.Group[1]].Date, docs[q.Group[2]].Date}
		if !(dates[0] < dates[1] && dates[1] < dates[2]) {
			return fmt.Errorf("question %s: the dates %v do not increase", q.ID, dates)
		}
		switch q.Variant {
		case "commit":
			if r := []int{docs[q.Group[0]].Round, docs[q.Group[1]].Round, docs[q.Group[2]].Round}; !(r[0] < r[1] && r[1] < r[2]) {
				return fmt.Errorf("question %s: rounds %v do not increase, so the commit instant would not say which is latest", q.ID, r)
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

type whereRetrievalFails struct{}

func (whereRetrievalFails) Name() string { return "where-retrieval-fails" }

func (whereRetrievalFails) Questions() ([]SetQuestion, error) {
	f, err := LoadFailureSet()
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
func (whereRetrievalFails) Build(_ context.Context, w CorpusWriter) error {
	f, err := LoadFailureSet()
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
