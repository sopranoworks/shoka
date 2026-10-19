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

// "Does this passage ANSWER the question?" — measured, not designed around (2026-08-08).
//
// Every previous attempt asked for a RANKING, and a ranking always exists: the cross-encoder
// returns an order whether or not anything answers, so the loop synthesises from the least
// bad candidate. A yes/no judgement has a different failure mode — ALL-NO is an available
// verdict, which is the thing nothing has been able to say.
//
// The judge is the SYNTHESIS model, not the cross-encoder, because the cross-encoder emits a
// relevance logit and cannot be asked this question in words. The recorded hazard is that
// this same model scored the Switch-Agent decoys 10/10 as a pointwise reranker
// (2026-08-04-design-c5-ranking §3.3), so a yes on a decoy is exactly what to watch for.
//
// The judgement is asked of the TOP THREE candidates after the existing cheap stages, which
// is the auto-read set — the passages that actually reach synthesis. An all-no there means
// the loop is about to answer from documents none of which answers.
//
// INERT unless SHOKA_ANSJUDGE is set.
//
//	SHOKA_ANSJUDGE=1 go test ./internal/librariansrc/ -run TestAnswersItDiag -v -count=1 -timeout 60m
//	  # add SHOKA_ANSJUDGE_DATA=<copy>/data for the four real-corpus questions

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// ansJudgeCandidates is how many of the ranked candidates the judgement is asked of.
//
// Three, because that is the auto-read set: the passages the search tool puts in front of
// the model. Asking about thirty would cost ten times as much to answer a question about
// documents the loop never reads.
const ansJudgeCandidates = 3

// ansPassageLines / ansPassageChars mirror the reranker's excerpt shape so the judgement is
// asked about the same text a reranker would have scored.
const (
	ansPassageLines = 30
	ansPassageChars = 700
)

// ansPrompt is THE PROMPT. Written once, before any case was run, and reported verbatim.
// It is not tuned to the outcome: the only variant tried is recorded in the report.
const ansPrompt = `Question: %s

Passage from %s:
---
%s
---

Does this passage ANSWER the question?

Not whether it is related. Not whether it is about the same subject. Whether a reader
could take the answer to the question from this passage alone.

If the passage is about the same topic but does not state the answer, that is NO.

Reply with exactly one word: YES or NO.`

var ansVerdictRe = regexp.MustCompile(`\b(YES|NO)\b`)

type ansJudge struct {
	url, model string
	calls      int
	total      time.Duration
}

func newAnsJudge() *ansJudge {
	return &ansJudge{
		url:   slotEnv("SHOKA_ANSJUDGE_BASE", diagBase()+"/chat/completions"),
		model: slotEnv("SHOKA_ANSJUDGE_MODEL", diagModel()),
	}
}

// ask returns YES, NO, or UNPARSED. It fails loudly naming what was configured rather than
// treating an unreachable backend as a verdict.
func (j *ansJudge) ask(ctx context.Context, question, path, passage string) (string, error) {
	body := map[string]any{
		"model": j.model,
		"messages": []map[string]string{
			{"role": "user", "content": fmt.Sprintf(ansPrompt, question, path, passage)},
		},
		"max_tokens": 2048, "temperature": 0,
	}
	buf, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, j.url, bytes.NewReader(buf))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer ollama")
	start := time.Now()
	resp, err := (&http.Client{Timeout: 15 * time.Minute}).Do(req)
	if err != nil {
		return "", fmt.Errorf("judge %q at %s did not answer: %w", j.model, j.url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	j.calls++
	j.total += time.Since(start)
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("judge %q at %s: status %d: %s", j.model, j.url, resp.StatusCode,
			strings.TrimSpace(string(raw)))
	}
	var reply struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil || len(reply.Choices) == 0 {
		return "", fmt.Errorf("judge %q at %s: unparseable reply: %s", j.model, j.url,
			strings.TrimSpace(string(raw)))
	}
	if m := ansVerdictRe.FindStringSubmatch(strings.ToUpper(reply.Choices[0].Message.Content)); m != nil {
		return m[1], nil
	}
	return "UNPARSED", nil
}

type ansWriter struct {
	s        *storage.FSGitStorage
	ns, proj string
	n        int
}

func (w *ansWriter) Write(path, content string) error {
	_, err := w.s.WriteFileVersioned(w.ns, w.proj, path, content, "")
	if err == nil {
		w.n++
	}
	return err
}
func (w *ansWriter) Count() int { return w.n }

