package librariansrc_test

// Questions over the datasets, generated and checked (directive 2026-10-17-questions-over-the-datasets, 1)
//
// WHAT THIS MAKES. The source passages are libbench.QuestionSetDocs: the wikipedia articles and the
// legalbench rows hold no question, so a question is generated for each, from that document alone;
// the squad and quality rows give their questions with their passage and are used as given. This
// diagnostic generates, checks, and assembles the set the bench case reads
// (libbench/testdata/dataset-questions.json).
//
// THE GENERATOR. The configured chat model (testdata/embedder.yaml `model`) through the same
// endpoint as the embedder; it is not a ranker under test. Temperature 0. Every prompt, the
// request's parameters and the full response of every call are in chat.jsonl, and the run's state
// is derived from that file alone, so a stopped run resumes where it stopped and a re-run asks the
// model nothing it has already been asked.
//
// ONE DOCUMENT AT A TIME, NOT ECHOING IT. The prompt gives the model one document and asks for one
// question answered by a fact the document states, that stands on its own, that does not reuse the
// document's title, headings or any run of three words, and that describes what it is about in
// other words than naming it. The prompt is the first prevention. The second is mechanical and
// looks at the question and its document only: a question that repeats a run of three or more
// consecutive words of its document is sent back to the model with that phrase named (the prompt
// is genRewritePrompt, the conversation is kept whole), twice at most, and a question that still
// repeats one after two rewrites is dropped and counted. Then the overlap is MEASURED afterwards
// (an_echo.py: each question against its document and against all the others, and the BM25 rank of
// its own document), and nothing is selected or dropped on that.
//
// CHECKED. A generated question is kept only if
//
//	grounded      the model's `evidence` is a verbatim sentence of the document (whitespace
//	              folded) and its `answer` is inside that evidence;
//	self-contained it does not point at "the document", "the passage", "the article", "the text";
//	answerable    the model, given the document and the question and told to answer from the
//	              document alone, gives an answer a second call judges to state the same fact as the
//	              reference answer (and does not say NOT STATED);
//	only here     for each of the ten OTHER documents scored highest for the question by BM25 over
//	              the whole corpus - the five best always, and any further one of the twenty best
//	              that contains the reference answer as a string - the model, asked whether that
//	              document states the answer, says NO.
//
// A question that fails any of these is dropped and counted by reason. The check against the others
// is bounded by those ten: it is a screen, not a proof, and the report says so.
//
// NOTHING HERE LOOKS AT A RANKER. The competitors are chosen by BM25 over the documents (this file),
// not by an embedder and not by the fused order, so the kept set is the same under every embedder.
//
// Entered by name (the head refuses the hermetic scope):
//
//	TMPDIR=<root holding shoka-*-cache> SHOKA_GEN_OUT=<dir> \
//	shoka-test -scope diag -diag TestDiagGenerateDatasetQuestions -i-understand-this-reaches-a-backend

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
)

const genPrompt = `You are writing one test question for a document search benchmark.

Below is ONE document. Write ONE question that:
1. is answered by a specific fact that this document states - nothing you would have to infer or look up elsewhere;
2. a person could ask without having seen the document and that is understood on its own: it must not say "the document", "the passage", "the article", "the text", "the page", or point at anything as "mentioned above";
3. does NOT copy the document's wording: do not reuse the document's title or headings, or any run of three or more consecutive words of the document; where the question has to say what it is about, describe the subject in your own words (what kind of thing it is, where, when, whom it concerns) instead of naming it, and use other words than the document uses for the details you ask about;
4. asks for one short fact: a name, a number, a date, a place, or a reason in a few words.

Reply with a single JSON object and nothing else:
{"question": "...", "answer": "<the short answer, copied exactly as the document states it>", "evidence": "<the one sentence of the document that states the answer, copied exactly>"}

DOCUMENT:
<<<
%s
>>>`

