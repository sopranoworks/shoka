package main

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/sopranoworks/shoka/internal/clientconfig"
	"github.com/sopranoworks/shoka/pkg/mcpclient"
)

// cmdFile dispatches the `file` subcommand group. Today it has one member, `add`.
func cmdFile(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("file: a subcommand is required (add)")
	}
	switch args[0] {
	case "add":
		return cmdFileAdd(args[1:])
	default:
		return fmt.Errorf("unknown file subcommand %q (expected: add)", args[0])
	}
}

// upload is one local file and the in-project path it goes to.
type upload struct {
	local string
	path  string
	size  int64
}

// uploadResult is the server's JSON reply to one PUT /upload/…, whatever the status.
type uploadResult struct {
	Path        string `json:"path"`
	ETag        string `json:"etag"`
	CurrentETag string `json:"current_etag"`
	Message     string `json:"message"`
}

// cmdFileAdd puts LOCAL files into Shoka, byte-faithful, over the server's upload route
// (PUT /upload/<namespace>/<project>/<path>, the Web UI's drag-and-drop add reached over
// plain HTTP) — not through the MCP endpoint, whose 4 MiB request cap bounded every file
// when this sent base64 inside a write_file call. The body is the file itself, streamed
// from disk; nothing is encoded. It carries NO Shoka judgement: the format allowlist and
// the refusal to overwrite are the server's.
//
// Forms (<dest> is a Shoka address, see resolveDest / resolveDestDir):
//
//	file add <file> <dest>            one file, <dest> is its path (today's form)
//	file add <dir>  <dest-dir>        the directory's tree, to the same relative paths under <dest-dir>
//	file add <file-or-dir>... <dest-dir>   more than two arguments: the last is the directory
//
// An existing name is refused unless --overwrite is given, as the Web UI asks before
// replacing; with it the file is resent with the current etag as If-Match.
func cmdFileAdd(args []string) error {
	fs := flagSetFor("file add")
	env := fs.String("env", clientconfig.DefaultEnvironment, "environment name (selects the instance)")
	ns := fs.String("namespace", "", "namespace for a relative destination (overrides the config default)")
	proj := fs.String("project", "", "project for a relative destination (overrides the config default)")
	overwrite := fs.Bool("overwrite", false, "replace a file that already exists at the destination (default: refuse, as the Web UI does until confirmed)")
	if err := fs.Parse(args); err != nil {
		if isHelp(err) {
			return nil
		}
		return err
	}
	rest := fs.Args()
	if len(rest) < 2 {
		return fmt.Errorf("file add needs at least a local path and a destination; see `shoka-cli help file add`")
	}

	cfg, err := clientconfig.Load(*env)
	if err != nil {
		return err
	}
	if cfg.Token == "" {
		return fmt.Errorf("no token stored for environment %q; run `shoka-cli auth` first", *env)
	}

	// Resolve the destination and list the files BEFORE sending any, so an addressing or
	// reading error is reported without side effects.
	locals, dest := rest[:len(rest)-1], rest[len(rest)-1]
	oneFile := false
	if len(locals) == 1 {
		st, err := os.Stat(locals[0])
		if err != nil {
			return fmt.Errorf("read local file: %w", err)
		}
		oneFile = !st.IsDir()
	}
	var rNS, rProj, rPath string
	var ups []upload
	if oneFile {
		rNS, rProj, rPath, err = resolveDest(dest, *ns, *proj, cfg.DefaultNamespace, cfg.DefaultProject)
		if err != nil {
			return err
		}
		st, serr := os.Stat(locals[0])
		if serr != nil {
			return fmt.Errorf("read local file: %w", serr)
		}
		ups = []upload{{local: locals[0], path: rPath, size: st.Size()}}
	} else {
		rNS, rProj, rPath, err = resolveDestDir(dest, *ns, *proj, cfg.DefaultNamespace, cfg.DefaultProject)
		if err != nil {
			return err
		}
		if ups, err = collectUploads(locals, rPath); err != nil {
			return err
		}
	}

	base, err := uploadBase(cfg.Endpoint)
	if err != nil {
		return err
	}
	// A redirect would turn the PUT into something else; the route is mounted at the root
	// of the listener the endpoint names, so one is a misconfiguration to show, not follow.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	failed := 0
	for _, u := range ups {
		replaced, err := putFile(client, base, cfg.Token, rNS, rProj, u, *overwrite)
		if err != nil {
			failed++
			fmt.Fprintf(stderr, "not added: %s -> %s/%s/%s: %v\n", u.local, rNS, rProj, u.path, err)
			continue
		}
		// One line per file, naming where it landed (B-47: the location must be unambiguous):
		// `added ns/proj/path (1,204 bytes)`, or `replaced …` when --overwrite replaced one.
		verb := "added"
		if replaced {
			verb = "replaced"
		}
		fmt.Fprintf(stdout, "%s %s/%s/%s (%s)\n", verb, rNS, rProj, u.path, byteCount(u.size))
	}
	if failed > 0 {
		if len(ups) == 1 {
			return fmt.Errorf("the file was not added")
		}
		return fmt.Errorf("%d of %d files were not added", failed, len(ups))
	}
	return nil
}

