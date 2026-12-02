package storage

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED. Every `context.WithTimeout` here bounds a wait for the in-process index worker to
// finish embedding a fixture corpus against a stand-in embedder that answers immediately —
// no network, no model. What it is really waiting for is a goroutine reaching a channel,
// whose worst measured latency in this repository is testspan.InProcessLatency (81µs under
// -race), plus the store's own WAL drain, whose worst measured value is
// storage.walDrainMeasured (9.581s, from 738 instrumented drains on 2026-09-11). A minute is
// 6.3 times that worst drain and it is a HANG bound, not a budget: a run that is merely slow
// still finishes inside it, and no recorded run has reached it.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/chunking"
	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// A JSON and a YAML document each divide as their note says, through the real write
// path: the store holds one record per unit the rule makes, every record is CLOSED,
// every span is inside the file, and a search reaches a value's words with a window
// offset. reports/progress/2026-09-06-dividing-json-and-yaml.md §1;
// reports/progress/2026-09-06-growth-stops-at-a-structured-chunk.md §2.
func TestStructured_AProjectOfJSONAndYAMLIndexesClosedChunks(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStructured_AProjectOfJSONAndYAMLIndexesClosedChunks")()
	e := &limitedEmbedder{maxTokens: 4000, bytesPerToken: 3, dims: 8}
	// The YAML holds every shape of unit: elements with head comments, and a trailing
	// comment run with no key path, whose first window begins at its first retained
	// byte and is still stored at 0 (chunking.Chunk.SourceOffset). The prose file named
	// .yaml is one unit per line with no prefix at all.
	yaml := "# Server settings, explained for the reader.\nserver:\n  host: \"lighthouse.example\" # the host name\n  port: 8080\n\n# The librarian block.\nlibrarian:\n  model: harbour-keeper\n  steps:\n    - one\n    - two\n\n# A trailing note that belongs to no key.\n# It is a unit of its own.\n"
	json := "{\n  \"name\": \"ans-one\",\n  \"docs\": [{\"id\": 1, \"text\": \"the keeper writes the record\"}],\n  \"count\": 3\n}\n"
	files := map[string]string{
		"cfg.yaml": yaml, "land.json": json,
		"prose.yaml": "Just some prose that somebody saved with the wrong extension.\nA second line of it.\n",
		"note.md":    "# Note\n\nA Markdown document beside them.\n",
	}
	s := narrowStore(t, e, files)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)
	wctx, wcancel := context.WithTimeout(ctx, 60*time.Second)
	defer wcancel()
	short, werr := s.WaitVectorReady(wctx, "ns", "proj")
	require.NoError(t, werr)
	require.Zero(t, short)
	st := s.vectorForRead("ns", "proj")
	require.NotNil(t, st)

	for path, content := range files {
		want := chunking.Split(path, content, s.vectorMaxBytes())
		got, err := st.FileChunks(path)
		require.NoError(t, err)
		require.Equal(t, len(want), len(got), "%s: the store holds %d chunks for a document the rule divides into %d", path, len(got), len(want))
		for i, c := range got {
			require.Equal(t, want[i].Closed, c.Closed(), "%s chunk %d: closed did not travel", path, i)
			require.Equal(t, document.Span{StartLine: want[i].StartLine, EndLine: want[i].EndLine, StartByte: want[i].StartByte, EndByte: want[i].EndByte}, c.Span())
			require.LessOrEqual(t, c.Span().EndByte, len(content))
			var ws []document.Window
			c.EachWindow(func(w document.Window) { ws = append(ws, w) })
			for j, w := range ws {
				require.LessOrEqual(t, w.Offset+w.Length, c.Span().EndByte-c.Span().StartByte, "%s chunk %d window %d ends past the span", path, i, j)
			}
		}
		if strings.HasSuffix(path, ".md") {
			require.False(t, got[0].Closed(), "a Markdown chunk is closed")
		} else {
			require.True(t, got[0].Closed(), "%s: a structured chunk is open", path)
		}
	}

	// The values' words reach a row, and the excerpt is the raw source of the element.
	res, err := s.SearchFilesHybrid(ctx, "ns", "proj", "lighthouse.example", "both", 10, "", "")
	require.NoError(t, err)
	found := false
	for _, m := range res.Matches {
		if m.Path == "cfg.yaml" {
			found = true
			require.Contains(t, m.Snippet, "host:", "the excerpt is not the element's raw source")
		}
	}
	require.True(t, found, "the YAML document did not reach a row: %+v", res.Matches)

	// A closed part's excerpt stays inside it (document.Chunk.Excerpt, 2026-09-06): the
	// element is far under the cap, and a Markdown part this short would be served with
	// its neighbours; a YAML element is served alone, because a wall stands at its ends.
	// The question is the element's own indexed text — the key path and its values,
	// which is not a substring of the file — so the row is a MEANING row and its
	// snippet the excerpt, not a substring hit's context.
	elements := chunking.Split("cfg.yaml", yaml, s.vectorMaxBytes())
	require.NotContains(t, strings.ToLower(yaml), strings.ToLower(elements[0].Text), "the fixture is not posed")
	res, err = s.SearchFilesHybrid(ctx, "ns", "proj", elements[0].Text, "both", 10, "", "")
	require.NoError(t, err)
	found = false
	for _, m := range res.Matches {
		if m.Path != "cfg.yaml" {
			continue
		}
		found = true
		// The question is the element's own indexed text, so the term retrieval
		// measures it too (real vocabulary overlap, not incidental) even though
		// the meaning retrieval is what actually seats it here — item GP's own
		// case, not a phrase match, which is what this guard actually checks.
		require.Equal(t, "lexical_semantic", m.Match)
		require.Contains(t, m.Snippet, "host:", "the excerpt is not the element's raw source")
		require.NotContains(t, m.Snippet, "librarian:", "the excerpt grew past the element's end into the next element")
		require.NotContains(t, m.Snippet, "trailing note", "the excerpt grew past the element's end")
	}
	require.True(t, found, "the YAML document did not reach a row: %+v", res.Matches)
}
