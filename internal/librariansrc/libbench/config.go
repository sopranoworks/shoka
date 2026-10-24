package libbench

import (
	"fmt"
	"os"

	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	yaml "go.yaml.in/yaml/v4"
)

// DefaultConfig is the single live-backend config the bench uses when
// --configs=default: the backend THE DEPLOYMENT IS CONFIGURED WITH, read from
// the server's own config file (see livecfg).
//
// It was a var holding `ollama/gpt-oss:20b` at localhost:11434, described as "the
// same setup the live server runs" — a claim that was true when written and that
// nothing kept true. It is a function now because it reads a file, and it returns
// an error rather than a default because there is no default: a bench with no
// configured backend has nothing to measure, and saying so beats measuring
// something the product does not use.
func DefaultConfig() (Config, error) {
	b, err := livecfg.Resolve()
	if err != nil {
		return Config{}, err
	}
	return Config{
		Name:       b.Provider + "/" + b.Model,
		Provider:   b.Provider,
		BaseURL:    b.BaseURL,
		Model:      b.Model,
		EmbedModel: b.Classifier.Model,
	}.WithEmbedderAt(b.Classifier.Provider, b.Classifier.BaseURL), nil
}

// WithEmbedderAt returns c with the embedder's endpoint set to provider and baseURL — a
// resolved embedding block's — when either differs from the chat endpoint's. An embedder at
// the chat endpoint leaves EmbedProvider and EmbedBaseURL empty, so a Config built from a
// deployment whose two roles share an endpoint is the Config it was before the fields existed.
func (c Config) WithEmbedderAt(provider, baseURL string) Config {
	if provider != "" && provider != c.Provider {
		c.EmbedProvider = provider
	}
	if baseURL != "" && baseURL != c.BaseURL {
		c.EmbedBaseURL = baseURL
	}
	return c
}

// BenchFile is the YAML an operator edits to describe the arms: an explicit list of configs.
type BenchFile struct {
	Configs []Config `yaml:"configs"`
}

// LoadConfigs resolves the configs flag to the list of arms. "default" (or empty) yields the
// single DefaultConfig; otherwise it parses the YAML file's explicit Configs.
func LoadConfigs(path string) ([]Config, error) {
	if path == "" || path == "default" {
		cfg, err := DefaultConfig()
		if err != nil {
			return nil, fmt.Errorf("--configs=default needs the deployment's config: %w", err)
		}
		return []Config{cfg}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read configs %s: %w", path, err)
	}
	var bf BenchFile
	if err := yaml.Unmarshal(data, &bf); err != nil {
		return nil, fmt.Errorf("parse configs %s: %w", path, err)
	}
	out := append([]Config(nil), bf.Configs...)
	if len(out) == 0 {
		return nil, fmt.Errorf("configs %s: no configs defined", path)
	}
	// Fill an empty Name with a stable default so tables/diff keys are usable.
	for i := range out {
		if out[i].Name == "" {
			out[i].Name = fmt.Sprintf("%s/%s", out[i].Provider, out[i].Model)
		}
	}
	return out, nil
}
