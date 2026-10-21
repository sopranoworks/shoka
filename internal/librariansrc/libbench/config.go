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
//
// MaxSteps comes from the config too; an unset max_steps leaves the librarian's
// own default in force, exactly as it does for the server.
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
		MaxSteps:   b.MaxSteps,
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

// BenchFile is the YAML an operator edits to describe a matrix: an explicit list
// of configs, and/or an Axes block that sweeps CHEAP axes over an EXPLICIT model
// list (never a generated cross-product of tags, per the cost-safety rule).
type BenchFile struct {
	Configs []Config `yaml:"configs"`
	Axes    *Axes    `yaml:"axes"`
}

// Axes sweeps the cheap (per-request) axes over an explicit model list. Provider,
// BaseURL, EmbedModel and SystemSuffix come from Base; Models is REQUIRED and is
// never generated — the operator lists exactly the (already-present) tags to run.
type Axes struct {
	Base        Config    `yaml:"base"`
	Models      []string  `yaml:"models"`
	MaxSteps    []int     `yaml:"max_steps"`
	Temperature []float64 `yaml:"temperature"`
	Vector      []bool    `yaml:"vector"`
}

// Expand materializes the cross-product of the cheap axes over the explicit model
// list. Empty axis slices default to a single value from Base.
func (a *Axes) Expand() []Config {
	models := a.Models
	if len(models) == 0 {
		if a.Base.Model == "" {
			return nil
		}
		models = []string{a.Base.Model}
	}
	steps := a.MaxSteps
	if len(steps) == 0 {
		steps = []int{a.Base.MaxSteps}
	}
	temps := a.Temperature
	if len(temps) == 0 {
		temps = []float64{a.Base.Temperature}
	}
	vecs := a.Vector
	if len(vecs) == 0 {
		vecs = []bool{a.Base.Vector}
	}

	var out []Config
	for _, m := range models {
		for _, ms := range steps {
			for _, tp := range temps {
				for _, v := range vecs {
					c := a.Base
					c.Model = m
					c.MaxSteps = ms
					c.Temperature = tp
					c.Vector = v
					c.Name = fmt.Sprintf("%s/ms%d/t%.1f/vec%v", m, ms, tp, v)
					out = append(out, c)
				}
			}
		}
	}
	return out
}

// LoadConfigs resolves the --configs flag to the list of matrix cells. "default"
// (or empty) yields the single DefaultConfig; otherwise it parses the YAML file's
// explicit Configs plus any Axes.Expand().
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
	if bf.Axes != nil {
		out = append(out, bf.Axes.Expand()...)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("configs %s: no configs or axes defined", path)
	}
	for _, c := range out {
		if err := c.ValidateWindow(); err != nil {
			return nil, fmt.Errorf("configs %s: %w", path, err)
		}
	}
	// Fill an empty Name with a stable default so tables/diff keys are usable.
	for i := range out {
		if out[i].Name == "" {
			out[i].Name = fmt.Sprintf("%s/%s/ms%d", out[i].Provider, out[i].Model, out[i].MaxSteps)
		}
	}
	return out, nil
}

// DistinctModels returns the distinct (Provider, BaseURL, Model) and embed models
// referenced by the configs — the set the preflight must confirm are present.
func DistinctModels(configs []Config) []Config {
	seen := map[string]bool{}
	var out []Config
	for _, c := range configs {
		key := c.Provider + "|" + c.BaseURL + "|" + c.Model
		if !seen[key] {
			seen[key] = true
			out = append(out, c)
		}
	}
	return out
}
