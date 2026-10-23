package agenttrial

// The tasks (directive 2026-10-23-what-the-agent-wants, section 2).
//
// A task is what the client agent must find out, with the documents that answer it NAMED BEFORE
// the run. Three kinds, never merged in a table:
//
//	operator   questions over shoka/maintenance and rohrpost/rohrpost-dev (testdata/operator-tasks.json),
//	           written by the agent running the directive after reading the documents it names
//	where-retrieval-fails, dataset-questions
//	           the saved questions of those two sets, answering documents known; a fixed rule picks them
//
// A task prompt says what to find out. It does not say which tool to use, and nothing here edits it
// to make a tool chosen.

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
)

//go:embed testdata/operator-tasks.json
var operatorTasksJSON []byte

// Task is one thing the agent is asked to do.
type Task struct {
	ID        string `json:"id"`
	Set       string `json:"set,omitempty"`
	Namespace string `json:"namespace"`
	Project   string `json:"project"`
	Prompt    string `json:"prompt"`
	// Needed are the documents whose subject is the question: reaching one of them is reaching what
	// the task needs (a directive and its report state the same fact).
	Needed []string `json:"needed"`
	// Bearing are Needed plus every other document holding the task's markers, scanned before the run.
	Bearing []string `json:"bearing"`
	Markers []string `json:"markers,omitempty"`
}

// OperatorSet is the name of the operator-corpora set.
const OperatorSet = "operator"

type operatorFile struct {
	About string `json:"about"`
	Tasks []Task `json:"tasks"`
}

// OperatorTasks returns the operator-corpora tasks.
func OperatorTasks() ([]Task, error) {
	var f operatorFile
	if err := json.Unmarshal(operatorTasksJSON, &f); err != nil {
		return nil, fmt.Errorf("operator-tasks.json: %w", err)
	}
	if len(f.Tasks) == 0 {
		return nil, fmt.Errorf("operator-tasks.json holds no task")
	}
	for i := range f.Tasks {
		t := &f.Tasks[i]
		t.Set = OperatorSet
		if t.ID == "" || t.Prompt == "" || len(t.Needed) == 0 {
			return nil, fmt.Errorf("operator task %d (%q) lacks an id, a prompt or needed documents", i, t.ID)
		}
		if len(t.Bearing) == 0 {
			t.Bearing = t.Needed
		}
	}
	return f.Tasks, nil
}

// Framed is the task as the agent reads it: where to look, and what to find out. The namespace and the
// project are given as the two separate values the tools take. The first full run framed them as
// "ns/project", and the agent passed that whole string as project_name in 91 calls the tools refused
// (13 of them to ask_the_librarian): a framing of mine, not the agent's task.
func (t Task) Framed() string {
	return fmt.Sprintf("Namespace: %s\nProject: %s\n\nTask: %s", t.Namespace, t.Project, t.Prompt)
}

// SelectSet picks the tasks of a saved set by a fixed rule, stated so that nothing is chosen by
// looking at a result: for each distinct Source, the first `perSource` questions in file order. The where-retrieval-fails set's Source is "failure-<kind>", so this is
// the first question of each of its kinds.
func SelectSet(set string, qs []libbench.SetQuestion, perSource int, ns, project string) []Task {
	taken := map[string]int{}
	var out []Task
	for _, q := range qs {
		if taken[q.Source] >= perSource {
			continue
		}
		taken[q.Source]++
		out = append(out, Task{
			ID: set + "/" + q.ID, Set: set, Namespace: ns, Project: project,
			Prompt:  strings.TrimSpace(q.Query),
			Needed:  q.Answers,
			Bearing: q.Answers,
		})
	}
	return out
}

// NormPath is a document path as a result names it and a task names it: slashes, no leading "./" or "/".
func NormPath(p string) string {
	p = strings.TrimSpace(p)
	for strings.HasPrefix(p, "./") {
		p = p[2:]
	}
	return strings.TrimLeft(p, "/")
}
