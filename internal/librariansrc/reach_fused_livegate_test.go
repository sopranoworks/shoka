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
// # Where it gets the endpoint and the model — CORRECTED 2026-08-27
//
// As first written this gate read `livecfg.Resolve()`, and the paragraph here said it had
// never been run because the endpoint and the embedding model existed only in the
// deployment's config file, which `manifest/never.md` forbids reading
// (`reports/2026-08-27-reach-with-the-real-embedder.md` §1, and
// `reports/2026-08-27-the-fused-reach-table.md` for the search that found no replacement).
// That was true of the tree and is no longer: the test configuration those reports said was
// missing now exists at `testdata/embedder.yaml`, its values recovered from `34e5c42^`, and
// `fusedReachEmbedderConfig` reads it. **`SHOKA_CONFIG` is not consulted by this gate.**
//
// Its FIRST RUN is the experiment `10bfb23` §3.4 named and could not perform. If the
// fifty-four crossings the hash produced were the hash's geometry, this is green. If any
// of them survives a real embedder, that row is a finding about the FIXTURE — the case's
// corpus or its question — and the failure names the element and both ranks. It is not
// fixed by narrowing the element: an element nothing serves is not made less inert by
// being worded more precisely.
//
// # How to run it
//
//	go test ./internal/librariansrc/ -run TestLibrarianGate_SubjectReachOnTheFusedRoute -v
//
// The credential is the one thing the configuration does not hold and must not: the SDK
// reads it from the environment, and a local endpoint ignores its value.
//
// The benchmark dataset cache has to be under the same `TMPDIR` this runs with — `/tmp`
// unless something names another. It is filled by `scripts/dev/fetch-bench-datasets.sh`;
// this gate only ever reads it, and never fetches. Expect to fill it more than once: the
// cache is disposable derived data and the system reaps it when it reaps it, which is
// harmless precisely because of what happens next. Without it the four downloaded-tier
// cases cannot run, and that is a FAILURE naming the datasets it wanted and the directory
// it looked in — not a note in a green log. The hermetic cases run either way, and an
// operator who declares `SHOKA_GATE_ALLOW_SKIP=1` gets a skip that says what went unchecked.

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/livegate"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/vector"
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

	bcfg, source := fusedReachEmbedderConfig(t, unchecked)

	ctx := context.Background()

	// What the endpoint holds BEFORE anything is embedded.
	//
	// The ladder above already refuses to run when the model this gate needs is not
	// resident, so this is not the safety mechanism — it is the EVIDENCE. A gate whose
	// stated premise is "a run of it must not evict what the deployment is serving" should
	// be able to show that it did not, and until 2026-08-27 it could not: the claim rested
	// on the argument that an embedding call loads nothing, which is an argument and not a
	// measurement. The set is compared again at the end.
	residentBefore := livecfg.ResidentNames(ctx, bcfg.BaseURL)
	sort.Strings(residentBefore)
	t.Logf("RESIDENT BEFORE (%s): %v", livecfg.Origin(bcfg.BaseURL), residentBefore)

	// The after-reading is a CLEANUP and not a line at the end of the test, because the run
	// that most needs it is the run that failed. A gate that dies at its probe has still
	// issued whatever it issued, and "did this evict what the deployment was serving" is a
	// question about the attempt, not about the verdict. Registered here, immediately after
	// the before-reading, it runs on every exit path including t.Fatalf.
	t.Cleanup(func() {
		residentAfter := livecfg.ResidentNames(context.Background(), bcfg.BaseURL)
		sort.Strings(residentAfter)
		t.Logf("RESIDENT AFTER  (%s): %v", livecfg.Origin(bcfg.BaseURL), residentAfter)
		if !reflect.DeepEqual(residentBefore, residentAfter) {
			t.Errorf("the set of models resident at %s is not what it was before this gate ran "+
				"(before %v, after %v). Either this gate loaded one — which it must never do, "+
				"because a load evicts what the deployment is serving — or something else on the "+
				"machine changed it while the sweep was running. Both readings are reportable and "+
				"neither is ignorable, so this fails rather than choosing between them.",
				livecfg.Origin(bcfg.BaseURL), residentBefore, residentAfter)
		}
	})

	// Past this line every precondition held. What follows is the subject, and the subject
	// failing is a FAILING GATE — not a run that could not happen. This is the same
	// distinction TestSearch_SemanticMatch_Integration draws two files over.
	built, err := llm.NewEmbedder(llm.LLMConfig{Provider: bcfg.Provider, BaseURL: bcfg.BaseURL, Model: bcfg.EmbedModel})
	if err != nil {
		t.Fatalf("LIVE GATE FAIL: the embedder %s names (provider=%q model=%q) could not "+
			"be constructed: %v", source, bcfg.Provider, bcfg.EmbedModel, err)
	}
	// The CEILING, and it is not optional — leaving it out is what this gate did on its
	// FIRST RUN, 2026-08-27. The one-word probe below sat on an ESTABLISHED socket to the
	// endpoint for ten minutes with nothing to say, twice, and was killed both times. A
	// reader of that log cannot tell a busy backend from a wedged one from a gate that is
	// working, and none of the three is reportable.
	//
	// Setting `llm.LLMConfig.RequestTimeout` does NOT fix it, which is the finding underneath
	// this one: `llm.newOpenAIEmbedder` (pkg/librarian/llm/openai.go) builds its client from
	// the base URL alone and drops the ceiling, where `newOpenAIClient` twelve lines above
	// keeps it. So the embedding path has no per-request bound anywhere — in a gate or in the
	// server's own vector worker. That is beyond this directive and is named in
	// `reports/2026-08-27-the-test-configuration.md`, not fixed here.
	//
	// What bounds it here is the context, which the SDK does honour, applied per REQUEST and
	// not to the sweep: a whole-sweep deadline would cut the measurement off mid-table. It
	// wraps the raw embedder and the cache wraps IT, so only a miss — a request that is
	// actually issued — is on the clock.
	embedder := timedEmbedder{inner: built, per: livecfg.DefaultRequestTimeout}
	if _, probeErr := embedder.Embed(ctx, "probe"); probeErr != nil {
		t.Fatalf("LIVE GATE FAIL: the embedder %q at %s was reachable and resident and "+
			"then did not answer a one-word embedding within %s: %v",
			bcfg.EmbedModel, livecfg.Origin(bcfg.BaseURL), livecfg.DefaultRequestTimeout, probeErr)
	}

	// The cache is what keeps this to ONE pass over the corpora. Its identity is the cache
	// KEY's namespace and nothing else — it is not the store's derived ModelIdentity and does
	// not have to be: this cache is private to this run and holds one model's vectors, so
	// what it must distinguish is nothing. The weakness that leaves is the one veccache.go
	// names — weights replaced under the same tag mid-run would be served stale — and it is
	// bounded by the run, which is minutes against an endpoint this gate does not touch.
	cache := libbench.NewVectorCache()
	caching := libbench.NewCachingEmbedder(embedder, cache)
	caching.SetIdentity(fmt.Sprintf("%s:%s:%s:%s", source, bcfg.Provider, bcfg.BaseURL, bcfg.EmbedModel))

	// The CLIENT is a stand-in and the EMBEDDER is real, which is the whole shape of this
	// gate: retrieval is the path's, so it is measured against the real vectors; the answer
	// is a model's, so nothing here asks for one.
	in := libbench.StandIn{Client: &libbench.ServedReader{}, Embedder: caching}

	// The trial config IS the configuration's arm, with a name for the tables. Nothing is
	// added to it here: the chat model and the step budget are absent because this gate asks
	// no chat model, and a value carried through unused is a value that can drift unnoticed.
	cfg := bcfg
	cfg.Name = "fused-reach/" + bcfg.EmbedModel

	t.Logf("embedder: provider=%q model=%q at %s, from %s",
		bcfg.Provider, bcfg.EmbedModel, livecfg.Origin(bcfg.BaseURL), source)
	t.Logf("window: search limit %d, served places %d (librarian.AutoReadPlaces)",
		fusedReachLimit, librarian.AutoReadPlaces())

	held, lerr := libbench.LoadRegressions("libbench")
	require.NoError(t, lerr, "the regression file could not be read")

	start := time.Now()
	sweep := &fusedReachSweep{ctx: ctx, cfg: cfg, in: in}

	// wantedCache is the cases that needed the downloaded haystack and did not get it. It
	// is a list and not a boolean because the verdict at the end has to NAME them: "four
	// cases did not run" is a note, "mmlu-compound, mmlu-confusion, mmlu-multifact and
	// mmlu-recall did not run, over these datasets, in this directory" is a precondition
	// somebody can go and satisfy.
	var wantedCache []string
	cachedSet, what := libbench.DatasetCached()
	for _, name := range libbench.CaseNames() {
		c := libbench.Cases[name]
		downloaded := c.Tier() == libbench.TierMMLU
		if r, ok := c.(libbench.Retired); ok && r.Retired() != "" {
			sweep.heldOut = append(sweep.heldOut, name+" (retired: "+r.Retired()+")")
			continue
		}
		if downloaded && !cachedSet {
			wantedCache = append(wantedCache, name)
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

	// The dataset cache is a PRECONDITION, and one that did not hold is not a note.
	//
	// Until 2026-08-28 the four downloaded-tier cases went into NOT CHECKED HERE and the gate
	// went GREEN — so a machine whose cache had been reaped reported success over the
	// hermetic half while the twenty-seven mmlu crossings `67981ef` §5 ledgers stayed
	// unmeasured, and the only trace was a line in a passing log. That is the shape this
	// branch has spent three weeks removing: a skip the code arranged for itself, on a
	// precondition nobody declared. `manifest/never.md`: a test that could not run is not a
	// test that passed.
	//
	// It is deliberately the LAST thing the gate does, and not a rung of the ladder above.
	// The hermetic cases must run in every session and nothing here may make them depend on
	// a fetch — so they run first and their table is printed first, and only then does the
	// half that could not run become a verdict.
	//
	// The opt-out is the operator's, in the invocation, exactly as it is on every other rung:
	// under it this skips saying what it did not check, and this gate — like the rest of the
	// tree — never writes that variable for itself.
	if len(wantedCache) > 0 {
		livegate.Unmet(t, fmt.Sprintf(
			"the benchmark dataset cache — %s. The %d case(s) that need it did not run: %s. "+
				"The cache is filled deliberately, by scripts/dev/fetch-bench-datasets.sh "+
				"(go run ./cmd/bench-datasets), which writes %s; this gate only reads it, and "+
				"never fetches while it runs. Pass the same TMPDIR here afterwards",
			what, len(wantedCache), strings.Join(wantedCache, ", "),
			strings.Join(libbench.DatasetCacheDirs(), ", ")),
			"the FUSED-route reach of every subject element of the downloaded-tier cases over the "+
				"MMLU haystack, and so which of the twenty-seven mmlu crossings 67981ef §5 ledgers "+
				"survive a real embedder. The hermetic half above DID run, and its table stands")
	}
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
//
// Its FIRST rung changed on 2026-08-27. It used to be `livecfg.Resolve()`, which reads the
// file the SERVER is started with; that file is the live environment and `manifest/never.md`
// forbids reading it, so this gate had no configuration and could not run. It now reads the
// repository's own test configuration — `testconfig_test.go`, over `testdata/embedder.yaml`
// — and `livecfg` no longer supplies a value to this gate at all.
//
// What `livecfg` still supplies is the RESIDENCY probe and the credential's variable name.
// Neither reads a file: `Resident` and `ResidentNames` take the endpoint as an argument and
// ask it, and `KeyPresent` derives from the provider which variable the SDK reads. Copying
// either into a second implementation to avoid the import would be copying, which is its own
// prohibition.
func fusedReachEmbedderConfig(t *testing.T, unchecked string) (libbench.Config, string) {
	t.Helper()

	bcfg, source := testBackendConfig(t, unchecked)

	if bcfg.EmbedModel == "" {
		livegate.Unmet(t, fmt.Sprintf("%s names no embed_model", source), unchecked)
	}
	if strings.TrimSpace(bcfg.BaseURL) == "" {
		livegate.Unmet(t, fmt.Sprintf(
			"%s names no base_url for the embedder, so provider %q would be called at ITS OWN "+
				"hosted endpoint; this gate calls local endpoints only, and issued no request",
			source, bcfg.Provider), unchecked)
	}
	testBackendCredential(t, bcfg, source, unchecked)

	ctx := context.Background()
	loaded, known, perr := livecfg.Resident(ctx, bcfg.BaseURL, bcfg.EmbedModel)
	if perr != nil {
		livegate.Unmet(t, fmt.Sprintf(
			"residency at %s could not be read: %v — so whether a run would LOAD the embedder %s "+
				"names is unknown, and a gate must not find that out by loading one",
			livecfg.Origin(bcfg.BaseURL), perr, source), unchecked)
	}
	if known && !loaded {
		livegate.Unmet(t, fmt.Sprintf(
			"the embedder %q that %s names is not resident at %s (it holds %v); a gate must not be "+
				"the thing that loads a model — a run of it must not evict what the deployment is "+
				"serving",
			bcfg.EmbedModel, source, livecfg.Origin(bcfg.BaseURL),
			livecfg.ResidentNames(ctx, bcfg.BaseURL)), unchecked)
	}
	return bcfg, source
}

// timedEmbedder puts `livecfg.DefaultRequestTimeout` — the ceiling the SERVER resolves for a
// deployment that names none — on each embedding REQUEST.
//
// It is not a number typed in here and not one measured from anything: it is the same
// declaration `89756a5` gave the chat client, applied one level down, for the reason that
// commit gives — a gate that runs unbounded because nobody named a bound is the same defect
// one level down, and a round-trip the server would have cut off is not one this gate should
// wait on either.
//
// It implements EmbedBatch as well as Embed, because `libbench.CachingEmbedder` type-asserts
// for `llm.BatchEmbedder` and a decorator that dropped the batch route would silently turn
// one request per corpus into one per chunk. A batch IS one request, so it gets one ceiling.
type timedEmbedder struct {
	inner llm.Embedder
	per   time.Duration
}

func (e timedEmbedder) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	ctx, cancel := context.WithTimeout(ctx, e.per)
	defer cancel()
	return e.inner.Embed(ctx, text)
}

func (e timedEmbedder) EmbedBatch(ctx context.Context, texts []string) ([]*vector.EvaluationVector, error) {
	batcher, ok := e.inner.(llm.BatchEmbedder)
	if !ok {
		return nil, fmt.Errorf("the embedder does not batch")
	}
	ctx, cancel := context.WithTimeout(ctx, e.per)
	defer cancel()
	return batcher.EmbedBatch(ctx, texts)
}
