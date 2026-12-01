package config

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/configload"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
	yaml "go.yaml.in/yaml/v4"
)

// THE CONFIGURATION DOCUMENTS ARE HELD TO WHAT THE LOADER READS
// (directives/2026-11-23-configuration-documents.md §3).
//
// On 2026-11-23 the operator built main and started Shoka, and shoka.example.yaml and the
// README no longer said what the librarian's settings were: earlier reports had said the
// documents were updated, and later changes (the composed answer's removal above all) made
// them untrue again. A document is not kept true by a report that says it was; it is kept
// true by a test that fails the day it is not.
//
// # How the test learns the loader's keys: from the code
//
// loaderKeys walks the type of Config with reflect and reads the `yaml` tag of every field,
// descending into nested structs and into the element type of a slice. A tag is not a taste
// judgement; it is what makes a key settable, because decoding is strict (Load, through
// configload.Decode: KnownFields(true)) and a field with no tag cannot be written in a file
// at all. So the tagged set IS the configurable surface and no list is kept beside it. A
// field added to any section struct is in the set on the next run; a field deleted is out.
//
// # What a document must be
//
// A FULL sample (shoka.example.yaml, the packaged /etc/shoka/shoka.yaml):
//
//  1. loads with Load (strict decoding + defaults + Validate) exactly as written;
//  2. names EVERY key the loader reads, as a live key, with its default or an example of
//     the value, except the two deprecated migration keys it must not offer
//     (undocumentedByDesign);
//  3. names NO key the loader does not read - an unknown or removed key is a strict-decode
//     error, so this is held by (1) and by the uncommented reading below;
//  4. has nothing commented out EXCEPT the two marked blocks (below).
//
// A FIXTURE (a test harness's template) must strict-load with its placeholder filled.
//
// # The two commented blocks, and why they are the only ones
//
// A comment that begins `# >>> name` and ends `# <<< name` is a block of configuration that is
// shown and not live, for a reason the test knows by name (commentedBlocks):
//
//   - chat-role: the chat endpoint's keys. Since 340943a3 they are read only by the writer of
//     a chat-wire ranking judge (rerank_provider anthropic|openai|gemini), so the example
//     must not present them as a section an operator fills in. They are shown, commented,
//     with one line saying so.
//   - webhook-element: the element of the `webhooks` list. A list has no default element, and
//     a live one would POST to a stranger's URL on every write.
//
// The reading of a document is the text with those blocks UNCOMMENTED, so the keys inside
// them count as named and are decoded strictly too (a chat key renamed in the loader breaks
// the block). Any other comment line that is a `key: value` of a key the loader reads is a
// commented-out setting and fails: "nothing else commented out".

// undocumentedByDesign: keys the loader still reads and the example must not offer. An entry
// is correct only for a key that must exist and must not be offered.
var undocumentedByDesign = map[string]string{
	"server.mcp.oauth.consent_credential": "DEPRECATED (B-71 Stage 2e): read once to migrate a not-yet-seeded " +
		"deployment, then ignored with a startup warning; a sample is copied, and this is a key to delete.",
	"server.mcp.oauth.trusted_client_metadata_domains": "DEPRECATED (B-71 Stage 2e), same as consent_credential.",
}

// commentedBlocks: block name -> the keys it shows, and why it is commented. The key set of
// a block is a statement about what the block is (the chat role's keys are the ones
// libconfig.Owner.Resolve hands the chat writer), so it is declared here and compared to
// what the block holds.
var commentedBlocks = map[string]struct {
	keys []string
	why  string
}{
	"chat-role": {
		keys: []string{"librarian.base_url", "librarian.in_flight", "librarian.model", "librarian.provider", "librarian.temperature"},
		why:  "read only for a chat-wire ranking judge (rerank_provider anthropic|openai|gemini)",
	},
	"webhook-element": {
		keys: []string{"webhooks[].events", "webhooks[].name", "webhooks[].secret", "webhooks[].url"},
		why:  "a list has no default element, and a live one would POST to a third party on every write",
	},
}

