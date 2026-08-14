package librarian

import (
	"context"

	"github.com/sopranoworks/shoka/pkg/vector"
)

// Classifier is the embedding capability the librarian's chunk filter consumes.
//
// # What this used to be, and what was deleted
//
// It carried FindSimilar and Store beside Embed, backed by a bbolt keyed-vector
// store (classifier/util's KeyedVector, MemoryStore, BboltStore) and a Matcher with
// its own cosine. The 2026-08-13 reading "where the pairing is spelled" found no
// production caller of any of it — the only constructor call sites were this
// module's own tests — and that was re-verified before deletion: `NewClassifier(`,
// `FindSimilar(`, `FindTopN(` and the util store constructors appeared in test
// files only. What production reaches is exactly one method, through
// internal/tools' adapter: Embed. So that is what the interface says.
//
// KeyedVector expressed nothing vector.EvaluationVector cannot — it was that type
// minus every promise, kept apart by the module boundary — so the surface went
// rather than being ported.
type Classifier interface {
	Embed(ctx context.Context, text string) (*vector.EvaluationVector, error)
}
