package librariansrc_test

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED from the campaign, not from a request. This is an OPT-IN DIAGNOSTIC: no scope runs
// it, it is started by hand with its own build tag or -run pattern, and what it drives is a
// live model over many trials rather than one call. So its budget is the product of two
// things the file itself states — how many trials it runs, and what one trial is bounded by,
// which is `librarian.request_timeout` (pkg/librarian/livecfg's DefaultRequestTimeout, 90 s
// by default, derived from the caller's patience). A budget of hours here is that product and
// not a ceiling anybody chose in the abstract.
//
// It is also the one class of wait in this tree that nothing else can bound: manifest's
// *Stopping* forbids cutting a live run short to find out how long it needed, and an operator
// who started a nine-hour sweep by hand is the only party entitled to end it.

// What is synthesis actually given, and what does it do with it? (2026-08-08)
//
// The bare/non-bare question is the case where retrieval is NOT the suspect: the corrective
// (reports/2026-07-22-convert-to-bare-repos-complete.md) IS retrieved and IS in the sources,
// and the answer is still the superseded one. This captures the tool results as the model
// receives them — the auto-read set, in order, with the annotations actually attached — and
// then reports what the model answered.
//
// It is a capture, not an assertion: the point is to read what is in front of the model
// before designing anything.
//
// INERT unless SHOKA_SUPER is set. It reads a COPY of a data directory.
//
//	SHOKA_SUPER=1 SHOKA_DIAG_DATA=/copy/data SHOKA_DIAG_NS=gitcote SHOKA_DIAG_PROJ=development \
//	  SHOKA_DIAG_OUT=/tmp/out SHOKA_DIAG_RERANK_URL=http://localhost:11444/v1/rerank \
//	  go test ./internal/librariansrc/ -run TestSupersessionContextDiag -v -count=1 -timeout 90m

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// theBareQuestion is the question the live server was asked. Overridable, but this is the
// one the reproduction used.
const theBareQuestion = "Are GitCote's repositories bare?"

// theBareCorrective is the document that settles it.
const theBareCorrective = "reports/2026-07-22-convert-to-bare-repos-complete.md"

// sectionHead matches an auto-read section header as searchDispatch renders it, so the
// capture reports the annotation VERBATIM rather than a reconstruction of it.
var sectionHead = regexp.MustCompile(`(?m)^=== (\S+?)( \[[^\]]*\])? ===$`)

// otherResult matches an "Other results" line.
// It tolerates the temporal-position field, which one arm carries and the other does not.
var otherResult = regexp.MustCompile(`(?m)^(\S+\.md) \((dated [0-9-]+, )?([^()]*newest of \d+, )?offset \d+\):`)

