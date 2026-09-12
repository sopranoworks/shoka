package config_test

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// yamlKeys maps a struct's yaml key -> the field's type, for one level.
func yamlKeys(t reflect.Type) map[string]reflect.Type {
	out := map[string]reflect.Type{}
	for i := range t.NumField() {
		f := t.Field(i)
		if tag := f.Tag.Get("yaml"); tag != "" && tag != "-" {
			out[tag] = f.Type
		}
	}
	return out
}

// TestLivecfgReadsTheSameKeysTheServerDoes is the anchor that keeps the live
// gates' view of the config file and the SERVER's view from drifting apart.
//
// livecfg cannot import this package — the root module depends on pkg, not the
// reverse — so it declares the librarian keys a second time. Two declarations of
// the same fact are exactly what this whole change is about, and the answer is
// not to trust them: every key livecfg decodes must exist, at the same nesting,
// in the struct the server strict-decodes with. Rename `base_url` on either side
// and this is red, rather than the gates silently resolving an empty backend and
// skipping for the rest of time.
//
// # The rule is one-directional, and what that does and does not mean
//
// Only livecfg's keys are checked: every key it decodes must exist here, at the
// same nesting and of the same kind. The reverse is NOT asserted, and that is
// deliberate — the server's struct is much wider (enabled, temperature,
// context_tokens, startup_probe_timeout, the embedding block's four tuning keys, …) and
// livecfg has no business knowing about most of it.
//
// What this rule does NOT say is that everything livecfg omits is safely omitted.
// It is a check on SPELLING, not on coverage, and the two were confused on
// 2026-08-26: request_timeout was absent here, so every live gate ran its
// generation with no ceiling while the server resolved 90s for every deployment,
// and nothing was red. Coverage is a judgement about what a gate must reproduce to
// be a gate — livecfg's own doc states the standard now — and no test can make it
// for you. This one only guarantees that what livecfg does read, it reads by the
// right name.
//
// (The example list above once named `rerank`. That key was removed on 2026-08-22;
// the current examples are keys that still exist.)
func TestLivecfgReadsTheSameKeysTheServerDoes(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLivecfgReadsTheSameKeysTheServerDoes")()
	// The top-level key.
	docLibrarian, ok := reflect.TypeOf(livecfg.Doc{}).FieldByName("Librarian")
	if !ok {
		t.Fatal("livecfg.Doc has no Librarian field")
	}
	if got := docLibrarian.Tag.Get("yaml"); got != "librarian" {
		t.Errorf("livecfg reads the top-level key %q; the server's is \"librarian\"", got)
	}
	serverTop := yamlKeys(reflect.TypeOf(config.Config{}))
	if _, ok := serverTop["librarian"]; !ok {
		t.Fatalf("the server's config has no \"librarian\" section; livecfg reads one")
	}

	// The librarian block's keys.
	server := yamlKeys(serverTop["librarian"])
	gate := yamlKeys(docLibrarian.Type)
	for key, gateType := range gate {
		serverType, ok := server[key]
		if !ok {
			t.Errorf("livecfg decodes librarian.%s, which the server's config does not declare", key)
			continue
		}
		if key == "embedding" {
			continue // checked below, one level down
		}
		if serverType.Kind() != gateType.Kind() {
			t.Errorf("librarian.%s: livecfg decodes %s, the server declares %s", key, gateType.Kind(), serverType.Kind())
		}
	}

	// The embedding sub-block's keys.
	serverCls, ok := server["embedding"]
	if !ok {
		t.Fatal("the server's librarian config has no \"embedding\" sub-block")
	}
	gateClsField, ok := docLibrarian.Type.FieldByName("Classifier")
	if !ok {
		t.Fatal("livecfg.Doc's librarian block has no Classifier field")
	}
	serverClsKeys := yamlKeys(serverCls)
	for key, gateType := range yamlKeys(gateClsField.Type) {
		serverType, ok := serverClsKeys[key]
		if !ok {
			t.Errorf("livecfg decodes librarian.embedding.%s, which the server's config does not declare", key)
			continue
		}
		if serverType.Kind() != gateType.Kind() {
			t.Errorf("librarian.embedding.%s: livecfg decodes %s, the server declares %s", key, gateType.Kind(), serverType.Kind())
		}
	}

	// And the keys the gates actually need are present on BOTH sides.
	//
	// rerank_url / rerank_model decide the ranking's last stage and request_timeout
	// bounds the generation; a gate missing either grades something the deployment
	// does not run, which is what happened until 2026-08-26.
	for _, key := range []string{
		"provider", "base_url", "model", "max_steps",
		"rerank_url", "rerank_model", "rerank_provider", "rerank_project", "request_timeout",
	} {
		if _, ok := gate[key]; !ok {
			t.Errorf("livecfg no longer decodes librarian.%s; the gates resolve their backend from it", key)
		}
		if _, ok := server[key]; !ok {
			t.Errorf("the server no longer declares librarian.%s", key)
		}
	}
}

// TestLivecfgResolvesTheSameRequestTimeoutDefault holds the one NUMBER, and half of what it
// used to assert is now a compiler's job.
//
// Its header said:
//
//	livecfg cannot import this package, so it declares the 90s default a second time in
//	order to resolve an absent key the way the server does. Two declarations of one number
//	drift exactly as two declarations of one key name do, and the consequence is worse than
//	a skip: the gates would silently grade generations at a ceiling the deployment does not
//	use.
//
// The premise was right about the direction of the dependency and wrong about what follows
// from it. livecfg cannot import internal/config — but internal/config CAN import livecfg,
// and does now: `defaultLibrarianRequestTimeout = Duration(livecfg.DefaultRequestTimeout)`
// as of 2026-08-28. There is one declaration, so the first comparison below can no longer
// fail, and a test that cannot fail is kept only if it says something. This one does: it
// still asserts that the server RESOLVES an absent key to that constant — a path through
// applyDefaults that a refactor could break without touching either declaration — and the
// second comparison is a different claim entirely, that two READERS of one file reach the
// same number.
//
// It compares against what the SERVER ACTUALLY RESOLVES — a config file with no
// request_timeout, loaded — rather than against the constant. The constant is one way the
// server might arrive at the number; what a gate must match is where it arrives.
func TestLivecfgResolvesTheSameRequestTimeoutDefault(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLivecfgResolvesTheSameRequestTimeoutDefault")()
	dir := t.TempDir()
	path := filepath.Join(dir, "shoka.yaml")
	// No librarian.request_timeout: the case every existing deployment is in.
	const minimal = `storage:
  base_dir: "./data"
server:
  http:
    listen: ":8080"
  mcp:
    plain:
      listen: ":8081"
librarian:
  enabled: true
  provider: "openai"
  model: "some-model"
`
	if err := os.WriteFile(path, []byte(minimal), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load fixture: %v", err)
	}
	if got, want := livecfg.DefaultRequestTimeout, cfg.Librarian.RequestTimeout.Std(); got != want {
		t.Errorf("livecfg.DefaultRequestTimeout = %v; the server resolves an absent librarian.request_timeout to %v", got, want)
	}

	// And the same file through livecfg reaches the same number, which is the thing
	// the gates actually read.
	b, rerr := livecfg.Read(path)
	if rerr != nil {
		t.Fatalf("livecfg.Read: %v", rerr)
	}
	if got, want := b.RequestTimeout, cfg.Librarian.RequestTimeout.Std(); got != want {
		t.Errorf("livecfg.Read gives a ceiling of %v for a file the server runs at %v", got, want)
	}
}