// samples: every configuration shipped or sampled in the tree. "full" must name every key;
// "fixture" is a harness template that must load with `fill` substituted.
var samples = []struct {
	path string
	kind string
	fill map[string]string
}{
	{"shoka.example.yaml", "full", nil},
	{"packaging/shoka.yaml", "full", nil},
	{"tests/e2e-oauth-proxy/shoka/shoka.yaml", "fixture", map[string]string{"__REGISTRATION_MODE__": "cimd"}},
}

func repoRoot() string { return filepath.Join("..", "..") }

// ---- the loader's keys ------------------------------------------------------------------

func loaderKeys() []string {
	var out []string
	var walk func(t reflect.Type, prefix string)
	walk = func(t reflect.Type, prefix string) {
		for t.Kind() == reflect.Ptr || t.Kind() == reflect.Slice {
			if t.Kind() == reflect.Slice {
				prefix += "[]"
			}
			t = t.Elem()
		}
		if t.Kind() != reflect.Struct || t == reflect.TypeOf(Duration(0)) {
			return
		}
		tagged := 0
		for i := 0; i < t.NumField(); i++ {
			tag := t.Field(i).Tag.Get("yaml")
			name, _, _ := strings.Cut(tag, ",")
			if name == "" || name == "-" {
				continue
			}
			tagged++
			path := name
			if prefix != "" {
				path = prefix + "." + name
			}
			ft := t.Field(i).Type
			base := ft
			for base.Kind() == reflect.Ptr || base.Kind() == reflect.Slice {
				base = base.Elem()
			}
			if base.Kind() == reflect.Struct && base != reflect.TypeOf(Duration(0)) && hasTaggedField(base) {
				walk(ft, path)
				continue
			}
			out = append(out, path)
		}
		_ = tagged
	}
	walk(reflect.TypeOf(Config{}), "")
	sort.Strings(out)
	return out
}

func hasTaggedField(t reflect.Type) bool {
	for i := 0; i < t.NumField(); i++ {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("yaml"), ","); name != "" && name != "-" {
			return true
		}
	}
	return false
}

// ---- reading a document ----------------------------------------------------------------

var (
	blockOpen  = regexp.MustCompile(`^\s*# >>> ([a-z-]+)\b`)
	blockClose = regexp.MustCompile(`^\s*# <<< ([a-z-]+)\b`)
	// a comment line that is a setting: `# key: …` or `# - key: …`, with its own indentation
	settingLine = regexp.MustCompile(`^(\s*)# (\s*(?:- )?[a-z][a-z0-9_]*:(?:\s.*)?)$`)
)

// uncomment returns the document with every marked block's setting lines made live, and the
// set of leaf-less line texts it uncommented per block (to check what a block holds).
func uncomment(text string) (string, map[string][]string, error) {
	var out []string
	blocks := map[string][]string{}
	cur := ""
	for n, line := range strings.Split(text, "\n") {
		if m := blockOpen.FindStringSubmatch(line); m != nil {
			if cur != "" {
				return "", nil, fmt.Errorf("line %d: block %q opened inside block %q", n+1, m[1], cur)
			}
			if _, ok := commentedBlocks[m[1]]; !ok {
				return "", nil, fmt.Errorf("line %d: block %q is not a block this test knows (commentedBlocks)", n+1, m[1])
			}
			cur = m[1]
			out = append(out, line)
			continue
		}
		if m := blockClose.FindStringSubmatch(line); m != nil {
			if m[1] != cur {
				return "", nil, fmt.Errorf("line %d: block %q closed but %q is open", n+1, m[1], cur)
			}
			cur = ""
			out = append(out, line)
			continue
		}
		if cur != "" {
			if m := settingLine.FindStringSubmatch(line); m != nil {
				out = append(out, m[1]+m[2])
				blocks[cur] = append(blocks[cur], m[1]+m[2])
				continue
			}
		}
		out = append(out, line)
	}
	if cur != "" {
		return "", nil, fmt.Errorf("block %q is never closed", cur)
	}
	return strings.Join(out, "\n"), blocks, nil
}

