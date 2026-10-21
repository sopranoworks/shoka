package librariansrc_test

// The live experiment directive 2026-09-12-one-budget.md §3 asks for: EM's live half
// (2026-09-12-the-thirty-nine.md's operator's question) recorded that the configured real
// model searched exactly twice, three times running, and never took the zero-search path a
// hermetic pin already proves the mechanism can take. The operator's question asked whether
// that instability should be accepted as a fact about the model; this directive instead asks
// whether the THREE RUNS were actually identical calls at all.
//
// They were not the same experiment DG ran. DG asked one already-built index the same
// question twice, in one process, and found the judge's order held. EM's three runs each
// REBUILT the corpus from scratch in a separate process — a fresh set of git commits, at
// three different real wall-clock moments — before asking once. If anything Shoka sends
// depends on those commits' real times (a same-day recency tie-break does — temporalorder.go,
// HitLater), the three "identical" runs were not sending identical bytes to begin with, and
// three different search counts would say nothing about the model at all.
//
// This asks the question DG asked, but of the exact corpus and question EM used: ONE corpus
// build, TWO Ask calls, both against a chat client wrapped to capture the raw HTTP request it
// sent. If the first request either call issues is byte-identical, nothing Shoka assembled
// differed between them and any behavioural difference is the backend's own. If it is not,
// the diff names the field.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// askWireQuestion is the question EM's own diagnostic asked — about the librarian's own
// tool, not about any one document — so this experiment is measuring the same shape of
// call, not a different one.
const askWireQuestion = "What does the librarian do with a search?"

// askWireOnce builds a FRESH project (its own temp dir, its own git history) holding the
// same 40-document real-prose corpus EM's diagnostic used, copied from test_data (never read
// in place), vector-indexed, then asks askWireQuestion ONCE through a capturing chat client.
// Two calls of this function are two SEPARATE corpus builds, at two different real
// wall-clock moments — the shape EM's three runs actually were.
func askWireOnce(t *testing.T, ns, proj string, cfg wireBenchConfig) (librarian.Result, []llm.CapturedExchange) {
	t.Helper()
	s, err := storage.NewFSGitStorage(t.TempDir())
	if err != nil {
		t.Fatalf("DIAG FAIL: new storage: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.CreateProject(ns, proj); err != nil {
		t.Fatalf("DIAG FAIL: create project: %v", err)
	}
	seedAskWireCorpus(t, s, ns, proj)

	embedder, err := llm.NewEmbedder(llm.LLMConfig{Provider: cfg.Provider, BaseURL: cfg.BaseURL, Model: cfg.EmbedModel})
	if err != nil {
		t.Fatalf("DIAG FAIL: building the embedder: %v", err)
	}
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: embedder, Model: cfg.EmbedModel})
	workerCtx, stopWorker := context.WithCancel(context.Background())
	t.Cleanup(stopWorker)
	s.StartVectorWorker(workerCtx, 0)
	{
		// DERIVED: a hang bound, not a performance budget: WaitVectorReady returns as soon as the index is ready,
		// so the two minutes are only how long a live embedder is allowed to be silent before the diagnostic fails rather than waits.
		rctx, rcancel := context.WithTimeout(context.Background(), 2*time.Minute)
		short, rerr := s.WaitVectorReady(rctx, ns, proj)
		rcancel()
		if rerr != nil || short != 0 {
			t.Fatalf("DIAG FAIL: vector index not ready: err=%v short=%d", rerr, short)
		}
	}

	corpus := librariansrc.NewCorpus(s, ns, proj).WithVectorSearch(s)
	root2, err := s.ProjectPath(ns, proj)
	if err != nil {
		t.Fatalf("DIAG FAIL: project path: %v", err)
	}

	client := llm.NewCapturingClient(llm.LLMConfig{
		Provider: cfg.Provider, BaseURL: cfg.BaseURL, Model: cfg.Model, RequestTimeout: cfg.RequestTimeout,
	})
	lib := librarian.New(client, 0) // 0: librarian's own default

	// DERIVED: a hang bound for one live lib.Ask (a bounded search loop of chat round trips): the diagnostic
	// fails rather than waits longer, and it is deliberately not the librarian's own request timeout, which it is measuring.
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()
	res, aerr := lib.Ask(ctx, librarian.Request{Question: askWireQuestion, Root: root2, Corpus: corpus})
	if aerr != nil {
		t.Fatalf("DIAG FAIL: Ask: %v", aerr)
	}
	return res, client.Exchanges
}