const genOwnPrompt = `Answer the question using ONLY the document below. Reply with the answer only, as briefly as you can. If the document does not state the answer, reply exactly: NOT STATED

QUESTION: %s

DOCUMENT:
<<<
%s
>>>`

const genSamePrompt = `Question: %s

Reference answer: %s

Candidate answer: %s

Do the reference answer and the candidate answer state the same fact? Reply with exactly one word: YES or NO.`

const genOthersPrompt = `Does the document below state the answer to the question? Reply YES only if a reader could take the answer to the question from this document alone. If the document is about the same subject or topic but does not state the answer, reply NO.

QUESTION: %s

DOCUMENT:
<<<
%s
>>>

Reply with exactly one word: YES or NO.`

const genRewritePrompt = `Your question reuses this phrase from the document, word for word: "%s".

Rewrite the question so that no three consecutive words of it appear, in that order, in the document. Describe the subject in your own words instead of naming it, and ask for the same fact. Reply with the single JSON object again, in the same form.`

var (
	genYesNo     = regexp.MustCompile(`\b(YES|NO)\b`)
	genMetaWords = regexp.MustCompile(`(?i)\b(the|this|that|above|following)\s+(document|passage|article|text|page|excerpt|paragraph)\b|\bmentioned (above|earlier|in)\b`)
	genWord      = regexp.MustCompile(`[\p{L}\p{N}]+`)
)

type genCall struct {
	Kind      string  `json:"kind"`
	Key       string  `json:"key"`
	Model     string  `json:"model"`
	Prompt    string  `json:"prompt"`
	Params    string  `json:"params"`
	Response  string  `json:"response"`
	Content   string  `json:"content"`
	LatencyMS float64 `json:"latency_ms"`
	At        string  `json:"at"`
}

type genChat struct {
	url, model string
	noThink    bool
	hc         *http.Client
	log        *os.File
	done       map[string]genCall
	calls      int
	reused     int
}

type genMsg struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func (g *genChat) ask(ctx context.Context, kind, key, prompt string, maxTokens int) (string, error) {
	return g.askMsgs(ctx, kind, key, []genMsg{{"user", prompt}}, maxTokens)
}

