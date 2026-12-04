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

// How similar are the documents that fill the auto-read seats to EACH OTHER?
// (2026-08-10 directive "embedder stability and diversity", §2.3)
//
// Nothing in the ranking has a term for redundancy — cosine, BM25, RRF, the recency slot
// and the reranker each score a candidate against the query, the question or the clock,
// never against the candidates already selected (established by reading each stage; this
// probe puts numbers to the consequence). Two measurements:
//
//   A. The pinned `GitCote bare` set: the fused top of the live ranking for the query the
//      product actually issues, with the pairwise cosine between the top documents.
//      70e25af recorded four of five sources belonging to one superseded line.
//   B. The generated corpora's Superseded questions: the seats each ablation row actually
//      auto-read (from the abl4 recordings' read_paths), with pairwise cosines among the
//      seats and each seat's cosine to the corrective (answer) document.
//
// Cosines are computed over nomic embeddings of each document's text (truncated to a
// fixed 6000 bytes so every document is embedded under the same rule; nomic's context is
// 2048 tokens and silent tail truncation would otherwise differ per document).
//
// INERT unless SHOKA_REDUND is set. Needs ollama (embeddings only) and, for part A, a
// COPY of a data directory; part B needs SHOKA_REDUND_ABL pointing at an ablation
// recording directory (the <seed>-baseline.json files).
//
//	SHOKA_REDUND=1 SHOKA_DIAG_DATA=/path/to/copy SHOKA_DIAG_NS=gitcote \
//	  SHOKA_DIAG_PROJ=development SHOKA_REDUND_ABL=/path/to/abl4-p1 \
//	  go test ./internal/librariansrc/ -run TestSeatRedundancy -v -count=1 -timeout 20m

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

const redundEmbedBytes = 6000

func redundCos(a, b []float64) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += a[i] * b[i]
		na += a[i] * a[i]
		nb += b[i] * b[i]
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

func TestSeatRedundancy(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSeatRedundancy")()
	if os.Getenv("SHOKA_REDUND") == "" {
		t.Skip("SHOKA_REDUND unset — retrieval measurement, not part of the gate")
	}
	baseURL := slotEnv("SHOKA_DIAG_BASE", diagBase())
	embedModel := slotEnv("SHOKA_DIAG_EMBED", diagEmbed())
	diagKey(t)

	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Minute)
	defer cancel()

	emb, err := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: embedModel})
	require.NoError(t, err)
	embed := func(text string) []float64 {
		if len(text) > redundEmbedBytes {
			text = text[:redundEmbedBytes]
		}
		v, verr := emb.Embed(ctx, text)
		require.NoError(t, verr)
		return v.Values()
	}

	// --- A. the pinned GitCote set ---
	t.Run("gitcote-pinned", func(t *testing.T) {
		s, corpus, _, _ := slotDiagCorpus(t)
		defer s.Close()
		query := slotEnv("SHOKA_DIAG_PIN_QUERY", "GitCote bare")
		hits, herr := corpus.Search(ctx, query, 30)
		require.NoError(t, herr)
		require.GreaterOrEqual(t, len(hits), 5)
		top := 5
		vecs := make([][]float64, top)
		for i := 0; i < top; i++ {
			data, rerr := corpus.Read(ctx, hits[i].Path, 0, 0)
			require.NoError(t, rerr)
			vecs[i] = embed(string(data))
			t.Logf("  fused %d: %s", i+1, hits[i].Path)
		}
		t.Logf("  pairwise cosine among the fused top %d:", top)
		var sum float64
		var n int
		for i := 0; i < top; i++ {
			row := make([]string, 0, top)
			for j := 0; j < top; j++ {
				if j <= i {
					row = append(row, "      ")
					continue
				}
				c := redundCos(vecs[i], vecs[j])
				sum += c
				n++
				row = append(row, fmt.Sprintf("%.4f", c))
			}
			t.Logf("    %d: %s", i+1, strings.Join(row, " "))
		}
		t.Logf("  mean pairwise cosine: %.4f over %d pairs", sum/float64(n), n)
	})

	// --- B. the generated corpora's Superseded questions ---
	t.Run("generated-superseded", func(t *testing.T) {
		ablDir := os.Getenv("SHOKA_REDUND_ABL")
		if ablDir == "" {
			t.Skip("SHOKA_REDUND_ABL unset")
		}
		type rowT struct {
			QuestionID string   `json:"question_id"`
			Superseded bool     `json:"superseded"`
			Answerable bool     `json:"answerable"`
			AnswerPath string   `json:"answer_path"`
			ReadPaths  []string `json:"read_paths"`
			Correct    bool     `json:"correct"`
		}
		seeds := []uint64{0x51EED01, 0x51EED02, 0x51EED03}
		for _, seed := range seeds {
			blob, rerr := os.ReadFile(filepath.Join(ablDir, fmt.Sprintf("%016x-baseline.json", seed)))
			require.NoError(t, rerr)
			var rep struct {
				Rows     []rowT                 `json:"rows"`
				Manifest []libbench.GenQuestion `json:"manifest"`
			}
			require.NoError(t, json.Unmarshal(blob, &rep))
			superPath := map[string]string{}
			for _, q := range rep.Manifest {
				if q.SupersededPath != "" {
					superPath[q.ID] = q.SupersededPath
				}
			}
			spec := libbench.DefaultSpec()
			spec.Documents = 300
			spec.Questions = 12
			spec.Seed = seed
			corpus, gerr := libbench.Generate(spec)
			require.NoError(t, gerr)
			docText := map[string]string{}
			for _, d := range corpus.Docs {
				docText[d.Path] = d.Text()
			}
			for _, row := range rep.Rows {
				if !row.Superseded || !row.Answerable {
					continue
				}
				seats := row.ReadPaths
				if len(seats) > 3 {
					seats = seats[:3]
				}
				t.Logf("  seed %x %s (correct=%v): seats %v", seed, row.QuestionID, row.Correct, seats)
				t.Logf("    answer doc %s, superseded doc %s", row.AnswerPath, superPath[row.QuestionID])
				vecs := make([][]float64, len(seats))
				for i, p := range seats {
					require.NotEmpty(t, docText[p], "doc %s in manifest corpus", p)
					vecs[i] = embed(docText[p])
				}
				ansVec := embed(docText[row.AnswerPath])
				for i := 0; i < len(seats); i++ {
					for j := i + 1; j < len(seats); j++ {
						t.Logf("    cos(seat%d, seat%d) = %.4f", i+1, j+1, redundCos(vecs[i], vecs[j]))
					}
				}
				for i := 0; i < len(seats); i++ {
					t.Logf("    cos(seat%d, answer-doc) = %.4f  (seat IS answer: %v)", i+1,
						redundCos(vecs[i], ansVec), seats[i] == row.AnswerPath)
				}
			}
		}
	})
}
