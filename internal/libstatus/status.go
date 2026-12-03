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
//
// ask_the_librarian is semantic search, so what it depends on is the embedding backend and the
// ranking judge and not a chat model: the two roles below are its status. (A chat role had its
// own kind/detail/provider/model/maxSteps here until the tool stopped composing answers.)
type Snapshot struct {
	// Configured is whether ask_the_librarian is switched on (`librarian.enabled`). It is read
	// from the configuration, never from what happens to be built.
	Configured bool `json:"configured"`
	// Detail is a short, secret-free sentence about the last operation - a reload that could not
	// load the file, or what a reload applied. Empty when there is nothing to say.
	Detail string `json:"detail,omitempty"`

	// Embedding fields - populated when the embedding role is wired.
	Embedding *EmbeddingStatus `json:"embedding,omitempty"`

	// Ranking is the ranking judge's own health, alongside the embedding role role: nil answers "is
	// a judge configured" the way Embedding==nil never does for the embedding role, because an
	// absent judge is absent - not a role reporting "unconfigured" about itself.
	Ranking *RankingStatus `json:"ranking,omitempty"`
}

// EmbeddingStatus is the JSON-safe view of embedding health for the WebUI.
type EmbeddingStatus struct {
	Enabled      bool   `json:"enabled"`
	Provider     string `json:"provider,omitempty"`
	Model        string `json:"model,omitempty"`
	BaseURL      string `json:"baseUrl,omitempty"`
	ProjectCount int    `json:"projectCount"` // projects with vector indices
	// Kind and CheckedAt are the embedding role's own probe outcome, populated at start and on
	// every reload (2026-09-12, every-role-is-probed). Kind is "" until the first observation.
	Kind      string `json:"kind,omitempty"`
	CheckedAt string `json:"checkedAt,omitempty"`
	Error     string `json:"error,omitempty"`
}

// RankingStatus is the JSON-safe view of the ranking judge's health for the WebUI, on the
// same terms as EmbeddingStatus. Provider/Model name the WIRE that is configured — a
// ranking service's own, or (for a CHAT-wire judge) the writer's — never a request body
// or a project id.
type RankingStatus struct {
	Configured bool   `json:"configured"`
	Provider   string `json:"provider,omitempty"`
	Model      string `json:"model,omitempty"`
	Kind       string `json:"kind,omitempty"` // "" until the first observation
	Detail     string `json:"detail,omitempty"`
	CheckedAt  string `json:"checkedAt,omitempty"`
}
