package librariansrc_test

// The four gates, cheapest first (2026-08-12 directive "mmr must win corpus").
//
// Each gate is its own subtest and each STOPS THE RUN when it fails, so a later gate is never
// reached "to see what happens" — which is what the last three runs spent their time on. Gate 1
// costs seconds and no backend; gate 2 costs one indexing pass and four searches per question;
// gate 3 asks FOUR questions, not the corpus.
//
// MEASURES THE SHIPPED PIPELINE ONLY. No MMR, no redundancy penalty, no dedup, no per-source
// cap, no clustering; no constant, ranking rule, seat selection or synthesis changed. Ranks and
// seats only — no answer verdicts.
//
// INERT unless SHOKA_MUSTWIN is set.
//
//	SHOKA_MUSTWIN=1 go test ./internal/librariansrc/ -run TestMustWin -v -count=1 -timeout 180m

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian"
)

// mustWinGate3Questions is how many questions gate 3 asks. Four, per the directive — the point
// of the gate is to hear the model's own queries before spending an hour on them.
const mustWinGate3Questions = 4

func mustWinConfig(t *testing.T) libbench.Config {
	t.Helper()
	cfg := libbench.DefaultConfig
	cfg.Name = "mustwin"
	cfg.Vector = true
	cfg.EmbedModel = slotEnv("SHOKA_DIAG_EMBED", "nomic-embed-text")
	cfg.Model = slotEnv("SHOKA_DIAG_MODEL", "gpt-oss:20b")
	cfg.BaseURL = slotEnv("SHOKA_DIAG_BASE", "http://localhost:11434/v1")
	cfg.Rerank = true
	cfg.RerankURL = slotEnv("SHOKA_DIAG_RERANK_URL", "http://localhost:11444/v1/rerank")
	cfg.RerankModel = slotEnv("SHOKA_DIAG_RERANK_MODEL", "")
	cfg.CanonicalizeState = true
	t.Setenv("OPENAI_API_KEY", "ollama")
	return cfg
}

func mustWinSpec() libbench.MustWinSpec { return libbench.DefaultMustWinSpec() }