// wireBenchConfig is the slice of libbench.Config this file's helpers need, named locally
// so askWireOnce does not import libbench just to spell the type.
type wireBenchConfig struct {
	Provider, BaseURL, Model, EmbedModel string
	RequestTimeout                       time.Duration
}

func TestDiagAskFirstRequestIsIdenticalAcrossTwoCallsOverOneCorpusBuild(t *testing.T) {
	cfg := gateBenchConfig(t)
	if cfg.Provider != llm.ProviderOpenAI {
		t.Skipf("INAPPLICABLE: %s names provider %q and the capturing client wraps the OpenAI "+
			"SDK only, so there is no OpenAI wire to capture.\n"+
			"  NOT CHECKED: whether Ask's first request is byte-identical across two calls",
			cfg.Name, cfg.Provider)
	}
	wcfg := wireBenchConfig{Provider: cfg.Provider, BaseURL: cfg.BaseURL, Model: cfg.Model, EmbedModel: cfg.EmbedModel, RequestTimeout: cfg.RequestTimeout}

	// ONE build, TWO Ask calls through the SAME client/corpus — DG's own methodology,
	// applied to EM's question and corpus shape instead of DG's.
	s, err := storage.NewFSGitStorage(t.TempDir())
	if err != nil {
		t.Fatalf("DIAG FAIL: new storage: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	const ns, proj = "diag", "askwire-stability"
	if err := s.CreateProject(ns, proj); err != nil {
		t.Fatalf("DIAG FAIL: create project: %v", err)
	}
	seedAskWireCorpus(t, s, ns, proj)
	embedder, err := llm.NewEmbedder(llm.LLMConfig{Provider: wcfg.Provider, BaseURL: wcfg.BaseURL, Model: wcfg.EmbedModel})
	if err != nil {
		t.Fatalf("DIAG FAIL: building the embedder: %v", err)
	}
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: embedder, Model: wcfg.EmbedModel})
	workerCtx, stopWorker := context.WithCancel(context.Background())
	defer stopWorker()
	s.StartVectorWorker(workerCtx, 0)
	{
		// DERIVED: a hang bound, not a performance budget: WaitVectorReady returns as soon as the index is ready,
		// so the two minutes are only how long a live embedder is allowed to be silent before the diagnostic fails rather than waits.
		rctx, rcancel := context.WithTimeout(context.Background(), 2*time.Minute)
		short, rerr := s.WaitVectorReady(rctx, ns, proj)
		rcancel()
		if rerr != nil || short != 0 {
			t.Fatalf("DIAG FAIL: vector index not ready: err=%v short=%d", rerr, short)
		}
	}
	corpus := librariansrc.NewCorpus(s, ns, proj).WithVectorSearch(s)
	root2, err := s.ProjectPath(ns, proj)
	if err != nil {
		t.Fatalf("DIAG FAIL: project path: %v", err)
	}
	client := llm.NewCapturingClient(llm.LLMConfig{
		Provider: wcfg.Provider, BaseURL: wcfg.BaseURL, Model: wcfg.Model, RequestTimeout: wcfg.RequestTimeout,
	})
	lib := librarian.New(client, 0)
	req := librarian.Request{Question: askWireQuestion, Root: root2, Corpus: corpus}

	call := func(n int) (librarian.Result, []llm.CapturedExchange) {
		before := len(client.Exchanges)
		// DERIVED: a hang bound for one live lib.Ask (a bounded search loop of chat round trips): the diagnostic
		// fails rather than waits longer, and it is deliberately not the librarian's own request timeout, which it is measuring.
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
		defer cancel()
		res, aerr := lib.Ask(ctx, req)
		if aerr != nil {
			t.Fatalf("DIAG FAIL: Ask call %d: %v", n, aerr)
		}
		return res, client.Exchanges[before:]
	}

	res1, ex1 := call(1)
	res2, ex2 := call(2)

	t.Logf("call 1: steps=%d searches=%d no_retrieval=%v references=%v exchanges=%d",
		res1.Trace.Steps, res1.Trace.Searches, res1.Trace.NoRetrieval, len(res1.References), len(ex1))
	t.Logf("call 2: steps=%d searches=%d no_retrieval=%v references=%v exchanges=%d",
		res2.Trace.Steps, res2.Trace.Searches, res2.Trace.NoRetrieval, len(res2.References), len(ex2))

	if len(ex1) == 0 || len(ex2) == 0 {
		t.Fatalf("DIAG FAIL: expected at least one captured exchange per call, got %d and %d", len(ex1), len(ex2))
	}

	first1, first2 := ex1[0].RequestBody, ex2[0].RequestBody
	if bytes.Equal(first1, first2) {
		t.Logf("MEASURED: the FIRST request Ask sent is byte-identical across two calls over " +
			"one corpus build — same system prompt, same tool definitions, same question. " +
			"Whatever produced EM's three different search counts is not a difference in " +
			"what Shoka assembled for the first round trip.")
	} else {
		path, detail := firstJSONDiff(first1, first2)
		t.Logf("MEASURED: the FIRST request Ask sent DIFFERS between two calls over the SAME "+
			"corpus build, at %s: %s", path, truncateLive(detail, 800))
		t.Errorf("DIAG FAIL: Ask's first request is not identical across two back-to-back calls " +
			"with the same question over the same corpus — see the diff above for which field")
	}

	if res1.Trace.Searches != res2.Trace.Searches {
		t.Logf("MEASURED: search counts differed anyway (%d vs %d) despite the input above — "+
			"see whether the first request diff explains it, or whether the two conversations "+
			"diverged only after the model's own first choice.", res1.Trace.Searches, res2.Trace.Searches)
	} else {
		t.Logf("MEASURED: both calls issued the same number of searches (%d).", res1.Trace.Searches)
	}
}

