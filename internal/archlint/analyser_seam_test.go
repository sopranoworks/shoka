package archlint

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ----- The analyser seam: what a tokenizer is allowed to leak (2026-09-09) -----
//
// internal/lexeme is Shoka's one answer to "what are the words of this text". Everything
// about how that answer is produced — the analyser, its dictionary, its tag set and the
// rule that turns three tag sets into one boolean — lives inside it, and the rest of Shoka
// speaks only lexeme.Token's four neutral fields. These are the same shape as
// TestNoGoGitImportsOutsideStorage (Anchor-2) and TestLLMSDKsConfinedToSeam, and for the
// same reason: swapping the analyser must be an edit inside one directory, checked rather
// than asserted in a comment.
//
// There are TWO of them because one cannot see the other's violation. A file could reach a
// tag through a wrapper without importing the library, and a file could import the library
// without ever naming a tag.

// analyserImportPrefixes are the morphological analysers and their dictionary modules. Like
// go-git and the LLM SDKs, they are confined to ONE directory.
var analyserImportPrefixes = []string{
	"github.com/ikawaha/kagome",
	"github.com/ikawaha/kagome-dict",
	// The candidates that were measured against kagome on one harness and not adopted
	// (reports/progress/2026-09-09-choosing-the-analyser.md). They are listed so that
	// adopting one is a decision made HERE, in the seam, rather than an import that
	// appears somewhere else and is noticed later.
	"github.com/go-ego/gse",
	"github.com/jdkato/prose",
}

// analyserSeamDir is the ONE directory tree permitted to import an analyser.
const analyserSeamDir = "internal/lexeme"

// analyserTagLiterals are tag names from the tag sets an analyser returns. They occur in
// exactly one package, and that is a SECOND rule rather than a restatement of the first:
// a file that reached a tag through a wrapper would import no analyser and pass the import
// anchor while writing the stopword rule a second time — which is the thing the boolean
// exists to prevent.
var analyserTagLiterals = []string{
	// IPADIC's dropped class, which internal/lexeme's droppedClass names.
	"助詞", "助動詞", "記号",
	// The rest of IPADIC's top level, so a rule written the other way round — keep only
	// these — is caught too.
	"名詞", "動詞", "形容詞", "連体詞", "接続詞", "感動詞", "副詞", "接頭詞", "フィラー",
}

// walkModuleGoFiles calls fn for every non-pruned .go file under root, with the path
// relative to root in slash form. testdata is pruned unless keepTestdata is set (the
// self-tests point the walk AT a testdata tree).
func walkModuleGoFiles(t *testing.T, walkRoot, modRoot string, keepTestdata bool, fn func(rel, path string)) {
	t.Helper()
	err := filepath.WalkDir(walkRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != walkRoot && skipDirs[d.Name()] && !(keepTestdata && d.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, rerr := filepath.Rel(modRoot, path)
		if rerr != nil {
			return rerr
		}
		fn(filepath.ToSlash(rel), path)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", walkRoot, err)
	}
}

func underAnalyserSeam(rel string) bool {
	return rel == analyserSeamDir || strings.HasPrefix(rel, analyserSeamDir+"/")
}

// scanAnalyserImports returns the module-relative paths of every .go file importing an
// analyser from outside the seam.
func scanAnalyserImports(t *testing.T, walkRoot, modRoot string, keepTestdata bool) []string {
	t.Helper()
	fset := token.NewFileSet()
	var violations []string
	walkModuleGoFiles(t, walkRoot, modRoot, keepTestdata, func(rel, path string) {
		f, perr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if perr != nil {
			return // not our concern; the compiler reports unparseable files
		}
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			for _, prefix := range analyserImportPrefixes {
				if p != prefix && !strings.HasPrefix(p, prefix+"/") {
					continue
				}
				if !underAnalyserSeam(rel) {
					violations = append(violations, rel+" imports "+p)
				}
				return
			}
		}
	})
	return violations
}

