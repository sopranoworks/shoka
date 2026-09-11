package ui

import (
	"encoding/json"
	"github.com/sopranoworks/shoka/internal/storage"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/uiws"
)

// The SEARCH_FILES request wires the existing project-scoped storage.SearchFiles
// to /ws/ui (session-4 search). These tests exercise the request/response cycle
// over a real ws connection using the shared versioningFixture (project ns/proj
// with one committed file "f.md" containing "v1").

func decodeSearch(t *testing.T, resp uiws.WSMessage) SearchResultPayload {
	t.Helper()
	if resp.Type != MsgSearchResult {
		t.Fatalf("type = %s, want SEARCH_RESULT (payload=%s)", resp.Type, resp.Payload)
	}
	var out SearchResultPayload
	if err := json.Unmarshal(resp.Payload, &out); err != nil {
		t.Fatalf("unmarshal SEARCH_RESULT: %v", err)
	}
	return out
}

func TestWSUI_SearchByContent(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWSUI_SearchByContent")()
	conn, _, _, _ := versioningFixture(t)

	resp := roundTrip(t, conn, MsgSearchFiles,
		`{"namespace":"ns","projectName":"proj","query":"v1","search_in":"content"}`)
	out := decodeSearch(t, resp)

	if len(out.Matches) != 1 {
		t.Fatalf("matches = %d, want 1 (%+v)", len(out.Matches), out.Matches)
	}
	if out.Matches[0].Path != "f.md" {
		t.Fatalf("match path = %q, want f.md", out.Matches[0].Path)
	}
}

func TestWSUI_SearchByFilename(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWSUI_SearchByFilename")()
	conn, _, _, _ := versioningFixture(t)

	resp := roundTrip(t, conn, MsgSearchFiles,
		`{"namespace":"ns","projectName":"proj","query":"f.md","search_in":"filename"}`)
	out := decodeSearch(t, resp)

	if len(out.Matches) != 1 || out.Matches[0].Path != "f.md" {
		t.Fatalf("filename search = %+v, want one match f.md", out.Matches)
	}
}

func TestWSUI_SearchNoResultsReturnsEmptySlice(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWSUI_SearchNoResultsReturnsEmptySlice")()
	conn, _, _, _ := versioningFixture(t)

	resp := roundTrip(t, conn, MsgSearchFiles,
		`{"namespace":"ns","projectName":"proj","query":"no-such-content-anywhere"}`)
	out := decodeSearch(t, resp)

	if len(out.Matches) != 0 {
		t.Fatalf("matches = %d, want 0", len(out.Matches))
	}
	// The wire shape must be [] not null, so a client can iterate unconditionally.
	if !json.Valid(resp.Payload) || string(mustField(t, resp.Payload, "matches")) != "[]" {
		t.Fatalf("matches field = %s, want []", mustField(t, resp.Payload, "matches"))
	}
}

func TestWSUI_SearchDefaultsToBoth(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWSUI_SearchDefaultsToBoth")()
	conn, _, _, _ := versioningFixture(t)

	// No search_in: storage defaults to "both", so a filename substring matches.
	resp := roundTrip(t, conn, MsgSearchFiles,
		`{"namespace":"ns","projectName":"proj","query":"f.md"}`)
	out := decodeSearch(t, resp)

	if len(out.Matches) != 1 || out.Matches[0].Path != "f.md" {
		t.Fatalf("default search = %+v, want one match f.md", out.Matches)
	}
}

func mustField(t *testing.T, payload json.RawMessage, field string) json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(payload, &m); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	return m[field]
}

// TestWSUI_SearchWithinADateRange is the range at the web payload: it reaches the door
// from the UI's own request, and it bounds the search by WHEN THE DOCUMENT LANDED.
//
// The fixture's one file is "f.md", written by this test moments ago, so it landed today.
// A range over a year it did not land in excludes it — and the file's NAME carries no
// date at all, which under the old rule was the reason it was excluded from every range
// and is now no reason for anything.
func TestWSUI_SearchWithinADateRange(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWSUI_SearchWithinADateRange")()
	conn, s, _, _ := versioningFixture(t)
	// The range is over the LANDED instant, and the fixture's write lands
	// asynchronously — so the drain is part of the fixture this test needs, not a
	// convenience. Without it the document is unlanded, which is inside no range, and
	// the test would be asserting the unlanded rule by accident.
	if !s.WaitForWAL(storage.WALDrainCeiling) {
		t.Fatal("WAL did not drain")
	}

	resp := roundTrip(t, conn, MsgSearchFiles,
		`{"namespace":"ns","projectName":"proj","query":"v1","search_in":"content","from":"2001-01-01","to":"2001-12-31"}`)
	out := decodeSearch(t, resp)
	if len(out.Matches) != 0 {
		t.Fatalf("matches = %+v, want none: f.md did not land in 2001", out.Matches)
	}

	// A range that DOES contain the landing finds it, so the range is what decided.
	today := time.Now().UTC().Format("2006-01-02")
	resp = roundTrip(t, conn, MsgSearchFiles,
		`{"namespace":"ns","projectName":"proj","query":"v1","search_in":"content","from":"`+today+`","to":"`+today+`"}`)
	if out = decodeSearch(t, resp); len(out.Matches) != 1 {
		t.Fatalf("matches = %+v, want one: it landed today", out.Matches)
	}

	// And without a range it is found, as it always was.
	resp = roundTrip(t, conn, MsgSearchFiles,
		`{"namespace":"ns","projectName":"proj","query":"v1","search_in":"content"}`)
	if out = decodeSearch(t, resp); len(out.Matches) != 1 {
		t.Fatalf("matches = %+v, want one", out.Matches)
	}
}

// TestWSUI_SearchRefusesAnImpossibleRange: a mistyped date is an error, not a silently
// widened search.
func TestWSUI_SearchRefusesAnImpossibleRange(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWSUI_SearchRefusesAnImpossibleRange")()
	conn, _, _, _ := versioningFixture(t)

	resp := roundTrip(t, conn, MsgSearchFiles,
		`{"namespace":"ns","projectName":"proj","query":"v1","from":"2026-13-01"}`)
	if resp.Type != "ERROR" {
		t.Fatalf("type = %s, want ERROR (payload=%s)", resp.Type, resp.Payload)
	}
}

// TestWSUI_SearchResultCarriesNoCutMarkWhenItEnded is §3's absence semantics on the web
// payload: `truncated` is omitted for a complete answer, so a client that predates the
// field sees exactly what it saw before.
func TestWSUI_SearchResultCarriesNoCutMarkWhenItEnded(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWSUI_SearchResultCarriesNoCutMarkWhenItEnded")()
	conn, _, _, _ := versioningFixture(t)

	resp := roundTrip(t, conn, MsgSearchFiles,
		`{"namespace":"ns","projectName":"proj","query":"v1","search_in":"content"}`)
	if out := decodeSearch(t, resp); out.Truncated {
		t.Fatalf("truncated = true on an answer that holds every match")
	}
	if strings.Contains(string(resp.Payload), "truncated") {
		t.Fatalf("a complete answer must not serialize the field: %s", resp.Payload)
	}
}
