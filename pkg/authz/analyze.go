package authz

import (
	"sort"
	"strings"
)

// What a page needs to know about a scope string it is showing or editing, answered by the one
// grammar (Parse) so that the page keeps no grammar of its own. The Web UI asks the server
// (/ws/ui SCOPE_ANALYZE, SCOPE_COMPLETE) and the server answers with these.

// GrantView is one grant in the form a page edits: the target ("*" or a namespace), the project
// it is narrowed to, and the level as it is written.
type GrantView struct {
	Zone    string `json:"zone,omitempty"`
	Target  string `json:"target"` // "*" or the namespace
	Project string `json:"project,omitempty"`
	Level   string `json:"level"` // admin | rw | r | "" for none
	None    bool   `json:"none,omitempty"`
}

// NamedTarget is a namespace (and project) a grant names, with the grant's text, for the "does
// not exist yet" check. Wildcard and none grants name nothing.
type NamedTarget struct {
	Raw       string `json:"raw"`
	Namespace string `json:"namespace"`
	Project   string `json:"project,omitempty"`
}

// LevelChoice is a level a page may offer: the word as it is written in a scope, and its label.
type LevelChoice struct {
	Value     string `json:"value"`
	Label     string `json:"label"`
	Default   bool   `json:"default,omitempty"`   // what a newly added grant starts at
	Strongest bool   `json:"strongest,omitempty"` // what a wildcard grant starts at
}

// Levels are the levels of the grammar, weakest first, for a page's choice of level.
func Levels() []LevelChoice {
	return []LevelChoice{{Value: "r", Label: "read-only"}, {Value: "rw", Label: "read-write", Default: true}, {Value: "admin", Label: "admin", Strongest: true}}
}

// Analysis is everything a page asks of a scope string.
type Analysis struct {
	Levels      []LevelChoice `json:"levels"`
	Valid       bool          `json:"valid"`
	Error       string        `json:"error,omitempty"`       // Parse's error, when not valid
	Canonical   string        `json:"canonical,omitempty"`   // the scope in canonical written form
	Description string        `json:"description,omitempty"` // for a list: "all namespaces: admin (super-user)"
	Grants      []GrantView   `json:"grants,omitempty"`
	Targets     []NamedTarget `json:"targets,omitempty"`
}

// Analyze answers a page's questions about a scope string.
func Analyze(scope string) Analysis {
	grants, err := Parse(scope)
	if err != nil {
		return Analysis{Levels: Levels(), Error: err.Error()}
	}
	a := Analysis{Levels: Levels(), Valid: true, Canonical: Format(grants), Description: describe(grants)}
	for _, g := range grants {
		v := GrantView{Zone: g.Zone, None: g.None, Level: levelWord(g.Level)}
		switch {
		case g.None:
			v.Target = NoAccessScope
		case g.Wildcard:
			v.Target = "*"
		default:
			v.Target, v.Project = g.Namespace, g.Project
			a.Targets = append(a.Targets, NamedTarget{Raw: g.rawText(), Namespace: g.Namespace, Project: g.Project})
		}
		a.Grants = append(a.Grants, v)
	}
	return a
}

// rawText is the grant as it was written closely enough to show beside an issue: the canonical
// form, which keeps the zone and the level the operator wrote.
func (g Grant) rawText() string { return g.String() }

// FromViews builds the scope string a page's edited grants stand for. A target that is not a
// valid name, or a level that is not one, is the same error Parse gives for the text it would
// have been written as. One grant per target keeps the most permissive level (the grammar's own
// rule for duplicates).
func FromViews(views []GrantView) (string, error) {
	rank := map[string]int{"r": 1, "rw": 2, "admin": 3}
	type key struct{ zone, target, project string }
	best := map[key]string{}
	var order []key
	for _, v := range views {
		k := key{v.Zone, v.Target, v.Project}
		cur, seen := best[k]
		if !seen {
			order = append(order, k)
		}
		if !seen || rank[v.Level] > rank[cur] {
			best[k] = v.Level
		}
	}
	parts := make([]string, 0, len(order))
	for _, k := range order {
		var part string
		prefix := ""
		if k.zone != "" {
			prefix = k.zone + "/"
		}
		if k.target == "*" {
			part = prefix + "*:" + best[k]
		} else {
			part = prefix + "namespace:" + k.target
			if k.project != "" {
				part += "/" + k.project
			}
			part += ":" + best[k]
		}
		parts = append(parts, part)
	}
	scope := strings.Join(parts, ",")
	if len(parts) == 0 {
		// The empty scope is wildcard admin in the grammar; a page that has removed every grant
		// has not asked for that.
		return "", &ScopeError{Scope: "", Grant: "", Reason: "names no grant (an empty scope is wildcard admin; write none to grant nothing)"}
	}
	if err := Validate(scope); err != nil {
		return "", err
	}
	return scope, nil
}

