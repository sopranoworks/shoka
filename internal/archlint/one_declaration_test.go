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
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/sopranoworks/shoka/pkg/librarian/textfold"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// familyFolding is DERIVED from the one declaration rather than written out, and it is
// derived through the type's PUBLIC surface: textfold exports no predicate any more, so the
// rule asks the same question every caller asks — what does the fold do to this rune — and
// reads the family out of the answers.
//
// A rule against second copies that carried its own copy of the list would be the third, and
// it would be the copy nobody thought to check: the two lists this rule exists to prevent
// were themselves written by people who had every intention of keeping them in step. So the
// families are read back out of textfold.Lower over the Basic Multilingual Plane, and adding
// a rune there arms this check for it automatically.
//
// It asks for the runes that fold TO a given ASCII character rather than for "everything the
// fold touches", because the fold also normalizes whitespace and lowercases, and a rule that
// banned three Unicode space literals in one file would be banning something else.
//
// A file is a second declaration when it names three or more members of a family as rune
// literals in CODE. Three and not one, because a single member appears legitimately —
// `citations_test.go` builds a fixture with U+2015, and a comment quoting one rune is not a
// table.
func familyFolding(to rune) []rune {
	var out []rune
	for r := rune(0); r < 0xFFFF; r++ {
		if r == to || unicode.IsSpace(r) {
			continue
		}
		if textfold.Lower(string(r)).String() == string(to) {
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
	defer testspan.Open(t, testspan.Assert, "TestTheUnicodeFamiliesAreDeclaredOnce")()
	root := moduleRoot(t)
	var scanned int
	for _, fam := range []struct {
		name  string
		runes []rune
	}{{"dash", familyFolding('-')}, {"quote", append(familyFolding('\''), familyFolding('"')...)}} {
		for _, hit := range scanForRuneTable(t, root, fam.runes, &scanned) {
			if strings.HasPrefix(hit.rel, foldDeclarationHome) {
				continue
			}
			t.Errorf("%s:%d declares the %s family a second time (%d of its members as rune "+
				"literals in code). The one declaration is %s, and it exports no predicate "+
				"to ask: a caller asks textfold for a normalized value. Two lists that "+
				"answer one question "+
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
			// Unquoted rather than trimmed. It was `strings.Trim(lit.Value, "'")` until a
			// break got past this rule on 2026-08-28: a table written '\u2010', '\u2011',
			// '\u2013', '\u2014' has a six-character Value for every entry, and comparing
			// that to a rune found nothing. The rule reported a clean repository over a
			// second dash family sitting in the package the first one was taken out of.
			unq, uerr := strconv.Unquote(lit.Value)
			rs := []rune(unq)
			if uerr != nil || len(rs) != 1 || !want[rs[0]] {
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
const pathRuleHome = "pkg/document"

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
	defer testspan.Open(t, testspan.Assert, "TestTheWithinProjectPathRuleIsDeclaredOnce")()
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

// TestTheNotifyDeliveryDepthIsDeclaredOnce bans a literal buffer size on a notify.Event
// channel outside the package that owns the delivery contract.
//
// The depth at which the Center DROPS events was spelled twice: internal/tools declared
// `notifyChanBuffer = 64` with the comment "Mirrors internal/ui/manager.go's 64-deep buffer",
// and internal/ui wrote the 64 inline. Both now read notify.ChanBuffer.
//
// This rule exists because the first attempt at pinning that unification failed. A break that
// re-declared the local constant as 32 was noticed by NO test — there was nothing to notice
// it, because "the two subscribers agree" is not a property any assertion held. The fix was
// to delete the local name so there is nothing to disagree with, and this is what keeps a new
// one from being written: a literal here is the copy coming back.
func TestTheNotifyDeliveryDepthIsDeclaredOnce(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheNotifyDeliveryDepthIsDeclaredOnce")()
	root := moduleRoot(t)
	const home = "internal/notify"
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
		if strings.HasPrefix(rel, home) {
			return nil
		}
		f, perr := parser.ParseFile(fset, p, nil, 0)
		if perr != nil {
			return nil
		}
		scanned++
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}
			id, ok := call.Fun.(*ast.Ident)
			if !ok || id.Name != "make" {
				return true
			}
			ch, ok := call.Args[0].(*ast.ChanType)
			if !ok {
				return true
			}
			sel, ok := ch.Value.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Event" {
				return true
			}
			pkg, ok := sel.X.(*ast.Ident)
			if !ok || pkg.Name != "notify" {
				return true
			}
			if lit, ok := call.Args[1].(*ast.BasicLit); ok && lit.Kind == token.INT {
				t.Errorf("%s:%d: a notify.Event channel is made with a literal depth (%s). "+
					"The one declaration is notify.ChanBuffer; a second spelling of it was "+
					"noticed by nothing for as long as it existed.",
					rel, fset.Position(lit.Pos()).Line, lit.Value)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned < 400 {
		t.Fatalf("scanned only %d Go files; the walker is broken, not the repository clean", scanned)
	}
}

// leakSignatureHome is the one place a chat-template leak pattern may be written.
const leakSignatureHome = "pkg/librarian/chatleak"

// TestTheLeakSignatureIsDeclaredOnce bans a second spelling of what a chat-template leak
// looks like.
//
// The control-token regexp existed FOUR times. `pkg/librarian/loop.go` declared it;
// `internal/librariansrc/libbench/score.go` carried a character-for-character copy under a
// comment saying it was one; `cmd/gate-multimodel/main.go` and `tests/librarian_e2e_test.go`
// each carried another, the fourth under the comment "One spelling of what a control token
// is" — true of the sentence, false of the repository. The 2026-08-28 sweep that removed the
// second left the third and fourth standing, because it looked in the packages it was
// already editing. This looks everywhere, once, for nothing.
//
// The shape is what is banned, not the name: any regexp literal that mentions the harmony
// control-token delimiter or the harmony routing syntax is this rule however it is spelled.
func TestTheLeakSignatureIsDeclaredOnce(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheLeakSignatureIsDeclaredOnce")()
	root := moduleRoot(t)
	// The two syntaxes every leak pattern in the repository has been anchored on. Written
	// as the fragments a pattern must contain to be one, not as the patterns themselves:
	// a rule against copies that carried a copy would be the next one.
	markers := []string{`<\|`, `to=functions`}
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
		if strings.HasPrefix(rel, leakSignatureHome) {
			return nil
		}
		f, perr := parser.ParseFile(fset, p, nil, 0)
		if perr != nil {
			return nil
		}
		scanned++
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, ok := sel.X.(*ast.Ident)
			if !ok || pkg.Name != "regexp" {
				return true
			}
			if !strings.HasPrefix(sel.Sel.Name, "MustCompile") && !strings.HasPrefix(sel.Sel.Name, "Compile") {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			// Unquoted, for the reason scanForRuneTable is: the same escape hole. A
			// double-quoted `"<\\|[^|]*\\|>"` holds no `<\|` in its raw Value, so a
			// comparison against the source text would read it as a different pattern.
			pat, uerr := strconv.Unquote(lit.Value)
			if uerr != nil {
				return true
			}
			for _, m := range markers {
				if !strings.Contains(pat, m) {
					continue
				}
				t.Errorf("%s:%d compiles a second chat-template leak pattern (it mentions %q). "+
					"The one declaration is %s; ask it — In(text).Leaks(), .Strips(), "+
					".ControlToken(), .Harmony() — rather than spelling the pattern again. "+
					"There were four of these before 2026-08-28 and two of them survived the "+
					"sweep that found the others.",
					rel, fset.Position(lit.Pos()).Line, m, leakSignatureHome)
				return true
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned < 400 {
		t.Fatalf("scanned only %d Go files; the walker is broken, not the repository clean", scanned)
	}
}

// rubricConstructors are the element constructors whose variadic tail is the list of
// spellings an answer may use, mapped to the number of leading arguments that are NOT
// alternatives (a name, and for the subject elements a subject).
var rubricConstructors = map[string]int{
	"Says":        2,
	"SaysAll":     2,
	"Lacks":       2,
	"FormLacks":   1,
	"anyOf":       0,
	"ContainsAny": 1,
}

// TestEveryRubricAlternativeIsAlreadyFolded stands in for the one seam the fold's type does
// not close.
//
// `RubricElement.Present` is `func(norm string) bool`, so an element's alternatives meet the
// normalized answer at a `strings.Contains` the fold cannot reach. Making that seam
// type-safe means Present taking a textfold.Norm, which means splitting the signature —
// `Raw` elements are handed the answer itself — and rewriting every element constructor and
// every case file with it. That is named and left; see
// reports/2026-08-28-encapsulate-them.md §3.4.
//
// What can be checked without touching a signature is the property that makes the seam safe:
// an alternative the fold would CHANGE is an alternative that can never match a folded
// answer. `"out‑of‑memory"` typed with U+2011 in a case file would be dead text — the answer
// arrives folded to ASCII and the literal never does — and it would be dead silently,
// scoring the element false on every answer forever. This reads the literals out of the
// source and asserts each is its own folded form.
func TestEveryRubricAlternativeIsAlreadyFolded(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryRubricAlternativeIsAlreadyFolded")()
	root := moduleRoot(t)
	dir := filepath.Join(root, "internal", "librariansrc", "libbench")
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, dir, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, pkg := range pkgs {
		for _, f := range pkg.Files {
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := ""
				switch fn := call.Fun.(type) {
				case *ast.Ident:
					name = fn.Name
				case *ast.SelectorExpr:
					name = fn.Sel.Name
				}
				skip, ok := rubricConstructors[name]
				if !ok || len(call.Args) <= skip {
					return true
				}
				for _, arg := range call.Args[skip:] {
					ast.Inspect(arg, func(m ast.Node) bool {
						lit, ok := m.(*ast.BasicLit)
						if !ok || lit.Kind != token.STRING {
							return true
						}
						s, uerr := strconv.Unquote(lit.Value)
						if uerr != nil || s == "" {
							return true
						}
						checked++
						if folded := textfold.Lower(s).String(); folded != s {
							t.Errorf("%s:%d: the alternative %q passed to %s is not its own "+
								"folded form (%q). The answer it is compared against arrives "+
								"folded and lowercased, so this literal can never match: the "+
								"element would score false on every answer, silently.",
								filepath.ToSlash(strings.TrimPrefix(fset.Position(lit.Pos()).Filename, root+"/")),
								fset.Position(lit.Pos()).Line, s, name, folded)
						}
						return true
					})
				}
				return true
			})
		}
	}
	// The vacuity guard. 87 alternatives were reachable when this was written; the floor is
	// set below that so an ordinary edit does not trip it, and high enough that a scan which
	// silently stopped matching the constructors would.
	if checked < 60 {
		t.Fatalf("checked only %d alternatives; the scan is broken, not the case files clean", checked)
	}
}
