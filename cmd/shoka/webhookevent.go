package main

import (
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/webhooks"
)

// webhookEventFor is the whole of the bridge from a storage change to a delivered webhook
// body: every field of the change that a subscriber can read, and nothing else.
//
// It is a named function rather than a literal inside SetChangeHandler because what it
// copies IS the contract's body schema, and a field the change carries that this does not
// copy is a fact the delivered body cannot state. That is how project_moved came to
// deliver a body that could not say where the project moved from: the change had
// OldNamespace and OldProject on it and the closure copied six fields.
func webhookEventFor(ev storage.ChangeEvent) webhooks.Event {
	return webhooks.Event{
		Event:        ev.Event,
		Namespace:    ev.Namespace,
		Project:      ev.Project,
		Path:         ev.Path,
		CommitHash:   ev.CommitHash,
		Timestamp:    ev.Timestamp,
		OldNamespace: ev.OldNamespace,
		OldProject:   ev.OldProject,
	}
}
