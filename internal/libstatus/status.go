// Package libstatus is the JSON-safe view of the librarian's health for the web UI: what
// the Settings card is made of, and nothing else. It deliberately carries only validity, a
// kind/detail and the configured provider/model/endpoint — NEVER the API key or any secret.
//
// # It used to hold state, and the state was somebody else's
//
// A `Checker` stood here until 2026-08-28. It cached the last health result — its own fact,
// legitimately — and beside it a COPY of the librarian configuration that result was taken
// for, plus a `configured` flag derived from that copy. The copy was internal/libconfig's
// state written by a second writer, kept in step by the reload route remembering to Apply
// to both; `libstatus.New` and `SnapshotFor` were how a caller built a status out of a
// configuration it had derived for itself, which is the shape that let four write paths
// install four different subsets.
//
// The observation moved to the owner, which already held the configuration it is an
// observation of. What is left is two structs: a view has no state.
package libstatus

// Snapshot is the JSON-safe view of the librarian's health for the WebUI.
type Snapshot struct {
	Configured bool   `json:"configured"`          // an llm block is present (provider+model)
	Provider   string `json:"provider,omitempty"`  // the configured provider (not a secret)
	Model      string `json:"model,omitempty"`     // the configured model (not a secret)
	BaseURL    string `json:"baseUrl,omitempty"`   // custom endpoint (blank = provider default)
	Kind       string `json:"kind"`                // "ready"/"model_not_found"/… or "unconfigured" / "unknown"
	Detail     string `json:"detail,omitempty"`    // short, secret-free explanation
	CheckedAt  string `json:"checkedAt,omitempty"` // RFC3339 UTC of the last check, "" if never run
	MaxSteps   int    `json:"maxSteps,omitempty"`  // tool-call loop budget (0 = not configured)

	// Classifier fields — populated when the classifier is wired.
	Classifier *ClassifierStatus `json:"classifier,omitempty"`
}

// ClassifierStatus is the JSON-safe view of classifier health for the WebUI.
type ClassifierStatus struct {
	Enabled      bool   `json:"enabled"`
	Provider     string `json:"provider,omitempty"`
	Model        string `json:"model,omitempty"`
	BaseURL      string `json:"baseUrl,omitempty"`
	ProjectCount int    `json:"projectCount"` // projects with vector indices
	Error        string `json:"error,omitempty"`
}