// documentKeys is the set of key paths a document names, in the loader's spelling: a mapping
// recurses; a sequence of mappings names `path[].child`; a scalar, a null, an empty
// mapping and an empty or scalar sequence is a leaf.
func documentKeys(text string) ([]string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var walk func(n *yaml.Node, prefix string)
	walk = func(n *yaml.Node, prefix string) {
		switch n.Kind {
		case yaml.DocumentNode:
			for _, c := range n.Content {
				walk(c, prefix)
			}
		case yaml.MappingNode:
			if len(n.Content) == 0 && prefix != "" {
				seen[prefix] = true
				return
			}
			for i := 0; i+1 < len(n.Content); i += 2 {
				k := n.Content[i].Value
				p := k
				if prefix != "" {
					p = prefix + "." + k
				}
				walk(n.Content[i+1], p)
			}
		case yaml.SequenceNode:
			any := false
			for _, c := range n.Content {
				if c.Kind == yaml.MappingNode {
					walk(c, prefix+"[]")
					any = true
				}
			}
			if !any {
				seen[prefix] = true
			}
		default:
			seen[prefix] = true
		}
	}
	walk(&doc, "")
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out, nil
}

// straySettings are comment lines outside the marked blocks that are `key: value` of a key
// the loader reads: a commented-out setting.
func straySettings(text string, leafNames map[string]bool) []string {
	var out []string
	inBlock := false
	for n, line := range strings.Split(text, "\n") {
		if blockOpen.MatchString(line) {
			inBlock = true
			continue
		}
		if blockClose.MatchString(line) {
			inBlock = false
			continue
		}
		if inBlock {
			continue
		}
		if m := settingLine.FindStringSubmatch(line); m != nil {
			key := strings.TrimPrefix(strings.TrimSpace(m[2]), "- ")
			key, _, _ = strings.Cut(key, ":")
			if leafNames[key] {
				out = append(out, fmt.Sprintf("line %d: %s", n+1, strings.TrimSpace(line)))
			}
		}
	}
	return out
}

func leafNameSet(keys []string) map[string]bool {
	m := map[string]bool{}
	for _, k := range keys {
		leaf := k[strings.LastIndex(k, ".")+1:]
		m[leaf] = true
	}
	return m
}

func diff(want, have []string) (missing, extra []string) {
	h := map[string]bool{}
	for _, k := range have {
		h[k] = true
	}
	w := map[string]bool{}
	for _, k := range want {
		w[k] = true
		if !h[k] {
			missing = append(missing, k)
		}
	}
	for _, k := range have {
		if !w[k] {
			extra = append(extra, k)
		}
	}
	return
}

// ---- the tests -------------------------------------------------------------------------

func TestTheLoadersKeysAreReadFromTheCode(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheLoadersKeysAreReadFromTheCode")()
	keys := loaderKeys()
	if len(keys) < 90 {
		t.Fatalf("reflection reached %d keys; the walker is broken and every test below is vacuous", len(keys))
	}
	for _, must := range []string{
		"server.http.listen", "server.mcp.oauth.registration_mode", "storage.backup.retention_count",
		"librarian.embedding.embedding_input_tokens", "librarian.rerank_in_flight", "webhooks[].secret", "catalog",
	} {
		require.Contains(t, keys, must, "the walker does not descend as far as %s", must)
	}
}

