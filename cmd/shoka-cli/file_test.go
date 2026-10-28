package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

func TestResolveDest(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestResolveDest")()
	cases := []struct {
		name                       string
		dest, flagNS, flagProj     string
		defNS, defProj             string
		wantNS, wantProj, wantPath string
		wantErr                    bool
	}{
		{
			name: "relative with flags",
			dest: "notes/foo.md", flagNS: "nsA", flagProj: "projA",
			wantNS: "nsA", wantProj: "projA", wantPath: "notes/foo.md",
		},
		{
			name: "relative with config defaults",
			dest: "foo.md", defNS: "nsD", defProj: "projD",
			wantNS: "nsD", wantProj: "projD", wantPath: "foo.md",
		},
		{
			name: "relative flags override defaults",
			dest: "foo.md", flagNS: "nsF", flagProj: "projF", defNS: "nsD", defProj: "projD",
			wantNS: "nsF", wantProj: "projF", wantPath: "foo.md",
		},
		{
			name: "relative no flags no defaults is error",
			dest: "foo.md", wantErr: true,
		},
		{
			name: "relative project missing is error",
			dest: "foo.md", flagNS: "nsA", wantErr: true,
		},
		{
			name:   "absolute splits ns project path",
			dest:   "/nsB/projB/dir/foo.md",
			wantNS: "nsB", wantProj: "projB", wantPath: "dir/foo.md",
		},
		{
			name:   "absolute single-segment path",
			dest:   "/nsB/projB/foo.md",
			wantNS: "nsB", wantProj: "projB", wantPath: "foo.md",
		},
		{
			name: "absolute with matching flags ok",
			dest: "/nsB/projB/foo.md", flagNS: "nsB", flagProj: "projB",
			wantNS: "nsB", wantProj: "projB", wantPath: "foo.md",
		},
		{
			name: "absolute with conflicting namespace flag is error",
			dest: "/nsB/projB/foo.md", flagNS: "nsC", wantErr: true,
		},
		{
			name: "absolute with conflicting project flag is error",
			dest: "/nsB/projB/foo.md", flagProj: "projC", wantErr: true,
		},
		{
			name: "absolute too few segments is error",
			dest: "/nsB/projB", wantErr: true,
		},
		{
			name: "absolute empty path segment is error",
			dest: "/nsB/projB/", wantErr: true,
		},
		{
			name: "absolute ns-project shaped path resolves positionally",
			// The B-47 counter-example: a path that itself looks like ns/project.
			dest:   "/nsA/projA/nsB/projB/foo.md",
			wantNS: "nsA", wantProj: "projA", wantPath: "nsB/projB/foo.md",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ns, proj, path, err := resolveDest(tc.dest, tc.flagNS, tc.flagProj, tc.defNS, tc.defProj)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want error, got ns=%q proj=%q path=%q", ns, proj, path)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if ns != tc.wantNS || proj != tc.wantProj || path != tc.wantPath {
				t.Fatalf("got ns=%q proj=%q path=%q; want ns=%q proj=%q path=%q",
					ns, proj, path, tc.wantNS, tc.wantProj, tc.wantPath)
			}
		})
	}
}

func TestResolveDestDir(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestResolveDestDir")()
	cases := []struct {
		name                      string
		dest, flagNS, flagProj    string
		defNS, defProj            string
		wantNS, wantProj, wantDir string
		wantErr                   bool
	}{
		{name: "absolute project root", dest: "/nsA/projA", wantNS: "nsA", wantProj: "projA", wantDir: ""},
		{name: "absolute project root with slash", dest: "/nsA/projA/", wantNS: "nsA", wantProj: "projA", wantDir: ""},
		{name: "absolute directory", dest: "/nsA/projA/docs/in", wantNS: "nsA", wantProj: "projA", wantDir: "docs/in"},
		{name: "absolute too short", dest: "/nsA", wantErr: true},
		{name: "absolute conflicting namespace flag", dest: "/nsA/projA/d", flagNS: "x", wantErr: true},
		{name: "relative directory with defaults", dest: "docs", defNS: "n", defProj: "p", wantNS: "n", wantProj: "p", wantDir: "docs"},
		{name: "relative dot is the project root", dest: ".", flagNS: "n", flagProj: "p", wantNS: "n", wantProj: "p", wantDir: ""},
		{name: "relative without ns/project", dest: "docs", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ns, proj, dir, err := resolveDestDir(tc.dest, tc.flagNS, tc.flagProj, tc.defNS, tc.defProj)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want error, got %q %q %q", ns, proj, dir)
				}
				return
			}
			if err != nil || ns != tc.wantNS || proj != tc.wantProj || dir != tc.wantDir {
				t.Fatalf("got %q %q %q err=%v; want %q %q %q", ns, proj, dir, err, tc.wantNS, tc.wantProj, tc.wantDir)
			}
		})
	}
}

func TestCollectUploads(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCollectUploads")()
	root := t.TempDir()
	for _, f := range []string{"d/a.md", "d/sub/b.json", "one.md"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, f)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := collectUploads([]string{filepath.Join(root, "d"), filepath.Join(root, "one.md")}, "in/here")
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, u := range got {
		paths = append(paths, u.path)
	}
	want := []string{"in/here/a.md", "in/here/sub/b.json", "in/here/one.md"}
	if strings.Join(paths, ",") != strings.Join(want, ",") {
		t.Fatalf("paths = %v, want %v", paths, want)
	}
	if at, _ := collectUploads([]string{filepath.Join(root, "one.md")}, ""); len(at) != 1 || at[0].path != "one.md" {
		t.Fatalf("project-root destination: %+v", at)
	}
	if _, err := collectUploads([]string{filepath.Join(root, "missing")}, "x"); err == nil {
		t.Fatal("a missing argument must be an error before anything is sent")
	}
	empty := filepath.Join(root, "empty")
	_ = os.Mkdir(empty, 0o700)
	if _, err := collectUploads([]string{empty}, "x"); err == nil {
		t.Fatal("a directory with no files must be an error, not a silent success")
	}
}

func TestUploadURL(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestUploadURL")()
	for endpoint, want := range map[string]string{
		"http://h:1/mcp":          "http://h:1",
		"http://h:1/mcp/":         "http://h:1",
		"http://h:1":              "http://h:1",
		"https://x.example/p/mcp": "https://x.example/p",
	} {
		base, err := uploadBase(endpoint)
		if err != nil || base != want {
			t.Fatalf("uploadBase(%q) = %q, %v; want %q", endpoint, base, err, want)
		}
	}
	if _, err := uploadBase("not a url"); err == nil {
		t.Fatal("a non-URL endpoint must be an error")
	}
	if got := uploadURL("http://h:1", "ns", "proj", "a dir/日本 語.md"); got != "http://h:1/upload/ns/proj/a%20dir/%E6%97%A5%E6%9C%AC%20%E8%AA%9E.md" {
		t.Fatalf("uploadURL = %s", got)
	}
}