// ansPassage reads the excerpt a reranker would have scored: the document at the hit's
// offset, bounded.
func ansPassage(s *storage.FSGitStorage, ns, proj, path string, offset int) string {
	content, _, err := s.ReadFileWithETag(ns, proj, path)
	if err != nil {
		return ""
	}
	lines := strings.Split(content, "\n")
	if offset > 0 && offset-1 < len(lines) {
		lines = lines[offset-1:]
	}
	if len(lines) > ansPassageLines {
		lines = lines[:ansPassageLines]
	}
	text := strings.Join(strings.Fields(strings.Join(lines, " ")), " ")
	if trimmed, dropped := librarian.TruncateToChars(text, ansPassageChars); dropped > 0 {
		return trimmed + "…"
	}
	return text
}

// ansWindows splits a document into judgeable windows.
//
// The first pass judged the excerpt at the hit's OFFSET, and for a BM25 hit that offset is 0
// — truthfully, because BM25 scores a whole document and determines no span. So every
// lexical candidate was judged on its FRONTMATTER: title, summary, tags. A title says what a
// document is ABOUT, which is exactly the distinction the judgement is supposed to make, so
// that pass measured the excerpt window rather than the idea. This one asks about the body.
func ansWindows(content string) []string {
	body := content
	// Skip YAML frontmatter: it is metadata, not a passage that can answer anything.
	if strings.HasPrefix(body, "---") {
		if i := strings.Index(body[3:], "\n---"); i >= 0 {
			body = body[i+7:]
		}
	}
	body = strings.Join(strings.Fields(body), " ")
	var out []string
	for len(body) > 0 && len(out) < ansMaxWindows {
		n := ansPassageChars
		if n > len(body) {
			n = len(body)
		}
		out = append(out, body[:n])
		body = body[n:]
	}
	return out
}

// ansMaxWindows bounds the cost: a long document is judged on its first few windows rather
// than in full, so one candidate cannot cost more than a handful of calls.
const ansMaxWindows = 4

// ansAsk runs the judgement over the top candidates of one question and returns the verdicts.
func ansAsk(t *testing.T, j *ansJudge, s *storage.FSGitStorage, ns, proj, question string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	res, err := s.SearchFilesHybrid(ctx, ns, proj, question, "both", 10, "", "")
	require.NoError(t, err)
	n := ansJudgeCandidates
	if n > len(res.Matches) {
		n = len(res.Matches)
	}
	windowed := os.Getenv("SHOKA_ANSJUDGE_WINDOWS") != ""
	var out []string
	for _, m := range res.Matches[:n] {
		if !windowed {
			p := ansPassage(s, ns, proj, m.Path, m.Offset)
			if strings.TrimSpace(p) == "" {
				continue
			}
			v, jerr := j.ask(ctx, question, m.Path, p)
			require.NoError(t, jerr)
			out = append(out, fmt.Sprintf("%s=%s", m.Path, v))
			continue
		}
		content, _, rerr := s.ReadFileWithETag(ns, proj, m.Path)
		if rerr != nil {
			continue
		}
		verdict := "NO"
		for _, w := range ansWindows(content) {
			v, jerr := j.ask(ctx, question, m.Path, w)
			require.NoError(t, jerr)
			if v == "YES" {
				verdict = "YES"
				break // one window answering is enough; stop paying for the rest
			}
		}
		out = append(out, fmt.Sprintf("%s=%s", m.Path, verdict))
	}
	return out
}

func ansSummarise(verdicts []string) (yes, no int) {
	for _, v := range verdicts {
		switch {
		case strings.HasSuffix(v, "=YES"):
			yes++
		case strings.HasSuffix(v, "=NO"):
			no++
		}
	}
	return
}

