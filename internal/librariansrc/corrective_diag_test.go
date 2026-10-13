package librariansrc_test

import (
	"context"

	"github.com/sopranoworks/shoka/pkg/librarian"
)

// Identify: this stand-in's project holds no documents.
func (c *pinnedCorpus) Identify(context.Context, string, librarian.Hints) ([]string, error) {
	return nil, nil
}
