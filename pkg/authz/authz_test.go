package authz

import (
	"errors"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"strings"
	"testing"
)

func TestParseScope_SuperUserZeroValue(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestParseScope_SuperUserZeroValue")()
	for _, s := range []string{"", "  ", "*"} {
		g := mustParse(t, s)
		if len(g) != 1 || !g[0].Wildcard || g[0].Level != LevelAdmin {
			t.Fatalf("scope %q must parse to super-user (wildcard admin), got %+v", s, g)
		}
	}
}

func TestParseScope_Forms(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestParseScope_Forms")()
	cases := []struct {
		in   string
		want Grant
	}{
		{"namespace:foo:r", Grant{Namespace: "foo", Level: LevelRead}},
		{"namespace:foo:rw", Grant{Namespace: "foo", Level: LevelWrite}},
		{"namespace:foo:admin", Grant{Namespace: "foo", Level: LevelAdmin}},
		{"namespace:foo/proj:rw", Grant{Namespace: "foo", Project: "proj", Level: LevelWrite}},
		{"namespace:foo", Grant{Namespace: "foo", Level: LevelWrite}}, // legacy level-less ⇒ rw
		{"*:r", Grant{Wildcard: true, Level: LevelRead}},
		{"*:admin", Grant{Wildcard: true, Level: LevelAdmin}},
	}
	for _, c := range cases {
		g := mustParse(t, c.in)
		if len(g) == 1 {
			g[0].Written = false // how the level was written is not what these cases pin
		}
		if len(g) != 1 || g[0] != c.want {
			t.Fatalf("mustParse(t, %q) = %+v, want %+v", c.in, g, c.want)
		}
	}
}

func TestParseScope_DuplicateMostPermissive(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestParseScope_DuplicateMostPermissive")()
	// Two grants for the same target: the effective level is the strongest (max).
	g := mustParse(t, "namespace:foo:r, namespace:foo:admin")
	if EffectiveLevel(g, "foo", "p") != LevelAdmin {
		t.Fatalf("duplicate same-target must resolve most-permissive (admin), got %v",
			EffectiveLevel(g, "foo", "p"))
	}
}

func TestAuthorize_SuperUserPassesAll(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAuthorize_SuperUserPassesAll")()
	for _, s := range []string{"*", ""} {
		for _, req := range []Level{LevelRead, LevelWrite, LevelAdmin} {
			if err := Authorize(s, "anything", "any", req); err != nil {
				t.Fatalf("super-user %q must pass %v, got %v", s, req, err)
			}
			// Global op too.
			if err := Authorize(s, "", "", req); err != nil {
				t.Fatalf("super-user %q must pass global %v, got %v", s, req, err)
			}
		}
	}
}

func TestAuthorize_LevelOrdering(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAuthorize_LevelOrdering")()
	scope := "namespace:foo:rw"
	if err := Authorize(scope, "foo", "p", LevelRead); err != nil {
		t.Fatalf("rw should satisfy read: %v", err)
	}
	if err := Authorize(scope, "foo", "p", LevelWrite); err != nil {
		t.Fatalf("rw should satisfy write: %v", err)
	}
	if err := Authorize(scope, "foo", "p", LevelAdmin); err == nil {
		t.Fatal("rw must NOT satisfy admin")
	}
}

func TestAuthorize_NamespaceIsolation(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAuthorize_NamespaceIsolation")()
	scope := "namespace:foo:r"
	if err := Authorize(scope, "foo", "p", LevelRead); err != nil {
		t.Fatalf("read foo should pass: %v", err)
	}
	if err := Authorize(scope, "foo", "p", LevelWrite); err == nil {
		t.Fatal("read-only foo must be denied write")
	}
	if err := Authorize(scope, "bar", "p", LevelRead); err == nil {
		t.Fatal("foo-only must be denied any access to bar")
	}
}

func TestAuthorize_GlobalReadSatisfiedByAnyPositiveLevel(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAuthorize_GlobalReadSatisfiedByAnyPositiveLevel")()
	// A namespace-scoped reader can perform a global READ (max level anywhere ≥ read)
	// but not a global ADMIN op.
	scope := "namespace:foo:r"
	if err := Authorize(scope, "", "", LevelRead); err != nil {
		t.Fatalf("namespace reader should pass a global read, got %v", err)
	}
	if err := Authorize(scope, "", "", LevelAdmin); err == nil {
		t.Fatal("namespace reader must be denied a global admin op")
	}
}

func TestAuthorize_ProjectScope(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAuthorize_ProjectScope")()
	scope := "namespace:foo/alpha:rw"
	if err := Authorize(scope, "foo", "alpha", LevelWrite); err != nil {
		t.Fatalf("foo/alpha rw should pass foo/alpha write: %v", err)
	}
	if err := Authorize(scope, "foo", "beta", LevelRead); err == nil {
		t.Fatal("foo/alpha grant must not reach foo/beta")
	}
}

