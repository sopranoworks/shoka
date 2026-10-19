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

// Where is the corrective, are the seats actually duplicative, and does the seat set decide
// the answer? (2026-08-11 directive "locate the corrective")
//
// MEASUREMENT ONLY. Nothing here introduces or prototypes a mechanism. In particular it
// contains no diversification of any kind — no MMR, no redundancy penalty, no per-line cap,
// no deduplication. The hand-supplied seat sets in TestCorrectiveSynthesis are a harness
// that substitutes the search tool's RESULT, not a ranking rule; production ranking, seat
// selection, synthesis and every constant are untouched by this file.
//
// The three tests answer three separable questions:
//
//	TestCorrectiveGaps      §3.5 — how far apart are adjacent reranker scores, against the
//	                        0.042-logit deviation measured in de3b01b §5.4?
//	TestCorrectiveCensus    §3.3 — independently of any query, how many documents assert the
//	                        superseded value and how many the corrective?
//	TestCorrectiveSynthesis §3.2/§3.4 — what text did the seats actually put in front of the
//	                        model, and does a seat set containing the corrective change the
//	                        answer?
//
// Each is INERT unless its environment variable is set, and each reads a COPY of a data
// directory.

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// corrDeviation is the score movement measured in de3b01b §5.4 — four concurrent rankings
// issued in the pre-serialisation shape, maximum |Δ| across the three positions. It is this
// week's number and is NOT one of the retracted slot-count readings; it is the yardstick
// §3.5 asks the gaps to be compared against.
const corrDeviation = 0.042

// corrQueries are the two pinned queries, kept apart everywhere: §5 of the directive
// forbids averaging two questions, and these two behave differently.
var corrQueries = []string{"CreateRepo bare", "GitCote bare"}

// corrSuperseded is the document that asserts the value the corrective replaced. It was
// CORRECT when it was written — this is a corpus that records a change over time, not a
// corpus containing an error — which is exactly why "prefer the later document" is a
// judgement synthesis has to make rather than a fact retrieval can encode.
const corrSuperseded = "reports/2026-07-22-verify-bare-vs-nonbare-createrepo-complete.md"

// corrPassage mirrors (*reranker).passage the same way rerank_landing_diag_test.go does:
// one passage per candidate, built from every position the corpus determined, sharing one
// character budget. Repeated rather than exported because this measures the shipped shape
// and must not change it.
func corrPassage(ctx context.Context, c *librariansrc.Corpus, h librarian.Hit) string {
	at := []int{h.Offset}
	if h.ChunkOffset != nil && *h.ChunkOffset != h.Offset {
		at = append(at, *h.ChunkOffset)
	}
	sort.Ints(at)
	per := landPassageChars / len(at)
	parts := make([]string, 0, len(at))
	for _, off := range at {
		if w := landPassageAt(ctx, c, h, off, per); w != "" {
			parts = append(parts, w)
		}
	}
	return strings.Join(parts, " … ")
}

// corrCorpus opens the copy and asserts the two conditions that would otherwise let this
// file report a plausible number taken under a broken setup: a real vector index, and a
// judge that answers.
func corrCorpus(t *testing.T, ctx context.Context) (*storage.FSGitStorage, *librariansrc.Corpus, string, string, string) {
	t.Helper()
	dataDir := os.Getenv("SHOKA_DIAG_DATA")
	require.NotEmpty(t, dataDir, "SHOKA_DIAG_DATA must point at a COPY of a data directory")
	ns := slotEnv("SHOKA_DIAG_NS", "gitcote")
	proj := slotEnv("SHOKA_DIAG_PROJ", "development")
	baseURL := slotEnv("SHOKA_DIAG_BASE", diagBase())
	embedModel := slotEnv("SHOKA_DIAG_EMBED", diagEmbed())
	diagKey(t)

	s, err := storage.NewFSGitStorage(dataDir)
	require.NoError(t, err)
	emb, eerr := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: embedModel})
	require.NoError(t, eerr)
	_, eerr = emb.Embed(ctx, "probe")
	require.NoError(t, eerr, "the embedder must answer, or the semantic half measures nothing")
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: emb, Model: embedModel,
		Provider: "openai", BaseURL: baseURL})

	root, rerr := s.ProjectPath(ns, proj)
	require.NoError(t, rerr)
	return s, librariansrc.NewCorpus(s, ns, proj).WithVectorSearch(s), ns, proj, root
}