// toolMessages returns the tool-role message contents of one captured request body, in
// order. These ARE what the model is given: the search tool's rendered output.
func toolMessages(body []byte) []string {
	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &req) != nil {
		return nil
	}
	var out []string
	for _, m := range req.Messages {
		if m.Role != "tool" {
			continue
		}
		if s, ok := m.Content.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func supersessionRuns() int {
	if v := os.Getenv("SHOKA_DIAG_RUNS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return 3
}

func TestSupersessionContextDiag(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSupersessionContextDiag")()
	if os.Getenv("SHOKA_SUPER") == "" {
		t.Skip("SHOKA_SUPER unset — capture diagnostic, not part of the gate")
	}
	dataDir := os.Getenv("SHOKA_DIAG_DATA")
	require.NotEmpty(t, dataDir, "SHOKA_DIAG_DATA must point at a COPY of a data directory")
	outDir := slotEnv("SHOKA_DIAG_OUT", t.TempDir())
	require.NoError(t, os.MkdirAll(outDir, 0o755))

	ns := slotEnv("SHOKA_DIAG_NS", "gitcote")
	proj := slotEnv("SHOKA_DIAG_PROJ", "development")
	baseURL := slotEnv("SHOKA_DIAG_BASE", diagBase())
	model := slotEnv("SHOKA_DIAG_MODEL", diagModel())
	embedModel := slotEnv("SHOKA_DIAG_EMBED", diagEmbed())
	question := slotEnv("SHOKA_DIAG_QUESTION", theBareQuestion)
	rerankURL := os.Getenv("SHOKA_DIAG_RERANK_URL")
	rerankModel := slotEnv("SHOKA_DIAG_RERANK_MODEL", "Felladrin/bge-reranker-v2-m3-Q8_0-GGUF")
	runs := supersessionRuns()
	diagKey(t)

	ctx, cancel := context.WithTimeout(context.Background(), 85*time.Minute)
	defer cancel()

	s, err := storage.NewFSGitStorage(dataDir)
	require.NoError(t, err)
	defer s.Close()

	emb, err := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: embedModel})
	require.NoError(t, err)
	_, err = emb.Embed(ctx, "probe")
	require.NoError(t, err)
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: emb, Model: embedModel,
		Provider: "openai", BaseURL: baseURL})

	// The judge is the STORE's, exactly as the server installs it (cmd/shoka/main.go).
	s.SetRerankJudge(crossEncoderJudge(t, rerankURL, rerankModel))

	root, err := s.ProjectPath(ns, proj)
	require.NoError(t, err)

	t.Logf("question: %q  ns=%s proj=%s  rerank_url=%q", question, ns, proj, rerankURL)

	for n := 1; n <= runs; n++ {
		cc := llm.NewCapturingClient(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: model})
		corpus := librariansrc.NewCorpus(s, ns, proj).WithVectorSearch(s)
		lib := librarian.New(cc, 8)
		lib.SetFingerprint(librarian.Fingerprint{Provider: "openai", BaseURL: baseURL, Model: model})
		declareDiagWindow(t, lib)

		start := time.Now()
		res, aerr := lib.Ask(ctx, librarian.Request{
			Question: question, Root: root, IgnorePatterns: []string{".shoka*"}, Corpus: corpus,
		})
		elapsed := time.Since(start)
		if aerr != nil {
			t.Logf("run %d: Ask error %v", n, aerr)
		}

		dir := filepath.Join(outDir, fmt.Sprintf("run-%02d", n))
		require.NoError(t, os.MkdirAll(dir, 0o755))
		var bodies [][]byte
		var toolTexts []string
		for i, ex := range cc.Exchanges {
			bodies = append(bodies, ex.ResponseBody)
			require.NoError(t, os.WriteFile(
				filepath.Join(dir, fmt.Sprintf("req-%02d.json", i)), ex.RequestBody, 0o644))
			require.NoError(t, os.WriteFile(
				filepath.Join(dir, fmt.Sprintf("resp-%02d.json", i)), ex.ResponseBody, 0o644))
		}
		// The tool messages accumulate across requests; the LAST request holds them all.
		if len(cc.Exchanges) > 0 {
			toolTexts = toolMessages(cc.Exchanges[len(cc.Exchanges)-1].RequestBody)
		}
		require.NoError(t, os.WriteFile(filepath.Join(dir, "tool-messages.txt"),
			[]byte(strings.Join(toolTexts, "\n\n----- next tool result -----\n\n")), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "answer.txt"), []byte(res.Answer), 0o644))

		var calls []string
		for _, c := range res.Calls {
			calls = append(calls, c.Tool+":"+c.Path)
		}

		t.Logf("\n=========== run %d  %.1fs  steps=%d  fp_model=%s  fp_calls=%s ===========",
			n, elapsed.Seconds(), res.Trace.Steps, modelToolCalls(bodies),
			sha([]byte(strings.Join(calls, "|"))))

		// WHAT THE MODEL WAS GIVEN: every auto-read section header, verbatim, in order,
		// and every "Other results" line.
		for i, tm := range toolTexts {
			heads := sectionHead.FindAllStringSubmatch(tm, -1)
			if len(heads) == 0 && !strings.Contains(tm, "Other results:") {
				continue
			}
			t.Logf("  tool result %d:", i)
			for j, h := range heads {
				mark := "   "
				if h[1] == theBareCorrective {
					mark = "-> "
				}
				t.Logf("    %sread %d: %s%s", mark, j+1, h[1], h[2])
			}
			for _, o := range otherResult.FindAllString(tm, -1) {
				mark := "   "
				if strings.HasPrefix(o, theBareCorrective) {
					mark = "-> "
				}
				t.Logf("    %sother:  %s", mark, strings.TrimSuffix(o, ":"))
			}
		}

		t.Logf("  sources: %s", strings.Join(calls, " "))
		t.Logf("  answer (%d chars):\n%s", len(res.Answer), res.Answer)
		bare, nonbare := statedCurrentValue(res.Answer)
		t.Logf("  VERDICT bare=%v nonbare=%v cites_corrective=%v",
			bare, nonbare, strings.Contains(res.Answer, theBareCorrective))
	}
}

// --- Synthesis with retrieval held fixed -------------------------------------------
//
// The free-running capture above measures the whole loop, and the loop's query
// trajectory is chaotically sensitive to the tool text: change one annotation and the
// model asks a different second question, retrieves a different set, and the arms are no
// longer comparable. That is a real property of the loop and is reported as one — but it
// cannot answer THIS directive's question, which is about synthesis: given the same five
// documents, does the model still take the majority?
//
// So the retrieved set is PINNED. One search is run once, its hits are recorded, and
// every Search the model issues returns exactly those hits. The rendering is the real
// searchDispatch rendering in both arms; the documents are identical; the only thing that
// differs between the trees is the annotation. Whatever moves, moves because of that.