func TestParseScope_ZonePrefix(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestParseScope_ZonePrefix")()
	cases := []struct {
		in   string
		want Grant
	}{
		{"git/namespace:foo:rw", Grant{Zone: "git", Namespace: "foo", Level: LevelWrite}},
		{"git/namespace:foo/proj:admin", Grant{Zone: "git", Namespace: "foo", Project: "proj", Level: LevelAdmin}},
		{"custom/namespace:bar:r", Grant{Zone: "custom", Namespace: "bar", Level: LevelRead}},
		{"git/*:admin", Grant{Zone: "git", Wildcard: true, Level: LevelAdmin}},
		{"git/*", Grant{Zone: "git", Wildcard: true, Level: LevelAdmin}},
		// Prefix-less ns:proj:level format (GitYard generates these)
		{"test:prtest:rw", Grant{Namespace: "test", Project: "prtest", Level: LevelWrite}},
		{"test:prtest:r", Grant{Namespace: "test", Project: "prtest", Level: LevelRead}},
		{"test:prtest:admin", Grant{Namespace: "test", Project: "prtest", Level: LevelAdmin}},
		{"foo:rw", Grant{Namespace: "foo", Level: LevelWrite}},
		// Zoned prefix-less format
		{"git/test:prtest:rw", Grant{Zone: "git", Namespace: "test", Project: "prtest", Level: LevelWrite}},
	}
	for _, c := range cases {
		g := mustParse(t, c.in)
		if len(g) == 1 {
			g[0].Written = false // how the level was written is not what these cases pin
		}
		if len(g) != 1 || g[0] != c.want {
			t.Fatalf("mustParse(t, %q) = %+v, want %+v", c.in, g, c.want)
		}
	}
}

func TestParseScope_MixedZones(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestParseScope_MixedZones")()
	g := mustParse(t, "namespace:foo:rw,git/namespace:foo:rw,custom/namespace:bar:r")
	if len(g) != 3 {
		t.Fatalf("expected 3 grants, got %d: %+v", len(g), g)
	}
	if g[0].Zone != "" || g[0].Namespace != "foo" {
		t.Fatalf("grant 0: want unzoned foo, got %+v", g[0])
	}
	if g[1].Zone != "git" || g[1].Namespace != "foo" {
		t.Fatalf("grant 1: want zone=git foo, got %+v", g[1])
	}
	if g[2].Zone != "custom" || g[2].Namespace != "bar" {
		t.Fatalf("grant 2: want zone=custom bar, got %+v", g[2])
	}
}

func TestAuthorize_ZonedScopesIgnored(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAuthorize_ZonedScopesIgnored")()
	// A zoned scope grants nothing from Shoka's perspective.
	if err := Authorize("git/namespace:foo:admin", "foo", "p", LevelRead); err == nil {
		t.Fatal("zoned scope must not satisfy Shoka authorization")
	}
	// A zoned wildcard is also ignored.
	if err := Authorize("git/*:admin", "foo", "p", LevelRead); err == nil {
		t.Fatal("zoned wildcard must not satisfy Shoka authorization")
	}
	// Mixed: unzoned grants still work alongside zoned ones.
	if err := Authorize("git/namespace:foo:admin,namespace:foo:r", "foo", "p", LevelRead); err != nil {
		t.Fatalf("unzoned grant in mixed scope should satisfy read: %v", err)
	}
}

func TestParseScope_ExistingProjectSlashUnchanged(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestParseScope_ExistingProjectSlashUnchanged")()
	// The "/" in namespace:foo/proj:rw must NOT be treated as a zone separator.
	g := mustParse(t, "namespace:foo/proj:rw")
	if len(g) != 1 {
		t.Fatalf("expected 1 grant, got %d", len(g))
	}
	if g[0].Zone != "" || g[0].Namespace != "foo" || g[0].Project != "proj" || g[0].Level != LevelWrite {
		t.Fatalf("existing project-scoped grant broken: %+v", g[0])
	}
}

func mustParse(t *testing.T, scope string) []Grant {
	t.Helper()
	g, err := Parse(scope)
	if err != nil {
		t.Fatalf("Parse(%q): %v", scope, err)
	}
	return g
}

// The scope the operator entered on 2026-12-01 (directives/2026-12-01-shoka-cli-global-https.md):
// "*:rw" is all projects, read-write, not admin; ":rw" is not in the grammar and is refused with
// the grant named, never reinterpreted as a grant of nothing.
func TestParse_TheOperatorsScope(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestParse_TheOperatorsScope")()
	g := mustParse(t, "*:rw")
	if len(g) != 1 || !g[0].Wildcard || g[0].Level != LevelWrite {
		t.Fatalf("*:rw = %+v, want wildcard read-write", g)
	}
	if err := Authorize("*:rw", "", "", LevelRead); err != nil {
		t.Fatalf("*:rw must list projects: %v", err)
	}
	if err := Authorize("*:rw", "ns", "p", LevelWrite); err != nil {
		t.Fatalf("*:rw must write: %v", err)
	}
	if err := Authorize("*:rw", "ns", "p", LevelAdmin); err == nil {
		t.Fatal("*:rw must not be admin")
	}
	_, err := Parse(":rw")
	var se *ScopeError
	if !errors.As(err, &se) || se.Grant != ":rw" {
		t.Fatalf("Parse(\":rw\") = %v, want a ScopeError naming the grant", err)
	}
	if err := Authorize(":rw", "", "", LevelRead); err == nil || !strings.Contains(err.Error(), `":rw"`) || !strings.Contains(err.Error(), "read") {
		t.Fatalf("a refused call must name the scope and what it needed: %v", err)
	}
}

func TestParse_RefusesWhatIsNotInTheGrammar(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestParse_RefusesWhatIsNotInTheGrammar")()
	for _, bad := range []string{":rw", ":r", ":admin", "ns:proj", "namespace:", "namespace:/p:rw", "namespace:ns/:rw", "ns/proj", "*:x", "namespace:a:b:rw", ",", "/x:rw", "a b:rw"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("Parse(%q) accepted", bad)
		}
	}
	for _, good := range []string{"", "*", "*:admin", "*:rw", "*:r", "git/*:rw", "none", "namespace:ns", "namespace:ns:rw", "namespace:ns/p:r", "ns:p:rw", "ns:rw", "git/ns:p:r", "a:rw,b:p:r"} {
		if _, err := Parse(good); err != nil {
			t.Errorf("Parse(%q): %v", good, err)
		}
	}
}