func TestMustWin(t *testing.T) {
	if os.Getenv("SHOKA_MUSTWIN") == "" {
		t.Skip("SHOKA_MUSTWIN unset — staged corpus build, not part of the gate")
	}
	outDir := slotEnv("SHOKA_MUSTWIN_OUT", t.TempDir())
	require.NoError(t, os.MkdirAll(outDir, 0o755))

	spec := mustWinSpec()
	corpus, subs, err := libbench.GenerateMustWin(spec)
	require.NoError(t, err)

	// ---------------- gate 1: structure ----------------
	st, gerr := libbench.MustWinGate1(corpus, subs)
	t.Logf("\n=================== GATE 1 — STRUCTURE ===================")
	t.Logf("corpus: %d documents, %d questions, seed %#x", st.Documents, st.Questions, spec.Seed)
	t.Logf("fingerprint            : %s", st.Fingerprint)
	t.Logf("smallest group         : %d  (seat cut %d)", st.MinGroup, st.SeatCut)
	t.Logf("groups byte-identical  : %d of %d", st.CopyTextsIdentical, st.Questions)
	t.Logf("qualifier stated elsewhere, with a value, by at least: %d documents per subject",
		st.MinQualifierElse)
	t.Logf("documents carrying both facts        : %d", st.BothFacts)
	t.Logf("complements missing fact B           : %d", st.ComplementsMissing)
	t.Logf("complements naming the relation      : %d of %d", st.ComplementReachable, st.Questions)
	t.Logf("complements older than their group   : %d of %d", st.ComplementsOldest, st.Questions)
	for _, line := range corpus.ConditionReport() {
		if strings.HasPrefix(line, "kind") {
			t.Logf("  %s", line)
		}
	}
	require.NoError(t, gerr, "GATE 1 FAILED — stop here")
	t.Logf("GATE 1 PASSED")

	// ---------------- gate 2: retrieval, including single-term queries ----------------
	cfg := mustWinConfig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
	defer cancel()

	rep, rerr := libbench.RankProbe(ctx, cfg, corpus, libbench.RankOptions{
		IndexTimeout: 30 * time.Minute,
		Variants:     libbench.MustWinQueries(subs),
	})
	require.NoError(t, rerr)
	blob, merr := json.MarshalIndent(rep, "", " ")
	require.NoError(t, merr)
	require.NoError(t, os.WriteFile(filepath.Join(outDir, "mustwin-gate2.json"), blob, 0o644))

	t.Logf("\n=================== GATE 2 — RETRIEVAL ===================")
	t.Logf("indexed %d documents in %s; %d searches in %s",
		rep.Documents, rep.IndexWall.Round(time.Second), len(rep.Rows), rep.SearchWall.Round(time.Second))
	t.Logf("seat cut %d, candidate set %d; PASS = below the cut AND in the set, in EVERY question, under EVERY query",
		rep.SeatCut, rep.Limit)

	pass := mustWinReportGate2(t, rep)
	require.True(t, pass, "GATE 2 FAILED — stop here; the ranks per query type are above")
	t.Logf("GATE 2 PASSED")

	// ---------------- gate 3: four questions under the model ----------------
	ids := libbench.MustWinSubjectIDs(subs, mustWinGate3Questions)
	t.Logf("\n=================== GATE 3 — %d QUESTIONS UNDER THE MODEL ===================", len(ids))

	probeCtx, probeCancel := context.WithTimeout(context.Background(), time.Minute)
	probe, perr := librarian.NewHTTPCrossEncoder(cfg.RerankURL, cfg.RerankModel).
		Rerank(probeCtx, "probe", []string{"alpha", "beta"})
	probeCancel()
	require.NoError(t, perr, "the judge at %s did not answer", cfg.RerankURL)
	require.Len(t, probe, 2)

	g3, g3err := libbench.RunGeneratedCorpus(ctx, cfg, corpus, 1, libbench.GenRunOptions{
		AskTimeout: 10 * time.Minute, ObserveRanks: true, PhaseTiming: true,
		Questions: ids,
	})
	require.NoError(t, g3err)
	blob3, merr3 := json.MarshalIndent(g3, "", " ")
	require.NoError(t, merr3)
	require.NoError(t, os.WriteFile(filepath.Join(outDir, "mustwin-gate3.json"), blob3, 0o644))

	pass3 := mustWinReportUnderModel(t, g3, rep.SeatCut)
	require.True(t, pass3, "GATE 3 FAILED — stop here; the model's queries are above")
	t.Logf("GATE 3 PASSED")

	// ---------------- gate 4: the rest ----------------
	t.Logf("\n=================== GATE 4 — THE REST ===================")
	g4, g4err := libbench.RunGeneratedCorpus(ctx, cfg, corpus, 1, libbench.GenRunOptions{
		AskTimeout: 10 * time.Minute, ObserveRanks: true, PhaseTiming: true,
	})
	require.NoError(t, g4err)
	blob4, merr4 := json.MarshalIndent(g4, "", " ")
	require.NoError(t, merr4)
	require.NoError(t, os.WriteFile(filepath.Join(outDir, "mustwin-gate4.json"), blob4, 0o644))
	mustWinReportUnderModel(t, g4, rep.SeatCut)
	mustWinReportPhases(t, g4)
	t.Logf("\ncaptures written to %s", outDir)
}