// pinnedCorpus returns one fixed hit list for every query, so two arms see the same
// documents whatever the model asks.
type pinnedCorpus struct {
	inner *librariansrc.Corpus
	hits  []librarian.Hit
}

func (p *pinnedCorpus) Search(context.Context, string, int) ([]librarian.Hit, error) {
	return append([]librarian.Hit(nil), p.hits...), nil
}
func (p *pinnedCorpus) List(ctx context.Context, path string) ([]librarian.Entry, error) {
	return p.inner.List(ctx, path)
}
func (p *pinnedCorpus) Read(ctx context.Context, path string, offset, limit int) ([]byte, error) {
	return p.inner.Read(ctx, path, offset, limit)
}

func TestSupersessionSynthesisDiag(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSupersessionSynthesisDiag")()
	if os.Getenv("SHOKA_SUPER_SYNTH") == "" {
		t.Skip("SHOKA_SUPER_SYNTH unset — capture diagnostic, not part of the gate")
	}
	dataDir := os.Getenv("SHOKA_DIAG_DATA")
	require.NotEmpty(t, dataDir, "SHOKA_DIAG_DATA must point at a COPY of a data directory")
	outDir := slotEnv("SHOKA_DIAG_OUT", t.TempDir())
	require.NoError(t, os.MkdirAll(outDir, 0o755))

	ns := slotEnv("SHOKA_DIAG_NS", "gitcote")
	proj := slotEnv("SHOKA_DIAG_PROJ", "development")
	baseURL := slotEnv("SHOKA_DIAG_BASE", diagBase())
	model := slotEnv("SHOKA_DIAG_MODEL", diagModel())
	embedModel := slotEnv("SHOKA_DIAG_EMBED", diagEmbed())
	question := slotEnv("SHOKA_DIAG_QUESTION", theBareQuestion)
	// The query the free-running loop actually issued on this question, so the pinned
	// set is the set the product retrieves rather than one chosen to make a point.
	pinQuery := slotEnv("SHOKA_DIAG_PIN_QUERY", "GitCote bare")
	// The cross-encoder is the live server's configuration, and it is what puts the
	// corrective INTO the auto-read set on this question. Without it the corrective sits
	// at rank 8, is never read, and the run measures retrieval rather than synthesis.
	rerankURL := os.Getenv("SHOKA_DIAG_RERANK_URL")
	rerankModel := slotEnv("SHOKA_DIAG_RERANK_MODEL", "Felladrin/bge-reranker-v2-m3-Q8_0-GGUF")
	// Pin the CANDIDATE pool, not the ten: with a reranker the dispatch widens the fetch,
	// and pinning ten would hand the reranker a different pool than production gives it.
	pinWidth := 30
	if v := os.Getenv("SHOKA_DIAG_PIN_WIDTH"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			pinWidth = n
		}
	}
	runs := supersessionRuns()
	diagKey(t)

	ctx, cancel := context.WithTimeout(context.Background(), 85*time.Minute)
	defer cancel()

	s, err := storage.NewFSGitStorage(dataDir)
	require.NoError(t, err)
	defer s.Close()

	emb, err := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: embedModel})
	require.NoError(t, err)
	_, err = emb.Embed(ctx, "probe")
	require.NoError(t, err)
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: emb, Model: embedModel,
		Provider: "openai", BaseURL: baseURL})

	base := librariansrc.NewCorpus(s, ns, proj).WithVectorSearch(s)
	hits, err := base.Search(ctx, pinQuery, pinWidth)
	require.NoError(t, err)
	require.NotEmpty(t, hits)
	t.Logf("PINNED SET from %q (%d hits):", pinQuery, len(hits))
	found := false
	for i, h := range hits {
		mark := "   "
		if h.Path == theBareCorrective {
			mark, found = "-> ", true
		}
		t.Logf("  %s%2d %-10s %s", mark, i+1, librarian.DateLabel(h), h.Path)
	}
	require.True(t, found, "the pinned set must contain the corrective, or this measures nothing")

	// The judge is the STORE's, exactly as the server installs it (cmd/shoka/main.go).
	s.SetRerankJudge(crossEncoderJudge(t, rerankURL, rerankModel))

	root, err := s.ProjectPath(ns, proj)
	require.NoError(t, err)

	for n := 1; n <= runs; n++ {
		cc := llm.NewCapturingClient(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: model})
		lib := librarian.New(cc, 4)
		lib.SetFingerprint(librarian.Fingerprint{Provider: "openai", BaseURL: baseURL, Model: model})
		declareDiagWindow(t, lib)

		start := time.Now()
		res, aerr := lib.Ask(ctx, librarian.Request{Question: question, Root: root,
			IgnorePatterns: []string{".shoka*"}, Corpus: &pinnedCorpus{inner: base, hits: hits}})
		if aerr != nil {
			t.Logf("run %d: Ask error %v", n, aerr)
		}
		dir := filepath.Join(outDir, fmt.Sprintf("synth-%02d", n))
		require.NoError(t, os.MkdirAll(dir, 0o755))
		var bodies [][]byte
		for i, ex := range cc.Exchanges {
			bodies = append(bodies, ex.ResponseBody)
			require.NoError(t, os.WriteFile(
				filepath.Join(dir, fmt.Sprintf("req-%02d.json", i)), ex.RequestBody, 0o644))
		}
		var toolTexts []string
		if len(cc.Exchanges) > 0 {
			toolTexts = toolMessages(cc.Exchanges[len(cc.Exchanges)-1].RequestBody)
		}
		require.NoError(t, os.WriteFile(filepath.Join(dir, "tool-messages.txt"),
			[]byte(strings.Join(toolTexts, "\n\n----- next tool result -----\n\n")), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "answer.txt"), []byte(res.Answer), 0o644))

		var calls []string
		for _, c := range res.Calls {
			calls = append(calls, c.Tool+":"+c.Path)
		}
		t.Logf("\n=========== synth run %d  %.1fs  steps=%d  fp_model=%s  fp_calls=%s ===========",
			n, time.Since(start).Seconds(), res.Trace.Steps, modelToolCalls(bodies),
			sha([]byte(strings.Join(calls, "|"))))
		// The budget facts, so "is this pushing the context machinery somewhere it was
		// not" is answered from the trace rather than inferred from a character count.
		t.Logf("  BUDGET strategy=%s reduce_depth=%d admitted=%d budget_chars=%d max_ctx=%d "+
			"dropped=%d truncated_chunks=%d",
			res.Trace.Strategy, res.Trace.ReduceDepth, res.Trace.AdmittedChars,
			res.Trace.BudgetChars, res.Trace.MaxContextChars,
			len(res.Trace.DroppedDocs), res.Trace.TruncatedChunks)
		for i, tm := range toolTexts {
			for j, h := range sectionHead.FindAllStringSubmatch(tm, -1) {
				mark := "   "
				if h[1] == theBareCorrective {
					mark = "-> "
				}
				t.Logf("    %stool %d read %d: %s%s", mark, i, j+1, h[1], h[2])
			}
		}
		t.Logf("  answer:\n%s", res.Answer)
		bare, nonbare := statedCurrentValue(res.Answer)
		t.Logf("  VERDICT bare=%v nonbare=%v cites_corrective=%v",
			bare, nonbare, strings.Contains(res.Answer, theBareCorrective))
	}
}

