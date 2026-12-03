package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/internal/clientconfig"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// A client config that still holds default_namespace / default_project loads, and the CLI says once, on
// stderr, that they are no longer read.
func TestAClientConfigWithTheOldKeysLoadsAndTheCLISaysSo(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAClientConfigWithTheOldKeysLoadsAndTheCLISaysSo")()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	dir, err := clientconfig.Dir(clientconfig.DefaultEnvironment)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := "endpoint: http://127.0.0.1:1/mcp\ntoken: tok\ndefault_namespace: ns\ndefault_project: proj\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}

	var se bytes.Buffer
	stderr = &se
	defer func() { stderr = os.Stderr }()

	cfg, err := loadConfig(clientconfig.DefaultEnvironment)
	if err != nil {
		t.Fatalf("a config with the old keys must load: %v", err)
	}
	if cfg.Endpoint != "http://127.0.0.1:1/mcp" || cfg.Token != "tok" {
		t.Fatalf("the rest of the config was not read: %+v", cfg)
	}
	got := se.String()
	if strings.Count(got, "\n") != 1 || !strings.Contains(got, "default_namespace") || !strings.Contains(got, "default_project") || !strings.Contains(got, "no longer read") {
		t.Fatalf("want one stderr line naming both keys as no longer read, got %q", got)
	}

	// A config without them says nothing.
	se.Reset()
	if err := clientconfig.Save(clientconfig.DefaultEnvironment, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(clientconfig.DefaultEnvironment); err != nil || se.Len() != 0 {
		t.Fatalf("a config without the old keys: err=%v stderr=%q", err, se.String())
	}
	// And saving what was loaded drops them.
	b, _ := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if strings.Contains(string(b), "default_") {
		t.Fatalf("the saved config still holds the old keys:\n%s", b)
	}
}

// The old auth flags are refused by the flag parser like any unknown flag.
func TestAuthRefusesTheRemovedFlags(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAuthRefusesTheRemovedFlags")()
	for _, f := range []string{"--default-namespace", "--default-project"} {
		err := cmdAuth([]string{f, "x"})
		if err == nil || !strings.Contains(err.Error(), "flag provided but not defined: -"+strings.TrimPrefix(f, "--")) {
			t.Fatalf("auth %s: err = %v, want the flag parser's refusal", f, err)
		}
	}
}