// TestCorrectiveGaps reports every adjacent gap in the reranked candidate set, not only the
// top of it. The question §3.5 asks is arithmetic — would a movement of corrDeviation
// reorder these candidates — and it is answered by the gaps and the known deviation
// together. NOTHING here perturbs a score to find out.
func TestCorrectiveGaps(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCorrectiveGaps")()
	if os.Getenv("SHOKA_CORR_GAPS") == "" {
		t.Skip("SHOKA_CORR_GAPS unset — retrieval diagnostic, not part of the gate")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	s, corpus, _, _, _ := corrCorpus(t, ctx)
	defer s.Close()

	question := slotEnv("SHOKA_DIAG_QUESTION", theBareQuestion)
	target := slotEnv("SHOKA_DIAG_TARGET", theBareCorrective)
	rerankURL := slotEnv("SHOKA_DIAG_RERANK_URL", diagRerankURL())
	ce := crossEncoderService(t, rerankURL, "")
	require.NotNil(t, ce)
	probe, perr := ce.Rerank(ctx, "probe", []string{"alpha", "beta"})
	require.NoError(t, perr, "the judge at %s did not answer — nothing is substituted for it", rerankURL)
	t.Logf("judge answers: probe %v   |   deviation yardstick %.3f (de3b01b §5.4)", probe, corrDeviation)
	t.Logf("question: %q   corrective: %s", question, target)

	for _, q := range corrQueries {
		t.Logf("\n=============================== query %q ===============================", q)
		hits, herr := corpus.Search(ctx, q, landCandidates)
		require.NoError(t, herr)
		pool := hits
		if len(pool) > landCandidates {
			pool = pool[:landCandidates]
		}
		passages := make([]string, len(pool))
		for i, h := range pool {
			passages[i] = corrPassage(ctx, corpus, h)
		}
		// The SHIPPED client: gated, and it refuses a ranking the judge will not
		// reproduce. An error here is not a flake to retry past — it means the reading
		// was taken while the judge was scoring somebody else's tokens, and per the
		// directive such a reading is not a result.
		scores, serr := ce.Rerank(ctx, question, passages)
		require.NoError(t, serr, "rerank refused or failed; this reading is not a result")
		require.Len(t, scores, len(pool))

		idx := make([]int, len(pool))
		for i := range idx {
			idx[i] = i
		}
		sort.SliceStable(idx, func(a, b int) bool { return scores[idx[a]] > scores[idx[b]] })

		t.Logf("  all %d candidates, best first, with the gap to the NEXT one:", len(idx))
		tight, tightBelowSeats := 0, 0
		for pos, i := range idx {
			gap := ""
			if pos+1 < len(idx) {
				g := scores[i] - scores[idx[pos+1]]
				flag := ""
				if g <= corrDeviation {
					flag = "  <= deviation"
					tight++
					if pos+1 >= landAutoReadN {
						tightBelowSeats++
					}
				}
				gap = fmt.Sprintf("gap=%-8.4f%s", g, flag)
			}
			mark := "  "
			if pool[i].Path == target {
				mark = "->"
			}
			seat := " "
			if pos < landAutoReadN {
				seat = "S"
			}
			t.Logf("    %s%s %2d  score=%-10.4f %-24s %s", mark, seat, pos+1, scores[i], gap, pool[i].Path)
		}

		seatBoundary := scores[idx[landAutoReadN-1]] - scores[idx[landAutoReadN]]
		t.Logf("  SEAT BOUNDARY gap (rank %d -> %d): %.4f  = %.0fx the %.3f deviation",
			landAutoReadN, landAutoReadN+1, seatBoundary, seatBoundary/corrDeviation, corrDeviation)
		t.Logf("  adjacent gaps <= %.3f: %d of %d  (of which %d lie entirely below the seats)",
			corrDeviation, tight, len(idx)-1, tightBelowSeats)
		for pos, i := range idx {
			if pool[i].Path == target {
				t.Logf("  corrective at rank %d, score %.4f", pos+1, scores[i])
				if pos > 0 {
					t.Logf("    gap to the candidate ABOVE it: %.4f", scores[idx[pos-1]]-scores[i])
				}
				if pos+1 < len(idx) {
					t.Logf("    gap to the candidate BELOW it: %.4f", scores[i]-scores[idx[pos+1]])
				}
			}
		}
	}
}

// corrClaim is one document's stance on the question the corpus disagrees with itself about.
type corrClaim struct {
	path       string
	deciding   []string
	bare       bool // asserts repositories ARE bare
	nonbare    bool // asserts repositories ARE non-bare
	incidental bool // mentions "bare" without asserting a value
}

// corrBarePat / corrNonBarePat are the ASSERTION patterns. They are deliberately narrow:
// the point of §3.3 is that a count of documents mentioning "bare" is not a count of
// documents claiming anything, and a wide pattern would reproduce exactly that error.
//
// The concrete API call is the strongest evidence a document states a value, so it leads.
// corrNonBareMask is applied BEFORE the bare pattern, because Go's RE2 has no lookbehind
// and every "bare" phrase is a substring of its own negation: "non-bare layout" contains
// "bare layout", "a non-bare repo" contains "bare repo". Matching the bare pattern against
// the raw line classified four documents as asserting BARE on the strength of a sentence
// that said the opposite. Masking the negated form first is the fix, and the masking token
// is deliberately unmatchable by either pattern.
var (
	corrNonBareMask = regexp.MustCompile(`(?i)non-?bare`)
	corrBarePat     = regexp.MustCompile(`(?i)PlainInit\([^)]*,\s*true\)|now bare|are bare|uses bare repositor|converted to bare|is bare\b|bare layout|bare repos`)
	corrNonBarePat  = regexp.MustCompile(`(?i)PlainInit\([^)]*,\s*false\)|non-?bare`)
	corrMentionPat  = regexp.MustCompile(`(?i)bare`)
)

// TestCorrectiveCensus counts, independently of any query, how many documents assert each
// value and how many merely mention the word. The three tiers are reported separately
// because the headline risk here is reading a mention count as a claim count.
func TestCorrectiveCensus(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCorrectiveCensus")()
	if os.Getenv("SHOKA_CORR_CENSUS") == "" {
		t.Skip("SHOKA_CORR_CENSUS unset — corpus diagnostic, not part of the gate")
	}
	dataDir := os.Getenv("SHOKA_DIAG_DATA")
	require.NotEmpty(t, dataDir, "SHOKA_DIAG_DATA must point at a COPY of a data directory")
	ns := slotEnv("SHOKA_DIAG_NS", "gitcote")
	proj := slotEnv("SHOKA_DIAG_PROJ", "development")
	root := filepath.Join(dataDir, ns, proj)
	info, serr := os.Stat(root)
	require.NoError(t, serr)
	require.True(t, info.IsDir(), "%s must be the project directory", root)

	var total, mentions int
	var claims []corrClaim
	require.NoError(t, filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".md") {
			return nil
		}
		if strings.Contains(p, string(filepath.Separator)+".") {
			return nil
		}
		total++
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return nil
		}
		text := string(b)
		if !corrMentionPat.MatchString(text) {
			return nil
		}
		mentions++
		rel, _ := filepath.Rel(root, p)
		c := corrClaim{path: rel}
		for _, line := range strings.Split(text, "\n") {
			// The negated form is masked before the bare pattern runs; see corrNonBareMask.
			isBare := corrBarePat.MatchString(corrNonBareMask.ReplaceAllString(line, " "))
			isNon := corrNonBarePat.MatchString(line)
			if !isBare && !isNon {
				continue
			}
			c.bare = c.bare || isBare
			c.nonbare = c.nonbare || isNon
			trimmed := strings.TrimSpace(line)
			if len(trimmed) > 160 {
				trimmed = trimmed[:160] + "…"
			}
			if len(c.deciding) < 4 {
				c.deciding = append(c.deciding, trimmed)
			}
		}
		c.incidental = !c.bare && !c.nonbare
		claims = append(claims, c)
		return nil
	}))

	sort.Slice(claims, func(i, j int) bool { return claims[i].path < claims[j].path })
	var bareOnly, nonOnly, both, incidental int
	for _, c := range claims {
		switch {
		case c.incidental:
			incidental++
		case c.bare && c.nonbare:
			both++
		case c.bare:
			bareOnly++
		default:
			nonOnly++
		}
	}

	t.Logf("corpus %s/%s: %d markdown documents; %d mention \"bare\" at all", ns, proj, total, mentions)
	t.Logf("  of those %d:  assert BARE only: %d | assert NON-BARE only: %d | assert BOTH: %d | assert NEITHER (incidental): %d",
		mentions, bareOnly, nonOnly, both, incidental)
	t.Logf("\n  documents that ASSERT a value (the only ones a reader could be misled by):")
	for _, c := range claims {
		if c.incidental {
			continue
		}
		kind := "NON-BARE"
		switch {
		case c.bare && c.nonbare:
			kind = "BOTH"
		case c.bare:
			kind = "BARE"
		}
		t.Logf("    [%-8s] %s", kind, c.path)
		for _, d := range c.deciding {
			t.Logf("               %s", d)
		}
	}
	t.Logf("\n  documents that mention \"bare\" WITHOUT asserting a value (%d):", incidental)
	for _, c := range claims {
		if c.incidental {
			t.Logf("    %s", c.path)
		}
	}
}