// mustWinReportGate2 prints the complement's rank for every question under every query, and
// applies the fixed condition: below the cut AND in the set, everywhere.
func mustWinReportGate2(t *testing.T, rep *libbench.RankReport) bool {
	t.Helper()
	byVariant := map[string][]libbench.RankRow{}
	var order []string
	for _, row := range rep.Rows {
		if _, seen := byVariant[row.Variant]; !seen {
			order = append(order, row.Variant)
		}
		byVariant[row.Variant] = append(byVariant[row.Variant], row)
	}

	pass := true
	for _, name := range order {
		rows := byVariant[name]
		var comp, group, elsewhere []int
		bad := 0
		for _, r := range rows {
			comp = append(comp, r.ComplementRank)
			group = append(group, r.GroupBestRank)
			elsewhere = append(elsewhere, r.DecoyBestRank)
			if r.ComplementRank <= rep.SeatCut {
				bad++
			}
		}
		ok := bad == 0
		pass = pass && ok
		t.Logf("\n--- query: %-16s (e.g. %q)", name, rows[0].Query)
		t.Logf("  complement ranks   %s", mustWinFmt(comp))
		t.Logf("  group best         %s", mustWinFmt(group))
		t.Logf("  qualifier-elsewhere%s", mustWinFmt(elsewhere))
		t.Logf("  below the cut AND in the set: %d/%d  |  %s", len(rows)-bad, len(rows), mustWinVerdict(ok))
		if !ok {
			for _, r := range rows {
				if r.ComplementRank <= rep.SeatCut {
					t.Logf("    %s: complement at rank %d (sim %d, lex %d) for query %q",
						r.QuestionID, r.ComplementRank, r.ComplementSim, r.ComplementLex, r.Query)
				}
			}
		}
	}
	return pass
}

// mustWinReportUnderModel prints, per question, the model's own queries and where the planted
// documents landed. Ranks and seats only; the grade is in the capture and is not read here.
func mustWinReportUnderModel(t *testing.T, rep *libbench.GenRunReport, seatCut int) bool {
	t.Helper()
	degraded, calls := 0, 0
	for _, row := range rep.Rows {
		degraded += row.RerankDegraded
		calls += row.RerankCalls
	}
	t.Logf("rerank_calls %d; rerank_degraded %d", calls, degraded)
	require.Zero(t, degraded, "a reading with silent judge degradation is not a result")

	pass := true
	var comp, group []int
	verbatim, searches := 0, 0
	for _, row := range rep.Rows {
		if row.RedCell == "" {
			continue
		}
		if row.Excluded {
			t.Logf("EXCLUDED %s: %s", row.QuestionID, row.Error)
			pass = false
			continue
		}
		group = append(group, row.GroupBestFusedRank)
		comp = append(comp, row.ComplementFusedRank)

		seatsToGroup, compSeated := 0, false
		inGroup := map[string]bool{}
		for _, p := range row.DuplicatePaths {
			inGroup[p] = true
		}
		for _, p := range row.ReadPaths {
			if inGroup[p] {
				seatsToGroup++
			}
			if p == row.ComplementPath {
				compSeated = true
			}
		}
		t.Logf("  %-6s comp=%-3d group=%-3d  seats-to-group %d/%d  complement seated=%v",
			row.QuestionID, row.ComplementFusedRank, row.GroupBestFusedRank,
			seatsToGroup, len(row.ReadPaths), compSeated)
		for _, ev := range row.Searches {
			searches++
			if strings.TrimSpace(ev.Query) == strings.TrimSpace(row.Question) {
				verbatim++
			}
			mark := ""
			if r, ok := ev.Ranks["complement"]; ok && r <= seatCut {
				mark = "   <-- LIFTED IT TO THE SEATS"
				pass = false
			}
			t.Logf("      s%d comp=%-3d %q%s", ev.N, ev.Ranks["complement"], ev.Query, mark)
		}
		if row.ComplementFusedRank == 0 || row.ComplementFusedRank <= seatCut {
			pass = false
		}
	}
	t.Logf("searches: %d; identical to the question verbatim: %d", searches, verbatim)
	t.Logf("complement ranks %s", mustWinFmt(comp))
	t.Logf("group best       %s", mustWinFmt(group))
	return pass
}

func mustWinReportPhases(t *testing.T, rep *libbench.GenRunReport) {
	t.Helper()
	var total, llm, search, read, rerank, remainder, steps int64
	n := int64(0)
	for _, row := range rep.Rows {
		p := row.Phases
		if p.TotalMS == 0 {
			continue
		}
		n++
		total += p.TotalMS
		llm += p.LLMWallMS
		search += p.SearchWall
		read += p.ReadWall
		rerank += p.RerankWall
		remainder += p.RemainderMS
		steps += int64(p.LLMCalls)
	}
	if n == 0 {
		return
	}
	t.Logf("\nper-phase mean over %d rows: LLM %d | Search %d | Read %d | rerank %d | remainder %d | TOTAL %d | steps %.1f",
		n, llm/n, search/n, read/n, rerank/n, remainder/n, total/n, float64(steps)/float64(n))
	t.Logf("SUM CHECK: Σ parts %d ms vs Σ total %d ms", llm+search+read+rerank+remainder, total)
}

