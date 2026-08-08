package librariansrc_test

import (
	"context"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/pkg/librarian"
)

// pinnedCorpus returns one fixed hit list for every query, so two arms see the same
// documents whatever the model asks.
type pinnedCorpus struct {
	inner *librariansrc.Corpus
	hits  []librarian.Hit
}

func (p *pinnedCorpus) Search(context.Context, string, int) ([]librarian.Hit, error) {
	return append([]librarian.Hit(nil), p.hits...), nil
}

func (p *pinnedCorpus) List(ctx context.Context, path string) ([]librarian.Entry, error) {
	return p.inner.List(ctx, path)
}

func (p *pinnedCorpus) Read(ctx context.Context, path string, offset, limit int) ([]byte, error) {
	return p.inner.Read(ctx, path, offset, limit)
}
