package archlint

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// ONE READING OF A SCOPE STRING, AND IT IS pkg/authz'S.
//
// On 2026-12-01 an operator entered `*:rw`. The form's own check read it as the namespace `*`
// (which does not exist), something turned it into `:rw` (which is not in the grammar), that was
// stored and issued, and enforcement refused list_projects: three readings of one string, three
// answers (directives/2026-12-01-shoka-cli-global-https.md). The remedy is that nothing outside
// pkg/authz reads one: it asks pkg/authz (Go) or the server (the Web UI), and this test fails
// when a second reading appears.
//
// What it looks for is the SHAPE a reading takes, in the places the first inventory found them:
//
//   - Go: a string function (split, cut, prefix/suffix test, index, contains) whose arguments
//     are a scope separator or a level or the `namespace:` prefix, or whose subject is named
//     for a scope and whose separator is "," or ":".
//   - TypeScript/TSX (web/src, and the sources of the vendored @shoka/web-core that the Web UI
//     is built from): the same, in the JavaScript spellings, plus a comparison of an
//     already-split piece with a level word.
//
// A reading that is not one of those shapes is not found here; that is the limit of a shape.
// What it covers is the way every copy to date was written.

// scopeShapes are the Go shapes. Each is applied to one line of code (comments are removed first).
var goScopeShapes = []*regexp.Regexp{
	// strings.HasPrefix(x, "namespace:"), strings.TrimSuffix(x, ":rw"), strings.Cut(x, ":") ...
	regexp.MustCompile(`strings\.(HasPrefix|HasSuffix|TrimPrefix|TrimSuffix|Split|SplitN|Cut|CutPrefix|CutSuffix|Index|LastIndex|Contains)\([^)]*"(namespace:|\*:|:admin|:rw|:r)"`),
	// a level word written as a suffix: ":admin" ":rw" ":r"
	regexp.MustCompile(`"(:admin|:rw|:r)"`),
	// splitting something named for a scope on the scope separators
	regexp.MustCompile(`(?i)strings\.(Split|SplitN|Cut|Fields)[A-Za-z]*\([^)]*scope[^)]*"[,:]"`),
	// the grant forms themselves
	regexp.MustCompile(`"namespace:"`),
}

// tsScopeShapes are the TypeScript/TSX shapes.
var tsScopeShapes = []*regexp.Regexp{
	regexp.MustCompile(`(startsWith|endsWith|indexOf|includes|slice|split)\(\s*['"\x60](namespace:|\*:|:admin|:rw|:r)['"\x60]`),
	regexp.MustCompile(`['"\x60](:admin|:rw|:r)['"\x60]`),
	regexp.MustCompile(`\(admin\|rw\|r\)`),
	regexp.MustCompile(`['"\x60]namespace:['"\x60]`),
	// splitting or walking a scope on its separators
	regexp.MustCompile(`(?i)scope[A-Za-z]*\.split\(\s*['"\x60][,:]['"\x60]\s*\)`),
	regexp.MustCompile(`\.split\(\s*['"\x60][,:]['"\x60]\s*\)`),
	regexp.MustCompile(`\[[a-zA-Z]+\]\s*===\s*['"\x60],['"\x60]`),
}

// allowedScopeReaders are the places outside pkg/authz that read a string called a scope that is
// NOT an access scope. Each says why; an entry is a decision, and the list is checked for stale
// entries.
var allowedScopeReaders = map[string]string{
	"internal/storage/snapshot_fanout.go": "the BACKUP scope: which namespaces a snapshot cycle covers (\"all\" or \"namespace:<ns>\"), a different grammar from an access scope",
	"internal/config/config.go":           "validates that same backup scope without importing storage (config stays dependency-light)",
}

// codeOf removes comments from one line of Go or TypeScript so a comment that names a shape is not
// one. Strings are kept (the shapes are in them).
func codeOf(line string) string {
	if i := strings.Index(line, "//"); i >= 0 {
		// A "//" inside a string literal (a URL) would be cut too; the shapes never contain one,
		// and what is cut is only what follows it.
		return line[:i]
	}
	return line
}

type scopeFinding struct {
	file string
	line int
	text string
}

func findShapes(file string, body string, shapes []*regexp.Regexp) []scopeFinding {
	var out []scopeFinding
	inBlock := false
	for n, raw := range strings.Split(body, "\n") {
		line := raw
		if inBlock {
			if i := strings.Index(line, "*/"); i >= 0 {
				inBlock = false
				line = line[i+2:]
			} else {
				continue
			}
		}
		if i := strings.Index(line, "/*"); i >= 0 {
			if j := strings.Index(line[i:], "*/"); j >= 0 {
				line = line[:i] + line[i+j+2:]
			} else {
				inBlock = true
				line = line[:i]
			}
		}
		code := codeOf(line)
		if strings.HasPrefix(strings.TrimSpace(raw), "*") || strings.HasPrefix(strings.TrimSpace(raw), "//") {
			continue
		}
		for _, re := range shapes {
			if re.MatchString(code) {
				out = append(out, scopeFinding{file: file, line: n + 1, text: strings.TrimSpace(code)})
				break
			}
		}
	}
	return out
}