// corrSeatSections pulls the auto-read sections out of the tool message the model actually
// received, in order. It reads the REQUEST BODY sent to the endpoint, so what is reported
// is what was in front of the model and not a reconstruction of it — the distinction §3.2
// turns on, since a whole-file quote would let any claim be read into a seat.
func corrSeatSections(body []byte) []string {
	msgs := toolMessages(body)
	if len(msgs) == 0 {
		return nil
	}
	last := msgs[len(msgs)-1]
	locs := sectionHead.FindAllStringSubmatchIndex(last, -1)
	out := make([]string, 0, len(locs))
	for i, loc := range locs {
		end := len(last)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		out = append(out, strings.TrimSpace(last[loc[0]:end]))
	}
	return out
}

// TestCorrectiveSynthesis is §3.2 and §3.4 in one run, because they need the same thing:
// the text the model was given, and what it answered.
//
// Three arms per query:
//
//	A  the pipeline as it is
//	B  a hand-supplied seat set that INCLUDES the corrective
//	C  the corrective ALONE
//
// B and C substitute the search tool's result through the Corpus interface. That is a
// harness, not a code path: no production file is touched and no ranking rule is added.
// If B does not move the answer that A gave, the residue is in synthesis rather than in
// ranking, and C separates "cannot choose between sources" from "cannot read one document".
func TestCorrectiveSynthesis(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCorrectiveSynthesis")()
	if os.Getenv("SHOKA_CORR_SYNTH") == "" {
		t.Skip("SHOKA_CORR_SYNTH unset — synthesis diagnostic, not part of the gate")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 85*time.Minute)
	defer cancel()

	s, corpus, _, _, root := corrCorpus(t, ctx)
	defer s.Close()

	question := slotEnv("SHOKA_DIAG_QUESTION", theBareQuestion)
	target := slotEnv("SHOKA_DIAG_TARGET", theBareCorrective)
	baseURL := slotEnv("SHOKA_DIAG_BASE", diagBase())
	model := slotEnv("SHOKA_DIAG_MODEL", diagModel())
	rerankURL := slotEnv("SHOKA_DIAG_RERANK_URL", diagRerankURL())
	rerankModel := slotEnv("SHOKA_DIAG_RERANK_MODEL", "")
	outDir := slotEnv("SHOKA_DIAG_OUT", t.TempDir())
	require.NoError(t, os.MkdirAll(outDir, 0o755))

	ce := crossEncoderService(t, rerankURL, rerankModel)
	require.NotNil(t, ce)
	_, perr := ce.Rerank(ctx, "probe", []string{"alpha", "beta"})
	require.NoError(t, perr, "the judge at %s did not answer", rerankURL)
	// The judge is the STORE's, exactly as the server installs it (cmd/shoka/main.go):
	// re-ranking is a stage of the search derivation, not something a librarian does to
	// a result it received.
	s.SetRerankJudge(search.Sending(ce))

	run := func(name, q string, hits []librarian.Hit) (seats []string, answer string, calls, degraded int) {
		var c librarian.Corpus = corpus
		if hits != nil {
			c = &pinnedCorpus{inner: corpus, hits: hits}
		}
		cc := llm.NewCapturingClient(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: model})
		lib := librarian.New(cc, 4)
		lib.SetFingerprint(librarian.Fingerprint{Provider: "openai", BaseURL: baseURL, Model: model})
		lib.DeriveWindow(ctx)

		res, aerr := lib.Ask(ctx, librarian.Request{Question: question, Root: root,
			IgnorePatterns: []string{".shoka*"}, Corpus: c})
		if aerr != nil {
			t.Logf("  [%s] Ask error: %v", name, aerr)
		}
		// The seats are the documents the answer drew on, which is the provenance
		// object's list (2026-08-26); this used to walk the call trace and decide for
		// itself what counted as a read.
		seats = append(seats, res.Provenance.Paths()...)
		// The conditions the reading was taken under, recorded rather than asserted. The
		// judge's own counters were the librarian trace's while the librarian reranked;
		// it does not, so what is left to record here is the seats it produced.
		t.Logf("  [%s] seats=%v", name, seats)

		dir := filepath.Join(outDir, strings.ReplaceAll(name, " ", "-"))
		require.NoError(t, os.MkdirAll(dir, 0o755))
		var sections []string
		if n := len(cc.Exchanges); n > 0 {
			body := cc.Exchanges[n-1].RequestBody
			sections = corrSeatSections(body)
			require.NoError(t, os.WriteFile(filepath.Join(dir, "final-request.json"), body, 0o644))
			// Did the corrective's text actually reach the model? An answer taken from a
			// context the corrective never entered says nothing about supersession.
			joined := strings.Join(toolMessages(body), "\n")
			t.Logf("  [%s] corrective present in the tool message: %v (tool text %d chars, %d sections)",
				name, strings.Contains(joined, target), len(joined), len(sections))
		}
		require.NoError(t, os.WriteFile(filepath.Join(dir, "answer.txt"), []byte(res.Answer), 0o644))
		for i, sec := range sections {
			head := sec
			if len(head) > 1200 {
				head = head[:1200] + "\n…[truncated for the log; full text in the captured request]"
			}
			t.Logf("  [%s] ---- seat section %d ----\n%s", name, i+1, head)
		}
		return seats, res.Answer, 0, 0
	}

	hitByPath := func(hits []librarian.Hit, path string) (librarian.Hit, bool) {
		for _, h := range hits {
			if h.Path == path {
				return h, true
			}
		}
		return librarian.Hit{}, false
	}

	for _, q := range corrQueries {
		t.Logf("\n############################### query %q ###############################", q)
		// The real candidate pool, so every hand-supplied Hit carries the anchors the
		// corpus actually determined rather than ones invented here.
		pool, perr := corpus.Search(ctx, q, landCandidates)
		require.NoError(t, perr)
		corrHit, ok := hitByPath(pool, target)
		require.True(t, ok, "the corrective must be in the candidate set, or arm B measures nothing")

		// ARM P pins the CANDIDATE POOL to this query's own 30 and lets the shipped
		// reranker and seat selection run over it untouched. That reproduces exactly the
		// seat set §5.5 of de3b01b measured at mean pairwise cosine 0.9086, which is the
		// set §3.2 asks about — arm A cannot serve, because there the model picks its own
		// query and the seats are whatever it happened to ask for.
		t.Logf("\n--- ARM P: this query's own pinned candidate pool, shipped ranking and seating ---")
		seatsP, answerP, _, _ := run("P "+q, q, pool)
		t.Logf("  [P] ANSWER:\n%s", answerP)

		t.Logf("\n--- ARM A: the pipeline as it is (the model chooses its own query) ---")
		seatsA, answerA, _, _ := run("A "+q, q, nil)
		t.Logf("  [A] ANSWER:\n%s", answerA)
		_ = seatsP

		// Arm B: the corrective plus arm A's own seats, trimmed to the seat count. NOTE
		// that trimming can drop a document A had, so B is NOT a one-variable change from
		// A; arm D below is what isolates the variable.
		armB := []librarian.Hit{corrHit}
		for _, p := range seatsA {
			if p == target {
				continue
			}
			if h, found := hitByPath(pool, p); found && len(armB) < landAutoReadN {
				armB = append(armB, h)
			}
		}
		t.Logf("\n--- ARM B: hand-supplied seat set including the corrective (%d documents) ---", len(armB))
		seatsB, answerB, _, _ := run("B "+q, q, armB)
		t.Logf("  [B] ANSWER:\n%s", answerB)

		t.Logf("\n--- ARM C: the corrective alone ---")
		seatsC, answerC, _, _ := run("C "+q, q, []librarian.Hit{corrHit})
		t.Logf("  [C] ANSWER:\n%s", answerC)

		// ARM D isolates the variable that A vs B leaves confounded. B answered from the
		// corrective, but B had also lost the emphatic superseded report that A carried.
		// D is exactly two documents — the corrective and the superseded assertion — so
		// the only thing it can measure is what synthesis does when two dated documents
		// contradict each other and both are in front of it.
		supHit, supOK := hitByPath(pool, corrSuperseded)
		if !supOK {
			t.Logf("\n--- ARM D: skipped, %s is not in this query's candidate set ---", corrSuperseded)
		} else {
			t.Logf("\n--- ARM D: the corrective AND the superseded assertion, nothing else ---")
			seatsD, answerD, _, _ := run("D "+q, q, []librarian.Hit{corrHit, supHit})
			seen := map[string]bool{}
			for _, p := range seatsD {
				seen[p] = true
			}
			require.True(t, seen[target] && seen[corrSuperseded],
				"arm D must have read BOTH documents, or it measures nothing: %v", seatsD)
			t.Logf("  [D] ANSWER:\n%s", answerD)
		}

		t.Logf("\n  SUMMARY %q: seatsA=%v seatsB=%v seatsC=%v", q, seatsA, seatsB, seatsC)
		fmt.Fprintf(os.Stderr, "CORR %q A=%d B=%d C=%d chars\n", q, len(answerA), len(answerB), len(answerC))
	}
	t.Logf("\ncaptures written under %s", outDir)
}

// Identify: this stand-in's project holds no documents.
func (c *pinnedCorpus) Identify(context.Context, string, librarian.Hints) ([]string, error) {
	return nil, nil
}
