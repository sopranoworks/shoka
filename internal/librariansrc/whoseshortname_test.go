package librariansrc_test

// Whose short name? — the raw answers, pinned (2026-10-13).
//
// testdata/whoseshortname/*.json are four runs of `temporal-same-day` against the configured
// test backend (whoseshortname_diag_test.go), each holding the answer exactly as the model
// returned it (`raw_answer`), the documents the run read (`read_paths`) and the tokens the
// extraction produced from it BEFORE the fix (`tokens`). Three things are pinned from them:
//
//   - The short name is in the model's own output, in plain ASCII — nothing between the date
//     and the name, no soft or non-ASCII hyphen, no ellipsis inside the token. So the
//     extraction did not cut it.
//   - Replayed through the product path, the extraction produces the token the run recorded.
//   - What the check says of it now: resolved when the run read the document the name ends,
//     absent when it did not.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

type shortNameDraw struct {
	ReadPaths []string `json:"read_paths"`
	RawAnswer string   `json:"raw_answer"`
	Tokens    []struct {
		Path   string `json:"path"`
		Status string `json:"status"`
	} `json:"tokens"`
}

func loadShortNameDraw(t *testing.T, name string) shortNameDraw {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "whoseshortname", name+".json"))
	require.NoError(t, err)
	var d shortNameDraw
	require.NoError(t, json.Unmarshal(b, &d))
	return d
}

func TestWhoseShortName_TheModelWroteItShort(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWhoseShortName_TheModelWroteItShort")()
	const n009 = "reports/2026-07-22-gityard-note-009.md"
	for _, row := range []struct {
		fixture, short string // short: the token the run recorded as absent
		path           string // the document it now identifies, "" when none
		status         librarian.CitationStatus
	}{
		{"draw-note-009", "note-009.md", n009, librarian.CitationAdmitted}, // the run read it
		// The document exists and the run did not open it: present_not_read, not a fabrication.
		{"draw-gityard-note-009", "gityard-note-009.md", n009, librarian.CitationPresent},
		{"draw-gityard-note-009-b", "gityard-note-009.md", n009, librarian.CitationPresent},
		// A placeholder digit, not a shortening: no such document.
		{"draw-note-00X", "reports/2026-07-22-gityard-note-00X.md", "", librarian.CitationAbsent},
	} {
		t.Run(row.fixture, func(t *testing.T) {
			d := loadShortNameDraw(t, row.fixture)

			// 1. The raw answer holds the short name itself, and ASCII around it.
			i := strings.Index(d.RawAnswer, row.short)
			require.GreaterOrEqual(t, i, 0, "the short name %q is in the model's output", row.short)
			for _, r := range d.RawAnswer[max(0, i-8) : i+len(row.short)+8] {
				assert.Less(t, r, rune(0x80), "no non-ASCII character beside the name: U+%04X", r)
			}

			// 2. The extraction produced that token and nothing shorter or longer.
			var recorded string
			for _, tk := range d.Tokens {
				if tk.Status == "absent" {
					recorded = tk.Path
				}
			}
			assert.Equal(t, row.short, recorded, "the token the run recorded")

			// 3. What the check says now, replayed over the corpus the case builds.
			res := askReplaying(t, d.ReadPaths, d.RawAnswer)
			var got *librarian.Citation
			for k := range res.Citations {
				c := &res.Citations[k]
				if c.Path == row.short || c.Cited == row.short {
					got = c
				}
			}
			require.NotNil(t, got, "the replay cites it: %s", librarian.CitationSummary(res.Citations))
			assert.Equal(t, row.status, got.Status, "candidates=%v", got.Candidates)
			if row.path != "" {
				assert.Equal(t, row.path, got.Path)
				assert.False(t, got.Fabricated)
				assert.NotContains(t, res.Answer, librarian.CitationMarker())
			} else {
				assert.True(t, got.Fabricated)
			}
		})
	}
}
