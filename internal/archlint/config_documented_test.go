package archlint

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// A configurable key must be named where an operator configures (2026-09-02, AB §4).
//
// `embedding_input_tokens` — `max_input_tokens` when this was written, renamed and put into
// bytes 2026-09-05 — is the only remedy for two shapes an embedding endpoint cannot be
// asked about: a refusal that states a physical batch size, and an endpoint that truncates
// silently and answers 200. It appeared in NO `.yaml` and NO `.md` in this repository. It
// existed in a struct tag. `min_similarity`, `endpoint_kind`,
// `model_identity`, `librarian.context_tokens` and `librarian.temperature` were in the
// same state, which is the point: the reason AB exists is that NOTHING NOTICED. A key was
// added to the config struct and no gate required it to appear anywhere an operator
// reads.
//
// # The scope, argued
//
// **Every field with a yaml tag reachable from config.Config** — not a hand-kept list of
// the keys somebody judged important. The yaml tag is not a taste judgement: it is what
// MAKES a key settable, because decoding is strict (docs/OPERATIONS.md, *Strict config
// decoding*) and a field without a tag cannot be written in a config file at all. So the
// tagged set IS the configurable surface, exactly. Any narrower scope is a list somebody
// must remember to add to — which is the failure this rule exists to catch, reintroduced
// inside the rule itself.
//
// # The bar, argued: `shoka.example.yaml`
//
// One file, and it is the example rather than the operations document, for three reasons.
//
// It is the file `docs/OPERATIONS.md` itself calls "the canonical reference for every key
// and its default", so this rule enforces a promise the repository has already made. It is
// the file an operator COPIES AND EDITS, so a key absent from it is invisible at the one
// moment the operator is deciding what to set.
//
// And a both-files bar is not a stronger version of this rule — it is a DIFFERENT CLAIM:
// that the operations document is meant to be COMPLETE. That is a decision about what that
// document is for, and it is not a scanner's to make. Measured rather than guessed: at this
// commit's parent, twenty-one of the ninety-four keys were absent from at least one of the
// two files; ten still are (the TLS block, `server.http.external_url`,
// `server.mcp.session_timeout`, the `deleted_log` keys, and the two deprecated OAuth keys
// the example must not offer). So a both-files bar adopted here would either ship with ten
// exemptions meaning "nobody has written that row yet" — the list AB §4 warns a check gets
// defeated by — or commit the operations document to completeness on a scanner's authority.
// The residue is filed as its own item instead.
//
// The operations document is where a key that needs explaining is explained, and
// `embedding_input_tokens` is documented in both. That is a judgement per key, and it is not
// something a scanner can decide; what a scanner can decide is whether the key exists in
// the reference at all, and that is what this does.
//
// # The opt-out
//
// undocumentedByDesign, below, in ONE place, each entry with its reason.

// undocumentedByDesign lists config keys deliberately absent from shoka.example.yaml,
// each with the reason. An entry is only correct for a key that must exist and must not
// be offered — never for one nobody has got to yet.
var undocumentedByDesign = map[string]string{
	"server.mcp.oauth.consent_credential": "DEPRECATED (B-71 Stage 2e): trusted domains and per-domain consent " +
		"moved to the web UI's domain store. The key still parses and is consumed ONCE to migrate a not-yet-seeded " +
		"deployment, then ignored with a startup warning. An example file is a thing an operator copies, and this is " +
		"a key they should be deleting — it is documented as deprecated in docs/OPERATIONS.md and offered nowhere.",
	"server.mcp.oauth.trusted_client_metadata_domains": "DEPRECATED (B-71 Stage 2e), same as consent_credential above " +
		"and for the same reason.",
}

// exampleFile is the operator's reference: the file this rule holds complete.
const exampleFile = "shoka.example.yaml"

func TestEveryConfigurableKeyIsNamedInTheExampleConfig(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryConfigurableKeyIsNamedInTheExampleConfig")()
	root := filepath.Join("..", "..")
	paths := configKeyPaths(t, filepath.Join(root, "internal", "config"))
	if len(paths) < 80 {
		t.Fatalf("walked only %d config keys; the walker is broken and this anchor is vacuous", len(paths))
	}
	var deep int
	for _, p := range paths {
		if strings.Count(p, ".") >= 3 {
			deep++
		}
	}
	if deep == 0 {
		t.Fatal("no key deeper than two segments was reached; the walker is not descending into nested blocks")
	}

	for _, m := range missingFromExample(t, paths, filepath.Join(root, exampleFile)) {
		if why, ok := undocumentedByDesign[m]; ok {
			t.Logf("%s: undocumented by design — %s", m, why)
			continue
		}
		t.Errorf("config key %q is settable and is named nowhere in %s: an operator can set it and cannot find it. "+
			"Write it into the example, or declare it in undocumentedByDesign with its reason.", m, exampleFile)
	}
}

