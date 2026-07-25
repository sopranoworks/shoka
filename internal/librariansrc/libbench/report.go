package libbench

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// diffEpsilon is the CorrectRate band within which a cell counts as "steady"
// rather than a regression or improvement.
const diffEpsilon = 0.005

// CellSummary aggregates all trials of one (Config × Case) cell.
type CellSummary struct {
	Config Config `json:"config"`
	Case   string `json:"case"`

	Trials   int `json:"trials"`   // scored (excluded ones are dropped)
	Excluded int `json:"excluded"` // environmental failures, not scored

	CorrectRate       float64 `json:"correct_rate"`
	MeanScore         float64 `json:"mean_score"`
	EmptyRate         float64 `json:"empty_rate"`
	RawHarmonyRate    float64 `json:"raw_harmony_rate"`
	StrippedCleanRate float64 `json:"stripped_clean_rate"`
	ExhaustedRate     float64 `json:"exhausted_rate"`
	ForcedFinalRate   float64 `json:"forced_final_rate"`
	MaxContextTokens  int     `json:"max_context_tokens"`
	MedianWallMS      int64   `json:"median_wall_ms"`
}

// cellKey is the baseline/diff key. It encodes the FULL config (the confound
// guard: a model/ctx/steps/temperature change makes a distinct key, so it shows as
// `new`, never a spurious regression) plus the case name.
func cellKey(cfg Config, caseName string) string {
	return fmt.Sprintf("%s|%s|%s|%s|ms%d|t%.2f|vec%v|suffix=%q|%s",
		cfg.Provider, cfg.BaseURL, cfg.Model, cfg.EmbedModel,
		cfg.MaxSteps, cfg.Temperature, cfg.Vector, cfg.SystemSuffix, caseName)
}

// Summarize groups trial records into per-cell summaries. Excluded trials are
// counted but never scored (design §2.3 environmental exclusion).
func Summarize(records []TrialRecord) []CellSummary {
	type acc struct {
		cfg      Config
		caseName string
		scored   []TrialRecord
		excluded int
	}
	order := []string{}
	byKey := map[string]*acc{}
	for _, r := range records {
		k := cellKey(r.Config, r.Case)
		a := byKey[k]
		if a == nil {
			a = &acc{cfg: r.Config, caseName: r.Case}
			byKey[k] = a
			order = append(order, k)
		}
		if r.Excluded {
			a.excluded++
			continue
		}
		a.scored = append(a.scored, r)
	}

	var out []CellSummary
	for _, k := range order {
		a := byKey[k]
		cs := CellSummary{Config: a.cfg, Case: a.caseName, Trials: len(a.scored), Excluded: a.excluded}
		if n := len(a.scored); n > 0 {
			var correct, empty, harmony, clean, exhausted, forced, scoreSum float64
			var wall []int64
			maxCtx := 0
			for _, r := range a.scored {
				if r.Grade.Correct {
					correct++
				}
				scoreSum += r.Grade.Score
				if r.Empty {
					empty++
				}
				if r.RawHarmonyLeak {
					harmony++
				}
				if r.StrippedClean {
					clean++
				}
				if r.BudgetExhausted {
					exhausted++
				}
				if r.ForcedFinal {
					forced++
				}
				if tok := r.MaxContextChars / 4; tok > maxCtx {
					maxCtx = tok
				}
				wall = append(wall, r.WallMS)
			}
			fn := float64(n)
			cs.CorrectRate = correct / fn
			cs.MeanScore = scoreSum / fn
			cs.EmptyRate = empty / fn
			cs.RawHarmonyRate = harmony / fn
			cs.StrippedCleanRate = clean / fn
			cs.ExhaustedRate = exhausted / fn
			cs.ForcedFinalRate = forced / fn
			cs.MaxContextTokens = maxCtx
			cs.MedianWallMS = median(wall)
		}
		out = append(out, cs)
	}
	return out
}

func median(xs []int64) int64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]int64(nil), xs...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[len(s)/2]
}

