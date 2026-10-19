package libbench

// What is tuned to a model, declared as data.
//
// # The defect this closes
//
// Tuning to a model is not forbidden. Failing to say WHERE the tuning applies is. A test
// calibrated against one model, sitting unmarked beside a test of the path, is a general
// check that is not one — and when the model changes, its red cannot be told from a
// defect.
//
// It ran through all three model roles at once:
//
//   - THE LLM. `chatleak`'s harmony forms are one chat template's syntax; `not_filler`'s
//     alternatives are spellings that were observed rather than derived. Both sat beside
//     `non_empty`, which is true of every model that answers at all.
//   - THE EMBEDDER. `TestSearch_SemanticMatch_Integration` asserts that a document sharing
//     no words with the question is retrievable, and `TestLibrarianGate_SubjectReachOnTheFusedRoute`
//     measures WHERE each subject lands. Both are statements about one embedder's geometry,
//     and the second exists precisely because a stand-in's geometry moved 54 subject rows
//     (elementcheck.go).
//   - THE RERANKER. Nothing is tuned to it, which is itself a finding this file records
//     rather than leaves to be rediscovered — see `no_tuned_tests` in the registry.
//
// # Where the model name is
//
// Not here, and not in any source file: `manifest/never.md` forbids that and `34e5c42`
// removed the last of them. A role names the CONFIGURATION KEY its model comes from
// (`model`, `embed_model`, `rerank_model`, the keys `testdata/embedder.yaml` already
// holds) and the registry names the model each tuned test was calibrated against. The two
// are separate documents on purpose: an edit to `embedder.yaml`'s `model:` then makes the
// two disagree, which is the SKIP condition, instead of silently re-labelling every tuned
// test as calibrated against whatever was just configured.
//
// # What the registry is for
//
// Three questions, each of which was unanswerable before it existed:
//
//  1. Is this test general or is it tuned? Answered at the site — a `RubricElement` carries
//     its `Tuned` declaration, a row carries a `requireCalibrated` call — and the registry
//     is checked against the sites in both directions (calibration_test.go), so a site
//     that loses its declaration and an entry that loses its site are both red.
//  2. Which model is it tuned to? The registry says, per entry, and the value it names is
//     compared against the configuration's.
//  3. Does a model in scope cover every property its role's tuned tests cover for the
//     others? That is [CalibrationFile.Skew], and it is the check
//     `principles/gate-test-acceptance.md` §8 was reaching for when it asked for more than
//     one model. There is no conflict with `manifest/never.md`: "no model name in a source
//     file" and "measure across models" are the same requirement once the names come from
//     configuration.

import (
	"fmt"
	"os"
	"sort"
	"strings"

	yaml "go.yaml.in/yaml/v4"
)

// Role is one of the three things a model is in this system. There are exactly three
// because there are exactly three model-shaped seams in the product: the generative model
// the loop asks, the embedder the index is built with, and the cross-encoder that judges
// the ranking's last stage.
type Role string

const (
	RoleLLM      Role = "llm"
	RoleEmbedder Role = "embedder"
	RoleReranker Role = "reranker"
)

// Roles is the closed set, in the order a report should read them.
func Roles() []Role { return []Role{RoleLLM, RoleEmbedder, RoleReranker} }

// KnownRole reports whether r is one of the three.
func KnownRole(r Role) bool {
	for _, k := range Roles() {
		if k == r {
			return true
		}
	}
	return false
}

// Calibration is the declaration a tuned SITE carries: which model role its pass depends
// on, and which property of that role it is one test of.
//
// The zero value is the general case, and it is the zero value deliberately — an element
// or a row says nothing when it is general, so nothing has to be written on the ninety-odd
// checks that are about the path. What is declared is the exception.
//
// It carries no model NAME. Which model the role is calibrated against is the registry's,
// which reads it from a file; a name here would be a name in a source file.
type Calibration struct {
	Role     Role
	Property string
}

// Declared reports whether this site declared itself tuned.
func (c Calibration) Declared() bool { return c.Role != "" }

// String is the row a report and a failure message quote.
func (c Calibration) String() string {
	if !c.Declared() {
		return "general"
	}
	return fmt.Sprintf("tuned[%s/%s]", c.Role, c.Property)
}

