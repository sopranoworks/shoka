package librariansrc_test

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED. The one context in this file is a HANG bound over the whole measurement: the rows in
// testdata/evaluation/recorded.json times the repeats, each one request to the decision model
// (tens to hundreds of milliseconds for a 3B model) bounded by the request ceiling the
// configuration states (`request_timeout`). It is not a performance budget and was chosen from
// no figure.

// Does the decision model judge right? (directive 2026-10-20-the-answer-leaves-with-an-evaluation §4)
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
//	SHOKA_EVAL_SWAP     "1" hands the model the two options in the OTHER order. This is an
//	                    EXPLORATION of whether the order the options are written in decides the
//	                    reading (rank_systemone.go records that the choice leans on the order
//	                    it is handed). It changes nothing the product sends, adopts nothing, and
//	                    its records are labelled swapped.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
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

func (r *recordingEvaluator) Evaluate(ctx context.Context, q, a string, names []librarian.Citation) (*librarian.Evaluation, string, error) {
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
		d, ok := llm.DeciderOf(ranker)
		if !ok {
			t.Fatalf("DIAG FAIL: the configured ranking wire answers no decision")
		}
		inner = librarian.NewEvaluator(swappingDecider{d})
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

	type tally struct{ agree, disagree, ungrounded int }
	var tl tally
	for _, row := range rows {
		c := build(row.Case)
		var probs []float64
		var opts []string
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
				ID, Source, Case, Ground string
				Swapped                  bool
				Repeat                   int
				Facts                    []librarian.Citation
				State                    string
				StateChars               int
				LatencyMS                int64
				Evaluation               *librarian.Evaluation
				Absent                   string
			}{row.ID, row.Source, row.Case, row.Ground, swapped, rep, res.Citations, rec.last.state, len(rec.last.state),
				rec.last.ms, res.Evaluation, res.EvaluationAbsent}
			facts = librarian.CitationSummary(res.Citations)
			if err := enc.Encode(r); err != nil {
				t.Fatalf("DIAG FAIL: %v", err)
			}
			if res.Evaluation == nil {
				t.Errorf("%s repeat %d: no evaluation (%s): %v", row.ID, rep, res.EvaluationAbsent, rec.last.err)
				continue
			}
			probs = append(probs, res.Evaluation.Probabilities[librarian.EvaluationNamesMissingFile])
			opts = append(opts, res.Evaluation.Option)
		}
		if len(probs) == 0 {
			continue
		}
		sorted := append([]float64(nil), probs...)
		sort.Float64s(sorted)
		verdict := "-"
		switch {
		case row.Ground == "":
			tl.ungrounded++
		case allEqual(opts, row.Ground):
			tl.agree++
			verdict = "agrees"
		default:
			tl.disagree++
			verdict = "DISAGREES"
		}
		t.Logf("%-34s P(names_missing_file) min=%.4f max=%.4f over %d  options=%v ground=%q %s | state %d chars | %s",
			row.ID, sorted[0], sorted[len(sorted)-1], len(probs), opts, row.Ground, verdict, len(rec.last.state), facts)
	}
	t.Logf("agree=%d disagree=%d ungrounded=%d (ground is the reading of the case written before the first run)",
		tl.agree, tl.disagree, tl.ungrounded)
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

// swappingDecider hands the model the options in the opposite order, and nothing else.
type swappingDecider struct{ inner llm.Decider }

func (s swappingDecider) Decide(ctx context.Context, d llm.Decision) (map[string]float64, error) {
	rev := make([]llm.DecisionOption, len(d.Options))
	for i, o := range d.Options {
		rev[len(d.Options)-1-i] = o
	}
	d.Options = rev
	return s.inner.Decide(ctx, d)
}
