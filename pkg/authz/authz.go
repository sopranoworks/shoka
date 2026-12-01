// Package authz is the single authorization decision shared by every Shoka access
// surface (the B-28 stage-2 enforcement flip). Both the MCP tools/call middleware
// (internal/tools) and the WebUI /ws/ui dispatch gate (internal/ui) call the one
// Authorize here — the same decision function, two callers — so there is exactly one
// choke point even though the surfaces obtain their principal separately (the MCP
// token vs the WebUI session, kept apart by the B-50 decoupling).
//
// It decides ONLY what a principal may do. Obtaining that principal is someone
// else's job: pkg/auth for a bearer token on the wire, pkg/authapi for a browser
// session. This package never authenticates and never touches HTTP — which is why
// an empty Scope reaching Authorize is a real hazard rather than a safe default (it
// parses to super-user; see below).
//
// Scope is the principal's grant list — the existing comma-separated scope string
// also carried on auth.Principal.Scope, the OAuth token (oauthstore.SeriesRecord.Scope),
// and the WebUI user (userstore.UserRecord.Scope). Each grant is a target with a
// permission level:
//
//   - super-user (admin over every namespace)
//     *:admin | *:rw | *:r    wildcard at that level
//     namespace:<ns>:<perm>            that namespace, any project, at <perm>
//     namespace:<ns>/<proj>:<perm>     that project only, at <perm>
//     namespace:<ns>          legacy, level-less: read-write (preserves "all actions in
//     the namespace" without granting admin)
//
// <perm> is admin | rw | r. A bare "*" and an EMPTY scope ("") both parse to a single
// super-user grant — the backward-compatible ZERO VALUE: a JSON-decoded legacy record
// (Scope == "") is super-user, all-access, exactly as before the level dimension
// existed, so no migration runs.
//
// Levels order read ⊂ write ⊂ admin. A principal's EFFECTIVE level at a target is the
// MAXIMUM level over every grant that matches the target (most-permissive-wins — the
// safe fallback if duplicate/overlapping grants for one target ever occur; the
// management UI intends one grant per namespace). A check passes iff the effective
// level ≥ the operation's required level. A GLOBAL operation (no target namespace,
// e.g. list_projects) is satisfied by the principal's maximum level anywhere — so a
// super-user always passes and any positive-level principal may perform a global read.
package authz

import (
	"fmt"
	"strings"
)

// Level is an ordered permission level. Higher is more permissive.
type Level int

const (
	// LevelNone is the absence of any access (a principal with no matching grant).
	LevelNone Level = iota
	// LevelRead permits read operations.
	LevelRead
	// LevelWrite permits read + write operations.
	LevelWrite
	// LevelAdmin permits read + write + administrative operations.
	LevelAdmin
)

// String returns the wire/log token for a level.
func (l Level) String() string {
	switch l {
	case LevelRead:
		return "read"
	case LevelWrite:
		return "write"
	case LevelAdmin:
		return "admin"
	default:
		return "none"
	}
}

// Grant is one parsed scope entry: a target (wildcard, or a namespace optionally
// narrowed to a project) at a permission level.
type Grant struct {
	Zone      string // "" for Shoka-native scopes; non-empty for downstream zones (e.g. "git")
	Wildcard  bool   // target is "*" — matches every namespace
	Namespace string
	Project   string // "" = namespace-wide
	Level     Level
	// Written is true when the level was written in the grant (":rw"), false for the bare
	// "*" and the legacy level-less "namespace:<ns>". A rewrite keeps the form it was given.
	Written bool
	// None is the grant that grants nothing (NoAccessScope).
	None bool
}

// ScopeError is why a scope string is not in the grammar: the string, the grant in it that is
// not, and what is wrong with that grant. It is the one error every refusal of a scope carries:
// the form that stores one, the use of one that was stored before the grammar was checked, the
// listing that shows one.
type ScopeError struct {
	Scope  string
	Grant  string
	Reason string
}

func (e *ScopeError) Error() string {
	if e.Grant == e.Scope || e.Grant == "" {
		return fmt.Sprintf("scope %q is not valid: it %s", e.Scope, e.Reason)
	}
	return fmt.Sprintf("scope %q is not valid: the grant %q %s", e.Scope, e.Grant, e.Reason)
}

