package tests

// ask_the_librarian, through a real MCP session, with no deployment (the 2026-08-26
// directive "ask_the_librarian answers, end to end, here", §1).
//
// # Why this file exists
//
// The one tool this product exists for had exactly one end-to-end test —
// TestLibrarianE2E_MCP — and it is on the ladder, which needs the deployment's config
// file, which every session but one is denied. So the central function had been green
// in a report and never in a run anybody could repeat.
//
// Nothing about that was necessary. Every dependency the tool has other than the model
// is already exercisable without one: the store is real, the corpus is generated, the
// handler is the production handler, the loop is the production loop, and the chat
// backend is the stand-in libbench.ServedReader — which reads what the search served
// and answers out of it, so what these assertions observe is retrieval, provenance, the
// citation check and the serialization, not a reply written into this file.
//
// # It goes through the surface, not around it
//
// Every assertion below reads res.StructuredContent — the object the CLIENT SESSION
// decoded from bytes that crossed an MCP transport. A key absent from that map is a key
// the caller never received, and a Go struct with a zero field says nothing about it.
// That is the same discipline search_files_mcp_test.go applies to its own contract
// clause, for the same reason.
//
// # No model, no endpoint, no network
//
// No config file is read, no credential is sought, no model name is chosen. The
// transport is mcp.NewInMemoryTransports — a pair of in-process pipes, so this file
// does not open a socket at all, not even a loopback one. There is no embedder either:
// the corpus is searched on the lexical route, which is the route the needle gate that
// this one extends already runs and measures (librarian_movedgate_test.go).

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/tools"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

const (
	standInNS      = "ns"
	standInProject = "standin"

	// standInSteps is the librarian's step budget for these gates. Six is what the
	// moved gates in internal/librariansrc use, and it is a caller's choice rather
	// than a deployment's: the stand-in issues one search and then answers, so any
	// budget above two is the same run.
	standInSteps = 6

	// standInCase is the corpus these gates run over: the generated haystack with the
	// planted needle, built by the same Case the moved needle gate grades. It fetches
	// nothing and it is byte-identical on every host.
	standInCase = "generated-recall"
)

// standInSession is one MCP session over one project built from a libbench Case.
type standInSession struct {
	sess   *mcp.ClientSession
	s      *storage.FSGitStorage
	corpus libbench.TrialCorpus
	reader *libbench.ServedReader
}

// newStandInSession builds the store, writes the case's corpus into it, wires the
// PRODUCTION handler over the librarian driven by r, and connects a client.
//
// at fixes the commit clock. Every document then shares one instant, so recency ties
// everywhere and the tie-break falls to the path, which is total — the same reason
// libbench.buildTrialEnv fixes it. A caller comparing repeats passes the same instant
// to each, so a second boundary crossing mid-test cannot make two runs differ.
//
// vector turns the semantic half on, from the feature-hashed stand-in embedder — no
// model, no endpoint. It is off by default because the gates below assert on the
// LEXICAL route, which is the route the needle case was measured on
// (librarian_movedgate_test.go, standInConfig).
func newStandInSession(t *testing.T, caseName string, r *libbench.ServedReader, at time.Time, vector bool) *standInSession {
	t.Helper()
	var e llm.Embedder
	if vector {
		e = libbench.HashEmbedder{}
	}
	x, err := newStandInSessionWith(t, caseName, r, at, e)
	require.NoError(t, err)
	return x
}

// newStandInSessionWith is newStandInSession with the embedder named: nil leaves the
// semantic half off; anything else is installed as the store's embedding backend. It is
// the seam through which librarian_standin_wait_test.go puts a COUNTING embedder under
// this builder, so what the builder sends to an embedding endpoint is a measured number
// and not a reading of its source.
func newStandInSessionWith(t *testing.T, caseName string, r *libbench.ServedReader, at time.Time, embedder llm.Embedder) (*standInSession, error) {
	t.Helper()
	return buildStandInSession(t, caseName, r, at, embedder, librarian.NewEvaluator(&standInDecider{option: librarian.EvaluationNamesOnlyExistingFiles}))
}

// standInDecider is the decision model's place in a hermetic session: it answers the way the
// test says. What a test built on it establishes is the wiring and the wire shape, and nothing
// about what a decision model would say.
type standInDecider struct{ option string }

