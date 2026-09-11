package main

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"sort"
	"testing"
)

// TestToolCatalogHasNoDrift is the guard for the documentation drift that let the
// mcp-v1.md § 4 tool catalog fall ~13 tools behind registration unnoticed
// (reports/2026-07-25-complete-tool-catalog). It derives the registered tool names
// from THIS package's mcp.AddTool(...) calls (the source of truth) and asserts each
// has a `### 4.N <name>` entry in docs/contracts/mcp-v1.md § 4. It runs in the normal
// suite: a docs-drift failure is cheap and immediate, and the check is pure parsing
// (no server build, no network), so there is no reason to make it opt-in.
//
// It only requires registered ⊆ documented — a documented-but-unregistered entry
// (e.g. the retired `translate_file`, § 4.17) is allowed, so retiring a tool does not
// force an immediate doc deletion.
func TestToolCatalogHasNoDrift(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestToolCatalogHasNoDrift")()
	registered := registeredToolNames(t, "main.go")
	if len(registered) < 20 {
		t.Fatalf("parsed only %d registered tools from main.go — the AST matcher likely broke; refusing to pass vacuously", len(registered))
	}
	documented := documentedToolNames(t, "../../docs/contracts/mcp-v1.md")
	if len(documented) < 20 {
		t.Fatalf("parsed only %d documented tools from mcp-v1.md — the heading matcher likely broke", len(documented))
	}

	var missing []string
	for name := range registered {
		if !documented[name] {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("these registered MCP tools have no `### 4.N` entry in docs/contracts/mcp-v1.md § 4 "+
			"(document them, or the catalog has drifted): %v", missing)
	}
}

// registeredToolNames parses a Go source file and returns the set of tool names
// passed to mcp.AddTool(server, &mcp.Tool{Name: "<name>", ...}, handler). Using the
// AST (not a regex) means the server's own mcp.Implementation{Name: "shoka"} — which
// is not an AddTool argument — is never mistaken for a tool.
func registeredToolNames(t *testing.T, path string) map[string]bool {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	names := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "AddTool" {
			return true
		}
		if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "mcp" {
			return true
		}
		// Second arg is &mcp.Tool{...}; pull the Name field's string literal.
		if len(call.Args) < 2 {
			return true
		}
		unary, ok := call.Args[1].(*ast.UnaryExpr)
		if !ok {
			return true
		}
		lit, ok := unary.X.(*ast.CompositeLit)
		if !ok {
			return true
		}
		for _, el := range lit.Elts {
			kv, ok := el.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			if key, ok := kv.Key.(*ast.Ident); !ok || key.Name != "Name" {
				continue
			}
			if v, ok := kv.Value.(*ast.BasicLit); ok && v.Kind == token.STRING {
				if s, err := strconvUnquote(v.Value); err == nil {
					names[s] = true
				}
			}
		}
		return true
	})
	return names
}

// documentedToolNames returns the set of tool names that have a `### 4.N `name“
// heading in the given markdown file (§ 4 tool catalog).
func documentedToolNames(t *testing.T, path string) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	// e.g. "### 4.19 `restore_file_at_version`" or "### 4.17 `translate_file` — RETIRED".
	re := regexp.MustCompile("(?m)^#{3,4} 4\\.[0-9]+ `([a-z_]+)`")
	names := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(string(data), -1) {
		names[m[1]] = true
	}
	return names
}

// strconvUnquote unquotes a Go string literal without importing strconv into the
// matcher's hot path signature (kept tiny and explicit for a test helper).
func strconvUnquote(lit string) (string, error) {
	if len(lit) >= 2 && (lit[0] == '"' || lit[0] == '`') {
		return lit[1 : len(lit)-1], nil
	}
	return lit, nil
}
