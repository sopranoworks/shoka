package ui

import (
	"encoding/json"
	"fmt"

	"github.com/sopranoworks/shoka/pkg/authz"
	"github.com/sopranoworks/shoka/pkg/uiws"
)

// The Web UI keeps no scope grammar. A page that shows or edits a scope string asks the server
// what it says, and the server answers with pkg/authz, the one place that reads one.
const (
	// ScopeAnalyze answers: is this scope valid (and if not, why), what is its canonical form
	// and description, what are its grants, and which namespaces and projects does it name that
	// do not exist. The request carries either the scope text or the grants a page has edited.
	ScopeAnalyze MessageType = "SCOPE_ANALYZE"
	// ScopeComplete answers: what can follow the text typed so far in one grant.
	ScopeComplete MessageType = "SCOPE_COMPLETE"
)

// ScopeAnalyzeRequest is the SCOPE_ANALYZE payload.
type ScopeAnalyzeRequest struct {
	Scope  string            `json:"scope"`
	Grants []authz.GrantView `json:"grants,omitempty"`
}

// ScopeIssue is a name a scope refers to that does not exist (yet).
type ScopeIssue struct {
	Raw     string `json:"raw"`
	Message string `json:"message"`
}

// ScopeAnalysis is the SCOPE_ANALYZE response: authz.Analysis plus what does not exist.
type ScopeAnalysis struct {
	authz.Analysis
	Missing []ScopeIssue `json:"missing,omitempty"`
}

// ScopeCompleteRequest is the SCOPE_COMPLETE payload.
type ScopeCompleteRequest struct {
	Text   string `json:"text"`   // the whole scope field
	Cursor int    `json:"cursor"` // where the caret is in it
}

// ScopeCompletions is the SCOPE_COMPLETE response: the span of the text a chosen suggestion
// replaces, and the suggestions.
type ScopeCompletions struct {
	Start       int                `json:"start"`
	End         int                `json:"end"`
	Suggestions []authz.Suggestion `json:"suggestions"`
}

// visibleProjects is every project the connection may read, for existence and completion.
func (m *Manager) visibleProjects(client *uiws.Client) ([]authz.ProjectRef, error) {
	namespaces, err := m.storage.ListNamespaces()
	if err != nil {
		return nil, fmt.Errorf("list namespaces: %w", err)
	}
	var refs []authz.ProjectRef
	for _, ns := range namespaces {
		if !client.CanRead(ns) {
			continue
		}
		names, err := m.storage.ListProjects(ns)
		if err != nil {
			return nil, fmt.Errorf("list projects: %w", err)
		}
		for _, n := range names {
			refs = append(refs, authz.ProjectRef{Namespace: ns, Name: n})
		}
	}
	return refs, nil
}

func (m *Manager) handleScopeAnalyze(client *uiws.Client, payload json.RawMessage) {
	var p ScopeAnalyzeRequest
	if err := json.Unmarshal(payload, &p); err != nil {
		client.SendError("Invalid payload for SCOPE_ANALYZE")
		return
	}
	scope := p.Scope
	if len(p.Grants) > 0 {
		s, err := authz.FromViews(p.Grants)
		if err != nil {
			client.SendResponse(ScopeAnalyze, ScopeAnalysis{Analysis: authz.Analysis{Error: err.Error()}})
			return
		}
		scope = s
	}
	out := ScopeAnalysis{Analysis: authz.Analyze(scope)}
	if out.Valid && len(out.Targets) > 0 {
		refs, err := m.visibleProjects(client)
		if err != nil {
			client.SendError(err.Error())
			return
		}
		nsSet := map[string]bool{}
		projSet := map[string]bool{}
		for _, r := range refs {
			nsSet[r.Namespace] = true
			projSet[r.Namespace+"/"+r.Name] = true
		}
		for _, t := range out.Targets {
			switch {
			case !nsSet[t.Namespace]:
				out.Missing = append(out.Missing, ScopeIssue{Raw: t.Raw, Message: fmt.Sprintf("namespace '%s' not found", t.Namespace)})
			case t.Project != "" && !projSet[t.Namespace+"/"+t.Project]:
				out.Missing = append(out.Missing, ScopeIssue{Raw: t.Raw, Message: fmt.Sprintf("project '%s' not found in '%s'", t.Project, t.Namespace)})
			}
		}
	}
	client.SendResponse(ScopeAnalyze, out)
}

func (m *Manager) handleScopeComplete(client *uiws.Client, payload json.RawMessage) {
	var p ScopeCompleteRequest
	if err := json.Unmarshal(payload, &p); err != nil {
		client.SendError("Invalid payload for SCOPE_COMPLETE")
		return
	}
	refs, err := m.visibleProjects(client)
	if err != nil {
		client.SendError(err.Error())
		return
	}
	start, end, s := authz.CompleteAt(p.Text, p.Cursor, refs)
	if s == nil {
		s = []authz.Suggestion{}
	}
	client.SendResponse(ScopeComplete, ScopeCompletions{Start: start, End: end, Suggestions: s})
}