// TestDiagAskFirstRequestAcrossTwoSeparateCorpusBuilds is the other half: EM's three runs
// were not two calls over one build, they were three SEPARATE builds — a fresh temp dir and
// a fresh set of git commits each time, at three different real wall-clock moments. This
// builds the same corpus TWICE, independently, and asks askWireQuestion once against each,
// to see whether the FIRST request — built before either build's documents are read — still
// depends on nothing about the build, or whether something ties it to the build after all.
func TestDiagAskFirstRequestAcrossTwoSeparateCorpusBuilds(t *testing.T) {
	cfg := gateBenchConfig(t)
	if cfg.Provider != llm.ProviderOpenAI {
		t.Skipf("INAPPLICABLE: %s names provider %q and the capturing client wraps the OpenAI "+
			"SDK only, so there is no OpenAI wire to capture.\n"+
			"  NOT CHECKED: whether Ask's first request is byte-identical across two SEPARATE builds",
			cfg.Name, cfg.Provider)
	}
	wcfg := wireBenchConfig{Provider: cfg.Provider, BaseURL: cfg.BaseURL, Model: cfg.Model, EmbedModel: cfg.EmbedModel, RequestTimeout: cfg.RequestTimeout}

	res1, ex1 := askWireOnce(t, "diag", "askwire-build-a", wcfg)
	res2, ex2 := askWireOnce(t, "diag", "askwire-build-b", wcfg)

	t.Logf("build A: steps=%d searches=%d no_retrieval=%v exchanges=%d",
		res1.Trace.Steps, res1.Trace.Searches, res1.Trace.NoRetrieval, len(ex1))
	t.Logf("build B: steps=%d searches=%d no_retrieval=%v exchanges=%d",
		res2.Trace.Steps, res2.Trace.Searches, res2.Trace.NoRetrieval, len(ex2))

	if len(ex1) == 0 || len(ex2) == 0 {
		t.Fatalf("DIAG FAIL: expected at least one captured exchange per build, got %d and %d", len(ex1), len(ex2))
	}

	first1, first2 := ex1[0].RequestBody, ex2[0].RequestBody
	if bytes.Equal(first1, first2) {
		t.Logf("MEASURED: the FIRST request Ask sent is byte-identical across two INDEPENDENT " +
			"corpus builds — it carries nothing derived from either build (no commit time, no " +
			"index state), which is expected: it is the system prompt, the tool definitions and " +
			"the literal question, none of which the corpus can affect before anything is read.")
	} else {
		path, detail := firstJSONDiff(first1, first2)
		t.Errorf("DIAG FAIL: Ask's first request differs across two independent builds of the "+
			"same nominal corpus, at %s: %s", path, truncateLive(detail, 800))
	}

	// The interesting comparison is the SECOND request, if either call made one: it carries
	// the first tool call's RESULT, which is where anything the build itself determined (a
	// commit time feeding a same-day recency tie-break, an index ordering) would first
	// appear in what is sent to the model.
	if len(ex1) < 2 || len(ex2) < 2 {
		t.Logf("MEASURED: at least one build's trial made only %d/%d request(s), so there is no "+
			"second-request comparison to make here.", len(ex1), len(ex2))
		return
	}
	second1, second2 := ex1[1].RequestBody, ex2[1].RequestBody
	if bytes.Equal(second1, second2) {
		t.Logf("MEASURED: the SECOND request (carrying the first tool result) is ALSO byte-identical " +
			"across the two independent builds — the build's own timing left no trace in what was sent.")
	} else {
		path, detail := firstJSONDiff(second1, second2)
		t.Logf("MEASURED: the SECOND request (the first tool result) DIFFERS across two independent "+
			"builds of the same nominal corpus, at %s: %s", path, truncateLive(detail, 1200))
	}
}

