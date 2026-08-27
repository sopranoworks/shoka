package librariansrc_test

// The reach check's FUSED column, measured with the embedder the configuration names
// (the 2026-08-27 directive "The reach check runs on the fused route with the real
// embedder", §1 and §3).
//
// # What this is
//
// `10bfb23` built the fused column over `libbench.HashEmbedder`, and its own §3.2 and §3.4
// say what that is worth: no row of it is a statement about production — not the
// fifty-four that moved, not the eighty-six that agreed. A feature hash's cosine is token
// overlap, so a 25 kB document that answers nothing outscores a 251-byte needle on breadth
// of bucket support alone.
//
// `libbench.CheckSubjectsReachOnBothRoutes` takes its embedder from the caller's
// `libbench.StandIn`. So the real measurement needs a CALLER and no new mechanism, and
// this is the caller.
//
// # Why it is on the ladder and not in the ordinary suite
//
// It needs an embedding endpoint. `manifest/always-run.md` §4a is the constraint the other
// way: every session must be able to check that the product works with no config file, no
// credential and no endpoint — so the ordinary suite keeps the TERM route
// (`TestEverySubjectReachesTheAnswerer`), which needs nothing, and the fused column goes
// here, beside `TestSearch_SemanticMatch_Integration`, where "a test that cannot run
// fails" already governs and where a reader of a red knows to look for a deployment.
//
// # What it contacts, and what it does not
//
// The EMBEDDING endpoint, and nothing else. The librarian's client is
// `libbench.ServedReader`, a stand-in, so no chat model is asked anything and no
// generation happens: what is being measured is retrieval, which is the path's and not a
// model's. Residency is READ before any embedding call and is never satisfied by one — a
// gate that loads a model has evicted whatever the deployment was serving.
//
// The occupation is one pass over the corpora. Every embedding goes through
// `libbench.NewCachingEmbedder` over a `libbench.NewVectorCache`, so a chunk is embedded
// once however many times the sweep rebuilds the corpus around it; the cache's own
// counters are logged, and its misses ARE the documents embedded.
//
// # It has never been run
//
// Written 2026-08-27 in a session that could not run it: the endpoint and the embedding
// model exist only in the deployment's config file, which `manifest/never.md` forbids
// reading, and the repository test config that manifest's *The model* section describes is
// not in the tree. See `reports/2026-08-27-reach-with-the-real-embedder.md` §1.
//
// So its FIRST RUN is the experiment `10bfb23` §3.4 named and could not perform. If the
// fifty-four crossings the hash produced were the hash's geometry, this is green. If any
// of them survives a real embedder, that row is a finding about the FIXTURE — the case's
// corpus or its question — and the failure names the element and both ranks. It is not
// fixed by narrowing the element: an element nothing serves is not made less inert by
// being worded more precisely.
//
// # How to run it
//
//	SHOKA_CONFIG=<the config file the server is started with> \
//	  go test ./internal/librariansrc/ -run TestLibrarianGate_SubjectReachOnTheFusedRoute -v
//
// Add `TMPDIR=<where the dataset cache is>` to include the downloaded haystack; without it
// the downloaded half reports itself NOT RUN and the generated half still runs.

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/livegate"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/stretchr/testify/require"
)

// fusedReachLimit is the search limit the term-route gate uses, kept the same so the two
// tables are comparable. The SERVED window inside it is the loop's own
// `librarian.AutoReadPlaces()`, which `libbench.CheckSubjectsReach` reads from
// pkg/librarian rather than spelling again.
const fusedReachLimit = 10

