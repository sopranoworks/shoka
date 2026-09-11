package librarian

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Spending the whole allowance (2026-08-08).
//
// A hit near the end of a large document produced a window far smaller than the
// per-document cap, and the rest of the cap went unspent. These pin what the leftover
// buys, that it never buys more than the cap, and that the gap is stated.

func TestComposeAutoRead_SpendsTheLeftoverOnTheOpening(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestComposeAutoRead_SpendsTheLeftoverOnTheOpening")()
	lead := "---\ntitle: the report\nsummary: the value is now TRUE\n---\n" +
		strings.Repeat("filler line that says nothing\n", 200)
	span := "## 7. Commit\n- the commit subject\n"
	leadLines := strings.Count(lead, "\n")

	out, fromHead := composeAutoRead(lead, span, leadLines, 1500)

	assert.True(t, fromHead, "the delivery begins at the document's first line")
	assert.Contains(t, out, "the value is now TRUE", "the opening states the outcome and must arrive")
	assert.Contains(t, out, "## 7. Commit", "the matched passage is untouched")
	assert.Contains(t, out, "lines omitted]", "the gap between them is stated")
	assert.LessOrEqual(t, len(out), 1500, "the allowance is a bound, not a suggestion")
	assert.Greater(t, len(out), len(span), "and it is actually spent")
}

// The window is never displaced. A match whose span already fills the allowance is
// delivered exactly as it was before this existed — 2026-08-01 established that reading AT
// the match is what rescues a large document.
func TestComposeAutoRead_AFullWindowIsUntouched(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestComposeAutoRead_AFullWindowIsUntouched")()
	span := strings.Repeat("x", 1500)
	out, fromHead := composeAutoRead("---\ntitle: t\n---\n", span, 10, 1500)
	assert.Equal(t, span, out)
	assert.False(t, fromHead)

	// And one that overflows it.
	big := strings.Repeat("y", 1600)
	out, fromHead = composeAutoRead("---\ntitle: t\n---\n", big, 10, 1500)
	assert.Equal(t, big, out, "the caller's own truncation still applies")
	assert.False(t, fromHead)
}

// A gap of zero is not announced: when the opening reaches the match the delivery is
// contiguous, and a marker claiming an omission would be false.
func TestComposeAutoRead_ContiguousDeliveryCarriesNoMarker(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestComposeAutoRead_ContiguousDeliveryCarriesNoMarker")()
	lead := "---\ntitle: t\nsummary: the value is now TRUE\n---\n# Heading\n\nA short opening paragraph that runs on for a while so it clears the minimum.\n"
	span := "the matched passage\n"
	out, fromHead := composeAutoRead(lead, span, strings.Count(lead, "\n"), 1500)
	assert.True(t, fromHead)
	assert.NotContains(t, out, "omitted")
	assert.Equal(t, lead+"\n"+span, out+"", "nothing between them")
}

// When the leftover cannot buy an opening worth reading, the cut is still MARKED. An
// unmarked excerpt is what made this invisible: a reader handed a document's tail has no
// way to know that is what happened.
func TestComposeAutoRead_TooLittleRoomStillMarksTheCut(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestComposeAutoRead_TooLittleRoomStillMarksTheCut")()
	lead := strings.Repeat("a line of the opening\n", 60)
	span := strings.Repeat("z", 1450) // leaves 50 — a marker fits, an opening does not
	out, fromHead := composeAutoRead(lead, span, 60, 1500)
	assert.False(t, fromHead, "it does not begin at the first line")
	assert.Contains(t, out, "omitted]")
	assert.Contains(t, out, span)
	assert.LessOrEqual(t, len(out), 1500)

	// And with no room even for the marker, the window is returned unchanged rather
	// than pushed over the bound.
	tight := strings.Repeat("z", 1499)
	out, _ = composeAutoRead(lead, tight, 60, 1500)
	assert.Equal(t, tight, out)
}

// The count in the marker is the number of lines actually skipped, not the offset.
func TestComposeAutoRead_TheOmittedCountIsTrue(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestComposeAutoRead_TheOmittedCountIsTrue")()
	var b strings.Builder
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&b, "line %03d padded out so the opening is not free\n", i)
	}
	lead := b.String()
	span := "the matched passage\n"
	out, fromHead := composeAutoRead(lead, span, 100, 1500)
	require.True(t, fromHead)

	kept := strings.Split(out, "\n… [")[0]
	keptLines := strings.Count(kept, "\n") + 1
	var omitted int
	_, err := fmt.Sscanf(out[strings.Index(out, "… ["):], "… [%d lines omitted]", &omitted)
	require.NoError(t, err)
	assert.Equal(t, 100-keptLines, omitted,
		"the marker states the lines between the opening and the match")
}

func TestComposeAutoRead_NoLeadIsAPassThrough(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestComposeAutoRead_NoLeadIsAPassThrough")()
	span := "the matched passage\n"
	out, fromHead := composeAutoRead("", span, 0, 1500)
	assert.Equal(t, span, out)
	assert.False(t, fromHead)
}

// TestAutoRead_TheCorrectiveArrivesWithItsStatement is the measured shape end to end: a
// long document whose statement of the current value is in its opening and whose lexical
// match is in its trailer, beside a short document that states the superseded value in
// full. Before this change the long one delivered its trailer alone.
func TestAutoRead_TheCorrectiveArrivesWithItsStatement(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAutoRead_TheCorrectiveArrivesWithItsStatement")()
	root := t.TempDir()
	var b strings.Builder
	b.WriteString("---\ntitle: convert to bare repositories — complete\n" +
		"summary: CreateRepo is now bare (PlainInit(projPath, true)).\nstatus: active\n---\n\n")
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&b, "body line %03d describing the work in detail and at length\n", i)
	}
	trailerLine := strings.Count(b.String(), "\n")
	b.WriteString("## 7. Commit\n\n- refactor(git): convert repositories to bare\n")
	corrective := b.String()
	require.Greater(t, len(corrective), autoReadMaxChars)
	require.NoError(t, os.WriteFile(filepath.Join(root, "corrective.md"), []byte(corrective), 0o644))

	superseded := "---\ntitle: verify bare vs non-bare\nstatus: active\n---\n\n" +
		"CreateRepo calls PlainInit(projPath, false) at repo.go:96.\n"
	require.NoError(t, os.WriteFile(filepath.Join(root, "superseded.md"), []byte(superseded), 0o644))

	c := &offsetCorpus{inner: NewFSCorpus(root), hits: []Hit{
		{Path: "superseded.md", Offset: 0, Snippet: "PlainInit(projPath, false)"},
		{Path: "corrective.md", Offset: trailerLine, Snippet: "convert repositories to bare"},
	}}
	search := searchDispatch(NewGuard(root, nil), c, nil)
	res := search(context.Background(), json.RawMessage(`{"query":"bare"}`))
	require.False(t, res.isError)

	assert.Contains(t, res.content, "PlainInit(projPath, true)",
		"the corrective's statement of the CURRENT value must reach the model")
	assert.Contains(t, res.content, "convert repositories to bare",
		"and so must the passage it matched on")
	assert.Contains(t, res.content, "lines omitted]", "with the gap between them stated")
	assert.Contains(t, res.content, "status: active",
		"the frontmatter status survives without a second read")

	// Both values are now present exactly once each; before this change the corrective
	// contributed neither.
	assert.Equal(t, 1, strings.Count(res.content, "PlainInit(projPath, true)"))
	assert.Equal(t, 1, strings.Count(res.content, "PlainInit(projPath, false)"))
}
