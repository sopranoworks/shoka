package configload_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/configload"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// sample is a representative per-service config struct: nested sections, a
// slice, and a bool — enough to exercise strict (known-fields) decoding of both
// unknown top-level and misplaced nested keys.
type sample struct {
	Server struct {
		Listen string `yaml:"listen"`
		Debug  struct {
			DumpHTTP bool `yaml:"dump_http"`
		} `yaml:"debug"`
	} `yaml:"server"`
	Tokens []string `yaml:"tokens"`
}

func TestDecode_AcceptsValidConfig(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDecode_AcceptsValidConfig")()
	var cfg sample
	err := configload.Decode([]byte(`
server:
  listen: ":8080"
  debug:
    dump_http: true
tokens:
  - a
  - b
`), &cfg)
	if err != nil {
		t.Fatalf("Decode valid: %v", err)
	}
	if cfg.Server.Listen != ":8080" {
		t.Errorf("listen = %q, want :8080", cfg.Server.Listen)
	}
	if !cfg.Server.Debug.DumpHTTP {
		t.Error("dump_http not decoded")
	}
	if len(cfg.Tokens) != 2 {
		t.Errorf("tokens = %v, want 2 entries", cfg.Tokens)
	}
}

func TestDecode_RejectsUnknownTopLevelKey(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDecode_RejectsUnknownTopLevelKey")()
	var cfg sample
	err := configload.Decode([]byte(`
server:
  listen: ":8080"
serverr:            # typo for "server"
  listen: ":9090"
`), &cfg)
	if err == nil {
		t.Fatal("expected an error for an unknown top-level key")
	}
	if !strings.Contains(err.Error(), "serverr") {
		t.Errorf("error must name the offending key, got %v", err)
	}
}

func TestDecode_RejectsMisplacedKey(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDecode_RejectsMisplacedKey")()
	var cfg sample
	// dump_http is real but belongs under server.debug; one level too high here.
	err := configload.Decode([]byte(`
server:
  listen: ":8080"
  dump_http: true   # misplaced: belongs under server.debug
`), &cfg)
	if err == nil {
		t.Fatal("expected an error for a misplaced known key")
	}
	if !strings.Contains(err.Error(), "dump_http") {
		t.Errorf("error must name the misplaced key, got %v", err)
	}
}

// TestDecode_EmptyDocumentIsAllDefaults asserts an empty document is NOT an
// error: it leaves the struct at its zero value so the caller's own defaulting
// and validation run identically to an all-defaults file.
func TestDecode_EmptyDocumentIsAllDefaults(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDecode_EmptyDocumentIsAllDefaults")()
	var cfg sample
	if err := configload.Decode([]byte(""), &cfg); err != nil {
		t.Fatalf("empty document should decode to all-defaults, got %v", err)
	}
	if cfg.Server.Listen != "" || cfg.Server.Debug.DumpHTTP || cfg.Tokens != nil {
		t.Errorf("empty document should leave the struct zero-valued, got %+v", cfg)
	}
}

func TestLoad_ReadsFileAndDecodes(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLoad_ReadsFileAndDecodes")()
	path := filepath.Join(t.TempDir(), "cfg.yaml")
	if err := os.WriteFile(path, []byte("server:\n  listen: \":7000\"\n"), 0o600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}
	var cfg sample
	if err := configload.Load(path, &cfg); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.Listen != ":7000" {
		t.Errorf("listen = %q, want :7000", cfg.Server.Listen)
	}
}

func TestLoad_MissingFileErrors(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLoad_MissingFileErrors")()
	var cfg sample
	err := configload.Load(filepath.Join(t.TempDir(), "nope.yaml"), &cfg)
	if err == nil {
		t.Fatal("expected an error for a missing file")
	}
	if !strings.Contains(err.Error(), "read config file") {
		t.Errorf("error should name the read failure, got %v", err)
	}
}