// TestDiagTermSearchOrderAcrossTwoIndependentCorpusBuildsNoBackend isolates the layer below
// the model entirely — no chat client, no embedder, term search only — to ask whether the
// SAME 40-document corpus, built independently twice, yields the same hit order and the same
// temporal-order annotations for a fixed query. It costs no backend contact at all, so it is
// the cheap half of the question the two live wire-stability tests above raise: one of their
// two runs found the second request identical across builds and the other did not, and this
// asks whether that inconsistency already exists one layer down, before any model is asked
// anything.
func TestDiagTermSearchOrderAcrossTwoIndependentCorpusBuildsNoBackend(t *testing.T) {
	build := func(proj string) []librarian.Hit {
		s, err := storage.NewFSGitStorage(t.TempDir())
		if err != nil {
			t.Fatalf("DIAG FAIL: new storage: %v", err)
		}
		t.Cleanup(func() { s.Close() })
		const ns = "diag"
		if err := s.CreateProject(ns, proj); err != nil {
			t.Fatalf("DIAG FAIL: create project: %v", err)
		}
		seedAskWireCorpus(t, s, ns, proj)
		corpus := librariansrc.NewCorpus(s, ns, proj) // no WithVectorSearch: term route only
		hits, err := corpus.Search(context.Background(), "search", 20)
		if err != nil {
			t.Fatalf("DIAG FAIL: search: %v", err)
		}
		return hits
	}

	hitsA := build("askwire-term-a")
	hitsB := build("askwire-term-b")

	ranksA, datedA := librarian.TemporalRanks(hitsA)
	ranksB, datedB := librarian.TemporalRanks(hitsB)

	describe := func(hits []librarian.Hit, ranks []int, dated int) []string {
		out := make([]string, len(hits))
		for i, h := range hits {
			out[i] = fmt.Sprintf("%s date=%s rank=%d/%d", h.Path, librarian.DateLabel(h), ranks[i], dated)
		}
		return out
	}
	descA, descB := describe(hitsA, ranksA, datedA), describe(hitsB, ranksB, datedB)

	t.Logf("build A (%d hits): %s", len(descA), strings.Join(descA, " | "))
	t.Logf("build B (%d hits): %s", len(descB), strings.Join(descB, " | "))

	// The document SET matters: term search over identical content must retrieve identical
	// paths, in identical positions, whatever their dates say. That is a real invariant and a
	// mismatch here is a genuine defect.
	pathsA := make([]string, len(hitsA))
	for i, h := range hitsA {
		pathsA[i] = h.Path
	}
	pathsB := make([]string, len(hitsB))
	for i, h := range hitsB {
		pathsB[i] = h.Path
	}
	if len(pathsA) != len(pathsB) {
		t.Fatalf("DIAG FAIL: two independent builds of the same corpus returned different hit "+
			"counts for the same query: %d vs %d", len(pathsA), len(pathsB))
	}
	for i := range pathsA {
		if pathsA[i] != pathsB[i] {
			t.Fatalf("DIAG FAIL: hit %d is a different DOCUMENT between two independent builds of "+
				"the same corpus: %q vs %q", i, pathsA[i], pathsB[i])
		}
	}

	// The RANK label is a different matter: any two documents that tie at the DAY —
	// whether both fall back to git-commit time (no parseable filename date) or both simply
	// carry the same filename-embedded date — break that tie on the commit's real wall-clock
	// instant (instantOf, temporalorder.go), or, where instants also tie, on whatever order
	// the search that produced the hit list happened to present them in. Neither quantity is
	// a function of the documents' content once the corpus is rebuilt from scratch: it is a
	// fact about THIS build's real-time git history. That is expected, correct behaviour for
	// the SAME corpus asked twice (the commits do not move), and not a property that holds
	// across two SEPARATE corpus builds — confirmed below across repeated runs to affect both
	// the two undated documents AND several of the ones sharing one filename-embedded date.
	diverged := false
	for i := range descA {
		if descA[i] != descB[i] {
			diverged = true
			t.Logf("MEASURED: rank label for %s differs between two independent builds: "+
				"%q vs %q", pathsA[i], descA[i], descB[i])
		}
	}
	if diverged {
		t.Logf("MEASURED: this is the mechanism EM's three separate-build runs actually exercised " +
			"— pkg/librarian/temporalorder.go's HitLater ties every hit that shares a day (whether " +
			"the day comes from a filename or, for design-rohrpost-design-log.md and " +
			".claude-skills-shoka-directive-onboarding-SKILL.md, from corpus.go's DateLabel falling " +
			"back to git commit time) and breaks the tie on the commit instant or the search's own " +
			"presentation order — neither of which a REBUILT process reproduces. Confirmed here with " +
			"NO backend involved: the instability is one layer below the model, in what two " +
			"independent corpus builds record about time and order, not in anything the model does.")
	} else {
		t.Logf("MEASURED: term search's hit order and temporal-rank annotations are identical " +
			"across two independent builds of the same 40-document corpus this run, though the " +
			"mechanism above means that is not guaranteed on every run.")
	}
}

