package librariansrc_test

import (
	"context"
)

// ProjectDocuments: this stand-in's project holds no documents.
func (c *pinnedCorpus) ProjectDocuments(context.Context) ([]string, error) { return nil, nil }
