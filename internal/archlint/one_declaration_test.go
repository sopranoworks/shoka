package archlint

// Anchor 6: a fact derived in more than one place is a defect, and the copies are found by
// scanning the source rather than by remembering.
//
// The 2026-08-28 sweep that produced this rule found, in one afternoon: four hand-rolled
// text normalizers, two Unicode dash lists in two modules, two Unicode quote lists in two
// modules, and FOUR byte-identical copies of `normalizePath`. Every one of the first three
// groups had been reported closed before the next was found — and the fourth `normalizePath`
// was found by a grep run after the report of the other three was already drafted.
//
// The lesson is not that people should look harder. It is that a copy is a SOURCE property
// and can be checked by a machine, exactly as Anchors 2 and 4 check import edges. These
// rules cost one filesystem walk and fail the ordinary `go test` gate.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/textfold"
)

// dashFamily and quoteFamily are DERIVED from the one declaration rather than written out.
//
// A rule against second copies that carried its own copy of the list would be the third, and
// it would be the copy nobody thought to check: the two lists this rule exists to prevent
// were themselves written by people who had every intention of keeping them in step. So the
// families are read back out of textfold's own predicates, over the Basic Multilingual
// Plane, and adding a rune there arms this check for it automatically.
//
// A file is a second declaration when it names three or more members of a family as rune
// literals in CODE. Three and not one, because a single member appears legitimately —
// `NormalizeSpaces` names U+202F, `citations_test.go` builds a fixture with U+2015, and a
// comment quoting one rune is not a table.
func familyOf(is func(rune) bool) []rune {
	var out []rune
	for r := rune(0); r < 0xFFFF; r++ {
		if is(r) {
			out = append(out, r)
		}
	}
	return out
}

// foldDeclarationHome is the one place either family may be enumerated.
const foldDeclarationHome = "pkg/librarian/textfold"

// TestTheUnicodeFamiliesAreDeclaredOnce scans both modules for a second copy of either
// table.
//
// It looks at rune LITERALS in the file's syntax tree rather than at its text, so a comment
// that quotes the family — and several of them do, deliberately, to record what moved and
// why — is not a violation. What is a violation is code that decides membership.
func TestTheUnicodeFamiliesAreDeclaredOnce(t *testing.T) {
	root := moduleRoot(t)
	var scanned int
	for _, fam := range []struct {
		name  string
		runes []rune
	}{{"dash", familyOf(textfold.IsDash)}, {"quote", familyOf(textfold.IsQuote)}} {
		for _, hit := range scanForRuneTable(t, root, fam.runes, &scanned) {
			if strings.HasPrefix(hit.rel, foldDeclarationHome) {
				continue
			}
			t.Errorf("%s:%d declares the %s family a second time (%d of its members as rune "+
				"literals in code). The one declaration is %s — textfold.IsDash, "+
				"textfold.QuoteFold, textfold.FoldRune. Two lists that answer one question "+
				"disagreed for a fortnight before this rule existed: libbench's dash list held "+
				"six where citations.go's held seven, and its quote list held four where "+
				"provenance.go's held five.",
				hit.rel, hit.line, fam.name, hit.n, foldDeclarationHome)
		}
	}
	if scanned < 400 {
		t.Fatalf("scanned only %d Go files; the walker is broken, not the repository clean", scanned)
	}
}

type runeTableHit struct {
	rel  string
	line int
	n    int
}

// scanForRuneTable reports every file holding three or more of the family's members as rune
// literals in code.
func scanForRuneTable(t *testing.T, root string, fam []rune, scanned *int) []runeTableHit {
	t.Helper()
	want := map[rune]bool{}
	for _, r := range fam {
		want[r] = true
	}
	var hits []runeTableHit
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		f, perr := parser.ParseFile(fset, p, nil, 0)
		if perr != nil {
			return nil
		}
		*scanned++
		seen := map[rune]bool{}
		first := 0
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.CHAR {
				return true
			}
			rs := []rune(strings.Trim(lit.Value, "'"))
			if len(rs) != 1 || !want[rs[0]] {
				return true
			}
			if !seen[rs[0]] && first == 0 {
				first = fset.Position(lit.Pos()).Line
			}
			seen[rs[0]] = true
			return true
		})
		if len(seen) >= 3 {
			hits = append(hits, runeTableHit{rel: rel, line: first, n: len(seen)})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return hits
}

// pathRuleHome is the one declaration of "the slash-form within-project path".
const pathRuleHome = "internal/storage/document"

// TestTheWithinProjectPathRuleIsDeclaredOnce scans for a second copy of NormalizePath.
//
// It existed FOUR times — internal/storage/{catalog,index,vectorindex,deletedlog}, byte for
// byte identical, unexported in each — because the catalog's rows, the bolt index's keys, the
// vector index's file names and the deleted log's entries are the same document's identity
// in four stores. The four happened to agree; a fix to any one of them would have left the
// other three answering the older question.
//
// The shape is what is banned, not the name: a function whose body calls filepath.ToSlash
// and path.Clean on the same value is this rule however it is spelled.
func TestTheWithinProjectPathRuleIsDeclaredOnce(t *testing.T) {
	root := moduleRoot(t)
	var scanned int
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, pathRuleHome) {
			return nil
		}
		f, perr := parser.ParseFile(fset, p, nil, 0)
		if perr != nil {
			return nil
		}
		scanned++
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			var toSlash, clean bool
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkg, ok := sel.X.(*ast.Ident)
				if !ok {
					return true
				}
				switch {
				case pkg.Name == "filepath" && sel.Sel.Name == "ToSlash":
					toSlash = true
				case pkg.Name == "path" && sel.Sel.Name == "Clean":
					clean = true
				}
				return true
			})
			if toSlash && clean {
				t.Errorf("%s:%d: %s is a second declaration of the within-project path rule "+
					"(filepath.ToSlash then path.Clean on one value). The one declaration is "+
					"%s.NormalizePath, and there were four of these before 2026-08-28.",
					rel, fset.Position(fn.Pos()).Line, fn.Name.Name, pathRuleHome)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned < 400 {
		t.Fatalf("scanned only %d Go files; the walker is broken, not the repository clean", scanned)
	}
}
