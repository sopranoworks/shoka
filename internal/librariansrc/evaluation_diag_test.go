package librariansrc_test

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED. The one context in this file is a HANG bound over the whole measurement: the rows in
// testdata/evaluation/recorded.json times the repeats, each one request to the decision model
// (tens to hundreds of milliseconds for a 3B model) bounded by the request ceiling the
// configuration states (`request_timeout`). It is not a performance budget and was chosen from
// no figure.

// Does the decision model judge right? (directives 2026-10-20-the-answer-leaves-with-an-evaluation §4,
// then 2026-10-20-the-evaluation-asks-about-each-name §3-§4: one question for each name, three
// options, measured in both orders)
//
// Every recorded answer that has names in it is put through the product's own path: the case's
// corpus is built, a librarian over it is handed a client that reads the documents the recorded
// run read and then returns the recorded answer, and the evaluator installed is the one the
// server installs from the ranking configuration (libbench.Evaluator, over
// testdata/embedder.yaml's entry: `systemone`, the decision model). So the per-name facts are
// the ones the check establishes, the state is the one the evaluator builds, and the question
// is the instruction the product sends - nothing in this file words either.
//
// What it records per row and repeat: the facts, the state as sent, the probabilities, the
// higher option, the latency and the size of the state. What it does NOT do: choose a
// threshold, change the instruction, or compare against anything but the `ground` the row
// carries, which is the reading of the case written down BEFORE the first run (a row whose
// right answer is not settled by the directive carries none). Nothing is tuned to agree: if the
// instruction is ever changed after looking at these results, the report says so and why.
//
// Reached by name through the orchestrator's `diag` scope (-diag TestDiagEvaluationRecorded);
// it starts at a ladder head, so the hermetic scope refuses it by construction.
//
//	SHOKA_EVAL_OUT      directory for evaluation.jsonl (default: a fresh one under the temp dir)
//	SHOKA_EVAL_REPEATS  how many times each row is put to the model (default 3)
//	SHOKA_EVAL_SWAP     "1" hands the model each question's three options in the REVERSED
//	                    order. Both orders are measured on every case and both are reported
//	                    (the directive declares this before any figure is seen); nothing is
//	                    chosen between them after looking. Records are labelled swapped.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

type recordedAnswer struct {
	ID     string   `json:"id"`
	Source string   `json:"source"`
	Case   string   `json:"case"`
	Reads  []string `json:"reads"`
	Answer string   `json:"answer"`
	Ground string   `json:"ground"`
}

// recordingEvaluator keeps what the product's evaluator was asked and what it said.
type recordingEvaluator struct {
	inner librarian.Evaluator
	last  struct {
		state string
		ev    *librarian.Evaluation
		ms    int64
		err   error
	}
}

func (r *recordingEvaluator) Evaluate(ctx context.Context, q, a string, names []librarian.NameFacts) (*librarian.Evaluation, string, error) {
	start := time.Now()
	ev, state, err := r.inner.Evaluate(ctx, q, a, names)
	r.last.state, r.last.ev, r.last.err, r.last.ms = state, ev, err, time.Since(start).Milliseconds()
	return ev, state, err
}

