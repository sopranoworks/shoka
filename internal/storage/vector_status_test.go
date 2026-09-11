package storage

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
	"testing"
)

// TestVectorStatus reflects the live vector config: zero value when inactive, and
// the current provider/model/base URL after SetVectorConfig — the single source of
// truth the Settings → Classifier panel reads, so it cannot drift from the worker.
func TestVectorStatus(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVectorStatus")()
	s := newTestStorage(t)

	if vs := s.VectorStatus(); vs.Configured {
		t.Fatalf("unconfigured storage: VectorStatus.Configured = true, want false (%+v)", vs)
	}

	s.SetVectorConfig(&VectorIndexConfig{
		Model:    "text-embed-x",
		Provider: "openai",
		BaseURL:  "http://a:11434/v1",
	})
	vs := s.VectorStatus()
	if !vs.Configured || vs.Provider != "openai" || vs.Model != "text-embed-x" || vs.BaseURL != "http://a:11434/v1" {
		t.Fatalf("after SetVectorConfig, VectorStatus = %+v", vs)
	}

	// A swap is reflected immediately.
	s.SetVectorConfig(&VectorIndexConfig{Model: "text-embed-x", Provider: "openai", BaseURL: "http://b:11434/v1"})
	if got := s.VectorStatus().BaseURL; got != "http://b:11434/v1" {
		t.Fatalf("after swap, VectorStatus.BaseURL = %q, want http://b:11434/v1", got)
	}

	// Deactivation returns to the zero value.
	s.SetVectorConfig(nil)
	if vs := s.VectorStatus(); vs.Configured {
		t.Fatalf("after SetVectorConfig(nil), VectorStatus.Configured = true, want false (%+v)", vs)
	}
}