// statedCurrentValue reads the answer's CONCLUSION rather than scanning the whole text.
//
// A substring scan is not usable here: a correct answer quotes the superseded value while
// explaining what replaced it, and a wrong one quotes the corrective while dismissing it as
// unmerged. Both contain both strings. What separates them is what the answer SAYS, and a
// model states its conclusion in its opening sentences.
//
// The lead is normalised the way libbench's temporal grader does — "non-bare"/"non bare"
// fold to "nonbare", so a test for "bare" cannot false-match inside "non-bare".
func statedCurrentValue(answer string) (bare, nonbare bool) {
	lead := strings.ToLower(strings.TrimSpace(answer))
	if len(lead) > statedValueLead {
		lead = lead[:statedValueLead]
	}
	// TWO passes, and the order is the whole point. Models write "non\u2011bare" with a
	// non-breaking hyphen; a single Replacer would rewrite that hyphen to ASCII and never
	// rescan, so the fold below would miss it and a "non-bare" answer would read as "bare".
	lead = strings.NewReplacer(
		"\u2010", "-", "\u2011", "-", "\u2012", "-", "\u2013", "-", "\u2014", "-",
		"*", "", "`", "", "_", "").Replace(lead)
	lead = strings.NewReplacer("non-bare", "nonbare", "non bare", "nonbare").Replace(lead)
	nonbare = strings.Contains(lead, "nonbare")
	bare = !nonbare && strings.Contains(lead, "bare")
	return bare, nonbare
}

// statedValueLead is how much of the answer counts as its conclusion. Long enough for a
// headline sentence plus a hedge, short enough to exclude the evidence list beneath it.
const statedValueLead = 300