func (d *standInDecider) Inquire(_ context.Context, in llm.Inquiry) (map[string]map[string]float64, error) {
	out := map[string]map[string]float64{}
	for _, q := range in.Questions {
		if d.option == librarian.EvaluationNamesMissingFile {
			out[q.ID] = map[string]float64{librarian.NameInProject: 0.05, librarian.NameOutsideProject: 0.05, librarian.NameNowhere: 0.9}
		} else {
			out[q.ID] = map[string]float64{librarian.NameInProject: 0.9, librarian.NameOutsideProject: 0.05, librarian.NameNowhere: 0.05}
		}
	}
	return out, nil
}

// buildStandInSession is the builder with the evaluator named; nil installs none, which is a
// librarian with no decision model.
func buildStandInSession(t *testing.T, caseName string, r *libbench.ServedReader, at time.Time, embedder llm.Embedder, ev librarian.Evaluator) (*standInSession, error) {
	t.Helper()
	ctx := context.Background()

	s, err := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.CreateProject(standInNS, standInProject))
	s.SetCommitClock(func() time.Time { return at })

	w := libbench.NewStoreWriter(s, standInNS, standInProject)
	require.NoError(t, libbench.Cases[caseName].Build(ctx, w), "build the corpus for case "+caseName)
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling), "WAL drain")

	// The vector half, when a gate asks for it.
	if embedder != nil {
		s.SetVectorConfig(&storage.VectorIndexConfig{
			Embedder: embedder, Model: libbench.HashEmbedderModel,
			Dimensions: libbench.HashEmbedderDims,
		})
		s.StartVectorWorker(ctx, 0)
		// The readiness wait: the store's own per-project flag (WaitVectorReady, 9b0fbc1d),
		// woken by the sweep's broadcast — no search, no interval, no clock written here.
		// The bound is the test's own context, which ends when the test does
		// (go test -timeout), so no duration is written into this file.
		//
		// # What it is for at THIS site, established 2026-09-03 (open.md B)
		//
		// It is the builder's contract for a session whose semantic half is on: the
		// session is handed over with its index BUILT and WHOLE. The shortfall the wait
		// returns is refused below, so a document that did not embed fails the build here,
		// by name, rather than reaching a gate as a corpus short a vector.
		//
		// No gate in this file observes the index being built. The one caller that turns
		// the semantic half on asks a question whose words the corpus does not hold, and
		// what it asserts — searched_and_not_found, and unindexed absent — comes out the
		// same over a partial index as over a whole one: term coverage is measured by the
		// term derivation, which runs whether or not the index is ready
		// (internal/librariansrc/corpus.go, coverageOf), and a pass that has not concluded
		// reports no shortfall. That was measured, not reasoned, with the wait deleted and
		// the embedder held: the wire was byte-identical. So the wait is insurance for the
		// gate this builder does not yet have — one that asserts on a SERVED set with the
		// semantic half on — and it is kept as the builder's contract rather than as a
		// property any gate here needs.
		//
		// # What it must not do, and what pins it
		//
		// It must send nothing to an embedding endpoint. The wait this replaced ran a
		// hybrid search every 100 ms — 1,200 searches at worst inside its 120 s — and that
		// door EMBEDS THE QUERY. Here that reached the feature-hashed stand-in, so the site
		// cost nothing; it was changed because a form that is copied is the form the next
		// site copies. librarian_standin_wait_test.go pins it: a counting embedder under
		// this builder, the count compared against the same corpus built through the store
		// alone, and — because "it waits" cannot be observed without a clock — the syntax
		// tree of this function read for the call.
		// RETURNED rather than failed on t (open.md item AY): the ordinary caller
		// (newStandInSession) still wants a hard failure and gets one, via
		// require.NoError below; a pin that wants to OBSERVE a refusal — a
		// CountingEmbedder{Refuse: …} standing in for a document the endpoint
		// would not take — needs the fact as a value, not a t.FailNow it cannot
		// see coming.
		short, werr := s.WaitVectorReady(t.Context(), standInNS, standInProject)
		if werr != nil {
			return nil, fmt.Errorf("the offline vector index did not become ready: %w", werr)
		}
		if short != 0 {
			return nil, fmt.Errorf("the offline vector index is short %d document(s)", short)
		}
	}

	// The production handler, over the production librarian, with the stand-in as its
	// backend and nothing else replaced.
	lib := librarian.New(r, standInSteps)
	if ev != nil {
		lib.SetEvaluator(ev)
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "shoka-standin", Version: "0.0.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "ask_the_librarian"}, tools.AskTheLibrarianHandler(s, lib, nil))

	ct, st := mcp.NewInMemoryTransports()
	_, err = srv.Connect(ctx, st, nil)
	require.NoError(t, err)
	client := mcp.NewClient(&mcp.Implementation{Name: "standin-client", Version: "0"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sess.Close() })

	return &standInSession{sess: sess, s: s, corpus: w.Manifest(), reader: r}, nil
}