func describe(grants []Grant) string {
	if len(grants) == 1 && grants[0].Wildcard && grants[0].Level == LevelAdmin && grants[0].Zone == "" {
		return "all namespaces: admin (super-user)"
	}
	label := map[Level]string{LevelRead: "read-only", LevelWrite: "read-write", LevelAdmin: "admin", LevelNone: "no access"}
	parts := make([]string, 0, len(grants))
	for _, g := range grants {
		name := g.Namespace
		if g.Project != "" {
			name += "/" + g.Project
		}
		switch {
		case g.None:
			name = "none"
		case g.Wildcard:
			name = "all"
		}
		if g.Zone != "" {
			name = g.Zone + "/" + name
		}
		parts = append(parts, name+": "+label[g.Level])
	}
	return strings.Join(parts, ", ")
}

// ProjectRef is a project that exists, for completion.
type ProjectRef struct{ Namespace, Name string }

// Suggestion is one completion of the grant being typed.
type Suggestion struct {
	Label       string `json:"label"`
	Replacement string `json:"replacement"`
	Detail      string `json:"detail,omitempty"`
}

// CompleteAt cuts the grant the cursor is in out of the whole text (grants are comma-separated)
// and completes it: the span [start, end) of text that a chosen suggestion replaces, and the
// suggestions. The page holds no separator of its own.
func CompleteAt(text string, cursor int, projects []ProjectRef) (start, end int, suggestions []Suggestion) {
	if cursor < 0 {
		cursor = 0
	}
	if cursor > len(text) {
		cursor = len(text)
	}
	start = strings.LastIndex(text[:cursor], ",") + 1
	end = len(text)
	if i := strings.Index(text[cursor:], ","); i >= 0 {
		end = cursor + i
	}
	return start, end, Complete(text[start:end], projects)
}

// Complete offers what can follow the text typed so far in ONE grant (the page cuts the scope at
// its commas): a zone prefix, a namespace, a project, a level. The shorthand grammar's own
// shape decides what comes next, which is why this is here and not in the page.
func Complete(text string, projects []ProjectRef) []Suggestion {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || trimmed == "*" {
		return nil
	}
	zone, body := "", trimmed
	if strings.HasPrefix(body, "git/") {
		zone, body = "git/", body[4:]
	}
	parts := strings.Split(body, ":")
	nsSet := map[string]bool{}
	for _, p := range projects {
		nsSet[p.Namespace] = true
	}
	namespaces := make([]string, 0, len(nsSet))
	for ns := range nsSet {
		namespaces = append(namespaces, ns)
	}
	sort.Strings(namespaces)

	switch len(parts) {
	case 1:
		typed := strings.ToLower(parts[0])
		var out []Suggestion
		if zone == "" && strings.HasPrefix("git/", typed) {
			out = append(out, Suggestion{Label: "git/", Replacement: "git/", Detail: "zone prefix"})
		}
		for _, ns := range namespaces {
			if strings.HasPrefix(strings.ToLower(ns), typed) {
				out = append(out, Suggestion{Label: zone + ns, Replacement: zone + ns + ":", Detail: "namespace"})
			}
		}
		return out
	case 2:
		ns, typed := parts[0], strings.ToLower(parts[1])
		seen := map[string]bool{}
		var names []string
		for _, p := range projects {
			if p.Namespace == ns && !seen[p.Name] {
				seen[p.Name] = true
				names = append(names, p.Name)
			}
		}
		sort.Strings(names)
		var out []Suggestion
		for _, p := range names {
			if typed == "" || strings.HasPrefix(strings.ToLower(p), typed) {
				out = append(out, Suggestion{Label: p, Replacement: zone + ns + ":" + p + ":", Detail: "project"})
			}
		}
		return out
	case 3:
		ns, proj, typed := parts[0], parts[1], strings.ToLower(parts[2])
		var out []Suggestion
		for _, l := range []string{"r", "rw", "admin"} {
			if strings.HasPrefix(l, typed) && l != typed {
				detail := map[string]string{"r": "read-only", "rw": "read-write", "admin": "admin"}[l]
				out = append(out, Suggestion{Label: l, Replacement: zone + ns + ":" + proj + ":" + l, Detail: detail})
			}
		}
		return out
	}
	return nil
}