// scanAnalyserTags returns the module-relative paths of every .go file outside the seam
// that writes a tag literal. It reads the file's bytes rather than its AST, so a tag in a
// comment counts too: a comment naming the tag set is where the second copy of the rule
// starts.
func scanAnalyserTags(t *testing.T, walkRoot, modRoot string, keepTestdata bool) []string {
	t.Helper()
	var violations []string
	walkModuleGoFiles(t, walkRoot, modRoot, keepTestdata, func(rel, path string) {
		if underAnalyserSeam(rel) || rel == "internal/archlint/analyser_seam_test.go" {
			// This file names the tags in order to forbid them, which is the one
			// place outside the seam they can appear.
			return
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return
		}
		for _, tag := range analyserTagLiterals {
			if strings.Contains(string(data), tag) {
				violations = append(violations, rel+" names "+tag)
			}
		}
	})
	return violations
}

// TestAnalysersConfinedToTheLexemeSeam is the guarantee: scanning the whole repository —
// BOTH Go modules, because the walk is over the filesystem and pkg/ is a directory under
// the root — a morphological analyser is imported only under internal/lexeme.
//
// Adding an analyser means adding a file behind lexeme.Tokens, never a new dependency
// elsewhere. A violation fails the ordinary suite.
func TestAnalysersConfinedToTheLexemeSeam(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnalysersConfinedToTheLexemeSeam")()
	root := moduleRoot(t)
	violations := scanAnalyserImports(t, root, root, false)
	if len(violations) > 0 {
		t.Fatalf("an analyser is imported outside %s/:\n  %s\n\n"+
			"The analyser, its dictionary and its tag set stay behind lexeme.Tokens; the rest "+
			"of Shoka speaks only Token{Text, Off, Len, Ordinary}.",
			analyserSeamDir, strings.Join(violations, "\n  "))
	}
}

// TestNoTagLiteralOutsideTheLexemeSeam is the second rule, and it catches what the first
// cannot: a tag reached through a wrapper, or a rule rewritten from a tag set someone read
// in a report.
func TestNoTagLiteralOutsideTheLexemeSeam(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNoTagLiteralOutsideTheLexemeSeam")()
	root := moduleRoot(t)
	violations := scanAnalyserTags(t, root, root, false)
	if len(violations) > 0 {
		t.Fatalf("a part-of-speech tag is named outside %s/:\n  %s\n\n"+
			"The tag sets are the analyser's and turn into one boolean inside the seam. A tag "+
			"anywhere else is the stopword rule existing twice.",
			analyserSeamDir, strings.Join(violations, "\n  "))
	}
}

// TestTheAnalyserSeamWalkReachesBothModules is the guard against the anchors above passing
// because they scanned nothing. pkg/ is a separate Go module and the walk is a filesystem
// walk, so it is reached — but "is reached" is exactly the kind of claim that stops being
// true silently.
func TestTheAnalyserSeamWalkReachesBothModules(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheAnalyserSeamWalkReachesBothModules")()
	root := moduleRoot(t)
	seen := map[string]int{}
	walkModuleGoFiles(t, root, root, false, func(rel, _ string) {
		switch {
		case strings.HasPrefix(rel, "pkg/"):
			seen["pkg"]++
		case strings.HasPrefix(rel, analyserSeamDir+"/"):
			seen["seam"]++
		default:
			seen["root"]++
		}
	})
	if seen["pkg"] < 50 || seen["root"] < 100 || seen["seam"] < 3 {
		t.Fatalf("the analyser-seam walk saw %d files in pkg/, %d elsewhere in the root "+
			"module and %d under %s; it is not reaching what it claims to scan",
			seen["pkg"], seen["root"], seen["seam"], analyserSeamDir)
	}
}

// TestAnalyserSeamScannersDetectViolations is the self-test both anchors need, of the shape
// TestScannerDetectsViolation already provides for go-git: a scanner that silently matched
// nothing would make both greens meaningless.
//
// The fixtures live under internal/archlint/testdata, which the go tool ignores, so they
// never build and the module-wide scans above never see them.
func TestAnalyserSeamScannersDetectViolations(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnalyserSeamScannersDetectViolations")()
	root := moduleRoot(t)
	fixture := filepath.Join(root, "internal", "archlint", "testdata")

	if got := scanAnalyserImports(t, fixture, root, true); len(got) == 0 {
		t.Error("self-test: the import scanner failed to flag the deliberately-bad analyser " +
			"import fixture under testdata/")
	}
	if got := scanAnalyserTags(t, fixture, root, true); len(got) == 0 {
		t.Error("self-test: the tag scanner failed to flag the deliberately-bad tag-literal " +
			"fixture under testdata/")
	}
}