// TestLibrarianGate_SubjectReachOnTheFusedRoute measures every subject element's reach on
// BOTH routes with the configured embedder in play, over both corpora and every phrasing,
// and fails on a subject the fused route does not serve.
//
// The rule it applies is `manifest/always-hold.md` §2a-bis's, on the route production
// actually takes: an element's subject must be reachable by the case's own question into
// the window that SERVES the answerer. §2a-bis's own gate applies it to the term
// derivation because that is what a session with no backend can run; nothing had ever
// applied it to the fused one.
func TestLibrarianGate_SubjectReachOnTheFusedRoute(t *testing.T) {
	const unchecked = "whether every rubric element's subject reaches the answerer on the FUSED " +
		"route — the derivation production takes — with the embedder the configuration names, " +
		"and so whether the fifty-four crossings 10bfb23 measured were the stand-in hash's " +
		"geometry or the fixtures'"

	emb, backend := fusedReachEmbedderConfig(t, unchecked)

	ctx := context.Background()

	// Past this line every precondition held. What follows is the subject, and the subject
	// failing is a FAILING GATE — not a run that could not happen. This is the same
	// distinction TestSearch_SemanticMatch_Integration draws two files over.
	embedder, err := llm.NewEmbedder(llm.LLMConfig{Provider: emb.Provider, BaseURL: emb.BaseURL, Model: emb.Model})
	if err != nil {
		t.Fatalf("LIVE GATE FAIL: the configured embedder (provider=%q model=%q from %s) could not "+
			"be constructed: %v", emb.Provider, emb.Model, backend.Source, err)
	}
	if _, probeErr := embedder.Embed(ctx, "probe"); probeErr != nil {
		t.Fatalf("LIVE GATE FAIL: the configured embedder %q at %s was reachable and resident and "+
			"then did not answer a one-word embedding: %v", emb.Model, livecfg.Origin(emb.BaseURL), probeErr)
	}

	// The cache is what keeps this to ONE pass over the corpora. Its identity is the cache
	// KEY's namespace and nothing else — it is not the store's derived ModelIdentity and does
	// not have to be: this cache is private to this run and holds one model's vectors, so
	// what it must distinguish is nothing. The weakness that leaves is the one veccache.go
	// names — weights replaced under the same tag mid-run would be served stale — and it is
	// bounded by the run, which is minutes against an endpoint this gate does not touch.
	cache := libbench.NewVectorCache()
	caching := libbench.NewCachingEmbedder(embedder, cache)
	caching.SetIdentity(fmt.Sprintf("livecfg:%s:%s:%s", emb.Provider, emb.BaseURL, emb.Model))

	// The CLIENT is a stand-in and the EMBEDDER is real, which is the whole shape of this
	// gate: retrieval is the path's, so it is measured against the real vectors; the answer
	// is a model's, so nothing here asks for one.
	in := libbench.StandIn{Client: &libbench.ServedReader{}, Embedder: caching}
	cfg := libbench.Config{
		Name:       "fused-reach/" + emb.Model,
		Provider:   emb.Provider,
		BaseURL:    emb.BaseURL,
		Model:      backend.Model,
		EmbedModel: emb.Model,
		MaxSteps:   backend.MaxSteps,
	}

	t.Logf("embedder: provider=%q model=%q at %s, from %s",
		emb.Provider, emb.Model, livecfg.Origin(emb.BaseURL), backend.Source)
	t.Logf("window: search limit %d, served places %d (librarian.AutoReadPlaces)",
		fusedReachLimit, librarian.AutoReadPlaces())

	held, lerr := libbench.LoadRegressions("libbench")
	require.NoError(t, lerr, "the regression file could not be read")

	start := time.Now()
	sweep := &fusedReachSweep{ctx: ctx, cfg: cfg, in: in}

	cachedSet, what := libbench.DatasetCached()
	for _, name := range libbench.CaseNames() {
		c := libbench.Cases[name]
		downloaded := c.Tier() == libbench.TierMMLU
		if r, ok := c.(libbench.Retired); ok && r.Retired() != "" {
			sweep.heldOut = append(sweep.heldOut, name+" (retired: "+r.Retired()+")")
			continue
		}
		if downloaded && !cachedSet {
			sweep.heldOut = append(sweep.heldOut, name+" (NOT RUN: "+what+")")
			continue
		}
		questions := libbench.QuestionFamily(c)
		if !downloaded {
			questions = append(questions, libbench.RegressionQuestions(held, name)...)
		}
		t.Run(name, func(t *testing.T) { sweep.run(t, c, questions) })
	}
	wall := time.Since(start)

	hits, misses, entries := cache.Stat()
	t.Logf("COST: %d texts embedded (cache misses), %d served from cache, %d distinct vectors held, %s wall clock",
		misses, hits, entries, wall.Round(time.Second))
	sort.Strings(sweep.heldOut)
	t.Logf("NOT CHECKED HERE (%d): %s", len(sweep.heldOut), strings.Join(sweep.heldOut, ", "))
	t.Logf("%d element rows, %d of them on a fused route that ran", sweep.rows, sweep.fusedRows)
	sort.Strings(sweep.moved)
	t.Logf("SUBJECTS THAT MOVED BETWEEN THE ROUTES (%d):", len(sweep.moved))
	for _, m := range sweep.moved {
		t.Logf("  %s", m)
	}
	require.NotZero(t, sweep.rows, "no element row was measured: the sweep ran over nothing")
}

// fusedReachSweep accumulates the sweep's tables so the summary can be printed once, after
// every case, rather than per subtest.
type fusedReachSweep struct {
	ctx context.Context
	cfg libbench.Config
	in  libbench.StandIn

	rows      int
	fusedRows int
	moved     []string
	heldOut   []string
}