func TestEveryFullSampleLoadsAndNamesEveryKeyTheLoaderReads(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryFullSampleLoadsAndNamesEveryKeyTheLoaderReads")()
	keys := loaderKeys()
	leaves := leafNameSet(keys)
	var want []string
	for _, k := range keys {
		if _, no := undocumentedByDesign[k]; !no {
			want = append(want, k)
		}
	}
	for _, s := range samples {
		if s.kind != "full" {
			continue
		}
		t.Run(s.path, func(t *testing.T) {
			path := filepath.Join(repoRoot(), s.path)
			raw, err := os.ReadFile(path)
			require.NoError(t, err)

			// 1. exactly as written, through the real loader
			_, lerr := Load(path)
			require.NoError(t, lerr, "%s must load as written (strict decoding, defaults, Validate)", s.path)

			// 2-3. the reading with the marked blocks live
			text, blocks, uerr := uncomment(string(raw))
			require.NoError(t, uerr)
			got, derr := documentKeys(text)
			require.NoError(t, derr)
			missing, extra := diff(want, got)
			for _, m := range missing {
				t.Errorf("%s does not name %q, a key the loader reads: an operator can set it and cannot find it. "+
					"Write it in (its default, or an example value), or - for a deprecated migration key only - "+
					"declare it in undocumentedByDesign with its reason", s.path, m)
			}
			for _, e := range extra {
				t.Errorf("%s names %q, which the loader does not read: a removed or misspelt key", s.path, e)
			}
			var strict Config
			require.NoError(t, configload.Decode([]byte(text), &strict),
				"%s, with its commented blocks live, must strict-decode", s.path)

			// 4. nothing else commented out
			for _, v := range straySettings(string(raw), leaves) {
				t.Errorf("%s has a commented-out setting outside the marked blocks (%s). A sample shows its settings live "+
					"with their defaults; only the blocks in commentedBlocks are commented, each for a stated reason", s.path, v)
			}

			// the blocks hold what they are declared to hold
			for name, b := range commentedBlocks {
				lines, ok := blocks[name]
				if !ok {
					t.Errorf("%s has no %q block (%s)", s.path, name, b.why)
					continue
				}
				bk, berr := documentKeys(wrapBlock(name, lines))
				require.NoError(t, berr, "block %s", name)
				mm, ee := diff(b.keys, bk)
				if len(mm)+len(ee) > 0 {
					t.Errorf("%s block %q holds %v, want %v (missing %v, unexpected %v)", s.path, name, bk, b.keys, mm, ee)
				}
			}
		})
	}
}

// wrapBlock puts a block's uncommented lines under the parent key they sit beneath, so the
// keys read out in full-path spelling.
func wrapBlock(name string, lines []string) string {
	parent := "librarian"
	if name == "webhook-element" {
		parent = "webhooks"
	}
	return parent + ":\n" + strings.Join(lines, "\n") + "\n"
}

func TestFixtureConfigurationsStrictLoadWithTheirPlaceholdersFilled(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestFixtureConfigurationsStrictLoadWithTheirPlaceholdersFilled")()
	for _, s := range samples {
		if s.kind != "fixture" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(repoRoot(), s.path))
		require.NoError(t, err)
		text := string(raw)
		for k, v := range s.fill {
			text = strings.ReplaceAll(text, k, v)
		}
		_, lerr := loadYAML(t, text)
		require.NoError(t, lerr, "%s", s.path)
	}
}

// Every configuration file in the tree is either listed in samples or is not a Shoka
// configuration: a new sample cannot appear without being held to the loader.
func TestNoShokaConfigurationInTheTreeIsOutsideSamples(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNoShokaConfigurationInTheTreeIsOutsideSamples")()
	listed := map[string]bool{}
	for _, s := range samples {
		listed[s.path] = true
	}
	root := repoRoot()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", ".git", "testdata", "test_data", "tmp", ".trash", "packages", "e2e-artifacts":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".yaml") && !strings.HasSuffix(p, ".yml") {
			return nil
		}
		raw, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		var top map[string]any
		if yaml.Unmarshal(raw, &top) != nil {
			return nil // not a mapping document (a template with placeholders is still one); not ours
		}
		_, hasServer := top["server"]
		_, hasStorage := top["storage"]
		if hasServer && hasStorage && !listed[rel] {
			t.Errorf("%s looks like a Shoka configuration (top-level server and storage) and is not in samples: "+
				"add it, as \"full\" if an operator copies it or as \"fixture\" if a harness uses it", rel)
		}
		return nil
	})
	require.NoError(t, err)
	for _, s := range samples {
		_, serr := os.Stat(filepath.Join(root, s.path))
		require.NoError(t, serr, "samples lists %s, which does not exist", s.path)
	}
}