// collectUploads lists what a multi-argument or directory `file add` sends: a file goes to
// <destDir>/<its base name>; a directory contributes every regular file in its tree at the
// same relative path under <destDir>. Symbolic links to files are followed, other special
// files skipped. An unreadable argument is an error before anything is sent.
func collectUploads(locals []string, destDir string) ([]upload, error) {
	var ups []upload
	for _, l := range locals {
		st, err := os.Stat(l)
		if err != nil {
			return nil, fmt.Errorf("read local file: %w", err)
		}
		if !st.IsDir() {
			ups = append(ups, upload{local: l, path: joinDest(destDir, filepath.Base(l)), size: st.Size()})
			continue
		}
		err = filepath.WalkDir(l, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			fst, err := os.Stat(p)
			if err != nil || !fst.Mode().IsRegular() {
				return nil
			}
			rel, err := filepath.Rel(l, p)
			if err != nil {
				return err
			}
			ups = append(ups, upload{local: p, path: joinDest(destDir, filepath.ToSlash(rel)), size: fst.Size()})
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("read local directory %s: %w", l, err)
		}
	}
	if len(ups) == 0 {
		return nil, fmt.Errorf("nothing to add: no files in %s", strings.Join(locals, ", "))
	}
	return ups, nil
}

func joinDest(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

// uploadBase turns the configured MCP endpoint into the base the upload route hangs off:
// the endpoint's scheme, host and any path in front of its final "/mcp".
func uploadBase(endpoint string) (string, error) {
	if err := mcpclient.ValidateEndpoint(endpoint); err != nil {
		return "", fmt.Errorf("%w; run `shoka-cli auth --endpoint URL` again", err)
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", fmt.Errorf("the configured endpoint %q is not a URL; run `shoka-cli auth` again", endpoint)
	}
	u.Path = strings.TrimSuffix(strings.TrimSuffix(u.Path, "/"), "/mcp")
	u.RawPath, u.RawQuery, u.Fragment = "", "", ""
	return u.String(), nil
}

// uploadURL is base + the route + the escaped address.
func uploadURL(base, ns, proj, p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return base + "/upload/" + url.PathEscape(ns) + "/" + url.PathEscape(proj) + "/" + strings.Join(segs, "/")
}

// putFile sends one file and reports whether it replaced one. A name that exists comes back
// 409 with the file's current etag; with overwrite the file is sent again with that etag as
// If-Match.
func putFile(client *http.Client, base, token, ns, proj string, u upload, overwrite bool) (replaced bool, err error) {
	res, err := putOnce(client, uploadURL(base, ns, proj, u.path), token, u.local, "")
	if err != nil {
		return false, err
	}
	if res.status == http.StatusConflict && res.CurrentETag != "" {
		if !overwrite {
			return false, fmt.Errorf("a file already exists at that path; pass --overwrite to replace it")
		}
		replaced = true
		if res, err = putOnce(client, uploadURL(base, ns, proj, u.path), token, u.local, res.CurrentETag); err != nil {
			return false, err
		}
	}
	if res.status != http.StatusOK {
		return false, fmt.Errorf("the server refused it (%d): %s", res.status, res.Message)
	}
	return replaced, nil
}

type putResult struct {
	uploadResult
	status int
}

// putOnce streams the file as the request body (its length known, nothing read into
// memory or encoded) and reads the JSON reply.
func putOnce(client *http.Client, target, token, local, ifMatch string) (putResult, error) {
	f, err := os.Open(local)
	if err != nil {
		return putResult{}, fmt.Errorf("read local file: %w", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return putResult{}, fmt.Errorf("read local file: %w", err)
	}
	req, err := http.NewRequest(http.MethodPut, target, f)
	if err != nil {
		return putResult{}, err
	}
	req.ContentLength = st.Size()
	if st.Size() == 0 {
		req.Body = http.NoBody
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/octet-stream")
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	resp, err := client.Do(req)
	if err != nil {
		return putResult{}, fmt.Errorf("upload: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	out := putResult{status: resp.StatusCode}
	if err := json.Unmarshal(raw, &out.uploadResult); err != nil {
		// Not the route's JSON: an auth failure from the listener, a proxy, a redirect.
		out.Message = strings.TrimSpace(string(raw))
		if out.Message == "" {
			out.Message = http.StatusText(resp.StatusCode)
		}
	}
	return out, nil
}

// resolveDest applies the B-47 address grammar to a destination, filling the
// upload route's namespace, project and path.
//
//   - An ABSOLUTE dest (leading "/") is /namespace/project/path: the first two
//     root-anchored segments are namespace and project, the remainder is the
//     in-project path. It carries ns/project itself, so the flags are not
//     consulted — a flag that CONFLICTS with the absolute dest is an error
//     (ambiguous addressing is never silently resolved; B-37/B-47).
//   - A RELATIVE dest (no leading "/") is an in-project path; ns/project come from
//     the flags, else the config defaults. If neither supplies them it is an
//     explicit error — never a silent "default" normalisation (B-37/B-47).
func resolveDest(dest, flagNS, flagProj, defNS, defProj string) (ns, proj, path string, err error) {
	if strings.HasPrefix(dest, "/") {
		segs := strings.SplitN(strings.TrimPrefix(dest, "/"), "/", 3)
		if len(segs) < 3 || segs[0] == "" || segs[1] == "" || segs[2] == "" {
			return "", "", "", fmt.Errorf("absolute destination must be /namespace/project/path, got %q", dest)
		}
		ns, proj, path = segs[0], segs[1], segs[2]
		if flagNS != "" && flagNS != ns {
			return "", "", "", fmt.Errorf("conflicting namespace: absolute destination names %q but --namespace is %q", ns, flagNS)
		}
		if flagProj != "" && flagProj != proj {
			return "", "", "", fmt.Errorf("conflicting project: absolute destination names %q but --project is %q", proj, flagProj)
		}
		return ns, proj, path, nil
	}

	ns = firstNonEmpty(flagNS, defNS)
	proj = firstNonEmpty(flagProj, defProj)
	if ns == "" || proj == "" {
		return "", "", "", fmt.Errorf("relative destination %q needs a namespace and project: pass --namespace/--project or set default_namespace/default_project in the client config (no silent \"default\")", dest)
	}
	return ns, proj, dest, nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// resolveDestDir is resolveDest for a destination that is a DIRECTORY (a directory or
// several files are being added): an absolute /namespace/project[/dir] or a relative
// in-project directory, with "." or "" meaning the project root. The returned path is ""
// at the project root.
func resolveDestDir(dest, flagNS, flagProj, defNS, defProj string) (ns, proj, dir string, err error) {
	if strings.HasPrefix(dest, "/") {
		segs := strings.SplitN(strings.TrimPrefix(dest, "/"), "/", 3)
		if len(segs) < 2 || segs[0] == "" || segs[1] == "" {
			return "", "", "", fmt.Errorf("absolute destination must be /namespace/project[/dir], got %q", dest)
		}
		ns, proj = segs[0], segs[1]
		if flagNS != "" && flagNS != ns {
			return "", "", "", fmt.Errorf("conflicting namespace: absolute destination names %q but --namespace is %q", ns, flagNS)
		}
		if flagProj != "" && flagProj != proj {
			return "", "", "", fmt.Errorf("conflicting project: absolute destination names %q but --project is %q", proj, flagProj)
		}
		if len(segs) == 3 {
			dir = path.Clean(segs[2])
		}
	} else {
		ns = firstNonEmpty(flagNS, defNS)
		proj = firstNonEmpty(flagProj, defProj)
		if ns == "" || proj == "" {
			return "", "", "", fmt.Errorf("relative destination %q needs a namespace and project: pass --namespace/--project or set default_namespace/default_project in the client config (no silent \"default\")", dest)
		}
		dir = path.Clean(dest)
	}
	if dir == "." || dir == "/" {
		dir = ""
	}
	return ns, proj, dir, nil
}
