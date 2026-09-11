package archlint

// The mcp-v1.md citation-integrity guard, in both directions.
//
// docs/contracts/mcp-v1.md opens by promising that every claim is sourced to code.
// It used to source them by `file:line`, and on 2026-08-19 an audit resolved the
// eighteen such citations that named a symbol: ONE still pointed at the thing it
// named. Every file name was right; every line number but one was wrong. The same
// had happened in the other direction — code citing the contract by a line range
// for a clause that had since moved several lines up.
//
// That is not eighteen mistakes. A line number into a maintained file stops
// resolving the moment the file is maintained, and both the contract and the code
// citing it are maintained. So the form was changed to one that moves with what it
// names:
//
//   contract -> code   `internal/storage/storage.go` (`CommitInfo`)
//   code -> contract   docs/contracts/mcp-v1.md#clause-search-limit
//
// A symbol travels with its declaration; an anchor travels with its clause. This
// file is what makes that worth anything: a citation naming a file, a symbol or an
// anchor that does not exist fails `go test ./...`, and so does either line-number
// form coming back.

import (
	"fmt"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// contractPath is the document this guard is about.
const contractPath = "docs/contracts/mcp-v1.md"

var (
	// forwardCiteRe matches the citation form: a backticked repo-relative path
	// followed by a parenthesised list of backticked identifiers.
	//   `internal/storage/storage.go` (`CommitInfo`)
	//   `pkg/oauth/discovery.go` (`ProtectedResourceMetadataHandler`, `DiscoveryConfig`)
	// The path may name a FILE or a package DIRECTORY; both are resolvable.
	forwardCiteRe = regexp.MustCompile(
		"`((?:cmd|internal|pkg)/[A-Za-z0-9_./-]+)`\\s*\\(((?:`[A-Za-z_][A-Za-z0-9_]*`(?:,\\s*)?)+)\\)")

	// identRe pulls the individual identifiers out of a citation's parenthetical.
	identRe = regexp.MustCompile("`([A-Za-z_][A-Za-z0-9_]*)`")

	// rottedForwardRe is the BANNED form: a line number into a repository file.
	// The SDK is deliberately exempt — `go-sdk@v1.6.0/...` is a pinned dependency
	// whose lines do not move when this repository is maintained, and the contract
	// says so at the one place it uses them.
	rottedForwardRe = regexp.MustCompile("`(?:cmd|internal|pkg|web)/[A-Za-z0-9_./-]+\\.go:[0-9]")

	// anchorRe matches a clause anchor as the contract carries it.
	anchorRe = regexp.MustCompile(`<a id="(clause-[a-z0-9-]+)"></a>`)

	// reverseCiteRe matches a citation from code INTO the contract, by anchor.
	reverseCiteRe = regexp.MustCompile(`mcp-v1\.md#(clause-[a-z0-9-]+)`)

	// rottedReverseRe is the BANNED reverse form.
	rottedReverseRe = regexp.MustCompile(`mcp-v1\.md:[0-9]`)
)

// Vacuity guards. A matcher that silently stops matching must not read as "no
// dangling citations"; these are the counts present when the rule was written.
const (
	minForwardCites = 25
	minAnchors      = 5
	minReverseCites = 15
)

// declsIn returns every top-level identifier declared by the .go files at target,
// which may be a single file or a package directory. Methods are recorded under
// their own name: a citation names the thing a reader will grep for.
func declsIn(root, target string) (map[string]bool, error) {
	full := filepath.Join(root, target)
	info, err := os.Stat(full)
	if err != nil {
		return nil, err
	}
	var files []string
	if info.IsDir() {
		entries, err := os.ReadDir(full)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") {
				files = append(files, filepath.Join(full, e.Name()))
			}
		}
		if len(files) == 0 {
			return nil, fmt.Errorf("no .go files in directory %s", target)
		}
	} else {
		files = []string{full}
	}

	out := map[string]bool{}
	fset := token.NewFileSet()
	for _, f := range files {
		af, err := parser.ParseFile(fset, f, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", f, err)
		}
		for _, d := range af.Decls {
			switch decl := d.(type) {
			case *ast.FuncDecl:
				out[decl.Name.Name] = true
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					switch sp := spec.(type) {
					case *ast.TypeSpec:
						out[sp.Name.Name] = true
					case *ast.ValueSpec:
						for _, nm := range sp.Names {
							out[nm.Name] = true
						}
					}
				}
			}
		}
	}
	return out, nil
}

