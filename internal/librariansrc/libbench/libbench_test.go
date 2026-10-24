package libbench

import (
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// --- Cases name the documents that answer them (hermetic: no backend) ---

// reachCases are the cases whose corpus is built from the repository alone. The mmlu-* cases
// fetch a downloaded haystack and are checked where it is cached.
var reachCases = []string{
	"smoke", "generated-recall", "generated-multifact", "generated-confusion", "generated-compound",
	"temporal-same-day",
}

// A case that names a document its corpus does not hold would pose a question whose answer was
// never there, and every check made over it would be a statement about nothing. So each document
// a case names - answering or decoy - is one its Build writes.
func TestEveryCaseNamesDocumentsItsCorpusHolds(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryCaseNamesDocumentsItsCorpusHolds")()
	for _, name := range reachCases {
		t.Run(name, func(t *testing.T) {
			c, ok := Cases[name]
			if !ok {
				t.Fatalf("no case %q is registered", name)
			}
			w := &countingWriter{}
			if err := c.Build(t.Context(), w); err != nil {
				t.Fatalf("build %s: %v", name, err)
			}
			if len(c.Needed()) == 0 {
				t.Fatalf("%s names no document that answers its question", name)
			}
			for _, p := range append(append([]string{}, c.Needed()...), c.Decoys()...) {
				if _, held := w.files[p]; !held {
					t.Errorf("%s names %s and its corpus does not write it", name, p)
				}
			}
		})
	}
}

// The registry's names are its keys, and its list is sorted: a report quotes it.
func TestCaseNamesAreTheRegistrysKeysSorted(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCaseNamesAreTheRegistrysKeysSorted")()
	names := CaseNames()
	if !sort.StringsAreSorted(names) {
		t.Errorf("CaseNames is not sorted: %v", names)
	}
	for _, n := range names {
		if Cases[n].Name() != n {
			t.Errorf("the registry holds %q under the key %q", Cases[n].Name(), n)
		}
	}
}

// The confusion cases name the decoy beside the answer: it is a document the corpus holds, it is
// not the answer, and a check can ask where it stands.
func TestTheConfusionCasesNameADecoyThatIsNotTheAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheConfusionCasesNameADecoyThatIsNotTheAnswer")()
	for _, name := range []string{"mmlu-confusion", "generated-confusion", "temporal-same-day"} {
		c := Cases[name]
		if len(c.Decoys()) == 0 {
			t.Errorf("%s names no decoy", name)
		}
		for _, d := range c.Decoys() {
			for _, n := range c.Needed() {
				if d == n {
					t.Errorf("%s names %s as both the answer and the decoy", name, d)
				}
			}
		}
	}
}

// --- LoadConfigs default ---

// TestLoadConfigsDefaultIsTheDeploymentsBackend REPLACES TestLoadConfigsDefault.
//
// The old assertion was `got[0].Model != DefaultConfig.Model` against a package
// var holding a model name at a local address. It could be satisfied by nothing
// except a model name living in this package's source, so it pinned the defect
// rather than the rule: it stayed green for as long as the name was there and had
// nothing to say about whether the name was the deployment's. What is pinned now
// is the rule - "default" is whatever the config file names, and NO configuration
// is an error, never a name nobody checked.
func TestLoadConfigsDefaultIsTheDeploymentsBackend(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLoadConfigsDefaultIsTheDeploymentsBackend")()
	t.Setenv(livecfg.PathEnv, "")
	if got, err := LoadConfigs("default"); err == nil {
		t.Fatalf("with nothing configured, LoadConfigs(default) = %+v, want an error", got)
	}

	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(
		"librarian:\n  provider: openai\n  model: a-model:20b\n  base_url: http://127.0.0.1:65500/v1\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv(livecfg.PathEnv, path)

	got, err := LoadConfigs("default")
	if err != nil || len(got) != 1 {
		t.Fatalf("LoadConfigs(default) = (%+v, %v), want one config", got, err)
	}
	if got[0].Model != "a-model:20b" || got[0].BaseURL != "http://127.0.0.1:65500/v1" || got[0].Provider != "openai" {
		t.Errorf("the default arm did not come from the config file: %+v", got[0])
	}
}