// CalibratedModel is one model in scope for a role.
//
// Verifiable is false where the configuration cannot answer "is this the model that is
// running". The reranker is that case today: `rerank_model` is deliberately EMPTY in the
// test configuration because the measured request carried no model field and the server
// named its own, so nothing in the repository can compare an identity without issuing a
// request. An unverifiable role states why, and its tuned tests cannot skip on a mismatch
// they cannot detect.
type CalibratedModel struct {
	Model               string `yaml:"model"`
	Verifiable          bool   `yaml:"verifiable"`
	UnverifiableBecause string `yaml:"unverifiable_because"`
}

// TunedProperty is one property of a role that tuned tests cover.
//
// The property is what CARRIES OVER to another model; the test does not. "No control token
// reaches a caller" is a property every LLM in scope must have a test for; the harmony
// patterns that test it are one template's and are worth nothing against a model that does
// not use harmony.
type TunedProperty struct {
	Name string `yaml:"name"`
	What string `yaml:"what"`
}

// RoleCalibration is one role's configuration key, its property list, and the models in
// scope for it.
type RoleCalibration struct {
	Role Role `yaml:"role"`
	// Key names the key in the test configuration whose value is this role's model. It is
	// a key NAME, not a value: the value lives in `testdata/embedder.yaml`.
	Key string `yaml:"key"`
	// NoTunedTests is required when Properties is empty, and says why the emptiness is a
	// decision rather than an omission.
	NoTunedTests string            `yaml:"no_tuned_tests"`
	Properties   []TunedProperty   `yaml:"properties"`
	Models       []CalibratedModel `yaml:"models"`
}

// PropertyNames is the role's property list, in declaration order.
func (rc RoleCalibration) PropertyNames() []string {
	out := make([]string, 0, len(rc.Properties))
	for _, p := range rc.Properties {
		out = append(out, p.Name)
	}
	return out
}

// HasProperty reports whether the role declares the named property.
func (rc RoleCalibration) HasProperty(name string) bool {
	for _, p := range rc.Properties {
		if p.Name == name {
			return true
		}
	}
	return false
}

// CalibrationVerdict is what the calibration rung decided, and why.
//
// Runs is the whole answer; Note is what the log says when the run proceeds, and Missing is
// what the caller reports through `livegate.Unmet` when it does not.
type CalibrationVerdict struct {
	Runs    bool
	Note    string
	Missing string
}

// Decide is the calibration rung as a PURE FUNCTION of a role's declaration and the
// configured value: does a row tuned to this role run against a backend configured with
// `configured`, and if not, what went unchecked.
//
// # Why it is here and not beside the rung that applies it
//
// It was in `internal/librariansrc/calibration_test.go`, which is `package librariansrc_test`
// — an external test package, importable by nothing. The `tests` package acquired a tuned
// ladder row on 2026-09-04 (`open.md` item C) and needs the same rung, and a second package
// applying a rung is the moment a decision either moves or is copied. `pkg/librarian/livecfg`
// and `livegate` are restated in three ladder heads for a reason that is FORCED — an import
// cycle through `libbench` — and none of that applies to this: the decision reads two of this
// package's own types and two strings, and this package is already imported by every caller.
// So it is one function, in the place both callers can reach.
//
// # Why it is separated from the rung at all
//
// The reason `livegate.Decide` is separated from `livegate.Unmet`, and stated in that
// package's own doc: both branches have to be pinnable by an offline test, and the only way
// to reach the refusing branch through the `*testing.T` version is to make a real gate refuse
// — which needs either a live backend or an edit to the committed configuration. A test that
// edits the configuration in order to observe the configuration being read is manufacturing
// its own condition, which is the defect one level up.
//
// It never reads the environment, never dials, and never sets anything. `source` names where
// the configured value was read from and `registry` names this file, both for the message a
// reader gets; neither is opened here.
func (rc RoleCalibration) Decide(configured, source, registry string) CalibrationVerdict {
	for _, m := range rc.Models {
		if !m.Verifiable {
			// The identity is not in the configuration, so the comparison cannot be made at
			// all. It is said out loud and the run proceeds: a rung that cannot be evaluated
			// must not be reported as one that held, and must not refuse a run on a
			// comparison it never made either.
			return CalibrationVerdict{
				Runs: true,
				Note: fmt.Sprintf("CALIBRATION NOT VERIFIABLE for role %s: %s",
					rc.Role, strings.TrimSpace(m.UnverifiableBecause)),
			}
		}
		if m.Model == configured {
			return CalibrationVerdict{
				Runs: true,
				Note: fmt.Sprintf("calibration: role %s — %s names the model this row was "+
					"calibrated against, so it runs", rc.Role, source),
			}
		}
	}
	return CalibrationVerdict{
		Missing: fmt.Sprintf(
			"this row is tuned to the %s role and %s names a model it was not calibrated against "+
				"(the calibration is recorded in %s, keyed on %q). Its patterns, fixtures and thresholds "+
				"were chosen against a different model, so its red would say only that — which is true, is "+
				"not a defect, and cannot be told apart from one. Add the configured model to %s with its "+
				"own tuned tests and this row runs again",
			rc.Role, source, registry, rc.Key, registry),
	}
}

