package libbench

// The ladder set, and what activates it.
//
// # What this answers that nothing answered before
//
// `manifest/always-hold.md` §4 holds three rows that need a deployment (thirteen until
// 2026-10-24). Whether one of
// them runs has always been decided by the `-run` pattern a caller supplied — and for
// `internal/librariansrc`, by a pattern `scripts/ci/go-test.sh` derives in shell from
// FILENAMES. Two consequences, both of them invisible from inside a run:
//
//   - Nothing in the language guarantees a ladder row is in that pattern. A row moved into a
//     `*_diag_test.go` file, or a new row written in one, leaves the ordinary suite silently
//     and every subsequent green is a green of two.
//   - "Which rows does this configuration activate" could not be asked without running them,
//     because the answer lived scattered across each row's own preconditions. A session with
//     an arm naming no `rerank_url` had no way to know, in advance, that one of them
//     had nothing to ask.
//
// [LoadLadder] reads the declarations; [Activates] is the comparison, as a pure function of
// the configuration and one row.
//
// # Why the decision is a pure function
//
// The same reason `livegate.Decide` and `calibrationDecision` are: both branches have to be
// pinnable by an offline test, and the only way to reach the unactivated branch through a
// real row is to edit the committed configuration — which is a test manufacturing the
// condition it claims to be checking. Nothing here reads the environment, dials, or opens
// any file but the path it is handed.
//
// # This is a description of the rows, not a second implementation of them
//
// A row already enforces its own preconditions, and this does not replace that: no row's
// checks are moved here, weakened, or duplicated into a second failing path.
// `TestEveryLadderRowEnforcesWhatItDeclaresItNeeds` compares each declaration against the
// row's own source, so a `needs:` entry that stops matching the code is red rather than
// decorative.

import (
	"fmt"
	"os"
	"sort"
	"strings"

	yaml "go.yaml.in/yaml/v4"
)

// The two modules a row can live in. Shoka is two Go modules joined by `go.work`, and
// `go test ./...` from the root reaches none of `pkg`'s packages — so which module a row is
// in decides which ordinary invocation reaches it, and it is recorded rather than inferred
// from the path.
const (
	LadderModuleRoot = "root"
	LadderModulePkg  = "pkg"
)

// LadderRow is one row of `manifest/always-hold.md` §4, with the configuration keys it needs
// before it has a subject.
type LadderRow struct {
	// Row is the test function's name, exactly as it is declared.
	Row string `yaml:"row"`
	// Case names the bench case, for a function that runs more than one: each is its own row
	// because each is its own subject. No row in the committed registry sets it now (the
	// three that shared `TestLibrarianGate_SynthesisCases` went 2026-10-24).
	Case string `yaml:"case"`
	// Module is LadderModuleRoot or LadderModulePkg.
	Module string `yaml:"module"`
	// Package is the import path's repository-relative directory.
	Package string `yaml:"package"`
	// File is the repository-relative path the function is declared in.
	File string `yaml:"file"`
	// Head is the ladder head the row walks — the function that resolves the test
	// configuration and applies the reachability rungs.
	Head string `yaml:"head"`
	// Needs is the configuration keys that must be non-empty for this row to have anything
	// to ask. It is NOT the whole ladder: dial, residency, credential and calibration are
	// walked at run time and cannot be read off a file.
	Needs []string `yaml:"needs"`
	// Answers is what only a deployment can answer for this row — §4's right-hand column.
	Answers string `yaml:"answers"`
}

// Site is how a row is named in a report and in a failure: the function, and the case when
// one function carries more than one subject.
func (r LadderRow) Site() string {
	if r.Case == "" {
		return r.Row
	}
	return r.Row + "/" + r.Case
}

// LadderFile is the registry as committed.
type LadderFile struct {
	Rows []LadderRow `yaml:"rows"`
}