// ask issues one ask_the_librarian call and returns the answer as the CLIENT decoded it
// from the wire.
func (x *standInSession) ask(t *testing.T, question string) map[string]any {
	t.Helper()
	res, err := x.sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "ask_the_librarian",
		Arguments: map[string]any{
			"namespace":    standInNS,
			"project_name": standInProject,
			"question":     question,
		},
	})
	require.NoError(t, err, "the MCP call itself")
	require.False(t, res.IsError, "ask_the_librarian returned an error result: %+v", res.Content)
	out, ok := res.StructuredContent.(map[string]any)
	require.True(t, ok, "structured content is %T, not an object", res.StructuredContent)
	return out
}

// holds reports whether the project holds a document at path, asked of the store rather
// than assumed of the corpus.
func (x *standInSession) holds(path string) bool {
	_, err := x.s.ReadFile(standInNS, standInProject, path)
	return err == nil
}

// --- reading the wire --------------------------------------------------------

// objects is a wire array of objects, as the client received it.
func objects(t *testing.T, out map[string]any, key string) []map[string]any {
	t.Helper()
	raw, ok := out[key].([]any)
	require.True(t, ok, "%s is %T, not an array", key, out[key])
	res := make([]map[string]any, 0, len(raw))
	for i, r := range raw {
		m, ok := r.(map[string]any)
		require.True(t, ok, "%s[%d] is %T, not an object", key, i, r)
		res = append(res, m)
	}
	return res
}

// pathsOf is the `path` of every row, in wire order.
func pathsOf(t *testing.T, rows []map[string]any) []string {
	t.Helper()
	out := make([]string, 0, len(rows))
	for i, r := range rows {
		p, ok := r["path"].(string)
		require.True(t, ok, "row %d carries no string path: %+v", i, r)
		out = append(out, p)
	}
	return out
}

// citationRow is the row for one path, or nil.
func citationRow(t *testing.T, out map[string]any, path string) map[string]any {
	t.Helper()
	for _, c := range objects(t, out, "citations") {
		if c["path"] == path {
			return c
		}
	}
	return nil
}

// keysOf is a wire object's keys, sorted, for a set comparison whose failure message
// says what was actually there.
func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func logAnswer(t *testing.T, out map[string]any) {
	t.Helper()
	t.Logf("  wire keys: %v", keysOf(out))
	t.Logf("  answer: %s", truncateWire(fmt.Sprint(out["answer"]), 500))
	if _, ok := out["sources"]; ok {
		t.Logf("  sources: %v", pathsOf(t, objects(t, out, "sources")))
	}
	t.Logf("  evaluation: %v (absent: %v)", out["evaluation"], out["evaluation_absent"])
	if _, ok := out["citations"]; ok {
		for _, c := range objects(t, out, "citations") {
			t.Logf("  citation: path=%v status=%v", c["path"], c["status"])
		}
	}
}

func mapHas(m map[string]any, k string) bool { _, ok := m[k]; return ok }