// askMsgs is one chat completion over a conversation. The call's identity for the record is its
// kind, its key and the whole conversation, rendered.
func (g *genChat) askMsgs(ctx context.Context, kind, key string, msgs []genMsg, maxTokens int) (string, error) {
	k := kind + "|" + key
	prompt := msgs[0].Content
	if len(msgs) > 1 {
		b, _ := json.Marshal(msgs)
		prompt = string(b)
	}
	if c, ok := g.done[k]; ok && c.Prompt == prompt {
		g.reused++
		return c.Content, nil
	}
	req := map[string]any{
		"model":       g.model,
		"messages":    msgs,
		"temperature": 0,
		"max_tokens":  maxTokens,
	}
	if g.noThink {
		req["chat_template_kwargs"] = map[string]any{"enable_thinking": false}
	}
	pb, _ := json.Marshal(map[string]any{"temperature": 0, "max_tokens": maxTokens, "chat_template_kwargs": req["chat_template_kwargs"]})
	body, _ := json.Marshal(req)
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, g.url, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Authorization", "Bearer ollama")
	t0 := time.Now()
	resp, err := g.hc.Do(hreq)
	if err != nil {
		return "", fmt.Errorf("chat %s did not answer: %w", g.url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("chat %s: status %d: %s", g.url, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var reply struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil || len(reply.Choices) == 0 {
		return "", fmt.Errorf("chat %s: unparseable reply: %s", g.url, strings.TrimSpace(string(raw)))
	}
	c := genCall{Kind: kind, Key: key, Model: reply.Model, Prompt: prompt, Params: string(pb), Response: string(raw),
		Content: reply.Choices[0].Message.Content, LatencyMS: float64(time.Since(t0)) / float64(time.Millisecond), At: time.Now().Format(time.RFC3339)}
	line, _ := json.Marshal(c)
	if _, err := g.log.Write(append(line, '\n')); err != nil {
		return "", err
	}
	g.done[k] = c
	g.calls++
	return c.Content, nil
}

func genLoadCalls(path string) (map[string]genCall, error) {
	out := map[string]genCall{}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var c genCall
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			return nil, err
		}
		out[c.Kind+"|"+c.Key] = c
	}
	return out, sc.Err()
}

// genLongestRun returns the longest run of consecutive words of the question that occurs as
// consecutive words in the document (both lowercased letters-and-digits words), and the run.
func genLongestRun(question, doc string) (int, []string) {
	q, d := genTokens(question), genTokens(doc)
	at := map[string][]int{}
	for i, w := range d {
		at[w] = append(at[w], i)
	}
	best, from := 0, 0
	for i := range q {
		for _, j := range at[q[i]] {
			n := 0
			for i+n < len(q) && j+n < len(d) && q[i+n] == d[j+n] {
				n++
			}
			if n > best {
				best, from = n, i
			}
		}
	}
	return best, q[from : from+best]
}

// ---- BM25 over the corpus -----------------------------------------------------------------------

func genTokens(s string) []string {
	var out []string
	for _, w := range genWord.FindAllString(strings.ToLower(s), -1) {
		out = append(out, w)
	}
	return out
}

type genBM25 struct {
	paths []string
	tf    []map[string]int
	dl    []float64
	df    map[string]int
	avg   float64
}

func newGenBM25(docs []libbench.PassageDoc) *genBM25 {
	b := &genBM25{df: map[string]int{}}
	tot := 0.0
	for _, d := range docs {
		toks := genTokens(d.Content)
		tf := map[string]int{}
		for _, t := range toks {
			tf[t]++
		}
		for t := range tf {
			b.df[t]++
		}
		b.paths = append(b.paths, d.Path)
		b.tf = append(b.tf, tf)
		b.dl = append(b.dl, float64(len(toks)))
		tot += float64(len(toks))
	}
	b.avg = tot / float64(len(docs))
	return b
}

// rank returns document indexes by descending BM25 score for the query (k1 1.2, b 0.75), ties by index.
func (b *genBM25) rank(query string) []int {
	const k1, bb = 1.2, 0.75
	n := float64(len(b.paths))
	seen := map[string]bool{}
	var qt []string
	for _, t := range genTokens(query) {
		if !seen[t] {
			seen[t] = true
			qt = append(qt, t)
		}
	}
	score := make([]float64, len(b.paths))
	for _, t := range qt {
		df := float64(b.df[t])
		if df == 0 {
			continue
		}
		idf := math.Log(1 + (n-df+0.5)/(df+0.5))
		for i := range b.paths {
			f := float64(b.tf[i][t])
			if f == 0 {
				continue
			}
			score[i] += idf * f * (k1 + 1) / (f + k1*(1-bb+bb*b.dl[i]/b.avg))
		}
	}
	idx := make([]int, len(b.paths))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(x, y int) bool { return score[idx[x]] > score[idx[y]] })
	return idx
}

// ---- the pipeline --------------------------------------------------------------------------------

type genCompetitor struct {
	Path    string `json:"path"`
	BM25At  int    `json:"bm25_rank"`
	Reason  string `json:"why_judged"` // top5 | holds-the-answer
	Verdict string `json:"verdict"`
}

type genAttempt struct {
	Path        string          `json:"path"`
	Source      string          `json:"source"`
	Status      string          `json:"status"` // kept | dropped
	Reason      string          `json:"reason,omitempty"`
	Question    string          `json:"question,omitempty"`
	Answer      string          `json:"answer,omitempty"`
	Evidence    string          `json:"evidence,omitempty"`
	Rewrites    int             `json:"rewrites,omitempty"`
	FirstRun    int             `json:"first_echo_run"`
	FinalRun    int             `json:"final_echo_run"`
	OwnAnswer   string          `json:"own_answer,omitempty"`
	Same        string          `json:"same_fact,omitempty"`
	Competitors []genCompetitor `json:"competitors,omitempty"`
}