func TestOnlyPkgAuthzReadsAScopeString_Go(t *testing.T) {
	root := moduleRoot(t)
	used := map[string]bool{}
	var found []scopeFinding
	for _, mod := range []string{root, filepath.Join(root, "pkg")} {
		err := filepath.WalkDir(mod, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				switch d.Name() {
				case "node_modules", ".git", "testdata", ".trash", "vendor":
					return filepath.SkipDir
				}
				if rel == "pkg/authz" {
					return filepath.SkipDir // the one definition
				}
				if mod == root && rel == "pkg" {
					return filepath.SkipDir // its own module, walked next
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			// The orchestrator's and the test tree's own words about scopes (test scope names,
			// "hermetic") are not access scopes and carry none of these shapes.
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, f := range findShapes(rel, string(b), goScopeShapes) {
				if _, ok := allowedScopeReaders[rel]; ok {
					used[rel] = true
					continue
				}
				found = append(found, f)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range found {
		t.Errorf("%s:%d reads a scope string outside pkg/authz: %s\n\tcall authz.Parse (or a function built on it) instead; the grammar has one definition", f.file, f.line, f.text)
	}
	for file, why := range allowedScopeReaders {
		if !used[file] {
			t.Errorf("allowedScopeReaders lists %s (%s) but it no longer carries any of the shapes; remove the entry", file, why)
		}
	}
}

// The Web UI: web/src, and the sources of the web-core tarball it is built from.
func TestOnlyPkgAuthzReadsAScopeString_WebUI(t *testing.T) {
	root := moduleRoot(t)
	var found []scopeFinding
	scanTS := func(rel, body string) {
		if strings.HasSuffix(rel, ".test.ts") || strings.HasSuffix(rel, ".test.tsx") || strings.Contains(rel, ".spec.") {
			return
		}
		found = append(found, findShapes(rel, body, tsScopeShapes)...)
	}
	err := filepath.WalkDir(filepath.Join(root, "web", "src"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if strings.HasSuffix(path, ".ts") || strings.HasSuffix(path, ".tsx") {
			b, rerr := os.ReadFile(path)
			if rerr != nil {
				return rerr
			}
			rel, _ := filepath.Rel(root, path)
			scanTS(filepath.ToSlash(rel), string(b))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	tgz, _ := filepath.Glob(filepath.Join(root, "web", "vendor", "shoka-web-core-*.tgz"))
	if len(tgz) != 1 {
		t.Fatalf("web/vendor holds %d web-core tarballs, want exactly one: %v", len(tgz), tgz)
	}
	f, err := os.Open(tgz[0])
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	scanned := 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag != tar.TypeReg || !(strings.HasSuffix(h.Name, ".ts") || strings.HasSuffix(h.Name, ".tsx")) {
			continue
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		scanned++
		scanTS(filepath.Base(tgz[0])+":"+h.Name, string(b))
	}
	if scanned < 50 {
		t.Fatalf("scanned %d sources of %s; the tarball's layout changed and this test is looking at nothing", scanned, tgz[0])
	}
	for _, f := range found {
		t.Errorf("%s:%d reads a scope string in the Web UI: %s\n\tthe page keeps no grammar: ask the server (SCOPE_ANALYZE, SCOPE_COMPLETE)", f.file, f.line, f.text)
	}
}

// The shapes find the copies that existed: each of these is a line from one of them (the first
// four are Go and TypeScript as they stood before 2026-12-01), and none of the lines that follow
// them is a reading.
func TestTheScopeShapesFindTheKnownCopies(t *testing.T) {
	cases := []struct {
		lang string
		line string
	}{
		{"go", `for _, raw := range strings.Split(u.Scope, ",") {`},
		{"go", `case strings.HasPrefix(s, "namespace:"):`},
		{"go", `for _, s := range []string{":admin", ":rw", ":r"} {`},
		{"go", `if strings.HasSuffix(tok, ":rw") {`},
		{"ts", `if (g.startsWith('namespace:')) {`},
		{"ts", `const lvlMatch = rest.match(/:(admin|rw|r)$/)`},
		{"ts", `for (const s of [':admin', ':rw', ':r']) {`},
		{"ts", `for (const raw of s.split(',')) {`},
		{"ts", `const parts = body.split(':')`},
	}
	for _, c := range cases {
		shapes := goScopeShapes
		if c.lang == "ts" {
			shapes = tsScopeShapes
		}
		if len(findShapes("x", c.line, shapes)) == 0 {
			t.Errorf("the %s shapes do not find %q", c.lang, c.line)
		}
	}
	for _, line := range []string{
		`// strings.Split(scope, ",") is what the old code did`,
		`/* "namespace:" */ x := 1`,
		`scope, err := authz.Parse(p.Scope)`,
		`parts := strings.Split(path, "/")`,
		`return authz.Authorize(p.Scope, ns, proj, authz.LevelRead)`,
	} {
		if got := findShapes("x", line, goScopeShapes); len(got) != 0 {
			t.Errorf("%q is not a reading of a scope but was found: %v", line, got)
		}
	}
}