// Grammar is the grammar in the words an error gives it.
const Grammar = `a comma-separated list of grants; a grant is "*", "*:<level>", "namespace:<ns>[/<project>][:<level>]" ` +
	`or "<ns>[:<project>]:<level>", optionally preceded by a zone ("git/"); <level> is admin, rw or r; ` +
	`an empty scope and a bare "*" are wildcard admin`

// Parse is THE definition of what a scope string means. Every other place that needs to know
// what a scope string says (the form that stores one, the middleware that enforces one, the
// listing that shows one, the page that offers it for editing) calls this or a function built on
// its result, and none re-derives any of it; internal/archlint/scope_grammar_test.go fails if a
// second reading appears.
//
// The grammar (reports/progress/2026-06-16-multiuser-stage2-enforcement-design-decisions.md,
// directives/2026-06-30-shoka-verify-scope-format.md for the shorthand):
//
//	scope   = "" | "*" | grant { "," grant }          "" and "*" are wildcard admin
//	grant   = [ zone "/" ] ( "none" | target [ ":" level ] )
//	target  = "*" | "namespace:" ns [ "/" project ] | ns [ ":" project ]   (shorthand: ns:project:level, ns:level)
//	level   = "admin" | "rw" | "r"          level-less: wildcard admin for "*", read-write for a namespace
//
// A string outside it is an error naming the grant that is not; it is not reinterpreted.
func Parse(scope string) ([]Grant, error) {
	trimmed := strings.TrimSpace(scope)
	if trimmed == "" || trimmed == "*" {
		return []Grant{{Wildcard: true, Level: LevelAdmin}}, nil
	}
	var grants []Grant
	for _, raw := range strings.Split(trimmed, ",") {
		g := strings.TrimSpace(raw)
		if g == "" {
			continue
		}
		grant, reason := parseGrant(g)
		if reason != "" {
			return nil, &ScopeError{Scope: scope, Grant: g, Reason: reason}
		}
		grants = append(grants, grant)
	}
	if len(grants) == 0 {
		return nil, &ScopeError{Scope: scope, Grant: scope, Reason: "names no grant"}
	}
	return grants, nil
}

// Validate is Parse's error alone, for the places that store a scope and keep it as written.
func Validate(scope string) error {
	_, err := Parse(scope)
	return err
}

// AllAccess reports whether a scope is the wildcard-admin zero value (empty or a bare "*"):
// the one place that says an unset scope is not "no access".
func AllAccess(scope string) bool {
	t := strings.TrimSpace(scope)
	return t == "" || t == "*"
}

// WithDefault is the scope a principal acts under: the stored one, or "*" for an unset one.
func WithDefault(scope string) string {
	if AllAccess(scope) {
		return "*"
	}
	return scope
}

func validName(s string) bool {
	return s != "" && !strings.ContainsAny(s, ",:/ \t\n")
}

// parseGrant reads one grant; the second result is why it is not one, "" when it is.
func parseGrant(g string) (Grant, string) {
	var zone string
	if i := strings.Index(g, "/"); i >= 0 {
		if c := strings.Index(g, ":"); c < 0 || i < c {
			zone = g[:i]
			g = g[i+1:]
			if zone == "" || strings.ContainsAny(zone, ":, ") {
				return Grant{}, "has an empty or malformed zone before the \"/\""
			}
		}
	}
	grant := Grant{Zone: zone}
	switch {
	case g == "*":
		grant.Wildcard, grant.Level = true, LevelAdmin
		return grant, ""
	case g == NoAccessScope:
		grant.None = true
		return grant, ""
	}
	rest, lvl, written := splitLevel(g)
	switch {
	case written && rest == "*":
		grant.Wildcard, grant.Level, grant.Written = true, lvl, true
	case strings.HasPrefix(g, "namespace:"):
		target := strings.TrimPrefix(g, "namespace:")
		rest, lvl, written = splitLevel(target)
		if !written {
			rest, lvl = target, LevelWrite // legacy level-less ⇒ read-write
		}
		ns, proj, hasProj := strings.Cut(rest, "/")
		if !validName(ns) {
			return Grant{}, "names no namespace after \"namespace:\""
		}
		if hasProj && !validName(proj) {
			return Grant{}, "has a \"/\" with no valid project after it"
		}
		grant.Namespace, grant.Project, grant.Level, grant.Written = ns, proj, lvl, written
	case written:
		ns, proj, hasProj := strings.Cut(rest, ":")
		if !validName(ns) {
			return Grant{}, "has a level and no target before it (write *:" + levelWord(lvl) + " for every project, or namespace:<ns>:" + levelWord(lvl) + ")"
		}
		if hasProj && !validName(proj) {
			return Grant{}, "has a \":\" with no valid project after it"
		}
		grant.Namespace, grant.Project, grant.Level, grant.Written = ns, proj, lvl, true
	default:
		return Grant{}, "is neither a target with a level (admin, rw or r) nor \"*\" nor \"none\""
	}
	return grant, ""
}

