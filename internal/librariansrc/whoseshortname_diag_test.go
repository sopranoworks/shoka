package librariansrc_test

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED from the campaign, like samedaytrace_diag_test.go: an OPT-IN DIAGNOSTIC started by
// hand, whose budget is the number of draws it takes times what one draw is bounded by (the
// 240 s context each draw below carries, the same one runTemporalGate's draws carry).

// Whose short name? (2026-10-13)
//
// temporal-same-day's failing citation was recorded as `gityard-note-009.md` on 2026-09-01
// and as `note-009.md` on 2026-09-07 and 2026-09-11, and no report ever held the answer the
// model WROTE, only the token the extraction kept. This keeps both from one run: the answer
// byte for byte (RawAnswer, and the post-strip Answer the extraction actually reads), every
// token the extraction produced with its verdict, and, for each citation that is not
// `admitted`, the bytes around where it stands with their code points.
//
// It runs the CONFIGURED test backend (testdata/embedder.yaml, through configuredBackend)
// and nothing else, and is INERT unless SHOKA_WHOSE_SHORT_NAME is set. SHOKA_WHOSE_SHORT_NAME
// is the number of draws at most; it stops at the first draw holding a citation that is not
// admitted and not present_not_read, and says so — a run that never fails records its
// draws all the same.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// codePoints renders s as "U+XXXX" per rune, with the rune shown beside it where printable.
func codePoints(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && n == 1 {
			fmt.Fprintf(&b, "[invalid byte 0x%02X] ", s[i])
		} else {
			fmt.Fprintf(&b, "U+%04X(%q) ", r, r)
		}
		i += n
	}
	return b.String()
}

// aroundStem returns, for each place the stem stands in s, the bytes around it. The stem is
// the part of a name the document's basename and the cited token must share: the cited
// token's last path element without its extension, cut to its last two hyphen pieces.
func aroundStem(s, stem string, w int) []string {
	var out []string
	for from := 0; ; {
		i := strings.Index(s[from:], stem)
		if i < 0 {
			return out
		}
		i += from
		lo, hi := i-w, i+len(stem)+w
		for lo > 0 && !utf8.RuneStart(s[lo]) {
			lo--
		}
		if lo < 0 {
			lo = 0
		}
		for hi < len(s) && !utf8.RuneStart(s[hi]) {
			hi++
		}
		if hi > len(s) {
			hi = len(s)
		}
		out = append(out, s[lo:hi])
		from = i + len(stem)
	}
}

func TestWhoseShortNameDiag(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWhoseShortNameDiag")()
	v := os.Getenv("SHOKA_WHOSE_SHORT_NAME")
	if v == "" {
		t.Skip("SHOKA_WHOSE_SHORT_NAME unset — diagnostic, not part of the gate")
	}
	draws, err := strconv.Atoi(v)
	if err != nil || draws < 1 {
		t.Fatalf("SHOKA_WHOSE_SHORT_NAME is the number of draws at most, got %q", v)
	}
	const caseName = "temporal-same-day"
	backend := configuredBackend(t, "whose short name: the raw answer and the extraction's tokens from one run")
	cfg := libbench.Config{Name: caseName + "-whose", Provider: backend.Provider, BaseURL: backend.BaseURL,
		Model: backend.Model, EmbedModel: backend.Classifier.Model, Vector: true, MaxSteps: 12,
		RerankURL: backend.RerankURL, RerankModel: backend.RerankModel, RerankProvider: backend.RerankProvider, RequestTimeout: backend.RequestTimeout}
	displace, cerr := llm.NewClient(llm.LLMConfig{Provider: backend.Provider, BaseURL: backend.BaseURL, Model: backend.Model})
	if cerr != nil {
		t.Fatalf("cannot build the displacement client for the configured backend %q: %v", backend.Model, cerr)
	}
	outDir := os.Getenv("SHOKA_WHOSE_SHORT_NAME_OUT")

	for i := 1; i <= draws; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 240*time.Second)
		if derr := libbench.CanonicalizeBackendState(ctx, displace); derr != nil {
			cancel()
			t.Fatalf("state displacement failed against the configured backend: %v", derr)
		}
		rec := libbench.RunTrial(ctx, cfg, libbench.Cases[caseName])
		cancel()

		t.Logf("=== draw %d/%d === excluded=%v err=%q empty=%v steps=%d", i, draws, rec.Excluded, rec.Error, rec.Empty, rec.Steps)
		t.Logf("read_paths=%v", rec.ReadPaths)
		t.Logf("raw_answer (%d bytes)=%q", len(rec.RawAnswer), rec.RawAnswer)
		t.Logf("answer (post-strip, post-check)=%q", rec.Answer)
		t.Logf("strip_patterns=%v", rec.StripPatterns)
		failing := false
		for _, c := range rec.Citations {
			t.Logf("  token %q -> %s fabricated=%v", c.Path, c.Status, c.Fabricated)
			if c.Status == librarian.CitationAdmitted || c.Status == librarian.CitationPresent {
				continue
			}
			failing = true
			base := filepath.Base(c.Path)
			stem := strings.TrimSuffix(base, filepath.Ext(base))
			// The cited token's last two hyphen pieces: enough to find the name in the raw
			// answer whether or not the model (or the fold) altered what precedes it.
			if p := strings.Split(stem, "-"); len(p) > 2 {
				stem = strings.Join(p[len(p)-2:], "-")
			}
			for _, w := range aroundStem(rec.RawAnswer, stem, 24) {
				t.Logf("  around %q in raw: %q", stem, w)
				t.Logf("  code points: %s", codePoints(w))
			}
		}
		if outDir != "" {
			if b, merr := json.MarshalIndent(rec, "", "  "); merr == nil {
				_ = os.WriteFile(filepath.Join(outDir, fmt.Sprintf("draw-%02d.json", i)), b, 0o644)
			}
		}
		if failing {
			t.Logf("draw %d holds a citation that is neither admitted nor present_not_read; stopping", i)
			return
		}
	}
	t.Logf("%d draw(s), none produced a failing citation", draws)
}