// Documents that show configuration: every ```yaml fence that is a fragment of a Shoka
// configuration (its top-level keys are all Config's) must strict-decode, so a removed key
// cannot sit in a worked example. A fence that shows a removed key on purpose says so with
// the info string `yaml removed-key-example`.
func TestEveryConfigurationFragmentInTheDocumentsStrictDecodes(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryConfigurationFragmentInTheDocumentsStrictDecodes")()
	top := map[string]bool{}
	for _, k := range loaderKeys() {
		top[strings.SplitN(strings.SplitN(k, ".", 2)[0], "[", 2)[0]] = true
	}
	fence := regexp.MustCompile("(?s)```yaml([^\n]*)\n(.*?)```")
	checked := 0
	for _, doc := range []string{"README.md", "docs/OPERATIONS.md", "docs/ARCHITECTURE.md", "docs/agents/README.md", "docs/agents/using-shoka.md"} {
		raw, err := os.ReadFile(filepath.Join(repoRoot(), doc))
		require.NoError(t, err)
		for _, m := range fence.FindAllStringSubmatch(string(raw), -1) {
			if strings.Contains(m[1], "removed-key-example") {
				continue
			}
			var node map[string]any
			if yaml.Unmarshal([]byte(m[2]), &node) != nil || len(node) == 0 {
				continue
			}
			frag := true
			for k := range node {
				if !top[k] {
					frag = false
				}
			}
			if !frag {
				continue
			}
			checked++
			var cfg Config
			if err := configload.Decode([]byte(m[2]), &cfg); err != nil {
				t.Errorf("%s: a yaml block that is a configuration fragment does not strict-decode: %v\n---\n%s", doc, err, m[2])
			}
		}
	}
	require.Positive(t, checked, "no configuration fragment was found in the documents; the scan is vacuous")
}

// The operations document's reference names every key the loader reads, in backticks. It
// is held to the leaf name inside the reference region only, because the tables write
// `a.b.c` and `a.b.{x, y}` and `.interval` for siblings; what it cannot say is whether the
// prose is right, which no scanner can.
func TestTheOperationsReferenceNamesEveryKey(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheOperationsReferenceNamesEveryKey")()
	raw, err := os.ReadFile(filepath.Join(repoRoot(), "docs", "OPERATIONS.md"))
	require.NoError(t, err)
	text := string(raw)
	from := strings.Index(text, "## Configuration reference")
	to := strings.Index(text, "### Strict config decoding")
	require.True(t, from >= 0 && to > from, "the reference region of docs/OPERATIONS.md moved; update the markers here")
	region := text[from:to]
	// The log keys are documented where logging is: its Configuration subsection.
	logFrom := strings.Index(text, "## Logging")
	logTo := strings.Index(text, "### What is logged")
	require.True(t, logFrom > to && logTo > logFrom, "the Logging section of docs/OPERATIONS.md moved; update the markers here")
	region += "\n" + text[logFrom:logTo]
	// fenced blocks are removed first: their triple backticks would shift the pairing of the
	// single-backtick spans after them
	region = regexp.MustCompile("(?s)```.*?```").ReplaceAllString(region, "")
	spans := regexp.MustCompile("`([^`\n]+)`").FindAllStringSubmatch(region, -1)
	for _, k := range loaderKeys() {
		leaf := k[strings.LastIndex(k, ".")+1:]
		word := regexp.MustCompile(`(^|[^a-z0-9_])` + regexp.QuoteMeta(leaf) + `($|[^a-z0-9_])`)
		found := false
		for _, sp := range spans {
			if word.MatchString(sp[1]) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("docs/OPERATIONS.md's configuration reference does not name %q in a code span", k)
		}
	}
}

// documentValues flattens a document to path -> value text (a sequence's scalars joined by
// a comma), so two documents can be compared by what they set.
func documentValues(text string) (map[string]string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return nil, err
	}
	out := map[string]string{}
	var walk func(n *yaml.Node, prefix string)
	walk = func(n *yaml.Node, prefix string) {
		switch n.Kind {
		case yaml.DocumentNode:
			for _, c := range n.Content {
				walk(c, prefix)
			}
		case yaml.MappingNode:
			if len(n.Content) == 0 && prefix != "" {
				out[prefix] = "{}"
				return
			}
			for i := 0; i+1 < len(n.Content); i += 2 {
				p := n.Content[i].Value
				if prefix != "" {
					p = prefix + "." + p
				}
				walk(n.Content[i+1], p)
			}
		case yaml.SequenceNode:
			var parts []string
			for _, c := range n.Content {
				parts = append(parts, c.Value)
			}
			out[prefix] = "[" + strings.Join(parts, ",") + "]"
		default:
			out[prefix] = n.Value
		}
	}
	walk(&doc, "")
	return out, nil
}

