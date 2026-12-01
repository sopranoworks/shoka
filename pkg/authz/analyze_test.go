package authz

import (
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

func TestAnalyze(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnalyze")()
	a := Analyze("*:rw")
	if !a.Valid || a.Canonical != "*:rw" || len(a.Targets) != 0 || len(a.Grants) != 1 || a.Grants[0].Target != "*" || a.Grants[0].Level != "rw" {
		t.Fatalf("*:rw: %+v", a)
	}
	a = Analyze("git/*:rw, ns:proj:r, namespace:other")
	if !a.Valid || len(a.Targets) != 2 || a.Targets[0].Namespace != "ns" || a.Targets[0].Project != "proj" {
		t.Fatalf("targets: %+v", a)
	}
	if a.Description != "git/all: read-write, ns/proj: read-only, other: read-write" {
		t.Fatalf("description %q", a.Description)
	}
	a = Analyze(":rw")
	if a.Valid || !strings.Contains(a.Error, `":rw"`) || a.Canonical != "" {
		t.Fatalf(":rw: %+v", a)
	}
	if len(a.Levels) != 3 {
		t.Fatalf("an invalid scope still carries the levels a page offers: %+v", a.Levels)
	}
	if got := Analyze("").Description; got != "all namespaces: admin (super-user)" {
		t.Fatalf("empty: %q", got)
	}
}

func TestFromViews(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestFromViews")()
	s, err := FromViews([]GrantView{{Target: "a", Level: "r"}, {Target: "a", Level: "rw"}, {Target: "*", Level: "admin"}, {Target: "b", Project: "p", Level: "r"}})
	if err != nil || s != "namespace:a:rw,*:admin,namespace:b/p:r" {
		t.Fatalf("%q %v", s, err)
	}
	if _, err := FromViews(nil); err == nil {
		t.Fatal("no grants must not become wildcard admin")
	}
	if _, err := FromViews([]GrantView{{Target: "", Level: "rw"}}); err == nil {
		t.Fatal("a grant with no target is not a scope")
	}
}

func TestCompleteAt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCompleteAt")()
	ps := []ProjectRef{{"demo", "docs"}, {"demo", "api"}, {"docs", "x"}}
	cases := []struct {
		text   string
		cursor int
		want   []string // replacements
		start  int
	}{
		{"d", 1, []string{"demo:", "docs:"}, 0},
		{"demo:", 5, []string{"demo:api:", "demo:docs:"}, 0},
		{"demo:docs:", 10, []string{"demo:docs:r", "demo:docs:rw", "demo:docs:admin"}, 0},
		{"demo:docs:r", 11, []string{"demo:docs:rw"}, 0},
		{"*", 1, nil, 0},
		{"*:rw", 4, nil, 0},
		{"x:rw,d", 6, []string{"demo:", "docs:"}, 5},
	}
	for _, c := range cases {
		start, _, got := CompleteAt(c.text, c.cursor, ps)
		var repl []string
		for _, s := range got {
			repl = append(repl, s.Replacement)
		}
		if strings.Join(repl, "|") != strings.Join(c.want, "|") || start != c.start {
			t.Errorf("%q@%d: start %d %v, want %d %v", c.text, c.cursor, start, repl, c.start, c.want)
		}
	}
}
