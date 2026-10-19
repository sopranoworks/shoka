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

// Do the recorded fabrications still reach a caller? (2026-08-07)
//
// TestCitationLiveDiag asks a configurable question against a COPY of a corpus and prints
// every path the answer cites with the verdict the citation check reached, so
// "no non-existent path reaches the caller" is an observation rather than a claim.
//
// TestLiteralCheckFalsePositiveDiag needs no model at all. It measures the idea the
// citation check deliberately does NOT implement — flagging a quoted literal that does not
// appear verbatim in an admitted document — against answers already established as
// CORRECT, and reports how many of them it would wrongly condemn.
//
//	SHOKA_CITEDIAG=1 SHOKA_DIAG_DATA=/path/to/copy SHOKA_DIAG_NS=shoka \
//	  SHOKA_DIAG_PROJ=maintenance SHOKA_DIAG_QUESTION='…' \
//	  go test ./internal/librariansrc/ -run TestCitationLiveDiag -v -count=1 -timeout 40m

import (
	"context"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// requireBackend fails LOUDLY, naming what was configured, rather than skipping. A
// diagnostic that silently does nothing when the backend moved is worse than one that
// stops: it reports success for a measurement it never made.
func requireBackend(t *testing.T, baseURL, model string) {
	t.Helper()
	u, err := url.Parse(baseURL)
	require.NoError(t, err, "SHOKA_DIAG_BASE is not a URL: %q", baseURL)
	host := u.Host
	if host == "" {
		host = baseURL
	}
	if u.Port() == "" && u.Scheme != "" {
		if u.Scheme == "https" {
			host += ":443"
		} else {
			host += ":80"
		}
	}
	c, derr := net.DialTimeout("tcp", host, 3*time.Second)
	require.NoError(t, derr,
		"configured backend is unreachable: base_url=%q model=%q — set SHOKA_DIAG_BASE / "+
			"SHOKA_DIAG_MODEL to something that answers", baseURL, model)
	_ = c.Close()
}

func TestCitationLiveDiag(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitationLiveDiag")()
	if os.Getenv("SHOKA_CITEDIAG") == "" {
		t.Skip("SHOKA_CITEDIAG unset — citation diagnostic, not part of the gate")
	}
	dataDir := os.Getenv("SHOKA_DIAG_DATA")
	require.NotEmpty(t, dataDir, "SHOKA_DIAG_DATA must point at a COPY of a data directory")

	ns := slotEnv("SHOKA_DIAG_NS", "shoka")
	proj := slotEnv("SHOKA_DIAG_PROJ", "maintenance")
	baseURL := slotEnv("SHOKA_DIAG_BASE", diagBase())
	model := slotEnv("SHOKA_DIAG_MODEL", diagModel())
	embedModel := slotEnv("SHOKA_DIAG_EMBED", diagEmbed())
	question := slotEnv("SHOKA_DIAG_QUESTION",
		"When the verbatim HTTP debug output is turned on, are secrets like tokens "+
			"hidden before they are written to the log?")
	runs := 1
	if v := os.Getenv("SHOKA_DIAG_RUNS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			runs = n
		}
	}
	requireBackend(t, baseURL, model)
	diagKey(t)

	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Minute)
	defer cancel()

	s, err := storage.NewFSGitStorage(dataDir)
	require.NoError(t, err)
	defer s.Close()

	emb, err := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: embedModel})
	require.NoError(t, err)
	_, err = emb.Embed(ctx, "probe")
	require.NoError(t, err, "configured embedding model %q did not answer at %q", embedModel, baseURL)
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: emb, Model: embedModel,
		Provider: "openai", BaseURL: baseURL})

	client, err := llm.NewClient(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: model})
	require.NoError(t, err)

	for n := 1; n <= runs; n++ {
		corpus := librariansrc.NewCorpus(s, ns, proj).WithVectorSearch(s)
		lib := librarian.New(client, 8)
		lib.SetFingerprint(librarian.Fingerprint{Provider: "openai", BaseURL: baseURL, Model: model})
		if v := os.Getenv("SHOKA_DIAG_CTX"); v != "" {
			if tok, cerr := strconv.Atoi(v); cerr == nil && tok > 0 {
				lib.SetContextWindow(tok, model)
			}
		} else {
			lib.DeriveWindow(ctx)
		}

		res, aerr := lib.Ask(ctx, librarian.Request{Question: question, Root: ".", Corpus: corpus})
		if aerr != nil {
			t.Logf("run %d: Ask error %v", n, aerr)
		}
		t.Logf("=== run %d (%s/%s) ===", n, ns, proj)
		t.Logf("  citations: %s", librarian.CitationSummary(res.Citations))
		absent := 0
		for _, c := range res.Citations {
			if c.Status == librarian.CitationAbsent {
				absent++
				// The caller-facing text must carry the mark; an absent path that
				// reached them unmarked is the failure this exists to stop.
				if !strings.Contains(res.Answer, c.Path+" [unverified") {
					t.Errorf("run %d: absent path %q reached the answer UNMARKED", n, c.Path)
				}
			}
		}
		t.Logf("  absent=%d (all marked in the answer text)", absent)
		t.Logf("  answer:\n%s", res.Answer)
	}
}

