package storage

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// A limit the endpoint stated about ITSELF, kept.
//
// # Why anything is kept at all
//
// The endpoint states its context in the refusal — `n_ctx`, in a named field — and until
// now that number had one use: `embedNarrowed` divided by it to pick a narrower width for
// the file that had just been refused, and then it was thrown away. The next file was cut
// at the bound again, refused again, and rescued again. Measured on this deployment's own
// journal over twenty-four hours: 5,120 refused requests over twelve or thirteen
// documents, every one of them stating the same 2048
// (reports/2026-09-10-what-the-servers-log-says.md §1.1).
//
// A per-file rescue is the right answer to a file. It is not an answer to the endpoint,
// and what the number describes is the endpoint: it does not vary with which document was
// sent, and it does not vary with which project the document was in. So it is adopted as
// the BOUND — rung 2 of deriveInputBound — and this is where it lives between the moment
// it is stated and the moment it is asked for.
//
// # Why it outlives the process
//
// A bound discovered by a refusal and forgotten at shutdown is a bound discovered by the
// same refusal at the next start, at the cost of the same failed requests, for as long as
// the deployment exists. That is not a corner: the derivation runs once per configuration
// (SetVectorConfig), and a restart is the only thing that re-runs it.
//
// It is deliberately NOT in a project's vector store, which is where the store's other
// build conditions live. Three reasons, and the third is decisive:
//
//   - it is not a property of a project. One endpoint serves every project on the
//     deployment, and a fact about it recorded per project would be discovered once per
//     project;
//   - a project whose every document the endpoint refuses has no store to record it in —
//     the same argument that keeps the verdict record out of the store (fs_git.go,
//     vecVerdict);
//   - a changed bound IS a changed build condition, so adopting one discards the stores
//     (storedBuildConditions.firstDiff → removeVectorFile). A number recorded inside the
//     thing its own change deletes cannot survive its own adoption.
//
// So it sits beside the deployment's other cross-project state, under `<base>/.shoka`,
// the directory the deleted-log cleanup flag already uses.
//
// # What invalidates it
//
// The identity of the endpoint it was stated by, compared whole. A different base URL, a
// different provider, a different model name, a different resolved model identity: any of
// them and the record does not apply and is not read. The operator's own
// `embedding_input_tokens` invalidates it in the only way that matters — rung 1 is above
// it, so a configured bound is used and this is never consulted.
//
// Nothing here is a guess and nothing here is tuned. The file holds one number, and that
// number was said by the endpoint.

// statedBoundFile is the record's name under `<base>/.shoka`.
const statedBoundFile = "vector-input-limit.json"

// endpointIdentity is which embedding endpoint a stated limit was stated by. It is the
// subset of BuildConditions that describes the BACKEND rather than the process — the
// chunker's rule and the schema say nothing about what a server will accept.
type endpointIdentity struct {
	Provider      string `json:"provider"`
	BaseURL       string `json:"base_url"`
	Model         string `json:"model"`
	ModelIdentity string `json:"model_identity"`
}

// statedBoundRecord is the file's whole content: whose limit, and what it was.
type statedBoundRecord struct {
	Endpoint endpointIdentity `json:"endpoint"`
	// Tokens is the endpoint's own context, in the endpoint's own unit, exactly as it
	// stated it. It is not converted here — deriveInputBound's ceiling is the one place
	// a token count becomes a byte count.
	Tokens int `json:"tokens"`
}

func (s *FSGitStorage) statedBoundPath() string {
	return filepath.Join(s.baseDir, ".shoka", statedBoundFile)
}

// rememberedInputLimit returns the limit this endpoint stated last time it stated one, or
// 0 — for an absent file, an unreadable one, and for a record belonging to a different
// endpoint. Every one of those is the same answer and it is the safe one: the ladder goes
// on to ask.
func (s *FSGitStorage) rememberedInputLimit(id endpointIdentity) int {
	raw, err := os.ReadFile(s.statedBoundPath())
	if err != nil {
		return 0
	}
	var rec statedBoundRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		s.log().Warn("vector index: the stated-input-limit record could not be read; the endpoint will be asked again",
			"path", s.statedBoundPath(), "err", err)
		return 0
	}
	if rec.Endpoint != id || rec.Tokens <= 0 {
		return 0
	}
	return rec.Tokens
}

// rememberInputLimit writes the record, replacing whatever was there. A failure is WARNed
// and nothing else: the bound is already adopted in memory, so a write that fails costs
// the next start the refusal it would have saved and costs this run nothing.
func (s *FSGitStorage) rememberInputLimit(id endpointIdentity, tokens int) {
	path := s.statedBoundPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		s.log().Warn("vector index: could not keep the endpoint's stated input limit", "path", path, "err", err)
		return
	}
	raw, err := json.MarshalIndent(statedBoundRecord{Endpoint: id, Tokens: tokens}, "", "  ")
	if err != nil {
		s.log().Warn("vector index: could not keep the endpoint's stated input limit", "path", path, "err", err)
		return
	}
	// Written to a neighbour and renamed, so a reader never sees half a record and a
	// crash mid-write leaves the previous one intact.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o644); err != nil {
		s.log().Warn("vector index: could not keep the endpoint's stated input limit", "path", path, "err", err)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		s.log().Warn("vector index: could not keep the endpoint's stated input limit", "path", path, "err", err)
	}
}