// seedAskWireCorpus copies the same 40-document real-prose corpus (from test_data, never
// read in place) into an already-created project, and waits for it to settle.
func seedAskWireCorpus(t *testing.T, s *storage.FSGitStorage, ns, proj string) {
	t.Helper()
	const root = "../../test_data/data/rohrpost/rohrpost-dev"
	var all []string
	if err := filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() || !strings.HasSuffix(p, ".md") {
			return err
		}
		all = append(all, p)
		return nil
	}); err != nil {
		t.Fatalf("DIAG FAIL: walk %s: %v", root, err)
	}
	sort.Strings(all)
	const capN = 40
	if len(all) > capN {
		all = all[:capN]
	}
	for _, p := range all {
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			t.Fatalf("DIAG FAIL: read %s: %v", p, rerr)
		}
		name := "doc/" + strings.ReplaceAll(strings.TrimPrefix(p, root+"/"), "/", "-")
		if _, werr := s.WriteFileVersioned(ns, proj, name, string(b), ""); werr != nil {
			t.Fatalf("DIAG FAIL: write %s: %v", name, werr)
		}
	}
	if !s.WaitForWAL(storage.WALDrainCeiling) {
		t.Fatalf("DIAG FAIL: WAL drain timeout")
	}
}

// firstJSONDiff unmarshals a and b as JSON and walks them together, depth-first over sorted
// object keys and in order over arrays, returning the first path at which they disagree and
// a detail string naming the values there (a string leaf's detail locates the first
// diverging rune with context, rather than two identical-looking truncated prefixes). It
// exists only to name WHERE two request bodies diverge; it is not a general diff.
func firstJSONDiff(a, b []byte) (path, detail string) {
	var va, vb any
	if err := json.Unmarshal(a, &va); err != nil {
		return "(unparseable call-1 body)", err.Error()
	}
	if err := json.Unmarshal(b, &vb); err != nil {
		return "(unparseable call-2 body)", err.Error()
	}
	p, x, y, ok := diffValue("$", va, vb)
	if !ok {
		return "(no structural difference found; bodies differ only in byte form)", ""
	}
	if y == nil {
		return p, jsonOneLine(x)
	}
	return p, fmt.Sprintf("call/build A: %s\n  call/build B: %s", jsonOneLine(x), jsonOneLine(y))
}