// quotedLiteral matches a backticked span or a fenced block's contents — the forms an
// answer uses when it presents something as taken from a document.
var quotedLiteral = regexp.MustCompile("(?s)```[a-zA-Z]*\\n(.*?)```|`([^`\\n]+)`")

// TestLiteralCheckFalsePositiveDiag measures the check this work deliberately does NOT
// ship: flagging a quoted literal that does not appear verbatim in the corpus.
//
// The answers below are recorded CORRECT answers — adjudicated against the documents in
// 2026-08-07's cold-start series. If the check condemns them, it cannot be shipped, and
// the number is the argument.
//
// Hermetic: it reads the corpus copy and nothing else, and needs no model.
func TestLiteralCheckFalsePositiveDiag(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLiteralCheckFalsePositiveDiag")()
	if os.Getenv("SHOKA_CITEDIAG") == "" {
		t.Skip("SHOKA_CITEDIAG unset — measurement, not part of the gate")
	}
	dataDir := os.Getenv("SHOKA_DIAG_DATA")
	require.NotEmpty(t, dataDir, "SHOKA_DIAG_DATA must point at a COPY of a data directory")
	ns := slotEnv("SHOKA_LIT_NS", "rohrpost")
	proj := slotEnv("SHOKA_LIT_PROJ", "rohrpost-dev")

	s, err := storage.NewFSGitStorage(dataDir)
	require.NoError(t, err)
	defer s.Close()

	// The documents the correct answers were built from.
	var corpusText strings.Builder
	for _, p := range []string{
		"reports/2026-07-22-unify-order-id-minting-complete.md",
		"directives/2026-07-22-unify-order-id-minting.md",
		"reports/2026-07-22-investigate-m1-order-id-minting-complete.md",
	} {
		body, rerr := s.ReadFile(ns, proj, p)
		require.NoError(t, rerr, "corpus copy is missing %s", p)
		corpusText.WriteString(body)
		corpusText.WriteString("\n")
	}
	haystack := corpusText.String()

	// Verbatim from the 2026-08-07 cold-start series, both adjudicated CORRECT.
	answers := map[string]string{
		"cold7-dominant": "Rohrpost IDs are strings of the form\n```\n" +
			"ORD-<YYYYMMDD>-<HHMMSS>-<seq>\n```\nwhere `YYYYMMDD-HHMMSS` is the UTC " +
			"timestamp of creation (e.g., `20260722-153004`); `<seq>` is a numeric suffix " +
			"produced by an atomic counter. Example: `ORD-20260722-153004-550231`. " +
			"The new unified minter (`internal/orderid.New`) generates the suffix with an " +
			"atomic counter seeded from the microsecond within the second of process start.",
		"cold6-dominant": "The current implementation uses the `internal/orderid.New` " +
			"function, which produces IDs of the form\n```\nORD-YYYYMMDD-HHMMSS-<suffix>\n```\n" +
			"`YYYYMMDD-HHMMSS` is the UTC timestamp of creation (e.g., `20260722-153004`). " +
			"The minter appends an incrementing suffix (`seq.Add(1)`).",
	}

	total, flagged := 0, 0
	for name, ans := range answers {
		t.Logf("=== %s ===", name)
		for _, m := range quotedLiteral.FindAllStringSubmatch(ans, -1) {
			lit := strings.TrimSpace(m[1])
			if lit == "" {
				lit = strings.TrimSpace(m[2])
			}
			if lit == "" {
				continue
			}
			total++
			if strings.Contains(haystack, lit) {
				t.Logf("  PRESENT  %q", lit)
				continue
			}
			flagged++
			t.Logf("  FLAGGED  %q  <-- a verbatim check would condemn this", lit)
		}
	}
	pct := 0.0
	if total > 0 {
		pct = 100 * float64(flagged) / float64(total)
	}
	t.Logf("\nliterals in KNOWN-CORRECT answers: %d; a verbatim-presence check flags %d (%.0f%%)",
		total, flagged, pct)
	t.Logf("This is why the shipped check verifies PATHS and not literals: a correct answer " +
		"renders a format in its own words, and the corpus writes it in the document's.")
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
