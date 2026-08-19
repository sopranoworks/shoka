package ui

import (
	"encoding/json"
	"strings"
	"testing"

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
	conn, _, _, _ := versioningFixture(t)

	resp := roundTrip(t, conn, MsgSearchFiles,
		`{"namespace":"ns","projectName":"proj","query":"f.md","search_in":"filename"}`)
	out := decodeSearch(t, resp)

	if len(out.Matches) != 1 || out.Matches[0].Path != "f.md" {
		t.Fatalf("filename search = %+v, want one match f.md", out.Matches)
	}
}

func TestWSUI_SearchNoResultsReturnsEmptySlice(t *testing.T) {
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

// TestWSUI_SearchWithinADateRange is §4 at the web payload: the range reaches the door
// from the UI's own request, and a document whose name carries no date is outside it.
//
// The fixture's one file is "f.md", which carries no date — so any range at all excludes
// it, and that is the statement rather than an accident of the fixture.
func TestWSUI_SearchWithinADateRange(t *testing.T) {
	conn, _, _, _ := versioningFixture(t)

	resp := roundTrip(t, conn, MsgSearchFiles,
		`{"namespace":"ns","projectName":"proj","query":"v1","search_in":"content","from":"2026-01-01","to":"2026-12-31"}`)
	out := decodeSearch(t, resp)
	if len(out.Matches) != 0 {
		t.Fatalf("matches = %+v, want none: f.md carries no date and is outside every range", out.Matches)
	}

	// Without a range it is found, so the range is what excluded it.
	resp = roundTrip(t, conn, MsgSearchFiles,
		`{"namespace":"ns","projectName":"proj","query":"v1","search_in":"content"}`)
	if out = decodeSearch(t, resp); len(out.Matches) != 1 {
		t.Fatalf("matches = %+v, want one", out.Matches)
	}
}

// TestWSUI_SearchRefusesAnImpossibleRange: a mistyped date is an error, not a silently
// widened search.
func TestWSUI_SearchRefusesAnImpossibleRange(t *testing.T) {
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