func TestDiagEvaluationRecorded(t *testing.T) {
	cfg := gateBenchConfig(t)
	defer testspan.Open(t, testspan.Assert, "TestDiagEvaluationRecorded")()

	raw, err := os.ReadFile(filepath.Join("testdata", "evaluation", "recorded.json"))
	if err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	var rows []recordedAnswer
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("DIAG FAIL: recorded.json: %v", err)
	}
	repeats := 3
	if v := os.Getenv("SHOKA_EVAL_REPEATS"); v != "" {
		if repeats, err = strconv.Atoi(v); err != nil || repeats < 1 {
			t.Fatalf("DIAG FAIL: SHOKA_EVAL_REPEATS is a count, got %q", v)
		}
	}
	out := os.Getenv("SHOKA_EVAL_OUT")
	if out == "" {
		out = t.TempDir()
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	f, err := os.Create(filepath.Join(out, "evaluation.jsonl"))
	if err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)

	inner, err := libbench.Evaluator(cfg)
	if err != nil || inner == nil {
		t.Fatalf("DIAG FAIL: the configured ranking names no decision model (provider %q, url %q): %v",
			cfg.RerankProvider, cfg.RerankURL, err)
	}
	swapped := os.Getenv("SHOKA_EVAL_SWAP") == "1"
	if swapped {
		ranker, rerr := libbench.RankingService(cfg)
		if rerr != nil {
			t.Fatalf("DIAG FAIL: %v", rerr)
		}
		d, ok := llm.InquirerOf(ranker)
		if !ok {
			t.Fatalf("DIAG FAIL: the configured ranking wire answers no decision")
		}
		inner = librarian.NewEvaluator(swappingInquirer{d})
		t.Logf("EXPLORATION: the two options are handed to the model in the order opposite to the product's")
	}
	rec := &recordingEvaluator{inner: inner}
	t.Logf("decision model: provider=%s url=%s model=%s", cfg.RerankProvider, cfg.RerankURL, cfg.RerankModel)
	t.Logf("instruction: %s", librarian.EvaluationInstruction())

	// One corpus per case, built through the writer a trial builds it with.
	type corpus struct {
		s         *storage.FSGitStorage
		ns, proj  string
		question  string
		corpusRef *librariansrc.Corpus
	}
	corpora := map[string]*corpus{}
	build := func(name string) *corpus {
		if c, ok := corpora[name]; ok {
			return c
		}
		cs, ok := libbench.Cases[name]
		if !ok {
			t.Fatalf("DIAG FAIL: case %q is not registered", name)
		}
		s, serr := storage.NewFSGitStorage(t.TempDir())
		if serr != nil {
			t.Fatalf("DIAG FAIL: %v", serr)
		}
		t.Cleanup(func() { _ = s.Close() })
		const ns, proj = "evaluation", "recorded"
		if serr = s.CreateProject(ns, proj); serr != nil {
			t.Fatalf("DIAG FAIL: %v", serr)
		}
		if serr = cs.Build(context.Background(), libbench.NewStoreWriter(s, ns, proj)); serr != nil {
			t.Fatalf("DIAG FAIL: build %s: %v", name, serr)
		}
		if !s.WaitForWAL(storage.WALDrainCeiling) {
			t.Fatalf("DIAG FAIL: WAL drain")
		}
		c := &corpus{s: s, ns: ns, proj: proj, question: cs.Question(), corpusRef: librariansrc.NewCorpus(s, ns, proj)}
		corpora[name] = c
		return c
	}

	// A hang bound over the whole measurement; see the head of this file.
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(len(rows)*repeats+1)*cfg.RequestTimeout)
	defer cancel()

	grounds := map[string]map[string]string{}
	{
		gb, gerr := os.ReadFile(filepath.Join("testdata", "evaluation", "grounds.json"))
		if gerr != nil {
			t.Fatalf("DIAG FAIL: %v", gerr)
		}
		var raw map[string]json.RawMessage
		if gerr = json.Unmarshal(gb, &raw); gerr != nil {
			t.Fatalf("DIAG FAIL: grounds.json: %v", gerr)
		}
		for id, v := range raw {
			if strings.HasPrefix(id, "_") {
				continue
			}
			m := map[string]string{}
			if gerr = json.Unmarshal(v, &m); gerr != nil {
				t.Fatalf("DIAG FAIL: grounds.json %s: %v", id, gerr)
			}
			grounds[id] = m
		}
	}
	type tally struct{ agree, disagree, ungrounded int }
	var tl tally
	for _, row := range rows {
		c := build(row.Case)
		// per name, as the answer wrote it: the options and the three probabilities of each repeat.
		type reading struct {
			opts  []string
			probs map[string][]float64
		}
		names := map[string]*reading{}
		var order []string
		var answerOpts []string
		facts := ""
		for rep := 0; rep < repeats; rep++ {
			lib := librarian.New(&replayClient{reads: row.Reads, answer: row.Answer}, len(row.Reads)+4).
				WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
			lib.SetEvaluator(rec)
			res, aerr := lib.Ask(ctx, librarian.Request{Question: c.question, Root: ".", Corpus: c.corpusRef})
			if aerr != nil {
				t.Fatalf("DIAG FAIL: %s: Ask: %v", row.ID, aerr)
			}
			if res.Answer != row.Answer {
				t.Fatalf("DIAG FAIL: %s: the answer was modified by the check", row.ID)
			}
			r := struct {
				ID, Source, Case string
				Swapped          bool
				Repeat           int
				Facts            []librarian.Citation
				State            string
				StateChars       int
				LatencyMS        int64
				Evaluation       *librarian.Evaluation
				Absent           string
			}{row.ID, row.Source, row.Case, swapped, rep, res.Citations, rec.last.state, len(rec.last.state),
				rec.last.ms, res.Evaluation, res.EvaluationAbsent}
			facts = librarian.CitationSummary(res.Citations)
			if err := enc.Encode(r); err != nil {
				t.Fatalf("DIAG FAIL: %v", err)
			}
			if res.Evaluation == nil {
				t.Errorf("%s repeat %d: no evaluation (%s): %v", row.ID, rep, res.EvaluationAbsent, rec.last.err)
				continue
			}
			answerOpts = append(answerOpts, res.Evaluation.Option)
			for _, n := range res.Evaluation.Names {
				rd, ok := names[n.Written]
				if !ok {
					rd = &reading{probs: map[string][]float64{}}
					names[n.Written] = rd
					order = append(order, n.Written)
				}
				rd.opts = append(rd.opts, n.Option)
				for _, id := range []string{librarian.NameInProject, librarian.NameOutsideProject, librarian.NameNowhere} {
					rd.probs[id] = append(rd.probs[id], n.Probabilities[id])
				}
			}
		}
		if len(answerOpts) == 0 {
			continue
		}
		t.Logf("ANSWER %-34s %v | state %d chars | %s", row.ID, answerOpts, len(rec.last.state), facts)
		for _, w := range order {
			rd := names[w]
			span := func(id string) string {
				v := append([]float64(nil), rd.probs[id]...)
				sort.Float64s(v)
				return fmt.Sprintf("%.4f-%.4f", v[0], v[len(v)-1])
			}
			ground := grounds[row.ID][w]
			verdict := "-"
			switch {
			case ground == "":
				tl.ungrounded++
			case allEqual(rd.opts, ground):
				tl.agree++
				verdict = "agrees"
			default:
				tl.disagree++
				verdict = "DISAGREES"
			}
			t.Logf("NAME   %-34s %-45s in_project=%s outside_project=%s nowhere=%s options=%v ground=%q %s",
				row.ID, w, span(librarian.NameInProject), span(librarian.NameOutsideProject), span(librarian.NameNowhere),
				rd.opts, ground, verdict)
		}
	}
	t.Logf("per name: agree=%d disagree=%d ungrounded=%d (ground is written in testdata/evaluation/grounds.json before the first run; swapped=%v)",
		tl.agree, tl.disagree, tl.ungrounded, swapped)
	t.Logf("records: %s", filepath.Join(out, "evaluation.jsonl"))
}

func allEqual(opts []string, want string) bool {
	for _, o := range opts {
		if o != want {
			return false
		}
	}
	return true
}

// swappingInquirer hands the model each question's options in the opposite order, and nothing
// else. The ids and the texts are unchanged; only the order they are written in is.
type swappingInquirer struct{ inner llm.Inquirer }

func (s swappingInquirer) Inquire(ctx context.Context, in llm.Inquiry) (map[string]map[string]float64, error) {
	qs := make([]llm.InquiryQuestion, len(in.Questions))
	for i, q := range in.Questions {
		rev := make([]llm.DecisionOption, len(q.Options))
		for j, o := range q.Options {
			rev[len(q.Options)-1-j] = o
		}
		q.Options = rev
		qs[i] = q
	}
	in.Questions = qs
	return s.inner.Inquire(ctx, in)
}
