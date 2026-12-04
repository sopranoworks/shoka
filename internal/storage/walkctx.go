package storage

import (
	"context"
	"fmt"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	gitstorage "github.com/go-git/go-git/v5/storage"
)

// openForWalk opens a project's repository for a walk of its history that ends when ctx does.
// Every object a walk takes, a commit, a tree or a blob, is asked of the storer, so a walk that
// is going through history for one answer, or for none, is ended at its next object.
func openForWalk(ctx context.Context, projectPath string) (*git.Repository, error) {
	r, err := git.PlainOpen(projectPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open git repository: %w", err)
	}
	r.Storer = whileCtx{Storer: r.Storer, ctx: ctx}
	return r, nil
}

// whileCtx hands out objects while its context lasts.
type whileCtx struct {
	gitstorage.Storer
	ctx context.Context
}

func (s whileCtx) EncodedObject(t plumbing.ObjectType, h plumbing.Hash) (plumbing.EncodedObject, error) {
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	return s.Storer.EncodedObject(t, h)
}
