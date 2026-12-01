package main

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	esbuild "github.com/evanw/esbuild/pkg/api"
	"github.com/sopranoworks/npmgo"
	"github.com/sopranoworks/npmgo/esbuildplugin"
)

func main() {
	root := repoRoot()
	if err := os.Chdir(root); err != nil {
		fmt.Fprintf(os.Stderr, "chdir to repo root: %v\n", err)
		os.Exit(1)
	}

	// `go run . -id` prints the build id of the tree and builds nothing (see buildID).
	if len(os.Args) > 1 && os.Args[1] == "-id" {
		id, err := buildID()
		if err != nil {
			fmt.Fprintf(os.Stderr, "build id: %v\n", err)
			os.Exit(1)
		}
		fmt.Println(id)
		return
	}

	fmt.Println("build/frontend: caching npm packages...")
	index, err := npmgo.CachePackages(npmgo.Options{
		LockfilePath: "package-lock.json",
		CacheOnly:    true,
		Logf:         func(format string, args ...any) { fmt.Printf(format+"\n", args...) },
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "npmgo: %v\n", err)
		os.Exit(1)
	}

	// npmgo caches what the lock says to download and SKIPS the entries that are local files
	// (`file:web/vendor/...`): the vendored @shoka/web-core is one. Left alone, the bundler finds
	// it nowhere in the index and falls back to whatever node_modules/ the working tree happens to
	// hold, which is whatever the last `npm install` left there. That made a build from a fresh
	// clone fail, and a build from a tree whose lock had moved on serve the OLD web-core
	// (2026-12-01: the operator's rebuilt server still showed the dialog 1.3.0 removed). The
	// local tarballs the lock names go into the index here, checked against the lock's integrity.
	if err := addLocalTarballs(index, "package-lock.json"); err != nil {
		fmt.Fprintf(os.Stderr, "local packages: %v\n", err)
		os.Exit(1)
	}

	id, err := buildID()
	if err != nil {
		fmt.Fprintf(os.Stderr, "build id: %v\n", err)
		os.Exit(1)
	}

	if err := os.RemoveAll("server/dist"); err != nil {
		fmt.Fprintf(os.Stderr, "clean server/dist: %v\n", err)
		os.Exit(1)
	}
	if err := os.MkdirAll("server/dist/assets", 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "mkdir server/dist: %v\n", err)
		os.Exit(1)
	}

	fmt.Println("build/frontend: bundling with esbuild...")
	result := esbuild.Build(esbuild.BuildOptions{
		EntryPoints:       []string{"web/src/main.tsx"},
		Bundle:            true,
		Outdir:            "server/dist",
		Splitting:         true,
		Format:            esbuild.FormatESModule,
		MinifyWhitespace:  true,
		MinifySyntax:      true,
		MinifyIdentifiers: true,
		Metafile:          true,
		Write:             true,
		Plugins: []esbuild.Plugin{
			compatPlugin(),
			esbuildplugin.New(index),
		},
		Loader: map[string]esbuild.Loader{
			".module.css": esbuild.LoaderLocalCSS,
			".css":        esbuild.LoaderCSS,
			".svg":        esbuild.LoaderFile,
			".png":        esbuild.LoaderFile,
		},
		JSX:             esbuild.JSXAutomatic,
		JSXImportSource: "react",
		EntryNames:      "assets/[name]-[hash]",
		ChunkNames:      "assets/[name]-[hash]",
		AssetNames:      "assets/[name]-[hash]",
		Define: map[string]string{
			"process.env.NODE_ENV": `"production"`,
		},
	})

	if len(result.Errors) > 0 {
		for _, e := range result.Errors {
			loc := ""
			if e.Location != nil {
				loc = fmt.Sprintf("%s:%d:%d: ", e.Location.File, e.Location.Line, e.Location.Column)
			}
			fmt.Fprintf(os.Stderr, "esbuild: %s%s\n", loc, e.Text)
		}
		os.Exit(1)
	}

	if err := noPackageFromDisk(result.Metafile); err != nil {
		fmt.Fprintf(os.Stderr, "esbuild: %v\n", err)
		os.Exit(1)
	}

	if err := writeIndexHTML(result.Metafile, id); err != nil {
		fmt.Fprintf(os.Stderr, "index.html: %v\n", err)
		os.Exit(1)
	}

	fmt.Println("build/frontend: done")
}

// compatPlugin resolves react-markdown/vfile's Node.js subpath imports
// (#-prefixed), identical to GitCote's build/frontend. @shoka/web-core itself
// is resolved from the lockfile by esbuildplugin (npmgo) — no hand-written
// alias — exactly the way GitCote's own embed build resolves it.
func compatPlugin() esbuild.Plugin {
	subpathImports := map[string]string{
		"#minpath": "vfile/lib/minpath.browser.js",
		"#minproc": "vfile/lib/minproc.browser.js",
		"#minurl":  "vfile/lib/minurl.browser.js",
	}

	return esbuild.Plugin{
		Name: "compat",
		Setup: func(build esbuild.PluginBuild) {
			build.OnResolve(esbuild.OnResolveOptions{Filter: `^#`}, func(args esbuild.OnResolveArgs) (esbuild.OnResolveResult, error) {
				if target, ok := subpathImports[args.Path]; ok {
					return esbuild.OnResolveResult{Path: target, Namespace: "npmgo"}, nil
				}
				return esbuild.OnResolveResult{}, nil
			})
		},
	}
}

type metafile struct {
	Inputs  map[string]json.RawMessage `json:"inputs"`
	Outputs map[string]metaOutput      `json:"outputs"`
}