// TestEveryConfigurableKeyIsNamedInTheExampleConfig_DetectsAnUndocumentedKey is the
// self-test: the rule passing proves nothing if the detector has stopped working. The
// fixture under testdata/configdoc holds a config struct whose keys are one named in the
// example, one named nowhere, and one named nowhere that a fixture opt-out excuses — so
// both halves of the mechanism are exercised, the flagging and the excusing.
func TestEveryConfigurableKeyIsNamedInTheExampleConfig_DetectsAnUndocumentedKey(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryConfigurableKeyIsNamedInTheExampleConfig_DetectsAnUndocumentedKey")()
	fx := filepath.Join("testdata", "configdoc")
	paths := configKeyPaths(t, fx)
	if want := []string{"plain", "widget.deprecated_key", "widget.in_the_example", "widget.undocumented_key"}; !equalStrings(paths, want) {
		t.Fatalf("self-test: fixture yielded %v, want %v", paths, want)
	}

	missing := missingFromExample(t, paths, filepath.Join(fx, exampleFile))
	if want := []string{"widget.deprecated_key", "widget.undocumented_key"}; !equalStrings(missing, want) {
		t.Fatalf("self-test: detector flagged %v, want %v", missing, want)
	}

	fixtureOptOut := map[string]string{"widget.deprecated_key": "the fixture's declared exemption"}
	var still []string
	for _, m := range missing {
		if _, ok := fixtureOptOut[m]; !ok {
			still = append(still, m)
		}
	}
	if want := []string{"widget.undocumented_key"}; !equalStrings(still, want) {
		t.Fatalf("self-test: after the opt-out %v remained, want %v", still, want)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// missingFromExample returns the paths the example file names nowhere, sorted.
func missingFromExample(t *testing.T, paths []string, example string) []string {
	t.Helper()
	doc := readDoc(t, example)
	var missing []string
	for _, p := range paths {
		if !namesYAMLKey(doc, p[strings.LastIndex(p, ".")+1:]) {
			missing = append(missing, p)
		}
	}
	sort.Strings(missing)
	return missing
}

func readDoc(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) < 200 {
		t.Fatalf("%s is %d bytes; that is not the document this rule reads", path, len(b))
	}
	return string(b)
}

// namesYAMLKey reports whether the example writes a key of this name, commented or not.
// The example is YAML: a key is `name:` at the head of a value, and the leaf name is what
// it can be matched on — the file has no dotted paths. Matching the LEAF is deliberately
// the weaker half of this rule and is stated as such: it holds that the name appears,
// not that it appears under the right parent.
func namesYAMLKey(doc, leaf string) bool {
	return regexp.MustCompile(`(^|[^a-zA-Z0-9_])` + regexp.QuoteMeta(leaf) + `:`).MatchString(doc)
}

// --- the config surface, read from the code ---

type cfgField struct {
	key      string
	typeName string
	inline   *ast.StructType
}

var yamlTagRe = regexp.MustCompile(`yaml:"([^",]*)`)

// configKeyPaths returns every dotted yaml path reachable from the Config struct in the
// given directory, sorted. A struct-typed field is descended into; everything else is a
// leaf, including a struct with no tagged fields of its own (`catalog:`).
func configKeyPaths(t *testing.T, dir string) []string {
	t.Helper()
	structs := map[string][]cfgField{}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, e.Name()), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			ts, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			if st, ok := ts.Type.(*ast.StructType); ok {
				structs[ts.Name.Name] = taggedFields(st)
			}
			return true
		})
	}
	if _, ok := structs["Config"]; !ok {
		t.Fatalf("no Config struct found under %s", dir)
	}

	var paths []string
	var walk func(prefix string, fields []cfgField)
	walk = func(prefix string, fields []cfgField) {
		for _, f := range fields {
			p := f.key
			if prefix != "" {
				p = prefix + "." + f.key
			}
			switch {
			case f.inline != nil:
				walk(p, taggedFields(f.inline))
			case len(structs[f.typeName]) > 0:
				walk(p, structs[f.typeName])
			default:
				paths = append(paths, p)
			}
		}
	}
	walk("", structs["Config"])
	sort.Strings(paths)
	return paths
}

// taggedFields returns a struct's yaml-tagged fields, reading through a slice's element
// type and a pointer's pointee so `[]WebhookConfig` and `*bool` are read as what they
// spell in a config file.
func taggedFields(st *ast.StructType) []cfgField {
	var out []cfgField
	for _, f := range st.Fields.List {
		if f.Tag == nil {
			continue
		}
		m := yamlTagRe.FindStringSubmatch(f.Tag.Value)
		if m == nil || m[1] == "" || m[1] == "-" {
			continue
		}
		cf := cfgField{key: m[1]}
		typ := f.Type
		for {
			switch tt := typ.(type) {
			case *ast.ArrayType:
				typ = tt.Elt
				continue
			case *ast.StarExpr:
				typ = tt.X
				continue
			case *ast.Ident:
				cf.typeName = tt.Name
			case *ast.StructType:
				cf.inline = tt
			}
			break
		}
		out = append(out, cf)
	}
	return out
}
