package config_test

import (
	"reflect"
	"testing"

	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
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
// Only livecfg's keys are checked. The server's struct is deliberately much
// wider (enabled, temperature, rerank, context_tokens, …) and livecfg has no
// business knowing about any of it.
func TestLivecfgReadsTheSameKeysTheServerDoes(t *testing.T) {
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
		if key == "classifier" {
			continue // checked below, one level down
		}
		if serverType.Kind() != gateType.Kind() {
			t.Errorf("librarian.%s: livecfg decodes %s, the server declares %s", key, gateType.Kind(), serverType.Kind())
		}
	}

	// The classifier sub-block's keys.
	serverCls, ok := server["classifier"]
	if !ok {
		t.Fatal("the server's librarian config has no \"classifier\" sub-block")
	}
	gateClsField, ok := docLibrarian.Type.FieldByName("Classifier")
	if !ok {
		t.Fatal("livecfg.Doc's librarian block has no Classifier field")
	}
	serverClsKeys := yamlKeys(serverCls)
	for key, gateType := range yamlKeys(gateClsField.Type) {
		serverType, ok := serverClsKeys[key]
		if !ok {
			t.Errorf("livecfg decodes librarian.classifier.%s, which the server's config does not declare", key)
			continue
		}
		if serverType.Kind() != gateType.Kind() {
			t.Errorf("librarian.classifier.%s: livecfg decodes %s, the server declares %s", key, gateType.Kind(), serverType.Kind())
		}
	}

	// And the four the gates actually need are present on BOTH sides.
	for _, key := range []string{"provider", "base_url", "model", "max_steps"} {
		if _, ok := gate[key]; !ok {
			t.Errorf("livecfg no longer decodes librarian.%s; the gates resolve their backend from it", key)
		}
		if _, ok := server[key]; !ok {
			t.Errorf("the server no longer declares librarian.%s", key)
		}
	}
}