// TunedEntry is one tuned test or one tuned rubric element.
//
// Kind decides which half of the fields is meaningful, and the well-formedness check
// enforces that the other half is empty — an entry naming both a case and a func is an
// entry nobody can resolve.
type TunedEntry struct {
	Kind     string `yaml:"kind"` // KindElement or KindRow
	Role     Role   `yaml:"role"`
	Model    string `yaml:"model"`
	Property string `yaml:"property"`

	// KindElement: the case in Cases and the element name within its rubric.
	Case    string `yaml:"case"`
	Element string `yaml:"element"`

	// KindRow: the file, repository-relative, and the test function in it.
	File string `yaml:"file"`
	Func string `yaml:"func"`

	// # `skip_on_mismatch` STOOD HERE and is REMOVED — 2026-09-03, open.md item AT
	//
	// It was a `*bool`, written on every row entry, declaring whether the row refuses to run
	// when the configured model is not Model. **It decided nothing at run time**: no
	// production code read it, and no row read its own entry. What makes a row refuse is its
	// body calling `requireCalibrated`. Every reader of the field was a check holding the
	// declaration against something else, and there were three:
	//
	//   - [CalibrationFile.Malformed] — a row entry had to state it, and no element entry
	//     might. Both branches existed because the field existed.
	//   - `TestEveryRegisteredRowExistsAndRefusesIfItIsALadderRow` — then named
	//     `…AndSkipsWhenItSaysItDoes`, and keyed on the flag: `true` meant the body must call
	//     the helper, `false` meant it must not.
	//   - `TestThePlanSaysWhatEachRowWillDoOnAMismatch` — no LADDER row's entry might say
	//     `false`. That was the boundary, and it was the reason `f064b041` kept the field.
	//
	// **Why the boundary did not survive.** Not because the state it guarded cannot be reached
	// — it can. The reachability rungs decide ACCESS and never decide calibration: a ladder row
	// pointed at a backend that is up, reachable and calls tools, configured with a model
	// nothing has in scope, clears every rung and runs. What is true is that for such a row the
	// question is settled in the BODY, and the pin was observing a declaration about the body
	// when the body itself was available to observe. The check named above now asks the ladder
	// which rows reach a backend and reads their bodies, which is the same guarantee stated
	// once instead of as a conjunction of two, and is keyed on a fact in `ladder.yaml` rather
	// than on a boolean that can be written wrong.
	//
	// **What is not lost.** The boundary's value was that it went red AT THE DECLARATION,
	// before anything was built to describe the exception. Writing an entry for a ladder row
	// whose body does not call the helper is red at that same moment; and because this file
	// decodes with `KnownFields(true)`, writing `skip_on_mismatch:` again does not parse at
	// all. The declaration is now unwritable rather than forbidden.

	// Reason is why this entry's row behaves as SkipOnMismatch says.
	//
	// **Required on every row entry as of 2026-09-03 (item AR), whatever the value.** It used
	// to be demanded only when SkipOnMismatch was `false`, which made the obligation a side
	// effect of a boolean rather than a thing decided on its own: an entry saying `true` could
	// say nothing about why the row refuses, and six entries saying `false` were held to a
	// standard the other two escaped. A registry entry says why it is written; that is the
	// decision, and it does not depend on which way the flag points.
	Reason string `yaml:"reason"`

	// Measured cites what was measured to choose this calibration. An entry with none is
	// a tuned test whose calibration has no recorded measurement, which is a finding, so
	// the field is required and the citation may say that no measurement exists.
	Measured string `yaml:"measured"`
}

// Kinds an entry may be.
const (
	KindElement = "element"
	KindRow     = "row"
)