// TestContractCitationsResolve is the whole rule, in four parts.
func TestContractCitationsResolve(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestContractCitationsResolve")()
	root := moduleRoot(t)
	raw, err := os.ReadFile(filepath.Join(root, contractPath))
	if err != nil {
		t.Fatalf("read %s: %v", contractPath, err)
	}
	contract := string(raw)

	// --- 1. the banned forward form must not come back ----------------------
	if hits := rottedForwardRe.FindAllString(contract, -1); len(hits) > 0 {
		t.Errorf("%s cites repository code by line number %d time(s): %v\n\n"+
			"A line number into a maintained file stops resolving the moment the file is "+
			"maintained — that is how 17 of 18 citations in this document came to point at "+
			"unrelated code. Cite the symbol instead: `path/to/file.go` (`SymbolName`).",
			contractPath, len(hits), hits)
	}

	// --- 2. every forward citation resolves to a real symbol ----------------
	cites := forwardCiteRe.FindAllStringSubmatch(contract, -1)
	if len(cites) < minForwardCites {
		t.Fatalf("parsed only %d file+symbol citations from %s (expected at least %d) — the "+
			"citation matcher likely broke; refusing to pass vacuously", len(cites), contractPath, minForwardCites)
	}
	declCache := map[string]map[string]bool{}
	for _, c := range cites {
		target, idents := c[1], identRe.FindAllStringSubmatch(c[2], -1)
		decls, ok := declCache[target]
		if !ok {
			decls, err = declsIn(root, target)
			if err != nil {
				t.Errorf("%s cites %q, which does not resolve: %v", contractPath, target, err)
				declCache[target] = map[string]bool{}
				continue
			}
			declCache[target] = decls
		}
		for _, id := range idents {
			if !decls[id[1]] {
				t.Errorf("%s cites `%s` (`%s`) — %s exists but declares no %s.\n"+
					"Either the symbol was renamed (update the citation) or the claim moved (re-cite it).",
					contractPath, target, id[1], target, id[1])
			}
		}
	}

	// --- 3. the banned reverse form must not come back, and ------------------
	// --- 4. every anchor a .go file cites must exist in the contract ---------
	anchors := map[string]bool{}
	for _, m := range anchorRe.FindAllStringSubmatch(contract, -1) {
		anchors[m[1]] = true
	}
	if len(anchors) < minAnchors {
		t.Fatalf("parsed only %d clause anchors from %s (expected at least %d) — the anchor "+
			"matcher likely broke; refusing to pass vacuously", len(anchors), contractPath, minAnchors)
	}

	reverse := 0
	var missing []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && skipDirs[d.Name()] {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		b, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		src := string(b)
		rel, _ := filepath.Rel(root, path)
		if hits := rottedReverseRe.FindAllString(src, -1); len(hits) > 0 {
			t.Errorf("%s cites the contract by line number %d time(s): %v\n\n"+
				"Inserting one clause renumbers every clause below it. Cite the clause anchor "+
				"instead: docs/contracts/mcp-v1.md#clause-<name>.", rel, len(hits), hits)
		}
		for _, m := range reverseCiteRe.FindAllStringSubmatch(src, -1) {
			reverse++
			if !anchors[m[1]] {
				missing = append(missing, fmt.Sprintf("%s cites #%s", rel, m[1]))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	if reverse < minReverseCites {
		t.Fatalf("found only %d anchor citations into the contract (expected at least %d) — the "+
			"scan likely broke; refusing to pass vacuously", reverse, minReverseCites)
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		t.Errorf("these citations name a clause anchor %s does not carry:\n  %s\n\n"+
			"Either the anchor was renamed or the clause was removed. Anchors are declared as "+
			"`<a id=\"clause-name\"></a>` immediately above the clause they name.",
			contractPath, strings.Join(missing, "\n  "))
	}
}