// LoadLadder reads the registry. The decode is STRICT: a key nobody reads is a declaration
// somebody wrote and nothing acts on, which is the failure mode a registry exists to
// prevent.
func LoadLadder(path string) (LadderFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return LadderFile{}, fmt.Errorf("read ladder %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	dec := yaml.NewDecoder(f)
	dec.KnownFields(true)
	var out LadderFile
	if err := dec.Decode(&out); err != nil {
		return LadderFile{}, fmt.Errorf("parse ladder %s: %w", path, err)
	}
	return out, nil
}

// LadderNeedKeys is every configuration key a row may declare it needs, and it is exactly
// the set [ConfigValue] can read. A `needs:` entry outside it is malformed rather than
// quietly unsatisfiable.
func LadderNeedKeys() []string {
	return []string{"provider", "base_url", "model", "embed_model", "rerank_url", "rerank_model", "cross_encoder_url"}
}

// ConfigValue reads one configuration key off an arm, by the name the YAML uses.
//
// It extends [ArmValue] rather than restating it: the three model keys are that function's,
// because a role's key and a row's need are the same key when they name the same thing, and
// two switches over one file's spellings would be two places to update.
func ConfigValue(c Config, key string) (string, bool) {
	if v, ok := ArmValue(c, key); ok {
		return v, true
	}
	switch key {
	case "provider":
		return c.Provider, true
	case "base_url":
		return c.BaseURL, true
	case "rerank_url":
		return c.RerankURL, true
	case "rerank_provider":
		return c.RerankProvider, true
	case "cross_encoder_url":
		return c.CrossEncoder.URL, true
	case "rerank_project":
		return c.RerankProject, true
	}
	return "", false
}

// LadderActivation is what a configuration does to one row.
type LadderActivation struct {
	Row LadderRow
	// Active is whether the configuration names everything the row needs.
	Active bool
	// Missing is the keys it does not name, in declaration order. Empty when Active.
	Missing []string
	// Unknown is any declared need [ConfigValue] cannot read — a malformed registry, which
	// is reported rather than silently treated as satisfied or as missing.
	Unknown []string
}

// Reason is one line saying what the configuration did to this row and why.
func (a LadderActivation) Reason(source string) string {
	if len(a.Unknown) > 0 {
		return fmt.Sprintf("MALFORMED  %s — declares need(s) no configuration key answers: %s",
			a.Row.Site(), strings.Join(a.Unknown, ", "))
	}
	if a.Active {
		return fmt.Sprintf("ACTIVATED  %s — %s names %s",
			a.Row.Site(), source, strings.Join(a.Row.Needs, ", "))
	}
	return fmt.Sprintf("NOT ACTIVE %s — %s names no %s, so the row has nothing to ask",
		a.Row.Site(), source, strings.Join(a.Missing, ", "))
}

// Activates compares one row's declared needs against an arm. It is the whole of
// "activate from the configuration" that can be decided without contacting anything.
func Activates(c Config, row LadderRow) LadderActivation {
	out := LadderActivation{Row: row, Active: true}
	for _, key := range row.Needs {
		v, ok := ConfigValue(c, key)
		if !ok {
			out.Unknown = append(out.Unknown, key)
			out.Active = false
			continue
		}
		// A hosted chat model has no base_url by statement (Config.HostedChat): the vendor's own
		// endpoint, beside an embedder the arm addresses. That is the need met, not missing.
		if key == "base_url" && c.HostedChat() {
			continue
		}
		if strings.TrimSpace(v) == "" {
			out.Missing = append(out.Missing, key)
			out.Active = false
		}
	}
	return out
}

// Plan is [Activates] over the whole registry, in file order.
func (l LadderFile) Plan(c Config) []LadderActivation {
	out := make([]LadderActivation, 0, len(l.Rows))
	for _, r := range l.Rows {
		out = append(out, Activates(c, r))
	}
	return out
}

// PlanReport renders a plan for a log. It names the configuration it read so a reader is
// never left to assume which file answered.
func (l LadderFile) PlanReport(c Config, source string) string {
	var b strings.Builder
	plan := l.Plan(c)
	active := 0
	for _, a := range plan {
		if a.Active {
			active++
		}
	}
	fmt.Fprintf(&b, "ladder activation plan from %s: %d of %d rows activated\n", source, active, len(plan))
	for _, a := range plan {
		fmt.Fprintf(&b, "  %s\n", a.Reason(source))
	}
	return b.String()
}

// InModule returns the rows declared in one module, in file order.
func (l LadderFile) InModule(module string) []LadderRow {
	var out []LadderRow
	for _, r := range l.Rows {
		if r.Module == module {
			out = append(out, r)
		}
	}
	return out
}

// Functions is the distinct test function names in the registry, sorted — the set a `-run`
// pattern has to select for the ladder to be reached. A function that carries
// several subjects is one entry here and one row per subject in [LadderFile.Rows].
func (l LadderFile) Functions() []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range l.Rows {
		if r.Row != "" && !seen[r.Row] {
			seen[r.Row] = true
			out = append(out, r.Row)
		}
	}
	sort.Strings(out)
	return out
}

// Malformed reports every structural defect in the registry, so a reader gets the whole list
// rather than the first one.
func (l LadderFile) Malformed() []string {
	var out []string
	if len(l.Rows) == 0 {
		return []string{"the ladder registry declares no rows at all"}
	}
	known := map[string]bool{}
	for _, k := range LadderNeedKeys() {
		known[k] = true
	}
	seen := map[string]bool{}
	for i, r := range l.Rows {
		where := fmt.Sprintf("rows[%d] (%s)", i, r.Site())
		if strings.TrimSpace(r.Row) == "" {
			out = append(out, where+": names no row")
		}
		if r.Module != LadderModuleRoot && r.Module != LadderModulePkg {
			out = append(out, fmt.Sprintf("%s: module %q is neither %q nor %q",
				where, r.Module, LadderModuleRoot, LadderModulePkg))
		}
		if strings.TrimSpace(r.Package) == "" {
			out = append(out, where+": names no package")
		}
		if strings.TrimSpace(r.File) == "" {
			out = append(out, where+": names no file")
		}
		if strings.TrimSpace(r.Head) == "" {
			out = append(out, where+": names no ladder head, so nothing says how it reaches the configuration")
		}
		if len(r.Needs) == 0 {
			out = append(out, where+": declares no needs, and a row that needs nothing from the "+
				"configuration is not a row the configuration can activate")
		}
		for _, k := range r.Needs {
			if !known[k] {
				out = append(out, fmt.Sprintf("%s: need %q is not a configuration key (%s)",
					where, k, strings.Join(LadderNeedKeys(), ", ")))
			}
		}
		if strings.TrimSpace(r.Answers) == "" {
			out = append(out, where+": says nothing about what only a deployment can answer for it")
		}
		if seen[r.Site()] {
			out = append(out, where+": is declared twice")
		}
		seen[r.Site()] = true
	}
	return out
}