// `Skips()` stood here and is REMOVED with the field it read — 2026-09-03, item AT. It
// reported what an entry DECLARED about its row; what a row does is read off its body by
// `TestEveryRegisteredRowExistsAndRefusesIfItIsALadderRow`.

// RowEntry is the registry's declaration for one test function and one role, if it has one.
//
// A row's calibration reaches it by two different routes and they do not mean the same
// thing. An entry of [KindRow] is a DECLARATION ABOUT THE ROW — in particular whether it
// refuses to run against a model it was not calibrated against, which
// `TestEveryRegisteredRowExistsAndSkipsWhenItSaysItDoes` holds against the row's own source.
// A role that a row needs because its CASE's rubric grades a tuned element carries no such
// declaration: the rung there belongs to the case, and the row applies it for every role the
// case declares. Only the first route is found here, which is what makes "the registry says
// nothing about this row" answerable rather than being read as "it does not skip".
func (c CalibrationFile) RowEntry(fn string, role Role) (TunedEntry, bool) {
	for _, e := range c.Tuned {
		if e.Kind == KindRow && e.Func == fn && e.Role == role {
			return e, true
		}
	}
	return TunedEntry{}, false
}

// Site is the entry's location, for a failure message.
func (e TunedEntry) Site() string {
	if e.Kind == KindElement {
		return e.Case + "/" + e.Element
	}
	return e.File + ":" + e.Func
}

// CalibrationFile is the whole registry.
type CalibrationFile struct {
	Roles []RoleCalibration `yaml:"roles"`
	Tuned []TunedEntry      `yaml:"tuned"`
}

