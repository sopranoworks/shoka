package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// A file the server cannot read as written is refused at load, and the refusal names the key.
// Nothing becomes a zero, a truncation or an unread line without saying so.
func TestLoad_AFileItCannotReadAsWrittenIsRefusedWithTheKeyNamed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLoad_AFileItCannotReadAsWrittenIsRefusedWithTheKeyNamed")()
	for _, c := range []struct{ name, yaml, key string }{
		{"a second document", "server:\n  http:\n    listen: 127.0.0.1:0\n  mcp:\n    plain:\n      listen: 127.0.0.1:0\nstorage:\n  base_dir: /srv/data\n---\nstorage:\n  base_dir: /srv/other\n", "storage"},
		{"a second document beside the legacy key", "server:\n  http:\n    listen: 127.0.0.1:0\n  mcp:\n    plain:\n      listen: 127.0.0.1:0\nstorage:\n  base_dir: /srv/data\nlibrarian:\n  classifier: {}\n---\nstorage:\n  base_dir: /srv/other\n", "storage"},
		{"keys nested under a duration", "server:\n  http:\n    listen: 127.0.0.1:0\n  mcp:\n    plain:\n      listen: 127.0.0.1:0\nstorage:\n  base_dir: /srv/data\n  drift_scan:\n    interval:\n      minutes: 5\n", "storage.drift_scan.interval"},
		{"a list under a duration", "server:\n  http:\n    listen: 127.0.0.1:0\n  mcp:\n    plain:\n      listen: 127.0.0.1:0\nstorage:\n  base_dir: /srv/data\nlibrarian:\n  request_timeout: [90s]\n", "librarian.request_timeout"},
		{"not a duration", "server:\n  http:\n    listen: 127.0.0.1:0\n  mcp:\n    plain:\n      listen: 127.0.0.1:0\nstorage:\n  base_dir: /srv/data\nlibrarian:\n  request_timeout: soon\n", "librarian.request_timeout"},
		{"a fraction for a whole number", "server:\n  http:\n    listen: 127.0.0.1:0\n  mcp:\n    plain:\n      listen: 127.0.0.1:0\nstorage:\n  base_dir: /srv/data\n  deleted_log:\n    max_entries: 10.5\n", "storage.deleted_log.max_entries"},
		{"a mapping for a string", "server:\n  http:\n    listen: 127.0.0.1:0\n  mcp:\n    plain:\n      listen: 127.0.0.1:0\nstorage:\n  base_dir:\n    path: /srv\n", "storage.base_dir"},
		{"a word for a switch", "server:\n  http:\n    listen: 127.0.0.1:0\n  mcp:\n    plain:\n      listen: 127.0.0.1:0\nstorage:\n  base_dir: /srv/data\n  index:\n    enabled: sometimes\n", "storage.index.enabled"},
		{"a value for a section", "server:\n  http:\n    listen: 127.0.0.1:0\n  mcp:\n    plain:\n      listen: 127.0.0.1:0\nstorage:\n  base_dir: /srv/data\n  index: 5\n", "storage.index"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "shoka.yaml")
			require.NoError(t, os.WriteFile(p, []byte(c.yaml), 0o600))
			cfg, err := Load(p)
			if err == nil {
				t.Fatalf("loaded: base_dir %q, drift interval %s, request_timeout %s, deleted_log.max_entries %d",
					cfg.Storage.BaseDir, cfg.Storage.DriftScan.Interval.Std(), cfg.Librarian.RequestTimeout.Std(), cfg.Storage.DeletedLog.EffectiveMaxEntries())
			}
			require.Contains(t, err.Error(), c.key)
		})
	}
}

// A closing marker with nothing after it is not a second document.
func TestLoad_AnEmptyTrailingDocumentIsNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLoad_AnEmptyTrailingDocumentIsNothing")()
	p := filepath.Join(t.TempDir(), "shoka.yaml")
	require.NoError(t, os.WriteFile(p, []byte("---\nserver:\n  http:\n    listen: 127.0.0.1:0\n  mcp:\n    plain:\n      listen: 127.0.0.1:0\nstorage:\n  base_dir: /srv/data\n---\n"), 0o600))
	cfg, err := Load(p)
	require.NoError(t, err)
	require.Equal(t, "/srv/data", cfg.Storage.BaseDir)
}