var genTypography = strings.NewReplacer(
	"\u201c", "\"", "\u201d", "\"", "\u2018", "'", "\u2019", "'", "\u2013", "-", "\u2014", "-", "\u2212", "-",
	"\u00a0", " ", "\u2009", " ", "\u202f", " ", "\u2026", "...")

// genFold lowercases, folds typographic quotes and dashes to their plain forms, and folds
// whitespace, so a sentence copied back with curly quotes is still the sentence.
func genFold(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(genTypography.Replace(s))), " ")
}

func genVerdict(s string) string {
	m := genYesNo.FindStringSubmatch(strings.ToUpper(s))
	if m == nil {
		return "UNPARSED"
	}
	return m[1]
}

// genJSON extracts the first JSON object in the reply.
func genJSON(s string, into any) error {
	i, j := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if i < 0 || j < i {
		return fmt.Errorf("no JSON object in the reply")
	}
	return json.Unmarshal([]byte(s[i:j+1]), into)
}

func TestDiagGenerateDatasetQuestions(t *testing.T) {
	cfg := gateBenchConfig(t) // a ladder head: refuses in the hermetic scope by construction
	out := os.Getenv("SHOKA_GEN_OUT")
	if out == "" {
		t.Fatalf("DIAG FAIL: SHOKA_GEN_OUT is required")
	}
	if cfg.BaseURL == "" || cfg.Model == "" {
		t.Fatalf("NOT RUN: testdata/embedder.yaml names no chat model")
	}
	if cached, what := libbench.QuestionSetCached(); !cached {
		t.Fatalf("NOT RUN: the datasets are not cached - %s. This diagnostic never fetches; run cmd/bench-datasets with the TMPDIR it is given.", what)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	docs, err := libbench.QuestionSetDocs()
	if err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	byPath := map[string]libbench.PassageDoc{}
	bySource := map[string]int{}
	for _, d := range docs {
		byPath[d.Path] = d
		bySource[d.Source]++
	}
	t.Logf("corpus: %d documents %v", len(docs), bySource)

	logPath := filepath.Join(out, "chat.jsonl")
	done, err := genLoadCalls(logPath)
	if err != nil {
		t.Fatalf("DIAG FAIL: reading %s: %v", logPath, err)
	}
	lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	defer lf.Close()
	g := &genChat{
		url: strings.TrimRight(cfg.BaseURL, "/") + "/chat/completions", model: cfg.Model,
		noThink: os.Getenv("SHOKA_GEN_THINK") != "1",
		hc:      &http.Client{Timeout: cfg.RequestTimeout}, log: lf, done: done,
	}
	t.Logf("generator: chat model %q at %s, temperature 0, thinking disabled=%v, %d calls already on record", g.model, g.url, g.noThink, len(done))

	// DERIVED: a hang bound over the whole diagnostic: some five hundred documents, about eight calls
	// each, at most the request ceiling per call; go test -timeout bounds it too.
	ctx, cancel := context.WithTimeout(context.Background(), 24*time.Hour)
	defer cancel()
	bm := newGenBM25(docs)
	index := map[string]int{}
	for i, p := range bm.paths {
		index[p] = i
	}

	var sources []libbench.PassageDoc
	only := os.Getenv("SHOKA_GEN_ONLY") // a probe's narrowing; unset in the measurement
	for _, d := range docs {
		if (d.Source == "wikipedia" || d.Source == "legalbench") && (only == "" || only == d.Source) {
			sources = append(sources, d)
		}
	}
	limitDocs := 0
	if v := os.Getenv("SHOKA_GEN_LIMIT"); v != "" {
		fmt.Sscanf(v, "%d", &limitDocs)
	}
	if limitDocs > 0 && limitDocs < len(sources) {
		sources = sources[:limitDocs]
	}

	var attempts []genAttempt
	reasons := map[string]int{}
	for si, d := range sources {
		a := genAttempt{Path: d.Path, Source: d.Source}
		drop := func(why string) {
			a.Status, a.Reason = "dropped", why
			reasons[why]++
		}
		func() {
			conv := []genMsg{{"user", fmt.Sprintf(genPrompt, strings.TrimSpace(d.Content))}}
			var gen struct{ Question, Answer, Evidence string }
			for try := 0; ; try++ {
				kind := "generate"
				if try > 0 {
					kind = fmt.Sprintf("rewrite%d", try)
				}
				raw, err := g.askMsgs(ctx, kind, d.Path, conv, 1024)
				if err != nil {
					t.Fatalf("DIAG FAIL: %s: %v", d.Path, err)
				}
				gen = struct{ Question, Answer, Evidence string }{}
				if err := genJSON(raw, &gen); err != nil || strings.TrimSpace(gen.Question) == "" {
					drop("generation did not give a question as JSON")
					return
				}
				run, words := genLongestRun(gen.Question, d.Content)
				if try == 0 {
					a.FirstRun = run
				}
				a.FinalRun, a.Rewrites = run, try
				if run < 3 {
					break
				}
				if try == 2 {
					a.Question = strings.TrimSpace(gen.Question)
					drop("the question still repeats a run of three or more words of its document after two rewrites")
					return
				}
				conv = append(conv, genMsg{"assistant", raw}, genMsg{"user", fmt.Sprintf(genRewritePrompt, strings.Join(words, " "))})
			}
			a.Question, a.Answer, a.Evidence = strings.TrimSpace(gen.Question), strings.TrimSpace(gen.Answer), strings.TrimSpace(gen.Evidence)
			if genMetaWords.MatchString(a.Question) {
				drop("the question points at the document")
				return
			}
			if !strings.HasSuffix(a.Question, "?") {
				drop("the question is not a question")
				return
			}
			docText := genFold(d.Content)
			if a.Evidence == "" || !strings.Contains(docText, genFold(a.Evidence)) {
				drop("the evidence is not a verbatim sentence of the document")
				return
			}
			if a.Answer == "" || !strings.Contains(genFold(a.Evidence), genFold(a.Answer)) {
				drop("the answer is not inside the evidence")
				return
			}
			own, err := g.ask(ctx, "own", d.Path, fmt.Sprintf(genOwnPrompt, a.Question, strings.TrimSpace(d.Content)), 256)
			if err != nil {
				t.Fatalf("DIAG FAIL: %s: %v", d.Path, err)
			}
			a.OwnAnswer = strings.TrimSpace(own)
			if strings.Contains(strings.ToUpper(a.OwnAnswer), "NOT STATED") || a.OwnAnswer == "" {
				drop("the model cannot answer it from the document")
				return
			}
			same, err := g.ask(ctx, "same", d.Path, fmt.Sprintf(genSamePrompt, a.Question, a.Answer, a.OwnAnswer), 16)
			if err != nil {
				t.Fatalf("DIAG FAIL: %s: %v", d.Path, err)
			}
			a.Same = genVerdict(same)
			if a.Same != "YES" {
				drop("the model's answer from the document is not the reference answer (" + a.Same + ")")
				return
			}
			// the others
			ranked := bm.rank(a.Question)
			own1 := index[d.Path]
			foldAns := genFold(a.Answer)
			rank := 0
			for _, di := range ranked {
				if di == own1 {
					continue
				}
				rank++
				if rank > 20 {
					break
				}
				why := ""
				switch {
				case rank <= 5:
					why = "top5"
				case strings.Contains(genFold(docs[di].Content), foldAns):
					why = "holds-the-answer"
				default:
					continue
				}
				v, err := g.ask(ctx, "others", d.Path+"|"+bm.paths[di], fmt.Sprintf(genOthersPrompt, a.Question, strings.TrimSpace(docs[di].Content)), 16)
				if err != nil {
					t.Fatalf("DIAG FAIL: %s vs %s: %v", d.Path, bm.paths[di], err)
				}
				a.Competitors = append(a.Competitors, genCompetitor{Path: bm.paths[di], BM25At: rank, Reason: why, Verdict: genVerdict(v)})
			}
			for _, c := range a.Competitors {
				if c.Verdict == "YES" {
					drop("another document states the answer")
					return
				}
				if c.Verdict != "NO" {
					drop("a check against another document was not answered YES or NO")
					return
				}
			}
			a.Status = "kept"
		}()
		attempts = append(attempts, a)
		if (si+1)%25 == 0 || si == len(sources)-1 {
			kept := 0
			for _, x := range attempts {
				if x.Status == "kept" {
					kept++
				}
			}
			t.Logf("%d of %d documents done: %d kept; %d calls made, %d answered from the record", si+1, len(sources), kept, g.calls, g.reused)
		}
	}

	af, _ := json.MarshalIndent(attempts, "", " ")
	if err := os.WriteFile(filepath.Join(out, "attempts.json"), af, 0o644); err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	kept := map[string]int{}
	tried := map[string]int{}
	for _, a := range attempts {
		tried[a.Source]++
		if a.Status == "kept" {
			kept[a.Source]++
		}
	}
	rs, _ := json.MarshalIndent(map[string]any{"tried": tried, "kept": kept, "dropped_by_reason": reasons}, "", " ")
	_ = os.WriteFile(filepath.Join(out, "summary.json"), rs, 0o644)
	t.Logf("tried %v, kept %v, dropped %v", tried, kept, reasons)

	// ---- the whole set: generated (kept) + given ---------------------------------------------------
	given, err := libbench.GivenQuestions()
	if err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	var set libbench.QuestionSetFile
	set.Version = 1
	set.AnswerDocsSHA256 = map[string]string{}
	set.About = fmt.Sprintf("Questions over documents that hold only their source text. wikipedia and legalbench questions are generated from one document each by %s at temperature 0 and checked (grounded, self-contained, answerable from the document, not stated by the ten best-scoring other documents by BM25); squad and quality questions are the dataset's own, over the paragraph or article that is the document. Made by TestDiagGenerateDatasetQuestions.", cfg.Model)
	for _, a := range attempts {
		if a.Status != "kept" {
			continue
		}
		id := strings.TrimSuffix(strings.TrimPrefix(a.Path, a.Source+"/"), ".md")
		set.Questions = append(set.Questions, libbench.SetQuestion{ID: id, Source: a.Source, Origin: "generated", Query: a.Question, Answers: []string{a.Path}})
		set.AnswerDocsSHA256[a.Path] = byPath[a.Path].SHA256()
	}
	for _, q := range given {
		set.Questions = append(set.Questions, libbench.SetQuestion{ID: q.ID, Source: q.Source, Origin: "given", Query: q.Query, Answers: []string{q.Answer}})
		set.AnswerDocsSHA256[q.Answer] = byPath[q.Answer].SHA256()
	}
	if err := libbench.ValidateQuestionSet(set); err != nil {
		t.Fatalf("DIAG FAIL: the assembled set is not a question set: %v", err)
	}
	sf, _ := json.MarshalIndent(set, "", " ")
	if err := os.WriteFile(filepath.Join(out, "dataset-questions.json"), append(sf, '\n'), 0o644); err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	// the documents, as rendered, for the overlap measure
	dj, _ := json.Marshal(func() []map[string]string {
		var o []map[string]string
		for _, d := range docs {
			o = append(o, map[string]string{"path": d.Path, "source": d.Source, "content": d.Content})
		}
		return o
	}())
	_ = os.WriteFile(filepath.Join(out, "documents.json"), dj, 0o644)
	t.Logf("the set: %d questions", len(set.Questions))
}
