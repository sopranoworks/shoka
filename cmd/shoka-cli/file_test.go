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
		dest                       string
		locals                     []string
		wantNS, wantProj, wantPath string
		wantErr                    string // a substring of the error; "" means success
	}{
		{name: "absolute splits ns project path", dest: "/nsB/projB/dir/foo.md", locals: []string{"foo.md"},
			wantNS: "nsB", wantProj: "projB", wantPath: "dir/foo.md"},
		{name: "absolute single-segment path", dest: "/nsB/projB/foo.md", locals: []string{"x.md"},
			wantNS: "nsB", wantProj: "projB", wantPath: "foo.md"},
		{name: "a trailing slash makes the path a directory", dest: "/nsB/projB/dir/", locals: []string{"a/notes.md"},
			wantNS: "nsB", wantProj: "projB", wantPath: "dir/notes.md"},
		{name: "ns/project alone is the project root", dest: "/nsB/projB", locals: []string{"notes.md"},
			wantNS: "nsB", wantProj: "projB", wantPath: "notes.md"},
		{name: "a path that itself looks like ns/project resolves positionally", dest: "/nsA/projA/nsB/projB/foo.md", locals: []string{"foo.md"},
			wantNS: "nsA", wantProj: "projA", wantPath: "nsB/projB/foo.md"},
		{name: "relative is an error that shows the form", dest: "notes/foo.md", locals: []string{"foo.md"},
			wantErr: "the destination must be /<namespace>/<project>/<path>, e.g. shoka-cli file add foo.md /<namespace>/<project>/notes/foo.md"},
		{name: "a bare name is relative", dest: "foo.md", locals: []string{"foo.md"},
			wantErr: "e.g. shoka-cli file add foo.md /<namespace>/<project>/foo.md"},
		{name: "only a namespace", dest: "/nsB", locals: []string{"foo.md"},
			wantErr: "the destination must be /<namespace>/<project>/<path>"},
		{name: "empty project segment", dest: "/nsB//foo.md", locals: []string{"foo.md"},
			wantErr: "the destination must be /<namespace>/<project>/<path>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ns, proj, path, err := resolveDest(tc.dest, tc.locals)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want one containing %q (got ns=%q proj=%q path=%q)", err, tc.wantErr, ns, proj, path)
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
		dest                      string
		locals                    []string
		wantNS, wantProj, wantDir string
		wantErr                   string
	}{
		{name: "absolute project root", dest: "/nsA/projA", wantNS: "nsA", wantProj: "projA", wantDir: ""},
		{name: "absolute project root with slash", dest: "/nsA/projA/", wantNS: "nsA", wantProj: "projA", wantDir: ""},
		{name: "absolute directory", dest: "/nsA/projA/docs/in", wantNS: "nsA", wantProj: "projA", wantDir: "docs/in"},
		{name: "absolute directory with slash", dest: "/nsA/projA/docs/in/", wantNS: "nsA", wantProj: "projA", wantDir: "docs/in"},
		{name: "absolute too short", dest: "/nsA", wantErr: "the destination must be /<namespace>/<project>/<path>"},
		{name: "relative directory shows the form with the arguments filled in", dest: "docs", locals: []string{"a.md", "b.md"},
			wantErr: "e.g. shoka-cli file add a.md b.md /<namespace>/<project>/docs/ "},
		{name: "dot is relative too", dest: ".", locals: []string{"drafts"},
			wantErr: "e.g. shoka-cli file add drafts /<namespace>/<project>/ "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ns, proj, dir, err := resolveDestDir(tc.dest, tc.locals)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want one containing %q (got %q %q %q)", err, tc.wantErr, ns, proj, dir)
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
