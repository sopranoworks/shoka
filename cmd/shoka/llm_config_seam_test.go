package main

// The reader of `librarian.request_timeout`.
//
// A configuration key is only real if something reads it, and this is the one place
// that carries the librarian's ceiling out of the config and into the seam that
// applies it. Every other test of the ceiling assumes this hop: internal/config
// pins that an absent key resolves to a default, and internal/tools pins that the
// seam honours a ceiling once it has one. Neither notices if this function stops
// passing it along — the whole path would go silently unbounded again, which is
// exactly the state the key was added to end.
//
// So: a test that fails when the reader stops reading.

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// minimalDeploymentConfig writes a config with no librarian ceiling declared and
// loads it through the real parse path, which is where applyDefaults runs.
func minimalDeploymentConfig(t *testing.T) *config.Config {
	t.Helper()
	yaml := "" +
		"server:\n" +
		"  http:\n" +
		"    listen: \":8080\"\n" +
		"  mcp:\n" +
		"    oauth:\n" +
		"      listen: \":8082\"\n" +
		"storage:\n" +
		"  base_dir: \"./data\"\n"
	path := filepath.Join(t.TempDir(), "shoka.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	return cfg
}

func TestLLMConfig_CarriesTheGenerationsCeilingToTheSeam(t *testing.T) {
	t.Run("a declared ceiling reaches the seam unchanged", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Librarian.RequestTimeout = config.Duration(90 * time.Second)

		got := llmConfig(cfg)
		assert.Equal(t, 90*time.Second, got.RequestTimeout,
			"llmConfig dropped librarian.request_timeout. The seam's zero means "+
				"'no ceiling', so dropping it does not fail loudly — it restores the "+
				"unbounded generation this key exists to end")
	})

	t.Run("the server path is never handed the seam's zero", func(t *testing.T) {
		// applyDefaults is what guarantees it, and it runs on every loaded config, so
		// the guarantee is asserted through the real loader rather than restated.
		cfg := minimalDeploymentConfig(t)

		got := llmConfig(cfg)
		require.NotZero(t, got.RequestTimeout,
			"a deployment reached the seam with RequestTimeout=0, which is the seam's "+
				"spelling of 'unbounded'. Either applyDefaults stopped resolving the key "+
				"or llmConfig stopped reading it")
		assert.Equal(t, cfg.Librarian.RequestTimeout.Std(), got.RequestTimeout)
	})
}