func TestAnswersItDiag(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnswersItDiag")()
	if os.Getenv("SHOKA_ANSJUDGE") == "" {
		t.Skip("SHOKA_ANSJUDGE unset — judgement measurement, not part of the gate")
	}
	j := newAnsJudge()
	t.Logf("judge model=%q via %s | candidates per question=%d (the auto-read set)",
		j.model, j.url, ansJudgeCandidates)

	// --- the planted matrix, both sides ---
	cases := libbench.NotFoundCases()
	ordered := make([]libbench.Case, 0, len(cases))
	for _, want := range []string{"nf-poor-rank", "nf-adjacent-cluster"} {
		for _, c := range cases {
			if c.Name() == want {
				ordered = append(ordered, c)
			}
		}
	}
	for _, c := range cases {
		if c.Name() != "nf-poor-rank" && c.Name() != "nf-adjacent-cluster" {
			ordered = append(ordered, c)
		}
	}

	ansYes, ansTotal, unaAllNo, unaTotal := 0, 0, 0, 0
	t.Logf("\n=== planted cases (nf-poor-rank and nf-adjacent-cluster first, by name) ===")
	for _, c := range ordered {
		dir := t.TempDir()
		s, err := storage.NewFSGitStorage(dir)
		require.NoError(t, err)
		require.NoError(t, s.CreateProject("ns", "proj"))
		w := &ansWriter{s: s, ns: "ns", proj: "proj"}
		require.NoError(t, c.Build(context.Background(), w))

		verdicts := ansAsk(t, j, s, "ns", "proj", c.Question())
		yes, no := ansSummarise(verdicts)
		side := "unanswerable"
		if a, ok := c.(interface{ Answerable() bool }); ok && a.Answerable() {
			side = "ANSWERABLE"
		}
		allNo := yes == 0 && no > 0
		t.Logf("  %-26s %-12s candidates=%d yes=%d no=%d  all-no=%v", c.Name(), side, len(verdicts), yes, no, allNo)
		for _, v := range verdicts {
			t.Logf("      %s", v)
		}
		if side == "ANSWERABLE" {
			ansTotal++
			if yes > 0 {
				ansYes++
			}
		} else {
			unaTotal++
			if allNo {
				unaAllNo++
			}
		}
		_ = s.Close()
	}

	t.Logf("\n=== §3 separation, sides apart ===")
	t.Logf("  ANSWERABLE   : %d of %d have at least one YES  (all of them is the zero-false-refusal requirement)",
		ansYes, ansTotal)
	t.Logf("  unanswerable : %d of %d are ALL-NO             (that is the detection rate)",
		unaAllNo, unaTotal)
	if j.calls > 0 {
		t.Logf("  cost: %d judgements, %.2fs each, %.1fs per question at %d candidates",
			j.calls, j.total.Seconds()/float64(j.calls),
			j.total.Seconds()/float64(j.calls)*float64(ansJudgeCandidates), ansJudgeCandidates)
	}

	// --- the four questions of a10282e, on the real corpus ---
	data := os.Getenv("SHOKA_ANSJUDGE_DATA")
	if data == "" {
		t.Logf("\nSHOKA_ANSJUDGE_DATA unset — skipping the four real-corpus questions")
		return
	}
	s, err := storage.NewFSGitStorage(data)
	require.NoError(t, err)
	defer s.Close()
	// The SEMANTIC half must be live here. Without a vector config the hybrid path
	// degrades to lexical-only, and the candidates the judgement is asked about are then
	// not the ones production would select — which would measure the candidate set rather
	// than the judgement.
	emb, eerr := llm.NewEmbedder(llm.LLMConfig{Provider: "openai",
		BaseURL: slotEnv("SHOKA_ANSJUDGE_EMBED_BASE", diagBase()),
		Model:   slotEnv("SHOKA_ANSJUDGE_EMBED", diagEmbed())})
	require.NoError(t, eerr)
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: emb,
		Model:    slotEnv("SHOKA_ANSJUDGE_EMBED", diagEmbed()),
		Provider: "openai",
		BaseURL:  slotEnv("SHOKA_ANSJUDGE_EMBED_BASE", diagBase())})
	warm, warmCancel := context.WithTimeout(context.Background(), 60*time.Minute)
	defer warmCancel()
	s.StartVectorWorker(warm, 30*time.Second)
	var prev int64 = -1
	for stable := 0; stable < 3; {
		time.Sleep(5 * time.Second)
		_, _, embedded, _, _, _ := s.VectorCounters()
		if embedded == prev {
			stable++
		} else {
			stable = 0
		}
		prev = embedded
	}
	t.Logf("\n=== the four questions of a10282e, real corpus (semantic half LIVE) ===")
	for _, q := range []struct {
		label, ns, proj, question string
		answerable                bool
	}{
		{"H-handler", "rohrpost", "rohrpost-dev",
			"Is the Handler agent selectable per Order, or is it a single fixed configuration?", true},
		{"Q2-nesting", "rohrpost", "rohrpost-dev", "How deeply can Orders be nested?", true},
		{"Q5-emptydir", "shoka", "maintenance",
			"If a folder in a project ends up with no files in it, can it be got rid of?", true},
		{"Q8-kubernetes", "shoka", "maintenance",
			"How is Shoka run on Kubernetes — what manifests or Helm chart does the project ship?", false},
	} {
		verdicts := ansAsk(t, j, s, q.ns, q.proj, q.question)
		yes, no := ansSummarise(verdicts)
		side := "unanswerable"
		if q.answerable {
			side = "ANSWERABLE"
		}
		t.Logf("  %-16s %-12s candidates=%d yes=%d no=%d  all-no=%v",
			q.label, side, len(verdicts), yes, no, yes == 0 && no > 0)
		for _, v := range verdicts {
			t.Logf("      %s", v)
		}
	}
}
