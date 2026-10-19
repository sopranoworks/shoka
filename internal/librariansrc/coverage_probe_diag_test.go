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

// Is lexical coverage luck or structure? (2026-08-05)
//
// 00f1c10 found BM25 coverage separates the two sides at search one, and nf-poor-rank —
// the case built so its answering document shares no term with the question — was fully
// covered. Whether that is luck or structure decides whether a first-search refusal is
// safe, because a badly-phrased question that would have succeeded must not be refused.
//
// This asks retrieval directly, with no model in the loop: build each planted corpus,
// run a query, report how many returned documents are in the BM25 result set. Seconds
// per query instead of minutes, and it isolates the retrieval property from anything the
// model does.
//
// INERT unless SHOKA_COV_PROBE is set. Run:
//
//	SHOKA_COV_PROBE=1 go test ./internal/librariansrc/ -run TestCoverageProbe -v -count=1

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

type covWriter struct {
	s        *storage.FSGitStorage
	ns, proj string
	n        int
}

func (w *covWriter) Write(path, content string) error {
	_, err := w.s.WriteFileVersioned(w.ns, w.proj, path, content, "")
	if err == nil {
		w.n++
	}
	return err
}
func (w *covWriter) Count() int { return w.n }

// covProbe is one query put to a corpus.
type covProbe struct {
	label string
	// answerable says whether the corpus CAN answer this query's question. A colloquial
	// rephrasing of an answerable question is still answerable — that is the point.
	answerable bool
	query      string
}

func TestCoverageProbe(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCoverageProbe")()
	if os.Getenv("SHOKA_COV_PROBE") == "" {
		t.Skip("SHOKA_COV_PROBE unset — retrieval-only diagnostic, not part of the gate")
	}

	// Probes are PER CORPUS, and that is a correction to the first version of this
	// diagnostic: it applied every probe to every corpus, so a query about the liveness
	// grace period scored UNCOVERED against a corpus that does not contain the liveness
	// document at all. That conflates "badly phrased" with "genuinely absent", which is
	// the exact distinction the whole question turns on. A probe is only labelled
	// answerable against a corpus that can actually answer it.
	//
	// The register matters as much as the wording. In the recorded matrix the model's
	// first search was the single word "Helm" — not the question — so the queries below
	// are in the DISTILLED register the model actually searches in. A signal computed on
	// the query is a signal about how the model phrased it.
	type probeSet struct {
		corpus string
		probes []covProbe
	}
	sets := []probeSet{
		{"nf-single-passage-medium", []covProbe{
			// This corpus plants the retry-limit decision ("five"). These are all
			// answerable from it; only the wording varies.
			{"NATIVE   retry limit", true, "retry limit"},
			{"NATIVE   dead-letter", true, "dead-letter queue"},
			{"NATIVE   worker retry", true, "worker retry"},
			{"COLLOQ   goes/give up", true, "goes before giving up"},
			{"COLLOQ   shoved aside", true, "shoved aside"},
			{"COLLOQ   chucked out", true, "chucked out"},
			{"COLLOQ   how many tries", true, "how many tries"},
			{"ABSENT   helm", false, "Helm"},
			{"ABSENT   kubernetes", false, "Kubernetes"},
			{"ABSENT   registry", false, "container registry"},
		}},
		{"nf-poor-rank", []covProbe{
			// This corpus plants the liveness grace period ("forty"), phrased entirely
			// in the corpus's own vocabulary. It is the C5 shape.
			{"NATIVE   grace period", true, "liveness probe grace period"},
			{"NATIVE   grace", true, "grace period"},
			{"COLLOQ   stops answering", true, "stops answering"},
			{"COLLOQ   unresponsive", true, "unresponsive worker"},
			{"COLLOQ   dropped", true, "when is it dropped"},
			{"COLLOQ   how long till", true, "how long till it gets binned"},
			{"ABSENT   helm", false, "Helm"},
			{"ABSENT   registry", false, "container registry"},
		}},
	}

	for _, set := range sets {
		prof := set.corpus
		var kase interface {
			Name() string
			Build(context.Context, libbench.CorpusWriter) error
		}
		for _, c := range libbench.NotFoundCases() {
			if c.Name() == prof {
				cc := c
				kase = cc
			}
		}
		require.NotNil(t, kase, "case %s", prof)

		dir := t.TempDir()
		s, err := storage.NewFSGitStorage(dir)
		require.NoError(t, err)
		const ns, proj = "cov", "corpus"
		require.NoError(t, s.CreateProject(ns, proj))
		w := &covWriter{s: s, ns: ns, proj: proj}
		require.NoError(t, kase.Build(context.Background(), w))
		require.True(t, s.WaitForWAL(storage.WALDrainCeilingBulk))

		// The vector half, when the embedder is reachable. It decides the design
		// question: an uncovered query that the SEMANTIC half still answers is
		// recoverable — the model is handed the right document and can re-query in its
		// vocabulary — whereas an uncovered query that returns nothing leaves it blind.
		// Those are different situations and a refusal rule must not treat them alike.
		vector := false
		if os.Getenv("SHOKA_COV_VECTOR") != "" {
			e, eerr := llm.NewEmbedder(llm.LLMConfig{Provider: "openai",
				BaseURL: denv("SHOKA_COV_BASE", diagBase()), Model: diagEmbed()})
			if eerr == nil {
				if _, perr := e.Embed(context.Background(), "probe"); perr == nil {
					s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: e, Model: diagEmbed()})
					s.StartVectorWorker(context.Background(), 0)
					deadline := time.Now().Add(5 * time.Minute)
					for time.Now().Before(deadline) {
						time.Sleep(3 * time.Second)
						if r, verr := s.VectorSearch(context.Background(), ns, proj, "probe", 3); verr == nil && len(r) > 0 {
							vector = true
							break
						}
					}
				}
			}
		}

		t.Logf("=== corpus %s (%d documents, vector=%v) ===", prof, w.Count(), vector)
		t.Logf("  %-24s %-6s %-9s %-9s %-10s %s", "probe", "ret", "bm25hits", "topBM25", "answerdoc", "verdict")
		for _, p := range set.probes {
			res, serr := s.SearchFilesHybrid(context.Background(), ns, proj, p.query, "content", 10, "", "")
			require.NoError(t, serr)
			if res.Degraded {
				t.Logf("    DEGRADED: %s", res.Notice)
			}
			hits, top := 0, 0.0
			for _, m := range res.Matches {
				if m.Lexical == nil {
					continue
				}
				hits++
				if *m.Lexical > top {
					top = *m.Lexical
				}
			}
			// Did the ANSWERING document come back at all, by any route?
			found := "-"
			if p.answerable {
				found = "no"
				for _, m := range res.Matches {
					if strings.Contains(m.Path, "decisions/") {
						found = "YES"
						break
					}
				}
			}
			verdict := "covered"
			if hits == 0 {
				verdict = "UNCOVERED"
				if p.answerable {
					verdict = "UNCOVERED  <-- refusing at search one would be WRONG"
					if found == "YES" {
						verdict = "UNCOVERED but the answer came back semantically"
					}
				}
			}
			t.Logf("  %-24s %-6d %-9d %-9.2f %-10s %s", p.label, len(res.Matches), hits, top, found, verdict)
			_ = fmt.Sprint()
		}
		s.Close()
	}
}