// noPackageFromDisk fails the build when any input came out of a node_modules directory on
// disk. Every package of the bundle comes from the lock (npmgo's index); one found on disk is
// one the lock did not name, or named at another version, and the bundle would not be the
// tree's.
func noPackageFromDisk(metaJSON string) error {
	var meta metafile
	if err := json.Unmarshal([]byte(metaJSON), &meta); err != nil {
		return fmt.Errorf("parse metafile: %w", err)
	}
	var bad []string
	for in := range meta.Inputs {
		if strings.Contains(in, "node_modules/") {
			bad = append(bad, in)
		}
	}
	if len(bad) == 0 {
		return nil
	}
	sort.Strings(bad)
	if len(bad) > 5 {
		bad = append(bad[:5], "...")
	}
	return fmt.Errorf("the bundle took packages from a node_modules directory on disk, not from package-lock.json: %s", strings.Join(bad, ", "))
}

// addLocalTarballs puts the local tarballs the lock names (resolved "file:<path>") into the index
// under their import name, after checking each against the lock's integrity.
func addLocalTarballs(idx *npmgo.PackageIndex, lockPath string) error {
	raw, err := os.ReadFile(lockPath)
	if err != nil {
		return err
	}
	var lock struct {
		Packages map[string]struct {
			Version   string `json:"version"`
			Resolved  string `json:"resolved"`
			Integrity string `json:"integrity"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(raw, &lock); err != nil {
		return fmt.Errorf("parse %s: %w", lockPath, err)
	}
	for key, p := range lock.Packages {
		if !strings.HasPrefix(p.Resolved, "file:") || !strings.HasSuffix(p.Resolved, ".tgz") {
			continue
		}
		name := key[strings.LastIndex(key, "node_modules/")+len("node_modules/"):]
		tgz, err := filepath.Abs(strings.TrimPrefix(p.Resolved, "file:"))
		if err != nil {
			return err
		}
		data, err := os.ReadFile(tgz)
		if err != nil {
			return fmt.Errorf("%s: the lock names %s: %w", name, p.Resolved, err)
		}
		algo, want, ok := strings.Cut(p.Integrity, "-")
		if !ok || algo != "sha512" {
			return fmt.Errorf("%s: the lock gives no sha512 integrity for %s", name, p.Resolved)
		}
		sum := sha512.Sum512(data)
		if got := base64.StdEncoding.EncodeToString(sum[:]); got != want {
			return fmt.Errorf("%s: %s is not the tarball the lock names (integrity %s, lock %s)", name, p.Resolved, "sha512-"+got, p.Integrity)
		}
		idx.Packages[name] = npmgo.CachedPackage{Name: name, Version: p.Version, TarballPath: tgz, Integrity: p.Integrity}
		fmt.Printf("  ✓ %s@%s (local %s)\n", name, p.Version, p.Resolved)
	}
	return nil
}

// buildID names the inputs of a frontend build: the lock, web/package.json, every file under
// web/src and every local tarball the lock names, each by content. It is written into the served
// index.html (<meta name="shoka-frontend-build">), and `go run . -id` prints it for the tree as
// it is now, so a served page can be compared with the tree it is said to be built from.
func buildID() (string, error) {
	var lines []string
	add := func(path string) error {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		lines = append(lines, filepath.ToSlash(path)+" "+hex.EncodeToString(sum[:]))
		return nil
	}
	for _, f := range []string{"package-lock.json", "web/package.json"} {
		if err := add(f); err != nil {
			return "", err
		}
	}
	if err := filepath.WalkDir("web/src", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		return add(path)
	}); err != nil {
		return "", err
	}
	tgz, err := filepath.Glob("web/vendor/*.tgz")
	if err != nil {
		return "", err
	}
	for _, f := range tgz {
		if err := add(f); err != nil {
			return "", err
		}
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:]), nil
}

type metaOutput struct {
	EntryPoint string `json:"entryPoint,omitempty"`
	CSSBundle  string `json:"cssBundle,omitempty"`
}

func writeIndexHTML(metaJSON, id string) error {
	var meta metafile
	if err := json.Unmarshal([]byte(metaJSON), &meta); err != nil {
		return fmt.Errorf("parse metafile: %w", err)
	}

	var jsPath, cssPath string
	for outPath, out := range meta.Outputs {
		if out.EntryPoint == "web/src/main.tsx" {
			jsPath = "/" + strings.TrimPrefix(outPath, "server/dist/")
			if out.CSSBundle != "" {
				cssPath = "/" + strings.TrimPrefix(out.CSSBundle, "server/dist/")
			}
			break
		}
	}
	if jsPath == "" {
		return fmt.Errorf("entry point web/src/main.tsx not found in metafile outputs")
	}

	var cssTag string
	if cssPath != "" {
		cssTag = fmt.Sprintf("\n    <link rel=\"stylesheet\" crossorigin href=\"%s\">", cssPath)
	}

	html := fmt.Sprintf(`<!doctype html>
<html lang="en">
  <head>
    <meta charset="UTF-8" />
    <meta name="viewport" content="width=device-width, initial-scale=1.0, viewport-fit=cover" />
    <meta name="color-scheme" content="dark light" />
    <meta name="shoka-frontend-build" content="%s" />
    <title>Shoka</title>
    <script type="module" crossorigin src="%s"></script>%s
  </head>
  <body>
    <div id="root"></div>
  </body>
</html>
`, id, jsPath, cssTag)

	return os.WriteFile("server/dist/index.html", []byte(html), 0o644)
}

func repoRoot() string {
	dir, _ := os.Getwd()
	for {
		if _, err := os.Stat(filepath.Join(dir, "package-lock.json")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return filepath.Join("..", "..")
}