func (s *fusedReachSweep) run(t *testing.T, c libbench.Case, questions []string) {
	for _, q := range questions {
		pairs, termCorpus, fusedCorpus, err := libbench.CheckSubjectsReachOnBothRoutes(
			s.ctx, s.cfg, c, s.in, q, fusedReachLimit)
		require.NoError(t, err)
		if len(pairs) == 0 {
			t.Logf("no subject elements")
			return
		}
		require.Equalf(t, termCorpus.Hash, fusedCorpus.Hash,
			"the two routes ranked different corpora (%d vs %d documents): a side-by-side table "+
				"over two corpora is not a comparison", termCorpus.Docs, fusedCorpus.Docs)
		t.Logf("corpus: %d documents, %s", termCorpus.Docs, termCorpus.Hash)
		t.Logf("[%s] term served  %v", q, pairs[0].Term.Served)
		t.Logf("[%s] fused served %v", q, pairs[0].Fused.Served)
		for _, p := range pairs {
			t.Log(p.String())
			s.rows++
			// Errorf and not require, throughout: the reader needs the whole table. A stop
			// at the first row reports one element of one phrasing of one case, which is
			// the shape of red that gets called a flake.
			if p.Fused.Scored == 0 {
				t.Errorf("the fused route carried no scored hit for %q of %q: not one of the %d "+
					"retrieved rows had a stored vector, so the door degraded to the term "+
					"derivation and this table is the term table twice",
					p.Fused.Element, p.Fused.Case, p.Fused.Retrieved)
				continue
			}
			s.fusedRows++
			if p.Moved() {
				s.moved = append(s.moved, fmt.Sprintf("%s %s [%s]: term %s / fused %s",
					p.Term.Case, p.Term.Element, q, p.Term.Cell(), p.Fused.Cell()))
			}
			if p.Fused.Inert() {
				t.Errorf("LIVE GATE FAIL: element %q of case %q is INERT on the FUSED route under "+
					"%q — the derivation production takes. Its subject %s is at %s while the term "+
					"route puts it at %s, and the answerer is served %v. No answer this case can "+
					"produce was written from the document this element is about, so the element "+
					"tests nothing however precisely it is worded. The fix is to the FIXTURE — the "+
					"corpus or the question — and never to the element.",
					p.Fused.Element, p.Fused.Case, q, p.Fused.Subject,
					p.Fused.Cell(), p.Term.Cell(), p.Fused.Served)
			}
		}
	}
}

// fusedReachEmbedderConfig walks the ladder for the EMBEDDING backend and returns it.
//
// It is the embedder's ladder and not `livegate.Backend`'s, because this gate contacts the
// embedding endpoint and never the chat model: applying the chat model's residency
// precondition would fail runs that have everything this gate needs. It is the same ladder
// TestSearch_SemanticMatch_Integration walks, in the same order, for the same reason.
func fusedReachEmbedderConfig(t *testing.T, unchecked string) (livecfg.Embeddings, livecfg.Backend) {
	t.Helper()

	backend, cerr := livecfg.Resolve()
	if cerr != nil {
		livegate.Unmet(t, fmt.Sprintf("no configured librarian backend (%v)", cerr), unchecked)
	}
	emb := backend.Classifier
	if emb.Model == "" {
		livegate.Unmet(t, fmt.Sprintf("%s configures no classifier embedding_model", backend.Source), unchecked)
	}
	if strings.TrimSpace(emb.BaseURL) == "" {
		livegate.Unmet(t, fmt.Sprintf(
			"%s configures no endpoint for the embedder, so provider %q would be called at ITS OWN "+
				"hosted endpoint; this gate calls local endpoints only, and issued no request",
			backend.Source, emb.Provider), unchecked)
	}
	if present, names := (livecfg.Backend{Provider: emb.Provider}).KeyPresent(); !present {
		livegate.Unmet(t, fmt.Sprintf(
			"no credential in the environment for provider %q (the SDK reads %s; Shoka never handles "+
				"a key, so the environment IS the key's configuration)",
			emb.Provider, strings.Join(names, " or ")), unchecked)
	}

	ctx := context.Background()
	loaded, known, perr := livecfg.Resident(ctx, emb.BaseURL, emb.Model)
	if perr != nil {
		livegate.Unmet(t, fmt.Sprintf(
			"residency at %s could not be read: %v — so whether a run would LOAD the deployment's "+
				"embedder is unknown, and a gate must not find that out by loading one",
			livecfg.Origin(emb.BaseURL), perr), unchecked)
	}
	if known && !loaded {
		livegate.Unmet(t, fmt.Sprintf(
			"the configured embedder %q is not resident at %s (it holds %v); a gate must not be the "+
				"thing that loads a model — a run of it must not evict what the deployment is serving",
			emb.Model, livecfg.Origin(emb.BaseURL), livecfg.ResidentNames(ctx, emb.BaseURL)), unchecked)
	}
	return emb, backend
}