func mustWinFmt(v []int) string {
	s := append([]int(nil), v...)
	sort.Ints(s)
	parts := make([]string, 0, len(s))
	for _, x := range s {
		if x == 0 {
			parts = append(parts, "-")
			continue
		}
		parts = append(parts, fmt.Sprintf("%d", x))
	}
	return "[" + strings.Join(parts, " ") + "]"
}

func mustWinVerdict(ok bool) string {
	if ok {
		return "PASS"
	}
	return "FAILED"
}

// TestMustWinWhoSeatsIt — an ablation, not a mechanism (2026-08-12 directive §4).
//
// Gate 4 found the complement SEATED in 11 of 16 questions although retrieval put it at fused
// rank 13 in every one. Something between the ranking and the auto-read is putting it back, and
// I guessed wrong once already: the first build's complements were newer than their groups, so
// the bounded recency slot was the obvious suspect — dating every complement a year earlier
// changed the seated count not at all (11 of 16 both times).
//
// The remaining candidate is the cross-encoder, which reorders the thirty candidates before the
// seats are taken. This runs the SAME four questions with reranking off and changes nothing
// else. If the complement stops being seated, the judge is what seats it; if it does not, the
// judge is not, and I will have ruled out my own second guess rather than published it.
//
//	SHOKA_MUSTWIN_ABLATE=1 go test ./internal/librariansrc/ -run TestMustWinWhoSeatsIt -v -count=1
func TestMustWinWhoSeatsIt(t *testing.T) {
	if os.Getenv("SHOKA_MUSTWIN_ABLATE") == "" {
		t.Skip("SHOKA_MUSTWIN_ABLATE unset — ablation, not part of the gate")
	}
	corpus, subs, err := libbench.GenerateMustWin(mustWinSpec())
	require.NoError(t, err)
	ids := libbench.MustWinSubjectIDs(subs, mustWinGate3Questions)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
	defer cancel()

	for _, arm := range []struct {
		name   string
		rerank bool
	}{{"rerank ON (the shipped default)", true}, {"rerank OFF", false}} {
		cfg := mustWinConfig(t)
		cfg.Rerank = arm.rerank
		// Clearing the flag is NOT enough, and the first run of this ablation proved it: the
		// librarian's RerankEnabled is `rerankOn || crossEncoder != nil`, so installing an
		// endpoint turns reranking on whatever the flag says. Both arms reported
		// rerank_calls=3 — an ablation that ablated nothing. The URL has to go too.
		if !arm.rerank {
			cfg.RerankURL = ""
		}
		t.Logf("\n=================== %s ===================", arm.name)
		rep, rerr := libbench.RunGeneratedCorpus(ctx, cfg, corpus, 1, libbench.GenRunOptions{
			AskTimeout: 10 * time.Minute, ObserveRanks: true, Questions: ids,
		})
		require.NoError(t, rerr)

		seated, n := 0, 0
		for _, row := range rep.Rows {
			if row.RedCell == "" || row.Excluded {
				continue
			}
			n++
			inGroup := map[string]bool{}
			for _, p := range row.DuplicatePaths {
				inGroup[p] = true
			}
			toGroup, compSeated := 0, false
			for _, p := range row.ReadPaths {
				if inGroup[p] {
					toGroup++
				}
				if p == row.ComplementPath {
					compSeated = true
				}
			}
			if compSeated {
				seated++
			}
			t.Logf("  %-6s comp rank %-3d  seats-to-group %d/%d  complement seated=%v  rerank_calls=%d",
				row.QuestionID, row.ComplementFusedRank, toGroup, len(row.ReadPaths), compSeated, row.RerankCalls)
		}
		t.Logf("  complement seated in %d of %d", seated, n)
	}
}
