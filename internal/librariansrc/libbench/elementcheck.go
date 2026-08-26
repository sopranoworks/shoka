package libbench

// The element-ambiguity check: run every rubric element's OWN predicate over every
// document of the corpus it grades, and report which documents satisfy it.
//
// # The rule
//
// An element is satisfied by its subject and by nothing else in the corpus it grades.
//
//   - One satisfying document is correct.
//   - Zero means the element cannot be satisfied by anything the corpus holds — a defect
//     of its own, and one nothing else would notice, because an element nothing can
//     satisfy simply never passes and looks like a hard question.
//   - More than one is the ambiguity: the element can pass on an answer that drew on the
//     other document and never touched the one the element is about. That is not a
//     weaker test. It is a test of something nobody chose.
//
// # Why it runs the element's own predicate
//
// Because a re-implementation of the test would be a second declaration of what the
// element asks, free to drift from the first, and the drift would be invisible in
// exactly the direction that matters: the check would go on reporting "one document"
// about a question the rubric had stopped asking. The elements are values with their
// predicates attached (rubric.go) and this file calls those values. There is one
// predicate per element and both callers run it.
//
// # Why it builds the corpus rather than reading the source
//
// The rubric grades an answer written from documents the librarian was served out of
// the store. So the check reads them out of the store too, written by the writer a
// trial writes with, under the same fixed commit clock — not out of the map literal
// they were declared in. A generated haystack is not in a map literal at all, and a
// case whose Build depends on what the store does with a path (both temporal cases do)
// would be checked against something the trial never sees.

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// ElementFinding is one element's result: the paths of the documents whose text
// satisfies its predicate, in path order.
type ElementFinding struct {
	Case    string
	Element string
	Subject string
	Absent  bool
	Satisfy []string
	Docs    int
}

// Ambiguous reports whether more than one document satisfies the element.
func (f ElementFinding) Ambiguous() bool { return len(f.Satisfy) > 1 }

// Unsatisfiable reports whether nothing in the corpus satisfies the element.
func (f ElementFinding) Unsatisfiable() bool { return len(f.Satisfy) == 0 }

// OnSubject reports whether the single satisfying document is the one the element
// declares as its subject.
func (f ElementFinding) OnSubject() bool {
	return len(f.Satisfy) == 1 && f.Satisfy[0] == f.Subject
}

// String is the row a report quotes.
func (f ElementFinding) String() string {
	verdict := "OK"
	switch {
	case f.Unsatisfiable():
		verdict = "NOTHING SATISFIES IT"
	case f.Ambiguous():
		verdict = fmt.Sprintf("AMBIGUOUS (%d documents)", len(f.Satisfy))
	case !f.OnSubject():
		verdict = "WRONG SUBJECT (declared " + f.Subject + ")"
	}
	neg := ""
	if f.Absent {
		neg = " [absent]"
	}
	return fmt.Sprintf("%-22s %-22s%s  %s  <- %s", f.Case, f.Element, neg, verdict, strings.Join(f.Satisfy, ", "))
}

// CorpusDoc is one document as the store holds it.
type CorpusDoc struct {
	Path string
	Text string
}

// BuildCorpusDocs builds the case's corpus with the writer a trial uses and reads every
// document back out of the store.
func BuildCorpusDocs(ctx context.Context, c Case) ([]CorpusDoc, TrialCorpus, error) {
	env, _, err := buildCorpusStore(ctx, c)
	if err != nil {
		return nil, TrialCorpus{}, err
	}
	defer env.close()

	paths, err := listAllPaths(env, "")
	if err != nil {
		return nil, TrialCorpus{}, err
	}
	sort.Strings(paths)
	docs := make([]CorpusDoc, 0, len(paths))
	for _, p := range paths {
		text, rErr := env.s.ReadFile(benchNS, benchProject, p)
		if rErr != nil {
			return nil, TrialCorpus{}, fmt.Errorf("read %s: %w", p, rErr)
		}
		docs = append(docs, CorpusDoc{Path: p, Text: text})
	}
	return docs, env.manifest, nil
}

// listAllPaths walks the project's directories. ListFiles is per-directory and marks a
// directory with a trailing slash; nothing else in the tree needs a recursive lister,
// so it is here rather than in storage.
func listAllPaths(env *trialEnv, dir string) ([]string, error) {
	names, _, err := env.s.ListFiles(benchNS, benchProject, dir)
	if err != nil {
		return nil, fmt.Errorf("list %q: %w", dir, err)
	}
	var out []string
	for _, n := range names {
		full := n
		if dir != "" {
			full = strings.TrimSuffix(dir, "/") + "/" + n
		}
		if strings.HasSuffix(n, "/") {
			sub, sErr := listAllPaths(env, strings.TrimSuffix(full, "/"))
			if sErr != nil {
				return nil, sErr
			}
			out = append(out, sub...)
			continue
		}
		out = append(out, full)
	}
	return out, nil
}

// CheckElements builds the case's corpus and runs each of its SUBJECT elements over
// every document. Form elements are left alone: no document is their subject and a
// corpus cannot answer for them.
func CheckElements(ctx context.Context, c Case) ([]ElementFinding, TrialCorpus, error) {
	r, ok := c.(Rubricked)
	if !ok {
		return nil, TrialCorpus{}, fmt.Errorf("case %q declares no rubric: its elements cannot be checked against its corpus", c.Name())
	}
	docs, manifest, err := BuildCorpusDocs(ctx, c)
	if err != nil {
		return nil, TrialCorpus{}, err
	}
	return CheckElementsOn(c.Name(), r.Rubric(), docs), manifest, nil
}

// CheckElementsOn is CheckElements over a corpus already in hand, so a caller that has
// built one can check several rubrics against it without rebuilding it each time.
func CheckElementsOn(caseName string, rub Rubric, docs []CorpusDoc) []ElementFinding {
	norm := make([]string, len(docs))
	for i, d := range docs {
		norm[i] = rub.Norm(d.Text)
	}
	var out []ElementFinding
	for _, e := range rub.Elements {
		if e.Subject == "" {
			continue
		}
		f := ElementFinding{Case: caseName, Element: e.Name, Subject: e.Subject, Absent: e.Absent, Docs: len(docs)}
		for i, d := range docs {
			text := norm[i]
			if e.Raw {
				text = d.Text
			}
			if e.Present(text) {
				f.Satisfy = append(f.Satisfy, d.Path)
			}
		}
		out = append(out, f)
	}
	return out
}