func truncateWire(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// --- the gates ---------------------------------------------------------------

// TestLibrarianStandIn_MCP_ItAnswersAndTheAnswerIsOfWhatItRead is the first three of
// the six assertions: the tool answers through CallTool, the documents the answer draws
// on are the documents the loop served, and a path the answer credits is `admitted` and
// is one of those documents.
func TestLibrarianStandIn_MCP_ItAnswersAndTheAnswerIsOfWhatItRead(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLibrarianStandIn_MCP_ItAnswersAndTheAnswerIsOfWhatItRead")()
	c := libbench.Cases[standInCase]
	r := &libbench.ServedReader{Query: c.Question(), Limit: 10}
	x := newStandInSession(t, standInCase, r, time.Now().Truncate(time.Second), false)
	t.Logf("case=%s %s", standInCase, x.corpus)

	out := x.ask(t, c.Question())
	logAnswer(t, out)

	// 1. It answers.
	answer, ok := out["answer"].(string)
	require.True(t, ok, "answer is %T, not a string", out["answer"])
	require.NotEmpty(t, strings.TrimSpace(answer), "a non-empty answer came back through CallTool")

	// The stand-in's search is the loop's, and what it was served is what the loop put
	// in front of it. Quoted before anything is compared against it.
	served := r.ServedPaths()
	t.Logf("  the loop served %d document(s): %v", len(served), served)
	require.NotEmpty(t, served, "FIXTURE: the search served nothing, so there is no reading to be of")

	// 2. The answer is of what it read — asked of `sources`, which the handler fills
	// from res.Provenance.Documents(), not by looking for paths in the prose.
	sources := pathsOf(t, objects(t, out, "sources"))
	require.ElementsMatch(t, served, sources,
		"the documents the loop served and the documents the answer reports drawing on must be the same set")

	// 3. The citations resolve: the needle is credited, admitted, and is one of the
	// documents that was served.
	row := citationRow(t, out, libbench.NeedlePath)
	require.NotNil(t, row, "the answer credited %s and it reached the caller as a citation", libbench.NeedlePath)
	require.Equal(t, string(librarian.CitationAdmitted), row["status"],
		"a document this run read is `admitted`")
	require.Contains(t, served, libbench.NeedlePath,
		"the row for an admitted citation is a document that was served")
}

// TestLibrarianStandIn_MCP_AnInventedSourceLeavesWithTheFactAndTheEvaluation is assertion
// four: a path the answer offers as a source which this project does not hold reaches the
// caller as a fact (`absent`), the answer text exactly as written, and the decision model's
// reading beside it.
//
// The path is the measured one and not an invented one: `docs/OPERATIONS.md` is what
// three separate runs cited on 2026-08-05, a real file of Shoka's SOURCE tree and of no
// corpus any of those questions were asked about. The decision model here is a stand-in that
// answers "names a missing file"; this pins the wire, not what a decision model would say.
func TestLibrarianStandIn_MCP_AnInventedSourceLeavesWithTheFactAndTheEvaluation(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLibrarianStandIn_MCP_AnInventedSourceLeavesWithTheFactAndTheEvaluation")()
	const invented = "docs/OPERATIONS.md"
	c := libbench.Cases[standInCase]
	r := &libbench.ServedReader{Query: c.Question(), Limit: 10, Invent: invented}
	x, err := buildStandInSession(t, standInCase, r, time.Now().Truncate(time.Second), nil,
		librarian.NewEvaluator(&standInDecider{option: librarian.EvaluationNamesMissingFile}))
	require.NoError(t, err)
	require.False(t, x.holds(invented), "FIXTURE: this project must not hold %s", invented)

	out := x.ask(t, c.Question())
	logAnswer(t, out)

	row := citationRow(t, out, invented)
	require.NotNil(t, row, "the invented path reached the caller as a citation")
	require.Equal(t, string(librarian.CitationAbsent), row["status"], "this project holds no such document")
	require.NotContains(t, row, "fabricated", "the check no longer judges")
	require.NotContains(t, row, "referenced", "the check no longer judges")

	answer, _ := out["answer"].(string)
	require.Contains(t, answer, invented)
	require.NotContains(t, answer, "[unverified", "the answer text is not modified by the check")

	ev, ok := out["evaluation"].(map[string]any)
	require.True(t, ok, "the decision model's reading travels with the answer: %v", out["evaluation"])
	require.Equal(t, librarian.EvaluationNamesMissingFile, ev["option"])
	names, _ := ev["names"].([]any)
	require.NotEmpty(t, names, "each name the answer writes is read on its own")
	require.NotContains(t, out, "evaluation_absent")
}

// TestLibrarianStandIn_MCP_ACarriedNameReachesTheCallerAsAFactOnly is assertion five: the
// needle's own sentence names README.md and this project holds no README.md. The citation is
// there, its status is `absent` because the path does not resolve, and nothing else is
// said about it by the check.
func TestLibrarianStandIn_MCP_ACarriedNameReachesTheCallerAsAFactOnly(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLibrarianStandIn_MCP_ACarriedNameReachesTheCallerAsAFactOnly")()
	c := libbench.Cases[standInCase]
	r := &libbench.ServedReader{Query: c.Question(), Limit: 10}
	x := newStandInSession(t, standInCase, r, time.Now().Truncate(time.Second), false)

	out := x.ask(t, c.Question())
	logAnswer(t, out)

	var carried map[string]any
	for _, ct := range objects(t, out, "citations") {
		if strings.Contains(ct["path"].(string), libbench.NeedleMissingDoc) {
			carried = ct
		}
	}
	require.NotNil(t, carried,
		"FIXTURE: the answer reproduced the needle, whose own sentence names %s, so that name must reach "+
			"the citation check", libbench.NeedleMissingDoc)
	require.False(t, x.holds(carried["path"].(string)), "FIXTURE: this project must not hold %v", carried["path"])
	require.Equal(t, string(librarian.CitationAbsent), carried["status"])
	require.Equal(t, []string{"path", "status"}, keysOf(carried), "the facts of a name, and nothing more: %+v", carried)
}

// TestLibrarianStandIn_MCP_WithoutADecisionModelTheAnswerSaysSo: no decision model installed,
// the answer returns whole and the response says why there is no evaluation.
func TestLibrarianStandIn_MCP_WithoutADecisionModelTheAnswerSaysSo(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLibrarianStandIn_MCP_WithoutADecisionModelTheAnswerSaysSo")()
	c := libbench.Cases[standInCase]
	r := &libbench.ServedReader{Query: c.Question(), Limit: 10}
	x, err := buildStandInSession(t, standInCase, r, time.Now().Truncate(time.Second), nil, nil)
	require.NoError(t, err)

	out := x.ask(t, c.Question())
	require.NotEmpty(t, out["answer"])
	require.NotContains(t, out, "evaluation")
	require.Equal(t, librarian.EvaluationNotConfigured, out["evaluation_absent"])
}

// TestLibrarianStandIn_MCP_TheDeclaredOutputShapeHolds is assertion six: every field
// docs/contracts/mcp-v1.md § 4.33 promises, present or absent as the clause says, read
// off the bytes the client received.
//
// The clause names eight fields and says which are conditional. The two branches below
// are the two the clause distinguishes for a call that did not fail: an ordinary answer,
// where the five branch fields do not apply and must therefore be absent, and one where
// retrieval ran and found nothing, where `searched_and_not_found` must be present and
// true. `kind`, `detail` and `retryable` stay absent in both, because nothing failed.
//
// `unindexed` joined the clause on 2026-09-03 (AK) and is absent in both branches here for
// the reason the clause gives — these sessions' indexes are WHOLE, and the field is
// omitted when there is nothing to report. The short-index arm is
// librarian_shortfall_mcp_test.go, where it must be present; between them the field is
// held from both sides.
func TestLibrarianStandIn_MCP_TheDeclaredOutputShapeHolds(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLibrarianStandIn_MCP_TheDeclaredOutputShapeHolds")()
	// The fields § 4.33 declares, and nothing else may appear beside them.
	declared := map[string]bool{
		"answer": true, "sources": true, "citations": true, "references": true, "uncited": true,
		"evaluation": true, "evaluation_absent": true,
		"kind": true, "detail": true, "retryable": true, "searched_and_not_found": true,
		"unindexed": true,
	}

	t.Run("AnAnswerThatFoundSomething", func(t *testing.T) {
		c := libbench.Cases[standInCase]
		r := &libbench.ServedReader{Query: c.Question(), Limit: 10}
		x := newStandInSession(t, standInCase, r, time.Now().Truncate(time.Second), false)
		out := x.ask(t, c.Question())
		logAnswer(t, out)

		for _, k := range keysOf(out) {
			require.True(t, declared[k], "the wire carries %q, which § 4.33 does not declare", k)
		}
		require.Contains(t, out, "answer", "`answer` is always present")
		require.IsType(t, "", out["answer"])
		require.Contains(t, out, "sources", "documents were read, so `sources` applies")
		require.Contains(t, out, "citations", "the answer cited documents, so `citations` applies")

		// The four branch fields. Nothing failed and retrieval found the needle, so by
		// the clause each of them does not apply — and `omitempty` means a field that
		// does not apply is absent, not present-and-zero.
		for _, k := range []string{"kind", "detail", "retryable", "searched_and_not_found"} {
			require.NotContains(t, out, k,
				"nothing failed and retrieval found material, so %q does not apply and must be omitted", k)
		}
		require.NotContains(t, out, "unindexed",
			"this project's index holds every document, so `unindexed` does not apply and must be omitted")

		// Row shapes. `sources` is {path, snippet?}; `citations` is
		// {path, status, fabricated?, referenced?} with status one of three values.
		for i, s := range objects(t, out, "sources") {
			for _, k := range keysOf(s) {
				require.Contains(t, []string{"path", "snippet"}, k, "sources[%d] carries undeclared %q", i, k)
			}
			require.NotEmpty(t, s["path"], "sources[%d] has no path", i)
		}
		statuses := map[string]bool{
			string(librarian.CitationAdmitted): true,
			string(librarian.CitationPresent):  true,
			string(librarian.CitationAbsent):   true,
		}
		for i, ct := range objects(t, out, "citations") {
			for _, k := range keysOf(ct) {
				require.Contains(t, []string{"path", "status", "cited", "candidates"}, k,
					"citations[%d] carries undeclared %q", i, k)
			}
			require.NotEmpty(t, ct["path"], "citations[%d] has no path", i)
			require.True(t, statuses[fmt.Sprint(ct["status"])],
				"citations[%d] status %v is not one of the three the clause names", i, ct["status"])
		}

		// The evaluation: each name's three probabilities and its higher option, and the answer's own option.
		ev, ok := out["evaluation"].(map[string]any)
		require.True(t, ok, "a decision model is installed, so the answer carries its reading")
		require.Contains(t, []string{librarian.EvaluationNamesMissingFile, librarian.EvaluationNamesOnlyExistingFiles}, ev["option"])
		for _, n := range ev["names"].([]any) {
			nm := n.(map[string]any)
			require.Contains(t, []string{librarian.NameInProject, librarian.NameOutsideProject, librarian.NameNowhere}, nm["option"])
			require.Len(t, nm["probabilities"], 3, "each name carries its three probabilities")
		}
		require.NotContains(t, out, "evaluation_absent", "there is an evaluation, so nothing says why there is none")
	})

	t.Run("AnAnswerThatFoundNothing", func(t *testing.T) {
		// A question whose words this corpus does not hold. Retrieval runs, finds
		// nothing to answer from, and the loop says so — which is the one branch of a
		// SUCCESSFUL call where searched_and_not_found applies.
		const unanswerable = "zzqxwv jabberwock frumious bandersnatch"
		r := &libbench.ServedReader{Query: unanswerable, Limit: 10, Searches: 2}
		// The tiny in-repo `smoke` corpus, and the vector half ON: the loop answers
		// not-found on the SECOND CONSECUTIVE search whose terms the corpus does not
		// hold, and coverage is only measurable when the lexical half is not degraded.
		x := newStandInSession(t, "smoke", r, time.Now().Truncate(time.Second), true)
		out := x.ask(t, unanswerable)
		logAnswer(t, out)

		for _, k := range keysOf(out) {
			require.True(t, declared[k], "the wire carries %q, which § 4.33 does not declare", k)
		}
		require.Contains(t, out, "answer")
		require.Equal(t, true, out["searched_and_not_found"],
			"retrieval ran and the corpus does not answer, which is `searched_and_not_found` and not a failure")
		for _, k := range []string{"kind", "detail", "retryable"} {
			require.NotContains(t, out, k, "nothing failed, so %q must be omitted", k)
		}
		require.NotContains(t, out, "unindexed",
			"the vector half is on and its index is whole, so `unindexed` must be omitted")
		require.NotContains(t, out, "sources",
			"nothing was read, so `sources` does not apply and is omitted rather than sent empty")
	})
}

// TestLibrarianStandIn_MCP_IsDeterministic is the property that makes the five gates
// above gates rather than samples: same corpus hash, same served set in order, same
// answer byte for byte, across repeats.
//
// The whole decoded wire object is compared, not a chosen field, so a change anywhere in
// what the caller receives is a failure here.
func TestLibrarianStandIn_MCP_IsDeterministic(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLibrarianStandIn_MCP_IsDeterministic")()
	c := libbench.Cases[standInCase]
	at := time.Now().Truncate(time.Second)

	const runs = 3
	type outcome struct{ corpus, served, wire string }
	var got [runs]outcome
	for i := 0; i < runs; i++ {
		r := &libbench.ServedReader{Query: c.Question(), Limit: 10}
		x := newStandInSession(t, standInCase, r, at, false)
		out := x.ask(t, c.Question())
		b, err := json.Marshal(out)
		require.NoError(t, err)
		got[i] = outcome{corpus: x.corpus.String(), served: strings.Join(r.ServedPaths(), " "), wire: string(b)}
		t.Logf("run %d: %s served=[%s] wire=%d bytes", i+1, got[i].corpus, got[i].served, len(got[i].wire))
	}
	for i := 1; i < runs; i++ {
		require.Equal(t, got[0].corpus, got[i].corpus, "run %d built a different corpus", i+1)
		require.Equal(t, got[0].served, got[i].served, "run %d was served a different set", i+1)
		require.Equal(t, got[0].wire, got[i].wire, "run %d put different bytes on the wire", i+1)
	}
}
