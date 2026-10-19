package storage

import (
	"os"
	"sync"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
)

// --- The diagnostics' backend comes from configuration too -------------------
//
// A copy
// of a model name, an embedder name and a local endpoint address in each of them
// would be a hundred independent declarations of which backend this machine
// runs, none of which anything keeps true.
//
// The per-field environment variables went with the literals. There is one knob —
// SHOKA_CONFIG, the config FILE — so an operator who wants a diagnostic pointed at
// a different model writes a config naming it, which is also how the deployment
// says it. A diagnostic entered with nothing configured resolves an empty endpoint
// and fails on its first call, which is louder than measuring a backend nobody
// chose.
//
// Resolution is memoised: these run inside loops and the file does not change
// mid-run.
var diagBackendOnce = sync.OnceValue(func() livecfg.Backend {
	b, _ := livecfg.Resolve()
	return b
})

func diagModel() string  { return diagBackendOnce().Model }
func diagBase() string   { return diagBackendOnce().BaseURL }
func diagEmbed() string  { return diagBackendOnce().Classifier.Model }
func diagOrigin() string { return livecfg.Origin(diagBackendOnce().BaseURL) }

// diagEmbedUnused keeps the vet-visible set honest if a diagnostic stops using one
// of these; it is referenced by the storage diagnostics only.
var _ = diagOrigin

// diagKey supplies the bearer token a diagnostic's SDK client needs.
//
// The diagnostics used to STAMP a literal ("ollama", "ablate", "seats", …) over
// whatever the operator had exported. That is a value written into source that
// reaches a live request, and it silently broke any run pointed at an endpoint
// that checks the token. This never overwrites an exported key; it supplies an
// inert placeholder only when there is none, which is what a local endpoint
// ignores. It is not a credential and grants nothing.
func diagKey(t *testing.T) {
	t.Helper()
	if os.Getenv("OPENAI_API_KEY") == "" {
		t.Setenv("OPENAI_API_KEY", "local-endpoint-placeholder")
	}
}