// RenderSummary renders the per-cell SummaryTable (one row per Config × Case).
func RenderSummary(summaries []CellSummary) string {
	var b strings.Builder
	b.WriteString("| config | model | eff-ctx | steps | temp | vec | case | trials | excl | correct | score | empty | raw-harmony | clean | exhausted | forced | max-ctx-tok | median-ms |\n")
	b.WriteString("|--------|-------|---------|-------|------|-----|------|--------|------|---------|-------|-------|-------------|-------|-----------|--------|-------------|-----------|\n")
	for _, s := range summaries {
		fmt.Fprintf(&b, "| %s | %s | %d | %d | %.1f | %v | %s | %d | %d | %.0f%% | %.2f | %.0f%% | %.0f%% | %.0f%% | %.0f%% | %.0f%% | %d | %d |\n",
			s.Config.Name, s.Config.Model, s.Config.EffectiveCtx, s.Config.MaxSteps, s.Config.Temperature, s.Config.Vector,
			s.Case, s.Trials, s.Excluded,
			s.CorrectRate*100, s.MeanScore, s.EmptyRate*100, s.RawHarmonyRate*100, s.StrippedCleanRate*100,
			s.ExhaustedRate*100, s.ForcedFinalRate*100, s.MaxContextTokens, s.MedianWallMS)
	}
	return b.String()
}

//go:embed baseline.json
var baselineJSON []byte

// LoadBaseline decodes the embedded baseline (a map of cellKey → CellSummary).
func LoadBaseline() (map[string]CellSummary, error) {
	base := map[string]CellSummary{}
	trimmed := strings.TrimSpace(string(baselineJSON))
	if trimmed == "" || trimmed == "{}" {
		return base, nil
	}
	if err := json.Unmarshal(baselineJSON, &base); err != nil {
		return nil, fmt.Errorf("parse baseline: %w", err)
	}
	return base, nil
}

// DiffRow is one cell's verdict against the baseline.
type DiffRow struct {
	Config      Config  `json:"config"`
	Case        string  `json:"case"`
	Verdict     string  `json:"verdict"` // regression | improvement | steady | new
	CorrectNow  float64 `json:"correct_now"`
	CorrectBase float64 `json:"correct_base"`
}

// Diff compares current summaries against the baseline, keyed on the FULL config.
func Diff(current []CellSummary, baseline map[string]CellSummary) []DiffRow {
	var out []DiffRow
	for _, cs := range current {
		row := DiffRow{Config: cs.Config, Case: cs.Case, CorrectNow: cs.CorrectRate}
		base, ok := baseline[cellKey(cs.Config, cs.Case)]
		switch {
		case !ok:
			row.Verdict = "new"
		default:
			row.CorrectBase = base.CorrectRate
			switch {
			case cs.CorrectRate < base.CorrectRate-diffEpsilon:
				row.Verdict = "regression"
			case cs.CorrectRate > base.CorrectRate+diffEpsilon:
				row.Verdict = "improvement"
			default:
				row.Verdict = "steady"
			}
		}
		out = append(out, row)
	}
	return out
}

// HasRegression reports whether any diff row is a regression.
func HasRegression(rows []DiffRow) bool {
	for _, r := range rows {
		if r.Verdict == "regression" {
			return true
		}
	}
	return false
}

// RenderDiff renders the baseline DiffTable.
func RenderDiff(rows []DiffRow) string {
	var b strings.Builder
	b.WriteString("| config | case | verdict | correct now→base |\n")
	b.WriteString("|--------|------|---------|------------------|\n")
	for _, r := range rows {
		fmt.Fprintf(&b, "| %s | %s | %s | %.0f%%→%.0f%% |\n",
			r.Config.Name, r.Case, r.Verdict, r.CorrectNow*100, r.CorrectBase*100)
	}
	return b.String()
}

// Report is the full JSON artifact (summaries + every trial).
type Report struct {
	Summaries []CellSummary `json:"summaries"`
	Diff      []DiffRow     `json:"diff"`
	Trials    []TrialRecord `json:"trials"`
}