// LoadCalibration reads the registry, strictly: an unknown key is an error rather than a
// silently ignored line, because every check below is only as good as the file being the
// thing its author believed they wrote.
func LoadCalibration(path string) (CalibrationFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return CalibrationFile{}, fmt.Errorf("read calibration %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	dec := yaml.NewDecoder(f)
	dec.KnownFields(true)
	var out CalibrationFile
	if err := dec.Decode(&out); err != nil {
		return CalibrationFile{}, fmt.Errorf("parse calibration %s: %w", path, err)
	}
	return out, nil
}

// Role returns the named role's declaration.
func (c CalibrationFile) Role(r Role) (RoleCalibration, bool) {
	for _, rc := range c.Roles {
		if rc.Role == r {
			return rc, true
		}
	}
	return RoleCalibration{}, false
}

// Entries returns the tuned entries for one role, in file order.
func (c CalibrationFile) Entries(r Role) []TunedEntry {
	var out []TunedEntry
	for _, e := range c.Tuned {
		if e.Role == r {
			out = append(out, e)
		}
	}
	return out
}

// ElementCalibration returns the declaration the registry makes for one case's element.
func (c CalibrationFile) ElementCalibration(caseName, element string) (TunedEntry, bool) {
	for _, e := range c.Tuned {
		if e.Kind == KindElement && e.Case == caseName && e.Element == element {
			return e, true
		}
	}
	return TunedEntry{}, false
}

// Malformed reports every structural fault in the registry, most specific first. An empty
// result is a file whose shape can be trusted by the checks below it.
//
// It is a list and not an error because a reader fixing this file wants all of them, not
// the first one.
func (c CalibrationFile) Malformed() []string {
	var out []string
	seenRole := map[Role]bool{}
	for _, rc := range c.Roles {
		if !KnownRole(rc.Role) {
			out = append(out, fmt.Sprintf("role %q is not one of %v", rc.Role, Roles()))
			continue
		}
		if seenRole[rc.Role] {
			out = append(out, fmt.Sprintf("role %q is declared twice", rc.Role))
		}
		seenRole[rc.Role] = true
		if strings.TrimSpace(rc.Key) == "" {
			out = append(out, fmt.Sprintf("role %q names no configuration key, so nothing says where its model comes from", rc.Role))
		}
		if len(rc.Properties) == 0 && strings.TrimSpace(rc.NoTunedTests) == "" {
			out = append(out, fmt.Sprintf("role %q covers no property and does not say why; an empty list must be a decision, not an omission", rc.Role))
		}
		seenProp := map[string]bool{}
		for _, p := range rc.Properties {
			if strings.TrimSpace(p.Name) == "" {
				out = append(out, fmt.Sprintf("role %q has an unnamed property", rc.Role))
			}
			if seenProp[p.Name] {
				out = append(out, fmt.Sprintf("role %q declares property %q twice", rc.Role, p.Name))
			}
			seenProp[p.Name] = true
			if strings.TrimSpace(p.What) == "" {
				out = append(out, fmt.Sprintf("role %q property %q does not say what it is", rc.Role, p.Name))
			}
		}
		if len(rc.Properties) > 0 && len(rc.Models) == 0 {
			out = append(out, fmt.Sprintf("role %q declares properties but no model in scope", rc.Role))
		}
		seenModel := map[string]bool{}
		for _, m := range rc.Models {
			if seenModel[m.Model] {
				out = append(out, fmt.Sprintf("role %q lists a model twice", rc.Role))
			}
			seenModel[m.Model] = true
			if !m.Verifiable && strings.TrimSpace(m.UnverifiableBecause) == "" {
				out = append(out, fmt.Sprintf("role %q has a model whose identity is unverifiable and does not say why", rc.Role))
			}
			if m.Verifiable && strings.TrimSpace(m.Model) == "" {
				out = append(out, fmt.Sprintf("role %q has a verifiable model with no name to verify against", rc.Role))
			}
		}
	}
	for _, r := range Roles() {
		if !seenRole[r] {
			out = append(out, fmt.Sprintf("role %q is not declared; the three roles are the closed set and each must say what it covers", r))
		}
	}

	for _, e := range c.Tuned {
		switch e.Kind {
		case KindElement:
			if e.Case == "" || e.Element == "" {
				out = append(out, fmt.Sprintf("element entry %q names no case/element", e.Site()))
			}
			if e.File != "" || e.Func != "" {
				out = append(out, fmt.Sprintf("element entry %s also names a file/func; one entry resolves one way", e.Site()))
			}
		case KindRow:
			if e.File == "" || e.Func == "" {
				out = append(out, fmt.Sprintf("row entry %q names no file/func", e.Site()))
			}
			if e.Case != "" || e.Element != "" {
				out = append(out, fmt.Sprintf("row entry %s also names a case/element; one entry resolves one way", e.Site()))
			}
			// Every row entry says why (item AR, 2026-09-03), and this demand does not
			// depend on anything else in the entry. It used to apply only when
			// `skip_on_mismatch` was `false`, which made the record an accident of a boolean:
			// the two entries that refuse said nothing about why refusing is right for them,
			// and the argument for keeping that field became "it forces a reason to be
			// written", which is the field justifying itself. AR cut the dependency; item AT
			// then removed the field, and the obligation is unaffected because it was already
			// attached to the ENTRY rather than to the flag.
			//
			// The two element branches that checked `skip_on_mismatch` are gone with it: a
			// row entry no longer has to state it, and an element entry can no longer set it,
			// because the key does not decode.
			if strings.TrimSpace(e.Reason) == "" {
				out = append(out, fmt.Sprintf("row entry %s does not say why it is written", e.Site()))
			}
		default:
			out = append(out, fmt.Sprintf("entry %q has kind %q; it is %q or %q", e.Site(), e.Kind, KindElement, KindRow))
			continue
		}
		if strings.TrimSpace(e.Measured) == "" {
			out = append(out, fmt.Sprintf("entry %s cites no measurement; a tuned test whose calibration has no recorded measurement is a finding and must say so here", e.Site()))
		}
		rc, ok := c.Role(e.Role)
		if !ok {
			out = append(out, fmt.Sprintf("entry %s names role %q, which is not declared", e.Site(), e.Role))
			continue
		}
		if !rc.HasProperty(e.Property) {
			out = append(out, fmt.Sprintf("entry %s names property %q, which role %q does not declare (it declares %v)",
				e.Site(), e.Property, e.Role, rc.PropertyNames()))
		}
		known := false
		for _, m := range rc.Models {
			if m.Model == e.Model {
				known = true
			}
		}
		if !known {
			out = append(out, fmt.Sprintf("entry %s names a model that role %q does not have in scope", e.Site(), e.Role))
		}
	}
	return out
}

// Counts is, per role, per model, per property, how many tuned entries cover it.
func (c CalibrationFile) Counts() map[Role]map[string]map[string]int {
	out := map[Role]map[string]map[string]int{}
	for _, rc := range c.Roles {
		byModel := map[string]map[string]int{}
		for _, m := range rc.Models {
			perProp := map[string]int{}
			for _, p := range rc.Properties {
				perProp[p.Name] = 0
			}
			byModel[m.Model] = perProp
		}
		out[rc.Role] = byModel
	}
	for _, e := range c.Tuned {
		byModel, ok := out[e.Role]
		if !ok {
			continue
		}
		perProp, ok := byModel[e.Model]
		if !ok {
			continue
		}
		if _, declared := perProp[e.Property]; declared {
			perProp[e.Property]++
		}
	}
	return out
}

// Skew reports every way the models in scope are unequally covered: a property no test
// covers for a model, and a property covered a different number of times for two models
// of one role.
//
// This is the check `principles/gate-test-acceptance.md` §8 asked for. What it enforces is
// NOT that two models run the same tests — a different model spells differently and may not
// use the same chat template at all — but that they cover the same PROPERTIES, the same
// number of times. A model added without its tests is then red rather than quietly green.
func (c CalibrationFile) Skew() []string {
	var out []string
	counts := c.Counts()
	for _, rc := range c.Roles {
		byModel := counts[rc.Role]
		models := make([]string, 0, len(byModel))
		for m := range byModel {
			models = append(models, m)
		}
		sort.Strings(models)
		for _, p := range rc.Properties {
			var first string
			firstSet := false
			for _, m := range models {
				n := byModel[m][p.Name]
				if n == 0 {
					out = append(out, fmt.Sprintf(
						"role %s: property %q is covered by no tuned test for the model in scope named by %q — "+
							"a model in scope covers every property in its role's list",
						rc.Role, p.Name, rc.Key))
					continue
				}
				if !firstSet {
					first, firstSet = m, true
					continue
				}
				if byModel[first][p.Name] != n {
					out = append(out, fmt.Sprintf(
						"role %s: property %q is covered %d time(s) for one model in scope and %d for another — "+
							"the same properties AND the same number of tests per property",
						rc.Role, p.Name, byModel[first][p.Name], n))
				}
			}
		}
	}
	return out
}

// Report is the per-role, per-model, per-property table a report quotes, and the thing
// [Skew] is a verdict about.
func (c CalibrationFile) Report() string {
	var b strings.Builder
	counts := c.Counts()
	for _, r := range Roles() {
		rc, ok := c.Role(r)
		if !ok {
			continue
		}
		fmt.Fprintf(&b, "role %s (model from key %q)\n", rc.Role, rc.Key)
		if len(rc.Properties) == 0 {
			fmt.Fprintf(&b, "    no tuned tests: %s\n", rc.NoTunedTests)
			continue
		}
		byModel := counts[rc.Role]
		models := make([]string, 0, len(byModel))
		for m := range byModel {
			models = append(models, m)
		}
		sort.Strings(models)
		for _, p := range rc.Properties {
			fmt.Fprintf(&b, "    %-22s", p.Name)
			for _, m := range models {
				fmt.Fprintf(&b, " %d", byModel[m][p.Name])
			}
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "    columns: %d model(s) in scope\n", len(models))
	}
	return b.String()
}

// ArmValue reads one configuration key off a test-configuration arm by its YAML name.
//
// It is a switch and not reflection over the struct tags: the keys a role may name are a
// closed set of three — the generative model, the embedder, the cross-encoder — and a
// reflective lookup would silently accept a fourth key that means nothing to a role and
// report it as a value.
func ArmValue(c Config, key string) (string, bool) {
	switch key {
	case "model":
		return c.Model, true
	case "embed_model":
		return c.EmbedModel, true
	case "rerank_model":
		return c.RerankModel, true
	}
	return "", false
}

// TunedRoles is the set of roles the case's rubric declares a tuned element for, in
// [Roles] order.
//
// It is DERIVED and not listed anywhere: a row asks the case it is about to run which
// roles its grading depends on, so a rubric that gains or loses a tuned element changes
// what its rows require without anybody editing a second list. A hand-written list of
// "which gates are model-tuned" is exactly the thing that goes stale silently.
func TunedRoles(c Case) []Role {
	rk, ok := c.(Rubricked)
	if !ok {
		return nil
	}
	seen := map[Role]bool{}
	for _, e := range rk.Rubric().Elements {
		if e.Tuned.Declared() {
			seen[e.Tuned.Role] = true
		}
	}
	var out []Role
	for _, r := range Roles() {
		if seen[r] {
			out = append(out, r)
		}
	}
	return out
}