// splitLevel strips a trailing ":admin" / ":rw" / ":r" suffix, returning the target, its
// level, and whether a suffix was present.
func splitLevel(s string) (rest string, lvl Level, ok bool) {
	switch {
	case strings.HasSuffix(s, ":admin"):
		return strings.TrimSuffix(s, ":admin"), LevelAdmin, true
	case strings.HasSuffix(s, ":rw"):
		return strings.TrimSuffix(s, ":rw"), LevelWrite, true
	case strings.HasSuffix(s, ":r"):
		return strings.TrimSuffix(s, ":r"), LevelRead, true
	default:
		return s, LevelNone, false
	}
}

func levelWord(l Level) string {
	switch l {
	case LevelAdmin:
		return "admin"
	case LevelWrite:
		return "rw"
	case LevelRead:
		return "r"
	}
	return ""
}

// LevelWord is the level as it is written in a scope: admin, rw, r.
func LevelWord(l Level) string { return levelWord(l) }

// String is the grant in the canonical written form: the one a rewrite emits, and the one the
// pages show.
func (g Grant) String() string {
	prefix := ""
	if g.Zone != "" {
		prefix = g.Zone + "/"
	}
	switch {
	case g.None:
		return prefix + NoAccessScope
	case g.Wildcard:
		if !g.Written {
			return prefix + "*"
		}
		return prefix + "*:" + levelWord(g.Level)
	}
	out := prefix + "namespace:" + g.Namespace
	if g.Project != "" {
		out += "/" + g.Project
	}
	if g.Written {
		out += ":" + levelWord(g.Level)
	}
	return out
}

// Format is the canonical scope string for grants.
func Format(grants []Grant) string {
	parts := make([]string, 0, len(grants))
	for _, g := range grants {
		parts = append(parts, g.String())
	}
	return strings.Join(parts, ",")
}

// EffectiveLevel is the principal's maximum permission level at (namespace, project)
// across all matching grants. For a global operation (namespace == "") every grant
// contributes, so the result is the principal's maximum level anywhere.
func EffectiveLevel(grants []Grant, namespace, project string) Level {
	var max Level
	for _, g := range grants {
		if matches(g, namespace, project) && g.Level > max {
			max = g.Level
		}
	}
	return max
}

func matches(g Grant, namespace, project string) bool {
	if g.Zone != "" {
		return false // Shoka ignores zoned scopes; downstream consumers filter by zone
	}
	if namespace == "" {
		return true // global op: every grant contributes to the max
	}
	if g.Wildcard {
		return true
	}
	if g.Namespace != namespace {
		return false
	}
	if g.Project == "" {
		return true // namespace-wide grant
	}
	return g.Project == project
}

// Authorize reports whether scope grants at least `required` at the target
// (namespace, project). It returns nil on allow and, on deny, an error that names the scope
// and what the call needed; a scope outside the grammar is refused with the parse error.
func Authorize(scope, namespace, project string, required Level) error {
	target := namespace
	if target == "" {
		target = "(global)"
	} else if project != "" {
		target = namespace + "/" + project
	}
	grants, err := Parse(scope)
	if err != nil {
		return fmt.Errorf("%w; the call needs %s access to %s", err, required, target)
	}
	if EffectiveLevel(grants, namespace, project) >= required {
		return nil
	}
	return fmt.Errorf("the token's scope %q does not permit %s access to %s (the call needs %s)", WithDefault(scope), required, target, required)
}