func diffValue(at string, a, b any) (path string, av, bv any, differs bool) {
	switch av2 := a.(type) {
	case map[string]any:
		bv2, ok := b.(map[string]any)
		if !ok {
			return at, a, b, true
		}
		keys := make([]string, 0, len(av2)+len(bv2))
		seen := map[string]bool{}
		for k := range av2 {
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
		for k := range bv2 {
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			av3, aok := av2[k]
			bv3, bok := bv2[k]
			if aok != bok {
				return at + "." + k, av3, bv3, true
			}
			if p, x, y, d := diffValue(at+"."+k, av3, bv3); d {
				return p, x, y, true
			}
		}
		return "", nil, nil, false
	case []any:
		bv2, ok := b.([]any)
		if !ok {
			return at, a, b, true
		}
		if len(av2) != len(bv2) {
			return at + "[len]", len(av2), len(bv2), true
		}
		for i := range av2 {
			p := fmt.Sprintf("%s[%d]", at, i)
			if pp, x, y, d := diffValue(p, av2[i], bv2[i]); d {
				return pp, x, y, true
			}
		}
		return "", nil, nil, false
	default:
		if as, aok := a.(string); aok {
			if bs, bok := b.(string); bok && as != bs {
				return at, stringDiffContext(as, bs), nil, true
			}
		}
		if a != b {
			return at, a, b, true
		}
		return "", nil, nil, false
	}
}

// stringDiffContext returns a and b's first diverging rune position and 60 characters of
// context on each side of it, so a mismatch buried past a fixed truncation length is still
// located instead of two identical-looking prefixes being shown side by side.
func stringDiffContext(a, b string) (av any) {
	ra, rb := []rune(a), []rune(b)
	n := len(ra)
	if len(rb) < n {
		n = len(rb)
	}
	i := 0
	for i < n && ra[i] == rb[i] {
		i++
	}
	ctx := func(r []rune, at int) string {
		lo := at - 60
		if lo < 0 {
			lo = 0
		}
		hi := at + 60
		if hi > len(r) {
			hi = len(r)
		}
		return string(r[lo:hi])
	}
	return map[string]any{
		"diverge_at_rune": i,
		"len_a":           len(ra),
		"len_b":           len(rb),
		"a_around":        ctx(ra, i),
		"b_around":        ctx(rb, i),
	}
}

func jsonOneLine(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}