// packagedOverrides are the values the .deb's /etc/shoka/shoka.yaml sets differently from the
// example, each with its reason. Everything else in the packaged file is the example's.
var packagedOverrides = map[string]string{
	"storage.base_dir":            "/var/lib/shoka",           // FHS data directory
	"server.log.file.path":        "/var/log/shoka/shoka.log", // the FHS log path, used only if output is switched to file
	"librarian.enabled":           "false",                    // a package must start on a machine with no embedding or ranking backend
	"librarian.rerank_provider":   "",                         // no judge until the operator names one
	"librarian.rerank_url":        "",                         // (same)
	"librarian.embedding.enabled": "false",                    // (same)
}

func TestThePackagedConfigurationIsTheExampleWithItsDeclaredOverrides(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestThePackagedConfigurationIsTheExampleWithItsDeclaredOverrides")()
	read := func(rel string) map[string]string {
		raw, err := os.ReadFile(filepath.Join(repoRoot(), rel))
		require.NoError(t, err)
		text, _, uerr := uncomment(string(raw))
		require.NoError(t, uerr)
		v, verr := documentValues(text)
		require.NoError(t, verr)
		return v
	}
	ex, pk := read("shoka.example.yaml"), read("packaging/shoka.yaml")
	want := map[string]string{}
	for k, v := range ex {
		want[k] = v
	}
	for k, v := range packagedOverrides {
		_, ok := want[k]
		require.True(t, ok, "packagedOverrides names %q, which the example does not have", k)
		want[k] = v
	}
	for k, v := range want {
		if pk[k] != v {
			t.Errorf("packaging/shoka.yaml sets %s to %q, the example (with the declared overrides) says %q", k, pk[k], v)
		}
	}
	for k := range pk {
		if _, ok := want[k]; !ok {
			t.Errorf("packaging/shoka.yaml sets %s, which the example does not", k)
		}
	}
}

// ---- the detector is held to its own claim ----------------------------------------------

// A key the loader gained and a sample lacks is reported; a key a sample keeps that the
// loader dropped is reported; a removed key is a strict-decode error naming it; a
// commented-out setting is found. If any of these stopped working the tests above would be
// green over nothing.
func TestTheDocumentChecksFailWhenTheyShould(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheDocumentChecksFailWhenTheyShould")()

	have, err := documentKeys("a:\n  b: 1\n  c: 2\n")
	require.NoError(t, err)
	missing, extra := diff([]string{"a.b", "a.c", "a.d"}, have) // the loader gained a.d
	require.Equal(t, []string{"a.d"}, missing)
	require.Empty(t, extra)
	missing, extra = diff([]string{"a.b"}, have) // the loader dropped a.c
	require.Empty(t, missing)
	require.Equal(t, []string{"a.c"}, extra)

	var cfg Config
	rerr := configload.Decode([]byte("librarian:\n  max_steps: 12\n"), &cfg)
	require.Error(t, rerr, "a removed key must fail the strict decode")
	require.Contains(t, rerr.Error(), "max_steps")

	leaves := leafNameSet(loaderKeys())
	require.NotEmpty(t, straySettings("librarian:\n  # rerank_url: \"http://x\"\n", leaves))
	require.Empty(t, straySettings("librarian:\n  # >>> chat-role\n  # model: \"m\"\n  # <<< chat-role\n", leaves))
	require.Empty(t, straySettings("# the key rerank_url is described below\n", leaves))

	text, blocks, uerr := uncomment("webhooks:\n  # >>> webhook-element\n  # - name: \"n\"\n  #   url: \"u\"\n  # <<< webhook-element\n")
	require.NoError(t, uerr)
	keys, kerr := documentKeys(text)
	require.NoError(t, kerr)
	require.Equal(t, []string{"webhooks[].name", "webhooks[].url"}, keys)
	require.Len(t, blocks["webhook-element"], 2)
}
