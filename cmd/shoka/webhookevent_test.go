package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// TestWebhookBodyForEveryEventType is the delivered body, as bytes, for all eight event
// types a storage change can be.
//
// Two things are pinned at once. A relocation says where it came from — which is what
// project_moved could not do, and what this directive's §3 is. And every event that is not
// a relocation serializes exactly as it did before the fields existed, which is what makes
// the addition non-breaking rather than merely additive in the type.
//
// The literals are the wire, written out. A JSONEq would pass on a body whose key order or
// absent-key set had changed, and both are part of what a subscriber parsed.
func TestWebhookBodyForEveryEventType(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWebhookBodyForEveryEventType")()
	at := time.Date(2026, 8, 20, 11, 22, 33, 44, time.UTC)

	cases := []struct {
		name string
		ev   storage.ChangeEvent
		want string
	}{
		{
			name: "file_written",
			ev: storage.ChangeEvent{Event: "file_written", Namespace: "ns", Project: "proj",
				Path: "notes.md", CommitHash: "abc123", Timestamp: at},
			want: `{"event":"file_written","namespace":"ns","project":"proj","path":"notes.md","commit_hash":"abc123","timestamp":"2026-08-20T11:22:33.000000044Z"}`,
		},
		{
			name: "file_deleted",
			ev: storage.ChangeEvent{Event: "file_deleted", Namespace: "ns", Project: "proj",
				Path: "notes.md", CommitHash: "abc123", Timestamp: at},
			want: `{"event":"file_deleted","namespace":"ns","project":"proj","path":"notes.md","commit_hash":"abc123","timestamp":"2026-08-20T11:22:33.000000044Z"}`,
		},
		{
			name: "file_moved",
			ev: storage.ChangeEvent{Event: "file_moved", Namespace: "ns", Project: "proj",
				Path: "b.md", CommitHash: "abc123", Timestamp: at},
			want: `{"event":"file_moved","namespace":"ns","project":"proj","path":"b.md","commit_hash":"abc123","timestamp":"2026-08-20T11:22:33.000000044Z"}`,
		},
		{
			name: "project_created",
			ev:   storage.ChangeEvent{Event: "project_created", Namespace: "ns", Project: "proj", Timestamp: at},
			want: `{"event":"project_created","namespace":"ns","project":"proj","timestamp":"2026-08-20T11:22:33.000000044Z"}`,
		},
		{
			name: "project_deleted",
			ev:   storage.ChangeEvent{Event: "project_deleted", Namespace: "ns", Project: "proj", Timestamp: at},
			want: `{"event":"project_deleted","namespace":"ns","project":"proj","timestamp":"2026-08-20T11:22:33.000000044Z"}`,
		},
		{
			// The defect. Namespace/Project are where it is now; without the last two
			// keys the body could not say which project this had been.
			name: "project_moved",
			ev: storage.ChangeEvent{Event: "project_moved", Namespace: "newns", Project: "proj",
				OldNamespace: "oldns", OldProject: "proj", Timestamp: at},
			want: `{"event":"project_moved","namespace":"newns","project":"proj","timestamp":"2026-08-20T11:22:33.000000044Z","old_namespace":"oldns","old_project":"proj"}`,
		},
		{
			// A relocation too, and it carried an origin the bridge was dropping for
			// exactly the same reason.
			name: "project_renamed",
			ev: storage.ChangeEvent{Event: "project_renamed", Namespace: "ns", Project: "newname",
				OldNamespace: "ns", OldProject: "oldname", Timestamp: at},
			want: `{"event":"project_renamed","namespace":"ns","project":"newname","timestamp":"2026-08-20T11:22:33.000000044Z","old_namespace":"ns","old_project":"oldname"}`,
		},
		{
			// The namespace moved and no project did, so old_project is absent —
			// an origin nothing moved from is not a value to state.
			name: "namespace_renamed",
			ev: storage.ChangeEvent{Event: "namespace_renamed", Namespace: "newns",
				OldNamespace: "oldns", Timestamp: at},
			want: `{"event":"namespace_renamed","namespace":"newns","project":"","timestamp":"2026-08-20T11:22:33.000000044Z","old_namespace":"oldns"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(webhookEventFor(tc.ev))
			require.NoError(t, err)
			require.Equal(t, tc.want, string(body))
		})
	}
}

// TestWebhookBodyCarriesEveryFieldOfTheChange is the rule the defect broke, as a rule: a
// field the change carries and the body cannot state is a fact a subscriber cannot learn.
func TestWebhookBodyCarriesEveryFieldOfTheChange(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWebhookBodyCarriesEveryFieldOfTheChange")()
	full := storage.ChangeEvent{
		Event: "project_moved", Namespace: "newns", Project: "proj", Path: "p.md",
		CommitHash: "deadbeef", Timestamp: time.Date(2026, 8, 20, 0, 0, 0, 0, time.UTC),
		OldNamespace: "oldns", OldProject: "oldproj",
	}
	got := webhookEventFor(full)
	require.Equal(t, full.Event, got.Event)
	require.Equal(t, full.Namespace, got.Namespace)
	require.Equal(t, full.Project, got.Project)
	require.Equal(t, full.Path, got.Path)
	require.Equal(t, full.CommitHash, got.CommitHash)
	require.Equal(t, full.Timestamp, got.Timestamp)
	require.Equal(t, full.OldNamespace, got.OldNamespace)
	require.Equal(t, full.OldProject, got.OldProject)
}
