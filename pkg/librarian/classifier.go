package librarian

import (
	"context"

	"github.com/sopranoworks/shoka/pkg/vector"
)

// Classifier is the embedding capability the librarian's chunk filter consumes.
//
// # Why the interface is one method
//
// What production reaches is exactly one method, through
// internal/tools' adapter: Embed. So that is what the interface says.
//
// KeyedVector expressed nothing vector.EvaluationVector cannot — it was that type
// minus every promise, kept apart by the module boundary — so the surface went
// rather than being ported.
type Classifier interface {
	Embed(ctx context.Context, text string) (*vector.EvaluationVector, error)
}
